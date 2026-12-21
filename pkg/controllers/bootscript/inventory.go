// Copyright © 2025 OpenCHAMI a Series of LF Projects, LLC
//
// SPDX-License-Identifier: MIT

package bootscript

import (
	"context"
	"strings"
	"sync"
	"time"

	apiv1 "github.com/openchami/boot-service/apis/boot.openchami.io/v1"
	"github.com/openchami/boot-service/internal/nodeinventory"
)

// DefaultInventoryTTL bounds how stale the in-memory node and configuration
// snapshot may be. Writes that go through the script cache's invalidation
// (an HSM sync, a node or boot configuration changed through the API, Clear)
// refresh it at once.
const DefaultInventoryTTL = 5 * time.Second

// inventoryMissRefresh is how soon after a load a lookup miss may trigger
// another load, so a node added a moment ago is found without letting
// requests for unknown MACs reload the store continuously.
const inventoryMissRefresh = time.Second

// inventorySnapshot is every node and boot configuration, indexed for the
// lookups a boot script needs.
//
// Before it existed, each boot script listed every node and every
// configuration through the service's own HTTP API: every node file read and
// decoded, re-encoded, decoded again, then scanned. That made one script O(N)
// in registered nodes and a boot storm of N nodes O(N^2), with every
// in-flight request holding its own copies of the list.
type inventorySnapshot struct {
	byXName   map[string]*apiv1.Node
	byMAC     map[string]*apiv1.Node // lower-case
	byNID     map[int32]*apiv1.Node
	withdrawn map[string]struct{}
	configs   []apiv1.BootConfiguration
	// configsErr is why configs could not be listed. A snapshot without them
	// is kept no longer than one loaded after a lookup miss.
	configsErr error
	loaded     time.Time
	epoch      uint64 // the script cache epoch it was loaded under
}

// inventory loads snapshots, one load at a time: requests that arrive while a
// load runs wait for it and share the result.
type inventory struct {
	ttl         time.Duration
	missRefresh time.Duration // 0: inventoryMissRefresh
	load        func(ctx context.Context) (*inventorySnapshot, error)

	mu      sync.Mutex
	current *inventorySnapshot
	loading chan struct{} // closed when the running load finishes
	lastErr error
}

func newInventorySnapshot(nodes []apiv1.Node, configs []apiv1.BootConfiguration) *inventorySnapshot {
	s := &inventorySnapshot{
		byXName:   make(map[string]*apiv1.Node, len(nodes)),
		byMAC:     make(map[string]*apiv1.Node, len(nodes)),
		byNID:     make(map[int32]*apiv1.Node, len(nodes)),
		withdrawn: map[string]struct{}{},
		configs:   configs,
	}
	// Index in list order and keep the first match for each key, as the
	// linear scan this replaces returned the first match.
	for i := range nodes {
		n := &nodes[i]
		if nodeinventory.Withdrawn(n) {
			s.withdrawn[n.Spec.XName] = struct{}{}
			continue
		}
		if _, ok := s.byXName[n.Spec.XName]; !ok {
			s.byXName[n.Spec.XName] = n
		}
		if n.Spec.BootMAC != "" {
			mac := strings.ToLower(n.Spec.BootMAC)
			if _, ok := s.byMAC[mac]; !ok {
				s.byMAC[mac] = n
			}
		}
		if _, ok := s.byNID[n.Spec.NID]; !ok {
			s.byNID[n.Spec.NID] = n
		}
	}
	return s
}

// get returns a snapshot loaded under epoch and no older than the TTL, or
// no older than inventoryMissRefresh when fresh is set.
func (inv *inventory) get(ctx context.Context, epoch uint64, fresh bool) (*inventorySnapshot, error) {
	maxAge := inv.ttl
	missRefresh := inventoryMissRefresh
	if inv.missRefresh > 0 {
		missRefresh = inv.missRefresh
	}
	if fresh {
		maxAge = missRefresh
	}
	for {
		inv.mu.Lock()
		cur := inv.current
		age := maxAge
		if cur != nil && cur.configsErr != nil {
			age = min(age, missRefresh)
		}
		if cur != nil && cur.epoch == epoch && time.Since(cur.loaded) < age {
			inv.mu.Unlock()
			return cur, nil
		}
		if wait := inv.loading; wait != nil {
			inv.mu.Unlock()
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-wait:
			}
			inv.mu.Lock()
			cur, err := inv.current, inv.lastErr
			inv.mu.Unlock()
			if err != nil {
				return nil, err
			}
			// A load that finished after this request began is as fresh as
			// this request can ask for; take it rather than loading again.
			if cur != nil && cur.epoch == epoch {
				return cur, nil
			}
			continue
		}
		done := make(chan struct{})
		inv.loading = done
		inv.mu.Unlock()

		// The load runs on its own context: requests waiting on it must not
		// all fail because the one that started it was cancelled.
		lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		snap, err := inv.load(lctx)
		cancel()

		inv.mu.Lock()
		inv.lastErr = err
		if err == nil {
			snap.loaded = time.Now()
			snap.epoch = epoch
			inv.current = snap
		}
		inv.loading = nil
		close(done)
		inv.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return snap, nil
	}
}

// lookup finds the node an identifier names.
func (s *inventorySnapshot) lookup(identifier NodeIdentifier, nid int32) (*apiv1.Node, bool) {
	var n *apiv1.Node
	switch identifier.Type {
	case IdentifierXName:
		n = s.byXName[identifier.Value]
	case IdentifierNID:
		n = s.byNID[nid]
	case IdentifierMAC:
		n = s.byMAC[strings.ToLower(identifier.Value)]
	}
	return n, n != nil
}

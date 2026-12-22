// Copyright © 2025 OpenCHAMI a Series of LF Projects, LLC
//
// SPDX-License-Identifier: MIT

package bootscript

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	v1 "github.com/openchami/boot-service/apis/boot.openchami.io/v1"
	"github.com/openchami/boot-service/internal/nodeinventory"
)

func testMAC(i int) string { return fmt.Sprintf("02:00:00:00:%02x:%02x", i>>8&255, i&255) }

func testNodes(n int) []v1.Node {
	nodes := make([]v1.Node, n)
	for i := range nodes {
		nodes[i].Spec = v1.NodeSpec{XName: fmt.Sprintf("x0c0s%db0n0", i), NID: int32(i + 1), BootMAC: strings.ToUpper(testMAC(i)), Groups: []string{"compute"}}
	}
	return nodes
}

func testConfigs() []v1.BootConfiguration {
	c := v1.BootConfiguration{Spec: v1.BootConfigurationSpec{Groups: []string{"compute"}, Kernel: "http://h/vmlinuz", Params: "console=ttyS0"}}
	c.Metadata.Name = "compute"
	return []v1.BootConfiguration{c}
}

// stubController is a controller whose node store is a function, counting
// how often it is listed.
func stubController(t *testing.T, list func() ([]v1.Node, []v1.BootConfiguration), loads *atomic.Int32) *BootScriptController {
	t.Helper()
	c := &BootScriptController{logger: log.New(io.Discard, "", 0), cache: NewScriptCache(5 * time.Minute)}
	c.inv = &inventory{ttl: time.Hour, missRefresh: time.Hour, load: func(context.Context) (*inventorySnapshot, error) {
		loads.Add(1)
		time.Sleep(20 * time.Millisecond) // long enough for requests to pile up on one load
		nodes, configs := list()
		return newInventorySnapshot(nodes, configs), nil
	}}
	return c
}

func TestConcurrentScriptsShareOneStoreListing(t *testing.T) {
	var loads atomic.Int32
	nodes := testNodes(500)
	c := stubController(t, func() ([]v1.Node, []v1.BootConfiguration) { return nodes, testConfigs() }, &loads)
	var wg sync.WaitGroup
	errs := make(chan string, 500)
	for i := 0; i < 500; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			s, err := c.GenerateBootScript(context.Background(), testMAC(i), "")
			want := fmt.Sprintf("x0c0s%db0n0", i)
			if err != nil || !strings.Contains(s, "set kernel http://h/vmlinuz") || !strings.Contains(s, want) {
				errs <- fmt.Sprintf("%s: %v %.80q", testMAC(i), err, s)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Error(e)
	}
	if n := loads.Load(); n != 1 {
		t.Fatalf("500 concurrent scripts listed the store %d times, want 1", n)
	}
}

func TestANodeStoredAfterTheSnapshotIsFound(t *testing.T) {
	var loads atomic.Int32
	var mu sync.Mutex
	nodes := testNodes(2)
	c := stubController(t, func() ([]v1.Node, []v1.BootConfiguration) {
		mu.Lock()
		defer mu.Unlock()
		return append([]v1.Node(nil), nodes...), testConfigs()
	}, &loads)
	c.inv.missRefresh = time.Millisecond
	if s, _ := c.GenerateBootScript(context.Background(), testMAC(0), ""); !strings.Contains(s, "set kernel") {
		t.Fatalf("known node: %q", s)
	}
	mu.Lock()
	nodes = testNodes(3)
	mu.Unlock()
	time.Sleep(5 * time.Millisecond)
	if s, _ := c.GenerateBootScript(context.Background(), testMAC(2), ""); !strings.Contains(s, "x0c0s2b0n0") {
		t.Fatalf("node added after the snapshot was not found: %q", s)
	}
}

func TestInvalidationReloadsTheSnapshot(t *testing.T) {
	var loads atomic.Int32
	var mu sync.Mutex
	nodes := testNodes(2)
	c := stubController(t, func() ([]v1.Node, []v1.BootConfiguration) {
		mu.Lock()
		defer mu.Unlock()
		return append([]v1.Node(nil), nodes...), testConfigs()
	}, &loads)
	if s, _ := c.GenerateBootScript(context.Background(), testMAC(1), ""); !strings.Contains(s, "set kernel") {
		t.Fatalf("before: %q", s)
	}
	// An HSM sync withdraws the node and invalidates it.
	mu.Lock()
	nodes[1].Metadata.Annotations = map[string]string{nodeinventory.SourceAnnotation: "smd", nodeinventory.StateAnnotation: nodeinventory.Absent}
	mu.Unlock()
	c.cache.InvalidateByNodeID(nodes[1].Spec.XName)
	if s, _ := c.GenerateBootScript(context.Background(), testMAC(1), ""); !strings.Contains(s, "Node resolution failed") {
		t.Fatalf("withdrawn node still boots: %q", s)
	}
	if s, _ := c.GenerateBootScript(t.Context(), testMAC(0), ""); !strings.Contains(s, "set kernel http://h/vmlinuz") {
		t.Fatalf("active node did not boot from refreshed inventory: %q", s)
	}
	if loads.Load() != 2 {
		t.Fatalf("loads %d, want 2", loads.Load())
	}
}

func TestSnapshotIndexesLikeTheScanItReplaces(t *testing.T) {
	nodes := testNodes(3)
	dup := nodes[0]
	dup.Spec.XName = "x9c0s0b0n0" // same MAC and NID as node 0, listed later
	nodes = append(nodes, dup)
	nodes[2].Metadata.Annotations = map[string]string{nodeinventory.SourceAnnotation: "smd", nodeinventory.StateAnnotation: nodeinventory.Absent}
	s := newInventorySnapshot(nodes, nil)
	if n, _ := s.lookup(NodeIdentifier{Value: strings.ToLower(testMAC(0)), Type: IdentifierMAC}, 0); n == nil || n.Spec.XName != "x0c0s0b0n0" {
		t.Fatalf("MAC lookup should return the first listed match, got %+v", n)
	}
	if n, _ := s.lookup(NodeIdentifier{Type: IdentifierNID}, 1); n == nil || n.Spec.XName != "x0c0s0b0n0" {
		t.Fatalf("NID lookup: %+v", n)
	}
	if _, ok := s.lookup(NodeIdentifier{Value: testMAC(2), Type: IdentifierMAC}, 0); ok {
		t.Fatal("a withdrawn node resolved")
	}
	if _, ok := s.withdrawn["x0c0s2b0n0"]; !ok {
		t.Fatal("withdrawn node missing from the withdrawn set")
	}
}

func TestAConfigurationEditIsServedOnceTheSnapshotExpires(t *testing.T) {
	var loads atomic.Int32
	nodes := testNodes(3)
	var mu sync.Mutex
	kernel := "http://h/vmlinuz"
	c := stubController(t, func() ([]v1.Node, []v1.BootConfiguration) {
		mu.Lock()
		defer mu.Unlock()
		configs := testConfigs()
		configs[0].Spec.Kernel = kernel
		return nodes, configs
	}, &loads)
	c.inv.ttl, c.inv.missRefresh = 50*time.Millisecond, 50*time.Millisecond
	if _, err := c.GenerateBootScript(context.Background(), testMAC(1), ""); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	kernel = "http://h/vmlinuz-new"
	mu.Unlock()
	time.Sleep(100 * time.Millisecond)
	s, err := c.GenerateBootScript(context.Background(), testMAC(1), "")
	if err != nil || !strings.Contains(s, "set kernel http://h/vmlinuz-new") {
		t.Fatalf("a configuration edit was not served after the snapshot expired: %v %.120q", err, s)
	}
}

func TestANIDOutsideInt32IsNotFound(t *testing.T) {
	var loads atomic.Int32
	nodes := testNodes(3) // NIDs 1, 2, 3
	c := stubController(t, func() ([]v1.Node, []v1.BootConfiguration) { return nodes, testConfigs() }, &loads)
	// 2^32+1 wraps around to NID 1 in an int32.
	for _, id := range []string{"4294967297", "2147483648"} {
		s, err := c.GenerateBootScript(context.Background(), id, "")
		if err != nil || strings.Contains(s, "set kernel") || strings.Contains(s, "x0c0s0b0n0") {
			t.Fatalf("NID %s resolved to a node: %v %.120q", id, err, s)
		}
	}
	if s, _ := c.GenerateBootScript(context.Background(), "1", ""); !strings.Contains(s, "x0c0s0b0n0") {
		t.Fatalf("NID 1 did not resolve: %.120q", s)
	}
}

func TestUnreadableConfigurationsGiveTheDefaultBootAndAreRetried(t *testing.T) {
	var loads atomic.Int32
	var failing atomic.Bool
	failing.Store(true)
	nodes := testNodes(2)
	c := &BootScriptController{logger: log.New(io.Discard, "", 0), cache: NewScriptCache(5 * time.Minute)}
	c.inv = &inventory{ttl: time.Hour, missRefresh: 20 * time.Millisecond, load: func(context.Context) (*inventorySnapshot, error) {
		loads.Add(1)
		if failing.Load() {
			s := newInventorySnapshot(nodes, nil)
			s.configsErr = errors.New("storage unavailable")
			return s, nil
		}
		return newInventorySnapshot(nodes, testConfigs()), nil
	}}
	s, err := c.GenerateBootScript(context.Background(), testMAC(1), "")
	if err != nil || !strings.Contains(s, "Attempting default network boot") {
		t.Fatalf("a known node without readable configurations did not get the default boot: %v %.200q", err, s)
	}
	failing.Store(false)
	time.Sleep(40 * time.Millisecond)
	s, err = c.GenerateBootScript(context.Background(), testMAC(1), "")
	if err != nil || !strings.Contains(s, "set kernel http://h/vmlinuz") {
		t.Fatalf("configurations were not read again once readable: %v %.200q", err, s)
	}
}

func TestInvalidateServesAnEditAtOnce(t *testing.T) {
	var loads atomic.Int32
	nodes := testNodes(2)
	var mu sync.Mutex
	kernel := "http://h/vmlinuz"
	c := stubController(t, func() ([]v1.Node, []v1.BootConfiguration) {
		mu.Lock()
		defer mu.Unlock()
		configs := testConfigs()
		configs[0].Spec.Kernel = kernel
		return nodes, configs
	}, &loads)
	if _, err := c.GenerateBootScript(context.Background(), testMAC(1), ""); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	kernel = "http://h/vmlinuz-new"
	mu.Unlock()
	c.Invalidate()
	s, err := c.GenerateBootScript(context.Background(), testMAC(1), "")
	if err != nil || !strings.Contains(s, "set kernel http://h/vmlinuz-new") {
		t.Fatalf("an edit was not served after Invalidate: %v %.120q", err, s)
	}
}

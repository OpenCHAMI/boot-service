// SPDX-FileCopyrightText: © 2026 OpenCHAMI a Series of LF Projects, LLC
//
// SPDX-License-Identifier: MIT

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/openchami/fabrica/pkg/fabrica"
	fabricastorage "github.com/openchami/fabrica/pkg/storage"

	v1 "github.com/openchami/boot-service/apis/boot.openchami.io/v1"
	"github.com/openchami/boot-service/internal/storage"
	"github.com/openchami/boot-service/pkg/client"
	"github.com/openchami/boot-service/pkg/controllers/bootscript"
)

type inventoryReadCounter struct {
	fabricastorage.StorageBackend
	nodes   atomic.Int64
	configs atomic.Int64
}

func (s *inventoryReadCounter) LoadAll(ctx context.Context, kind string) ([]json.RawMessage, error) {
	switch kind {
	case "Node":
		s.nodes.Add(1)
	case "BootConfiguration":
		s.configs.Add(1)
	}
	return s.StorageBackend.LoadAll(ctx, kind)
}

func TestBootScriptInventoryReadBudget(t *testing.T) {
	registerResourcePrefixesForTest(t)
	files, err := fabricastorage.NewFileBackend(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	store := &inventoryReadCounter{StorageBackend: files}
	previous := storage.Backend
	storage.Init(store)
	t.Cleanup(func() { storage.Init(previous) })

	api, err := newInternalAPIClient()
	if err != nil {
		t.Fatal(err)
	}
	var nodes []v1.NodeSpec
	for i := range 8 {
		node := v1.NodeSpec{
			XName: fmt.Sprintf("x0c0s%db0n0", i), BootMAC: fmt.Sprintf("02:00:00:00:00:%02x", i),
			NID: int32(i + 1), Role: "Compute", Groups: []string{"compute"},
		}
		_, err := api.CreateNode(t.Context(), client.CreateNodeRequest{Metadata: fabrica.Metadata{Name: node.XName}, Spec: node})
		if err != nil {
			t.Fatal(err)
		}
		nodes = append(nodes, node)
	}
	config, err := api.CreateBootConfiguration(t.Context(), client.CreateBootConfigurationRequest{
		Metadata: fabrica.Metadata{Name: "compute-image"},
		Spec:     v1.BootConfigurationSpec{Groups: []string{"compute"}, Kernel: "https://example.com/kernel-a"},
	})
	if err != nil {
		t.Fatal(err)
	}
	routes, err := newBootRoutes(Config{EnableLegacyAPI: true}, nil, t.Context())
	if err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	routes.registerPublic(router)

	// Hold time fixed during each set of boots. Expire the snapshot between
	// sets without imposing a wall-clock deadline on a slow runner.
	synctest.Test(t, func(t *testing.T) {
		checkBoots := func(kernel string) {
			t.Helper()
			beforeNodes, beforeConfigs := store.nodes.Load(), store.configs.Load()
			for i, node := range nodes {
				path := "/bootscript"
				if i%2 == 1 {
					path = "/boot/v1/bootscript"
				}
				response := requestForTest(router, http.MethodGet, path+"?mac="+node.BootMAC, "", "")
				body := response.Body.String()
				if response.Code != http.StatusOK || !strings.Contains(body, "# Node: "+node.XName+" (") || !strings.Contains(body, "set kernel "+kernel+"\n") {
					t.Fatalf("boot for %s: status %d, unexpected script:\n%s", node.XName, response.Code, body)
				}
			}
			if n, c := store.nodes.Load()-beforeNodes, store.configs.Load()-beforeConfigs; n != 1 || c != 1 {
				t.Fatalf("%d boots listed nodes %d times and configurations %d times, want one of each", len(nodes), n, c)
			}
		}

		checkBoots(config.Spec.Kernel)
		config.Spec.Kernel = "https://example.com/kernel-b"
		if _, err := api.UpdateBootConfiguration(t.Context(), config.Metadata.UID, client.UpdateBootConfigurationRequest{Spec: config.Spec}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(bootscript.DefaultInventoryTTL + time.Nanosecond)
		checkBoots(config.Spec.Kernel)
	})
}

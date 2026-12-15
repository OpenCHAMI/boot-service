// SPDX-FileCopyrightText: © 2026 OpenCHAMI a Series of LF Projects, LLC
//
// SPDX-License-Identifier: MIT

package main

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/openchami/fabrica/pkg/fabrica"

	v1 "github.com/openchami/boot-service/apis/boot.openchami.io/v1"
	"github.com/openchami/boot-service/internal/nodeinventory"
	"github.com/openchami/boot-service/internal/storage"
	"github.com/openchami/boot-service/pkg/client"
	"github.com/openchami/boot-service/pkg/clients/hsm"
	"github.com/openchami/boot-service/pkg/controllers/bootscript"
	"github.com/openchami/boot-service/pkg/handlers/boot"
)

func TestSMDSyncWithdrawsKnownOwnersFromBootDelivery(t *testing.T) {
	registerResourcePrefixesForTest(t)
	dataDir := filepath.Join(t.TempDir(), "data")
	if err := storage.InitFileBackend(dataDir); err != nil {
		t.Fatal(err)
	}
	internal, err := newInternalAPIClient()
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	const (
		managedName  = "x0c0s0b0n0"
		managedMAC   = "52:54:00:aa:bb:01"
		existingName = "x0c0s0b0n1"
		existingMAC  = "52:54:00:aa:bb:02"
		foreignName  = "x0c0s0b0n2"
		foreignMAC   = "52:54:00:aa:bb:03"
		kernel       = "https://example.com/vmlinuz"
	)
	existing, err := internal.CreateNode(ctx, client.CreateNodeRequest{
		Metadata: fabrica.Metadata{Name: existingName},
		Spec:     v1.NodeSpec{XName: existingName, BootMAC: existingMAC, NID: 2, Role: "Compute", Groups: []string{"compute"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := internal.CreateNode(ctx, client.CreateNodeRequest{
		Metadata:    fabrica.Metadata{Name: foreignName},
		Spec:        v1.NodeSpec{XName: foreignName, BootMAC: foreignMAC, NID: 3, Role: "Compute", Groups: []string{"compute"}},
		Annotations: map[string]string{nodeinventory.SourceAnnotation: "site-b-smd", nodeinventory.StateAnnotation: nodeinventory.Present},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := internal.CreateBootConfiguration(ctx, client.CreateBootConfigurationRequest{
		Metadata: fabrica.Metadata{Name: "default"},
		Spec:     v1.BootConfigurationSpec{Groups: []string{"compute"}, Kernel: kernel},
	}); err != nil {
		t.Fatal(err)
	}

	var populated atomic.Bool
	populated.Store(true)
	var invalidInventory atomic.Int32
	smd := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/hsm/v2/service/ready":
			w.WriteHeader(http.StatusOK)
		case "/hsm/v2/State/Components":
			switch invalidInventory.Load() {
			case 1:
				http.Error(w, "synthetic unavailable", http.StatusServiceUnavailable)
			case 2:
				_, _ = io.WriteString(w, `{"Components":null}`)
			case 3:
				w.Header().Set("Link", `</hsm/v2/State/Components?next=2>; rel="next"`)
				_, _ = io.WriteString(w, `{"Components":[]}`)
			default:
				components := []hsm.HSMComponent{}
				if populated.Load() {
					components = append(components,
						hsm.HSMComponent{ID: managedName, Type: "Node", Role: "Compute", NID: 1},
						hsm.HSMComponent{ID: existingName, Type: "Node", Role: "Compute", NID: 2})
				}
				_ = json.NewEncoder(w).Encode(hsm.HSMResponse{Components: components})
			}
		case "/hsm/v2/State/Components/" + managedName:
			if invalidInventory.Load() == 4 {
				_ = json.NewEncoder(w).Encode(hsm.HSMComponent{ID: managedName, Type: "Node", Role: "Compute"})
				return
			}
			http.NotFound(w, r)
		case "/hsm/v2/Inventory/EthernetInterfaces":
			interfaces := []hsm.HSMEthernetInterface{}
			if populated.Load() {
				interfaces = append(interfaces,
					hsm.HSMEthernetInterface{ComponentID: managedName, Type: "Node", MACAddress: managedMAC},
					hsm.HSMEthernetInterface{ComponentID: existingName, Type: "Node", MACAddress: existingMAC})
			}
			_ = json.NewEncoder(w).Encode(interfaces)
		case "/hsm/v2/memberships":
			memberships := []hsm.HSMMembership{}
			if populated.Load() {
				memberships = append(memberships,
					hsm.HSMMembership{ID: managedName, GroupLabels: []string{"compute"}},
					hsm.HSMMembership{ID: existingName, GroupLabels: []string{"compute"}})
			}
			_ = json.NewEncoder(w).Encode(memberships)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(smd.Close)

	cfg := hsm.DefaultIntegrationConfig()
	cfg.HSMConfig.BaseURL = smd.URL
	cfg.SourceID = "site-a-smd"
	cfg.SyncInterval = time.Hour
	logger := log.New(io.Discard, "", 0)
	newController := func() (*bootscript.FlexibleBootScriptController, http.Handler) {
		t.Helper()
		controller, err := bootscript.NewFlexibleBootScriptController(*internal,
			bootscript.ProviderConfig{Type: "hsm", HSMConfig: &cfg}, logger)
		if err != nil {
			t.Fatal(err)
		}
		handler := boot.NewHandlerWithController(*internal, controller, logger)
		router := chi.NewRouter()
		handler.RegisterModernPublicRoutes(router)
		handler.RegisterLegacyPublicRoutes(router)
		return controller, router
	}
	controller, router := newController()

	assertBoot := func(handler http.Handler, identity string, wantKernel bool) {
		t.Helper()
		for _, route := range []string{"/bootscript?", "/boot/v1/bootscript?"} {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, route+identity, nil))
			if response.Code != http.StatusOK || strings.Contains(response.Body.String(), kernel) != wantKernel {
				t.Fatalf("GET %s%s = %d, kernel expected %t: %s", route, identity, response.Code, wantKernel, response.Body)
			}
			if !wantKernel && !strings.Contains(response.Body.String(), "Node resolution failed") {
				t.Fatalf("expected non-booting script, got %s", response.Body)
			}
		}
	}
	syncToState := func(c *bootscript.FlexibleBootScriptController, state string) v1.Node {
		t.Helper()
		workerCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		stopped := make(chan struct{})
		defer func() {
			cancel()
			<-stopped
		}()
		go func() {
			defer close(stopped)
			c.StartBackgroundSync(workerCtx)
		}()
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for {
			nodes, err := internal.GetNodes(ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, node := range nodes {
				if node.Spec.XName == managedName && node.Metadata.Annotations[nodeinventory.StateAnnotation] == state {
					return node
				}
			}
			select {
			case <-ticker.C:
			case <-workerCtx.Done():
				t.Fatalf("sync did not reach %s state, got %+v", state, nodes)
			}
		}
	}
	created := syncToState(controller, nodeinventory.Present)
	if created.Metadata.Annotations[nodeinventory.SourceAnnotation] != cfg.SourceID {
		t.Fatalf("node has unexpected source annotation: %+v", created.Metadata.Annotations)
	}
	if _, err := internal.UpdateNode(ctx, created.Metadata.UID, client.UpdateNodeRequest{
		Spec: created.Spec, Annotations: map[string]string{"operator": "retained"},
	}); err != nil {
		t.Fatal(err)
	}
	err = internal.UpdateNodeFromSnapshot(ctx, &created, client.UpdateNodeRequest{
		Spec: created.Spec, Annotations: map[string]string{nodeinventory.StateAnnotation: nodeinventory.Absent},
	})
	if err == nil || !strings.Contains(err.Error(), "412") {
		t.Fatalf("concurrent node change must reject a stale retirement update, got %v", err)
	}
	assertBoot(router, "mac="+managedMAC, true)

	// The same inventory is now served at a different endpoint.
	moved := httptest.NewServer(smd.Config.Handler)
	t.Cleanup(moved.Close)
	cfg.HSMConfig.BaseURL = moved.URL
	controller, router = newController()
	assertBoot(router, "mac="+managedMAC, true)

	// A failed, malformed or paginated inventory cannot withdraw any node.
	service, err := hsm.NewIntegrationService(cfg, *internal, logger)
	if err != nil {
		t.Fatal(err)
	}
	populated.Store(false)
	for _, response := range []int32{1, 2, 3, 4} {
		invalidInventory.Store(response)
		if err := service.SyncNodesFromHSM(ctx); err == nil {
			t.Fatalf("incomplete inventory %d was accepted", response)
		}
		assertBoot(router, "mac="+managedMAC, true)
	}
	invalidInventory.Store(0)
	withdrawn := syncToState(controller, nodeinventory.Absent)
	if withdrawn.Metadata.UID != created.Metadata.UID || withdrawn.Metadata.Annotations["operator"] != "retained" {
		t.Fatalf("withdrawal changed identity or operator annotations: %+v", withdrawn.Metadata)
	}
	for _, identity := range []string{"mac=" + managedMAC, "host=" + managedName, "nid=1"} {
		assertBoot(router, identity, false)
	}
	assertBoot(router, "mac="+existingMAC, true)
	retained, err := internal.GetNode(ctx, existing.Metadata.UID)
	if err != nil || retained.Metadata.Annotations[nodeinventory.SourceAnnotation] != "" {
		t.Fatalf("existing record was removed or adopted: %v, %v", retained, err)
	}

	// Adopt a previously stored record after SMD has already removed it.
	cfg.AdoptNodeUIDs = []string{existing.Metadata.UID, foreign.Metadata.UID}
	service, err = hsm.NewIntegrationService(cfg, *internal, logger)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.SyncNodesFromHSM(ctx); err != nil {
		t.Fatal(err)
	}
	adopted, err := internal.GetNode(ctx, existing.Metadata.UID)
	if err != nil || adopted.Metadata.Annotations[nodeinventory.SourceAnnotation] != cfg.SourceID || !nodeinventory.Withdrawn(adopted) {
		t.Fatalf("explicitly adopted record was not withdrawn: %v, %v", adopted, err)
	}
	unchanged, err := internal.GetNode(ctx, foreign.Metadata.UID)
	if err != nil || unchanged.Metadata.Annotations[nodeinventory.SourceAnnotation] != "site-b-smd" || nodeinventory.Withdrawn(unchanged) {
		t.Fatalf("another inventory's record was changed: %v, %v", unchanged, err)
	}
	cfg.AdoptNodeUIDs = nil

	// Open the same persistent store with a new controller and empty cache.
	if err := storage.InitFileBackend(dataDir); err != nil {
		t.Fatal(err)
	}
	restarted, restartedRouter := newController()
	assertBoot(restartedRouter, "mac="+managedMAC, false)
	assertBoot(restartedRouter, "mac="+existingMAC, false)
	assertBoot(restartedRouter, "mac="+foreignMAC, true)
	populated.Store(true)
	reactivated := syncToState(restarted, nodeinventory.Present)
	if reactivated.Metadata.UID != created.Metadata.UID {
		t.Fatalf("reactivation changed the node UID %q", reactivated.Metadata.UID)
	}
	assertBoot(restartedRouter, "mac="+managedMAC, true)
}

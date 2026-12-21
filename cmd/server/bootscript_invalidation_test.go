// SPDX-FileCopyrightText: © 2026 OpenCHAMI a Series of LF Projects, LLC
//
// SPDX-License-Identifier: MIT

package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// A boot configuration edit made through the API is served by the very next
// boot script, not once a cached script or node snapshot expires.
func TestAnAPIEditIsServedByTheNextBootScript(t *testing.T) {
	router := newServerRouterForTest(t, false, "")

	const mac = "aa:bb:cc:dd:ee:01"
	if r := requestForTest(router, http.MethodPost, "/bootparameters",
		`{"macs":["`+mac+`"],"kernel":"https://example.com/vmlinuz-v1"}`, ""); r.Code != http.StatusCreated {
		t.Fatalf("POST /bootparameters returned HTTP %d: %s", r.Code, r.Body)
	}
	if r := requestForTest(router, http.MethodPost, "/nodes",
		`{"spec":{"xname":"x0c0s0b0n0","bootMac":"`+mac+`"}}`, ""); r.Code != http.StatusCreated {
		t.Fatalf("POST /nodes returned HTTP %d: %s", r.Code, r.Body)
	}
	script := func() string {
		t.Helper()
		r := requestForTest(router, http.MethodGet, "/bootscript?mac="+mac, "", "")
		if r.Code != http.StatusOK {
			t.Fatalf("GET /bootscript returned HTTP %d: %s", r.Code, r.Body)
		}
		return r.Body.String()
	}
	if s := script(); !strings.Contains(s, "https://example.com/vmlinuz-v1") {
		t.Fatalf("first script: %s", s)
	}

	listed := requestForTest(router, http.MethodGet, "/bootconfigurations", "", "")
	var configs []BootConfigurationResponse
	if err := json.Unmarshal(listed.Body.Bytes(), &configs); err != nil || len(configs) != 1 {
		t.Fatalf("GET /bootconfigurations: %v %s", err, listed.Body)
	}
	config := configs[0]
	config.Spec.Kernel = "https://example.com/vmlinuz-v2"
	body, err := json.Marshal(map[string]any{"spec": config.Spec})
	if err != nil {
		t.Fatal(err)
	}
	if r := requestForTest(router, http.MethodPut, "/bootconfigurations/"+config.Metadata.UID, string(body), ""); r.Code != http.StatusOK {
		t.Fatalf("PUT /bootconfigurations returned HTTP %d: %s", r.Code, r.Body)
	}
	if s := script(); !strings.Contains(s, "https://example.com/vmlinuz-v2") {
		t.Fatalf("the edited kernel was not served by the next script: %s", s)
	}
}

// A node created through the API is found by a boot script requested right
// after, even though a script for another node has just loaded the snapshot.
func TestANodeCreatedThroughTheAPIIsFoundAtOnce(t *testing.T) {
	router := newServerRouterForTest(t, false, "")

	const first, second = "aa:bb:cc:dd:ee:01", "aa:bb:cc:dd:ee:02"
	if r := requestForTest(router, http.MethodPost, "/bootparameters",
		`{"macs":["`+first+`","`+second+`"],"kernel":"https://example.com/vmlinuz"}`, ""); r.Code != http.StatusCreated {
		t.Fatalf("POST /bootparameters returned HTTP %d: %s", r.Code, r.Body)
	}
	if r := requestForTest(router, http.MethodPost, "/nodes",
		`{"spec":{"xname":"x0c0s0b0n0","bootMac":"`+first+`"}}`, ""); r.Code != http.StatusCreated {
		t.Fatalf("POST /nodes returned HTTP %d: %s", r.Code, r.Body)
	}
	if r := requestForTest(router, http.MethodGet, "/bootscript?mac="+first, "", ""); !strings.Contains(r.Body.String(), "https://example.com/vmlinuz") {
		t.Fatalf("first node's script: %s", r.Body)
	}

	if r := requestForTest(router, http.MethodPost, "/nodes",
		`{"spec":{"xname":"x0c0s1b0n0","bootMac":"`+second+`"}}`, ""); r.Code != http.StatusCreated {
		t.Fatalf("POST /nodes returned HTTP %d: %s", r.Code, r.Body)
	}
	if r := requestForTest(router, http.MethodGet, "/bootscript?mac="+second, "", ""); !strings.Contains(r.Body.String(), "https://example.com/vmlinuz") {
		t.Fatalf("a node created through the API was not found by the next boot script: %s", r.Body)
	}
}

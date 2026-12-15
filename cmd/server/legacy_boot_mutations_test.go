// SPDX-FileCopyrightText: © 2026 OpenCHAMI a Series of LF Projects, LLC
//
// SPDX-License-Identifier: MIT

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"testing"

	"github.com/openchami/tokensmith/pkg/authz"
	"github.com/openchami/tokensmith/pkg/authz/engine"

	apiv1 "github.com/openchami/boot-service/apis/boot.openchami.io/v1"
)

func TestLegacyBootParameterMutationWithBSSRequest(t *testing.T) {
	issuer := newTestIssuer(t)
	router := newServerRouterForTest(t, true, issuer.jwksURL)
	token := issuer.valid(t)
	const legacyPath = "/boot/v1/bootparameters"

	// The ochami v0.11.0 wire format sends a BSS BootParams object, with
	// integer NIDs and a cloud-init object even on commands that omit it.
	const patch = `{"nids":[77],"kernel":"https://example.com/next","cloud-init":{"meta-data":null,"user-data":null}}`
	const deletion = `{"macs":["AA:BB:CC:DD:EE:FF"],"cloud-init":{"meta-data":null,"user-data":null}}`
	for _, tc := range []struct{ method, body string }{{http.MethodPatch, patch}, {http.MethodDelete, deletion}} {
		if response := requestForTest(router, tc.method, legacyPath, tc.body, ""); response.Code != http.StatusUnauthorized {
			t.Fatalf("%s without token returned %d, want 401: %s", tc.method, response.Code, response.Body)
		}
	}

	seed := func(name, spec string) apiv1.BootConfiguration {
		t.Helper()
		response := requestForTest(router, http.MethodPost, "/bootconfigurations", `{"metadata":{"name":"`+name+`"},"spec":`+spec+`}`, token)
		if response.Code != http.StatusCreated {
			t.Fatalf("create %s: %d %s", name, response.Code, response.Body)
		}
		var config apiv1.BootConfiguration
		if err := json.Unmarshal(response.Body.Bytes(), &config); err != nil {
			t.Fatal(err)
		}
		return config
	}
	target := seed("target", `{
		"hosts":["x0c0s0b0n0"],"macs":["aa:bb:cc:dd:ee:ff"],"nids":[77],"groups":["compute"],
		"profile":"debug","priority":20,"kernel":"https://example.com/old",
		"initrd":"https://example.com/initrd","params":"console=ttyS0"
	}`)
	unrelated := seed("unrelated", `{"nids":[78],"kernel":"https://example.com/unrelated"}`)
	queryTarget := seed("query-target", `{"nids":[79],"kernel":"https://example.com/query"}`)

	for _, tc := range []struct {
		body string
		code int
	}{
		{`{"nids":[77]}`, http.StatusBadRequest},
		{`{"nids":[77.5],"kernel":"https://example.com/next"}`, http.StatusBadRequest},
		{`{"nids":[999],"kernel":"https://example.com/next"}`, http.StatusNotFound},
		{patch, http.StatusOK},
	} {
		if response := requestForTest(router, http.MethodPatch, legacyPath, tc.body, token); response.Code != tc.code {
			t.Fatalf("PATCH %s returned %d, want %d: %s", tc.body, response.Code, tc.code, response.Body)
		}
	}

	assertConfig := func(want apiv1.BootConfiguration, status int) {
		t.Helper()
		response := requestForTest(router, http.MethodGet, "/bootconfigurations/"+want.Metadata.UID, "", token)
		if response.Code != status {
			t.Fatalf("GET %s returned %d, want %d: %s", want.Metadata.Name, response.Code, status, response.Body)
		}
		if status == http.StatusOK {
			var got apiv1.BootConfiguration
			if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got.Spec, want.Spec) {
				t.Fatalf("%s spec: got %+v, want %+v", want.Metadata.Name, got.Spec, want.Spec)
			}
		}
	}
	target.Spec.Kernel = "https://example.com/next"
	assertConfig(target, http.StatusOK)
	assertConfig(unrelated, http.StatusOK)

	for _, tc := range []struct {
		path, body string
		code       int
	}{
		{legacyPath, `{"kernel":"https://example.com/next"}`, http.StatusBadRequest},
		{legacyPath, `{"macs":[""]}`, http.StatusBadRequest},
		{legacyPath, `{"nids":[999]}`, http.StatusNotFound},
		{legacyPath + "?nid=79", `{"nids":[78]}`, http.StatusOK},
		{legacyPath, deletion, http.StatusOK},
		{legacyPath, `{"nids":[78]}`, http.StatusOK},
	} {
		response := requestForTest(router, http.MethodDelete, tc.path, tc.body, token)
		if response.Code != tc.code {
			t.Fatalf("DELETE %s %s returned %d, want %d: %s", tc.path, tc.body, response.Code, tc.code, response.Body)
		}
	}
	assertConfig(queryTarget, http.StatusNotFound)
	assertConfig(target, http.StatusNotFound)
	assertConfig(unrelated, http.StatusNotFound)
}

func TestLegacyBootParameterWritesAcceptNumericNIDs(t *testing.T) {
	issuer := newTestIssuer(t)
	router := newServerRouterForTest(t, true, issuer.jwksURL)
	token := issuer.valid(t)
	const legacyPath = "/boot/v1/bootparameters"

	for _, tc := range []struct {
		name, selector string
		wantNIDs       []string
	}{
		{name: "numeric NID", selector: `"nids":[77]`, wantNIDs: []string{"77"}},
		{name: "string NID", selector: `"nids":["78"]`, wantNIDs: []string{"78"}},
		{name: "zero-padded string NID", selector: `"nids":["00079"]`, wantNIDs: []string{"79"}},
		{name: "host and MAC", selector: `"hosts":["x0c0s0b0n0"],"macs":["aa:bb:cc:dd:ee:ff"]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			created := requestForTest(router, http.MethodPost, legacyPath,
				`{`+tc.selector+`,"kernel":"https://example.com/old"}`, token)
			if created.Code != http.StatusCreated {
				t.Fatalf("POST returned %d, want %d: %s", created.Code, http.StatusCreated, created.Body)
			}
			assertLegacyWriteResponse(t, created.Body.Bytes(), "https://example.com/old", tc.wantNIDs)

			updated := requestForTest(router, http.MethodPut, legacyPath,
				`{`+tc.selector+`,"kernel":"https://example.com/new"}`, token)
			if updated.Code != http.StatusOK {
				t.Fatalf("PUT returned %d, want %d: %s", updated.Code, http.StatusOK, updated.Body)
			}
			assertLegacyWriteResponse(t, updated.Body.Bytes(), "https://example.com/new", tc.wantNIDs)
		})
	}
}

func assertLegacyWriteResponse(t *testing.T, body []byte, wantKernel string, wantNIDs []string) {
	t.Helper()
	var response struct {
		BootParameters []struct {
			Kernel string   `json:"kernel"`
			NIDs   []string `json:"nids"`
		} `json:"boot-parameters"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		t.Fatal(err)
	}
	if len(response.BootParameters) != 1 {
		t.Fatalf("got %d boot parameters, want 1", len(response.BootParameters))
	}
	parameter := response.BootParameters[0]
	if parameter.Kernel != wantKernel {
		t.Errorf("kernel = %q, want %q", parameter.Kernel, wantKernel)
	}
	if !reflect.DeepEqual(parameter.NIDs, wantNIDs) {
		t.Errorf("NIDs = %v, want %v", parameter.NIDs, wantNIDs)
	}
}

func TestLegacyBootParameterPatchPolicy(t *testing.T) {
	authorizer, err := engine.NewBuilder().
		WithModelPath("../../authz/model.conf").
		WithPolicyPath("../../authz/policy.csv").
		WithGroupingPath("../../authz/grouping.csv").
		Build()
	if err != nil {
		t.Fatal(err)
	}
	for role, want := range map[string]authz.Decision{
		"viewer": authz.DecisionDeny, "editor": authz.DecisionAllow, "admin": authz.DecisionAllow,
	} {
		principal := authz.Principal{ID: "operator", Roles: []string{role}}
		got, result := authorizer.Authorize(context.Background(), principal, "/boot/v1/bootparameters", http.MethodPatch)
		if got != want {
			t.Errorf("PATCH as %s: got %v, want %v: %+v", role, got, want, result)
		}
	}
}

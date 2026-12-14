// SPDX-FileCopyrightText: © 2026 OpenCHAMI a Series of LF Projects, LLC
//
// SPDX-License-Identifier: MIT

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/viper"
)

func TestSpecGuardValidatesCreateAndUpdateBeforeSending(t *testing.T) {
	for _, tc := range []struct {
		cmd       *cobra.Command
		path      string
		payload   string
		wantField string
	}{
		{bmcCreateCmd, "/bmcs", `{"metadata":{"name":"test"},"spec":{"xname":"x1000c0s0b0"}}`, "xname"},
		{bmcUpdateCmd, "/bmcs/test", `{"spec":{"xname":"x1000c0s0b0"}}`, "xname"},
		{nodeCreateCmd, "/nodes", `{"metadata":{"name":"test"},"spec":{"xname":"x1000c0s0b0n0"}}`, "xname"},
		{nodeUpdateCmd, "/nodes/test", `{"spec":{"xname":"x1000c0s0b0n0"}}`, "xname"},
		{bootconfigurationCreateCmd, "/bootconfigurations", `{"metadata":{"name":"test"},"spec":{"kernel":"https://boot.example/kernel"}}`, "kernel"},
		{bootconfigurationUpdateCmd, "/bootconfigurations/test", `{"spec":{"kernel":"https://boot.example/kernel"}}`, "kernel"},
	} {
		t.Run(tc.cmd.CommandPath(), func(t *testing.T) {
			var requests atomic.Int32
			method, responseCode := http.MethodPost, http.StatusCreated
			var args []string
			if tc.cmd.Name() == "update" {
				method, responseCode = http.MethodPut, http.StatusOK
				args = []string{"test"}
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.URL.Path != tc.path || r.Method != method {
					t.Errorf("request = %s %s, want %s %s", r.Method, r.URL.Path, method, tc.path)
				}
				var payload struct {
					Spec map[string]json.RawMessage `json:"spec"`
				}
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || len(payload.Spec[tc.wantField]) == 0 {
					t.Errorf("did not send %s spec field: %v (%v)", tc.wantField, payload.Spec, err)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(responseCode)
				_, _ = w.Write([]byte(`{}`))
			}))
			t.Cleanup(server.Close)
			oldURL := viper.GetString("server")
			viper.Set("server", server.URL)
			t.Cleanup(func() { viper.Set("server", oldURL) })

			flag := tc.cmd.Flags().Lookup("spec")
			run := func(input string, viaFlag bool) error {
				t.Helper()
				flag.Changed = viaFlag
				if viaFlag {
					if err := flag.Value.Set(input); err != nil {
						t.Fatal(err)
					}
				} else {
					tc.cmd.SetIn(strings.NewReader(input))
				}
				t.Cleanup(func() {
					_ = flag.Value.Set("")
					flag.Changed = false
					tc.cmd.SetIn(nil)
				})
				return tc.cmd.RunE(tc.cmd, args)
			}

			for _, viaFlag := range []bool{false, true} {
				for _, input := range []string{
					"", `{"xname":"test"}`, `{"metadata":{"name":"test"}}`,
					`{"spec":null}`, `{"spec":{}}`, `{"spec":[]}`, `{"spec":{"misspelled":true}}`,
					tc.payload + ` {}`,
				} {
					if err := run(input, viaFlag); err == nil {
						t.Errorf("accepted invalid request %q with flag=%t", input, viaFlag)
					}
				}
			}
			if got := requests.Load(); got != 0 {
				t.Fatalf("invalid command sent %d requests", got)
			}
			for _, viaFlag := range []bool{false, true} {
				if err := run(tc.payload, viaFlag); err != nil {
					t.Fatalf("valid request, flag=%t: %v", viaFlag, err)
				}
			}
			if got := requests.Load(); got != 2 {
				t.Fatalf("expected one request per valid invocation, got %d", got)
			}
		})
	}
}

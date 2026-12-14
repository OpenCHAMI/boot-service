// SPDX-FileCopyrightText: © 2026 OpenCHAMI a Series of LF Projects, LLC
//
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/openchami/boot-service/pkg/client"
	"github.com/spf13/cobra"
)

func init() {
	addSpecGuard[client.CreateBMCRequest](bmcCreateCmd, "", `{"metadata":{"name":"bmc0"},"spec":{"xname":"x1000c0s0b0"}}`)
	addSpecGuard[client.UpdateBMCRequest](bmcUpdateCmd, " <uid>", `{"spec":{"xname":"x1000c0s0b0","description":"updated"}}`)
	addSpecGuard[client.CreateNodeRequest](nodeCreateCmd, "", `{"metadata":{"name":"node0"},"spec":{"xname":"x1000c0s0b0n0","nid":1000}}`)
	addSpecGuard[client.UpdateNodeRequest](nodeUpdateCmd, " <uid>", `{"spec":{"xname":"x1000c0s0b0n0","nid":1000}}`)
	addSpecGuard[client.CreateBootConfigurationRequest](bootconfigurationCreateCmd, "", `{"metadata":{"name":"default"},"spec":{"kernel":"https://boot.example/kernel"}}`)
	addSpecGuard[client.UpdateBootConfigurationRequest](bootconfigurationUpdateCmd, " <uid>", `{"spec":{"kernel":"https://boot.example/kernel"}}`)
}

// addSpecGuard validates CLI input before the generated command sends it.
// Keep the generated command responsible for HTTP, flags, and output.
func addSpecGuard[T any](cmd *cobra.Command, args, example string) {
	action := cmd.CommandPath() + args
	cmd.Long = fmt.Sprintf("%s. Supply a JSON request with a nonempty spec object using --spec or stdin. "+
		"Update replaces the full spec. Use patch for changes to individual fields.\n\n"+
		"Examples:\n  %s --spec '%s'\n  printf '%%s\\n' '%s' | %s", cmd.Short, action, example, example, action)
	flag := cmd.Flags().Lookup("spec")
	flag.Usage = "JSON request containing a nonempty spec object"

	run := cmd.RunE
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		original := flag.Value.String()
		input := cmd.InOrStdin()
		if flag.Changed {
			input = strings.NewReader(original)
		}
		request, err := readSpecRequest[T](input)
		if err != nil {
			return err
		}
		if err := flag.Value.Set(string(request)); err != nil {
			return err
		}
		defer func() { _ = flag.Value.Set(original) }()
		return run(cmd, args)
	}
}

func readSpecRequest[T any](input io.Reader) (json.RawMessage, error) {
	decoder := json.NewDecoder(input)
	var request json.RawMessage
	if err := decoder.Decode(&request); err != nil {
		return nil, fmt.Errorf("read spec request JSON: %w", err)
	}
	if err := decoder.Decode(new(json.RawMessage)); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("provide exactly one JSON request")
	}

	var envelope struct {
		Spec map[string]json.RawMessage `json:"spec"`
	}
	if err := json.Unmarshal(request, &envelope); err != nil {
		return nil, fmt.Errorf("provide a JSON request with a spec object: %w", err)
	}
	if len(envelope.Spec) == 0 {
		return nil, fmt.Errorf("provide a nonempty spec object in the JSON request")
	}

	strict := json.NewDecoder(bytes.NewReader(request))
	strict.DisallowUnknownFields()
	var typed T
	if err := strict.Decode(&typed); err != nil {
		return nil, fmt.Errorf("invalid spec request: %w", err)
	}
	return request, nil
}

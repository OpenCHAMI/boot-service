// SPDX-FileCopyrightText: © 2026 OpenCHAMI a Series of LF Projects, LLC
//
// SPDX-License-Identifier: MIT

package boot

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"

	apiv1 "github.com/openchami/boot-service/apis/boot.openchami.io/v1"
)

type legacyBootPatch struct {
	Kernel string `json:"kernel,omitempty"`
	Initrd string `json:"initrd,omitempty"`
	Params string `json:"params,omitempty"`
}

type legacyBootMutation struct {
	Hosts []string      `json:"hosts"`
	MACs  []string      `json:"macs"`
	NIDs  []json.Number `json:"nids"`
	legacyBootPatch
}

type legacyNID string

func (nid *legacyNID) UnmarshalJSON(data []byte) error {
	var stringValue string
	if err := json.Unmarshal(data, &stringValue); err == nil {
		*nid = legacyNID(stringValue)
		return nil
	}

	var numberValue json.Number
	if err := json.Unmarshal(data, &numberValue); err != nil {
		return err
	}
	*nid = legacyNID(numberValue)
	return nil
}

type legacyBootParametersRequest struct {
	Hosts     []string        `json:"hosts,omitempty"`
	MACs      []string        `json:"macs,omitempty"`
	NIDs      []legacyNID     `json:"nids,omitempty"`
	Params    string          `json:"params,omitempty"`
	Kernel    string          `json:"kernel,omitempty"`
	Initrd    string          `json:"initrd,omitempty"`
	CloudInit CloudInitConfig `json:"cloud-init,omitempty"`
}

// decodeLegacyBootParametersRequest accepts ochami's numeric NIDs while
// preserving the string NIDs used by the legacy boot parameter representation.
func decodeLegacyBootParametersRequest(body io.Reader) (BootParametersRequest, error) {
	var request legacyBootParametersRequest
	decoder := json.NewDecoder(body)
	if err := decoder.Decode(&request); err != nil {
		return BootParametersRequest{}, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return BootParametersRequest{}, fmt.Errorf("expected a single JSON object")
	}

	nids := make([]string, 0, len(request.NIDs))
	for _, value := range request.NIDs {
		if _, err := strconv.ParseInt(string(value), 10, 32); err != nil {
			return BootParametersRequest{}, fmt.Errorf("invalid NID %q", value)
		}
		nids = append(nids, string(value))
	}

	return BootParametersRequest{
		Hosts:     request.Hosts,
		Macs:      request.MACs,
		Nids:      nids,
		Params:    request.Params,
		Kernel:    request.Kernel,
		Initrd:    request.Initrd,
		CloudInit: request.CloudInit,
	}, nil
}

// decodeLegacyBootMutation accepts ochami's numeric NIDs and the numeric
// strings used in boot-service's legacy boot parameter representation.
func decodeLegacyBootMutation(body io.Reader) (legacyBootMutation, []int32, error) {
	var request legacyBootMutation
	decoder := json.NewDecoder(body)
	if err := decoder.Decode(&request); err != nil {
		return request, nil, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return request, nil, fmt.Errorf("expected a single JSON object")
	}

	if len(request.Hosts) == 0 && len(request.MACs) == 0 && len(request.NIDs) == 0 {
		return request, nil, fmt.Errorf("at least one host, MAC, or NID must be provided")
	}
	for _, identifiers := range [][]string{request.Hosts, request.MACs} {
		for _, identifier := range identifiers {
			if strings.TrimSpace(identifier) == "" {
				return request, nil, fmt.Errorf("host and MAC selectors must not be empty")
			}
		}
	}
	nids := make([]int32, 0, len(request.NIDs))
	for _, value := range request.NIDs {
		nid, err := strconv.ParseInt(value.String(), 10, 32)
		if err != nil {
			return request, nil, fmt.Errorf("invalid NID %q", value)
		}
		nids = append(nids, int32(nid))
	}
	return request, nids, nil
}

func (request legacyBootMutation) matches(spec apiv1.BootConfigurationSpec, nids []int32) bool {
	for _, host := range request.Hosts {
		if slices.Contains(spec.Hosts, host) || slices.Contains(spec.Groups, host) {
			return true
		}
	}
	for _, mac := range request.MACs {
		if slices.ContainsFunc(spec.MACs, func(candidate string) bool { return strings.EqualFold(candidate, mac) }) {
			return true
		}
	}
	for _, nid := range nids {
		if slices.Contains(spec.NIDs, nid) {
			return true
		}
	}
	return false
}

func (h *Handler) patchLegacyBootParameters(w http.ResponseWriter, r *http.Request) {
	request, nids, err := decodeLegacyBootMutation(r.Body)
	if err != nil {
		h.writeError(w, http.StatusBadRequest, "Invalid request format", err.Error())
		return
	}
	if request.legacyBootPatch == (legacyBootPatch{}) {
		h.writeError(w, http.StatusBadRequest, "Missing boot parameters", "At least one of kernel, initrd, or params must be provided")
		return
	}
	patch, err := json.Marshal(request.legacyBootPatch)
	if err != nil {
		h.writeError(w, http.StatusInternalServerError, "Failed to build boot parameters patch", err.Error())
		return
	}

	ctx := r.Context()
	configs, err := h.client.GetBootConfigurations(ctx)
	if err != nil {
		h.writeError(w, http.StatusInternalServerError, "Failed to retrieve boot parameters", err.Error())
		return
	}
	var updated []BootParameters
	for _, config := range configs {
		if !request.matches(config.Spec, nids) {
			continue
		}
		current, err := h.client.PatchBootConfiguration(ctx, config.Metadata.UID, patch, "application/merge-patch+json")
		if err != nil {
			h.writeError(w, http.StatusInternalServerError, "Failed to patch boot parameters", err.Error())
			return
		}
		updated = append(updated, ConvertBootConfigurationToLegacy(current))
	}
	if len(updated) == 0 {
		h.writeError(w, http.StatusNotFound, "No matching boot parameters found", "")
		return
	}
	h.writeJSON(w, http.StatusOK, BootParametersResponse{BootParameters: updated})
}

func (h *Handler) deleteLegacyBootParameters(w http.ResponseWriter, r *http.Request) {
	// A query selector takes precedence and preserves the existing DELETE
	// contract. The ochami client sends selectors only in the body.
	if len(bootParameterQueryIdentifiers(r)) > 0 || r.Body == http.NoBody {
		h.DeleteBootParameters(w, r)
		return
	}

	request, nids, err := decodeLegacyBootMutation(r.Body)
	if err != nil {
		h.writeError(w, http.StatusBadRequest, "Invalid request format", err.Error())
		return
	}
	h.deleteMatchingBootParameters(w, r, func(config apiv1.BootConfiguration) bool {
		return request.matches(config.Spec, nids)
	})
}

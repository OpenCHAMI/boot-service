// Copyright © 2025 OpenCHAMI a Series of LF Projects, LLC
//
// SPDX-License-Identifier: MIT

// Package boot provides boot API handlers for both modern and legacy,
// BSS-compatible endpoints
package boot

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	apiv1 "github.com/openchami/boot-service/apis/boot.openchami.io/v1"
	"github.com/openchami/boot-service/pkg/client"
	"github.com/openchami/boot-service/pkg/controllers/bootscript"
)

// BootController interface for boot script generation
type BootController interface {
	GenerateBootScript(ctx context.Context, identifier string, profile string) (string, error)
}

// Handler handles boot API requests for both modern and legacy endpoints
type Handler struct {
	client     client.Client
	controller BootController
	logger     *log.Logger
	buildInfo  BuildInfo
}

// NewHandler creates a new boot API handler with standard controller
func NewHandler(c client.Client, logger *log.Logger, options ...HandlerOption) *Handler {
	controller := bootscript.NewBootScriptController(c, logger)
	return NewHandlerWithController(c, controller, logger, options...)
}

// NewHandlerWithController creates a new boot API handler with a custom controller
func NewHandlerWithController(c client.Client, controller BootController, logger *log.Logger, options ...HandlerOption) *Handler {
	handler := &Handler{
		client:     c,
		controller: controller,
		logger:     logger,
		buildInfo:  BuildInfo{Version: "dev"},
	}
	for _, option := range options {
		option(handler)
	}
	return handler
}

// RegisterModernRoutes registers every modern boot API route at root paths on r.
// Use the public and protected variants to apply different middleware to each.
func (h *Handler) RegisterModernRoutes(r chi.Router) {
	h.RegisterModernPublicRoutes(r)
	h.RegisterModernProtectedRoutes(r)
}

// RegisterModernPublicRoutes registers the modern routes that must not require
// authentication. Nodes request boot scripts from firmware, before they can
// hold a token. Public service status is registered by the generated routes.
func (h *Handler) RegisterModernPublicRoutes(r chi.Router) {
	r.Get("/bootscript", h.GetBootScript)
	r.Get("/service/version", h.GetServiceVersion)
}

// RegisterModernProtectedRoutes registers the modern routes that read or change
// boot configuration. They expose the same data as /bootconfigurations and must
// receive the same protection, or they would bypass it.
func (h *Handler) RegisterModernProtectedRoutes(r chi.Router) {
	const path = "/bootparameters"
	registerBootParameterRoutes(r, h, path)
	r.Delete(path, h.DeleteBootParameters)
}

// RegisterLegacyRoutes registers every legacy BSS API route at /boot/v1 on r.
// These are ONLY available when enable_legacy_api: true
func (h *Handler) RegisterLegacyRoutes(r chi.Router) {
	h.RegisterLegacyPublicRoutes(r)
	h.RegisterLegacyProtectedRoutes(r)
}

// RegisterLegacyPublicRoutes is the /boot/v1 counterpart of
// RegisterModernPublicRoutes.
func (h *Handler) RegisterLegacyPublicRoutes(r chi.Router) {
	r.Get("/boot/v1/bootscript", h.GetBootScript)
	r.Get("/boot/v1/service/status", h.GetServiceStatus)
	r.Get("/boot/v1/service/version", h.GetServiceVersion)
}

// RegisterLegacyProtectedRoutes is the /boot/v1 counterpart of
// RegisterModernProtectedRoutes.
func (h *Handler) RegisterLegacyProtectedRoutes(r chi.Router) {
	const path = "/boot/v1/bootparameters"
	registerBootParameterRoutes(r, h, path)
	r.Patch(path, h.patchLegacyBootParameters)
	r.Delete(path, h.deleteLegacyBootParameters)
}

// registerBootParameterRoutes uses flat patterns rather than a chi subrouter:
// /boot/v1 is split across router groups, which chi cannot mount twice, and
// middleware in a group sees the complete route pattern that AuthZ policies name.
func registerBootParameterRoutes(r chi.Router, h *Handler, path string) {
	r.Get(path, h.GetBootParameters)
	r.Post(path, h.CreateBootParameters)
	r.Put(path, h.UpdateBootParameters)
}

// GetBootParameters handles GET /bootparameters and GET /boot/v1/bootparameters
func (h *Handler) GetBootParameters(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	// Parse query parameters for filtering
	host := r.URL.Query().Get("host")
	mac := r.URL.Query().Get("mac")
	nid := r.URL.Query().Get("nid")
	name := r.URL.Query().Get("name")

	// Get all boot configurations
	configs, err := h.client.GetBootConfigurations(ctx)
	if err != nil {
		h.writeError(w, http.StatusInternalServerError, "Failed to retrieve boot parameters", err.Error())
		return
	}

	// Filter configurations based on query parameters
	var filteredConfigs []apiv1.BootConfiguration
	if host != "" || mac != "" || nid != "" || name != "" {
		identifiers := ParseNodeIdentifiersFromQuery(host, mac, nid, name)
		filteredConfigs = h.filterConfigurationsByIdentifiers(configs, identifiers)
	} else {
		filteredConfigs = configs
	}

	// Convert to legacy format
	var legacyParams []BootParameters
	for _, config := range filteredConfigs {
		legacyParam := ConvertBootConfigurationToLegacy(&config)
		legacyParams = append(legacyParams, legacyParam)
	}

	response := BootParametersResponse{
		BootParameters: legacyParams,
	}

	h.writeJSON(w, http.StatusOK, response)
}

// CreateBootParameters handles POST /bootparameters and POST /boot/v1/bootparameters
func (h *Handler) CreateBootParameters(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	var req BootParametersRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.writeError(w, http.StatusBadRequest, "Invalid request format", err.Error())
		return
	}

	// Generate a name for the configuration
	name := h.generateConfigName(req)

	// Convert to modern BootConfiguration
	config := ConvertLegacyRequestToBootConfiguration(req)
	config.Metadata.Name = name

	// Create the configuration
	createReq := client.CreateBootConfigurationRequest{
		Spec: config.Spec,
	}
	createReq.Metadata.Name = name

	createdConfig, err := h.client.CreateBootConfiguration(ctx, createReq)
	if err != nil {
		h.writeError(w, http.StatusInternalServerError, "Failed to create boot parameters", err.Error())
		return
	}

	// Convert back to legacy format and return
	legacyParam := ConvertBootConfigurationToLegacy(createdConfig)
	response := BootParametersResponse{
		BootParameters: []BootParameters{legacyParam},
	}

	h.writeJSON(w, http.StatusCreated, response)
}

// UpdateBootParameters handles PUT /bootparameters and PUT /boot/v1/bootparameters
func (h *Handler) UpdateBootParameters(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	var req BootParametersRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.writeError(w, http.StatusBadRequest, "Invalid request format", err.Error())
		return
	}

	// For update, we need to find existing configurations that match the identifiers
	// This is a simplified implementation - in a real scenario, you might want more sophisticated matching
	configs, err := h.client.GetBootConfigurations(ctx)
	if err != nil {
		h.writeError(w, http.StatusInternalServerError, "Failed to retrieve existing configurations", err.Error())
		return
	}

	// Find configurations that match any of the provided identifiers
	identifiers := append(req.Hosts, req.Macs...)
	identifiers = append(identifiers, req.Nids...)

	matchingConfigs := h.filterConfigurationsByIdentifiers(configs, identifiers)

	if len(matchingConfigs) == 0 {
		h.writeError(w, http.StatusNotFound, "No matching boot parameters found", "")
		return
	}

	// Update the first matching configuration (simplified approach)
	configToUpdate := matchingConfigs[0]
	updateReq := client.UpdateBootConfigurationRequest{
		Spec: apiv1.BootConfigurationSpec{
			Hosts:    req.Hosts,
			MACs:     req.Macs,
			Groups:   configToUpdate.Spec.Groups, // Preserve existing groups
			Kernel:   req.Kernel,
			Initrd:   req.Initrd,
			Params:   req.Params,
			Priority: configToUpdate.Spec.Priority, // Preserve existing priority
		},
	}

	// Convert string NIDs to int32
	for _, nidStr := range req.Nids {
		if nid, err := strconv.Atoi(nidStr); err == nil {
			updateReq.Spec.NIDs = append(updateReq.Spec.NIDs, int32(nid))
		}
	}

	updatedConfig, err := h.client.UpdateBootConfiguration(ctx, configToUpdate.Metadata.UID, updateReq)
	if err != nil {
		h.writeError(w, http.StatusInternalServerError, "Failed to update boot parameters", err.Error())
		return
	}

	// Convert back to legacy format and return
	legacyParam := ConvertBootConfigurationToLegacy(updatedConfig)
	response := BootParametersResponse{
		BootParameters: []BootParameters{legacyParam},
	}

	h.writeJSON(w, http.StatusOK, response)
}

// DeleteBootParameters handles DELETE /bootparameters and DELETE /boot/v1/bootparameters
func (h *Handler) DeleteBootParameters(w http.ResponseWriter, r *http.Request) {
	identifiers := bootParameterQueryIdentifiers(r)
	if len(identifiers) == 0 {
		h.writeError(w, http.StatusBadRequest, "Missing identifier", "At least one identifier (host, mac, nid, or name) must be provided")
		return
	}
	h.deleteMatchingBootParameters(w, r, func(config apiv1.BootConfiguration) bool {
		return h.configMatchesIdentifiers(config, identifiers)
	})
}

func bootParameterQueryIdentifiers(r *http.Request) []string {
	query := r.URL.Query()
	return ParseNodeIdentifiersFromQuery(query.Get("host"), query.Get("mac"), query.Get("nid"), query.Get("name"))
}

func (h *Handler) deleteMatchingBootParameters(w http.ResponseWriter, r *http.Request, matches func(apiv1.BootConfiguration) bool) {
	ctx := r.Context()
	// Get all configurations and filter by identifiers
	configs, err := h.client.GetBootConfigurations(ctx)
	if err != nil {
		h.writeError(w, http.StatusInternalServerError, "Failed to retrieve configurations", err.Error())
		return
	}

	var deletedConfigs []BootParameters
	found := false
	for _, config := range configs {
		if !matches(config) {
			continue
		}
		found = true
		err := h.client.DeleteBootConfiguration(ctx, config.Metadata.UID)
		if err != nil {
			h.logger.Printf("Warning: Failed to delete configuration %s: %v", config.Metadata.UID, err)
			continue
		}
		legacyParam := ConvertBootConfigurationToLegacy(&config)
		deletedConfigs = append(deletedConfigs, legacyParam)
	}
	if !found {
		h.writeError(w, http.StatusNotFound, "No matching boot parameters found", "")
		return
	}

	response := BootParametersResponse{
		BootParameters: deletedConfigs,
	}

	h.writeJSON(w, http.StatusOK, response)
}

// GetBootScript handles GET /bootscript and GET /boot/v1/bootscript
func (h *Handler) GetBootScript(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	// Parse query parameters for node identification
	host := r.URL.Query().Get("host")
	mac := r.URL.Query().Get("mac")
	nid := r.URL.Query().Get("nid")

	// Create boot script request
	req := BootScriptRequest{
		Host:   host,
		Mac:    mac,
		Nid:    nid,
		Format: r.URL.Query().Get("format"), // defaults to "ipxe"
	}

	// Extract the node identifier
	identifier := ExtractNodeIdentifier(req)
	if identifier == "" {
		h.writeError(w, http.StatusBadRequest, "Missing node identifier", "At least one node identifier (host, mac, or nid) must be provided")
		return
	}

	// Generate the boot script using our boot logic
	// Ignore profile query parameter and always auto-resolve best configuration.
	// Profile selection is driven by matching score and priority within boot logic.
	script, err := h.controller.GenerateBootScript(ctx, identifier, "")
	if err != nil {
		h.writeError(w, http.StatusInternalServerError, "Failed to generate boot script", err.Error())
		return
	}

	// Return the script as plain text (iPXE format)
	w.Header().Set("Content-Type", "text/plain")
	w.WriteHeader(http.StatusOK)
	w.Write([]byte(script)) //nolint:errcheck
}

// GetServiceStatus handles the legacy GET /boot/v1/service/status endpoint.
func (h *Handler) GetServiceStatus(w http.ResponseWriter, r *http.Request) { //nolint:revive
	status := CreateServiceStatus(h.buildInfo.Version)
	h.writeJSON(w, http.StatusOK, status)
}

// GetServiceVersion handles GET /service/version and GET /boot/v1/service/version
func (h *Handler) GetServiceVersion(w http.ResponseWriter, r *http.Request) { //nolint:revive
	version := CreateServiceVersion(h.buildInfo.Version, h.buildInfo.Date, h.buildInfo.Commit)
	h.writeJSON(w, http.StatusOK, version)
}

// Helper methods

func (h *Handler) writeJSON(w http.ResponseWriter, status int, data interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(data); err != nil {
		h.logger.Printf("Error encoding JSON response: %v", err)
	}
}

func (h *Handler) writeError(w http.ResponseWriter, status int, title, detail string) {
	errorResp := CreateErrorResponse(status, title, detail)
	h.writeJSON(w, status, errorResp)
}

func (h *Handler) generateConfigName(req BootParametersRequest) string {
	// Generate a name based on the first identifier
	if len(req.Hosts) > 0 {
		return fmt.Sprintf("legacy-%s", strings.ReplaceAll(req.Hosts[0], ".", "-"))
	}
	if len(req.Macs) > 0 {
		return fmt.Sprintf("legacy-%s", strings.ReplaceAll(req.Macs[0], ":", "-"))
	}
	if len(req.Nids) > 0 {
		return fmt.Sprintf("legacy-nid-%s", req.Nids[0])
	}
	return fmt.Sprintf("legacy-config-%d", len(req.Hosts)+len(req.Macs)+len(req.Nids))
}

func (h *Handler) filterConfigurationsByIdentifiers(configs []apiv1.BootConfiguration, identifiers []string) []apiv1.BootConfiguration {
	var matching []apiv1.BootConfiguration

	for _, config := range configs {
		if h.configMatchesIdentifiers(config, identifiers) {
			matching = append(matching, config)
		}
	}

	return matching
}

func (h *Handler) configMatchesIdentifiers(config apiv1.BootConfiguration, identifiers []string) bool {
	for _, identifier := range identifiers {
		// Check hosts
		for _, host := range config.Spec.Hosts {
			if host == identifier {
				return true
			}
		}

		// Check MACs
		for _, mac := range config.Spec.MACs {
			if mac == identifier {
				return true
			}
		}

		// Check NIDs
		if nid, err := strconv.Atoi(identifier); err == nil {
			for _, configNid := range config.Spec.NIDs {
				if int32(nid) == configNid {
					return true
				}
			}
		}

		// Check groups
		for _, group := range config.Spec.Groups {
			if group == identifier {
				return true
			}
		}
	}

	return false
}

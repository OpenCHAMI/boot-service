// Copyright © 2025 OpenCHAMI a Series of LF Projects, LLC
//
// SPDX-License-Identifier: MIT

// Package hsm handles the HSM integration service for boot script service
package hsm

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	v1 "github.com/openchami/boot-service/apis/boot.openchami.io/v1"
	"github.com/openchami/boot-service/internal/nodeinventory"
	"github.com/openchami/boot-service/pkg/client"
	"github.com/openchami/boot-service/pkg/validation"
)

// IntegrationService provides HSM integration for the boot service
type IntegrationService struct {
	hsmClient      *HSMClient
	bootClient     client.Client
	logger         *log.Logger
	syncEnabled    bool
	syncInterval   time.Duration
	syncMu         sync.Mutex
	invalidateNode func(string)
	sourceID       string
	adoptNodeUIDs  map[string]struct{}
}

// IntegrationConfig holds configuration for HSM integration
type IntegrationConfig struct {
	HSMConfig     HSMConfig     `json:"hsm"`
	SyncEnabled   bool          `json:"syncEnabled"`
	SyncInterval  time.Duration `json:"syncInterval"`
	SourceID      string        `json:"sourceId"`
	AdoptNodeUIDs []string      `json:"adoptNodeUIDs"`
	// InvalidateNode lets the bootscript controller withdraw cached scripts.
	InvalidateNode func(string) `json:"-"`
}

// DefaultIntegrationConfig returns default integration configuration
func DefaultIntegrationConfig() IntegrationConfig {
	return IntegrationConfig{
		HSMConfig:    DefaultHSMConfig(),
		SyncEnabled:  true,
		SyncInterval: 5 * time.Minute,
	}
}

// NewIntegrationService creates a new HSM integration service
func NewIntegrationService(config IntegrationConfig, bootClient client.Client, logger *log.Logger) (*IntegrationService, error) {
	if logger == nil {
		logger = log.New(log.Writer(), "hsm-integration: ", log.LstdFlags)
	}

	hsmClient, err := NewHSMClient(config.HSMConfig, logger)
	if err != nil {
		return nil, err
	}

	return NewIntegrationServiceWithClient(hsmClient, config, bootClient, logger)
}

func NewIntegrationServiceWithClient(hsmClient *HSMClient, config IntegrationConfig, bootClient client.Client, logger *log.Logger) (*IntegrationService, error) {
	if logger == nil {
		logger = log.New(log.Writer(), "hsm-integration: ", log.LstdFlags)
	}

	if hsmClient == nil {
		return nil, fmt.Errorf("hsm client is required")
	}
	sourceID := strings.TrimSpace(config.SourceID)
	if sourceID == "" && len(config.AdoptNodeUIDs) > 0 {
		return nil, fmt.Errorf("adopting node UIDs requires a stable SMD source ID")
	}
	adoptNodeUIDs := make(map[string]struct{}, len(config.AdoptNodeUIDs))
	for _, raw := range config.AdoptNodeUIDs {
		nodeUID := strings.TrimSpace(raw)
		if nodeUID == "" {
			return nil, fmt.Errorf("SMD adoption list contains an empty node UID")
		}
		adoptNodeUIDs[nodeUID] = struct{}{}
	}

	return &IntegrationService{
		hsmClient:      hsmClient,
		bootClient:     bootClient,
		logger:         logger,
		syncEnabled:    config.SyncEnabled,
		syncInterval:   config.SyncInterval,
		invalidateNode: config.InvalidateNode,
		sourceID:       sourceID,
		adoptNodeUIDs:  adoptNodeUIDs,
	}, nil
}

// SyncNodesFromHSM synchronizes node data from HSM to the boot service
//
// A sync reads HSM afresh rather than from the client cache: the cache expiry
// and the sync interval are both 5 minutes by default, so a cached result would
// otherwise be reused by the next sync and a new node would wait two intervals.
func (s *IntegrationService) SyncNodesFromHSM(ctx context.Context) error {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()

	s.logger.Printf("Starting HSM node synchronization")
	s.hsmClient.ClearCache()

	// Get components from HSM
	components, err := s.hsmClient.fetchComponentInventory(ctx)
	if err != nil {
		return fmt.Errorf("failed to get components from HSM: %w", err)
	}

	// Filter for compute nodes
	inventory := make(map[string]struct{}, len(components))
	var computeNodes []HSMComponent
	for _, comp := range components {
		if strings.TrimSpace(comp.ID) == "" {
			return fmt.Errorf("HSM inventory contains a component without an ID")
		}
		if _, found := inventory[comp.ID]; found {
			return fmt.Errorf("HSM inventory contains duplicate component %s", comp.ID)
		}
		inventory[comp.ID] = struct{}{}
		if isSyncedNode(comp) {
			computeNodes = append(computeNodes, comp)
		}
	}

	s.logger.Printf("Found %d compute nodes in HSM", len(computeNodes))

	// Get ethernet interfaces for MAC address mapping
	interfaces, err := s.hsmClient.GetEthernetInterfaces(ctx)
	if err != nil {
		return fmt.Errorf("failed to get ethernet interfaces from HSM: %w", err)
	}

	// Create MAC address lookup map
	macMap := bootMACs(interfaces) // componentID -> MAC

	memberships, err := s.hsmClient.GetMemberships(ctx)
	if err != nil {
		return fmt.Errorf("failed to refresh HSM memberships cache: %w", err)
	}
	membershipMap := make(map[string]HSMMembership, len(memberships))
	for _, membership := range memberships {
		if membership.ID == "" {
			continue
		}
		membershipMap[membership.ID] = membership
	}
	for _, comp := range computeNodes {
		if _, found := membershipMap[comp.ID]; !found {
			return fmt.Errorf("missing HSM membership data for compute node %s", comp.ID)
		}
	}

	// Get existing nodes from boot service
	existingNodes, err := s.bootClient.GetNodes(ctx)
	if err != nil {
		return fmt.Errorf("failed to get existing nodes: %w", err)
	}

	// Create lookup map for existing nodes
	existingMap := make(map[string]*v1.Node)
	for i := range existingNodes {
		existingMap[existingNodes[i].Spec.XName] = &existingNodes[i]
	}

	// Sync each compute node
	var created, updated, skipped int
	for _, comp := range computeNodes {
		groups := append([]string(nil), membershipMap[comp.ID].GroupLabels...)
		existing := existingMap[comp.ID]
		changed, err := s.syncNode(ctx, comp, macMap, groups, existing)
		if err != nil {
			s.logger.Printf("Warning: Failed to sync node %s: %v", comp.ID, err)
			continue
		}

		// Track what we did
		switch {
		case !changed:
			skipped++
		case existing == nil:
			created++
		default:
			updated++
		}
	}

	withdrawn, err := s.withdrawMissingNodes(ctx, existingNodes, inventory)
	s.logger.Printf("HSM sync complete: %d created, %d updated, %d skipped, %d withdrawn", created, updated, skipped, withdrawn)
	return err
}

func (s *IntegrationService) canAdopt(node *v1.Node) bool {
	_, selected := s.adoptNodeUIDs[node.Metadata.UID]
	return s.sourceID != "" && selected && node.Metadata.Annotations[nodeinventory.SourceAnnotation] == ""
}

// syncNode reports whether the sync created or updated a node.
func (s *IntegrationService) syncNode(ctx context.Context, comp HSMComponent, macMap map[string]string, groups []string, existing *v1.Node) (bool, error) {
	nodeSpec := nodeSpecFromHSM(comp, macMap[comp.ID], groups)

	if existing == nil {
		createReq := client.CreateNodeRequest{Spec: nodeSpec}
		if s.sourceID != "" {
			createReq.Annotations = s.inventoryAnnotations(nodeinventory.Present)
		}
		createReq.Metadata.Name = comp.ID
		if _, err := s.bootClient.CreateNode(ctx, createReq); err != nil {
			return false, fmt.Errorf("failed to create node %s: %w", comp.ID, err)
		}
		s.logger.Printf("Created node %s from HSM", comp.ID)
		s.invalidate(comp.ID)
		return true, nil
	}

	owner := existing.Metadata.Annotations[nodeinventory.SourceAnnotation]
	if owner != "" && owner != s.sourceID {
		return false, nil
	}
	adopt := s.canAdopt(existing)
	reactivate := nodeinventory.Withdrawn(existing)
	if !adopt && !reactivate && !s.needsUpdate(comp, macMap, groups, existing) {
		return false, nil
	}
	updateReq := client.UpdateNodeRequest{Spec: nodeSpec}
	if adopt || reactivate {
		updateReq.Annotations = s.inventoryAnnotations(nodeinventory.Present)
	}
	if err := s.bootClient.UpdateNodeFromSnapshot(ctx, existing, updateReq); err != nil {
		return false, fmt.Errorf("failed to update node %s: %w", comp.ID, err)
	}
	s.logger.Printf("Updated node %s from HSM", comp.ID)
	s.invalidate(comp.ID)
	return true, nil
}

// invalidate tells the bootscript controller that a node's record changed,
// so neither a cached script nor its in-memory node snapshot outlives it.
func (s *IntegrationService) invalidate(xname string) {
	if s.invalidateNode != nil {
		s.invalidateNode(xname)
	}
}

func (s *IntegrationService) inventoryAnnotations(state string) map[string]string {
	return map[string]string{
		nodeinventory.SourceAnnotation: s.sourceID,
		nodeinventory.StateAnnotation:  state,
	}
}

func (s *IntegrationService) withdrawMissingNodes(ctx context.Context, nodes []v1.Node, inventory map[string]struct{}) (int, error) {
	if s.sourceID == "" {
		return 0, nil
	}
	var missing []*v1.Node
	for i := range nodes {
		node := &nodes[i]
		if nodeinventory.Withdrawn(node) ||
			(node.Metadata.Annotations[nodeinventory.SourceAnnotation] != s.sourceID && !s.canAdopt(node)) {
			continue
		}
		if _, present := inventory[node.Spec.XName]; present {
			continue
		}
		// A direct lookup confirms that an omission from the bulk response
		// actually represents a missing component.
		var component HSMComponent
		path := "/hsm/v2/State/Components/" + url.PathEscape(node.Spec.XName)
		switch err := s.hsmClient.getUncached(ctx, path, &component); {
		case err == nil:
			return 0, fmt.Errorf("HSM inventory omitted existing node %s", node.Spec.XName)
		case !errors.Is(err, ErrNotFound):
			return 0, fmt.Errorf("confirming removal of SMD-owned node %s: %w", node.Spec.XName, err)
		}
		missing = append(missing, node)
	}
	var withdrawn int
	var result error
	for _, node := range missing {
		req := client.UpdateNodeRequest{
			Spec:        node.Spec,
			Annotations: s.inventoryAnnotations(nodeinventory.Absent),
		}
		if err := s.bootClient.UpdateNodeFromSnapshot(ctx, node, req); err != nil {
			result = errors.Join(result, fmt.Errorf("withdrawing SMD-owned node %s: %w", node.Spec.XName, err))
			continue
		}
		s.invalidate(node.Spec.XName)
		withdrawn++
	}
	return withdrawn, result
}

// isSyncedNode reports whether the sync keeps a node for an HSM component.
func isSyncedNode(comp HSMComponent) bool {
	return comp.Type == "Node" && (comp.Role == "Compute" || comp.Role == "Application")
}

// bootMACs maps each component to the boot MAC the sync stores for it.
func bootMACs(interfaces []HSMEthernetInterface) map[string]string {
	macs := make(map[string]string)
	for _, iface := range interfaces {
		if iface.Type == "Node" {
			macs[iface.ComponentID] = iface.MACAddress
		}
	}
	return macs
}

// nodeSpecFromHSM is the node the sync stores for an HSM component.
func nodeSpecFromHSM(comp HSMComponent, bootMAC string, groups []string) v1.NodeSpec {
	return v1.NodeSpec{
		XName:   comp.ID,
		NID:     comp.NID,
		BootMAC: bootMAC,
		Role:    comp.Role,
		SubRole: comp.SubRole,
		Groups:  groups,
	}
}

// needsUpdate checks if a node needs to be updated based on HSM data
func (s *IntegrationService) needsUpdate(comp HSMComponent, macMap map[string]string, groups []string, existing *v1.Node) bool {
	// Check if NID changed
	if comp.NID != existing.Spec.NID {
		return true
	}

	// Check if Role changed
	if comp.Role != existing.Spec.Role {
		return true
	}

	// Check if SubRole changed
	if comp.SubRole != existing.Spec.SubRole {
		return true
	}

	// Check if membership has changed
	if !stringSlicesEqual(groups, existing.Spec.Groups) {
		return true
	}

	// Check if MAC address changed
	bootMAC := macMap[comp.ID]
	return bootMAC != existing.Spec.BootMAC
}

// ResolveNodeByIdentifier looks one node up in HSM and returns the node the
// next sync would store for it, or an error wrapping ErrNotFound if that sync
// would store none. The bootscript controller asks it after a node store miss,
// so a node added to HSM since the last sync resolves on its first request.
// The node is not stored; the sync still does that.
//
// The identifier is parsed as the controller parses it: an xname, a NID, or a
// MAC address, in that order. Interfaces are read uncached; the component and
// membership come through the client cache, which each sync clears.
func (s *IntegrationService) ResolveNodeByIdentifier(ctx context.Context, identifier string) (*v1.Node, error) {
	var comp *HSMComponent
	var requestMAC string
	var err error
	nid, nidErr := strconv.Atoi(identifier)
	switch {
	case validation.ValidateXName(identifier):
		comp, err = s.hsmClient.GetComponent(ctx, identifier)
	case nidErr == nil && nid >= 0:
		comp, err = s.hsmClient.FetchComponentByNID(ctx, identifier)
	case validation.ValidateMAC(identifier):
		requestMAC = identifier
		comp, err = s.componentByMAC(ctx, identifier)
	default:
		return nil, fmt.Errorf("identifier %q is not an xname, NID or MAC: %w", identifier, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("HSM lookup of %s: %w", identifier, err)
	}
	if !isSyncedNode(*comp) {
		return nil, fmt.Errorf("HSM component %s is not a compute or application node: %w", comp.ID, ErrNotFound)
	}

	interfaces, err := s.hsmClient.FindEthernetInterfaces(ctx, "ComponentID", comp.ID)
	if err != nil {
		return nil, fmt.Errorf("HSM interfaces of %s: %w", comp.ID, err)
	}
	bootMAC := bootMACs(interfaces)[comp.ID]
	if requestMAC != "" && !strings.EqualFold(bootMAC, requestMAC) {
		return nil, fmt.Errorf("MAC %s is not the boot MAC of %s: %w", requestMAC, comp.ID, ErrNotFound)
	}

	membership, err := s.hsmClient.GetMembership(ctx, comp.ID)
	if err != nil {
		return nil, fmt.Errorf("HSM membership of %s: %w", comp.ID, err)
	}
	groups := append([]string(nil), membership.GroupLabels...)

	s.logger.Printf("Resolved node %s from HSM after a node store miss", comp.ID)
	return &v1.Node{Spec: nodeSpecFromHSM(*comp, bootMAC, groups)}, nil
}

// componentByMAC finds the component that holds a MAC address.
func (s *IntegrationService) componentByMAC(ctx context.Context, mac string) (*HSMComponent, error) {
	interfaces, err := s.hsmClient.FindEthernetInterfaces(ctx, "MACAddress", mac)
	if err != nil {
		return nil, err
	}
	for _, iface := range interfaces {
		if strings.EqualFold(iface.MACAddress, mac) && iface.ComponentID != "" {
			return s.hsmClient.GetComponent(ctx, iface.ComponentID)
		}
	}
	return nil, ErrNotFound
}

// HealthCheck performs health checks on HSM connectivity
func (s *IntegrationService) HealthCheck(ctx context.Context) error {
	return s.hsmClient.Health(ctx)
}

// StartSyncWorker starts a background worker to periodically sync with HSM
func (s *IntegrationService) StartSyncWorker(ctx context.Context) {
	if !s.syncEnabled {
		s.logger.Printf("HSM sync disabled")
		return
	}

	s.logger.Printf("Starting HSM sync worker (interval: %v)", s.syncInterval)

	// Wait for HSM to be ready before starting sync loop
	if !s.waitForHSMReady(ctx) {
		s.logger.Printf("HSM sync worker stopped - context cancelled while waiting for HSM")
		return
	}

	ticker := time.NewTicker(s.syncInterval)
	defer ticker.Stop()

	// Do initial sync (HSM is now ready)
	if err := s.SyncNodesFromHSM(ctx); err != nil {
		s.logger.Printf("Initial HSM sync failed: %v", err)
	}

	for {
		select {
		case <-ctx.Done():
			s.logger.Printf("HSM sync worker stopped")
			return

		case <-ticker.C:
			if err := s.SyncNodesFromHSM(ctx); err != nil {
				s.logger.Printf("HSM sync failed: %v", err)
			}
		}
	}
}

// waitForHSMReady waits for HSM to become available with exponential backoff
func (s *IntegrationService) waitForHSMReady(ctx context.Context) bool {
	maxRetries := 10
	baseDelay := 2 * time.Second
	maxDelay := 2 * time.Minute

	for attempt := 0; attempt < maxRetries; attempt++ {
		// Check if HSM is ready
		healthCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := s.hsmClient.Health(healthCtx)
		cancel()

		if err == nil {
			s.logger.Printf("HSM is ready, starting sync operations")
			return true
		}

		// Calculate backoff delay with exponential increase
		delay := baseDelay * time.Duration(1<<uint(attempt))
		if delay > maxDelay {
			delay = maxDelay
		}

		s.logger.Printf("HSM not ready (attempt %d/%d): %v - retrying in %v",
			attempt+1, maxRetries, err, delay)

		// Wait with context cancellation support
		select {
		case <-ctx.Done():
			return false
		case <-time.After(delay):
			continue
		}
	}

	s.logger.Printf("HSM failed to become ready after %d attempts, continuing with limited functionality", maxRetries)
	// Continue anyway - subsequent sync attempts will log errors but won't crash
	return true
}

// GetHSMStats returns detailed HSM integration statistics
func (s *IntegrationService) GetHSMStats(ctx context.Context) (map[string]interface{}, error) {
	// Get HSM client stats directly
	hsmStats := s.hsmClient.GetStats(ctx)

	stats := map[string]interface{}{
		"hsm_integration_enabled": true,
		"hsm_client_stats":        hsmStats,
		"sync_enabled":            s.syncEnabled,
		"sync_interval":           s.syncInterval.String(),
	}

	return stats, nil
}

// GetStats returns HSM integration statistics (implements NodeProvider interface)
func (s *IntegrationService) GetStats(ctx context.Context) map[string]interface{} {
	// Get HSM client stats directly
	hsmStats := s.hsmClient.GetStats(ctx)

	stats := map[string]interface{}{
		"hsm_integration_enabled": true,
		"hsm_client_stats":        hsmStats,
		"sync_enabled":            s.syncEnabled,
		"sync_interval":           s.syncInterval.String(),
	}

	return stats
}

func stringSlicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	seen := make(map[string]int, len(a))
	for _, v := range a {
		seen[v]++
	}
	for _, v := range b {
		seen[v]--
		if seen[v] < 0 {
			return false
		}
	}
	return true
}

// Copyright © 2025 OpenCHAMI a Series of LF Projects, LLC
//
// SPDX-License-Identifier: MIT

// Package bootscript handles iPXE boot script generation for nodes
package bootscript

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	apiv1 "github.com/openchami/boot-service/apis/boot.openchami.io/v1"
	"github.com/openchami/boot-service/pkg/client"
	"github.com/openchami/boot-service/pkg/validation"
)

// BootScriptController handles iPXE boot script generation
type BootScriptController struct { //nolint:revive
	client client.Client
	logger *log.Logger
	cache  *ScriptCache

	// missProvider, when set, resolves a node at its source after the node
	// store has no match, so a node added there since the last sync resolves.
	missProvider NodeProvider

	invOnce sync.Once
	inv     *inventory
}

// NewBootScriptController creates a new controller instance
func NewBootScriptController(client client.Client, logger *log.Logger) *BootScriptController {
	return &BootScriptController{
		client: client,
		logger: logger,
		cache:  NewScriptCache(5 * time.Minute), // 5 minute cache
	}
}

// NodeIdentifier represents different ways to identify a node
type NodeIdentifier struct {
	Value string
	Type  IdentifierType
}

// IdentifierType represents the type of node identifier
type IdentifierType int

// Different identifier types
const (
	IdentifierXName IdentifierType = iota
	IdentifierNID
	IdentifierMAC
	IdentifierUnknown
)

type configCandidate struct {
	config *apiv1.BootConfiguration
	score  int
}

var errNodeNotFound = errors.New("node not found")

// GenerateBootScript generates an iPXE boot script for a node
func (c *BootScriptController) GenerateBootScript(ctx context.Context, identifier, profile string) (string, error) {
	c.logger.Printf("Generating boot script for identifier: %s", identifier)

	// Check cache first
	cacheKey := c.generateCacheKey(identifier, profile)
	cached, found, epoch := c.cache.get(cacheKey)
	if found {
		c.logger.Printf("Cache hit for identifier: %s", identifier)
		return cached, nil
	}

	// Parse and resolve node identifier
	nodeID := c.parseNodeIdentifier(identifier)
	snap, err := c.inventory().get(ctx, epoch, false)
	if err != nil {
		return c.generateErrorScript(fmt.Sprintf("Node resolution failed: %v", err)), nil
	}
	node, withdrawn, err := c.resolveNode(snap, nodeID)
	if errors.Is(err, errNodeNotFound) {
		// Not in a snapshot up to the TTL old: look again in one at most a
		// second old, so a node stored a moment ago is found.
		if fresh, ferr := c.inventory().get(ctx, epoch, true); ferr == nil && fresh != snap {
			snap = fresh
			node, withdrawn, err = c.resolveNode(snap, nodeID)
		}
	}
	stored := err == nil
	if errors.Is(err, errNodeNotFound) && c.missProvider != nil {
		if candidate, missErr := c.missProvider.ResolveNodeByIdentifier(ctx, identifier); missErr == nil {
			if _, suppressed := withdrawn[candidate.Spec.XName]; !suppressed {
				node, err = candidate, nil
			}
		} else {
			c.logger.Printf("Lookup after node resolution miss for %s: %v", identifier, missErr)
		}
	}
	if err != nil {
		return c.generateErrorScript(fmt.Sprintf("Node resolution failed: %v", err)), nil
	}

	// Find best matching configuration
	config, err := c.findBootConfiguration(snap.configs, node, profile)
	if err != nil {
		c.logger.Printf("No configuration found for node %s: %v", node.Spec.XName, err)
		// Return minimal script for nodes without configuration
		return c.generateMinimalScript(identifier), nil
	}

	// Generate iPXE script
	script, err := c.buildIPXEScript(config, node)
	if err != nil {
		return c.generateErrorScript(fmt.Sprintf("Script generation failed: %v", err)), nil
	}

	// A result from the live HSM fallback has no stored record for a later
	// sync to withdraw. Check the provider again on the next request.
	configName := ""
	if config != nil {
		configName = config.Metadata.Name
	}
	if stored {
		cacheKey = c.generateCacheKey(identifier, configName)
		c.cache.setIfCurrent(epoch, cacheKey, script, node.Spec.XName, configName)
	}

	c.logger.Printf("Generated boot script for node %s using config %s", node.Spec.XName, configName)
	return script, nil
}

// parseNodeIdentifier determines what type of identifier we're dealing with
func (c *BootScriptController) parseNodeIdentifier(identifier string) NodeIdentifier {
	// Check if it's an XName (format: x<cabinet>c<chassis>s<slot>b<blade>n<node>)
	if validation.ValidateXName(identifier) {
		return NodeIdentifier{Value: identifier, Type: IdentifierXName}
	}

	// Check if it's a numeric NID
	if nid, err := strconv.Atoi(identifier); err == nil && nid >= 0 {
		return NodeIdentifier{Value: identifier, Type: IdentifierNID}
	}

	// Check if it's a MAC address
	if validation.ValidateMAC(identifier) {
		return NodeIdentifier{Value: identifier, Type: IdentifierMAC}
	}

	return NodeIdentifier{Value: identifier, Type: IdentifierUnknown}
}

// resolveNode finds a node based on the identifier, in an indexed snapshot
// of the node store. withdrawn lists nodes an HSM sync has withdrawn, so a
// live lookup after a miss does not bring one back.
func (c *BootScriptController) resolveNode(snap *inventorySnapshot, identifier NodeIdentifier) (*apiv1.Node, map[string]struct{}, error) {
	var nid int32
	inRange := true
	if identifier.Type == IdentifierNID {
		// NIDs are int32. Parse at that size so a larger number is not found
		// rather than wrapped around onto another node's NID.
		v, err := strconv.ParseInt(identifier.Value, 10, 32)
		nid, inRange = int32(v), err == nil
	}
	if inRange {
		if n, ok := snap.lookup(identifier, nid); ok {
			return n, nil, nil
		}
	}
	return nil, snap.withdrawn, fmt.Errorf("%w for identifier %s", errNodeNotFound, identifier.Value)
}

// inventory returns the controller's snapshot loader, made on first use.
func (c *BootScriptController) inventory() *inventory {
	c.invOnce.Do(func() {
		if c.inv == nil {
			c.inv = &inventory{ttl: DefaultInventoryTTL, load: c.loadInventory}
		}
	})
	return c.inv
}

// loadInventory lists every node and boot configuration once.
//
// A node is resolved even when the configurations cannot be listed: it then
// gets the default network boot script, as it did before the snapshot, and
// the snapshot is kept only as long as after a lookup miss, so the
// configurations are tried again soon.
func (c *BootScriptController) loadInventory(ctx context.Context) (*inventorySnapshot, error) {
	nodes, err := c.client.GetNodes(ctx)
	if err != nil {
		return nil, fmt.Errorf("getting nodes: %w", err)
	}
	configs, err := c.client.GetBootConfigurations(ctx)
	if err != nil {
		c.logger.Printf("Getting boot configurations: %v", err)
	}
	snap := newInventorySnapshot(nodes, configs)
	snap.configsErr = err
	return snap, nil
}

// Invalidate drops every cached script and the node and configuration
// snapshot, so the next boot script reads the store again. Call it after a
// node or boot configuration is changed.
func (c *BootScriptController) Invalidate() {
	c.cache.Clear()
}

// findBootConfiguration finds the best matching configuration for a node
func (c *BootScriptController) findBootConfiguration(configs []apiv1.BootConfiguration, node *apiv1.Node, profile string) (*apiv1.BootConfiguration, error) {
	if len(configs) == 0 {
		return nil, fmt.Errorf("no boot configurations found")
	}

	normalizeProfile := func(p string) string {
		if p == "" {
			return "default"
		}
		return p
	}

	findBestCandidate := func(targetProfile string, filterByProfile bool) *apiv1.BootConfiguration {
		var candidates []configCandidate

		targetProfile = normalizeProfile(targetProfile)

		for _, configItem := range configs {
			configProfile := normalizeProfile(configItem.Spec.Profile)

			if filterByProfile && configProfile != targetProfile {
				continue
			}

			score := c.calculateConfigScore(&configItem, node)
			if score > 0 {
				candidates = append(candidates, configCandidate{config: &configItem, score: score})
			}
		}

		if len(candidates) == 0 {
			return nil
		}

		// Sort by score (descending), priority (descending), and name (ascending)
		// to keep deterministic selection when score and priority are identical.
		sort.Slice(candidates, func(i, j int) bool {
			if candidates[i].score != candidates[j].score {
				return candidates[i].score > candidates[j].score
			}
			if candidates[i].config.Spec.Priority != candidates[j].config.Spec.Priority {
				return candidates[i].config.Spec.Priority > candidates[j].config.Spec.Priority
			}
			return candidates[i].config.Metadata.Name < candidates[j].config.Metadata.Name
		})

		return candidates[0].config
	}

	// DHCP-style profile-less requests should auto-resolve the best configuration
	// across all profiles using score and priority.
	if profile == "" {
		if match := findBestCandidate("", false); match != nil {
			return match, nil
		}
		return nil, fmt.Errorf("no matching configurations found for node %s", node.Spec.XName)
	}

	if profile != "" && profile != "default" {
		if match := findBestCandidate(profile, true); match != nil {
			return match, nil
		}
		c.logger.Printf("No config found for profile '%s', falling back to default", profile)
	}

	if match := findBestCandidate("default", true); match != nil {
		return match, nil
	}

	return nil, fmt.Errorf("no matching configurations found for node %s", node.Spec.XName)
}

// calculateConfigScore determines how well a configuration matches a node
func (c *BootScriptController) calculateConfigScore(config *apiv1.BootConfiguration, node *apiv1.Node) int {
	score := 0

	// Host/XName pattern matching
	for _, host := range config.Spec.Hosts {
		if c.matchesPattern(host, node.Spec.XName) || c.matchesPattern(host, node.Spec.Hostname) {
			score += 50
		}
	}

	// MAC address matching
	for _, mac := range config.Spec.MACs {
		if strings.EqualFold(mac, node.Spec.BootMAC) {
			score += 100 // Exact MAC match is highest priority
		}
	}

	// NID matching
	for _, nid := range config.Spec.NIDs {
		if nid == node.Spec.NID {
			score += 75
		}
	}

	// Group matching
	for _, configGroup := range config.Spec.Groups {
		for _, nodeGroup := range node.Spec.Groups {
			if configGroup == nodeGroup {
				score += 25
			}
		}
	}

	// Base score for any configuration (fallback)
	if score == 0 && len(config.Spec.Hosts) == 0 && len(config.Spec.MACs) == 0 &&
		len(config.Spec.NIDs) == 0 && len(config.Spec.Groups) == 0 {
		score = 1 // Default/catch-all configuration
	}

	return score
}

// matchesPattern checks if a pattern matches a value (supports wildcards)
func (c *BootScriptController) matchesPattern(pattern, value string) bool {
	// Simple pattern matching - could be enhanced with regex later
	if pattern == "*" {
		return true
	}
	if pattern == value {
		return true
	}
	// TODO: Add more sophisticated pattern matching if needed
	return false
}

// generateMinimalScript creates a minimal iPXE script for nodes without configuration
func (c *BootScriptController) generateMinimalScript(identifier string) string {
	// Use a simple string replacement for the minimal template
	script := MinimalIPXETemplate
	script = strings.ReplaceAll(script, "{{.Identifier}}", identifier)

	return script
}

// generateErrorScript creates an error iPXE script
func (c *BootScriptController) generateErrorScript(errorMsg string) string {
	// Use a simple string replacement for the error template
	script := ErrorIPXETemplate
	script = strings.ReplaceAll(script, "{{.Error}}", errorMsg)

	return script
}

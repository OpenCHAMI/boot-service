// SPDX-FileCopyrightText: © 2026 OpenCHAMI a Series of LF Projects, LLC
//
// SPDX-License-Identifier: MIT

// Package nodeinventory defines the annotations recorded by SMD synchronization.
package nodeinventory

import v1 "github.com/openchami/boot-service/apis/boot.openchami.io/v1"

const (
	SourceAnnotation = "boot.openchami.io/smd-source"
	StateAnnotation  = "boot.openchami.io/smd-inventory-state"
	Present          = "present"
	Absent           = "absent"
)

// Withdrawn reports whether a complete inventory withdrew an SMD-owned node.
func Withdrawn(node *v1.Node) bool {
	return node.Metadata.Annotations[SourceAnnotation] != "" && node.Metadata.Annotations[StateAnnotation] == Absent
}

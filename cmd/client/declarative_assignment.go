// SPDX-FileCopyrightText: © 2026 OpenCHAMI a Series of LF Projects, LLC
// SPDX-License-Identifier: MIT

package main

func init() {
	bootassignmentCmd.Long = "List, read, and create boot assignments. For conditional updates and deletes, use the Boot Service HTTP API with the current ETag."
	bootassignmentCreateCmd.Long = `Create a boot assignment using a JSON request with metadata and spec.

Example:
  client bootassignment create --spec '{"metadata":{"name":"compute"},"spec":{"selector":{"groups":["compute"]},"configRef":{"name":"production"}}}'`

	// These generated commands cannot send the If-Match header required by the API.
	bootassignmentUpdateCmd.Hidden = true
	bootassignmentPatchCmd.Hidden = true
	bootassignmentDeleteCmd.Hidden = true
}

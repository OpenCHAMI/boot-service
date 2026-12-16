// SPDX-FileCopyrightText: © 2026 OpenCHAMI a Series of LF Projects, LLC
//
// SPDX-License-Identifier: MIT

package client

import (
	"context"
	"net/http"

	v1 "github.com/openchami/boot-service/apis/boot.openchami.io/v1"
	conditionalmiddleware "github.com/openchami/boot-service/internal/middleware"
)

// UpdateNodeFromSnapshot applies an inventory change using the observed node
// representation as the precondition. A concurrent change causes a conflict.
func (c *Client) UpdateNodeFromSnapshot(ctx context.Context, observed *v1.Node, req UpdateNodeRequest) error {
	uid, err := escapePathSegment(observed.Metadata.UID)
	if err != nil {
		return err
	}
	etag, err := conditionalmiddleware.GenerateETag(observed)
	if err != nil {
		return err
	}
	return c.doRequestWithHeaders(ctx, http.MethodPut, "/nodes/"+uid, req, http.Header{"If-Match": {etag}}, nil)
}

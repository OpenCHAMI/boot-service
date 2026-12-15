// SPDX-FileCopyrightText: © 2026 OpenCHAMI a Series of LF Projects, LLC
//
// SPDX-License-Identifier: MIT

package main

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"os"
	"slices"
	"strings"

	"github.com/golang-jwt/jwt/v5"
	"github.com/openchami/tokensmith/pkg/authn"
	"github.com/openchami/tokensmith/pkg/authz"
)

// loadServerFeatures checks the service's supported authentication settings
// before the generated loader initializes storage and signing-key verification.
func loadServerFeatures(ctx context.Context, config *Config) (*generatedFeatureSet, error) {
	if config.AuthEnabled {
		config.JWTIssuer = strings.TrimSpace(config.JWTIssuer)
		config.JWTAudience = strings.TrimSpace(config.JWTAudience)
		if (config.JWTIssuer == "") != (config.JWTAudience == "") {
			return nil, fmt.Errorf("set both jwt_issuer and jwt_audience when configuring inbound JWT targeting")
		}

		mode, err := parseAuthZMode(os.Getenv("TOKENSMITH_AUTHZ_MODE"))
		if err != nil {
			return nil, fmt.Errorf("invalid TOKENSMITH_AUTHZ_MODE: %w", err)
		}
		if mode == authz.ModeEnforce {
			return nil, fmt.Errorf("TOKENSMITH_AUTHZ_MODE=enforce is unsupported by boot-service: token roles are unavailable")
		}
		if config.JWTIssuer == "" {
			log.Print("WARNING: inbound JWT issuer and audience checks are disabled; set jwt_issuer and jwt_audience")
		}
	}
	return loadGeneratedFeatures(ctx, config)
}

// requireTokenTarget checks claims supplied by the preceding TokenSmith
// verifier, avoiding a second parse of the raw bearer token.
func requireTokenTarget(issuer, audience string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			verified, ok := authn.VerifiedClaimsFromContext(r.Context())
			claims := jwt.MapClaims(verified)
			tokenIssuer, issuerErr := claims.GetIssuer()
			tokenAudiences, audienceErr := claims.GetAudience()
			if !ok || issuerErr != nil || audienceErr != nil || tokenIssuer != issuer || !slices.Contains(tokenAudiences, audience) {
				http.Error(w, "invalid token", http.StatusUnauthorized)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

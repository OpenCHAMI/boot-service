<!--
SPDX-FileCopyrightText: © 2026 OpenCHAMI a Series of LF Projects, LLC

SPDX-License-Identifier: MIT
-->

# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

Changes remain marked `Unreleased` until they ship in a tagged release.

## [Unreleased]

### Added

- Added the public RFC 9727 API catalog at `/.well-known/api-catalog`, generated
  by Fabrica. Its base URL is fixed at generation time and currently reports
  `http://localhost:8080`.
- Added JWT enforcement through Fabrica's generated TokenSmith middleware. With
  `auth_enabled: true`, the resource and boot parameter APIs require a valid
  token, while boot scripts and service information stay public. Set both
  `jwt_issuer` and `jwt_audience` to enforce token targeting. See
  `docs/AUTHENTICATION.md`.
- Added `jwks_url` and `--jwks-url`.

### Changed

- Upgraded Fabrica to v0.4.16 and regenerated the service API and client code.
  The release requires Go 1.27.4, which is also the standalone container build default.
- New resources get TypeID UIDs such as `node_01h455vb4pex5vsknk084sn02q`.
  Existing `node-1a2b3c4d` style UIDs are not rewritten and keep working. Clients
  must treat UIDs as opaque strings.
- `POST /bmcs` now returns HTTP 400 when `spec` is omitted or `null`; it
  previously created an empty BMC. Send `"spec": {}` to create one deliberately.
- Malformed `PUT` bodies now return HTTP 400 even when the resource does not
  exist, because bodies are parsed before the resource is loaded.
- The OpenAPI document marks `spec` as required on create requests and documents
  both UID formats.
- Adopted Fabrica's feature loader. Storage, metrics, and authentication startup
  are now generated and selected by `.fabrica.yaml` rather than coded in
  `main.go`.
- `/metrics` is now always served on the main listener without authentication.
  `enable_metrics` now only starts the dedicated listener on `metrics_port`.
- Metric names now use the `boot_service` namespace instead of `main`, for example
  `boot_service_http_request_total`.
- The service reaches its own resource API in process, so those requests no longer
  appear in access logs or metrics.

### Deprecated

- `enable_auth` and `--enable-auth` in favor of `auth_enabled` and
  `--auth-enabled`.
- `jwks_endpoint` and `--jwks-endpoint` in favor of `jwks_url` and `--jwks-url`.
- `storage_type` and `--storage-type`, which had no effect on storage selection.

### Fixed

- Fixed a race in `PUT`, `PATCH`, and `DELETE` where concurrent writers could
  pass the same `If-Match` check.
- `If-None-Match` now uses weak ETag comparison, as required by RFC 9110.
- Generated clients now escape UIDs as single URL path segments.

### Upgrade Notes

- Back up boot-service data before deploying and plan to roll forward. Fabrica
  does not consider binaries without dual-format UID parsing, which includes
  v0.3.3 and earlier, safe rollback targets once TypeIDs are stored. New UIDs
  are written as soon as the upgraded service creates a resource, with no
  setting to disable it.
- Sites with `enable_auth: true` must set `TOKENSMITH_JWKS_URL` or `jwks_url` to
  start, and clients of the resource and boot parameter APIs must then send
  tokens. Previously this setting only affected HSM token exchange.
- Update dashboards and alerts that use `main_http_*` metrics.
- Restrict `/metrics` at the network layer if it must not be reachable, since it
  no longer depends on `enable_metrics`.
- Leave `TOKENSMITH_AUTHZ_MODE` off: `enforce` currently denies every token.

## [v0.3.3] - 2026-10-21

### Added

- Added Podman Quadlet configuration and RPM packaging, with `make rpm-build`
  and `make rpm-clean` targets.

### Fixed

- Replaced hardcoded version, commit, and build date in service version endpoints
  and the legacy status version with the running boot-service build metadata.
- Corrected standalone container and GoReleaser linker flags to populate server
  and client build metadata.

### Changed

- Upgraded Fabrica to v0.4.13 and regenerated the service API and client code.
- Raised the minimum Go version and standalone container build default to 1.26.10.
- Enabled generated ETags and conditional request checks for resource endpoints
  through the existing conditional request configuration.
- Switched `/service/status` to Fabrica's public `service`/`status` response and
  HTTP status mapping. The legacy response remains at `/boot/v1/service/status`
  when legacy API compatibility is enabled.
- Build both amd64 v1 and v3 release binaries with distinct archive names; the
  default container uses v1 for compatibility with ordinary amd64 pulls.
- Expanded the example configuration with documented settings.
- Updated Go dependencies, GitHub Actions, and the Dockerfile frontend.

## [v0.3.2] - 2026-08-14

### Added

- Added client token redaction in debug output, with an option to show tokens.

### Changed

- Refreshed HSM node memberships in bulk during node synchronization and replaced
  the membership cache on each successful refresh.
- Made node synchronization fail before updating nodes when HSM membership
  retrieval fails or a compute node has no membership data.
- Upgraded Fabrica to v0.4.10 and regenerated the service API and client code.
- Updated build provenance attestation and the Dockerfile frontend.

## [v0.3.1] - 2026-08-04

### Added

- Added the server `--config` flag for selecting a configuration file.
- Added platform-specific user configuration directory discovery.

### Removed

- Removed the legacy `tokensmith_scopes`/`TOKENSMITH_SCOPES`/`--tokensmith-scopes`
  compatibility inputs.
  - Use `tokensmith_bootstrap_policy_scopes_hint`/`TOKENSMITH_BOOTSTRAP_POLICY_SCOPES_HINT`/`--tokensmith-bootstrap-policy-scopes-hint`
    instead.

## [v0.3.0] - 2026-07-22

### Added

- Added Fabrica v0.4.9 Prometheus metrics instrumentation generated from
  `.fabrica.yaml`.
- Added generated server and client `version` commands that report the Fabrica
  generator version.
- Added generated client simple create/update helpers and multi-resource delete
  support from Fabrica v0.4.9.

### Changed

- Regenerated with Fabrica v0.4.9 while keeping boot-service runtime metrics
  configuration on `enable_metrics` / `--enable-metrics`.
- Standardized configuration file keys and environment variables on underscores
  and command-line flags on hyphens.
- Changed `enable_legacy_api` to default to `false`.
- Updated `github.com/go-chi/chi/v5` to v5.2.4 to address a security
  vulnerability.

### Fixed

- Fixed configuration file values using underscore-separated keys being
  overridden by command-line flag defaults.

## [v0.2.0] - 2026-07-17

### Added

- Added modern boot API endpoints at root paths
  - `GET /bootscript`
  - `GET/POST/PUT/DELETE /bootparameters`
  - `GET /service/status`
  - `GET /service/version`

### Changed

- **BREAKING:** Moved boot endpoints from `/boot/v1/*` to root paths.
  - `/boot/v1/*` prefix now exclusively for legacy BSS compatibility when `enable_legacy_api` is `true`.
- **BREAKING:** Renamed `pkg/handlers/legacy` package to `pkg/handlers/boot` with unified handler supporting both modern and legacy routing.
- Changed `enable_legacy_api` behavior
  - When `false`, only modern endpoints are available; when `true`, both modern and legacy endpoints are available.
- Updated all documentation to reflect modern endpoint paths and legacy API behavior.
- Refactored server route registration to clearly separate modern and legacy endpoint registration.

## [0.1.7] - 2026-06-17

### Added

- Added YAML struct tags to allow marshalling/unmarshalling YAML data for resources

### Changed

- Regenerated server and client using Fabrica v0.4.8

## [0.1.6] - 2026-06-01

### Added

- Added `--log-level`/`-l` flag and debug messages containing HTTP request/response details
- Added client unit tests

### Changed

- Regenerated server and client using Fabrica v0.4.7

## [0.1.5] - 2026-05-13

### Added

- Added `GET /health` and a generated `client health` command for quick service checks.
- Added OpenAPI publication endpoints at `GET /openapi.json` and `GET /docs`.
- Added `PATCH` operations for `BMC`, `BootConfiguration`, and `Node` resources.
- Added custom validation hooks for `BMC`, `BootConfiguration`, and `Node` handlers.

### Changed

- Regenerated server, client, storage, and OpenAPI surfaces against Fabrica `v0.4.5`.
- Updated generated file headers to include Fabrica version metadata.
- Updated the Docker release build to pass dynamic build arguments into image builds.
- Tightened code generation drift checks around the current Fabrica workflow.
- Documented the generated service endpoints added in this release, including `/health`, `/openapi.json`, and `/docs`.

## [0.1.4] - 2026-05-06

### Added

- Added HSM group membership lookups and response caching to improve node resolution.

### Changed

- Added missing configuration aliases used by HSM-related settings.

### Fixed

- Cleaned up HSM client handling and a small lint-related response body close issue.

## [0.1.3] - 2026-05-05

### Added

- Added the legacy boot script endpoint behind the `enable_legacy_api` feature flag.
- Added explicit code generation drift checks via `make generate-check`.

### Changed

- Clarified boot profile behavior and validation in the docs.
- Changed empty-profile boot script selection to auto-resolve the best matching configuration across profiles.
- Updated the local Fabrica workflow in the Makefile and regenerated outputs for the newer generator.
- Refactored server integration setup for clearer handler registration.

## [0.1.2] - 2026-04-26

### Fixed

- Added the missing OpenAPI API routes.

## [0.1.1] - 2026-04-15

### Changed

- Added Docker Buildx setup with a custom build image in the release pipeline.

## [0.1.0] - 2026-04-15

### Added

- Initial tagged release of the Fabrica-generated boot-service API.
- File-backed `BMC`, `BootConfiguration`, and `Node` resource APIs.
- Legacy BSS-compatible boot endpoints and generated Go client support.

[v0.3.3]: https://github.com/OpenCHAMI/boot-service/compare/v0.3.2...HEAD
[v0.3.2]: https://github.com/OpenCHAMI/boot-service/compare/v0.3.1...v0.3.2
[v0.3.1]: https://github.com/OpenCHAMI/boot-service/compare/v0.3.0...v0.3.1
[v0.3.0]: https://github.com/OpenCHAMI/boot-service/compare/v0.2.0...v0.3.0
[v0.2.0]: https://github.com/OpenCHAMI/boot-service/compare/v0.1.7...v0.2.0
[0.1.7]: https://github.com/OpenCHAMI/boot-service/compare/v0.1.6...v0.1.7
[0.1.6]: https://github.com/OpenCHAMI/boot-service/compare/v0.1.5...v0.1.6
[0.1.5]: https://github.com/OpenCHAMI/boot-service/compare/v0.1.4...v0.1.5
[0.1.4]: https://github.com/OpenCHAMI/boot-service/compare/v0.1.3...v0.1.4
[0.1.3]: https://github.com/OpenCHAMI/boot-service/compare/v0.1.2...v0.1.3
[0.1.2]: https://github.com/OpenCHAMI/boot-service/compare/v0.1.1...v0.1.2
[0.1.1]: https://github.com/OpenCHAMI/boot-service/compare/v0.1.0...v0.1.1
[0.1.0]: https://github.com/OpenCHAMI/boot-service/releases/tag/v0.1.0

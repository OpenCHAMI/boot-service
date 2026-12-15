<!--
SPDX-FileCopyrightText: © 2026 OpenCHAMI a Series of LF Projects, LLC

SPDX-License-Identifier: MIT
-->

# Boot Service v0.4.0 integration validation

On December 15, 2026, the local integration branch combined all six open
implementation PRs in the v0.4.0 milestone and upgraded the Fabrica runtime
and generator to v0.4.16. The results below apply to the integration snapshot
at `f47cd1c3b350e842dfc37adf2f62f6efa14c24ba`. The upgrade is tracked in
[#107](https://github.com/OpenCHAMI/boot-service/issues/107).

## Tested revisions

| Component | Revision |
| --- | --- |
| Boot Service base | `e80f6707e429a42848c275cfb10871c535261856` |
| Milestone merge | `55f7c30eb108a08714425c06d6e23f36724d3443` |
| Fabrica generator and runtime | `v0.4.16` at `53307243ebfb8474b27a26584a24474c0db61cdd` |
| Toolchain | Go 1.27.4 |

| Milestone PR | Tested head |
| --- | --- |
| [#101](https://github.com/OpenCHAMI/boot-service/pull/101) Inbound JWT targeting | `2510fa0cd72fa9850dd39c761c7cf927d8ffc955` |
| [#102](https://github.com/OpenCHAMI/boot-service/pull/102) Legacy BSS mutations | `64bc03b9c04a725f406ecdf0a94a2615f9a4b6a5` |
| [#103](https://github.com/OpenCHAMI/boot-service/pull/103) CLI spec validation | `f76cc09886302f3e8bbc19a86ac1371687737862` |
| [#104](https://github.com/OpenCHAMI/boot-service/pull/104) Code generation drift | `a43e7dfbbf9c69aa4c530880b8db2c36bb5ae0d5` |
| [#105](https://github.com/OpenCHAMI/boot-service/pull/105) SMD decommissioning | `9c616096c80142e837c5a79955051edc4b7fc126` |
| [#106](https://github.com/OpenCHAMI/boot-service/pull/106) Alpine build | `50457da9265c4cc4e3a66f380eb27f42530bbeeb` |

## Passing checks

| Check | Observed result |
| --- | --- |
| Build and repository checks | Build, full race-enabled tests, opt-in boot integration tests, vet, lint, REUSE, and codegen workflow lint all passed. |
| Reproducible generation | The CI generation command and a forced check with a binary built from the Fabrica v0.4.16 tag each left the tree clean. |
| Boot delivery and inventory | The integration suite verified identifier lookup, configuration selection, unknown-node fallback, cache behavior, and rendered iPXE output. The race suite covered decommissioning, failed or incomplete inventory, restart, and reactivation. |
| Legacy BSS compatibility | The published ochami v0.11.0 binary added, partially updated, and deleted boot parameters through the legacy API on disposable storage. |
| Inbound authentication and HSM | Local TokenSmith v0.4.2 issued tokens accepted by the Go SDK, generated CLI, and ochami v0.11.0. An otherwise valid token with the wrong audience was rejected. Outbound HSM token exchange, inventory sync, and tokenless boot with the inventory provider unavailable passed. |
| Generated client safety | The SDK probe verified resource-ID encoding. The generated CLI preserved the existing BMC spec after rejecting bare input, applied a valid spec envelope, showed the ETag, accepted a matching `If-Match`, and rejected a stale `If-Match` without changing stored data. |
| Upgrade and restore | A real v0.3.3 binary seeded a disposable file store. The candidate retained the BMC, Node, and BootConfiguration identities and selected iPXE content. Legacy IDs and newly created TypeIDs both survived restart. Restoring the pre-upgrade backup with v0.3.3 recovered the original data and boot behavior. |
| ARM64 runtime image | The candidate built using the release Dockerfile and ran as its non-root user with an isolated temporary data volume. Health and metrics returned HTTP 200, and shutdown completed. |

From the tested integration checkout, rerun the repository checks with the
tagged module and Go toolchain:

```sh
export GOTOOLCHAIN=go1.27.4
make build generate-check
make test test-integration vet lint reuse
git diff --check
```

## Remaining release qualification

RPM/Quadlet installation and startup still require a test on the exact release
candidate. The authentication probes used loopback endpoints and disposable
credentials. Qualify the packaged verifier configuration and site HTTPS,
OIDC, and mTLS flows before rollout. Track that work in
[#77](https://github.com/OpenCHAMI/boot-service/issues/77) and
[#79](https://github.com/OpenCHAMI/boot-service/issues/79).

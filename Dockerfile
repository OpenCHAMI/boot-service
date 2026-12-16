# SPDX-FileCopyrightText: © 2025 OpenCHAMI a Series of LF Projects, LLC
#
# SPDX-License-Identifier: MIT
FROM alpine:3

WORKDIR /app

ARG TARGETPLATFORM

# With GoReleaser dockers_v2, binaries are available under $TARGETPLATFORM/.
COPY $TARGETPLATFORM/boot-server /usr/local/bin/boot-server

# nonroot of previous gcr.io/distroless/static-debian12
USER 65532:65532
EXPOSE 8080 9090

# Deployments can probe /health from outside the container.

ENTRYPOINT ["/usr/local/bin/boot-server"]
CMD ["serve"]

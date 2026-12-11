# Both build stages run on the builder's own platform; only the final binary is
# compiled for the target, so a multi-platform build needs no emulation.
FROM --platform=$BUILDPLATFORM node:26.13.1-alpine@sha256:6bd9ab43c0ec0190ca7b2d193906cb8b7edf6e7f4afa43ddeccd6452710bffb5 AS frontend
WORKDIR /src/web
# .npmrc carries ignore-scripts=true; the flag says it again where it is read.
COPY web/package.json web/package-lock.json web/.npmrc ./
RUN npm ci --ignore-scripts --no-audit --no-fund
COPY web/ ./
RUN npm run build

FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine@sha256:373193bcdbf03ded14f4fce730caddd5fd877bebf719d7829c50a75589e45c8d AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=frontend /src/web/dist ./web/dist
RUN go run ./cmd/edition -out /edition
# The context has no .git, so the builder states the source: scripts/build-image.sh
# passes the commit and whether the tree had changes. Left empty, the image
# reports revision "unknown" and no modified field. The version is the
# release's, from its tag (GATEWAY_VERSION, set by the release build), else
# the NPX package's, as in the native build scripts.
# -s -w drop the symbol table and DWARF (about 13 MB of the compressed image):
# panic stack traces and pprof keep function, file and line from the runtime's
# own tables; only a debugger attached to the shipped binary loses symbols.
ARG GATEWAY_VERSION=""
ARG GATEWAY_REVISION=""
ARG GATEWAY_MODIFIED=""
ARG TARGETOS
ARG TARGETARCH
RUN case "$GATEWAY_MODIFIED" in ""|true|false) ;; *) echo "GATEWAY_MODIFIED must be true, false or empty" >&2; exit 1;; esac \
 && version=${GATEWAY_VERSION:-$(sed -n 's/^ *"version": *"\([^"]*\)".*/\1/p' deploy/npx/package.json)} \
 && test -n "$version" \
 && CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -buildvcs=false \
    -ldflags "-s -w -X main.version=$version -X main.revision=$GATEWAY_REVISION -X main.modified=$GATEWAY_MODIFIED" \
    -o /gateway ./cmd/gateway

FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
COPY --from=build /gateway /gateway
COPY --from=build /edition/config/gateway.yaml /etc/gateway/config.yaml
COPY --from=build /edition/config/edition-defaults.json /etc/gateway/edition-defaults.json
# Notices of the Codex CLI catalog embedded in the binary (Apache-2.0).
COPY --from=build /src/internal/gateway/third_party/codex/LICENSE /src/internal/gateway/third_party/codex/NOTICE /src/internal/gateway/third_party/codex/SOURCE.json /usr/share/doc/m7gtw/third_party/codex/
# What a registry and `docker inspect` show about the image. The
# version and revision are stated by the release build, which knows them, and
# it restates the source from the repository it ran in.
LABEL org.opencontainers.image.title="m7gtw" \
      org.opencontainers.image.description="m7gtw, a self-hosted AI gateway" \
      org.opencontainers.image.vendor="m7gtw" \
      org.opencontainers.image.authors="contact@m7gtw.com" \
      org.opencontainers.image.url="https://m7gtw.com" \
      org.opencontainers.image.source="https://github.com/m7gtw/gateway"
WORKDIR /
# The distroless nonroot user, stated explicitly.
USER 65532:65532
ENV GATEWAY_CONFIG=/etc/gateway/config.yaml
EXPOSE 8080
ENTRYPOINT ["/gateway"]

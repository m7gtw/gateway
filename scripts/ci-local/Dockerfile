# The isolated runner: the clean Linux machine the public gate and the
# local gate run on, with every tool they use already inside, so a run needs
# the network only to fetch the Go modules and npm packages its tree locks.
# Every stage is pinned by tag and digest; scripts/sandbox.py --self-test holds
# the versions to go.mod's toolchain, the root Dockerfile's Node and the
# pipeline's Python, so a bump there fails the gate until this file follows.
#
# scripts/sandbox.py builds it from a context it writes itself, from the
# main checkout (the harness) alone, never from a tree under test: this file,
# the tool locks and installers (scripts/ci-tools.lock.json,
# scripts/security-inputs.lock.json, scripts/install-ci-tools.py,
# scripts/install-security-tools.sh, scripts/check-malicious-packages.py,
# scripts/openapi-validation-requirements.lock) and a package lock with only
# the console's Playwright. Nothing else of the repository and no credential
# is in the context; the image is named by the hash of that context and run
# by its image ID. The build runs in a BuildKit container whose only way out
# is the harness's allowlist proxy (sandbox.py build_image, BUILD_HOSTS); the
# proxy reaches RUN steps as the predefined HTTPS_PROXY build arguments.
# One definition for linux/amd64 and linux/arm64
# (TARGETARCH; Go and the tools by checksum per platform).
FROM golang:1.27.5-bookworm@sha256:d4287285014a0f2664e06158c254c19ac707abbdc2120e66cf6a5b6b6d29ed8f AS go
FROM node:26.13.1-bookworm-slim@sha256:0042e17d232a87a2cd485be1da7900fca4d10a4ad11b29e9285da1d2e54798c9 AS node
FROM docker:29.8.2-cli@sha256:35cfcf893c20f2931f4909151b5407aaaeab711277de7ce8b8f521f095d54c32 AS docker
FROM python:3.14.7-bookworm@sha256:bfb689a7986adc6d5f16722e06c78e755efe4062e56276715fef450cbad09436
COPY --from=go /usr/local/go /usr/local/go
# Node with its package manager links beside it.
COPY --from=node /usr/local/bin/ /usr/local/bin/
COPY --from=node /usr/local/lib/node_modules /usr/local/lib/node_modules
# The Docker client and Compose, for the checks that validate Compose files
# offline (docker compose config). The runner never has a Docker socket:
# any command that needs a daemon fails.
COPY --from=docker /usr/local/bin/docker /usr/local/bin/docker
COPY --from=docker /usr/local/libexec/docker/cli-plugins/docker-compose /usr/local/libexec/docker/cli-plugins/docker-compose
# jq, which the hosted runner's image brings and the console's curl-example
# tests run: the release binary of both architectures by checksum, the
# build's own installed.
ARG TARGETARCH
ADD --checksum=sha256:5942c9b0934e510ee61eb3e30273f1b3fe2590df93933a93d7c58b81d19c8ff5 https://github.com/jqlang/jq/releases/download/jq-1.7.1/jq-linux-amd64 /opt/jq/jq-amd64
ADD --checksum=sha256:4dd2d8a0661df0b22f1bb9a1f9830f06b6f3b8f7d91211a1ef5d7c4f06a8b4a5 https://github.com/jqlang/jq/releases/download/jq-1.7.1/jq-linux-arm64 /opt/jq/jq-arm64
RUN install -m 0755 "/opt/jq/jq-${TARGETARCH}" /usr/local/bin/jq
ENV PATH=/usr/local/go/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin \
    NO_COLOR=1 PYTHONDONTWRITEBYTECODE=1 GOTOOLCHAIN=local

# Chromium and WebKit for the site's browser specs and the console's browser
# suite, at the console's locked Playwright (the package lock holds only it,
# with the console's integrity hashes), with their system libraries.
# Debian's archive over HTTPS (the proxy tunnels port 443 only; the packages
# are verified by the archive keyring either way), apt told of the proxy
# for this step alone. The browsers come from Playwright's CDN, verified by
# TLS alone (playwright install checks no hash): the one download of this
# build no pin covers. The allowlist limits where the build fetches from; it
# does not stop a step sending data to an allowed host.
COPY playwright/ /tmp/playwright/
WORKDIR /tmp/playwright
RUN sed -i 's|http://deb.debian.org|https://deb.debian.org|' /etc/apt/sources.list.d/debian.sources \
 && if [ -n "${HTTPS_PROXY:-}" ]; then printf 'Acquire::https::Proxy "%s";\n' "$HTTPS_PROXY" >/etc/apt/apt.conf.d/90build-proxy; fi \
 && npm ci --ignore-scripts --no-audit --no-fund \
 && PLAYWRIGHT_BROWSERS_PATH=/opt/ms-playwright ./node_modules/.bin/playwright install --with-deps chromium webkit \
 && rm -rf /tmp/playwright /root/.npm /var/lib/apt/lists/* /etc/apt/apt.conf.d/90build-proxy

# The pinned tools, each installer verifying its lock (module checksums,
# release digests): helm and kubectl, gitleaks and actionlint, the locked
# OpenAPI validator, the security scanners and dead code checks with the
# malicious-packages snapshot. The gate finds them at
# ~/.cache/m7gtw-tooling, which the runner links to /opt/m7gtw-tooling.
COPY scripts/ /tmp/tools/scripts/
WORKDIR /tmp/tools
RUN export GOCACHE=/tmp/tools/go-build GOPATH=/tmp/tools/go \
 && python3 scripts/install-ci-tools.py --dir /opt/m7gtw-tooling/ci-bin helm kubectl \
 && python3 scripts/install-ci-tools.py --dir /opt/m7gtw-tooling/hygiene-bin gitleaks actionlint \
 && python3 -m venv /opt/m7gtw-tooling/openapi \
 && /opt/m7gtw-tooling/openapi/bin/python -m pip install --quiet --disable-pip-version-check --no-cache-dir \
      --require-hashes --only-binary=:all: -r scripts/openapi-validation-requirements.lock \
 && SECURITY_TOOLS=/opt/m7gtw-tooling/bin sh scripts/install-security-tools.sh \
 && chmod -R a+rX /opt/m7gtw-tooling \
 && chmod -R u+w /tmp/tools && rm -rf /tmp/tools
# The step above removed its own working directory.
WORKDIR /

# An unprivileged user like the hosted runner's: a test that expects a
# permission to be refused behaves differently for root. Its home is a
# tmpfs at run time. The caches live outside it, at /cache, each a named
# volume at run time; their directories exist with the user's ownership so a
# new volume starts writable (a volume mounted inside the tmpfs home would
# make its parent root's).
RUN useradd --create-home --uid 1001 --shell /bin/bash runner \
 && install -d -o runner -g runner /src /out /cache/gomod /cache/go-build /cache/staticcheck /cache/npm /cache/records
ENV PATH=/usr/local/go/bin:/home/runner/go/bin:/opt/m7gtw-tooling/ci-bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin \
    PLAYWRIGHT_BROWSERS_PATH=/opt/ms-playwright \
    GOCACHE=/cache/go-build GOMODCACHE=/cache/gomod npm_config_cache=/cache/npm STATICCHECK_CACHE=/cache/staticcheck
USER runner
WORKDIR /src

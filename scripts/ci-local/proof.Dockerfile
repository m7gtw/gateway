# The proof image: the second, clean container that reproduces a formatter's
# change before it reaches the development machine (scripts/sandbox.py
# prove_formats), and that runs the other steps whose result this machine
# trusts (the knowledge-index diff, the Semgrep trees, go mod verify).
#
# Built ONLY from this file of the main checkout's harness, with an empty
# build context: the base images pinned by digest (the same pins as the
# runner's Dockerfile; scripts/test_host_isolation.py keeps them equal), and
# no tree input, no lock, no installer, no RUN of downloaded code. The
# runner's image, which a change's locks and installers build as root, can
# never stand in for it.
FROM golang:1.27.4-bookworm@sha256:ce59b41415e2524ae99926fe1f37ce48ba8c194dcbd2a56a65436cdcefa2bd34 AS go
FROM node:26.13.1-bookworm-slim@sha256:0042e17d232a87a2cd485be1da7900fca4d10a4ad11b29e9285da1d2e54798c9 AS node
FROM python:3.14.7-bookworm@sha256:bfb689a7986adc6d5f16722e06c78e755efe4062e56276715fef450cbad09436
COPY --from=go /usr/local/go /usr/local/go
COPY --from=node /usr/local/bin/ /usr/local/bin/
COPY --from=node /usr/local/lib/node_modules /usr/local/lib/node_modules
RUN useradd --create-home --uid 1001 --shell /bin/bash runner \
 && install -d -o runner -g runner /src /out /cache/gomod
ENV PATH=/usr/local/go/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin \
    NO_COLOR=1 PYTHONDONTWRITEBYTECODE=1 GOTOOLCHAIN=local GOFLAGS=-mod=readonly GOPROXY=off
USER runner

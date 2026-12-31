# =============================================================================
# Pneumatube - multi-stage Dockerfile
# =============================================================================
#
# Four images come from this file:
#   runner         the TypeScript and JavaScript sandbox: the static pneumatube binary and the
#                  pinned Deno, serving `pneumatube runner --engines deno` on port 7600. Run it
#                  with no network route out.
#   runner-python  the Python sandbox: the pneumatube binary, a Python interpreter and the pinned
#                  pydantic-monty (Monty), serving `pneumatube runner --engines python` on port
#                  7600. Run it the same way.
#   dispatcher     the pneumatube binary alone, serving `pneumatube serve` over HTTP. It holds
#                  the credentials and is the only image that should have network access.
#   fake-upstream  the bundled fake MCP server (cmd/fakemcp), so the compose example can be tried
#                  without a real tool server. It is a demonstration aid, not part of the product.
#
# Build one with `docker build --target runner .` or all with `make docker`.
# The VERSION defaults match internal/version/version.go. Make passes the resolved
# development or release version explicitly.
# Base images are pinned by digest. To move a pin, pull the new tag, read its digest with
# `docker buildx imagetools inspect <image>:<tag>` and change it here; rebuild and rerun the
# container tests (`PNEUMATUBE_DOCKER_TESTS=1 go test ./internal/remote/`).
# =============================================================================

ARG GO_IMAGE=golang:1.26.12-alpine@sha256:d8fb4fff81351d1107e8cf6e1e542e556dcb78bb55e70631c65813e4a4e685dd
ARG FETCH_IMAGE=alpine:3.23@sha256:fd791d74b68913cbb027c6546007b3f0d3bc45125f797758156952bc2d6daf40
# Deno is a glibc binary, so the runner needs a glibc base. distroless/cc has no shell.
ARG RUNNER_BASE_IMAGE=gcr.io/distroless/cc-debian13:nonroot@sha256:147226966a55b5d45e282d5c504872f2b0abcc2ef2a3a7eba44f8e175f872bdd
# Monty is installed by a Debian Python 3.13 and run by the distroless Python 3.13 below; the
# compiled wheel is for the cp313 ABI, so the two must stay on the same minor version.
ARG PYTHON_BUILD_IMAGE=python:3.13-slim-trixie@sha256:7249d5587b78209a006dc4a3b5340678f84ea729239193aa559962cd8c1fce50
ARG PYTHON_RUNNER_BASE_IMAGE=gcr.io/distroless/python3-debian13:nonroot@sha256:ea9e345788506e3b546f48ac256f461ab4c98bd08360878ae27fb1ec500304f0
ARG DISPATCHER_BASE_IMAGE=gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5

# -----------------------------------------------------------------------------
# Stage 1: build the static binary
# -----------------------------------------------------------------------------
FROM --platform=$BUILDPLATFORM ${GO_IMAGE} AS build
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=1.0.0
WORKDIR /src
COPY go.mod go.sum* ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 GOOS="${TARGETOS:-linux}" GOARCH="${TARGETARCH:-amd64}" \
    go build -trimpath -buildvcs=false -ldflags "-s -w -X github.com/maxfield-allison/pneumatube/internal/version.Version=${VERSION}" \
    -o /out/pneumatube ./cmd/pneumatube && \
    CGO_ENABLED=0 GOOS="${TARGETOS:-linux}" GOARCH="${TARGETARCH:-amd64}" \
    go build -trimpath -buildvcs=false -ldflags "-s -w" -o /out/fakemcp ./cmd/fakemcp

# -----------------------------------------------------------------------------
# Stage 2: fetch Deno and check its SHA-256
# The version and hashes must match DENO_VERSION and DENO_SHA256 in the Makefile; a test
# (cmd/pneumatube/pins_test.go) fails when they differ. To move the pin, see the Makefile.
# -----------------------------------------------------------------------------
FROM --platform=$BUILDPLATFORM ${FETCH_IMAGE} AS deno
ARG TARGETARCH
ARG DENO_VERSION=2.9.8
ARG DENO_SHA256_AMD64=e890975bc2549807bbcc0b584ffafda72cc7c93349dd99c80483dd784f6c4609
ARG DENO_SHA256_ARM64=d49596c20b9788cf8f5d8ddf644103d4bde56ed239753f0bdb92ba9361d51905
COPY licenses/deno/ /out/licenses/
RUN set -eu; \
    case "${TARGETARCH}" in \
      amd64) target=x86_64-unknown-linux-gnu; sum="${DENO_SHA256_AMD64}" ;; \
      arm64) target=aarch64-unknown-linux-gnu; sum="${DENO_SHA256_ARM64}" ;; \
      *) echo "no pinned Deno archive for ${TARGETARCH}" >&2; exit 1 ;; \
    esac; \
    grep -Fx "Deno v${DENO_VERSION}" /out/licenses/PINS; \
    grep -Fx "${sum}  deno-${target}.zip" /out/licenses/PINS; \
    wget --quiet --output-document=/tmp/deno.zip \
      "https://github.com/denoland/deno/releases/download/v${DENO_VERSION}/deno-${target}.zip"; \
    echo "${sum}  /tmp/deno.zip" | sha256sum -c -; \
    unzip -q /tmp/deno.zip deno -d /out; \
    chmod 0755 /out/deno

# -----------------------------------------------------------------------------
# Stage 3: install pydantic-monty with hash checking
# requirements-monty.txt pins the exact version and the SHA-256 of every file; pip refuses
# anything else, and --only-binary refuses to build from source. The wheels bring the monty
# worker binary (into /opt/monty/bin) and the Python bindings (into /opt/monty/site-packages).
# -----------------------------------------------------------------------------
FROM --platform=$BUILDPLATFORM ${PYTHON_BUILD_IMAGE} AS monty
ARG TARGETARCH
COPY requirements-monty.txt /tmp/requirements-monty.txt
RUN set -eu; \
    case "${TARGETARCH}" in \
      amd64) platform=manylinux_2_28_x86_64 ;; \
      arm64) platform=manylinux_2_28_aarch64 ;; \
      *) echo "no pinned pydantic-monty wheel for ${TARGETARCH}" >&2; exit 1 ;; \
    esac; \
    pip install --no-cache-dir --disable-pip-version-check --require-hashes --only-binary :all: \
      --platform "${platform}" --implementation cp --python-version 3.13 \
      --target /opt/monty/site-packages -r /tmp/requirements-monty.txt; \
    mkdir -p /opt/monty/bin; \
    mv /opt/monty/site-packages/bin/monty /opt/monty/bin/monty; \
    rm -rf /opt/monty/site-packages/bin

# -----------------------------------------------------------------------------
# Stage 4: the dispatcher image
# No health check in the image: the endpoint wants a bearer token and the image has no shell, so
# the compose example checks the dispatcher with `pneumatube check` against its own configuration.
# -----------------------------------------------------------------------------
FROM ${DISPATCHER_BASE_IMAGE} AS dispatcher
ARG VERSION=1.0.0
LABEL org.opencontainers.image.title="pneumatube-dispatcher" \
      org.opencontainers.image.description="Pneumatube dispatcher: serves tools to models and runs scripts through a runner" \
      org.opencontainers.image.version="${VERSION}"
COPY --from=build /out/pneumatube /usr/local/bin/pneumatube
COPY LICENSE NOTICE THIRD_PARTY_NOTICES /usr/share/doc/pneumatube/
USER 65532:65532
EXPOSE 8787
ENTRYPOINT ["/usr/local/bin/pneumatube"]

# -----------------------------------------------------------------------------
# Stage 5: the TypeScript and JavaScript runner image
# Everything the runner writes goes to /tmp (the supervisor's private directory and Deno's
# cache), so the root filesystem can be read-only with a tmpfs on /tmp.
# -----------------------------------------------------------------------------
FROM ${RUNNER_BASE_IMAGE} AS runner
ARG VERSION=1.0.0
LABEL org.opencontainers.image.title="pneumatube-runner" \
      org.opencontainers.image.description="Pneumatube runner: runs model-written scripts in a Deno sandbox, no network or credentials" \
      org.opencontainers.image.version="${VERSION}"
COPY --from=deno /out/deno /usr/local/bin/deno
COPY --from=deno /out/licenses/ /usr/share/licenses/deno/
COPY --from=build /out/pneumatube /usr/local/bin/pneumatube
ENV PNEUMATUBE_DENO=/usr/local/bin/deno \
    TMPDIR=/tmp \
    HOME=/tmp \
    DENO_DIR=/tmp/deno
COPY LICENSE NOTICE THIRD_PARTY_NOTICES /usr/share/doc/pneumatube/
USER 65532:65532
EXPOSE 7600
# The probe assumes the default port; change it here if the command's --listen changes.
HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 \
    CMD ["/usr/local/bin/pneumatube", "runner", "--probe", "127.0.0.1:7600"]
ENTRYPOINT ["/usr/local/bin/pneumatube"]
CMD ["runner", "--listen", ":7600", "--engines", "deno"]

# -----------------------------------------------------------------------------
# Stage 6: the Python runner image
# The same shape as the Deno runner: no shell, non-root, writes only to /tmp. The program runs
# Python with -I, so nothing in its environment or working directory reaches the import path.
# -----------------------------------------------------------------------------
FROM ${PYTHON_RUNNER_BASE_IMAGE} AS python-base
FROM python-base AS runner-python
ARG VERSION=1.0.0
LABEL org.opencontainers.image.title="pneumatube-runner-python" \
      org.opencontainers.image.description="Pneumatube Python runner: runs model-written scripts in a Monty sandbox, no network or credentials" \
      org.opencontainers.image.version="${VERSION}"
COPY --from=monty /opt/monty/bin/monty /usr/local/bin/monty
COPY --from=monty /opt/monty/site-packages /usr/local/lib/python3.13/dist-packages
COPY licenses/monty/ /usr/share/licenses/monty/
# Resolve the base's python3.13-venv documentation symlink using the same source package's text.
COPY --from=python-base /usr/share/doc/python3.13-minimal/copyright /usr/share/doc/python3.13/copyright
COPY --from=build /out/pneumatube /usr/local/bin/pneumatube
ENV PNEUMATUBE_PYTHON=/usr/bin/python3 \
    MONTY_BIN=/usr/local/bin/monty \
    TMPDIR=/tmp
COPY LICENSE NOTICE THIRD_PARTY_NOTICES /usr/share/doc/pneumatube/
USER 65532:65532
EXPOSE 7600
# The probe assumes the default port; change it here if the command's --listen changes.
HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 \
    CMD ["/usr/local/bin/pneumatube", "runner", "--probe", "127.0.0.1:7600"]
ENTRYPOINT ["/usr/local/bin/pneumatube"]
CMD ["runner", "--listen", ":7600", "--engines", "python"]

# -----------------------------------------------------------------------------
# Stage 7: the fake upstream, for the compose example's demo profile
# Invented data and no credentials. It has no health check because the image has no shell and
# the program has no probe command; the dispatcher's own check shows whether it answers.
# Leave HEALTHCHECK out: with `HEALTHCHECK NONE`, `up --wait` fails on older Compose versions.
# -----------------------------------------------------------------------------
FROM ${DISPATCHER_BASE_IMAGE} AS fake-upstream
ARG VERSION=1.0.0
LABEL org.opencontainers.image.title="pneumatube-fake-upstream" \
      org.opencontainers.image.description="A fake MCP server with invented data, for trying Pneumatube without a real tool server" \
      org.opencontainers.image.version="${VERSION}"
COPY --from=build /out/fakemcp /usr/local/bin/fakemcp
COPY LICENSE NOTICE THIRD_PARTY_NOTICES /usr/share/doc/pneumatube/
USER 65532:65532
EXPOSE 8099
ENTRYPOINT ["/usr/local/bin/fakemcp"]
CMD ["-addr", ":8099"]

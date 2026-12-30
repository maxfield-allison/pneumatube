# Build from the repository root: docker build -f deploy/cpython/Dockerfile .
# A one-shot guest image, not a TCP service. It MUST run through a qualified gVisor launcher.
ARG PYTHON_BASE=gcr.io/distroless/python3-debian13:nonroot@sha256:ea9e345788506e3b546f48ac256f461ab4c98bd08360878ae27fb1ec500304f0
FROM ${PYTHON_BASE} AS python-base
FROM python-base AS runner-cpython
# Keep the default equal to internal/version/version.go.
ARG VERSION=1.0.0
LABEL org.opencontainers.image.title="pneumatube-cpython-guest" \
      org.opencontainers.image.description="Full CPython guest; requires external gVisor isolation and a validating adapter" \
      org.opencontainers.image.version="${VERSION}"
COPY internal/runner/cpython/guest.py /opt/pneumatube/guest.py
COPY LICENSE NOTICE THIRD_PARTY_NOTICES /usr/share/doc/pneumatube/
# Resolve the base's python3.13-venv documentation symlink using the same source package's text.
COPY --from=python-base /usr/share/doc/python3.13-minimal/copyright /usr/share/doc/python3.13/copyright
USER 65532:65532
WORKDIR /tmp
# One process per run, stdin/stdout framing; no long-lived service to probe.
HEALTHCHECK NONE
ENTRYPOINT ["/usr/bin/python3", "-I", "-u", "/opt/pneumatube/guest.py"]

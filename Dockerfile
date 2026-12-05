# The provider's controller image: a multi-stage build from base images pinned by digest, the same on every host.
# The final stage is distroless static, non-root, with the one binary. The Anthropic Terraform provider runs in
# process, so the image holds no Terraform CLI. No ANTHROPIC_* variable is set here: the API key and base URL come
# from a ProviderConfig's Secret.
#
# The Go build runs on the build host's own architecture and cross-compiles (GOOS and GOARCH from the platform
# arguments BuildKit sets), so a multi-platform build (hack/release/release.sh) never emulates the compiler. A plain
# `docker build` (make image) targets the host's platform.
#
# The builder's Go is go.mod's go version: the build stage refuses any other, so a bump of one without the other fails
# here rather than building with a Go nobody tested.

FROM --platform=$BUILDPLATFORM golang:1.27.4@sha256:6c84d962396dfb090cedb41e7ec9e9f979888641bb159a317a2bcb11c4f99bd5 AS build
ARG TARGETOS
ARG TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN want="go$(sed -n 's/^go //p' go.mod)" && have=$(go env GOVERSION) && \
    { [ "${have}" = "${want}" ] || { echo "builder is ${have}; go.mod wants ${want}" >&2; exit 1; }; }
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
ARG VERSION=dev
# GOFLAGS is cleared and GOENV=off so nothing in the environment can change the build (tags, -mod, a `go env -w`
# file).
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    GOFLAGS= GOENV=off CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath \
      -ldflags "-s -w -X github.com/agentkourier/provider-claude-managed-agents/internal/version.Version=${VERSION}" \
      -o /out/provider ./cmd/provider

FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
# The labels every build carries. The release script adds org.opencontainers.image.revision, .version and .created,
# and the same set as annotations on a multi-platform index (where GHCR reads the source repository).
LABEL org.opencontainers.image.source="https://github.com/agentkourier/provider-claude-managed-agents" \
      org.opencontainers.image.title="provider-claude-managed-agents" \
      org.opencontainers.image.description="Crossplane provider for Claude Managed Agents. Not an Anthropic or Upbound product." \
      org.opencontainers.image.licenses="Apache-2.0"
COPY --from=build /out/provider /usr/local/bin/provider
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/provider"]

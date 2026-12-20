# The image every repository's baseline workflow runs, referenced there by
# digest: fleet-baseline and the scanners it drives, each at a pinned release.
# Built from the repository root: docker build -f fleet/Dockerfile .

FROM golang:1.27.5-trixie@sha256:9e90ede802d84ae4c908cea5ebd9751386bd5c925d94e51c45b38844341e4e50 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/fleet-baseline cmd/fleet-baseline
COPY internal internal
RUN CGO_ENABLED=0 go build -trimpath -o /out/fleet-baseline ./cmd/fleet-baseline

FROM ghcr.io/zizmorcore/zizmor:1.32.0@sha256:3014cc8f68f663935f69b3c3e0e41f5ce102b268d97db13db0f62208747f860d AS zizmor

FROM ghcr.io/gitleaks/gitleaks:v8.30.1@sha256:c00b6bd0aeb3071cbcb79009cb16a60dd9e0a7c60e2be9ab65d25e6bc8abbb7f AS gitleaks

FROM debian:trixie-slim@sha256:353279db7fe205451ab3aaf24621c31ce51c344b72fc8a1e9e8003dc03833747
RUN apt-get update \
  && apt-get install --yes --no-install-recommends ca-certificates git \
  && rm -rf /var/lib/apt/lists/*
COPY --from=zizmor /usr/bin/zizmor /usr/local/bin/zizmor
COPY --from=gitleaks /usr/bin/gitleaks /usr/local/bin/gitleaks
COPY --from=build /out/fleet-baseline /usr/local/bin/fleet-baseline
# Fails the build when a copied binary cannot run on this base.
RUN zizmor --version && gitleaks version && git --version
ENTRYPOINT ["/usr/local/bin/fleet-baseline"]

# The image every repository's baseline workflow runs, referenced there by
# digest: fleet-baseline and the scanners it drives, each at a pinned release.
# Built from the repository root: docker build -f fleet/Dockerfile .

FROM golang:1.27.5-trixie AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/fleet-baseline cmd/fleet-baseline
COPY internal internal
RUN CGO_ENABLED=0 go build -trimpath -o /out/fleet-baseline ./cmd/fleet-baseline

FROM ghcr.io/zizmorcore/zizmor:1.32.0 AS zizmor

FROM ghcr.io/gitleaks/gitleaks:v8.30.1 AS gitleaks

FROM debian:trixie-slim
RUN apt-get update \
  && apt-get install --yes --no-install-recommends ca-certificates git \
  && rm -rf /var/lib/apt/lists/*
COPY --from=zizmor /usr/bin/zizmor /usr/local/bin/zizmor
COPY --from=gitleaks /usr/bin/gitleaks /usr/local/bin/gitleaks
COPY --from=build /out/fleet-baseline /usr/local/bin/fleet-baseline
# Fails the build when a copied binary cannot run on this base.
RUN zizmor --version && gitleaks version && git --version
ENTRYPOINT ["/usr/local/bin/fleet-baseline"]

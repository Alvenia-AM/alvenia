# SPDX-License-Identifier: EUPL-1.2
# Go cross-compiles for the target from the build platform, so a multi-architecture image needs no emulation
FROM --platform=$BUILDPLATFORM golang:1.27@sha256:6c84d962396dfb090cedb41e7ec9e9f979888641bb159a317a2bcb11c4f99bd5 AS build
ARG VERSION=dev
ARG TARGETOS
ARG TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
ENV CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH
# The shell-less base cannot mkdir: the blob root is made here and copied with its owner
RUN go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /alvenia ./cmd/alvenia && mkdir -p /out/data/blobs

# Static binary on a shell-less base that still carries the CA certificates the proxied remotes need
FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
COPY --from=build /alvenia /alvenia
COPY --from=build --chown=65532:65532 /out/data /data
# The blob root: every file blob store lives in this volume
ENV ALVENIA_BLOB_ROOT=/data/blobs
VOLUME ${ALVENIA_BLOB_ROOT}
# The nonroot user of the base image, stated here so the image does not depend on its tag to drop root
USER 65532:65532
EXPOSE 8081
HEALTHCHECK --interval=30s --timeout=5s CMD ["/alvenia", "healthcheck"]
ENTRYPOINT ["/alvenia"]
CMD ["serve"]

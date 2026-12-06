ARG GO_IMAGE=golang:1
FROM --platform=$BUILDPLATFORM ${GO_IMAGE} AS build
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
ENV GOTOOLCHAIN=local CGO_ENABLED=0
WORKDIR /src
COPY . .
RUN --network=none GOOS="$TARGETOS" GOARCH="$TARGETARCH" go build -trimpath -buildvcs=false -ldflags="-s -w -buildid= -X main.version=$VERSION" -o /out/dirlist .

FROM scratch
ARG VERSION=dev
ARG REVISION
LABEL org.opencontainers.image.source="https://github.com/bpineau/dirlist" \
      org.opencontainers.image.revision="$REVISION" \
      org.opencontainers.image.version="$VERSION"
COPY --from=build /out/dirlist /dirlist
USER 65534:65534
ENTRYPOINT ["/dirlist"]

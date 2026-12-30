# The HTTPS port of a control plane in a cluster, with the console.
# The context is the repository.
FROM --platform=$BUILDPLATFORM golang:1.26-bookworm AS build
ARG TARGETOS TARGETARCH VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN VERSION=$VERSION web/build.sh /site console
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH VERSION=$VERSION hack/build.sh /out ./cmd/uncontained-gateway

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /site /site
COPY --from=build /out/ /usr/local/bin/
EXPOSE 8443
ENTRYPOINT ["/usr/local/bin/uncontained-gateway"]

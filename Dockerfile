# The control plane: the generic apiserver with embedded etcd, its
# controllers and the CRDs, in one static binary.
FROM --platform=$BUILDPLATFORM golang:1.26-bookworm AS build
ARG TARGETOS TARGETARCH VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH VERSION=$VERSION hack/build.sh /out ./cmd/uncontained-apiserver ./cmd/kubectl-uncontained

FROM gcr.io/distroless/static-debian12
COPY --from=build /out/ /usr/local/bin/
VOLUME /data
EXPOSE 6443
ENTRYPOINT ["/usr/local/bin/uncontained-apiserver", "--data-dir=/data/pki", "--embedded-etcd-dir=/data/etcd"]

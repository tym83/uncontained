# A Linux machine in a pod: the agent, and a small system for the programs
# that it runs. The context is the repository.
FROM --platform=$BUILDPLATFORM golang:1.26-bookworm AS build
ARG TARGETOS TARGETARCH VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH VERSION=$VERSION hack/build.sh /out ./cmd/uncontained-agent

FROM alpine:3.23
RUN apk add --no-cache tini
COPY --from=build /out/uncontained-agent /usr/local/bin/
COPY cmd/uncontained-agent/machine.sh /usr/local/bin/machine
USER 65532:65532
ENTRYPOINT ["/sbin/tini", "--", "/usr/local/bin/machine"]

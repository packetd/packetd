FROM golang:1.27.5-bookworm@sha256:d545147393d9f53226bb60624f0f53a6173493c9d3eb456ec800e15b9152036e AS build
RUN apt-get update && apt-get install -y --no-install-recommends libpcap-dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG COMMIT
RUN echo "$COMMIT" | grep -Eq '^([0-9a-f]{40}|[0-9a-f]{64})$' || \
    { echo "Use make image or pass a full Git SHA with --build-arg COMMIT" >&2; exit 1; }
RUN make build COMMIT="$COMMIT" && \
    test "$(go version -m ./packetd | head -1 | awk '{print $2}')" = "go$(cat .github/go-version)"

FROM debian:bookworm-slim@sha256:8fc23199a66929a35c183c2592c022cd5a99f07fd512fc0e1b9cee4b7329fe2c
RUN apt-get update && apt-get install -y --no-install-recommends libpcap0.8 ca-certificates && rm -rf /var/lib/apt/lists/*
COPY --from=build /src/packetd /usr/local/bin/packetd
ENTRYPOINT ["packetd"]

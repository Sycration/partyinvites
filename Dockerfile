# syntax=docker/dockerfile:1
FROM --platform=$BUILDPLATFORM golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
COPY static ./static
ARG TARGETOS TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -buildvcs=false -ldflags="-s -w -buildid=" -o /out/partyinvites . \
    && mkdir /out/data \
    && touch -d @0 /out/partyinvites /out/data

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/partyinvites /partyinvites
# the nonroot user (65532) must be able to write the config and party data
COPY --from=build --chown=65532:65532 /out/data /data
# the default data directory, "data", is relative and resolves to /data
WORKDIR /
ENV PI_CONFIG=/data/config.json
VOLUME /data
EXPOSE 8080
ENTRYPOINT ["/partyinvites"]

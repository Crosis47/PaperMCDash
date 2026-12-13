FROM golang:1.26-alpine AS bridge-build
WORKDIR /src
COPY go.mod ./
COPY cmd/paper-terminal/ ./cmd/paper-terminal/
RUN CGO_ENABLED=0 go build -trimpath -o /out/paper-terminal ./cmd/paper-terminal

FROM scratch AS terminal-bridge
COPY --from=bridge-build /out/paper-terminal /paper-terminal

FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
COPY web/ ./web/
RUN CGO_ENABLED=0 go build -trimpath -o /out/papermcdash .

FROM alpine:3.23
RUN apk add --no-cache ca-certificates && addgroup -S updater && adduser -S -G updater updater && mkdir /data && chown updater:updater /data
COPY --from=build /out/papermcdash /usr/local/bin/papermcdash
USER updater
ENV PPU_LISTEN=0.0.0.0:8080 PPU_PLUGINS=/plugins PPU_DATA=/data
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/papermcdash"]

FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
COPY web/ ./web/
RUN CGO_ENABLED=0 go build -trimpath -o /out/paper-plugin-updater .

FROM alpine:3.23
RUN apk add --no-cache ca-certificates && addgroup -S updater && adduser -S -G updater updater && mkdir /data && chown updater:updater /data
COPY --from=build /out/paper-plugin-updater /usr/local/bin/paper-plugin-updater
USER updater
ENV PPU_LISTEN=0.0.0.0:8080 PPU_PLUGINS=/plugins PPU_DATA=/data
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/paper-plugin-updater"]

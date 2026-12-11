# wdd: the server. Built by ./build.sh (docker build -t wdd .).
FROM golang:1.27-trixie AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /wdd .

# alpine, not scratch: the start script sets the routes (ip, getent)
FROM alpine:3
RUN apk add --no-cache ca-certificates iproute2 musl-utils
COPY --from=build /wdd /usr/local/bin/wdd
COPY deploy/wdd-start /usr/local/bin/wdd-start
COPY web /srv/wdd/web
COPY plugins /srv/wdd/plugins
COPY skins /srv/wdd/skins
COPY extension /srv/wdd/extension
ENV WDD_WEB=/srv/wdd/web \
    WDD_PLUGINS=/srv/wdd/plugins \
    WDD_SKINS=/srv/wdd/skins \
    WDD_EXTENSION=/srv/wdd/extension \
    WDD_STATE=/state \
    TZ=Europe/Paris
VOLUME /state
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/wdd-start"]

FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "-s -w" -o /out/manis-server ./cmd/server

FROM alpine:3.20
RUN apk add --no-cache su-exec \
    && adduser -D -H -u 10001 manis \
    && mkdir -p /data \
    && chown manis:manis /data
COPY --from=build /out/manis-server /usr/local/bin/manis-server
COPY deploy/docker-entrypoint.sh /usr/local/bin/docker-entrypoint.sh
RUN chmod +x /usr/local/bin/docker-entrypoint.sh
VOLUME ["/data"]
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/docker-entrypoint.sh"]
CMD ["-addr", ":8080", "-data", "/data/manis-server.json"]

FROM golang:1.27-alpine AS build
WORKDIR /src
COPY . .
# rhapso-ui è in un repo privato: vendor/ va preparata prima della build (vedi README).
RUN CGO_ENABLED=0 GOWORK=off go build -mod=vendor -trimpath -ldflags="-s -w" -o /telegram-downloader .

FROM alpine:3.22
RUN apk add --no-cache ffmpeg tzdata ca-certificates && mkdir -p /db /data
COPY --from=build /telegram-downloader /usr/local/bin/telegram-downloader

EXPOSE 8080

HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
  CMD wget -qO- "http://127.0.0.1:${WEB_PORT:-8080}/health" >/dev/null || exit 1

CMD ["telegram-downloader"]

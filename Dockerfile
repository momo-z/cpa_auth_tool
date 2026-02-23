FROM golang:1.24-alpine AS builder
WORKDIR /build
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -ldflags="-s -w" -o cpa-auth-tool .

FROM alpine:3.21
RUN apk add --no-cache tzdata
COPY --from=builder /build/cpa-auth-tool /usr/local/bin/
COPY --from=builder /build/web /web
COPY --from=builder /build/config.json /etc/cpa-auth-tool/config.json
ENV WEB_DIR=/web
ENV CONFIG_PATH=/etc/cpa-auth-tool/config.json
ENV LOG_DIR=/data/logs
EXPOSE 8080
ENTRYPOINT ["cpa-auth-tool"]

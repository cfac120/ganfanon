# syntax=docker/dockerfile:1
# ---------- build stage ----------
FROM golang:1.26-alpine AS builder
WORKDIR /app
# 复制 workspace 根 go.work 及所有模块
COPY go.work go.work.sum ./
COPY pkg/ pkg/
COPY services/gateway/ services/gateway/
RUN cd services/gateway && go mod download
RUN cd services/gateway && CGO_ENABLED=0 GOOS=linux go build -o /out/gateway ./cmd/...

# ---------- run stage ----------
FROM alpine:3.21
RUN apk add --no-cache ca-certificates tzdata
COPY --from=builder /out/gateway /usr/local/bin/gateway
EXPOSE 8080
ENTRYPOINT ["gateway"]

# syntax=docker/dockerfile:1
# ---------- build stage ----------
FROM golang:1.26-alpine AS builder
WORKDIR /app
# 复制整个 workspace：go.work use 了全部 13 个模块，缺任何一个都会导致 workspace 加载失败。
# proto/gen 由构建前 `make proto`（本地）或 CI 的 buf generate 步骤生成，不提交 git。
COPY go.work go.work.sum ./
COPY pkg/ pkg/
COPY proto/ proto/
COPY services/ services/
RUN cd services/sourcing-svc && go mod download
RUN cd services/sourcing-svc && CGO_ENABLED=0 GOOS=linux go build -o /out/sourcing-svc ./cmd/...

# ---------- run stage ----------
FROM alpine:3.21
RUN apk add --no-cache ca-certificates tzdata && adduser -D -u 10001 app
COPY --from=builder /out/sourcing-svc /usr/local/bin/sourcing-svc
USER app
EXPOSE 8084
ENTRYPOINT ["sourcing-svc"]

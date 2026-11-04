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
RUN cd services/product-svc && go mod download
# CGO_ENABLED=1 + gcc/musl-dev：chai2010/webp（WebP 编码，PR7 / GC47）为 cgo 实现，
# 与 x/image（纯 Go）分工——x/image 的 webp 子包只解码不编码。
RUN apk add --no-cache gcc musl-dev
RUN cd services/product-svc && CGO_ENABLED=1 GOOS=linux go build -o /out/product-svc ./cmd/...

# ---------- run stage ----------
FROM alpine:3.21
RUN apk add --no-cache ca-certificates tzdata && adduser -D -u 10001 app
COPY --from=builder /out/product-svc /usr/local/bin/product-svc
USER app
EXPOSE 8082
ENTRYPOINT ["product-svc"]

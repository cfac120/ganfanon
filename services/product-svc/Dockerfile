# syntax=docker/dockerfile:1
# ---------- build stage ----------
FROM golang:1.26-alpine AS builder
# GOPROXY 由构建方注入（受限网络走国内镜像）；不传时保持 Go 默认，CI 行为不变。
ARG GOPROXY=https://proxy.golang.org,direct
ENV GOPROXY=${GOPROXY}
WORKDIR /app
# 复制整个 workspace：go.work use 了全部 11 个模块（pkg / proto / web / 8 个服务），缺任何一个都会导致 workspace 加载失败。
# proto/gen 由构建前 `make proto`（本地）或 CI 的 buf generate 步骤生成，不提交 git。
COPY go.work go.work.sum ./
COPY pkg/ pkg/
COPY proto/ proto/
COPY services/ services/
# web/：三端模板 + vendor 脚本 + 手写 JS 的 go:embed 模块（只被 gateway 使用，GW10 / ST12）；它在 go.work 内，
# 任何服务的 workspace 构建都要求该目录存在——构建上下文不得排除 web/。
COPY web/ web/
RUN --mount=type=cache,target=/go/pkg/mod cd services/product-svc && go mod download
# CGO_ENABLED=1 + gcc/musl-dev：chai2010/webp（WebP 编码，PR7 / GC47）为 cgo 实现，
# 与 x/image（纯 Go）分工——x/image 的 webp 子包只解码不编码。
RUN apk add --no-cache gcc musl-dev
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build cd services/product-svc && CGO_ENABLED=1 GOOS=linux go build -o /out/product-svc ./cmd/...

# ---------- run stage ----------
FROM alpine:3.21
# 运行阶段工作目录：compose 挂载 ./logs:/app/logs，LOG_DIR=./logs 须解析到 /app/logs；
# 缺省 / 会让非 root 用户在根目录 mkdir 失败（permission denied）。
WORKDIR /app
RUN apk add --no-cache ca-certificates tzdata && adduser -D -u 10001 app
COPY --from=builder /out/product-svc /usr/local/bin/product-svc
USER app
EXPOSE 8082
ENTRYPOINT ["product-svc"]

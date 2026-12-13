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
# P8：OpenAPI 3.1 聚合文档由构建前 make swag 生成；生成物不入库，但构建上下文必须包含它。
COPY docs/api/ docs/api/
RUN --mount=type=cache,target=/go/pkg/mod cd services/gateway && go mod download
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build cd services/gateway && CGO_ENABLED=0 GOOS=linux go build -o /out/gateway ./cmd/...

# ---------- run stage ----------
FROM alpine:3.21
WORKDIR /app
RUN apk add --no-cache ca-certificates tzdata && adduser -D -u 10001 app
COPY --from=builder /out/gateway /usr/local/bin/gateway
COPY --from=builder /app/docs/api/openapi.json /app/docs/api/openapi.json
USER app
EXPOSE 8080 9080
ENTRYPOINT ["gateway"]

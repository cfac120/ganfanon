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
RUN cd services/user-svc && go mod download
RUN cd services/user-svc && CGO_ENABLED=0 GOOS=linux go build -o /out/user-svc ./cmd/ \
    && CGO_ENABLED=0 GOOS=linux go build -o /out/user-svc-seedadmin ./cmd/seedadmin/

# ---------- run stage ----------
FROM alpine:3.21
RUN apk add --no-cache ca-certificates tzdata && adduser -D -u 10001 app
COPY --from=builder /out/user-svc /usr/local/bin/user-svc
COPY --from=builder /out/user-svc-seedadmin /usr/local/bin/user-svc-seedadmin
USER app
EXPOSE 8081 9081
ENTRYPOINT ["user-svc"]

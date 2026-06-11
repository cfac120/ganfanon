# syntax=docker/dockerfile:1
# ---------- build stage ----------
FROM golang:1.26-alpine AS builder
WORKDIR /app
COPY go.work go.work.sum ./
COPY pkg/ pkg/
COPY services/order-svc/ services/order-svc/
RUN cd services/order-svc && go mod download
RUN cd services/order-svc && CGO_ENABLED=0 GOOS=linux go build -o /out/order-svc ./cmd/...

# ---------- run stage ----------
FROM alpine:3.21
RUN apk add --no-cache ca-certificates tzdata
COPY --from=builder /out/order-svc /usr/local/bin/order-svc
EXPOSE 8083
ENTRYPOINT ["order-svc"]

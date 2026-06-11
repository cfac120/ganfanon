# syntax=docker/dockerfile:1
# ---------- build stage ----------
FROM golang:1.26-alpine AS builder
WORKDIR /app
COPY go.work go.work.sum ./
COPY pkg/ pkg/
COPY services/product-svc/ services/product-svc/
RUN cd services/product-svc && go mod download
RUN cd services/product-svc && CGO_ENABLED=0 GOOS=linux go build -o /out/product-svc ./cmd/...

# ---------- run stage ----------
FROM alpine:3.21
RUN apk add --no-cache ca-certificates tzdata
COPY --from=builder /out/product-svc /usr/local/bin/product-svc
EXPOSE 8082
ENTRYPOINT ["product-svc"]

# syntax=docker/dockerfile:1
# ---------- build stage ----------
FROM golang:1.26-alpine AS builder
WORKDIR /app
COPY go.work go.work.sum ./
COPY pkg/ pkg/
COPY services/coupon-svc/ services/coupon-svc/
RUN cd services/coupon-svc && go mod download
RUN cd services/coupon-svc && CGO_ENABLED=0 GOOS=linux go build -o /out/coupon-svc ./cmd/...

# ---------- run stage ----------
FROM alpine:3.21
RUN apk add --no-cache ca-certificates tzdata
COPY --from=builder /out/coupon-svc /usr/local/bin/coupon-svc
EXPOSE 8087
ENTRYPOINT ["coupon-svc"]

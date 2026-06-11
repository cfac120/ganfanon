# syntax=docker/dockerfile:1
# ---------- build stage ----------
FROM golang:1.26-alpine AS builder
WORKDIR /app
COPY go.work go.work.sum ./
COPY pkg/ pkg/
COPY services/payment-svc/ services/payment-svc/
RUN cd services/payment-svc && go mod download
RUN cd services/payment-svc && CGO_ENABLED=0 GOOS=linux go build -o /out/payment-svc ./cmd/...

# ---------- run stage ----------
FROM alpine:3.21
RUN apk add --no-cache ca-certificates tzdata
COPY --from=builder /out/payment-svc /usr/local/bin/payment-svc
EXPOSE 8085
ENTRYPOINT ["payment-svc"]

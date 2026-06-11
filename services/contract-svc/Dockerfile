# syntax=docker/dockerfile:1
# ---------- build stage ----------
FROM golang:1.26-alpine AS builder
WORKDIR /app
COPY go.work go.work.sum ./
COPY pkg/ pkg/
COPY services/contract-svc/ services/contract-svc/
RUN cd services/contract-svc && go mod download
RUN cd services/contract-svc && CGO_ENABLED=0 GOOS=linux go build -o /out/contract-svc ./cmd/...

# ---------- run stage ----------
FROM alpine:3.21
RUN apk add --no-cache ca-certificates tzdata
COPY --from=builder /out/contract-svc /usr/local/bin/contract-svc
EXPOSE 8090
ENTRYPOINT ["contract-svc"]

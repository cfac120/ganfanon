# syntax=docker/dockerfile:1
# ---------- build stage ----------
FROM golang:1.26-alpine AS builder
WORKDIR /app
COPY go.work go.work.sum ./
COPY pkg/ pkg/
COPY services/sourcing-svc/ services/sourcing-svc/
RUN cd services/sourcing-svc && go mod download
RUN cd services/sourcing-svc && CGO_ENABLED=0 GOOS=linux go build -o /out/sourcing-svc ./cmd/...

# ---------- run stage ----------
FROM alpine:3.21
RUN apk add --no-cache ca-certificates tzdata
COPY --from=builder /out/sourcing-svc /usr/local/bin/sourcing-svc
EXPOSE 8084
ENTRYPOINT ["sourcing-svc"]

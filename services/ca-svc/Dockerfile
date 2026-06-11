# syntax=docker/dockerfile:1
# ---------- build stage ----------
FROM golang:1.26-alpine AS builder
WORKDIR /app
COPY go.work go.work.sum ./
COPY pkg/ pkg/
COPY services/ca-svc/ services/ca-svc/
RUN cd services/ca-svc && go mod download
RUN cd services/ca-svc && CGO_ENABLED=0 GOOS=linux go build -o /out/ca-svc ./cmd/...

# ---------- run stage ----------
FROM alpine:3.21
RUN apk add --no-cache ca-certificates tzdata
COPY --from=builder /out/ca-svc /usr/local/bin/ca-svc
EXPOSE 8086
ENTRYPOINT ["ca-svc"]

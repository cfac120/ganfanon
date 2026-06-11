# syntax=docker/dockerfile:1
# ---------- build stage ----------
FROM golang:1.26-alpine AS builder
WORKDIR /app
COPY go.work go.work.sum ./
COPY pkg/ pkg/
COPY services/notify-svc/ services/notify-svc/
RUN cd services/notify-svc && go mod download
RUN cd services/notify-svc && CGO_ENABLED=0 GOOS=linux go build -o /out/notify-svc ./cmd/...

# ---------- run stage ----------
FROM alpine:3.21
RUN apk add --no-cache ca-certificates tzdata
COPY --from=builder /out/notify-svc /usr/local/bin/notify-svc
EXPOSE 8089
ENTRYPOINT ["notify-svc"]

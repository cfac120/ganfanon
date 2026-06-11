# syntax=docker/dockerfile:1
# ---------- build stage ----------
FROM golang:1.26-alpine AS builder
WORKDIR /app
COPY go.work go.work.sum ./
COPY pkg/ pkg/
COPY services/user-svc/ services/user-svc/
RUN cd services/user-svc && go mod download
RUN cd services/user-svc && CGO_ENABLED=0 GOOS=linux go build -o /out/user-svc ./cmd/...

# ---------- run stage ----------
FROM alpine:3.21
RUN apk add --no-cache ca-certificates tzdata
COPY --from=builder /out/user-svc /usr/local/bin/user-svc
EXPOSE 8081
ENTRYPOINT ["user-svc"]

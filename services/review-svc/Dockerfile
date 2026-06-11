# syntax=docker/dockerfile:1
# ---------- build stage ----------
FROM golang:1.26-alpine AS builder
WORKDIR /app
COPY go.work go.work.sum ./
COPY pkg/ pkg/
COPY services/review-svc/ services/review-svc/
RUN cd services/review-svc && go mod download
RUN cd services/review-svc && CGO_ENABLED=0 GOOS=linux go build -o /out/review-svc ./cmd/...

# ---------- run stage ----------
FROM alpine:3.21
RUN apk add --no-cache ca-certificates tzdata
COPY --from=builder /out/review-svc /usr/local/bin/review-svc
EXPOSE 8088
ENTRYPOINT ["review-svc"]

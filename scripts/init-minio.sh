#!/bin/sh
set -e

# MinIO 初始化 — 创建 Bucket 并设公开读策略
# 在 Docker Compose 网络内运行，minio 主机名通过 Docker DNS 解析

echo "Waiting for MinIO API..."
until mc alias set local http://minio:9000 "${MINIO_ROOT_USER}" "${MINIO_ROOT_PASSWORD}"; do
  echo "  MinIO not ready yet, retrying in 2s..."
  sleep 2
done

echo "Creating buckets..."
mc mb local/product-media   --ignore-existing
mc mb local/review-media    --ignore-existing
mc mb local/promotion-media --ignore-existing

echo "Setting public read policy..."
mc anonymous set public local/product-media
mc anonymous set public local/review-media
mc anonymous set public local/promotion-media

echo "MinIO buckets initialized: product-media, review-media, promotion-media"

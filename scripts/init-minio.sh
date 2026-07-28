#!/bin/sh
# init-minio.sh — MinIO 初始化：创建 S3 Bucket 并设公开读策略
# 在 Docker Compose 网络内运行，minio 主机名通过 Docker DNS 解析

set -e

echo "Waiting for MinIO API..."
until mc alias set local http://minio:9000 "${MINIO_ROOT_USER}" "${MINIO_ROOT_PASSWORD}"; do
  echo "  MinIO not ready yet, retrying in 2s..."
  sleep 2
done

echo "Creating buckets..."
mc mb local/product-media    --ignore-existing  # product-svc：产品主图、详情图、视频
mc mb local/review-media     --ignore-existing  # review-svc：买家秀、评价配图
mc mb local/promotion-media  --ignore-existing  # product-svc：促销活动 Banner/素材（§13.13）
mc mb local/order-media      --ignore-existing  # order-svc / contract-svc：订单附件、签章文件

echo "Setting public read policy..."
# 所有 bucket 公开读：产品图/评价图需通过 CDN 或直接 URL 访问
mc anonymous set public local/product-media
mc anonymous set public local/review-media
mc anonymous set public local/promotion-media
mc anonymous set public local/order-media

echo "MinIO buckets initialized: product-media, review-media, promotion-media, order-media"

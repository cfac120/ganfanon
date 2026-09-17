#!/bin/sh
# init-rustfs.sh — RustFS 初始化：创建 S3 Bucket 并设置访问策略
#
# ⚠️ 本文件是 scripts/init-rustfs.sh 的 chart 内嵌副本（INF4：单一事实源在 scripts/，
#    两处内容必须一致；改一处须改两处）。K8s 侧由 infra-init-jobs.yaml 的 Job 执行。
# 权限分级（GC29 为唯一权威源，3 个 bucket）：
#   product-media / promotion-media 公开读；order-media 私有（仅预签名访问）。
# RUSTFS_HOST 由 Job 注入为 <release>-rustfs；凭据经 AWS_ACCESS_KEY_ID/SECRET 注入。

set -e

ENDPOINT="http://${RUSTFS_HOST:-rustfs}:9000"
export AWS_DEFAULT_REGION="${AWS_DEFAULT_REGION:-us-east-1}"
export AWS_EC2_METADATA_DISABLED=true

echo "Waiting for RustFS S3 API at ${ENDPOINT} ..."
until aws --endpoint-url "${ENDPOINT}" s3api list-buckets >/dev/null 2>&1; do
  echo "  RustFS not ready yet, retrying in 2s..."
  sleep 2
done

create_bucket() {
  if aws --endpoint-url "${ENDPOINT}" s3api head-bucket --bucket "$1" >/dev/null 2>&1; then
    echo "  $1: already exists, skipping"
  else
    aws --endpoint-url "${ENDPOINT}" s3api create-bucket --bucket "$1" >/dev/null
    echo "  $1: created"
  fi
}

echo "Creating buckets..."
for b in product-media promotion-media order-media; do
  create_bucket "$b"
done

apply_policy() {
  if aws --endpoint-url "${ENDPOINT}" s3api put-bucket-policy \
      --bucket "$1" --policy "file:///tmp/policy-$1.json" >/dev/null 2>&1; then
    echo "  $1: policy applied"
  else
    echo "  $1: WARN — put-bucket-policy 失败（RustFS 可能未实现该 API），请手动配置访问权限" >&2
  fi
}

PUBLIC_READ_TMPL='{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Sid": "PublicReadGetObject",
      "Effect": "Allow",
      "Principal": "*",
      "Action": ["s3:GetObject"],
      "Resource": ["arn:aws:s3:::%s/*"]
    }
  ]
}'

echo "Setting public read policy..."
for b in product-media promotion-media; do
  # shellcheck disable=SC2059  # 模板中的 %s 需由 printf 替换为 bucket 名
  printf "${PUBLIC_READ_TMPL}" "$b" > "/tmp/policy-$b.json"
  apply_policy "$b"
done

# bucket CORS（GC47：上传为浏览器直传——预签名 PUT 必须经浏览器同源策略放行，缺 CORS 直传会被拦；
# 方案 §13.13）。失败只 WARN 不退出（与 put-bucket-policy 同款兜底：bucket 已创建优先）。
apply_cors() {
  if aws --endpoint-url "${ENDPOINT}" s3api put-bucket-cors \
      --bucket "$1" --cors-configuration "file:///tmp/cors-$1.json" >/dev/null 2>&1; then
    echo "  $1: CORS applied"
  else
    echo "  $1: WARN — put-bucket-cors 失败（RustFS 可能未实现该 API），浏览器直传需手动配置 CORS" >&2
  fi
}

# 3 个 bucket 统一：允许浏览器（任意来源）GET/PUT/POST 与预检，暴露 ETag（预签名直传校验常见要求）
CORS_TMPL='{
  "CORSRules": [
    {
      "AllowedOrigins": ["*"],
      "AllowedMethods": ["GET", "PUT", "POST"],
      "AllowedHeaders": ["*"],
      "ExposeHeaders": ["ETag"],
      "MaxAgeSeconds": 3600
    }
  ]
}'

echo "Setting bucket CORS..."
for b in product-media promotion-media order-media; do
  printf '%s' "${CORS_TMPL}" > "/tmp/cors-$b.json"
  apply_cors "$b"
done

echo "  order-media: left private (no public policy) — 仅经预签名 URL 访问"
echo "RustFS buckets initialized: product-media, promotion-media, order-media（order-media 私有，GC29）"

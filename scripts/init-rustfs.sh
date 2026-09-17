#!/bin/sh
# init-rustfs.sh — RustFS 初始化：创建 S3 Bucket 并设置访问策略
# （调用方镜像：amazon/aws-cli:2.34.7 — 2026-09-15 实测可拉取；上游最新 2.36.45
#   在 aws-cli releases feed 可见，但本机 registry 访问被重置未能验证镜像 tag，待联网升级）
#
# 在 Docker Compose 网络内运行，RustFS 主机名通过 Docker DNS 解析（RUSTFS_HOST）。
# 客户端用 AWS CLI（标准 S3 API）而非 minio/mc —— RustFS 100% 兼容 S3，用标准客户端
# 可彻底移除 MinIO 生态依赖，也与二期迁移云 OSS 的口径一致。
#
# 权限分级（GC29 为唯一权威源，3 个 bucket）：
#   product-media    公开读 —— 产品图/视频，CDN 直链
#   promotion-media  公开读 —— 宣传素材
#   order-media      私有（不设任何公开策略）—— 质检报告与提单。提单含收货人/货描/
#                    柜号/航次，且会随 #16 通知邮件外发；只读一律经后端签发的
#                    短时效预签名 URL（1h），禁止匿名直链。
#
# ⚠️ 待验证：RustFS 对 bucket policy 的支持程度。若 put-bucket-policy 返回未实现，
#    脚本仅 WARN 不失败（bucket 已创建），此时需改用 RustFS 控制台或配置文件设置匿名读。

set -e

ENDPOINT="http://${RUSTFS_HOST:-rustfs}:9000"
# 凭据由 docker-compose 以 AWS_ACCESS_KEY_ID / AWS_SECRET_ACCESS_KEY 注入，此处无需再设
export AWS_DEFAULT_REGION="${AWS_DEFAULT_REGION:-us-east-1}"
export AWS_EC2_METADATA_DISABLED=true

echo "Waiting for RustFS S3 API at ${ENDPOINT} ..."
until aws --endpoint-url "${ENDPOINT}" s3api list-buckets >/dev/null 2>&1; do
  echo "  RustFS not ready yet, retrying in 2s..."
  sleep 2
done

# 幂等：先 head-bucket 判存在，避免重复创建报错（等价 MinIO mc 的 --ignore-existing）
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

# 应用 bucket policy。失败只 WARN 不退出：bucket 已创建比策略更重要，
# 不应因策略 API 未实现而阻塞整个基础设施栈启动。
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

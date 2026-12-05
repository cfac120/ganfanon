#!/usr/bin/env bash
# migrate.sh — 按 batch 执行 MySQL 迁移（本地就绪门，需求 DP3 / DP3a；CI1）
#
# 用法：
#   scripts/migrate.sh up      # batch1 并行 -> batch2 串行，migrate up 带重试
#   scripts/migrate.sh down    # batch2 逆序 -> batch1，每服务回滚一步（migrate down 1）
#   scripts/migrate.sh status  # 打印各服务当前 schema 版本
#
# 口径（需求 DP3 / DP3a）：
#   - 6 个 MySQL 库；跨库无物理外键，顺序按业务层数据引用
#   - batch1（无跨库依赖，按下列顺序串行）：user-svc / product-svc / payment-svc / ca-svc
#     product_db 含优惠券模板 / 实例 / 核销表；ca_db 含 CA 证书表与合同 / 签名表
#   - batch2（引用 batch1，必须串行）：sourcing-svc（供应商副本 <- user-svc）-> order-svc
#     （order_db 引用 user_id / product_id / sales_id / 证书）
#   - notify-svc 使用 MongoDB，索引由 scripts/init-mongo.js 在容器首次启动时创建
#     （docker-compose.infra.yml 与 helm infra-initdb-configmaps.yaml 挂载），不在本脚本内；
#     对既有卷重放索引用 `make mongo-init`（K8s 侧由 helm 迁移 hook Job 每次升级重放）
#   - 迁移 SQL 单一事实源 = services/<svc>/migrations/（chart 内副本由 `make helm-sync-migrations` 同步）
#   - DSN 从仓库根 .env 读取：MIGRATE_DSN_<SERVICE>（服务名大写、连字符换下划线）
#
# 两类跳过都会打印原因（避免"看着跑了、其实没跑"）：
#   1) services/<svc>/migrations/ 无 *.sql —— 该服务暂无迁移（本地可按需只跑部分服务；6 个持库服务
#      当前均有迁移）；golang-migrate 对空目录会直接报错，故在此前置跳过。CI 侧由
#      MIGRATE_REQUIRE_DSN=1 + 「Verify migrations applied」的 `check <db> N` 兜底（缺迁移即红灯）。
#      注：K8s 侧的迁移 hook Job（helm migration-hook.yaml）**不**跳过——chart 副本缺 SQL 属配置
#      错误，让 Job 失败而非静默 exit 0（否则「chart 副本缺失」会伪装成迁移成功）。
#   2) MIGRATE_DSN_<SERVICE> 未设置 —— 本地只跑部分服务时正常
#
# 环境变量：
#   MIGRATE_RETRIES      up 失败重试次数（默认 5；就绪门语义：基础设施刚起来时首个连接可能失败）
#   MIGRATE_RETRY_DELAY  重试间隔秒数（默认 3）
#   MIGRATE_REQUIRE_DSN  置 1 时"有迁移 SQL 但缺 DSN"直接失败（CI 用，杜绝空跑回归，G1b）

set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT_DIR"

BATCH1=(user-svc product-svc payment-svc ca-svc)
BATCH2=(sourcing-svc order-svc)
ALL_SERVICES=("${BATCH1[@]}" "${BATCH2[@]}")

RETRIES="${MIGRATE_RETRIES:-5}"
RETRY_DELAY="${MIGRATE_RETRY_DELAY:-3}"
REQUIRE_DSN="${MIGRATE_REQUIRE_DSN:-0}"

# .env 定义 MIGRATE_DSN_*；**调用方已导出的同名变量优先** —— bash source 会无条件覆盖同名变量，
# 故先把当前环境里的 MIGRATE_* 快照下来，source 之后再回填（保证 CI / 临时覆盖有效）
declare -A _saved_exports=()
for _k in $(env | sed -n 's/^\(MIGRATE_[A-Z_]*\)=.*/\1/p'); do
  _saved_exports["$_k"]="${!_k}"
done
if [[ -f .env ]]; then
  set -a
  # shellcheck disable=SC1091
  . ./.env
  set +a
fi
for _k in "${!_saved_exports[@]}"; do
  printf -v "$_k" '%s' "${_saved_exports[$_k]}"
  export "$_k"
done
unset _saved_exports _k

dsn_var() { printf 'MIGRATE_DSN_%s' "$(printf '%s' "$1" | tr 'a-z-' 'A-Z_')"; }

has_sql() { compgen -G "services/$1/migrations/*.sql" >/dev/null 2>&1; }

check_tools() {
  if ! command -v migrate >/dev/null 2>&1; then
    echo "ERROR: 未找到 migrate CLI（golang-migrate）。安装示例：" >&2
    echo "  go install -tags 'mysql' github.com/golang-migrate/migrate/v4/cmd/migrate@v4.20.1" >&2
    exit 127
  fi
}

preflight() {  # 打印每个服务的计划/跳过原因；REQUIRE_DSN=1 时"有 SQL 缺 DSN"直接失败
  local svc var dsn ups missing=0
  echo "== 迁移前置检查（SQL 单一事实源：services/<svc>/migrations/）"
  for svc in "${ALL_SERVICES[@]}"; do
    var="$(dsn_var "$svc")"
    dsn="${!var:-}"
    if ! has_sql "$svc"; then
      echo "  skip $svc：migrations/ 无 *.sql"
    elif [[ -z "$dsn" ]]; then
      echo "  skip $svc：$var 未设置"
      if [[ "$REQUIRE_DSN" == "1" ]]; then
        echo "ERROR: $svc 有迁移 SQL 但缺 $var（MIGRATE_REQUIRE_DSN=1 不允许静默跳过）" >&2
        missing=1
      fi
    else
      ups="$(find "services/$svc/migrations" -name '*.up.sql' | wc -l | tr -d ' ')"
      echo "  plan $svc：$ups 个 up 迁移（$var 已设置）"
    fi
  done
  (( missing == 0 )) || exit 1
}

dsn_for() {  # dsn_for <service>：打印 DSN；跳过条件同 preflight（返回 1 表示跳过）
  local svc="$1" var dsn
  has_sql "$svc" || return 1
  var="$(dsn_var "$svc")"
  dsn="${!var:-}"
  [[ -n "$dsn" ]] || return 1
  printf '%s' "$dsn"
}

migrate_up_one() {  # 带重试，仅用于 up
  local svc="$1" dsn attempt=1
  dsn="$(dsn_for "$svc")" || return 0
  while true; do
    if (cd "services/$svc" && migrate -path migrations -database "$dsn" up); then
      echo "  ok   $svc up"
      return 0
    fi
    if (( attempt >= RETRIES )); then
      echo "  FAIL $svc：migrate up 连续失败 $attempt 次" >&2
      return 1
    fi
    echo "  retry $svc（第 $attempt 次失败，${RETRY_DELAY}s 后重试）"
    sleep "$RETRY_DELAY"
    attempt=$((attempt + 1))
  done
}

migrate_down_one() {  # 不重试：down 失败即真实错误
  local svc="$1" dsn
  dsn="$(dsn_for "$svc")" || return 0
  (cd "services/$svc" && migrate -path migrations -database "$dsn" down 1)
  echo "  ok   $svc down 1"
}

migrate_status_one() {
  local svc="$1" dsn
  dsn="$(dsn_for "$svc")" || return 0
  echo "  $svc: $(cd "services/$svc" && migrate -path migrations -database "$dsn" version 2>&1 || true)"
}

cmd_up() {
  local pids=() failed=0 svc
  echo "== batch 1（并行）：${BATCH1[*]}"
  for svc in "${BATCH1[@]}"; do
    migrate_up_one "$svc" &
    pids+=("$!")
  done
  local pid
  for pid in "${pids[@]}"; do
    wait "$pid" || failed=1
  done
  if (( failed != 0 )); then
    echo "batch 1 存在失败，终止（不进入 batch 2）" >&2
    return 1
  fi

  echo "== batch 2（串行，依赖 batch 1 的 schema）：${BATCH2[*]}"
  for svc in "${BATCH2[@]}"; do
    migrate_up_one "$svc" || return 1
  done

  echo "== notify-svc：MongoDB 索引由 scripts/init-mongo.js 在容器首次启动时初始化，本脚本跳过（既有卷重放：make mongo-init）"
  echo "migrate up 完成（本次实际执行的服务见上方前置检查的 plan 行）"
}

cmd_down() {
  local svc
  echo "== down：batch 2 逆序 -> batch 1（每服务回滚一步）"
  for ((i = ${#BATCH2[@]} - 1; i >= 0; i--)); do
    migrate_down_one "${BATCH2[i]}" || return 1
  done
  for ((i = ${#BATCH1[@]} - 1; i >= 0; i--)); do
    migrate_down_one "${BATCH1[i]}" || return 1
  done
  echo "migrate down 完成"
}

cmd_status() {
  local svc
  for svc in "${ALL_SERVICES[@]}"; do
    migrate_status_one "$svc"
  done
}

case "${1:-}" in
  up) check_tools; preflight; cmd_up ;;
  down) check_tools; cmd_down ;;
  status) check_tools; cmd_status ;;
  *)
    sed -n '2,22p' "$0"
    exit 2
    ;;
esac

#!/bin/sh
# init-es.sh — Elasticsearch 初始化：索引模板 + ILM 保留策略（需求 GC46；F1）
#
# ⚠️ 本文件是本地 compose（docker-compose.infra.yml 的 es-init 容器）与 K8s
#    （helm files/ 内嵌副本，infra-init-jobs.yaml 的 Job）共用的**单一事实源**（INF4）。
#
# 口径（GC46）：
#   - logs-app-*   保留 7 天   → ILM policy `logs-app-policy`（delete @7d）
#   - logs-audit-* 保留 365 天 → ILM policy `logs-audit-policy`（delete @365d）
#   - **索引模板与保留策略由 ES 侧预置**，采集端（Filebeat）只需写权限、不需要
#     `manage_index_templates` / `manage_ilm`（配合 GC41：Filebeat 用只写 API Key）。
#   - 分流判据（L14–L17 + GC46）：`pkg/logger` 的 `Audit`/`AuditFailure` 输出
#     `msg=audit` / `msg=audit_failure` 且带 `action` / `resource` / `result`；
#     SSR 页面访问等普通日志无该 msg，落在 logs-app-*（不得进 365 天索引）。
#     分流在 Filebeat 侧配置（configs/filebeat.yml 与 helm 内嵌副本）。
#
# 环境变量：
#   ES_URL              默认 http://elasticsearch:9200
#   ES_INDEX_REPLICAS   索引副本数（默认 0：集群内单节点；托管 ES 由运维侧自定）
#   ES_API_KEY          可选：ApiKey 认证（生产为外部托管 ES 时用带 manage_* 权限的 key）
#   ES_USERNAME / ES_PASSWORD  可选：Basic 认证（与 ES_API_KEY 二选一，API_KEY 优先）
#   ES_CA_CERT          可选：自签 / 私有 CA 的 CA 文件路径（curl --cacert）
#   ES_INIT_RETRIES     就绪探测次数（默认 30）、ES_INIT_RETRY_DELAY 间隔秒（默认 2）
#
# 幂等：全部为 PUT 覆盖式写入（策略与模板重复执行结果一致）。
# 权限：需要 manage_ilm + manage_index_templates（集群内 infra 场景为无认证直连）。

set -e

ES_URL="${ES_URL:-http://elasticsearch:9200}"
RETRIES="${ES_INIT_RETRIES:-30}"
RETRY_DELAY="${ES_INIT_RETRY_DELAY:-2}"
REPLICAS="${ES_INDEX_REPLICAS:-0}"

es_curl() {  # 统一附加认证 / CA 参数
  if [ -n "${ES_CA_CERT:-}" ]; then
    set -- --cacert "$ES_CA_CERT" "$@"
  fi
  if [ -n "${ES_API_KEY:-}" ]; then
    set -- -H "Authorization: ApiKey ${ES_API_KEY}" "$@"
  elif [ -n "${ES_USERNAME:-}" ]; then
    set -- -u "${ES_USERNAME}:${ES_PASSWORD:-}" "$@"
  fi
  curl -fsS "$@"
}

echo "Waiting for Elasticsearch at ${ES_URL} ..."
i=0
until es_curl "${ES_URL}/_cluster/health" >/dev/null 2>&1; do
  i=$((i + 1))
  if [ "$i" -ge "$RETRIES" ]; then
    echo "ERROR: Elasticsearch 在 ${RETRIES} 次探测内未就绪（${ES_URL}）" >&2
    exit 1
  fi
  echo "  not ready yet, retrying in ${RETRY_DELAY}s..."
  sleep "$RETRY_DELAY"
done
echo "  Elasticsearch is up"

put() {  # put <path> <json>
  echo "  PUT $1"
  es_curl -X PUT "${ES_URL}$1" -H 'Content-Type: application/json' --data-binary "$2" >/dev/null
}

# ============================================================
# ILM 保留策略（GC46）
# ============================================================
put "/_ilm/policy/logs-app-policy" '{
  "policy": {
    "phases": {
      "hot":    { "actions": {} },
      "delete": { "min_age": "7d", "actions": { "delete": {} } }
    }
  }
}'

put "/_ilm/policy/logs-audit-policy" '{
  "policy": {
    "phases": {
      "hot":    { "actions": {} },
      "delete": { "min_age": "365d", "actions": { "delete": {} } }
    }
  }
}'

# ============================================================
# 索引模板（字段映射 + 绑定 ILM；动态映射保持开启以容纳新字段）
# 已知字段显式声明为 keyword/date，避免动态映射把 id 类字段猜成数值而冲突
# ============================================================
put "/_index_template/logs-app" "{
  \"index_patterns\": [\"logs-app-*\"],
  \"template\": {
    \"settings\": {
      \"number_of_shards\": 1,
      \"number_of_replicas\": ${REPLICAS},
      \"index.lifecycle.name\": \"logs-app-policy\"
    },
    \"mappings\": {
      \"properties\": {
        \"ts\":       { \"type\": \"date\" },
        \"level\":    { \"type\": \"keyword\" },
        \"msg\":      { \"type\": \"text\" },
        \"service\":  { \"type\": \"keyword\" },
        \"trace_id\": { \"type\": \"keyword\" },
        \"url\":      { \"type\": \"keyword\" },
        \"path\":     { \"type\": \"keyword\" },
        \"status\":   { \"type\": \"integer\" }
      }
    }
  }
}"

put "/_index_template/logs-audit" "{
  \"index_patterns\": [\"logs-audit-*\"],
  \"priority\": 100,
  \"template\": {
    \"settings\": {
      \"number_of_shards\": 1,
      \"number_of_replicas\": ${REPLICAS},
      \"index.lifecycle.name\": \"logs-audit-policy\"
    },
    \"mappings\": {
      \"properties\": {
        \"ts\":       { \"type\": \"date\" },
        \"level\":    { \"type\": \"keyword\" },
        \"msg\":      { \"type\": \"keyword\" },
        \"service\":  { \"type\": \"keyword\" },
        \"trace_id\": { \"type\": \"keyword\" },
        \"audit_id\":  { \"type\": \"keyword\" },
        \"user_id\":  { \"type\": \"keyword\" },
        \"action\":   { \"type\": \"keyword\" },
        \"resource\": { \"type\": \"keyword\" },
        \"result\":   { \"type\": \"keyword\" }
      }
    }
  }
}"

echo "Elasticsearch 初始化完成：logs-app-*（7 天）/ logs-audit-*（365 天），ILM 与索引模板已预置"

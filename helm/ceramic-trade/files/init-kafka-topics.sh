#!/bin/sh
# init-kafka-topics.sh — 预创建 5 个服务级 Kafka topic（需求 GC19：按服务聚合 topic）
#
# ⚠️ 本文件是 scripts/init-kafka-topics.sh 的 chart 内嵌副本（INF4：单一事实源在 scripts/，
#    两处内容必须一致；改一处须改两处）。K8s 侧由 infra-init-jobs.yaml 的 Job 执行。
# 5 个 topic 对应 5 个发布服务（event_type 字段区分 topic 内不同事件类型）；
# ca-svc 不接 Kafka，券事件走 coupon-events（由 product-svc 发布）。

set -e

KAFKA_BOOTSTRAP="${KAFKA_BOOTSTRAP:-kafka:9092}"

echo "Waiting for Kafka broker..."
until /opt/kafka/bin/kafka-topics.sh --bootstrap-server "$KAFKA_BOOTSTRAP" --list >/dev/null 2>&1; do
  echo "  Kafka not ready yet, retrying in 2s..."
  sleep 2
done

TOPICS="
order-events
sourcing-events
user-events
payment-events
coupon-events
"

# 主题参数：分区数 3（开发环境），副本 1（单节点 KRaft）
PARTITIONS="${KAFKA_TOPIC_PARTITIONS:-3}"
REPLICATION="${KAFKA_TOPIC_REPLICATION:-1}"
RETENTION_MS="${KAFKA_TOPIC_RETENTION_MS:-604800000}"  # 默认 7 天 = 604800000ms

echo "Creating topics (partitions=$PARTITIONS, replication=$REPLICATION, retention=$RETENTION_MS ms)..."
for topic in $TOPICS; do
  /opt/kafka/bin/kafka-topics.sh \
    --bootstrap-server "$KAFKA_BOOTSTRAP" \
    --create \
    --if-not-exists \
    --topic "$topic" \
    --partitions "$PARTITIONS" \
    --replication-factor "$REPLICATION" \
    --config retention.ms="$RETENTION_MS"
done

echo "Kafka topics initialized:"
/opt/kafka/bin/kafka-topics.sh --bootstrap-server "$KAFKA_BOOTSTRAP" --list

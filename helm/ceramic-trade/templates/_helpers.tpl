# _helpers.tpl — 共享模板 helpers（标签、命名、健康探针）
{{/*
Common labels
*/}}
{{- define "ceramic.labels" -}}
app.kubernetes.io/name: {{ .Chart.Name }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/version: {{ .Chart.AppVersion }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/*
Service labels
*/}}
{{- define "ceramic.serviceLabels" -}}
{{- include "ceramic.labels" . }}
app.kubernetes.io/component: {{ .name }}
{{- end }}

{{/*
Service full name
*/}}
{{- define "ceramic.serviceName" -}}
{{ .Release.Name }}-{{ .name }}
{{- end }}

{{/*
S3 预签名对外端点（GC47 双端点）：显式配置则用之，空则按 GC47 由 S3_ENDPOINT 派生 `http://…`。
原先在共享 configmap.yaml 内联；改为逐服务注入后（IN102）由 deployments.yaml 与
backup / init 类模板复用，避免两处派生逻辑漂移。
*/}}
{{- define "ceramic.s3PublicEndpoint" -}}
{{- if .Values.global.rustfs.publicEndpoint }}{{ tpl .Values.global.rustfs.publicEndpoint . | quote }}{{ else }}"http://{{ tpl .Values.global.rustfs.endpoint . }}"{{ end }}
{{- end }}

{{/*
Health check probe (REST) — 用于暴露 /health 和 /ready 端点的服务（除 payment-svc/ca-svc 外的所有服务）。
readiness 显式 timeoutSeconds 2：对齐 H4 的每 checker 2s 预算（GC1）——K8s 默认 1s 会让探针先超时，
判决权落到探针上、慢而健康的依赖被误摘流量；liveness 走 /health（瞬时返回，保持默认 1s）。
*/}}
{{- define "ceramic.restProbe" -}}
livenessProbe:
  httpGet:
    path: /health
    port: {{ .port }}
  initialDelaySeconds: 5
  periodSeconds: 10
readinessProbe:
  httpGet:
    path: /ready
    port: {{ .port }}
  initialDelaySeconds: 5
  periodSeconds: 5
  timeoutSeconds: 2
{{- end }}

{{/*
Health check probe (gRPC) — 仅用于纯 gRPC 服务（payment-svc、ca-svc，pureGrpc: true）。
使用 K8s 原生 gRPC 探针（1.24 beta / 1.27 GA），无需在镜像中安装 grpc_health_probe；
服务端需注册 gRPC Health Checking Protocol（pkg/health.RegisterGRPCHealth）：
liveness 不带 service 字段（空服务名，恒 SERVING、仅证明进程存活），
readiness 带 service: ready（由依赖 checker 驱动，H6）。
*/}}
{{- define "ceramic.grpcProbe" -}}
livenessProbe:
  grpc:
    port: {{ .port }}
  initialDelaySeconds: 5
  periodSeconds: 10
readinessProbe:
  grpc:
    port: {{ .port }}
    service: ready
  initialDelaySeconds: 5
  periodSeconds: 5
  timeoutSeconds: 2
{{- end }}

# _helpers.tpl — 共享模板 helpers（标签、命名、DSN、健康探针选择）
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
MySQL DSN helper — 每个服务连接自己的 DB；charset=utf8mb4 保证 emoji/特殊字符存储，
parseTime=true 让 Go driver 自动解析 DATE/DATETIME 为 time.Time
*/}}
{{- define "ceramic.mysqlDSN" -}}
{{ .Values.global.mysql.user }}:{{ .Values.global.mysql.password }}@tcp({{ .Release.Name }}-mysql:3306)/{{ .db }}?charset=utf8mb4&parseTime=true
{{- end }}

{{/*
MongoDB URI helper — 仅 notify-svc 使用；用户名和数据库在 global.mongodb 集中配置
*/}}
{{- define "ceramic.mongoURI" -}}
mongodb://{{ .Values.global.mongodb.user }}:{{ .Values.global.mongodb.password }}@{{ .Release.Name }}-mongodb:27017/{{ .Values.global.mongodb.database }}
{{- end }}

{{/*
Health check probe (REST) — 用于暴露 /health 和 /ready 端点的服务（gateway、review-svc）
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
{{- end }}

{{/*
Health check probe (gRPC) — 用于纯 gRPC 服务（payment-svc、ca-svc 等）；
容器内需预装 grpc_health_probe 二进制
*/}}
{{- define "ceramic.grpcProbe" -}}
livenessProbe:
  exec:
    command: ["grpc_health_probe", "-addr=:{{ .port }}"]
  initialDelaySeconds: 5
  periodSeconds: 10
readinessProbe:
  exec:
    command: ["grpc_health_probe", "-addr=:{{ .port }}"]
  initialDelaySeconds: 5
  periodSeconds: 5
{{- end }}

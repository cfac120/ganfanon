// Package proxy contains the gateway's reverse-proxy implementation.
// This file only declares the gateway-local REST contract for swag; the empty
// functions are documentation anchors and are never called by the service.
package proxy

// @title CeramicTrade API
// @version 1.0
// @description CeramicTrade REST API aggregated from gateway, user-svc, product-svc, order-svc, sourcing-svc and notify-svc.
// @securityDefinitions.apikey BearerAuth
// @in header
// @name Authorization
// @description Bearer access token.

// Health documents GET /health.
// @Summary Liveness probe
// @Tags system
// @Produce json
// @Success 200 {object} object
// @Router /health [get]
func Health() {}

// Ready documents GET /ready.
// @Summary Readiness probe
// @Tags system
// @Produce json
// @Success 200 {object} object
// @Failure 503 {object} object
// @Router /ready [get]
func Ready() {}

// Metrics documents GET /metrics.
// @Summary Prometheus metrics
// @Tags system
// @Produce plain
// @Success 200 {string} string
// @Router /metrics [get]
func Metrics() {}

// Dashboard documents GET /api/v1/dashboard.
// @Summary Dashboard aggregation
// @Tags dashboard
// @Produce json
// @Param start_time query string false "ISO 8601 UTC lower bound"
// @Param end_time query string false "ISO 8601 UTC upper bound"
// @Param top_n query int false "Per-dimension result limit; 0 means unlimited"
// @Success 200 {object} object
// @Failure 400 {object} object
// @Security BearerAuth
// @Router /api/v1/dashboard [get]
func Dashboard() {}

// AuditLogs documents GET /api/v1/admin/audit-logs.
// @Summary Query audit logs
// @Tags audit
// @Produce json
// @Param time_from query string false "ISO 8601 UTC lower bound"
// @Param time_to query string false "ISO 8601 UTC upper bound"
// @Param service query string false "Service name"
// @Param action query string false "Exact audit action"
// @Param user_id query string false "User ID"
// @Param resource query string false "Exact resource"
// @Param result query string false "Exact result"
// @Param page query int false "Page number"
// @Param page_size query int false "Page size, maximum 100"
// @Success 200 {object} object
// @Failure 400 {object} object
// @Failure 403 {object} object
// @Failure 503 {object} object
// @Security BearerAuth
// @Router /api/v1/admin/audit-logs [get]
func AuditLogs() {}

// Cashier documents GET /api/v1/cashier/{payment_no}.
// @Summary Cashier payment data
// @Tags cashier
// @Produce json
// @Param payment_no path string true "Payment number"
// @Success 200 {object} object
// @Failure 404 {object} object
// @Security BearerAuth
// @Router /api/v1/cashier/{payment_no} [get]
func Cashier() {}

// SwaggerUI documents GET /api/docs.
// @Summary Swagger UI
// @Tags system
// @Produce html
// @Success 200 {string} string
// @Failure 404 {object} object
// @Router /api/docs [get]
func SwaggerUI() {}

// OpenAPI documents GET /api/docs/openapi.json.
// @Summary Aggregated OpenAPI 3.1 document
// @Tags system
// @Produce json
// @Success 200 {object} object
// @Failure 404 {object} object
// @Router /api/docs/openapi.json [get]
func OpenAPI() {}

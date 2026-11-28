# Details

Date : 2026-11-28 09:25:06

Directory /home/cfac120/ganfanon

Total : 757 files,  120305 codes, 15647 comments, 16128 blanks, all 152080 lines

[Summary](results.md) / Details / [Diff Summary](diff.md) / [Diff Details](diff-details.md)

## Files
| filename | language | code | comment | blank | total |
| :--- | :--- | ---: | ---: | ---: | ---: |
| [.claude/settings.local.json](/.claude/settings.local.json) | JSON | 15 | 0 | 1 | 16 |
| [.dockerignore](/.dockerignore) | Ignore | 11 | 2 | 1 | 14 |
| [.github/workflows/cd.yml](/.github/workflows/cd.yml) | YAML | 32 | 14 | 8 | 54 |
| [.github/workflows/ci.yml](/.github/workflows/ci.yml) | YAML | 383 | 123 | 62 | 568 |
| [CLAUDE.md](/CLAUDE.md) | Markdown | 84 | 0 | 24 | 108 |
| [Makefile](/Makefile) | Makefile | 106 | 37 | 29 | 172 |
| [README.md](/README.md) | Markdown | 54 | 0 | 18 | 72 |
| [configs/filebeat.yml](/configs/filebeat.yml) | YAML | 56 | 19 | 8 | 83 |
| [configs/grafana/datasources/prometheus.yml](/configs/grafana/datasources/prometheus.yml) | YAML | 8 | 2 | 2 | 12 |
| [configs/prometheus.yml](/configs/prometheus.yml) | YAML | 21 | 10 | 5 | 36 |
| [docker-compose.infra.yml](/docker-compose.infra.yml) | YAML | 277 | 86 | 17 | 380 |
| [docker-compose.yml](/docker-compose.yml) | YAML | 308 | 57 | 10 | 375 |
| [docs/research/flutter-web-feasibility.md](/docs/research/flutter-web-feasibility.md) | Markdown | 212 | 0 | 76 | 288 |
| [docs/superpowers/backup/2026-09-13-baseline/README.md](/docs/superpowers/backup/2026-09-13-baseline/README.md) | Markdown | 15 | 0 | 7 | 22 |
| [docs/superpowers/backup/2026-09-13-baseline/ganfanon.md](/docs/superpowers/backup/2026-09-13-baseline/ganfanon.md) | Markdown | 1,019 | 0 | 334 | 1,353 |
| [docs/superpowers/backup/2026-09-13-baseline/requirements-frontend.md](/docs/superpowers/backup/2026-09-13-baseline/requirements-frontend.md) | Markdown | 398 | 0 | 106 | 504 |
| [docs/superpowers/backup/2026-09-13-baseline/requirements.md](/docs/superpowers/backup/2026-09-13-baseline/requirements.md) | Markdown | 1,119 | 0 | 201 | 1,320 |
| [docs/superpowers/requirements-frontend.md](/docs/superpowers/requirements-frontend.md) | Markdown | 398 | 0 | 106 | 504 |
| [docs/superpowers/requirements-governance.md](/docs/superpowers/requirements-governance.md) | Markdown | 109 | 0 | 36 | 145 |
| [docs/superpowers/requirements-id-registry.md](/docs/superpowers/requirements-id-registry.md) | Markdown | 45 | 0 | 14 | 59 |
| [docs/superpowers/requirements-index.md](/docs/superpowers/requirements-index.md) | Markdown | 55 | 0 | 11 | 66 |
| [docs/superpowers/requirements.md](/docs/superpowers/requirements.md) | Markdown | 964 | 0 | 169 | 1,133 |
| [docs/superpowers/requirements/4.1-user-svc.md](/docs/superpowers/requirements/4.1-user-svc.md) | Markdown | 54 | 0 | 9 | 63 |
| [docs/superpowers/requirements/4.2-product-svc.md](/docs/superpowers/requirements/4.2-product-svc.md) | Markdown | 39 | 0 | 7 | 46 |
| [docs/superpowers/requirements/4.3-4.5-ca-svc.md](/docs/superpowers/requirements/4.3-4.5-ca-svc.md) | Markdown | 69 | 0 | 16 | 85 |
| [docs/superpowers/requirements/4.4-payment-svc.md](/docs/superpowers/requirements/4.4-payment-svc.md) | Markdown | 32 | 0 | 8 | 40 |
| [docs/superpowers/requirements/4.6-sourcing-svc.md](/docs/superpowers/requirements/4.6-sourcing-svc.md) | Markdown | 34 | 0 | 6 | 40 |
| [docs/superpowers/requirements/4.7-order-svc.md](/docs/superpowers/requirements/4.7-order-svc.md) | Markdown | 97 | 0 | 21 | 118 |
| [docs/superpowers/requirements/4.8-notify-svc.md](/docs/superpowers/requirements/4.8-notify-svc.md) | Markdown | 82 | 0 | 20 | 102 |
| [ganfanon.md](/ganfanon.md) | Markdown | 1,021 | 0 | 334 | 1,355 |
| [go.work](/go.work) | Go Work File | 13 | 0 | 2 | 15 |
| [helm/ceramic-trade/Chart.yaml](/helm/ceramic-trade/Chart.yaml) | YAML | 6 | 7 | 1 | 14 |
| [helm/ceramic-trade/files/init-es.sh](/helm/ceramic-trade/files/init-es.sh) | Shell Script | 95 | 33 | 11 | 139 |
| [helm/ceramic-trade/files/init-kafka-topics.sh](/helm/ceramic-trade/files/init-kafka-topics.sh) | Shell Script | 30 | 7 | 8 | 45 |
| [helm/ceramic-trade/files/init-rustfs.sh](/helm/ceramic-trade/files/init-rustfs.sh) | Shell Script | 66 | 25 | 13 | 104 |
| [helm/ceramic-trade/migrations/ca-svc/000001\_create\_certificates.down.sql](/helm/ceramic-trade/migrations/ca-svc/000001_create_certificates.down.sql) | MS SQL | 1 | 0 | 1 | 2 |
| [helm/ceramic-trade/migrations/ca-svc/000001\_create\_certificates.up.sql](/helm/ceramic-trade/migrations/ca-svc/000001_create_certificates.up.sql) | MS SQL | 19 | 14 | 2 | 35 |
| [helm/ceramic-trade/migrations/ca-svc/000002\_create\_ca\_root.down.sql](/helm/ceramic-trade/migrations/ca-svc/000002_create_ca_root.down.sql) | MS SQL | 1 | 0 | 1 | 2 |
| [helm/ceramic-trade/migrations/ca-svc/000002\_create\_ca\_root.up.sql](/helm/ceramic-trade/migrations/ca-svc/000002_create_ca_root.up.sql) | MS SQL | 7 | 6 | 1 | 14 |
| [helm/ceramic-trade/migrations/ca-svc/000004\_create\_contracts.down.sql](/helm/ceramic-trade/migrations/ca-svc/000004_create_contracts.down.sql) | MS SQL | 1 | 0 | 1 | 2 |
| [helm/ceramic-trade/migrations/ca-svc/000004\_create\_contracts.up.sql](/helm/ceramic-trade/migrations/ca-svc/000004_create_contracts.up.sql) | MS SQL | 14 | 5 | 2 | 21 |
| [helm/ceramic-trade/migrations/ca-svc/000005\_create\_signatures.down.sql](/helm/ceramic-trade/migrations/ca-svc/000005_create_signatures.down.sql) | MS SQL | 1 | 0 | 1 | 2 |
| [helm/ceramic-trade/migrations/ca-svc/000005\_create\_signatures.up.sql](/helm/ceramic-trade/migrations/ca-svc/000005_create_signatures.up.sql) | MS SQL | 10 | 6 | 2 | 18 |
| [helm/ceramic-trade/migrations/order-svc/000001\_create\_order\_tables.down.sql](/helm/ceramic-trade/migrations/order-svc/000001_create_order_tables.down.sql) | MS SQL | 9 | 1 | 1 | 11 |
| [helm/ceramic-trade/migrations/order-svc/000001\_create\_order\_tables.up.sql](/helm/ceramic-trade/migrations/order-svc/000001_create_order_tables.up.sql) | MS SQL | 126 | 28 | 10 | 164 |
| [helm/ceramic-trade/migrations/order-svc/000002\_create\_outbox.down.sql](/helm/ceramic-trade/migrations/order-svc/000002_create_outbox.down.sql) | MS SQL | 2 | 0 | 1 | 3 |
| [helm/ceramic-trade/migrations/order-svc/000002\_create\_outbox.up.sql](/helm/ceramic-trade/migrations/order-svc/000002_create_outbox.up.sql) | MS SQL | 29 | 7 | 3 | 39 |
| [helm/ceramic-trade/migrations/order-svc/000003\_create\_consumer\_tables.down.sql](/helm/ceramic-trade/migrations/order-svc/000003_create_consumer_tables.down.sql) | MS SQL | 2 | 0 | 1 | 3 |
| [helm/ceramic-trade/migrations/order-svc/000003\_create\_consumer\_tables.up.sql](/helm/ceramic-trade/migrations/order-svc/000003_create_consumer_tables.up.sql) | MS SQL | 21 | 6 | 3 | 30 |
| [helm/ceramic-trade/migrations/payment-svc/000001\_create\_payment\_tables.down.sql](/helm/ceramic-trade/migrations/payment-svc/000001_create_payment_tables.down.sql) | MS SQL | 2 | 3 | 1 | 6 |
| [helm/ceramic-trade/migrations/payment-svc/000001\_create\_payment\_tables.up.sql](/helm/ceramic-trade/migrations/payment-svc/000001_create_payment_tables.up.sql) | MS SQL | 29 | 11 | 2 | 42 |
| [helm/ceramic-trade/migrations/product-svc/000001\_create\_product\_tables.down.sql](/helm/ceramic-trade/migrations/product-svc/000001_create_product_tables.down.sql) | MS SQL | 6 | 1 | 1 | 8 |
| [helm/ceramic-trade/migrations/product-svc/000001\_create\_product\_tables.up.sql](/helm/ceramic-trade/migrations/product-svc/000001_create_product_tables.up.sql) | MS SQL | 65 | 29 | 11 | 105 |
| [helm/ceramic-trade/migrations/product-svc/000002\_create\_coupon\_tables.down.sql](/helm/ceramic-trade/migrations/product-svc/000002_create_coupon_tables.down.sql) | MS SQL | 3 | 0 | 1 | 4 |
| [helm/ceramic-trade/migrations/product-svc/000002\_create\_coupon\_tables.up.sql](/helm/ceramic-trade/migrations/product-svc/000002_create_coupon_tables.up.sql) | MS SQL | 59 | 21 | 5 | 85 |
| [helm/ceramic-trade/migrations/product-svc/000003\_create\_consumer\_tables.down.sql](/helm/ceramic-trade/migrations/product-svc/000003_create_consumer_tables.down.sql) | MS SQL | 2 | 0 | 1 | 3 |
| [helm/ceramic-trade/migrations/product-svc/000003\_create\_consumer\_tables.up.sql](/helm/ceramic-trade/migrations/product-svc/000003_create_consumer_tables.up.sql) | MS SQL | 21 | 4 | 4 | 29 |
| [helm/ceramic-trade/migrations/sourcing-svc/000001\_create\_sourcing\_tables.down.sql](/helm/ceramic-trade/migrations/sourcing-svc/000001_create_sourcing_tables.down.sql) | MS SQL | 6 | 1 | 1 | 8 |
| [helm/ceramic-trade/migrations/sourcing-svc/000001\_create\_sourcing\_tables.up.sql](/helm/ceramic-trade/migrations/sourcing-svc/000001_create_sourcing_tables.up.sql) | MS SQL | 57 | 23 | 7 | 87 |
| [helm/ceramic-trade/migrations/sourcing-svc/000002\_create\_outbox.down.sql](/helm/ceramic-trade/migrations/sourcing-svc/000002_create_outbox.down.sql) | MS SQL | 2 | 0 | 1 | 3 |
| [helm/ceramic-trade/migrations/sourcing-svc/000002\_create\_outbox.up.sql](/helm/ceramic-trade/migrations/sourcing-svc/000002_create_outbox.up.sql) | MS SQL | 29 | 5 | 3 | 37 |
| [helm/ceramic-trade/migrations/sourcing-svc/000003\_create\_consumer\_tables.down.sql](/helm/ceramic-trade/migrations/sourcing-svc/000003_create_consumer_tables.down.sql) | MS SQL | 2 | 0 | 1 | 3 |
| [helm/ceramic-trade/migrations/sourcing-svc/000003\_create\_consumer\_tables.up.sql](/helm/ceramic-trade/migrations/sourcing-svc/000003_create_consumer_tables.up.sql) | MS SQL | 21 | 6 | 3 | 30 |
| [helm/ceramic-trade/migrations/user-svc/000001\_create\_users.down.sql](/helm/ceramic-trade/migrations/user-svc/000001_create_users.down.sql) | MS SQL | 1 | 0 | 1 | 2 |
| [helm/ceramic-trade/migrations/user-svc/000001\_create\_users.up.sql](/helm/ceramic-trade/migrations/user-svc/000001_create_users.up.sql) | MS SQL | 31 | 21 | 3 | 55 |
| [helm/ceramic-trade/migrations/user-svc/000002\_create\_supplier\_tags.down.sql](/helm/ceramic-trade/migrations/user-svc/000002_create_supplier_tags.down.sql) | MS SQL | 1 | 0 | 1 | 2 |
| [helm/ceramic-trade/migrations/user-svc/000002\_create\_supplier\_tags.up.sql](/helm/ceramic-trade/migrations/user-svc/000002_create_supplier_tags.up.sql) | MS SQL | 7 | 9 | 2 | 18 |
| [helm/ceramic-trade/migrations/user-svc/000003\_create\_outbox.down.sql](/helm/ceramic-trade/migrations/user-svc/000003_create_outbox.down.sql) | MS SQL | 3 | 0 | 1 | 4 |
| [helm/ceramic-trade/migrations/user-svc/000003\_create\_outbox.up.sql](/helm/ceramic-trade/migrations/user-svc/000003_create_outbox.up.sql) | MS SQL | 33 | 8 | 4 | 45 |
| [helm/ceramic-trade/templates/backup-cronjobs.yaml](/helm/ceramic-trade/templates/backup-cronjobs.yaml) | YAML | 76 | 15 | 1 | 92 |
| [helm/ceramic-trade/templates/configmap.yaml](/helm/ceramic-trade/templates/configmap.yaml) | YAML | 45 | 37 | 3 | 85 |
| [helm/ceramic-trade/templates/deployments.yaml](/helm/ceramic-trade/templates/deployments.yaml) | YAML | 142 | 41 | 1 | 184 |
| [helm/ceramic-trade/templates/gateway-ingress.yaml](/helm/ceramic-trade/templates/gateway-ingress.yaml) | YAML | 49 | 17 | 1 | 67 |
| [helm/ceramic-trade/templates/infra-elasticsearch-netpol.yaml](/helm/ceramic-trade/templates/infra-elasticsearch-netpol.yaml) | YAML | 28 | 9 | 1 | 38 |
| [helm/ceramic-trade/templates/infra-init-jobs.yaml](/helm/ceramic-trade/templates/infra-init-jobs.yaml) | YAML | 166 | 9 | 1 | 176 |
| [helm/ceramic-trade/templates/infra-initdb-configmaps.yaml](/helm/ceramic-trade/templates/infra-initdb-configmaps.yaml) | YAML | 97 | 8 | 14 | 119 |
| [helm/ceramic-trade/templates/infra-networkpolicies.yaml](/helm/ceramic-trade/templates/infra-networkpolicies.yaml) | YAML | 179 | 30 | 1 | 210 |
| [helm/ceramic-trade/templates/infra-observability.yaml](/helm/ceramic-trade/templates/infra-observability.yaml) | YAML | 445 | 43 | 12 | 500 |
| [helm/ceramic-trade/templates/infra-statefulsets.yaml](/helm/ceramic-trade/templates/infra-statefulsets.yaml) | YAML | 459 | 30 | 7 | 496 |
| [helm/ceramic-trade/templates/ingress-controller-configmap.yaml](/helm/ceramic-trade/templates/ingress-controller-configmap.yaml) | YAML | 17 | 3 | 1 | 21 |
| [helm/ceramic-trade/templates/migration-hook.yaml](/helm/ceramic-trade/templates/migration-hook.yaml) | YAML | 201 | 46 | 3 | 250 |
| [helm/ceramic-trade/templates/migrations-configmaps.yaml](/helm/ceramic-trade/templates/migrations-configmaps.yaml) | YAML | 15 | 4 | 1 | 20 |
| [helm/ceramic-trade/templates/networkpolicy.yaml](/helm/ceramic-trade/templates/networkpolicy.yaml) | YAML | 71 | 32 | 1 | 104 |
| [helm/ceramic-trade/templates/secrets.yaml](/helm/ceramic-trade/templates/secrets.yaml) | YAML | 121 | 34 | 1 | 156 |
| [helm/ceramic-trade/templates/services.yaml](/helm/ceramic-trade/templates/services.yaml) | YAML | 44 | 10 | 2 | 56 |
| [helm/ceramic-trade/values-dev.yaml](/helm/ceramic-trade/values-dev.yaml) | YAML | 76 | 10 | 5 | 91 |
| [helm/ceramic-trade/values-prod.yaml](/helm/ceramic-trade/values-prod.yaml) | YAML | 100 | 21 | 7 | 128 |
| [helm/ceramic-trade/values-staging.yaml](/helm/ceramic-trade/values-staging.yaml) | YAML | 78 | 12 | 5 | 95 |
| [helm/ceramic-trade/values.yaml](/helm/ceramic-trade/values.yaml) | YAML | 279 | 87 | 30 | 396 |
| [pkg/apperr/errors.go](/pkg/apperr/errors.go) | Go | 116 | 78 | 17 | 211 |
| [pkg/apperr/errors\_internal\_test.go](/pkg/apperr/errors_internal_test.go) | Go | 111 | 14 | 12 | 137 |
| [pkg/apperr/errors\_test.go](/pkg/apperr/errors_test.go) | Go | 258 | 30 | 29 | 317 |
| [pkg/apperr/grpc.go](/pkg/apperr/grpc.go) | Go | 57 | 25 | 9 | 91 |
| [pkg/apperr/grpc\_test.go](/pkg/apperr/grpc_test.go) | Go | 145 | 22 | 12 | 179 |
| [pkg/certreason/reason.go](/pkg/certreason/reason.go) | Go | 38 | 5 | 5 | 48 |
| [pkg/certreason/reason\_test.go](/pkg/certreason/reason_test.go) | Go | 37 | 0 | 5 | 42 |
| [pkg/config/config.go](/pkg/config/config.go) | Go | 167 | 98 | 25 | 290 |
| [pkg/config/config\_test.go](/pkg/config/config_test.go) | Go | 382 | 70 | 104 | 556 |
| [pkg/db/dbtest/verify.go](/pkg/db/dbtest/verify.go) | Go | 60 | 15 | 12 | 87 |
| [pkg/db/dbtest/verify\_test.go](/pkg/db/dbtest/verify_test.go) | Go | 91 | 2 | 21 | 114 |
| [pkg/db/helper.go](/pkg/db/helper.go) | Go | 240 | 105 | 24 | 369 |
| [pkg/db/helper\_test.go](/pkg/db/helper_test.go) | Go | 385 | 32 | 62 | 479 |
| [pkg/db/insert.go](/pkg/db/insert.go) | Go | 75 | 44 | 17 | 136 |
| [pkg/db/insert\_test.go](/pkg/db/insert_test.go) | Go | 210 | 26 | 48 | 284 |
| [pkg/db/mysql.go](/pkg/db/mysql.go) | Go | 55 | 27 | 11 | 93 |
| [pkg/db/mysql\_internal\_test.go](/pkg/db/mysql_internal_test.go) | Go | 30 | 4 | 8 | 42 |
| [pkg/db/mysql\_test.go](/pkg/db/mysql_test.go) | Go | 127 | 15 | 21 | 163 |
| [pkg/db/scan.go](/pkg/db/scan.go) | Go | 167 | 74 | 28 | 269 |
| [pkg/db/scan\_internal\_test.go](/pkg/db/scan_internal_test.go) | Go | 93 | 19 | 8 | 120 |
| [pkg/db/scan\_test.go](/pkg/db/scan_test.go) | Go | 442 | 20 | 95 | 557 |
| [pkg/db/tag\_internal\_test.go](/pkg/db/tag_internal_test.go) | Go | 26 | 2 | 4 | 32 |
| [pkg/go.mod](/pkg/go.mod) | Go Module File | 112 | 0 | 6 | 118 |
| [pkg/go.sum](/pkg/go.sum) | Go Checksum File | 297 | 0 | 1 | 298 |
| [pkg/grpcx/auth.go](/pkg/grpcx/auth.go) | Go | 70 | 64 | 12 | 146 |
| [pkg/grpcx/auth\_test.go](/pkg/grpcx/auth_test.go) | Go | 107 | 17 | 15 | 139 |
| [pkg/grpcx/chain.go](/pkg/grpcx/chain.go) | Go | 64 | 36 | 10 | 110 |
| [pkg/grpcx/chain\_test.go](/pkg/grpcx/chain_test.go) | Go | 304 | 25 | 44 | 373 |
| [pkg/grpcx/circuitbreaker.go](/pkg/grpcx/circuitbreaker.go) | Go | 204 | 59 | 23 | 286 |
| [pkg/grpcx/circuitbreaker\_internal\_test.go](/pkg/grpcx/circuitbreaker_internal_test.go) | Go | 35 | 11 | 6 | 52 |
| [pkg/grpcx/circuitbreaker\_test.go](/pkg/grpcx/circuitbreaker_test.go) | Go | 363 | 67 | 56 | 486 |
| [pkg/grpcx/metrics.go](/pkg/grpcx/metrics.go) | Go | 83 | 23 | 12 | 118 |
| [pkg/grpcx/metrics\_test.go](/pkg/grpcx/metrics_test.go) | Go | 153 | 18 | 24 | 195 |
| [pkg/grpcx/retry.go](/pkg/grpcx/retry.go) | Go | 92 | 36 | 20 | 148 |
| [pkg/grpcx/retry\_internal\_test.go](/pkg/grpcx/retry_internal_test.go) | Go | 22 | 3 | 5 | 30 |
| [pkg/grpcx/retry\_test.go](/pkg/grpcx/retry_test.go) | Go | 237 | 49 | 48 | 334 |
| [pkg/grpcx/server.go](/pkg/grpcx/server.go) | Go | 41 | 42 | 7 | 90 |
| [pkg/grpcx/server\_test.go](/pkg/grpcx/server_test.go) | Go | 167 | 21 | 26 | 214 |
| [pkg/grpcx/statsauth.go](/pkg/grpcx/statsauth.go) | Go | 79 | 36 | 10 | 125 |
| [pkg/grpcx/statsauth\_test.go](/pkg/grpcx/statsauth_test.go) | Go | 103 | 20 | 28 | 151 |
| [pkg/grpcx/testhelpers\_test.go](/pkg/grpcx/testhelpers_test.go) | Go | 31 | 8 | 7 | 46 |
| [pkg/grpcx/timeout.go](/pkg/grpcx/timeout.go) | Go | 38 | 7 | 6 | 51 |
| [pkg/grpcx/timeout\_test.go](/pkg/grpcx/timeout_test.go) | Go | 94 | 5 | 16 | 115 |
| [pkg/health/checkers.go](/pkg/health/checkers.go) | Go | 20 | 16 | 13 | 49 |
| [pkg/health/checkers\_test.go](/pkg/health/checkers_test.go) | Go | 65 | 0 | 20 | 85 |
| [pkg/health/grpc\_health.go](/pkg/health/grpc_health.go) | Go | 87 | 61 | 16 | 164 |
| [pkg/health/grpc\_health\_test.go](/pkg/health/grpc_health_test.go) | Go | 272 | 62 | 64 | 398 |
| [pkg/health/health.go](/pkg/health/health.go) | Go | 78 | 38 | 12 | 128 |
| [pkg/health/health\_internal\_test.go](/pkg/health/health_internal_test.go) | Go | 47 | 8 | 10 | 65 |
| [pkg/health/health\_test.go](/pkg/health/health_test.go) | Go | 168 | 28 | 44 | 240 |
| [pkg/health/kafkacheck/checker.go](/pkg/health/kafkacheck/checker.go) | Go | 35 | 16 | 8 | 59 |
| [pkg/health/kafkacheck/checker\_test.go](/pkg/health/kafkacheck/checker_test.go) | Go | 63 | 6 | 13 | 82 |
| [pkg/jwtx/jwt.go](/pkg/jwtx/jwt.go) | Go | 167 | 93 | 18 | 278 |
| [pkg/jwtx/jwt\_test.go](/pkg/jwtx/jwt_test.go) | Go | 363 | 59 | 43 | 465 |
| [pkg/jwtx/metrics.go](/pkg/jwtx/metrics.go) | Go | 23 | 6 | 4 | 33 |
| [pkg/jwtx/refresh.go](/pkg/jwtx/refresh.go) | Go | 93 | 41 | 13 | 147 |
| [pkg/jwtx/refresh\_test.go](/pkg/jwtx/refresh_test.go) | Go | 56 | 7 | 15 | 78 |
| [pkg/jwtx/roles.go](/pkg/jwtx/roles.go) | Go | 21 | 11 | 4 | 36 |
| [pkg/jwtx/roles\_test.go](/pkg/jwtx/roles_test.go) | Go | 42 | 5 | 8 | 55 |
| [pkg/locale/country.go](/pkg/locale/country.go) | Go | 32 | 6 | 3 | 41 |
| [pkg/locale/language.go](/pkg/locale/language.go) | Go | 42 | 7 | 5 | 54 |
| [pkg/locale/locale\_internal\_test.go](/pkg/locale/locale_internal_test.go) | Go | 53 | 20 | 12 | 85 |
| [pkg/locale/locale\_test.go](/pkg/locale/locale_test.go) | Go | 109 | 20 | 13 | 142 |
| [pkg/locale/region.go](/pkg/locale/region.go) | Go | 35 | 27 | 9 | 71 |
| [pkg/logger/audit.go](/pkg/logger/audit.go) | Go | 316 | 119 | 39 | 474 |
| [pkg/logger/audit\_internal\_test.go](/pkg/logger/audit_internal_test.go) | Go | 59 | 15 | 17 | 91 |
| [pkg/logger/audit\_test.go](/pkg/logger/audit_test.go) | Go | 483 | 76 | 84 | 643 |
| [pkg/logger/logger.go](/pkg/logger/logger.go) | Go | 457 | 153 | 68 | 678 |
| [pkg/logger/logger\_test.go](/pkg/logger/logger_test.go) | Go | 892 | 94 | 134 | 1,120 |
| [pkg/middleware/httpmetrics.go](/pkg/middleware/httpmetrics.go) | Go | 39 | 16 | 7 | 62 |
| [pkg/middleware/httpmetrics\_internal\_test.go](/pkg/middleware/httpmetrics_internal_test.go) | Go | 48 | 8 | 12 | 68 |
| [pkg/middleware/jwt.go](/pkg/middleware/jwt.go) | Go | 183 | 102 | 30 | 315 |
| [pkg/middleware/jwt\_internal\_test.go](/pkg/middleware/jwt_internal_test.go) | Go | 19 | 7 | 9 | 35 |
| [pkg/middleware/jwt\_optional\_test.go](/pkg/middleware/jwt_optional_test.go) | Go | 111 | 10 | 25 | 146 |
| [pkg/middleware/jwt\_test.go](/pkg/middleware/jwt_test.go) | Go | 275 | 37 | 63 | 375 |
| [pkg/middleware/jwt\_token\_test.go](/pkg/middleware/jwt_token_test.go) | Go | 164 | 23 | 32 | 219 |
| [pkg/middleware/metrics.go](/pkg/middleware/metrics.go) | Go | 24 | 8 | 5 | 37 |
| [pkg/middleware/metrics\_internal\_test.go](/pkg/middleware/metrics_internal_test.go) | Go | 30 | 13 | 5 | 48 |
| [pkg/middleware/paging.go](/pkg/middleware/paging.go) | Go | 5 | 10 | 2 | 17 |
| [pkg/middleware/paging\_test.go](/pkg/middleware/paging_test.go) | Go | 51 | 8 | 8 | 67 |
| [pkg/middleware/ratelimit.go](/pkg/middleware/ratelimit.go) | Go | 254 | 112 | 38 | 404 |
| [pkg/middleware/ratelimit\_internal\_test.go](/pkg/middleware/ratelimit_internal_test.go) | Go | 189 | 41 | 39 | 269 |
| [pkg/middleware/ratelimit\_test.go](/pkg/middleware/ratelimit_test.go) | Go | 605 | 114 | 101 | 820 |
| [pkg/middleware/rbac.go](/pkg/middleware/rbac.go) | Go | 29 | 15 | 6 | 50 |
| [pkg/middleware/rbac\_test.go](/pkg/middleware/rbac_test.go) | Go | 99 | 5 | 16 | 120 |
| [pkg/otelx/export\_test.go](/pkg/otelx/export_test.go) | Go | 39 | 15 | 9 | 63 |
| [pkg/otelx/otelx.go](/pkg/otelx/otelx.go) | Go | 160 | 86 | 21 | 267 |
| [pkg/otelx/otelx\_test.go](/pkg/otelx/otelx_test.go) | Go | 328 | 58 | 44 | 430 |
| [pkg/outbox/config.go](/pkg/outbox/config.go) | Go | 193 | 46 | 36 | 275 |
| [pkg/outbox/config\_internal\_test.go](/pkg/outbox/config_internal_test.go) | Go | 91 | 11 | 16 | 118 |
| [pkg/outbox/config\_test.go](/pkg/outbox/config_test.go) | Go | 183 | 11 | 12 | 206 |
| [pkg/outbox/consumer.go](/pkg/outbox/consumer.go) | Go | 304 | 112 | 32 | 448 |
| [pkg/outbox/consumer\_test.go](/pkg/outbox/consumer_test.go) | Go | 795 | 66 | 178 | 1,039 |
| [pkg/outbox/ddl.go](/pkg/outbox/ddl.go) | Go | 51 | 6 | 5 | 62 |
| [pkg/outbox/doc.go](/pkg/outbox/doc.go) | Go | 1 | 23 | 1 | 25 |
| [pkg/outbox/metrics.go](/pkg/outbox/metrics.go) | Go | 101 | 14 | 17 | 132 |
| [pkg/outbox/metrics\_test.go](/pkg/outbox/metrics_test.go) | Go | 90 | 0 | 15 | 105 |
| [pkg/outbox/retry.go](/pkg/outbox/retry.go) | Go | 19 | 6 | 5 | 30 |
| [pkg/outbox/tracing.go](/pkg/outbox/tracing.go) | Go | 79 | 18 | 12 | 109 |
| [pkg/outbox/tracing\_test.go](/pkg/outbox/tracing_test.go) | Go | 84 | 7 | 16 | 107 |
| [pkg/outbox/types.go](/pkg/outbox/types.go) | Go | 120 | 42 | 20 | 182 |
| [pkg/outbox/types\_test.go](/pkg/outbox/types_test.go) | Go | 236 | 13 | 52 | 301 |
| [pkg/outbox/worker.go](/pkg/outbox/worker.go) | Go | 436 | 146 | 42 | 624 |
| [pkg/outbox/worker\_contract\_test.go](/pkg/outbox/worker_contract_test.go) | Go | 392 | 76 | 89 | 557 |
| [pkg/outbox/worker\_internal\_test.go](/pkg/outbox/worker_internal_test.go) | Go | 434 | 75 | 89 | 598 |
| [pkg/testutil/testutil.go](/pkg/testutil/testutil.go) | Go | 56 | 37 | 10 | 103 |
| [pkg/testutil/testutil\_internal\_test.go](/pkg/testutil/testutil_internal_test.go) | Go | 34 | 3 | 7 | 44 |
| [pkg/testutil/testutil\_test.go](/pkg/testutil/testutil_test.go) | Go | 100 | 26 | 26 | 152 |
| [proto/buf.gen.docs.yaml](/proto/buf.gen.docs.yaml) | YAML | 6 | 3 | 2 | 11 |
| [proto/buf.gen.yaml](/proto/buf.gen.yaml) | YAML | 9 | 3 | 3 | 15 |
| [proto/buf.yaml](/proto/buf.yaml) | YAML | 15 | 2 | 2 | 19 |
| [proto/ca/v1/ca.proto](/proto/ca/v1/ca.proto) | Protocol Buffers | 128 | 123 | 34 | 285 |
| [proto/common/v1/common.proto](/proto/common/v1/common.proto) | Protocol Buffers | 30 | 117 | 15 | 162 |
| [proto/go.mod](/proto/go.mod) | Go Module File | 15 | 0 | 4 | 19 |
| [proto/go.sum](/proto/go.sum) | Go Checksum File | 36 | 0 | 1 | 37 |
| [proto/order/v1/order.proto](/proto/order/v1/order.proto) | Protocol Buffers | 59 | 55 | 14 | 128 |
| [proto/payment/v1/payment.proto](/proto/payment/v1/payment.proto) | Protocol Buffers | 122 | 113 | 35 | 270 |
| [proto/product/v1/product.proto](/proto/product/v1/product.proto) | Protocol Buffers | 165 | 118 | 36 | 319 |
| [proto/sourcing/v1/sourcing.proto](/proto/sourcing/v1/sourcing.proto) | Protocol Buffers | 32 | 42 | 12 | 86 |
| [proto/user/v1/user.proto](/proto/user/v1/user.proto) | Protocol Buffers | 70 | 76 | 17 | 163 |
| [scripts/fix-wsl-network.sh](/scripts/fix-wsl-network.sh) | Shell Script | 18 | 11 | 7 | 36 |
| [scripts/init-databases.sql](/scripts/init-databases.sql) | MS SQL | 19 | 9 | 5 | 33 |
| [scripts/init-es.sh](/scripts/init-es.sh) | Shell Script | 95 | 33 | 11 | 139 |
| [scripts/init-kafka-topics.sh](/scripts/init-kafka-topics.sh) | Shell Script | 30 | 7 | 8 | 45 |
| [scripts/init-mongo.js](/scripts/init-mongo.js) | JavaScript | 29 | 26 | 9 | 64 |
| [scripts/init-rustfs.sh](/scripts/init-rustfs.sh) | Shell Script | 66 | 25 | 13 | 104 |
| [scripts/migrate.sh](/scripts/migrate.sh) | Shell Script | 137 | 32 | 20 | 189 |
| [scripts/review/doclint.py](/scripts/review/doclint.py) | Python | 388 | 48 | 35 | 471 |
| [services/ca-svc/Dockerfile](/services/ca-svc/Dockerfile) | Docker | 14 | 5 | 2 | 21 |
| [services/ca-svc/cmd/config.go](/services/ca-svc/cmd/config.go) | Go | 80 | 28 | 13 | 121 |
| [services/ca-svc/cmd/config\_test.go](/services/ca-svc/cmd/config_test.go) | Go | 110 | 7 | 16 | 133 |
| [services/ca-svc/cmd/main.go](/services/ca-svc/cmd/main.go) | Go | 175 | 64 | 31 | 270 |
| [services/ca-svc/cmd/main\_test.go](/services/ca-svc/cmd/main_test.go) | Go | 117 | 0 | 22 | 139 |
| [services/ca-svc/go.mod](/services/ca-svc/go.mod) | Go Module File | 140 | 0 | 7 | 147 |
| [services/ca-svc/go.sum](/services/ca-svc/go.sum) | Go Checksum File | 326 | 0 | 1 | 327 |
| [services/ca-svc/internal/certificate/ca.go](/services/ca-svc/internal/certificate/ca.go) | Go | 117 | 9 | 20 | 146 |
| [services/ca-svc/internal/certificate/ca\_test.go](/services/ca-svc/internal/certificate/ca_test.go) | Go | 291 | 56 | 46 | 393 |
| [services/ca-svc/internal/certificate/cache.go](/services/ca-svc/internal/certificate/cache.go) | Go | 29 | 13 | 10 | 52 |
| [services/ca-svc/internal/certificate/cache\_test.go](/services/ca-svc/internal/certificate/cache_test.go) | Go | 47 | 8 | 15 | 70 |
| [services/ca-svc/internal/certificate/crypto.go](/services/ca-svc/internal/certificate/crypto.go) | Go | 50 | 6 | 14 | 70 |
| [services/ca-svc/internal/certificate/crypto\_test.go](/services/ca-svc/internal/certificate/crypto_test.go) | Go | 83 | 4 | 34 | 121 |
| [services/ca-svc/internal/certificate/helpers\_test.go](/services/ca-svc/internal/certificate/helpers_test.go) | Go | 96 | 24 | 20 | 140 |
| [services/ca-svc/internal/certificate/integration\_test.go](/services/ca-svc/internal/certificate/integration_test.go) | Go | 378 | 82 | 72 | 532 |
| [services/ca-svc/internal/certificate/metrics.go](/services/ca-svc/internal/certificate/metrics.go) | Go | 43 | 5 | 7 | 55 |
| [services/ca-svc/internal/certificate/metrics\_internal\_test.go](/services/ca-svc/internal/certificate/metrics_internal_test.go) | Go | 224 | 32 | 49 | 305 |
| [services/ca-svc/internal/certificate/service.go](/services/ca-svc/internal/certificate/service.go) | Go | 412 | 99 | 55 | 566 |
| [services/ca-svc/internal/certificate/service\_asof\_test.go](/services/ca-svc/internal/certificate/service_asof_test.go) | Go | 235 | 19 | 33 | 287 |
| [services/ca-svc/internal/certificate/service\_audit\_test.go](/services/ca-svc/internal/certificate/service_audit_test.go) | Go | 151 | 12 | 34 | 197 |
| [services/ca-svc/internal/certificate/service\_test.go](/services/ca-svc/internal/certificate/service_test.go) | Go | 276 | 32 | 64 | 372 |
| [services/ca-svc/internal/certificate/service\_verify\_test.go](/services/ca-svc/internal/certificate/service_verify_test.go) | Go | 337 | 47 | 73 | 457 |
| [services/ca-svc/internal/certificate/status\_constants\_test.go](/services/ca-svc/internal/certificate/status_constants_test.go) | Go | 9 | 3 | 4 | 16 |
| [services/ca-svc/internal/certificate/store.go](/services/ca-svc/internal/certificate/store.go) | Go | 136 | 32 | 25 | 193 |
| [services/ca-svc/internal/contract/errors.go](/services/ca-svc/internal/contract/errors.go) | Go | 14 | 19 | 12 | 45 |
| [services/ca-svc/internal/contract/grpc.go](/services/ca-svc/internal/contract/grpc.go) | Go | 121 | 38 | 15 | 174 |
| [services/ca-svc/internal/contract/grpc\_test.go](/services/ca-svc/internal/contract/grpc_test.go) | Go | 158 | 10 | 19 | 187 |
| [services/ca-svc/internal/contract/hash.go](/services/ca-svc/internal/contract/hash.go) | Go | 36 | 14 | 8 | 58 |
| [services/ca-svc/internal/contract/hash\_test.go](/services/ca-svc/internal/contract/hash_test.go) | Go | 62 | 4 | 12 | 78 |
| [services/ca-svc/internal/contract/integration\_test.go](/services/ca-svc/internal/contract/integration_test.go) | Go | 271 | 49 | 58 | 378 |
| [services/ca-svc/internal/contract/interceptor\_test.go](/services/ca-svc/internal/contract/interceptor_test.go) | Go | 146 | 13 | 24 | 183 |
| [services/ca-svc/internal/contract/model.go](/services/ca-svc/internal/contract/model.go) | Go | 39 | 13 | 6 | 58 |
| [services/ca-svc/internal/contract/money.go](/services/ca-svc/internal/contract/money.go) | Go | 70 | 24 | 12 | 106 |
| [services/ca-svc/internal/contract/money\_test.go](/services/ca-svc/internal/contract/money_test.go) | Go | 143 | 10 | 19 | 172 |
| [services/ca-svc/internal/contract/service.go](/services/ca-svc/internal/contract/service.go) | Go | 497 | 120 | 50 | 667 |
| [services/ca-svc/internal/contract/service\_test.go](/services/ca-svc/internal/contract/service_test.go) | Go | 968 | 92 | 165 | 1,225 |
| [services/ca-svc/internal/contract/store.go](/services/ca-svc/internal/contract/store.go) | Go | 174 | 42 | 30 | 246 |
| [services/ca-svc/internal/contract/store\_mysql\_test.go](/services/ca-svc/internal/contract/store_mysql_test.go) | Go | 260 | 14 | 50 | 324 |
| [services/ca-svc/internal/contract/store\_test.go](/services/ca-svc/internal/contract/store_test.go) | Go | 49 | 3 | 7 | 59 |
| [services/ca-svc/internal/contract/template.go](/services/ca-svc/internal/contract/template.go) | Go | 69 | 27 | 12 | 108 |
| [services/ca-svc/internal/contract/template\_test.go](/services/ca-svc/internal/contract/template_test.go) | Go | 56 | 9 | 13 | 78 |
| [services/ca-svc/internal/contract/tx.go](/services/ca-svc/internal/contract/tx.go) | Go | 6 | 6 | 3 | 15 |
| [services/ca-svc/internal/contract/verifier.go](/services/ca-svc/internal/contract/verifier.go) | Go | 12 | 6 | 6 | 24 |
| [services/ca-svc/internal/itest/itest.go](/services/ca-svc/internal/itest/itest.go) | Go | 153 | 28 | 20 | 201 |
| [services/ca-svc/migrations/000001\_create\_certificates.down.sql](/services/ca-svc/migrations/000001_create_certificates.down.sql) | MS SQL | 1 | 0 | 1 | 2 |
| [services/ca-svc/migrations/000001\_create\_certificates.up.sql](/services/ca-svc/migrations/000001_create_certificates.up.sql) | MS SQL | 19 | 14 | 2 | 35 |
| [services/ca-svc/migrations/000002\_create\_ca\_root.down.sql](/services/ca-svc/migrations/000002_create_ca_root.down.sql) | MS SQL | 1 | 0 | 1 | 2 |
| [services/ca-svc/migrations/000002\_create\_ca\_root.up.sql](/services/ca-svc/migrations/000002_create_ca_root.up.sql) | MS SQL | 7 | 6 | 1 | 14 |
| [services/ca-svc/migrations/000004\_create\_contracts.down.sql](/services/ca-svc/migrations/000004_create_contracts.down.sql) | MS SQL | 1 | 0 | 1 | 2 |
| [services/ca-svc/migrations/000004\_create\_contracts.up.sql](/services/ca-svc/migrations/000004_create_contracts.up.sql) | MS SQL | 14 | 5 | 2 | 21 |
| [services/ca-svc/migrations/000005\_create\_signatures.down.sql](/services/ca-svc/migrations/000005_create_signatures.down.sql) | MS SQL | 1 | 0 | 1 | 2 |
| [services/ca-svc/migrations/000005\_create\_signatures.up.sql](/services/ca-svc/migrations/000005_create_signatures.up.sql) | MS SQL | 10 | 6 | 2 | 18 |
| [services/gateway/Dockerfile](/services/gateway/Dockerfile) | Docker | 14 | 5 | 2 | 21 |
| [services/gateway/go.mod](/services/gateway/go.mod) | Go Module File | 3 | 0 | 3 | 6 |
| [services/notify-svc/Dockerfile](/services/notify-svc/Dockerfile) | Docker | 14 | 5 | 2 | 21 |
| [services/notify-svc/cmd/config.go](/services/notify-svc/cmd/config.go) | Go | 81 | 6 | 11 | 98 |
| [services/notify-svc/cmd/config\_test.go](/services/notify-svc/cmd/config_test.go) | Go | 116 | 11 | 15 | 142 |
| [services/notify-svc/cmd/main.go](/services/notify-svc/cmd/main.go) | Go | 237 | 43 | 28 | 308 |
| [services/notify-svc/cmd/main\_test.go](/services/notify-svc/cmd/main_test.go) | Go | 239 | 21 | 33 | 293 |
| [services/notify-svc/go.mod](/services/notify-svc/go.mod) | Go Module File | 154 | 0 | 6 | 160 |
| [services/notify-svc/go.sum](/services/notify-svc/go.sum) | Go Checksum File | 403 | 0 | 1 | 404 |
| [services/notify-svc/internal/client/errors.go](/services/notify-svc/internal/client/errors.go) | Go | 53 | 15 | 12 | 80 |
| [services/notify-svc/internal/client/smtpMailer.go](/services/notify-svc/internal/client/smtpMailer.go) | Go | 243 | 30 | 23 | 296 |
| [services/notify-svc/internal/client/smtpMailer\_test.go](/services/notify-svc/internal/client/smtpMailer_test.go) | Go | 393 | 43 | 35 | 471 |
| [services/notify-svc/internal/client/user.go](/services/notify-svc/internal/client/user.go) | Go | 129 | 21 | 16 | 166 |
| [services/notify-svc/internal/client/user\_test.go](/services/notify-svc/internal/client/user_test.go) | Go | 351 | 23 | 27 | 401 |
| [services/notify-svc/internal/consumer/groups.go](/services/notify-svc/internal/consumer/groups.go) | Go | 58 | 14 | 6 | 78 |
| [services/notify-svc/internal/consumer/groups\_test.go](/services/notify-svc/internal/consumer/groups_test.go) | Go | 82 | 7 | 11 | 100 |
| [services/notify-svc/internal/consumer/processor.go](/services/notify-svc/internal/consumer/processor.go) | Go | 189 | 30 | 27 | 246 |
| [services/notify-svc/internal/consumer/processor\_test.go](/services/notify-svc/internal/consumer/processor_test.go) | Go | 333 | 29 | 32 | 394 |
| [services/notify-svc/internal/consumer/runner.go](/services/notify-svc/internal/consumer/runner.go) | Go | 126 | 9 | 16 | 151 |
| [services/notify-svc/internal/consumer/runner\_test.go](/services/notify-svc/internal/consumer/runner_test.go) | Go | 12 | 1 | 4 | 17 |
| [services/notify-svc/internal/handler/handlers.go](/services/notify-svc/internal/handler/handlers.go) | Go | 140 | 93 | 15 | 248 |
| [services/notify-svc/internal/handler/requests.go](/services/notify-svc/internal/handler/requests.go) | Go | 86 | 14 | 17 | 117 |
| [services/notify-svc/internal/handler/response.go](/services/notify-svc/internal/handler/response.go) | Go | 54 | 8 | 12 | 74 |
| [services/notify-svc/internal/handler/response\_test.go](/services/notify-svc/internal/handler/response_test.go) | Go | 68 | 3 | 7 | 78 |
| [services/notify-svc/internal/handler/router.go](/services/notify-svc/internal/handler/router.go) | Go | 63 | 13 | 13 | 89 |
| [services/notify-svc/internal/handler/router\_test.go](/services/notify-svc/internal/handler/router_test.go) | Go | 426 | 8 | 47 | 481 |
| [services/notify-svc/internal/handler/ws.go](/services/notify-svc/internal/handler/ws.go) | Go | 106 | 16 | 13 | 135 |
| [services/notify-svc/internal/handler/ws\_test.go](/services/notify-svc/internal/handler/ws_test.go) | Go | 182 | 8 | 25 | 215 |
| [services/notify-svc/internal/integration/app\_test.go](/services/notify-svc/internal/integration/app_test.go) | Go | 215 | 24 | 32 | 271 |
| [services/notify-svc/internal/integration/catchup\_test.go](/services/notify-svc/internal/integration/catchup_test.go) | Go | 302 | 27 | 37 | 366 |
| [services/notify-svc/internal/integration/consumer\_scenarios\_test.go](/services/notify-svc/internal/integration/consumer_scenarios_test.go) | Go | 103 | 10 | 18 | 131 |
| [services/notify-svc/internal/integration/containers\_test.go](/services/notify-svc/internal/integration/containers_test.go) | Go | 236 | 22 | 21 | 279 |
| [services/notify-svc/internal/integration/helpers\_test.go](/services/notify-svc/internal/integration/helpers_test.go) | Go | 145 | 15 | 20 | 180 |
| [services/notify-svc/internal/integration/kafka\_runner\_test.go](/services/notify-svc/internal/integration/kafka_runner_test.go) | Go | 203 | 22 | 29 | 254 |
| [services/notify-svc/internal/integration/rest\_scenarios\_test.go](/services/notify-svc/internal/integration/rest_scenarios_test.go) | Go | 266 | 30 | 29 | 325 |
| [services/notify-svc/internal/integration/store\_test.go](/services/notify-svc/internal/integration/store_test.go) | Go | 544 | 58 | 69 | 671 |
| [services/notify-svc/internal/integration/unread\_index\_test.go](/services/notify-svc/internal/integration/unread_index_test.go) | Go | 87 | 11 | 12 | 110 |
| [services/notify-svc/internal/integration/usersvc\_test.go](/services/notify-svc/internal/integration/usersvc_test.go) | Go | 116 | 11 | 17 | 144 |
| [services/notify-svc/internal/integration/ws\_scenarios\_test.go](/services/notify-svc/internal/integration/ws_scenarios_test.go) | Go | 248 | 23 | 38 | 309 |
| [services/notify-svc/internal/model/consumption.go](/services/notify-svc/internal/model/consumption.go) | Go | 23 | 12 | 5 | 40 |
| [services/notify-svc/internal/model/conversation.go](/services/notify-svc/internal/model/conversation.go) | Go | 19 | 9 | 4 | 32 |
| [services/notify-svc/internal/model/indexes.go](/services/notify-svc/internal/model/indexes.go) | Go | 53 | 16 | 10 | 79 |
| [services/notify-svc/internal/model/indexes\_test.go](/services/notify-svc/internal/model/indexes_test.go) | Go | 113 | 12 | 7 | 132 |
| [services/notify-svc/internal/model/limits.go](/services/notify-svc/internal/model/limits.go) | Go | 15 | 17 | 2 | 34 |
| [services/notify-svc/internal/model/message.go](/services/notify-svc/internal/model/message.go) | Go | 19 | 13 | 5 | 37 |
| [services/notify-svc/internal/model/model\_test.go](/services/notify-svc/internal/model/model_test.go) | Go | 313 | 23 | 20 | 356 |
| [services/notify-svc/internal/model/notification.go](/services/notify-svc/internal/model/notification.go) | Go | 52 | 12 | 8 | 72 |
| [services/notify-svc/internal/service/audit.go](/services/notify-svc/internal/service/audit.go) | Go | 77 | 17 | 13 | 107 |
| [services/notify-svc/internal/service/audit\_test.go](/services/notify-svc/internal/service/audit_test.go) | Go | 167 | 6 | 20 | 193 |
| [services/notify-svc/internal/service/auth.go](/services/notify-svc/internal/service/auth.go) | Go | 35 | 15 | 6 | 56 |
| [services/notify-svc/internal/service/auth\_test.go](/services/notify-svc/internal/service/auth_test.go) | Go | 123 | 2 | 11 | 136 |
| [services/notify-svc/internal/service/chat.go](/services/notify-svc/internal/service/chat.go) | Go | 264 | 31 | 21 | 316 |
| [services/notify-svc/internal/service/chat\_test.go](/services/notify-svc/internal/service/chat_test.go) | Go | 347 | 21 | 39 | 407 |
| [services/notify-svc/internal/service/conn.go](/services/notify-svc/internal/service/conn.go) | Go | 232 | 34 | 29 | 295 |
| [services/notify-svc/internal/service/conn\_test.go](/services/notify-svc/internal/service/conn_test.go) | Go | 294 | 20 | 32 | 346 |
| [services/notify-svc/internal/service/conversation.go](/services/notify-svc/internal/service/conversation.go) | Go | 168 | 15 | 16 | 199 |
| [services/notify-svc/internal/service/conversation\_test.go](/services/notify-svc/internal/service/conversation_test.go) | Go | 293 | 6 | 19 | 318 |
| [services/notify-svc/internal/service/email.go](/services/notify-svc/internal/service/email.go) | Go | 118 | 27 | 13 | 158 |
| [services/notify-svc/internal/service/email\_test.go](/services/notify-svc/internal/service/email_test.go) | Go | 244 | 13 | 21 | 278 |
| [services/notify-svc/internal/service/event.go](/services/notify-svc/internal/service/event.go) | Go | 86 | 21 | 12 | 119 |
| [services/notify-svc/internal/service/fakes\_test.go](/services/notify-svc/internal/service/fakes_test.go) | Go | 360 | 14 | 52 | 426 |
| [services/notify-svc/internal/service/frames.go](/services/notify-svc/internal/service/frames.go) | Go | 65 | 19 | 13 | 97 |
| [services/notify-svc/internal/service/hub.go](/services/notify-svc/internal/service/hub.go) | Go | 213 | 23 | 22 | 258 |
| [services/notify-svc/internal/service/hub\_test.go](/services/notify-svc/internal/service/hub_test.go) | Go | 408 | 28 | 52 | 488 |
| [services/notify-svc/internal/service/inbox.go](/services/notify-svc/internal/service/inbox.go) | Go | 84 | 10 | 9 | 103 |
| [services/notify-svc/internal/service/metrics.go](/services/notify-svc/internal/service/metrics.go) | Go | 54 | 10 | 8 | 72 |
| [services/notify-svc/internal/service/metrics\_test.go](/services/notify-svc/internal/service/metrics_test.go) | Go | 58 | 6 | 10 | 74 |
| [services/notify-svc/internal/service/notify.go](/services/notify-svc/internal/service/notify.go) | Go | 240 | 23 | 20 | 283 |
| [services/notify-svc/internal/service/notify\_test.go](/services/notify-svc/internal/service/notify_test.go) | Go | 349 | 33 | 27 | 409 |
| [services/notify-svc/internal/service/ports.go](/services/notify-svc/internal/service/ports.go) | Go | 141 | 34 | 22 | 197 |
| [services/notify-svc/internal/service/replay.go](/services/notify-svc/internal/service/replay.go) | Go | 66 | 18 | 11 | 95 |
| [services/notify-svc/internal/service/replay\_test.go](/services/notify-svc/internal/service/replay_test.go) | Go | 243 | 13 | 22 | 278 |
| [services/notify-svc/internal/service/roles.go](/services/notify-svc/internal/service/roles.go) | Go | 80 | 11 | 10 | 101 |
| [services/notify-svc/internal/service/roles\_test.go](/services/notify-svc/internal/service/roles_test.go) | Go | 187 | 10 | 19 | 216 |
| [services/notify-svc/internal/store/cursor.go](/services/notify-svc/internal/store/cursor.go) | Go | 49 | 13 | 7 | 69 |
| [services/notify-svc/internal/store/cursor\_test.go](/services/notify-svc/internal/store/cursor_test.go) | Go | 113 | 8 | 8 | 129 |
| [services/notify-svc/internal/store/indexes.go](/services/notify-svc/internal/store/indexes.go) | Go | 139 | 14 | 17 | 170 |
| [services/notify-svc/internal/store/indexes\_test.go](/services/notify-svc/internal/store/indexes_test.go) | Go | 193 | 15 | 15 | 223 |
| [services/notify-svc/internal/store/mongo.go](/services/notify-svc/internal/store/mongo.go) | Go | 524 | 39 | 45 | 608 |
| [services/notify-svc/internal/store/redis.go](/services/notify-svc/internal/store/redis.go) | Go | 92 | 33 | 13 | 138 |
| [services/notify-svc/internal/store/redis\_test.go](/services/notify-svc/internal/store/redis_test.go) | Go | 207 | 24 | 21 | 252 |
| [services/notify-svc/internal/store/store.go](/services/notify-svc/internal/store/store.go) | Go | 48 | 18 | 13 | 79 |
| [services/notify-svc/migrations/init-mongo.js](/services/notify-svc/migrations/init-mongo.js) | JavaScript | 29 | 26 | 9 | 64 |
| [services/order-svc/Dockerfile](/services/order-svc/Dockerfile) | Docker | 14 | 5 | 2 | 21 |
| [services/order-svc/cmd/config.go](/services/order-svc/cmd/config.go) | Go | 127 | 10 | 11 | 148 |
| [services/order-svc/cmd/config\_test.go](/services/order-svc/cmd/config_test.go) | Go | 125 | 4 | 8 | 137 |
| [services/order-svc/cmd/main.go](/services/order-svc/cmd/main.go) | Go | 368 | 26 | 35 | 429 |
| [services/order-svc/cmd/main\_test.go](/services/order-svc/cmd/main_test.go) | Go | 255 | 8 | 22 | 285 |
| [services/order-svc/go.mod](/services/order-svc/go.mod) | Go Module File | 167 | 0 | 6 | 173 |
| [services/order-svc/go.sum](/services/order-svc/go.sum) | Go Checksum File | 429 | 0 | 1 | 430 |
| [services/order-svc/internal/client/call\_test.go](/services/order-svc/internal/client/call_test.go) | Go | 213 | 10 | 20 | 243 |
| [services/order-svc/internal/client/chain\_test.go](/services/order-svc/internal/client/chain_test.go) | Go | 57 | 3 | 4 | 64 |
| [services/order-svc/internal/client/contract.go](/services/order-svc/internal/client/contract.go) | Go | 61 | 10 | 12 | 83 |
| [services/order-svc/internal/client/errors.go](/services/order-svc/internal/client/errors.go) | Go | 49 | 19 | 10 | 78 |
| [services/order-svc/internal/client/media.go](/services/order-svc/internal/client/media.go) | Go | 115 | 16 | 12 | 143 |
| [services/order-svc/internal/client/media\_test.go](/services/order-svc/internal/client/media_test.go) | Go | 62 | 4 | 5 | 71 |
| [services/order-svc/internal/client/payment.go](/services/order-svc/internal/client/payment.go) | Go | 69 | 13 | 13 | 95 |
| [services/order-svc/internal/client/product.go](/services/order-svc/internal/client/product.go) | Go | 79 | 14 | 17 | 110 |
| [services/order-svc/internal/client/user.go](/services/order-svc/internal/client/user.go) | Go | 45 | 7 | 9 | 61 |
| [services/order-svc/internal/consumer/consumer\_test.go](/services/order-svc/internal/consumer/consumer_test.go) | Go | 176 | 5 | 12 | 193 |
| [services/order-svc/internal/consumer/payment\_consumer.go](/services/order-svc/internal/consumer/payment_consumer.go) | Go | 69 | 9 | 10 | 88 |
| [services/order-svc/internal/consumer/replay.go](/services/order-svc/internal/consumer/replay.go) | Go | 51 | 5 | 5 | 61 |
| [services/order-svc/internal/consumer/run\_test.go](/services/order-svc/internal/consumer/run_test.go) | Go | 206 | 14 | 18 | 238 |
| [services/order-svc/internal/consumer/shared.go](/services/order-svc/internal/consumer/shared.go) | Go | 208 | 26 | 25 | 259 |
| [services/order-svc/internal/consumer/sourcing\_consumer.go](/services/order-svc/internal/consumer/sourcing_consumer.go) | Go | 84 | 8 | 11 | 103 |
| [services/order-svc/internal/event/event.go](/services/order-svc/internal/event/event.go) | Go | 58 | 12 | 6 | 76 |
| [services/order-svc/internal/event/event\_test.go](/services/order-svc/internal/event/event_test.go) | Go | 127 | 7 | 17 | 151 |
| [services/order-svc/internal/event/outbox.go](/services/order-svc/internal/event/outbox.go) | Go | 35 | 5 | 5 | 45 |
| [services/order-svc/internal/fulfillment/audit\_test.go](/services/order-svc/internal/fulfillment/audit_test.go) | Go | 73 | 2 | 5 | 80 |
| [services/order-svc/internal/fulfillment/service.go](/services/order-svc/internal/fulfillment/service.go) | Go | 656 | 37 | 34 | 727 |
| [services/order-svc/internal/fulfillment/service\_test.go](/services/order-svc/internal/fulfillment/service_test.go) | Go | 731 | 18 | 28 | 777 |
| [services/order-svc/internal/grpc/server.go](/services/order-svc/internal/grpc/server.go) | Go | 165 | 23 | 16 | 204 |
| [services/order-svc/internal/grpc/server\_test.go](/services/order-svc/internal/grpc/server_test.go) | Go | 333 | 31 | 30 | 394 |
| [services/order-svc/internal/handler/handler\_test.go](/services/order-svc/internal/handler/handler_test.go) | Go | 640 | 8 | 34 | 682 |
| [services/order-svc/internal/handler/handlers.go](/services/order-svc/internal/handler/handlers.go) | Go | 569 | 238 | 41 | 848 |
| [services/order-svc/internal/handler/ports.go](/services/order-svc/internal/handler/ports.go) | Go | 45 | 8 | 8 | 61 |
| [services/order-svc/internal/handler/router.go](/services/order-svc/internal/handler/router.go) | Go | 93 | 9 | 14 | 116 |
| [services/order-svc/internal/handler/views.go](/services/order-svc/internal/handler/views.go) | Go | 211 | 11 | 21 | 243 |
| [services/order-svc/internal/integration/app.go](/services/order-svc/internal/integration/app.go) | Go | 262 | 6 | 25 | 293 |
| [services/order-svc/internal/integration/containers.go](/services/order-svc/internal/integration/containers.go) | Go | 88 | 4 | 10 | 102 |
| [services/order-svc/internal/integration/itest.go](/services/order-svc/internal/integration/itest.go) | Go | 40 | 10 | 8 | 58 |
| [services/order-svc/internal/integration/kafka.go](/services/order-svc/internal/integration/kafka.go) | Go | 136 | 9 | 14 | 159 |
| [services/order-svc/internal/integration/kafka\_rest\_test.go](/services/order-svc/internal/integration/kafka_rest_test.go) | Go | 285 | 20 | 21 | 326 |
| [services/order-svc/internal/integration/media\_stuck\_test.go](/services/order-svc/internal/integration/media_stuck_test.go) | Go | 191 | 16 | 16 | 223 |
| [services/order-svc/internal/integration/migrate.go](/services/order-svc/internal/integration/migrate.go) | Go | 67 | 6 | 14 | 87 |
| [services/order-svc/internal/integration/migration\_test.go](/services/order-svc/internal/integration/migration_test.go) | Go | 185 | 10 | 22 | 217 |
| [services/order-svc/internal/integration/rustfs.go](/services/order-svc/internal/integration/rustfs.go) | Go | 54 | 4 | 8 | 66 |
| [services/order-svc/internal/integration/saga\_integration\_test.go](/services/order-svc/internal/integration/saga_integration_test.go) | Go | 296 | 11 | 25 | 332 |
| [services/order-svc/internal/integration/scenarios\_test.go](/services/order-svc/internal/integration/scenarios_test.go) | Go | 347 | 25 | 22 | 394 |
| [services/order-svc/internal/model/event.go](/services/order-svc/internal/model/event.go) | Go | 104 | 45 | 22 | 171 |
| [services/order-svc/internal/model/order.go](/services/order-svc/internal/model/order.go) | Go | 236 | 50 | 28 | 314 |
| [services/order-svc/internal/model/status.go](/services/order-svc/internal/model/status.go) | Go | 101 | 31 | 22 | 154 |
| [services/order-svc/internal/model/status\_test.go](/services/order-svc/internal/model/status_test.go) | Go | 90 | 10 | 7 | 107 |
| [services/order-svc/internal/order/advance.go](/services/order-svc/internal/order/advance.go) | Go | 346 | 31 | 22 | 399 |
| [services/order-svc/internal/order/advance\_test.go](/services/order-svc/internal/order/advance_test.go) | Go | 487 | 23 | 14 | 524 |
| [services/order-svc/internal/order/audit.go](/services/order-svc/internal/order/audit.go) | Go | 42 | 11 | 6 | 59 |
| [services/order-svc/internal/order/audit\_test.go](/services/order-svc/internal/order/audit_test.go) | Go | 126 | 4 | 5 | 135 |
| [services/order-svc/internal/order/cancel.go](/services/order-svc/internal/order/cancel.go) | Go | 306 | 34 | 23 | 363 |
| [services/order-svc/internal/order/cancel\_ledger\_test.go](/services/order-svc/internal/order/cancel_ledger_test.go) | Go | 117 | 8 | 9 | 134 |
| [services/order-svc/internal/order/contract.go](/services/order-svc/internal/order/contract.go) | Go | 203 | 27 | 14 | 244 |
| [services/order-svc/internal/order/create.go](/services/order-svc/internal/order/create.go) | Go | 729 | 82 | 45 | 856 |
| [services/order-svc/internal/order/create\_test.go](/services/order-svc/internal/order/create_test.go) | Go | 640 | 30 | 25 | 695 |
| [services/order-svc/internal/order/helpers\_test.go](/services/order-svc/internal/order/helpers_test.go) | Go | 860 | 13 | 37 | 910 |
| [services/order-svc/internal/order/leader.go](/services/order-svc/internal/order/leader.go) | Go | 239 | 18 | 25 | 282 |
| [services/order-svc/internal/order/leader\_test.go](/services/order-svc/internal/order/leader_test.go) | Go | 213 | 11 | 11 | 235 |
| [services/order-svc/internal/order/media.go](/services/order-svc/internal/order/media.go) | Go | 281 | 32 | 23 | 336 |
| [services/order-svc/internal/order/media\_test.go](/services/order-svc/internal/order/media_test.go) | Go | 263 | 11 | 11 | 285 |
| [services/order-svc/internal/order/metrics.go](/services/order-svc/internal/order/metrics.go) | Go | 87 | 5 | 6 | 98 |
| [services/order-svc/internal/order/metrics\_test.go](/services/order-svc/internal/order/metrics_test.go) | Go | 75 | 3 | 8 | 86 |
| [services/order-svc/internal/order/money.go](/services/order-svc/internal/order/money.go) | Go | 76 | 13 | 12 | 101 |
| [services/order-svc/internal/order/money\_test.go](/services/order-svc/internal/order/money_test.go) | Go | 68 | 5 | 6 | 79 |
| [services/order-svc/internal/order/ops.go](/services/order-svc/internal/order/ops.go) | Go | 128 | 15 | 12 | 155 |
| [services/order-svc/internal/order/ops\_test.go](/services/order-svc/internal/order/ops_test.go) | Go | 145 | 5 | 6 | 156 |
| [services/order-svc/internal/order/payment.go](/services/order-svc/internal/order/payment.go) | Go | 301 | 18 | 20 | 339 |
| [services/order-svc/internal/order/payment\_finish.go](/services/order-svc/internal/order/payment_finish.go) | Go | 138 | 6 | 7 | 151 |
| [services/order-svc/internal/order/payment\_query.go](/services/order-svc/internal/order/payment_query.go) | Go | 229 | 17 | 14 | 260 |
| [services/order-svc/internal/order/payment\_reconcile.go](/services/order-svc/internal/order/payment_reconcile.go) | Go | 239 | 17 | 13 | 269 |
| [services/order-svc/internal/order/payment\_test.go](/services/order-svc/internal/order/payment_test.go) | Go | 555 | 10 | 25 | 590 |
| [services/order-svc/internal/order/ports.go](/services/order-svc/internal/order/ports.go) | Go | 66 | 23 | 16 | 105 |
| [services/order-svc/internal/order/query.go](/services/order-svc/internal/order/query.go) | Go | 76 | 11 | 8 | 95 |
| [services/order-svc/internal/order/query\_test.go](/services/order-svc/internal/order/query_test.go) | Go | 127 | 12 | 11 | 150 |
| [services/order-svc/internal/order/saga.go](/services/order-svc/internal/order/saga.go) | Go | 184 | 16 | 13 | 213 |
| [services/order-svc/internal/order/saga\_test.go](/services/order-svc/internal/order/saga_test.go) | Go | 524 | 13 | 15 | 552 |
| [services/order-svc/internal/order/sequence.go](/services/order-svc/internal/order/sequence.go) | Go | 40 | 8 | 9 | 57 |
| [services/order-svc/internal/order/sequence\_test.go](/services/order-svc/internal/order/sequence_test.go) | Go | 63 | 2 | 6 | 71 |
| [services/order-svc/internal/order/service.go](/services/order-svc/internal/order/service.go) | Go | 59 | 21 | 12 | 92 |
| [services/order-svc/internal/order/sourcing\_events.go](/services/order-svc/internal/order/sourcing_events.go) | Go | 50 | 8 | 5 | 63 |
| [services/order-svc/internal/order/sourcing\_events\_test.go](/services/order-svc/internal/order/sourcing_events_test.go) | Go | 125 | 4 | 5 | 134 |
| [services/order-svc/internal/order/state.go](/services/order-svc/internal/order/state.go) | Go | 38 | 8 | 6 | 52 |
| [services/order-svc/internal/order/state\_test.go](/services/order-svc/internal/order/state_test.go) | Go | 69 | 5 | 4 | 78 |
| [services/order-svc/internal/store/fulfillment\_store.go](/services/order-svc/internal/store/fulfillment_store.go) | Go | 86 | 12 | 10 | 108 |
| [services/order-svc/internal/store/media\_store.go](/services/order-svc/internal/store/media_store.go) | Go | 73 | 14 | 11 | 98 |
| [services/order-svc/internal/store/ops\_store.go](/services/order-svc/internal/store/ops_store.go) | Go | 168 | 17 | 14 | 199 |
| [services/order-svc/internal/store/order\_store.go](/services/order-svc/internal/store/order_store.go) | Go | 229 | 45 | 28 | 302 |
| [services/order-svc/internal/store/payment\_store.go](/services/order-svc/internal/store/payment_store.go) | Go | 83 | 12 | 10 | 105 |
| [services/order-svc/internal/store/payment\_store\_test.go](/services/order-svc/internal/store/payment_store_test.go) | Go | 60 | 0 | 7 | 67 |
| [services/order-svc/internal/store/query\_store.go](/services/order-svc/internal/store/query_store.go) | Go | 226 | 20 | 16 | 262 |
| [services/order-svc/internal/store/revocation.go](/services/order-svc/internal/store/revocation.go) | Go | 31 | 9 | 6 | 46 |
| [services/order-svc/internal/store/revocation\_test.go](/services/order-svc/internal/store/revocation_test.go) | Go | 48 | 7 | 14 | 69 |
| [services/order-svc/internal/store/rows.go](/services/order-svc/internal/store/rows.go) | Go | 278 | 21 | 33 | 332 |
| [services/order-svc/internal/store/saga\_store.go](/services/order-svc/internal/store/saga_store.go) | Go | 102 | 18 | 11 | 131 |
| [services/order-svc/internal/store/sequence\_store.go](/services/order-svc/internal/store/sequence_store.go) | Go | 33 | 6 | 3 | 42 |
| [services/order-svc/internal/store/store.go](/services/order-svc/internal/store/store.go) | Go | 107 | 38 | 17 | 162 |
| [services/order-svc/internal/store/store\_cas\_test.go](/services/order-svc/internal/store/store_cas_test.go) | Go | 303 | 23 | 12 | 338 |
| [services/order-svc/internal/store/store\_duplicate\_test.go](/services/order-svc/internal/store/store_duplicate_test.go) | Go | 171 | 10 | 11 | 192 |
| [services/order-svc/internal/store/store\_ops\_test.go](/services/order-svc/internal/store/store_ops_test.go) | Go | 154 | 18 | 15 | 187 |
| [services/order-svc/internal/store/store\_query\_test.go](/services/order-svc/internal/store/store_query_test.go) | Go | 219 | 14 | 14 | 247 |
| [services/order-svc/internal/store/store\_sequence\_test.go](/services/order-svc/internal/store/store_sequence_test.go) | Go | 77 | 5 | 5 | 87 |
| [services/order-svc/migrations/000001\_create\_order\_tables.down.sql](/services/order-svc/migrations/000001_create_order_tables.down.sql) | MS SQL | 9 | 1 | 1 | 11 |
| [services/order-svc/migrations/000001\_create\_order\_tables.up.sql](/services/order-svc/migrations/000001_create_order_tables.up.sql) | MS SQL | 126 | 28 | 10 | 164 |
| [services/order-svc/migrations/000002\_create\_outbox.down.sql](/services/order-svc/migrations/000002_create_outbox.down.sql) | MS SQL | 2 | 0 | 1 | 3 |
| [services/order-svc/migrations/000002\_create\_outbox.up.sql](/services/order-svc/migrations/000002_create_outbox.up.sql) | MS SQL | 29 | 7 | 3 | 39 |
| [services/order-svc/migrations/000003\_create\_consumer\_tables.down.sql](/services/order-svc/migrations/000003_create_consumer_tables.down.sql) | MS SQL | 2 | 0 | 1 | 3 |
| [services/order-svc/migrations/000003\_create\_consumer\_tables.up.sql](/services/order-svc/migrations/000003_create_consumer_tables.up.sql) | MS SQL | 21 | 6 | 3 | 30 |
| [services/payment-svc/Dockerfile](/services/payment-svc/Dockerfile) | Docker | 14 | 5 | 2 | 21 |
| [services/payment-svc/cmd/config.go](/services/payment-svc/cmd/config.go) | Go | 81 | 16 | 12 | 109 |
| [services/payment-svc/cmd/config\_test.go](/services/payment-svc/cmd/config_test.go) | Go | 90 | 10 | 17 | 117 |
| [services/payment-svc/cmd/main.go](/services/payment-svc/cmd/main.go) | Go | 222 | 39 | 30 | 291 |
| [services/payment-svc/cmd/main\_test.go](/services/payment-svc/cmd/main_test.go) | Go | 117 | 5 | 20 | 142 |
| [services/payment-svc/go.mod](/services/payment-svc/go.mod) | Go Module File | 127 | 0 | 6 | 133 |
| [services/payment-svc/go.sum](/services/payment-svc/go.sum) | Go Checksum File | 348 | 0 | 1 | 349 |
| [services/payment-svc/internal/grpc/fakes\_test.go](/services/payment-svc/internal/grpc/fakes_test.go) | Go | 137 | 4 | 34 | 175 |
| [services/payment-svc/internal/grpc/rpc.go](/services/payment-svc/internal/grpc/rpc.go) | Go | 117 | 25 | 17 | 159 |
| [services/payment-svc/internal/grpc/rpc\_helpers\_test.go](/services/payment-svc/internal/grpc/rpc_helpers_test.go) | Go | 59 | 5 | 9 | 73 |
| [services/payment-svc/internal/grpc/rpc\_statsauth\_test.go](/services/payment-svc/internal/grpc/rpc_statsauth_test.go) | Go | 52 | 4 | 9 | 65 |
| [services/payment-svc/internal/grpc/rpc\_validation\_test.go](/services/payment-svc/internal/grpc/rpc_validation_test.go) | Go | 189 | 3 | 9 | 201 |
| [services/payment-svc/internal/grpc/rpc\_whitelist\_test.go](/services/payment-svc/internal/grpc/rpc_whitelist_test.go) | Go | 38 | 4 | 8 | 50 |
| [services/payment-svc/internal/integration/integration\_test.go](/services/payment-svc/internal/integration/integration_test.go) | Go | 843 | 92 | 117 | 1,052 |
| [services/payment-svc/internal/integration/itest.go](/services/payment-svc/internal/integration/itest.go) | Go | 197 | 25 | 20 | 242 |
| [services/payment-svc/internal/model/model.go](/services/payment-svc/internal/model/model.go) | Go | 51 | 16 | 9 | 76 |
| [services/payment-svc/internal/service/audit\_leak\_test.go](/services/payment-svc/internal/service/audit_leak_test.go) | Go | 33 | 3 | 7 | 43 |
| [services/payment-svc/internal/service/close.go](/services/payment-svc/internal/service/close.go) | Go | 71 | 18 | 9 | 98 |
| [services/payment-svc/internal/service/close\_test.go](/services/payment-svc/internal/service/close_test.go) | Go | 124 | 14 | 23 | 161 |
| [services/payment-svc/internal/service/confirm.go](/services/payment-svc/internal/service/confirm.go) | Go | 138 | 27 | 16 | 181 |
| [services/payment-svc/internal/service/confirm\_test.go](/services/payment-svc/internal/service/confirm_test.go) | Go | 230 | 21 | 36 | 287 |
| [services/payment-svc/internal/service/create.go](/services/payment-svc/internal/service/create.go) | Go | 291 | 55 | 24 | 370 |
| [services/payment-svc/internal/service/create\_test.go](/services/payment-svc/internal/service/create_test.go) | Go | 382 | 44 | 64 | 490 |
| [services/payment-svc/internal/service/decide\_test.go](/services/payment-svc/internal/service/decide_test.go) | Go | 19 | 3 | 4 | 26 |
| [services/payment-svc/internal/service/event.go](/services/payment-svc/internal/service/event.go) | Go | 32 | 6 | 5 | 43 |
| [services/payment-svc/internal/service/fakes\_test.go](/services/payment-svc/internal/service/fakes_test.go) | Go | 317 | 12 | 48 | 377 |
| [services/payment-svc/internal/service/idempotency.go](/services/payment-svc/internal/service/idempotency.go) | Go | 107 | 22 | 19 | 148 |
| [services/payment-svc/internal/service/idempotency\_test.go](/services/payment-svc/internal/service/idempotency_test.go) | Go | 214 | 17 | 36 | 267 |
| [services/payment-svc/internal/service/metrics.go](/services/payment-svc/internal/service/metrics.go) | Go | 30 | 5 | 7 | 42 |
| [services/payment-svc/internal/service/money.go](/services/payment-svc/internal/service/money.go) | Go | 47 | 8 | 7 | 62 |
| [services/payment-svc/internal/service/money\_test.go](/services/payment-svc/internal/service/money_test.go) | Go | 55 | 6 | 8 | 69 |
| [services/payment-svc/internal/service/publisher.go](/services/payment-svc/internal/service/publisher.go) | Go | 40 | 8 | 6 | 54 |
| [services/payment-svc/internal/service/publisher\_test.go](/services/payment-svc/internal/service/publisher_test.go) | Go | 110 | 6 | 15 | 131 |
| [services/payment-svc/internal/service/query.go](/services/payment-svc/internal/service/query.go) | Go | 95 | 20 | 13 | 128 |
| [services/payment-svc/internal/service/query\_test.go](/services/payment-svc/internal/service/query_test.go) | Go | 160 | 15 | 28 | 203 |
| [services/payment-svc/internal/service/refund.go](/services/payment-svc/internal/service/refund.go) | Go | 174 | 40 | 13 | 227 |
| [services/payment-svc/internal/service/refund\_test.go](/services/payment-svc/internal/service/refund_test.go) | Go | 237 | 25 | 35 | 297 |
| [services/payment-svc/internal/service/service.go](/services/payment-svc/internal/service/service.go) | Go | 164 | 25 | 18 | 207 |
| [services/payment-svc/internal/service/stats.go](/services/payment-svc/internal/service/stats.go) | Go | 48 | 10 | 7 | 65 |
| [services/payment-svc/internal/service/stats\_test.go](/services/payment-svc/internal/service/stats_test.go) | Go | 93 | 8 | 16 | 117 |
| [services/payment-svc/internal/service/token.go](/services/payment-svc/internal/service/token.go) | Go | 73 | 15 | 12 | 100 |
| [services/payment-svc/internal/service/token\_test.go](/services/payment-svc/internal/service/token_test.go) | Go | 66 | 9 | 16 | 91 |
| [services/payment-svc/internal/store/store.go](/services/payment-svc/internal/store/store.go) | Go | 196 | 25 | 32 | 253 |
| [services/payment-svc/internal/store/store\_cas\_test.go](/services/payment-svc/internal/store/store_cas_test.go) | Go | 104 | 3 | 6 | 113 |
| [services/payment-svc/internal/store/store\_duplicate\_test.go](/services/payment-svc/internal/store/store_duplicate_test.go) | Go | 103 | 2 | 9 | 114 |
| [services/payment-svc/internal/store/store\_stats.go](/services/payment-svc/internal/store/store_stats.go) | Go | 59 | 4 | 10 | 73 |
| [services/payment-svc/internal/store/store\_stats\_test.go](/services/payment-svc/internal/store/store_stats_test.go) | Go | 76 | 4 | 8 | 88 |
| [services/payment-svc/migrations/000001\_create\_payment\_tables.down.sql](/services/payment-svc/migrations/000001_create_payment_tables.down.sql) | MS SQL | 2 | 3 | 1 | 6 |
| [services/payment-svc/migrations/000001\_create\_payment\_tables.up.sql](/services/payment-svc/migrations/000001_create_payment_tables.up.sql) | MS SQL | 29 | 11 | 2 | 42 |
| [services/product-svc/Dockerfile](/services/product-svc/Dockerfile) | Docker | 15 | 7 | 2 | 24 |
| [services/product-svc/cmd/config.go](/services/product-svc/cmd/config.go) | Go | 54 | 12 | 8 | 74 |
| [services/product-svc/cmd/main.go](/services/product-svc/cmd/main.go) | Go | 282 | 26 | 32 | 340 |
| [services/product-svc/cmd/main\_test.go](/services/product-svc/cmd/main_test.go) | Go | 395 | 16 | 47 | 458 |
| [services/product-svc/go.mod](/services/product-svc/go.mod) | Go Module File | 94 | 0 | 4 | 98 |
| [services/product-svc/go.sum](/services/product-svc/go.sum) | Go Checksum File | 194 | 0 | 1 | 195 |
| [services/product-svc/internal/client/user.go](/services/product-svc/internal/client/user.go) | Go | 105 | 18 | 14 | 137 |
| [services/product-svc/internal/client/user\_test.go](/services/product-svc/internal/client/user_test.go) | Go | 84 | 11 | 15 | 110 |
| [services/product-svc/internal/consumer/order\_consumer.go](/services/product-svc/internal/consumer/order_consumer.go) | Go | 202 | 26 | 26 | 254 |
| [services/product-svc/internal/consumer/order\_consumer\_test.go](/services/product-svc/internal/consumer/order_consumer_test.go) | Go | 285 | 26 | 50 | 361 |
| [services/product-svc/internal/coupon/audit\_test.go](/services/product-svc/internal/coupon/audit_test.go) | Go | 131 | 4 | 16 | 151 |
| [services/product-svc/internal/coupon/cron.go](/services/product-svc/internal/coupon/cron.go) | Go | 338 | 33 | 23 | 394 |
| [services/product-svc/internal/coupon/cron\_direct\_test.go](/services/product-svc/internal/coupon/cron_direct_test.go) | Go | 272 | 1 | 21 | 294 |
| [services/product-svc/internal/coupon/cron\_test.go](/services/product-svc/internal/coupon/cron_test.go) | Go | 398 | 22 | 43 | 463 |
| [services/product-svc/internal/coupon/dto.go](/services/product-svc/internal/coupon/dto.go) | Go | 175 | 30 | 28 | 233 |
| [services/product-svc/internal/coupon/event.go](/services/product-svc/internal/coupon/event.go) | Go | 40 | 10 | 11 | 61 |
| [services/product-svc/internal/coupon/model/model.go](/services/product-svc/internal/coupon/model/model.go) | Go | 70 | 10 | 9 | 89 |
| [services/product-svc/internal/coupon/service.go](/services/product-svc/internal/coupon/service.go) | Go | 1,290 | 138 | 103 | 1,531 |
| [services/product-svc/internal/coupon/service\_more\_test.go](/services/product-svc/internal/coupon/service_more_test.go) | Go | 664 | 53 | 102 | 819 |
| [services/product-svc/internal/coupon/service\_test.go](/services/product-svc/internal/coupon/service_test.go) | Go | 580 | 17 | 78 | 675 |
| [services/product-svc/internal/coupon/store/hit\_test.go](/services/product-svc/internal/coupon/store/hit_test.go) | Go | 136 | 4 | 16 | 156 |
| [services/product-svc/internal/coupon/store/mysql.go](/services/product-svc/internal/coupon/store/mysql.go) | Go | 434 | 16 | 42 | 492 |
| [services/product-svc/internal/coupon/store/mysql\_test.go](/services/product-svc/internal/coupon/store/mysql_test.go) | Go | 166 | 15 | 37 | 218 |
| [services/product-svc/internal/coupon/store/store.go](/services/product-svc/internal/coupon/store/store.go) | Go | 61 | 12 | 8 | 81 |
| [services/product-svc/internal/coupon/store/store\_test.go](/services/product-svc/internal/coupon/store/store_test.go) | Go | 194 | 14 | 42 | 250 |
| [services/product-svc/internal/event/publisher.go](/services/product-svc/internal/event/publisher.go) | Go | 67 | 10 | 9 | 86 |
| [services/product-svc/internal/event/publisher\_test.go](/services/product-svc/internal/event/publisher_test.go) | Go | 146 | 10 | 22 | 178 |
| [services/product-svc/internal/grpc/adapter\_test.go](/services/product-svc/internal/grpc/adapter_test.go) | Go | 123 | 8 | 20 | 151 |
| [services/product-svc/internal/grpc/more\_test.go](/services/product-svc/internal/grpc/more_test.go) | Go | 241 | 21 | 35 | 297 |
| [services/product-svc/internal/grpc/ports.go](/services/product-svc/internal/grpc/ports.go) | Go | 20 | 4 | 5 | 29 |
| [services/product-svc/internal/grpc/server.go](/services/product-svc/internal/grpc/server.go) | Go | 296 | 23 | 31 | 350 |
| [services/product-svc/internal/grpc/stats\_auth\_test.go](/services/product-svc/internal/grpc/stats_auth_test.go) | Go | 56 | 6 | 13 | 75 |
| [services/product-svc/internal/handler/coupon\_handler.go](/services/product-svc/internal/handler/coupon_handler.go) | Go | 162 | 15 | 16 | 193 |
| [services/product-svc/internal/handler/ops\_handler.go](/services/product-svc/internal/handler/ops_handler.go) | Go | 30 | 3 | 5 | 38 |
| [services/product-svc/internal/handler/ports.go](/services/product-svc/internal/handler/ports.go) | Go | 33 | 3 | 5 | 41 |
| [services/product-svc/internal/handler/product\_handler.go](/services/product-svc/internal/handler/product_handler.go) | Go | 260 | 20 | 23 | 303 |
| [services/product-svc/internal/handler/response.go](/services/product-svc/internal/handler/response.go) | Go | 24 | 7 | 6 | 37 |
| [services/product-svc/internal/handler/router.go](/services/product-svc/internal/handler/router.go) | Go | 111 | 10 | 21 | 142 |
| [services/product-svc/internal/handler/router\_test.go](/services/product-svc/internal/handler/router_test.go) | Go | 455 | 29 | 55 | 539 |
| [services/product-svc/internal/integration/bufconn\_test.go](/services/product-svc/internal/integration/bufconn_test.go) | Go | 112 | 8 | 17 | 137 |
| [services/product-svc/internal/integration/kafka\_test.go](/services/product-svc/internal/integration/kafka_test.go) | Go | 129 | 10 | 22 | 161 |
| [services/product-svc/internal/integration/main\_test.go](/services/product-svc/internal/integration/main_test.go) | Go | 221 | 17 | 16 | 254 |
| [services/product-svc/internal/integration/media\_test.go](/services/product-svc/internal/integration/media_test.go) | Go | 184 | 15 | 31 | 230 |
| [services/product-svc/internal/integration/outbound\_test.go](/services/product-svc/internal/integration/outbound_test.go) | Go | 58 | 5 | 10 | 73 |
| [services/product-svc/internal/integration/scenarios\_test.go](/services/product-svc/internal/integration/scenarios_test.go) | Go | 376 | 24 | 43 | 443 |
| [services/product-svc/internal/product/audit\_test.go](/services/product-svc/internal/product/audit_test.go) | Go | 61 | 5 | 9 | 75 |
| [services/product-svc/internal/product/dto.go](/services/product-svc/internal/product/dto.go) | Go | 138 | 24 | 22 | 184 |
| [services/product-svc/internal/product/media.go](/services/product-svc/internal/product/media.go) | Go | 256 | 36 | 25 | 317 |
| [services/product-svc/internal/product/media\_test.go](/services/product-svc/internal/product/media_test.go) | Go | 142 | 13 | 20 | 175 |
| [services/product-svc/internal/product/metrics.go](/services/product-svc/internal/product/metrics.go) | Go | 40 | 17 | 10 | 67 |
| [services/product-svc/internal/product/metrics\_test.go](/services/product-svc/internal/product/metrics_test.go) | Go | 72 | 6 | 7 | 85 |
| [services/product-svc/internal/product/model/model.go](/services/product-svc/internal/product/model/model.go) | Go | 71 | 20 | 14 | 105 |
| [services/product-svc/internal/product/model/model\_test.go](/services/product-svc/internal/product/model/model_test.go) | Go | 23 | 0 | 5 | 28 |
| [services/product-svc/internal/product/query.go](/services/product-svc/internal/product/query.go) | Go | 125 | 2 | 12 | 139 |
| [services/product-svc/internal/product/query\_batch\_test.go](/services/product-svc/internal/product/query_batch_test.go) | Go | 136 | 0 | 10 | 146 |
| [services/product-svc/internal/product/service.go](/services/product-svc/internal/product/service.go) | Go | 1,090 | 134 | 87 | 1,311 |
| [services/product-svc/internal/product/service\_more\_test.go](/services/product-svc/internal/product/service_more_test.go) | Go | 664 | 50 | 104 | 818 |
| [services/product-svc/internal/product/service\_test.go](/services/product-svc/internal/product/service_test.go) | Go | 630 | 27 | 75 | 732 |
| [services/product-svc/internal/product/store/batch.go](/services/product-svc/internal/product/store/batch.go) | Go | 111 | 0 | 9 | 120 |
| [services/product-svc/internal/product/store/batch\_test.go](/services/product-svc/internal/product/store/batch_test.go) | Go | 86 | 0 | 9 | 95 |
| [services/product-svc/internal/product/store/hit\_test.go](/services/product-svc/internal/product/store/hit_test.go) | Go | 153 | 3 | 22 | 178 |
| [services/product-svc/internal/product/store/mysql.go](/services/product-svc/internal/product/store/mysql.go) | Go | 399 | 20 | 44 | 463 |
| [services/product-svc/internal/product/store/mysql\_test.go](/services/product-svc/internal/product/store/mysql_test.go) | Go | 112 | 11 | 30 | 153 |
| [services/product-svc/internal/product/store/store.go](/services/product-svc/internal/product/store/store.go) | Go | 55 | 10 | 8 | 73 |
| [services/product-svc/internal/product/store/store\_test.go](/services/product-svc/internal/product/store/store_test.go) | Go | 168 | 11 | 34 | 213 |
| [services/product-svc/internal/service/metrics.go](/services/product-svc/internal/service/metrics.go) | Go | 18 | 6 | 6 | 30 |
| [services/product-svc/internal/service/paging.go](/services/product-svc/internal/service/paging.go) | Go | 16 | 12 | 4 | 32 |
| [services/product-svc/internal/service/paging\_metrics\_test.go](/services/product-svc/internal/service/paging_metrics_test.go) | Go | 57 | 0 | 6 | 63 |
| [services/product-svc/internal/service/quality.go](/services/product-svc/internal/service/quality.go) | Go | 2 | 2 | 2 | 6 |
| [services/product-svc/internal/service/shanghai.go](/services/product-svc/internal/service/shanghai.go) | Go | 10 | 4 | 4 | 18 |
| [services/product-svc/internal/service/shanghai\_test.go](/services/product-svc/internal/service/shanghai_test.go) | Go | 19 | 1 | 6 | 26 |
| [services/product-svc/internal/service/tx.go](/services/product-svc/internal/service/tx.go) | Go | 6 | 2 | 3 | 11 |
| [services/product-svc/internal/store/revocation.go](/services/product-svc/internal/store/revocation.go) | Go | 28 | 8 | 6 | 42 |
| [services/product-svc/internal/store/revocation\_test.go](/services/product-svc/internal/store/revocation_test.go) | Go | 35 | 3 | 9 | 47 |
| [services/product-svc/migrations/000001\_create\_product\_tables.down.sql](/services/product-svc/migrations/000001_create_product_tables.down.sql) | MS SQL | 6 | 1 | 1 | 8 |
| [services/product-svc/migrations/000001\_create\_product\_tables.up.sql](/services/product-svc/migrations/000001_create_product_tables.up.sql) | MS SQL | 65 | 29 | 11 | 105 |
| [services/product-svc/migrations/000002\_create\_coupon\_tables.down.sql](/services/product-svc/migrations/000002_create_coupon_tables.down.sql) | MS SQL | 3 | 0 | 1 | 4 |
| [services/product-svc/migrations/000002\_create\_coupon\_tables.up.sql](/services/product-svc/migrations/000002_create_coupon_tables.up.sql) | MS SQL | 59 | 21 | 5 | 85 |
| [services/product-svc/migrations/000003\_create\_consumer\_tables.down.sql](/services/product-svc/migrations/000003_create_consumer_tables.down.sql) | MS SQL | 2 | 0 | 1 | 3 |
| [services/product-svc/migrations/000003\_create\_consumer\_tables.up.sql](/services/product-svc/migrations/000003_create_consumer_tables.up.sql) | MS SQL | 21 | 4 | 4 | 29 |
| [services/sourcing-svc/Dockerfile](/services/sourcing-svc/Dockerfile) | Docker | 14 | 5 | 2 | 21 |
| [services/sourcing-svc/cmd/config.go](/services/sourcing-svc/cmd/config.go) | Go | 77 | 16 | 9 | 102 |
| [services/sourcing-svc/cmd/config\_test.go](/services/sourcing-svc/cmd/config_test.go) | Go | 124 | 13 | 20 | 157 |
| [services/sourcing-svc/cmd/main.go](/services/sourcing-svc/cmd/main.go) | Go | 312 | 37 | 34 | 383 |
| [services/sourcing-svc/cmd/main\_test.go](/services/sourcing-svc/cmd/main_test.go) | Go | 405 | 11 | 42 | 458 |
| [services/sourcing-svc/go.mod](/services/sourcing-svc/go.mod) | Go Module File | 134 | 0 | 5 | 139 |
| [services/sourcing-svc/go.sum](/services/sourcing-svc/go.sum) | Go Checksum File | 348 | 0 | 1 | 349 |
| [services/sourcing-svc/internal/consumer/consumer\_test.go](/services/sourcing-svc/internal/consumer/consumer_test.go) | Go | 313 | 10 | 42 | 365 |
| [services/sourcing-svc/internal/consumer/order\_consumer.go](/services/sourcing-svc/internal/consumer/order_consumer.go) | Go | 159 | 25 | 21 | 205 |
| [services/sourcing-svc/internal/consumer/shared.go](/services/sourcing-svc/internal/consumer/shared.go) | Go | 63 | 8 | 9 | 80 |
| [services/sourcing-svc/internal/consumer/user\_consumer.go](/services/sourcing-svc/internal/consumer/user_consumer.go) | Go | 115 | 11 | 15 | 141 |
| [services/sourcing-svc/internal/grpc/server.go](/services/sourcing-svc/internal/grpc/server.go) | Go | 103 | 17 | 12 | 132 |
| [services/sourcing-svc/internal/grpc/server\_test.go](/services/sourcing-svc/internal/grpc/server_test.go) | Go | 197 | 17 | 28 | 242 |
| [services/sourcing-svc/internal/handler/handler\_test.go](/services/sourcing-svc/internal/handler/handler_test.go) | Go | 392 | 12 | 55 | 459 |
| [services/sourcing-svc/internal/handler/handlers.go](/services/sourcing-svc/internal/handler/handlers.go) | Go | 428 | 35 | 37 | 500 |
| [services/sourcing-svc/internal/handler/ports.go](/services/sourcing-svc/internal/handler/ports.go) | Go | 20 | 6 | 6 | 32 |
| [services/sourcing-svc/internal/handler/router.go](/services/sourcing-svc/internal/handler/router.go) | Go | 69 | 14 | 14 | 97 |
| [services/sourcing-svc/internal/integration/integration\_kafka\_test.go](/services/sourcing-svc/internal/integration/integration_kafka_test.go) | Go | 304 | 28 | 40 | 372 |
| [services/sourcing-svc/internal/integration/integration\_test.go](/services/sourcing-svc/internal/integration/integration_test.go) | Go | 993 | 51 | 112 | 1,156 |
| [services/sourcing-svc/internal/integration/itest.go](/services/sourcing-svc/internal/integration/itest.go) | Go | 323 | 25 | 33 | 381 |
| [services/sourcing-svc/internal/model/ops.go](/services/sourcing-svc/internal/model/ops.go) | Go | 30 | 12 | 5 | 47 |
| [services/sourcing-svc/internal/model/sourcing.go](/services/sourcing-svc/internal/model/sourcing.go) | Go | 158 | 39 | 27 | 224 |
| [services/sourcing-svc/internal/model/stats.go](/services/sourcing-svc/internal/model/stats.go) | Go | 42 | 17 | 8 | 67 |
| [services/sourcing-svc/internal/model/supplier.go](/services/sourcing-svc/internal/model/supplier.go) | Go | 36 | 11 | 8 | 55 |
| [services/sourcing-svc/internal/service/amount.go](/services/sourcing-svc/internal/service/amount.go) | Go | 20 | 5 | 4 | 29 |
| [services/sourcing-svc/internal/service/amount\_test.go](/services/sourcing-svc/internal/service/amount_test.go) | Go | 38 | 2 | 4 | 44 |
| [services/sourcing-svc/internal/service/audit.go](/services/sourcing-svc/internal/service/audit.go) | Go | 58 | 12 | 15 | 85 |
| [services/sourcing-svc/internal/service/audit\_test.go](/services/sourcing-svc/internal/service/audit_test.go) | Go | 336 | 11 | 42 | 389 |
| [services/sourcing-svc/internal/service/bid\_service.go](/services/sourcing-svc/internal/service/bid_service.go) | Go | 72 | 6 | 9 | 87 |
| [services/sourcing-svc/internal/service/cancel\_service.go](/services/sourcing-svc/internal/service/cancel_service.go) | Go | 71 | 10 | 8 | 89 |
| [services/sourcing-svc/internal/service/cron.go](/services/sourcing-svc/internal/service/cron.go) | Go | 172 | 24 | 17 | 213 |
| [services/sourcing-svc/internal/service/cron\_synctest\_test.go](/services/sourcing-svc/internal/service/cron_synctest_test.go) | Go | 106 | 13 | 18 | 137 |
| [services/sourcing-svc/internal/service/cron\_test.go](/services/sourcing-svc/internal/service/cron_test.go) | Go | 117 | 11 | 24 | 152 |
| [services/sourcing-svc/internal/service/deadline\_service.go](/services/sourcing-svc/internal/service/deadline_service.go) | Go | 168 | 15 | 10 | 193 |
| [services/sourcing-svc/internal/service/event.go](/services/sourcing-svc/internal/service/event.go) | Go | 123 | 21 | 18 | 162 |
| [services/sourcing-svc/internal/service/match.go](/services/sourcing-svc/internal/service/match.go) | Go | 38 | 8 | 4 | 50 |
| [services/sourcing-svc/internal/service/match\_test.go](/services/sourcing-svc/internal/service/match_test.go) | Go | 87 | 3 | 5 | 95 |
| [services/sourcing-svc/internal/service/metrics.go](/services/sourcing-svc/internal/service/metrics.go) | Go | 43 | 12 | 8 | 63 |
| [services/sourcing-svc/internal/service/metrics\_test.go](/services/sourcing-svc/internal/service/metrics_test.go) | Go | 28 | 4 | 6 | 38 |
| [services/sourcing-svc/internal/service/outbox.go](/services/sourcing-svc/internal/service/outbox.go) | Go | 20 | 5 | 4 | 29 |
| [services/sourcing-svc/internal/service/outbox\_test.go](/services/sourcing-svc/internal/service/outbox_test.go) | Go | 91 | 4 | 7 | 102 |
| [services/sourcing-svc/internal/service/query\_service.go](/services/sourcing-svc/internal/service/query_service.go) | Go | 118 | 10 | 9 | 137 |
| [services/sourcing-svc/internal/service/rank.go](/services/sourcing-svc/internal/service/rank.go) | Go | 72 | 14 | 9 | 95 |
| [services/sourcing-svc/internal/service/rank\_test.go](/services/sourcing-svc/internal/service/rank_test.go) | Go | 90 | 5 | 12 | 107 |
| [services/sourcing-svc/internal/service/replay\_service.go](/services/sourcing-svc/internal/service/replay_service.go) | Go | 98 | 14 | 8 | 120 |
| [services/sourcing-svc/internal/service/replica\_service.go](/services/sourcing-svc/internal/service/replica_service.go) | Go | 83 | 8 | 7 | 98 |
| [services/sourcing-svc/internal/service/select\_service.go](/services/sourcing-svc/internal/service/select_service.go) | Go | 158 | 18 | 12 | 188 |
| [services/sourcing-svc/internal/service/service.go](/services/sourcing-svc/internal/service/service.go) | Go | 63 | 15 | 15 | 93 |
| [services/sourcing-svc/internal/service/service\_bid\_test.go](/services/sourcing-svc/internal/service/service_bid_test.go) | Go | 107 | 3 | 16 | 126 |
| [services/sourcing-svc/internal/service/service\_deadline\_test.go](/services/sourcing-svc/internal/service/service_deadline_test.go) | Go | 217 | 8 | 29 | 254 |
| [services/sourcing-svc/internal/service/service\_gen\_test.go](/services/sourcing-svc/internal/service/service_gen_test.go) | Go | 166 | 8 | 23 | 197 |
| [services/sourcing-svc/internal/service/service\_replay\_test.go](/services/sourcing-svc/internal/service/service_replay_test.go) | Go | 104 | 6 | 22 | 132 |
| [services/sourcing-svc/internal/service/service\_replica\_stats\_test.go](/services/sourcing-svc/internal/service/service_replica_stats_test.go) | Go | 269 | 10 | 39 | 318 |
| [services/sourcing-svc/internal/service/service\_select\_cancel\_test.go](/services/sourcing-svc/internal/service/service_select_cancel_test.go) | Go | 267 | 9 | 43 | 319 |
| [services/sourcing-svc/internal/service/sourcing\_service.go](/services/sourcing-svc/internal/service/sourcing_service.go) | Go | 158 | 16 | 13 | 187 |
| [services/sourcing-svc/internal/service/stats\_service.go](/services/sourcing-svc/internal/service/stats_service.go) | Go | 48 | 6 | 6 | 60 |
| [services/sourcing-svc/internal/service/testutil\_test.go](/services/sourcing-svc/internal/service/testutil_test.go) | Go | 321 | 15 | 55 | 391 |
| [services/sourcing-svc/internal/store/cas\_store.go](/services/sourcing-svc/internal/store/cas_store.go) | Go | 49 | 18 | 10 | 77 |
| [services/sourcing-svc/internal/store/deadletter\_store.go](/services/sourcing-svc/internal/store/deadletter_store.go) | Go | 64 | 5 | 6 | 75 |
| [services/sourcing-svc/internal/store/query\_store.go](/services/sourcing-svc/internal/store/query_store.go) | Go | 255 | 21 | 22 | 298 |
| [services/sourcing-svc/internal/store/revocation.go](/services/sourcing-svc/internal/store/revocation.go) | Go | 31 | 10 | 6 | 47 |
| [services/sourcing-svc/internal/store/revocation\_test.go](/services/sourcing-svc/internal/store/revocation_test.go) | Go | 48 | 7 | 14 | 69 |
| [services/sourcing-svc/internal/store/rows.go](/services/sourcing-svc/internal/store/rows.go) | Go | 315 | 23 | 29 | 367 |
| [services/sourcing-svc/internal/store/sourcing\_store.go](/services/sourcing-svc/internal/store/sourcing_store.go) | Go | 104 | 16 | 10 | 130 |
| [services/sourcing-svc/internal/store/stats\_store.go](/services/sourcing-svc/internal/store/stats_store.go) | Go | 152 | 21 | 15 | 188 |
| [services/sourcing-svc/internal/store/store.go](/services/sourcing-svc/internal/store/store.go) | Go | 80 | 21 | 14 | 115 |
| [services/sourcing-svc/internal/store/store\_cas\_test.go](/services/sourcing-svc/internal/store/store_cas_test.go) | Go | 137 | 8 | 9 | 154 |
| [services/sourcing-svc/internal/store/store\_duplicate\_test.go](/services/sourcing-svc/internal/store/store_duplicate_test.go) | Go | 123 | 3 | 15 | 141 |
| [services/sourcing-svc/internal/store/store\_query\_test.go](/services/sourcing-svc/internal/store/store_query_test.go) | Go | 404 | 26 | 74 | 504 |
| [services/sourcing-svc/internal/store/supplier\_store.go](/services/sourcing-svc/internal/store/supplier_store.go) | Go | 145 | 16 | 14 | 175 |
| [services/sourcing-svc/migrations/000001\_create\_sourcing\_tables.down.sql](/services/sourcing-svc/migrations/000001_create_sourcing_tables.down.sql) | MS SQL | 6 | 1 | 1 | 8 |
| [services/sourcing-svc/migrations/000001\_create\_sourcing\_tables.up.sql](/services/sourcing-svc/migrations/000001_create_sourcing_tables.up.sql) | MS SQL | 57 | 23 | 7 | 87 |
| [services/sourcing-svc/migrations/000002\_create\_outbox.down.sql](/services/sourcing-svc/migrations/000002_create_outbox.down.sql) | MS SQL | 2 | 0 | 1 | 3 |
| [services/sourcing-svc/migrations/000002\_create\_outbox.up.sql](/services/sourcing-svc/migrations/000002_create_outbox.up.sql) | MS SQL | 29 | 5 | 3 | 37 |
| [services/sourcing-svc/migrations/000003\_create\_consumer\_tables.down.sql](/services/sourcing-svc/migrations/000003_create_consumer_tables.down.sql) | MS SQL | 2 | 0 | 1 | 3 |
| [services/sourcing-svc/migrations/000003\_create\_consumer\_tables.up.sql](/services/sourcing-svc/migrations/000003_create_consumer_tables.up.sql) | MS SQL | 21 | 6 | 3 | 30 |
| [services/user-svc/Dockerfile](/services/user-svc/Dockerfile) | Docker | 16 | 5 | 2 | 23 |
| [services/user-svc/REVIEW-2026-09-17-pkg-logger.md](/services/user-svc/REVIEW-2026-09-17-pkg-logger.md) | Markdown | 27 | 0 | 14 | 41 |
| [services/user-svc/cmd/config.go](/services/user-svc/cmd/config.go) | Go | 105 | 18 | 12 | 135 |
| [services/user-svc/cmd/main.go](/services/user-svc/cmd/main.go) | Go | 233 | 58 | 23 | 314 |
| [services/user-svc/cmd/main\_test.go](/services/user-svc/cmd/main_test.go) | Go | 125 | 0 | 11 | 136 |
| [services/user-svc/cmd/seedadmin/main.go](/services/user-svc/cmd/seedadmin/main.go) | Go | 87 | 16 | 12 | 115 |
| [services/user-svc/go.mod](/services/user-svc/go.mod) | Go Module File | 153 | 0 | 7 | 160 |
| [services/user-svc/go.sum](/services/user-svc/go.sum) | Go Checksum File | 393 | 0 | 1 | 394 |
| [services/user-svc/internal/client/caClient.go](/services/user-svc/internal/client/caClient.go) | Go | 98 | 40 | 12 | 150 |
| [services/user-svc/internal/client/caClient\_test.go](/services/user-svc/internal/client/caClient_test.go) | Go | 94 | 24 | 20 | 138 |
| [services/user-svc/internal/client/smtpMailer.go](/services/user-svc/internal/client/smtpMailer.go) | Go | 118 | 25 | 16 | 159 |
| [services/user-svc/internal/client/smtpMailer\_test.go](/services/user-svc/internal/client/smtpMailer_test.go) | Go | 377 | 55 | 44 | 476 |
| [services/user-svc/internal/grpc/server.go](/services/user-svc/internal/grpc/server.go) | Go | 201 | 46 | 23 | 270 |
| [services/user-svc/internal/grpc/server\_test.go](/services/user-svc/internal/grpc/server_test.go) | Go | 393 | 51 | 71 | 515 |
| [services/user-svc/internal/handler/auth\_handler.go](/services/user-svc/internal/handler/auth_handler.go) | Go | 252 | 43 | 25 | 320 |
| [services/user-svc/internal/handler/auth\_handler\_test.go](/services/user-svc/internal/handler/auth_handler_test.go) | Go | 534 | 15 | 124 | 673 |
| [services/user-svc/internal/handler/cert\_handler.go](/services/user-svc/internal/handler/cert_handler.go) | Go | 103 | 20 | 12 | 135 |
| [services/user-svc/internal/handler/cert\_handler\_test.go](/services/user-svc/internal/handler/cert_handler_test.go) | Go | 219 | 13 | 51 | 283 |
| [services/user-svc/internal/handler/customer\_handler.go](/services/user-svc/internal/handler/customer_handler.go) | Go | 70 | 11 | 10 | 91 |
| [services/user-svc/internal/handler/customer\_handler\_test.go](/services/user-svc/internal/handler/customer_handler_test.go) | Go | 167 | 6 | 34 | 207 |
| [services/user-svc/internal/handler/ops\_handler.go](/services/user-svc/internal/handler/ops_handler.go) | Go | 51 | 10 | 9 | 70 |
| [services/user-svc/internal/handler/ops\_handler\_test.go](/services/user-svc/internal/handler/ops_handler_test.go) | Go | 121 | 7 | 24 | 152 |
| [services/user-svc/internal/handler/response.go](/services/user-svc/internal/handler/response.go) | Go | 15 | 7 | 5 | 27 |
| [services/user-svc/internal/handler/router.go](/services/user-svc/internal/handler/router.go) | Go | 150 | 41 | 21 | 212 |
| [services/user-svc/internal/handler/router\_test.go](/services/user-svc/internal/handler/router_test.go) | Go | 564 | 40 | 58 | 662 |
| [services/user-svc/internal/handler/staff\_handler.go](/services/user-svc/internal/handler/staff_handler.go) | Go | 167 | 42 | 18 | 227 |
| [services/user-svc/internal/handler/staff\_handler\_test.go](/services/user-svc/internal/handler/staff_handler_test.go) | Go | 391 | 13 | 77 | 481 |
| [services/user-svc/internal/handler/supplier\_handler.go](/services/user-svc/internal/handler/supplier_handler.go) | Go | 151 | 29 | 19 | 199 |
| [services/user-svc/internal/handler/supplier\_handler\_test.go](/services/user-svc/internal/handler/supplier_handler_test.go) | Go | 329 | 13 | 69 | 411 |
| [services/user-svc/internal/handler/user\_handler.go](/services/user-svc/internal/handler/user_handler.go) | Go | 98 | 17 | 12 | 127 |
| [services/user-svc/internal/handler/user\_handler\_test.go](/services/user-svc/internal/handler/user_handler_test.go) | Go | 212 | 6 | 56 | 274 |
| [services/user-svc/internal/integration/main\_test.go](/services/user-svc/internal/integration/main_test.go) | Go | 326 | 58 | 51 | 435 |
| [services/user-svc/internal/integration/outbox\_test.go](/services/user-svc/internal/integration/outbox_test.go) | Go | 174 | 28 | 25 | 227 |
| [services/user-svc/internal/integration/service\_test.go](/services/user-svc/internal/integration/service_test.go) | Go | 329 | 50 | 75 | 454 |
| [services/user-svc/internal/integration/store\_test.go](/services/user-svc/internal/integration/store_test.go) | Go | 371 | 41 | 62 | 474 |
| [services/user-svc/internal/model/errors.go](/services/user-svc/internal/model/errors.go) | Go | 7 | 4 | 3 | 14 |
| [services/user-svc/internal/model/model\_test.go](/services/user-svc/internal/model/model_test.go) | Go | 86 | 11 | 11 | 108 |
| [services/user-svc/internal/model/password.go](/services/user-svc/internal/model/password.go) | Go | 70 | 8 | 7 | 85 |
| [services/user-svc/internal/model/supplier.go](/services/user-svc/internal/model/supplier.go) | Go | 55 | 12 | 9 | 76 |
| [services/user-svc/internal/model/user.go](/services/user-svc/internal/model/user.go) | Go | 53 | 24 | 9 | 86 |
| [services/user-svc/internal/model/vocab.go](/services/user-svc/internal/model/vocab.go) | Go | 9 | 12 | 8 | 29 |
| [services/user-svc/internal/service/assign.go](/services/user-svc/internal/service/assign.go) | Go | 127 | 40 | 20 | 187 |
| [services/user-svc/internal/service/assign\_test.go](/services/user-svc/internal/service/assign_test.go) | Go | 329 | 41 | 51 | 421 |
| [services/user-svc/internal/service/auth.go](/services/user-svc/internal/service/auth.go) | Go | 540 | 144 | 55 | 739 |
| [services/user-svc/internal/service/auth\_race\_internal\_test.go](/services/user-svc/internal/service/auth_race_internal_test.go) | Go | 42 | 2 | 8 | 52 |
| [services/user-svc/internal/service/auth\_test.go](/services/user-svc/internal/service/auth_test.go) | Go | 687 | 87 | 132 | 906 |
| [services/user-svc/internal/service/certadmin.go](/services/user-svc/internal/service/certadmin.go) | Go | 245 | 77 | 37 | 359 |
| [services/user-svc/internal/service/certadmin\_test.go](/services/user-svc/internal/service/certadmin_test.go) | Go | 466 | 55 | 85 | 606 |
| [services/user-svc/internal/service/challenge.go](/services/user-svc/internal/service/challenge.go) | Go | 41 | 8 | 9 | 58 |
| [services/user-svc/internal/service/challenge\_test.go](/services/user-svc/internal/service/challenge_test.go) | Go | 62 | 0 | 10 | 72 |
| [services/user-svc/internal/service/clock.go](/services/user-svc/internal/service/clock.go) | Go | 19 | 7 | 4 | 30 |
| [services/user-svc/internal/service/cron.go](/services/user-svc/internal/service/cron.go) | Go | 171 | 27 | 17 | 215 |
| [services/user-svc/internal/service/cron\_test.go](/services/user-svc/internal/service/cron_test.go) | Go | 215 | 25 | 30 | 270 |
| [services/user-svc/internal/service/customer.go](/services/user-svc/internal/service/customer.go) | Go | 229 | 47 | 31 | 307 |
| [services/user-svc/internal/service/customer\_test.go](/services/user-svc/internal/service/customer_test.go) | Go | 406 | 42 | 72 | 520 |
| [services/user-svc/internal/service/deadletter.go](/services/user-svc/internal/service/deadletter.go) | Go | 109 | 15 | 14 | 138 |
| [services/user-svc/internal/service/deadletter\_test.go](/services/user-svc/internal/service/deadletter_test.go) | Go | 38 | 2 | 7 | 47 |
| [services/user-svc/internal/service/event.go](/services/user-svc/internal/service/event.go) | Go | 159 | 49 | 17 | 225 |
| [services/user-svc/internal/service/main\_test.go](/services/user-svc/internal/service/main_test.go) | Go | 16 | 3 | 4 | 23 |
| [services/user-svc/internal/service/metrics.go](/services/user-svc/internal/service/metrics.go) | Go | 26 | 3 | 5 | 34 |
| [services/user-svc/internal/service/otp.go](/services/user-svc/internal/service/otp.go) | Go | 259 | 57 | 27 | 343 |
| [services/user-svc/internal/service/otp\_test.go](/services/user-svc/internal/service/otp_test.go) | Go | 413 | 56 | 74 | 543 |
| [services/user-svc/internal/service/pop.go](/services/user-svc/internal/service/pop.go) | Go | 32 | 9 | 4 | 45 |
| [services/user-svc/internal/service/pop\_test.go](/services/user-svc/internal/service/pop_test.go) | Go | 83 | 9 | 20 | 112 |
| [services/user-svc/internal/service/ratelimit.go](/services/user-svc/internal/service/ratelimit.go) | Go | 27 | 6 | 7 | 40 |
| [services/user-svc/internal/service/register.go](/services/user-svc/internal/service/register.go) | Go | 320 | 82 | 37 | 439 |
| [services/user-svc/internal/service/register\_test.go](/services/user-svc/internal/service/register_test.go) | Go | 578 | 75 | 97 | 750 |
| [services/user-svc/internal/service/staff.go](/services/user-svc/internal/service/staff.go) | Go | 560 | 106 | 59 | 725 |
| [services/user-svc/internal/service/staff\_test.go](/services/user-svc/internal/service/staff_test.go) | Go | 801 | 69 | 123 | 993 |
| [services/user-svc/internal/service/supplier.go](/services/user-svc/internal/service/supplier.go) | Go | 460 | 80 | 48 | 588 |
| [services/user-svc/internal/service/supplier\_test.go](/services/user-svc/internal/service/supplier_test.go) | Go | 815 | 80 | 132 | 1,027 |
| [services/user-svc/internal/service/tx.go](/services/user-svc/internal/service/tx.go) | Go | 6 | 7 | 3 | 16 |
| [services/user-svc/internal/store/deadletter\_store.go](/services/user-svc/internal/store/deadletter_store.go) | Go | 51 | 4 | 10 | 65 |
| [services/user-svc/internal/store/list\_store.go](/services/user-svc/internal/store/list_store.go) | Go | 271 | 22 | 33 | 326 |
| [services/user-svc/internal/store/role\_store.go](/services/user-svc/internal/store/role_store.go) | Go | 42 | 7 | 7 | 56 |
| [services/user-svc/internal/store/snapshot\_store.go](/services/user-svc/internal/store/snapshot_store.go) | Go | 51 | 3 | 11 | 65 |
| [services/user-svc/internal/store/stats\_store.go](/services/user-svc/internal/store/stats_store.go) | Go | 159 | 25 | 21 | 205 |
| [services/user-svc/internal/store/store.go](/services/user-svc/internal/store/store.go) | Go | 151 | 54 | 28 | 233 |
| [services/user-svc/internal/store/store\_test.go](/services/user-svc/internal/store/store_test.go) | Go | 826 | 49 | 214 | 1,089 |
| [services/user-svc/internal/store/tag\_store.go](/services/user-svc/internal/store/tag_store.go) | Go | 86 | 12 | 13 | 111 |
| [services/user-svc/internal/store/token\_store.go](/services/user-svc/internal/store/token_store.go) | Go | 267 | 57 | 27 | 351 |
| [services/user-svc/internal/store/token\_store\_test.go](/services/user-svc/internal/store/token_store_test.go) | Go | 85 | 4 | 11 | 100 |
| [services/user-svc/internal/store/user\_store.go](/services/user-svc/internal/store/user_store.go) | Go | 219 | 27 | 22 | 268 |
| [services/user-svc/migrations/000001\_create\_users.down.sql](/services/user-svc/migrations/000001_create_users.down.sql) | MS SQL | 1 | 0 | 1 | 2 |
| [services/user-svc/migrations/000001\_create\_users.up.sql](/services/user-svc/migrations/000001_create_users.up.sql) | MS SQL | 31 | 21 | 3 | 55 |
| [services/user-svc/migrations/000002\_create\_supplier\_tags.down.sql](/services/user-svc/migrations/000002_create_supplier_tags.down.sql) | MS SQL | 1 | 0 | 1 | 2 |
| [services/user-svc/migrations/000002\_create\_supplier\_tags.up.sql](/services/user-svc/migrations/000002_create_supplier_tags.up.sql) | MS SQL | 7 | 9 | 2 | 18 |
| [services/user-svc/migrations/000003\_create\_outbox.down.sql](/services/user-svc/migrations/000003_create_outbox.down.sql) | MS SQL | 3 | 0 | 1 | 4 |
| [services/user-svc/migrations/000003\_create\_outbox.up.sql](/services/user-svc/migrations/000003_create_outbox.up.sql) | MS SQL | 33 | 8 | 4 | 45 |

[Summary](results.md) / Details / [Diff Summary](diff.md) / [Diff Details](diff-details.md)
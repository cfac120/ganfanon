# 需求文档索引（requirements-index）

> 用途：**不用通读即可定位**。行号会漂移，本索引只记「章节 → 文件 → 编号段」。

## 一、文档地图

| 章节 | 位置 |
|---|---|
| §一 全局约束 | `requirements.md` §一（GC1–GC56；含附表：GC17 Redis key 全清单 / GC17 Redis 实例与 ACL / GC19 Kafka topic 与分区键 / 审计日志汇总 / gRPC 弹性策略 / 必测场景清单 / GC43 环境变量全表 + GC43-A（部署注入）/ GC43-B（启动必需键）） |
| §二 模块依赖 | `requirements.md` §二（2.1 同步 gRPC / 2.2 异步 Kafka / 2.3 共享包 / 2.4 构建顺序 / 2.5 调用方标识） |
| §三 共享包 pkg/ | `requirements.md` §三（3.1–3.16；3.16 = `pkg/certreason`） |
| §四 业务服务 | **已拆分** → `requirements/` 7 个文件（见下表） |
| §五 Gateway 网关 | `requirements.md` §五（GW1–GW17，23 条，含后缀变体 GW3a–GW3e / GW9a；GW9a = SSR 输出安全） |
| §六 前端 | `requirements.md` §六（指针节）→ 细节见 `requirements-frontend.md` |
| §七 部署与基础设施 | `requirements.md` §七（DP1–DP8） |
| §八 项目结构 | `requirements.md` §八（Monorepo 目录布局；ST1–ST12，ST12 = `web/` embed 模块） |
| §九 REST 端点总表 | `requirements.md` §九（**全项目端点唯一定义处**，9.1–9.6 共 120 端点行——2026-11-29 §9.6 增 gateway 页面表 7 行与 `/api/docs` 1 行，以 `doclint` H 段实测为准） |
| 前端文档 | `requirements-frontend.md`（§一 全局前端约束 FW/FE / §二 客户 Web CL / §三 管理后台 AD / §四 供应商 Portal SP） |
| 基础设施与本地栈 | `requirements.md` **§3.12**（**未拆件**，编号段 INF1–INF10）：组件与版本基线 / 健康门 / 端口映射 / 初始化脚本 / 认证基线 / 持久化 / 日志采集 / 观测配置 / 本地豁免 / 全栈联调（**DP8 的落地口径在本段**，DP8 本体在 §七）|
| 编号台账 | `requirements-id-registry.md`（36 个封存缺号 + 校验规则） |
| 治理规则 | `requirements-governance.md`（唯一事实源 / 编号治理 / 验收门槛 / 流程纪律） |
| 机械检查 | `scripts/review/doclint.py`（报告按需重生成、不留存）（默认自动纳入 `requirements/` 拆分件）；**`scripts/review/openapi_diff.py`**（P8：§九 端点总表 ↔ 聚合 OpenAPI 3.1 **双向差集**，须先 `make swag` 产出 `docs/api/openapi.json`；只读、不改文件，排除项与 `{service}` 展开规则以脚本为准） |
| 交叉不变量 | 已并入 `scripts/review/doclint.py` **H 段**（通知集合↔N12 / 事件名登记 / topic 规范集 / 端点表结构 / 通道合计 / 状态机与错误码 / 口径基线） |
| 审查结论登记 | `requirements-governance.md` §十（覆盖矩阵 / 判定统计 / 未执行项 / 机械回执） |

## 二、§四 拆分件（服务 → 文件 → 编号段）

| 小节 | 服务 | 文件 | 定义编号 |
|---|---|---|---|
| 4.1 | user-svc | `requirements/4.1-user-svc.md` | U1–U25（27 条，含后缀变体 U18a / U18b） |
| 4.2 | product-svc | `requirements/4.2-product-svc.md` | PR1–PR23（23 条） |
| 4.3、4.5 | ca-svc | `requirements/4.3-4.5-ca-svc.md` | CA1–CA10（10 条）；CT1–CT12（12 条） |
| 4.4 | payment-svc | `requirements/4.4-payment-svc.md` | PAY1–PAY19（19 条） |
| 4.6 | sourcing-svc | `requirements/4.6-sourcing-svc.md` | S1–S23（23 条） |
| 4.7 | order-svc | `requirements/4.7-order-svc.md` | CR1–CR8（8 条）；EV1–EV10（9 条，**缺 4 号**：EV4 封存，缺号台账见 `requirements-id-registry.md`）；FF1–FF11（11 条）；O1–O1（1 条）；OR1–OR20（20 条） |
| 4.8 | notify-svc | `requirements/4.8-notify-svc.md` | N1–N44（44 条） |
| §3.12 配套 | 基础设施与本地栈 | `requirements.md` **§3.12**（未拆件；行号随修订漂移，按节名定位） | INF1–INF10（10 条）：组件清单与版本基线 / 启动顺序与健康门 / 宿主端口映射 / 初始化脚本单一事实源 / 认证基线 / 持久化与重置 / 日志采集接线 / 观测配置权威源 / 本地专用豁免 / 全栈联调 |

## 三、权威源速查（改之前先看这里）

| 要改什么 | 权威源 |
|---|---|
| REST 端点（路径 / 角色 / 幂等键） | `requirements.md` §九（唯一定义处） |
| SSR 页面路径（页面表）、HTML / JSON 协商与 partial 判据 | §9.6「页面表」+「SSR partial 例外表」+ `requirements-frontend.md` 三章「页面总览」的「页面路径」列；协商与默认 partial 唯一登记处 = GW12，前端同步约束 = FW4 / FW5 |
| gateway 的客户端 IP 取值 / 受信代理网段 | GW2 + GC43 `TRUSTED_PROXY_CIDRS` 行 + DP1b「客户端 IP 前提」 |
| 富文本过滤落点与 bluemonday 策略 | GC38（字段清单）+ GW9a |
| 前端模板 / vendor / 手写 JS 的 embed 与对外路径 | §八 ST12 + GW10 / GW13 + §9.6 `/static/*` 两行 |
| Redis key 与 TTL | §一 GC17 附表 A |
| Redis 实例 / ACL | §一 GC17 附表 B |
| Kafka topic 与分区键 | §一 GC19 附表 |
| 环境变量 | §一 GC43 全表 + GC43-A + GC43-B |
| 审计 `action` / `result` / `resource`（含 `dead_letter` 登记） | §3.1 L18 / L19 / L20 |
| 指标与告警 | §一 GC52 |
| 订单状态机 | `requirements/4.7-order-svc.md` OR1（10 态，单一事实来源） |
| 支付 / 合同 / 竞价状态机 | `4.4-payment-svc.md` PAY16 / `4.3-4.5-ca-svc.md` CT5 / `4.6-sourcing-svc.md` S14 |
| 通知编号与通道矩阵 | `4.8-notify-svc.md` N12 / N13 / N14 / N15 / N23 / N43 |
| Outbox / 消费端框架表列清单 | §三 OB2 / OB5 / OB7 |
| 错误码 | §三 E1–E13 |
| 编号存在性 / 缺号 | `requirements-id-registry.md` |

## 四、常用定位（不用通读）

```bash
# 按编号定位（自动包含拆分件）
grep -rn "OR16\|GC17" docs/superpowers/requirements.md docs/superpowers/requirements/

# 机械检查（定义 / 撞号 / 悬空 / 表格 / 裸竖线 / 缺号 / SE# 前缀；默认自动纳入 requirements/ 目录）
python3 scripts/review/doclint.py --out /tmp/doclint.md   # 可再生物，默认不落仓库

# 端点 ↔ OpenAPI 双向校验（P8；改完 §九 端点或 OpenAPI 注解后跑，差集为空才 exit 0）
make swag                                                  # 产出 docs/api/openapi.json（生成物不入库）
python3 scripts/review/openapi_diff.py docs/api/openapi.json
```

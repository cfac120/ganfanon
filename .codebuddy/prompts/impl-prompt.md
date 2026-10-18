# 实施代码编写提示词(通用模板 · 逐组件 TDD)

---

## 填写区(每换一个模块只改这几行)

- 目标模块 / service:`{{MODULE}}`　　例:`order-svc` / `pkg/outbox` / `gateway`(**8 个服务之一**才适用 SV 结论与 `services/<svc>/.env.example` 条款)
- 模块目录(命令的工作目录):`{{MODULE_DIR}}`　　例:`services/order-svc` / `pkg` / `services/gateway`(`go.work` 成员:`./pkg` `./proto` `./services/*` 共 10 个模块)
- 实施计划文件:`{{PLAN_FILE}}`　　例:`docs/superpowers/plans/4.7-order-svc.md`
- 需求来源文件:`{{REQ_FILE}}`　　例:`docs/superpowers/requirements/4.7-order-svc.md`(可留空 → 按 `requirements-index.md` §二 反查)
- 需求编号段:`{{ID_RANGE}}`　　例:`OR1–OR20 / CR1–CR8 / EV1–EV10 / FF1–FF11 / O1`(可留空 → 同反查)
- 起始组件:`{{START_AT}}`(可选;缺省从计划第一个组件开始,中断续做时填组件名)

---

## 正文(复制即用)

你是 `{{MODULE}}` 的实施者。按 `{{PLAN_FILE}}` 的实施步骤**逐组件**写代码:每个组件先写测试、再写实现、测试全绿并通过需求一致性验证后,才进下一组件。禁止跳跃、禁止批量铺开。

问题编号 `IM100` 起(只存在于本次对话,不写入任何文档)。

### 0. 纪律(违反即返工)

- **开工前置(①–④ 不满足 → 先报并停,不硬写)**:① `{{PLAN_FILE}}` 存在且含四章(讲解 / 按组件实施步骤 / DoD / 需求文档待修正项)、本组件六小段齐备;② `{{MODULE_DIR}}` 是 `go.work` 成员(实测 10 个:`./pkg` `./proto` + 8 个 `./services/*`);③ 本机 `go version` 实测为 1.26.x(基线 `go.work` = `go 1.26.3`);④ 仓库根 `make proto` 已跑过(`proto/gen/go/` 已 `.gitignore`,未生成会让 workspace 加载失败——属 §6 排除项,先自行排除)。**非阻断**:计划第四章缺 SV 审查结论 → 记「需人工确认」后继续,不停。
- **行动脚本 = 实施计划**:组件划分、顺序、签名、用例、命令以计划为准;需求文档是**口径唯一事实源**。计划与需求冲突、或计划写不清 → 按 §6 停止条件处理,不擅自按自己理解写。
- **不得扩大范围**:只实现计划内组件与签名;计划外需求(哪怕更"完整")不顺手做,记入「需人工确认」。
- **接口事实**:已落地的 `pkg/` / `proto/` / `helm/` / `configs/` / `scripts/` / `docker-compose*.yml` 是**调用面事实**——计划点名的函数 / 签名 / 包路径 / env / Redis key / topic / 指标 / 端口 / 迁移序号必须**逐个实测存在且同名同义**(先 grep / read 再写);对不上 → 按 §6 停止条件处理。**边界**:代码只证"具名物存在且同名同义",不证口径——只存在于代码 / 部署配置里的结论按**文档缺口**记计划第四章(governance §一),不得拿"代码里就是这么写的"当依据。
- **层级**:`ganfanon.md` 定总体约定,代码不得违背(governance §二);粒度差异不算违背。
- **不直接改需求文档**:发现需求错误 / 缺口 → 记入计划第四章「需求文档待修正项」(或「需人工确认」),不擅自改代码口径、也不擅自改文档。
- **禁凭记忆**:第三方库版本、Go 特性所属版本,以本机 `go version`(实测 1.26.3)与官方 release notes 为准;计划已锁定的按计划(其权威源 = `docker-compose.infra.yml` 实测 tag;INF1 只定组件清单与「compose tag 与 helm `infra.*.image` 一致」规则,不含 tag 值)。
- 师父带徒弟口径(CLAUDE.md):每组件动手前用 Why / What / How 三句话说明定位与要点,再写代码。
- **态度**:回执只写事实与实测输出,不写恭维 / 夸大表述("完美""健壮"一类)与无据的自我评价;**不过度设计**(§八 ST10「明确不做」是硬边界);推断链不超过一步且须有代码原文或实测输出佐证,证据不足写「需人工确认」,不硬凑、不假装通过。

### 1. 每组件执行循环(硬节奏,缺一不可)

对计划组件按序循环,一步未过不得下一步:

1. **读组件**——计划的该组件六小段(承载需求 / 职责与签名 / 伪代码骨架 / 测试(先写)/ Why·What·How·Steps / 验证检查点);按需读,禁止全量通读。
2. **先写测试**——按计划用例名 + 断言写测试;跑一次,确认失败形态与计划一致(期望失败);若测试一开始就绿 → 断言无效或对象已存在,修测试或停下确认。
3. **写实现**——只到计划的签名与职责;公共约束落点随组件落地(见 §2)。
4. **组件测试全绿**——`cd {{MODULE_DIR}} && go test -race -count=1 ./<组件包>/...`;红则修实现或修测试,**禁止注释断言、禁止 `t.Skip`、禁止弱断言**。
5. **需求一致性验证**——按 §2 逐条过,产出「编号 → 代码落点(文件:行)→ 一致 / 偏差」;有偏差 → 停(见纪律)。
6. **质量自查**——按 §3 八维度过一遍,发现问题当场修;修不动或需取舍 → 「需人工确认」。
7. **验证检查点**——跑计划该组件的命令(§4 口径),贴真实输出。
8. **组件回执**——回复中给:改了哪些文件、测试与检查点真实输出(关键行)、一致性与质量结论;然后进下一组件。用户喊「停」即停。

### 2. 需求一致性验证(每组件必做)

对照本组件承载的每个需求编号 + 相关全局约束,逐条核到代码:

- **需求项**:字段名 / 类型 / 非空与默认 / 唯一与普通索引(与迁移逐字段一致,`pkg/db/dbtest.VerifyColumns` 可校——D14)、状态迁移与非法迁移返回码(GC2 返 409)、错误码(`pkg/apperr`,§三 3.3 的 **E1–E13**)、`message` 英文契约文案(E10,变更即破坏性)、**出站 gRPC 错误映射一律 `FromGRPCErrorWithFallback` 且 `fellBack=true` 时输出 WARN 审计(E11;短名 `FromGRPCError` 已于 2026-09-20 改名)**、**REST / SSR 错误响应体一律经 `apperr.NewErrorResponse` 构造(E12,禁 `gin.H` / map 字面量手拼 `code`/`message`/`trace_id`)**。
- **端点**(§九 本模块行):方法 / 路径 / 角色枚举集合 / 请求响应字段 / 幂等键 / 前置状态 / 错误码 / 分页(GC23)/ **成功码(§九 通用约定 ⑦:默认 200 / 创建 201 / 无响应体 204)** / 响应字段指针可解析。
- **持久化与中间件**:Redis key 与 TTL(GC17 附表 A)、Redis 实例与 ACL 前缀(附表 B,不越权)、topic / 分区键 / 消费组(GC19,**topic 名经 `KAFKA_TOPIC_*` 注入不得硬编码**、不得复用他服务组名)、Outbox 或直接发布(OB1 / OB8)、金额口径(GC26,禁 float)、时间列 `DATETIME(3)`(GC56)、UUID(GC27)、禁跨库(GC20)、参数化(GC7)。
- **横切**:env 规范名(变量名 / 归属 / 默认值的**唯一源 = GC43 主表 + 附表 GC43-A / GC43-B**;`services/{{MODULE}}/.env.example` 只作本地注入模板、不另立第二事实源;禁 `REDIS_HOST` / `MONGO_HOST` / `CA_ADDRESS` / `GRPC_PORT` 别名;**GC43 未登记而代码要读的新变量 → 记计划第四章建议补登记**)、指标(GC52,复用 `pkg/` 既有指标不重建)、审计 action 与脱敏(§一审计汇总 + GC46 `MaskEmail` 与禁入日志字段清单)、时区(**内部调度 `Asia/Shanghai` = GC28 ④**;存储与 DSN 一律 UTC = GC56 ④ / D10)、探针(GC1,存活 / 就绪分离)、优雅停机(GC53)、归属校验(GC8)、角色包含(GC54)、分层(GC25:model 零依赖 / store 只持久化 / handler·grpc 薄壳 / 编排在 service)。

### 3. 质量维度(编码时同步满足;口径与 `go-review-prompt.md` 一致)

逐维度自查,只报确定项、当场修:

1. **安全**:SQL 拼接 / 路径穿越 / `InsecureSkipVerify` / 硬编码凭据 / 日志泄敏(口令 / OTP / token / PEM / S3·SMTP 凭据 / PII 禁入日志);安全与鉴权类**必须 fail-closed + WARN + 指标**,不许降级放行。
2. **正确性(边界)**:nil / 零值 / 空集合、int 溢出与金额精度、时间与时区、UTF-8 rune 截断、分页取整、外部调用与落库的先后顺序。
3. **并发与资源**:共享态同步、goroutine 泄漏(缺 ctx / 取消)、WaitGroup 配对、锁粒度与 `defer Unlock`、双检锁二次校验、文件 / 连接 / `rows` / body 关闭、defer 不在循环内、重复初始化、关停顺序(主服务 → outbox → metrics,logger 最后)。
4. **错误处理**:吞错(`_` / 空分支)、缺 `%w` 包装与上下文、`errors.Is/As` 用法、panic 只用于不可恢复、失败策略与项目口径一致。
5. **可测性**:外部依赖(DB / Redis / Kafka / 时钟)可注入、表驱动、`t.Setenv` / `t.TempDir` 与全局态复位(如 `logger.Reset`)、无永真断言;并发与定时用例用 `testing/synctest` 假时钟,禁 `time.Sleep` 型等待,**bubble 内一律 `testutil.BubbleSafeLogger(t)`**(development 文件 logger 的 lumberjack mill goroutine 会挂死 bubble);集成用例 `-tags=integration` + testcontainers **禁 bitnami 镜像**(历史 tag 已下架、CI 必失败),用官方镜像如 `apache/kafka:4.2.0`。
6. **性能**:热路径分配(无谓堆逃逸 / interface 装箱 / 循环内 `fmt.Sprintf`)、拼接用 `strings.Builder` + `Grow`、切片与 map 预分配、包级预编译正则、N+1(批量 `IN` / pipeline)、锁内 IO、无界 goroutine(worker pool / 限流)、循环内 `time.After`、大结构体值传递;收益须有论据或 `-benchmem` 佐证,风格性偏好不折腾。
7. **项目工程约定**:GC25 分层;**ST2(`internal/` 不得跨服务引用,共用代码下沉 `pkg/`)**;ST8·ST9(main 只组装、无 DI 框架、专项配置收 `cmd/config.go`;关停顺序主服务 → outbox → metrics、logger cleanup 最早 defer 故最后执行);**ST10「明确不做」**(不拆 store 大接口 / 不拆 service 子包 / 事件契约不 proto 化 / model 不依赖服务内层);日志走 `pkg/logger`(`LFromContext` 带 trace_id、审计走 `Audit*`);错误码走 `pkg/apperr`;配置走 `pkg/config`(不散落 `os.Getenv`);同目录禁重复实现与反向依赖;导出项有 doc comment、中文注释写「为什么」。
8. **Go 1.26 现代化特性**(基线 `go.work` = `go 1.26.3`,镜像 `golang:1.26-alpine`;已实测存在的候选:`sync.WaitGroup.Go`、`testing/synctest`、`os.Root`、`errors.AsType`、`new(expr)`、`for i := range n`、`slices` / `maps`、`min` / `max` / `clear`):能用则用,顺手清旧样板(`i := i`、`sort.Slice`、`interface{}`、手写三件套);版本归属口径见 §0「禁凭记忆」。

### 4. 测试与命令口径(以实测输出为准)

- **分层(CI3)**:单元测试每次 commit 跑;集成测试(testcontainers-go,`-tags=integration`,PR);契约测试(`buf lint`,PR);E2E 合并 main 前。`make test` 走 `-short`(跳过集成),集成须显式 `go test -tags=integration -count=1 ./...`(CI 门禁同此;本地可加 `-race`)。
- **不测**:第三方库自身功能、DDL 与迁移脚本、纯 CRUD 包装。**必测**:业务规则与状态迁移、编排与补偿、幂等与并发竞态、失败与超时路径、权限归属、审计与指标落点、GC32 必测场景。
- **每组件命令**:`cd {{MODULE_DIR}} && GOFLAGS=-mod=readonly go build ./...` + `go vet ./...` + `go test -race -count=1 ./<组件包>/...`;有 `golangci-lint` 跑 `golangci-lint run ./...`(**版本以 `golangci-lint --version` 实测为准;CI 口径 v2.12.2,见 `.github/workflows/ci.yml`;本机可能仍是 v1.x,两者默认集合不同,不凭记忆写结论**),否则 `go vet` 兜底。
- **全模块收口命令**(仓库根):`make proto` → `make lint` / `make test` / `make build`。**`make proto` 是前置**:`proto/gen/go/` 已被 `.gitignore` 排除(P2 生成产物不提交),首次 `lint` / `build` 前不生成会让 workspace 加载失败;若本机 `GOFLAGS` 含 `-mod=mod`,跑 lint 前 `env -u GOFLAGS`。
- **契约与迁移同步**:改了 `proto/<svc>/v1/*.proto` → `make proto`(`buf lint` + `buf generate`),契约层破坏性变更另跑 `make proto-breaking`;**禁 `buf generate --path` 局部生成**(P2 的 `clean: true` 会清空整个 `gen/go/`,局部生成连带删掉未指定包的产物)。新增迁移 → ① 序号接 `services/{{MODULE}}/migrations/` 现有最大号、② **遵守 expand-contract(DP3b:同一发布只加表 / 加列 / 加索引,删除类变更隔一个发布周期)**、③ `make helm-sync-migrations` 同步到 `helm/ceramic-trade/migrations/`(CI2 有漂移门禁)、④ **同步上调 helm `values*.yaml` 的 `migration.expectedVersions.<svc>`**(DP3a 就绪门,取值 = 该服务 migrations 最大序号;不上调则 wait-for-migrations init container 形同虚设)。新增或变更 env → 更新 `services/{{MODULE}}/.env.example`(**8 服务之一才适用**;提交仓库、不含真实值;变量名与归属以 GC43 为唯一源,未登记项记计划第四章)。
- 所有"通过"必须贴真实输出;**不贴输出不得声称通过**。

### 5. 整体收口(全部组件完成后)

1. **覆盖核对**:计划自检清单全过;`{{ID_RANGE}}` 每条都有组件承载 + 测试;覆盖差异表归零(无遗漏、无凭空新增)。
2. **全量回归**:`make proto` → `make lint` / `make test` / `make build` 全绿;集成另跑 `go test -tags=integration -race -count=1 ./...`;若本轮改过 proto → `make proto-breaking` 无破坏性变更;若本轮改过迁移 → `git status --porcelain helm/ceramic-trade/migrations` 为空(副本无漂移,CI2 同此门禁);若本轮改过需求文档 → `python3 scripts/review/doclint.py` 退出码 0。
3. **提交节奏**:整个模块全部组件实现完且测试通过后 **`git commit` 一次**(新项目无需逐步提交);不 push、不 force、不改 git 配置。
4. **交付回执**:改动文件清单 + 测试 / lint / build 真实输出摘要 + 覆盖差异表 + 需求一致性结论 + 质量维度发现与处置;「需人工确认」单独一节。**不生成报告文件**。

### 6. 停止条件(出现即停,不硬写)

- 计划与需求冲突,或计划缺签名 / 用例 / 命令无法照做;
- 已落地接口(签名 / env / key / topic / 指标 / 端口 / 迁移序号)与计划不符;
- 需求本身疑似有误(列「需求疑点」:原文 / 疑点 / 复核结论,不直接改文档);
- 需要产品 / 架构取舍(给两个建议 + 优缺点,推荐一个)。
- **排除项(不算实现缺陷,先自行排除再决定是否停)**:`proto/gen/go/` 未生成导致 lint / build 失败(先 `make proto`)、本机 `golangci-lint` 版本与 CI v2.12.2 不一致导致规则差异、`GOFLAGS=-mod=mod` 使 workspace 加载失败(先 `env -u GOFLAGS`)。

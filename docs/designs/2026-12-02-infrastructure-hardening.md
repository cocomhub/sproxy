# 基础设施加固路线图（2026-12-02）

> 状态：**部分落地**。B1（部署面三件）已实施并合并（见 §1 各项的「✅ 已修复」标记）；
> 其余批次待推进。每批落地后把对应小节折叠进权威文档（`docs/config.md` / `docs/deploy.md` /
> `docs/api.md` / `docs/architecture.md`）并从本文删除，本文只保留未完成项（`sproxy-docs-lifecycle` 纪律）。

## 0. 结论摘要

代码主体工程化程度高（86 个 archcheck 门禁、9443 个测试函数、`golangci-lint` 0 issue、
全局覆盖率 79.2%）。**薄弱面集中在「部署面」与「可观测面」**：文档与部署清单承诺的能力
在实现里根本没接上，而且这一类缺陷**不会让任何测试变红**。

| 严重度 | 数量 | 共同特征 |
| --- | --- | --- |
| P0（默认部署直接不可用） | 3 | 环境变量不生效 / Helm 渲染重复键 / 探针用 HTTP 打 HTTPS 口 |
| P1（可观测性失效） | 3 | panic 不进日志文件 / 无 per-route 指标 / 每请求一条 INFO |
| P2（死配置与工程化） | 4 配置 + 6 项 | 配置项声明但从未被读取 / 覆盖率与依赖治理缺口 |
| P3（可维护性） | 4 | 超长函数、fuzz 覆盖面、worktree 堆积 |

**根因不是「写得差」，而是「文档/清单声明 ↔ 实现」之间没有护栏。**
既有门禁覆盖了「路由↔文档」(R55)、「query 参数↔读取」(R57)、「JSON 字段↔tag」(R58)、
「配置默认值安全」(R43)，但**没有一条**覆盖「配置项↔读取点」与「部署清单↔实现」。

---

## 1. P0：默认部署不可用

### 1.1 环境变量系统性失效

**证据**（`cmd/sproxy/internal/sproxycfg/provider.go:35-36`）：

```go
v.SetEnvPrefix("SPROXY")
v.AutomaticEnv()
// 缺少：v.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
```

viper 的 `AutomaticEnv` 只对**已知键**（配置文件出现 / `BindPFlag` / `SetDefault`）查环境变量。
实测（`spoxycfg` 包内一次性验证，非提交用例）：

| 环境变量 | 期望 | 实测 |
| --- | --- | --- |
| `SPROXY_ADDR` / `SPROXY_STORAGE_ROOT` | 生效 | ✅（有 `BindPFlag`，`root.go:104-105`） |
| `SPROXY_METRICS_TOKEN` | `tok123` | ❌ `""` |
| `SPROXY_API_KEYS` | 1 条 | ❌ 0 条 |
| `SPROXY_HUB_ENABLED` | true | ❌ false |
| `SPROXY_LOGGING_LEVEL` / `SPROXY_LOGGING_FILE` | debug / `x.log` | ❌ 空 |
| `SPROXY_TLS_ENABLED` | false | ❌ true（真实名是 `SPROXY_TLS.ENABLED`，**带点**，shell 无法设置） |

真机复核：`SPROXY_LOGGING_LEVEL=debug` 启动后启动日志仍是 `log_level=info`。

**连带**：

- `docs/config.md:11` 把「环境变量」列为第二优先级（仅次于 CLI flag）——该承诺目前只对 2 个键成立；
- `docker-compose.yml:27` 与 `deploy/sproxy-helm/values.yaml:79` 写的是 `SPROXY_LOG_LEVEL`（旧键，2026-12 已删）；
- Helm `secret.yaml` 注入的 `SPROXY_API_KEYS` / `SPROXY_METRICS_TOKEN` / `SPROXY_TUNNEL_KEY` **全部静默失效**。

**✅ 已修复（2026-12，B1）**：改为在 `Unmarshal` 之后做**独立的 env 覆盖**（不注册 viper 键，避免
nil 值污染 `Default()` 合成的集合字段）：反射收集标量叶子字段 → 查 `SPROXY_<PATH_UPPER_SNAKE>`
→ 组装嵌套 map → 用与 viper 同一条 decode hook 链解码。实测 **277/277 个标量字段全部生效**
（此前 277/277 全部失效）。另特判 `SPROXY_API_KEYS`（`name:key[:permission]` 逗号分隔）以支持
Helm Secret / compose 的既有注入形态。护栏：`TestEnvOverridesEveryConfigField`（遍历全部字段）。

**原方案**（备查，未采用）：

1. `provider.go` 加 `SetEnvKeyReplacer(strings.NewReplacer(".", "_", "-", "_"))`；
2. 对 `Default()` 反射出的**全部** yaml 键 `SetDefault`（使每个键都成为「已知键」，
   `AutomaticEnv` 才会去查 `SPROXY_<UPPER_SNAKE>`）——注意 `SetDefault` 只影响 viper 的取键逻辑，
   **不改变 `config.Default()` 的语义**（不违反 R43 默认值安全）；
3. 旧键 `log_level` / `log_format` 顺带登记进 `StaleLoggingKeys` 之外的统一「已废键」探测（复用 #1417 的机制）；
4. 部署清单同步改 `SPROXY_LOGGING_LEVEL` → `SPROXY_LOGGING_LEVEL`（新键剥点后正好同名，无需改）；
   compose/helm 里的 `SPROXY_LOG_LEVEL` 改为 `SPROXY_LOGGING_LEVEL`。

**验收（行为测试锁定，不是新增 R 号门禁）**：`cmd/sproxy/internal/sproxycfg` 新增用例
「遍历 `config` 包全部 yaml tag，为每个键设 `SPROXY_<UPPER_SNAKE>` 后断言 `Unmarshal` 结果被覆盖」。
理由：这属于**功能正确性测试**（TDD 红灯 → 实现 → 绿），不是结构门禁；
按「门禁铁律」不新增 CI 必检项。

**风险**：`SetDefault` 会让「配置文件里没写」与「写了空值」在 viper 层都变成已知键；
需确认空串仍走 `SetDefaults()` 的兜底（`applyDefaultBasics` 等），否则可能把默认值覆盖成空。
验收用例必须覆盖「文件里写 `logging.file: ""`」与「完全不写」两种形态。

### 1.2 Helm 模板渲染出重复键 `resources`

**证据**：`deploy/sproxy-helm/templates/deployment.yaml:36` 硬编码
`resources: {requests: {cpu: 50m, memory: 64Mi}, limits: {cpu: 2, memory: 1Gi}}`，
第 83 行又渲染 `resources: {{ toYaml .Values.resources }}`。
严格 YAML 解析报 `duplicate key: 'resources'`（实测 `yaml.load(..., Loader=Strict)` 命中断言）。
`--set resources.*` 到底覆盖哪一段语义不明。

**✅ 已修复（2026-12，B1）**：删除容器内硬编码块，只保留 `.Values.resources`。
新增 `deploy/sproxy-helm/tests/helmtmpl_test.go`（最小 Helm 模板求值器，支持
`range`/`if`/`with`/`toYaml|nindent`/`include`/`{{-` 裁剪）+ `deployment_render_test.go`
（严格 YAML 解析 + 重复键检测）。**变异验证 2/2 命中**：把硬编码块加回来 ⇒ 重复键用例红、
`resources` 计数用例红。

### 1.3 健康探针用 HTTP 打 HTTPS 端口

**证据**：

- 配置为空 ⇒ `tls.enabled` 默认 **true**（自签证书，`docs/config.md` + `createHTTPServer`）；
- 探针无 `scheme:`（`deployment.yaml:67-81`），compose 直接 `wget http://...`（`docker-compose.yml:31`）；
- 实测：明文 HTTP 打 TLS 口返回 **400** `Client sent an HTTP request to an HTTPS server`。

kube 的 `httpGet` 只认 2xx/3xx ⇒ **liveness 恒失败 ⇒ 容器反复重启**（CrashLoopBackOff）。
与 §1.1 叠加后更糟：本想用 `SPROXY_TLS_ENABLED=false` 绕过，可它不生效。

**✅ 已修复（2026-12，B1）**：
1. 新增 `.Values.tls.enabled`（默认 `false`，与 `ingress.tls` 解耦），同一值同时驱动
   ① 容器 env `SPROXY_TLS_ENABLED`、② 两个 httpGet 探针的 `scheme`；
2. compose 的 healthcheck 改 `wget --no-check-certificate https://...`（与内置 TLS 默认开启同源）；
3. `docs/deploy.md` 写明「探针 scheme 必须与 `tls.enabled` 同源」及不同源时的实测后果。

**变异验证 2/2 命中**：删掉 liveness 的 `scheme` ⇒ 数量断言红（1≠2）；把硬编码 `resources` 加回 ⇒ 严格 YAML 红。
真机验证：`SPROXY_TLS_ENABLED=false`（文件里写 true）后明文 `/healthz` 返回 200（此前 400）。

---

## 2. P1：可观测性失效

### 2.1 panic 堆栈不进日志文件

**证据**：`slog.SetDefault` **不会**接管标准库 `log`。`http.Server` 的 panic 恢复走
`Server.ErrorLog`（默认 std log → stderr）。实测（把 std log 与 slog 分别指向不同文件后
让 handler panic）：

```
日志文件含 panic = false（业务行 = true）
std log 目标含 panic = true
```

全仓无 `slog.NewLogLogger` / `log.SetOutput` 桥接，也**没有 handler 级 recover**
（`grep 'recover()' pkg/server/*.go` = 0）。

连带：panic 请求跳过 `RecordRequest`（`metrics_handlers.go:418`）⇒ `/metrics` 看不到这次 5xx；
客户端拿到 `EOF` 而非 500。

**✅ 已修复（2026-12，B2）**，且**结论经过订正**：

> 订正：Go 1.27 的 `slog.SetDefault` **已经**把 std log 指向新 handler
> （`log/slog/logger.go`：`log.SetOutput(&handlerWriter{...})`）。所以「业务日志进文件、
> panic 堆栈进 stderr」**只在有人显式调过 `log.SetOutput`** 时发生（我最初的复现实验正是如此）。
> 真正需要显式桥接的场景是**热重载**：`Apply` 换 handler 后不会自动重设 `slog.SetDefault`，
> std log 会指向旧 handler ⇒「业务日志已切新文件/新格式，panic 堆栈还写旧文件」。

落地内容：
1. `internal/logging`：新增 `Manager.BridgeStdLog()`（幂等；`Apply` 在已桥接时自动刷新）；
   `cmd/sproxy` 装配期调用一次。**不再**在 `Manager` 里自动接管（`log` 是进程全局状态，
   多实例各自接管会互相覆盖——测试里表现为「写已关闭的文件」）。
2. `pkg/server/recover_middleware.go`：`h.recoverMiddleware` 挂在 `h.handler` **最外层**；
   `http.ErrAbortHandler` 原样重新 panic（故意中断响应的哨兵，见 `pkg/files/read.go`、`s3`）；
   其余 panic ⇒ Error 日志（含 `debug.Stack()`）+ **一次** 5xx 指标 + 500 响应
   （已写响应头时不改写，避免破坏已流出的数据）。
3. `cmd/sproxy` 的 `http.Server` 设 `ErrorLog = slog.NewLogLogger(...)`：TLS 握手错误等
   连接级告警进同一落点。

**真机验证**：制造 TLS 握手失败 ⇒ `logs/a.log` 出现
`level=WARN msg="http: TLS handshake error from 127.0.0.1:55810: remote error: tls: internal error"`
（此前只进 stderr）。**变异验证**：把 collapse 顺序改成 `metrics(recover(...))` ⇒
`requests_5xx = 2`（期望 1）⇒ 用例红，证明「recover 必须最外层」被锁住。

**原方案**（备查）：

1. `Manager.Apply` 里 `log.SetOutput(slog.NewLogLogger(handler, level).Writer())`
   （或等价的 `log.SetFlags(0)` + 自定义 `io.Writer` 转 `slog`）——使 `fmt`/`net/http`/第三方库的
   std log 全部进入同一落点。**必须在换 handler 时同步更新**（与 `sinkRef` 同样的稳定性要求）。
2. 新增 `recoverMiddleware`（挂在主链最外层，`metricsMiddleware` 之外）：
   `recover()` → 记 Error（含 panic 值 + 栈）→ 若未写响应头则 500 → 记 `RecordRequest(500)`。
3. `createHTTPServer` 设 `ErrorLog`（`slog.NewLogLogger`），消除 std log 兜底路径。

**验收**：新增用例「handler panic ⇒ 日志文件里出现 panic 记录 + 响应 500 + `requests_5xx` +1」。

**注意**：`http.ErrAbortHandler` 是**故意**中断响应的哨兵（`pkg/files/read.go:467`、
`pkg/server/s3/server.go` 两处），`recover` 必须对它重新 panic，不能吞。

### 2.2 无 per-route 指标

**证据**：`Metrics.RecordRequest(statusCode int)`（`pkg/server/metrics/metrics.go:382`）只按状态码分桶；
`requestDuration` 是**全局**直方图。rate-limit 有 `endpoint` 维度，请求指标没有。
⇒ 定位不到「哪个端点慢 / 错得多」，Apdex 被全局平均掩盖。

**✅ 已修复（2026-12，B3）**：`pkg/server/metrics/route_metrics.go` 提供 per-route 计数与延迟
直方图；中间件优先用 `r.Pattern`（零基数风险），回落到 `metrics.RouteLabelFor` 的路径收敛
（实例路径归一为 `/*`）。**基数闸门按 route 数**（500 上限，同路由多 class 只占 1 名额），
溢出落 `other` 且**已登记路由不受影响**。真机 `/metrics` 实测输出见 `docs/api.md`。
性能：`BenchmarkRecordRouteRequest` 224ns/0 allocs，`BenchmarkRequestPathLabel` 176ns/1 alloc
（逐字节扫描，避免 `strings.Split`）。

**原方案**（备查）：复用既有分类真源 `internal/archcheck/route_classes.tsv`（R38 已经保证路由分类完备），
把 `RecordRequest` 扩为 `RecordRequest(route string, statusClass string)`，
标签化计数器 + 直方图（与 `newLabeledCounters` / `rateLimitRejected` 同形）。
**必须做标签基数上限**：`route` 用**模板化路径**（`/api/cloud/tasks/{id}` 而非实例），
未知路由归 `other`，避免高基数打爆 `/metrics`。

**验收**：`/metrics` 出现 `sproxy_http_requests_total{route="/api/config",class="2xx"}`；
用例断言「两个不同实例路径归一到同一 route 标签」+「未知路径落 other」。

### 2.3 每请求一条 INFO 把日志冲掉

**证据**：`pkg/server/requestlog.go:97` 无条件 `h.logger.InfoContext(ctx, "请求完成", ...)`。
高 QPS 下日志量 ≈ QPS；刚落地的 `logging.file` + 轮转会被业务请求日志迅速冲掉，
**历史留不住**（等于把 #1416 的收益抵消）。

**✅ 已修复（2026-12，B3）**：
1. 「请求完成」降为 `Debug`，仅 **5xx** 或 **超过 `logging.slow_request_threshold`** 时打 Info；
2. 另加**有条件的 Info**：仅当 `status >= 500` 或 `duration > slow_request_threshold`
   （新配置项，默认 `0` = 关闭，零回归）时打 Info，字段与原来一致；
3. `docs/config.md` 记录该字段；`docs/api.md` 不必改（非路由面）。

**验收**：用例断言「2xx 且快 ⇒ 无 Info 行」「500 或超阈值 ⇒ 有 Info 行」；
真机验证 QPS 压测下 `sproxy.log` 增长速率降到可接受。

---

## 3. P2：声明了但从未被读取的配置（死配置）

**扫描方法**（可复现）：提取 `pkg/server/config/*.go` 全部 `yaml:` tag → `git grep -nE '\.<Field>\b'`
排除 `pkg/server/config/` 与 `_test.go` ⇒ 外部读取点 0 即死配置。实测 440 个字段里 5 个为 0，
去掉同结构体别名的 `MaintenanceWindow`（由 `ParseMaintenanceWindow` 读取）后 **4 个是真死**：

| 配置项 | 文档承诺（`docs/config.md`） | 实际 |
| --- | --- | --- |
| `apdex_threshold` | 第 104 行：「启动装配（`SetApdexThreshold`），SIGHUP 不热载」 | `SetApdexThreshold` **只有测试调用**，生产从未接线 ⇒ Apdex 恒按 500ms |
| `cluster.index_resync_interval` | 第 90 行：「索引 resync 兜底周期（0 = 关闭）」 | 0 处外部读取 ⇒ 无 resync 任务 |
| `notify.channels.webhook.clock_skew` | 第 163 行：「接收侧验签允许的时钟漂移」 | 硬编码 `maxClockSkew = 5m`（`notify/center.go:633`） |
| `ai.search.topk` | — | 0 处读取（语义搜索 topK 见 `vectorTopK` 走请求参数） |

**✅ 已修复（2026-12，B4）—— 逐项判定「漏实现 vs 无效内容」**：

| 配置项 | 判定 | 处置 |
| --- | --- | --- |
| `apdex_threshold` | **漏实现**（文档明确承诺「启动装配 SetApdexThreshold」，函数存在且完整，只缺调用） | **接线**：`RegisterRoutes` 建 `Metrics` 后立即 `SetApdexThreshold(cfg.ApdexThreshold)` |
| `cluster.index_resync_interval` | **漏实现**（三个 loop 入口 `newIndexSyncLoop`/`newResyncLoop`/`AttachIndexSync` 都完整且有单测，但**零生产调用点** ⇒ 集群索引同步整条链没跑） | **接线**：新增 `StartClusterIndexSync`（唯一装配入口）+ `startClusterIndexSync` 在装配层调用；`SaveIndexSnapshots` 的 Publish 从此有消费者 |
| `notify.channels.webhook.clock_skew` | **无效内容**（`VerifyWebhookSignature` 是给**外部接收方**的公共 API + 单测直测用；本仓没有任何入站 webhook 接收端点，无处传该值） | **删除字段 + 删文档行**；`VerifyWebhookSignature` 保留（`skew` 由调用方显式传参，注释已写明） |
| `ai.search.topk` | **漏实现**（端点有 `?topk=` 参数，服务端也实现了 `vectorTopK`，但配置值从未被读取 ⇒ 恒走硬编码 10） | **接线**：`Service.SetVectorTopKDefault` + 装配期注入；语义为「请求参数 > 配置默认 > 内置 10」，上限 50 |

**关键判据（可复用）**：「漏实现」= 有完整实现且**有单测**、但 `grep` 不到生产调用点；
「无效内容」= 该配置在**本仓语义上无处生效**（如为外部接收方提供的 API）。
两者处置相反：前者接线，后者删字段——**不允许留着一个永远不会生效的配置**。

**原方案**（备查）：

- 接线：`apdex_threshold` → 装配期 `mx.SetApdexThreshold(cfg.ApdexThreshold)`（1 行 + 用例）；
  `clock_skew` → `notify.NewFromConfig` 传入（替换硬编码常量）；
  `index_resync_interval` → 复用 `pkg/server/scheduler` 注册周期任务（要有取舍：若 idx 同步已由
  StateStore 事件驱动，则**删字段 + 删文档行**）；
  `ai.search.topk` → 同判断。
- 或**删除字段 + 删文档行**（对无价值项，删比接更诚实）。

**验收**：扫描脚本（作为设计文档附录的命令，不新增门禁）结果归零；
每项有明确落点或删除记录。

**为什么不做成门禁**：确有必要时也应并入**既有** R43（配置默认值安全）而非新开 R 号；
按「门禁铁律」，先做实现成本低的接线/删除，避免门禁增加。

---

## 4. P2/P3：工程化缺口

| # | 问题 | 证据 | 方案 | 优先级 |
| --- | --- | --- | --- | --- |
| 4.1 | 覆盖率只有全局 70% 门禁 | 全局 ~79% 掩盖了 `pkg/server/federation` **27.7%**、`pkg/server/enclosure` **27.9%**、`pkg/volume/enclosure` **41.4%**、`pkg/volume/trusted` **46.7%** | ✅ **已落地（2026-12，B6）**：`scripts/cover-report.sh` + `make cover-report`（**非门禁**，恒退出 0）按包聚合、低覆盖优先列出；已接入 `check-ci` 让每次全量检查都看得见分布 | P2 |
| 4.2 | `-shuffle` 全仓未用 | `grep shuffle Makefile .github/workflows/` = 0 | ✅ **已落地（2026-12，B6）**：`make test-shuffle`（`-count=2 -shuffle=on`）+ nightly `test-shuffle` job（**不进 PR 必检**，避免 flake 阻塞）；本地与 CI 同一条命令 | P2 |
| 4.3 | 无漏洞扫描 | 无 `govulncheck` / dependency-review；65 个直接依赖（53 非 `golang.org/x/`、非自研） | ✅ **已落地（2026-12，B6）**：`scripts/vuln-scan.sh` + `make vuln-scan` + nightly `govulncheck` job。**实测两处坑**：① `govulncheck@v1.1.4` 在本仓 **panic**（`unexpected expr: *ast.KeyValueExpr`）⇒ 固定 **v1.10.0**；② 工具链 go1.27.1 报 **15 个 stdlib 漏洞**（Fixed in go1.27.2–1.27.4）⇒ 判定分两段：**模块依赖漏洞失败、stdlib 仅告警** | P2 |
| 4.4 | 容器加固缺失 | `readOnlyRootFilesystem` / `allowPrivilegeEscalation: false` / `cap_drop: [ALL]` / Dockerfile `HEALTHCHECK` 全缺 | ✅ **已落地（2026-12，B5）**：Helm `values.securityContext.container`（模板 `toYaml` 渲染）+ compose `no-new-privileges`/`cap_drop`/`read_only`/`tmpfs` + Dockerfile `HEALTHCHECK` 与 `VOLUME [... , "/tmp"]`；门禁 **R65** 守（变异 5/5）。**实测教训**：只读根文件系统缺 `/app/storage` 或 `/tmp` 可写点 ⇒ 启动 panic（`openat LAYOUT_VERSION: permission denied`） | P2 |
| 4.5 | Helm `appVersion` 漂移 11 个版本 | `Chart.yaml:9` = `0.15.0`，实际 `v0.26.0` | ✅ **已落地（2026-12，B5）**：`release-please-config.json` 增 `extra-files`，下一次 release PR 会自动 bump；R65 断言该配置存在。**2026-12 修正实现方式**：首版用 `type: yaml`（jsonpath `$.version`/`$.appVersion`），实测**整文件 unmarshal→marshal 会抹掉 Chart.yaml 的 SPDX 头** ⇒ 发布 PR（#1229）`make check-format` 必红、无法合并；改为 `type: generic` + 行内 `# x-release-please-version` 注解（release-please 只对该行做文本替换，注释/引号全保留），R65 同时断言头仍在 | P2 |
| 4.6 | `make iac-lint` 未接入 CI/`check-ci`，且只做 grep | `Makefile:813`；`grep -rn iac-lint .github/workflows/` = 0 | 先把它加进 `check-ci`（**这是启用既有 target，不是新增门禁**），再补 §1.2/§1.3 的渲染级断言 | P2 |
| 4.7 | 超长函数 | `RegisterRoutes` **429 行**、`setupServerCore` 177 行、`MetricsHandler` **190 行**、`createUserVolumeHandler` 183 行 | ✅ **部分落地（2026-12，B7）**：`MetricsHandler` 190 → **25 行**（按子系统拆 8 个 `render*Metrics` helper，最大 32 行）；拆分为**纯重构**，用「指标名序列 golden」锁顺序（拆分前后逐字节仅 heap 值不同；变异删任一 render 调用 ⇒ 红）。✅ **2026-12 续拆**：`createUserVolumeHandler` 183 → **26 行**（#1527，消掉该路径 S3776 豁免）；`RegisterRoutes` 429 → **196 行**（#1541，拆出 `routes_dataplane.go` 239 行 + `routes_public.go` 81 行，并用 `routes_golden_test.go` 做 TSV + 运行期探测双锁）。`setupServerCore` 177 行仍待拆 | P3 |
| 4.8 | fuzz 只覆盖内部协议 | 6 个 fuzz 全在 `tunnel/*`、`pathguard`、`client`；外部攻击面 0 | ✅ **已落地（2026-12，B7）**：新增 3 个外部攻击面 fuzz（6 → **9**）：`FuzzSigV4Verify`（S3 Authorization 头，手写切分解析）、`FuzzCompleteMultipartXML`（S3 CompleteMultipartUpload 外部 XML）、`FuzzParseEntries`（cloudfilename 条目文件）。**DAV `Depth` 不做**：本仓无自研 Depth 解析（由 `x/net/webdav` 库处理），为库写 fuzz 价值低。门禁 R65 断言三者在 `ci.yml` 且在、内部 6 个不得被删 | P3 |
| 4.9 | worktree 堆积 | 51 个 worktree / 2.2 GB；抽样 12 个里 5 个分支未合并 | ✅ **已落地（2026-12，B8）**：**50 → 13 个**，`.worktrees` **2.1 GB → 688 MB**（回收 ~1.4 GB），顺带删 11 个已合并分支。判据见 `docs/dev-tools.md` §四「分支 / 工作区清理流程」 | P3 |

---

## 5. 实施批次（每批独立 PR）

| 批次 | 内容 | 依赖 | 预估 |
| --- | --- | --- | --- |
| **B1** | §1.1 环境变量 + §1.2 Helm 重复键 + §1.3 探针 scheme/`tls.enabled` + 清单里旧 `SPROXY_LOG_LEVEL` 迁移 | — | 1 PR |
| **B2** | §2.1 std log 桥接 + `recoverMiddleware` + `Server.ErrorLog` | 依赖 #1416 的 `internal/logging`（已合并） | 1 PR |
| **B3** | §2.2 per-route 指标 + §2.3 请求日志降噪 + 慢请求阈值配置项 | B2（复用时序/responder） | 1 PR |
| **B4** | §3 死配置：接线或删除（4 项） | — | 1 PR |
| **B5** | §4.6 接入 `iac-lint` + §4.4 容器加固 + §4.5 appVersion 自动化 | B1（探针/资源先正确） | 1 PR |
| **B6** | §4.1 per-package 覆盖率**报告** + §4.2 nightly `-shuffle` + §4.3 `govulncheck` | — | 1 PR |
| **B7** | §4.7 超长函数收敛（可再拆多片）+ §4.8 fuzz 扩展 | — | 2–3 PR |
| **B8** | §4.9 worktree 清理 | ✅ 已落地（2026-12） | 运维动作 |

**顺序理由**：B1 决定「默认部署能不能起来」，必须最先；B2/B3 决定「出问题能不能查」，
是长期成本项；B4 是「文档不说谎」；B5–B8 是持续治理，不阻塞功能开发。

---

## 6. 明确**不做**的事

- **不新增 R 号门禁**（门禁铁律）：本路线图的护栏都用**行为测试**表达（TDD 红灯先写），
  或并入**既有** target（`check-ci` / `fuzz` job）。若某项确实需要新增必检，
  先按铁律走「独立 PR 提供基础能力 → 功能 rebase」流程，并取得人工确认。
- **不改 `Default()` 的特化默认值**（R43 已登记的历史项，如 `tls.enabled=true`）——
  改默认值是破坏性语义变更，与本文目标（部署正确性）无关；本文只保证「探针与配置一致」。
- **不做 StateStore Raft / VPN 真设备 / 重复文件发现路由**等 roadmap 功能项，见 `docs/roadmap.md` §10。

---

## 附录 A：取证命令（可复现）

```bash
# A1 环境变量是否生效（任一键）
go test ./cmd/sproxy/internal/sproxycfg/ -run 'TestEnv' -v

# A2 死配置扫描（外部读取点为 0 即死）
for f in $(grep -rhoE 'yaml:"[a-z0-9_]+"' pkg/server/config/*.go | sed 's/yaml:"//;s/"//'); do :; done
# 逐字段版本见 §3 的方法说明

# A3 panic 是否进日志文件
#   让 handler panic，然后把 std log 与 slog 分别指向两个文件比对

# A4 Helm 渲染重复键
python - <<'PY'
import yaml
class Strict(yaml.SafeLoader): pass
def no_dup(l, n, deep=False):
    m = {}
    for k, v in n.value:
        key = l.construct_object(k, deep=deep)
        assert key not in m, f'duplicate key: {key!r}'
        m[key] = l.construct_object(v, deep=deep)
    return m
Strict.add_constructor(yaml.resolver.BaseResolver.DEFAULT_MAPPING_TAG, no_dup)
yaml.load(open('deploy/sproxy-helm/templates/deployment.yaml').read(), Loader=Strict)
PY

# A5 per-package 覆盖率
go test -count=1 -cover ./pkg/... ./internal/... | grep -oE 'coverage: [0-9.]+%' | sort -t: -k2 -n
```

## 附录 B：与既有门禁的关系

| 既有门禁 | 为什么没拦住本文的缺陷 |
| --- | --- |
| R43 配置默认值安全 | 只查「默认值是否特化」，不查「字段是否被读取」 |
| R55 路由 ↔ 文档 | 只查路径存在性 |
| R57 query 参数 ↔ 读取 | 只查 URL query，不查配置键与部署清单 |
| R58 JSON 字段 ↔ tag | 只查请求/响应体字段 |
| R13 门禁自身可用性 | 只管已存在的门禁；`iac-lint` 从未接入，故不在覆盖面内 |

⇒ 本文的护栏优先级：**行为测试 > 并入既有 target > （人工确认后）新门禁**。

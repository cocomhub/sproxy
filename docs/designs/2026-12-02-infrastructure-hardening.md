# 基础设施加固路线图（2026-12-02）

> 状态：**规划（未实施）**。落地按 §5 的批次推进，每批独立 PR；实施完成一项就把对应小节
> 折叠进权威文档（`docs/config.md` / `docs/deploy.md` / `docs/api.md` / `docs/architecture.md`）
> 并从本文删除，本文只保留未完成项（`sproxy-docs-lifecycle` 纪律）。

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

**方案**（成本低，直接实现，不新增门禁）：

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

**方案**：删掉第 36 行的硬编码块，只保留 `.Values.resources`（`values.yaml` 已有 100m/128Mi 请求与
1/1Gi 限制），并给 `deploy/sproxy-helm/tests/` 加一个**渲染级**用例（`helm template` 不可用时退化为
「strict YAML 解析模板去注释后的产物」）。

**验收**：`deploy/sproxy-helm/tests` 新增用例严格解析 `deployment.yaml` 且断言无重复键。

### 1.3 健康探针用 HTTP 打 HTTPS 端口

**证据**：

- 配置为空 ⇒ `tls.enabled` 默认 **true**（自签证书，`docs/config.md` + `createHTTPServer`）；
- 探针无 `scheme:`（`deployment.yaml:67-81`），compose 直接 `wget http://...`（`docker-compose.yml:31`）；
- 实测：明文 HTTP 打 TLS 口返回 **400** `Client sent an HTTP request to an HTTPS server`。

kube 的 `httpGet` 只认 2xx/3xx ⇒ **liveness 恒失败 ⇒ 容器反复重启**（CrashLoopBackOff）。
与 §1.1 叠加后更糟：本想用 `SPROXY_TLS_ENABLED=false` 绕过，可它不生效。

**方案**：

1. Helm 增加 `.Values.tls.enabled`（默认 `false`，与 `ingress.tls` 解耦），渲染成
   `scheme: {{ if .Values.tls.enabled }}HTTPS{{ else }}HTTP{{ end }}`
   并同时把 `tls.enabled` 写进 ConfigMap 的默认配置（使探针与监听保持一致）；
2. `docker-compose.yml` 的 healthcheck 改为 `wget --no-check-certificate` 或用 `https://` +
   `SPROXY_TLS_ENABLED=false` 显式关闭（二选一，文档写明取舍）；
3. `docs/deploy.md` 增加「探针 scheme 必须与 `tls.enabled` 一致」的硬约束说明。

**验收**：`deploy/sproxy-helm/tests` 断言「探针 scheme 与 `tls.enabled` 渲染值一致」；
compose 用真实镜像跑一次 `healthcheck` 通过（本地 docker 可得时）。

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

**方案**（`internal/logging` 是管线唯一实现，桥接放这里最合适）：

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

**方案**：复用既有分类真源 `internal/archcheck/route_classes.tsv`（R38 已经保证路由分类完备），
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

**方案**：

1. 「请求完成」降为 `Debug`（与服务端 `logging.level: info` 默认配合 = 不落每请求行）；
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

**方案**（每项二选一，**不允许继续留着假装生效**）：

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
| 4.1 | 覆盖率只有全局 70% 门禁 | 全局 79.2% 掩盖了 `pkg/server/enclosure` **25.4%**、`federation` **32.5%**、`pkg/volume/enclosure` 51.4%、`trusted` 60.1%、`capacity` 64.0% | 先**只报告**（CI 输出每包覆盖率表），列出 < 60% 清单逐项补测；**不新增硬门禁**（新增必检需人工确认） | P2 |
| 4.2 | `-shuffle` 全仓未用 | `grep shuffle Makefile .github/workflows/` = 0 | 在 nightly 或 `test-heavy` job 加 `-shuffle=on -count=2` 试探顺序依赖（**不加到必检路径**，避免 flake 阻塞） | P2 |
| 4.3 | 无漏洞扫描 | 无 `govulncheck` / dependency-review；65 个直接依赖（53 非 `golang.org/x/`、非自研） | 新增 `govulncheck` 到 nightly（**不阻塞 PR**，按周报处理） | P2 |
| 4.4 | 容器加固缺失 | `readOnlyRootFilesystem` / `allowPrivilegeEscalation: false` / `cap_drop: [ALL]` / Dockerfile `HEALTHCHECK` 全缺 | Helm 加 `securityContext`（默认收紧，`values.yaml` 可放宽）；Dockerfile 加 `HEALTHCHECK` | P2 |
| 4.5 | Helm `appVersion` 漂移 11 个版本 | `Chart.yaml:9` = `0.15.0`，实际 `v0.26.0`；release-please 未管 Chart（无 `extra-files`） | 用 release-please `extra-files` 自动 bump `Chart.yaml` 的 `version`/`appVersion` | P2 |
| 4.6 | `make iac-lint` 未接入 CI/`check-ci`，且只做 grep | `Makefile:813`；`grep -rn iac-lint .github/workflows/` = 0 | 先把它加进 `check-ci`（**这是启用既有 target，不是新增门禁**），再补 §1.2/§1.3 的渲染级断言 | P2 |
| 4.7 | 超长函数 | `RegisterRoutes` **421 行**（`routes.go:190`）、`setupServerCore` 168 行、`MetricsHandler` 188 行、`createUserVolumeHandler` 183 行 | 按 `setupRouteLogging` 的既有拆分范式继续拆（每片 ≤ 100 行），逐片独立 PR | P3 |
| 4.8 | fuzz 只覆盖内部协议 | 6 个 fuzz 全在 `tunnel/*`、`pathguard`、`client`；外部攻击面 0 | 补 `FuzzS3SignedRequest`（SigV4 header/query 解析）、`FuzzDAVDepth`、`FuzzMultipartBoundary`、`FuzzCloudFilename`；加入既有 `fuzz` job（6 → 10，**job 内追加不算新门禁**） | P3 |
| 4.9 | worktree 堆积 | 51 个 worktree / 2.2 GB；抽样 12 个里 5 个分支未合并 | 逐个核 PR 状态 → 已合并的 `worktree remove` + 删分支；未合并的标注归属人（**需用户确认删除**） | P3 |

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
| **B8** | §4.9 worktree 清理 | 需用户确认 | 运维动作 |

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

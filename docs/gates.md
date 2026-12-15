# 门禁（结构门禁 > 运行时用例）

> 设计依据：`docs/archive/2026-10-19-audit-service.md` §8.2、`docs/archive/2026-10-19-waitq.md` §8.3、
> `docs/archive/2026-10-19-audit-wal-program.md`（R37）。本文件是**索引**：编号 → 断言所在的测试位置；
> 每个门禁的**准确语义**以该测试的文档注释为准（本文件不重复描述，避免两处漂移）。

## 0. 门禁成对原则（2026-12-04 沉淀）

**一份契约需要两条门禁**：一条查「文档 → 代码/前端」，一条查「代码 → 文档」。
单向时一定有一侧会漂移 —— 而且**不报错**：

| 契约 | 正向 | 反向 |
| --- | --- | --- |
| 写面成功语义 | R79（文档的枚举值后端在产出 + 前端在分支） | R81（代码的成功语义常量必须登记） |
| 读面「结果不完整」 | R78（文档的字段后端在产出 + 前端在消费） | R80（代码的 `*_known`/`partial`/`truncated` 必须登记） |
| 能力矩阵 | 模块已登记 + 文件存在 + **关键 API 必须定义** | **公共全局只能有一个定义文件**；视图不得重定义能力全局 |
| 端点文档 | R55（路径存在）/ R57（query 参数被读取）/ R58（JSON 字段存在） | **R82（契约页字段必须出现在端点页）** |

**为什么单向不够**（本仓实例）：
- 只查「文档 → 代码」时，代码新增 `foo_known` 没人知道（R80 一次抓到 3 个）；
- 只查「代码 → 文档」时，文档写了个不存在的方法名可以活很久（`v2pollGate.shouldPollNow()` 实际是
  `shouldPoll`，因为没人照着表调它）。

**判据措辞决定可用性**：规则的表述必须能**区分合法与违规**。例：
「视图不得赋任何全局」会误伤视图实例句柄 `window.v2filesView`；
「视图不得**重定义能力模块已拥有**的全局」才既精确又可执行。

**扫描型门禁必须有合成样本自测**，且解析面要有下限（防「两边都解析出 0 条 ⇒ 恒真」）。

## 1. 运行方式

```bash
# 全部结构门禁（CI 必检路径之一）
go test ./internal/archcheck/

# 单个门禁（例：R37 统一恢复）
go test ./internal/archcheck/ -run TestRecoveryGate_R37 -v
```

### 巡检：哪些门禁缺少自测

「扫描型门禁必须有合成样本自测」是判据，但**不是门禁**（存量 50+ 文件未加，硬性要求会逼出
50+ 条白名单理由）。需要人工巡检时用这条命令：

```bash
grep -L '_SelfTest' internal/archcheck/*_test.go   # 没有任何 _SelfTest 的门禁文件
grep -l  'regexp.MustCompile' internal/archcheck/*_test.go   # 只有这些才「需要」自测
```

判读：**同时出现在两条输出里**的文件 = 用正则扫描但没有自测样本 ⇒ 补自测优先于补功能。

门禁目录扫描口径统一为**根 module**：遍历 `pkg/` `cmd/` `internal/`，下探遇到自带 `go.mod` 的
嵌套 module 即停（`pkg/volume/ext/*` 是独立 module，不在根 module 构建面内）。

## 2. 基线（棘轮）文件

门禁的「当前允许量」登记在 TSV 中；**只减不增**。刷新基线：

```bash
ARCHCHECK_WRITE_BASELINE=1 go test ./internal/archcheck/ -run '<门禁测试名>'
```

刷新前必须确认：新增项是**真实存在**的（而不是把断言放宽）；基线变化要在提交信息里说明原因
（含「为什么不是做假工作」）。历史教训：基线**漏登记**会产生假绿（2026-10-20 刷 R14 时发现 4 个
真实串行 e2e 从未登记）。

| 文件 | 锁定内容 |
| --- | --- |
| `audit_calls.tsv` | R35-a：审计调用点棘轮（唯一提供方 `pkg/audit`，非测试源码调用面白名单） |
| `audit_action_allowlist.tsv` | R39：审计动作常量必须有**可达**的非测试使用点（防「死常量」与「只被无调用方的包装引用」两种假绿；清单**防腐化**，已有可达引用即须删登记） |
| `external_fs_calls.tsv` | R27：外部卷后端 FS（`be.FS()`）直连点棘轮（封印绕过面；只降不升） |
| `openread_notexist.tsv` | OpenRead 的 not-exist 契约调用点登记 |
| `quota_acquire_sites.tsv` | R36-a：配额/容量获取入口棘轮（adapter / probe / pending，只减不增） |
| `quota_capability_wiring.tsv` | 配额能力装配登记（装饰器能力透传） |
| `quota_waitlock.tsv` | R34：配额释放路径必须持 waitMu（丢唤醒唯一结构性闭合） |
| `recovery_handlers.tsv` | R37：统一恢复清单（唯一编排入口 + legacy 棘轮 + 防腐化） |
| `route_classes.tsv` | R38：路由分类表（tunnel / auth / user / reader / public，双向一一对应） |
| `serial_budgets.tsv` | R14/R18：串行测试预算棘轮（新增测试默认 `t.Parallel()`） |
| `set_root_calls.tsv` | R28：`Set.Root(...)` 卷根访问器棘轮（绕过统一存储卷视图；只降不升） |
| `usage_provider_calls.tsv` | 用量出口调用点登记（唯一用量提供方） |
| `waitq_resources.tsv` | R36-c：`waitq.Resource` 适配器登记（资源名/单位/超时/上界/优先级） |

## 3. 编写门禁的纪律（来自多轮评审）

1. **断言对象要与锁定的形态一致**：只锁「方法调用」就不要把定义行/接口声明算进计数
   （R36-a 曾因此让 `pending` 虚高近一倍）。
2. **不得假绿**：每新增/收紧一条门禁，必须做**变异验证** —— 故意违反一次，确认门禁**变红**，
   然后还原（恢复用 `cp` 备份「修复后」版本，不用 `git checkout`，以免连带毁掉无关改动）。
3. **报错信息要区分原因**：「未登记」与「登记在非法位置」是两回事，混在一起的报错会误导修复方向。
4. **清单不得腐化**：登记行必须引用仍然存在的文件/符号；代码搬迁后遗漏更新 ⇒ 门禁要能报出来。
5. **复用同包既有 helper**（`moduleRoot` / `waitqGoFiles` / `readTSVRows`），不要再写第三份目录遍历。
6. **任何接受 `*testing.T` 的 helper 首行必须 `t.Helper()`**（`thelper` linter 强制）。
7. TSV 分隔符统一用 `|`（`\t` 在 heredoc/多层转义里会被写成字面量，导致解析成 1 列）。

## 4. 门禁索引（按**文件声明**：文件头注释中声明的编号）

> 说明：本表由 `internal/archcheck/*_test.go` 的**文件头注释**机械提取（每个文件只取它自己声明的
> 编号，因此不会把跨文件互引的行当成归属）。语义仍以该文件的文档注释为准。

| 门禁测试文件 | 声明编号 | 头部说明（首条注释） |
| --- | --- | --- |
| `audit_api_gate_test.go` | R35 | audit_api_gate_test.go 是门禁 R35-d：`pkg/audit` 只能有**一套**审计 API。 |
| `audit_action_gate_test.go` | R39 | R39：**审计动作常量必须有可达的非测试使用点**（两层判据：符号被引用 + 引用它的函数本身可达）。 |
| `audit_calls_gate_test.go` | R30 · R31 · R34 · R35 | audit_calls_gate_test.go 是门禁 R35-a：审计调用点**棘轮**（只减不增）。 |
| `audit_types_gate_test.go` | R35 | audit_types_gate_test.go 是门禁 R35-c：**审计类型/常量/接口的唯一实现处 = pkg/audit**。 |
| `mutating_route_audit_gate_test.go` | R35-b | R35-b：**变更型路由必须有业务语义审计**（登记表 `mutating_route_audit.tsv` 三条 join：路由↔pattern、动作名真实存在、动作有场景证据；`pending` 受预算棘轮）。 （**2026-11-03 变异验证**：新增一条变更型路由不登记审计 ⇒ 门禁红） |
| `task_lifecycle_gate_test.go` | R43 | R43：**云任务状态机 × 重启恢复覆盖**（写入的状态必须登记；非终态不得 `keep`；`restart` 状态必须出现在 `restart :=` 判定式里）。 |
| `quota_direct_release_gate_test.go` | R44 | R44：**账本原语直调点登记**（`commitUp`/`releaseUp`/`releaseCommittedUp` 不加锁；新增直调点必须写明为何不丢唤醒）。 |
| `audit_mux_parity_gate_test.go` | R42 | R42：**两个 mux（主 / 隧道内层）必须挂同一组审计中间件**（`auditMiddleware` + `auditVolumeMiddleware`），防「隧道/CLI 路径无兜底审计、卷维度恒空」。 |
| `audit_archive_prefix_gate_test.go` | R41 | R41：**审计归档前缀 `audit-archive` 只能出现在归档实现/装配点**（防证据前缀被挂到用户可见面；白名单制）。 |
| `audit_readface_gate_test.go` | R35-e | R35-e：审计**读面**必须双 mux 注册 + 单一裁决点 `auditReadAllowed`（不得读请求参数放宽）+ 单一读管线 `readAuditEvents`。 |
| `capability_parity_gate_test.go` | R21 | capability_parity_gate_test.go 是「透明装饰器必须声明全部可选能力」的门禁（R21）。 |
| `dead_symbols_test.go` | R11 | dead_symbols_test.go 是「**已确认删除的死代码不得复活**」的墓碑门禁（R11）。 |
| `docs_cli_flags_test.go` | R15 | docs_cli_flags_test.go 是「sclient 全局选项文档不漂移」的门禁（R15）。 |
| `docs_rules_test.go` | R9 | docs_rules_test.go 是「**协作与实施规则文档不得腐烂**」的门禁（R9）。 |
| `duplication_test.go` | R1 · R5 | duplication_test.go 是**重复实现门禁**：把「共享辅助必须走单一事实源」从文档约定变成 |
| `external_fs_gate_test.go` | R27 | external_fs_gate_test.go 是「外部卷后端 FS 直连点」门禁（R27）。 （**2026-11-03 变异验证**：在未登记文件加一行对应调用 ⇒ 门禁红，扫描面可信） |
| `flock_gate_test.go` | R19 · R23 | flock_gate_test.go 是「直接 flock 调用不得用于代码」的门禁（R23）。 |
| `gate_wiring_test.go` | R13 | gate_wiring_test.go 是「**门禁自身可用性**」的守卫（R13）。 |
| `http_transport_gate_test.go` | R19 · R20 | http_transport_gate_test.go 是「裸 http.Transport 构造不得用于代码」的门禁（R19） |
| `inner_escape_gate_test.go` | R22 | inner_escape_gate_test.go 是「`Inner()` 逃生口仅限能力探测/装配层」的门禁（R22，第 7 轮 |
| `ledger_mutation_gate_test.go` | R32 | ledger_mutation_gate_test.go 是「**账本变更必须全在唯一临界区**」门禁（R32）。 |
| `notest_gate_test.go` | R17 | notest_gate_test.go 是「**`make notest` 门禁自身可用性**」的守卫（R17）。 |
| `quota_capability_wiring_gate_test.go` | R31 | quota_capability_wiring_gate_test.go 是「**决策驱动的配额能力必须有生产接线**」门禁（R31）。 |
| `quota_waitlock_gate_test.go` | R31 · R32 · R33 · R34 | quota_waitlock_gate_test.go 是**门禁 R34**：释放/放宽可用额度的公开入口必须在根等待锁 |
| `recover_ordering_gate_test.go` | R33 | recover_ordering_gate_test.go 是「**恢复必须先完成 map 写入、之后才启动 goroutine**」门禁（R33）。 |
| `recovery_gate_test.go` | R37 | recovery_gate_test.go 是门禁 **R37**（设计 docs/archive/2026-10-19-audit-service.md §8.2 + |
| `release_policy_test.go` | R12 | release_policy_test.go 是「**CHANGELOG 单一事实源不得被回退成手工维护**」的门禁（R12）。 |
| `repo_hygiene_test.go` | R16 | repo_hygiene_test.go 是「开源仓库卫生文档」门禁（R16）。 |
| `repo_walk_test.go` | R11 · R14 · R18 | repo_walk_test.go 是「全仓源码遍历类门禁」**共用的目录排除口径**（单一事实源）。 |
| `route_classification_gate_test.go` | R38 | route_classification_gate_test.go 是门禁 **R38**：**路由分类表 + deny-by-default**。扫描面含**四类**：① `xxxMux.HandleFunc("METHOD /path", ...)`；② `xxxMux.Handle("METHOD /path", ...)` 与仅路径挂载 `xxxMux.Handle("/prefix/", ...)`（此前只扫 HandleFunc ⇒ 12 处带包装的注册对门禁隐形，含 /metrics、pprof、DAV、凭据登录面）；③ **数据化路由表**（子包 `pkg/server/*/routes.go` 与装配层 `pkg/server/routes_files.go` 的 `RoutePrefix` + `router.Route` 字面量表，由 `router.Register` 双 mux 注册；空前缀 = 根组，Path 自带绝对路径）；④ **插件登录面路由**（`pkg/authn/ext/*` 的 `ExternalAuthRoute{Method, Pattern}` 字面量 + 同文件常量解析，对应装配层的 `for _, extRoute := range h.externalAuthRoutes` 动态循环——此前该循环的 pattern 是变量，对门禁完全隐形）。**分类双向锁**：数据表声明的 class 必须与 `route_classes.tsv` 逐条相等（实测变异：只改表内分类、不动 TSV ⇒ 红；只删扫描面登记 ⇒ 红）。| |
| `handlers_deps_gate_test.go` | R7 | R7：**Handlers 必须是分域依赖的组合**（直接字段数 ≤ 12、每个字段为嵌入的 `*Deps`；新依赖加到 deps.go 分组，禁止 god object 回归）。 |
| `server_scope_gate_test.go` | R6 | R6：**server 作用域子包不得导入装配根**（`pkg/server/**` → `pkg/server` 禁止；且每个子包必须在 Levels 登记，否则对 R1 隐形）。 |
| `set_root_accessor_gate_test.go` | R26 · R27 · R28 | set_root_accessor_gate_test.go 是「`Set.Root(...)` 卷根访问器」棘轮门禁（R28）。 |
| `state_store_gate_test.go` | R19 · R21 | state_store_gate_test.go 是「状态落盘必须走 StateStore 抽象」的门禁（R21）。 |
| `storage_volume_wrap_gate_test.go` | R26 · R27 · R28 · R29 | storage_volume_wrap_gate_test.go 是「整卷容量包装唯一入口」门禁（R29）。 |
| `submodule_test.go` | R1 · R2 · R4 | submodule_test.go 把 R2（子包可见性）与 R4（领域包不得导入装配层）扩展到**子 module**， |
| `sync_cond_gate_test.go` | R36 | sync_cond_gate_test.go 是门禁 **R36-b**：非测试源码**不得**再出现 `sync.Cond` |
| `test_parallel_gate_test.go` | R18 | 门禁 R18「测试并发注册」——用户明示 2026-09-16： |
| `test_sleep_ratchet_test.go` | R14 | test_sleep_ratchet_test.go 是「测试内固定等待只减不增」的**棘轮门禁**（R14）。 |
| `upload_side_effect_test.go` | R8 | upload_side_effect_test.go 是「**上传成功的副作用必须单一实现**」的门禁（R8，P2-d 配套）。 |
| `tempdir_gate_test.go` | R53 | 测试临时目录门禁（2026-10-31）：`*_test.go` 不得裸调 `os.MkdirTemp`/`ioutil.TempDir`，必须用 `testutil.MkdirTemp`（测试内重试 + 进程级兜底）或 `t.TempDir()`。背景：%TEMP% 累积 1,910 个本仓测试目录（Windows 上 `RemoveAll` 因句柄未释放静默失败 + 显式 TempDir 无人清理）。 （**2026-11-03 变异验证**：测试里用裸 `os.MkdirTemp` ⇒ 门禁红） |
| `json_response_gate_test.go` | R54 | JSON 响应写出**单一实现**（2026-11-01 棘轮 → 2026-11-02 **硬禁止**）：非测试源码中出现「裸 JSON 响应写」（`json.NewEncoder(w)`；同行 `w.Header().Set(` + `"application/json"`/`contentTypeJSON`）即红。背景：曾有 **5 份**等价实现（装配根 `sendJSONResponse` 328 处、`pkg/files.Service.sendJSON` 146 处、`ratelimit` 429 回包、`cloudtasks.writeJSON`、`remotefs` 两个 helper）+ 41 处裸写；现全部收敛到 `internal/httpjson`（`Send`/`SendOpt`/`SendErr`/`SendError`/`WriteBody`），基线表已删除。豁免 `internal/httpjson/`（实现本体）、`pkg/testutil/`（外部服务替身）、`cmd/`（CLI stdout，`w` 是 io.Writer）。 （**2026-11-03 变异验证**：非测试源码里 `json.NewEncoder(w)` 裸写 ⇒ 门禁红） |
| `docs_api_gate_test.go` | R55 | API 文档与路由表一致（2026-11-02，终态适配 2026-11-03）：`docs/api.md` 的 `### METHOD /path` 标题集合必须与 `route_classes.tsv` 的路径集合对齐；未文档化的必须逐条登记在 `docs_api_undocumented.tsv`（**驱动清单**，格式 `<路径>TAB# <理由/分组>`，集合精确相等——补文档后必须删行，新增未文档化必须登记并写理由）；**全部文档化后该文件可删除**（缺失 = 空清单，合法终态）；文档里出现过期路径即红。**防假绿护栏**：两侧解析结果各需 ≥ 100 条（解析器或输入文件失效 ⇒ 两侧都空 ⇒ 判据恒真，必须显式拦住）。背景：文档漂移不会让任何测试变红，实测 122 条路由只覆盖 64 条。 |
| `test_count_ratchet_test.go` | R50 | 测试函数总数棘轮（2026-10-30）：全仓 `func Test*` 总数不得低于 `test_count_baseline.tsv` 基线（只增不减）。背景：#927 搬运时一个测试被静默删除（−1），无门禁发现；有意删除测试须同步下调基线并说明理由。 |
| `test_doc_comment_gate_test.go` | R49 | 测试文档注释悬空门禁（2026-10-30）：`pkg/server` 下 `// TestXxx` 文档注释若指向全仓不存在的测试函数即红。与 R50 互补（R49 抓「注释残留」，R50 抓「连注释一起删」）。 |
| `usage_provider_gate_test.go` | R30 | usage_provider_gate_test.go 是「卷用量查询**单一查询面**」门禁（R30，2026-10-17）。 |
| `user_io_gate_test.go` | R25 | user_io_gate_test.go 是「用户内容读写必须经用户可见入口」的门禁（R25，第 5 轮对抗评审 （**2026-11-03 变异验证**：在未登记文件加一行对应调用 ⇒ 门禁红，扫描面可信） |
| `volume_backend_registration_order_gate_test.go` | R45 | 门禁 **R45**：外部卷后端**类型注册**必须早于 `assembleVolumes`（`setupServerCore` 内 `registerVolumeBackendTypes()` 先于 `server.RegisterRoutes(`），且 `setupSyncVolumeBackends` 不得再回退注册类型。背景（用户实测 2026-10-21）：baidupcs/webdav/sftp/ftp/s3 的类型此前在 RegisterRoutes **之后**注册 ⇒ config 静态声明 `type: baidupcs` 等外部卷在装配期报「未注册后端」并启动失败（只能运行期建卷绕过）。 |
| `volume_root_bypass_gate_test.go` | R26 | volume_root_bypass_gate_test.go 是「**卷根直连适配器**」门禁（R26；仓库的 R 号按设计文档 （**2026-11-03 变异验证**：在未登记文件加一行对应调用 ⇒ 门禁红，扫描面可信） |
| `waitq_gates_test.go` | R36 | waitq_gates_test.go 汇总 W1 收敛的两条门禁（设计 docs/archive/2026-10-19-waitq.md §8.3）： |
| `web_assets_test.go` | R10 | web_assets_test.go 是「**Web 前端每个 JS 文件都必须被自动化测试覆盖**」的门禁（R10）。 |
| `http_client_ratchet_test.go` | R57 | 裸 HTTP 客户端/传输构造点棘轮（2026-11-08）：生产代码（`pkg`/`cmd`/`internal`，排除 `_test.go` 与**已写明理由**的豁免目录 `pkg/httpc`〔基座本体〕、`pkg/netutil`〔Transport 唯一构造点〕、`pkg/testutil`〔测试辅助〕、`tools/`）中 `&http.Client{` / `&http.Transport{` / `http.DefaultTransport` 逐文件计数**只减不增**（基线 `internal/archcheck/http_client_budgets.tsv`）；新增文件出现构造点即红。背景：裸构造曾达 89 处（含测试），超时字段 90 处各写一遍、指数退避 ≥5 处、裸 worker 池 10 处 —— 没有任何一处能统一回答「这个请求会不会卡、能不能取消」（baidupcs 上传卡 ~90s 且不可取消，正是该病根的第三方库版本）。新代码请用 `pkg/httpc.New`（默认 Transport = `netutil.IsolatedTransport()`）+ `pkg/pipe` 编排。 （**2026-11-08 变异验证**：新增文件出现构造点 ⇒ 红；既有文件 +1 ⇒ 红） |
| `httpc_pool_close_gate_test.go` | R58 | **关闭空闲连接必须是自有连接池**（2026-11-08）：文件含 `CloseIdleConnections(` 且含 httpc 客户端构造（`httpc.New`/`NewHTTPClient`）时，必须显式 `Isolated: true` 或自备 `Transport:`。背景：`pkg/httpc` 默认池由"独立"改为**进程级共享**后，若干原本依赖隔离、且会 `defer CloseIdleConnections()` 的调用点（client SDK / tunnel / cmd）退化为"关闭共享池"⇒ 会打断全进程在途请求（硬规则 17 的原始事故），且注释仍写着"隔离"（注释与行为矛盾）。**变异验证**：删掉某调用点的 `Isolated: true` ⇒ 门禁红。 |
| `encrypted_storage_interop_test.go`（位于 `pkg/sync`，**非 archcheck**：这条是行为锁） | R59 | **分块加密帧格式跨实现互通**（2026-11-08）：`pkg/sync.EncryptedFS` 与 `pkg/storage.EncryptedRoot` 同用魔数 `SPROXY-FS-ENC-v1`⇒**同一密钥域**，任一侧写出的密文另一侧必须能解（否则「加密卷换一层包装就打不开」）。锁定方式是**真实加解密双向互解**（行为锁），不是源码文本比对——帧格式的重复实现已收敛到 `pkg/cipherstream`（唯一实现），因此旧编号 R57 的「跨 module 源码逐字一致」门禁已**废弃**（那是重复的症状）。**变异**：任一侧改帧布局/魔数/块大小 ⇒ 该用例红。 |
| `alias_ratchet_test.go` | R51 | 迁移期别名文件 `pkg/server/*_alias.go` **只减不增**（文件数 + 行数双层棘轮）；清理别名后必须同步下调基线，锁定收益。 |
| `arch_test.go` | R1 · R2 · R3 · R4 | 分层与作用域的基础门禁：R1 已登记包不得导入更高层级的包；R2 子包只允许父域子树与装配层导入；R3 全仓遍历三条规则的空断言防护（实测包数 > 0）；R4 `pkg/**` 非 `pkg/server/**` 不得导入装配层。 |
| `build_flags_alignment_test.go` | — | GoReleaser 发布产物与 `make build` 的构建标志一致（仅允许 `-w -s` strip 差异），防「本地能跑、发布二进制行为不同」。 |
| `chunked_persist_serialization_test.go` | — | 分块会话的**持久化入口必须全部经会话内嵌串行锁**（并发乱序缺陷的测试是概率性的，故用源码门禁兜底）。 |
| `cloud_stop_signal_order_gate_test.go` | R48 | 云任务「停止信号必须在配额释放之后」：`waitTaskStopped` 返回 ⇒ 配额已归零（变异：把 signal 提前即红）。 |
| `cloud_wait_event_gate_test.go` | R14 配套 | 云任务等待必须**事件化**（禁「循环 + sleep 轮询」）；与 R14 测试睡眠棘轮互补。 |
| `config_defaults_gate_test.go` | R43 | 配置默认值安全：bool 默认必须 false、string 默认必须空（AGENTS.md 7c），防「默认开启」语义混淆。 |
| `delete_invalidation_gate_test.go` | R39 | 持有派生缓存的卷实现，其**删除/移动路径必须失效该缓存**。 |
| `deps_field_cap_test.go` | R52 | `pkg/server/<cap>` 切片的 `Deps` 字段数上限（默认 12）：字段数即切片的入边宽度，增长必须收敛为既有接口方法。 |
| `fs_derived_state_gate_test.go` | R42 | FS 实现必须自述派生状态（供卷状态缓存判定是否可复用），防新增 FS 静默绕过缓存语义。 |
| `index_single_write_gate_test.go` | R47 | 派生状态**单一写入口**：业务写路径不得直接写索引（只允许写内核/事件驱动），附允许清单。 （**2026-11-03 变异验证**：`write_ops.go` 里直写索引 ⇒ 门禁红） |
| `legacy_state_usage_gate_test.go` | R46 | 「旧派生状态实现」使用点棘轮（只减不增），锁定向 Root 事件收敛的收益。 |
| `list_cache_gate_test.go` | R40 | list 级缓存**唯一提供方**（`pkg/volumestate`），禁止各卷各自造缓存。 |
| `list_source_gate_test.go` | R41 | list/search 数据源收口（影子台账阶段）：两段式断言，确保数据源不回流到旧的逐卷扫描。 |
| `makefile_bench_deps_test.go` | — | 任何会编译/类型检查根 module 的 Makefile 入口必须依赖 `prepare`（否则 benchmark 在缺前置时表面超时、真实根因是缺目标）。 |
| `makefile_bench_timeout_test.go` | — | benchmark 入口必须设置**包级** `-timeout`（单个 op 卡死不返回时的兜底）。 |
| `makefile_bench_watchdog_test.go` | — | `make bench` 必须经**进程外**停滞看门狗（`tools/benchwatch`），超时给出诊断而非静默挂起。 |
| `makefile_target_dup_test.go` | — | Makefile 同一目标不得定义两次（只带先决条件的重复规则会被 make 静默合并）。 |
| `openread_notexist_gate_test.go` | — | 每个 `OpenRead` 实现都必须**显式声明 not-exist 语义**（返回 `fs.ErrNotExist` 还是包装错误），防新增后端静默改变调用方分支。 |
| `release_title_pattern_test.go` | — | 发布相关标题/标签格式断言（与 release-please 配置一致性配套）。 |
| `root_mutation_gate_test.go` | R45 | `storage.Root` 结构性变异必须发事件（机制完整性在编译期之外的第二道保险）。 |
| `volume_state_gate_test.go` | R44 | 卷状态缓存**唯一装配点**（R29 同形教训：横切关注点不能变成 N 个调用点各自的义务）。 |
| `xfer_send_atomicity_test.go` | — | 传输层 `Send` 必须经 `iostream.WriteFull` 写足（防半帧），新增传输实现绕过即红。 |
| `gate_index_gate_test.go` | R56 | `docs/gates.md` 索引必须覆盖全部门禁文件（`internal/archcheck/*_test.go`，除公共辅助 `arch_test.go`）；扫描面下限 60 防假绿。手工回填过的索引没有机制约束必然腐化（与 R55 同模式），本门禁把「加门禁必须登记索引」变成判据。 |
| `docs_query_param_gate_test.go` | R57 | **文档声明的 query 参数必须真的被读取**（2026-11-25）：`docs/api.md` 里出现的 `?k=`/`&k=` 参数名必须能在非测试 Go 源码中匹配到读取形态（`Query().Get` / `FormValue` / `PathValue` / `q.Get` 等），否则红；正当例外登记在 `docs_query_params.tsv`（`<参数名>TAB<说明>`，已可匹配的条目必须删除，清单只减不增）；两侧下限护栏（文档 ≥30 参数 / 源码 ≥50 读取点）防解析器失效假绿。背景（实测三处同型缺陷）：分享 `password?` 从未实现、分享 `?transform=&watermark=` 被完全忽略、v2 传 `ttl: 7` 被后端按 duration 拒——R55 只看「文档路径是否存在于路由表」，参数是否被读取完全没有护栏。 |
| `docs_json_field_gate_test.go` | R58 | **文档 JSON 示例里的字段名必须真的存在于源码**（2026-11-26）：`docs/api.md` 里每个 ```json 代码块的键名必须能在非测试 Go 源码匹配到 `json:"k"` tag 或字符串字面量 `"k"`；正当例外登记 `docs_json_fields.tsv`（`<字段名>TAB<说明>`，只减不增）；两侧下限（文档 ≥80 字段 / 源码 ≥300 tag）防解析器失效假绿。背景：R55 只看路径、R57 只看 query 参数，**请求/响应体字段没有护栏** —— `POST /api/shares` 的 `password` 字段就是「文档有、结构体无」（JSON 解码静默忽略，功能不生效也不报错）。 |
| `test_resource_release_gate_test.go` | R60 | **测试夹具创建的系统资源必须显式释放**（2026-11-27）：`*_test.go` 里每个 `storage.OpenRoot(` / `storage.OpenTenant(` / `checksum.NewChecksumStore(` / `registry.NewSet(` / **`storage.NewTenantCache(`** 调用点，其后 10 行内必须出现 `Close()` 或 `t.Cleanup(`（关闭归属可追溯），否则红；正当例外登记 `test_resource_exceptions.tsv`（`<rel>:<代码行文本>TAB<理由>`，只减不增；**按键为代码行文本而非行号**——行号会随编辑漂移，实测加 2 行注释就让 3 条例外失配）；两侧下限护栏（测试文件 ≥1650 / 调用点 ≥255）防扫描面被改窄或正则失效假绿。背景（两轮 CI `Test(windows)` 实测）：`os.Root` 持目录 fd 且**无 finalizer**、`ChecksumStore` 带 debounce 落盘协程 —— 不关会让 `t.TempDir()` 的 `RemoveAll` 分别报 `being used by another process` 与 `The directory is not empty`。|
| `backend_capability_forward_test.go` | R61 | **后端可选能力必须被容量包装器转发**（2026-11-27）：扫 `pkg/volume/registry` 源码里所有「有效方法行恰好一行」的接口，每个都必须在 `pkg/volume/capacity.Backend` 上有**同名转发方法**（或列入 `notForwarded` 并写明理由——`SchemaProvider` 由 registry 构造新实例读取、`SettingsStore`/`VolumeCounter` 是存储/配额侧接口）。背景：同类错误已犯 **3 次**（#1320 Settings 三能力、#1325 SettingsReloader、#1333 IndexRefresher）——装配层只拿得到包装器，漏转发 ⇒ 新能力在生产路径**静默不可达**（不报错、不红、测试全绿），无法从行为侧发现，必须机械化。机械发现而非人工清单：新增能力接口若不归类即红；两侧护栏（发现数 ≥11、实际校验数 = 发现数−跳过数）防扫描面改窄与判定空转——本门禁第一版就因二次查找返回空而**空转**（护栏当场拦下）。|
| `cloud_task_snapshot_gate_test.go` | R62 | **云任务快照必须深拷贝**（2026-11-27）：`pkg/cloud` 里凡返回值含 `*CloudTask` 的函数，函数体不得用 `x := *y` 浅拷贝返回（`deepCopyTask`/`snapshotTask` 自身除外）；必须经 `deepCopyTask`。判据**锚在返回值类型**上而非「所有 `c := *t`」——值拷贝本身合法（如 `cloneTransferSpec` 拷贝的 `TransferSpec` 顶层无指针）。背景：同类缺陷已犯两次（#1327/#1329 改了 SnapshotTask/SnapshotTasks 却漏 `ListTasks`；本轮又在 `findByURL` 发现同样问题，而它的快照被 `CreateTask` **直接返回给调用方**）。`CloudTask` 含**被原地改写**的切片/指针（`Chunks` 底层数组、`*Diagnostics`、`Progress`、`MetaExtra`）⇒ 值拷贝 + 返回指针 = 共享可变状态⇒ 快照逃逸后必竞态；这类缺陷**不会红**（无内容断言能发现，-race 也只在特定逃逸形态命中），只能机械化。双侧护栏（源码文件 ≥10 / 判定函数 ≥6 / 深拷贝点 ≥3）。|
| `task_snapshot_shared_gate_test.go` | R62-b | **含可变引用字段的任务快照必须深拷贝（泛化）**（2026-11-27）：覆盖 `pkg/cloud` + `pkg/syncmgr`：返回值含指针型结构的函数，函数体不得「只值拷贝 `x := *y` 后 return `&x`」——必须调本包 `deepCopy*`/`snapshot*`/`clone*` 助手，或有**字段级**容器复制（`X.Field = append([]T(nil), ...)`）。构造函数（`New*`）与深拷贝助手自身豁免。背景：R62 只覆盖 `*CloudTask`，同族缺陷在 `pkg/syncmgr` 复现（`CreateTask` 去重复用把 `&c` 直接返回给调用方，而 `SyncTask.Results` 会被 `backfillRetryResults` 在写锁内原地改写；`Carriers` map 执行结束回填）。**判据必须精确到字段级**：首版把任意 `append/copy` 当深拷贝信号 ⇒ 变异（改回浅拷贝）**漏报不红**（大函数里随便一个 append 就放行），改为「LHS 是 X.Field + RHS 是容器复制」后才命中。双侧护栏（源码文件 ≥20 / 判定函数 ≥10 / 通过数 ≥8）。|
| `race_aware_window_ratchet_test.go` | R63 | **测试等待窗口必须 race 感知**（2026-11-30，棘轮）：全仓 `*_test.go` 里「硬编码等待窗口」——`testutil.WaitFor(t, 30*time.Second, …)` / `WaitForBool(5*time.Second, …)` 的时长实参、以及 `<-time.After(2 * time.Second)` 形式的超时分支（**不含 `time.Sleep`**，那由 R14 管）——计数不得超过预算（当前 439，只减不增）。正确形态：`testutil.ScaleTimeout(<原时长>)`（`//go:build race` 为真时 ×4，否则原样返回）；或集中常量；确实不该放大时**行尾**写 `// sproxy:race-window: <理由>`（如短轮询间隔，放大只会拖慢）。背景（同类已 3 次）：`-race` + 全包并行把「慢」报成「泄漏/超时」——`pkg/cloud` 4.1s 的用例实测 28–39s、`pkg/volume/cache` 读延迟峰值 30ms→270ms、secretdata 同类窗口偶发。**判据粒度教训**：扫描面探针必须同时卡**字节数**与**文件数** —— 实测只加一个 skip 前缀就能把 1760 个文件砍到 101 个而字节数仍过线（首版只有字节数下限 ⇒ 探针失效）。|
| `rel_derived_gate_test.go` | R65 | **「按 rel 派生的存储路径」必须登记完整生命周期语义**（deny-by-default，2026-12）：`pkg/files` 里有一批**不在 `user/` 桶内**、按 user rel 派生存储位置的衍生数据（meta sidecar / 用户标签 / 版本目录），rename/delete/copy 都必须显式处理，否则改名丢数据或删除留孤儿 —— 实测三例：版本未迁移致改名后查不到历史版本（#1485）、标签 `meta/tags/<sha256(rel)>.json` 未迁移致标签丢失（#1489）、硬删不清理标签致永久孤儿。**判据**：① 扫描 `pkg/files/**` 中「参数含 rel、返回 string、名字以 Rel/Path 结尾」的函数，未在 `rel_derived_stores.tsv` 登记即红；② 登记项的迁移函数必须真实存在于非测试源码；③ 登记项对应候选必须仍存在（防陈旧登记）；④ **delete/copy 语义必须显式声明**（枚举，衍生数据不得填 NA —— 强迫三种操作一起想清）；⑤ 扫描面下限 4 个候选。**清单与语义见 `docs/derived-data.md`**。**变异**：新增未登记 `fooStoreRel` ⇒ 红；迁移函数名写错 ⇒ 红；delete 列填 NA ⇒ 红；少一列 ⇒ 红。 |
| `keyspace_capability_gate_test.go` | R66 | **键空间映射装饰器的「携带 key 的能力」必须做 key 映射**（2026-12-02，实测 254 条 `blob_pending_verify` 一个多月永不收敛）：`PrefixFS`/`ownerFS` 的键语义是**视图键**（底层看到 `<prefix><视图键>`），`OpenRead`/`Stat` 都走 `Key()`，但 `VerifyMany` `RapidRefresh` `Trace` `Explain` `TraceTree` 曾**裸透传** ⇒ 底层按缺 prefix 的 key 查 ⇒ 全部 not found ⇒ 上层读成「对象不可见」⇒ `ErrStillInvisible` 只退避不计失败 ⇒ `attempts` 永远停在 2。连带后果：`sclient volume trace` 显示的容器链是错的（真实 8 层只显示 2 层），把排查引向「索引与云端不一致」的错误方向。**判据**：① 登记文件（`prefixfs.go`/`ownerfs.go`）的每个携带 key 的能力方法必须真实存在；② 方法体内必须出现 `Key(`/`.key(`，或在例外表 `keyspace_capability_raw.tsv` 登记理由；③ 例外项不得陈旧（方法须仍存在）；④ 扫描面下限 2 文件 × 6 方法。**例外（已论证）**：`CleanupStaleDirMeta` 的 `container` 是物理容器路径（领域层取自 `dirSeg`，已用该坐标系调底层）⇒ 原样透传。**变异验证 4/4 命中**（裸透传 / 删例外登记 / 陈旧登记 / 扫描面改窄）。 |
| `write_verify_gate_selftest_test.go` | R67（自测） | **门禁 R67 自身的识别能力自测**（2026-12-03）：用**合成样本**锁定① 写入调用正则能认出 `sink/Sink/route.Sink.WriteFile` 与 `sp.WriteFromStagedPath`，且不误报 `os.Create`/`root.WriteFile`/`sink.Stat`；② 校验调用正则**同时**认出 `verifyWrittenTarget(` 与 `verifyWrittenTargetBySink(`。**动机**：写入点改用 by-sink 入口后，R67 只认直接入口 ⇒ 把两处已校验写入点误报为「没有写后校验」，白跑一轮 CI（同类教训：R66 函数名正则只认 ASCII ⇒ 整段测试不被扫描）。**变异验证 2/2 命中**（正则退回单入口 / 去掉 `sp.` 形态）。 |
| `write_verify_gate_test.go` | R67 | **「向目标卷写入」的每个调用点都必须有写后校验**（2026-12-03，用户要求「保证写文件收敛，都一定有检查流程」）：审计发现页面上传的校验链在**外部卷**处断开——`writeTargetExternalSettle`（单次上传）只比**源流哈希**、`attemptExternalTransfer`（分块上传）只比**大小**、`writeExternalSettle`（`/upload` 到外部卷）也只比源哈希 ⇒ 目标静默损坏不可见。**判据**：扫描 `pkg/files/**`（非测试）里 `sink|Sink|sp` 的 `WriteFile`/`WriteFromStagedPath` 调用点，所属函数体内必须出现 `verifyWrittenTarget(`，或在 `write_verify_exceptions.tsv` 登记理由（例外仅限「非用户内容最终落点」或「校验在下游/调用方更强判据」）；例外不得陈旧；扫描面下限 4 处。**变异验证 3/3 命中**（去掉某处校验 / 删例外登记 / 陈旧例外）。 |
| `e2e_skip_gate_test.go` | R64 | **e2e 不得静默跳过**（2026-12-01，实测两次假全绿）：`web/e2e/*.go` 除 `ui_e2e_test.go` 的 `pageFixture`（浏览器缺失且需 `SPROXY_E2E_ALLOW_SKIP=1` 显式 opt-in）外**不允许**出现 `t.Skip`/`t.Skipf`。**动机（两条真实事故）**：① `pageFixture` 曾用 `t.Skipf("browser launch failed")`—— 依赖升级后本机缺对应 chromium 版本，整套 UI e2e 静默跳过（实测 **28 SKIP / 0 断言**），而 `go test` 仍输出 `ok`；② `TestIssuesTab_ScanRequest` 曾用 `t.Skip("按钮未渲染")` 兜过 —— 实测**每跑必 SKIP**（默认装配无 IssueCenter，面板只有一行 `503 待处理事项未装配`），该用例长期空跑。**判据**：纯注释行不计；扫描面下限 15 个测试文件（防改窄）。|
| `ignored_error_gate_test.go` | R68 | **高危错误丢弃必须写明理由**（**四类**：写文件/原子替换/刷盘 + **`WalkDir`**）（2026-12-01 后端错误审计，用户要求「分析并优化处理所有」）。扫描 `_ = f()` 共 **750 处无理由**，逐项分类后发现绝大多数是清理类 best-effort（合理但没写理由），**少数是真缺陷**：`pkg/volume/ext/baidupcs/download.go` 在 `rename(.part→最终)` 前 `_ = writer.Sync()` —— 刷盘失败被忽略 ⇒ 崩溃/掉电后内容缺失而上层已当下载成功（已修为上抛 + 单测 `TestSyncBeforeFinalize`）。**判据（只管高危三类）**：`_ = os.WriteFile(...)` / `_ = os.Rename(...)` / `_ = x.Sync()` 必须**同行**带 `//` 理由；基线 **0**（只减不增）；扫描面下限 400 个 `.go` 文件（防过滤被改窄后恒绿）。**变异 2/2 命中**（新增无理由 Sync / 删掉已有理由）。　**第四类 `_ = WalkDir(...)`（2026-12-04）**：walk 返回 error = **没读完**，丢掉即把部分结果当全部（实测缺陷：`GET /api/trash` 某卷遍历失败时静默少给条目）。允许忽略但须同行写「为什么部分结果可接受」。 |
| `capability_index_gate_test.go` | R67 | **能力矩阵必须实时准确（不得过时）**（2026-12-03，用户明示「后端能力矩阵也要有并且基础能力要实时更新，有变化必须立刻写入，避免过时」）。实测事故：`AGENTS.md` 能力矩阵漏登记 **13 个带 `Assert*` 查询助手的能力接口**（`BatchVerifier`/`RapidRefresher`/`ChecksumProvider`/`ContentLocator`/`DirMetaCleaner`/`MD5Lister`/`MetaAuditor`/`MetaPrewarmer`/`NameLister`/`OrphanAuditor`/`ReconcileCapable`/`SourceStatter`/`StagingQuotaSettable`）——表里没有 ⇒ 下一个人查表查不到 ⇒ **必然重复实现**（前端已因此出过事故：自造 `gen/nextGen/isCurrent` 而无视既有的 `latest.js`）。**判据（双向）**：① 每个「带 `func Assert<Name>(` 查询助手的能力接口」都必须作为词元出现在 AGENTS.md 能力矩阵段；② 矩阵里登记为 `pkg/**`/`internal/**`/`cmd/**` 的**具体 `.go` 文件**必须真实存在（防表漂移）；③ 扫描面下限 `capIndexMinCaps=15`（防扫描被改窄后恒绿）。**语义纪律**：能力语义/契约变化必须同步更新矩阵的「约定 / 用法」列——过时比缺失更危险。**变异 2/2 命中**（删 `BatchVerifier` 表项 / 登记 `pkg/sync/gone.go`）。**说明**：判据用「`Assert*` 助手」作为能力标识（本仓可选能力接口一律配之）；普通领域接口不在范围。 |
| `error_semantics_doc_gate_test.go` | R74 | **引用了代码位置的权威文档不得漂移**（2026-12-04）。`docs/error-semantics.md` 用 11 个代码路径 + 3 个用例名作为判据出处；改文件名/拆文件/用例改名后文档会把人带到空处，而手工复查不可靠。判据：文档里反引号引用的 `pkg|internal|cmd|web/*.{go,js}` **必须存在**、`TestXxx` **必须在全仓有 `func TestXxx(`**、文档**必须在 `docs/README.md` 索引里**；扫描面下限 200 个用例。新增「引用代码位置」的权威文档时加进 `docDriftDocs`。含**自测**（合成样本）。 |
| `sentinel_compare_gate_test.go` | R73 | **哨兵错误不得用 `==` / `!=` 判定**（2026-12-04 审计）。`pkg/server/ai_insight_handler.go` 曾写 `err == ErrNotTextFile`：生产者当时返回裸哨兵所以能跑，但只要中间加一层 `%w` 就**静默失效**（400→500），且无编译错误、无测试红。判据：`pkg/`+`internal/`+`cmd/` 非测试源码里 `== / != ErrX` 必须走 `errors.Is`；例外 = 标准库「直接返回值」（`io.EOF`/`io.ErrUnexpectedEOF`/`http.ErrServerClosed`/`sql.ErrNoRows`/`http.ErrAbortHandler`）或 `Is(target)` 实现（行尾 `sproxy:err-eq-ok <理由>`）；`ErrClass*` 是字符串常量不算。含**自测**（合成样本 + 统一判定入口 `isSentinelCompare`）。 |
| `error_text_decision_gate_test.go` | R72 | **禁止用错误文案做判定**（2026-12-03 部署实测）。`CancelTask` / `groupErrorStatus` / `sendBackupFSError` / sclient 的「纯 ECDH 告警」曾用 `strings.Contains(err.Error(), "…")` 决定 4xx/5xx 与致命与否 —— 文案本地化后**状态码静默退化**，测试红在与文案无关的地方。判据：`pkg/`+`internal/`+`cmd/` 非测试源码里 `strings.Contains/HasPrefix/HasSuffix(<x>.Error(), …)` 只允许出现在有 `sproxy:errtext-ok <理由>` 标记的行（或紧邻上一行），或白名单文件（上游 BaiduPCS-Go / pikpak API / SFTP 无类型化错误）。正确姿势：哨兵 `var ErrX = errors.New(...)` + `%w` + `errors.Is`。扫描面下限 400 个 .go。**变异验证**：把任一处改回文案匹配即红；`TestErrorTextDecisionGate_SelfTest` 用合成样本断言「能识别 5 种形态 / 不误报 4 种安全写法」——这条自测是必需的：本门禁的正则曾在写入时混进 0x08 退格符，导致第二种形态永远匹配不到而门禁仍然「绿」。 |
| `ident_ascii_gate_test.go` | R69 | **Go 声明标识符必须只用 ASCII（禁止中文命名）**（2026-12-03 用户明示「注意函数名中禁止使用中文」；实测本仓曾有 **40 个**中文命名的测试函数）。**它造成两类真实问题**：① **工具链静默漏检**——R66 的函数名正则 `[A-Za-z0-9_]+` 匹配不到中文名 ⇒ 那些函数**整段不被扫描**，其中 3 处「secretdata 卷声明缺 `algorithm`」逃过门禁，直到人工逐文件核对才发现（任何「按标识符名扫描」的门禁/脚本同坑）；② 中文标识符无法用英文关键词 grep，跨语言协作与编辑器符号索引退化。⇒ 定位：**标识符是机器标识，属代码**；中文解释写注释/日志/错误信息（给人读的）。**判据**：扫全仓 `*.go`（跳过 `.worktrees/` `build/` `vendor/` `node_modules/` `testdata/`）的 `^func`/`^type`/`^var`/`^const` 声明名，含非 ASCII 且未登记 ⇒ 红；扫描面下限 400 文件；**识别面自测** `TestR69_RegexRecognizesDeclForms`（正则写窄时判据本身不会红——树已干净——只能靠自测抓）。**变异 3/3 命中**（新增中文函数名 / 正则退回只认 `func` / 收紧扫描目录）。 |
| `test_kdf_tier_gate_test.go` | R66 | **测试不得无理由使用生产默认 KDF 档**（2026-12-02，实测浪费 88 CPU-秒/包）：`pkg/volume/secretdata/*_test.go` 里 `Options{...}` 字面量必须显式 `Algorithm:`（推荐 `testAlgo` = `mockkdf`，**只把 scrypt 换成 HKDF，AES-GCM 加密仍真实**），或登记到 `test_kdf_real_tier.tsv` 并写明理由。**动机（实测，见 `docs/testing/ci-hotspot-analysis.md`）**：该包 `-race` 全包 205s，其中 **115 CPU-秒（wall 56%）是 4429 次 scrypt 派生**（每次 25.9ms）——根因不是断言写错，而是 **65 处手写 `Options` 没写 `Algorithm:`** ⇒ 走生产默认档去测「配额/列举/改名/审计/索引」等与 KDF 无关的行为；全量替换实测 228s→93s，但**恰好 10 个用例失败**（确定性/golden/档位守门）⇒ 那 10 处必须保留真实档。**判据（fail-closed）**：① 未登记且无 `Algorithm:` ⇒ 红；② 登记项必须仍是「无 Algorithm 的 Options」（已改 mock ⇒ 要求删行）；③ 登记项函数必须仍存在（防陈旧）；④ 扫描面护栏（**逐目录**文件数下限 + 必需目录清单 + 全局命中数下限）：`pkg/volume/secretdata` ≥90 文件、`cmd/sproxy` ≥25 文件、`cmd/sclient` ≥25 文件、命中 ≥8，且 `testKDFRequiredDirs` 声明**必须出现在扫描清单里的目录**（独立事实源）。**2026-12-03 扩面到 `cmd/sproxy`**：装配层同样大量装配 `Type: "secretdata"` 卷（经 `secretdataOptionsFromVolume` 读 `extra.algorithm`），此前不受管；该包真实档下 `TestSetupSecretBackends_ConfigSecretdata_Assembled` 单例 51s、整包 `-race` 94–111s，夹具改用 mock 档后单核（wall≈CPU）实测 **162s/104s → 96s/68s（CPU 减约 38%）**。**为什么需要「必需目录」而不仅是逐目录下限**（实测变异暴露）：只给清单里每个元素设下限，拦不住「把某目录整行删掉」——那一层根本没有下限可违反。**变异 6/6 命中**（新增未登记用法 / 删必需目录 / 陈旧登记 / 清掉 `Algorithm:` 字段 / 函数名正则退回 ASCII / 构造调用算法参数退回空串）。

**2026-12-03 补第 3、4 个判据维度（实测两个新的失效形态）**：
③ **卷声明维度**：原判据只看 `Options{...}` 字面量，于是 `volume.Volume{Type: "secretdata", Extra: {...}}` / `server.VolumeConfig{...}` 这类**卷声明**完全不受管（它们经 `secretdataOptionsFromVolume` 读 `extra.algorithm`，缺键即生产默认档）。实证：#1564 修了 8 处后，`TestSetupSecretBackends_ConfigSecretdata_Assembled` 仍有 4 个子用例的 `vault` 声明没写 `algorithm` ⇒ 该单例 **51.6s**；补齐后 **1.9s**，`cmd/sproxy` 全包 `-race` **116–150s → 26–30s**。判定用「向后找最近 `{` + 带字符串感知的括号配平」（多行写法往后找 `}` 会截断在字段内）。
③b **位置参数式构造调用**（2026-12-03 第三层扩面到 `cmd/sclient`）：`newSealfileFS(dir, secret, algo, bp)`
把算法当**第 3 个位置参数**、`secretdata.Options` 写在生产文件 `sealfile.go` 里 ⇒ 维度 ①（扫
`_test.go` 的 Options 字面量）看不见。判据：该调用实参里不得出现**裸空串**（= 落到生产默认档）。
实证：`cmd/sclient` 的 `TestResolveSealfileReadName` 单例 **4.75s（并发下 17.2s）→ 0.11s（43×）**，
整包 CPU 工作量 138s → **118s（−19.8s）**。
④ **非 ASCII 函数名**：原函数名正则 `[A-Za-z0-9_]+` 只认 ASCII，而本仓有中文命名的测试（`TestReconcileScanPresets_包装卷翻译到基础卷`）⇒ 这些函数**整段不被扫描**，门禁依旧全绿。已改为 `[^\s(]+`，并加 `TestR66_FuncRegexRecognizesNonASCIINames` 钉住识别面（否则「改回 ASCII」这个变异不可见——实测：改回后只有该自测能抓到）。**禁止**用降低生产默认档（N=2^14）来提速——那是安全参数。|
| `iac_security_gate_test.go` | R65 | **部署清单安全基线**（2026-12，设计 `docs/designs/2026-12-02-infrastructure-hardening.md` §4.4）：Helm `values.securityContext.container` 必须含 `readOnlyRootFilesystem: true` / `allowPrivilegeEscalation: false` / `capabilities.drop: [ALL]`，且模板**真的渲染**了它（`toYaml .Values.securityContext.container`）+ `/tmp` 与 `/app/storage` 可写挂载（只读根文件系统的兜底）；compose 必须 `no-new-privileges:true` + `cap_drop: [ALL]`；Dockerfile 必须有 `HEALTHCHECK`；`Chart.yaml` 的 `version`/`appVersion` 必须由 release-please `extra-files` 维护**且必须用 `generic` 类型 + 行内 `# x-release-please-version` 注解**（`yaml` 类型会整文件 marshal ⇒ 抹掉 SPDX 头 ⇒ 发布 PR 的 `check-format` 必红），并断言 Chart.yaml 的 SPDX 头仍在；`make iac-lint` 必须被 `check-ci` 引用（此前定义了却无人调用 = 死 target）；nightly 必须含 `make test-shuffle` / `make vuln-scan` 且**不得**混进 PR 必检 `ci.yml`，Makefile 必须有对应 target；`ci.yml` 的 fuzz job 必须覆盖**外部攻击面**（`FuzzSigV4Verify` / `FuzzCompleteMultipartXML` / `FuzzParseEntries`）且**内部 6 个不得被删**。**变异验证 9/9 命中**（逐项删掉即红）。 |

### 远程卷本地缓存（2026-11-27）的登记与「不新增门禁」说明

缓存层（`pkg/volume/cache`）**没有新增门禁**，只把新实现登记进既有门禁：

| 门禁 | 登记/结论 |
| --- | --- |
| R21 / R24 | `CachedFS` 进 `decoratorsForGate()` + 全量 `sync.DecoratorCapabilities` 断言；`StagingProvider` / `StagingProviderSettable` **显式列为非 FS 能力**并写明理由（staging 路径属具体后端实现，注入目标是 `Innermost`，装饰器转发无意义）。**`SourceStatter`（非合成 Stat）已纳入聚合接口**：`CachedFS` 是唯一会改写 `Stat` 的层（`awaiting_upload`/`Rebuilt` 合成），其余装饰器等价转发；`trusted` 的写后/前置内容校验经它取远端事实而不走 `Innermost`（后者会剥掉封印/键映射） |
| R26（`NewLocalFS` 白名单） | **无新增条目**：缓存池不调用 `sync.NewLocalFS`——它直接 `os.OpenRoot` 自己的缓存盘根（不在任何卷根内，也不承载用户可见内容），R26 的扫描面是 `NewLocalFS` 调用点 |
| R27（`be.FS()` 预算） | **不上调**：缓存装饰在 `capacity.WrapStorageVolume` 内部、`be.FS()` 只取一次之后应用；账本底座仍用未装饰的 `raw` |
| R42（派生状态） | `CachedFS` 登记 `fs_derived_state.tsv`：`ListDir` 透传、无进程内派生状态 |
| R40（list 缓存唯一提供方） | 缓存层不做 list 缓存（`ListDir` 透传）；`volumestate` 仍是唯一提供方 |
| R37（统一恢复） | `cacheRecoverLegacies` 登记 `recovery_handlers.tsv`（`legacy` / kind `cache`），不新建协调器、不自造 WAL |
| R38（路由数据化） | 三条 `cache` 路由进 `route_classes.tsv`（双 mux），只经 `routes_files.go` 单一字面量表 |
| R54 / R55 / R58 | 响应统一 `internal/httpjson`；新端点/JSON 字段已写入 `docs/api.md` |
| R35-b（变更型路由审计） | `POST /api/cache/purge` 登记 `mutating_route_audit.tsv`（`action=cache_purge`，成功/拒绝均审计），`audit_calls.tsv` 增 2 处 |
| R18（测试并发） | 新增测试默认 `t.Parallel()`；少数依赖进程级 `capacity.SetFSDecorator` 的用例用函数体 `// sproxy:serial:` 豁免并登记 `docs/testing/virtual-time-conversions.md`，未上调棘轮 |
| R51（别名棘轮） | 未新增别名文件/行 |

## 5. 棘轮削减路线图（2026-11-11）

棘轮类门禁（TSV 登记 / 白名单）**只减不增**；削减分三类：**可重构消除** / **计数噪音**（文本计数把注释算进去） / **设计保留**（不动）。
逐门禁的可降性、降幅、风险与待裁定决策（D1–D5，含 R27 是否改 AST、R46 口径收窄、R43 破坏性语义反转、R51 别名全量迁移、R46/V4 台账只读化）见
**[`docs/archive/gate-ratchet-reduction.md`](./archive/gate-ratchet-reduction.md)**。

已裁定：**D4 台账只读化读路径口径** = 「视图条目自报 checksum 优先 + 台账兜底」，本地卷自报由 `volumestate.CacheFS` 经注入 `metaReader` 在 cache-miss 时补齐（不下沉到 `rootfs`）；分期 S1–S4 见 [`docs/archive/2026-11-11-checksum-ledger-read-path.md`](./archive/2026-11-11-checksum-ledger-read-path.md)。

已交付（批次 1）：`serial_budgets.tsv` 修正 10 行陈旧路径；`external_fs_calls.tsv` 预算 60→51（删 3 条陈旧+收紧）；`set_root_calls.tsv` 预算 16→14；R25 白名单删 2 条陈旧+加防腐化自检；R57 归零（`pkg/netutil.InsecureTransport()`）；R51 246→209 行（删 34 条零引用别名）。

后续批次：R35-b pending 42→36（#1095）；R18 串行 1825→1631（#1097/#1099）；R46 S1（list 采用卷自报 checksum，#1098）；**R27 预算 60→48**（#1093 删陈旧 + #1100 清理 + 事项修复目标改经 `VolumeView`，消除 `cmd/sproxy/root.go` 最后一条 `be.FS()` 直连）。

收口（2026-11-11/12）：审查能力（#1096）与 `DirMetaCleaner`（2026-11-12）先后下沉 `pkg/sync`
并由 11 个装饰器全量转发 ⇒ 消费侧改为**直接断言装饰后的视图**（#1101：启动审查 + 卷审查 API；
2026-11-12：事项修复目标解析器）——`CleanupTargetResolver` 的 `Innermost` 解包已消除（R27 预算不变：
该路径本来就走 `VolumeView`，不产生 `be.FS()` 直连点）。

**纪律提醒**：给棘轮刷新基线的 PR 必须在提交信息里说明「为什么不是做假工作」；登记项须有双向自检（`R26`/`R42` 是范本），否则会出现「文件已删/已迁移但登记残留」的静默放宽。

**台账只读化进展**：D4 口径已裁定后，**S1（list 采用卷自报 checksum，未自报回落台账）已交付**；S2–S4 见设计文档。
| `decorator_capabilities_gate_test.go` | R24 · R21 | R24：**装饰器共同能力「编译期契约」完整性**（两层：① 聚合接口 `sync.DecoratorCapabilities` 必须覆盖全部可选能力接口——新增能力必须显式决策（纳入 ⇒ 编译期强制装饰器补齐；排除 ⇒ 写明理由）；② **每个透明装饰器必须写聚合断言**，否则机制静默失效）。（**2026-11-13 变异验证**：删除聚合接口里的 `meta.ChecksumProvider` ⇒ 门禁红；删除任一装饰器的聚合断言 ⇒ 门禁红。） |
| `secretdata_meta_upload_gate_test.go` | R75 | **meta blob 上传能力不得分叉**：`secretdata` 的 `uploadBlob`（内存直传）与 `uploadBlobStagedDeferred`（暂存 + `DeferVerify`）语义不同——百度卷远端可见性延迟 5–10 分钟 ⇒ 只有后者能避免「即时 ETag 复核必然失败 ⇒ 3 次重试 ⇒ 500」。门禁**按函数级**判定：函数体内既调用 `uploadBlob(...)`、又满足任一条件（① `uploadBlob` 调用行含 meta 命名线索 `metaName|metaPath|metaBlob…`；② 函数体内出现 meta 产出调用 `EncryptMetaJSON|encryptMetaBlob|dirMetaNameFor`）⇒ 必须登记 `secretdata_meta_upload.tsv`（含理由），否则红；带扫描面下限（≥20 文件）防门禁空转。**为什么升级为函数级**（2026-12-04 实证）：行内命名启发式可被命名绕过——`rename_move.go` 的 `createContainerLocked` 写 dir meta 但变量名叫 `blob` ⇒ 旧门禁扫不到，收敛后变成「延迟且永不校验」的静默窗口。（教训：打标路径误用内存直传 ⇒ tags 永远写不进卷原生 meta。） |
| `silent_delete_gate_test.go` | R76 | **删除失败不得静默吞掉（孤儿来源）**：卷层删除远端 blob 一律 best-effort，而回收依赖 `GCInterval`（**默认 0 = 禁用**）⇒ 只要没人配 `gc_interval`，孤儿就永久累积（远程卷直接吃网盘配额）。判据：`pkg/volume/secretdata` 内**禁止** `_ = <recv>.Delete(`（已全量收敛到 `deleteBlobOrReport`：失败 ⇒ 上报 `blob_cleanup_failed`，由既有 5 分钟周期任务重试删除）；**只认** `inner.Delete`（远端 blob），**不匹配** `os.Remove/RemoveAll`（本地 staging 临时文件由 `pkg/tempclean` 兜底）；带扫描面下限（≥20 文件）防门禁空转。**变异**：把一处 `deleteBlobOrReport` 退回 `_ = s.inner.Delete` ⇒ 红。 |
| `silent_delete_scope.tsv` | R76 扩展 | **全仓「远端静默删除」次数棘轮**：把 secretdata 内已收敛的判据推广到全仓——任何 `_ = <root|sink|dest|fs|inner|st>.Delete/Remove(...)` 都必须登记上限并写明理由，**同文件新增即超限红灯（只减不增）**。只认**存储句柄**（不匹配 `os.Remove` 本地临时与内存容器）；另有覆盖探针（≥400 文件）与**防陈旧登记**（登记文件已不存在即红）。**变异**：同文件新增一处未登记的 `_ = root.Remove(...)` ⇒ 红。 |
| `content_disposition_gate_test.go` | R84 | **Content-Disposition 头值必须走唯一实现**（2026-12-04；2026-12-05 实现收敛到 `internal/httpx.ContentDisposition`，`pkg/server` 与 `pkg/files` 的两份副本已删除）：`pkg/`/`internal/`/`cmd/` 非测试代码不得手写 `"attachment; filename…"` 字面量。手写版缺陷：名字含 `"` 提前截断参数值（卷名可来自配置文件、未经 `ValidSegmentName`）、非 ASCII 名缺 `filename*`（中/日文下载名丢失）。扫描面下限 400 个 .go 防「零命中即通过」。 |
| `issues_kind_label_gate_test.go` | R83 | **事项枚举展示的漂移门禁**（2026-12-04，双向）：`pkg/server/issues` 的每个 Kind 常量必须出现在 `web/static/v2/issue-labels.js` 的 `KIND_LABELS`（否则界面直接显示 `blob_chunk_missing` 这类内部词汇）；映射里也不得留后端已删的 Kind（陈旧登记）。扫描面下限 8 个 Kind + 8 个映射键，防正则失效后「零命中即通过」。 |
| `contract_fields_in_api_gate_test.go` | R82 | **契约页登记的字段必须也出现在端点文档页**（2026-12-04）。`success-contracts.md` / `read-contracts.md` 是跨端点汇总，`api.md` 是按端点参考，两者会分叉：契约页加了 `xxx_known`/`truncated` 而端点章节没写 ⇒ 只看 api.md 的人以为响应只有原字段。判据：契约页**表格行**的反引号字段必须在 `docs/api.md` 出现（反引号或 JSON 键形态）；只取表格行（正文反引号常是内部变量名，如 `overwrote`）；例外登记 `contractFieldsAPIFree` 并写理由。含**自测**。 |
| `success_contract_gate_test.go`（反向 · 同文件另一用例） | R81 | **代码新增的成功语义常量必须登记契约表**（2026-12-04）。正向（R79）只保证「文档写的值后端在产出」；若代码新加 `XxxOutcomeYyy = "yyy"` 却没写进 `docs/success-contracts.md`，读者不知道它存在（下一个人会给同一语义起第二个名字）。判据：`pkg/**` 中 `[A-Za-z]*Outcome[A-Za-z]*\s*=\s*"([a-z_]+)"` 的每个取值必须在契约表出现（反引号形态）；扫描面下限 5 个取值。含**自测**。 |
| `success_contract_gate_test.go` | R79 | **写面成功契约的枚举两端都必须在线**（2026-12-04，与 R78 读面成对）。`docs/success-contracts.md` 契约表登记的枚举值失效有两种**都不会报错**的方式：① 后端不再产出 ⇒ 前端永远命中不到；② 前端不再按值分支 ⇒ 后端白算、用户退化成「都一样」。判据：字段必须在 `pkg/**` 有 `json:"<name>"`；每个枚举值必须在 `pkg/**` 有字符串字面量**且**在 `web/static/v2/*.js` 被比较（`'created'` 等）；「UI 用 else 分支表达的默认成功值」登记 `successContractDefaultValues`（含理由），其余例外登记 `successContractNoUI`。端点路径词（`complete`）不算枚举值。含**自测** + 扫描面下限。 |
| `read_contract_gate_test.go`（反向 · 同文件另一用例） | R80 | **代码新增「不完整/未知」字段必须登记读面文档**（2026-12-04）。R78 只保证「文档登记的字段两端在线」，但若代码里新加 `xxx_known` / `partial` / `truncated` / `skipped` / `has_quota` 而**没登记**，读者根本不知道它存在（下一个人会再造一个同义字段）。判据：`pkg/**` 的 json 字段名匹配 `partial|partial_reasons|truncated|failed_*|*_known|has_quota|skipped` ⇒ 必须在 `docs/read-contracts.md` 出现（反引号形态）。含**自测**（7 正例 / 5 反例）。 |
| `read_contract_gate_test.go` | R78 | **读面契约两端都必须在线**（2026-12-04）。`docs/read-contracts.md` 登记了「结果不完整」的机器字段（`partial` / `truncated` / `failed_volumes` / `partial_reasons` / `usage_known`）；字段失效有两种**都不会报错**的方式：① 后端删/改名 ⇒ 前端读到 undefined 永远不提示；② 前端删掉消费 ⇒ 后端白算、用户照旧看到「就这么多」。判据：文档登记的每个字段**必须**在 `pkg/**` 有 `json:"<name>"`，且**必须**在 `web/static/v2/*.js` 被消费（属性式或索引式；相似前缀不算，如 `partial_size` 不算 `partial`）；例外登记在 `readContractNonJSON` 并写理由。扫描面下限（100 个 json 字段 / 20 个 v2 JS）+ **自测**（合成样本）。 |
| `httpx_header_gate_test.go` | R77 | **协议头名不得分叉**：`X-File-Checksum` / `X-File-MTime` / `X-Auto-Chunked` 等头名此前在 `pkg/client`（SDK）、`pkg/files`（服务端）、`pkg/mcp`、`pkg/testutil/syncmock`、`cmd/sclient` 各处独立硬编码（`pkg/files/read.go` 的注释甚至声称「本包是唯一定义」⇒ 文档漂移）。改一处漏一处 ⇒ 客户端发的头名服务端不认识，只在联调时暴露。判据：这些字面量**只允许**出现在 `internal/httpx`（纯常量包，零依赖，引用它不引入反向依赖）；其它生产代码必须用 `httpx.HeaderXxx`。带扫描面下限（≥500 文件）。**变异**：把一处改回字面量 ⇒ 红。 |
| `assembly_ratchet_test.go` | R78 | **装配根只减不增**：`pkg/server`（装配层，精确匹配不含子包）的非测试文件数 / 代码行数 / `func (h *Handlers)` 方法数不得超过 `assembly_budget.tsv` 的上限。理由：拆包是长期分段工程，没有棘轮时新功能会继续塞进根包，拆出的收益被悄悄吃回去且 CI 无反馈。纪律：**每拆完一个域就下调对应数值**（写进该期 PR），确需上调须在该文件追加理由行。带覆盖探针（装配根 < 5 文件 ⇒ 红）。**变异**：把 files 上限改小 ⇒ 红。 |
| `sibling_variant_gate_test.go` | R81 | **同族变体棘轮（拆包成本计量）**：装配根里「`func (h *Handlers) XxxFor<Domain>(` 且函数体有效行 ≤3、只做转发/类型转换」的方法数不得超过 `sibling_variants.tsv` 上限（当前 **0**）。理由（判据 43，2026-12-11 实证）：这类「只差签名」的适配器**不会让功能出错**，只会让下一次拆包变贵 —— 没有任何既有门禁能发现它；实测同一条「owner+rel → 卷/租户」解析曾被复制成 4 份（`ForFiles` / `ForVerify` / `ForVersioning` 逐字委托 / 真身）。正确姿势：先把能力收敛为 `pkg/` 里的唯一实现（先例 `pkg/volume/locate.go`、`pkg/volume/resolve.go`），再让域包注入**一个**能力。HTTP handler 适配器不计（含 `http.` 调用 ⇒ 有真实装配语义）。带扫描面下限（≥60 文件）。**变异**：往 `pkg/server` 加一个 2 行 `locateForProbeDomain` ⇒ 红。 |
| `server_pkg_shape_test.go` | R79 | **`pkg/server` 子包命名形态**：① 包名全仓唯一（Go 同文件引用同名包必须起别名，是长期摩擦源）；② 禁止 `api` 后缀（HTTP 面是域的一部分，先例 `ai`/`share`/`verify`，`xapi` 会诱使领域包与 api 包双份状态）；③ 有既有领域包时必须并入同包。白名单 `pkgNameCollisionBaseline` 冻结两处既有冲突（`enclosure`/`s3`），**棘轮只减不增**（白名单项不再冲突则报错）。**变异**：新建 `pkg/server/testapi` ⇒ 红。 |
| `owner_lookup_gate_test.go` | R85 | **用户维度卷命名空间 owner-scoped 查询棘轮**：扫描 `pkg/server` + `cmd/sproxy` 非测试源码（忽略注释行），禁止任何无 owner 的按名查卷调用（任意 `*.ByName(...)` / `*.External(...)`），存量 0（只减不增，已全部迁移）；带扫描面下限（≥100 文件）。理由：不同 owner 可同名用户卷，新增按名查询在重名时 fail-closed 会让功能静默不可用或误落到错误卷。新代码用 `ByNameFor/ExternalFor/VolumeViewFor/HasLocalRootFor/PoolFor`；确需 owner-less 兼容路径（如尚未带 owner 的外部接口）用 `volume.FindUniqueVolumeByName`（重名歧义 fail-closed）。 |

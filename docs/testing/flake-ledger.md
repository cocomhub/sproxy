# Flake 台账（可追踪、有据可依）

> 目的：把「CI/本地偶发失败」从**口头记忆 + 一律 rerun** 变成**可追踪、可取证、有纪律**的清单。
> 维护规则见文末。

## 处置纪律（先取证，不盲改，不劣化）

1. **先分清三类**：
   - **A 类 真实竞态/缺陷** ⇒ 必须**改代码**（`race detected` 属此类，会掩盖真实缺陷）；
   - **B 类 时序/夹具不稳** ⇒ **先取证根因**，再改判据/夹具；**禁止**用加 `sleep`/放宽断言糊过去；
   - **C 类 基础设施/环境** ⇒ 改 workflow/配置，但**必须先证明它真在失败**。
2. **取证到「失败步骤」**，而不是"日志里有没有这条消息"：
   ```bash
   gh api repos/{owner}/{repo}/actions/runs/<run-id>/jobs \
     --jq '.jobs[]|select(.conclusion=="failure")|.name, (.steps[]|select(.conclusion=="failure")|.name)'
   ```
   （反例见 §已更正误判：`setup-go` 的 404 只是**正常 cache miss**，步骤结论始终 success。）
3. **不得为了"换稳定"而禁用/降级一个工作正常的能力**（用户明示 2026-11-13）。
4. **不接受的 flake 不得只靠 rerun 过关**：要么修、要么补可诊断信息、要么明确记档为"待复现"。
5. **每修一项都要有判据**（回归测试 / 变异命中 / 结构性论证 + 强制复现）。
6. **B 类「负载型超时」的标准修法 = `testutil.ScaleTimeout`**（2026-11-27）：
   固定等待窗口（`5s/10s/30s`）在 `-race` + 全包 `t.Parallel` 下会把"只是慢"误报成
   "泄漏/超时"（实测同一用例 4.1s → 28–39s）。正确做法是把窗口包成
   `testutil.ScaleTimeout(10 * time.Second)` —— 它按 `//go:build race` 决定的 `RaceEnabled`
   放大 4×，**非 race 构建原样返回**（保持对真泄漏/真超时的严格检出）。
   **禁止**为了"换稳定"直接把常量调大（那会让非 race job 一起变宽松），也**禁止**只靠 rerun。
   已接入：`pkg/cloud`（7 文件）、`pkg/volume/secretdata`（6 文件）。新增等待窗口时优先用它。

## 清单

| # | 位置 | 类别 | 状态 | 备注 |
| --- | --- | --- | --- | --- |
| A | `cmd/sclient` `NewRootCmd` 包级 pflag | **A 真实数据竞争** | ✅ **已修**（#1130） | CI 复发 ≥2 次；根因＝包级变量被并行写；**强制并发**测试可确定性复现（master 报 `DATA RACE`、修复后无） |
| B | `pkg/telemetry` `TestTracerDoubleEndProducesWarning` | — | ✅ **非问题** | 该测试需接管全局 slog ⇒ 已登记 `// sproxy:serial:`，不并行即无竞争 |
| H | `setup-go` 模块缓存 `BlobNotFound` 404 | — | ✗ **已更正误判** | 见下节：它**从不导致失败**，**不要动缓存** |
| C | `pkg/tunnel` 3 例同时失败（#1115 的 `Test (windows)`；#1138 的 `Test (ubuntu, +Vault)` **复现**） | **A 真实数据竞争** | ✅ **已修** | 根因：`TestGetBuf_PutBuf` 在 `putBuf` **归还池之后**仍读 `buf[0]`（断言"清零"）⇒ 池可**立即**把该 buffer 交给并行使用者（CI 实测 `mockStream.Read`）⇒ race。修法：**不再读归还后的内存**，改为锁定 `getBuf` 的契约（长度/可再次取用）。**对照**：master 整包 `-race` 复现 1/3 次、修复后 `-count=20` 通过 |
| D | `pkg/server/s3` `TestListObjectsV2_NamedBucket` / `TestBucketRouting` | B? | 🟡 **待复现 + 已加稳定性探针** | 曾本地复现一次、其后多次不复现（本机 `-race -count=3` 全绿）。这两个用例都是纯 HTTP 断言，共同的非确定来源只有"服务端未及时响应" ⇒ 新增 `TestS3_SlowAndOversizedRequestsDoNotHang` 钉住「中断/超大 PUT 必须有界结束」，避免该前提回归后再去追那两个用例。若仍复现，按 F 条方式取证。|
| J | `pkg/server/s3` `TestEncryptedObject_FailurePaths/损坏分块中断连接` | **B 夹具概率（已修）** | ✅ **已修 2026-11-30** | CI `Test (ubuntu, +Vault)` 实测 `损坏分块应 panic(http.ErrAbortHandler) 中断响应, got <nil>`。**根因（概率 1/256 的真 flake）**：夹具「篡改末块密文」是**固定写入 `0xff`**；末字节本来就是 `0xff` 时等于没改 ⇒ GCM 认证仍通过 ⇒ 读流不回错 ⇒ 断言失败。本地 `-count=20 -race` 不复现（要恰好撞到）。**修法**：改为**按位取反**（`last ^ 0xff`），保证内容必变。**变异验证**：改回「写回原值」⇒ 立即红 3/3。|
| K | `pkg/volume/ext/pikpak` `TestHybridDownload_JournalChunkGeometryMismatchIgnored` | **B 断言顺序（已修）** | ✅ **已修 2026-11-30** | CI `Test Sub-Modules` 实测 `应按新几何下载全部分片, got [4194304 0]`。**根因（12/30 必现）**：两个 4MiB chunk 分属 **share/acct 两个源、各自 goroutine 并发**（`Concurrency=1` 只限制同源），完成顺序取决于哪条流先返回 ⇒ 断言了**到达顺序**而语义是**集合**。**修法**：排序后比集合。**变异验证**：去掉排序 ⇒ 20 次里 2 次红（概率性，取决于调度）。|
| E | `TestStageDL_TamperedFallsBackToRemote` | B? | 🔍 **待复现** | 在一次全量 `./pkg/...` 中失败、重跑即过 |
| F | `pkg/cloud` 全包等待类用例（`SubmitAndStart_Async` / `QueuedTaskCancellable` / `StorageAccountingNoLeak` / `StorageFullAfterDownload_*` / `RecoverRestartsDownloading` …） | **B 负载型（已定位并修）** | ✅ **已修 2026-11-27** | 原文案 `timeout waiting for async download to complete` / `Close() hung: download goroutine leaked`。**根因（本地确定性复现）**：`-race` + 全包 `t.Parallel` 的 CPU 抢占 —— 单跑 4.1s 的用例在全包 `-race` 下 28–39s 才完成，而窗口是固定 5s/10s/30s ⇒ 把"慢"误报成"泄漏/超时"。**取证**：单独跑失败用例全绿（4.1s）、`-parallel 4` 全包全绿（94s）、`git diff --name-only origin/master \| grep cloud` 为空（该分支未改 pkg/cloud）。**修法（不是加大常量）**：新增 `testutil.ScaleTimeout`，按 `-race` 构建放大 4×（`RaceEnabled` 由 `//go:build race` 决定）⇒ **非 race 构建保持原严格窗口**，不放宽真实缺陷检出；cloud 包 7 个测试文件的等待窗口统一接入。**验证**：全包 `-race -count=1` 连续 3 次全绿（38s/36s/35s，此前 67–94s 且多次失败）。 |
| G | `pkg/volume/secretdata` 等待类用例（含 `TestWriteFileStream_*` / `TestStageDL_*` / `meta_*`） | **B 负载型（窗口已加固）** | 🟡 **窗口已加固，仍待复现** | 原失败文案「夹具未命中内存交付分块上传失败分支」。本机 `-race -count=2` 未复现（202s 全绿），但该包 6 个测试文件的固定窗口（2s/10s/30s）已统一接入 `testutil.ScaleTimeout` —— 与 F 条同一机理（race + 全包并行抢 CPU）。**若再出现且带完整失败行**，按 F 条方式取证（单跑/`-parallel`/diff）。|
| I | `pkg/volume/cache` `TestEvict_HitReadLatencyBounded` | **B 负载型（已修窗口）** | ✅ **已修 2026-11-30** | CI `Test (windows)` 实测 `淘汰期间单次读路径峰值 270.8ms 超过 250ms`（98s 用例）。**根因**：该断言要真实落盘 2000 个条目并测「淘汰期间单次读路径峰值」，在 **2 核 windows runner + -race** 上磁盘/调度抖动把峰值从 ~30ms 抬到 270ms（阈值本身注释写着"宽松上界、实测由日志观察"）。**修法**：阈值包 `testutil.ScaleTimeout`（-race 下 4×=1s），仍是**有界**断言 —— 旧实现（锁内全表工作）725ms 仍会红。本地 `pkg/volume/cache -race` 全绿（11.4s）。|
| L | `pkg/server` `TestCacheFileGridAPI_MapsLogicalRanges`（同文件另两例同因） | **B 夹具不自洽（已修）** | ✅ **已修 2026-12-01** | CI 实测 `grid = 404 body={"message":"该文件在缓存中没有条目"}`（PR #1419 的 `Test Heavy (windows, race)`；用例由 #1414 引入）。**根因**：`newCacheWiringFixture` 的池盘 `MaxBytes = 1 MiB`，而本文件提交的条目是 **8 MiB**；`buildCachePools` 会 `Start` 淘汰 worker（**启动即刻跑一轮**）⇒ 条目在断言前被当超限淘汰。**取证**：`-count=20 -race` 命中 7/20（日志同步出现 4 次 `缓存淘汰完成`），同参数全包跑则绿（时序依赖）。**修法**：文件内新增 `newCacheFilesFixture`（把该池盘上限调到 64 MiB）——不改生产代码、不放宽断言。**验证**：`-count=20 -race` 0 次失败（此前 7 次），后续 `-count=10` 复测仍 0。 |
| M | `pkg/server` `TestCacheFilesAPI_AggregatesSecretdataToOriginalFile` | **E 夹具副作用（已修）** | ✅ **已修 2026-12-01** | CI `Test (ubuntu, +Vault)` 实测 `total = 2, want 3`（条目被删）。**根因（本地 `-count=30` 复现 2 次）**：`buildCachePools` 里的 `worker.Start(ctx)` 会**立即执行一轮淘汰**（`loop`→`RunOnce`），而测试夹具池容量只有 **1 MiB**、用例却提交 **8 MiB** 条目 ⇒ 取决于 goroutine 调度，那一轮淘汰可能抢在「用例已提交条目、还没读 API」之间把条目删掉。即**测试之间存在隐式淘汰**（不是断言错，是夹具让后台任务改了被测数据）。**修法**：夹具在提交任何条目**之前** `stopEvictWorkersForTest()`（`Stop()` 会等待在途一轮结束，空跑无害）；需要验证淘汰的用例改用 `newCacheWiringFixtureEvict`（保留 worker）。**变异验证**：把 `stopEvictWorkersForTest()` 注释掉 ⇒ `-count=40` 复现 3 次；恢复后 0 次。|

| N | `pkg/cloud` `TestDownloadIntegrity_DamagedTaskCanResumeRedownload` | **B 负载型（已修）** | ✅ **已修 2026-12-01** | 本地全量 `go test ./pkg/...` 实测 `WaitFor 超时（10s）：重下后应 completed+verified`（该用例 34.8s）；单包 `-count=3` 复现 0 次、`pkg/cloud -race` 也绿 ⇒ 典型「全包并行 + 负载把 10s 窗口拖过」的 B 类。**根因**：F 条修的是 cloud 包 7 个文件，但 `integrity_test.go` 里仍有 **5 处裸 10s** 未接 `ScaleTimeout`（同文件 line 289 早已在用 30s 的 ScaleTimeout，属漏改）。**修法**：5 处统一 `testutil.ScaleTimeout(10*time.Second)`；R63 棘轮预算 439 → **434**（只减不增）。**验证**：全量 `pkg/... internal/... cmd/...` exit=0（125 ok / 0 FAIL）、`pkg/cloud -race` 绿。|
| O | nightly `TestOverwriteConsistencyRealVolumes/s3` | **B 真实缺陷（已修）** | ✅ **已修 2026-12-01** | nightly 连续三次失败（11-28 / 11-29 / 11-30）：`显式卷上同名不同内容的上传应被拒绝（AD-4 卷唯一性查重），实际成功`。**根因（代码取证）**：`Handlers.volumeFileExists` 只查 `volSet.Root(name)`，而 `registry.Set.Root` **只含本地卷**（其注释明写「外部卷不在 roots」）⇒ 外部卷（s3/secretdata）恒判「不存在」⇒ 显式卷上传的 AD-4 查重对它们完全失效，同名不同内容被静默覆盖。另有两个附带缺陷：① 键空间错位（域侧 rel 带 `user/` 前缀，`ExternalStat` 内部会再加一次 ⇒ `alice/user/user/x` 恒未命中）；② `ExternalStat` 把探测错误吞成「不存在」（fail-open）。**修法**：`volumeFileExists` 按 `HasLocalRoot` 分派——本地走 `localVolumeFileExists`（与领域侧逐字同构，R28 预算不变），外部走新增的 `ExternalProbe`（**fail-closed**：真错误向上抛）。新用例 `ad4_external_volume_test.go` 三例（冲突 409 / 不存在放行 / 探测失败 500）。**变异验证**：去掉 TrimPrefix ⇒ 冲突用例红；探测错误吞成不存在 ⇒ fail-closed 用例红。|
| P | `cmd/sproxy` `TestRunServer_HubEnabledBootstrapsCreds` | **B 负载型（待修）** | 🔍 **待复现 2026-12-03** | 本地 `make test-cover-all SUBMODULE_JOBS=6`（4 核 affinity + `-race`，20 个 module 并发）失败一次：`root_test.go:453: server did not shut down within 5s`；**单跑 3 次全绿**（4.3–5.3s）⇒ 典型「固定 5s 预算 + 重负载」B 类。该用例是 `test-cover-all` 的必过项，一次抖动即整个 job 红。**候选修法（待复现后再动）**：按 AGENTS.md「-race 下超时留 3 倍余量」把它接 `testutil.ScaleTimeout`，而**不是**单独调大常量（避免掩盖真实关闭变慢）。 |
| Q | `pkg/tunnel/mesh` `TestDialSmart_CacheCandidateGone`（同类 `TestDialSmart_CacheFailFallback`） | **B 夹具依赖墙钟（已修）** | ✅ **已修 2026-12-03** | 在「加上 Go 构建缓存后」的 CI run（47108415297）失败：`smart_test.go:836 缓存应指向 direct, got "relay"`。**根因**：两条 fake 路径靠 `delay: 1ms` vs `5ms` 的**墙钟差**决定谁先拨通；构建缓存让整包跑得更快、CPU 更空闲 ⇒ 两个 `time.After` 的唤醒顺序会翻转（本地 5×单跑 + `-count=12` + 3×全包均绿，无法本地复现）。**修法**：给 `fakePath` 加 `gate`\|`gateDone` 一对通道，把顺序变成**确定性**——relay 的 `gate` 由 direct 拨完关闭，两条路径 `delay` 都设为 0（胜者只由 gate 决定）。**变异验证**：去掉 relay 的 `gate` ⇒ `-count=6` 两用例共 **8 次失败**；恢复后 `-count=10` 全绿。 |
| R | `pkg/tunnel/mesh` `TestAutoRegister_CAFile_TLSHub`（同包 `TestAutoRegister` / `TestAutoRegister_ExactNode` / `TestAutoRegister_GetsVirtualIP` 同因） | **B 判据无界（已修）** | ✅ **已修 2026-12-18**（PR #2494） | CI `Test Sub-Modules` 偶发 `temp node "p2p-node-ca-…" 未注册`。**根因**：hub 的注册顺序是「**先回发 REG_OK、再入表**」（有意为之，见 `hub.handleRegisteredConnection` 的顺序说明——先 ACK 防对端 mux 帧被本节点 `awaitRegisterAck` 当 ACK 读走），而 `AutoRegister` 在**收到 REG_OK 时即返回**；用例紧接着 `rt.LookupInfo` 就会读到「尚未入表」⇒ 抖动（真机窗口微秒级，CI 负载下放大）。**取证（确定性复现）**：临时在 hub 的 `conn.Send(ack)` 与 `publishNodeRegistration` 之间插 200ms 放大窗口 ⇒ 稳定红（`mesh_ca_test.go:117 … 未注册`）。**修法**：新增测试助手 `waitNodeInRouteTable`（`testutil.WaitFor` 有界轮询，`ScaleTimeout(5s)`），四处统一改用；与 hub 包既有 `waitNodeRegistered` 对齐。**变异验证**：放大窗口 1.5s 后四例全绿（修复前 200ms 即稳定红）。**禁止**用裸 `LookupInfo` 断言「注册已入库」。 |
| S | `web/e2e` `TestV2_DeleteConfirmWordingAndTrashDisplayName` | **B 判据无界（已修）** | ✅ **已修 2026-12-18**（PR #2507） | PR #2505 的 CI 与本地全量 e2e 各失败 1 次：`回收站展示名应去掉内部 user/ 前缀，实际："加载中…"`。**根因**：`v2/dom.js:149` 的 `showTableLoading` 占位行 `<tr data-loading="1">加载中…</tr>` **也是 `tr`**，第 69 行裸 `#v2-trash-body tr` 在 CI 负载下先命中它 ⇒ 紧随其后的 `InnerText()`（**不重试**）把占位文案当数据读走（第 48 行 `#v2-file-body tr` 同因，仅因后续点按钮会自愈故未暴露）。**对照**：全仓 34 处已按约定写 `tr:not([data-loading])`（如 `v2_trash_restore_focus_e2e_test.go:70`）。**修法**：两处补 `:not([data-loading])`，不改断言/生产代码。**验证**：`-count=5` 全绿（修复前 CI/本地各复现 1 次）。 |

### 待复现条目的取证要求（下次出现时补齐）
- 取**失败 step 名**与**完整失败行**（含实际错误文案）；
- 记录 run id / job id / 是否 `-race`；
- 用 `-count=50 -race` 或全包多次尝试本地复现；复现成功才动代码。

## 已更正误判：`setup-go` 缓存 404（原 #1131，已关闭）

- **曾列为 flake H 并提了「禁用缓存」的 PR** ⇒ **用户质疑**「根因清楚吗？不要无脑劣化功能」。
- **取证结论**：失败 run 的失败步骤是 `Run UI E2E tests` / `go test (race+coverage)`；
  `Run actions/setup-go` 步骤结论**始终 success**；最近 100 个 run 中该步骤**失败 0 次**。
- ⇒ `BlobNotFound` 404 是缓存的**正常 miss 路径**（未命中 ⇒ 继续下载），**不影响步骤结论**。
- ⇒ **PR #1131 已关闭撤回**；缓存**保持启用**（本仓该缓存工作正常）。

## 维护规则

1. 新增条目必须写**类别 + 状态 + 取证信息**（缺则视为未登记）；
2. 状态流转：`🔍 待复现` → `🛠 修复中` → `✅ 已修（附判据）` / `✗ 已更正（非问题）`；
3. **A 类（真实竞态）永远优先**，且必须给"可确定性复现"的回归用例；
4. 修完把该条状态改为 `✅ 已修` 并附 **PR 号 + 判据**；
5. 每季度回顾：超过 2 个版本仍未复现的 `🔍` 条目，可标记 `❄ 长期未复现`（保留在册，不删除）。

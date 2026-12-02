<!--
Copyright 2026 The Cocomhub Authors. All rights reserved.
SPDX-License-Identifier: Apache-2.0
-->

# CI 关键路径与耗时治理

> 目的：把「CI 为什么慢」的**测量方法与实测基线**沉淀下来，后续优化不必重新取证。
> 配套：`docs/testing/flake-ledger.md`（flake 处置）、`docs/archive/ci-throughput-optimization-series.md`
> （2026-10-27 五批优化的历史结论与「已验证不做」的候选）。

## 1. 关键路径怎么算（不要看 workflow 总时长以外的东西）

参考 run：`46614410065`（master，2026-12-01）。**workflow 墙钟 ≈ 关键路径**：从 run 创建到
**最后一个 job 结束**，不是各 job 耗时之和。

取证命令（**只用官方 API，别靠日志猜**）：

```bash
# ① 每个 job 的排队时间与耗时（queue = started_at - run.created_at）
gh api repos/{owner}/{repo}/actions/runs/<run-id>/jobs --paginate \
  --jq '.jobs[] | [.name, .started_at, .completed_at] | @tsv'

# ② 单 job 内各 step 的耗时（定位「哪个 step 慢」）
gh api repos/{owner}/{repo}/actions/runs/<run-id>/jobs \
  --jq '.jobs[]|select(.name=="Test (windows)")|.steps[]|[.name,.started_at,.completed_at]|@tsv'

# ③ 单包耗时（job 日志里的 `ok <pkg> <dur>` 行，按 dur 排序）
gh api repos/{owner}/{repo}/actions/jobs/<job-id>/logs | grep -E '^.+ok\s+\S+\s+[0-9.]+s'
```

**只看 `run.updated_at - created_at` 会漏掉「排队」**：worker 不足时 job 的 `started_at` 会晚于
`created_at` 数百秒（实测 dependabot 并发时 Lint 排队 +468s、SonarQube +1938s）。

## 2. 2026-12-01 基线（优化前）

| 指标 | 值 |
| --- | --- |
| 关键路径（master / 功能 PR 中位数） | **857s / 752s**（≈14min，近 3 周稳定 13–15min） |
| 各 job runner-min 合计 | 61–69 min |
| **排队型长跑**（dependabot 一次开 9 个 PR） | 墙钟 **30–38min** |
| 最长 job | `Test (windows)` 748s，`Test Sub-Modules` 588s，`Test (ubuntu)` 487s |
| 最后结束的 job | 功能 PR = `Test (windows)`；master = `SonarQube`（needs 3 个测试 job 后才开始） |
| **优化后实测**（本 PR 自身 run `46649276030`） | **559s（9.3min）**；全部 job 排队 ≈0（无排队） |

### 优化后各 job（同一 run 实测）

| job | 优化前 | 优化后 | 变化 |
| --- | --- | --- | --- |
| Test (windows) | 748s | **189s** | -75% |
| Test (ubuntu, +Vault) | 487s | **133s** | -73% |
| Test Heavy (race) / (windows, race) | —（原含在 Test 内） | 362→424s / 374s | 新的热点；第四轮再拆两段（§7） |
| UI E2E Tests | 336s | 428s → **233s** | 第三轮：复用进程级 browser（每用例独立 context） |
| E2E (windows) | 381s | 384s | — |
| Test Sub-Modules | 588s | **322s** | -45%（baidupcs 292s → 6s） |
| Lint | 266s | 227s | -15%（check-latest 去除） |
| SonarQube | 262s（+1938s 排队） | 189s（+369s 等待 needs） | 开始点= `max(heavy=362s, …)` |

**关键路径构成已变**：`SonarQube` 的启动点（等 `test`/`test-submodules`/`test-heavy`，实测 362s）
+ 自身 189s ≈ 551s；单 job 最长变为 UI E2E 428s。

### 下一步候选（按性价比）

1. **UI E2E 428s+**：147 个用例里只有 13 个 `t.Parallel()`。**已解决**：进程级共享
   `Playwright + Chromium`，每用例改用独立 `BrowserContext`（见 §3.6）。下一步是补
   `t.Parallel()`（**需逐个核**：`user_volumes_e2e_test.go` 与 `audit_webui_e2e_test.go`
   有 `registry.RegisterBackend` 全局态，不可并行）。
2. **Test Heavy 再拆**：`secretdata`（本地 -race 实测 64s，CI 约 206s）与 `cache`+`server`
   互相独立，可用另一组 `TEST_INCLUDE` 拆成两个 job（同时推低 Sonar 启动点，需同步 needs/ruleset）。
3. **Bash 跨平台版本锁**：所有新并行化都靠 `xargs -P` + `sh -c`，Windows runner 的 `sh`
   必须带 `-P`（Git for Windows 自带），改动时**务必在 windows job 上验证一次**。
4. **Sonar 启动点**：只靠缩短 heavy/submodules 间接前移；收窄 `needs` 会丢覆盖率，见 §5。

## 3. 第二轮并行化（2026-12-01，PR #1431）

第一轮把关键路径从 857s 打到 559s 后，新瓶颈集中在「单 job 的串行子任务」上：

| 现象 | 根因 | 修法 | 实测 |
| --- | --- | --- | --- |
| Chaos 244s | 36s chaos + **194s fuzz** 串在同一 job，两者毫无共享状态 | fuzz 拆独立 job `Fuzz (bounded)` | chaos → ~40s |
| Test Sub-Modules 291s | `test-cover-all` 用 `for` **串行**跑 19 个子 module | `xargs -P3`（每个 module 独立 `GOWORK=off` + 独立 coverprofile 文件，无共享状态） | 本地整包 262s 口径 → **107s**（1m47s） |
| Lint 198s | `lint-all` 串行 20 个 module（76s） | `xargs -P3` + **必须** `--allow-parallel-runners`（否则报 `Error: parallel golangci-lint is running` 并失败退出） | 冷缓存 3 module 46s → **27s**（-41%） |

**并行化的两个硬约束**（踩过就红）：

1. `golangci-lint` 默认有排他锁 —— 并行必加 `--allow-parallel-runners`；
2. 并发度控制用 `${VAR:-3}` 形式而非 `?=`（Makefile 里的 `?=` 无法被「显式传空」覆盖，
   且 `$${...}` 要留给 shell 展开，不能写成 `$(...)`）。


### 各 job 内耗时（run 46614410065）

| job | 总 | 主要 step |
| --- | --- | --- |
| Test (windows) | 748s | `go test (race)` **612s** + go vet 50s + setup-go 39s |
| Test Sub-Modules | 588s | `test-cover-all` **555s** |
| Test (ubuntu, +Vault) | 487s | `go test (race+cover)` **430s** + vet 26s |
| E2E (windows / ubuntu) | 381s / 255s | `go test e2e` 241s / 189s |
| UI E2E | 336s | Playwright e2e **255s** |
| Lint | 266s | `lint-all` 105s + check-format 63s + lint 52s + deadcode 15s |
| Chaos | 271s | fuzz **217s**（6 目标 30s×3 + 15s×3）+ chaos 39s |
| Build ×6 | 44–106s | 交叉编译 |
| SonarQube | 262s | scan **228s** |

### 各包 self-time（-race，按 job 日志）

Test(ubuntu)：`pkg/volume/secretdata` **246.7s**、`pkg/volume/cache` **208.8s**、
`pkg/server` **141.5s** —— 三包占该 job 全部包耗时的 **60%+**（其余 126 包合计 371s）。

Test Sub-Modules：`pkg/volume/ext/baidupcs` **292.6s**，其余 18 个模块合计 262s
（`cmd/sproxy` 99s、`cmd/sclient` 64s、mongo 23s，其余 <15s）。

## 4. 第一轮：已定位的「纯浪费」与修法

| 现象 | 根因（证据） | 修法 |
| --- | --- | --- |
| baidupcs 292s | `TestStorage_Put_StatNotFound_Retries` 未注入 `statVisibleWait`，`waitPutVisible` 默认 90s × 3 attempt ≈ **289s**（单例占整包 99%） | 用例内注入 30ms（断言的是「重试耗尽 ⇒ ErrTransient」语义，与窗口长度无关）⇒ **6s** |
| secretdata 246s | `listInner` 中的 `ListDir` 失败用例（如 `TestNewFS_ContainerListDirFailureFailsMount` 50s）要实等 5s+20s 退避 | 新增 `Options.listRetryBase`（结构体私有，仅测试注入 1ms）；生产默认 5s/20s 不变 ⇒ **50s → 2.7s** |
| secretdata 迁移用例 33s | `TestNormalizeContainerNames_InvalidatesSnapshotOnPartialFailure` 走 rename 退避 2s→4s→8s→16s | 注入 `ContainerMoveRetryBase=1ms`（该注入点早已存在）⇒ **2.9s** |
| Test Sub-Modules 555s | 单 job 串行跑 19 个模块 | 见 §4（拆 job） |
| dependabot 30–38min | gomod `open-pull-requests-limit: 10` ⇒ 一次 9 个 PR 并发排队 | `groups`（minor+patch 合成一个 PR）+ limit 3 |
| Build ×6 / binaries artifact | `binaries-*` artifact **全仓无消费方**（e2e 自己 build，release 走 goreleaser） | 删 arm64 两矩阵 + 删 upload-artifact（保留 3 平台 amd64 交叉编译验证） |
| setup-go 6–39s ×15 job | `check-latest: true` 每次查网络（即便已缓存工具链） | 去掉（工具链版本由 `go-version: "1.27"` + setup-go 缓存保证） |

## 5. 结构改造：把「重包」拆成独立 job

**判据**：两个 job 的包集合**互不依赖**（各自 `t.TempDir()`，无跨包共享态）时，拆 job 的收益
是把关键路径从「全部包耗时之和」降到「max(两侧之和)」。

- `test` / `test-windows`（必检，保留原 context 名）：**关 race**，`TEST_EXCLUDE` 掉
  `pkg/volume/secretdata`、`pkg/volume/cache`、`pkg/server(/.*)?`；
- `Test Heavy (race)` / `Test Heavy (windows, race)`（新增必检）：**只跑这 3 个重包，保留 -race**；
- 竞态检出强度不变（拆分前也只有这些包在 -race 下被真正压测），其余包本就是 IO/HTTP 断言。

**覆盖率口径不变**：`test` 产出 `root.out`（不含重包）、`test-heavy` 产出 `heavy.out`（只含重包），
`sonar.go.coverage.reportPaths=build/coverage/*.out` 按同一语句取并集。`cover-check` 仍只校验
`root.out`（70% 阈值）——实测拆分后 root.out = 76.8%（拆分前全仓 80.1%，重包 84.5%），
**高于阈值**，无需调整 `COVER_THRESHOLD`。

**新增 job 必须同步**：
1. `master` ruleset 的 `required_status_checks`（否则「必检」名不匹配 ⇒ PR 永远不满足检查）；
2. `ci-docs-only.yml` 的同名占位 job（否则纯文档 PR 的占位检查不全 ⇒ 卡合并）；
3. 本文件 §2 基线表（让下次优化的对照仍然有效）。

## 6. 第三轮：UI E2E 复用进程级 browser（2026-12-01，PR #1439）

**问题**：`pageFixture` 被 146 个用例调用，每个都 `playwright.Run()`（起 driver 子进程）+
`Chromium.Launch()`（起浏览器），单次 ~1.5–2.5s ⇒ 光启动开销就 ~4 分钟；CI 上 UI E2E 388–428s。

**做法**：`sharedBrowser`（`sync.Once`）在进程内起 **一次** driver + Chromium；`pageFixture`
改为 `browser.NewContext()` + `ctx.NewPage()`，cleanup 只关 **context**（连带该用例的
cookie/localStorage/route 全部销毁），共享的 browser 进程保留给其它用例。

**为什么隔离性不变**：Playwright 的 `BrowserContext` 就是「等价于全新浏览器配置文件」的隔离单位
（官方推荐 per-test context）；我们只共享进程，不共享 context。

**实测（本机，`go test ./web/e2e`）**：

| 版本 | 结果 | 耗时 |
| --- | --- | --- |
| master（每用例起 browser） | 全量跑不完（10m `-timeout` panic；另一轮 6 例 `ui/` 导航 10s 超时） | 605–622s |
| 本 PR（共享 browser + 每用例 context） | **全绿** | **257.8s / 177.5s**（两轮） |
| `-count=2`（复跑验证无残留） | **全绿** | 373s |

**变异验证（证明隔离性真被测试抓住）**：把 `pageFixture` 改成复用 `browser.Contexts()[0]`
（共享 context）⇒ **7 个用例失败**、601s。说明「每用例独立 context」不是形式主义，破坏了
会立刻红。

**注意**：`i18n_e2e_test.go` 原本自己 `playwright.Run()` + `Launch()`，已改为共用
`pageFixture`（否则它会额外再起一个 driver+browser，且绕开 R64 的「缺失即 Fatal」口径）。

## 7. 第四轮：Test Heavy 再拆两段（2026-12-01）

**问题**：第三轮把 UI E2E 从 388s 压到 233s 后，`Test Heavy`（424–468s）成了唯一决定项 ——
655s 的 wall 里它占 70%+。它内部跑 24 个包：`secretdata` 356s、`cache` 307s、`server` 198s。

**关键判断**：`go test` 默认 `-p = NumCPU`，**包级并行早已生效**（sum 913s 但 wall 466s）。
所以「再拆 job」的收益**不来自并行度**，而只来自「两段各拿一台 2 核 runner」——
必须实测确认这个收益真实存在才做。

**实测（本机 `-race -cpu 2 -parallel 2`，模拟 CI 2 核）**：

| 段 | 内容 | 耗时 |
| --- | --- | --- |
| A | `pkg/volume/secretdata` | 247s |
| B | `pkg/volume/cache` + `pkg/server(/.*)?`（23 包） | 175s |
| A+B 同机串行 | — | 422s |

⇒ 拆开后 wall = max(A, B) 而非 A+B ⇒ **CI 上应降到 ~A（受 runner 单核速影响）**。

**改动**：`test-heavy` 保留 A 段（`TEST_INCLUDE="pkg/volume/secretdata"`），新增
`Test Heavy Server (race)` 跑 B 段；windows 侧同样新增 `Test Heavy Server (windows, race)`。
覆盖各写一份（`heavy-secretdata.out` / `heavy-server.out`），Sonar 按 `*.out` 取并集，口径不变；
`sonar.needs` 增加新 job。`ci-docs-only.yml` 同步两个同名占位 job。

**副作用（需知）**：job 数从 15 → 17，**runner-min 总量上升**（两段各自 setup-go/prepare），
换来的是关键路径下降。私有仓按分钟计费时需权衡；本仓为 public 仓，按 wall 优先。

## 8. 第五轮：e2e 拆两段 + 去掉 chaos 重复跑（2026-12-02）

**背景**：第四轮后 wall 559s，其中 `E2E (real binaries) (windows)` **528s** 成为唯一超过 400s 的
job（`test` 包 402s / `test/e2e` 177s / `test/chaos` 168s）。103 个真二进制用例 self-time sum 547s。

**关键判断（先测再拆）**：这些用例不是 CPU 密集，而是「起子进程 + 等 HTTP/文件就绪」。本机
`-cpu 2 -parallel 8`（模拟 CI 2 核 + 高并发）实测 **391s → 198s**；`-parallel 16` 无进一步收益
（199s）⇒ 瓶颈是**单个 job 内的串行尾部**（少数 20–64s 的等待型用例：`CLI_Cp_QuotaReservedOnSameVolume`
64s、`UploadSubdir507` 33s、`Restart_QuotaMatchesDiskTruth` 30s）与 job 数，**不是并行度**。

**两个改动**：

1. **按主题拆两段**（互斥且并集 = 全集，已用 `go test -list` 逐名核对 45 + 58 = 103）：
   - `E2E (real binaries)` ← `TestE2E_CLI_*` / `TestCLI_*` / `TestUserVolumeCLI_*` /
     `TestRouteSmoke_*` / `TestVolumeStateCache_*`（45 例）；
   - **新增** `E2E (rest)` ← 全集减 A 段（58 例），用 `TEST_SKIP` 表达「不是 A 段」——
     比正向列全量名字更稳：**新增用例自动落到 B 段**，不会因忘记登记而漏跑。
2. **去掉 chaos 重复跑**：`make test-e2e` 跑 `./test/...` 会带上 `test/chaos` 包，而那 2 个
   `TestChaos_*` 已由独立 `chaos` job 跑 ⇒ **一直在两个 job 里重复**（ubuntu 25.4s / windows 168s）。
   B 段 `TEST_SKIP` 里同时排除 `TestChaos_.*`。

本机实测（`-cpu 2 -parallel 8`）：

| 段 | 用例数 | 耗时 |
| --- | --- | --- |
| A（CLI + route smoke） | 45 | **103s** |
| B（其余） | 58 | **146s** |
| 拆分前全量 | 103 | 198s（含 chaos 重复） |

⇒ wall 由「全部之和」变为 `max(A, B)`，且两段各占一台 runner。

**Makefile 新增**：`TEST_RUN=<regex>`（只跑匹配）与 `TEST_SKIP=<regex>`（跳过匹配），二者可组合。

## 9. 第六轮：cache 与 server 拆开（2026-12-02）

**背景**：第五轮后 wall 407s，关键路径 = `SonarQube` 启动点（等 5 个测试 job）+ 自身 132s。
其中 `Test Heavy Server (race)` 267s（cache + server 合跑 252s）是 needs 里最长的一个。

**关键判断（先测再拆）**：cache 与 server 都是 `-race` 下的 CPU/IO 重包，合跑时会互相抢核。
本机实测（同一台机器）：

| 组合 | `-cpu 2`（模拟 CI 2 核） | `-cpu 4` |
| --- | --- | --- |
| `pkg/volume/cache` 单独 | **63s** | 108s |
| `pkg/server...` 单独 | **116s** | 138s |
| 两者同 job（`-p 2` 并行） | **172s** | 174s |
| 两者 `-p 1` 串行（对照） | 251s | — |

⇒ 合跑 ≈ 两者之和（172 ≈ 63+116），说明**同一台 runner 上它们不重叠**；拆开后 wall = max(63,116)。

**改动**：`test-heavy-server` 只留 `pkg/server(/.*)?`（22 包），新增 `Test Heavy Cache (race)` 跑
`pkg/volume/cache`（1 包）；windows 侧对称新增 `Test Heavy Cache (windows, race)`。
覆盖各写一份（`heavy-cache.out` / `heavy-server.out`），Sonar `needs`/下载同步；
`ci-docs-only.yml` 同步两个同名占位。

**包集合校验**：cache 1 + server 22 = 23，与拆分前完全一致；两段交集 0（`comm -12` 实测）。

## 10. 第七轮：合并 Build 矩阵（真正瓶颈是并发 slot，不是 job 时长）

**关键认知转折**：前六轮一直在压缩「单个 job 的时长」，但实测发现**并发 slot**才是主导项。

| run | 并发情况 | 非 Sonar 最大排队 | wall |
| --- | --- | --- | --- |
| `46724725781`（只 1 个 run 在跑） | 无争抢 | **+5s** | **407s** |
| `46800146067`（同机 8 个 run 并发） | slot 打满 | **+270s** | 680s |
| `46799108782` | 中度 | +226s | 592s |

⇒ GitHub Free/Pro 是**账号级 20 个并发 job**（跨仓库共享），本 workflow 已 21 个 job 实例
（e2e 2×2 + build 3 + 其余 14）⇒ 与别的 run 同时跑时**必然排队**。**减少 job 实例数** 比继续
拆 job 对 wall 更有效（同一时段并发多时，再快的 job 也要排队）。

**改动（唯一无争议的重复劳动）**：`build` 矩阵 3 job → **1 job**。依据：
1. 原矩阵里 `make build-all` 用的是 `$(RAW_GO) build`（**不带 GOOS/GOARCH**）⇒ 三次都在编
   host（linux），是完全相同的 ~38s × 3；
2. 交叉编译本身 3 × ~51s，串行 153s，**远低于关键路径**（400s+），并行无收益；
3. job 实例 21 → 19。

**实测**（本机）：三平台 `build-ci` 串行 2m34s + `build-all` 38s —— 单 step 即可覆盖，
不再需要矩阵。

## 11. 第八轮（仅基线记录）：2026-12-02 实测，未改 workflow

本轮目标是把 CI 关键路径再压一档，但实测后判断**当前风险/收益比不佳**，只记录基线，不改 workflow。

**run `46812883723`（master，单 run 独占）时间线**：

| 事件 | 时刻（相对创建） |
|---|---|
| run 创建 | 0s |
| 首个 job 启动 | +46s |
| windows job 首批启动 | +84s（Test Heavy windows） |
| windows job 末批启动 | +238s（E2E real windows） |
| **最后一个业务 job 结束** | **+451s（7m31s）** |
| SonarQube 启动 | +454s |
| 估计 run 完成 | ≈ +630s（10m30s，含 Sonar 约 3 分钟） |

**观察**：

1. **windows job 共 6 个**（Test / Test Heavy / Heavy Cache / Heavy Server / E2E real / E2E rest），
   启动时间跨 **154s**（+84s → +238s）⇒ 是 §10 结论的再现：受**账号级并发 slot**限制排队，
   而非 job 时长。
2. 最晚结束的是 `E2E (real binaries) (windows)`（+451s），它本身只跑 213s，**238s 是排队**。
3. SonarQube `needs` 全部重 job（§ci.yml:558），因此 Sonar 必然从 +451s 起跑。

**为什么本轮不改**：

- 按 §10 的结论，进一步压缩只能**减少 job 实例数**（合并 `E2E real`+`E2E rest` 或
  `Heavy Cache`+`Heavy Server`，各减 2 实例）。但这两组当初拆开正是为并行执行慢的包
  （§5/§9），合并后单 job 时长上升，**净收益必须多 run 对比才能确认**——本地无法模拟
  账号级 slot 争抢，凭推测改属于「用未实测的假设做架构决策」（本仓已有教训）。
- Sonar 收窄 `needs` 可省 ~2 分钟，但会失去「有 job 失败就不跑 Sonar」的保护。

**后续若要动，建议步骤**（供接手者）：

1. 选一个并发空闲时段跑基线（记录 `started_at - created_at` 的排队量）；
2. 只改一组（先合并 `E2E real`+`E2E rest`，因为它俩无共享状态、合计仅 103s+~150s）；
3. 对比 3 个 run 的 wall 与排队量，再决定是否动第二组；
4. 任何改动后必须确认 `Test Heavy*` 未逼近 `timeout-minutes`。

## 12. 第九轮：删掉 test job 里重复的 `go vet`（实测等价 + 省 med 38–40s/job）

**先证明"重复"，再删。**

### 等价性实测

往 `pkg/server` 注入一个 printf 参数不匹配的临时文件，两个门禁同时报错：

```
go vet ./pkg/server/          → zz_vetprobe.go:7:22: fmt.Sprintf format %d has arg "not-a-number" of wrong type string
golangci-lint run ./pkg/server → zz_vetprobe.go:7:22: printf: fmt.Sprintf format %d ... (govet)
```

且 `.golangci.yml` 的 `govet` **额外开了 `shadow`**（比裸 `go vet` 更严）⇒ `Lint` job 的
`golangci-lint` **严格覆盖** `make vet`；`test` / `test-windows` 里的 `go vet` 步骤是纯重复。

**还要证明「windows-only 文件不会漏」**（否则删 windows job 的 vet 就丢了覆盖）——实测两轮：

1. 在 `pkg/leader/lock_windows.go`（`//go:build windows`）注入 printf 错误 ⇒ 在 **ubuntu 上**跑
   `golangci-lint run ./pkg/leader/` **照样报**（`govet`）——golangci-lint 会分析全部 build tag 的
   文件，不受 host GOOS 限制；
2. 在子 module `pkg/volume/ext/baidupcs/exec_group_windows.go` 注入同类错误 ⇒ 在该 module 目录内
   跑 `golangci-lint run ./...` **也报**（`make lint-all` 逐 module 执行）。

⇒ `Lint` job（`golangci-lint ./...` + `make lint-all`）已完整承担 windows-only 文件的 vet 覆盖，
`test-windows` 的 `go vet` 可安全删除。

### 实测收益（CI 最近 15 run 的 `go vet` 步骤）

| 平台 | min | med | max |
| --- | --- | --- | --- |
| ubuntu | 15s | **38s** | 47s |
| windows | 0s | **40s** | 47s |

删掉后 `test`（p50 118s）与 `test-windows`（p50 158s）各少一个步骤；**门禁强度不变**
（Lint 是必检项且更严）。

### 本轮**没做**的（附数据）

`Test Heavy (race)`（单包 secretdata，p50 229s）按用例二分：本机 `-cpu 4` 全包 608s、402 用例
sum **7156s**（并行度已高）；贪心二分两半各 3578s，A 组（220 例）单跑 **293s** ⇒ 拆两 job 各
~290s，与现在单 job 229s **无收益**（同 §12 教训：包内并行已饱和）。且最慢单例
`TestInspect_TraceTree_NodeBudget` 单跑 1m30s 是造 200 文件后遍历的**真实工作量**，无"纯浪费"。

## 13. 复用手法

- **先分类**：`排队慢`（并发/配额问题，改 dependabot/矩阵/并发度）vs `执行慢`（改测试夹具 /
  拆 job）。两者对策完全不同，混在一起改会各改一半。
- **单例自证**：定位到具体用例后，用 `go test -run '^TestX$'` 单跑计时（实测：
  baidupcs 包 293s → 单例 290s ⇒ 99% 在一条用例里）。
- **注入而非拉长**：等待类断言一律「注入短窗口」，绝不放宽生产默认值（与
  `docs/testing/virtual-time-conversions.md`、R14/R63 门禁一致）。
- **变异验证**：注入型改动同样要保持「能变红」——如 baidupcs 用例把 adapter 的 Stat 改成可见 ⇒
  必须红（实测已命中）。
- **别只看总时长**：`-race` 与 `-coverprofile` 都改变 go test 缓存 key，第二遍必重跑
  （`docs/archive/ci-throughput-optimization-series.md` §关键认知 1）。


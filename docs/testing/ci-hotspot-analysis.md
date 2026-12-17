<!--
Copyright 2026 The Cocomhub Authors. All rights reserved.
SPDX-License-Identifier: Apache-2.0
-->

# CI 高耗时步骤的深度剖析（2026-12-02）

> 上一轮（[ci-optimization-summary.md](./ci-optimization-summary.md)）讲的是**流程/结构**优化：
> wall 830s → 494s。本文回答另一个问题：**剩下的时间是「测试太多 / CPU 占用大」的真实成本，
> 还是「测试用例本身有问题」造成的浪费？**
>
> 结论先说：**是真实计算成本，不是用例缺陷 —— 但其中约一半是「测试用了生产级 KDF 强度」
> 这个可以（且应该）改的取舍**。下面全部为实测数据。

## 1. 方法

```bash
# 同机（20 核开发机）用 GOMAXPROCS=4 模拟 CI ubuntu-latest 的 4 核
go test -count=1 -race -cpu 4 -cpuprofile cpu.out ./pkg/volume/secretdata/
go tool pprof -top -cum cpu.out        # 累计归因
go tool pprof -top cpu.out             # 自身耗时（flat）
```

对比矩阵（同一台机器、同一份代码，只改一个变量）：

| 变量 | 用途 |
| --- | --- |
| `-race` vs 无 | 量化 race 检测器成本 |
| 真实 scrypt vs `mockkdf`（HKDF） | 量化 KDF 成本 |
| `-parallel 1/4/16` | 判断「并行度是否已饱和」 |
| 单例 `-run '^TestX$'` | 判断「单条用例是否异常」 |

## 2. 核心数据：secretdata 包（`Test Heavy (race)`，CI p50 229s）

### 2.1 四个变体的 wall（本机 4 核，全包 415 个测试）

| 配置 | wall | 相对 |
| --- | --- | --- |
| 无 race | **51s** | 基准 |
| **-race（= CI 现状）** | **205s** | +154s |
| -race + mock KDF | **93s** | −112s（vs 205s） |
| -parallel 1 / 4 / 16 | 385s / 151s / 147s | 并行到 4 已饱和 |

### 2.2 CPU 归因（profile 总 792.97 CPU-秒 ÷ wall 205s = **3.9×**）

**3.9× 意味着 4 核已经打满**：不是「在等待」，是真的在算。

| 项 | CPU-秒 | 占比（of 793） |
| --- | --- | --- |
| `runtime._ExternalCode`（syscall / IO） | **308.4** | 38.9% |
| `scrypt`（`smix`/`blockMix`/`salsaXOR` 合计） | **~160** | ~20% |
| race 运行时（`racecall`+`racecalladdr`+`raceread`+`racewrite`） | **~160** | ~20% |
| 其余（hash/GC/调度） | ~165 | 余 |

### 2.3 KDF 是最大单点：**4429 次 scrypt 派生**

在 `shardseal.DeriveKey` 加了临时计数器（仅分析，未提交）跑全包：**4429 次**。

- 每次 **25.9ms**（profile：`DeriveKey` 累计 114.9 CPU-秒 / 4429）
- ⇒ **115 CPU-秒**，占全包 CPU 的 14.5%，且是全包 **wall 的 56%**
- 交叉验证：把 KDF 换成 `mockkdf`（HKDF ≈ µs）后 wall 205s → **93s**（−112s，与 115 CPU-秒吻合）

### 2.4 这些 KDF 调用的来源（关键！）

`pkg/volume/secretdata` 已有 `deriveCache`（LRU 64，同 salt 只派生一次），**但它救不了**：

| 来源 | 说明 |
| --- | --- |
| **每文件随机盐** | 生产设计要求每文件独立盐 ⇒ 每写一个文件就是一次新派生（缓存必然 miss） |
| **容器 meta 加密** | 每次 `ensureContainer`/`encryptMetaBlob` 还各再一次 `deriveBytes` |
| **测试构造 65 处未指定 `Algorithm`** | 手写 `Options{...}` 的 163 处里有 **65 处**没写 `Algorithm:` ⇒ 走**生产默认档 scrypt（N=2^14）**，而不是包内已有的轻量 `testAlgo` |

**这就是"用例问题"的准确形态**：不是断言写错，而是**测试替身选择不当** ——
包内已有 `mockkdf`（`testAlgo`，注释明确写着"仅派生轻量化，加密仍走真实 AES-GCM"），
但 65 个用例仍用默认档去测「配额 / 列举 / 改名 / 审计 / 索引」这类**与 KDF 强度无关**的行为。

### 2.5 但**不能**一刀切改成 mock —— 有 10 个用例必须用真实 scrypt

做了一次**全量替换实验**（16 个文件 37 处 `Options` 全部注入 `Algorithm: testAlgo`）后跑全包：
**wall 228s → 93s，但恰好 10 个用例失败**：

```
TestNewFS_AlgorithmResolutionFailFast              ← 断言「空算法默认 version=5 收敛档」
TestDeterministic_GoldenTree                       ← golden 目录树逐字节比对
TestDeterministic_SameNameDifferentParentsIdentical ← 断言「同名目录在不同父下 meta 密文完全一致」
TestDeterministic_SameContentDifferentPathsShareChunk
TestDeterministic_DedupPoolParity / BackendIndependent / OperationSequenceParity
TestDeterministic_RestartParity / TwoVolumesSameSecretAreByteIdentical / ErasureParity
```

⇒ 这 10 个正是**"加密确定性与算法档位"的守门用例**，必须保留真实 scrypt。

**精确口径**：65 处未指定 `Algorithm` 的用例中，**实测只有 10 处**在替换后失败 ⇒
**其余 55 处可安全换 mock**（不是按名字猜，是按"替换后是否红"实测出来的）。
所以正确做法是**按用例语义分类**，而不是全量替换（见 §5）。

## 3. 同类问题的第二处：`pkg/server` 的封装卷夹具

`pkg/server` 的 23 个封装卷用例（`TestWrapper*`）走 `nestedSecretWrapper.Build`
→ `secretdata.NewBackend(...)` **未指定 Algorithm** ⇒ 真实 scrypt。

| 配置 | wall |
| --- | --- |
| `-race` | **43.5s** |
| `-race` + mock KDF | **25.3s**（−42%） |
| 无 race | 17.1s |

这些用例测的是「配额记账 / 根目录列举 / 移动 / 软删」**与 KDF 无关**的链路 ⇒ 换成 mock 是安全的
（只影响派生速度，AES-GCM 仍真实）。

## 4. 结论：是真实成本，但有一半是可以省掉的真实成本

| 问题 | 回答（有数据） |
| --- | --- |
| 测试数量太多？ | **是，但不是主因**。secretdata 415 个用例 sum 2022s，但并行度 13.8× ⇒ 单条平均只有 0.5s |
| CPU 占用大是真耗时？ | **是**。CPU 总 793s / wall 205s = **3.9×**（4 核打满），`-parallel 4→16` 无改善（151→147s）|
| 用例有问题？ | **部分是**：65 处 `Options` 用了生产默认 KDF 档，其中**约 55 处与被测行为无关**（配额/列举/改名/审计/索引），可以且应该用包内已有的 `mockkdf`。另有 10 处必须保留真实 scrypt |
| 有「固定等待」类浪费吗？ | **基本没有**。包内 18 个串行用例合计仅 8s；最慢单例单跑 38s 是真实 IO+scrypt，不是 sleep |
| race 检测器值不值这个钱？ | **值**，但要知道它占 **~20% CPU / +154s wall**（51s→205s）。这是本仓"竞态检出"的唯一手段，不建议删 |

## 5. 可落地的改进（按收益/风险排序）

| # | 改动 | 预期收益 | 风险 |
| --- | --- | --- | --- |
| 1 | `pkg/server` 的 `nestedSecretWrapper.Build` 用 `mockkdf` | `Test Heavy Server (race)` p50 168s → ~130s；`(windows)` 同步 | 低（该夹具不测 KDF） |
| 2 | `pkg/volume/secretdata` 中 **55 处**与 KDF 无关的 `Options` 补 `Algorithm: testAlgo` | 全包 205s → **~120s**（估算：115 CPU-秒 × 55/65） | 中（需逐条确认断言不涉算法档位） |
| 3 | 保留 10 个「确定性/档位」用例的真实 scrypt，并在文件头写明「此处必须真实 KDF」 | — | 无（防回归） |
| 4 | 把「测试不得使用生产默认 KDF 档」做成 archcheck 门禁（R66，白名单） | 防回潮 | 低 |

> **不做**：进一步降低生产默认档（N=2^14）—— 那是安全参数，已被用户 2026-10-03 明确裁定。

## 5.1 落地结果（2026-12-02 实测，同一台机器 `-race -cpu 4`）

| 包 | 改动前 | 改动后 | 说明 |
| --- | --- | --- | --- |
| `pkg/volume/secretdata` | **205s**（复测 228s） | **117s / 125s**（两次） | 49 处补 `Algorithm: testAlgo` |
| `pkg/server` | **83s**（`TestWrapper*` 子集 43.5s） | **83s**（子集已降到 25.3s→本次 5.9s） | 封装卷夹具 `nestedSecretWrapper.Build` 换 mock |
| `cmd/sproxy` | 97.8s | 97.8s | 未改（其 62s 单例已在上一轮单独分析过，属真实装配工作量） |

保留真实 KDF 的 8 处（`test_kdf_real_tier.tsv`）：`TestNewFS_AlgorithmResolutionFailFast`、
`newParityVolume`（确定性家族共享夹具）、`TestDeterministic_{BackendIndependent, ErasureParity,
DedupPoolParity}`、`writeOneFileWithChunks` / `writeOneFile` / `writeOneFileRec`（依赖真实派生耗时的可见性窗口）。

**门禁 R66** 保证不回潮（变异 4/4 命中），见 `docs/gates.md`。

## 6. 复盘：这一轮之前为什么没发现

前 9 轮都在看 **job 级 / 包级**耗时（`ok  pkg 228s`），把 229s 当成"这个包就是慢"，
直接导致两次错误决策：

1. `Test Heavy` 拆两段（#1444）→ 后来发现打包内并行已饱和（#1472 关闭）；
2. 反复尝试"拆 job"来摊薄它。

**教训**：**包级耗时必须再往下钻一层到 CPU profile + 单例计时**。
如果第 1 轮就先看 profile，会立刻看到 `scrypt` 占 20% CPU、4429 次派生，
就不会把精力花在拆 job 上（拆 10 次 job 也省不掉 115 CPU-秒的计算）。

## 6. 第二轮深挖：e2e（`test/`）的两处**固定等待**

第一轮（§1–§5）找的是 CPU 与 KDF。e2e 段则是**纯等待**，且两处都属"用例写法"而非真实工作。

### 6.1 windows 上 shutdown 白等 3s（每一项用例）

`test/e2e_test.go` 的 `startSPROXYServe` cleanup 逻辑：

```go
if runtime.GOOS != "windows" {            // ← Windows 不发信号
    cmd.Process.Signal(os.Interrupt)
}
select {
case <-done:
case <-time.After(3 * time.Second):       // ← 于是必然等满 3s 才 Kill
    cmd.Process.Kill()
}
```

Windows 没有可用的优雅信号（`os.Interrupt` 在该平台无效），所以**每个用例的 cleanup 必然
白等 3.0s**。实测（`-parallel 1`，排除并行摊薄）：

| 场景 | 修复前 cleanup | 修复后 cleanup |
| --- | --- | --- |
| 单次 cleanup | **3.01s** | **8–29ms** |

被测用例数：e2e-rest 58 例 + e2e-CLI 45 例 = **103 例**。修复：

```go
if runtime.GOOS == "windows" {
    cmd.Process.Kill()
    waitOnce.Do(func() { cmd.Wait() })
    return
}
```

### 6.2 断言 507 的用例白等 30s（配额排队）

`pkg/quota.DefaultWaitTimeout = 30s`：容量"能放下但当前不够"时 `WaitReserve` 会**排队等满 30s**
才返回 507。`TestE2E_UploadSubdir507` 单例实测：

| 段 | 耗时 |
| --- | --- |
| startup | 5.7s |
| 第一次上传（200） | 11ms |
| **第二次上传（507）** | **30.001s** ← 就是这段排队 |
| cleanup | 6.6ms |

e2e 跑真实二进制，无法传 `RegisterRoutesOpts.QuotaWaitTimeout` ⇒ 新增一个**只收短值**的 env 口子
（`cmd/sproxy`）：

```go
// 仅当解析成功且**严格小于** DefaultWaitTimeout 时生效；否则返回 0（= 生产 30s）。
func e2eQuotaWaitOverride() time.Duration { ... }
```

`test/e2e_test.go` 启动子进程时注入 `SPROXY_E2E_QUOTA_WAIT=200ms`。

**为什么不会放松配额语义**：只接受 `< 30s` 的注入 ⇒ 生产误设也只能让等待**变短**（更早 507），
不会放行任何超额写入。四个配额用例修复后仍全绿且仍断言 507：

| 用例 | 修复前 | 修复后 |
| --- | --- | --- |
| `TestE2E_UploadSubdir507` | **39s** | **10s** |
| `TestE2E_QuotaCap507` | 9.6s | 8.2s |
| `TestE2E_QuotaFull_WaitsThenSucceeds` | 12.5s | 12.0s |
| `TestE2E_QuotaClientStorageFull` | 8.4s | 8.9s |
| `TestE2E_Restart_QuotaMatchesDiskTruth` | — | 41.8s（仍全绿） |

### 6.3 结果（本机 `-cpu 2 -parallel 2`，模拟 CI windows runner）

| 范围 | 修复前 | 修复后 | 变化 |
| --- | --- | --- | --- |
| 全量 `./test/`（103 例） | **480s** | **221s** | **−259s（−54%）** |
| e2e-CLI 段（45 例） | 225s | 124s | −45% |
| e2e-rest 段（58 例） | 272s | 197s | −27% |

### 6.4 结论

e2e 的高耗时里，**约一半是"用例写法带来的固定等待"**，不是真实工作量：
- windows cleanup 3s/例（平台差异未处理）；
- 配额排队 30s/例（测试未注入短超时）。

⇒ 与前一轮（KDF 档位）是同一类问题：**测试替身/夹具的默认值沿用了生产级参数**。
检查清单（以后写 e2e 时先问）：① 清理路径是否在目标平台真的有等待；② 断言失败的用例是否
在**等待成功路径的超时**。

## 7. 第二轮 e2e 深挖：546s 里还有什么（2026-12-02）

上一轮（§6）修掉 windows cleanup 3s 与 507 等待 30s 后，继续按「拆段 + 单例 + 逐条命令」下钻。

### 7.1 发现：`SPROXY_E2E_QUOTA_WAIT` 只注入了**一处**，restart 族群漏了

上一轮只在 `startSPROXYServe` 里加了 `cmd.Env`，但 `test/e2e_restart_harness_test.go` 的
`restartEnv.boot` 与 `e2e_extra_test.go` / `e2e_federation_test.go` 的内联 `exec.Command`
**各自起进程**，环境没带过去 ⇒ `TestE2E_Restart_QuotaMatchesDiskTruth` 仍要 **41.8s**。

修法：抽 `e2eServerEnv()` / `e2eServerEnvQuota(wait)` 统一入口，所有起 sproxy 子进程的地方一律调用。
实测 `TestE2E_Restart_QuotaMatchesDiskTruth` **41.8s → 13.4s（−68%）**。

### 7.2 不是所有用例都能缩短：两类必须保持生产语义

| 用例 | 为什么不能短等待 |
| --- | --- |
| `TestE2E_QuotaFull_WaitsThenSucceeds` | **它就是在验证「排队」本身**（配额不足 ⇒ 请求挂起，释放后被唤醒）。短等待让它退化成「立刻 507」，用例直接红（实测 207ms 返回 507 被断言抓住）|
| restart 族群（kill9 恢复/续传/账本） | 注入短等待后 `TestE2E_Restart_CloudDownloadResumesAfterKill9` 在全包并行下**更容易失败**（实测 3 次里 2 次红）⇒ 这些用例观察的是耐久性时序，不该被改变 |

⇒ 最终设计：`restartEnv.quotaWait` **默认空 = 不注入（生产 30s）**，只有明确「只关心最终
507/成功、不关心排队时长」的用例（`TestE2E_Restart_QuotaMatchesDiskTruth`）显式置短值。
`TestE2E_QuotaFull_WaitsThenSucceeds` 显式置空。

### 7.3 实测结果

| 范围（`-cpu 2 -parallel 2`，模拟 CI windows runner） | §6 后 | 本节后 |
| --- | --- | --- |
| 全量 `./test/` 连跑 3 次 | 243–309s（且偶发 flake） | **212s / 237s / 152s（3/3 全绿）** |
| `TestE2E_Restart_QuotaMatchesDiskTruth` | 41.8s | **13.4s** |

### 7.4 顺带记录的 flake（未复现，未改代码）

全包并行下偶发（基线也会，非本次引入）：
`TestE2E_Restart_CloudDownloadResumesAfterKill9`（`未观察到 Range 续传`）、
`TestE2E_CLI_Audit_SecretVolumeChain`（任务详情 `audit` 为空）。
两者**单独跑必过、连跑 3 次全绿**，判定为并行负载下的时序 flake，与本节改动无因果
（基线代码同样复现），按纪律记入台账而不是靠改断言糊过去。

### 7.5 通用教训

**「统一入口」是这类问题的根因**：同一件事（起 sproxy 子进程）散落在 4+ 个文件里各自
`exec.Command`，任何"测试环境注入"都只覆盖到其中一处。修法是抽
`e2eServerEnv()`/`e2eServerEnvQuota()` 并**全量替换**——而不是在每个调用点再补一行。

## 8. UI E2E：23.2s 的固定 sleep 换成轮询（2026-12-03）

`UI E2E Tests` 是当前关键路径的最后一段（CI run 46936833780 中 job 318s，其中
`Run UI E2E tests` **205s**）。按「90% 耗时来自前 66 个用例」的分布下钻，最大的三项：

| 用例 | 改前 | 其中固定等待 |
| --- | --- | --- |
| `TestV2Shell_RouteThemeAndEntry` | 39.0s | — |
| `TestEvents_AutoRefreshAfterDelete`（旧页用例，已随旧页删除） | 30.4s | — |
| `TestV2I18n_NoChineseAnywhereInEnglish` | 29.4s | **28.8s** |
| `TestV2I18n_ChromeFullyTranslatedAndReversible` | 22.6s | **23.2s（超总时长 = 全在等）** |

### 8.1 根因：切语言后「固定等 N 毫秒」

两个用例都是「16 个路由/分区 × 切 zh→en→zh」的矩阵，每格固定等
`450+150+650+550 = 1800ms` / `300+500+300+350 = 1450ms`。

探针（`zz_probe_i18n*_test.go`，跑完已删）实测**真实稳定时刻**：

```
files  enSettle=78ms backSettle=64ms     overview=70/66  tasks=71/67  issues=68/65
audit  =66/67  volumes=68/65  cache=67/66  config=67/65  notify=66/67  verify=68/65
access =67/64  mesh=65/67     hub=65/3020(见下)  shares=65/68
轮询总耗时 = 5095ms（原固定等待 16 × 1450 = 23200ms）
```

⇒ 每次切换实际 **65~78ms** 就稳定，固定等 650ms 是 **8~10 倍浪费**。

### 8.2 修法：`settleTo` / `settleStable` 轮询

- `settleTo(fn, pred, maxMs)`：切语言后轮询到 `pred` **连续 3 次成立**（≈60ms 稳定）即返回；
- `settleStable(fn, maxMs)`：没有「应为 0」这类硬判据时，用**读数连续 3 次不变**判稳定；
- 分区切换也移到 Go 侧（`click` + `WaitForFunction(分区可见)`），去掉 JS 内 `sleep 350ms`；
- 顺带把 `TestV2I18n_DynamicSubtitleTranslatedAndPreserved` 的 2×650ms 也换成 `settle`。

### 8.3 ★ 换轮询必须同时补的防假绿断言（本轮最关键的判断）

固定 sleep 有一个隐形作用：**"等够久"隐含保证 DOM 已渲染**。改成轮询后，
如果条件写成 `() => true`，DOM 还没渲染时第一轮就「稳定」，中文基线 = 0，
随后英文读到 0 处中文 ⇒ **断言通过但什么都没检查**。

所以：

1. `settleStable` 内部要求 `cur !== '[]'`（读数非空）才算稳定；
2. 两个用例都补了 Go 侧前置断言 `if got.ZhNo == 0 { t.Fatalf("中文基线为空……") }`。

**变异验证**（两条都命中）：

| 变异 | 结果 |
| --- | --- |
| `apply()` 开头 `return`（翻译彻底失效） | 两个用例都红 |
| 选择器改成 `.zz-no-such-element`（中文基线为空） | 红，报「中文基线为空 —— 英文断言会变成假绿」 |

### 8.4 实测

| 范围 | 改前 | 改后 |
| --- | --- | --- |
| `TestV2I18n_NoChineseAnywhereInEnglish` | 29.4s（其中 28.8s 等待） | **3.5s** |
| `TestV2I18n_ChromeFullyTranslatedAndReversible` | 22.6s（其中 23.2s 等待） | **3.5s** |
| `TestV2I18n_DynamicSubtitleTranslatedAndPreserved` | 2.8s（2×650ms） | **1.5s** |
| 全量 `web/e2e`（168 例） | 359s | **190s（−47%）** |

连跑 3 次全绿（190.7s / 195.2s / 189.6s）。

### 8.5 顺带发现但**没有**改动的问题（如实记录）

1. **`hub` 分区切回中文少 1 处**（`backSettle=3020ms`，实测 `zhNo=27 → backNo=28`）：
   多出来的是空态文案「没有已注册节点」，属**异步数据回来后才渲染**的正常差异，
   不是 i18n 缺陷。原用例断言 `ZhNo == BackNo` 之所以能过，是因为固定等 900ms 后
   恰好数字相等——这条断言本身是**脆弱的**（依赖渲染时序）。改为轮询后仍按原判据
   （数字相等）通过，说明当前时序下稳定；但没有改成"子集包含"以免掩盖真实丢字。
2. **`web/e2e` 只有 12/169 用例 `t.Parallel()`**，其余标注 `// sproxy:serial:`。
   实测放开到全并行会直接 panic（`registry: 后端类型 "secretdata" 的静态 schema 重复登记`）
   ——多个用例各自注册同一个全局后端类型。这是**真实的设计约束**，不是遗留懒惰，
   故本轮不动；要提速需先把「per-test 后端类型名」或「注册表分实例」做进 `pkg/volume/registry`。
3. `TestV2Shell_RouteThemeAndEntry` 41.8s / `TestEvents_AutoRefreshAfterDelete` 30.7s（旧页用例，已随旧页删除）
   是**真实交互 + 多次页面导航**（前者 100+ 断言一条长链路），未发现固定等待，本轮不动。

### 8.6 通用教训

**固定 sleep 是「性能 + 正确性」双重债务**：
- 性能上，实测稳定只需 65–78ms，等 650ms 是 8–10 倍；
- 正确性上，它把「DOM 未渲染」伪装成「断言通过」，一旦换成轮询就暴露出来
  ⇒ **换轮询时必须同时补「基线非空」的前置断言**，否则会把假绿换成另一种假绿。

## 9. 关键路径换人：test-heavy(ubuntu) 的 -race 是最后一个 gate（2026-12-03）

### 9.1 先纠正一个方法论错误：fuzz 的「-cpu」对 fuzz 引擎无效

前几轮我都用 `-cpu N` 模拟 CI runner。**这对 `go test -fuzz` 是无效的**：fuzz 引擎的
worker 数取的是 `GOMAXPROCS`，不是 `-cpu`。本机 20 核 ⇒ 20 workers，CI ubuntu-latest 4 workers
（日志 `now fuzzing with 4 workers` 实证）。用 `-cpu 2` 测出来的 fuzz 数字全部偏乐观。

正确做法：`GOMAXPROCS=N`，或 Windows 上用 `start /affinity <mask> /wait /b` 绑核（能同时
约束 `GOMAXPROCS` 的自动推导，最接近真实 runner）。

### 9.2 fuzz 不在关键路径上，且不能并行化

- `Fuzz (bounded)` end=473s，而 wall=581s ⇒ **它不决定 wall**（Sonar 才决定）。
- 「9 个目标拆成 3~4 路并行」实测 229s→91s，但**总 execs 从 2770 万降到 207 万（−93%）**：
  `-fuzztime` 是**每目标的总时长**，并行只是让每个目标拿到的 CPU 变少，覆盖强度断崖式下降。
  这是拿安全换速度，**不做**。

### 9.3 fuzz 日志里的「0/sec」是 Go 引擎在 minimize，不是 hang

追加探针逐条跑了 GOCACHE 里 181 条语料，`ParseEntries` 全部 <3s 返回（slow=0/181）。
`execs` 在某一行之后恒为 0 是 Go fuzz 命中 new interesting 后进入 **minimize** 阶段
（默认 60s 上限），属正常行为。**不要**把它当成缺陷去修。

### 9.4 真正的关键路径：`test-heavy(ubuntu)` 决定 Sonar 起点

近 12 次成功 run 的分解：

| 项 | 均值 | 占 wall |
| --- | --- | --- |
| `maxStart`（排队 + 最早 job 起跑） | 312s | **59%** |
| `tail`（Sonar 段，`wall − maxStart`） | 212s | **41%** |
| wall | 524s | |

Sonar 的 5 个 needs 里 `test-heavy` 结束最晚（end=395s，其余 203/226/299/340）⇒ **它决定
Sonar 起点 = 决定 wall**。而 `test-heavy` 恰好是 `pkg/volume/secretdata` 的 `-race` 重包。

### 9.5 落地：ubuntu 的 test-heavy 去掉 `-race`，竞态检出由 windows 变体承担

| 本机真 4 核 + `-coverprofile`（CI 同形 `make test` 命令） | 中位 |
| --- | --- |
| `-race` | **129s** |
| 无 `-race` | **49s（2.5× 差距）** |

**竞态检出完全不丢**，两条硬依据：

1. 同名 windows 变体 `Test Heavy (windows, race)` **仍带 `-race`**；
2. `pkg/volume/secretdata` **全包无平台专属测试**（唯一 build tag 是 `slow`，不进常规运行）
   ⇒ 同一批断言在 windows 上照样在 `-race` 下跑一遍。

这也是 Makefile 里 `TEST_GORACE` 注释**原本就写明**的用法（"竞态检出由另一个带 -race 的
job 保留"），此前只是没有把这个包接上。

预估：`test-heavy` end 395s → ~281s，Sonar 起点由 `test-submodules`(340s) 接管，
wall 约减 55s。

### 9.6 被数据否决的两项（不要重复尝试）

1. **`-parallel 8`**：早期单跑看到 secretdata 162s→135s（−17%），但**严格交替 A/B**
   （都带 `-coverprofile`，真 4 核，4 组）中位只差 **−1.7%**（122.3s vs 120.2s）⇒ 噪声级别，
   不回本。已在提交前回退。
2. **精简 `parityMatrix`**（40 MiB→10.7 MiB，去掉 big.bin / 1MiB / 4MiB 档）：全包 3 次
   114–123s vs 基线 113–120s ⇒ **无收益**（这些用例是 `t.Parallel()`，矩阵大小不是瓶颈，
   瓶颈是 `-race` + syscall IO：profile 显示 `runtime._ExternalCode` 41%）。

### 9.7 通用教训

- **先确认「谁在关键路径上」再优化**：fuzz 273s 看着很大，但它 end=473s < wall=581s ⇒
  优化它对 wall 收益 0；而 test-heavy 只有 189s，却因为它决定 Sonar 起点而完全踩在关键链上。
- **测 fuzz 必须用 `GOMAXPROCS`/affinity**，`-cpu` 无效；否则会得出"并行 40% 收益"的错误结论。
- **日志里的「0/sec」不一定是卡死**：Go fuzz 的 minimize 阶段就是这样，先验证再动手。

## 10. test-submodules：装配层也在付真实 KDF（2026-12-03）

改完 §9 后关键路径换到 `test-submodules`（Sonar 的 5 个 needs 里 end 中位 282s，最晚）。
它的 `go test all sub-modules` 步骤实测 **201s**（job 225s）。

### 10.1 20 个模块的耗时极不均衡（真 4 核 + `-race` + coverprofile）

| 模块 | 耗时 |
| --- | --- |
| **cmd/sproxy** | **81–94s** |
| cmd/sclient | 35s |
| pkg/tunnel/mesh | 23s |
| pkg/state/ext/mongo | 18s |
| pkg/volume/ext/pikpak | 16s |
| pkg/volume/ext/baidupcs | 14s |
| 其余 14 个 | 1–12s |
| 合计（串行） | 276s |

⇒ wall 由「最长模块 + 尾部排队」决定，不是总和。

### 10.2 `SUBMODULE_JOBS` 3 → 6

严格交替 A/B 3 轮（真 4 核，CI 同形）：3 路中位 **116.9s** → 6 路 **110.3s（−5.6%）**，
逐对 −9.9% / −2.1% / −4.7%；8 路回升（106.8s 但方差更大）⇒ 取 6。
这 20 个是**独立 go module 进程**（等待型为主），超订阅比欠订阅好。

### 10.3 ★ 主要收益：`cmd/sproxy` 的装配层也在付真实 KDF

`cmd/sproxy` 81–94s 里，单例 `TestSetupSecretBackends_ConfigSecretdata_Assembled` 就占 **51s**，
CPU 采样显示 **17% 在 scrypt 派生**（`shardseal.DeriveKey`）。

根因与 §6 的 `pkg/volume/secretdata` **完全同族**，但 R66 门禁此前只扫
`pkg/volume/secretdata` ⇒ **装配层不受管**。这些用例装配 `Type: "secretdata"` 卷来验证
「装配成功 / 路由可寻址 / 密文落盘 / 配额」，与 KDF 档位无关。

修法（两处，都是既有机制，无新语义）：

1. `cmd/sproxy/main_test.go` 的 `TestMain` 注册 `mockkdf.RegisterMockAlgorithm()`；
2. 夹具里的 secretdata 卷 `Extra` 加 `"algorithm": mockkdf.MockAlgorithmName`
   （生产经 `secretdataOptionsFromVolume` 读 `extra.algorithm`，所以**不用改生产代码**）。

**实测（GOMAXPROCS=1 绑 1 核 ⇒ wall ≈ CPU，消除调度噪声）**：
**162s / 104s → 96s / 68s（CPU 减约 38%）**。4 核交替 A/B 中位 110.9s → 96.9s（−12.6%）。

### 10.4 门禁扩面（R66）——含一个被变异暴露的设计缺口

只把夹具改 mock 而不扩面，等于**留下装配层这个后门**。扩面时踩到并修掉两个问题：

1. **键口径变了**：登记表原本是 `<文件名>	<函数>`，扩到多目录后必须带**目录前缀**
   （`pkg/volume/secretdata/xxx_test.go`），否则同名文件会撞键 —— 登记表已整体加前缀。
2. **★ 只设「逐目录下限」拦不住「整行删掉某目录」**：第一版我给每个目录单独设
   `minFiles`，但把 `cmd/sproxy` 整行从清单删掉时，那一层**没有下限可违反** ⇒ 门禁静默变绿
   （实测变异确认）。修法是加**独立事实源** `testKDFRequiredDirs`：必需目录不得缺席。

变异 4/4 命中：

| 变异 | 结果 |
| --- | --- |
| 删掉 `cmd/sproxy` 整行 | 红（必需扫描目录缺失） |
| 清掉夹具的 `Algorithm:` | 红（漏检该处） |
| 登记表改成不存在的函数 | 红（陈旧登记） |
| 去掉 `TestMain` 的 mock 注册 | 红（算法未注册 / 用例失败） |

### 10.5 通用教训

- **「同一问题在别的层重复出现」要主动去找**：§6 修的是包内测试，§10 是装配层——
  同一个 `Options` 语义、同一个门禁盲区，只不过扫描面写死了一个目录。
- **门禁的「扫描面下限」要能拦住「整个层消失」**：逐元素下限只能防「元素被改窄」，
  防不了「元素被删」。需要独立清单 + 集合差异断言。
- **测 CPU 类收益用 `GOMAXPROCS=1` 绑单核**：wall ≈ CPU，噪声从 ±20% 降到 ±5%，
  4 核下的交替 A/B 会被调度方差淹没（本轮 A/B 单对差异 +21.7% / −18.9% / −22.8% 就是例证）。

## 11. 上一轮修得不彻底：R66 的两个维度缺口（2026-12-03）

§10 合并后复查 `cmd/sproxy` 发现它**仍是 116–150s**——说明 §10 的修法只覆盖了一半。

### 11.1 缺口一：只扫 `Options{...}`，不扫「卷声明」

R66 原判据只认 `secretdata.Options{...}` 字面量。但装配层的写法是**卷声明**：

```go
{Name: "vault", Type: "secretdata", Extra: map[string]any{
    "target": "main/vault-area", "secret_url": "secrets://keys/datakey",
}}
```

它经 `secretdataOptionsFromVolume` 读 `extra.algorithm` ⇒ 缺键即生产默认档，但**门禁看不见**。
#1564 给 8 处补了 `algorithm` 后，`TestSetupSecretBackends_ConfigSecretdata_Assembled`
里仍有 4 个子用例的 `vault` 声明没写 ⇒ 该单例 **51.6s**（scrypt 占 CPU 采样 19.6%）。

补齐后：

| 指标（本机 `-race`） | 前 | 后 |
| --- | --- | --- |
| `TestSetupSecretBackends_ConfigSecretdata_Assembled` | **51.6s** | **1.9s（27×）** |
| `cmd/sproxy` 全包 | 116–150s | **26–30s** |
| `make test-cover-all SUBMODULE_JOBS=6`（4 核 affinity） | 中位 110s | **84–91s** |

### 11.2 缺口二：函数名正则只认 ASCII —— 中文命名的测试整段不被扫描

原正则 `([A-Za-z0-9_]+)`。而本仓存在 `func TestReconcileScanPresets_包装卷翻译到基础卷(t *testing.T)`
⇒ **这些函数整段不进扫描**，门禁依旧全绿。修法：改 `[^\s(]+`。

**这条缺口的特殊性**：把正则改回 ASCII 时，**判据本身不会红**（因为函数体里已无违规）——
只有「扫描器识别面」自测能抓到。所以新增 `TestR66_FuncRegexRecognizesNonASCIINames`
（仿 `TestSerialGateRegexRecognizesTestForms` 的既有模式）。

### 11.3 变异矩阵（本轮新增 3 项，全部命中）

| 变异 | 结果 |
| --- | --- |
| 删掉 `cmd/sproxy` 整行扫描目录 | 红（必需目录缺失） |
| 删掉卷声明里的 `algorithm` | 红（维度 ③ 命中，报「secretdata 卷声明缺 algorithm」） |
| 函数名正则退回 `[A-Za-z0-9_]+` | 红（**仅** `TestR66_FuncRegexRecognizesNonASCIINames` 命中） |
| 已修但未删/改的 4 处（block_rules / 3 个 scan_prefix） | 显式补 `algorithm` 并注明「本用例不构造后端」 |

### 11.4 附带发现（已记 flake 台账 P 条）

`make test-cover-all SUBMODULE_JOBS=6` 在重负载下偶发
`TestRunServer_HubEnabledBootstrapsCreds: server did not shut down within 5s`
（单跑 3 次全绿 4.3–5.3s）⇒ 固定 5s 预算 + 20 module 并发的 B 类。已登记为待复现，
修法候选是接 `testutil.ScaleTimeout`（**不是**单独调大常量）。

### 11.5 通用教训

**「修完要让门禁能拦住同类回归」——否则修的是现象，不是能力。**
§10 我只补了 8 处 `algorithm` 却没检查「门禁的判据是否覆盖这类写法」，
于是同一个问题在半数子用例上活了下来，还多花了一轮。
判断「门禁够不够」的方法：**把修复回退掉，门禁必须红** —— 本轮就是对 4 处逐一做了这个检验。

## 12. 当前关键路径已收敛到 Sonar，剩余两项需要决策（2026-12-03）

`#1576` 与 `#1578` 合并后的实测（run 47078270585，20/20 pass）：**wall 385s**（基线 830s）。

### 12.1 结构：只剩两段串联

```
Test Sub-Modules (end 212s) → SonarQube (start 215, dur 170s) → wall 385s
```

其余 job 都已在非关键路径上：`Fuzz` end 364、`UI E2E` end 343、`Test Heavy (windows)` end 281。
⇒ **再优化它们对 wall 收益为 0**（这是 §9 那条教训的第二次应用）。

### 12.2 Sonar 170s 的成分（不可再省的部分）

| 步骤 | 耗时 | 可压缩性 |
| --- | --- | --- |
| `actions/checkout`（`fetch-depth: 0`） | **23s** | 见 12.3 |
| `SonarQube Scan` | **136s** | 见 12.4 |
| Quality Gate check | 6s | 需要 |

Scan 内部（PR run，逐 sensor）：

| sensor | 耗时 |
| --- | --- |
| `GoSecuritySensor` | **48.4s** |
| `Code Quality and Security for Go` | **37.7s** |
| `JavaScript/TypeScript/CSS` | 9.3s |
| Go Cover | 1.2s |
| 其余（IaC/Python/HTML/CPD/SCM…） | 合计 < 3s |

⇒ **Go 两端 86s，占 scan 的 63%**，扫描 2856 个 Go 文件（含 ~1400 个 `_test.go`）。

### 12.3 选项 A：`fetch-depth: 0` → 浅克隆（省 ~15s）

`ui-e2e` 等 job 用默认 depth=1，checkout 只要 5–9s；Sonar 的全历史 checkout 是 23s。

**但这会牺牲 SCM blame**：浅克隆下 `git blame` 对旧行失败 ⇒ Sonar 只能把「无法归属的行」当新代码，
**New Code 口径会失真**（当前 gate 已 `continue-on-error`，但 issue 的 new-code 归因是人工评审依据）。
⇒ 属**语义降级**，需要人工决定，不能单方面改。

### 12.4 选项 B：把 `_test.go` 移出 Sonar 分析（省 ~40s）

若把 `sonar.test.inclusions` 里的 `**/*_test.go` 移到 `sonar.exclusions`，Go 两端可省近半（~40s）。

**但这与现行裁定冲突**：`sonar-project.properties` 明确写着「TEST 文件仍参与 issue 分析，但只关心
bugs/vulnerabilities」（2026-10-05 用户裁定）。移出 = **放弃测试文件的 bug 检测**，
属能力削减，必须用户裁定。

### 12.5 选项 C：拆 `test-submodules`（需同步 ruleset）

单 job 20 模块在真 4 核（含 `-coverprofile`）实测：`SUBMODULE_JOBS=6/8` 均 ~67s，**已饱和**
（尾部模块 `cmd/sclient` 42s、`cmd/sproxy` 30s，其余合计 <20s）。

拆两段（9 个重模块 / 11 个轻模块，各 JOBS=4 并行跑）实测 **51s / 22s** ⇒ 单段 51s vs 单 job 67s，
**仅省 ~16s**（因为单 job 的 6 lane 已接近尾部模块成本）。CI 上按同比例估 ~35s。

**代价**：新增一个 job 名 ⇒ 该 job **不在 ruleset 必检清单里**，失败不阻塞合并。
用户已明确「ruleset 等最后统一同步」，所以这一项**暂时不做**（不做「不受门禁保护的测试 job」）。

### 12.6 结论：本轮到此为止，剩余收益需要决策

| 候选 | 预估收益 | 需要什么 |
| --- | --- | --- |
| A 浅克隆 | ~15s | 接受 blame / New Code 归因降级 |
| B 排除 `_test.go` | ~40s | 推翻 2026-10-05 的「测试文件仍查 bugs/vuln」裁定 |
| C 拆 submodules | ~16–35s | 同步 ruleset 必检（用户已推迟） |

**不建议**在没有上述裁决的情况下继续动 Sonar / submodules —— 三个选项都在削减信号或降低门禁保护，
不属于「纯工程优化」。

### 12.7 本批次总账（2026-12-02 → 12-03，8 个 PR）

| PR | 内容 | 关键指标 |
| --- | --- | --- |
| #1506 | 测试 KDF 档位（secretdata） | `Test Heavy (race)` 229s → 167s |
| #1517 | e2e windows 3s + 配额 30s 白等 | 本机 e2e 480s → 221s |
| #1526 | 配额等待注入收敛单入口 | e2e-rest windows 250s → 182s |
| #1531 | UI E2E 固定 sleep → 轮询 | `web/e2e` 359s → 190s |
| #1554 | test-heavy(ubuntu) 去 `-race` | 该 job 175s → **31s**；wall 581 → 443s |
| #1564 | 装配层 mock KDF + SUBMODULE_JOBS=6 | submodules −5.6% |
| #1576 | R66 补「卷声明 / 非 ASCII 名」两维 | `cmd/sproxy` 116–150s → **26–30s**；wall 474 → **385s** |
| #1578 | 40 个中文函数名 → ASCII + 门禁 R69 | 命名合规（并消除 R66 的漏检面） |

**wall：830s（11-25~12-01 基线，234 样本）→ 385s（−54%）。**

## 13. 裁定 B 落地：测试文件移出 Sonar 分析（2026-12-03）

用户选择 **B**（把 `_test.go` / `*.test.js` 移出 Sonar），接受「放弃 Sonar 对测试文件的
bug/vuln 检测」这一代价。

### 13.1 改动（`sonar-project.properties`）

原口径（2026-10-05 裁定）：
```
sonar.tests=.
sonar.test.inclusions=**/*_test.go,**/*.test.js
sonar.test.exclusions=test/**,tools/**
```
⇒ 测试文件被**标记为 TEST** 但仍参与 issue 分析（只关心 bugs/vulnerabilities）。

新口径（裁定 B，2026-12-03）：
```
sonar.exclusions=test/**,tools/**,scripts/**,build/**,.claude/**,.pi/**,.trae/**,.cursor/**,**/*_test.go,**/*.test.js
```
并删除 `sonar.tests` / `sonar.test.inclusions`（测试文件已在 exclusions 里，保留会让部分
scanner 版本回落默认测试目录引入噪声）。

> **注意**：原文件里 `sonar.exclusions` 出现**两次**（第二次是测试三件套的注释段里重复赋值），
> 属性文件后者覆盖前者 ⇒ 实际生效的是第二次那行（不含测试排除）。本次合并为**单一键**，
> 顺带消除这个隐患。

### 13.2 扫描面变化（实测文件数）

| | Go 文件数 |
| --- | --- |
| 旧口径（含 `_test.go`） | **2860** |
| 新口径（仅生产代码） | **1050（−63%）** |

Sonar 日志口径：`167 folders (2856 files) to be analyzed` → 预计约 **1050**。

### 13.3 实测结果（CI run 47088443814，已合并 `dd512af68`）

**比预期好得多——Go 安全性分析的收益是决定性的：**

| 指标 | 前（run 47078270585） | 后（run 47088443814） |
| --- | --- | --- |
| `files indexed` | 3409 | **1519** |
| Go 待分析文件 | 2856 | **1050（−63%）** |
| `Sensor Code Quality and Security for Go` | 37.7s | **4.6s（−88%）** |
| `Sensor GoSecuritySensor` | **48.4s** | **4ms（−99.99%）** |
| JavaScript/TypeScript | 9.3s | 9.2s（不变） |
| `SonarQube Scan` 步骤 | 136s | **57s（−58%）** |
| `Analysis total time` | 2:06 | **0:48** |

**`GoSecuritySensor` 从 48.4s 掉到 4ms**：该传感器（SonarCloud 的 taint analysis / 数据流安全
分析）在本仓**只对 `_test.go` 中的调用图产生工作量**——生产代码里几乎没有从外部输入到
sink 的路径（输入都经 `pathguard`/`validate` 归一），所以移出测试文件后它无事可做。
这是事先没料到的：我原以为它主要扫生产代码。

### 13.3b wall 为什么没同步下降（如实说明）

`SonarQube job` 从 170s → **85s**，但**那次 run 的 wall 是 439s，比之前的 385s 更高**。
原因不在 Sonar 而在别的 job 抖动（同 run 内 `Test Heavy (windows, race)` dur=326s、
`Test Sub-Modules` dur=284s，均高于此前中位），且 Sonar 起点由 `test-submodules`(287s)
而非 Sonar 自身决定。

多 run 对照（`submod` = Test Sub-Modules dur，`scan` = SonarQube Scan 步骤）：

| run | submod | scan |
| --- | --- | --- |
| 47087121736（master, 前） | 191s | 179s |
| 47082599030（前） | 186s | 168s |
| 47082880006（前） | 238s | 125s |
| 47083302588（前） | 191s | 180s |
| 47084865277（前） | 200s | 268s |
| **47088443814（后）** | 284s | **57s** |

⇒ **scan 的降幅确定（多 run 中唯一 < 100s 的值，且 sensor 级归因清晰）**，
但 wall 的波动（±100s）来自 GitHub runner 分配与 SonarCloud 服务端负载，单 run 对比不足以
证明 wall 收益。需在 master 上积累若干 run 后再看中位。

### 13.4 代价与替代保障（为什么可以接受）

放弃：Sonar 对测试文件的 bug/vulnerability 检测。

替代（全部已在 CI 必检里）：
| 保护 | 覆盖测试文件的问题 |
| --- | --- |
| `-race`（Test / Test Heavy* / E2E） | 数据竞争 |
| `internal/archcheck`（70+ 门禁） | 架构分层、命名（R69）、KDF 档位（R66）、能力矩阵（R67）等 |
| `go vet` + `golangci-lint`（Lint job） | 常规静态缺陷（含 govet/staticcheck 对测试文件） |
| E2E / Chaos / Fuzz | 真实链路行为 |

实测依据：旧口径下测试文件的 Sonar bugs/vulnerabilities 长期为 **0**，该保护从未产出独立发现。

### 13.5 与 A / C 的关系

- A（浅克隆）：**不做** —— 会让 `git blame` 对旧行失败，New Code 归因失真。
- C（拆 submodules）：**待 ruleset 同步后再评估** —— 实测只省 ~16–35s，且新 job 不在必检里。

### 13.6 B 落地后关键路径重新收敛（后续优化方向）

Sonar 从 170s → **85s** 后，`SonarQube` 不再是「长尾巴」，wall 的决定权回到
**`test-submodules` 的结束时刻**（它是 Sonar `needs` 里最晚的一个）：

```
Test Sub-Modules (end ~190–290s) → [+ 排队] → SonarQube (85s) → wall
```

⇒ 后续只有两条路，且都受同一个前置约束（ruleset 同步）：

| 方向 | 手段 | 前提 |
| --- | --- | --- |
| 缩短 submodules | 拆两段 job（实测 51s/22s vs 单 job 67s） | 新 job 名需进 ruleset 必检 |
| 缩短 submodules | 单 job 内提并发（已饱和：JOBS 6/8 均 ~67s） | — |

另注：`Test Heavy (windows, race)` 在部分 run 达 326s（与 submodules 同量级），
`Fuzz` 稳定在 300s 左右 —— 两者目前**都不在** Sonar 的 `needs` 里，只影响 wall 的上界。
若将来 submodules 降到 100s 以下，它们会变成新的关键路径 ⇒ 届时需评估
`Fuzz` 按目标拆 job（拆 job 不降低 fuzz 强度，与「同 runner 多 lane」不同）。

## 14. submodules 的第三个 KDF 泄漏点（cmd/sclient）+ 为什么它的剩余成本是「构建」

### 14.1 又一个同族泄漏：`cmd/sclient` 的 sealfile 用例付生产 scrypt

R66 此前只扫 `pkg/volume/secretdata` + `cmd/sproxy`。`cmd/sclient` 的
`TestResolveSealfileReadName` 通过 **`newSealfileFS(dir, secret, "", bp)`** 装配真实 secretdata 卷
（`secretdata.Options` 写在生产文件 `sealfile.go` 里，所以「扫 `_test.go` 的 Options 字面量」看不见它）。

| 指标（本机 `-race`） | 前 | 后 |
| --- | --- | --- |
| `TestResolveSealfileReadName` 单跑 | **4.75s** | **0.11s（43×）** |
| 同上，全包并发下 | **17.2s** | ~0.4s |
| `cmd/sclient` 全包 **CPU 工作量**（-v 逐例求和） | 138.1s | **118.3s（−19.8s）** |

修法：`cmd/sclient/main_test.go` 的 `TestMain` 注册 `mockkdf.RegisterMockAlgorithm()` +
该用例显式传 `mockkdf.MockAlgorithmName`。

R66 补**第三个维度**：位置参数式构造调用（`newSealfileFS(...)`）的实参里**不得出现裸空串**
（= 落到生产默认档）。变异命中：把 `algo` 退回 `""` ⇒ 红
（`cmd/sclient/sealfile_test.go:335 ...（secretdata 构造调用的算法参数为空串）`）。

### 14.2 ★ 关键发现：submodules 剩余成本**主要是构建**，不是测试

从 CI 日志按 `=== cover <mod>` 到 `ok <mod>` 的时间差拆解（run 47088443814，JOBS=6）：

| | 值 |
| --- | --- |
| 各模块**测试耗时**求和 | **132s** |
| 各模块**开工到完成**墙钟求和（lane-seconds） | **1352s** |
| 差值（构建 + CPU 争用） | **1220s ≈ 90%** |
| 6 lane 折成实际 wall | ~225s（步骤实测 252s） |

⇒ **测试只占约 10%，其余是编译/链接**。

### 14.3 冷缓存 vs 暖缓存：单模块 4.4×

本机实测（`pkg/volume/ext/pikpak`，`-race + -coverprofile`，4 核）：

| 条件 | 耗时 |
| --- | --- |
| 暖 GOCACHE | 24–31s |
| **冷 GOCACHE**（独立 `GOCACHE` 目录） | **106s** |

冷缓存的构建产物约 200MB（仅这一个模块）。20 个模块每个都要把 root module + 依赖以
`-race -cover` 重编一遍。

### 14.4 为什么本机暖缓存 67s、CI 251s

`actions/setup-go` 的缓存 key 是 `setup-go-<OS>-<arch>-go-<ver>-<go.sum hash>`：
go.sum 不变 ⇒ **命中**且**命中后不再保存**（GitHub 行为），所以缓存会随源码演进**逐渐变旧**，
未命中率不断上升。CI 日志显示 `Cache Size: ~438 MB` —— 对「全仓 `-race` 构建缓存」而言偏小
（本机冷构建单模块就 200MB）。

⇒ **剩余最大的一块是 Go 构建缓存命中率**，不是某个测试。

### 14.5 为什么本轮**没有**动缓存（留作决策）

「加 `actions/cache` 显式缓存 GOCACHE」看起来是显而易见的下一步，但它有确定的代价：

1. **每次 run 都要保存**（key 含 `github.run_id` 才能不断预热）⇒ 保存步骤本身 20–40s，
   加在**关键 job** 上等于白赚；
2. GitHub 单仓缓存上限 **10GB**，每个 run 存一份构建缓存会挤掉其它缓存（含 Playwright 浏览器等）；
3. key 不含 sha 就不会保存（与现状相同），含 sha 则每次都存 —— 两个选项都不是纯收益。

⇒ 与 A / B / C 同类：**这是需要权衡的资源取舍**，不是「纯工程优化」。本轮只把实测数据留档，
不在没有裁定前改动。

### 14.6 本轮落地（可验证部分）

`cmd/sclient` 的 KDF 修复 + R66 第三维扩面。这是本轮唯一**确定且无副作用**的收益：
- 单例 43×、整包 CPU −19.8s；
- 顺带把「测试不得付生产 KDF」这条约定覆盖到第三个目录。

## 15. 构建缓存实验：净收益 −219s（已落地）

### 15.1 实验设计（先定判据，再测）

在 `test-submodules` 上显式缓存 `~/.cache/go-build`，key **固定**为 `gobuild-<os>-exp1`
（只写一份缓存，不按 run 增殖，保护 10GB 配额）⇒ 同一个 PR 的两次 run 分别测到冷/暖两相。

判据（事前写定）：
| 结论 | 条件 |
| --- | --- |
| 采纳 | 暖 run 的 `go test` 比冷 run 少 ≥60s，且 restore+save < 40s |
| 否决 | 净收益 < 20s，或缓存体积 > 6GB |
| 折中 | 20–60s：只对 master 保存 |

### 15.2 结果（PR #1590，两次 CI run）

| 步骤 | 冷（miss） | 暖（hit） |
| --- | --- | --- |
| Restore | 0s | **9s** |
| `go test` | **245s** | **36s（−209s，6.8×）** |
| Save | 7s | 0s（跳过） |
| **job 合计** | 293s | **74s（−219s）** |

缓存归档体积 **437 MB**（GitHub `Cache Size: ~437 MB` 实证），远小于单仓 10GB 配额。

⇒ 三条判据全部满足（远超 60s、额外开销 9s、「体积」只有 437MB）⇒ **采纳**。

### 15.3 落地设计

抽成复合 action `.github/actions/go-build-cache/action.yml`（避免 16 处重复）：

- **restore 在所有 Go job**（16 个，`sonar`/`ui-e2e` 无 Go 构建除外）；
- **save 只在 master，且每个 OS 只有一个 writer**：
  - Linux → `test-submodules`（编译全部 20 个 module，覆盖面最广）
  - Windows → `test-heavy-windows`
- key：`gobuild-<os>-<go.sum hash>-<sha>`，`restore-keys` 前缀回退到「同一 go.sum 下最近一次保存」
  ⇒ 缓存**每次合并都被刷新**，不会像 `setup-go` 那样只在首次保存后逐渐变旧；
- 单一 writer 的理由：多 job 用同一 key 并发 `actions/cache/save` 会因「key 已存在」失败；
- **restore / save 两步都 `continue-on-error: true`**：缓存是**纯优化**，任何失败都不得让
  job 变红。restore 侧同样需要 —— 实测过存储后端 `BlobNotFound` 404 抖动让 restore 步失败、
  整个 job 变红（2026-12-09 补齐；此前只保护了 save 侧）。同样的保护用在 sonar sensor 缓存与
  playwright 浏览器缓存上（后者因 `actions/cache@` 的隐式 save 是 post 步骤无法单独声明，
  已拆成 `actions/cache/restore` + `actions/cache/save` 两步，命中时跳过 save）。

### 15.4 与 setup-go 自带缓存的关系

两者**并存**（setup-go 缓存 `GOMODCACHE` + 部分 build cache，本 action 缓存 `GOCACHE` 全量）。
实测 setup-go 的归档也只有 438MB ⇒ 它显然没有覆盖 `-race + -cover` 的构建产物
（本机对应目录 46GB，单模块冷构建就 200MB），所以两者叠加是必要的。

### 15.5 预期效果

`test-submodules` 从 256s 量级降到 ~75s ⇒ Sonar 起点大幅提前，wall 预计从 330s 降到
**~200s 量级**（具体以 CI 实测为准，需在 master 积累若干 run）。

### 15.6 采纳过程中踩到的两个坑（都已修，且都值得记住）

**坑 1：`actions/cache` 的 `path` 参与缓存 version hash。**
第一版把 paths 写成两行（Linux + Windows 各一条，不存在的自动忽略）：

```yaml
path: |
  ~/.cache/go-build
  ~/AppData/Local/go-build
```

结果升级后**所有历史缓存都不命中**（run 47107060206 的 restore 报 `Cache not found`，
submodules 又回到 253s）——因为 version hash 由 paths 计算，多一个路径就换命名空间。
改为按 OS 取**单值**：

```yaml
path: ${{ runner.os == 'Windows' && '~/AppData/Local/go-build' || '~/.cache/go-build' }}
```

**坑 2：缓存让 CI 更快，暴露了一个「靠墙钟竞速」的隐患测试。**
命中缓存后 `pkg/tunnel/mesh` 的 `TestDialSmart_CacheCandidateGone` 失败：
`缓存应指向 direct, got "relay"`。根因不是缓存损坏构建（Go 构建缓存按内容寻址，
不可能产出错误代码），而是**该用例用 `delay: 1ms` vs `delay: 5ms` 的墙钟差决定谁先拨通**；
机器更快更空闲时两个 `time.After` 的唤醒顺序会翻转。

> 这是一个**有价值的信号**：性能优化会让「依赖时序的测试」更容易暴露。
> 修法不是 rerun，而是给 `fakePath` 加 `gate`/`gateDone` 通道把顺序变成**确定性**
> （两条路径 `delay` 都设为 0，胜者只由 gate 决定）。变异验证：去掉 relay 的 gate
> ⇒ `-count=6` 两用例共 **8 次失败**。已登记 flake 台账 Q 条。

### 15.7 结论

| 决策点 | 结论 |
| --- | --- |
| 是否采纳 | **采纳**（净收益 −219s，判据三条件全满足） |
| restore 范围 | 全部 16 个 Go job |
| save 范围 | 只在 master，且每 OS 单一 writer（Linux=`test-submodules`，Windows=`test-heavy-windows`） |
| 缓存体积 | 437MB（单仓 10GB 配额内） |
| 附带修复 | `TestDialSmart_*` 去掉墙钟依赖（flake 台账 Q） |

### 15.8 ★ 落地后实测发现一个真缺陷：save 跑在 build **之前**

合入 #1590 后观察 master 与各 PR：缓存**确实跨 PR 生效**（跨分支 `Cache hit for restore-key`），
但**收益远小于实验值**：

| 观测 | 值 |
| --- | --- |
| master 的 `test-submodules` 耗时 | 275s / 220s / 222s / 233s / 163s / 193s（**没有**降到 ~75s） |
| PR run 恢复 master 缓存后的 `test-submodules` | 242s / 286s / 270s（≈ 无缓存时的 253s） |
| `gobuild-Linux-*` 缓存体积 | 恒为 **264MB**（实验期是 437MB），且多份条目体积一模一样 |

**根因**：把 restore + save 放在**同一个** `mode: both` 调用里，而那个调用位于
`setup-go` 之后、测试步骤**之前** ⇒ save 把**刚恢复的旧缓存原样存回去**，新构建产物一个都
没进去。于是缓存体积恒定、内容永不刷新，PR 恢复后仍要重编 ~220s。

**修法**：writer job 拆成两次调用 ——
- 测试步骤**之前**：`mode: restore`
- 测试步骤**之后**：`mode: save`（并加 `success()`，失败/取消不存）

### 15.9 缓存能否跨 PR 生效（用户提问的实证回答）

**能，且已在实测中生效。** GitHub 的缓存作用域规则是：一次 run 可以恢复
**当前分支**与**默认分支（master）**的缓存。本仓 save 只发生在 master ⇒
任何 PR 都能通过 `restore-keys` 前缀命中最近一次 master 合并保存的条目。

实测证据（三个不同分支的 PR run 都命中同一个 master 条目）：

```
run 47121104243 feat/dialog-contract      Cache hit for restore-key: gobuild-Linux-...-18ed1d62298e7a
run 47120827601 feat/cache-doctor-anchor  Cache hit for restore-key: gobuild-Linux-...-18ed1d62298e7a
run 47119408326 fix/tag-exists-external   Cache hit for restore-key: gobuild-Linux-...-18ed1d62298e7a
```

⇒ 「合并是否更能利用缓存」的答案是 **是**：save 只在 master，所以**只有合并才会刷新缓存**；
合并越频繁，缓存越新、命中越准。但这不必是精确匹配 —— Go 构建缓存按**包内容**寻址，
master 缓存来自别的 commit 时，未变的包照样命中，只有改过的包需要重编。

代价：每次 master 合并会多一份条目（Linux ~264MB + Windows ~130MB，修好 save 后 Linux 会接近
437MB）⇒ 约 10–20 次合并就会顶到单仓 10GB 上限，GitHub 按 LRU 淘汰（可能挤掉 Playwright 浏览器
缓存，某个 PR 的 UI E2E 会慢一次，随后自愈）。若要控制，可定期删旧 `gobuild-*` 条目。

### 15.10 缓存上限治理：日桶 key + 定期裁剪（2026-12-03 第十轮）

修复 save 顺序后缓存开始真正生效，但也暴露了新问题：**单仓配额是 10GB 硬限**，
而实测已用到 **9.69GB / 10GB**（54 条）：

| 前缀 | 条数 | 占用 | 说明 |
| --- | --- | --- | --- |
| `setup-go-*` | 14 | **4815 MB** | key 只含 go.sum hash ⇒ go.sum 一变就多一份，**从不清理** |
| `gobuild-*` | 15 | 3412 MB | 本轮新增（每次 master 合并一份） |
| `ms-playwright-*` | 6 | 1647 MB | key 含 playwright-go 版本 |
| `golangci-lint.cache-*` | 19 | 47 MB | 很小 |

若放任不管，GitHub 会按 **LRU 淘汰**——把真正需要的条目（构建缓存 / 浏览器）踢掉，
表现为「明明配了缓存却突然变慢」的不可控抖动。⇒ 需要**两条互补机制**。

#### 机制 ① 日桶 key（限制新增速率）

`key: gobuild-<os>-<go.sum>-<UTC 日期>`：

- 当天第一次 master 保存后，当日其余 run **精确命中** ⇒ `actions/cache/restore` 的
  `cache-hit=true` ⇒ **跳过 save**（hit 状态经 `GITHUB_ENV` 传给后面那次 save 调用，
  因为 restore / save 是两次独立的 action 调用，拿不到彼此的 outputs）
  ⇒ 每 OS **每天最多新增 1 条**（Linux ~441MB + Windows ~130MB）；
- 跨天时 `restore-keys` 前缀回退到**昨天**的条目 ⇒ 仍然暖启动，只少一天的增量
  （Go 构建缓存按包内容寻址，未变的包照样命中）。

#### 机制 ② 定期裁剪（硬上限）

新增 `.github/workflows/cache-prune.yml`（每天 03:17 UTC + 手动 dispatch，`permissions: actions: write`），
按「前缀 + OS」分组保留最新 N 条：

| 前缀 | 每 OS 保留 | 理由 |
| --- | --- | --- |
| `gobuild-` | 2 | 日桶 ⇒ 今天+昨天，跨天回退仍暖启动 |
| `setup-go-` | 1 | key 只含 go.sum hash ⇒ 旧条目对应旧依赖树，**永远用不到** |
| `ms-playwright-` | 1 | key 含 playwright-go 版本 ⇒ 同上 |
| `golangci-lint.cache-` | 4 | 很小（0–13MB）；有 root 与 web/e2e 两变体，各留 2 |

**用真实缓存清单干跑的结果**：删除 **43 条**，释放 **7.78 GB** ⇒ 9.69GB → **~1.9GB**。
稳态预算 ≈ gobuild 1.1GB + setup-go 0.7GB + playwright 0.6GB + golangci 0.05GB ≈ **2.5GB**，
给未来（新依赖版本、benchmark 数据等）留足 7GB 余量。

#### 为什么删这些是安全的

- `setup-go-*` / `ms-playwright-*` 的旧条目 key 含旧 go.sum / 旧 playwright 版本 ⇒
  **不会被任何当前 run 命中**，纯占位；删掉后若真需要会重新下载（模块 ~10–30s、浏览器 ~32s）；
- `gobuild-*` 保留今天+昨天；更旧的只是「更陈旧但可用」的副本，删掉不影响正确性
  （Go 缓存只影响速度，不影响产物内容 —— 按内容寻址）。

#### 为什么不选另外两种做法

| 方案 | 否决理由 |
| --- | --- |
| 只加日桶、不裁剪 | setup-go/playwright 的旧条目本就无人命中，仍会顶满 10GB |
| 只裁剪、不加日桶 | 每次 master 合并都新增 571MB；一天几十次合并 → 每次裁剪前就已超限 |

## 16. 缓存到位后的新格局，以及「本地测量不代表 CI」的教训（2026-12-03）

### 16.1 结构：wall ≈ Sonar 起点 + Sonar 自身

缓存生效后（run 47139636350，wall 471s）：

```
start  dur   end   job
   24  306   330   Fuzz (bounded)
   30   87   117   Test Sub-Modules        ← 缓存生效（曾 256s）
   42   95   137   Test (ubuntu, +Vault)
   50   80   130   Test Heavy (race)
  105  110   215   Test Heavy Cache (race) ← Sonar 的 5 个 needs 里最晚 ⇒ 决定 Sonar 起点
  63  137   200   Test Heavy Server (race)
  253  217   470   SonarQube               ← Sonar 起点 253 = 215 + 38s 排队
```

⇒ `wall = max(needs end) + 排队 + Sonar 自身`。**优化其他 job 的时长对 wall 收益为 0**
（除 Sonar 之外最晚的是 UI E2E 382s / windows heavy 369s，都不在 needs 链上）。

Sonar 自身 217s 拆解：`checkout 43s`（`fetch-depth: 0`）+ `Scan 161s` + `Gate 6s`。
Scan 的历史波动 57–161s 属 **SonarCloud 服务端负载**，不可控；`checkout` 23–43s 属 runner IO 抖动。

### 16.2 ★★ 教训：Windows 本机测量对 Linux runner **不可代表**

我原本判断 `pkg/server`（`test-heavy-server`，CI 162s）里也有 KDF 泄漏（确实有 9 处
`secretdata.Options` 缺 `Algorithm:`），于是照既有 playbook 加 `mockkdf` —— **结果毫无收益**。

用 Windows 本机 `-cpuprofile` 才看清：`pkg/server` 的 46% CPU 在 `syscall`，其中
**`internal/syscall/windows.GetFileInformationByHandleEx` 30.3s** ——
Windows 上 `os.ReadDir` 会对每个目录项做一次 stat；Linux 的 `getdents` 带 `d_type`，几乎免费。
**Windows 的数字不能用来判断 Linux CI 的瓶颈。**

⇒ 改用 **WSL（Ubuntu，Go 1.27.1，`taskset -c 0-3` 绑 4 核 + `GOMAXPROCS=4`）** 做 Linux 代表性测量，
与 CI 对得上：

| 包 | WSL 4 核 -race | CI 对应 job |
| --- | --- | --- |
| `pkg/volume/cache` | **115s** | `test-heavy-cache` 110s ✓ 吻合 |
| `pkg/server`（单包） | 34.9s | — |
| `pkg/server/...`（含 20 个子包） | 87s（含编译） | `test-heavy-server` 162s（CI 冷编译） |

同时确认 `pkg/server` 那 9 处 `mockkdf` 改动**无收益且会破坏 `pkg/volume/capacity`/`pkg/cloud`
（它们没有 `TestMain` 注册）** ⇒ **已回退**，不留无依据的改动。

### 16.3 落地：`pkg/volume/cache` 115s → 56s（−51%）

`pkg/volume/cache` 的 4 个串行重用例占绝大部分，其中最大的是
`TestStore_LargePoolRestartKeepsEntriesAndAwaitingUpload`（**24.5s**，40 万条 `Put`）。

看注释才发现 40 万条的理由是「**旧实现 >64 MiB 上限**」，而这条性质**已由另一个用例独家覆盖**：
`TestStore_LoadsFileAboveLegacyByteLimit`（流式写 >64 MiB 分片并断言全量载入）。
⇒ 本用例真正的独有价值是「大池重启后 **awaiting_upload 的补传判据字段**必须完整恢复」。

改法：写入量 40 万 → **10 万**（awaiting 均匀铺开步长 16_000 → 4_000，仍是 25 条），
并在注释里写清「体积性质由另一个用例负责」，避免后人误以为可以继续降。

**实测（WSL 4 核 -race）：115s → 56–64s（−51%）**。

**变异验证**（证明降规模后仍守得住该性质）：把 `s.resolveAwaitingUpload(main, side)` 改成空操作
⇒ 该用例 FAIL（`awaiting_upload 条目必须全部恢复`）；恢复后全绿。

### 16.4 预期效果

`test-heavy-cache`：110s → ~60s ⇒ 其 end 从 215s 降到 ~165s < `test-heavy-server`(200s)
⇒ **Sonar 起点提前约 35–50s**。

### 16.5 剩余瓶颈（如实记录，均已超出「改测试」的范围）

| 瓶颈 | 量级 | 可控性 |
| --- | --- | --- |
| SonarCloud `Scan` 波动 | 57–161s | ✗ 服务端 |
| Sonar `checkout`（`fetch-depth: 0`） | 23–43s | △ 改浅克隆会牺牲 SCM blame/New Code 归因（用户已选 B 方案，未采纳 A） |
| job 启动错峰（runner 分配） | 24–109s | ✗ 账号级并发共享 |
| `test-heavy-server` 162s | — | 主要是冷编译 + 20 个子包，压测试收益有限 |

## 17. SonarCloud Scan 能缓存吗？——能，但只占 3%（2026-12-03）

用户提问「SonarCloud Scan 能做缓存吗」⇒ 先取实测拆解（run 47155247739，Sonar job 170s）。

### 17.1 逐段归因

| 阶段 | 耗时 | 可缓存 | 备注 |
| --- | --- | --- | --- |
| `actions/checkout`（`fetch-depth: 0`） | **31s** | ✗ | 全历史克隆；浅/部分克隆会牺牲 blame |
| scanner CLI 下载 | ~3s | △ | 由 `sonarsource/sonarqube-scan-action` 自行下载，不归我们管 |
| **sensor cache 下载**（11 MB） | **2.3s** | ✓ | `~/.sonar/cache`，本 PR 缓存 |
| Go analyzer | 25.4s | ✗ | 服务端已有「未变文件跳过」逻辑 |
| JS/TS analysis | 21.3s | ✗ | 真实分析（`web/static` 源码） |
| `JsSecuritySensorV2` | 16.8s | ✗ | 服务端 taint 分析 |
| `GoSecuritySensor` | 4.7s | ✗ | 服务端 |
| **Python 三件套** | **5.4s** | ✓ | 见 17.2——纯 JVM 启动开销 |
| SCM blame / CPD / 报告上传 | ~30s | ✗ | 网络 + 服务端 |

⇒ **「缓存」能拿到的只有 ~2.3s（sensor cache）+ ~5.4s（排除误纳入的 Python）**，
合计 ~8s / 170s ≈ **5%**。其余 90% 是**服务端分析**与**真实扫描**，本地缓存不了。

#### ★ 17.1b 一个差点误报的对比（方法教训）

改完后 PR 的 Sonar 从 170s 掉到 **87s**（`Scan` 121s → 52s，`Analysis total` 112s → 43s），
看数字像省了 83s——**但这是 PR-vs-master 的口径差，不是本次改动的功劳**：

| 口径 | `Scan` 耗时 |
| --- | --- |
| master push（全量分析） | 121s |
| **本 PR** | 52s |
| 其它 PR（同期对照） | 40s / 63s / 94s |

PR 分析是**增量**的：日志明确写 `Sensor EnterpriseTextAndSecretsSensor is restricted to changed files only`、
`No UCFGs have been included for analysis.` ⇒ Go/JS 的安全分析在 PR 上几乎是空的。
**要验证「排除 Python」的效果，必须比 master 对 master**（master 全量分析时 Python 三件套 5.4s 才出现）。

⇒ 纪律：**跨 PR/master 比较前先确认口径一致**（是否全量/是否增量/是否 coverage 插桩）。

### 17.2 顺手省掉 5.4s：Sonar 在给 2 个开发辅助脚本起整套 Python 分析器

`sonar.exclusions` 之前没排除 `*.py`，于是 `docs/designs/mockups/` 下 **2 个**辅助脚本让 Sonar 起了
**3.9s Python Sensor + 1.5s PythonSecuritySensor**（外加 Cobertura/XUnit/Dependency）。
本仓是 Go 项目、没有生产 Python ⇒ 直接 `**/*.py` 排除，这 5.4s 归零。

### 17.3 已落地

1. `sonar.exclusions` 追加 `**/*.py`（附注释说明实测耗时，避免后人以为误排除生产代码）；
2. sonar job 增加 `~/.sonar/cache` 缓存（key 含 sha + `restore-keys` 前缀回退，与 gobuild 同法）。

### 17.4 真正值得考虑的（未做，需权衡）

`checkout` 的 **31s** 比 sensor cache 大 13 倍。可选：
- `fetch-depth: 0` → 浅克隆：省 ~20s，但 `git blame` 对旧行失败 ⇒ New Code 归因失真（用户在
  「A/B/C 三选一」时已选 B，未采纳 A）；
- `filter: blob:none`（部分克隆）：`git checkout` 仍需拉工作树 blob，收益不确定，且 blame 依赖
  惰性网络拉取，风险高于收益 —— **未尝试**。

### 15.11 事故复盘：sonar 缓存 22 条 / 8.5GB 把配额顶爆（2026-12-04）

**现象**：治理后第二天复查缓存总量 **10.33 GB / 10GB（31 条）**：

| 前缀 | 条数 | 占用 |
| --- | --- | --- |
| **`sonar-cache-*`** | **22** | **8510 MB** |
| `gobuild-*` | 3 | 959 MB |
| `setup-go-*` | 2 | 802 MB |
| `ms-playwright-*` | 1 | 280 MB |

**两个原因叠加**：

1. **我给 sonar 缓存用了 `<os>-<github.sha>` 且 master 每次 success 就 save**
   ⇒ **每次 master 合并新增一条 ~390MB**（一天 22 次合并 = 8.5GB）。
   这正是 §15.10 给 gobuild 加日桶时**漏掉的那一类键**——同一个错误我犯了两遍。
2. **`schedule` 从未触发**：`cache-prune.yml` 上线后 24 小时内只有手动 dispatch 记录，
   `state=active` 说明不是被禁用，而是 GitHub 的 cron 在高频合并期被丢弃/延迟。
   ⇒ **「靠定时任务守配额」不可靠**。

**修法**：

1. sonar 缓存 key 改为**日桶** `sonar-cache-<os>-<UTC 日期>` + `restore-keys` 前缀回退
   ⇒ 每 OS 每天最多 1 条；`save` 增加 `steps.sonarcache.outputs.cache-hit != 'true'` 守卫
   （今日桶已存在就不再写）；
2. `cache-prune` 的保留策略加入 `sonar-cache` = **2**（今天+昨天）；
3. **触发器从「只靠 schedule」改为绑事件**：`workflow_run`（`CI` completed，且
   `head_branch == master`、`conclusion == success`）⇒ **每次 master 合并后立刻修剪**，
   `schedule` 保留作兜底。

**用真实清单干跑验证**（桩 `gh`）：删除 **20 条**、释放 **~7.7GB** ⇒ 10.33GB → **~2.6GB**。

**教训（通用）**：
- **同一个键设计错误会在下一个新键上重犯**——加日桶时只改了 gobuild，没检查同一 PR 里
  新引入的 `sonar-cache-<sha>`；
- **配额守卫不能只依赖 cron**：GitHub 的 `schedule` 在高负载/高频合并期会被丢弃，
  必须绑到确定性事件（`workflow_run`）上；
- 治理上线后**第二天要复查一次真实总量**，否则「设计好的预算」只是纸面数字。

## 18. 12-06 的 wall 暴涨到 1265s：repair/assert 用例的 blocklet 粒度太细（2026-12-07）

### 18.1 现象

12-06 的 master run wall **855–1265s**（中位 1012s），比 12-04 的 389–629s 明显恶化。
逐 job 拆解发现 **wall 完全由 `Test Heavy (windows, race)` 决定**：

| run | `Test Heavy (windows)` 的 `go test` |
| --- | --- |
| 12-04 08:50 | 169s（报文 147.6s）|
| 12-04 09:52 | 256s（报文 227.4s）|
| **12-06 20:14** | **1172s（报文 1140.5s，`-timeout=20m` 已近）** |

其余 job 正常（Sonar 174s、UI E2E 299s、Fuzz 318s）。

### 18.2 真因：两个夹具把**分块（chunk）**切到 64–128 B

`go test -v` 的 top-10 全部是 12-06/12-07 新增的 repair/assert 用例，合计 **1255s**（全包 1801s）：

| 用例 | 耗时（未修，`-v` 汇总） |
| --- | --- |
| `TestRepairMissingChunks_RepairsOnlyMissing` | **217s** |
| `TestRepairChunksFromLocalSource_BacksUpThenRepairs` | **211s** |
| `TestUpdateMetaExtra_AssertsChunks` | 118s |
| `TestAssertChunksPresent_DetectsMissing` | 90s |
| `TestAssertEntryChunksPresent_SkipsWhenNewContainersCreated` | 105s |

`writeConvMultiChunk` / `writeConvFile` 用 `Block:{random, 64, 128}` 配 **~680 KiB payload**。

**注意口径**：`BlockPolicy.Min/Max` 是**块（chunk）**大小（blocklet 由 `BlockletMin/Max` 控制），
所以这里产生的是 **约 7000 个分块**，每块一个独立 blob 文件（confine + 写 + rename），
profile 里 `deliverStaged → LocalFS.writeFileAtomic → confine/os.Rename` 占 72% 正是它。
而这两个文件断言的是**分块级**语义（哪个 chunk 缺失、只修那一个、按 chunk 名比对可见性）——
只需要「多于 1 个分块」，**不需要 7000 个**；64–128 B 是把「分块」当「blocklet」误填的粒度。

### 18.3 修法：只改两个夹具的 `Block` 策略（分块 64–128 B → 4–8 KiB）

payload / chunk 数量 / 断言全部不动。

**隔离用例 A/B（同一次会话内，各 2 次，4 核 `-race`）**：

| 用例 | 未修 | 已修 | 倍数 |
| --- | --- | --- | --- |
| `TestRepairMissingChunks_RepairsOnlyMissing` | 50.6s / 46.1s | **2.90s / 3.19s** | **≈16×** |
| `TestAssertChunksPresent_DetectsMissing` | 37.5s / 37.5s | **9.22s / 9.76s** | **≈4×** |

**整包 `-v` 汇总**（同一棵树）：用例耗时求和 **1801s → 483s（−73%）**。

> **整包 wall 未给单值**：本机当时被其它负载严重干扰，复测出现 384s / 1389s / 216s 这种离群
> （同一份代码差 6 倍）⇒ 不做单点声明。CI 才是权威度量（见 18.6 待验证项）。

### 18.4 变异验证（降粒度后仍守得住原契约）

| 变异 | 结果 |
| --- | --- |
| `assertChunksPresent` 直接 `return` | 红：`必须恰好登记 1 条缺失事项：[]` |
| `RepairMissingChunks` 改成「修全部分块」 | 红：`应只修复缺失的那块（got [0..116] want index 1）` |

### 18.5 ★ 两个测量方法教训（本轮都踩了）

1. **`git checkout -- <file>` 恢复的是 HEAD，不是「修改前」**：提交之后再 `checkout --`
   拿到的仍是含修改的版本。要做 A/B 必须显式取基线：`git show <base-commit>:<path> > <path>`。
   本轮因此先得到「无收益」的错误结论（A/B 两边其实都是修复版）。
2. **本机 A/B 必须重复 + 看区间**：同一份代码在本机测出过 384s / 1389s / 216s（差 6 倍）。
   单值差异 <30% 一律视为噪声；只有「同一会话内交替重复且区间不重叠」才算证据。

### 18.6 CI 实测确认（合并后 `af3f8cff8`）

同一台 runner 口径、相邻两次 master 成功 run 对照：

| | 合并前（`7b9b51344`） | 合并后（`af3f8cff8`） |
| --- | --- | --- |
| `Test Heavy (windows)` 的 `go test` | **815s**（报文峰值曾 1140s） | **268s** |
| 该 job 总时长 | 908s | **357s** |
| **整体 wall** | **993s** | **418s** |

合并后 wall 的末位不再是 `Test Heavy (windows)`（357s），而是 **`SonarQube`**（end 417s）——
关键路径回到「Sonar 起点 + Sonar 自身」，与 §16 的结构一致。

⇒ 也与 PR 内的隔离 A/B（4–16×）方向一致；包级 CI 降幅（815s→268s，−67%）落在
「用例耗时求和 −73%」的量级内，说明**没有额外的 CI 放大因子**。

## 19. 如何系统规避这类问题：能不能用「统一的 new」创建测试对象？（2026-12-07）

反复出现的回归都是同一形态：**测试直接手写构造参数，其中某一维沿用了「生产默认」或「随手填的极端值」，
而断言根本不关心那一维**。已发生的四例：

| 轮次 | 维度 | 误填的值 | 后果 |
| --- | --- | --- | --- |
| §6 / §10 / §14 | KDF 档位 | 省略 `Algorithm:`（默认 convergent scrypt） | 4429 次派生 / 115 CPU-秒 |
| §18 | **分块大小** | `Block.Min/Max = 64–128 B`（当作 blocklet 填） | ~7000 个 blob 文件，单例 46s，`Test Heavy (windows)` 1140s |
| §3/§7 e2e | 固定等待 | `sleep 650ms`、配额等 30s | 全量 e2e 480s→221s |
| pkg/server 夹具 | 池盘容量 | 1 MiB 池装 8 MiB 条目 | 后台淘汰把被测数据删掉（flake） |

### 19.1 结论：能，但**统一的 new 只解决一半**，必须配「构造期代价预算」

**构造函数能做的（也是最值得做的）**：

1. **把与断言无关的维度收进安全默认值** —— 测试只表达它真正关心的事
   （`newTestFS(t, payload)` 而不是 `Options{Secret, Algorithm, Block, TempDir, ...}`）。
2. **让「慢维度」必须显式 opt-in** —— 代码评审时 `WithRealKDF()` / `WithFineChunks()` 一眼可见
   「这个用例故意这么慢」。
3. ★ **在构造期计算代价并 fail-fast** —— 这是构造函数**独有的**能力：
   「payload × 分块大小」这类**两个合法参数相乘后失控**的问题，静态门禁**看不见**
   （两项都在合法范围），但构造函数能算。
   本轮已落地 `checkTestChunkBudget`：`~680 KiB + 64–128 B` ⇒ 立即报
   「会产生约 7254 个分块（预算 512）」，**2ms 失败**而不是默默跑 46s。

**构造函数做不到的**：

- **时序类**（固定 sleep / 超时窗口）：不是构造参数问题，得靠「等待条件化」（§7/§8 的做法）；
- **跨层装配**（`cmd/sproxy` 里 `Type: "secretdata"` 的**卷声明**）：对象不是测试代码 new 出来的，
  而是配置解析产物 ⇒ 只能靠门禁（R66 已覆盖）；
- **玄学 flake**（并发顺序）：得靠确定性同步（§Q 条 `TestDialSmart_*` 的 gate 做法）。

### 19.2 因此需要三层，缺一层就会复发

| 层 | 作用 | 本轮状态 |
| --- | --- | --- |
| ① **统一构造函数**（安全默认 + 显式 opt-in） | 让「正确的写法」比「错的写法」更省事 | 已在 secretdata 的两个热夹具落地共用策略常量 `testConvMultiChunkBlock`；**尚未**做成通用 `newTestFS` |
| ② **构造期代价预算**（fail-fast） | 抓住「参数相乘失控」这类静态不可见问题 | ✅ 已落地 `checkTestChunkBudget` + 自测 |
| ③ **门禁**（禁止绕过构造函数） | 否则新测试照旧手写 `Options{}`，①② 形同虚设 | ⏳ **未做**（见 19.4：按铁律需用户确认） |

### 19.3 为什么①③必须一起上（只做①会失效）

现有 519 个测试里 **120 处**手写 `Block:`（其中 86 处 `Min: 64`）。如果只加一个 `newTestFS` 而
不禁止手写，新代码仍会手写 —— §6 的 R66 已经证明这一点：光有 `mockkdf` 不够，
必须加门禁才挡住「65 处没写 `Algorithm:`」。

### 19.4 落地建议（增量、不搞大重构）

1. **通用夹具 helper**（`pkg/volume/secretdata/testfixture_internal_test.go`）：
   ```go
   type fixtureOpt func(*fixture)
   func newTestFS(t *testing.T, opts ...fixtureOpt) *SecretdataFS  // 默认 mockkdf + 4–8 KiB 分块
   func WithRealKDF() / WithChunkSize(min, max int64) / WithPayloadBytes(n) / WithAllowHeavyFixture()
   ```
   并把 `checkTestChunkBudget` 内置进 `newTestFS`（超预算直接 Fatal）。
2. **迁移只做热的**：`go test -v` 累计耗时 top-N 的夹具先迁（本轮 §18 的两个已改共用常量）；
   **不**强推 519 个测试 —— 与「最小改动」一致。
3. **门禁按文件白名单棘轮**（只减不增）：`pkg/volume/secretdata/*_test.go` 里出现裸
   `Block: shardseal.BlockPolicy{` 的文件必须登记；新增文件必须走 `newTestFS`。
   ⇒ **这一条需要用户确认后才做**（本仓铁律：门禁只能减少、不能无声新增）。

### 19.5 一句话

**构造函数负责「默认正确 + 让慢必须显式」，代价预算负责「相乘失控可见」，门禁负责「没人能绕过」**；
三者缺一，这类回归就会再长出来一次（我已经在 KDF 这一维上重复犯了三次）。

## 20. KDF 泄漏第四层：`pkg/server`（Sonar need 之一），WSL 实测 −28%（2026-12-07）

### 20.1 又是同一形态，这次在「Sonar 的 needs」里

`pkg/server` 有 **7 处** `secretdata.Options{...}` 夹具**没写 `Algorithm:`** ⇒ 走生产 convergent
scrypt（~26ms/次）。R66 的扫描面此前只覆盖 `pkg/volume/secretdata` / `cmd/sproxy` / `cmd/sclient`。

意义比前几轮更大：**`test-heavy-server` 是 Sonar 的 5 个 `needs` 之一**（dur 104s、needs_end 149–186s）
⇒ 缩短它 = **直接提前 Sonar 起点 = 直接缩短 wall**。

### 20.2 ★ 这次差一点又得出「无收益」的错误结论

我早前在 **Windows 本机**做同样的 mockkdf 改动，测出「毫无收益」，于是回退了。
本次换用 **WSL（Linux 4 核 `taskset` + `GOMAXPROCS=4`，`-race`）** 做 A/B（各 2 次）：

| 条件 | 两次实测 |
| --- | --- |
| A 基线（master 夹具） | **45.4s / 40.5s** |
| B 改后（mockkdf） | **30.9s / 30.7s** |

⇒ **−28%，且区间不重叠**。Windows 上看不到，是因为该包在 Windows 上被 `os.ReadDir`
（`GetFileInformationByHandleEx` 逐项 stat）主导，把 scrypt 的占比淹没了（见 §16.2）。
**同一条教训第二次生效：判 KDF/CPU 类收益必须用 Linux 代表环境。**

### 20.3 改动

1. 7 处夹具补 `Algorithm: mockkdf.MockAlgorithmName`；
2. `pkg/server/main_test.go` 的 `TestMain` 注册 `mockkdf.RegisterMockAlgorithm()`；
3. **R66 扫描面第四层扩面**：新增 `pkg/server`（`minFiles: 300`，实测 364 个 `_test.go`），
   同步加入 `testKDFRequiredDirs`。

### 20.4 ★ 扩面时发现维度③的适用边界（重要）

R66 的「卷声明」维度（`Type: "secretdata"` 的 `Extra` 必须有 `algorithm`）**只对装配层成立**：
`cmd/sproxy`/`cmd/sclient` 里 `extra` 真的会被 `secretdataOptionsFromVolume` 解析成 Options。

但在 `pkg/*` 里，`volume.Volume{Type: "secretdata"}` 往往只是后端的**身份元数据**——
真正的入口是同时构造的 `secretdata.NewBackend(..., Options{...})`，`Extra` 根本不参与。
强行要求 `extra.algorithm` 会产生 7 处**误报**（实测）。

⇒ 给 `kdfScanDirSpec` 加 `checkVolumeDecls` 开关，**只在装配层目录开启**维度③。

### 20.5 变异验证（2/2）

| 变异 | 结果 |
| --- | --- |
| 删掉 `pkg/server/files_phys_test.go` 的 `Algorithm:` | 红：`pkg/server/files_phys_test.go:32 TestFilesPhysFootprinter_SecretdataVolume` |
| 把 `pkg/server` 从扫描目录删掉 | 红：`R66：必需扫描目录 "pkg/server" 不在 testKDFScanDirs 里……属静默放宽` |

### 20.6 预期

`test-heavy-server`（dur 104s）预计 −20s 量级 ⇒ `needs_end` 149–186s → 更低 ⇒ Sonar 起点提前。
合并后按 §18.6 的方法用相邻两次 master run 核对。

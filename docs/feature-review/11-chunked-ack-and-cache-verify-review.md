# 11 · `#1377`（分块 ack 不重写 session.json）+ `#1378`（核对两轮佐证 / pin map 竞争）审查

日期：2026-11-30 · 结论：**两者都通过**，`#1377` 补了**恢复契约**用例（原 PR 只锁性能侧）。

## 一、`#1377`：ack 不再整份重写 `session.json`

### 它修的是什么

`session.json` 含 `received_chunks`（每块一个 bool）与 `chunk_checksums`（每块 64 字节），
体积随块数**线性增长**；而此前**每收一块就异步整份重写** ⇒ 写放大是**平方级**：

| 规模 | 单份大小 | 累计写入 |
|---|---|---|
| 100 GiB / 4 MiB 块（25600 块） | ≈1.8 MB | **≈23 GB** + 同量 JSON 编码 CPU |

### 为什么安全（本 PR 复核的关键）

每块 ack 前**已同步写独立 sidecar**（原子 rename），恢复时
`loadChunkChecksumSidecars` **优先采信 sidecar** 并与临时文件内容交叉校验。所以
`session.json` 的那两个数组对恢复是**冗余**的。

### 原 PR 的缺口：只锁了"不重写"，没锁"恢复仍然正确"

`TestUploadStore_MarkChunkReceivedDoesNotRewriteSession` 断言的是**性能面**（不入列持久化、
文件 mtime 不变）。但该优化的**充分性条件**是「sidecar 真的能替代 session.json」——
这才是必须钉住的契约。

补 `chunked_ack_recovery_contract_test.go`（从**重启视角**验证）：

| 用例 | 断言 |
|---|---|
| `AckSurvivesRestartWithStaleSessionJSON` | ack 全部块（session.json 保持初始）→ `Stop` → 重新 `MustNewUploadStore` ⇒ `MissingChunks` 为空、校验值齐全 |
| `ClearThenRestartDoesNotResurrectBlocks` | 清掉第 1、2 块 → 重启 ⇒ **恰** 1、2 块待重传；未清的块不受影响 |

### 变异（2/2 命中）

| 变异 | 断言红 |
|---|---|
| ack 不写 sidecar | `重启后仍有 8 块被判缺失（[0..7]）⇒ 客户端要白传` |
| 清位不删 sidecar | `重启后应恰有 1、2 块待重传，got [] ⇒ 清位未真正生效（sidecar 复活坏块）` |

> 第二个变异尤其重要：它证明 #1377 顺带修的那个"清位不删 sidecar"**真的**是必要修复，
> 不是顺手改。若没删 sidecar，重启会把坏块重新标为已接收 ⇒ 客户端不重传 ⇒ **静默损坏**。

## 二、`#1378`：核对的两处"否定结论"判据

| 项 | 结论 |
|---|---|
| 陈旧判定升级为**两轮佐证** | ✅ 与 `#1374`（"远端不存在"两轮）同一纪律：**破坏性动作的判据来自后端自报时必须有冗余**（外部网盘的 mtime/大小都可能滞后） |
| `bumpEvidenceRounds` 持锁修 pin map 竞争 | ✅ 函数名带 `Locked` 曾误导；现在 `p.mu.Lock()` 覆盖 `verifiableGroupLocked` 对 `p.pins` 的读 —— 与 `Pin`/`Unpin` 的写互斥 |

### 观察（P3，不改）

`verifyRoundsRequired = 2` 是**全局**常量，但不同后端的元信息可靠性差异很大
（本地卷几乎不会滞后、外部网盘要等 5–10 分钟）。若将来出现"本地缓存被延迟清理"的抱怨，
可考虑按后端类型给不同轮次 —— 当前**没有证据**支持这个复杂度，保持全局 2。

## 三、`pkg/files -race` 与 `pkg/volume/cache -race` 实测

| 包 | 结果 |
|---|---|
| `pkg/files` | 全绿（8.9 s） |
| `pkg/volume/cache` | 全绿（67 s） |

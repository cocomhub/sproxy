<!--
Copyright 2026 The Cocomhub Authors. All rights reserved.
SPDX-License-Identifier: Apache-2.0
-->

# 缓存条目「未解析（unresolved）」的成因与收敛设计

> 起因：生产实测（2026-12-04）某 145 条目的缓存池里 **43 条 `unresolved`**；用户问「如何产生、如何设计规避」。
> 本文给出**取证链**、**分层成因**、**为什么不自动收敛**、以及**可选方案与取舍**。

## 1. 现象

```
池 mydisk-cipher：145 条目 / 460.5 MiB
cache files → 43 条未解析（占 30%），全部是「整块」条目（非 4 MiB 窗口）
```

未解析 = 缓存里的**密文 blob** 无法映射回原始逻辑文件。

## 2. 解析链路（决定「未解析」的含义）

`pkg/volume/secretdata.ResolveBlob`：

1. 从 blob 的父目录开始**自底向上**逐级尝试容器前缀；
2. 每层取「内容目录（`dataSeg`）等于该前缀」的候选文件；
3. 逐个比对 `Chunks[].FileName == blob 名`；
4. 全部层级无匹配 ⇒ `not_found`（另有 `meta_missing` / `too_many_candidates` / `ambiguous`）。

⇒ **未解析的语义是**：缓存里这份密文副本，在当前 secretdata 索引里**没有任何文件认领它**。

## 3. 取证链（证明「不是数据损坏，也不是缓存代码 bug」）

| 证据 | 结论 |
|---|---|
| 索引条目数 **1136 文件 / 1089 容器**，快照时间 19:04（最新） | 索引本身**完好且新鲜** |
| 取一条未解析 blob `…/3ebtsMH6…/8mjQik4duVr1bLJU/ABAeJCrvD9Lk…`，用 `BaiduPCS-Go ls` 查该容器 | **blob 仍在网盘**（容器里 22 个文件 / 1.33 GB） |
| 同一容器树下的**窗口**条目（101 条）全部可解析 | 解析器工作正常，只有**部分 blob 无归属** |
| 服务端日志大量 `secretdata: 同一逻辑目录存在**多个容器**（重复容器）——保留权威容器，其余容器数据保留`（12-03，363 组） | 存在**落选容器**这一中间态 |
| 缓存淘汰日志：18:34 / 18:37 两轮删 113 条目、331 MiB，之后 `unresolved=0` | 这些副本是**纯占用**，最终被 LRU 淘汰 |

⇒ **43 条 = 指向「落选容器 / 已不再被索引的容器」的缓存副本**。它们不可读（没有逻辑路径指向），
不参与任何读写路径，只是占容量。

## 4. 分层成因（按证据强度排序）

### M1 重复容器 + 权威切换（**主因**）
- v1 时代容器名**随机派生**，同一逻辑目录在「目录创建中断后重试」等情形会产生**多个容器**；
- sproxy 的既定语义：**保留权威容器，落选容器数据保留、但不索引**（安全设计：有数据的容器绝不自动删）；
- 若某段落选容器**曾经是权威**（例如权威判定依据变化、或文件在另一容器重写过），那么
  - 用户/播放器当时读它 → 缓存其密文 blob；
  - 权威切到另一容器后，索引不再包含该 blob；
  - ⇒ 缓存里的副本**永久无归属** = `unresolved`。

### M2 外部（旁路）写入与索引刷新窗口
- sdserver 经 BaiduPCS-Go **直接写网盘**，sproxy 只能靠「索引快照重建」感知；
- 在「写入完成 → 索引重建」窗口内，读到的新 blob 可能暂时无归属（通常随下一次重建收敛）。

### M3 外部删除/移动
- 若文件被**绕过 sproxy** 删除（直接操作网盘），`CachedFS.Delete` 不会被调用，
  缓存副本留下 ⇒ 无归属（这类也会在淘汰时清掉）。

### M4 索引重建跳过（次要）
- 重建时个别容器的 meta 无法解析（`skipped_*`）⇒ 该文件不入索引 ⇒ 其 blob 无归属。

## 5. 为什么现在不会自动收敛

- **淘汰只在「水位/容量」触发**：`EvictTo` 按 LRU 驱逐。缓存长期不满水位时，孤儿可长期驻留。
- **核对（verify）只校验「内容是否变化」**，它按条目身份（volume+path）回源比对，
  对「源无法解析」的条目没有专门的判定与处置。
- 因此孤儿是「**无害但占位**」：不影响正确性，只是浪费容量，直到容量压力把它挤掉。

## 6. 设计目标

1. **不引入新的正确性风险**（缓存是加速层，任何新机制必须 fail-open）；
2. **孤儿能被确定性地收敛**，而不是「碰巧被容量淘汰」；
3. **不误删有归属的条目**（宁可留，不可错删）；
4. 可观测（已由 #1670 提供 reason + 建议）。

## 7. 方案对比

### 方案 A：把「可达性」纳入淘汰优先级（推荐）
- 新增**可选能力**（`pkg/volume/cache`）：
  ```go
  // ReachabilityJudge 报告某个缓存条目当前是否「源仍可达」（可解析回逻辑文件）。
  // 未实现 ⇒ 视为全部可达（零回归，fail-open）。
  type ReachabilityJudge func(volume string, logicalOrPhysicalPath string) bool
  ```
  装配层用 `registry.BlobResolverBinding` 的 `ResolveBlob` 实现并注入（**不进 `pkg/sync` 主接口**）。
- `EvictTo` 的候选排序：**不可达条目优先**（在 LRU 之前），并单独计数（`evicted_unreachable`）。
- 组装点：只在**水位淘汰**与**周期核对**时判定（不放在热读路径）。
- 优点：孤儿在**下一次容量压力**时优先消失；零行为变化（能力未实现 = 现状）。
- 成本：cache 包 +1 可选能力 + 装配注入 + 测试。

### 方案 B：周期任务「孤儿缓存清理」
- 由装配层注册周期任务：遍历池条目 → 对 secretdata 前缀调 `ResolveBlob` → 失败的条目
  `PurgePrefix` 精确删除（或转「待人工确认」）。
- 优点：不依赖容量压力，可立即收敛；实现集中在一处。
- 风险：**周期任务遍历全池 + 每次解析可能加载 meta**（`blobResolveMaxCandidates=64`）⇒
  需要节流与上限；更要紧的是**误删风险**（解析暂时失败≠永不可达，例如卷短暂不可用时）。
- 缓解：只在「连续 N 次不可达」且「卷健康」时删；或先标记 `unreachable_since` 再删。

### 方案 C：删除/迁移路径主动失效缓存（治本，但覆盖面有限）
- 重复容器清理（`CleanupEmptyDuplicateContainers`）当前**只删空容器**，有数据的落选容器
  永远不会被删 ⇒ 不会产生新孤儿；因此**这条路径不必改**。
- 真正需要补的是：**权威容器变更时**，对旧权威的 blob 调 `CacheInvalidator`。
  但「权威变更」发生在索引重建内部，缺少「旧权威」的持久记录 ⇒ 需要新增状态，成本高。

### 方案 D：什么都不做，只保留可观测（现状 + #1670）
- 理由：孤儿无害、淘汰会清；`unresolved` 已有 reason 与「可 purge」建议。
- 适用于「缓存容量始终宽松」的部署。

## 8. 决策建议

| 目标 | 选择 |
|---|---|
| 最小改动、零风险、能让孤儿在容量压力时优先消失 | **A** |
| 需要「不用等容量压力」就收敛 | **B**（带连续不可达判定与节流） |
| 现阶段先观其变 | **D**（已有 #1670 可观测，配文档说明） |

**推荐路径：先 A**（一行注入即可获得「孤儿优先淘汰」），把 B 作为后续可选项；
C 在「权威变更」有持久记录后再做。

## 9. 运维判读（不实施任何方案也可用）

```
sclient cache files <pool>          # 看原因分布：not_found / meta_missing / too_many_candidates
sclient cache doctor <pool>         # 盘上 vs 账本（orphan / missing / bytes）
sclient cache purge <vol> --path <前缀> --yes   # 精确清一段（只删本地副本）
```

- `not_found` ⇒ 文件已不在索引（M1/M3 典型）→ 可清或等淘汰；
- `meta_missing` ⇒ 先确认卷能正常 list/read（不要贸然清）；
- `too_many_candidates` ⇒ 用更长 `--prefix` 再查。

## 10. 根因收敛状态

- **不再产生新的重复容器**：容器名/DirID 已改为**确定性派生**（`sproxy/dir-name/v2`、
  `dir-id/v2`），随机名时代的重复容器属历史遗留。
- 历史落选容器：`secretdata dup-export` / `dup-cleanup`（只清空容器，有数据的需人工评审）。
- 历史孤儿缓存：**淘汰会自动清理**；如需立即清，用上面的 `cache purge --path`。

## 11. 方案 A 实现状态（2026-12-04）

- `pkg/volume/cache`：`ReachabilityJudge`（可选能力）+ `Pool.SetReachabilityJudge`；
  `evictionGroup.unreachable` 参与排序，**不可达优先于 priority/LRU**。
- `pkg/server/cache_reachability.go`：判定实现（**只有 `not_found` 判不可达**，其它失败
  fail-open）+ 30s TTL 缓存 + 3s 单次解析超时；装配期 `installCacheReachability()` 注入。
- **未注入 = 与旧版完全一致**（零回归）：`TestEvict_NoJudgeKeepsLRUOrder` 锁定。
- 安全边界：判定只决定「先淘汰谁」，不参与读写/命中语义；错判为不可达会白删一份可用缓存，
  因此 `meta_missing`/`too_many_candidates`/`ambiguous`/超时**一律视为可达**。

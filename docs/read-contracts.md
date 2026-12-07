# 读操作的「结果不完整」契约（2026-12-04 收口）

> 本文是**读接口必须告诉调用方「你看到的可能不全」**的权威说明。
> 它与 [success-contracts.md](./success-contracts.md) 是**一对**：
> 写面管「没发生的事不得声称已发生」，读面管「**没读到的不得显示成没有**」。

## 1. 三条不同的事实，三个不同的字段

读接口最常见的一类缺陷不是报错，而是**少了东西却照常返回 200**。三种「不完整」必须分开命名，
不能让 UI 用一句含糊的「部分结果」把三种情况混在一起：

| 事实 | 字段 | 含义 | 用户该做什么 |
| --- | --- | --- | --- |
| **没读到**（失败） | `partial` + 失败对象名 | 某卷/某段读不到，被跳过（失败隔离） | 重试 / 查该卷后端 |
| **没读完**（成本上限） | `truncated` | 遍历/搜索触达预算或超时，主动停止 | 缩小范围（更精确的关键词、指定卷） |
| **统计偏小**（口径受限） | `partial` + `partial_reasons` | 统计遍历跳过了路径，或磁盘探测失败（零值≠真实） | 不要拿该数字做容量/配额决策 |

> **判断标准**：只要实现里出现「跳过失败项继续累加/继续返回」，就必须有对应字段。

## 2. 现行契约（唯一事实源，改端点必须同步本表）

| 端点 | 字段 | 取值/语义 | 消费方 |
| --- | --- | --- | --- |
| `GET /api/files` | `partial` / `failed_volumes` | 多卷聚合时某卷列举失败被跳过；显式 `?volume=` 的失败**仍整体 502** | v2 文件列表横幅 + 重试 |
| `GET /api/files/search` | `truncated` | 外部卷遍历触达条目（50000）/超时（10s）上限 | v2 搜索横幅 |
| `GET /api/stats` | `partial` / `partial_reasons` | 遍历跳过路径（数字偏小）或磁盘探测失败（`disk_*` 零值） | v2 概览 KPI 副标题 + title |
| `GET /api/audit` | `truncated` | 结果被 `limit` 截断（还有更早的历史）；`total` 只是本次返回条数 |
| `GET /api/audit` | `partial` / `partial_reasons` | 热段（journal）或冷段（归档）读取失败被跳过 —— 少一段历史会被当成「当时没发生」 | v2 审计分区横幅 |
| `GET /api/audit/export` | 响应头 `X-Audit-Partial: 1` | 同上；导出是流式数组，无法塞字段 ⇒ 用响应头 | 导出脚本 |
| `GET /api/volumes` | `usage_known` | `false` ⇒ 该卷**没有任何用量来源**（配额层/容量池/后端 UsageProvider 都没报）⇒ `usage` 的 0 是占位值，UI 必须显示「未知」 | v2 卷分区 |
| `GET /api/quota` | `partial` | 某可访问卷无每用户配额权威（`used/capacity` 不含它） | v2 配额视图、`sclient quota`（已有「汇总不完整」提示） |
| `POST /api/verify` | `concurrent` | 本次巡检**被跳过**（已有巡检在跑）：报告是 `total:0` + 全空列表，与「跑完且没问题」数据同形 ⇒ UI 必须隐藏 KPI 并提示「已有巡检在进行中」 | v2 巡检分区（`verify-console.js#isSkippedReport`） |
| `GET /api/trash` | `partial` / `failed_volumes` | 多卷汇总时某卷回收站读不到（`Abs` 失败 / 遍历中止）⇒ 保留已收集条目但标注失败卷 | v2 回收站横幅 |
| `GET /api/shares` | `truncated` | 被 `limit`（默认 200）截断（更早的分享未返回）；`total` 是快照总量；UI 的筛选是客户端过滤（只作用于已加载条目） | v2 分享分区横幅 |
| `GET /api/versions` | `truncated` | 被 `limit`（默认 200）截断（还有更早的版本）；`total` 是快照总量 | v2 检查器版本页签提示 |
| `GET /api/notify/history` | `truncated` | 被 `limit` 截断（历史是有界 ring，更早的记录未返回）；`total` 是快照总量 | v2 通知分区横幅 |
| `GET /api/issues` | `truncated` / `skipped` | 清单达上限（`truncated`）/ 扫描中被跳过的对象数（`skipped`，读不到的不计入） | v2 事项分区 |
| `GET /api/cache/pools` | `available_known` | `false` ⇒ 该盘可用空间**探测失败**（`available` 保持未知，不伪装 0） | 控制台缓存分区 |
| `GET /api/quota` | `has_quota` | `false` ⇒ 该卷**无每用户配额权威**（`used`/`capacity` 未知，禁当 0 消费） | v2 配额视图、`sclient quota` |


### 已核实无需改

| 端点 | 为什么 truthful |
| --- | --- |
| `GET /api/audit/cold/seg` | 段不存在/区间非法 ⇒ **明确错误**，不返回空内容 |
| `GET /api/volumes`、`/api/cache/pools` | 状态来自内存/状态库，缺失即报「未装配/不可用」，不伪装成空 |
| `pkg/audit.QueryCold` | 读取失败**上抛**（fail-closed），不静默跳过段 |

## 3. 三个陷阱（写新读接口前对照）

### 3.1 「跳过失败继续返回」而不标注

失败隔离（一个坏卷不藏起其它卷的内容）是对的，但**必须**把「跳过了谁」变成字段；
否则用户看到更短的列表，只能自己猜。

### 3.2 「预算截断」当成「读完了」

搜索/遍历的成本上限（条目数、超时、深度）会导致**主动少返回**。这类「读得到但没读完」
必须与「读不到」分开命名（`truncated` vs `partial`），因为用户动作不同。

### 3.3 「统计」不是例外

统计数字看起来是「聚合值」，但它同样可能少算：遍历跳过路径、磁盘探测失败。
**偏小的数字比没有数字更危险** —— 用户会拿它做配额/容量决策。

## 4. 新增读接口的检查清单

1. 实现里是否存在「跳过失败项继续返回」？有 ⇒ 给 `partial` + 失败对象名。
2. 是否存在「预算/超时导致主动停止」？有 ⇒ 给 `truncated`。
3. 是否为聚合统计？⇒ 给 `partial` + **可读原因**（不要只给布尔）。
4. UI 是否**按字段**提示（而不是把数字照常渲染）？流式端点用响应头。
5. `docs/api.md` 对应小节 + 本表 + 测试是否同步？

## 5. 测试与变异

| 契约 | 用例 |
| --- | --- |
| 列表 partial | `TestList_AggregateMarksPartialWhenOneVolumeFails`、`TestList_ExplicitVolumeFailureStill502`、`TestV2Shell…`（UI 调用点源码断言） |
| 搜索 truncated | `TestSearch_TruncatedFlagWhenBudgetExhausted`、`TestSearch_NotTruncatedWithinBudget`、`files-view.test.js`（文案 + 调用点） |
| 统计 partial | `TestWalkUploadStats_CountsSkippedPaths`、`TestApplyStatsPartial_SkippedPathsAndDiskError`、`TestStatsHandler_CallSiteMarksPartial` |
| 审计 partial | `TestReadAuditColdFrom_ReportsDegradedWhenFSFails`（可注入 FS）、`TestAuditHandler_CallSiteExposesPartial`（含导出响应头 `X-Audit-Partial` 断言） |

> **本仓反复出现的教训**：只测「文案/纯函数」保护不了**调用点**。每个 UI 提示都要有一条
> 「调用点源码断言」或 e2e，否则把调用删掉时用例仍然绿。

## 6. 相关文档

- 写面成功语义：[success-contracts.md](./success-contracts.md)
- 失败面与状态码：[error-semantics.md](./error-semantics.md)
- 并发与清理不变量：[concurrency-invariants.md](./concurrency-invariants.md)

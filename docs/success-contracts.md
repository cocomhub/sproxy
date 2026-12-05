# 写操作的「成功契约」（2026-12-04 收口）

> 本文是**成功响应必须告诉调用方什么**的权威说明。
> 背景：2026-12 的一轮审计发现同一类缺陷反复出现 —— **HTTP 200 说的那句成功文案，
> 并没有把「到底发生了什么」表达出来**，于是 UI/CLI 要么替服务端编结论，要么只能解析中文。
> 本文把枚举、口径与判据固定下来，避免第七个端点再犯一次。

## 1. 三条硬规则

| # | 规则 | 违反时的症状（均为实测） |
| --- | --- | --- |
| 1 | **成功语义必须有机器可判定字段**，调用方不得解析 `message` 文案 | 「覆盖」与「新建」文案完全相同 ⇒ 解析也区分不出 |
| 2 | **不提供没被真正区分出来的值** | 想当然给 `replaced`，但代码路径没把「是否真的覆盖」传上来 ⇒ 值会撒谎 |
| 3 | **数量类结果的口径必须与列表接口一致** | 清空回收站数出 4 条、列表只显示 2 条（多算了 meta sidecar） |

补充：**同一状态码可以承载多种结论**（200 既可能是「真的做了」也可能是「什么都没做」），
这时必须用枚举区分，而不是换一句话。

## 2. 现行契约（唯一事实源，改端点必须同步本表）

| 端点 | 机器字段 | 取值 | 谁消费 |
| --- | --- | --- | --- |
| `POST /upload` | `outcome` | `created` / `replaced` / `unchanged` | UI 上传 toast、SDK、CLI |
| `POST /upload/complete` | `outcome` | 同上（重复 `complete` ⇒ `unchanged`） | UI 分块上传 toast、SDK |
| `POST /mkdir` | `outcome` | `created` / `unchanged` | UI 新建目录 toast |
| `POST /rename` | `outcome` | `renamed` / `unchanged` | UI 重命名 toast |
| `POST /api/batch/rename` | `results[].outcome` | 同上（失败项无此字段） | UI 批量重命名 |
| `POST /delete` | `outcome` | `deleted`（缺失文件恒 **404**，不伪造幂等成功） | UI 删除 toast |
| `POST /api/batch/delete` | `results[].outcome` | `deleted` / `absent`（`AllowMissing` 幂等） | UI 批量删除 |
| `POST /api/trash/empty` | `removed` | 本次**真正删除的条目数**（0 ⇒ 文案「回收站本来就是空的」） | UI 回收站 toast、CLI |
| `POST /api/cache/purge` | `removed` / `bytes` / `pending` | 数量 + 字节 + 待补传条数 | 控制台缓存分区 |

> **`outcome` 为空 = 未标注**（旧服务端或失败项）。调用方**不得**把空值当成 `created`，
> 也不得回落去解析 `message`。

### 读面（**结果不完整必须显式**）

| 端点 | 机器字段 | 语义 |
| --- | --- | --- |
| `GET /api/files` | `partial` / `failed_volumes` | 多卷聚合时某卷列举失败 ⇒ 跳过该卷（失败隔离）但**必须**标记结果不完整；显式 `?volume=` 的失败仍整体 502 |
| `GET /api/files/search` | `truncated` | 外部卷遍历触达条目/超时上限 ⇒ 命中被截断；与 `partial` 区分：**读得到但没读完** |
| `GET /api/stats` | `partial` / `partial_reasons` | 统计遍历有跳过（数字偏小）或磁盘探测失败（`disk_*` 为零值） |

读面与写面同一条原则：**「没读到的」不得显示成「没有」**。凡是「跳过失败项继续返回」的读接口，
都要给出「结果不完整」的机器字段（UI 才能明示，而不是让用户以为数据就这么多）。

### 已核实无需改的写面

| 写面 | 为什么 truthful |
| --- | --- |
| `POST /rmdir` | 目录不存在 ⇒ **404**（不谎称已删除）；`force=true` 才能删 |
| `POST /trash/restore`、`DELETE /api/trash?file=` | 条目不存在 ⇒ **404** |
| `DELETE /api/hub/nodes/{id}` | 节点不存在 ⇒ **404**（先 `Has` 再 `Remove`） |
| `DELETE /api/versions?version_id=` | 版本不存在 ⇒ **404**（先定位再删） |

## 3. 三个陷阱（写新端点前对照）

### 3.1 同一文案承载不同结论

`文件上传成功, size: N` 同时表示「新建」与「覆盖」；`文件已上传成功` 靠多一个「已」字表示幂等。
**修法**：新增枚举字段，文案保持用户可读即可，不做判据。

### 3.2 幂等原语吞掉「是否真的发生变化」

`MkdirAll` 对已存在目录静默成功、`MkdirAll` 式语义的 `EnsureX` 同理 ⇒ 直接当成功用会一直
声称「创建了」。**修法**：调用前探一次状态（`Lstat` / `ExternalStat`），把差异带进结果。

### 3.3 数量缺失

「操作成功」≠「发生了事情」。批量/清空类接口不回数量，界面只能编一句「已 X」。
**修法**：返回数量，**且口径与对应列表接口一致**（回收站只数主文件条目，meta sidecar 不计）。

## 4. 新增写端点的检查清单

1. 该成功有几种**不同结论**？多于一种就必须给枚举字段（不要只换文案）。
2. 每个枚举值是否**真的被代码区分过**？没区分出来就不要给该值。
3. 是否涉及数量/字节？口径是否与对应的列表/统计接口一致？
4. HTTP 边界是否**把域层已经算出来的事实透出**？（历史缺陷：`Idempotent`、`NoOp`、`overwrote`
   都在域层算好了却在响应里丢掉）
5. 前端是否**按字段分支**（而不是解析文案）？旧服务端空值要有安全回落。
6. `docs/api.md` 对应小节 + 本表 + 测试是否同步？

## 5. 测试与变异

每条契约都有「调用点」用例，且都做过变异验证（改回旧行为必须红）：

| 契约 | 用例 |
| --- | --- |
| 上传三态 | `TestUpload_OutcomeCreatedForNewFile`、`TestUpload_OutcomeUnchangedForIdempotentRetry`、`TestUpload_OutcomeReplacedForVersionedOverwrite`、`TestUpload_OutcomeAlwaysPresentAndMachineReadable` |
| 显式卷仍走幂等/版本化 | `TestUpload_ExplicitVolume_IdenticalResendIsIdempotent`、`TestUpload_ExplicitVolume_VersionedOverwriteReplaces` |
| 分块 complete | `TestChunkedComplete_OutcomeCreated`、`TestChunkedComplete_OutcomeUnchangedOnRepeat` |
| mkdir 幂等 | `TestMkdir_OutcomeDistinguishesCreatedFromExisting` |
| rename / delete | `TestRename_OutcomeDistinguishesNoOp`、`TestDelete_OutcomeDistinguishesAbsent` |
| 清空回收站数量 | `TestTrashEmpty_ReportsRemovedCountAndDoesNotLieWhenEmpty`、`TestEmptyTrash_CountsOnlyMainEntries` |
| UI 按字段分支 | `TestV2Upload_ToastDistinguishesIdempotentResend`、`TestV2Mkdir_ToastDistinguishesExistingFolder`、`TestV2Rename_NoOpToastSaysUnchanged` |

> **教训（本仓反复出现）**：只测「常量/helper」保护不了**调用点**。测试必须走真实入口
> （`env.upload(...)` / 浏览器点击），否则把调用点改回旧行为时用例仍然绿。

## 6. 相关文档

- 端点细节与状态码：[api.md](./api.md)
- 失败面（错误语义 / 状态码矩阵）：[error-semantics.md](./error-semantics.md)
- 并发与清理类不变量：[concurrency-invariants.md](./concurrency-invariants.md)

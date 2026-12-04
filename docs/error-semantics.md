<!--
Copyright 2026 The Cocomhub Authors. All rights reserved.
SPDX-License-Identifier: Apache-2.0
-->

# 错误语义与状态码（权威对照）

> 本文回答三个问题：**这类失败该回什么状态码**、**用户看到的文案长什么样**、
> **判定该用什么（而不是用什么）**。
>
> 所有条目都来自**实测**（部署实例 + 用例），并各自挂到「门禁 / 用例」上，
> 不需要靠记性维护。发现与本文不符时：先怀疑实现，改完回来同步这一页。

## 1. 三条硬规则

| # | 规则 | 为什么 |
| --- | --- | --- |
| 1 | **判定不绑文案**：4xx/5xx、是否可重试、是否致命 —— 一律由**类型化错误/哨兵 + `errors.Is/As`** 决定 | 文案会因本地化/润色而变；绑文案会让「改一句话」变成「改一个 HTTP 契约」，而且测试会先红在与文案无关的地方 |
| 2 | **面向用户的文案必须中文**（服务端 `msg*`/`errMsg*` 常量、JSON 的 `message`/`error`、界面横幅） | 中文界面里出现 `volume not allowed` 这类英文，用户读不懂、也判断不出下一步；**仅日志专用**的保留英文（便于 grep） |
| 3 | **4xx = 你做得不对 / 5xx = 我们做得不对** | 500 会让界面说「服务端内部错误」、让监控把用户误操作算成事故，也会把排查方向带偏 |

## 2. 状态码矩阵（按失败类别）

| 类别 | 状态码 | 用户文案（示例） | 备注 |
| --- | --- | --- | --- |
| 参数缺失 / 非法 | 400 | `文件名不能为空` / `请求体不合法` | |
| 凭据不足 / 失效 | 401 / 403 | `当前凭据不足或已失效` / `卷不可用或无权访问` | 403 不区分「不存在」与「无权」（防枚举） |
| 数据不存在 | 404 | `文件不存在` / `任务不存在: <id>` | 数据层面（刷新后可能就有） |
| 接口不存在 | 404 / 501 | `该接口不存在` / `该功能未启用` | 版本旧或能力未装配；**不可重试**（见 §3） |
| 名称/权限冲突 | 409 | `目标已存在` / `目标路径已被同名文件占用` | |
| **封装卷封印区间** | **409** | `该路径由封装卷管理，禁止直接写入` | 语义性拒绝，**不是 500**；upload 与 mkdir 共用同一映射 |
| 存储配额不足（owner） | 507 | `存储配额不足` + 清理/扩容指引 | owner 全局配额；**不可重试** |
| **卷容量不足** | **507** | `卷 "<name>" 容量不足` | **点名卷**（与 owner 配额区分：处置不同）；不可重试 |
| **目标不可写**（权限/只读） | **500** | `目标不可写（权限拒绝或只读文件系统）` | 服务端存储配置问题；**不可重试** |
| 后端不可达 | 502 | `外部存储不可达（卷 <name> 连接失败或超时）` | 外部卷（webdav/s3/baidupcs…）连接失败/超时；**可重试**（链路恢复后会成功） |
| 未装配 / 未启用 | 501 / 503 | `该功能未启用` / `该功能当前不可用` | |
| 内部错误 | 500 | `服务端内部错误` + 原因摘要 | 只有真正的服务端故障 |

实现位置速查：

| 机制 | 位置 |
| --- | --- |
| 写路径错误 → HTTPError | `pkg/files/write_target_ops.go`（`writeTargetError`）、`pkg/files/dirs.go`（`dirCreateHTTPError`） |
| 后端不可达判据 | `pkg/files.IsBackendUnreachable`（错误链：`*net.OpError` / `*net.DNSError` / `context.DeadlineExceeded`） |
| 目标不可写判据 | `pkg/files.IsTargetUnwritable`（错误链：`fs.ErrPermission` / `EACCES` / `EPERM` / `EROFS`） |
| 卷路由错误 | `pkg/server/volumes.go`（`checkVolumeUniqueness` / `reserveVolume`） |
| 列表错误（含 5xx 带原因） | `pkg/files/read.go`（`writeListError`） |
| 任务/组不存在 | 哨兵 `cloud.ErrTaskNotFound` / `ErrGroupNotFound` |

## 3. 前端：kind → 文案 / 行为

`web/static/v2/error-text.js` 是错误文案的**唯一实现**；`api.js` 用 `v2err.message(status, body)`
归一响应体（JSON 的 `message`/`error` 优先；框架样板体 `404 page not found` / `502 Bad Gateway`
等降级为 `HTTP <status>`）。

| kind | 典型来源 | 可重试？ |
| --- | --- | --- |
| `invalid` | 入参非法、状态冲突（409） | **否**（改输入/先清理目标） |
| `auth` | 401/403 | 否（重新登录/换凭据） |
| `notfound` | **数据**不存在（文件/任务/冲突记录） | 是（刷新后可能就有） |
| `unsupported` | **接口**不存在（404/405/501 归一） | **否**（版本/能力问题，刷新无济于事） |
| `disabled` | 能力未启用（501/503） | 否（要改配置+重启） |
| `quota` | 配额不足（507） | **否**（要清理/扩容） |
| `ratelimit` | 429 | 是 |
| `error` | 500 / 502 及其它 | 是 |

### 3.1 缓存 staging 目录的并发竞态（服务端内部，不改状态码）

「删除条目即自动清理空目录」（#1604）会删掉**另一个写者刚创建、尚未落文件**的
`.sproxy-staging/<dir>` ⇒ 并发写者会看到 `mkdirat …: Access is denied`（Windows）或 `ENOENT`（Unix）。
处理：缓存包内**所有**「先建目录、再建/搬文件」的写路径统一经 `retryMkdirThen`
（`pkg/volume/cache/pool_util.go`）—— staging 建文件、写句柄转正、staging namespace 转正三处，
**重建目录 + 有界重试 3 次**；不把内部竞态暴露给用户（仍保持 500 语义，正常路径只跑 1 次）。
同形先例：`pkg/volume/secretdata` 用 `writesInFlight` 在有在途写时**不回收容器**。

> 「有没有重试按钮」是 **kind 的函数**。给一个必然失败的重试按钮，等于鼓励用户撞同一堵墙。

## 4. 同步失败分类（后端）

`pkg/sync.ClassifyError(err)` → `FileResult.ErrClass`：

| 值 | 判定 | 用途 |
| --- | --- | --- |
| `network` | `context.DeadlineExceeded` / `*net.OpError` / `*net.DNSError` / `ECONNREFUSED`·`ECONNRESET`·`ECONNABORTED`·`EPIPE`·`ETIMEDOUT`·`EHOSTUNREACH`·`ENETUNREACH` | 「整批失败是否可重试」读**字段**（`IsRetryableFileFailure`） |
| `fatal` | 其余（含 `context.Canceled` / `os.ErrNotExist` / `ErrPermission` / 校验失败） | 不整体重试 |

空串 = 未知（历史持久化任务没有该字段）⇒ 消费方回落到旧的文本启发式（**仅此一条兼容路径**）。

## 5. 集合契约

**空集合序列化成 `[]`，不是 `null`**（`/api/files`、`/api/trash`、`/api/volumes/user`、
`/api/secrets`、`/api/cloud/tasks`、`/api/cloud/groups`、`/api/sync/conflicts`、`POST /api/verify` 的
`mismatched`/`missing`/`errors`）。归一放在**产出点**（`paginateEntries` 等「唯一出口」优先）。

## 6. 门禁与用例（不靠记性）

| 门禁 / 用例 | 拦什么 |
| --- | --- |
| **R72** `internal/archcheck/error_text_decision_gate_test.go` | `strings.Contains/…(<x>.Error(), …)` 与「把文案交给分类 helper」；例外需 `sproxy:errtext-ok <理由>` 或白名单（上游无类型化错误） |
| **R73** `internal/archcheck/sentinel_compare_gate_test.go` | `== / != ErrX`（哨兵直接比较）；例外 = 标准库「直接返回值」或 `Is(target)` 实现（`sproxy:err-eq-ok <理由>`） |
| `pkg/server/collection_contract_test.go` | 列表端点空集合必须是数组 |
| `pkg/server/collection_contract_test.go` 的 `TestUserFacingErrorMessages_AreChinese` | 面向用户的消息常量（`errors.go` / `cloudtasks`）纯英文即红 |
| `web/static/v2/error-impl-single.test.js` | 视图不得直连错误映射实现（必须走 `window.v2err` 别名）；**别名兜底不得伪造 `retryable`** |
| `web/static/v2/error-status.test.js` | 状态码 → kind/文案映射（404⇒unsupported、507⇒quota、502⇒error 等） |
| `internal/archcheck/ignored_error_gate_test.go`（R68） | `_ = os.WriteFile/Rename/Sync()` 必须写明理由（数据落盘相关） |

本文自身受 **R74**（`internal/archcheck/error_semantics_doc_gate_test.go`）守护：
文中反引号引用的代码路径必须存在、引用的用例名必须能在全仓找到 `func Test…(` 声明、本文必须在
`docs/README.md` 索引里 —— 改文件名/拆文件/用例改名忘了同步文档会直接红灯。

两个门禁都带**合成样本自测**（`TestErrorTextDecisionGate_SelfTest` / `TestSentinelCompareGate_SelfTest`）——
扫描型门禁自己坏了（正则写错、被注入不可见字符）不会有任何信号，自测是唯一兜底。

## 7. 新增一个错误时怎么做（checklist）

1. **有哨兵吗**：跨层判定需要 → 定义 `var ErrX = errors.New("…")`（领域包内），生产点用 `%w` 包装；
   **不要**在调用方 `strings.Contains(err.Error(), …)`，也**不要** `err == ErrX`。
2. **文案给谁看**：进响应体/界面的用中文（`msg*` 常量，门禁会查）；只进日志的可留英文。
3. **状态码属于哪类**：对照 §2。拿不准时问「客户端做错了什么 / 我们坏了什么」。
4. **前端会不会误报重试**：新 kind 要同步 `retryable()`；否则加进不可重试清单。
5. **补用例**：至少一条「正则期望状态码」+ 一条「反例」（如「只有文案、没有哨兵 ⇒ 不得当 404」）。

## 8. 实测来源（哪个结论来自哪次验证）

| 结论 | 来源 |
| --- | --- |
| 空集合 `null`、写失败文案英文 | 空实例部署扫 35 个端点（#1599 / #1602） |
| 配额 507 无原因 + 给了重试 | 8 KiB 配额实例上传 20 KiB（#1609） |
| 后端不可达 200 空列表 / 500 / 404 | 建 url 指向 `127.0.0.1:1` 的 webdav 卷（#1625） |
| 状态行样板体被当用户文案 | 默认配置部署逐分区扫（#1605） |
| 封印区间写路径 500 | owner 限定封装卷 + 写 `sealed/…`（#1651） |
| 卷容量与 owner 配额同文案；只读卷回 generic 500 | `vol_capacity: 1KiB` / Windows deny-Write 卷目录（#1658） |
| 抽样读失败一律 404「文件不存在」 | `== ErrNotTextFile` 审计（#1654） |

## 9. 相关文档

- **成功面**（HTTP 200 到底发生了什么、`outcome` 枚举与数量口径）：
  [success-contracts.md](./success-contracts.md)
- 并发与清理类不变量：[concurrency-invariants.md](./concurrency-invariants.md)

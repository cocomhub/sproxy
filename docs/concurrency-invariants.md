# 清理动作与并发写者的不变量（2026-12-04 收口）

> 本文是「**删除/回收/清理动作**」与「**并发写者**」之间那条不变量的**唯一权威说明**。
> 背景：2026-12 的一轮竞态审计在四个包里各找到一次同形缺陷（其中 2 次会造成数据丢失），
> 每次都是「清理动作把一个正在被写入的目录当成空的/孤儿处理」。本文把判据、现有解法与
> 新增清理动作时的检查清单固定下来，避免第五次。

## 1. 不变量

> **`Remove`/`RemoveAll` 只保证「执行那一刻的状态」**——「目录此刻是空的」既不代表
> 「不会有人往里写」，也不代表「写的人已经写完了」。

由此得到三条**禁止**：

| 禁止 | 原因 |
| --- | --- |
| 用 `RemoveAll(目录)` 做「收尾清理」 | 会连同**快照之后**并发写入的条目一起删掉；若那是唯一副本 ⇒ **数据丢失** |
| 用**顶层目录 mtime** 判定「孤儿/超龄」 | 目录 mtime 只反映「直接条目增删」；深层写文件不会刷新它 |
| 让清理任务跑在业务进程里却不排除自己 | 「按前缀匹配清理」会删掉本进程正在使用的临时根 |

## 2. 四个实例与各自的解法

| 包 | 清理动作 | 撞上写者的表现 | 解法 |
| --- | --- | --- | --- |
| `pkg/volume/cache`（#1660 / #1667） | 删除条目后回收**空父目录**（`prune.go`） | `mkdirat .sproxy-staging/...: Access is denied`（Windows）/ `ENOENT`（Unix）——写者刚 mkdir 的目录被删 | 写者侧统一经 `retryMkdirThen`：**重建目录 + 有界重试 3 次**（`dirOpAttempts`） |
| `pkg/volume/secretdata`（#1669） | 删除文件后回收**空容器**（`pruneEmptyDirsLocked`） | 复制/写入提交出「条目在、blob 不在」的幽灵条目 | **在途写计数** `writesInFlight > 0` 时不回收；`CopyFile` 补 `beginInflightWrite()` |
| `pkg/files`（#1673） | 清空回收站（`emptyTrashAt`） | 收尾 `RemoveAll(trash/)` 删掉**并发软删的唯一副本** ⇒ 永久丢失 | 只删**空**目录（`pruneEmptyTrashDirs`，`ENOTEMPTY` 即停） |
| `pkg/tempclean`（#1677） | 周期清孤儿临时目录（6h） | 删掉**本进程**临时根 / 长上传的工作目录 ⇒ 在途分块消失 | ① 跳过命名 `<当前 pid>-` 的目录；② 超龄看**子树最新 mtime**（`keepLiveDir` / `dirIsActive`）；非目录项只按自身 mtime |

### 已确认安全（勿重复审计）

| 位置 | 为什么安全 |
| --- | --- |
| `pkg/volume/secretdata/Rename`、`MakeDir`（`ensureContainer`） | 全程持 `s.mu`（含底层 I/O）⇒ 清理动作插不进来 |
| `pkg/volume/secretdata` 临时工作目录 | 进程内按目录互斥（`tmpDirMu`），`RemoveAll` 只在锁内 |
| `pkg/volume/cache` 的 `rebuilding` 期间 | 写入口统一以 `ErrRebuilding` 拒绝（`p.rebuilding` 原子标志） |
| `pkg/files/chunked_store_cleanup.go` | `cleanupSessionIfCurrent` 按「同 id 是否被新会话接管」判定 + `writeMu` |
| `pkg/cloud` 任务目录 | 「任务删除竞态守卫」+ 产物删除确认后才归还配额 + 有界重试 |
| `pkg/volumestate` 快照目录 | 删的是**可重建**缓存，竞态只丢快照（自愈） |
| `pkg/audit` / `pkg/accesskey` | 只删**文件**，不删目录 ⇒ 打断不了并发 `mkdir` |

## 3. 新增清理动作时的检查清单（逐条回答，缺一不可）

1. **谁是并发写者？** 该目录是否可能有另一个 goroutine/进程正在「mkdir 之后、落文件之前」？
   若可能有 ⇒ 收尾清理只能删**空的**目录（`os.Remove`，非空即停），**禁止 `RemoveAll`**。
2. **判据是什么时间点？** 是否基于快照（`WalkDir` 结果 / mtime / 索引）？快照之后的写入必须被
   视为「不可删」。
3. **清理任务跑在哪？** 若跑在业务进程内 ⇒ 必须**排除自己的临时根**（按 pid 或按路径前缀）。
4. **孤儿判定的 mtime 是哪一层的？** 目录 mtime 不等于活跃度 ⇒ 要么扫子树取最新，要么用
   liveness（pid/锁）。
5. **写者侧是否已登记在途？** 若该层已有 `writesInFlight` / `rebuilding` 之类的保护，**所有**
   「锁外多步 I/O + 锁内提交」的路径都必须登记（漏一个就复现一次 P0，见 #1669 的 `CopyFile`）。

## 4. 测试与门禁（按机制查，不当成「又一条规则」）

| 机制 | 用例 |
| --- | --- |
| 重试内核 | `TestRetryMkdirThen_Bounded`、`TestCreateStagingWith_RetriesWhenDirPruned`、`TestCreateStagingWith_RetriesWhenMkdirDenied`、`TestCreateStagingWith_BoundedRetries`、`TestWriteHandle_CommitRetriesWhenTargetDirVanishes`、`TestStagingProvider_CommitRetriesWhenTargetDirVanishes` |
| 写者绕过内核 | `TestCache_WritePathsUseMkdirRetry`（扫描面） |
| 在途写 | `TestCopyFile_RegistersInflightDuringUpload`（`gatedWriteFS` 确定性复现窗口）、`TestCopyFile_SelfCopyIsNoop` |
| 只删空目录 | `TestPruneEmptyTrashDirs_KeepsConcurrentEntry`、`TestEmptyTrash_CallSiteDoesNotRemoveAll`（**调用点**断言） |
| 孤儿判定 | `TestCleanupStaleAt_SkipsOwnProcessDir`、`TestCleanupStaleAt_KeepsDirWithRecentInnerActivity`、`TestCleanupStaleAt_RemovesAgedFileChild` |

**每条修复都做过变异验证**（共 12 次，全部命中）。两种典型变异：
把「只删空目录」换回 `RemoveAll`；把「跳过当前进程」删掉。

> **教训（重复出现 3 次）**：只测 helper 保护不了**调用点**——把调用点退回旧写法而 helper 用例
> 仍绿。补法有两种：调用点行为用例（如注入 `gatedWriteFS`），或调用点源码断言（如
> `TestEmptyTrash_CallSiteDoesNotRemoveAll`）。

## 5. 相关文档

- 错误面与状态码：[error-semantics.md](./error-semantics.md)（§3.1 缓存 staging 竞态）
- 加密卷临时目录与孤儿清理：[secret-volume.md](./secret-volume.md) §9.2
- 回收站语义：[api.md](./api.md) §回收站（并发软删除保护）

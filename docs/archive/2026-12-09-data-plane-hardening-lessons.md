# 数据面删除、并发与账本硬化：经验与判据（2026-12-09）

> 本文是 2026-12 一批（约 30 个 PR）的数据面硬化沉淀，覆盖上传/下载/存储/缓存的
> 删除顺序、失败恢复、并发锁、搜索索引、账本身份与门禁踩坑。**结论优先**；实现细节用
> 文件/函数指针，不复制代码。AGENTS.md/CLAUDE.md 只保留可执行纪律，本文保留背景与案例。

## 1. 删除顺序：数据文件先，meta 最后

### 判据
1. **用户数据删除**：先删数据文件（分块/parity/去重池 blob/回收站主文件），全部成功后才删 meta。
2. **数据删除失败 ⇒ 保留 meta**（重启锚点/重试依据），并上报可重试事项。
3. **meta 删除失败（数据已删）** 是相反方向的代价：可能留下不完整条目（ghost），由
   `blob_cleanup_failed` 事项 + GC 收敛。不能只改顺序而不定义该失败语义。
4. `os.RemoveAll` / `WalkDir` 内部顺序不可依赖。需要顺序时显式分阶段：
   `KindChunk → KindFileMeta → KindDirMeta → 子目录`；会话目录 `数据 → session.json → 目录`。
5. 清理入口必须校验路径形态：回收站硬删/恢复**只接受主条目**；meta sidecar 路径必须 400，
   否则会「只删 meta、主数据残留」。

### 典型落点
- `pkg/volume/secretdata`：`removeVersionMetaPaths`/`applyDeferredDeletion`、空容器回收
  `deleteContainerFiles`、容器树 `deleteTreeContainerEntries`、GC 墓碑阶段。
- `pkg/volume/cache`：`PurgePrefix`/`DeleteEntry`/`Invalidate*`/淘汰/核对。
- `pkg/files`：会话目录 `removeSessionDirDataFirst`、回收站 `emptyTrashAt` 两遍扫描、
  `PurgeTrashEntry`/`RestoreTrash` 主条目校验。

## 2. 长删除不能持锁：deleting 栅栏

### 模式
1. 锁内收集匹配集合并标 `deleting`（file 级），解锁。
2. 锁外删物理文件（逐条容错）。
3. 回锁内**只摘仍与快照完全一致的记录**；并发写回的新记录保留。
4. 删除失败：保留记录、清 deleting，可重试。
5. 读路径 `openPinnedEntry` 命中 deleting ⇒ **miss + 回源**，不能命中正在删除的旧文件。
6. `closed`/`rebuilding` 窗口：中止摘状态并清栅栏。

### 关键细节
- 只按 ref 删除不够：并发写可能复用 content-addressed meta/chunk。快照比较必须包含
  `State/Storage/Size/MTime/AccessAt/LocalHash/ETag/Part/恢复标记`（`sameEntrySnapshot`）。
- 删除失败恢复状态/记账时，**同时恢复盘亲和**，否则同 ref 后续写会落到别的盘形成跨盘副本。
- deleting 检查不要额外加一次锁：读命中把「deleting 检查 + Pin」合并为一次临界区
  （`pinForRead`）。这是热路径优化，不影响栅栏语义。

## 3. 回收站/会话目录的两个额外坑

- 回收站清空若「先收集全部条目再删」会放大内存；改为**两遍 WalkDir**：第一遍主数据、
  第二遍 meta；第二遍对「主文件仍存在/Stat 不可判定」的 meta 跳过，防并发软删的新 main+meta
  被误删。
- 会话清理/创建失败回滚不能直接 `os.RemoveAll`；统一 `removeSessionDirDataFirst`：
  `session.json` 外数据 → session.json → 目录。数据删除失败保留 session.json。

## 4. 下载完整性：短读必须 500

- 本地普通卷/at-rest 加密卷/external 卷分块：`len(data) != length` ⇒ 释放缓冲、记录、**500**。
  否则 200 + 短体，客户端按 Content-Length 读取会静默得到损坏文件。
- 加密卷大 offset 定位必须 `Seek/SeekPlain`（只读块长度头），禁止 `CopyN` 丢弃前缀
  （会解密 offset 全部前缀）；`encReadCloser` 已在位/未读不重开，已读后回退才重开。
- 缓冲池要明确所有权：响应写完后 release；错误/短读路径也 release；超大块不塞回小池。

## 5. 搜索：复用已加密索引，能力放对层

- 外部 secretdata 卷搜索可直接读其**加密索引快照/内存索引**（`ListAllEntries`），
  不新增明文目录快照；其它外部卷回落 `ListDirView`。
- **禁止业务代码 `.Inner()` 绕装饰器**（R22）。可选能力应在装饰层转发（如
  `CapacityFS.ListAllEntries`），由装配层做类型断言；这样不破坏封印/容量语义。
- 单卷超时（3s）防止慢卷独占全局 10s；慢卷标 `truncated`，但**不能因前卷 truncated
  就停止合并后续卷**（否则快卷结果被吞）。
- 搜索入口支持 `--volume`/`?volume=` 是实际体验优化：全卷慢时可定向到毫秒级卷。
- 预算/深度/截断语义保持不变；慢卷结果完整需用户定向。

## 6. 账本：稳定身份与旧 shard 合并

- `hostname-PID` 每次重启产生新 shard，旧 shard 永久累积。改为本地槽位锁
  （`host-slot-N`，`pkg/leader` flock/LockFileEx）：同主机多进程不同槽、重启复用同槽。
- 旧 shard 合并（Linux，PID 存活判定）：
  1. 本地 merge lock 串行；
  2. 仅合并同主机、PID 已退出的 `hostname-PID` 分片；
  3. **先原子写 `merge.<node>.json`（names+total）**，`Total` 加 total 并跳过旧名；
  4. 再删旧 shard/snap。崩溃在 3/4 之间不会双计。
- 旧节点解析易错：`hostname-PID` 的 host 必须去掉最后数字段再比较，否则合并不触发
  （本次真实踩坑）。
- 非 Linux 保守跳过合并；稳定槽位仍生效。不要在没有跨进程锁的情况下做「先删后加」。

## 7. 测试与门禁

- 删除类改动必须有**故障注入**（成功/数据删失败/meta 删失败/崩溃窗口），不能只测 happy path。
- 新包/新能力会同时触发：notest 测试文件、R6 Levels、R21/R24 装饰器转发、R27 external FS
  登记、R78 装配根预算。**不要到最后 CI 才补**；能下沉到 `pkg/server/<x>` 就下沉。
- Linux 专属测试在 Windows 会 skip；本地绿不能替代 CI Linux 结果。
- 已知 flake（Windows 文件锁、mux 时序、UI 分享/轮询）先取失败日志确认无关，再 rerun；
  不要先改实现/门禁。
- 搜索/缓存真实性能先测再改：本批实测「全卷 10s」根因是慢外部卷，不是 secretdata 索引；
  定向卷 15ms，单卷超时把全卷压到 3s。

## 8. 发布与脱敏

- 真机数据只用于验证，**不进入代码/测试/文档/PR body/commit**；统一占位（`EXAMPLE-*`、
  `example.com`、`127.0.0.1`）。本批顺带清理了历史真实番号注释。
- 部署前备份二进制、验证 healthz；失败可回滚。文档改动优先与代码同 PR；纯文档走
  docs-only 通道。
- 结论先进权威文档（`docs/*.md`），过程/案例进本归档；不要保留操作日志式“先 A 再 B”清册。

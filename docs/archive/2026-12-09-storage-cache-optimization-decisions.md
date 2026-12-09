# 存储/缓存优化决策记录（2026-12-09）

> 本文记录本轮存储/缓存优化的**已交付项、剩余项决策与真机验证口径**，供后续复用。
> 不记录操作步骤；实现细节用文件/函数指针。

## 1. 已交付

| 项 | PR | 落点/效果 | 验证 |
|---|---|---|---|
| 加密卷 `LogicalSize` 复用明文大小缓存 | #2147 | `pkg/storage/root.go`：`lookupPlaintextSize` / `storePlaintextSize`；加密分块下载不再每个块扫描全文件块头 | 缓存命中测试；`pkg/storage`/`pkg/files`/archcheck 全绿 |
| 审计冷段首/末时间缓存 | #2152 | `pkg/audit/cold_cache.go`：`ColdMetaCache`；`ListColdCached`/`ReadTailColdCached`/`QueryColdCached`；未变化冷段不再重复首尾区间探测 | fake FS 区间计数：第二次零探测；R40 登记 |
| 外部卷搜索显式 timeout | #2154 | `SearchQuery.VolumeTimeout`；`/api/files/search?timeout=`；`sclient search --timeout`；默认 3s、上限 30s | 非法/合法参数测试；文档同步 |
| session 持久化临时文件移出会话目录 | #2158 | `atomicfile.WriteWithCommitIn`；持久化临时文件放 `baseDir`，清理不再撞 Windows 占用 | 清理竞态用例连跑 20 次 |

### 已交付项的边界
- `LogicalSize` 缓存只覆盖**同一 `(rel,csize,mtime)`**；覆盖写后 mtime/size 变化会重新探测。
- 审计缓存只缓存 `mtime > 0` 的冷段；mtime 未知时保持探测，避免误跳过。
- 搜索 `timeout` 只影响外部卷单卷遍历；默认行为不变。

## 2. 剩余项决策

### P3 外部卷搜索预热/持久化快照：**暂不排期**

**现状事实**
- 搜索已通过 `ListDirView` 使用 `volumestate.CacheFS`（TTL=0、写穿、`volume refresh`）。
- 首次冷遍历才付远端成本；之后命中目录缓存。
- P2 已提供显式 `--timeout`，慢卷不必依赖预热。

**不做的理由**
1. 预热只改善“重启/刷新后的首次搜索”，而大卷预热会造成远端列举风暴、限流和启动变慢；
2. 持久化快照需要新格式、原子写、配额、失效/版本与跨 owner 隔离；
3. 外部目录可能被进程外修改，快照容易变成“完整但陈旧”；
4. 与 `volumestate` 的目录缓存语义高度重复。

**重启条件**
- 真机指标证明“重启后首次搜索”是高频核心痛点；或用户明确要求冷启动也秒级完整。
- 若做：先做 opt-in 后台预热（不阻塞启动、限并发、可取消）；持久化快照必须带 generation/mtime 失效与磁盘配额。

### P4 atomicfile 父目录 fsync：**不默认做**

**现状事实**
- `internal/atomicfile` 已 `file.Sync()` + 临时文件 rename，但未 fsync 父目录。
- 严格崩溃一致性上，rename 后断电可能丢目录项。

**不默认做的理由**
- 该工具覆盖 session sidecar、checksum sidecar、accesskey、state、UI prefs、hub 持久化等；
- 每个分块 sidecar 写都多一次目录 fsync，直接放大上传元数据成本；
- Windows 目录 fsync 语义与错误策略需要单独实现。

**决策**
- 保持默认行为；
- 如未来有实际崩溃事故，设计显式 durability 选项，仅对关键元数据开启，不全局改默认。

### secretdata 内层缓存：**先验证，不改代码**

**代码事实**
- `cmd/sproxy/secret_register.go` 设置 `opts.CachePool = secretdataWindowPool(v)`；
- `pkg/volume/secretdata/secretdata.go` 的 `attachStageDownloader` 在 `CachePool + VolumeName + 非本地 inner` 时装配窗口缓存；
- 因此“secretdata 内层完全不经缓存”只可能是**旧二进制/旧接线/配置未命中**，不是当前代码的必然结论。

**真机观察（不完整）**
- 缓存池已有数千条 clean 条目、约数 GiB 占用，说明池生效；
- 但 `sproxy_remote_cache_hits_total` 仍为 0：该指标统计 capacity `CachedFS` 命中，**不覆盖** secretdata 窗口下载器的命中；
- 对一个测试小文件重复 `/download/chunk` 仍观察到 `rangeGET`；真机日志同时显示该对象被缓存策略拒绝：
  `cache: 策略判定不缓存 ... reason=private_not_allowed private=true` ⇒ **private 文件按策略不缓存**，
  这属预期行为，不能用于判定内层缓存损坏；验证必须选非 private、且在缓存前缀规则内的对象。

**验证判据（后续按此执行）**
1. 选一个**位于缓存前缀规则内**、已被池缓存的 4 MiB 窗口对象；
2. 连续读同一 chunk 3 次，观察 `baidupcs rangeGET` 次数应从 3 → 1；
3. 若仍为 3：
   - 检查 `legacyWindowPoolName` 是否命中该卷/前缀；
   - 检查传给 secretdata 的 `CachePool`/`VolumeName` 非空；
   - 检查 `attachStageDownloader` 是否因 inner 被误判为本地卷而跳过；
4. 只有确认“目标在规则内且仍未命中”才开代码修复 PR；不得凭一次小文件观察直接改缓存接线。

## 3. 决策原则（可复用）

1. **先证据后优化**：没有真机命中率/延迟/rangeGET 对照，不新增缓存层或改变默认行为。
2. **默认高效可靠**：预热/持久化快照/父目录 fsync 这类有持续成本的能力必须 opt-in，且要有失效与配额设计。
3. **缓存只减少重复工作**：缓存键必须包含 size/mtime（或 generation）；未知/不可判定时 fail-open 到真实读取，不能伪造完整结果。
4. **指标要能归因**：`remote_cache_hits_total=0` 不等于“缓存未生效”，先确认指标语义与观察路径，再下结论。
5. **性能改动带边界**：P0/P1/P2 都有单元/契约测试；未做大规模真机基准的项，文档明确标注而非声称已量化。

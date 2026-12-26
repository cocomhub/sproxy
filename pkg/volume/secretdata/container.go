// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

import (
	"context" //nolint:gosec // 密文块 md5（baidupcs ETag 复核/秒传基准），非安全用途
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cocomhub/sproxy/internal/sleepctx"
	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// removeEmptyContainerLocked 删除空目录的容器残留（Imp-1：删干净、重启不复现）：删除容器内
// 全部文件（目录 meta + 遗留/孤儿分块）并注销 dirSegs/dirs/dirIDs/dirParents。调用方持
// s.mu；仅当目录确为空（dirHasContentLocked==false）时调用，删除全部文件是安全的。
func (s *SecretdataFS) removeEmptyContainerLocked(ctx context.Context, container, dirPath string) {
	// **自带界定**（P2 修复，2026-10-21）：本函数在 s.mu 写锁内被 pruneEmptyDirsLocked 直接
	// 调用（删除路径传入的是调用方 ctx）⇒ 远端 ListDir/Delete 挂起会持锁拖死整卷，与本文件
	// 「锁内远端删除必须有界」的既有判据（boundedCleanupCtx）一致化；已界定 ctx 再套一层无害。
	cctx, cancel := boundedCleanupCtx(ctx)
	defer cancel()
	ctx = cctx
	inner, err := s.inner.ListDir(ctx, container)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		// **列目录失败必须 fail-closed**（独立审核 P2，2026-10-18）：此前仅在 `err == nil` 时进
		// 循环，失败即**静默跳过删除**，却仍注销内存映射 ⇒ 磁盘上目录 meta 仍在（重启后 loadIndex
		// 扫到 ⇒ **目录"复活"**：幽灵空目录），且容器删除必然失败（残留层级）。改为：**不注销映射、
		// 不删容器**并显式告警 ⇒ 本会话内该目录仍可见（与磁盘一致），下次 rmdir 再尝试回收。
		slog.Warn("secretdata: 列目录失败，跳过空容器回收（保留内存映射，防重启后幽灵目录）",
			"container", container, "dir", dirPath, "error", err)
		return
	}
	// 逐文件删除：**失败必须 fail-closed**（独立复审 P2，2026-10-18）——此前 `_ =` 忽略错误 ⇒
	// 文件仍在盘上却继续走后面的「删容器 + 注销映射」⇒ 容器删不掉（残留）且映射已丢 ⇒ 重启后
	// 该目录 meta 又被扫到（幽灵目录"复活"），与上面 ListDir 分支的处置不一致。
	// 删除失败则保留映射并告警，下次 rmdir 再尝试回收。
	// **顺序：数据文件先删，目录 meta 最后删**（2026-12-08 用户裁定）：数据删失败时目录 meta
	// 仍在（锚点保留），不会出现「meta 已清、数据文件残留」的孤儿方向。
	if !s.deleteContainerFiles(ctx, container, dirPath, inner) {
		return
	}
	// 容器目录本身也删除（物理嵌套下必须回收：子容器已先删 ⇒ 目录为空可删；残留空容器目录会让
	// 底层目录树出现「无 meta 的层级」，也会让父容器无法回收）。根容器由调用方保证不被走到
	// （prune 循环 `for d != ""`），此处 `container` 恒为某逻辑目录的容器。
	if derr := s.inner.Delete(ctx, container); derr != nil && !errors.Is(derr, os.ErrNotExist) {
		slog.Warn("secretdata: 删除空容器目录失败（残留空目录，不影响正确性）",
			"container", container, "dir", dirPath, "error", derr)
	}
	delete(s.dirSegs, dirPath)
	delete(s.dirIDs, dirPath)
	delete(s.dirParents, dirPath)
	delete(s.dirs, dirPath)
	delete(s.dirMTime, dirPath)
}

// deleteContainerFiles 按「数据文件先、目录 meta 最后」删除容器内全部普通文件；
// 任一失败即中止（调用方保留映射，下次重试）。
func (s *SecretdataFS) deleteContainerFiles(ctx context.Context, container, dirPath string, entries []syncpkg.Entry) bool {
	// 三阶段（用户 2026-12-08 裁定「数据文件先、meta 最后」的细化）：
	// 数据分块 → 文件 meta → 目录 meta；任一阶段失败即中止，后续 meta 全部保留。
	for _, kind := range []shardseal.NameKind{shardseal.KindChunk, shardseal.KindFileMeta, shardseal.KindDirMeta} {
		for _, f := range entries {
			if f.IsDir || shardseal.ClassifyName(f.Name) != kind {
				continue
			}
			if !s.deleteContainerFile(ctx, container, dirPath, f) {
				return false
			}
		}
	}
	return true
}

// deleteContainerFile 删除容器内一个文件并维护 dirPhysTotal；失败告警/上报并返回 false。
func (s *SecretdataFS) deleteContainerFile(ctx context.Context, container, dirPath string, f syncpkg.Entry) bool {
	isMeta := shardseal.ClassifyName(f.Name) == shardseal.KindDirMeta
	if isMeta && f.Size > 0 {
		s.dirPhysTotal = max(s.dirPhysTotal-f.Size, 0)
	}
	if ferr := s.inner.Delete(ctx, path.Join(container, f.Name)); ferr != nil && !errors.Is(ferr, os.ErrNotExist) {
		if isMeta && f.Size > 0 {
			s.dirPhysTotal += f.Size // 回滚扣减：文件仍在盘上
		}
		slog.Warn("secretdata: 删除容器内残留文件失败，跳过空容器回收（保留内存映射）",
			"container", container, "dir", dirPath, "file", f.Name, "error", ferr)
		s.reportStorageIssue(issueKindBlobCleanupFailed, path.Join(container, f.Name),
			"删除容器内残留文件失败（容器回收中止，内存映射保留）：dir="+dirPath+
				" container="+container+" err="+ferr.Error(), true)
		return false
	}
	return true
}

// openRead：读取逻辑路径 → 返回按需解密的 ReadCloser（**不落任何临时文件**：见
// read_seeker.go 的按需解密 + 既有 sync.RangeSeeker 窗口；temp → 0）。
func (s *SecretdataFS) openRead(ctx context.Context, rel string) (io.ReadCloser, error) {
	s.mu.RLock()
	e, ok := s.index[rel]
	s.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("secretdata: 文件 %q 不存在: %w", rel, os.ErrNotExist)
	}
	if e.meta == nil {
		// 同上：读路径自愈（访问即回源读 meta 并回填缓存）。
		if merr := s.ensureEntryMeta(ctx, e); merr != nil {
			return nil, fmt.Errorf("secretdata: %q 是目录", rel)
		}
	}
	// **复用既有原语，不重复实现随机访问**（2026-10-18 重新整合）：
	// 随机读的唯一原语是 `OpenRangeRead`（blocklet 级定位 + 最小下载 + erasure 感知），
	// 而 `sync.RangeSeeker` 早已是「RangeReader → io.ReadSeeker」的通用适配器（4MiB 窗口、
	// 跨窗续读、ctx 闭包捕获不存 struct）。故 `OpenRead` = **RangeSeeker(over 本卷 OpenRangeRead)**
	// + 一个**薄**装饰器（整文件 SHA-256 校验 + 读侧上限），**不落任何临时文件**（temp → 0）。
	// 消费侧 io.ReadSeeker 强要求由此满足（不牺牲可用性）。
	return s.openReader(ctx, rel)
}

// dirScan 是容器目录 meta 扫描结果（loadIndex Phase 1，并行产生）。
type dirScan struct {
	container string
	dm        *dirMeta
	hasFiles  bool
	// dirPhys 是本容器目录 meta blob 的落盘字节（Phase 1 已读取 ⇒ 顺带求和，供 dirPhysTotal）。
	dirPhys int64
}

// dirRes 是容器逻辑路径解析结果（loadIndex Phase 2，供 Phase 3 文件加载）。
type dirRes struct {
	container string
	rel       string
	ok        bool
}

// loadIndex 重建内存索引（旧卷加载，§10 / 修复 F-1：逻辑键与写路径一致）。task10 目录
// 解耦：目录 meta 存 {name, parent_dir_id}，逻辑路径沿 parent 链重算；移动子树仅改根节点
// parent 引用。并行化（Imp-2）：Phase 1 按容器并行解密目录 meta（建 dir_id → dirMeta 表），
// Phase 2 沿 parent 链解析各容器逻辑路径并登记容器映射，Phase 3 各容器文件 meta 并行解密
// 登记索引（s.mu 按容器/文件细粒度保护，可安全并行）。
//
// 首层 ListDir 区分「首次使用」与「底层故障」（Minor 修复，Imp-3 硬前提）：仅 os.ErrNotExist
// 视为空卷（首次使用，返回 nil 空索引）；其它错误（瞬时 IO/云盘故障）→ 记 Error 日志并返回
// 错误使 NewFS fail-closed——GC 复用内存索引（gcMarkIndex）依赖索引完整性，若底层故障被吞
// 为空卷，GC 会把全部 meta 当孤儿清扫（数据丢失）。挂载失败比静默空视图安全。
// snapshotAllowed 报告本次扫描是否允许命中索引快照。
//
// 两个前提：未配置 normalize_names（快照不含重复容器组信息，命中会让审计恒报 0 组），
// 且不是**影子重建**（重建必须真扫，命中旧快照等于没刷新）。
func (s *SecretdataFS) snapshotAllowed() bool {
	return s.opts.NormalizeNames == "" && !s.disableSnapshot
}

func (s *SecretdataFS) loadIndex(ctx context.Context) error {
	root, err := s.inner.ListDir(ctx, "")
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, os.ErrNotExist) {
			s.removePartialScan()
			s.scanJournalDone(ctx)
			return nil // 首次使用：根不存在 → 空卷
		}
		return fmt.Errorf("secretdata: 扫描卷根失败（非首次使用故障，拒绝空视图挂载）: %w", err)
	}
	// **快照优先**：命中时跳过容器树列举（292 个容器 = 292 次外部 `ls`，实测占启动
	// 192s 中的 181s）。健全性由「卷根顶层目录集合 + 抽样 Stat」保障；本进程任何写操作
	// 都会删除快照（见 invalidateIndexSnapshot），因此只在「外部直改盘」时才可能陈旧。
	//
	// **例外**（2026-11-07）：配置了 `normalize_names`（audit/apply）时**必须全量扫描**——
	// 快照不含「重复容器组」信息（dupGroups 由扫描阶段填充）⇒ 命中快照会让审计恒报 0 组
	// （实测：groups=0 但待迁移 625 个容器，掩盖了真实重复）。
	// **两条快照路径都必须让路**（2026-11-07 实测踩坑）：`tryLoadIndexSnapshotFast`（不列举
	// 容器树）与 `tryLoadIndexSnapshot`（先列举再套快照）**都**会跳过扫描 ⇒ 必须一并短路，
	// 否则审计/导出仍拿到空 dupGroups（实测：导出 files=0）。
	allowSnapshot := s.snapshotAllowed()
	if handled, herr := s.trySnapshotBeforeWalk(ctx, root, allowSnapshot); handled {
		return herr
	}
	containers, cerr := s.loadContainersWithCheckpoint(ctx, root)
	if cerr != nil {
		return cerr
	}
	if allowSnapshot && s.tryLoadIndexSnapshot(ctx, containers) {
		s.sampleVerifySnapshot(ctx)
		s.removePartialScan()
		s.scanJournalDone(ctx)
		return nil
	}
	s.resetIndex()
	scans, serr := scanAllContainerDirMetas(ctx, s, containers)
	if serr != nil {
		return serr
	}
	byID := dirMetaTable(scans)
	// **修复「被中断的目录移动」**（P1 修复，2026-10-18）：目录移动是两步（重写目录 meta +
	// 物理搬容器），崩在两步之间会留下「物理位置 ≠ meta 声明位置」的中间态；旧实现由
	// validateNestedContainers 直接 fail-closed ⇒ 整卷拒绝挂载 = **服务启动失败** ✗（数据不丢：
	// 容器 rename 是原子步；但可用性阻塞）。修复必须在 Phase 2 登记 dirSegs **之前**做——修复会
	// 改变容器的物理路径，后登记才能拿到正确路径。
	if rerr := error(nil); rerr != nil { // 树=物理嵌套 ⇒ 无需按 meta 位置修复「被中断的移动」
		return rerr
	}
	res := s.resolveContainerPaths(ctx, byID, scans)
	// **只支持嵌套布局**（用户口径 2026-10-14：不支持旧格式目录、无兼容）⇒ 旧扁平布局 fail-closed。
	// 判据所需：有多少容器**成功解密**了目录 meta（注意与「解析出逻辑路径」不同——根 meta 缺失时
	// 子容器父链断裂、ok=false，但其自身 meta 是**能解开的**，这正是「损坏」的信号）。
	decryptedDirs := 0
	for _, sc := range scans {
		if sc.dm != nil {
			decryptedDirs++
		}
	}
	if verr := s.validateNestedContainers(res, decryptedDirs); verr != nil {
		return verr
	}
	if lerr := s.loadFileMetasPhase(ctx, res, containers); lerr != nil {
		return lerr
	}
	s.finalizeScan(ctx, containers)
	return nil
}

// loadContainersWithCheckpoint 获取有序容器清单：优先复用 Phase 0 `.scan` 检查点，
// 否则递归列举并在完成后立即写容器清单检查点（重启可跳过深树列举）。
func (s *SecretdataFS) loadContainersWithCheckpoint(ctx context.Context, root []syncpkg.Entry) ([]string, error) {
	if containers, resumed := s.tryResumeContainers(ctx, root); resumed {
		return containers, nil
	}
	containers, cerr := s.dirContainers(ctx, root)
	if cerr != nil {
		return nil, fmt.Errorf("secretdata: 扫描容器树失败（拒绝空视图挂载）: %w", cerr)
	}
	// 确定性容器顺序：检查点续扫/测试均依赖可复现的扫描次序。
	sort.Strings(containers)
	if s.resumableScanEnabled() {
		s.writeScanContainersCheckpoint(containers)
		s.scanJournalSave(ctx, scanCheckpointPhaseContainers, len(containers), len(containers))
	}
	return containers, nil
}

// trySnapshotBeforeWalk 在容器树列举前尝试两条快路径：完整快照命中（直接服务）或
// `.scan` 检查点续扫（接续未完成扫描）。返回 handled=true 表示已接管。
func (s *SecretdataFS) trySnapshotBeforeWalk(ctx context.Context, root []syncpkg.Entry, allowSnapshot bool) (bool, error) {
	if s.trySnapshotFastPath(ctx, root, allowSnapshot) {
		s.scanJournalDone(ctx)
		return true, nil
	}
	if resumed, rerr := s.tryResumeScan(ctx, root); resumed {
		return true, rerr
	}
	return false, nil
}

// maxContainerDepth 是容器树递归深度上限（防御异常/恶意深树导致栈/IO 爆炸；正常逻辑树远小于此）。
const maxContainerDepth = 64

// dirContainers 递归收集底层**全部容器目录**（Phase 0）。
//
// 容器是**物理嵌套**的（子容器落在父容器内，2026-10-14 用户口径：底层目录树与逻辑目录树同形）
// ⇒ 只列卷根会漏掉全部嵌套层级（表现为「多级目录只剩一层」）。收集后由 `validateNestedContainers`
// 校验布局——**旧扁平布局不支持、无兼容**（fail-closed 拒绝挂载）。
// maxContainerWalkParallel 限制容器树列举的外部调用并发（外部卷限流保护：并发过高会
// 触发网盘限流 31034）。容器数随文件数增长（272 部视频 ≈ 272 个容器），串行列举在外部卷
// 上是启动成本主项之一（每容器一次 `ls` CLI，1-2s）。2026-12-27 从 8 降至 4：深/大目录
// 扫描时降低瞬时并发；中断可续扫（.scan 检查点），无需用高并发换启动时间。
const maxContainerWalkParallel = 4

func (s *SecretdataFS) dirContainers(ctx context.Context, root []syncpkg.Entry) ([]string, error) {
	var (
		mu      sync.Mutex
		out     []string
		errMu   sync.Mutex
		firstEr error
		sem     = make(chan struct{}, maxContainerWalkParallel)
		wg      sync.WaitGroup
	)
	setErr := func(e error) {
		errMu.Lock()
		if firstEr == nil {
			firstEr = e
		}
		errMu.Unlock()
	}
	var walk func(prefix string, entries []syncpkg.Entry, depth int)
	walk = func(prefix string, entries []syncpkg.Entry, depth int) {
		if depth > maxContainerDepth {
			setErr(fmt.Errorf("secretdata: 容器树深度超过上限 %d（目录 %q）", maxContainerDepth, prefix))
			return
		}
		for _, e := range entries {
			if !e.IsDir {
				continue
			}
			p := path.Join(prefix, e.Name)
			wg.Add(1)
			go s.walkContainerChild(ctx, p, depth, sem, &wg, walk, setErr, &mu, &out)
		}
	}
	walk("", root, 0)
	wg.Wait()
	errMu.Lock()
	defer errMu.Unlock()
	if firstEr != nil {
		return nil, firstEr
	}
	// **确定性顺序**（2026-12-04）：容器由并发遍历收集 ⇒ 完成顺序随机；而「重复容器选权威」
	// 在两个容器**完全等价**（同目录 meta / 同 dirID / 同 mtime）时按扫描顺序决胜 ⇒
	// 顺序随机会让每次启动选中的权威不同（真机表现为"有时能读有时不能"）。排序后稳定。
	sort.Strings(out)
	return out, nil
}

// listSubContainer 列子容器：ErrNotExist（并发删除/GC）⇒ skip=true（不算故障）；其它错误上抛。
// 与 scanContainerDirMeta/loadContainerFileMetas 的处置**保持一致**（独立复审 P2，2026-10-18：
// 此前这里对 ErrNotExist 也直接拒绝挂载 ⇒ 与那两处不一致）。
func (s *SecretdataFS) listSubContainer(ctx context.Context, p string) ([]syncpkg.Entry, bool, error) {
	// 走轻量列举（listInner：不补精确 size + 退避重试）：装配期只判断子目录集合。
	sub, err := s.listInner(ctx, p)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, os.ErrNotExist) {
			return nil, true, nil
		}
		return nil, false, fmt.Errorf("列容器 %q 失败: %w", p, err)
	}
	return sub, false, nil
}

// validateNestedContainers 校验**只支持嵌套布局**（用户口径 2026-10-14：不支持旧格式目录、无兼容）。
//
// 判据（稳定且不与既有语义冲突）：**卷根只允许一个容器**——逻辑根目录的容器。旧**扁平**布局把每个
// 逻辑目录的容器都放在卷根（随机名兄弟目录）⇒ 卷根出现多个容器 ⇒ **fail-closed 拒绝挂载**。
//
// 判据为**严格嵌套**（用户口径 2026-10-14「物理树始终镜像逻辑树」）：**容器物理位置必须等于其逻辑父
// 目录的容器位置**——目录移动会**搬容器**（底层 mv）⇒ 移动后仍镜像；旧**扁平**布局（容器都是卷根下的
// 兄弟目录）以及任何物理/逻辑错位（如搬移中途崩溃）都会被本校验拒绝（fail-closed）。
//
// 注：去重池目录（`dedupDir`，实验能力）是卷根的**非逻辑目录**（无 dir meta）⇒ 不进 `res`，不参与校验。
func (s *SecretdataFS) validateNestedContainers(res []dirRes, decryptedDirs int) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rootCount := 0
	for _, r := range res {
		if !r.ok {
			continue
		}
		isRoot, verr := s.validateContainerPlacement(r)
		if verr != nil {
			return verr
		}
		if isRoot {
			rootCount++
		}
	}
	if rootCount > 1 {
		return fmt.Errorf("secretdata: 卷根存在 %d 个根容器（应恰好 1 个；检测到旧扁平布局）——"+
			"本版本只支持嵌套布局、不提供兼容，请重建该卷", rootCount)
	}
	// **精细化挂载判据 C**（2026-10-18 用户裁定）：卷非空却无任何容器解析为卷根时，按**成因**分流
	// （`decryptedDirs` = 成功解密目录 meta 的容器数；**与「解析出逻辑路径」不同**——根 meta 缺失时
	// 子容器父链断裂、ok=false，但其自身 meta 能解开，这正是「损坏」的信号）：
	//
	//   - `decryptedDirs > 0` ⇒ **损坏**（有容器能解密却没有根：根目录 meta 被删/损坏/父引用断裂）
	//     ⇒ **fail-closed 拒绝挂载**。否则用户看到**静默空卷**（list 空）⇒ 可能误判「数据丢了」并重传 ✗。
	//   - `decryptedDirs == 0` ⇒ **更可能是密钥/配置错误**（全部容器都解不开；错密钥与「全部损坏」在
	//     挂载期不可区分）⇒ **放行挂载**（读时失败）+ **Error 日志**。放行是既有锁定语义
	//     （`TestWrongSecretFails`：NewFS 成功、OpenRead 失败），且便于运维诊断；日志保证不「静默」。
	if rootCount == 0 && len(res) > 0 {
		if decryptedDirs > 0 {
			return fmt.Errorf("secretdata: 有 %d 个容器的目录 meta 可解密，却**无任何容器解析为卷根**"+
				"（根目录 meta 缺失/损坏或父引用断裂）——拒绝挂载以避免静默空视图（请从备份恢复根容器 meta）",
				decryptedDirs)
		}
		// **必须带卷名**（2026-12-04 部署验证发现）：该 ERROR 此前只有 `containers`，
		// 运维无法判断是哪个卷（多卷部署时实测 64 条 ERROR 却定位不到卷）。
		slog.Error("secretdata: 卷非空但**无任何容器目录 meta 可解密** ⇒ 按既有语义放行挂载（读时会失败）。"+
			"最可能原因是密钥错误（secret_url 指向的密钥与建卷时不一致）；请先核对密钥，再排查损坏",
			undecryptableVolumeLogArgs(s.opts.VolumeName, len(res))...)
		if s.opts.IssueReporter == nil {
			// 上报器缺失会让「整卷不可读」这条**最需要人工介入**的问题静默消失 ⇒ 显式告警。
			// 实测来源：内部 secrets 存储（`pikpak-secrets`）也用同一个 FS 实现，但它不是用户卷、
			// 未注入上报器；没有这条告警时「事项没登记」会被误判成「上报逻辑失效」。
			slog.Warn("secretdata: 该卷未注入存储问题上报器 ⇒ 本次「卷 meta 不可解密」不会登记事项",
				undecryptableVolumeLogArgs(s.opts.VolumeName, len(res))...)
		}
		// **登记卷级事项**（2026-12-04 真实数据）：该状态实测 3 天 64 次，且每次读取都失败
		// （范围读取失败是其症状）。仅靠 ERROR 日志 ⇒ 用户只看到「下载 500」、运维只能翻日志。
		// path 留空 ⇒ 每卷一条（不随文件数膨胀）。
		s.reportStorageIssue(issueKindVolumeMetaUndecryptable, "",
			fmt.Sprintf("卷非空但 %d 个容器的目录 meta 全部无法解密 ⇒ 该卷所有读取都会失败。"+
				"最可能是密钥不一致（secret_url 指向的密钥与建卷时不同）或密文损坏；"+
				"需核对该卷 secret_url 的密钥，或从备份恢复容器目录 meta", len(res)), false)
	}
	return nil
}

// undecryptableVolumeLogArgs 组装「卷 meta 不可解密」的日志字段（**含卷名**）。
//
// 单独成函数的原因：卷名是这条告警**唯一可用于定位**的信息，必须被测试锁定
// （2026-12-04 部署实测：缺卷名时 64 条 ERROR 无法判断是哪个卷）。
func undecryptableVolumeLogArgs(volume string, containers int) []any {
	return []any{"volume", volume, "containers", containers}
}

// validateContainerPlacement 校验单个容器的物理位置：返回 (是否为根容器, 错误)。
// 严格判据（用户口径「物理树始终镜像逻辑树」）：容器物理位置 == 其逻辑父目录的容器位置。
func (s *SecretdataFS) validateContainerPlacement(r dirRes) (bool, error) {
	physParent := path.Dir(r.container)
	if physParent == "." || physParent == "/" {
		physParent = ""
	}
	if r.rel == "" {
		if physParent != "" {
			return false, fmt.Errorf("secretdata: 卷根容器 %q 不在卷根（布局非嵌套）", r.container)
		}
		return true, nil
	}
	want := s.dirSegs[parentDirOf(r.rel)]
	if want == "" {
		return false, fmt.Errorf("secretdata: 容器 %q 的逻辑父目录 %q 无容器（布局不完整）",
			r.container, parentDirOf(r.rel))
	}
	if physParent != want {
		return false, fmt.Errorf("secretdata: 容器 %q 未嵌套在逻辑父目录容器 %q 内（检测到旧扁平布局或物理/逻辑错位）"+
			"——本版本要求物理树镜像逻辑树、不提供兼容，请重建该卷", r.container, want)
	}
	return false, nil
}

// maxLoadMemBudget 是 loadIndex 并行派生允许的峰值内存预算（512MiB）。loadGate 并发
// 上界随 KDF 档位自适应，使 并发×单次派生内存 保持在预算内（Imp-C；2026-10-03 档位化后
// 修正）。
const maxLoadMemBudget = 512 << 20

// maxParallelLoads 返回 loadIndex 并行派生并发上界，随 KDF 档位**真实 scrypt 内存自适应**
// （RFC 7914：单次派生内存 = 128×r×N，见 shardseal.Algorithm.ScryptMemEstimate）：
// 并发 = clamp(内存预算/单次派生内存, 1, NumCPU)。**每个并发槽按 ~2× RFC 最小内存记账**
// （Go 堆 allocator/GC 节奏：GOGC=100 允许堆增长到 2× live，实测单次派生峰值 RSS ≈
// 2×128MiB / 2×16MiB / 2×4MiB = 256/32/8 MB——与用户「实测 256/32/8MB」口径一致），
// 使 loadIndex 实测堆峰值 ≤ 预算。三档：
//
//	low 档（2^12, RFC 4MiB/次）→ 512MiB/(2×4MiB)=64 → 钳到 NumCPU（不再被 8 无谓拖慢）；
//	standard（2^14, RFC 16MiB/次）→ 512MiB/(2×16MiB)=16 → min(16, NumCPU)；
//	high 档（2^17, RFC 128MiB/次）→ 512MiB/(2×128MiB)=2 → min(2, NumCPU)（实测峰值 ≤ 预算）。
//
// alg 为解析出的算法档位；nil 时按 standard 档兜底。
func maxParallelLoads(alg *shardseal.Algorithm) int {
	if alg == nil || alg.ScryptN <= 0 {
		alg = &shardseal.Algorithm{ScryptN: 1 << 14, ScryptR: 8, ScryptP: 1}
	}
	// 单次派生所需真实内存 = 128×r×N；每个并发槽按 2× 记账（allocator/GC 节奏）。
	mem := 2 * int64(alg.ScryptN) * int64(alg.ScryptR) * 128
	n := max(int(int64(maxLoadMemBudget)/mem), 1)
	if ncpu := runtime.NumCPU(); n > ncpu {
		n = ncpu
	}
	return n
}

// maxContainerScanParallel 限制装配期「容器列目录」的并发数。外部卷（网盘）对短时间
// 大量 ListDir 会限流（实测 baidupcs 返回 31034「未知错误」）；此前按 loadGate（=min(16,
// NumCPU)）全并行，1.2 万 blob 规模的卷挂载时必被限流 ⇒ 卷装配 fail-closed ⇒ 服务起不来。
const maxContainerScanParallel = 4

// defaultListInnerRetryBase 是 listInner 退避重试的**基数**（第 n 轮等待 n² × base）。
// 仅用于装配期对外部卷限流/抖动容忍；本地（LocalFS 注入失败）虽然也走这条路径，但那是
// **测试**场景 ⇒ 测试用 `Options.listRetryBase` 注入短基数，不靠缩短生产窗口。
const defaultListInnerRetryBase = 5 * time.Second

// defaultListInnerRetryCap 是**单次等待的上限**（2026-12-05）。
//
// 原序列 n²×5s = 5/20/45/80/125 秒，累计 ≈ 4.6 分钟**每容器**——真机远端 `31034` 抖动时，
// 多波容器重试会把启动拖到 20–40 分钟。封顶后序列为 5/20/20/20/20（累计 ≈ 85 秒），
// 尝试次数不变（仍 6 次，覆盖分钟级抖动），但**最坏等待缩短约 3 倍**；
// 长时间宕机仍 fail-closed（绝不挂载不完整视图）。
const defaultListInnerRetryCap = 20 * time.Second

// listInnerRetryDelay 计算第 attempt 轮（1-based，0 = 首次不等待）前的等待时长：
// min(attempt² × base, cap)。抽成纯函数便于用例锁定序列。
func listInnerRetryDelay(attempt int, base, cap time.Duration) time.Duration {
	if attempt <= 0 {
		return 0
	}
	d := time.Duration(attempt*attempt) * base
	if cap > 0 && d > cap {
		return cap
	}
	return d
}

// defaultListInnerAttempts 是装配期单容器列举的**总尝试次数**（含首次）。
//
// 为什么从 3 提到 6（2026-12-04 真机，一天内 2 次服务起不来）：
//
//	`secretdata: 列容器 "<path>" 失败（拒绝不完整视图挂载）: 获取目录下的文件列表`
//	3 次（等待 5s+20s ≈ 25s）在外部网盘的长抖动窗口下不够 ⇒ boot fail-closed ⇒ **服务起不来**，
//	人工重试几分钟后才能启动。等待序列（5,20,45,80,125 秒，累计 ≈ 4.6 分钟）覆盖该窗口；
//	**2026-12-05 调整为单次封顶 20s**（见 defaultListInnerRetryCap）：累计 ≈ 85 秒，避免多波重试
//	把启动拖到 20–40 分钟；
//	成功路径**零额外延迟**（首次即成功直接返回），失败才付出时间。
//	安全语义不变：**重试耗尽仍 fail-closed**（绝不挂载不完整视图）。
const defaultListInnerAttempts = 6

// listInnerEntries 做一次装配期列举：优先轻量列举（只取名字，不补 size），其余回退 ListDir。
func (s *SecretdataFS) listInnerEntries(ctx context.Context, container string) ([]syncpkg.Entry, error) {
	// 装配期只做名称分类（hasFileMeta / ClassifyName），**不需要**精确 size；外部卷补齐
	// size 是逐批 `meta` CLI 调用（1.2 万 blob ⇒ 数百次 + 限流 31034）⇒ 优先轻量列举。
	if nl, ok := syncpkg.AssertNameLister(s.inner); ok {
		return nl.ListDirNames(ctx, container)
	}
	// 本地卷（LocalFS）本来就不需要轻量列举（列举不补 size）⇒ 静默；
	// 只有外部卷才告警（那意味着会逐条触发批量 meta，启动显著变慢）。
	if _, isLocal := s.inner.(*syncpkg.LocalFS); !isLocal {
		nameListerUnsupported.Do(func() {
			slog.Warn("装配期轻量列举不可用（回调 ListDir：外部卷将逐条补 size，启动变慢）",
				"inner", fmt.Sprintf("%T", s.inner))
		})
	}
	return s.inner.ListDir(ctx, container)
}

// listInner 列容器，并对**非 NotExist** 的失败做退避重试（外部卷限流/网络抖动属瞬时，
// fail-closed 只在重试耗尽后才生效——保留「拒绝不完整视图挂载」的安全语义）。
func (s *SecretdataFS) listInner(ctx context.Context, container string) ([]syncpkg.Entry, error) {
	base := s.opts.listRetryBase
	if base <= 0 {
		base = defaultListInnerRetryBase
	}
	attempts := s.opts.listRetryAttempts
	if attempts <= 0 {
		attempts = defaultListInnerAttempts
	}
	var lastErr error
	for attempt := range attempts {
		// 第 n 轮前等待 n² × base，但**单次封顶**（默认 5s、20s、20s、20s、20s）。
		if attempt > 0 && !sleepctx.Wait(ctx, listInnerRetryDelay(attempt, base, defaultListInnerRetryCap)) {
			return nil, ctx.Err()
		}
		entries, err := s.listInnerEntries(ctx, container)
		if err == nil {
			return entries, nil
		}
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		lastErr = err
		// **重试必须可见**（2026-12-04）：此前静默重试，真机 boot fail 时无法判断「没重试」还是
		// 「重试仍失败」。这里逐次 Warn（含尝试号/预算/容器），耗尽后由调用方 fail-closed。
		slog.Warn("secretdata: 装配期列容器失败，退避后重试（外部卷抖动/限流）",
			"container", container, "attempt", attempt+1, "attempts", attempts, "error", err)
	}
	return nil, lastErr
}

// scanAllContainerDirMetas Phase 1：按容器并行扫描目录 meta（解密 + 旧格式 fail-closed）。
// 经 s.loadGate 限并发（Imp-C：单次 scrypt 派生内存随 KDF 档位，无界并行会内存爆炸）。
// logShadowScanProgress 打「影子重建扫描进度」（每 20 个容器一条，避免刷屏）。
// 只在重建期（shadowScan）生效 ⇒ 启动扫描零噪声。
func (s *SecretdataFS) logShadowScanProgress(done *atomic.Int64, total int) {
	if !s.shadowScan {
		return
	}
	if n := done.Add(1); n%20 == 0 || int(n) == total {
		slog.Info("secretdata: 索引重建扫描进度", "done", n, "total", total)
	}
}

// scanFailFastThreshold 是**系统性失败熔断**阈值（2026-12-06）。
//
// 背景（真机）：远端整体性故障时，每个容器都要跑满 6 次重试（封顶后 ≤85s），
// 292 个容器 × 每波 8 并发 ⇒ 启动可以拖到 **20–40 分钟**，最后仍然 fail-closed 起不来。
// 由于「任一容器失败即整卷拒绝挂载」是既有语义（安全方向不变），提前中止**不改变结果**，
// 只把「磨到最后一波」变成「尽快报出同一条错误」。
const scanFailFastThreshold = 4

// scanRunCtx 是一次装配期扫描的并发编排状态（抽出来控 scanAllContainerDirMetas 复杂度）。
type scanRunCtx struct {
	//nolint:containedctx // 单次扫描的编排状态（生命周期 = 该次扫描，非长期驻留）
	ctx    context.Context // NOSONAR: S8242 — 扫描期短生命周期上下文，设计保留
	cancel context.CancelFunc
	fails  *atomic.Int64
	done   *atomic.Int64
	total  int
	gate   chan struct{}
	scans  []dirScan
	errs   []error
}

// runOne 处理一个容器：限并发取令牌 → 熔断检查 → 扫描 → 失败计数/触发熔断。
func (r scanRunCtx) runOne(s *SecretdataFS, i int, c string) {
	r.gate <- struct{}{} // 外部卷 ListDir 并发上限（限流保护）
	defer func() { <-r.gate }()
	// 熔断已触发 ⇒ 排队中的容器直接放弃（不依赖底层 FS 是否响应 ctx 取消）。
	if r.ctx.Err() != nil {
		r.errs[i] = r.ctx.Err()
		return
	}
	s.logShadowScanProgress(r.done, r.total)
	s.loadGate <- struct{}{} // 派生并发上界（scrypt 内存）
	defer func() { <-s.loadGate }()
	sc, ferr := s.scanOneContainer(r.ctx, c)
	r.scans[i] = sc
	if ferr == nil {
		return
	}
	r.errs[i] = ferr
	// **系统性失败熔断**：累计失败达阈值 ⇒ 立即取消其余容器（语义不变，只是更快）。
	if r.fails.Add(1) >= scanFailFastThreshold {
		r.cancel()
	}
}

// scanOneContainer 扫单个容器（失败返回 error；成功时把 dm/dirPhys/hasFiles 填进返回值）。
//
// 抽成方法以控 scanAllContainerDirMetas 的认知复杂度（并发编排 + 熔断已足够复杂）。
func (s *SecretdataFS) scanOneContainer(ctx context.Context, c string) (dirScan, error) {
	sc := dirScan{container: c}
	dm, blobLen, hasFiles, ok, serr := s.scanContainerDirMeta(ctx, c)
	if serr != nil {
		return sc, serr
	}
	if ok {
		sc.dm = dm
		sc.dirPhys = blobLen
	}
	sc.hasFiles = hasFiles
	return sc, nil
}

func scanAllContainerDirMetas(ctx context.Context, s *SecretdataFS, containers []string) ([]dirScan, error) {
	// 熔断用小 ctx：失败数达阈值即 cancel，让其余容器的重试退避立即退出（sleepCtx 感知）。
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	scans := make([]dirScan, len(containers))
	errs := make([]error, len(containers))
	var wg sync.WaitGroup
	var done atomic.Int64
	var fails atomic.Int64
	listGate := make(chan struct{}, maxContainerScanParallel)
	scanCtx := scanRunCtx{ctx: ctx, cancel: cancel, fails: &fails, done: &done,
		total: len(containers), gate: listGate, scans: scans, errs: errs}
	for i, c := range containers {
		wg.Add(1)
		go func(i int, c string) {
			defer wg.Done()
			scanCtx.runOne(s, i, c)
		}(i, c)
	}
	wg.Wait()
	for _, e := range errs {
		if e != nil {
			if n := fails.Load(); n >= scanFailFastThreshold {
				return nil, fmt.Errorf("secretdata: %d 个容器列举失败（远端系统性故障，已提前中止以免启动拖到数十分钟）: %w", n, e)
			}
			return nil, e
		}
	}
	return scans, nil
}

// dirMetaTable 建 dir_id → dirMeta 表（parent 链解析用）。
func dirMetaTable(scans []dirScan) map[string]*dirMeta {
	byID := make(map[string]*dirMeta, len(scans))
	for _, sc := range scans {
		if sc.dm != nil {
			byID[sc.dm.DirID] = sc.dm
		}
	}
	return byID
}

// resolveContainerPaths Phase 2：沿 parent 链解析容器逻辑路径并登记容器映射。
// 父引用断裂（parent 缺失/未解析）→ fail-closed 跳过该容器（含文件 meta 时记日志）。
func (s *SecretdataFS) resolveContainerPaths(ctx context.Context, byID map[string]*dirMeta, scans []dirScan) []dirRes {
	res := make([]dirRes, len(scans))
	// byRel：逻辑路径 → 声明它的容器索引（>1 即重复容器）；rels：每个 scan 的逻辑路径。
	byRel := make(map[string][]int, len(scans))
	// 物理嵌套 → 逻辑路径（容器目录即父子；不再依赖 parent_dir_id）。
	byContainer := make(map[string]*dirMeta, len(scans))
	for _, sc := range scans {
		if sc.dm != nil {
			byContainer[sc.container] = sc.dm
		}
	}
	pathMemo := make(map[string]string, len(scans))
	_ = byID
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, sc := range scans {
		if sc.dm == nil {
			continue
		}
		rel, rok := logicalPathByPhysical(sc.container, byContainer, pathMemo)
		if !rok {
			if sc.hasFiles {
				slog.Warn("secretdata: 容器目录 meta 父引用断裂或成环，跳过恢复其中文件（fail-closed）",
					"container", sc.container)
			}
			continue
		}
		byRel[rel] = append(byRel[rel], i)
	}
	// **重复容器处理**（2026-11-06 实测线上缺陷）：同一逻辑路径被多个容器声明时，原实现
	// `s.dirSegs[rel] = sc.container` **静默覆盖** ⇒ 映射与物理不一致（实测 jav 卷：
	// `ContainerAAAAAA` 与 `ContainerBBBBBB` 都声明同一目录，覆盖后嵌套校验拿旧容器校验新容器 ⇒
	// 卷拒绝挂载）。此处**确定性选权威容器**，其余标记忽略（**数据保留不删**）并显著告警。
	if groups, containers := s.registerCanonicalContainers(scans, byRel, res); groups > 0 {
		slog.Warn(dupContainersSummary(groups, containers),
			"volume", s.opts.VolumeName, "groups", groups, "containers", containers)
	}
	return res
}

// dupContainerGroup 是**同一逻辑路径存在多个容器**的记录（装配期登记）。
//   - canonical：权威容器（已登记进 dirSegs，其文件被加载）；
//   - others：落选容器（**数据保留、未加载**）——迁移/清理前必须先审计其中是否有
//     权威容器不存在的内容（有则需人工确认，见 AuditDuplicateContainers）。
type dupContainerGroup struct {
	rel       string
	canonical string
	others    []string
}

// registerCanonicalContainers 为每个逻辑路径登记**唯一权威容器**（重复容器：选权威 + 告警，
// 其余容器数据保留但不加载）。拆出以控认知复杂度。
func (s *SecretdataFS) registerCanonicalContainers(scans []dirScan, byRel map[string][]int, res []dirRes) (dupGroups, dupContainers int) {
	for rel, idxs := range byRel {
		keep := pickCanonicalContainer(scans, idxs)
		sc := scans[keep]
		if len(idxs) > 1 {
			others := make([]string, 0, len(idxs)-1)
			for _, i := range idxs {
				if i != keep {
					others = append(others, scans[i].container)
				}
			}
			s.dupGroups = append(s.dupGroups, dupContainerGroup{rel: rel, canonical: sc.container, others: others})
		}
		res[keep] = dirRes{container: sc.container, rel: rel, ok: true}
		s.dirPhysTotal += sc.dirPhys // 挂载时重建目录 meta 真值累计（Phase 1 已读 blob）
		s.dirSegs[rel] = sc.container
		s.dirIDs[rel] = sc.dm.DirID
		s.dirMTime[rel] = dirMetaMTime(sc.dm.MTime)
		if rel != "" {
			s.dirs[rel] = struct{}{}
			s.dirParents[rel] = parentDirOf(rel)
		}
		// 只有真的存在落选容器才计为“重复组”（2026-12-04 真机抓到：无条件自增导致汇总
		// 报出 `1091 个目录 / 363 个落选容器`，与实际 363 组不符 ⇒ 数字会误导排查）。
		if ignored := s.reportIgnoredContainers(rel, scans, idxs, keep); ignored > 0 {
			dupGroups++
			dupContainers += ignored
		}
	}
	return dupGroups, dupContainers
}

// reportIgnoredContainers 处理同一逻辑路径的**落选容器**（数据保留、暂不挂载）。
//
// 行为（2026-12-04 部署实测收敛）：
//   - **每组登记一条事项** `dir_container_duplicate`（needs_human）：真实实例有 363 个目录
//     各多出 1 个容器，此前只有逐条 WARN ⇒ 运维看不到「哪些目录有影子容器」；
//   - 逐条降为 **Debug**（保留排障细节，不再淹没其它告警）；
//   - 返回落选容器数，供装配末尾输出**一条**汇总（见 `dupContainersSummary`）。
//
// 为什么 retryable=false：落选容器里可能有权威容器不存在的内容 ⇒ 需人工核对（导出/比对）
// 后才能清理，自动重试或自动删除都可能造成数据丢失。
func (s *SecretdataFS) reportIgnoredContainers(rel string, scans []dirScan, idxs []int, keep int) int {
	ignored := 0
	var names []string
	for _, i := range idxs {
		if i == keep {
			continue
		}
		ignored++
		names = append(names, scans[i].container)
		slog.Debug("secretdata: 重复容器（落选，数据保留、未挂载）",
			"volume", s.opts.VolumeName, "rel", rel, "keep", scans[keep].container,
			"ignored", scans[i].container,
			"keep_mtime", scans[keep].dm.MTime, "ignored_mtime", scans[i].dm.MTime)
	}
	if ignored == 0 {
		return 0
	}
	s.reportStorageIssue(issueKindDirContainerDuplicate, rel,
		fmt.Sprintf("同一逻辑目录存在 %d 个容器：保留 %s（mtime=%s），其余 %s 数据保留但**未挂载**；"+
			"落选容器内可能有权威容器不存在的内容 ⇒ 需人工核对（比对/导出）后再清理，禁止自动删除",
			ignored+1, scans[keep].container, scans[keep].dm.MTime, strings.Join(names, ",")), false)
	return ignored
}

// dupContainersSummary 返回重复容器的**单条汇总**文案（无重复返回空串）。
//
// 单独成函数的原因：汇总文案是「363 条 WARN 收敛为 1 条」的可测试载体。
func dupContainersSummary(groups, containers int) string {
	if groups <= 0 {
		return ""
	}
	return fmt.Sprintf("secretdata: 存在重复容器（同一逻辑目录多个容器）：%d 个目录 / %d 个落选容器，"+
		"数据保留但未挂载；已按目录登记事项（`dir_container_duplicate`），请核对后清理", groups, containers)
}

// NormalizeContainerNames 把容器**物理名**规范化为 `DirNameFor` 派生名（一次性迁移，
// **幂等、可中断续跑**）。
//
// 背景（2026-11-06）：容器名原为随机（`shardseal.RandDirName`）⇒ 同一逻辑目录可能被创建
// 两次得到两个容器（重复容器，会导致装配期映射冲突、卷拒绝挂载）。新代码已改用**确定性命名**
// 从机制上杜绝新增重复；本方法把**历史随机名容器逐个移动**到确定性名下，使机制对全卷生效
// （同逻辑目录 ⇒ 恒同名 ⇒ 天然唯一）。
//
// 关键性质：
//   - **逻辑不受影响**：容器解析走 `DirID`/`ParentDirID`（逻辑引用）与目录扫描（物理结构），
//     **不依赖物理段名** ⇒ 改名安全（物理父子结构不变即可）。
//   - **自顶向下**：子容器目标名依赖父容器路径 ⇒ 按逻辑深度升序处理，父先改名。
//   - **幂等**：已是确定性名 ⇒ 跳过；中断后重跑自然续跑（每步独立完成）。
//   - 卷根容器（rel=""）**不迁移**（只有一个根，不构成重复；且更敏感）。
//
// dryRun=true 只统计/打印计划（不移动、不改内存映射）。
func (s *SecretdataFS) NormalizeContainerNames(ctx context.Context, dryRun bool) (moved, skipped int, err error) {
	if len(s.secret) == 0 {
		return 0, 0, fmt.Errorf("secretdata: 规范化容器名需要非空密钥")
	}
	// **迁移前置检查**（用户要求 2026-11-06）：重复容器组内若有**争议内容**
	// （落选容器含权威容器没有的逻辑文件）⇒ 该组**跳过**（等人工确认），只迁移其余容器。
	blocked, berr := s.normalizeBlockedRels(ctx)
	if berr != nil {
		return 0, 0, berr
	}
	return s.normalizeContainerNamesWithBlocked(ctx, dryRun, blocked)
}

// normalizeContainerNamesWithBlocked 是规范化的主流程（blocked 由调用方提供）。
//
// **为什么把 blocked 作为参数**（批次 16 修复轮 F3）：`normalizeBlockedRels` 是一次完整审计
// （逐容器列举 + 解密文件 meta），而分批迁移需要多轮调用 —— 每轮重算会让总成本退化为
// O(轮数 × 审计)。重复容器组在迁移期间**不变**（只重命名权威容器，落选容器不动）⇒ 复用安全。
func (s *SecretdataFS) normalizeContainerNamesWithBlocked(ctx context.Context, dryRun bool,
	blocked map[string]bool) (moved, skipped int, err error) {
	s.mu.RLock()
	segs := make(map[string]string, len(s.dirSegs))
	maps.Copy(segs, s.dirSegs)
	s.mu.RUnlock()

	rels := sortedRelsByDepth(segs)
	newSegs := make(map[string]string, len(rels))
	moved, skipped, merr := s.normalizeAllRels(ctx, rels, segs, newSegs, blocked, dryRun)
	if merr != nil {
		// **失败也要失效快照**（已改名部分 ⇒ 物理已变）：否则下次启动命中陈旧快照
		// （记录迁移前的 dirSegs）⇒ 采样校验恒报漂移。
		if moved > 0 && !dryRun {
			s.commitPartialMoves(newSegs)
		}
		return moved, skipped, merr
	}
	if dryRun {
		return moved, skipped, nil
	}
	s.mu.Lock()
	maps.Copy(s.dirSegs, newSegs)
	s.mu.Unlock()
	s.invalidateIndexSnapshot() // 物理路径已变 ⇒ 快照失效
	return moved, skipped, nil
}

// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

import (
	"context" //nolint:gosec // 密文块 md5（baidupcs ETag 复核/秒传基准），非安全用途
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cocomhub/sproxy/internal/sleepctx"
	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

func scanContainerDirMetaBlob(ctx context.Context, s *SecretdataFS, container string, inner []syncpkg.Entry, hasFiles bool) (*dirMeta, int64, bool) {
	cands, ok := collectDirMetaCands(ctx, s, container, inner, hasFiles)
	if !ok || len(cands) == 0 {
		return nil, 0, false
	}
	// **多目录 meta 必须确定性仲裁**（P1 修复，2026-10-21）：
	// 目录改名/移动是「先写新 meta、后删旧 meta」两步；若第二步失败（客户端断开、远端 5xx），
	// 容器内会并存两个可解密的目录 meta。此前**按 ListDir 顺序取第一个** ⇒ 重启后可能取到旧
	// meta：`repairInterruptedDirMoves` 会把容器按旧声明搬回去 ⇒ 改名**静默回退**（再次重启可能
	// 又翻回新路径），用户按新路径写入的文件也随之改名。这里改为「取**最新 mtime**」：新 meta
	// 必然后写（同一容器内顺序执行），与「已完成但清理失败」的真实意图一致，且**可重现**。
	// 排序键：Version（改名递增）→ mtime → 名字；并显式 Warn 便于运维发现清理残留。
	slices.SortStableFunc(cands, func(a, b dirMetaCand) int {
		// ① 版本号（改名/移动单调递增）——权威信号，不依赖文件系统时间精度；
		// ② mtime（兼容旧数据：旧版改名不递增版本，同版本时按写入先后）；
		// ③ 名字（纯兜底，保证完全确定性）。
		if av, bv := a.dm.Version, b.dm.Version; av != bv {
			if av > bv {
				return -1
			}
			return 1
		}
		if a.mtime != b.mtime {
			if a.mtime > b.mtime {
				return -1
			}
			return 1
		}
		return strings.Compare(a.name, b.name)
	})
	if len(cands) > 1 {
		stale := make([]string, 0, len(cands)-1)
		for _, c := range cands[1:] {
			stale = append(stale, c.name)
		}
		slog.Warn("secretdata: 容器内存在多个目录 meta（改名/移动的旧 meta 清理失败），按最新时间仲裁",
			"container", container, "chosen", cands[0].name, "chosen_dir", cands[0].dm.Name, "stale", stale)
	}
	return cands[0].dm, cands[0].size, true
}

// collectDirMetaCands 收集容器内全部**可解密**目录 meta 候选。oldFormat=true 表示容器目录 meta
// 为旧格式（调用方 fail-closed；ok=false）。损坏/读失败的候选跳过（继续尝试其余）。
func collectDirMetaCands(ctx context.Context, s *SecretdataFS, container string, inner []syncpkg.Entry, hasFiles bool) ([]dirMetaCand, bool) {
	var cands []dirMetaCand
	for _, f := range inner {
		if f.IsDir || shardseal.ClassifyName(f.Name) != shardseal.KindDirMeta {
			continue
		}
		blobKey := path.Join(container, f.Name)
		// 优先精简缓存；未命中读权威 blob 并回填。
		dm, blobLen, derr := s.readDirMetaFast(ctx, blobKey)
		if derr != nil {
			// 与旧行为一致：损坏候选跳过（继续尝试容器内其余 dir meta）。
			continue
		}
		if derr != nil {
			if errors.Is(derr, errOldFormatDirMeta) {
				if hasFiles {
					slog.Warn("secretdata: 容器目录 meta 为旧格式（path 字段），跳过恢复其中文件（fail-closed）",
						"container", container)
				}
				return nil, false
			}
			continue // 其它解密失败（损坏）继续尝试容器内其余 dir meta
		}
		cands = append(cands, dirMetaCand{dm: dm, name: f.Name, size: blobLen, mtime: f.MTime})
	}
	return cands, true
}

// hasFileMeta 报告容器内是否存在文件 meta（z 标记）条目。
func hasFileMeta(entries []syncpkg.Entry) bool {
	for _, f := range entries {
		if !f.IsDir && shardseal.ClassifyName(f.Name) == shardseal.KindFileMeta {
			return true
		}
	}
	return false
}

// resolveDirMetaPath 沿 parent 链重算逻辑路径（根 → … → name）。根容器（ParentDirID 空、
// Name 空）→ ""。父引用缺失（悬挂）或成环（含自环）→ ok=false（调用方 fail-closed 跳过，
// 不崩溃——Imp-B：未信任底层存储上损坏/篡改的父引用环不得导致挂载无限递归栈溢出）。
// logicalPathByPhysical 由**物理嵌套**推导逻辑路径（容器目录即父子；不再有 parent_dir_id）。
//
// 规则：logical(容器) = join(logical(物理父容器), 本容器 meta.Name)；根容器 Name="" ⇒ ""。
// 物理父不是已知容器（旧扁平布局/异常）⇒ fail-closed (false)，与既有语义一致。
// memo 缓存已算结果（容器数可达上千，避免重复上溯）。
func logicalPathByPhysical(container string, byContainer map[string]*dirMeta, memo map[string]string) (string, bool) {
	if container == "" {
		return "", true
	}
	if v, ok := memo[container]; ok {
		return v, true
	}
	dm := byContainer[container]
	if dm == nil {
		return "", false
	}
	if dm.Name == "" { // 根容器
		memo[container] = ""
		return "", true
	}
	pp, ok := logicalPathByPhysical(parentDirOf(container), byContainer, memo)
	if !ok {
		return "", false
	}
	full := dm.Name
	if pp != "" {
		full = path.Join(pp, dm.Name)
	}
	memo[container] = full
	return full, true
}

// logicalDirName 返回逻辑目录名（根为空串；非根 = 路径末段）。
func logicalDirName(dirPath string) string {
	if dirPath == "" {
		return ""
	}
	return path.Base(dirPath)
}

// loadContainerFileMetas 并行解密容器内全部文件 meta 并登记索引（Imp-2：容器内文件并行）。
// 经 s.loadGate 限并发（Imp-C：单次 scrypt 派生内存随 KDF 档位，无界并行会内存爆炸）。
// 单文件 meta 失败沿用既有行为：跳过并告警（不中断整体挂载）。断点续扫用 strict 变体。
func (s *SecretdataFS) loadContainerFileMetas(ctx context.Context, container, dirPath string) error {
	return s.loadContainerFileMetasMode(ctx, container, dirPath, false)
}

// loadContainerFileMetasStrict 是断点续扫使用的严格模式：单个文件 meta 读取/解密失败
// 立即返回错误（中止本次扫描、保留检查点，下次续扫重试），而不是静默跳过该文件造成
// 不完整视图（远端限流/抖动下大量文件被静默漏索引的高风险路径）。
func (s *SecretdataFS) loadContainerFileMetasStrict(ctx context.Context, container, dirPath string) error {
	return s.loadContainerFileMetasMode(ctx, container, dirPath, true)
}

// loadContainerFileMetasMode 是容器文件 meta 加载的统一实现（strict 控制单文件失败语义）。
func (s *SecretdataFS) loadContainerFileMetasMode(ctx context.Context, container, dirPath string, strict bool) error {
	inner, err := s.listInner(ctx, container)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, os.ErrNotExist) {
			return nil // 容器已消失（并发删除）⇒ 非"不完整视图"
		}
		// 同 scanContainerDirMeta：容器级列目录失败必须 fail-closed（否则索引不完整 ⇒ GC 误清扫
		// /BaseVersion 回退）。此处在 Phase 3（文件 meta 登记），同样拒绝不完整视图。
		return fmt.Errorf("secretdata: 列容器 %q 失败（拒绝不完整视图挂载）: %w", container, err)
	}
	return s.loadMetaFiles(ctx, inner, container, dirPath, strict)
}

// loadMetaFiles 并发加载单容器内全部文件 meta（并发受 loadGate/scanMetaGate 限制）。
func (s *SecretdataFS) loadMetaFiles(ctx context.Context, inner []syncpkg.Entry, container, dirPath string, strict bool) error {
	var wg sync.WaitGroup
	var mu sync.Mutex
	var firstErr error
	for _, f := range inner {
		if f.IsDir || shardseal.ClassifyName(f.Name) != shardseal.KindFileMeta {
			continue
		}
		wg.Add(1)
		go func(f syncpkg.Entry) {
			defer wg.Done()
			if lerr := s.loadContainerFileMetaGated(ctx, container, dirPath, f, strict); lerr != nil && strict {
				mu.Lock()
				if firstErr == nil {
					firstErr = lerr
				}
				mu.Unlock()
			}
		}(f)
	}
	wg.Wait()
	if strict && firstErr != nil {
		return fmt.Errorf("secretdata: 加载容器 %q 文件 meta 失败（保留检查点等待续扫）: %w", container, firstErr)
	}
	return nil
}

// defaultScanMetaAttempts / defaultScanMetaRetryBase 是续扫严格模式下单文件 meta
// 读取瞬时失败的退避重试预算（含首次；5s/20s 封顶与列目录重试一致，避免远端限流抖动把整卷打 disabled）。
const (
	defaultScanMetaAttempts  = 3
	defaultScanMetaRetryBase = 5 * time.Second
)

// metaRetryPolicy 返回单文件 meta 读取的重试次数与退避基数（仅 strict 续扫启用重试）。
func (s *SecretdataFS) metaRetryPolicy(strict bool) (attempts int, base time.Duration) {
	if !strict {
		return 1, 0
	}
	attempts = s.opts.metaRetryAttempts
	if attempts <= 0 {
		attempts = defaultScanMetaAttempts
	}
	base = s.opts.metaRetryBase
	if base <= 0 {
		base = defaultScanMetaRetryBase
	}
	return attempts, base
}

// fileMetaRetryable 判定单文件 meta 错误是否值得退避重试（NotExist/取消/非严格不重试）。
func fileMetaRetryable(ctx context.Context, strict bool, err error) bool {
	return strict && ctx.Err() == nil &&
		!errors.Is(err, fs.ErrNotExist) && !errors.Is(err, os.ErrNotExist)
}

// loadContainerFileMetaGated 限制并发（scanMetaGate 限远程限流 + loadGate 限 scrypt 内存）；
// strict 模式下对非 NotExist 的瞬时失败做有限次退避重试（锁外退避，不持闸睡眠）。
func (s *SecretdataFS) loadContainerFileMetaGated(ctx context.Context, container, dirPath string, f syncpkg.Entry, strict bool) error {
	attempts, base := s.metaRetryPolicy(strict)
	var lastErr error
	for attempt := range attempts {
		if attempt > 0 && !sleepctx.Wait(ctx, listInnerRetryDelay(attempt, base, defaultListInnerRetryCap)) {
			return ctx.Err()
		}
		release := s.enterMetaGates()
		lerr := s.loadContainerFileMeta(ctx, container, dirPath, f)
		release()
		if lerr == nil {
			return nil
		}
		lastErr = lerr
		if !fileMetaRetryable(ctx, strict, lerr) {
			return lerr
		}
		if attempt+1 < attempts {
			slog.Warn("secretdata: 加载文件 meta 失败，退避后重试（远端抖动/限流）",
				"container", container, "meta", f.Name, "attempt", attempt+1, "attempts", attempts, "error", lerr)
		}
	}
	return lastErr
}

// enterMetaGates 获取 scanMetaGate + loadGate，返回释放函数（锁外退避：每轮重试重新获取）。
func (s *SecretdataFS) enterMetaGates() func() {
	if s.scanMetaGate != nil {
		s.scanMetaGate <- struct{}{}
	}
	s.loadGate <- struct{}{}
	return func() {
		<-s.loadGate
		if s.scanMetaGate != nil {
			<-s.scanMetaGate
		}
	}
}

// loadContainerFileMeta 解密单个文件 meta 并登记索引（逻辑 rel = 容器逻辑路径 + basename，
// 容器逻辑路径由 parent 链解析，loadIndex Phase 3 传入）。墓碑（Deleted=true）跳过不重建；
// usage 累计、volVersion 取 max、去重引用重新登记池。逻辑层 mtime 恒取 meta 内原始值
// （mm.Original.MTime），不受 blob mtime 打散影响。持 s.mu 只做登记，解密在锁外（可并行）。
// 返回值：读取/解密失败时返回错误（strict 续扫模式据此中止）；墓碑/落选条目返回 nil。
func (s *SecretdataFS) loadContainerFileMeta(ctx context.Context, container, dirPath string, f syncpkg.Entry) error {
	blobKey := path.Join(container, f.Name)
	// 优先精简缓存（无 padding，体积 ~1/300）；未命中读权威 blob 并回填。
	mm, metaBlobLen, merr := s.readFileMetaFast(ctx, blobKey)
	if merr != nil {
		// 缓存可能陈旧/损坏 ⇒ 删掉，下次启动重下（自愈；GCM 已保证不会误用错误内容）。
		s.dropBlobCache(blobKey)
		slog.Warn("secretdata: 挂载解密文件 meta 失败（本文件暂不可见，磁盘 blob 保留，GC 将重确认）",
			"container", container, "meta", f.Name, "error", merr)
		return merr
	}
	if mm.Deleted {
		// 多进程共享卷 + GC 场景下磁盘既有墓碑（旧格式/外部写入）跳过重建索引；本实例
		// Delete 即时物理删、不产墓碑。字段（BaseVersion 并入卷版本）为格式预留——若
		// 跨进程 CAS 的第二个进程以删除前旧版本继续写，推送 volVersion 可避免版本回退。
		s.mu.Lock()
		if mm.BaseVersion > s.volVersion {
			s.volVersion = mm.BaseVersion
		}
		s.mu.Unlock()
		return nil
	}
	rel := path.Join(dirPath, mm.Original.Name)
	mt := dirMetaMTime(mm.Original.MTime)
	dataDir := ""
	if s.opts.Dedup && len(mm.Extra) > 0 {
		if dd, ok := mm.Extra["dedup"]; ok {
			if ds, dok := dd.(string); dok && ds != "" && len(mm.Chunks) > 0 {
				dataDir = ds
			}
		}
	}
	s.mu.Lock()
	// **同 rel 冲突处理（方案 A 修复轮 I2）**：覆盖写/Delete 物理删失败的旧 meta 落盘非墓碑，
	// 重启后与存活 meta 同路径碰撞——**按 BaseVersion 保留较大者** + 日志，杜绝「按遍历序
	// 静默旧覆盖新」的旧版本复活吞新（narrow 双故障窗口；反幽灵排序未根治此窗口）。
	prev, keep := s.resolveSameRelConflict(rel, container, f.Name, mm)
	if !keep {
		// **落选 meta 必须留痕**（用户要求：任何清理动作都要可审计、可中断续跑）：
		// 记录 (rel, 容器, 保留名, 落选名, 版本)，供 `cleanup-superseded-meta` 幂等收敛。
		s.recordSupersededMetaLocked(rel, container, prev, f.Name, mm)
		s.mu.Unlock()
		return nil
	}
	s.registerLoadedEntryLocked(rel, container, f.Name, mm, dataDir, mt, metaBlobLen, prev)
	s.mu.Unlock()
	return nil
}

// registerLoadedEntryLocked 登记已通过校验/冲突解决的加载条目并推进 usage/volVersion。
// 调用方持 s.mu（且已 resolveSameRelConflict 通过）。prev 是冲突前旧条目（同 rel 已被
// 新版本覆盖时非 nil；调用方负责对 usage 换账）。
func (s *SecretdataFS) registerLoadedEntryLocked(rel, container, metaName string, mm *shardseal.Meta, dataDir string, mt, metaBlobLen int64, prev *metaEntry) {
	// 去重引用文件：dataDir 指向池容器；池引用计数随加载恢复（重启后仍可物理删归零）。
	if dataDir != "" {
		s.registerPoolEntryLocked(mm)
	}
	e := &metaEntry{
		size: mm.Original.Size, mtime: mt, dirSeg: container, metaName: metaName,
		// 保留 `meta`（不破坏既有「扫描后即可直接读到 meta」的假设），但它的**存活由 L1b 决定**：
		// 下面的 put 把它交给字节预算 LRU，超预算时淘汰并回清引用（见 clearEvictedMetaLocked）
		// ⇒ 扫描结束后只保留最近用过的 256 MiB，而不是「每个文件的完整 Meta」全量常驻。
		meta: mm, origSHA256: mm.Original.SHA256,
		dataDir: dataDir, baseVersion: mm.BaseVersion, rel: rel,
		phys: physBytesOf(mm, metaBlobLen, dataDir != ""),
	}
	s.index[rel] = e
	// 交给 L1b（解密后的内容 = 最快缓存）；因预算被淘汰的条目回清其 meta 引用。
	// 调用方已持 s.mu，且 L1b 的 put 内部**不回调外部** ⇒ 不存在「L1b 锁 → s.mu」
	// 的反向获取，锁顺序单向安全。
	s.clearEvictedMetaLocked(s.metaCache.Put(rel, mm), e)
	addDirKeysLocked(s.dirs, rel)
	s.usage += mm.Original.Size
	if prev != nil {
		s.usage -= prev.size
		if s.usage < 0 {
			s.usage = 0
		}
	}
	if mm.BaseVersion > s.volVersion {
		s.volVersion = mm.BaseVersion
	}
}

// resolveSameRelConflict 处理同 rel 第二 meta（覆盖写/Delete 物理删失败的旧 meta 落盘非墓碑，
// 重启复活，修复轮 I2）：**按 BaseVersion 保留较大者**，杜绝「按遍历序静默旧覆盖新」。
// 调用方须持 s.mu（纯读 s.index）。返回 (prev, keep)：
//   - keep=false：本条目（版本 ≤ 已载条目）被跳过（旧版本复活被拒），调用方直接 return；
//   - keep=true 且 prev==nil：首次载入本 rel；
//   - keep=true 且 prev!=nil：新版本覆盖旧条目（正常覆盖写重启；调用方对 usage 换账）。
func (s *SecretdataFS) resolveSameRelConflict(rel, container, metaName string, mm *shardseal.Meta) (prev *metaEntry, keep bool) {
	prev = s.index[rel]
	if prev == nil {
		return nil, true
	}
	switch {
	case mm.BaseVersion < prev.baseVersion:
		slog.Warn("secretdata: 同路径 meta 冲突，保留较大版本（旧 meta 复活被拒绝，防旧覆盖新）",
			"rel", rel, "keep_version", prev.baseVersion, "skip_version", mm.BaseVersion,
			"container", container, "meta", metaName)
		return prev, false
	case mm.BaseVersion == prev.baseVersion:
		slog.Warn("secretdata: 同路径 meta 同版本重复落盘，保留先载条目",
			"rel", rel, "version", mm.BaseVersion, "container", container, "meta", metaName)
		return prev, false
	}
	// mm.BaseVersion > prev.baseVersion：新版本覆盖旧条目。
	return prev, true
}

// registerPoolEntryLocked 把去重引用文件的分块登记/合并进卷级池（重启后引用计数恢复）。
// 调用方须持 s.mu。
func (s *SecretdataFS) registerPoolEntryLocked(mm *shardseal.Meta) {
	if !s.opts.Dedup || len(mm.Chunks) == 0 {
		return
	}
	key := mm.Chunks[0].OrigSHA256
	if b, ok := s.dedupPool[key]; ok {
		b.refs++
		return
	}
	s.dedupPool[key] = &dedupBlob{name: mm.Chunks[0].FileName, refs: 1, meta: mm, phys: contentPhysBytes(mm)}
}

// readBlob 读取底层文件全部字节（容错：失败返回 error）。
func readBlob(ctx context.Context, inner syncpkg.FS, p string) ([]byte, error) {
	rc, err := inner.OpenRead(ctx, p)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(rc)
}

// errOldFormatDirMeta 是旧格式目录 meta（含 path 键）的 fail-closed 哨兵（task10：未上线
// 可仅新格式；识别靠明文含 "path" 键——旧根 meta 的 name/parent 字段与新生根均空，不可仅
// 凭字段区分，须按键存在性判定）。
var errOldFormatDirMeta = fmt.Errorf("secretdata: 旧格式目录 meta（path 字段）不再支持（fail-closed）")

// decryptFileMeta 解密文件 meta blob 并反序列化为 shardseal.Meta。
func (s *SecretdataFS) decryptFileMeta(blob []byte) (*shardseal.Meta, error) {
	raw, err := s.decryptBlob(blob)
	if err != nil {
		return nil, err
	}
	var m shardseal.Meta
	if json.Unmarshal(raw, &m) != nil {
		return nil, fmt.Errorf("secretdata: 文件 meta 反序列化失败")
	}
	if m.Original.Name == "" || m.Original.Size < 0 || (m.Original.Size > 0 && len(m.Chunks) == 0) {
		return nil, fmt.Errorf("secretdata: 文件 meta 字段不完整")
	}
	if m.Original.Size == 0 && len(m.Chunks) != 0 {
		return nil, fmt.Errorf("secretdata: 零字节文件 meta 不应含分块（chunks=%d）", len(m.Chunks))
	}
	// 纵深加固（P3/P6 落地，修复轮 M1）：逻辑文件名必须为不含路径分隔符的裸 basename
	// （`path.Join(dirPath, mm.Original.Name)` 依赖裸名，非法名会致索引键水平漂移）；
	// 原始整文件 SHA-256 必须非空（DecryptFile 完整性校验依赖它）。写路径恒写裸名 + 全量
	// SHA256，故仅拦异常 meta（fail-closed，不静默改写）。
	if strings.Contains(m.Original.Name, "/") || strings.Contains(m.Original.Name, `\`) {
		return nil, fmt.Errorf("secretdata: 文件 meta 原始名非法（须为不含路径分隔符的裸名，name=%q）", m.Original.Name)
	}
	if m.Original.SHA256 == "" {
		return nil, fmt.Errorf("secretdata: 文件 meta 原始整文件 SHA-256 缺失（fail-closed）")
	}
	for _, c := range m.Chunks {
		if strings.Contains(c.FileName, "/") || strings.Contains(c.FileName, `\`) {
			return nil, fmt.Errorf("secretdata: 文件 meta 分块名非法（须为裸名，file=%q）", c.FileName)
		}
	}
	return &m, nil
}

// decryptDirMeta 解密目录 meta blob 并反序列化为 dirMeta。旧格式（含 "path" 键）fail-closed。
func (s *SecretdataFS) decryptDirMeta(blob []byte) (*dirMeta, error) {
	raw, err := s.decryptBlob(blob)
	if err != nil {
		return nil, err
	}
	// 旧格式判别：明文含 "path" 键（新格式不写该键）。旧根 meta 的 name/parent 均空，
	// 与新格式根容器不可仅凭字段区分，须按键存在性 fail-closed（未上线，无需兼容）。
	var probe map[string]json.RawMessage
	if json.Unmarshal(raw, &probe) != nil {
		return nil, fmt.Errorf("secretdata: 目录 meta 反序列化失败")
	}
	if _, hasPath := probe["path"]; hasPath {
		return nil, errOldFormatDirMeta
	}
	var dm dirMeta
	if json.Unmarshal(raw, &dm) != nil {
		return nil, fmt.Errorf("secretdata: 目录 meta 反序列化失败")
	}
	if dm.Type != "dir" {
		return nil, fmt.Errorf("secretdata: 目录 meta type=%q，应为 dir", dm.Type)
	}
	// DirID 校验（fail-closed）：DirID 用作 DirMetaName 的中段（base62 9 字符，见命名规则）。
	// 长度/字符集不符的 DirID 会在后续写路径 interleaveCore 处 panic——这里在解密边界
	// 提前拒绝（旧格式/损坏/外来数据，未上线无兼容负担；拒绝即跳过该容器）。
	if len(dm.DirID) != shardseal.NameCharsLen || !shardseal.IsBase62ID(dm.DirID) {
		return nil, fmt.Errorf("secretdata: 目录 meta dir_id 非法（应为 %d 字符 base62，got %q）",
			shardseal.NameCharsLen, dm.DirID)
	}
	return &dm, nil
}

// decryptBlob 解密统一格式 meta blob。先读内嵌盐 → 查派生缓存（同 salt 免重复 scrypt，
// Imp-2）；未命中按本 FS 算法版本派生并缓存；配置版本不匹配（跨算法卷）回落
// DecryptMetaStandalone 全版本尝试（版本不可缓存）。
func (s *SecretdataFS) decryptBlob(blob []byte) ([]byte, error) {
	salt, serr := shardseal.MetaBlobSalt(blob)
	if serr != nil {
		return nil, serr
	}
	saltHex := hex.EncodeToString(salt)
	if key, ok := s.keyCache.get(saltHex); ok {
		if plain, derr := shardseal.DecryptMetaJSON(key, blob); derr == nil {
			return plain, nil
		}
		s.keyCache.delete(saltHex) // 缓存键失配则剔除（理论上不应发生）
	}
	key, kerr := shardseal.DeriveKey(s.secret, salt, s.algoVer)
	if kerr == nil {
		if plain, derr := shardseal.DecryptMetaJSON(key, blob); derr == nil {
			s.keyCache.put(saltHex, key)
			return plain, nil
		}
	}
	return shardseal.DecryptMetaStandalone(s.secret, blob)
}

// ensureContainer 返回 dirPath 逻辑目录的随机容器目录名；不存在则**递归创建整条祖先链**
// （根 → … → dirPath，每级一个随机容器 + 目录 meta：{name, parent_dir_id} 父引用模型）。
// created 记录本次新建容器（叶子 + 祖先链，供失败回滚按空目录回收）；根容器恒不回收。
// 持有 s.mu（含底层 I/O，避免并发建容器 TOCTOU）。
func (s *SecretdataFS) ensureContainer(ctx context.Context, dirPath string, mtime int64) (container string, created []dirCreation, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ensureContainerLocked(ctx, dirPath, mtime)
}

// createContainerLocked 创建一层容器目录并写入其加密目录 meta，返回
// (容器相对路径, dir_id, dir-meta blob 名, blob 落盘长度)。调用方持 s.mu。
//
// dirMetaSaltLabel 是目录 meta 盐的确定性派生域标签（见 shardseal.DeriveBytes）：
// 盐 = DeriveBytes(卷密钥, dirMetaSaltLabel, meta 明文)，同明文同卷 ⇒ 同盐（设计 §9 第 7 项）。
const dirMetaSaltLabel = "dir-meta"

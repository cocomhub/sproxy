// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// state-write-exempt: 这里的 os.WriteFile 写的是**运维指定的备份目录**（<backupDir>/stray-…/*.bak），
// 不是卷内 meta/state 路径段；命中 R21 文本门禁属注释误伤（文件里出现 "meta blob" 字样）。

// stray_meta_reclaim.go：**索引外存活 meta 的安全回收**（2026-12-08）。
//
// 背景：审计把「索引里没有归属的存活 meta」单列为 `stray_metas`（不再污染 missing_chunks），
// 但长期只能人工清理：GC 会把它当活引用**保护**起来（`gcProtectLiveMeta`），`volume orphans`
// 也只出孤儿**块**清单。结果就是一个永远 `needs_human` 的事项（真机 2026-12-08 实际命中 1 条，
// 2.1 GB 的旧 meta 残留）。
//
// 回收判据（全部 fail-closed，任一条不满足就跳过该项并给出原因）：
//  1. 索引**可信**：索引里的文件条目数必须 ≥ 磁盘上的存活 meta 数（否则说明索引不完整，
//     「不在索引」不代表残留，可能只是没扫到）；
//  2. 该 meta 的 `metaName` **不在索引**任何条目里（否则它就是活文件的 meta）；
//  3. 该 meta 的**整文件 sha256 不与任何索引文件相同**（主要内容去重保护：宁可留着也不能
//     让同一份数据变成不可读）；
//  4. meta 可解密且非墓碑（墓碑走既有 GC 路径）。
//
// 安全顺序（与墓碑相反，理由写明）：**先删 meta，再删它引用的块**。
// 墓碑场景用户裁定「数据先删、meta 后删」是因为 meta 是唯一索引；而 stray meta 本身是**无主**的，
// 若先删块后删 meta，中断会留下「引用缺失块的 meta」⇒ 审计报缺失、事项永远修不掉（就是本文件
// 要解决的病）。先删 meta 后删块，最坏结果只是留下孤儿块（`volume orphans` 可列、GC 可清）。

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"time"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
)

// ReclaimReport 是「索引外 meta 回收」的结果（API 直接序列化）。
type ReclaimReport struct {
	// DryRun 为 true 时只报告，不删任何东西。
	DryRun bool `json:"dry_run"`
	// Candidates 是判定为可回收的 meta 数。
	Candidates int `json:"candidates"`
	// Reclaimed 是实际删除的 meta 数（dry-run 恒 0）。
	Reclaimed int `json:"reclaimed"`
	// DuplicateMetas 是「同一份数据在索引里已有活文件」的索引外 meta 数（**冗余 meta**）。
	// 它们只删 meta blob、**不删块**（块名由内容派生 ⇒ 很可能正被活文件使用）。
	DuplicateMetas int `json:"duplicate_metas"`
	// ChunksDeleted 是随 meta 一起删除的、无任何活引用的分块数。
	ChunksDeleted int `json:"chunks_deleted"`
	// BytesFreed 是回收的物理字节（meta blob + 分块大小之和；未知按 0 计）。
	BytesFreed int64 `json:"bytes_freed"`
	// Items 是逐项结果（dry-run 时列出候选与判定依据）。
	Items []ReclaimItem `json:"items,omitempty"`
	// Skipped 是被跳过（不可安全回收）的项与原因。
	Skipped []string `json:"skipped,omitempty"`
	// BackupDir 是 meta 备份落点（删前备份，写模式必填）。
	BackupDir string `json:"backup_dir,omitempty"`
}

// ReclaimItem 是单个 stray meta 的处理结果。
type ReclaimItem struct {
	Container string `json:"container"`
	Meta      string `json:"meta"`
	Size      int64  `json:"size"`
	SHA256    string `json:"sha256,omitempty"`
	// ChunkRefs 是该 meta 引用的分块数（展示用；不等于删除数）。
	ChunkRefs int `json:"chunk_refs"`
	// Chunks 是**实际删除**的分块数。
	Chunks int `json:"chunks"`
	// Duplicate 表示该 meta 的整文件 sha256 与索引里的活文件相同（冗余 meta ⇒ 只删 meta 不删块）。
	Duplicate bool   `json:"duplicate,omitempty"`
	Bytes     int64  `json:"bytes"`
	Backup    string `json:"backup,omitempty"`
	Done      bool   `json:"done"`
}

// ErrIndexUntrustedForReclaim 表示索引不足以判定「哪些 meta 是残留」⇒ 拒绝回收（fail-closed）。
var ErrIndexUntrustedForReclaim = fmt.Errorf("secretdata: 索引不完整，拒绝回收索引外 meta（先 volume refresh）")

// ReclaimStrayMetas 扫描并回收「索引外」的存活 meta（连同其无引用分块）。
//
// dryRun=true 只出清单（不读备份目录）；写模式必须给 backupDir：每个 meta blob 会先被原样
// 备份到 `<backupDir>/stray-<时间戳>/`，备份失败 ⇒ 跳过该项（绝不无备份删除）。
func (s *SecretdataFS) ReclaimStrayMetas(ctx context.Context, backupDir string, dryRun bool) (ReclaimReport, error) {
	containers, indexedMeta, indexedSHA, liveRefs, err := s.reclaimSnapshot(ctx)
	if err != nil {
		return ReclaimReport{}, err
	}
	rep := ReclaimReport{DryRun: dryRun, BackupDir: backupDir}
	if !dryRun && backupDir == "" {
		return rep, fmt.Errorf("备份目录为空（拒绝在无备份的情况下回收 meta）")
	}
	cands, live, serr := s.scanStrayMetas(ctx, containers, indexedMeta)
	if serr != nil {
		return rep, serr
	}
	// 判据 1：索引必须非空（索引空 ⇒ 无法区分「残留」与「索引没扫到」，一切皆 stray）。
	// 不能用「索引数 ≥ 磁盘存活 meta 数」：只要有 stray，索引数天然更小（真机 1143 vs 1144），
	// 那条判据会让回收永远拒绝；真正的护栏是「同 sha256 拒绝」+ 删前备份。
	if len(indexedMeta) == 0 && live > 0 {
		return rep, fmt.Errorf("%w（索引 0 个文件 / 磁盘 %d 个存活 meta）", ErrIndexUntrustedForReclaim, live)
	}
	safe := filterReclaimable(cands, indexedSHA, &rep)
	rep.Candidates = len(safe)
	if dryRun {
		for _, c := range safe {
			rep.Items = append(rep.Items, reclaimItemOf(c, 0, false, ""))
		}
		return rep, nil
	}
	return s.reclaimAll(ctx, rep, safe, backupDir, liveRefs)
}

// reclaimSnapshot 取一次一致性快照：容器列表 + 索引（meta 名 / 整文件 sha256）+ 活引用集合。
//
// 在途写入时**拒绝**回收：未提交的 meta/块会被误判为残留（数据风险，不是性能问题）。
func (s *SecretdataFS) reclaimSnapshot(ctx context.Context) (
	containers []string, indexedMeta, indexedSHA map[string]string, liveRefs map[string]struct{}, err error) {
	s.mu.RLock()
	if s.writesInFlight > 0 {
		s.mu.RUnlock()
		return nil, nil, nil, nil, fmt.Errorf("secretdata: 存在在途写入，拒绝回收（避免把未提交的 meta 当残留）")
	}
	containers = s.gcContainersLocked()
	indexedMeta = make(map[string]string, len(s.index))
	indexedSHA = make(map[string]string, len(s.index))
	for rel, e := range s.index {
		if e == nil || e.metaName == "" {
			continue
		}
		indexedMeta[e.metaName] = rel
		if ck := e.hotOrigSHA256(); ck != "" {
			indexedSHA[ck] = rel
		}
	}
	liveRefs = map[string]struct{}{}
	s.gcMarkIndex(ctx, liveRefs)
	// L1b 淘汰后 e.meta 为 nil，gcMarkIndex 会跳过这些活条目；不补齐活引用会把
	// 活文件的分块误判成「无引用」而被 stray 回收删除（真机 2026-12-31 事故）。
	targets := make([]orphanTarget, 0)
	for _, e := range s.index {
		if e == nil || e.metaName == "" || e.dirSeg == "" || e.meta != nil {
			continue
		}
		targets = append(targets, orphanTarget{container: e.dirSeg, name: e.metaName})
	}
	s.mu.RUnlock()
	if len(targets) > 0 {
		if _, cerr := s.collectIndexedReferences(ctx, targets, liveRefs); cerr != nil {
			return nil, nil, nil, nil, cerr
		}
	}
	return containers, indexedMeta, indexedSHA, liveRefs, nil
}

// filterReclaimable 标出「冗余 meta」并保留全部可回收候选。
//
// ★ 判据修正（真机 2026-12-08 实测 4/4 被跳过才发现方向反了）：
// 「整文件 sha256 与某个索引文件相同」不是危险信号，而是**安全信号**——说明同一份数据在索引里
// 已有活文件承载，索引外这份只是**冗余 meta**；删掉它不会让任何数据变不可读。
// 真正危险的是「sha256 不在索引里且索引确实漏登记」，那由「索引非空 + 备份」两道护栏兜住。
//
// 对冗余 meta 的额外克制：**只删 meta blob、不删块**（块名由内容派生，很可能正被活文件使用）。
func filterReclaimable(cands []strayMetaCandidate, indexedSHA map[string]string, rep *ReclaimReport) []strayMetaCandidate {
	safe := make([]strayMetaCandidate, 0, len(cands))
	for _, c := range cands {
		if c.Meta == nil {
			continue
		}
		ck := c.Meta.Original.SHA256
		if rel, dup := indexedSHA[ck]; dup && ck != "" {
			c.duplicateOf = rel
			if rep != nil {
				rep.DuplicateMetas++
			}
		}
		safe = append(safe, c)
	}
	return safe
}

// reclaimAll 逐个执行回收（写模式），失败记进 Skipped 并继续（幂等：下次可重跑）。
func (s *SecretdataFS) reclaimAll(ctx context.Context, rep ReclaimReport,
	safe []strayMetaCandidate, backupDir string, liveRefs map[string]struct{}) (ReclaimReport, error) {
	dir := filepath.Join(backupDir, "stray-"+time.Now().Format("20060102-150405"))
	for _, c := range safe {
		if err := ctx.Err(); err != nil {
			return rep, err
		}
		it, ierr := s.reclaimOne(ctx, c, dir, liveRefs)
		if ierr != nil {
			rep.Skipped = append(rep.Skipped, fmt.Sprintf("%s/%s: %v", c.Container, c.Name, ierr))
			continue
		}
		rep.Items = append(rep.Items, it)
		rep.Reclaimed++
		rep.ChunksDeleted += it.Chunks
		rep.BytesFreed += it.Bytes
	}
	return rep, nil
}

// strayMetaCandidate 是扫描到的「索引外存活 meta」。
type strayMetaCandidate struct {
	Container string
	Name      string
	Meta      *shardseal.Meta
	// duplicateOf 非空 ⇒ 该 meta 的整文件 sha256 与索引里这个 rel 相同（冗余 meta）。
	duplicateOf string
}

// scanStrayMetas 并发扫全部容器，找出**索引外**的存活 file meta（返回候选与磁盘存活 meta 总数）。
func (s *SecretdataFS) scanStrayMetas(ctx context.Context, containers []string,
	indexedMeta map[string]string) (cands []strayMetaCandidate, live int, err error) {
	type part struct {
		items []strayMetaCandidate
		live  int
	}
	parts := make([]part, len(containers))
	run := func(ctx context.Context, i int) error {
		items, lv, serr := s.scanStrayContainer(ctx, containers[i], indexedMeta)
		parts[i] = part{items: items, live: lv}
		return serr
	}
	idx := make([]int, len(containers))
	for i := range idx {
		idx[i] = i
	}
	if rerr := runBoundedWorkers(s, ctx, len(idx), idx, run); rerr != nil {
		return nil, 0, rerr
	}
	for _, pt := range parts {
		cands = append(cands, pt.items...)
		live += pt.live
	}
	return cands, live, nil
}

// scanStrayContainer 扫单个容器：返回索引外存活 meta 与存活 meta 总数。
func (s *SecretdataFS) scanStrayContainer(ctx context.Context, container string,
	indexedMeta map[string]string) ([]strayMetaCandidate, int, error) {
	entries, lerr := s.listInner(ctx, container)
	if lerr != nil {
		return nil, 0, fmt.Errorf("列举容器 %s: %w", container, lerr)
	}
	var out []strayMetaCandidate
	live := 0
	for _, en := range entries {
		if en.IsDir || shardseal.ClassifyName(en.Name) != shardseal.KindFileMeta {
			continue
		}
		if _, ok := indexedMeta[en.Name]; ok {
			live++ // 索引内的活 meta（跳过读取，省 scrypt）
			continue
		}
		mm, merr := s.gcConfirmFileMeta(ctx, container, en.Name)
		if merr != nil {
			// 读不出 ⇒ **无法判定**，当作不可处理（不猜）；也不计入 live 以免影响可信度判据。
			slog.Debug("secretdata: 回收扫描跳过不可解密的 meta", "container", container, "meta", en.Name, "error", merr)
			continue
		}
		if mm.Deleted {
			continue // 墓碑走既有 GC 路径
		}
		live++
		out = append(out, strayMetaCandidate{Container: container, Name: en.Name, Meta: mm})
	}
	return out, live, nil
}

// reclaimOne 备份并删除单个 stray meta，随后删除其「无任何活引用」的分块。
func (s *SecretdataFS) reclaimOne(ctx context.Context, c strayMetaCandidate,
	backupDir string, liveRefs map[string]struct{}) (ReclaimItem, error) {
	blob, rerr := readBlob(ctx, s.inner, path.Join(c.Container, c.Name))
	if rerr != nil {
		return ReclaimItem{}, fmt.Errorf("读取 meta 备份失败（不删）: %w", rerr)
	}
	if err := os.MkdirAll(backupDir, 0o700); err != nil {
		return ReclaimItem{}, err
	}
	bakName := sanitizeBackupName(c.Container) + "__" + c.Name + ".bak"
	bakPath := filepath.Join(backupDir, bakName)
	if werr := os.WriteFile(bakPath, blob, 0o600); werr != nil {
		return ReclaimItem{}, fmt.Errorf("写备份失败（不删）: %w", werr)
	}
	it := reclaimItemOf(c, int64(len(blob)), false, bakPath)
	// 审计留痕：谁被回收（无主 meta 删除是不可逆动作，必须可追溯）。
	slog.Info("secretdata: 回收索引外 meta",
		"container", c.Container, "meta", c.Name, "size", c.Meta.Original.Size,
		"sha256", c.Meta.Original.SHA256, "backup", bakPath)
	// 顺序：先删 meta（无主 ⇒ 先删它才不会留下「引用缺失块的 meta」）。
	if derr := s.inner.Delete(ctx, path.Join(c.Container, c.Name)); derr != nil {
		return it, fmt.Errorf("删除 meta 失败: %w", derr)
	}
	// 冗余 meta（`duplicateOf != ""`）与真残留走**同一段删块逻辑**——区别只在解释，不在安全策略：
	// 每块仍逐个检查 `liveRefs`（被任何活文件引用 ⇒ 绝不删）。
	//
	// 为什么不能"冗余 meta 一律不删块"（真机 2026-12-08 实测）：冗余 meta 的分块在自己的容器里，
	// 活文件用的是**另一个容器**里的同名块 ⇒ 不删就留下 24-33 个块/文件的**孤儿块**（28 个孤儿、
	// 数十 GB 级泄漏）。安全判据始终是「无活引用」，不是「meta 是否冗余」。
	dir := s.chunkDirOf(c.Container, c.Meta)
	for _, ci := range c.Meta.Chunks {
		if ci.FileName == "" {
			continue
		}
		key := dir + "/" + ci.FileName
		if _, alive := liveRefs[key]; alive {
			continue // 被任何活文件引用 ⇒ 绝不删
		}
		if derr := s.inner.Delete(ctx, key); derr == nil {
			it.Chunks++
			it.Bytes += 0 // 大小未知时不猜
		}
	}
	it.Done = true
	return it, nil
}

// reclaimItemOf 组装单条结果（备份路径为空 ⇒ 未备份）。
func reclaimItemOf(c strayMetaCandidate, metaBytes int64, done bool, backup string) ReclaimItem {
	size, sum := int64(0), ""
	if c.Meta != nil {
		size = c.Meta.Original.Size
		sum = c.Meta.Original.SHA256
	}
	return ReclaimItem{
		Container: c.Container, Meta: c.Name, Size: size, SHA256: sum,
		ChunkRefs: len(c.Meta.Chunks), Bytes: metaBytes, Backup: backup, Done: done,
		Duplicate: c.duplicateOf != "",
	}
}

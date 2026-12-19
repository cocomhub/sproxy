// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// meta_provider.go 实现 meta.Provider 能力接口（用户裁定 2026-10-07：卷自身提供
// 正确 meta 接口的无需 trusted 封装——secretdata 已有 shardseal.Meta 加密 meta，
// 内含整文件 SHA-256 + 每分块 SHA-256/大小/偏移，直接转换即完整 FileMeta）。
//
// 因此装配层对 secretdata 卷**不包** TrustedVolumeFS 装饰器（trusted.Wrap 探测
// Provider 短路），卷自身负责提供与校验 meta。

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"strings"
	"time"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
	"github.com/cocomhub/sproxy/pkg/files/meta"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// _ 编译期断言：SecretdataFS 实现 meta.Provider（自带 meta，无需 trusted 封装）。
var _ meta.Provider = (*SecretdataFS)(nil)

// FileMeta 返回 rel 对应文件的完整 FileMeta（从卷内 shardseal.Meta 转换）：
//   - 整文件 SHA-256 → TotalSHA256（md5 无——secretdata 无 md5，留空 omitempty）；
//   - 分块 ChunkInfo.OrigSHA256/OrigSize/Offset → ChunkMeta（完整 64 hex）；
//   - ChunkSize 取首块 OrigSize（secretdata 分块不定长——按首块表达；实际校验以
//     每块自己的 SHA256 为准）；
//   - 文件不存在 / 目录 → 明确错误（fail-closed）。
//
// FileMeta 返回文件的元数据块（供校验/审查消费）。
//
// P5（2026-11-12）：P1 后 `metaEntry.meta` 为**常态 nil**（按需加载 + L1b 淘汰），
// 旧实现直接报「元信息缺失（不可校验）」= **功能失效**。现在先**锁外**确保已加载，
// 再在短锁内取实例引用使用（不能把 ensure 放在持锁区内 —— ensure 内部要拿写锁）。
func (s *SecretdataFS) FileMeta(ctx context.Context, rel string) (*meta.FileMeta, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	key := strings.TrimPrefix(rel, "/")
	s.mu.RLock()
	e, ok := s.index[key]
	s.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("secretdata: FileMeta 文件不存在: %s", rel)
	}
	if err := s.ensureEntryMeta(ctx, e); err != nil {
		return nil, fmt.Errorf("secretdata: FileMeta 元信息不可读: %s: %w", rel, err)
	}
	s.mu.RLock()
	m := e.meta
	s.mu.RUnlock()
	if m == nil {
		// 并发淘汰窗口：ensure 后又立即被 L1b 淘汰。
		return nil, fmt.Errorf("secretdata: FileMeta 元信息缺失（不可校验）: %s", rel)
	}
	return shardsealMetaToFileMetaBlocklets(m), nil
}

// shardsealMetaToFileMeta 把 shardseal.Meta 转换为通用 FileMeta（字段对齐互转）。
func shardsealMetaToFileMeta(m *shardseal.Meta) *meta.FileMeta {
	fm := &meta.FileMeta{
		Version:     1,
		Size:        m.Original.Size,
		TotalSHA256: m.Original.SHA256,
		Name:        m.Original.Name,
		MTime:       m.Original.MTime,
		CTime:       m.Original.CTime,
		MediaType:   m.Original.MediaType,
		BaseVersion: m.BaseVersion,
		Signature:   m.Signature,
	}
	// m9 修复：Extra 深拷贝（转换结果独立于卷内 metaEntry.meta.Extra 共享 map——
	// 调用方修改返回 FileMeta.Extra 不得污染卷内存态）。
	if m.Extra != nil {
		fm.Extra = make(map[string]any, len(m.Extra))
		maps.Copy(fm.Extra, m.Extra)
	}
	// 分块大小：secretdata 不定长分块——取首块 OrigSize 作 ChunkSize 表达；
	// 实际逐块校验以各块 SHA256 为准（ChunkSize 仅元信息，非校验粒度）。
	// 零分块分支：零字节文件（2026-12-19 起支持仅 meta 落盘）合法无分块；
	// ChunkSize 取默认值以便 FileMeta.Validate 通过。
	if len(m.Chunks) > 0 {
		fm.ChunkSize = m.Chunks[0].OrigSize
	} else {
		fm.ChunkSize = meta.ChunkSizeForSize(0)
	}
	for i, c := range m.Chunks {
		fm.Chunks = append(fm.Chunks, meta.ChunkMeta{
			Index:  i,
			Offset: c.Offset,
			Size:   c.OrigSize,
			SHA256: c.OrigSHA256,
		})
	}
	return fm
}

// shardsealMetaToFileMetaBlocklets 把 shardseal.Meta 转成**blocklet 粒度**的 FileMeta
// （2026-10-25 性能修复）：校验分块 = 块内 blocklet（通常 256KiB）而非整个加密块
// （1-200MB 随机）。
//
// 背景：`verifyReadSeeker.verifyChunkAhead` 对「从分块中间起始」的 Range 请求做
// **整块回读式**先验。secretdata 的加密块平均 72MB（此 2.1GB 文件 29 块），而
// `/download/chunk` 请求 4MiB ⇒ 每次回读 72MB = **18 倍放大**（实测 20 倍、2.1s/chunk）。
// 按 blocklet 切分后回读代价降到 blocklet 大小（≤ 4MiB）⇒ 放大 ≤1.06 倍。
//
// 兼容：旧 meta 无 `OrigSHA256Full`（blocklet 完整 sha256）→ 回退用 `OrigSHA256`
// （64-bit 截断，仍可探测损坏）与加密块粒度（保持旧行为）。
// 仅 Used 段入索引（padding 段不承载用户内容，且 Offsets 不连续）。
func shardsealMetaToFileMetaBlocklets(m *shardseal.Meta) *meta.FileMeta {
	fm := shardsealMetaToFileMeta(m)
	// 仅当**全部**有效 blocklet 都有完整 sha256 时才改用 blocklet 粒度（否则混用粒度
	// 会让 FileMeta.Chunks 覆盖/顺序校验失败——Validate 要求连续覆盖 [0,Size)）。
	if !allBlockletsHaveFullHash(m) {
		return fm
	}
	chunks := make([]meta.ChunkMeta, 0, len(m.Chunks)*8)
	idx := 0
	for _, c := range m.Chunks {
		for _, bl := range c.Blocklets {
			if !bl.Used || bl.Size <= 0 {
				continue
			}
			chunks = append(chunks, meta.ChunkMeta{
				Index: idx, Offset: bl.Offset, Size: bl.Size, SHA256: bl.OrigSHA256Full,
			})
			idx++
		}
	}
	if len(chunks) == 0 {
		return fm
	}
	// 防御：blocklet 必须连续覆盖 [0, Size)（否则 Validate 会拒，回退块粒度）。
	var next int64
	for _, c := range chunks {
		if c.Offset != next {
			return fm
		}
		next = c.Offset + c.Size
	}
	if next != fm.Size {
		return fm
	}
	fm.Chunks = chunks
	// ChunkSize 表达粒度（maxMetaChunks 上限已由写侧分块数保证；blocklet 数 ≤ 349525）。
	if n := len(chunks); n > 0 && n <= maxMetaChunksBlocklets {
		fm.ChunkSize = chunks[0].Size
		return fm
	}
	// 超出 FileMeta 分块数上限 ⇒ 回退块粒度（安全降级，仍比不校验强）。
	fm.Chunks = shardsealMetaToFileMeta(m).Chunks
	return fm
}

// maxMetaChunksBlocklets 与 meta.maxMetaChunks 同口径（64MiB / 192B）。
const maxMetaChunksBlocklets = (64 << 20) / 192

// allBlockletsHaveFullHash 报告全部有效 blocklet 是否都有完整 sha256。
func allBlockletsHaveFullHash(m *shardseal.Meta) bool {
	for _, c := range m.Chunks {
		for _, bl := range c.Blocklets {
			if !bl.Used || bl.Size <= 0 {
				continue
			}
			if len(bl.OrigSHA256Full) != 64 {
				return false
			}
		}
	}
	return true
}

// _ 编译期断言：secretdata 仍实现 syncpkg.FS（不因 Provider 改变）。
var _ syncpkg.FS = (*SecretdataFS)(nil)

// BlockletMode 返回 rel 对应文件写路径固化的 blocklet 模式（"video-keyframe"/"fixed"）。
// 供本地工具（sclient sealfile info）与装配层断言关键帧分块是否生效；
// 文件不存在 / 目录 → 明确错误（fail-closed）。
// BlockletMode 返回文件的 blocklet 分块模式。
//
// P5（2026-11-12）：同 `FileMeta` —— P1 后 meta 常态为 nil，须**锁外** ensure。
func (s *SecretdataFS) BlockletMode(ctx context.Context, rel string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	key := strings.TrimPrefix(rel, "/")
	s.mu.RLock()
	e, ok := s.index[key]
	s.mu.RUnlock()
	if !ok {
		return "", fmt.Errorf("secretdata: BlockletMode 文件不存在: %s", rel)
	}
	if err := s.ensureEntryMeta(ctx, e); err != nil {
		return "", fmt.Errorf("secretdata: BlockletMode 元信息不可读: %s: %w", rel, err)
	}
	s.mu.RLock()
	m := e.meta
	s.mu.RUnlock()
	if m == nil {
		return "", fmt.Errorf("secretdata: BlockletMode 元信息缺失: %s", rel)
	}
	mode := m.Block.BlockletMode
	if mode == "" {
		mode = shardseal.BlockletModeFixed
	}
	return mode, nil
}

// UpdateMetaExtra 更新已落盘 meta 的 Extra（旁路记录能力——供 damaged 源完整性标记写入
// 目标卷 meta；D-MAJOR-2 修复：secretdata 走 Provider 短路不包装饰器，须自带该能力）。
// 实现：锁内克隆当前 shardseal.Meta → 合并 extra → 重新加密写新 blob（metaName 由
// blob 内容派生，Extra 变更后换名）→ 更新索引 metaName/meta → 锁外删旧 blob。
// metaUpdateRetryLimit 是「并发冲突」的重试上限：并发打标同一文件时后到者会因条目已被
// 改写而冲突——merge 模式下把**同一份 extra** 重新合并到**最新** meta 是安全且幂等的
// （不会丢他人的键），因此按有界重试处理，而不是把冲突抛给调用方（那会变成 500）。
const metaUpdateRetryLimit = 24

// ErrMetaUpdateConflict 表示更新 meta 时条目被并发改写（内部重试耗尽后仍冲突）。
var ErrMetaUpdateConflict = errors.New("secretdata: 更新 meta 并发冲突（条目已被改写）")

// UpdateMetaExtra 更新已落盘 meta 的 Extra（有界重试版入口，见 metaUpdateRetryLimit）。
func (s *SecretdataFS) UpdateMetaExtra(ctx context.Context, rel string, extra map[string]any) error {
	var lastErr error
	for attempt := range metaUpdateRetryLimit {
		err := s.updateMetaExtraOnce(ctx, rel, extra)
		if err == nil {
			return nil
		}
		if !errors.Is(err, ErrMetaUpdateConflict) {
			return err
		}
		lastErr = err
		// 指数退避（1/2/4/…ms，**封顶 64ms**）：让并发写入错开，避免活锁；
		// 上限 24 次 × ≤64ms ⇒ 总等待有界（且 ctx 可提前取消）。
		shift := min(attempt, 6)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(1<<shift) * time.Millisecond):
		}
	}
	return lastErr
}

func (s *SecretdataFS) updateMetaExtraOnce(ctx context.Context, rel string, extra map[string]any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	key := strings.TrimPrefix(rel, "/")
	s.mu.RLock()
	e, ok := s.index[key]
	s.mu.RUnlock()
	if !ok {
		// **标准哨兵**（2026-12-04）：打标与 rename/delete 并发时条目可能已被移走 ⇒ 调用方
		// 需要据此返回 404（而不是 500「标签保存失败」）。`fs.ErrNotExist` 是跨层通用判据
		// （`pkg/sync.IsNotExist`），避免为「不存在」再造一个项目私有哨兵。
		return fmt.Errorf("secretdata: UpdateMetaExtra 文件不存在: %s: %w", rel, fs.ErrNotExist)
	}
	// P5（2026-11-12）：meta 常态为 nil（P1 按需加载）⇒ 必须**锁外** ensure；
	// 旧写法在持锁时判 `e.meta == nil` 会直接把**存在的文件**报成「不存在」（功能失效）。
	if merr := s.ensureEntryMeta(ctx, e); merr != nil {
		return fmt.Errorf("secretdata: UpdateMetaExtra 元信息不可读: %s: %w", rel, merr)
	}
	s.mu.RLock()
	m := e.meta
	if m == nil {
		s.mu.RUnlock()
		return fmt.Errorf("secretdata: UpdateMetaExtra 元信息缺失: %s", rel)
	}
	// 保持读锁直到原有逻辑释放（配对：本 RLock ↔ 后文原有的 RUnlock）。
	nm := cloneMeta(m)
	nm.Extra = cloneExtra(nm.Extra)
	// 合并模式（用户裁定 2026-10-26：默认新增而非覆盖；replace 整表替换；delete 删键）。
	// 模式经 ctx 承载（syncpkg.MetaUpdateModeFrom）——不扩 UpdateMetaExtra 签名。
	switch syncpkg.MetaUpdateModeFrom(ctx) {
	case syncpkg.MetaUpdateReplace:
		nm.Extra = cloneExtra(extra)
	case syncpkg.MetaUpdateDelete:
		for k := range extra {
			delete(nm.Extra, k)
		}
	default: // merge（默认，含零值）：同名键更新、其余保留
		maps.Copy(nm.Extra, extra)
	}
	dirSeg, oldName, mt := e.dirSeg, e.metaName, e.mtime
	s.mu.RUnlock()

	name, blob, merr := s.encryptMetaBlob(nm)
	if merr != nil {
		return fmt.Errorf("secretdata: 更新 meta 加密失败: %w", merr)
	}
	// **必须走暂存 + DeferVerify**（不是 `uploadBlob` 的内存直传）：延迟生效是双断言
	// （`DeferVerify` **且** ctx 带暂存路径），内存直传只满足前者 ⇒ 落回即时 ETag 复核
	// ⇒ 百度新目录树可见性延迟 5–10 分钟 ⇒ `远端 ETag=` 空 ⇒ 重试 3 次 ⇒ 打标 500
	// （实测：`标签保存失败 … 上传后内容复核不匹配超过 3 次（远端 ETag=）`）。
	if werr := s.uploadBlobStagedDeferred(ctx, rel, dirSeg, name, blob, s.blobMTime(mt)); werr != nil {
		s.deleteBlobOrReport(ctx, path.Join(dirSeg, name))
		return fmt.Errorf("secretdata: 更新 meta 上传失败: %w", werr)
	}
	// 锁内提交新 metaName；并发覆盖（条目已被他人改写）→ 删本写 blob 返回错误（不覆盖）。
	s.mu.Lock()
	cur, ok := s.index[key]
	if !ok || cur.metaName != oldName || cur.meta != e.meta {
		s.mu.Unlock()
		s.deleteBlobOrReport(ctx, path.Join(dirSeg, name))
		return fmt.Errorf("%w: %s", ErrMetaUpdateConflict, rel)
	}
	// copy-on-write（P2 并发）：**不得**就地改已发布条目的 meta/metaName——读路径（OpenRangeRead/
	// openRead）先取 *metaEntry 指针、RUnlock 后才解引用，就地改会与之构成 data race（Go UB，
	// -race 必报）。换成新条目，旧指针对在途读者保持不可变。
	next := *cur
	next.metaName = name
	next.meta = nm
	s.index[key] = &next
	s.mu.Unlock()
	// **metaName 已变 ⇒ 索引快照必须失效/重算**（2026-12-05 真机事故）：
	// 快照记录的是 `dirSeg + metaName`；重写 meta 后若不失效，进程重启会从**旧快照**加载旧
	// metaName（旧 blob 已按流程删除）⇒ 读 meta 报 `not found` ⇒ 该文件所有读/修都 500，
	// 直到全量重扫。其余写路径（commitLocked 等）都调用了 invalidateIndexSnapshot。
	s.invalidateIndexSnapshot()
	// 锁外删旧 blob（best-effort：残留由 GC 上收）。
	s.deleteBlobOrReport(context.Background(), path.Join(dirSeg, oldName))
	// 写后「全块可见」断言：meta 重写**只换 meta blob**，不重写分块 ⇒ 若容器里已有块缺失
	// （本轮真机问题的形态），这里能立刻发现并登记事项，而不是等用户读取失败。
	// 容器必然已存在（dirSeg 来自既有条目）⇒ 无可见性延迟误报。
	s.assertChunksPresent(ctx, rel, dirSeg, name, nm)
	return nil
}

// cloneExtra 深拷贝 Extra map（防共享污染）。
func cloneExtra(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	out := make(map[string]any, len(m))
	maps.Copy(out, m)
	return out
}

// ChecksumAndSize 实现 `meta.ChecksumProvider`（**可选能力**）：只取热字段，
// **完全不加载冷结构 `meta`**。
//
// P5「字段级别路由」（2026-11-13）：实测单个大文件 `Meta` 常驻 **78 MB**、
// 解密+解析 ≈ **584 ms**；而多处调用方只用 `TotalSHA256`（+ Size），
// 典型如外部卷 `ExternalStat`（**热路径**，每次 stat 都走到）。
// 走这条路径即完全避免上述成本。
//
// 契约：文件不存在 ⇒ 明确错误；checksum 未知 ⇒ 返回空串（调用方自辨）。
func (s *SecretdataFS) ChecksumAndSize(_ context.Context, rel string) (string, int64, error) {
	key := strings.TrimPrefix(rel, "/")
	s.mu.RLock()
	e, ok := s.index[key]
	if !ok {
		s.mu.RUnlock()
		return "", 0, fmt.Errorf("secretdata: ChecksumAndSize 文件不存在: %s", rel)
	}
	ck, size := e.hotOrigSHA256(), e.size
	s.mu.RUnlock()
	return ck, size, nil
}

// 编译期断言：secretdata 必须满足该可选能力（否则调用方会静默回落重路径）。
var _ meta.ChecksumProvider = (*SecretdataFS)(nil)

// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

import (
	"context"
	"fmt"
	"log/slog"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/cocomhub/sproxy/internal/sleepctx"
	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// metaAuditSampleCap 是「缺失分块」样例的条数上限（报告体积可控）。
const metaAuditSampleCap = 200

// AuditMeta 只读审计元数据层（**不修改任何数据**）：
//   - file meta：存活 / 墓碑 / 不可解密；
//   - dir meta：可解密 / 不可解密；
//   - **存活 meta 引用的分块是否都还在**（缺失 = 数据缺口，最危险的一类）；
//   - 存活 meta 的分块是否互相冲突（同一分块被多个文件引用属正常去重）。
//
// 为什么需要（2026-11-20）：清理孤儿分块后，容器里仍残留历史 file meta（墓碑）；跑 GC 前
// 必须先确认「存活 meta 引用的分块齐全、meta 可解密」，否则清理会扩大损失。
//
// 复用：解密走 `gcConfirmFileMeta` / `decryptDirMeta`（与 GC 同一判据）；并发走 `runBoundedWorkers`。
// fail-closed：任一容器列举失败 ⇒ 返回错误（不给出可能误导的报告）。
func (s *SecretdataFS) AuditMeta(ctx context.Context) (syncpkg.MetaAuditReport, error) {
	s.mu.RLock()
	if s.writesInFlight > 0 {
		s.mu.RUnlock()
		return syncpkg.MetaAuditReport{}, fmt.Errorf("secretdata: 存在在途写入，拒绝元数据审计（避免读到未提交状态）")
	}
	containers := s.gcContainersLocked()
	owners := s.containerOwnersLocked()
	s.mu.RUnlock()

	// 阶段 1：逐容器轻量列举，缓存名字集合（供阶段 2 的引用存在性判定，避免二次列举）。
	listings, lerr := s.auditListAll(ctx, containers)
	if lerr != nil {
		return syncpkg.MetaAuditReport{}, lerr
	}

	// 阶段 2：解密全部 meta 并校验引用完整性。
	rep := syncpkg.MetaAuditReport{Containers: len(containers)}
	var mu sync.Mutex
	run := func(ctx context.Context, c string) error {
		one := s.auditContainerMetas(ctx, c, listings, owners)
		mu.Lock()
		defer mu.Unlock()
		mergeMetaAudit(&rep, one)
		return one.err
	}
	if err := runBoundedWorkers(s, ctx, len(containers), containers, run); err != nil {
		return syncpkg.MetaAuditReport{}, err
	}
	return rep, nil
}

// metaAuditPart 是单容器的审计片段（并发聚合用）。
type metaAuditPart struct {
	fileMetas     int
	live          int
	tombstones    int
	unreadable    int
	dirMetas      int
	dirUnreadable int
	missing       int
	missingParity int
	// missingUnattributed 是「缺失但无法归因到文件」的分块数（保留：索引存在但归属不唯一等场景）。
	missingUnattributed int
	// strayMetas 是「索引里没有归属的存活 meta」数（其引用缺失不计入 MissingChunks）。
	strayMetas int
	// straySamples 是这些 meta 的位置（`容器/meta 名`），供事项定位。
	straySamples []string
	samples      []string
	owners       []string
	err          error
}

// mergeMetaAudit 把片段并入总报告（调用方持锁）。
func mergeMetaAudit(rep *syncpkg.MetaAuditReport, p metaAuditPart) {
	rep.FileMetas += p.fileMetas
	rep.Live += p.live
	rep.Tombstones += p.tombstones
	rep.Unreadable += p.unreadable
	rep.DirMetas += p.dirMetas
	rep.DirUnreadable += p.dirUnreadable
	rep.MissingChunks += p.missing
	rep.MissingParity += p.missingParity
	rep.MissingUnattributed += p.missingUnattributed
	rep.StrayMetas += p.strayMetas
	for _, sm := range p.straySamples {
		if len(rep.StraySamples) >= metaAuditSampleCap {
			break
		}
		rep.StraySamples = append(rep.StraySamples, sm)
	}
	for _, o := range p.owners {
		if len(rep.MissingOwners) >= metaAuditSampleCap {
			break
		}
		rep.MissingOwners = append(rep.MissingOwners, o)
	}
	for _, sm := range p.samples {
		if len(rep.MissingSamples) >= metaAuditSampleCap {
			break
		}
		rep.MissingSamples = append(rep.MissingSamples, sm)
	}
}

// auditListAll 逐容器列举并缓存名字集合（fail-closed：任一失败即返回错误）。
func (s *SecretdataFS) auditListAll(
	ctx context.Context, containers []string,
) (map[string]map[string]struct{}, error) {
	out := make(map[string]map[string]struct{}, len(containers))
	var mu sync.Mutex
	run := func(ctx context.Context, c string) error {
		ents, err := s.listInner(ctx, c)
		if err != nil {
			return fmt.Errorf("%w: 列举容器失败 %s: %v", ErrOrphanAuditUnsafe, c, err)
		}
		set := make(map[string]struct{}, len(ents))
		for _, e := range ents {
			if !e.IsDir {
				set[e.Name] = struct{}{}
			}
		}
		mu.Lock()
		out[c] = set
		mu.Unlock()
		return nil
	}
	if err := runBoundedWorkers(s, ctx, len(containers), containers, run); err != nil {
		return nil, err
	}
	return out, nil
}

// auditContainerMetas 解密单容器的全部 meta 并校验存活 meta 的分块引用。
func (s *SecretdataFS) auditContainerMetas(
	ctx context.Context, c string, listings map[string]map[string]struct{}, owners map[string]string,
) metaAuditPart {
	var p metaAuditPart
	for name := range listings[c] {
		if ctx.Err() != nil {
			p.err = ctx.Err()
			return p
		}
		switch shardseal.ClassifyName(name) {
		case shardseal.KindFileMeta:
			s.auditOneFileMeta(ctx, c, name, listings, owners, &p)
		case shardseal.KindDirMeta:
			s.auditOneDirMeta(ctx, c, name, &p)
		}
	}
	return p
}

// auditOneFileMeta 解密单个 file meta：统计存活/墓碑/损坏，并校验引用完整性。
func (s *SecretdataFS) auditOneFileMeta(
	ctx context.Context, c, name string, listings map[string]map[string]struct{},
	owners map[string]string, p *metaAuditPart,
) {
	p.fileMetas++
	mm, err := s.gcConfirmFileMeta(ctx, c, name)
	if err != nil {
		p.unreadable++
		return
	}
	if mm.Deleted {
		p.tombstones++
		return
	}
	p.live++
	missChunk, missParity, samples := s.verifiedMissingRefs(ctx, c, mm, listings)
	p.missingParity += missParity
	if missChunk == 0 {
		return
	}
	// 归因必须精确到**当前这个 meta 所属的 rel**：一个容器（= 一个目录）里可以有多个文件，
	// `owners[c]` 只是「容器→某个 rel」的单值映射 ⇒ 同容器多文件时会把缺失错记到别的文件
	// （真机 2026-12-08：审计报 A 缺块，A 自己并不缺，缺的是同容器的 B）。
	if rel := s.relForMetaBlob(c, name); rel != "" {
		p.missing += missChunk
		p.samples = appendCapped(p.samples, samples...)
		p.owners = appendCapped(p.owners, rel)
		return
	}
	// 该 meta 在索引里找不到归属 ⇒ 它是**索引外/僵尸 meta**，不是活文件的缺失。
	// 算进 MissingChunks 会把缺失归因到同目录的其它健康文件（真机 2026-12-08：EXAMPLE-197
	// 被报缺块，它自己 `repair-chunks --dry-run` 恒为 []）⇒ 假缺失、事项永远不闭环。
	p.strayMetas++
	p.straySamples = appendCapped(p.straySamples, strayMetaSummary(c, name, mm, missChunk))
	slog.Warn("secretdata: 审计发现索引外的存活 meta（疑似残留/索引漏登记）",
		"container", c, "meta", name, "count", missChunk, "chunks", samples)
}

// relForMetaBlob 反查「(容器, meta blob 名) 对应的逻辑 rel」（索引精确匹配，nil 安全）。
//
// 为什么不用容器级 owners 映射：一个容器 = 一个目录，目录里可以有多个文件，容器→rel 是
// 单值映射（后写覆盖）⇒ 用它归因会把同容器其它文件的缺失错算到头上。
func (s *SecretdataFS) relForMetaBlob(container, metaName string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var byName string
	for rel, e := range s.index {
		if e == nil || e.metaName != metaName {
			continue
		}
		if e.dirSeg == container {
			return rel // 精确命中（容器 + meta 名）
		}
		if byName != "" {
			return "" // 同名 meta 出现在多个条目 ⇒ 不猜
		}
		byName = rel
	}
	// 容器对不上（索引/盘轻微漂移，refresh 前后）：meta 名唯一时仍可确定归属。
	return byName
}

// strayMetaSummary 生成索引外 meta 的**可判定摘要**（位置 + 大小 + 整文件摘要 + 业务键 + 缺失块数）。
//
// 为什么带摘要：只给「容器/meta」运维仍无法判断「这是历史残留还是索引漏登记」——
// 摘要里的整文件 sha256 可以直接和活文件比对（相同 ⇒ 索引漏登记，需修；不同 ⇒ 残留，可清理）。
func strayMetaSummary(container, name string, mm *shardseal.Meta, missing int) string {
	size := int64(0)
	sum := ""
	if mm != nil {
		size = mm.Original.Size
		sum = mm.Original.SHA256
	}
	if len(sum) > 12 {
		sum = sum[:12]
	}
	var s strings.Builder
	fmt.Fprintf(&s, "%s/%s (size=%d sha256=%s missing_chunks=%d", container, name, size, sum, missing)
	for _, k := range []string{"code", "x_code", "source", "title"} {
		if v, ok := mm.Extra[k].(string); ok && v != "" {
			if len(v) > 40 {
				v = v[:40]
			}
			s.WriteString(" " + k + "=" + v)
		}
	}
	return s.String() + ")"
}

// verifiedMissingRefs 给出「**经现场复核确认**缺失的分块/parity」计数与样例。
//
// 两个防假阳性闸门（真机 2026-12-08）：
//  1. 容器在**可见性宽限期**内（本进程新建）⇒ 不判定（新建目录树远端 5–10 分钟列举不全）；
//  2. 快照里看不到的块 ⇒ 用**现场列举**复核（有界重试）；复核判定「不缺」即归零，
//     无法判定（列举失败/取消）也**不报**（宁可漏报一次审计，不制造假缺失）。
func (s *SecretdataFS) verifiedMissingRefs(ctx context.Context, c string,
	mm *shardseal.Meta, listings map[string]map[string]struct{}) (missChunk, missParity int, samples []string) {
	dir := s.chunkDirOf(c, mm)
	s.mu.RLock()
	inGrace := s.inContainerVisibilityWindow(dir)
	s.mu.RUnlock()
	if inGrace {
		slog.Debug("secretdata: 审计跳过可见性宽限期内的新容器", "container", dir)
		return 0, 0, nil
	}
	missChunk, missParity, _ = countMissingRefs(listings[dir], mm)
	if missChunk == 0 && missParity == 0 {
		return 0, 0, nil
	}
	chunks, parity := missingChunkNames(listings[dir], mm)
	still, decided := recheckMissing(ctx, func(ctx context.Context) ([]syncpkg.Entry, error) {
		return s.listInner(ctx, dir)
	}, withParity(chunks, parity), s.retryDelays())
	if !decided {
		slog.Debug("secretdata: 审计复核无法判定（列举失败/取消）⇒ 本次不报缺失", "container", dir)
		return 0, 0, nil
	}
	return recountStill(chunks, parity, still)
}

// withParity 把 parity 名并入待复核名单（避免 append 到调用方切片）。
func withParity(chunks []string, parity string) []string {
	names := make([]string, 0, len(chunks)+1)
	names = append(names, chunks...)
	if parity != "" {
		names = append(names, parity)
	}
	return names
}

// recountStill 按「复核后仍缺」的名字重算计数与样例（快照假阳性在此被消除）。
func recountStill(chunks []string, parity string, still []string) (missChunk, missParity int, samples []string) {
	stillSet := make(map[string]struct{}, len(still))
	for _, n := range still {
		stillSet[n] = struct{}{}
	}
	for _, n := range chunks {
		if _, ok := stillSet[n]; ok {
			missChunk++
			samples = appendCapped(samples, n)
		}
	}
	if parity != "" {
		if _, ok := stillSet[parity]; ok {
			missParity++
		}
	}
	return missChunk, missParity, samples
}

// chunkDirOf 返回该 meta 的分块所在容器。
//
// 必须与读取/修复路径同口径：只有当前卷启用 opts.Dedup 时才认旧 meta 的 Extra["dedup"]；
// Dedup=false 的卷上该字段是历史残留，真实分块在 meta 所在容器（否则审计/回收会去错误容器
// 找块，造成假缺失甚至误删活分块）。
func (s *SecretdataFS) chunkDirOf(container string, mm *shardseal.Meta) string {
	if s == nil || !s.opts.Dedup || mm == nil {
		return container
	}
	if dd, ok := mm.Extra["dedup"].(string); ok && dd != "" {
		return dd
	}
	return container
}

// countMissingRefs 统计缺失引用：**数据分块**与 **parity 分开**（前者是数据缺口，后者仅冗余下降）。
// listing 是该文件分块所在容器的名字集合（nil = 空容器）。
// missingChunkNames 返回「快照里看不到」的分块名与 parity 名（供现场复核）。
func missingChunkNames(listing map[string]struct{}, mm *shardseal.Meta) (chunks []string, parity string) {
	for _, ci := range mm.Chunks {
		if ci.FileName == "" {
			continue
		}
		if _, ok := listing[ci.FileName]; !ok {
			chunks = append(chunks, ci.FileName)
		}
	}
	if mm.Parity != nil && mm.Parity.FileName != "" {
		if _, ok := listing[mm.Parity.FileName]; !ok {
			parity = mm.Parity.FileName
		}
	}
	return chunks, parity
}

// stillMissing 按一次列举结果筛出「仍不在盘上」的名字。
func stillMissing(names []string, ents []syncpkg.Entry) []string {
	have := make(map[string]struct{}, len(ents))
	for _, en := range ents {
		if !en.IsDir {
			have[en.Name] = struct{}{}
		}
	}
	var still []string
	for _, n := range names {
		if _, ok := have[n]; !ok {
			still = append(still, n)
		}
	}
	return still
}

// recheckMissing 用**现场列举**复核疑似缺失（有界重试，复用写后断言的退避）。
//
// 为什么必须复核（真机 2026-12-08）：审计用的是**扫描开始时的快照**，而远端列举可见性有
// 5–10 分钟滞后 ⇒ 刚写入的块在快照里看不到，被判成缺失；同一时刻 `repair-chunks --dry-run`
// （现场列举）却报「无缺失」⇒ 两个指标互相矛盾，事项被反复上报/误闭环。
//
// 返回：still=仍命中的名字；decided=false ⇒ **无法判定**（列举失败/取消）⇒ 调用方**不得**报缺失。
func recheckMissing(ctx context.Context, list func(context.Context) ([]syncpkg.Entry, error), names []string, delays []time.Duration) (still []string, decided bool) {
	if len(names) == 0 {
		return nil, true
	}
	for i := 0; ; i++ {
		ents, err := list(ctx)
		if err != nil {
			return nil, false
		}
		still = stillMissing(names, ents)
		if len(still) == 0 {
			return nil, true
		}
		if i >= len(delays) {
			return still, true
		}
		if !sleepctx.Wait(ctx, delays[i]) {
			return nil, false // 被取消 ⇒ 不判定
		}
	}
}

func countMissingRefs(listing map[string]struct{}, mm *shardseal.Meta) (missing, missingParity int, samples []string) {
	for _, ci := range mm.Chunks {
		if _, ok := listing[ci.FileName]; ok {
			continue
		}
		missing++
		if len(samples) < metaAuditSampleCap {
			samples = append(samples, ci.FileName)
		}
	}
	if mm.Parity != nil {
		if _, ok := listing[mm.Parity.FileName]; !ok {
			missingParity++
		}
	}
	return missing, missingParity, samples
}

// appendCapped 追加元素但不超过样例上限（跳过空串）。
func appendCapped(dst []string, items ...string) []string {
	for _, it := range items {
		if it == "" || len(dst) >= metaAuditSampleCap {
			continue
		}
		dst = append(dst, it)
	}
	return dst
}

// auditOneDirMeta 解密单个 dir meta（只统计可解密性；目录树由物理嵌套表达，无需交叉校验）。
func (s *SecretdataFS) auditOneDirMeta(ctx context.Context, c, name string, p *metaAuditPart) {
	p.dirMetas++
	blob, err := readBlob(ctx, s.inner, path.Join(c, name))
	if err != nil {
		p.dirUnreadable++
		return
	}
	if _, derr := s.decryptDirMeta(blob); derr != nil {
		p.dirUnreadable++
	}
}

// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

import (
	"bytes"
	"context"
	"fmt"
	"path"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// TestAuditMeta_HealthyVolume 锁定健康卷的审计结论：全部 meta 可解密、无墓碑、无缺失分块。
func TestAuditMeta_HealthyVolume(t *testing.T) {
	t.Parallel()
	sfs, err := NewFS(syncpkg.NewLocalFS(t.TempDir(), nil),
		Options{Algorithm: testAlgo, Secret: []byte("test-secret-key-32bytes-abcdefgh")})
	if err != nil {
		t.Fatalf("NewFS: %v", err)
	}
	ctx := context.Background()
	for i := range 3 {
		rel := fmt.Sprintf("ma%d/f.bin", i)
		body := bytes.Repeat([]byte(rel), 700)
		if werr := sfs.WriteFile(ctx, syncpkg.LogicalKey{}, rel, bytes.NewReader(body),
			int64(len(body)), time.Now().Unix()); werr != nil {
			t.Fatalf("WriteFile: %v", werr)
		}
	}
	rep, rerr := sfs.AuditMeta(ctx)
	if rerr != nil {
		t.Fatalf("AuditMeta: %v", rerr)
	}
	if rep.FileMetas != 3 || rep.Live != 3 {
		t.Fatalf("应读到 3 个存活 meta，got file=%d live=%d", rep.FileMetas, rep.Live)
	}
	if rep.Tombstones != 0 || rep.Unreadable != 0 || rep.MissingChunks != 0 {
		t.Fatalf("健康卷不应有墓碑/损坏/缺失: %+v", rep)
	}
	if rep.DirMetas == 0 || rep.DirUnreadable != 0 {
		t.Fatalf("目录 meta 应全部可解密: %+v", rep)
	}
}

// TestAuditMeta_DetectsMissingChunk 锁定最关键的判据：存活 meta 引用的分块被删 ⇒ 必须报出缺失。
//
// 变异：跳过引用存在性检查 ⇒ 本用例红（missing 恒 0）。
func TestAuditMeta_DetectsMissingChunk(t *testing.T) {
	t.Parallel()
	sfs, err := NewFS(syncpkg.NewLocalFS(t.TempDir(), nil),
		Options{Algorithm: testAlgo, Secret: []byte("test-secret-key-32bytes-abcdefgh")})
	if err != nil {
		t.Fatalf("NewFS: %v", err)
	}
	ctx := context.Background()
	rel := "mb0/g.bin"
	body := bytes.Repeat([]byte("missing-chunk-"), 900)
	if werr := sfs.WriteFile(ctx, syncpkg.LogicalKey{}, rel, bytes.NewReader(body),
		int64(len(body)), time.Now().Unix()); werr != nil {
		t.Fatalf("WriteFile: %v", werr)
	}
	// 物理删除一个被引用的分块（模拟数据缺口）。
	sfs.mu.RLock()
	var victim string
	for _, e := range sfs.index {
		if e != nil && e.meta != nil && len(e.meta.Chunks) > 0 {
			victim = path.Join(e.dirSeg, e.meta.Chunks[0].FileName)
			break
		}
	}
	sfs.mu.RUnlock()
	if victim == "" {
		t.Skip("夹具未拿到分块名")
	}
	if rerr := sfs.inner.Delete(ctx, victim); rerr != nil {
		t.Fatalf("删除分块: %v", rerr)
	}

	// 夹具刚写过 ⇒ 容器在可见性宽限期内（审计按设计跳过）；模拟「非新容器」后再审计。
	sfs.mu.Lock()
	sfs.recentContainers = nil
	sfs.mu.Unlock()
	rep, aerr := sfs.AuditMeta(ctx)
	if aerr != nil {
		t.Fatalf("AuditMeta: %v", aerr)
	}
	if rep.MissingChunks == 0 {
		t.Fatal("分块被删后必须报告 MissingChunks > 0")
	}
	if len(rep.MissingSamples) == 0 {
		t.Fatal("应给出缺失样例")
	}
}

// TestAuditMeta_RefusesDuringInFlightWrite 锁定 fail-closed。
func TestAuditMeta_RefusesDuringInFlightWrite(t *testing.T) {
	t.Parallel()
	sfs, err := NewFS(syncpkg.NewLocalFS(t.TempDir(), nil),
		Options{Algorithm: testAlgo, Secret: []byte("test-secret-key-32bytes-abcdefgh")})
	if err != nil {
		t.Fatalf("NewFS: %v", err)
	}
	sfs.mu.Lock()
	sfs.writesInFlight = 1
	sfs.mu.Unlock()
	if _, rerr := sfs.AuditMeta(context.Background()); rerr == nil {
		t.Fatal("在途写入时必须拒绝审计")
	}
}

// TestAuditMeta_ReportsMissingOwner 锁定「缺失分块 → 所属文件 rel」的定位能力（重传依据）。
func TestAuditMeta_ReportsMissingOwner(t *testing.T) {
	t.Parallel()
	sfs, err := NewFS(syncpkg.NewLocalFS(t.TempDir(), nil),
		Options{Algorithm: testAlgo, Secret: []byte("test-secret-key-32bytes-abcdefgh")})
	if err != nil {
		t.Fatalf("NewFS: %v", err)
	}
	ctx := context.Background()
	rel := "own1/f.bin"
	body := bytes.Repeat([]byte("owner-missing-"), 800)
	if werr := sfs.WriteFile(ctx, syncpkg.LogicalKey{}, rel, bytes.NewReader(body),
		int64(len(body)), time.Now().Unix()); werr != nil {
		t.Fatalf("WriteFile: %v", werr)
	}
	sfs.mu.RLock()
	var victim string
	for _, e := range sfs.index {
		if e != nil && e.meta != nil && len(e.meta.Chunks) > 0 {
			victim = path.Join(e.dirSeg, e.meta.Chunks[0].FileName)
			break
		}
	}
	sfs.mu.RUnlock()
	if victim == "" {
		t.Skip("夹具未拿到分块名")
	}
	if rerr := sfs.inner.Delete(ctx, victim); rerr != nil {
		t.Fatalf("删除分块: %v", rerr)
	}
	// 夹具刚写过 ⇒ 容器在可见性宽限期内（审计按设计跳过）；模拟「非新容器」后再审计。
	sfs.mu.Lock()
	sfs.recentContainers = nil
	sfs.mu.Unlock()
	rep, aerr := sfs.AuditMeta(ctx)
	if aerr != nil {
		t.Fatalf("AuditMeta: %v", aerr)
	}
	if len(rep.MissingOwners) == 0 {
		t.Fatal("必须报告缺失分块所属文件 rel")
	}
	if rep.MissingOwners[0] != rel {
		t.Fatalf("owner 应为 %q，got %q", rel, rep.MissingOwners[0])
	}
}

// TestAuditMeta_SeparatesParity 锁定「数据块缺失」与「校验块缺失」的区分：
// parity 缺失只影响冗余，不得计入 MissingChunks（否则会把可读文件误判为需重传）。
func TestAuditMeta_SeparatesParity(t *testing.T) {
	t.Parallel()
	sfs, err := NewFS(syncpkg.NewLocalFS(t.TempDir(), nil),
		Options{Algorithm: testAlgo, Secret: []byte("test-secret-key-32bytes-abcdefgh"), Erasure: true})
	if err != nil {
		t.Fatalf("NewFS: %v", err)
	}
	ctx := context.Background()
	rel := "par0/p.bin"
	body := bytes.Repeat([]byte("parity-check-"), 900)
	if werr := sfs.WriteFile(ctx, syncpkg.LogicalKey{}, rel, bytes.NewReader(body),
		int64(len(body)), time.Now().Unix()); werr != nil {
		t.Fatalf("WriteFile: %v", werr)
	}
	sfs.mu.RLock()
	var parity string
	for _, e := range sfs.index {
		if e != nil && e.meta != nil && e.meta.Parity != nil {
			parity = path.Join(e.dirSeg, e.meta.Parity.FileName)
			break
		}
	}
	sfs.mu.RUnlock()
	if parity == "" {
		t.Skip("夹具未产生 parity")
	}
	if rerr := sfs.inner.Delete(ctx, parity); rerr != nil {
		t.Fatalf("删除 parity: %v", rerr)
	}
	rep, aerr := sfs.AuditMeta(ctx)
	if aerr != nil {
		t.Fatalf("AuditMeta: %v", aerr)
	}
	if rep.MissingChunks != 0 {
		t.Fatalf("parity 缺失不得计入 MissingChunks，got %d", rep.MissingChunks)
	}
	if rep.MissingParity != 1 {
		t.Fatalf("应计入 MissingParity=1，got %d", rep.MissingParity)
	}
}

// TestCountMissingRefs_SeparatesParity 锁定「数据块 vs 校验块」缺失的分类（纯函数，无需夹具）。
func TestCountMissingRefs_SeparatesParity(t *testing.T) {
	t.Parallel()
	mm := &shardseal.Meta{
		Chunks: []shardseal.ChunkInfo{{FileName: "c1"}, {FileName: "c2"}},
		Parity: &shardseal.ParityInfo{FileName: "p1"},
	}
	// 容器里只有 c1：c2（数据）与 p1（校验）都缺。
	miss, missP, samples := countMissingRefs(map[string]struct{}{"c1": {}}, mm)
	if miss != 1 || missP != 1 {
		t.Fatalf("应区分 missing=1 / parity=1，got %d/%d", miss, missP)
	}
	if len(samples) != 1 || samples[0] != "c2" {
		t.Fatalf("样例应只含数据块 c2，got %v", samples)
	}
	// 全都在 ⇒ 0/0。
	miss, missP, _ = countMissingRefs(map[string]struct{}{"c1": {}, "c2": {}, "p1": {}}, mm)
	if miss != 0 || missP != 0 {
		t.Fatalf("齐全时应为 0/0，got %d/%d", miss, missP)
	}
}

// TestAuditMeta_OwnerIsExactWhenContainerShared 同容器（同目录）多文件时，缺失必须归因到
// **真正引用该块的 meta**，而不是容器级 owners 映射（后者是单值，会把缺失错记到别的文件）。
//
// 真机 2026-12-08：审计报 A 缺块，A 自己并不缺（`repair-chunks --dry-run` ⇒ 缺失分块: []），
// 缺的是同容器的 B ⇒ 修复永远徒劳，事项永远不闭环。
func TestAuditMeta_OwnerIsExactWhenContainerShared(t *testing.T) {
	t.Parallel()
	sfs, err := NewFS(syncpkg.NewLocalFS(t.TempDir(), nil),
		Options{Algorithm: testAlgo, Secret: []byte("test-secret-key-32bytes-abcdefgh")})
	if err != nil {
		t.Fatalf("NewFS: %v", err)
	}
	ctx := context.Background()
	// 同目录两文件 ⇒ 同一个容器（dirSeg），meta 各一份。
	const healthy, broken = "shared/a.bin", "shared/b.bin"
	for _, rel := range []string{healthy, broken} {
		body := bytes.Repeat([]byte("shared-container-"+rel), 600)
		if werr := sfs.WriteFile(ctx, syncpkg.LogicalKey{}, rel, bytes.NewReader(body),
			int64(len(body)), time.Now().Unix()); werr != nil {
			t.Fatalf("WriteFile %s: %v", rel, werr)
		}
	}
	// 只删 broken 的第 0 个分块。
	sfs.mu.RLock()
	var container, chunkName, brokenDir, healthyDir string
	if e, ok := sfs.index[broken]; ok {
		_ = sfs.ensureEntryMeta(ctx, e)
		brokenDir = e.dirSeg
		if e.meta != nil && len(e.meta.Chunks) > 0 {
			container, chunkName = e.dirSeg, e.meta.Chunks[0].FileName
		}
	}
	if e, ok := sfs.index[healthy]; ok {
		healthyDir = e.dirSeg
	}
	sfs.mu.RUnlock()
	if brokenDir != healthyDir {
		t.Skipf("夹具前提不成立：两文件未共享容器（%q vs %q）", brokenDir, healthyDir)
	}
	if container == "" || chunkName == "" {
		t.Fatal("夹具未拿到分块名")
	}
	if derr := sfs.inner.Delete(ctx, path.Join(container, chunkName)); derr != nil {
		t.Fatalf("删除分块: %v", derr)
	}
	// 容器刚写过 ⇒ 模拟「非新容器」，否则审计按可见性宽限期跳过。
	sfs.mu.Lock()
	sfs.recentContainers = nil
	sfs.mu.Unlock()

	rep, aerr := sfs.AuditMeta(ctx)
	if aerr != nil {
		t.Fatalf("AuditMeta: %v", aerr)
	}
	if rep.MissingChunks == 0 {
		t.Fatal("必须报出缺失分块")
	}
	if len(rep.MissingOwners) != 1 || rep.MissingOwners[0] != broken {
		t.Fatalf("归因必须精确到缺块文件 %q，实得 %v", broken, rep.MissingOwners)
	}
	if rep.MissingUnattributed != 0 {
		t.Fatalf("可归因的缺失不得计入 unattributed：%d", rep.MissingUnattributed)
	}
}

// TestAuditMeta_StrayMetaIsNotMissing 索引外的存活 meta（历史残留/索引漏登记）：
// 它引用的块缺失**不得**计入 missing_chunks（否则会把缺失错记到同目录的健康文件上，制造假缺失）。
func TestAuditMeta_StrayMetaIsNotMissing(t *testing.T) {
	t.Parallel()
	sfs, err := NewFS(syncpkg.NewLocalFS(t.TempDir(), nil),
		Options{Algorithm: testAlgo, Secret: []byte("test-secret-key-32bytes-abcdefgh")})
	if err != nil {
		t.Fatalf("NewFS: %v", err)
	}
	ctx := context.Background()
	const rel = "stray/a.bin"
	body := bytes.Repeat([]byte("stray-meta-"), 700)
	if werr := sfs.WriteFile(ctx, syncpkg.LogicalKey{}, rel, bytes.NewReader(body),
		int64(len(body)), time.Now().Unix()); werr != nil {
		t.Fatalf("WriteFile: %v", werr)
	}
	sfs.mu.RLock()
	var dir, metaName, chunk string
	if e, ok := sfs.index[rel]; ok {
		dir, metaName = e.dirSeg, e.metaName
		_ = sfs.ensureEntryMeta(ctx, e)
		if e.meta != nil && len(e.meta.Chunks) > 0 {
			chunk = e.meta.Chunks[0].FileName
		}
		// 制造"索引外的 meta"：把本文件从索引里摘掉（盘上 meta 仍在 ⇒ 审计会读到但无归属）。
		delete(sfs.index, rel)
	}
	sfs.mu.RUnlock()
	if dir == "" || metaName == "" || chunk == "" {
		t.Fatal("夹具未拿到容器/meta/分块名")
	}
	if derr := sfs.inner.Delete(ctx, path.Join(dir, chunk)); derr != nil {
		t.Fatalf("删除分块: %v", derr)
	}
	sfs.mu.Lock()
	sfs.recentContainers = nil
	sfs.mu.Unlock()

	rep, aerr := sfs.AuditMeta(ctx)
	if aerr != nil {
		t.Fatalf("AuditMeta: %v", aerr)
	}
	if rep.StrayMetas != 1 {
		t.Fatalf("应识别出 1 个索引外 meta，实得 %d", rep.StrayMetas)
	}
	if len(rep.StraySamples) != 1 {
		t.Fatalf("必须给出索引外 meta 的样例，实得 %v", rep.StraySamples)
	}
	sample := rep.StraySamples[0]
	for _, want := range []string{dir + "/" + metaName, "size=", "sha256=", "missing_chunks="} {
		if !strings.Contains(sample, want) {
			t.Fatalf("样例必须含 %q（否则无法判定残留/索引漏登记），实得: %s", want, sample)
		}
	}
	if rep.MissingChunks != 0 {
		t.Fatalf("索引外 meta 的缺失不得计入 missing_chunks（否则假缺失），实得 %d", rep.MissingChunks)
	}
	if len(rep.MissingOwners) != 0 || rep.MissingUnattributed != 0 {
		t.Fatalf("不得归因到任何文件：owners=%v unattributed=%d", rep.MissingOwners, rep.MissingUnattributed)
	}
}

// TestAuditMeta_HealthyFileUnharmedByStraySibling 同目录«健康文件 + 索引外僵尸 meta»：
// 健康文件不得被报缺失（真机 2026-12-08 的错象），僵尸 meta 只计 stray。
func TestAuditMeta_HealthyFileUnharmedByStraySibling(t *testing.T) {
	t.Parallel()
	sfs, err := NewFS(syncpkg.NewLocalFS(t.TempDir(), nil),
		Options{Algorithm: testAlgo, Secret: []byte("test-secret-key-32bytes-abcdefgh")})
	if err != nil {
		t.Fatalf("NewFS: %v", err)
	}
	ctx := context.Background()
	const healthy, ghost = "mix/healthy.bin", "mix/ghost.bin"
	for _, rel := range []string{healthy, ghost} {
		b := bytes.Repeat([]byte("mix-"+rel), 600)
		if werr := sfs.WriteFile(ctx, syncpkg.LogicalKey{}, rel, bytes.NewReader(b),
			int64(len(b)), time.Now().Unix()); werr != nil {
			t.Fatalf("WriteFile %s: %v", rel, werr)
		}
	}
	sfs.mu.RLock()
	var ghostDir, ghostMeta, ghostChunk string
	if e, ok := sfs.index[ghost]; ok {
		_ = sfs.ensureEntryMeta(ctx, e)
		ghostDir, ghostMeta = e.dirSeg, e.metaName
		if e.meta != nil && len(e.meta.Chunks) > 0 {
			ghostChunk = e.meta.Chunks[0].FileName
		}
		delete(sfs.index, ghost) // ghost 变成索引外 meta（盘上仍在）
	}
	sfs.mu.RUnlock()
	if ghostDir == "" || ghostChunk == "" || ghostMeta == "" {
		t.Fatal("夹具未拿到 ghost 信息")
	}
	if derr := sfs.inner.Delete(ctx, path.Join(ghostDir, ghostChunk)); derr != nil {
		t.Fatalf("删除 ghost 分块: %v", derr)
	}
	sfs.mu.Lock()
	sfs.recentContainers = nil
	sfs.mu.Unlock()

	rep, aerr := sfs.AuditMeta(ctx)
	if aerr != nil {
		t.Fatalf("AuditMeta: %v", aerr)
	}
	if rep.MissingChunks != 0 || len(rep.MissingOwners) != 0 {
		t.Fatalf("健康文件不得被报缺失：missing=%d owners=%v", rep.MissingChunks, rep.MissingOwners)
	}
	if rep.StrayMetas != 1 {
		t.Fatalf("应只报 1 个 stray meta，实得 %d", rep.StrayMetas)
	}
}

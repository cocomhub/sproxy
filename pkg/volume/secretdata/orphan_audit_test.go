// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path"
	"testing"
	"time"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// TestOrphanChunks_ReportsWithoutDeleting 锁定只读审计语义（用户 2026-11-18「先出清单再判断」）：
// 孤儿分块**必须被列出**，且审计**不得删除**任何数据（GC 才会删）。
//
// 变异：把收集改成直接删除 ⇒ 本用例「审计后文件仍在」断言变红。
func TestOrphanChunks_ReportsWithoutDeleting(t *testing.T) {
	t.Parallel()
	sfs, err := NewFS(syncpkg.NewLocalFS(t.TempDir(), nil),
		Options{Algorithm: testAlgo, Secret: []byte("test-secret-key-32bytes-abcdefgh")})
	if err != nil {
		t.Fatalf("NewFS: %v", err)
	}
	ctx := context.Background()
	payload := bytes.Repeat([]byte("orphan-audit-"), 1000)
	if werr := sfs.WriteFile(ctx, syncpkg.LogicalKey{}, "d/f.bin", bytes.NewReader(payload),
		int64(len(payload)), time.Now().Unix()); werr != nil {
		t.Fatalf("WriteFile: %v", werr)
	}
	// 制造一个孤儿块：直接往该容器里放一个「看起来像分块」的 blob（无任何 meta 引用）。
	sfs.mu.RLock()
	container := sfs.dirSegs["d"]
	sfs.mu.RUnlock()
	if container == "" {
		t.Fatal("夹具异常：无容器")
	}
	orphan := "AAAorphanChunkNameForTest000000000000"
	if werr := sfs.inner.WriteFile(ctx, syncpkg.LogicalKey{}, path.Join(container, orphan),
		bytes.NewReader([]byte("deadbeef")), 8, time.Now().Unix()); werr != nil {
		t.Fatalf("写孤儿块: %v", werr)
	}

	rep, rerr := sfs.OrphanChunks(ctx)
	if rerr != nil {
		t.Fatalf("OrphanChunks: %v", rerr)
	}
	found := false
	for _, b := range rep.Chunks {
		if b.Name == orphan {
			found = true
		}
	}
	if !found {
		t.Fatalf("孤儿块未被列出（容器 %s，报告 %d 条）", container, len(rep.Chunks))
	}
	// **不得删除**：审计后该 blob 仍必须存在。
	if _, serr := sfs.inner.Stat(ctx, path.Join(container, orphan)); serr != nil {
		t.Fatalf("只读审计不得删除数据（孤儿块已消失）: %v", serr)
	}
}

// TestOrphanChunks_RefusesDuringInFlightWrite 锁定 fail-closed：在途写入时拒绝审计
// （否则「已落盘但 meta 未提交」的块会被误判为孤儿 ⇒ 人工误删）。
func TestOrphanChunks_RefusesDuringInFlightWrite(t *testing.T) {
	t.Parallel()
	sfs, err := NewFS(syncpkg.NewLocalFS(t.TempDir(), nil),
		Options{Algorithm: testAlgo, Secret: []byte("test-secret-key-32bytes-abcdefgh")})
	if err != nil {
		t.Fatalf("NewFS: %v", err)
	}
	sfs.mu.Lock()
	sfs.writesInFlight = 1
	sfs.mu.Unlock()
	if _, rerr := sfs.OrphanChunks(context.Background()); rerr == nil {
		t.Fatal("在途写入存在时必须拒绝审计（fail-closed）")
	}
}

// TestOrphanChunks_TreeReferencesSurviveEmptyIndex 是本轮修复的**核心回归**（2026-11-19 生产事故）：
// 生产卷按设计启动跳过全量扫描 ⇒ 内存索引为空。此时审计必须**以磁盘树为准**重建引用，
// 报告「0 个孤儿」，而不是把全部分块当作孤儿（曾误报 19,073 个 = 全卷分块总数）。
//
// 变异：把 `collectTreeReferences` 调用删掉（退回纯索引）⇒ 本用例变红（返回 1 个孤儿）。
func TestOrphanChunks_TreeReferencesSurviveEmptyIndex(t *testing.T) {
	t.Parallel()
	sfs, err := NewFS(syncpkg.NewLocalFS(t.TempDir(), nil),
		Options{Algorithm: testAlgo, Secret: []byte("test-secret-key-32bytes-abcdefgh")})
	if err != nil {
		t.Fatalf("NewFS: %v", err)
	}
	ctx := context.Background()
	payload := bytes.Repeat([]byte("tree-ref-"), 1200)
	if werr := sfs.WriteFile(ctx, syncpkg.LogicalKey{}, "d3/h.bin", bytes.NewReader(payload),
		int64(len(payload)), time.Now().Unix()); werr != nil {
		t.Fatalf("WriteFile: %v", werr)
	}
	// 模拟「启动跳过全量扫描」：内存索引清空。
	sfs.mu.Lock()
	sfs.index = map[string]*metaEntry{}
	sfs.mu.Unlock()

	rep, rerr := sfs.OrphanChunks(ctx)
	if rerr != nil {
		t.Fatalf("索引为空时审计应改用磁盘树（不应报错）: %v", rerr)
	}
	if len(rep.Chunks) != 0 {
		t.Fatalf("存活文件的分块不得判为孤儿，got %d 个", len(rep.Chunks))
	}
}

// TestOrphanChunks_FailsClosedOnCorruptFileMeta 锁定 fail-closed：file meta 无法解密时
// 无法判定分块死活 ⇒ 必须报错（不得给出可能误导的清单）。
func TestOrphanChunks_FailsClosedOnCorruptFileMeta(t *testing.T) {
	t.Parallel()
	sfs, err := NewFS(syncpkg.NewLocalFS(t.TempDir(), nil),
		Options{Algorithm: testAlgo, Secret: []byte("test-secret-key-32bytes-abcdefgh")})
	if err != nil {
		t.Fatalf("NewFS: %v", err)
	}
	ctx := context.Background()
	payload := bytes.Repeat([]byte("corrupt-"), 900)
	if werr := sfs.WriteFile(ctx, syncpkg.LogicalKey{}, "d4/i.bin", bytes.NewReader(payload),
		int64(len(payload)), time.Now().Unix()); werr != nil {
		t.Fatalf("WriteFile: %v", werr)
	}
	// 找一个 file meta blob 并写坏它。
	var cname, mname string
	sfs.mu.RLock()
	for k, e := range sfs.index {
		if e != nil && e.metaName != "" {
			cname, mname = e.dirSeg, e.metaName
		}
		_ = k
	}
	sfs.mu.RUnlock()
	if cname == "" || mname == "" {
		t.Skip("夹具未拿到 file meta 名称")
	}
	if werr := sfs.inner.WriteFile(ctx, syncpkg.LogicalKey{}, path.Join(cname, mname),
		bytes.NewReader([]byte("not-a-valid-sealed-meta")), 24, time.Now().Unix()); werr != nil {
		t.Fatalf("写坏 meta: %v", werr)
	}
	if _, rerr := sfs.OrphanChunks(ctx); !errors.Is(rerr, ErrOrphanAuditUnsafe) {
		t.Fatalf("meta 损坏时必须返回 ErrOrphanAuditUnsafe（实际 %v）", rerr)
	}
}

// TestOrphanChunks_ParallelTreeWalk 锁定「有界并发」正确性：多容器多文件并发重建引用后，
// 存活文件的分块一个都不得判为孤儿（并发 map 写入必须有锁，-race 下若缺失即报竞态）。
func TestOrphanChunks_ParallelTreeWalk(t *testing.T) {
	t.Parallel()
	sfs, err := NewFS(syncpkg.NewLocalFS(t.TempDir(), nil),
		Options{Algorithm: testAlgo, Secret: []byte("test-secret-key-32bytes-abcdefgh"), OrphanAuditConcurrency: 8})
	if err != nil {
		t.Fatalf("NewFS: %v", err)
	}
	ctx := context.Background()
	for i := range 12 {
		for j := range 2 {
			rel := fmt.Sprintf("pd%d/f%d.bin", i, j)
			body := bytes.Repeat([]byte(rel), 700)
			if werr := sfs.WriteFile(ctx, syncpkg.LogicalKey{}, rel, bytes.NewReader(body),
				int64(len(body)), time.Now().Unix()); werr != nil {
				t.Fatalf("WriteFile %s: %v", rel, werr)
			}
		}
	}
	// 索引清空：强制走磁盘树（并发路径）。
	sfs.mu.Lock()
	sfs.index = map[string]*metaEntry{}
	sfs.mu.Unlock()

	rep, rerr := sfs.OrphanChunks(ctx)
	if rerr != nil {
		t.Fatalf("OrphanChunks: %v", rerr)
	}
	if len(rep.Chunks) != 0 {
		t.Fatalf("并发重建引用后不得有孤儿，got %d", len(rep.Chunks))
	}
}

// TestOrphanAuditConcurrencyDefault 锁定并发度默认值与覆盖规则。
func TestOrphanAuditConcurrencyDefault(t *testing.T) {
	t.Parallel()
	sfs, err := NewFS(syncpkg.NewLocalFS(t.TempDir(), nil),
		Options{Algorithm: testAlgo, Secret: []byte("test-secret-key-32bytes-abcdefgh")})
	if err != nil {
		t.Fatalf("NewFS: %v", err)
	}
	if got := sfs.orphanAuditConcurrency(); got != defaultOrphanAuditConcurrency {
		t.Fatalf("默认并发度应为 %d，got %d", defaultOrphanAuditConcurrency, got)
	}
	sfs.opts.OrphanAuditConcurrency = 5
	if got := sfs.orphanAuditConcurrency(); got != 5 {
		t.Fatalf("覆盖后应为 5，got %d", got)
	}
}

// TestOrphanChunks_CoversMetasMissingFromIndex 是本轮**事故回归**（2026-11-20）：
// 索引可能缺条目（快照不完整/懒加载）。若只按索引读 meta，则"索引里没有、但磁盘上在用"的
// 文件分块会被误判为孤儿（生产实测据此误删 38 个被引用分块）✗。
// 审计必须以「索引 ∪ 逐容器列举」为工作集 ⇒ 该文件的分块不得被判为孤儿。
//
// 变异：把 collectAllReferences 退回只管索引 ⇒ 本用例红（报 1 个孤儿）。
func TestOrphanChunks_CoversMetasMissingFromIndex(t *testing.T) {
	t.Parallel()
	sfs, err := NewFS(syncpkg.NewLocalFS(t.TempDir(), nil),
		Options{Algorithm: testAlgo, Secret: []byte("test-secret-key-32bytes-abcdefgh"), OrphanAuditConcurrency: 4})
	if err != nil {
		t.Fatalf("NewFS: %v", err)
	}
	ctx := context.Background()
	rel := "gap0/h.bin"
	body := bytes.Repeat([]byte("index-gap-"), 800)
	if werr := sfs.WriteFile(ctx, syncpkg.LogicalKey{}, rel, bytes.NewReader(body),
		int64(len(body)), time.Now().Unix()); werr != nil {
		t.Fatalf("WriteFile: %v", werr)
	}
	// 模拟索引缺条目（文件仍在磁盘上、仍可读）。
	sfs.mu.Lock()
	delete(sfs.index, rel)
	sfs.mu.Unlock()

	rep, rerr := sfs.OrphanChunks(ctx)
	if rerr != nil {
		t.Fatalf("OrphanChunks: %v", rerr)
	}
	if len(rep.Chunks) != 0 {
		t.Fatalf("索引缺失条目所属文件的分块不得判为孤儿，got %d", len(rep.Chunks))
	}
}

// TestOrphanChunks_ReportsOwnerRel 锁定 owner 展示：孤儿必须带上「所属文件 rel」，
// 以便人工先验证该文件完好再删除（2026-11-20 用户要求）。
func TestOrphanChunks_ReportsOwnerRel(t *testing.T) {
	t.Parallel()
	sfs, err := NewFS(syncpkg.NewLocalFS(t.TempDir(), nil),
		Options{Algorithm: testAlgo, Secret: []byte("test-secret-key-32bytes-abcdefgh")})
	if err != nil {
		t.Fatalf("NewFS: %v", err)
	}
	ctx := context.Background()
	rel := "d5/owned.bin"
	payload := bytes.Repeat([]byte("owner-"), 900)
	if werr := sfs.WriteFile(ctx, syncpkg.LogicalKey{}, rel, bytes.NewReader(payload),
		int64(len(payload)), time.Now().Unix()); werr != nil {
		t.Fatalf("WriteFile: %v", werr)
	}
	sfs.mu.RLock()
	container := sfs.dirSegs["d5"]
	sfs.mu.RUnlock()
	if container == "" {
		t.Fatal("夹具异常：无容器")
	}
	orphan := "AAAownerTestChunkName000000000000000"
	if werr := sfs.inner.WriteFile(ctx, syncpkg.LogicalKey{}, path.Join(container, orphan),
		bytes.NewReader([]byte("x")), 1, time.Now().Unix()); werr != nil {
		t.Fatalf("写孤儿块: %v", werr)
	}
	rep, rerr := sfs.OrphanChunks(ctx)
	if rerr != nil {
		t.Fatalf("OrphanChunks: %v", rerr)
	}
	for _, b := range rep.Chunks {
		if b.Name != orphan {
			continue
		}
		if b.Owner != rel {
			t.Fatalf("owner 应为 %q，got %q", rel, b.Owner)
		}
		return
	}
	t.Fatal("未报告孤儿块")
}

// TestOrphanChunks_DeterministicAcrossRuns 并发扫描后输出必须**稳定**（按容器顺序回收），
// 否则报告与门禁/人工评审无法比对（真机 2026-12-08：串行 >8 分钟，改并发后要求顺序不变）。
func TestOrphanChunks_DeterministicAcrossRuns(t *testing.T) {
	t.Parallel()
	sfs, err := NewFS(syncpkg.NewLocalFS(t.TempDir(), nil),
		Options{Algorithm: testAlgo, Secret: []byte("test-secret-key-32bytes-abcdefgh")})
	if err != nil {
		t.Fatalf("NewFS: %v", err)
	}
	ctx := context.Background()
	p := bytes.Repeat([]byte("orphan-order-"), 800)
	for _, rel := range []string{"d1/a.bin", "d2/b.bin", "d3/c.bin"} {
		if werr := sfs.WriteFile(ctx, syncpkg.LogicalKey{}, rel, bytes.NewReader(p), int64(len(p)), time.Now().Unix()); werr != nil {
			t.Fatalf("WriteFile %s: %v", rel, werr)
		}
	}
	sfs.mu.RLock()
	var dirs []string
	for _, seg := range sfs.dirSegs {
		dirs = append(dirs, seg)
	}
	sfs.mu.RUnlock()
	// 每个容器各放一个孤儿块（名字唯一，便于比对顺序）。
	for i, dir := range dirs {
		name := "AAAorderChunk" + string(rune('A'+i))
		if werr := sfs.inner.WriteFile(ctx, syncpkg.LogicalKey{}, path.Join(dir, name),
			bytes.NewReader([]byte("x")), 1, time.Now().Unix()); werr != nil {
			t.Fatalf("写孤儿块: %v", werr)
		}
	}
	first, rerr := sfs.OrphanChunks(ctx)
	if rerr != nil {
		t.Fatalf("OrphanChunks: %v", rerr)
	}
	for range 3 {
		again, aerr := sfs.OrphanChunks(ctx)
		if aerr != nil {
			t.Fatalf("OrphanChunks(again): %v", aerr)
		}
		if len(again.Chunks) != len(first.Chunks) {
			t.Fatalf("条数不稳定：%d vs %d", len(again.Chunks), len(first.Chunks))
		}
		for j := range first.Chunks {
			if again.Chunks[j] != first.Chunks[j] {
				t.Fatalf("顺序不稳定（第 %d 条）：%+v vs %+v", j, again.Chunks[j], first.Chunks[j])
			}
		}
	}
}

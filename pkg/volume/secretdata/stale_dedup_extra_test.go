// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

import (
	"bytes"
	"context"
	"io"
	"path"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

const staleDedupBogusDir = "bogusDedupPool0001"

// newStaleDedupFS 建 Dedup=false 的本地卷（复现旧 dedup meta 残留 Extra["dedup"] 的场景）。
func newStaleDedupFS(t *testing.T) *SecretdataFS {
	t.Helper()
	sfs, err := NewFS(syncpkg.NewLocalFS(t.TempDir(), nil),
		Options{Algorithm: testAlgo, Secret: []byte("test-secret-key-32bytes-abcdefgh")})
	if err != nil {
		t.Fatalf("NewFS: %v", err)
	}
	return sfs
}

// rewriteEntryMetaExtra 把索引条目 rel 的 meta 改写（含 Extra 变更），并替换盘上 meta blob。
func rewriteEntryMetaExtra(t *testing.T, sfs *SecretdataFS, rel string, mutate func(*shardseal.Meta)) {
	t.Helper()
	ctx := context.Background()
	sfs.mu.RLock()
	e := sfs.index[rel]
	sfs.mu.RUnlock()
	if e == nil {
		t.Fatalf("夹具异常：%s 不在索引", rel)
	}
	if err := sfs.ensureEntryMeta(ctx, e); err != nil {
		t.Fatalf("ensureEntryMeta: %v", err)
	}
	sfs.mu.RLock()
	container, oldName, mm := e.dirSeg, e.metaName, e.meta
	sfs.mu.RUnlock()
	mutate(mm)
	newName, blob, err := sfs.encryptMetaBlob(mm)
	if err != nil {
		t.Fatalf("encryptMetaBlob: %v", err)
	}
	if err := sfs.inner.WriteFile(ctx, syncpkg.LogicalKey{}, path.Join(container, newName),
		bytes.NewReader(blob), int64(len(blob)), time.Now().Unix()); err != nil {
		t.Fatalf("写新 meta blob: %v", err)
	}
	sfs.mu.Lock()
	e.metaName = newName
	e.meta = mm
	sfs.mu.Unlock()
	if oldName != newName {
		if err := sfs.inner.Delete(ctx, path.Join(container, oldName)); err != nil {
			t.Fatalf("删旧 meta blob: %v", err)
		}
	}
}

// TestAuditMeta_IgnoresStaleDedupExtraWhenDedupDisabled：当前卷 Dedup=false 时，
// 旧 meta 残留 Extra["dedup"] 不得把审计指向错误容器（否则真实分块在自包含容器却被报缺失）。
func TestAuditMeta_IgnoresStaleDedupExtraWhenDedupDisabled(t *testing.T) {
	t.Parallel()
	sfs := newStaleDedupFS(t)
	ctx := context.Background()
	const rel = "stale/a.bin"
	body := bytes.Repeat([]byte("stale-dedup-audit-"), 100000)
	if err := sfs.WriteFile(ctx, syncpkg.LogicalKey{}, rel, bytes.NewReader(body),
		int64(len(body)), time.Now().Unix()); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	rewriteEntryMetaExtra(t, sfs, rel, func(m *shardseal.Meta) {
		if m.Extra == nil {
			m.Extra = map[string]any{}
		}
		m.Extra["dedup"] = staleDedupBogusDir
	})
	// 让「错误容器」真实存在（否则 recheck 列举报错会按 undecided 不报缺失）。
	if err := sfs.inner.WriteFile(ctx, syncpkg.LogicalKey{}, path.Join(staleDedupBogusDir, "dummy"),
		bytes.NewReader([]byte("x")), 1, time.Now().Unix()); err != nil {
		t.Fatalf("创建错误 dedup 容器: %v", err)
	}
	rep, err := sfs.AuditMeta(ctx)
	if err != nil {
		t.Fatalf("AuditMeta: %v", err)
	}
	if rep.MissingChunks != 0 {
		t.Fatalf("Dedup=false 时旧 Extra[dedup] 不得导致误报缺失，got %d owners=%v", rep.MissingChunks, rep.MissingOwners)
	}
}

// TestGCProtectLiveMeta_IgnoresStaleDedupExtraWhenDedupDisabled：保护活引用必须与读取路径
// 同口径（Dedup=false ⇒ 分块在 meta 所在容器，不看旧 Extra["dedup"]）。
func TestGCProtectLiveMeta_IgnoresStaleDedupExtraWhenDedupDisabled(t *testing.T) {
	t.Parallel()
	sfs := newStaleDedupFS(t)
	mm := &shardseal.Meta{
		Extra:  map[string]any{"dedup": staleDedupBogusDir},
		Chunks: []shardseal.ChunkInfo{{Index: 0, FileName: "chunkA"}},
	}
	refs := map[string]struct{}{}
	sfs.gcProtectLiveMeta(refs, "realContainer", "metaName", mm)
	if _, ok := refs["realContainer/chunkA"]; !ok {
		t.Fatalf("Dedup=false 时活引用应保护真实容器分块，refs=%v", refs)
	}
	if _, ok := refs[staleDedupBogusDir+"/chunkA"]; ok {
		t.Fatalf("Dedup=false 时不得按旧 Extra[dedup] 保护错误容器，refs=%v", refs)
	}
}

// TestReclaimStrayMetas_KeepsChunksWhenLiveMetaEvicted：L1b 淘汰后活文件 e.meta=nil，
// 回收 stray meta 时仍必须保护其分块（否则会把活文件的分块当无引用删掉）。
func TestReclaimStrayMetas_KeepsChunksWhenLiveMetaEvicted(t *testing.T) {
	t.Parallel()
	sfs := newStaleDedupFS(t)
	ctx := context.Background()
	const rel = "evict-reclaim/a.bin"
	body := bytes.Repeat([]byte("evict-reclaim-"), 100000)
	if err := sfs.WriteFile(ctx, syncpkg.LogicalKey{}, rel, bytes.NewReader(body),
		int64(len(body)), time.Now().Unix()); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	sfs.mu.RLock()
	e := sfs.index[rel]
	if e == nil {
		sfs.mu.RUnlock()
		t.Fatal("夹具异常：文件不在索引")
	}
	if err := sfs.ensureEntryMeta(ctx, e); err != nil {
		sfs.mu.RUnlock()
		t.Fatalf("ensureEntryMeta: %v", err)
	}
	container, metaName := e.dirSeg, e.metaName
	sfs.mu.RUnlock()
	blob, err := readBlob(ctx, sfs.inner, path.Join(container, metaName))
	if err != nil {
		t.Fatalf("读 meta blob: %v", err)
	}
	// 复制一份索引外 meta（与活文件共享分块）。
	hex27 := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcd"
	copyName, err := shardseal.MetaName(hex27[0:9], hex27[9:18], hex27[18:27])
	if err != nil {
		t.Fatalf("MetaName: %v", err)
	}
	if werr := sfs.inner.WriteFile(ctx, syncpkg.LogicalKey{}, path.Join(container, copyName),
		bytes.NewReader(blob), int64(len(blob)), time.Now().Unix()); werr != nil {
		t.Fatalf("复制 stray meta: %v", werr)
	}
	// 模拟 L1b 淘汰：清掉活文件的冷结构 meta。
	sfs.mu.Lock()
	e.meta = nil
	sfs.mu.Unlock()

	rep, err := sfs.ReclaimStrayMetas(ctx, t.TempDir(), false)
	if err != nil {
		t.Fatalf("ReclaimStrayMetas: %v", err)
	}
	if rep.Reclaimed != 1 {
		t.Fatalf("应回收 1 个 stray meta，got reclaimed=%d skipped=%v", rep.Reclaimed, rep.Skipped)
	}
	if rep.ChunksDeleted != 0 {
		t.Fatalf("活文件引用的分块不得删除（即使活文件 meta 被 L1b 淘汰），got chunks_deleted=%d", rep.ChunksDeleted)
	}
	rc, err := sfs.OpenRead(ctx, rel)
	if err != nil {
		t.Fatalf("活文件必须仍可读: %v", err)
	}
	defer func() { _ = rc.Close() }()
	got, err := io.ReadAll(rc)
	if err != nil || !bytes.Equal(got, body) {
		t.Fatalf("活文件内容必须不变（err=%v got=%d want=%d）", err, len(got), len(body))
	}
}

// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// newReclaimFS 建本地 secretdata 卷（测试统一入口）。
func newReclaimFS(t *testing.T) *SecretdataFS {
	t.Helper()
	sfs, err := NewFS(syncpkg.NewLocalFS(t.TempDir(), nil),
		Options{Algorithm: testAlgo, Secret: []byte("test-secret-key-32bytes-abcdefgh")})
	if err != nil {
		t.Fatalf("NewFS: %v", err)
	}
	return sfs
}

// makeStray 把一个活文件的 meta 从索引摘掉（盘上 meta 仍在）⇒ 它变成「索引外 meta」。
func makeStray(t *testing.T, sfs *SecretdataFS, rel string) (container, metaName, chunk string) {
	t.Helper()
	ctx := context.Background()
	sfs.mu.RLock()
	e, ok := sfs.index[rel]
	if !ok {
		sfs.mu.RUnlock()
		t.Fatalf("夹具异常：%s 不在索引", rel)
	}
	// ensureEntryMeta 内部会取 RLock ⇒ 这里不能在持写锁时调用（会自锁）。
	if merr := sfs.ensureEntryMeta(ctx, e); merr != nil {
		sfs.mu.RUnlock()
		t.Fatalf("ensureEntryMeta: %v", merr)
	}
	container, metaName = e.dirSeg, e.metaName
	if e.meta != nil && len(e.meta.Chunks) > 0 {
		chunk = e.meta.Chunks[0].FileName
	}
	sfs.mu.RUnlock()
	sfs.mu.Lock()
	delete(sfs.index, rel)
	sfs.mu.Unlock()
	return container, metaName, chunk
}

// TestReclaimStrayMetas_DryRunThenReclaim 锁定核心：索引外 meta 先出清单，再备份+删除
// （连带删除其无活引用的分块），文件内容不受影响。
func TestReclaimStrayMetas_DryRunThenReclaim(t *testing.T) {
	t.Parallel()
	sfs := newReclaimFS(t)
	ctx := context.Background()
	const keep, stray = "keep/a.bin", "stray/b.bin"
	for _, rel := range []string{keep, stray} {
		body := bytes.Repeat([]byte("reclaim-"+rel), 500)
		if err := sfs.WriteFile(ctx, syncpkg.LogicalKey{}, rel, bytes.NewReader(body),
			int64(len(body)), time.Now().Unix()); err != nil {
			t.Fatalf("WriteFile %s: %v", rel, err)
		}
	}
	container, metaName, chunk := makeStray(t, sfs, stray)
	backup := t.TempDir()

	dry, err := sfs.ReclaimStrayMetas(ctx, "", true)
	if err != nil {
		t.Fatalf("dry-run: %v", err)
	}
	if dry.Candidates != 1 || dry.Reclaimed != 0 {
		t.Fatalf("dry-run 应只报 1 个候选，实得 candidates=%d reclaimed=%d", dry.Candidates, dry.Reclaimed)
	}
	// dry-run 不得删除任何东西。
	dryList, _ := sfs.listInner(ctx, container)
	foundDry := false
	for _, en := range dryList {
		if en.Name == metaName {
			foundDry = true
		}
	}
	if !foundDry {
		t.Fatal("dry-run 不得删除 meta")
	}

	rep, rerr := sfs.ReclaimStrayMetas(ctx, backup, false)
	if rerr != nil {
		t.Fatalf("reclaim: %v", rerr)
	}
	if rep.Reclaimed != 1 {
		t.Fatalf("应回收 1 个，实得 %d（skipped=%v）", rep.Reclaimed, rep.Skipped)
	}
	after, _ := sfs.listInner(ctx, container)
	for _, en := range after {
		if en.Name == metaName {
			t.Fatalf("回收后 meta 必须已从容器列举中消失（container=%s meta=%s）", container, metaName)
		}
	}
	// 备份必须存在且非空（无备份不得删）：递归找 .bak（顶层是 stray-<时间戳> 目录，
	// 只数顶层条目会被"空目录也算 1 项"骗过）。
	baks := 0
	if derr := filepath.WalkDir(backup, func(_ string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(d.Name(), ".bak") {
			baks++
		}
		return nil
	}); derr != nil {
		t.Fatalf("遍历备份目录: %v", derr)
	}
	if baks != 1 {
		t.Fatalf("备份目录应有 1 个 .bak，实得 %d", baks)
	}
	// stray 的无引用分块应被顺带回收（以报告计数为准：块可能落在分层容器/去重池，
	// 路径不一定是 `容器/块名`，逐路径断言会误判）。
	if rep.ChunksDeleted == 0 {
		t.Fatalf("stray 的无引用分块应一并回收（chunk=%s）", chunk)
	}
	// 活文件必须完好可读。
	rc, oerr := sfs.OpenRead(ctx, keep)
	if oerr != nil {
		t.Fatalf("活文件必须仍可读: %v", oerr)
	}
	_ = rc.Close()
}

// TestReclaimStrayMetas_RefusesWhenIndexEmpty 索引为空（未就绪）⇒ 拒绝回收：
// 此时「不在索引」无法区分「残留」与「索引没扫到」，一律不能删。
func TestReclaimStrayMetas_RefusesWhenIndexEmpty(t *testing.T) {
	t.Parallel()
	sfs := newReclaimFS(t)
	ctx := context.Background()
	for _, rel := range []string{"i/a.bin", "i/b.bin"} {
		body := bytes.Repeat([]byte("idx-"+rel), 400)
		if err := sfs.WriteFile(ctx, syncpkg.LogicalKey{}, rel, bytes.NewReader(body),
			int64(len(body)), time.Now().Unix()); err != nil {
			t.Fatalf("WriteFile %s: %v", rel, err)
		}
	}
	makeStray(t, sfs, "i/a.bin")
	sfs.mu.Lock()
	sfs.index = map[string]*metaEntry{}
	sfs.mu.Unlock()
	if _, err := sfs.ReclaimStrayMetas(ctx, t.TempDir(), false); err == nil {
		t.Fatal("索引为空时必须拒绝回收")
	} else if !strings.Contains(err.Error(), "拒绝回收索引外 meta") {
		t.Fatalf("错误应说明索引不完整，实得: %v", err)
	}
}

// TestReclaimStrayMetas_DuplicateMetaDeletesMetaOnly 整文件 sha256 与活文件相同 ⇒ **冗余 meta**：
// 删 meta blob 是安全的（数据由索引内活文件承载），但**绝不删块**（块名由内容派生，可能正被使用）。
func TestReclaimStrayMetas_DuplicateMetaDeletesMetaOnly(t *testing.T) {
	t.Parallel()
	sfs := newReclaimFS(t)
	ctx := context.Background()
	body := bytes.Repeat([]byte("same-content-"), 400)
	const a, b = "dup/a.bin", "dup/b.bin"
	for _, rel := range []string{a, b} {
		if err := sfs.WriteFile(ctx, syncpkg.LogicalKey{}, rel, bytes.NewReader(body),
			int64(len(body)), time.Now().Unix()); err != nil {
			t.Fatalf("WriteFile %s: %v", rel, err)
		}
	}
	// b 是 a 的副本（同 sha256）；把 b 摘出索引 ⇒ 它成为「索引外 + 同 sha256」。
	makeStray(t, sfs, b)
	rep, err := sfs.ReclaimStrayMetas(ctx, t.TempDir(), false)
	if err != nil {
		t.Fatalf("reclaim: %v", err)
	}
	if rep.Candidates != 1 || rep.Reclaimed != 1 {
		t.Fatalf("冗余 meta 应被回收（candidates=%d reclaimed=%d skipped=%v）", rep.Candidates, rep.Reclaimed, rep.Skipped)
	}
	if rep.DuplicateMetas != 1 {
		t.Fatalf("应标记为冗余 meta（duplicate_metas=%d）", rep.DuplicateMetas)
	}
	if len(rep.Items) != 1 || !rep.Items[0].Duplicate {
		t.Fatalf("报告项应标记 duplicate，实得 %+v", rep.Items)
	}
	if rep.ChunksDeleted != 0 {
		t.Fatalf("冗余 meta **不得**删块（chunks_deleted=%d）", rep.ChunksDeleted)
	}
	// 活文件必须仍可完整读回（块一个都没动）。
	rc, oerr := sfs.OpenRead(ctx, a)
	if oerr != nil {
		t.Fatalf("活文件必须仍可读: %v", oerr)
	}
	back, rerr := io.ReadAll(rc)
	_ = rc.Close()
	if rerr != nil || !bytes.Equal(back, body) {
		t.Fatalf("活文件内容必须不变（err=%v）", rerr)
	}
}

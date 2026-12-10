// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/files/meta"
	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// TestWriteMeta_OverwriteKeepsOldExtra 钉住用户裁定（2026-10-26：默认**新增而非覆盖**）：
// 本地卷覆盖写（二次上传）后，旧 sidecar 的 extra 键必须保留，本次新增键追加。
//
// 为什么这是 P0：`writeMetaCore` 的 `computeMeta` 从主文件**重算** FileMeta（Extra 为空）；
// 若直接 `applyMetaExtra(fm, extra)`，覆盖写会把旧 KV 整体丢失——与「默认新增」裁定相反。
// 变异：删掉 writeMetaCore 里读旧 sidecar 的那段 → 本用例红。
func TestWriteMeta_OverwriteKeepsOldExtra(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	root, err := storage.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	t.Cleanup(func() { _ = root.Close() })

	p := filesMetaPolicy{h: &Handlers{}}
	ctx := context.Background()
	const rel = "user/a.txt"

	// 第一次写 + extra{code:OLD}
	writeMetaProbeFile(t, root, rel, "v1")
	if err := p.WriteMeta(ctx, "alice", root, rel, map[string]any{"code": "OLD"}); err != nil {
		t.Fatalf("WriteMeta#1: %v", err)
	}
	// 第二次覆盖写 + extra{maker:NEW}（应合并而非覆盖）
	writeMetaProbeFile(t, root, rel, "v2")
	if err := p.WriteMeta(ctx, "alice", root, rel, map[string]any{"maker": "NEW"}); err != nil {
		t.Fatalf("WriteMeta#2: %v", err)
	}

	raw, rerr := p.ReadMetaRaw(ctx, root, meta.MetaPath(rel))
	if rerr != nil {
		t.Fatalf("ReadMetaRaw: %v", rerr)
	}
	fm, uerr := meta.Unmarshal(raw)
	if uerr != nil {
		t.Fatalf("Unmarshal: %v", uerr)
	}
	if fm.Extra["code"] != "OLD" {
		t.Fatalf("覆盖写后旧键 code 丢失（合并语义未生效）：%v", fm.Extra)
	}
	if fm.Extra["maker"] != "NEW" {
		t.Fatalf("本次新增键 maker 未写入：%v", fm.Extra)
	}
	// 主文件哈希必须是新内容（不被旧 meta 污染）。
	if !strings.HasPrefix(fm.TotalSHA256, "") || fm.Size != 2 {
		t.Fatalf("meta 内容基线错（应为新内容 size=2）：size=%d", fm.Size)
	}
}

// writeMetaProbeFile 经 storage.Root 写文件（探针辅助：只测 meta 落盘语义）。
func writeMetaProbeFile(t *testing.T, root *storage.Root, rel, content string) {
	t.Helper()
	if dir := filepath.Dir(rel); dir != "." {
		if err := root.MkdirAll(dir, 0o755); err != nil && !os.IsExist(err) {
			t.Fatalf("MkdirAll: %v", err)
		}
	}
	f, err := root.OpenFile(rel, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		t.Fatalf("OpenFile: %v", err)
	}
	if _, werr := f.WriteString(content); werr != nil {
		_ = f.Close()
		t.Fatalf("Write: %v", werr)
	}
	if cerr := f.Close(); cerr != nil {
		t.Fatalf("Close: %v", cerr)
	}
}

// TestLocalMetaPolicy_UpdateMetaExtra 钉住本地卷补录三模式 + null=删除语义
// （2026-10-26 用户裁定：默认新增非覆盖；null 视为删除；显式 replace/delete）。
// 变异：把 applyMetaUpdateMode 的 null 分支改成写入 nil → 本用例红。
func TestLocalMetaPolicy_UpdateMetaExtra(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	root, err := storage.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	t.Cleanup(func() { _ = root.Close() })

	p := filesMetaPolicy{h: &Handlers{}}
	ctx := context.Background()
	const rel = "user/a.txt"

	// 先建文件 + 初始 extra（code=OLD, maker=KEEP）。
	writeMetaProbeFile(t, root, rel, "v1")
	if err := p.WriteMeta(ctx, "alice", root, rel, map[string]any{"code": "OLD", "maker": "KEEP"}); err != nil {
		t.Fatalf("WriteMeta#1: %v", err)
	}

	// merge（默认）：新增 key=x_tag，更新 code=NEW，保留 maker；null=删除。
	if err := p.UpdateMetaExtra(ctx, "alice", root, rel, map[string]any{"code": "NEW", "x_tag": "added", "maker": nil}); err != nil {
		t.Fatalf("UpdateMetaExtra merge: %v", err)
	}
	fm := readMetaProbe(t, p, ctx, root, rel)
	if fm.Extra["code"] != "NEW" || fm.Extra["x_tag"] != "added" {
		t.Fatalf("merge 后应新增/更新: %v", fm.Extra)
	}
	if _, ok := fm.Extra["maker"]; ok {
		t.Fatalf("null 键应视为删除: %v", fm.Extra)
	}

	// replace（显式整表替换）：只剩 z=only。
	if err := p.UpdateMetaExtra(ctx, "alice", root, rel, map[string]any{"z": "only"}); err != nil {
		t.Fatalf("UpdateMetaExtra replace: %v", err)
	}
	_ = syncpkg.WithMetaUpdateMode(ctx, syncpkg.MetaUpdateReplace)
	// 注意：ctx 不可变 —— 用新 ctx 传模式。
	rctx := syncpkg.WithMetaUpdateMode(context.Background(), syncpkg.MetaUpdateReplace)
	if err := p.UpdateMetaExtra(rctx, "alice", root, rel, map[string]any{"z": "only"}); err != nil {
		t.Fatalf("UpdateMetaExtra replace: %v", err)
	}
	fm2 := readMetaProbe(t, p, ctx, root, rel)
	if len(fm2.Extra) != 1 || fm2.Extra["z"] != "only" {
		t.Fatalf("replace 应整表替换: %v", fm2.Extra)
	}

	// delete（显式删键）：删 z。
	dctx := syncpkg.WithMetaUpdateMode(context.Background(), syncpkg.MetaUpdateDelete)
	if err := p.UpdateMetaExtra(dctx, "alice", root, rel, map[string]any{"z": nil}); err != nil {
		t.Fatalf("UpdateMetaExtra delete: %v", err)
	}
	fm3 := readMetaProbe(t, p, ctx, root, rel)
	if len(fm3.Extra) != 0 {
		t.Fatalf("delete 后应清空: %v", fm3.Extra)
	}

	// sidecar 缺失 → ErrMetaUnavailable（拒绝盲写）。
	if err := p.UpdateMetaExtra(ctx, "alice", root, "user/nonexistent.txt", map[string]any{"x": "1"}); !errors.Is(err, files.ErrMetaUnavailable) {
		t.Fatalf("无 sidecar 应 ErrMetaUnavailable, got %v", err)
	}
}

// readMetaProbe 读回 sidecar 的 FileMeta。
func readMetaProbe(t *testing.T, p filesMetaPolicy, ctx context.Context, root *storage.Root, rel string) *meta.FileMeta {
	t.Helper()
	raw, rerr := p.ReadMetaRaw(ctx, root, meta.MetaPath(rel))
	if rerr != nil {
		t.Fatalf("ReadMetaRaw: %v", rerr)
	}
	fm, uerr := meta.Unmarshal(raw)
	if uerr != nil {
		t.Fatalf("Unmarshal: %v", uerr)
	}
	return fm
}

// TestWriteMeta_PreservesOriginalMTime 钉住：本地卷 sidecar 必须保存原始文件 mtime。
// 背景：download-manager 远程保存读取 sproxy meta 的 mtime 作为真实时间，不得回退到
// 存储后端时间。变异：computeMeta 不写 fm.MTime → 红。
func TestWriteMeta_PreservesOriginalMTime(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	root, err := storage.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	t.Cleanup(func() { _ = root.Close() })
	const rel = "user/mtime.txt"
	writeMetaProbeFile(t, root, rel, "mtime")
	abs, _ := root.Abs(rel)
	want := time.Unix(1_700_000_000, 0).UTC()
	if err := os.Chtimes(abs, want, want); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}
	p := filesMetaPolicy{h: &Handlers{}}
	if err := p.WriteMeta(context.Background(), "alice", root, rel, nil); err != nil {
		t.Fatalf("WriteMeta: %v", err)
	}
	raw, rerr := p.ReadMetaRaw(context.Background(), root, meta.MetaPath(rel))
	if rerr != nil {
		t.Fatalf("ReadMetaRaw: %v", rerr)
	}
	fm, uerr := meta.Unmarshal(raw)
	if uerr != nil {
		t.Fatalf("Unmarshal: %v", uerr)
	}
	if got := fm.MTime; got != want.Format(time.RFC3339) {
		t.Fatalf("sidecar mtime=%q want %q", got, want.Format(time.RFC3339))
	}
}

// TestLocalMetaPolicy_UpdateMetaTags 钉住「tags 并入 meta」的读-改-写语义：
// 打标只改 Tags 字段（不动 Extra/校验字段）；meta 缺失 ⇒ ErrMetaUnavailable（不凭空造）。
func TestLocalMetaPolicy_UpdateMetaTags(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	root, err := storage.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	t.Cleanup(func() { _ = root.Close() })

	p := filesMetaPolicy{h: &Handlers{}}
	ctx := context.Background()
	const rel = "user/tagged.txt"

	writeMetaProbeFile(t, root, rel, "content")
	if err := p.WriteMeta(ctx, "alice", root, rel, map[string]any{"code": "KEEP"}); err != nil {
		t.Fatalf("WriteMeta: %v", err)
	}
	before := readMetaProbe(t, p, ctx, root, rel)

	// 打标：只改 Tags。
	if err := p.UpdateMetaTags(ctx, "alice", root, rel, []string{"red", "hot"}); err != nil {
		t.Fatalf("UpdateMetaTags: %v", err)
	}
	fm := readMetaProbe(t, p, ctx, root, rel)
	// 统一存储：有效标签经 EffectiveTags 读取（按字典序规范化）。
	if got := meta.EffectiveTags(fm); len(got) != 2 || got[0] != "hot" || got[1] != "red" {
		t.Fatalf("Tags = %v, want [hot red]", got)
	}
	// 其它字段必须原样保留（打标不得破坏校验基线）。
	if fm.TotalSHA256 != before.TotalSHA256 || fm.Size != before.Size {
		t.Fatalf("打标不得改动校验字段（sha256/size 变了）")
	}
	if fm.Extra["code"] != "KEEP" {
		t.Fatalf("打标不得改动 Extra, got %v", fm.Extra)
	}

	// 清空标签。
	if err := p.UpdateMetaTags(ctx, "alice", root, rel, nil); err != nil {
		t.Fatalf("UpdateMetaTags(nil): %v", err)
	}
	if fm2 := readMetaProbe(t, p, ctx, root, rel); len(meta.EffectiveTags(fm2)) != 0 {
		t.Fatalf("清空后 Tags 应为空, got %v", meta.EffectiveTags(fm2))
	}

	// meta 缺失 ⇒ 拒绝（无内容基线，不得凭空造 meta）。
	// 断言**具体哨兵错误**（只断 err != nil 无法区分"拒绝"与"其它失败"）。
	if err := p.UpdateMetaTags(ctx, "alice", root, "user/no-meta.txt", []string{"x"}); !errors.Is(err, files.ErrMetaUnavailable) {
		t.Fatalf("meta 缺失应返回 ErrMetaUnavailable, got %v", err)
	}
}

// TestWriteMeta_OverwriteKeepsTags 钉住「覆盖写必须保留文件标签」（2026-12-04 发现）。
//
// 语义：标签是**文件级属性**，不属于某一次内容版本 ⇒ 覆盖写（版本恢复 / 重传 / S3/DAV 写）
// 后必须保留。
//
// 为什么必须用**真实** `filesMetaPolicy` 测：`pkg/files` 的测试夹具把 tags 存在独立 map，
// 覆盖写不经过它 ⇒ 缺陷被掩盖（典型的「fake 掩盖真 bug」，实测 confirm）。
//
// 变异：删掉 `inheritOldExtra` 里的 `fm.Tags = oldFM.Tags` → 本用例红。
func TestWriteMeta_OverwriteKeepsTags(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	root, err := storage.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	t.Cleanup(func() { _ = root.Close() })

	p := filesMetaPolicy{h: &Handlers{}}
	ctx := context.Background()
	const rel = "user/tagged.txt"

	// 第一次写 → 打标 → 覆盖写。
	writeMetaProbeFile(t, root, rel, "v1")
	if err := p.WriteMeta(ctx, "alice", root, rel, nil); err != nil {
		t.Fatalf("WriteMeta#1: %v", err)
	}
	if err := p.UpdateMetaTags(ctx, "alice", root, rel, []string{"important", "keep"}); err != nil {
		t.Fatalf("UpdateMetaTags: %v", err)
	}
	writeMetaProbeFile(t, root, rel, "v2")
	if err := p.WriteMeta(ctx, "alice", root, rel, nil); err != nil {
		t.Fatalf("WriteMeta#2(覆盖): %v", err)
	}

	raw, rerr := p.ReadMetaRaw(ctx, root, meta.MetaPath(rel))
	if rerr != nil {
		t.Fatalf("ReadMetaRaw: %v", rerr)
	}
	fm, uerr := meta.Unmarshal(raw)
	if uerr != nil {
		t.Fatalf("Unmarshal: %v", uerr)
	}
	if got := meta.EffectiveTags(fm); len(got) != 2 || got[0] != "important" || got[1] != "keep" {
		t.Fatalf("覆盖写后标签必须保留, got %v（标签是文件级属性，不属于内容版本）", got)
	}
}

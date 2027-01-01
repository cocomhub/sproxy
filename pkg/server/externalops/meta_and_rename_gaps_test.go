// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package externalops

// meta_and_rename_gaps_test.go 补 externalops 的 meta 读写与改名/建父目录失败分支
// （此前 `ExternalMetaUpdate` 0%、`ExternalMetaInfo` 8%、`mapExternalRenameDirErr` 0%、
// `renameExternalChecked` 30%、`ensureExternalDirParent` 40%、`ChecksumAndSize` 42.9%）。

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"testing"

	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/files/meta"
	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// metaFS 在 memFS 上叠加 meta.Provider / MetaExtraUpdater / ChecksumProvider 能力，
// 各返回可控（用于覆盖 meta 读写与轻量 checksum 的全部成功/失败分支）。
type metaFS struct {
	*memFS
	fm      *meta.FileMeta
	fmErr   error
	updErr  error
	updated map[string]map[string]any
	ck      string
	ckSize  int64
	ckErr   error
}

func (m *metaFS) FileMeta(context.Context, string) (*meta.FileMeta, error) {
	if m.fmErr != nil {
		return nil, m.fmErr
	}
	return m.fm, nil
}

func (m *metaFS) UpdateMetaExtra(_ context.Context, rel string, extra map[string]any) error {
	if m.updErr != nil {
		return m.updErr
	}
	if m.updated == nil {
		m.updated = map[string]map[string]any{}
	}
	m.updated[rel] = extra
	return nil
}

func (m *metaFS) ChecksumAndSize(context.Context, string) (string, int64, error) {
	return m.ck, m.ckSize, m.ckErr
}

// renameErrFS 让 Rename 返回固定错误，其余操作走 memFS。
type renameErrFS struct {
	*memFS
	err error
}

func (r *renameErrFS) Rename(context.Context, string, string) error { return r.err }

// newExtOps 构造「一个外部卷 ext」的 Service（FS 与授权可分别控制）。
func newExtOps(t *testing.T, fsys syncpkg.FS, extFSOK bool) Service {
	t.Helper()
	vol := volume.Volume{Name: "ext", Type: "ops-ext"}
	set := registry.NewSet([]volume.Volume{vol}, nil,
		map[string]registry.ExternalBackend{"ext": fakeBackend{fs: fsys}}, nil, "ext")
	t.Cleanup(func() { _ = set.Close() })
	return New(Deps{
		VolSet:     func() *registry.Set { return set },
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
		ExternalFS: func(volName string) (syncpkg.FS, bool) { return fsys, extFSOK && volName == "ext" },
	})
}

// TestExternalMetaInfo_Paths：meta 读取的全部分支（缺失 / 无载体 / sidecar 缺失 / 真错误 / 命中）。
func TestExternalMetaInfo_Paths(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	// 未装配卷集 ⇒ (nil,false,nil)。
	if _, _, _, ok, err := (Service{}).ExternalMetaInfo(ctx, "alice", "ext", "a.txt"); ok || err != nil {
		t.Fatalf("零值服务应未命中: ok=%v err=%v", ok, err)
	}

	// 卷 FS 取不到 ⇒ 未命中。
	fs := &metaFS{memFS: newMemFS()}
	svcNoFS := newExtOps(t, fs, false)
	if _, _, _, ok, err := svcNoFS.ExternalMetaInfo(ctx, "alice", "ext", "a.txt"); ok || err != nil {
		t.Fatalf("无 FS 应未命中: ok=%v err=%v", ok, err)
	}

	// 授权失败（未知卷名 / 非授权 owner）。
	svc := newExtOps(t, fs, true)
	if _, _, _, ok, err := svc.ExternalMetaInfo(ctx, "alice", "ghost", "a.txt"); ok || err != nil {
		t.Fatalf("未知卷应未命中: ok=%v err=%v", ok, err)
	}

	// 非法路径 ⇒ ok=true + 400（调用方据 ok 判定「卷已处理」）。
	if _, _, _, ok, err := svc.ExternalMetaInfo(ctx, "alice", "ext", "../escape.txt"); !ok {
		t.Fatal("非法路径应 ok=true")
	} else if he, isHE := errors.AsType[*files.HTTPError](err); !isHE || he.Status != http.StatusBadRequest {
		t.Fatalf("非法路径应 400 HTTPError，got %v", err)
	}

	// 文件不存在 / 是目录 ⇒ 未命中。
	if _, _, _, ok, err := svc.ExternalMetaInfo(ctx, "alice", "ext", "missing.txt"); ok || err != nil {
		t.Fatalf("文件不存在应未命中: ok=%v err=%v", ok, err)
	}
	fs.put("alice/user/a.txt", "alpha")
	fs.dirs["alice/user/d"] = true
	if _, _, _, ok, err := svc.ExternalMetaInfo(ctx, "alice", "ext", "d"); ok || err != nil {
		t.Fatalf("目录应未命中: ok=%v err=%v", ok, err)
	}

	// 裸卷（无 meta.Provider）⇒ 空 map + ok=true（无 extra，不是错误）。
	plain := newExtOps(t, func() syncpkg.FS {
		m := newMemFS()
		m.put("alice/user/a.txt", "alpha")
		return m
	}(), true)
	extra, mtime, ctime, ok, err := plain.ExternalMetaInfo(ctx, "alice", "ext", "a.txt")
	if !ok || err != nil || extra == nil || len(extra) != 0 || mtime != "" || ctime != "" {
		t.Fatalf("裸卷应空 extra + ok: extra=%v ok=%v err=%v", extra, ok, err)
	}

	// sidecar 缺失（FileMeta 报 os.ErrNotExist）⇒ 空 map + ok=true。
	fsMissing := &metaFS{memFS: newMemFS(), fmErr: os.ErrNotExist}
	fsMissing.put("alice/user/a.txt", "alpha")
	svcMissing := newExtOps(t, fsMissing, true)
	extra, _, _, ok, err = svcMissing.ExternalMetaInfo(ctx, "alice", "ext", "a.txt")
	if !ok || err != nil || len(extra) != 0 {
		t.Fatalf("sidecar 缺失应空 map + ok: extra=%v ok=%v err=%v", extra, ok, err)
	}

	// FileMeta 真错误 ⇒ fail-closed 上抛，ok=true。
	fsErr := &metaFS{memFS: newMemFS(), fmErr: errors.New("meta 读损坏")}
	fsErr.put("alice/user/a.txt", "alpha")
	svcErr := newExtOps(t, fsErr, true)
	if _, _, _, hit, herr := svcErr.ExternalMetaInfo(ctx, "alice", "ext", "a.txt"); !hit || herr == nil {
		t.Fatalf("FileMeta 失败应 ok=true + err，got ok=%v err=%v", hit, herr)
	}

	// 命中：返回 extra 的**副本** + mtime/ctime（改返回值不影响源 meta）。
	src := map[string]any{"k": "v"}
	fs.fm = &meta.FileMeta{Extra: src, MTime: "2026-01-01T00:00:00Z", CTime: "2025-12-31T00:00:00Z"}
	extra, mtime, ctime, ok, err = svc.ExternalMetaInfo(ctx, "alice", "ext", "a.txt")
	if !ok || err != nil || extra["k"] != "v" || mtime != "2026-01-01T00:00:00Z" || ctime != "2025-12-31T00:00:00Z" {
		t.Fatalf("命中结果不符: extra=%v mtime=%q ctime=%q ok=%v err=%v", extra, mtime, ctime, ok, err)
	}
	extra["k"] = "mutated"
	if src["k"] != "v" {
		t.Fatal("返回的 extra 必须是副本（不得改源 meta）")
	}
}

// TestExternalMetaUpdate_Paths：meta 写入的分支（缺失 / 无能力 / sidecar 缺失 / 真错误 / 成功）。
func TestExternalMetaUpdate_Paths(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	if ok, err := (Service{}).ExternalMetaUpdate(ctx, "alice", "ext", "a.txt", map[string]any{"k": "v"}); ok || err != nil {
		t.Fatalf("零值服务应未命中: ok=%v err=%v", ok, err)
	}

	fs := &metaFS{memFS: newMemFS()}
	svcNoFS := newExtOps(t, fs, false)
	if ok, err := svcNoFS.ExternalMetaUpdate(ctx, "alice", "ext", "a.txt", nil); ok || err != nil {
		t.Fatalf("无 FS 应未命中: ok=%v err=%v", ok, err)
	}

	svc := newExtOps(t, fs, true)
	if ok, err := svc.ExternalMetaUpdate(ctx, "alice", "ghost", "a.txt", nil); ok || err != nil {
		t.Fatalf("未知卷应未命中: ok=%v err=%v", ok, err)
	}
	// 非法路径 ⇒ ok=true + 400。
	if ok, err := svc.ExternalMetaUpdate(ctx, "alice", "ext", "../x", nil); !ok {
		t.Fatal("非法路径应 ok=true")
	} else if he, isHE := errors.AsType[*files.HTTPError](err); !isHE || he.Status != http.StatusBadRequest {
		t.Fatalf("非法路径应 400 HTTPError，got %v", err)
	}
	// 文件不存在 / 是目录 ⇒ 未命中。
	if ok, err := svc.ExternalMetaUpdate(ctx, "alice", "ext", "missing.txt", nil); ok || err != nil {
		t.Fatalf("文件不存在应未命中: ok=%v err=%v", ok, err)
	}
	fs.put("alice/user/a.txt", "alpha")
	fs.dirs["alice/user/d"] = true
	if ok, err := svc.ExternalMetaUpdate(ctx, "alice", "ext", "d", nil); ok || err != nil {
		t.Fatalf("目录应未命中: ok=%v err=%v", ok, err)
	}

	// 裸卷（无 MetaExtraUpdater）⇒ ok=true + ErrMetaUnavailable（fail-closed 不假成功）。
	plain := newExtOps(t, fs.memFS, true)
	if ok, err := plain.ExternalMetaUpdate(ctx, "alice", "ext", "a.txt", map[string]any{"k": "v"}); !ok || !errors.Is(err, files.ErrMetaUnavailable) {
		t.Fatalf("无能力应 ok=true + ErrMetaUnavailable，got ok=%v err=%v", ok, err)
	}

	// sidecar 缺失（os.ErrNotExist）⇒ 归一成 ErrMetaUnavailable（而不是 500）。
	fs.updErr = os.ErrNotExist
	if ok, err := svc.ExternalMetaUpdate(ctx, "alice", "ext", "a.txt", map[string]any{"k": "v"}); !ok || !errors.Is(err, files.ErrMetaUnavailable) {
		t.Fatalf("sidecar 缺失应 ErrMetaUnavailable，got ok=%v err=%v", ok, err)
	}

	// 其它更新错误 ⇒ ok=true + 包装错误（含「外部卷 meta 更新失败」）。
	fs.updErr = errors.New("写 sidecar 失败")
	if ok, err := svc.ExternalMetaUpdate(ctx, "alice", "ext", "a.txt", map[string]any{"k": "v"}); !ok || err == nil {
		t.Fatalf("更新失败应 ok=true + err，got ok=%v err=%v", ok, err)
	} else if !contains(err.Error(), "外部卷 meta 更新失败") {
		t.Fatalf("错误应被包装，got %q", err.Error())
	}

	// 成功：extra 透传给 UpdateMetaExtra（合并语义由实现方定义）。
	fs.updErr = nil
	extra := map[string]any{"author": "alice"}
	if ok, err := svc.ExternalMetaUpdate(ctx, "alice", "ext", "a.txt", extra); !ok || err != nil {
		t.Fatalf("成功路径: ok=%v err=%v", ok, err)
	}
	if got := fs.updated["alice/user/a.txt"]; got["author"] != "alice" {
		t.Fatalf("extra 应透传给 UpdateMetaExtra，got %v", got)
	}
}

// contains 是 strings.Contains 的短别名（避免本文件再加 import）。
func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

// TestMapExternalRenameDirErr：目录改名的三类错误映射（封印 409 / 不支持 501 / 其它 500）。
func TestMapExternalRenameDirErr(t *testing.T) {
	t.Parallel()
	o := Service{}
	ctx := t.Context()
	cases := []struct {
		name string
		err  error
		want int
	}{
		{"封印", storage.ErrSealed, http.StatusConflict},
		{"不支持", syncpkg.ErrUnsupported, http.StatusNotImplemented},
		{"其它", errors.New("boom"), http.StatusInternalServerError},
	}
	for _, c := range cases {
		he := o.mapExternalRenameDirErr(ctx, "ext", "a", "b", c.err)
		if he.Status != c.want {
			t.Fatalf("%s：状态码 = %d, want %d", c.name, he.Status, c.want)
		}
	}
}

// TestRenameExternalChecked_Branches：成功 / 封印 409 / 不支持回退「拷贝+删源」/ 拷贝失败 500 / 其它 500。
func TestRenameExternalChecked_Branches(t *testing.T) {
	t.Parallel()
	o := Service{}
	ctx := t.Context()

	// 成功。
	m := newMemFS()
	m.put("alice/user/a.txt", "alpha")
	if ok, err := renameExternalChecked(ctx, o, m, "ext", "a.txt", "b.txt", "alice/user/a.txt", "alice/user/b.txt"); !ok || err != nil {
		t.Fatalf("改名成功路径: ok=%v err=%v", ok, err)
	}
	if !m.has("alice/user/b.txt") || m.has("alice/user/a.txt") {
		t.Fatal("成功改名后目标应存在、源应删除")
	}

	// 封印 ⇒ 409。
	sealed := &renameErrFS{memFS: newMemFS(), err: storage.ErrSealed}
	if ok, err := renameExternalChecked(ctx, o, sealed, "ext", "a", "b", "k1", "k2"); !ok {
		t.Fatal("封印应 ok=true")
	} else if he, isHE := errors.AsType[*files.HTTPError](err); !isHE || he.Status != http.StatusConflict {
		t.Fatalf("封印应 409 HTTPError，got %v", err)
	}

	// 其它错误 ⇒ 500。
	other := &renameErrFS{memFS: newMemFS(), err: errors.New("io 失败")}
	if ok, err := renameExternalChecked(ctx, o, other, "ext", "a", "b", "k1", "k2"); !ok {
		t.Fatal("其它错误应 ok=true")
	} else if he, isHE := errors.AsType[*files.HTTPError](err); !isHE || he.Status != http.StatusInternalServerError {
		t.Fatalf("其它错误应 500 HTTPError，got %v", err)
	}

	// 不支持原地改名 ⇒ 回退「拷贝+删源」成功。
	unsup := &renameErrFS{memFS: newMemFS(), err: syncpkg.ErrUnsupported}
	unsup.put("alice/user/a.txt", "alpha")
	if ok, err := renameExternalChecked(ctx, o, unsup, "ext", "a.txt", "b.txt", "alice/user/a.txt", "alice/user/b.txt"); !ok || err != nil {
		t.Fatalf("不支持应回退拷贝+删源: ok=%v err=%v", ok, err)
	}
	if !unsup.has("alice/user/b.txt") || unsup.has("alice/user/a.txt") {
		t.Fatal("回退路径后目标应存在、源应删除")
	}

	// 不支持 + 写失败 ⇒ 500（不静默成功，源保留）。
	unsupFail := &renameErrFS{memFS: newMemFS(), err: syncpkg.ErrUnsupported}
	unsupFail.put("alice/user/a.txt", "alpha")
	unsupFail.fail = errors.New("写失败")
	if ok, err := renameExternalChecked(ctx, o, unsupFail, "ext", "a.txt", "b.txt", "alice/user/a.txt", "alice/user/b.txt"); !ok {
		t.Fatal("回退失败应 ok=true")
	} else if he, isHE := errors.AsType[*files.HTTPError](err); !isHE || he.Status != http.StatusInternalServerError {
		t.Fatalf("回退失败应 500 HTTPError，got %v", err)
	}
	if !unsupFail.has("alice/user/a.txt") {
		t.Fatal("回退失败不得删除源文件（fail-safe）")
	}
}

// TestEnsureExternalDirParent_ConflictAndMakeDirError：父路径被同名文件占用 ⇒ 409；
// 建目录失败 ⇒ 返回该错误（firstErr）。
func TestEnsureExternalDirParent_ConflictAndMakeDirError(t *testing.T) {
	t.Parallel()
	o := Service{}
	ctx := t.Context()

	// 父路径已有同名文件 ⇒ 409 conflict（不得静默覆盖/视为已存在目录）。
	m := newMemFS()
	m.put("alice/user/a", "not-a-dir")
	err := o.ensureExternalDirParent(ctx, m, "alice/user/a/b.txt")
	he, isHE := errors.AsType[*files.HTTPError](err)
	if !isHE || he.Status != http.StatusConflict {
		t.Fatalf("父路径被文件占用应 409，got %v", err)
	}

	// 父目录已存在 ⇒ nil。
	m.dirs["alice/user/exists"] = true
	if err := o.ensureExternalDirParent(ctx, m, "alice/user/exists/b.txt"); err != nil {
		t.Fatalf("父目录已存在应 nil，got %v", err)
	}

	// MakeDir 失败 ⇒ 返回首个错误（不放行）。
	mkErr := errors.New("mk 失败")
	failFS := &mkdirErrFS{memFS: newMemFS(), err: mkErr}
	if err := o.ensureExternalDirParent(ctx, failFS, "alice/user/x/b.txt"); !errors.Is(err, mkErr) {
		t.Fatalf("建目录失败应返回该错误，got %v", err)
	}
}

// mkdirErrFS 让 MakeDir 返回固定错误，其余操作走 memFS。
type mkdirErrFS struct {
	*memFS
	err error
}

func (m *mkdirErrFS) MakeDir(context.Context, string) error { return m.err }

// TestChecksumAndSize_Paths：轻量能力优先；不可用/失败/空 ⇒ 回落完整 FileMeta；都无 ⇒ ("",0)。
func TestChecksumAndSize_Paths(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	// 轻量能力命中。
	fs := &metaFS{memFS: newMemFS(), ck: "sha-ck", ckSize: 42}
	if ck, sz := ChecksumAndSize(ctx, fs, "k"); ck != "sha-ck" || sz != 42 {
		t.Fatalf("轻量能力应优先: %q %d", ck, sz)
	}
	// 轻量能力返回错误 ⇒ 回落完整 FileMeta。
	fs.ckErr = errors.New("轻量读失败")
	fs.fm = &meta.FileMeta{TotalSHA256: "sha-fm", Size: 77}
	if ck, sz := ChecksumAndSize(ctx, fs, "k"); ck != "sha-fm" || sz != 77 {
		t.Fatalf("轻量失败应回落 FileMeta: %q %d", ck, sz)
	}
	// 轻量能力返回空串 ⇒ 回落完整 FileMeta。
	fs.ckErr = nil
	fs.ck = ""
	if ck, _ := ChecksumAndSize(ctx, fs, "k"); ck != "sha-fm" {
		t.Fatalf("轻量空串应回落 FileMeta，got %q", ck)
	}
	// 两者都不可用（裸 memFS）⇒ ("",0)。
	if ck, sz := ChecksumAndSize(ctx, newMemFS(), "k"); ck != "" || sz != 0 {
		t.Fatalf("无能力应 (\"\",0)，got %q %d", ck, sz)
	}
}

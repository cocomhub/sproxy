// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package externalops

// ops_meta_test.go 补 `ExternalMetaInfo` / `ExternalMetaUpdate`（此前 8% / 0%）与
// 目录重命名错误映射 / 父目录冲突（`mapExternalRenameDirErr` 0%、`ensureExternalDirParent` 40%）。
//
// 三处的契约要点：
//   - `ExternalMetaInfo`：不存在/未授权/非法路径/无 meta 载体/有 sidecar/**sidecar 缺失**
//     六种结果必须可区分（fail-closed 与「无 extra」不可混淆）；
//   - `ExternalMetaUpdate`：**无能力** 与 **sidecar 缺失** 都收敛到 `ErrMetaUnavailable`（503），
//     真错误才如实包装；
//   - 目录重命名错误映射：封印 409 / 不支持 501 / 其它 500。

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/files/meta"
	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// metaFS 在 memFS 之上实现 meta.Provider（可配 FileMeta 返回）与 MetaExtraUpdater。
type metaFS struct {
	*memFS
	fm       *meta.FileMeta
	fmErr    error
	updErr   error
	updCalls int
	updKey   string
}

func (m *metaFS) FileMeta(context.Context, string) (*meta.FileMeta, error) {
	if m.fmErr != nil {
		return nil, m.fmErr
	}
	if m.fm != nil {
		return m.fm, nil
	}
	return &meta.FileMeta{}, nil
}

func (m *metaFS) UpdateMetaExtra(_ context.Context, rel string, _ map[string]any) error {
	m.updCalls++
	m.updKey = rel
	return m.updErr
}

// metaFixture 组装一个外部卷 fixture，但把外部 FS 换成 metaFS（带 meta.Provider 能力）。
func metaFixture(t *testing.T, mf *metaFS) (Service, *metaFS) {
	t.Helper()
	f := newFixture(t)
	// 直接替换 Deps.ExternalFS（构造时注入，运行期不可变）。
	svc := New(Deps{
		VolSet:           func() *registry.Set { return f.volSet },
		Logger:           slog.New(slog.NewTextHandler(io.Discard, nil)),
		ExternalFS:       func(volName string) (syncpkg.FS, bool) { return mf, volName == "ext" },
		InvalidateObject: func(string, string) {},
		InvalidatePath:   func(string, string) {},
	})
	return svc, mf
}

// TestExternalMetaInfo_Paths 锁定 ExternalMetaInfo 的六种结果。
func TestExternalMetaInfo_Paths(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// ① 未装配卷集合 ⇒ (nil,"","",false,nil)。
	if extra, mt, ct, ok, err := (Service{}).ExternalMetaInfo(ctx, "alice", "ext", "a.txt"); ok || err != nil || extra != nil || mt != "" || ct != "" {
		t.Fatalf("未装配应返回零值，got %v %q %q %v %v", extra, mt, ct, ok, err)
	}

	// ② 未知卷（externalFS 失败）⇒ 未命中。
	f := newFixture(t)
	if _, _, _, ok, err := f.svc.ExternalMetaInfo(ctx, "alice", "nope", "a.txt"); ok || err != nil {
		t.Fatalf("未知卷应未命中，got ok=%v err=%v", ok, err)
	}

	// ③ 非法路径（VolumeKey 失败）⇒ 400 + ok=true（调用方区分「不存在」与「路径错」）。
	if _, _, _, ok, err := f.svc.ExternalMetaInfo(ctx, "alice", "ext", "../../escape"); !ok || err == nil {
		t.Fatalf("非法路径应 ok=true 且带 400，got ok=%v err=%v", ok, err)
	} else if he, isHE := err.(*files.HTTPError); !isHE || he.Status != http.StatusBadRequest {
		t.Fatalf("非法路径应 400 HTTPError，got %T %v", err, err)
	}

	// ④ 文件不存在 ⇒ 未命中。
	if _, _, _, ok, err := f.svc.ExternalMetaInfo(ctx, "alice", "ext", "missing.txt"); ok || err != nil {
		t.Fatalf("不存在应未命中，got ok=%v err=%v", ok, err)
	}

	// ⑤ 目录路径 ⇒ 未命中（meta 只针对文件）。
	if _, _, _, ok, err := f.svc.ExternalMetaInfo(ctx, "alice", "ext", "dir"); ok || err != nil {
		t.Fatalf("目录应未命中，got ok=%v err=%v", ok, err)
	}
}

// TestExternalMetaInfo_NoProviderAndWithSidecar 锁定「无 meta 载体」与「有 sidecar」两条正向分支。
func TestExternalMetaInfo_NoProviderAndWithSidecar(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// 无 meta 载体（裸 memFS）⇒ 空 extra + ok=true（读侧零校验语义）。
	f := newFixture(t)
	f.fs.put("alice/user/a.txt", "x")
	extra, mt, ct, ok, err := f.svc.ExternalMetaInfo(ctx, "alice", "ext", "a.txt")
	if err != nil || !ok || len(extra) != 0 || mt != "" || ct != "" {
		t.Fatalf("裸卷应返回空 extra + ok，got %v %q %q %v %v", extra, mt, ct, ok, err)
	}

	// 有 sidecar ⇒ extra 深拷贝 + mtime/ctime 透传。
	mf := &metaFS{memFS: newMemFS(), fm: &meta.FileMeta{
		Extra: map[string]any{"code": "EXAMPLE-001"}, MTime: "2026-01-01T00:00:00Z", CTime: "2026-01-02T00:00:00Z",
	}}
	mf.put("alice/user/a.txt", "x")
	svc, _ := metaFixture(t, mf)
	extra, mt, ct, ok, err = svc.ExternalMetaInfo(ctx, "alice", "ext", "a.txt")
	if err != nil || !ok || extra["code"] != "EXAMPLE-001" || mt != "2026-01-01T00:00:00Z" || ct != "2026-01-02T00:00:00Z" {
		t.Fatalf("带 sidecar 应回 extra+mtime+ctime，got %v %q %q %v %v", extra, mt, ct, ok, err)
	}
	// 返回的是**副本**：改动它不得回写到 FileMeta.Extra。
	extra["code"] = "mutated"
	if mf.fm.Extra["code"] != "EXAMPLE-001" {
		t.Fatal("ExternalMetaInfo 必须返回 extra 副本（不得把内部 map 暴露给调用方）")
	}
}

// TestExternalMetaInfo_SidecarMissingVsError 锁定 sidecar 缺失（预期降级）与读取失败（fail-closed）的分界。
func TestExternalMetaInfo_SidecarMissingVsError(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// sidecar 缺失（os.ErrNotExist）⇒ 空 extra + ok=true（不是错误）。
	m1 := &metaFS{memFS: newMemFS(), fmErr: errNotExist}
	m1.put("alice/user/a.txt", "x")
	svc, _ := metaFixture(t, m1)
	if extra, _, _, ok, err := svc.ExternalMetaInfo(ctx, "alice", "ext", "a.txt"); err != nil || !ok || len(extra) != 0 {
		t.Fatalf("sidecar 缺失应返回空 extra + ok，got %v %v %v", extra, ok, err)
	}

	// 其它读取错误 ⇒ fail-closed（ok=true 但带 err）。
	m2 := &metaFS{memFS: newMemFS(), fmErr: errors.New("decode boom")}
	m2.put("alice/user/a.txt", "x")
	svc2, _ := metaFixture(t, m2)
	if _, _, _, ok, err := svc2.ExternalMetaInfo(ctx, "alice", "ext", "a.txt"); !ok || err == nil {
		t.Fatalf("sidecar 读取失败必须 fail-closed，got ok=%v err=%v", ok, err)
	}
}

// TestExternalMetaUpdate_Paths 锁定 ExternalMetaUpdate 的六条分支。
func TestExternalMetaUpdate_Paths(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	extra := map[string]any{"code": "EXAMPLE-001"}

	// ① 未装配卷集合 / 未知卷 ⇒ (false, nil)。
	if ok, err := (Service{}).ExternalMetaUpdate(ctx, "alice", "ext", "a.txt", extra); ok || err != nil {
		t.Fatalf("未装配应 (false,nil)，got %v %v", ok, err)
	}
	f := newFixture(t)
	if ok, err := f.svc.ExternalMetaUpdate(ctx, "alice", "nope", "a.txt", extra); ok || err != nil {
		t.Fatalf("未知卷应 (false,nil)，got %v %v", ok, err)
	}
	// ② 非法路径 ⇒ (true, 400)。
	if ok, err := f.svc.ExternalMetaUpdate(ctx, "alice", "ext", "../../escape", extra); !ok || err == nil {
		t.Fatalf("非法路径应 (true, 400)，got %v %v", ok, err)
	} else if he, isHE := err.(*files.HTTPError); !isHE || he.Status != http.StatusBadRequest {
		t.Fatalf("非法路径应 400 HTTPError，got %T %v", err, err)
	}
	// ③ 文件不存在 ⇒ (false, nil)。
	if ok, err := f.svc.ExternalMetaUpdate(ctx, "alice", "ext", "missing.txt", extra); ok || err != nil {
		t.Fatalf("不存在应 (false,nil)，got %v %v", ok, err)
	}
	// ④ 卷无该能力（裸 memFS）⇒ (true, ErrMetaUnavailable)（fail-closed，不假成功）。
	f.fs.put("alice/user/a.txt", "x")
	if ok, err := f.svc.ExternalMetaUpdate(ctx, "alice", "ext", "a.txt", extra); !ok || !errors.Is(err, files.ErrMetaUnavailable) {
		t.Fatalf("无能力应 ErrMetaUnavailable，got %v %v", ok, err)
	}
}

// TestExternalMetaUpdate_UpdaterBranches 锁定有 MetaExtraUpdater 能力时的三态：
// 成功 / sidecar 缺失（收敛成 ErrMetaUnavailable）/ 真错误（如实包装）。
func TestExternalMetaUpdate_UpdaterBranches(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	extra := map[string]any{"code": "EXAMPLE-001"}

	mf := &metaFS{memFS: newMemFS()}
	mf.put("alice/user/a.txt", "x")
	svc, _ := metaFixture(t, mf)
	if ok, err := svc.ExternalMetaUpdate(ctx, "alice", "ext", "a.txt", extra); !ok || err != nil {
		t.Fatalf("能力存在且成功应 (true,nil)，got %v %v", ok, err)
	}
	if mf.updCalls != 1 || mf.updKey != "alice/user/a.txt" {
		t.Fatalf("更新必须带卷内键（含 owner 前缀），got calls=%d key=%q", mf.updCalls, mf.updKey)
	}

	// sidecar 缺失（ErrNotExist）⇒ 收敛成 ErrMetaUnavailable（503），不是 500。
	mf2 := &metaFS{memFS: newMemFS(), updErr: errNotExist}
	mf2.put("alice/user/a.txt", "x")
	svc2, _ := metaFixture(t, mf2)
	if ok, err := svc2.ExternalMetaUpdate(ctx, "alice", "ext", "a.txt", extra); !ok || !errors.Is(err, files.ErrMetaUnavailable) {
		t.Fatalf("sidecar 缺失应收敛 ErrMetaUnavailable，got %v %v", ok, err)
	}

	// 真错误 ⇒ 如实包装（调用方按 500 处理）。
	mf3 := &metaFS{memFS: newMemFS(), updErr: errors.New("write boom")}
	mf3.put("alice/user/a.txt", "x")
	svc3, _ := metaFixture(t, mf3)
	ok, err := svc3.ExternalMetaUpdate(ctx, "alice", "ext", "a.txt", extra)
	if !ok || err == nil || !strings.Contains(err.Error(), "write boom") {
		t.Fatalf("真错误应如实包装，got %v %v", ok, err)
	}
}

// TestMapExternalRenameDirErr 锁定目录重命名错误映射三分支（此前 0 覆盖）。
func TestMapExternalRenameDirErr(t *testing.T) {
	t.Parallel()
	svc := New(Deps{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	ctx := context.Background()

	cases := []struct {
		name string
		err  error
		want int
	}{
		{"sealed", storage.ErrSealed, http.StatusConflict},
		{"unsupported", syncpkg.ErrUnsupported, http.StatusNotImplemented},
		{"other", errors.New("boom"), http.StatusInternalServerError},
	}
	for _, tc := range cases {
		he := svc.mapExternalRenameDirErr(ctx, "ext", "a", "b", tc.err)
		if he == nil || he.Status != tc.want {
			t.Errorf("%s：status = %v，want %d", tc.name, he, tc.want)
		}
	}
}

// TestEnsureExternalDirParent_Conflict 锁定父目录被**同名文件**占用 ⇒ 409（此前 40% 覆盖）。
func TestEnsureExternalDirParent_Conflict(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fs := newMemFS()
	fs.put("alice/user/blocked", "file-not-dir")
	svc := New(Deps{})
	err := svc.ensureExternalDirParent(ctx, fs, "alice/user/blocked/sub/f.bin")
	if err == nil {
		t.Fatal("父路径被同名文件占用必须报错（不能静默建目录失败）")
	}
	if he, ok := err.(*files.HTTPError); !ok || he.Status != http.StatusConflict {
		t.Fatalf("应 409 HTTPError，got %T %v", err, err)
	}
	// 正常路径：父目录不存在 ⇒ 自动建好并返回 nil。
	if derr := svc.ensureExternalDirParent(ctx, fs, "alice/user/newdir/sub/f.bin"); derr != nil {
		t.Fatalf("正常父目录应自动创建: %v", derr)
	}
}

// errRenameFS 让 Rename 返回指定错误（并记录 CopyThenDelete 路径是否被走）。
type errRenameFS struct {
	*memFS
	renameErr error
}

func (f *errRenameFS) Rename(context.Context, string, string) error { return f.renameErr }

// TestRenameExternalChecked_MapsErrors 锁定 renameExternalChecked 的四条分支：
// 成功 / 封印 409 / **不支持 ⇒ 拷贝+删源** / 其它 500。
func TestRenameExternalChecked_MapsErrors(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc := New(Deps{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})

	okFS := newMemFS()
	okFS.put("src", "payload")
	if ok, err := renameExternalChecked(ctx, svc, okFS, "ext", "a", "b", "src", "dst"); !ok || err != nil {
		t.Fatalf("Rename 成功应 (true,nil)，got %v %v", ok, err)
	}

	sealed := &errRenameFS{memFS: newMemFS(), renameErr: storage.ErrSealed}
	if ok, err := renameExternalChecked(ctx, svc, sealed, "ext", "a", "b", "src", "dst"); !ok {
		t.Fatalf("封印错误应仍返回 ok（已定位到具体原因），got %v", ok)
	} else if he, isHE := err.(*files.HTTPError); !isHE || he.Status != http.StatusConflict {
		t.Fatalf("封印应 409 HTTPError，got %T %v", err, err)
	}

	// ErrUnsupported ⇒ 走 CopyThenDelete（读源 → 写目标 → 删源）并成功。
	unsup := &errRenameFS{memFS: newMemFS(), renameErr: syncpkg.ErrUnsupported}
	unsup.put("src", "payload")
	if ok, err := renameExternalChecked(ctx, svc, unsup, "ext", "a", "b", "src", "dst"); !ok || err != nil {
		t.Fatalf("不支持原地改名应走拷贝+删源并成功，got %v %v", ok, err)
	}
	if !unsup.has("dst") || unsup.has("src") {
		t.Fatal("拷贝+删源后应目标存在、源消失")
	}

	// ErrUnsupported 且拷贝失败 ⇒ 500（如实失败）。
	unsupFail := &errRenameFS{memFS: newMemFS(), renameErr: syncpkg.ErrUnsupported}
	if ok, err := renameExternalChecked(ctx, svc, unsupFail, "ext", "a", "b", "missing-src", "dst"); !ok {
		t.Fatal("拷贝失败时也应返回 ok=true（带 500 错误）")
	} else if he, isHE := err.(*files.HTTPError); !isHE || he.Status != http.StatusInternalServerError {
		t.Fatalf("拷贝失败应 500 HTTPError，got %T %v", err, err)
	}

	// 其它错误 ⇒ 500。
	other := &errRenameFS{memFS: newMemFS(), renameErr: errors.New("io boom")}
	if ok, err := renameExternalChecked(ctx, svc, other, "ext", "a", "b", "src", "dst"); !ok {
		t.Fatal("其它错误也应 ok=true")
	} else if he, isHE := err.(*files.HTTPError); !isHE || he.Status != http.StatusInternalServerError {
		t.Fatalf("其它错误应 500 HTTPError，got %T %v", err, err)
	}
}

// viewFS 在 metaFS 之上实现**轻量** ChecksumProvider（记录被调用）。
type viewFS struct {
	*metaFS
	cs       string
	size     int64
	csErr    error
	csCalled int
}

func (v *viewFS) ChecksumAndSize(context.Context, string) (string, int64, error) {
	v.csCalled++
	return v.cs, v.size, v.csErr
}

// TestChecksumAndSize_Routing 锁定「优先轻量 ChecksumProvider，不可用才回退 FileMeta」的路由。
func TestChecksumAndSize_Routing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// ① 轻量能力命中 ⇒ 不再走 FileMeta（冷结构）。
	v := &viewFS{metaFS: &metaFS{memFS: newMemFS(), fm: &meta.FileMeta{TotalSHA256: "from-meta", Size: 9}}, cs: "from-checksum", size: 7}
	if cs, sz := ChecksumAndSize(ctx, v, "k"); cs != "from-checksum" || sz != 7 || v.csCalled != 1 {
		t.Fatalf("应走轻量路径，got %q %d calls=%d", cs, sz, v.csCalled)
	}

	// ② 轻量能力报错/返回空 ⇒ 回落 FileMeta。
	v2 := &viewFS{metaFS: &metaFS{memFS: newMemFS(), fm: &meta.FileMeta{TotalSHA256: "from-meta", Size: 9}}, csErr: errors.New("boom")}
	if cs, sz := ChecksumAndSize(ctx, v2, "k"); cs != "from-meta" || sz != 9 {
		t.Fatalf("轻量失败应回落 FileMeta，got %q %d", cs, sz)
	}
	v3 := &viewFS{metaFS: &metaFS{memFS: newMemFS(), fm: &meta.FileMeta{TotalSHA256: "from-meta", Size: 9}}}
	if cs, _ := ChecksumAndSize(ctx, v3, "k"); cs != "from-meta" {
		t.Fatalf("轻量返回空串应回落 FileMeta，got %q", cs)
	}

	// ③ 两种能力都没有 ⇒ ("", 0)（调用方据此跳过校验判据）。
	if cs, sz := ChecksumAndSize(ctx, newMemFS(), "k"); cs != "" || sz != 0 {
		t.Fatalf("无能力应返回空，got %q %d", cs, sz)
	}
}

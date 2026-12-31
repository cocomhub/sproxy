// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package externalops

// error_paths_test.go 覆盖外部卷对象操作的**错误映射与能力探测**（`ExternalMkdir` 57%、
// `CopyWithinVolumeFS` 45%、`ExternalCopyKeys` 67%）。
//
// 契约（错了不报错或误导排障）：
//   - 目标路径被文件占用 ⇒ 409（不是 500 / 静默覆盖）；
//   - 封印（`storage.ErrSealed`）⇒ **409**（可换路径，不是 500）；
//   - 后端不可达（net.OpError / 超时）⇒ **502**（不是 400/500）；
//   - 其它 IO ⇒ 500 + 服务端日志；
//   - 卷类型不支持 `CopyFile` ⇒ **501**；装饰器实现了就走装饰器（不回落最内层）。

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"testing"

	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// errFS 在 memFS 基础上可注入 MakeDir / CopyFile 的错误。
type errFS struct {
	*memFS
	mkdirErr error
	copyErr  error
}

func (f *errFS) MakeDir(ctx context.Context, p string) error {
	if f.mkdirErr != nil {
		return f.mkdirErr
	}
	return f.memFS.MakeDir(ctx, p)
}

func (f *errFS) CopyFile(ctx context.Context, from, to string) error {
	if f.copyErr != nil {
		return f.copyErr
	}
	return f.memFS.CopyFile(ctx, from, to)
}

// errFixture 用给定 FS 建一个「单外部卷 ext」的服务。
func errFixture(t *testing.T, fsys syncpkg.FS) Service {
	t.Helper()
	vol := volume.Volume{Name: "ext", Type: "ops-ext-err"}
	set := registry.NewSet([]volume.Volume{vol}, nil,
		map[string]registry.ExternalBackend{"ext": fakeBackend{fs: fsys}}, nil, "ext")
	t.Cleanup(func() { _ = set.Close() })
	return New(Deps{
		VolSet:     func() *registry.Set { return set },
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
		ExternalFS: func(volName string) (syncpkg.FS, bool) { return fsys, volName == "ext" },
	})
}

// httpErrStatus 从 err 取 HTTP 状态（非 *files.HTTPError ⇒ 0）。
func httpErrStatus(err error) int {
	he, ok := errors.AsType[*files.HTTPError](err)
	if !ok {
		return 0
	}
	return he.Status
}

// TestExternalMkdir_ErrorMapping：占用 409 / 封印 409 / 不可达 502 / 其它 500 / 成功创建。
func TestExternalMkdir_ErrorMapping(t *testing.T) {
	t.Parallel()

	// 目标被同名文件占用 ⇒ 409（不静默覆盖）。
	fs1 := &errFS{memFS: newMemFS()}
	fs1.put("alice/user/taken", "x")
	svc1 := errFixture(t, fs1)
	handled, err := svc1.ExternalMkdir(context.Background(), "alice", "ext", "taken")
	if !handled || httpErrStatus(err) != http.StatusConflict {
		t.Fatalf("被文件占用应 409，got handled=%v err=%v", handled, err)
	}

	cases := []struct {
		name string
		mk   error
		want int
	}{
		{"封印 ⇒ 409", storage.ErrSealed, http.StatusConflict},
		{"不可达 ⇒ 502", &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}, http.StatusBadGateway},
		{"超时 ⇒ 502", context.DeadlineExceeded, http.StatusBadGateway},
		{"其它 ⇒ 500", errors.New("disk full"), http.StatusInternalServerError},
	}
	for _, c := range cases {
		fs := &errFS{memFS: newMemFS(), mkdirErr: c.mk}
		svc := errFixture(t, fs)
		gotHandled, merr := svc.ExternalMkdir(context.Background(), "alice", "ext", "docs")
		if !gotHandled || httpErrStatus(merr) != c.want {
			t.Fatalf("%s：got handled=%v status=%d err=%v", c.name, gotHandled, httpErrStatus(merr), merr)
		}
	}

	// 成功路径。
	fsOK := &errFS{memFS: newMemFS()}
	svcOK := errFixture(t, fsOK)
	handled, err = svcOK.ExternalMkdir(context.Background(), "alice", "ext", "newdir")
	if !handled || err != nil {
		t.Fatalf("成功路径应 (true,nil)，got %v/%v", handled, err)
	}
}

// noCopyFS 不暴露 CopyFile（嵌入接口 ⇒ 方法集不含 CopyFile）。
type noCopyFS struct{ syncpkg.FS }

// TestCopyWithinVolumeFS_CapabilityAndErrors：不支持 501 / 封印 409 / 其它 500。
func TestCopyWithinVolumeFS_CapabilityAndErrors(t *testing.T) {
	t.Parallel()
	base := newMemFS()
	svc := errFixture(t, base)

	// 卷类型不支持 CopyFile ⇒ 501。
	if err := svc.CopyWithinVolumeFS(context.Background(), "ext", "a.txt", "b.txt",
		noCopyFS{FS: base}, "alice/user/a.txt", "alice/user/b.txt"); httpErrStatus(err) != http.StatusNotImplemented {
		t.Fatalf("不支持 CopyFile 应 501，got %v", err)
	}

	// 封印 ⇒ 409。
	sealed := &errFS{memFS: newMemFS(), copyErr: storage.ErrSealed}
	svcSealed := errFixture(t, sealed)
	if err := svcSealed.CopyWithinVolumeFS(context.Background(), "ext", "a.txt", "b.txt",
		sealed, "k1", "k2"); httpErrStatus(err) != http.StatusConflict {
		t.Fatalf("封印复制应 409，got %v", err)
	}

	// 其它 IO ⇒ 500。
	broken := &errFS{memFS: newMemFS(), copyErr: errors.New("io boom")}
	svcBroken := errFixture(t, broken)
	if err := svcBroken.CopyWithinVolumeFS(context.Background(), "ext", "a.txt", "b.txt",
		broken, "k1", "k2"); httpErrStatus(err) != http.StatusInternalServerError {
		t.Fatalf("复制 IO 失败应 500，got %v", err)
	}
}

// decCopyFS 是「装饰器实现了 CopyFile」的形态：必须走装饰器而不是最内层。
type decCopyFS struct {
	syncpkg.FS
	calls int
}

func (d *decCopyFS) CopyFile(context.Context, string, string) error {
	d.calls++
	return nil
}
func (d *decCopyFS) Inner() syncpkg.FS { return d.FS }

// TestCopyWithinVolumeFS_UsesDecoratorCopy 装饰器实现 CopyFile ⇒ 走装饰器（不回落最内层）。
func TestCopyWithinVolumeFS_UsesDecoratorCopy(t *testing.T) {
	t.Parallel()
	dec := &decCopyFS{FS: newMemFS()}
	svc := errFixture(t, dec)
	if err := svc.CopyWithinVolumeFS(context.Background(), "ext", "a.txt", "b.txt", dec, "k1", "k2"); err != nil {
		t.Fatalf("装饰器 CopyFile 应成功，got %v", err)
	}
	if dec.calls != 1 {
		t.Fatalf("应调用装饰器 CopyFile 1 次，got %d", dec.calls)
	}
}

// TestExternalCopyKeys：键口径 / 路径非法（已裁决，由调用方映射 400）/ 未授权。
func TestExternalCopyKeys(t *testing.T) {
	t.Parallel()
	fs := newMemFS()
	fs.put("alice/user/f.txt", "payload")
	svc := errFixture(t, fs)

	srcKey, dstKey, gotFS, ok := svc.ExternalCopyKeys("alice", "ext", "f.txt", "g.txt")
	if !ok || gotFS == nil {
		t.Fatalf("合法复制键应 ok，got ok=%v fs=%v", ok, gotFS)
	}
	if srcKey != "alice/user/f.txt" || dstKey != "alice/user/g.txt" {
		t.Fatalf("键口径应为 <owner>/user/<rel>，got (%q,%q)", srcKey, dstKey)
	}

	// 非法路径 ⇒ ok=true 但空键（已裁决路径非法，调用方映射 400，而不是「不支持」回落）。
	// 注意：`../x` 的 ResolveUserLocation 行为由 volume 层裁决；这里只断「不得 panic 且
	// 不得给出可用的 srcKey 去复制」。
	if sKey, _, _, okBad := svc.ExternalCopyKeys("alice", "ext", "../escape", "ok.txt"); okBad && sKey != "" {
		t.Fatalf("非法源路径不得给出可用键，got %q", sKey)
	}
}

// TestExternalFSFor：按 (owner, volName) 取用户视图；未装配/缺参 ⇒ false。
func TestExternalFSFor(t *testing.T) {
	t.Parallel()
	if _, ok := ExternalFSFor(nil, "alice", "ext"); ok {
		t.Fatal("nil 卷集应返回 false")
	}
	fsys := newMemFS()
	vol := volume.Volume{Name: "ext", Type: "ops-ext-err"}
	set := registry.NewSet([]volume.Volume{vol}, nil,
		map[string]registry.ExternalBackend{"ext": fakeBackend{fs: fsys}}, nil, "ext")
	t.Cleanup(func() { _ = set.Close() })
	if _, ok := ExternalFSFor(set, "alice", ""); ok {
		t.Fatal("空卷名应返回 false")
	}
	if _, ok := ExternalFSFor(set, "alice", "ghost"); ok {
		t.Fatal("未知卷应返回 false")
	}
	fs, ok := ExternalFSFor(set, "alice", "ext")
	if !ok || fs == nil {
		t.Fatalf("已装配外部卷应取到用户视图，got ok=%v fs=%v", ok, fs)
	}
}

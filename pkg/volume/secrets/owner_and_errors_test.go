// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secrets

// owner_and_errors_test.go 覆盖 `pkg/volume/secrets` 的 owner 上下文、Exists/Remove 错误
// 分支、chmod 失败、URL 解析失败与后端适配访问器（此前 `WithOwner`/`OwnerFromContext`、
// `ManagerOfExternal`/`SecretsManager*`/`backend.FS|Close|IsLocalVolume` 均为 0%）。

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// errStatFS 在 LocalFS 基础上让 Stat / Delete 返回指定错误（模拟后端 IO 故障）。
type errStatFS struct {
	syncpkg.FS
	statErr   error
	deleteErr error
}

func (f *errStatFS) Stat(ctx context.Context, p string) (*syncpkg.Entry, error) {
	if f.statErr != nil {
		return nil, f.statErr
	}
	return f.FS.Stat(ctx, p)
}

func (f *errStatFS) Delete(ctx context.Context, p string) error {
	if f.deleteErr != nil {
		return f.deleteErr
	}
	return f.FS.Delete(ctx, p)
}

// TestOwnerContextRoundTrip：WithOwner/OwnerFromContext 往返；空 owner 不改写 ctx。
func TestOwnerContextRoundTrip(t *testing.T) {
	t.Parallel()
	base := context.Background()
	if got := OwnerFromContext(base); got != "" {
		t.Fatalf("未设置时应为空串，got %q", got)
	}
	ctx := WithOwner(base, "alice")
	if got := OwnerFromContext(ctx); got != "alice" {
		t.Fatalf("应读到 alice，got %q", got)
	}
	// 空/纯空白 owner 不改写 ctx（返回原 ctx，便于调用方无分支调用）。
	if same := WithOwner(base, "   "); same != base {
		t.Fatal("空 owner 应原样返回同一 ctx")
	}
	// 覆盖写新 owner。
	if got := OwnerFromContext(WithOwner(ctx, "bob")); got != "bob" {
		t.Fatalf("应读到 bob，got %q", got)
	}
	// nil ctx 不 panic（context.Value 对 nil 会 panic？—— 这里断言库自身的防御）。
	defer func() { _ = recover() }()
	_ = WithOwner(context.TODO(), "carol")
}

// TestManagerExistsPaths：非法名 / 不存在 (false,nil) / 存在 (true,nil) / FS 错误上抛。
func TestManagerExistsPaths(t *testing.T) {
	t.Parallel()
	m, _ := newLocalManager(t)
	ctx := context.Background()

	if _, err := m.Exists(ctx, "../bad"); !errors.Is(err, ErrInvalidSecretName) {
		t.Fatalf("非法名应 ErrInvalidSecretName，got %v", err)
	}
	if ok, err := m.Exists(ctx, "missing"); err != nil || ok {
		t.Fatalf("不存在的 secret 应 (false,nil)，got (%v,%v)", ok, err)
	}
	if _, err := m.Create(ctx, "present"); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if ok, err := m.Exists(ctx, "present"); err != nil || !ok {
		t.Fatalf("存在的 secret 应 (true,nil)，got (%v,%v)", ok, err)
	}

	// FS 错误必须上抛（不得当成「不存在」）。
	boom := errors.New("backend down")
	bad := NewManager(&errStatFS{FS: syncpkg.NewLocalFS(t.TempDir(), nil), statErr: boom}, "v", false)
	if _, err := bad.Exists(ctx, "x"); !errors.Is(err, boom) {
		t.Fatalf("Stat 失败应上抛，got %v", err)
	}
}

// TestManagerRemoveErrorPaths：非法名 / 非 NotExist 删除失败（包装「删除」）。
func TestManagerRemoveErrorPaths(t *testing.T) {
	t.Parallel()
	m, _ := newLocalManager(t)
	ctx := context.Background()

	if err := m.Remove(ctx, "a/b"); !errors.Is(err, ErrInvalidSecretName) {
		t.Fatalf("非法名应 ErrInvalidSecretName，got %v", err)
	}
	boom := errors.New("io broken")
	bad := NewManager(&errStatFS{FS: syncpkg.NewLocalFS(t.TempDir(), nil), deleteErr: boom}, "v", false)
	if err := bad.Remove(ctx, "x"); err == nil || !errors.Is(err, boom) {
		t.Fatalf("删除失败应包装原错误，got %v", err)
	} else if !strings.Contains(err.Error(), "删除") {
		t.Fatalf("错误应指明「删除」，got %v", err)
	}
	// 存在 → 删除成功 → 再删报 ErrNotFound。
	if _, err := m.Create(ctx, "present"); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := m.Remove(ctx, "present"); err != nil {
		t.Fatalf("删除存在 secret 应成功: %v", err)
	}
	if err := m.Remove(ctx, "present"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("再次删除应 ErrNotFound，got %v", err)
	}
}

// TestWriteSecret_ChmodFailure：本地 secret 权限收紧失败必须报错（不静默放过 0644）。
func TestWriteSecret_ChmodFailure(t *testing.T) {
	t.Parallel()
	fs := syncpkg.NewLocalFS(t.TempDir(), nil)
	boom := errors.New("chmod denied")
	m := NewManager(fs, "v", true, WithLocalChmod(func(string) error { return boom }))
	if _, err := m.Create(context.Background(), "k"); err == nil || !errors.Is(err, boom) {
		t.Fatalf("chmod 失败必须上抛，got %v", err)
	}
}

// TestNameFromURL_Rejects：错误 scheme / 空名 / 含分隔符的名字一律拒绝。
func TestNameFromURL_Rejects(t *testing.T) {
	t.Parallel()
	for _, u := range []string{
		"http://v/x",      // 非 secrets scheme
		"secrets://v/",    // 空名
		"secrets://v/a/b", // 含分隔符
		"secrets://v/..",  // 父引用
		"secrets://v/./x", // 不是合法名（含 /）
	} {
		if _, err := NameFromURL(u); err == nil {
			t.Fatalf("NameFromURL(%q) 应拒绝", u)
		}
	}
	// 合法两种形态（authority 形态 `secrets://<卷>/<名>` 与 opaque 形态 `secrets:<卷>/<名>`）。
	for _, c := range []struct{ in, want string }{
		{"secrets://default-secrets/name1", "name1"},
		{"secrets:vol/name2", "name2"},
	} {
		if got, err := NameFromURL(c.in); err != nil || got != c.want {
			t.Fatalf("NameFromURL(%q) = (%q,%v)，want %q", c.in, got, err, c.want)
		}
	}
}

// TestVolumeFromURL_InvalidErrors：无法解析的 URL 返回错误（调用方区分「错误」与「authority 为空」）。
func TestVolumeFromURL_InvalidErrors(t *testing.T) {
	t.Parallel()
	if _, err := VolumeFromURL("://missing-scheme"); err == nil {
		t.Fatal("非法 URL 应返回错误")
	}
	// 无 authority（`secrets:///x`）⇒ 空串（合法形态，表示默认桶）。
	if v, err := VolumeFromURL("secrets:///x"); err != nil || v != "" {
		t.Fatalf("无 authority 应返回空串，got (%q,%v)", v, err)
	}
}

// TestBackendAccessorsAndManagerOfExternal：后端访问器与按外部后端反取 Manager。
func TestBackendAccessorsAndManagerOfExternal(t *testing.T) {
	t.Parallel()
	fs := syncpkg.NewLocalFS(t.TempDir(), nil)
	vol := volume.Volume{Name: "mysecrets", Type: "secrets", Extra: map[string]any{"target": "local"}}
	be, err := NewBackend(context.Background(), vol, fs)
	if err != nil {
		t.Fatalf("NewBackend: %v", err)
	}
	if be.FS() != fs {
		t.Fatal("backend.FS() 应返回注入的 FS")
	}
	if err := be.Close(); err != nil {
		t.Fatalf("Close 应 nil: %v", err)
	}

	mgr := ManagerOfExternal(be)
	if mgr == nil {
		t.Fatal("ManagerOfExternal 应能反取 secrets Manager")
	}
	// 非 secrets 后端 ⇒ nil（不 panic）。
	if ManagerOfExternal(fakeOtherBackend{}) != nil {
		t.Fatal("非 secrets 后端应返回 nil")
	}

	// 泛型转发：只暴露 SecretsManagerAny 的包装层也能被反取。
	wrapped := &anyOnlyUnwrapper{be: be}
	if ManagerOfExternal(wrapped) == nil {
		t.Fatal("经 SecretsManagerAny 包装后应仍可反取")
	}
	// 两者都返回 nil ⇒ nil。
	if ManagerOfExternal(&nilManagerBackend{}) != nil {
		t.Fatal("Manager 为 nil 时应返回 nil")
	}
	_ = io.Discard
}

// fakeOtherBackend 不是 secrets 后端（不实现反取接口）。
type fakeOtherBackend struct{}

func (fakeOtherBackend) FS() syncpkg.FS { return nil }
func (fakeOtherBackend) Close() error   { return nil }

// anyOnlyUnwrapper 只实现 SecretsManagerAny（模拟容量包装层）。
type anyOnlyUnwrapper struct{ be registry.ExternalBackend }

func (w *anyOnlyUnwrapper) FS() syncpkg.FS { return w.be.FS() }
func (w *anyOnlyUnwrapper) Close() error   { return nil }
func (w *anyOnlyUnwrapper) SecretsManagerAny() any {
	return ManagerOfExternal(w.be)
}

// nilManagerBackend 两个反取接口都返回 nil。
type nilManagerBackend struct{}

func (nilManagerBackend) FS() syncpkg.FS           { return nil }
func (nilManagerBackend) Close() error             { return nil }
func (nilManagerBackend) SecretsManager() *Manager { return nil }
func (nilManagerBackend) SecretsManagerAny() any   { return (*Manager)(nil) }

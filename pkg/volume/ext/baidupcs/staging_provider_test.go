// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package baidupcs

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// fakeStagingProvider 是 `sync.StagingProvider` 的测试替身：在临时目录里分配/转正/放弃
// 中间文件，并记录调用（验证注入路径是否真的被消费）。
type fakeStagingProvider struct {
	dir   string
	label string

	mu        sync.Mutex
	attempts  int // StagingPath 调用次数（**在 failAlloc 判断前**计数：覆盖回退分支）
	alloc     int // 成功分配次数
	commits   int
	aborts    int
	lastRef   syncpkg.StagingRef
	failAlloc bool
}

func (f *fakeStagingProvider) StagingPath(_ context.Context, ref syncpkg.StagingRef) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.attempts++
	if f.failAlloc {
		return "", errors.New("fake: 分配失败")
	}
	f.alloc++
	f.lastRef = ref
	p := filepath.Join(f.dir, f.label+"-"+ref.Path)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return "", err
	}
	if err := os.WriteFile(p, nil, 0o600); err != nil {
		return "", err
	}
	return p, nil
}

func (f *fakeStagingProvider) CommitStaging(_ context.Context, _ syncpkg.StagingRef, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.commits++
	return nil
}

func (f *fakeStagingProvider) AbortStaging(_ context.Context, _ syncpkg.StagingRef, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.aborts++
	return nil
}

func (f *fakeStagingProvider) counts() (alloc, commits, aborts int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.alloc, f.commits, f.aborts
}

func (f *fakeStagingProvider) attemptsCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.attempts
}

// TestStorageFS_WriteFile_UsesInjectedStagingProvider 锁定中间态收敛主路径：未配置本地
// 目录（tempImplicit）+ 注入 provider ⇒ 中间文件落 provider 路径，上传成功后转正（commit）、
// 不落既有本地临时目录。
func TestStorageFS_WriteFile_UsesInjectedStagingProvider(t *testing.T) {
	t.Parallel()
	st := newFakeStorage()
	// temp 传空 ⇒ tempImplicit=true（模拟「用户未配置本地目录」）。
	fs, err := NewStorageFS(st, "")
	if err != nil {
		t.Fatalf("NewStorageFS: %v", err)
	}
	prov := &fakeStagingProvider{dir: t.TempDir(), label: "p"}
	fs.SetStagingProvider("v", prov)

	content := "hello-provider-staging"
	if werr := fs.WriteFile(context.Background(), syncpkg.LogicalKey{Owner: "o"}, "o/user/a.bin",
		strings.NewReader(content), int64(len(content)), 0); werr != nil {
		t.Fatalf("WriteFile: %v", werr)
	}
	alloc, commits, aborts := prov.counts()
	if alloc != 1 || commits != 1 || aborts != 0 {
		t.Fatalf("provider 调用 = alloc %d / commit %d / abort %d，want 1/1/0", alloc, commits, aborts)
	}
	if prov.lastRef.Volume != "v" || prov.lastRef.Path != "o/user/a.bin" || prov.lastRef.Owner != "o" {
		t.Fatalf("provider 收到的 ref 不符: %+v", prov.lastRef)
	}
	if prov.lastRef.Size != int64(len(content)) {
		t.Fatalf("provider 必须收到声明大小（容量治理依据）：%d want %d", prov.lastRef.Size, len(content))
	}
	// 远端内容来自 provider 分配的中间文件。
	got, ok := st.files["o/user/a.bin"]
	if !ok {
		t.Fatal("远端未收到文件")
	}
	if string(got.data) != content {
		t.Fatalf("远端内容 = %q，want %q", got.data, content)
	}
}

// TestStorageFS_WriteFile_ProviderUploadFailureAborts 锁定失败收口：远端失败 ⇒ abort
// （清理中间文件）、不 commit，错误照常返回。
func TestStorageFS_WriteFile_ProviderUploadFailureAborts(t *testing.T) {
	t.Parallel()
	st := newFakeStorage()
	st.putErr = errors.New("remote down")
	fs, err := NewStorageFS(st, "")
	if err != nil {
		t.Fatalf("NewStorageFS: %v", err)
	}
	prov := &fakeStagingProvider{dir: t.TempDir(), label: "p"}
	fs.SetStagingProvider("v", prov)

	werr := fs.WriteFile(context.Background(), syncpkg.LogicalKey{Owner: "o"}, "o/user/a.bin",
		strings.NewReader("x"), 1, 0)
	if werr == nil {
		t.Fatal("远端失败必须返回错误")
	}
	alloc, commits, aborts := prov.counts()
	if alloc != 1 || commits != 0 || aborts != 1 {
		t.Fatalf("provider 调用 = alloc %d / commit %d / abort %d，want 1/0/1", alloc, commits, aborts)
	}
}

// TestStorageFS_WriteFile_ProviderAllocFailureFallsBack 锁定 fail-open：provider 分配失败
// ⇒ 回退既有本地临时目录，上传照常成功（缓存是加速层）。
//
// **必须用 implicit temp**（`NewStorageFS(st, "")`）：显式 temp 会让 provider 根本不参与，
// 曾经因此得到「恒真」的假绿（审查 Important-2）。
func TestStorageFS_WriteFile_ProviderAllocFailureFallsBack(t *testing.T) {
	t.Parallel()
	st := newFakeStorage()
	fs, err := NewStorageFS(st, "") // 未配置本地目录 ⇒ tempImplicit=true
	if err != nil {
		t.Fatalf("NewStorageFS: %v", err)
	}
	prov := &fakeStagingProvider{dir: t.TempDir(), label: "p", failAlloc: true}
	fs.SetStagingProvider("v", prov)

	if werr := fs.WriteFile(context.Background(), syncpkg.LogicalKey{Owner: "o"}, "o/user/a.bin",
		strings.NewReader("fallback"), 8, 0); werr != nil {
		t.Fatalf("provider 分配失败必须回退既有路径而非失败: %v", werr)
	}
	if got := prov.attemptsCount(); got != 1 {
		t.Fatalf("必须真正尝试过一次 provider 分配（attempts=%d）", got)
	}
	alloc, commits, _ := prov.counts()
	if alloc != 0 || commits != 0 {
		t.Fatalf("分配失败后不得再收口，alloc=%d commits=%d", alloc, commits)
	}
	if got, ok := st.files["o/user/a.bin"]; !ok || string(got.data) != "fallback" {
		t.Fatalf("回退路径必须完成上传，got %q ok=%v", got.data, ok)
	}
}

// TestStorageFS_WriteFile_ExplicitTempIgnoresProvider 锁定优先级：用户**显式配置**本地
// 目录时不使用 provider（保留用户选择）。
func TestStorageFS_WriteFile_ExplicitTempIgnoresProvider(t *testing.T) {
	t.Parallel()
	st := newFakeStorage()
	fs, err := NewStorageFS(st, t.TempDir()) // 显式目录 ⇒ tempImplicit=false
	if err != nil {
		t.Fatalf("NewStorageFS: %v", err)
	}
	prov := &fakeStagingProvider{dir: t.TempDir(), label: "p"}
	fs.SetStagingProvider("v", prov)

	if werr := fs.WriteFile(context.Background(), syncpkg.LogicalKey{Owner: "o"}, "o/user/a.bin",
		strings.NewReader("explicit"), 8, 0); werr != nil {
		t.Fatalf("WriteFile: %v", werr)
	}
	if alloc, _, _ := prov.counts(); alloc != 0 {
		t.Fatalf("显式配置本地目录时不得使用 provider（alloc=%d）", alloc)
	}
}

// TestStorageFS_WriteFile_StagedPathCtxStillWins 锁定既有契约优先：ctx 已携带已暂存路径
// 时直接复用它（零额外落盘），不触发 provider 分配。
func TestStorageFS_WriteFile_StagedPathCtxStillWins(t *testing.T) {
	t.Parallel()
	st := newFakeStorage()
	fs, err := NewStorageFS(st, "")
	if err != nil {
		t.Fatalf("NewStorageFS: %v", err)
	}
	prov := &fakeStagingProvider{dir: t.TempDir(), label: "p"}
	fs.SetStagingProvider("v", prov)

	staged, err := os.CreateTemp(t.TempDir(), "staged-*")
	if err != nil {
		t.Fatalf("CreateTemp: %v", err)
	}
	if _, werr := io.WriteString(staged, "reuse-me"); werr != nil {
		t.Fatalf("写暂存文件: %v", werr)
	}
	if cerr := staged.Close(); cerr != nil {
		t.Fatalf("关闭暂存文件: %v", cerr)
	}
	ctx := syncpkg.WithStagedLocalPath(context.Background(), staged.Name())
	if werr := fs.WriteFile(ctx, syncpkg.LogicalKey{Owner: "o"}, "o/user/a.bin", strings.NewReader("ignored"), 9, 0); werr != nil {
		t.Fatalf("WriteFile: %v", werr)
	}
	if alloc, _, _ := prov.counts(); alloc != 0 {
		t.Fatalf("ctx 已带已暂存路径时不得再分配 provider staging（alloc=%d）", alloc)
	}
	if got := st.files["o/user/a.bin"]; string(got.data) != "reuse-me" {
		t.Fatalf("必须复用 ctx 中的已暂存文件，got %q", got.data)
	}
}

// TestStorageFS_WriteFile_ProviderStagedBoundedWrite 锁定安全 MEDIUM-1 的写期上限：声明
// size=4 而源给 5 字节 ⇒ 拒绝本次写（不把超额字节交给 provider），并 Abort 中间文件。
func TestStorageFS_WriteFile_ProviderStagedBoundedWrite(t *testing.T) {
	t.Parallel()
	st := newFakeStorage()
	fs, err := NewStorageFS(st, "")
	if err != nil {
		t.Fatalf("NewStorageFS: %v", err)
	}
	prov := &fakeStagingProvider{dir: t.TempDir(), label: "p"}
	fs.SetStagingProvider("v", prov)

	werr := fs.WriteFile(context.Background(), syncpkg.LogicalKey{Owner: "o"}, "o/user/a.bin",
		strings.NewReader("12345"), 4, 0)
	if werr == nil {
		t.Fatal("源超过声明大小时必须拒绝写入")
	}
	alloc, commits, aborts := prov.counts()
	if alloc != 1 || commits != 0 || aborts != 1 {
		t.Fatalf("provider 调用 = alloc %d / commit %d / abort %d，want 1/0/1", alloc, commits, aborts)
	}
	if _, ok := st.files["o/user/a.bin"]; ok {
		t.Fatal("被拒绝的写不得上传到远端")
	}
}

// TestStorageFS_SetStagingProvider_SingleShot 锁定单次注入契约（安全 MEDIUM-3）：
// 重复注入与 nil 注入一律忽略（首次生效），避免在途写入换 provider（跨池 pending/记账错乱）。
func TestStorageFS_SetStagingProvider_SingleShot(t *testing.T) {
	t.Parallel()
	st := newFakeStorage()
	fs, err := NewStorageFS(st, "")
	if err != nil {
		t.Fatalf("NewStorageFS: %v", err)
	}
	first := &fakeStagingProvider{dir: t.TempDir(), label: "first"}
	second := &fakeStagingProvider{dir: t.TempDir(), label: "second"}
	fs.SetStagingProvider("v", first)
	fs.SetStagingProvider("v2", second) // 重复注入：忽略
	fs.SetStagingProvider("v3", nil)    // nil：忽略（不卸载首次注入）

	if werr := fs.WriteFile(context.Background(), syncpkg.LogicalKey{Owner: "o"}, "o/user/a.bin",
		strings.NewReader("x"), 1, 0); werr != nil {
		t.Fatalf("WriteFile: %v", werr)
	}
	if first.attemptsCount() != 1 {
		t.Fatalf("首次注入的 provider 必须被使用一次，attempts=%d", first.attemptsCount())
	}
	if second.attemptsCount() != 0 {
		t.Fatalf("重复注入必须被忽略，second.attempts=%d", second.attemptsCount())
	}
	if first.lastRef.Volume != "v" {
		t.Fatalf("卷名必须是首次注入的 v，got %q", first.lastRef.Volume)
	}
}

// TestNewVolumeBackend_ImplicitTempFlag 锁定「未配置本地目录」事实被传递给 StorageFS
// （provider 注入只在未配置时生效的前提）。
func TestNewVolumeBackend_ImplicitTempFlag(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	vb, err := NewVolumeBackend(context.Background(), VolumeBackendConfig{
		Name: "b", Storage: newFakeStorage(), LocalRoot: filepath.Join(base, "explicit"),
	})
	if err != nil {
		t.Fatalf("NewVolumeBackend: %v", err)
	}
	fsx, ok := vb.FS.(*StorageFS)
	if !ok {
		t.Fatalf("FS 类型 = %T", vb.FS)
	}
	if fsx.tempImplicit {
		t.Fatal("显式 LocalRoot 时 tempImplicit 必须为 false")
	}

	vb2, err := NewVolumeBackend(context.Background(), VolumeBackendConfig{Name: "b2", Storage: newFakeStorage()})
	if err != nil {
		t.Fatalf("NewVolumeBackend(implicit): %v", err)
	}
	fsx2 := vb2.FS.(*StorageFS)
	if !fsx2.tempImplicit {
		t.Fatal("未配置 LocalRoot 时 tempImplicit 必须为 true")
	}
}

// TestStorageFS_WriteFile_UnknownSizeSkipsProviderStaging 锁定 Important-5：未知声明大小
// （size<=0）的写**不进入** provider staging——provider 中间文件的写入上限校验/配额记账
// 都依赖声明大小，未知大小只能「写满再说」，盘满或声明不符时会把缓存池的中间态优化升级成
// 上传业务错误。未知大小退回既有本地临时目录，上传仍须成功。
func TestStorageFS_WriteFile_UnknownSizeSkipsProviderStaging(t *testing.T) {
	t.Parallel()
	st := newFakeStorage()
	fs, err := NewStorageFS(st, "") // temp 未配置 ⇒ 允许 provider 接管
	if err != nil {
		t.Fatalf("NewStorageFS: %v", err)
	}
	prov := &fakeStagingProvider{dir: t.TempDir(), label: "p"}
	fs.SetStagingProvider("v", prov)

	content := "unknown-size-content"
	if werr := fs.WriteFile(context.Background(), syncpkg.LogicalKey{Owner: "o"}, "o/user/u.bin",
		strings.NewReader(content), -1, 0); werr != nil {
		t.Fatalf("WriteFile(-1): %v", werr)
	}
	if n := prov.attemptsCount(); n != 0 {
		t.Fatalf("未知大小不应尝试 provider staging（attempts=%d）", n)
	}
	got, ok := st.files["o/user/u.bin"]
	if !ok || string(got.data) != content {
		t.Fatalf("未知大小写应经本地临时目录成功上传: ok=%v got=%q", ok, got.data)
	}

	// 对照：声明大小已知时仍走 provider（能力不退化）。
	if werr := fs.WriteFile(context.Background(), syncpkg.LogicalKey{Owner: "o"}, "o/user/k.bin",
		strings.NewReader(content), int64(len(content)), 0); werr != nil {
		t.Fatalf("WriteFile(size): %v", werr)
	}
	if alloc, commits, _ := prov.counts(); alloc != 1 || commits != 1 {
		t.Fatalf("已知大小应走 provider staging: alloc=%d commit=%d", alloc, commits)
	}
}

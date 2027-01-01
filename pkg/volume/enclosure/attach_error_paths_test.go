// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package enclosure

// attach_error_paths_test.go 补 attach.go 的拒止/错误路径（此前 `SourceFSFor` 61.1%、
// `attachAllWithOpts` 71.4%、`AttachAll` 75%、`SourceFS` 75%、`attachOne` 77.8%、
// `BuildBackend` 82.4%）：
//
//   - `AttachAll`：nil 卷集 ⇒ 错误；声明校验失败（自封装）⇒ 包装「声明校验失败」；
//     已挂后端的声明卷 ⇒ **幂等跳过**（不再 Build）；`opts` 变参形式可调；
//   - `attachOne`：补装前**足迹区间占用**校验失败 ⇒ fail-closed（拒绝覆盖既有内容）；
//     `Build` 返回错误 ⇒ 包装「装配失败」；
//   - `BuildBackend`：卷无容量池 ⇒ 原样返回后端（不包 capacity）；Build 错误透传；
//   - `SourceFS`/`SourceFSFor`：源卷不存在 / 本地源根未打开 / 内层封装卷后端未装配 /
//     外部源后端未装配 ⇒ 各自明确错误；外部源特视图走 `UnsealedSource`（剥封印）。

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// wrapperSeq 为每个用例生成唯一 wrapper 类型名：全局注册表在 `-count=2` 的同一进程内
// 会二次注册同名类型（`RegisterWrapper` 对重复注册 panic）。
var wrapperSeq atomic.Int64

func uniqWrapperName(prefix string) string {
	return prefix + "_" + strconv.FormatInt(wrapperSeq.Add(1), 10)
}

// errWrapper 是 Build 恒失败的封装处理器（覆盖装配失败包装）。
type errWrapper struct {
	name string
	err  error
}

func (w *errWrapper) Name() string { return w.name }
func (w *errWrapper) Build(context.Context, volume.Volume, syncpkg.FS, map[string]any) (registry.ExternalBackend, error) {
	return nil, w.err
}

// extFakeBackend 是普通外部后端（FS 直接返回指定实例）。
type extFakeBackend struct{ fs syncpkg.FS }

func (b *extFakeBackend) FS() syncpkg.FS { return b.fs }
func (b *extFakeBackend) Close() error   { return nil }

// unsealedFakeBackend 实现 `UnsealedFS()`（封印包装形态），`FS()` 与 `UnsealedFS()` 不同。
type unsealedFakeBackend struct {
	sealed   syncpkg.FS
	unsealed syncpkg.FS
}

func (b *unsealedFakeBackend) FS() syncpkg.FS         { return b.sealed }
func (b *unsealedFakeBackend) Close() error           { return nil }
func (b *unsealedFakeBackend) UnsealedFS() syncpkg.FS { return b.unsealed }

// newLocalSet 构造一个含本地卷 main（带真实根目录）的卷集。
func newLocalSet(t *testing.T, extraVols ...volume.Volume) (*registry.Set, string) {
	t.Helper()
	dir := t.TempDir()
	rt, err := storage.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	t.Cleanup(func() { _ = rt.Close() })
	vols := append([]volume.Volume{{Name: "main", Type: volume.TypeLocal, RootDir: dir}}, extraVols...)
	set := registry.NewSet(vols, map[string]*storage.Root{"main": rt}, nil, nil, "main")
	t.Cleanup(func() { _ = set.Close() })
	return set, dir
}

// TestAttachAll_ErrorPaths：nil 卷集 / 声明非法 / 足迹被占用 / Build 失败 / 幂等跳过。
func TestAttachAll_ErrorPaths(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// nil 卷集 ⇒ 明确错误。
	if err := AttachAll(ctx, nil, nil); err == nil || !strings.Contains(err.Error(), "卷集未装配") {
		t.Fatalf("nil 卷集应报错，got %v", err)
	}

	// 声明非法（自封装）⇒ 包装「声明校验失败」。
	w1 := newCaptureWrapper(t, uniqWrapperName("attach_err_self"))
	setBad, _ := newLocalSet(t, volume.Volume{
		Name: "bad", Type: w1.name, Extra: map[string]any{SourceKey: "bad:sub"},
	})
	if err := AttachAll(ctx, setBad, nil); err == nil || !strings.Contains(err.Error(), "声明校验失败") {
		t.Fatalf("自封装声明应报声明校验失败，got %v", err)
	}

	// 足迹区间被既有内容占用 ⇒ 补装前置校验失败（fail-closed，不覆盖用户数据）。
	w2 := newCaptureWrapper(t, uniqWrapperName("attach_err_occupied"))
	setOcc, dir := newLocalSet(t, volume.Volume{
		Name: "vault", Type: w2.name, Extra: map[string]any{SourceKey: "main:base"},
	})
	// 区间里既有文件又有子目录（普通目录形态）⇒ ErrRegionOccupied（删卷会擦除全部内容）。
	if err := os.MkdirAll(filepath.Join(dir, "base", "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "base", "occupied.txt"), []byte("user data"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "base", "sub", "nested.txt"), []byte("more"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := AttachAll(ctx, setOcc, nil); err == nil || !strings.Contains(err.Error(), "补装前置校验失败") || !errors.Is(err, ErrRegionOccupied) {
		t.Fatalf("区间被普通目录占据应拒绝补装（ErrRegionOccupied），got %v", err)
	}

	// Build 失败 ⇒ 包装「装配失败」。
	fw := &errWrapper{name: uniqWrapperName("attach_err_buildfail"), err: errors.New("构造炸了")}
	RegisterWrapper(fw)
	setBuildFail, _ := newLocalSet(t, volume.Volume{
		Name: "vault", Type: fw.name, Extra: map[string]any{SourceKey: "main:base"},
	})
	if err := AttachAll(ctx, setBuildFail, nil); err == nil || !strings.Contains(err.Error(), "装配失败") {
		t.Fatalf("Build 失败应包装装配失败，got %v", err)
	}

	// 已挂后端的声明卷 ⇒ 幂等跳过（不再调用 Build）。
	w3 := newCaptureWrapper(t, uniqWrapperName("attach_err_idempotent"))
	setIdem, _ := newLocalSet(t, volume.Volume{
		Name: "vault", Type: w3.name, Extra: map[string]any{SourceKey: "main:base"},
	})
	// 传入 opts 变参形式（覆盖 AttachAll 的 opts 分支）。
	if err := AttachAll(ctx, setIdem, nil, AttachOptions{}); err != nil {
		t.Fatalf("首次 AttachAll: %v", err)
	}
	// 再调一次（模拟「已挂」→ attachOne 直接跳过）。
	if err := AttachAll(ctx, setIdem, nil, AttachOptions{}); err != nil {
		t.Fatalf("幂等 AttachAll: %v", err)
	}
}

// TestBuildBackend_NoPoolReturnsRawBackend：卷无容量池时原样返回后端（不套 capacity）。
func TestBuildBackend_NoPoolReturnsRawBackend(t *testing.T) {
	t.Parallel()
	w := newCaptureWrapper(t, uniqWrapperName("build_nopool"))
	set, _ := newLocalSet(t, volume.Volume{
		Name: "vault", Type: w.name, Extra: map[string]any{SourceKey: "main:base"},
	})
	decls, err := Parse(set.All())
	if err != nil || len(decls) != 1 {
		t.Fatalf("Parse: %v decls=%v", err, decls)
	}
	v, _ := set.ByName("vault")
	be, berr := BuildBackend(context.Background(), set, decls[0], v, AttachOptions{})
	if berr != nil || be == nil {
		t.Fatalf("BuildBackend 应成功: be=%v err=%v", be, berr)
	}
	if _, wrapped := be.(interface{ CapacityFS() syncpkg.FS }); wrapped {
		t.Fatal("无池卷不应套 capacity 包装")
	}
}

// TestSourceFSAndFor_ErrorAndPrivilegePaths：源视图解析的全部拒止路径与未封印特视图。
func TestSourceFSAndFor_ErrorAndPrivilegePaths(t *testing.T) {
	t.Parallel()
	w := newCaptureWrapper(t, uniqWrapperName("sourcefs_wrapper"))
	set, _ := newLocalSet(t,
		volume.Volume{Name: "inner", Type: w.name, Extra: map[string]any{SourceKey: "main:base"}}, // 声明但未挂后端
		volume.Volume{Name: "extplain", Type: "ext-plain"},
		volume.Volume{Name: "extsealed", Type: "ext-sealed"},
	)

	// 源卷不存在 ⇒ 明确错误（SourceFS 与 SourceFSFor 两条入口）。
	if _, gerr := SourceFS(set, Decl{Vol: "v", Source: "ghost"}); gerr == nil || !strings.Contains(gerr.Error(), "源卷 \"ghost\" 不存在") {
		t.Fatalf("源卷不存在应报错，got %v", gerr)
	}
	if _, gerr := SourceFSFor(set, "", Decl{Vol: "v", Source: "ghost"}); gerr == nil || !strings.Contains(gerr.Error(), "不存在") {
		t.Fatalf("SourceFSFor 源卷不存在应报错，got %v", gerr)
	}

	// 正常本地源 ⇒ 非 nil 特权视图（LocalFS）。
	fs, err := SourceFS(set, Decl{Vol: "v", Source: "main"})
	if err != nil || fs == nil {
		t.Fatalf("本地源应可得特权视图: fs=%v err=%v", fs, err)
	}

	// 内层封装卷（已声明）但后端未装配 ⇒ 明确错误（装配顺序应为源在前）。
	if _, ierr := SourceFSFor(set, "", Decl{Vol: "outer", Source: "inner"}); ierr == nil || !strings.Contains(ierr.Error(), "内层封装卷") {
		t.Fatalf("内层封装未装配应报错，got %v", ierr)
	}

	// 其它外部源但后端未装配 ⇒ 明确错误。
	if _, eerr := SourceFSFor(set, "", Decl{Vol: "v", Source: "extplain"}); eerr == nil || !strings.Contains(eerr.Error(), "后端未装配") {
		t.Fatalf("外部源未装配应报错，got %v", eerr)
	}

	// 本地源根未打开（卷声明了但没有 root 句柄）⇒ 明确错误。
	noRoot := registry.NewSet([]volume.Volume{{Name: "main", Type: volume.TypeLocal}}, nil, nil, nil, "main")
	t.Cleanup(func() { _ = noRoot.Close() })
	if _, rerr := SourceFSFor(noRoot, "", Decl{Vol: "v", Source: "main"}); rerr == nil || !strings.Contains(rerr.Error(), "根未打开") {
		t.Fatalf("根未打开应报错，got %v", rerr)
	}

	// 外部源：普通后端 ⇒ 返回 be.FS()；带 UnsealedFS 的封印后端 ⇒ 返回**未封印**视图。
	plainFS := syncpkg.NewLocalFS(t.TempDir(), nil)
	sealedFS := syncpkg.NewLocalFS(t.TempDir(), nil)
	unsealedFS := syncpkg.NewLocalFS(t.TempDir(), nil)
	extSet := registry.NewSet(
		[]volume.Volume{{Name: "extplain", Type: "ext-plain"}, {Name: "extsealed", Type: "ext-sealed"}},
		nil,
		map[string]registry.ExternalBackend{"extplain": &extFakeBackend{fs: plainFS}, "extsealed": &unsealedFakeBackend{sealed: sealedFS, unsealed: unsealedFS}},
		nil, "extplain")
	t.Cleanup(func() { _ = extSet.Close() })

	got, err := SourceFSFor(extSet, "", Decl{Vol: "v", Source: "extplain"})
	if err != nil || got != plainFS {
		t.Fatalf("普通外部源应返回 be.FS(): got=%v err=%v", got, err)
	}
	got, err = SourceFSFor(extSet, "", Decl{Vol: "v", Source: "extsealed"})
	if err != nil || got != unsealedFS {
		t.Fatalf("封印后端应取未封印特视图（UnsealedFS），got=%v err=%v", got, err)
	}
}

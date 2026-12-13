// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package backupview

// target_fs_test.go 覆盖**备份目标装配**与**自备份守卫**（此前 `TargetFSBase` 0%、
// `TargetFS` 15%、`SelfTarget` 23%）。
//
// 这些是**数据安全**闸门，写错的后果都不是「报错」，而是「悄悄毁数据」：
//   - 目标装配错命名空间 ⇒ 备份产物写进用户可见的 `user/`（或 manifest 被用户改写
//     ⇒ 增量静默跳过）；
//   - **自备份**未拦住 ⇒ manifest/数据回灌源命名空间，备份把源再次枚举，越备越大；
//   - 外部卷装配失败**静默回落**到本地 ⇒ 用户以为备份到了远端，实际写在本机；
//   - 外部卷叠加卷池记账 ⇒ `committed += 2×size` 而 Delete 只释放 1× ⇒ 池单调膨胀至
//     该卷全部写被误拒（P2 对抗评审修过）。

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// bvTenant 打开一个真实租户（本地卷目标需要可用的 Root）。
func bvTenant(t *testing.T, root, owner string) *storage.Tenant {
	t.Helper()
	r, err := storage.OpenRoot(root)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	// 父根同样持目录句柄：不关会在 Windows 上让 t.TempDir 的 RemoveAll 失败。
	t.Cleanup(func() { _ = r.Close() })
	tnt, err := storage.OpenTenant(r, owner)
	if err != nil {
		t.Fatalf("OpenTenant: %v", err)
	}
	// R60：租户根持目录句柄，不关会让 t.TempDir 的 RemoveAll 在 Windows 上失败。
	t.Cleanup(func() { _ = tnt.Close() })
	return tnt
}

// bvSvc 构造带真实租户的备份服务夹具（本地卷 main）。
func bvSvc(t *testing.T) (*Service, *registry.Set, string) {
	t.Helper()
	root := t.TempDir()
	set := registry.NewSet([]volume.Volume{{Name: "main", Type: volume.TypeLocal}}, nil, nil, nil, "main")
	t.Cleanup(func() { _ = set.Close() })
	tnt := bvTenant(t, root, "alice")
	s := &Service{}
	s.SetDeps(set,
		func(name, owner string) *storage.Tenant {
			if name != "main" {
				return nil
			}
			return tnt
		},
		func(owner, name string) bool { return name == "main" },
		nil, nil, nil, nil, 0, nil, nil)
	return s, set, root
}

// TestTargetFSBase_LocalNamespaces：本地卷目标 ⇒ 数据面 `user/`、manifest 面 `backup/`。
//
// 两个命名空间必须分离：manifest 落 `backup/`（用户 API 不可寻址）否则用户可覆写伪造
// manifest ⇒ 增量备份静默跳过用户以为已备份的文件。
func TestTargetFSBase_LocalNamespaces(t *testing.T) {
	t.Parallel()
	s, _, root := bvSvc(t)
	data, manifest, err := s.TargetFSBase(context.Background(), "alice", "main")
	if err != nil {
		t.Fatalf("本地卷目标装配应成功: %v", err)
	}
	if data == nil || manifest == nil {
		t.Fatal("数据面与 manifest 面都必须非 nil")
	}
	// 写一个文件，验证落点是 `<root>/alice/user/rel`（而不是租户根或 meta）。
	if err := data.WriteFile(context.Background(), syncpkg.LogicalKey{Owner: "alice", Rel: ""}, "docs/a.txt", strings.NewReader("x"), 1, 0); err != nil {
		t.Fatalf("数据面写失败: %v", err)
	}
	if _, err := readFileAt(filepath.Join(root, "alice", "user", "docs", "a.txt")); err != nil {
		t.Fatalf("数据面必须落 user/ 命名空间: %v", err)
	}
	// manifest 面落 `backup/`。
	if err := manifest.WriteFile(context.Background(), syncpkg.LogicalKey{Owner: "alice", Rel: ""}, ManifestKey, strings.NewReader("{}"), 2, 0); err != nil {
		t.Fatalf("manifest 面写失败: %v", err)
	}
	if _, err := readFileAt(filepath.Join(root, "alice", ManifestBucket, ManifestKey)); err != nil {
		t.Fatalf("manifest 必须落 %s/ 功能桶: %v", ManifestBucket, err)
	}
}

// readFileAt 读本地文件（测试辅助；不存在返回错误）。
func readFileAt(p string) ([]byte, error) { return os.ReadFile(p) }

// TestTargetFSBase_UnknownVolume：未知卷 ⇒ 明确错误（不静默回落、不返回空 FS）。
func TestTargetFSBase_UnknownVolume(t *testing.T) {
	t.Parallel()
	s, _, _ := bvSvc(t)
	if _, _, err := s.TargetFSBase(context.Background(), "alice", "ghost"); err == nil {
		t.Fatal("未知卷必须报错")
	}
}

// TestTargetFSBase_ExternalBackendWithoutFS：外部卷无 FS 视图 ⇒ ErrTargetUnreachable（502）。
//
// 关键：必须是 `ErrTargetUnreachable`（而不是泛化错误）——否则 400 会让客户端以为请求
// 有误，而真实原因是目标卷装配失败（远端不可达）。
func TestTargetFSBase_ExternalBackendWithoutFS(t *testing.T) {
	t.Parallel()
	s, set, _ := bvSvc(t)
	if err := set.AddExternalVolume(volume.Volume{Name: "ext", Type: "fake-ext"}, bvNoFSBackend{}); err != nil {
		t.Fatalf("登记外部卷: %v", err)
	}
	_, _, err := s.TargetFSBase(context.Background(), "alice", "ext")
	if err == nil {
		t.Fatal("外部卷无 FS 视图必须报错")
	}
	if !errors.Is(err, ErrTargetUnreachable) {
		t.Fatalf("必须包装 ErrTargetUnreachable（映射 502），got %v", err)
	}
}

// TestTargetFSBase_ExternalProbeFailure：HealthProbe 探测失败 ⇒ ErrTargetUnreachable。
func TestTargetFSBase_ExternalProbeFailure(t *testing.T) {
	t.Parallel()
	s, set, _ := bvSvc(t)
	be := bvNoFSBackend{pingErr: errors.New("dial tcp: connection refused")}
	if err := set.AddExternalVolume(volume.Volume{Name: "ext2", Type: "fake-ext2"}, be); err != nil {
		t.Fatalf("登记外部卷: %v", err)
	}
	_, _, err := s.TargetFSBase(context.Background(), "alice", "ext2")
	if !errors.Is(err, ErrTargetUnreachable) {
		t.Fatalf("探测失败必须包装 ErrTargetUnreachable，got %v", err)
	}
}

// TestTargetFSBase_ProbeUnsupportedIsOK：HealthProbe 返回 ErrUnsupported（后端不实现探测）
// **不得**当成不可达 —— 否则所有不实现 Ping 的后端都无法作为备份目标。
func TestTargetFSBase_ProbeUnsupportedIsOK(t *testing.T) {
	t.Parallel()
	s, set, _ := bvSvc(t)
	be := bvNoFSBackend{pingErr: syncpkg.ErrUnsupported, fs: syncpkg.NewLocalFS(t.TempDir(), nil)}
	if err := set.AddExternalVolume(volume.Volume{Name: "ext3", Type: "fake-ext3"}, be); err != nil {
		t.Fatalf("登记外部卷: %v", err)
	}
	data, manifest, err := s.TargetFSBase(context.Background(), "alice", "ext3")
	if err != nil {
		t.Fatalf("ErrUnsupported 探测不应判不可达: %v", err)
	}
	if data == nil || manifest == nil {
		t.Fatal("两面都必须非 nil")
	}
}

// TestSelfTarget_SameVolumeTrue：目标卷 == 源卷 ⇒ 判定自备份（必须拒绝）。
func TestSelfTarget_SameVolumeTrue(t *testing.T) {
	t.Parallel()
	s, _, root := bvSvc(t)
	srcUserRoot := filepath.Join(root, "alice", "user")
	if !s.SelfTarget("alice", "main", srcUserRoot) {
		t.Fatal("同一本地卷必须判定为自备份")
	}
}

// TestSelfTarget_OtherVolumeFalse：不同 owner 的同名卷不是同一实体（各自独立根）。
func TestSelfTarget_OtherVolumeFalse(t *testing.T) {
	t.Parallel()
	s, _, root := bvSvc(t)
	// 源是 bob 的 user 桶根，目标是 alice 的 main 卷根 ⇒ 不同实体。
	if s.SelfTarget("alice", "main", filepath.Join(root, "bob", "user")) {
		t.Fatal("不同 owner 的根不得判定为自备份")
	}
}

// TestSelfTarget_ExternalTargetFalse：外部卷恒异体（即便名字相同也不自备份）。
func TestSelfTarget_ExternalTargetFalse(t *testing.T) {
	t.Parallel()
	s, set, root := bvSvc(t)
	if err := set.AddExternalVolume(volume.Volume{Name: "ext4", Type: "fake-ext4"}, bvNoFSBackend{}); err != nil {
		t.Fatalf("登记外部卷: %v", err)
	}
	if s.SelfTarget("alice", "ext4", filepath.Join(root, "alice", "user")) {
		t.Fatal("外部卷目标不得判定为自备份（恒异体）")
	}
}

// TestSendFSError_Maps502And400：ErrTargetUnreachable ⇒ 502；其它 ⇒ 400。
func TestSendFSError_Maps502And400(t *testing.T) {
	t.Parallel()
	s := &Service{}
	cases := []struct {
		name string
		err  error
		want int
	}{
		{"不可达哨兵", ErrTargetUnreachable, http.StatusBadGateway},
		{"包装后的不可达", wrapUnreachable(), http.StatusBadGateway},
		{"其它错误", errors.New("卷功能未装配"), http.StatusBadRequest},
	}
	for _, c := range cases {
		rec := httptest.NewRecorder()
		s.SendFSError(rec, c.err)
		if rec.Code != c.want {
			t.Fatalf("%s: code=%d want %d（body=%s）", c.name, rec.Code, c.want, rec.Body.String())
		}
	}
}

func wrapUnreachable() error {
	return &wrappedErr{inner: ErrTargetUnreachable}
}

type wrappedErr struct{ inner error }

func (w *wrappedErr) Error() string { return "包装: " + w.inner.Error() }
func (w *wrappedErr) Unwrap() error { return w.inner }

// bvNoFSBackend 是最小 ExternalBackend 替身：可选 Ping 行为 + 可选 FS。
type bvNoFSBackend struct {
	pingErr error
	fs      syncpkg.FS
}

func (b bvNoFSBackend) FS() syncpkg.FS { return b.fs }
func (b bvNoFSBackend) Close() error   { return nil }

// Ping 让替身实现 registry.HealthProbe（nil 错误 = 健康）。
func (b bvNoFSBackend) Ping(context.Context) error { return b.pingErr }

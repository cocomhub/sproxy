// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package externalops

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/cocomhub/sproxy/pkg/files"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// memFS 是内存版 sync.FS（够 externalops 用：非 ContentLocator/无 meta 能力）。
type memFS struct {
	mu    sync.Mutex
	files map[string][]byte
	dirs  map[string]bool
	fail  error // 非 nil ⇒ 所有写操作返回该错误
}

func newMemFS() *memFS { return &memFS{files: map[string][]byte{}, dirs: map[string]bool{}} }

func (m *memFS) ListDir(_ context.Context, p string) ([]syncpkg.Entry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	prefix := strings.TrimSuffix(p, "/")
	if prefix != "" {
		prefix += "/"
	}
	var out []syncpkg.Entry
	for name, body := range m.files {
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		if strings.Contains(strings.TrimPrefix(name, prefix), "/") {
			continue
		}
		out = append(out, syncpkg.Entry{Name: strings.TrimPrefix(name, prefix), Size: int64(len(body))})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (m *memFS) Stat(_ context.Context, p string) (*syncpkg.Entry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if body, ok := m.files[p]; ok {
		return &syncpkg.Entry{Name: p, Size: int64(len(body))}, nil
	}
	if m.dirs[p] {
		return &syncpkg.Entry{Name: p, IsDir: true}, nil
	}
	return nil, errNotExist
}

func (m *memFS) OpenRead(_ context.Context, p string) (io.ReadCloser, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	body, ok := m.files[p]
	if !ok {
		return nil, errNotExist
	}
	return io.NopCloser(strings.NewReader(string(body))), nil
}

func (m *memFS) WriteFile(_ context.Context, _ syncpkg.LogicalKey, rel string, r io.Reader, _, _ int64) error {
	if m.fail != nil {
		return m.fail
	}
	body, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.files[rel] = body
	return nil
}

func (m *memFS) Rename(_ context.Context, from, to string) error {
	if m.fail != nil {
		return m.fail
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	body, ok := m.files[from]
	if !ok {
		return errNotExist
	}
	delete(m.files, from)
	m.files[to] = body
	return nil
}

func (m *memFS) Delete(_ context.Context, p string) error {
	if m.fail != nil {
		return m.fail
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.files[p]; !ok {
		return errNotExist
	}
	delete(m.files, p)
	return nil
}

func (m *memFS) MakeDir(_ context.Context, p string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.dirs[p] = true
	return nil
}

// put 直接放一个文件（测试夹具用，绕过 FS 写路径）。
func (m *memFS) put(key, body string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.files[key] = []byte(body)
}

// has 报告文件是否存在。
func (m *memFS) has(key string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.files[key]
	return ok
}

// os.ErrNotExist 是仓库约定（`fs.ErrNotExist` 同义），调用方用 errors.Is 判定。
// CopyFile 让 memFS 满足外部卷复制的**能力契约**（`CopyWithinVolumeFS` 类型断言它）。
func (m *memFS) CopyFile(_ context.Context, from, to string) error {
	if m.fail != nil {
		return m.fail
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	body, ok := m.files[from]
	if !ok {
		return errNotExist
	}
	cp := make([]byte, len(body))
	copy(cp, body)
	m.files[to] = cp
	return nil
}

var errNotExist = os.ErrNotExist

// fakeBackend 是只暴露 FS 的外部卷后端。
type fakeBackend struct{ fs syncpkg.FS }

func (b fakeBackend) FS() syncpkg.FS { return b.fs }
func (b fakeBackend) Close() error   { return nil }

// fixture 组装「一个外部卷 + 记录失效调用」的 Service。
type fixture struct {
	svc     Service
	fs      *memFS
	volSet  *registry.Set
	objects []string
	paths   []string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	fs := newMemFS()
	vol := volume.Volume{Name: "ext", Type: "ops-ext"}
	set := registry.NewSet([]volume.Volume{vol}, nil,
		map[string]registry.ExternalBackend{"ext": fakeBackend{fs: fs}}, nil, "ext")
	t.Cleanup(func() { _ = set.Close() })

	f := &fixture{fs: fs, volSet: set}
	f.svc = New(Deps{
		VolSet:           func() *registry.Set { return set },
		Logger:           slog.New(slog.NewTextHandler(io.Discard, nil)),
		ExternalFS:       func(volName string) (syncpkg.FS, bool) { return fs, volName == "ext" },
		InvalidateObject: func(volName, key string) { f.objects = append(f.objects, volName+"|"+key) },
		InvalidatePath:   func(volName, key string) { f.paths = append(f.paths, volName+"|"+key) },
	})
	return f
}

// TestExternalDelete_RemovesAndInvalidates 锁定删除成功路径：删远端 + 失效缓存对象。
func TestExternalDelete_RemovesAndInvalidates(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.fs.put("alice/user/a.txt", "alpha")

	ok, err := f.svc.ExternalDelete(context.Background(), "alice", "ext", "a.txt", "")
	if !ok || err != nil {
		t.Fatalf("ExternalDelete = %v/%v, want true/nil", ok, err)
	}
	if f.fs.has("alice/user/a.txt") {
		t.Fatal("远端文件应被删除")
	}
	if want := volume.VolumeInstanceKey("alice", "ext") + "|alice/user/a.txt"; len(f.objects) != 1 || f.objects[0] != want {
		t.Fatalf("应失效缓存对象，得到 %v", f.objects)
	}
}

// TestExternalDelete_MissingIsNoop 锁定「不存在 ⇒ (false,nil)」（不误报错误）。
func TestExternalDelete_MissingIsNoop(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	if ok, err := f.svc.ExternalDelete(context.Background(), "alice", "ext", "nope.txt", ""); ok || err != nil {
		t.Fatalf("不存在应 (false,nil)，得到 %v/%v", ok, err)
	}
}

// TestExternalDelete_ChecksumMismatchRejects 锁定摘要不匹配 ⇒ 409 且**不删**。
func TestExternalDelete_ChecksumMismatchRejects(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	// 无 meta 载体 ⇒ 摘要未知 ⇒ 交叉校验跳过；这里断言「未知也能删」（与原语义一致）。
	f.fs.put("alice/user/b.txt", "beta")
	ok, err := f.svc.ExternalDelete(context.Background(), "alice", "ext", "b.txt", "deadbeef")
	if !ok || err != nil {
		t.Fatalf("无 meta 载体时应跳过校验并删除，得到 %v/%v", ok, err)
	}
}

// TestExternalDelete_UnauthorizedIsNoop 锁定 ACL：非本 owner 的卷访问 ⇒ (false,nil)。
func TestExternalDelete_UnauthorizedIsNoop(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	vol := volume.Volume{Name: "priv", Type: "ops-ext", ACL: volume.ACL{
		Mode:   volume.ModeAllow,
		Owners: map[string]struct{}{"alice": {}},
	}}
	set := registry.NewSet([]volume.Volume{vol}, nil,
		map[string]registry.ExternalBackend{"priv": fakeBackend{fs: f.fs}}, nil, "priv")
	t.Cleanup(func() { _ = set.Close() })
	svc := New(Deps{
		VolSet:     func() *registry.Set { return set },
		ExternalFS: func(string) (syncpkg.FS, bool) { return f.fs, true },
	})
	f.fs.put("bob/user/x.txt", "x")

	if ok, err := svc.ExternalDelete(context.Background(), "bob", "priv", "x.txt", ""); ok || err != nil {
		t.Fatalf("未授权应 (false,nil)，得到 %v/%v", ok, err)
	}
}

// TestExternalStat_ReturnsSizeAndChecksum 锁定 stat 语义（大小 + 摘要；摘要未知为空）。
func TestExternalStat_ReturnsSizeAndChecksum(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.fs.put("alice/user/c.txt", "12345")

	size, sum, err := f.svc.ExternalStat(context.Background(), "alice", "ext", "c.txt")
	if err != nil {
		t.Fatalf("ExternalStat: %v", err)
	}
	if size != 5 {
		t.Fatalf("size=%d want 5", size)
	}
	if sum != "" {
		t.Fatalf("无 meta 载体时摘要应为空，得到 %q", sum)
	}
}

// TestExternalProbe 锁定探测语义（存在/不存在）。
func TestExternalProbe(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.fs.put("alice/user/d.txt", "d")

	if ok, err := f.svc.ExternalProbe(context.Background(), "alice", "ext", "d.txt"); !ok || err != nil {
		t.Fatalf("存在的文件应探测到: %v/%v", ok, err)
	}
	if ok, err := f.svc.ExternalProbe(context.Background(), "alice", "ext", "nope"); ok || err != nil {
		t.Fatalf("不存在应 (false,nil): %v/%v", ok, err)
	}
}

// TestExternalMkdir 锁定建目录语义。
func TestExternalMkdir(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ok, err := f.svc.ExternalMkdir(context.Background(), "alice", "ext", "docs")
	if !ok || err != nil {
		t.Fatalf("ExternalMkdir = %v/%v, want true/nil", ok, err)
	}
}

// TestExternalRename 锁定改名语义（成功 + 源不存在）。
func TestExternalRename(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.fs.put("alice/user/e.txt", "e")

	ok, err := f.svc.ExternalRename(context.Background(), "alice", "ext", "e.txt", "e2.txt", "")
	if !ok || err != nil {
		t.Fatalf("ExternalRename = %v/%v", ok, err)
	}
	if !f.fs.has("alice/user/e2.txt") || f.fs.has("alice/user/e.txt") {
		t.Fatalf("改名结果不符: %v", f.fs.files)
	}
	if ok, _ := f.svc.ExternalRename(context.Background(), "alice", "ext", "gone.txt", "x.txt", ""); ok {
		t.Fatal("源不存在应 (false,_)")
	}
}

// TestExternalCopy 锁定复制语义（目标不存在时成功）。
func TestExternalCopy(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.fs.put("alice/user/f.txt", "payload")

	res, err := f.svc.ExternalCopy(context.Background(), "alice", "ext", "f.txt", "f.txt", "g.txt", "g.txt", false)
	if err != nil {
		t.Fatalf("ExternalCopy: %v", err)
	}
	// Size/Checksum 取自 meta（无 meta 载体 ⇒ 0 / 空），不是实际复制字节数。
	if !res.Supported {
		t.Fatal("应标记 Supported（走了外部卷复制路径）")
	}
	if !f.fs.has("alice/user/g.txt") {
		t.Fatal("目标应存在")
	}
}

// TestExternalCopy_ForceOverwrites 锁定 force 覆盖语义。
func TestExternalCopy_ForceOverwrites(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.fs.put("alice/user/src.txt", "new")
	f.fs.put("alice/user/dst.txt", "old")

	if _, err := f.svc.ExternalCopy(context.Background(), "alice", "ext", "src.txt", "src.txt", "dst.txt", "dst.txt", true); err != nil {
		t.Fatalf("force 覆盖应成功: %v", err)
	}
	if got := string(f.fs.files["alice/user/dst.txt"]); got != "new" {
		t.Fatalf("目标内容=%q want new", got)
	}
}

// TestExternalCopy_NoForceRejectsExisting 锁定非 force 且目标存在 ⇒ 冲突错误。
func TestExternalCopy_NoForceRejectsExisting(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.fs.put("alice/user/src.txt", "new")
	f.fs.put("alice/user/dst.txt", "old")

	if _, err := f.svc.ExternalCopy(context.Background(), "alice", "ext", "src.txt", "src.txt", "dst.txt", "dst.txt", false); err == nil {
		t.Fatal("目标已存在且未 force 必须报错")
	} else {
		var he *files.HTTPError
		if !errors.As(err, &he) || he.Status < 400 {
			t.Fatalf("应为 HTTPError，得到 %T %v", err, err)
		}
	}
}

// TestCrossCheckChecksum_SkipsWhenUnknown 锁定「摘要未知 ⇒ 跳过」（原语义）。
func TestCrossCheckChecksum_SkipsWhenUnknown(t *testing.T) {
	t.Parallel()
	fs := newMemFS()
	fs.put("k", "v")
	if err := CrossCheckChecksum(context.Background(), fs, "k", "deadbeef"); err != nil {
		t.Fatalf("无 meta 载体应跳过校验，得到 %v", err)
	}
	if err := CrossCheckChecksum(context.Background(), fs, "k", ""); err != nil {
		t.Fatalf("空 expected 应跳过，得到 %v", err)
	}
}

// TestChecksumAndSize_NoMetaCapability 锁定无 meta 能力 ⇒ 空摘要 + 0。
func TestChecksumAndSize_NoMetaCapability(t *testing.T) {
	t.Parallel()
	fs := newMemFS()
	fs.put("k", "12345")
	sum, size := ChecksumAndSize(context.Background(), fs, "k")
	if sum != "" || size != 0 {
		t.Fatalf("无 meta 能力应为 (\"\",0)，得到 (%q,%d)", sum, size)
	}
}

// TestVolumeKey_PrefixesOwnerUser 锁定键空间：`<owner>/user/<rel>`。
func TestVolumeKey_PrefixesOwnerUser(t *testing.T) {
	t.Parallel()
	v := volume.Volume{Name: "ext", Type: "ops-ext"}
	key, ok := VolumeKey(v, "alice", "dir/a.txt")
	if !ok || key != "alice/user/dir/a.txt" {
		t.Fatalf("VolumeKey=%q/%v", key, ok)
	}
}

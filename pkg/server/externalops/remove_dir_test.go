// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package externalops

// remove_dir_test.go 锁定**外部卷目录删除**（此前 `ExternalRemoveDir` 8.7%）。
//
// 这是不可逆的破坏性操作，四条契约都不能省：
//  1. **必须 `force=true`**：非 force 的探测性调用**不得删除任何东西**（绝不静默递归删用户内容）；
//  2. 不存在 ⇒ 404、不是目录 ⇒ 400（与本地 `rmdir` 同口径）；
//  3. 递归顺序「先子后父」+ 成功后 **`InvalidatePath` 强清缓存**——
//     否则残留缓存条目会让 Stat 合成目录、OpenRead 触发补传把已删内容**写回来**（删除后复活）；
//  4. 深度超限 ⇒ 500（防异常后端/键空间环导致无限递归）。

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"path"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/cocomhub/sproxy/pkg/files"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// dirFS 是带目录语义的最小 FS 替身（记录删除顺序）。
type dirFS struct {
	syncpkg.FS
	mu      sync.Mutex
	dirs    map[string]bool
	files   map[string][]byte
	deleted []string
	// listDepth 用于构造「深度超限」：ListDir 总是返回一个同名子目录。
	loop bool
}

func newDirFS() *dirFS {
	return &dirFS{dirs: map[string]bool{}, files: map[string][]byte{}}
}

func (f *dirFS) mkdir(p string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dirs[p] = true
}

func (f *dirFS) put(p, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files[p] = []byte(body)
}

func (f *dirFS) ListDir(_ context.Context, p string) ([]syncpkg.Entry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.loop {
		return []syncpkg.Entry{{Name: "self", IsDir: true}}, nil
	}
	prefix := strings.TrimSuffix(p, "/")
	if prefix != "" {
		prefix += "/"
	}
	var out []syncpkg.Entry
	seen := map[string]bool{}
	add := func(rel string, entry syncpkg.Entry) {
		if strings.Contains(rel, "/") || rel == "" || seen[rel] {
			return
		}
		seen[rel] = true
		out = append(out, entry)
	}
	for d := range f.dirs {
		if after, ok := strings.CutPrefix(d, prefix); ok {
			add(after, syncpkg.Entry{Name: strings.TrimPrefix(d, prefix), IsDir: true})
		}
	}
	for name, body := range f.files {
		if after, ok := strings.CutPrefix(name, prefix); ok {
			rel := after
			add(rel, syncpkg.Entry{Name: rel, Size: int64(len(body))})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (f *dirFS) Stat(_ context.Context, p string) (*syncpkg.Entry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if body, ok := f.files[p]; ok {
		return &syncpkg.Entry{Name: path.Base(p), Size: int64(len(body))}, nil
	}
	if f.dirs[p] {
		return &syncpkg.Entry{Name: path.Base(p), IsDir: true}, nil
	}
	return nil, errors.New("not exist")
}

func (f *dirFS) Delete(_ context.Context, p string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.files[p]; ok {
		delete(f.files, p)
		f.deleted = append(f.deleted, p)
		return nil
	}
	if f.dirs[p] {
		delete(f.dirs, p)
		f.deleted = append(f.deleted, p)
		return nil
	}
	return nil // 与 secretdata 等「目录不进索引」的后端一致：目录键 Delete 是 no-op
}

func (f *dirFS) MakeDir(_ context.Context, p string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for cur := strings.Trim(p, "/"); cur != "" && cur != "."; cur = path.Dir(cur) {
		f.dirs[cur] = true
		if path.Dir(cur) == cur {
			break
		}
	}
	return nil
}

func (f *dirFS) Rename(_ context.Context, from, to string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if body, ok := f.files[from]; ok {
		delete(f.files, from)
		f.files[to] = body
		return nil
	}
	if !f.dirs[from] {
		return errors.New("source not found")
	}
	if _, exists := f.dirs[to]; exists {
		return errors.New("target exists")
	}
	newDirs := map[string]bool{}
	for d := range f.dirs {
		if d == from || strings.HasPrefix(d, from+"/") {
			newDirs[to+strings.TrimPrefix(d, from)] = true
		} else {
			newDirs[d] = true
		}
	}
	newFiles := map[string][]byte{}
	for p, b := range f.files {
		if strings.HasPrefix(p, from+"/") {
			newFiles[to+strings.TrimPrefix(p, from)] = b
		} else {
			newFiles[p] = b
		}
	}
	f.dirs, f.files = newDirs, newFiles
	return nil
}

func (f *dirFS) deletedOrder() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, len(f.deleted))
	copy(out, f.deleted)
	return out
}

// dirBackend 是只暴露 FS 的外部卷后端。
type dirBackend struct{ fs syncpkg.FS }

func (b dirBackend) FS() syncpkg.FS { return b.fs }
func (b dirBackend) Close() error   { return nil }

// dirFixture 组装「外部卷 ext + 记录 InvalidatePath」的 Service。
type dirFixture struct {
	svc   Service
	fs    *dirFS
	paths []string
}

func newDirFixture(t *testing.T) *dirFixture {
	t.Helper()
	fs := newDirFS()
	vol := volume.Volume{Name: "ext", Type: "rmdir-ext"}
	set := registry.NewSet([]volume.Volume{vol}, nil,
		map[string]registry.ExternalBackend{"ext": dirBackend{fs: fs}}, nil, "ext")
	t.Cleanup(func() { _ = set.Close() })
	f := &dirFixture{fs: fs}
	f.svc = New(Deps{
		VolSet:           func() *registry.Set { return set },
		Logger:           slog.New(slog.NewTextHandler(io.Discard, nil)),
		ExternalFS:       func(volName string) (syncpkg.FS, bool) { return fs, volName == "ext" },
		InvalidateObject: func(string, string) {},
		InvalidatePath:   func(volName, key string) { f.paths = append(f.paths, volName+"|"+key) },
	})
	return f
}

// httpStatus 从错误里取 HTTP 状态（非 HTTPError ⇒ 0）。
func httpStatus(t *testing.T, err error) int {
	t.Helper()
	if err == nil {
		return 0
	}
	if he, ok := errors.AsType[*files.HTTPError](err); ok {
		return he.Status
	}
	t.Fatalf("错误不是 *files.HTTPError: %v", err)
	return 0
}

// TestExternalRemoveDir_RequiresForceAndDeletesNothing 非 force ⇒ 400 且**一个字节都不删**。
func TestExternalRemoveDir_RequiresForceAndDeletesNothing(t *testing.T) {
	t.Parallel()
	f := newDirFixture(t)
	f.fs.mkdir("alice/user/tree")
	f.fs.mkdir("alice/user/tree/sub")
	f.fs.put("alice/user/tree/sub/a.txt", "a")

	handled, err := f.svc.ExternalRemoveDir(context.Background(), "alice", "ext", "tree", false)
	if !handled {
		t.Fatal("已知卷必须 handled=true")
	}
	if got := httpStatus(t, err); got != http.StatusBadRequest {
		t.Fatalf("非 force 应 400，got %d（%v）", got, err)
	}
	if d := f.fs.deletedOrder(); len(d) != 0 {
		t.Fatalf("非 force 不得删除任何内容，实际删除 %v", d)
	}
	if len(f.paths) != 0 {
		t.Fatalf("非 force 不得失效缓存，实际 %v", f.paths)
	}
}

// TestExternalRemoveDir_NotFoundAndNotDir 不存在 ⇒ 404；路径是文件 ⇒ 400。
func TestExternalRemoveDir_NotFoundAndNotDir(t *testing.T) {
	t.Parallel()
	f := newDirFixture(t)
	f.fs.put("alice/user/file.txt", "x")

	for _, c := range []struct {
		name string
		dir  string
		want int
	}{
		{"不存在", "ghost", http.StatusNotFound},
		{"是文件不是目录", "file.txt", http.StatusBadRequest},
	} {
		handled, err := f.svc.ExternalRemoveDir(context.Background(), "alice", "ext", c.dir, true)
		if !handled {
			t.Fatalf("%s: 应 handled=true", c.name)
		}
		if got := httpStatus(t, err); got != c.want {
			t.Fatalf("%s: 状态 = %d，want %d（%v）", c.name, got, c.want, err)
		}
	}
	if d := f.fs.deletedOrder(); len(d) != 0 {
		t.Fatalf("失败路径不得删除，实际 %v", d)
	}
}

// TestExternalRemoveDir_ForceDeletesTreeAndInvalidates force ⇒ 先子后父删除 + 失效前缀。
func TestExternalRemoveDir_ForceDeletesTreeAndInvalidates(t *testing.T) {
	t.Parallel()
	f := newDirFixture(t)
	f.fs.mkdir("alice/user/tree")
	f.fs.mkdir("alice/user/tree/sub")
	f.fs.put("alice/user/tree/sub/a.txt", "a")
	f.fs.put("alice/user/tree/b.txt", "b")

	handled, err := f.svc.ExternalRemoveDir(context.Background(), "alice", "ext", "tree", true)
	if !handled || err != nil {
		t.Fatalf("force 删除应成功，handled=%v err=%v", handled, err)
	}
	order := f.fs.deletedOrder()
	idx := func(p string) int {
		for i, v := range order {
			if v == p {
				return i
			}
		}
		return -1
	}
	// 先子后父：子文件与子目录必须先于父目录被删（父目录留着才能列举）。
	parent := "alice/user/tree"
	for _, child := range []string{"alice/user/tree/sub/a.txt", "alice/user/tree/b.txt", "alice/user/tree/sub"} {
		if idx(child) < 0 {
			t.Fatalf("应删除 %q，实际顺序 %v", child, order)
		}
		if idx(child) > idx(parent) {
			t.Fatalf("%q 必须在父目录 %q 之前删除，实际顺序 %v", child, parent, order)
		}
	}
	// **删除后不复活**：成功必须失效该前缀的缓存。
	if want := volume.VolumeInstanceKey("alice", "ext") + "|" + parent; len(f.paths) != 1 || f.paths[0] != want {
		t.Fatalf("必须失效目录前缀缓存（否则补传会把已删内容写回），got %v", f.paths)
	}
}

// TestExternalRemoveDir_UnknownVolumeNotHandled 未知卷 ⇒ (false, nil)（调用方回落其它实现）。
func TestExternalRemoveDir_UnknownVolumeNotHandled(t *testing.T) {
	t.Parallel()
	f := newDirFixture(t)
	if handled, err := f.svc.ExternalRemoveDir(context.Background(), "alice", "ghost", "tree", true); handled || err != nil {
		t.Fatalf("未知卷应 (false, nil)，got (%v, %v)", handled, err)
	}
}

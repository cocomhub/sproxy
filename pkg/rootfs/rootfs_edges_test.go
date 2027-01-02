// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package rootfs

// rootfs_edges_test.go 补齐本轮发现的边界分支（76.1%）：
//   - `rootRel`：空串 = 卷根（映射为 "."）而 "." 保持；
//   - `ListDir` / `Stat` / `OpenRead` / `WriteFile` 的 **ctx 取消**与**错误透传**；
//   - `Stat` 的「不存在 ⇒ (nil,nil)」（sync.FS 契约，不得返回 ErrNotExist）；
//   - `WriteFile` 的 mtime 落地、父目录为普通文件时的失败、以及读流中途失败；
//   - `EnsureDir` 的卷根 no-op 与同路径为文件时的失败。

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// errMidReader 先吐一段再报错（模拟读流中断）。
type errMidReader struct {
	data []byte
	sent bool
	err  error
}

func (r *errMidReader) Read(p []byte) (int, error) {
	if r.sent {
		return 0, r.err
	}
	r.sent = true
	n := copy(p, r.data)
	return n, nil
}

// TestRootRel_MapsEmptyToDot 锁定卷根映射：空串 ⇒ "."；"." 与普通路径原样。
func TestRootRel_MapsEmptyToDot(t *testing.T) {
	t.Parallel()
	if got := rootRel(""); got != "." {
		t.Errorf("rootRel(\"\") = %q，want \".\"", got)
	}
	if got := rootRel("."); got != "." {
		t.Errorf("rootRel(\".\") = %q，want \".\"", got)
	}
	if got := rootRel("user/a.txt"); got != "user/a.txt" {
		t.Errorf("rootRel 应原样返回，got %q", got)
	}
}

// TestRootFS_ListDir_ViewRootAndErrors 锁定 ListDir 的卷根（""）列目录、
// 扫描出来的目录条目带 MTime、不存在的目录报错，以及 ctx 取消。
func TestRootFS_ListDir_ViewRootAndErrors(t *testing.T) {
	t.Parallel()
	fs, _ := newPlainFS(t)
	ctx := context.Background()
	if err := fs.WriteFile(ctx, syncpkg.LogicalKey{}, "user/a.txt", strings.NewReader("12345"), 5, 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	// 卷根（""）列目录：应列出 user 目录（说明 rootRel 把 "" 映射成 "." 生效）。
	es, err := fs.ListDir(ctx, "")
	if err != nil {
		t.Fatalf("ListDir(\"\"): %v", err)
	}
	var foundUser bool
	for _, e := range es {
		if e.Name == "user" {
			foundUser = true
			if !e.IsDir {
				t.Errorf("user 应是目录条目: %+v", e)
			}
			if e.MTime == 0 {
				t.Errorf("目录条目应带 MTime: %+v", e)
			}
			if e.Path != "user" {
				t.Errorf("目录条目 Path 应为相对路径 user，got %q", e.Path)
			}
		}
	}
	if !foundUser {
		t.Fatalf("ListDir(\"\") 应列出 user，got %+v", es)
	}

	// 列子目录：文件条目 Size 用用户可见长度（明文）。
	if es2, lerr := fs.ListDir(ctx, "user"); lerr != nil {
		t.Fatalf("ListDir(user): %v", lerr)
	} else {
		ok := false
		for _, e := range es2 {
			if e.Name == "a.txt" {
				ok = true
				if e.Size != 5 || e.Path != "user/a.txt" || e.IsDir {
					t.Errorf("文件条目不符: %+v", e)
				}
			}
		}
		if !ok {
			t.Fatalf("ListDir(user) 应含 a.txt，got %+v", es2)
		}
	}

	// 不存在目录 ⇒ 报错（区分于「空目录」）。
	if _, lerr := fs.ListDir(ctx, "nope"); lerr == nil {
		t.Error("列不存在目录应报错")
	}
	// ctx 取消 ⇒ 立即返回错误。
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, cerr := fs.ListDir(canceled, ""); cerr == nil {
		t.Error("ctx 取消时 ListDir 应报错")
	}
}

// TestRootFS_StatAndOpenRead_Edges 锁定 Stat/OpenRead 的错误与边界：
// 不存在 ⇒ (nil,nil)（契约）；卷根 Stat 是目录；ctx 取消报错；OpenRead 缺失报错。
func TestRootFS_StatAndOpenRead_Edges(t *testing.T) {
	t.Parallel()
	fs, _ := newPlainFS(t)
	ctx := context.Background()

	if e, err := fs.Stat(ctx, "missing.txt"); e != nil || err != nil {
		t.Fatalf("Stat 不存在应 (nil,nil)，got %+v / %v", e, err)
	}
	// 卷根 Stat：目录条目，Name 为 "."（path.Base(".") 的自然结果）。
	if e, err := fs.Stat(ctx, ""); err != nil || e == nil || !e.IsDir {
		t.Fatalf("Stat(\"\") 应是目录: %+v / %v", e, err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := fs.Stat(canceled, "x"); err == nil {
		t.Error("ctx 取消时 Stat 应报错")
	}
	if _, err := fs.OpenRead(canceled, "x"); err == nil {
		t.Error("ctx 取消时 OpenRead 应报错")
	}
	if _, err := fs.OpenRead(ctx, "missing.txt"); err == nil {
		t.Error("OpenRead 缺失文件应报错")
	}
}

// TestRootFS_WriteFile_Edges 锁定 WriteFile 的失败与时间戳分支：
// ctx 取消 / 父目录被普通文件占住 ⇒ 报错；mtime>0 ⇒ 落盘后保留；读流中途失败 ⇒ 报错。
func TestRootFS_WriteFile_Edges(t *testing.T) {
	t.Parallel()
	fs, root := newPlainFS(t)
	ctx := context.Background()

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := fs.WriteFile(canceled, syncpkg.LogicalKey{}, "user/x.txt", strings.NewReader("x"), 1, 0); err == nil {
		t.Error("ctx 取消时 WriteFile 应报错")
	}

	// 父目录被普通文件占住 ⇒ MkdirAll 失败（ReportWrite 报错，不静默成功）。
	if err := fs.WriteFile(ctx, syncpkg.LogicalKey{}, "user/blocker", strings.NewReader("b"), 1, 0); err != nil {
		t.Fatalf("准备 blocker 失败: %v", err)
	}
	if err := fs.WriteFile(ctx, syncpkg.LogicalKey{}, "user/blocker/child.txt", strings.NewReader("c"), 1, 0); err == nil {
		t.Error("父路径是普通文件时应报错")
	}

	// mtime>0 ⇒ 落盘后保留（best-effort Chtimes）。
	mt := time.Now().Add(-2 * time.Hour)
	if err := fs.WriteFile(ctx, syncpkg.LogicalKey{}, "user/mt.txt", strings.NewReader("hello"), 5, mt.UnixNano()); err != nil {
		t.Fatalf("WriteFile(mtime): %v", err)
	}
	e, serr := fs.Stat(ctx, "user/mt.txt")
	if serr != nil || e == nil {
		t.Fatalf("Stat(mt): %+v / %v", e, serr)
	}
	if got := e.MTime; got == 0 || absInt64(got-mt.UnixNano()) > int64(time.Second) {
		t.Errorf("mtime 未保留: got=%d want=%d", got, mt.UnixNano())
	}
	// 底层文件确实是明文内容（非加密卷）。
	full := filepath.Join(root.AbsPath(), "user", "mt.txt")
	raw, rerr := os.ReadFile(full)
	if rerr != nil || string(raw) != "hello" {
		t.Errorf("落盘内容不符: %q / %v", raw, rerr)
	}

	// 读流中途失败 ⇒ 返回错误（不得报告成功）。
	boom := errors.New("source boom")
	if err := fs.WriteFile(ctx, syncpkg.LogicalKey{}, "user/fail.txt", &errMidReader{data: []byte("ab"), err: boom}, -1, 0); err == nil || !errors.Is(err, boom) {
		t.Errorf("读流失败应报错，got %v", err)
	}
}

// absInt64 返回 int64 的绝对值（时间戳比较用）。
func absInt64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

// TestEnsureDir_ViewRootNoopAndError 锁定 EnsureDir：卷根（"" / "."）no-op（os.Root.MkdirAll(".")
// 会报「已存在」）；普通路径建目录；同名文件占位时报错。
func TestEnsureDir_ViewRootNoopAndError(t *testing.T) {
	t.Parallel()
	root, err := storage.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	t.Cleanup(func() { _ = root.Close() })
	if err := EnsureDir(root, "", 0o755); err != nil {
		t.Errorf("空 rel 应 no-op，got %v", err)
	}
	if err := EnsureDir(root, ".", 0o755); err != nil {
		t.Errorf("\".\" 应 no-op，got %v", err)
	}
	if err := EnsureDir(root, "user/dir", 0o755); err != nil {
		t.Errorf("普通目录应创建成功，got %v", err)
	}
	// 同名文件占位 ⇒ 建目录失败。
	f, werr := root.OpenFile("placeholder", os.O_CREATE|os.O_WRONLY, 0o644)
	if werr != nil {
		t.Fatalf("OpenFile placeholder: %v", werr)
	}
	_ = f.Close()
	if err := EnsureDir(root, "placeholder", 0o755); err == nil {
		t.Error("同名文件占位时建目录应报错")
	}
}

var _ io.Reader = (*errMidReader)(nil)

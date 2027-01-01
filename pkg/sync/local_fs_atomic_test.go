// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sync

// local_fs_atomic_test.go 覆盖 LocalFS 两条原子写路径的**失败/边界分支**：
// writeFileAtomic（48%）与 writeIfAbsentToTmp（45.5%）此前只测了成功路径。
// 契约：任何失败都必须**清理同目录 tmp**（绝不把头写目标留在盘上），ctx 取消要能被
// 中途打断（大文件上传取消时不得写完整个流）。

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// errAfterReader 先吐 n 字节然后报错（模拟网络/磁盘读失败）。
type errAfterReader struct {
	data []byte
	done bool
	err  error
}

func (r *errAfterReader) Read(p []byte) (int, error) {
	if r.done {
		return 0, r.err
	}
	n := copy(p, r.data)
	r.done = true
	return n, nil
}

// noTmpLeftovers 断言目录里没有 `.tmp-*` 残留（原子写失败必须清理）。
func noTmpLeftovers(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp-") {
			t.Fatalf("原子写后残留 tmp 文件: %s", e.Name())
		}
	}
}

// TestLocalFS_WriteFileAtomic_FailureCleansTmp 锁定 writeFileAtomic 的三条失败分支：
// 读流失败 / 写前 ctx 取消 / mtime 非法（负纳秒仍可设，改用「目标目录不存在」不可达；
// 这里只测可达的两条 + mtime 成功路径）。
func TestLocalFS_WriteFileAtomic_FailureCleansTmp(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	l := NewLocalFS(root, nil)

	// ① 读流中途失败 ⇒ 报错且不留 tmp、不留半写目标。
	srcErr := errors.New("读源失败")
	if err := l.WriteFile(ctx, LogicalKey{}, "fail.bin", &errAfterReader{data: []byte("part"), err: srcErr}, -1, 0); !errors.Is(err, srcErr) {
		t.Fatalf("读流失败应上抛，got %v", err)
	}
	if _, serr := os.Stat(filepath.Join(root, "fail.bin")); !os.IsNotExist(serr) {
		t.Fatalf("失败后不得留下目标文件: %v", serr)
	}
	noTmpLeftovers(t, root)

	// ② 写前 ctx 已取消 ⇒ 报错。
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := l.WriteFile(canceled, LogicalKey{}, "cancel.bin", strings.NewReader("x"), 1, 0); err == nil {
		t.Fatal("ctx 取消时 WriteFile 应报错")
	}
	noTmpLeftovers(t, root)

	// ③ mtime 非 0 ⇒ 落盘后保留（与 OpenWriterAt.Close 同语义）。
	mt := time.Now().Add(-3 * time.Hour).UnixNano()
	if err := l.WriteFile(ctx, LogicalKey{}, "mt.bin", strings.NewReader("abc"), 3, mt); err != nil {
		t.Fatalf("WriteFile(mtime): %v", err)
	}
	fi, serr := os.Stat(filepath.Join(root, "mt.bin"))
	if serr != nil {
		t.Fatalf("Stat: %v", serr)
	}
	if fi.ModTime().UnixNano() != mt {
		t.Errorf("mtime 未保留: got %d want %d", fi.ModTime().UnixNano(), mt)
	}
	noTmpLeftovers(t, root)
}

// TestLocalFS_WriteIfAbsent_EdgeCases 补 WriteIfAbsent 的边界分支：
// ctx 取消 / 非法路径 / 读流失败（不留 tmp）/ mtime 保留 / 深层父目录自动建。
func TestLocalFS_WriteIfAbsent_EdgeCases(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	l := NewLocalFS(root, nil)

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := l.WriteIfAbsent(canceled, "a.txt", strings.NewReader("x"), 1, 0); err == nil {
		t.Error("ctx 取消应报错")
	}
	if _, err := l.WriteIfAbsent(ctx, "../escape.txt", strings.NewReader("x"), 1, 0); err == nil {
		t.Error("路径穿越必须拒绝")
	}

	// 读流失败 ⇒ (false, err)，不留 tmp 也不留目标。
	srcErr := errors.New("source broken")
	if ok, err := l.WriteIfAbsent(ctx, "fail.bin", &errAfterReader{data: []byte("p"), err: srcErr}, -1, 0); !errors.Is(err, srcErr) || ok {
		t.Fatalf("读流失败应 (false, err)，got ok=%v err=%v", ok, err)
	}
	if _, serr := os.Stat(filepath.Join(root, "fail.bin")); !os.IsNotExist(serr) {
		t.Fatalf("失败后不得留下目标: %v", serr)
	}
	noTmpLeftovers(t, root)

	// 深层父目录自动创建 + mtime 保留 + 再次写被原子拒绝。
	mt := time.Now().Add(-time.Hour).UnixNano()
	ok, err := l.WriteIfAbsent(ctx, "deep/dir/file.bin", strings.NewReader("payload"), 7, mt)
	if err != nil || !ok {
		t.Fatalf("深层路径应能写: ok=%v err=%v", ok, err)
	}
	fi, serr := os.Stat(filepath.Join(root, "deep", "dir", "file.bin"))
	if serr != nil || fi.ModTime().UnixNano() != mt {
		t.Fatalf("mtime 未保留: fi=%v err=%v", fi, serr)
	}
	if ok2, err2 := l.WriteIfAbsent(ctx, "deep/dir/file.bin", strings.NewReader("other"), 5, 0); err2 != nil || ok2 {
		t.Fatalf("已存在应 (false,nil)，got ok=%v err=%v", ok2, err2)
	}
	noTmpLeftovers(t, filepath.Join(root, "deep", "dir"))
}

// TestLocalFS_RootRealPath_CreatesMissingRoot 锁定 rootRealPath 的「Root 尚不存在」分支：
// 先 MkdirAll 再 EvalSymlinks（否则 Windows 8.3 短名会让 confine 误判越界），并缓存结果。
func TestLocalFS_RootRealPath_CreatesMissingRoot(t *testing.T) {
	t.Parallel()
	missing := filepath.Join(t.TempDir(), "not-yet-created")
	l := NewLocalFS(missing, nil)
	got := l.rootRealPath()
	if got == "" {
		t.Fatal("rootRealPath 不得返回空串")
	}
	if _, serr := os.Stat(missing); serr != nil {
		t.Fatalf("rootRealPath 应先建出 root: %v", serr)
	}
	if second := l.rootRealPath(); second != got {
		t.Errorf("rootRealPath 应缓存，got %q → %q", got, second)
	}
	// 有了真实 root 后写入应正常（confine 不再误判越界）。
	if err := l.WriteFile(context.Background(), LogicalKey{}, "a.txt", strings.NewReader("ok"), 2, 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
}

var _ io.Reader = (*errAfterReader)(nil)

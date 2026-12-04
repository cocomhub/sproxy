// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// copy_inflight_test.go 钉住「同卷复制在锁外上传期间必须登记在途写」（2026-12-04 反向审计）。
//
// 不变量：`pruneEmptyDirsLocked`（删除触发的空目录回收）只保证「删除那一刻目录为空」，
// 判据是 `s.index`/`s.dirs`；锁外上传期间的容器在索引里还没有条目 ⇒ 会被当成空目录回收。
// `writesInFlight > 0` 时删除/GC 一律不回收容器。
//
// 历史缺口：2026-10-21 的 P0 修复只覆盖了 `writeFile`（beginWrite 登记）。`CopyFile` 同样是
// 「锁外上传分块/meta → 锁内提交」，但**不登记** ⇒ 复制期间删除同目录最后一个文件会把该目录
// 的容器连同正在上传的内容一起回收 ⇒ 提交出幽灵条目（或直接失败）。

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// gatedWriteFS 在 armed 后把第一次 WriteFile 卡住，直到 release 关闭（用于稳定复现竞态窗口）。
type gatedWriteFS struct {
	syncpkg.FS
	armed   atomic.Bool
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (g *gatedWriteFS) WriteFile(ctx context.Context, key syncpkg.LogicalKey, p string, r io.Reader, size, mtime int64) error {
	if g.armed.Load() {
		g.once.Do(func() { close(g.started) })
		<-g.release
	}
	return g.FS.WriteFile(ctx, key, p, r, size, mtime)
}

func newGatedFS(t *testing.T) (*SecretdataFS, *gatedWriteFS) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "backing")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	g := &gatedWriteFS{
		FS:      syncpkg.NewLocalFS(root, nil),
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	fs, err := NewFS(g, Options{
		Secret:    []byte("test-secret-key-000"),
		Algorithm: testAlgo,
		Block:     shardseal.BlockPolicy{Mode: "random", Min: 64, Max: 128},
		TempDir:   t.TempDir(),
	})
	if err != nil {
		t.Fatalf("NewFS: %v", err)
	}
	return fs, g
}

// TestCopyFile_RegistersInflightDuringUpload 锁定「复制期间 writesInFlight > 0」这一不变量，
// 并断言并发删除同目录最后一个文件**不会**把该目录回收掉。
func TestCopyFile_RegistersInflightDuringUpload(t *testing.T) {
	t.Parallel()
	fs, gate := newGatedFS(t)
	ctx := context.Background()
	writeContent(t, fs, ctx, "d1/src.bin", 4096)
	writeContent(t, fs, ctx, "d2/victim.bin", 2048)

	gate.armed.Store(true)
	errCh := make(chan error, 1)
	go func() {
		errCh <- fs.CopyFile(ctx, "d1/src.bin", "d2/copy.bin")
	}()
	<-gate.started // 复制已进入锁外上传窗口

	fs.mu.Lock()
	inflight := fs.writesInFlight
	fs.mu.Unlock()
	if inflight <= 0 {
		close(gate.release)
		<-errCh
		t.Fatal("复制在锁外上传期间必须登记 writesInFlight（否则空目录回收会删掉目标容器）")
	}

	// 并发删除 d2 的最后一个文件 ⇒ 目录在索引里变空 ⇒ prune 会尝试回收 d2 容器。
	if derr := fs.Delete(ctx, "d2/victim.bin"); derr != nil {
		close(gate.release)
		<-errCh
		t.Fatalf("并发删除失败: %v", derr)
	}
	// 目录映射必须仍在（prune 一旦回收容器会连 `dirSegs` 一起注销 ⇒ 该目录在会话内消失，
	// 复制随后提交到不存在的容器 ⇒ 幽灵条目）。直接断映射，才抓得住「prune 忽略在途写」。
	fs.mu.Lock()
	seg := fs.dirSegs["d2"]
	fs.mu.Unlock()
	if seg == "" {
		close(gate.release)
		<-errCh
		t.Fatal("复制进行中删除同目录最后一个文件，不得把目录容器回收掉（dirSegs 被注销）")
	}

	close(gate.release)
	if cerr := <-errCh; cerr != nil {
		t.Fatalf("复制应成功: %v", cerr)
	}
	got := readAll(t, fs, ctx, "d2/copy.bin")
	if len(got) != 4096 {
		t.Fatalf("副本内容应为 4096 字节，got %d", len(got))
	}
}

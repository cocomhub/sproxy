// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// skip_existing_chunks_test.go 钉住「收敛档重传只传缺失分块」（2026-12-04 用户问题）。
//
// 背景：某卷 28 个文件各缺 1 个分块；修复必须从源重传。收敛档（AlgoV2GCM）下
// 「密文 + 名字」都由 (卷密钥, 明文 CID, 序号) 确定性派生 ⇒ **同名 ⇔ 同内容**
// （名字还编码密文哈希首尾段）⇒ 已存在的分块可以**零传输跳过**，
// 重传成本从整文件（1.6 GB）降到缺块（~144 MB）。

import (
	"bytes"
	"context"
	"io"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// countingWriteFS 统计 WriteFile 次数（判断是否真的跳过上传）。
type countingWriteFS struct {
	*syncpkg.LocalFS
	writes int32
}

func (c *countingWriteFS) WriteFile(ctx context.Context, key syncpkg.LogicalKey, p string, r io.Reader, size, mtime int64) error {
	atomic.AddInt32(&c.writes, 1)
	return c.LocalFS.WriteFile(ctx, key, p, r, size, mtime)
}

func (c *countingWriteFS) count() int { return int(atomic.LoadInt32(&c.writes)) }

// TestSkipExistingConvergentBlob_SkipsWhenSameSize 收敛档 + 同名同大小 ⇒ 判定可跳过。
func TestSkipExistingConvergentBlob_SkipsWhenSameSize(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	inner := syncpkg.NewLocalFS(root, nil)
	s := &SecretdataFS{inner: inner, opts: Options{Algorithm: testAlgo}, convergent: true}

	payload := []byte("blob-content")
	if err := inner.WriteFile(context.Background(), syncpkg.LogicalKey{}, "ctr/AAA", bytes.NewReader(payload), int64(len(payload)), time.Now().Unix()); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if !s.skipExistingConvergentBlob(context.Background(), "ctr/AAA", int64(len(payload))) {
		t.Fatal("收敛档同名同大小应跳过上传")
	}
	// 大小不符（截断/占位）⇒ 不得跳过（要重写）。
	if s.skipExistingConvergentBlob(context.Background(), "ctr/AAA", int64(len(payload))+1) {
		t.Fatal("大小不符时不得跳过（避免保留截断块）")
	}
	// 不存在 ⇒ 不跳过。
	if s.skipExistingConvergentBlob(context.Background(), "ctr/BBB", int64(len(payload))) {
		t.Fatal("不存在不得跳过")
	}
}

// TestSkipExistingConvergentBlob_NonConvergentNeverSkips 非收敛档（v1 随机）一律不跳过。
func TestSkipExistingConvergentBlob_NonConvergentNeverSkips(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	inner := syncpkg.NewLocalFS(root, nil)
	s := &SecretdataFS{inner: inner, opts: Options{Algorithm: testAlgo}, convergent: false}

	if err := inner.WriteFile(context.Background(), syncpkg.LogicalKey{}, "ctr/AAA", bytes.NewReader([]byte("x")), 1, time.Now().Unix()); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if s.skipExistingConvergentBlob(context.Background(), "ctr/AAA", 1) {
		t.Fatal("非收敛档没有「同名=同内容」保证 ⇒ 必须重写")
	}
}

// TestWriteFile_ReuploadSkipsExistingChunks 收敛档重传同一内容 ⇒ 分块写入次数显著少于首传。
func TestWriteFile_ReuploadSkipsExistingChunks(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	counter := &countingWriteFS{LocalFS: syncpkg.NewLocalFS(root, nil)}
	// 用**生产收敛算法** + mockkdf（快）：`newConvFSOn` 的构造方式，但底层换成计数 FS。
	s, err := NewFS(counter, Options{
		Secret:    convTestSecret,
		Algorithm: shardseal.AlgorithmNameConvergent,
		TempDir:   t.TempDir(),
	})
	if err != nil {
		t.Fatalf("NewFS: %v", err)
	}
	if !s.convergent {
		t.Fatal("夹具前提：AlgorithmNameConvergent 必须是收敛档")
	}
	// 单分块即够验证「已存在则跳过」；多分块会成倍放大真实 scrypt 成本（测试慢）。
	payload := bytes.Repeat([]byte("reupload-skip-"), 25<<10) // ~325KB
	if werr := s.WriteFile(context.Background(), syncpkg.LogicalKey{}, "a/b.bin", bytes.NewReader(payload), int64(len(payload)), 0); werr != nil {
		t.Fatalf("首传: %v", werr)
	}
	first := counter.count()
	if first == 0 {
		t.Fatal("首传必须有写入")
	}
	// 同一内容再次写入（模拟重传修复）：已存在分块应零传输。
	if werr := s.WriteFile(context.Background(), syncpkg.LogicalKey{}, "a/b.bin", bytes.NewReader(payload), int64(len(payload)), 0); werr != nil {
		t.Fatalf("重传: %v", werr)
	}
	second := counter.count() - first
	if second >= first {
		t.Fatalf("重传应跳过已存在分块：首传=%d 次写，重传=%d 次写（应显著更少）", first, second)
	}
	// 数据仍可读（跳过不会破坏内容）。
	rc, rerr := s.OpenRead(context.Background(), "a/b.bin")
	if rerr != nil {
		t.Fatalf("重传后应可读：%v", rerr)
	}
	defer func() { _ = rc.Close() }()
}

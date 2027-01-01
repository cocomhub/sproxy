// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cloudtasks

import (
	"archive/tar"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
)

// TestWriteArchiveGz_ConcurrentSameTargetUsesDistinctParts 锁定归档工作文件必须按请求隔离：
// 旧实现所有写者共用 `<rel>.part`（O_TRUNC）⇒ 并发归档同一目标时互相截断/覆盖同一 inode；
// 即使 commit 用 Link no-clobber，胜者 checksum 仍可能对应被败者混写后的内容（损坏归档）。
func TestWriteArchiveGz_ConcurrentSameTargetUsesDistinctParts(t *testing.T) {
	t.Parallel()
	root := openArchiveTestRoot(t)
	if err := root.MkdirAll("out", 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	const rel = "out/same.tar.gz"
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	type result struct {
		sum string
		err error
	}
	resCh := make(chan result, 2)
	add := func(tw *tar.Writer) error {
		started <- struct{}{}
		<-release
		_ = tw
		return nil
	}
	for range 2 {
		go func() {
			sum, err := writeArchiveGz(root, rel, add)
			resCh <- result{sum: sum, err: err}
		}()
	}
	<-started
	<-started
	entries, err := root.ReadDir("out")
	if err != nil {
		close(release)
		t.Fatalf("ReadDir: %v", err)
	}
	partCount := 0
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
		if strings.HasPrefix(e.Name(), "same.tar.gz.part") {
			partCount++
		}
	}
	close(release)
	r1 := <-resCh
	r2 := <-resCh
	if partCount != 2 {
		t.Fatalf("并发归档必须各自使用独立 .part 工作文件，got %d 个：%v", partCount, names)
	}
	var okSum string
	success, exists := 0, 0
	for _, r := range []result{r1, r2} {
		switch {
		case r.err == nil:
			success++
			okSum = r.sum
		case errors.Is(r.err, errArchiveExists):
			exists++
		default:
			t.Fatalf("意外错误: %v", r.err)
		}
	}
	if success != 1 || exists != 1 {
		t.Fatalf("并发同一目标必须 1 成功 + 1 errArchiveExists，got success=%d exists=%d (errs: %v / %v)",
			success, exists, r1.err, r2.err)
	}
	f, oerr := root.OpenFile(rel, os.O_RDONLY, 0)
	if oerr != nil {
		t.Fatalf("打开最终归档: %v", oerr)
	}
	data, rerr := io.ReadAll(f)
	_ = f.Close()
	if rerr != nil {
		t.Fatalf("读取最终归档: %v", rerr)
	}
	sum := sha256.Sum256(data)
	if got := hex.EncodeToString(sum[:]); got != okSum {
		t.Fatalf("最终归档 checksum=%s，成功响应 checksum=%s（并发工作文件互写）", got, okSum)
	}
}

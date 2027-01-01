// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumeexport

import (
	"archive/tar"
	"bytes"
	"strings"
	"testing"
)

// TestReadImportManifest_RejectsOversizeBeforeReading 锁定 manifest.json 内存上限：
// 条目内容流式落盘上限 maxImportEntryBytes(1GiB) 不能直接套在 manifest（整段读入内存）
// 上——否则恶意 tar 声明 1GiB manifest.json 可让服务端 OOM；超限必须在分配/读取前拒绝。
func TestReadImportManifest_RejectsOversizeBeforeReading(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{
		Name: "manifest.json", Mode: 0o644, Size: 64<<20 + 1,
	}); err != nil {
		t.Fatalf("WriteHeader: %v", err)
	}
	_ = tw.Close()
	tr := tar.NewReader(&buf)
	hdr, err := tr.Next()
	if err != nil {
		t.Fatalf("Next: %v", err)
	}
	_, rerr := readImportManifest(tr, hdr.Size)
	if rerr == nil || !strings.Contains(rerr.Error(), "超过上限") {
		t.Fatalf("超大 manifest 必须拒绝并报超过上限，got %v", rerr)
	}
}

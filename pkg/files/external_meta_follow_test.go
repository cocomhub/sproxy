// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// external_meta_follow_test.go 钉住「外部卷写同卷侧车 meta」
// （2026-12 用户裁定：**meta 必须跟随数据**——否则文件在远端、元数据只在服务器本地，
// 本地数据清理/重建后元数据（含标签）即丢失）。

import (
	"context"
	"testing"

	"github.com/cocomhub/sproxy/pkg/files/meta"
	"github.com/cocomhub/sproxy/pkg/testutil"
)

// TestWriteExternalMetaSidecar_ValidSingleChunk 复用整文件 SHA-256 产出**合法**单块 meta。
func TestWriteExternalMetaSidecar_ValidSingleChunk(t *testing.T) {
	t.Parallel()
	sink := newFakeExternalSink()
	s := &Service{}
	body := "external-meta-follow"
	sum := sha256Hex([]byte(body))

	s.writeExternalMetaSidecar(context.Background(), testutil.DiscardLogger(), sink,
		"user/x.txt", sum, int64(len(body)), 0)

	sink.mu.Lock()
	raw, ok := sink.files[meta.MetaPath("user/x.txt")]
	sink.mu.Unlock()
	if !ok {
		t.Fatalf("应写同卷 meta %q", meta.MetaPath("user/x.txt"))
	}
	fm, uerr := meta.Unmarshal(raw)
	if uerr != nil {
		t.Fatalf("meta 应通过 Unmarshal/Validate: %v", uerr)
	}
	if fm.TotalSHA256 != sum {
		t.Fatalf("TotalSHA256 = %q, want %q（必须复用上传时算好的哈希，不额外读一遍）", fm.TotalSHA256, sum)
	}
	if fm.Size != int64(len(body)) {
		t.Fatalf("Size = %d, want %d", fm.Size, int64(len(body)))
	}
	if len(fm.Chunks) != 1 || fm.Chunks[0].Size != int64(len(body)) {
		t.Fatalf("应为单块 meta, got %d 块", len(fm.Chunks))
	}
	// 父目录必须先建（MakeDir 调用）。
	if len(sink.dirs) == 0 {
		t.Fatal("写 meta 前应创建父目录")
	}
}

// TestWriteExternalMetaSidecar_EmptyFile 空文件：合法形态是**无分块**（Validate 语义）。
func TestWriteExternalMetaSidecar_EmptyFile(t *testing.T) {
	t.Parallel()
	sink := newFakeExternalSink()
	s := &Service{}
	emptySum := sha256Hex(nil)

	s.writeExternalMetaSidecar(context.Background(), testutil.DiscardLogger(), sink, "user/e.bin", emptySum, 0, 0)

	sink.mu.Lock()
	raw, ok := sink.files[meta.MetaPath("user/e.bin")]
	sink.mu.Unlock()
	if !ok {
		t.Fatal("空文件也应写 meta")
	}
	fm, uerr := meta.Unmarshal(raw)
	if uerr != nil {
		t.Fatalf("空文件 meta 应合法: %v", uerr)
	}
	if len(fm.Chunks) != 0 {
		t.Fatalf("空文件不应有分块, got %d", len(fm.Chunks))
	}
}

// TestWriteExternalMetaSidecar_SkipWhenNoChecksum 无 checksum（异常路径）⇒ 跳过，不写坏 meta。
func TestWriteExternalMetaSidecar_SkipWhenNoChecksum(t *testing.T) {
	t.Parallel()
	sink := newFakeExternalSink()
	s := &Service{}
	s.writeExternalMetaSidecar(context.Background(), testutil.DiscardLogger(), sink, "user/n.txt", "", 1, 0)
	sink.mu.Lock()
	defer sink.mu.Unlock()
	if len(sink.files) != 0 {
		t.Fatalf("无 checksum 时不应写 meta, got %v", sink.files)
	}
}

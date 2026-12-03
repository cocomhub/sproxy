// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sync

import (
	"bytes"
	"crypto/md5" //nolint:gosec // 测试向量
	"crypto/sha256"
	"encoding/hex"
	"io"
	"testing"
)

// TestWriteDigest_MatchesReference 三份摘要都必须与独立计算一致（含跨块边界）。
func TestWriteDigest_MatchesReference(t *testing.T) {
	t.Parallel()
	// 跨 2 个完整块 + 1 个不足块：验证块边界切分。
	size := int(BlockMD5Size)*2 + 12345
	data := make([]byte, size)
	for i := range data {
		data[i] = byte(i*31 + 7)
	}
	d := NewWriteDigest()
	if _, err := io.Copy(d.Writer(), bytes.NewReader(data)); err != nil {
		t.Fatalf("写入摘要器：%v", err)
	}
	gotSHA, gotMD5, blocks, gotSize := d.Result()

	wantSHA := sha256.Sum256(data)
	wantMD5 := md5.Sum(data) //nolint:gosec // 测试向量
	if gotSHA != hex.EncodeToString(wantSHA[:]) {
		t.Fatalf("sha256 不符")
	}
	if gotMD5 != hex.EncodeToString(wantMD5[:]) {
		t.Fatalf("md5 不符（baidupcs ETag 判据依赖它）")
	}
	if gotSize != int64(size) {
		t.Fatalf("size=%d want=%d", gotSize, size)
	}
	if len(blocks) != 3 {
		t.Fatalf("块数=%d want=3（2 整块 + 1 尾块）", len(blocks))
	}
	// 逐块 md5 必须与按 BlockMD5Size 切分独立计算一致。
	for i := range 3 {
		lo := i * int(BlockMD5Size)
		hi := min(lo+int(BlockMD5Size), size)
		want := md5.Sum(data[lo:hi]) //nolint:gosec // 测试向量
		if blocks[i] != hex.EncodeToString(want[:]) {
			t.Fatalf("块 %d md5 不符", i)
		}
	}
}

// TestWriteDigest_SmallFileNoBlockSplit 小文件 = 1 块（末块封尾）。
func TestWriteDigest_SmallFileNoBlockSplit(t *testing.T) {
	t.Parallel()
	data := []byte("small")
	d := NewWriteDigest()
	if _, err := d.Writer().Write(data); err != nil {
		t.Fatalf("写入：%v", err)
	}
	_, _, blocks, size := d.Result()
	if size != int64(len(data)) || len(blocks) != 1 {
		t.Fatalf("size=%d blocks=%d want 5/1", size, len(blocks))
	}
}

// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// chunk_repair_fresh_test.go 钉住「v1 随机档也能只修缺失分块」（2026-12-07 用户指出）：
// meta 记录了 blob 名/明文区间/摘要 ⇒ 重新加密 + 回写 meta 即可恢复，无需整文件重传。

import (
	"bytes"
	"context"
	"os"
	"path"
	"path/filepath"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// TestRepairChunks_V1RandomFormat 收敛档之外的 v1 文件：删 1 块 → 修复 → 内容一致 + 其他块未动。
func TestRepairChunks_V1RandomFormat(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fs := newV1TestFS(t)
	want := bytes.Repeat([]byte("v1-repair-payload-"), 9000)
	if err := fs.WriteFile(ctx, syncpkg.LogicalKey{}, "v/x.bin", bytes.NewReader(want), int64(len(want)), time.Now().UnixNano()); err != nil {
		t.Fatalf("写入: %v", err)
	}
	fs.mu.RLock()
	e := fs.index["v/x.bin"]
	fs.mu.RUnlock()
	if e == nil || e.meta == nil || len(e.meta.Chunks) < 2 {
		t.Fatalf("夹具应多分块")
	}
	if e.meta.AlgoVersion == shardseal.AlgoV2GCM {
		t.Fatalf("夹具必须是 v1 档，实际 %d", e.meta.AlgoVersion)
	}
	victim := e.meta.Chunks[1]
	other := e.meta.Chunks[0]
	otherName := other.FileName
	if err := fs.inner.Delete(ctx, path.Join(fs.dataSeg(e), victim.FileName)); err != nil {
		t.Fatalf("删分块: %v", err)
	}
	// 本地源修复（只修缺失块）
	src := writeTempFile(t, want)
	rep, err := fs.RepairChunksFromLocalSource(ctx, "v/x.bin", src, t.TempDir(), false)
	if err != nil {
		t.Fatalf("v1 修复应成功：%v", err)
	}
	if len(rep.Repaired) != 1 || len(rep.StillMissing) != 0 {
		t.Fatalf("应修 1 块且无残留：%+v", rep)
	}
	// 内容一致（走真实读路径）
	got := readAllParity(t, fs, "v/x.bin")
	if !bytes.Equal(got, want) {
		t.Fatalf("修复后内容不一致（got %d want %d）", len(got), len(want))
	}
	// meta 已回写：新名字存在、旧缺失名不再被引用、其余块名未变
	fs.mu.RLock()
	nm := fs.index["v/x.bin"].meta
	fs.mu.RUnlock()
	if nm.Chunks[0].FileName != otherName {
		t.Fatalf("其他分块名不得改变")
	}
	if nm.Chunks[1].FileName == victim.FileName {
		t.Fatal("缺失块应改用新名字（v1 密文变了）")
	}
	if nm.Chunks[1].EncSHA256 == victim.EncSHA256 {
		t.Fatal("meta 必须记录新的密文摘要")
	}
	if _, serr := fs.inner.Stat(ctx, path.Join(fs.dataSeg(e), nm.Chunks[1].FileName)); serr != nil {
		t.Fatalf("新分块应已落盘：%v", serr)
	}
}

// newV1TestFS 构造 **v1 随机档** 的小块卷（缺块修复必须能处理它）。
func newV1TestFS(t *testing.T) *SecretdataFS {
	t.Helper()
	fs, err := NewFS(syncpkg.NewLocalFS(t.TempDir(), nil), Options{
		Secret:    convTestSecret,
		Algorithm: shardseal.AlgorithmName, // v1（非收敛档）
		Block:     shardseal.BlockPolicy{Mode: "random", Min: 16 << 10, Max: 24 << 10},
		TempDir:   t.TempDir(),
	})
	if err != nil {
		t.Fatalf("NewFS: %v", err)
	}
	return fs
}

func writeTempFile(t *testing.T, data []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "src.bin")
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatalf("写源文件: %v", err)
	}
	return p
}

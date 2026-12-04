// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

import (
	"context"
	"testing"
)

// TestCopyFile_SelfCopyIsNoop 钉住「同卷复制到自己 = 无副作用成功」。
//
// 背景（2026-12-04 反向审计）：`copyPrep` 在 `from == to` 时提前返回零值
// `(copyTarget{}, nil, false, 0, nil)`，而 `CopyFile` 未识别该哨兵：
// `shareContent == false` ⇒ 调 `copyContentBlobs(ctx, nil, "")` ⇒ **nil 解引用 panic**。
// 自复制是用户可达操作（复制对话框里源=目标），panic 会变成 500/进程崩溃。
func TestCopyFile_SelfCopyIsNoop(t *testing.T) {
	t.Parallel()
	fs, _ := newCountingFS(t)
	ctx := context.Background()
	writeContent(t, fs, ctx, "dir/a.bin", 2048)

	if err := fs.CopyFile(ctx, "dir/a.bin", "dir/a.bin"); err != nil {
		t.Fatalf("自复制应为无副作用成功，got %v", err)
	}
	e, serr := fs.Stat(ctx, "dir/a.bin")
	if serr != nil {
		t.Fatalf("自复制后条目必须仍存在: %v", serr)
	}
	if e.Size != 2048 {
		t.Fatalf("自复制不得改变条目，size=%d", e.Size)
	}
}

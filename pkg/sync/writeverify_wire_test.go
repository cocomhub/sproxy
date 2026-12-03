// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sync

// writeverify_wire_test.go 锁定 `VerifyAfterWrite` 的**成本护栏**（2026-12-03）。
//
// 背景：#1558 引入 `VerifyAfterWrite` 但**未接任何生产写路径**（`move_ops` 最终改用
// `ExternalStat`），等于能力空转。回接写内核时必须先解决成本问题：
//   - `BatchVerifier`（baidupcs md5/block_list）= 元数据级，**便宜**，可默认开；
//   - `meta.Provider` = **整文件读回**，大文件上极其昂贵（secretdata 6 GiB 上传后再读一遍）
//     ⇒ 必须设**尺寸上限**，超限按「未校验」处理（不是失败）。

import (
	"context"
	"errors"
	"testing"

	"github.com/cocomhub/sproxy/pkg/files/meta"
)

// TestVerifyAfterWrite_ProviderSkippedWhenTooLarge 超过 MaxCheapBytes ⇒ 不得整文件读回。
func TestVerifyAfterWrite_ProviderSkippedWhenTooLarge(t *testing.T) {
	t.Parallel()
	body := []byte("provider-content")
	base := newFakeWriteFS()
	base.content["big.bin"] = body
	fs := &fakeMetaFS{fakeWriteFS: base, fm: &meta.FileMeta{
		Version: 1, ChunkSize: int64(len(body)), Size: int64(len(body)),
		TotalSHA256: SHA256HexForTest(body),
		Chunks:      []meta.ChunkMeta{{Size: int64(len(body)), SHA256: SHA256HexForTest(body)}},
	}}
	want := VerifyWant{SHA256: SHA256HexForTest(body), Size: int64(len(body)),
		Mode: VerifyIfCheap, MaxCheapBytes: 8} // 上限 8 字节 < 实际 16 字节
	err := VerifyAfterWrite(context.Background(), fs, "big.bin", want)
	if !errors.Is(err, ErrNotVerified) {
		t.Fatalf("超过成本上限必须报 ErrNotVerified（不得整文件读回）：%v", err)
	}
	if base.readCalls != 0 {
		t.Fatalf("超限时不得读回，实际 %d 次", base.readCalls)
	}
}

// TestVerifyAfterWrite_ProviderAllowedWithinLimit 未超限 ⇒ 正常走 Provider 校验。
func TestVerifyAfterWrite_ProviderAllowedWithinLimit(t *testing.T) {
	t.Parallel()
	body := []byte("provider-content")
	base := newFakeWriteFS()
	base.content["ok.bin"] = body
	fs := &fakeMetaFS{fakeWriteFS: base, fm: &meta.FileMeta{
		Version: 1, ChunkSize: int64(len(body)), Size: int64(len(body)),
		TotalSHA256: SHA256HexForTest(body),
		Chunks:      []meta.ChunkMeta{{Size: int64(len(body)), SHA256: SHA256HexForTest(body)}},
	}}
	want := VerifyWant{SHA256: SHA256HexForTest(body), Size: int64(len(body)),
		Mode: VerifyIfCheap, MaxCheapBytes: 1 << 20}
	if err := VerifyAfterWrite(context.Background(), fs, "ok.bin", want); err != nil {
		t.Fatalf("未超限应正常校验：%v", err)
	}
}

// TestVerifyAfterWrite_StrictIgnoresCap strict 模式不受成本上限约束（显式要求强校验）。
func TestVerifyAfterWrite_StrictIgnoresCap(t *testing.T) {
	t.Parallel()
	body := []byte("strict-content")
	base := newFakeWriteFS()
	base.content["s.bin"] = body
	fs := &fakeMetaFS{fakeWriteFS: base, fm: nil} // 无 meta ⇒ 回落整文件读
	want := VerifyWant{SHA256: SHA256HexForTest(body), Size: int64(len(body)),
		Mode: VerifyStrict, MaxCheapBytes: 1}
	if err := VerifyAfterWrite(context.Background(), fs, "s.bin", want); err != nil {
		t.Fatalf("strict 应忽略成本上限并读回校验：%v", err)
	}
	if base.readCalls == 0 {
		t.Fatal("strict 应读回")
	}
}

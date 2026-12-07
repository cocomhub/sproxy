// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sync

// writeverify_md5_test.go 锁定「写后校验必须把 **md5** 传给后端」（2026-12-03）。
//
// 缺陷：`VerifyAfterWrite` 构造 `VerifyItem{Key: rel, MD5:"", Size: size}` —— MD5 恒空。
// 而 baidupcs 的判据是：
//
//	verifySmallObject: MD5 非空且 ETag 非空 ⇒ 比 md5；否则 ⇒ **只比 size**
//	verifyBigObject:   BlockMD5s 非空 ⇒ 比 block_list；否则 ⇒ 只比 size
//
// ⇒ 「写后校验」在 baidupcs 上退化成**只比大小**，根本不是 md5 一致性校验。
//
// 本用例用「size 相同、md5 不同」的夹具把这一点钉死：MD5 未传 ⇒ 会被判 OK（错），
// MD5 传入 ⇒ 必须判 Mismatch。

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// md5BatchFS 模拟 baidupcs 的判据：**MD5 非空才比 md5**，否则回落到 size。
type md5BatchFS struct {
	FS
	remoteMD5  string
	remoteSize int64
	gotItems   []VerifyItem
}

func (f *md5BatchFS) VerifyMany(_ context.Context, items []VerifyItem) []VerifyResult {
	out := make([]VerifyResult, len(items))
	for i, it := range items {
		f.gotItems = append(f.gotItems, it)
		res := VerifyResult{Item: it, RemoteETag: f.remoteMD5, RemoteSize: f.remoteSize}
		switch {
		case it.MD5 != "" && f.remoteMD5 != "":
			if strings.EqualFold(it.MD5, f.remoteMD5) {
				res.State = VerifyOK
			} else {
				res.State = VerifyMismatch
				res.Reason = "远端 ETag 与期望 md5 不一致"
			}
		case it.Size > 0 && f.remoteSize > 0:
			if it.Size == f.remoteSize {
				res.State = VerifyOK // ← 只比大小：同大小内容错会被放过
			} else {
				res.State = VerifyMismatch
			}
		default:
			res.State = VerifyOK
		}
		out[i] = res
	}
	return out
}

// TestVerifyAfterWrite_PassesMD5ToBatchVerifier 期望 md5 必须传给后端。
func TestVerifyAfterWrite_PassesMD5ToBatchVerifier(t *testing.T) {
	t.Parallel()
	const wantMD5 = "d41d8cd98f00b204e9800998ecf8427e"
	fs := &md5BatchFS{remoteMD5: wantMD5, remoteSize: 16}
	err := VerifyAfterWrite(context.Background(), fs, "a.bin", VerifyWant{
		MD5: wantMD5, Size: 16, Mode: VerifyIfCheap,
	})
	if err != nil {
		t.Fatalf("md5 一致应通过：%v", err)
	}
	if len(fs.gotItems) != 1 {
		t.Fatalf("应调用一次批量校验，实际 %d", len(fs.gotItems))
	}
	if fs.gotItems[0].MD5 != wantMD5 {
		t.Fatalf("必须把期望 md5 传给后端（否则 baidupcs 退化为只比 size）：got %q", fs.gotItems[0].MD5)
	}
}

// TestVerifyAfterWrite_MD5MismatchDetectedEvenIfSizeEqual **核心用例**：
// 大小相同但 md5 不同 ⇒ 必须判 mismatch（只比大小会放过静默损坏）。
func TestVerifyAfterWrite_MD5MismatchDetectedEvenIfSizeEqual(t *testing.T) {
	t.Parallel()
	fs := &md5BatchFS{remoteSize: 16,
		remoteMD5: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"} // 远端 = 错内容，但大小相同
	err := VerifyAfterWrite(context.Background(), fs, "a.bin", VerifyWant{
		MD5: "d41d8cd98f00b204e9800998ecf8427e", Size: 16, Mode: VerifyIfCheap,
	})
	if !errors.Is(err, ErrWriteVerifyMismatch) {
		t.Fatalf("同大小不同 md5 必须判 mismatch（否则静默损坏被交付）：%v", err)
	}
}

// TestVerifyAfterWrite_PassesBlockMD5sForLargeObjects 大对象必须传 BlockMD5s（block_list 判据）。
func TestVerifyAfterWrite_PassesBlockMD5sForLargeObjects(t *testing.T) {
	t.Parallel()
	blocks := []string{"b1", "b2"}
	fs := &md5BatchFS{remoteMD5: "x", remoteSize: 8 << 20}
	_ = VerifyAfterWrite(context.Background(), fs, "big.bin", VerifyWant{
		MD5: "y", BlockMD5s: blocks, Size: 8 << 20, Mode: VerifyIfCheap,
	})
	if len(fs.gotItems) != 1 || len(fs.gotItems[0].BlockMD5s) != 2 {
		t.Fatalf("大对象必须传 BlockMD5s（供 block_list 对账）：%+v", fs.gotItems)
	}
}

// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// reverify_no_md5_test.go 钉住「重校验不得把密文 SHA-256 当 md5 比」（2026-12-02 实测缺陷）。
//
// 缺陷链条：
//  1. `ReverifyEntry` 用 `ci.EncSHA256`（**SHA-256**）填 `VerifyItem.MD5`；
//  2. 后端 `verifySmallObject` 判据是「远端 ETag(**md5**) == 期望 MD5」；
//  3. ⇒ 小对象永远 mismatch（实测 `远端 ETag 与期望 md5 不一致: etag=6ad2b40a…`），
//     大对象因走 block_list 侥幸通过；
//  4. ⇒ 事项被记为**真失败**（`recordFailure` 累加 attempts）⇒ 涨到上限转 needs_human，
//     而内容其实完好 —— 与 `ErrStillInvisible` 只退避的语义完全相反。
//
// 修法：重校验是「**存在性**复核」（内容正确性由 AES-GCM tag + block_list 兜底）
// ⇒ 只传 Size（不再传跨算法摘要），使判据退化为「存在 + 大小匹配」。

import (
	"context"
	"path"
	"testing"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// TestReverifyEntry_DoesNotPassEncSHA256AsMD5 断言重校验下探的 VerifyItem **不含** MD5
// （只含 Size）：跨算法比较必然 mismatch，会被误记成失败。
func TestReverifyEntry_DoesNotPassEncSHA256AsMD5(t *testing.T) {
	t.Parallel()
	rec := newHintVerifyRecorder(syncpkg.NewLocalFS(t.TempDir(), nil))
	if err := writeOneFile(t, rec, "reverify-no-md5.bin", 96<<10); err != nil {
		t.Fatalf("写入：%v", err)
	}
	fs := rec.fs(t)
	before := len(rec.verifyCalls)
	if err := fs.ReverifyEntry(context.Background(), "reverify-no-md5.bin"); err != nil {
		t.Fatalf("全部可见应成功：%v", err)
	}
	rec.mu.Lock()
	calls := rec.verifyCalls
	rec.mu.Unlock()
	if len(calls) <= before {
		t.Fatal("重校验应触发一次批量校验")
	}
	for _, it := range calls[len(calls)-1] {
		// 允许传 md5（32 hex，与远端 ETag 同算法）；**绝不允许**传 sha256（64 hex）。
		if len(it.MD5) == 64 {
			t.Fatalf("绝不能传 64 hex（EncSHA256 是 sha256，与远端 md5 跨算法比较必然 mismatch）：key=%s", it.Key)
		}
		// meta blob 的 size 按设计不持久化（只做可见性判据）；内容分块必须带 size。
		if shardseal.ClassifyName(path.Base(it.Key)) != shardseal.KindFileMeta && it.Size <= 0 {
			t.Fatalf("内容分块必须传 Size：key=%s Size=%d", it.Key, it.Size)
		}
	}
}

// TestReverifyEntry_DocChunkWithMismatchETagStillResolves 用「写路径同款夹具」模拟真实后端：
// 远端 ETag 恒为 md5(密文)，而重校验若传 sha256 ⇒ mismatch。断言**不传 MD5 时判定为 OK**。
func TestReverifyEntry_DocChunkWithMismatchETagStillResolves(t *testing.T) {
	t.Parallel()
	rec := newHintVerifyRecorder(syncpkg.NewLocalFS(t.TempDir(), nil))
	if err := writeOneFileWithChunks(t, rec, "reverify-etag.bin", 3); err != nil {
		t.Fatalf("写入：%v", err)
	}
	fs := rec.fs(t)
	before := len(rec.verifyCalls)
	if err := fs.ReverifyEntry(context.Background(), "reverify-etag.bin"); err != nil {
		t.Fatalf("存在且大小一致 ⇒ 应成功：%v", err)
	}
	rec.mu.Lock()
	calls := rec.verifyCalls
	rec.mu.Unlock()
	if len(calls) <= before {
		t.Fatal("应触发重校验")
	}
	for _, it := range calls[len(calls)-1] {
		if len(it.MD5) == 64 {
			t.Fatalf("跨算法摘要（sha256）会被真实后端判 mismatch：key=%s", it.Key)
		}
	}
}

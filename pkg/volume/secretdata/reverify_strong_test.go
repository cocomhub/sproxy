// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// reverify_strong_test.go 钉住「重校验必须**强校验**（md5 或 解密+OrigSHA256），不得放宽成只看大小」
// （2026-12-02 用户裁定：「一定要 md5 一致才成功，不能放宽要求」）。
//
// 历史缺陷两次：
//  1. 原实现把 `ci.EncSHA256`（SHA-256）当 md5 传给后端 ⇒ 跨算法比较必然 mismatch ⇒ 内容完好
//     却计失败（与 ErrStillInvisible 语义相反）。
//  2. 一轮修复改成「只传 Size」（只看存在+大小）⇒ 放过「同大小内容错」的损坏 ✗（用户明确否决）。
//
// 正确判据（逐档严格，绝不放宽）：
//   - 档 A：`enc_md5` 可用 ⇒ VerifyMany 传 md5（远端 ETag 同算法，**必须相等**）；
//   - 档 B：`enc_md5` 缺失（旧 meta）⇒ **读回密文 → 解密 → 比 `OrigSHA256`**，失配 fail-closed；
//   - 档 C：连 `OrigSHA256` 都没有 ⇒ **报错转人工**（无从校验，绝不静默通过）。

import (
	"bytes"
	"context"
	"path"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// TestReverifyEntry_UsesEncMD5WhenAvailable 档 A：enc_md5 存在时必须用它（与远端 ETag 同算法），
// 且**不得**退回只看大小。
func TestReverifyEntry_UsesEncMD5WhenAvailable(t *testing.T) {
	t.Parallel()
	rec := newHintVerifyRecorder(syncpkg.NewLocalFS(t.TempDir(), nil))
	if err := writeOneFile(t, rec, "reverify-encmd5.bin", 128<<10); err != nil {
		t.Fatalf("写入：%v", err)
	}
	fs := rec.fs(t)
	before := len(rec.verifyCalls)
	if err := fs.ReverifyEntry(context.Background(), "reverify-encmd5.bin"); err != nil {
		t.Fatalf("全部可见应成功：%v", err)
	}
	rec.mu.Lock()
	calls := rec.verifyCalls
	rec.mu.Unlock()
	if len(calls) <= before {
		t.Fatal("应触发重校验")
	}
	items := calls[len(calls)-1]
	withMD5 := 0
	for _, it := range items {
		if it.MD5 != "" {
			withMD5++
			if len(it.MD5) != 32 {
				t.Fatalf("传给后端的 MD5 必须是 32 hex（md5），实际 %d 位：%s", len(it.MD5), it.MD5)
			}
			if len(it.MD5) == 64 {
				t.Fatalf("绝不能传 64 hex（那是 SHA-256，跨算法比较必然 mismatch）")
			}
		}
	}
	if withMD5 == 0 {
		t.Fatal("新 meta 有 enc_md5 ⇒ 重校验必须传 md5（不得放宽成只看 Size）")
	}
}

// TestReverifyEntry_FallsBackToDecryptAndOrigSHA256 档 B：enc_md5 缺失时必须**读回+解密+比
// OrigSHA256**，而不是只判大小。
func TestReverifyEntry_FallsBackToDecryptAndOrigSHA256(t *testing.T) {
	t.Parallel()
	rec := newHintVerifyRecorder(syncpkg.NewLocalFS(t.TempDir(), nil))
	if err := writeOneFile(t, rec, "reverify-legacy.bin", 96<<10); err != nil {
		t.Fatalf("写入：%v", err)
	}
	fs := rec.fs(t)
	// 模拟「旧 meta」：清掉 enc_md5，仅留 orig_sha256
	fs.mu.Lock()
	for _, e := range fs.index {
		if e.meta == nil {
			continue
		}
		for i := range e.meta.Chunks {
			e.meta.Chunks[i].EncMD5 = ""
		}
	}
	fs.mu.Unlock()

	if err := fs.ReverifyEntry(context.Background(), "reverify-legacy.bin"); err != nil {
		t.Fatalf("内容完好（解密+OrigSHA256 一致）应成功：%v", err)
	}
}

// TestReverifyEntry_DetectsCorruptCiphertext 档 B 的反向：密文被篡改 ⇒ 解密失败或 OrigSHA256
// 失配 ⇒ **必须报错**（绝不能因「大小一样」通过）。
func TestReverifyEntry_DetectsCorruptCiphertext(t *testing.T) {
	t.Parallel()
	rec := newHintVerifyRecorder(syncpkg.NewLocalFS(t.TempDir(), nil))
	if err := writeOneFile(t, rec, "reverify-corrupt.bin", 64<<10); err != nil {
		t.Fatalf("写入：%v", err)
	}
	fs := rec.fs(t)
	fs.mu.Lock()
	var victim string
	for _, e := range fs.index {
		if e.meta == nil || len(e.meta.Chunks) == 0 {
			continue
		}
		e.meta.Chunks[0].EncMD5 = "" // 强制走档 B（读回+解密）
		victim = path.Join(e.dirSeg, e.meta.Chunks[0].FileName)
	}
	fs.mu.Unlock()
	if victim == "" {
		t.Fatal("夹具异常：未找到分块")
	}
	// 篡改底层密文（内容变、长度不变 ⇒ 「只判大小」会误通过）
	blob, err := readBlob(context.Background(), fs.inner, victim)
	if err != nil {
		t.Fatalf("读夹具 blob：%v", err)
	}
	blob[len(blob)/2] ^= 0xFF
	if werr := fs.inner.WriteFile(context.Background(), syncpkg.LogicalKey{}, victim,
		bytes.NewReader(blob), int64(len(blob)), 0); werr != nil {
		t.Fatalf("写坏 blob：%v", werr)
	}
	if err := fs.ReverifyEntry(context.Background(), "reverify-corrupt.bin"); err == nil {
		t.Fatal("密文被篡改 ⇒ 必须报错（不得因大小相同而通过）")
	}
}

// TestReverifyEntry_NoDigestFailsClosed 档 C：既无 enc_md5 也无 OrigSHA256 ⇒ 报错转人工
// （无从校验，绝不静默通过）。
func TestReverifyEntry_NoDigestFailsClosed(t *testing.T) {
	t.Parallel()
	rec := newHintVerifyRecorder(syncpkg.NewLocalFS(t.TempDir(), nil))
	if err := writeOneFile(t, rec, "reverify-nodigest.bin", 32<<10); err != nil {
		t.Fatalf("写入：%v", err)
	}
	fs := rec.fs(t)
	fs.mu.Lock()
	for _, e := range fs.index {
		if e.meta == nil {
			continue
		}
		for i := range e.meta.Chunks {
			e.meta.Chunks[i].EncMD5 = ""
			e.meta.Chunks[i].OrigSHA256 = ""
		}
	}
	fs.mu.Unlock()
	err := fs.ReverifyEntry(context.Background(), "reverify-nodigest.bin")
	if err == nil {
		t.Fatal("无任何摘要 ⇒ 必须报错（无从校验，不能静默成功）")
	}
	if !strings.Contains(err.Error(), "无从校验") && !strings.Contains(err.Error(), "无法校验") {
		t.Fatalf("错误应说明「无从校验」：%v", err)
	}
}

var _ = shardseal.ClassifyName

// TestVerifyDeepChunks_DetectsDigestMismatch 单元级锁定：即使密文完好（GCM 可解），
// 只要解密后明文与 meta 的 `OrigSHA256` 不符，就必须报错（**这是「md5 不可用时的等价强判据」**，
// 不能因为「能解密」就放过内容被换掉的情况）。
func TestVerifyDeepChunks_DetectsDigestMismatch(t *testing.T) {
	t.Parallel()
	rec := newHintVerifyRecorder(syncpkg.NewLocalFS(t.TempDir(), nil))
	if err := writeOneFile(t, rec, "deep-digest.bin", 48<<10); err != nil {
		t.Fatalf("写入：%v", err)
	}
	fs := rec.fs(t)
	var e *metaEntry
	fs.mu.RLock()
	for _, it := range fs.index {
		e = it
		break
	}
	fs.mu.RUnlock()
	if e == nil || e.meta == nil || len(e.meta.Chunks) == 0 {
		t.Fatal("夹具异常")
	}
	// 篡改 meta 记录的 OrigSHA256（密文本身完好、可解密）⇒ 强校验必须报错。
	e.meta.Chunks[0].OrigSHA256 = strings.Repeat("ab", 32)
	if err := fs.verifyDeepChunks(context.Background(), e, []int32{0}, "deep-digest.bin"); err == nil {
		t.Fatal("明文与 OrigSHA256 不符 ⇒ 必须报错（不能只看「能解密」）")
	}
}

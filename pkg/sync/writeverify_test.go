// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sync

// writeverify_test.go 锁定通用「写后读回校验」能力（2026-12-03）。
//
// 缺陷：所有写后校验都只**读源算哈希**（`feedChecksumRewindable`）⇒ 只能证明「源没读坏」，
// 不能证明「目标卷落盘正确」。跨卷 Move 甚至在**目标未校验**时就删源 ⇒ 复制到坏目标
// 再删源 = **静默丢数据**。
//
// 判据优先级（第一个可用者生效，成本从低到高）：
//  1. `BatchVerifier`（baidupcs md5/block_list、secretdata 逐块）—— 零/低传输；
//  2. `meta.Provider`（sidecar 分块 SHA-256）—— 一次全量读回，逐块定位损坏；
//  3. 都没有 ⇒ `VerifyStrict` 时读回算整文件 sha256；`VerifyIfCheap` 时跳过并报「未校验」。

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"testing"

	"github.com/cocomhub/sproxy/pkg/files/meta"
)

// fakeWriteFS 是可控的 FS 替身：模拟「写成功但落盘内容错」的静默损坏。
type fakeWriteFS struct {
	FS
	content map[string][]byte
	// corruptRead 为 true 时 OpenRead 返回被篡改的内容（模拟静默损坏）。
	corruptRead bool
	// readCalls 记录读回次数（断言「低成本路径不读回」）。
	readCalls int
}

func newFakeWriteFS() *fakeWriteFS {
	return &fakeWriteFS{content: map[string][]byte{}}
}

func (f *fakeWriteFS) OpenRead(_ context.Context, rel string) (io.ReadCloser, error) {
	f.readCalls++
	b, ok := f.content[rel]
	if !ok {
		return nil, errors.New("not found")
	}
	if f.corruptRead {
		cp := append([]byte(nil), b...)
		if len(cp) > 0 {
			cp[0] ^= 0xFF
		}
		return io.NopCloser(bytes.NewReader(cp)), nil
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

// TestVerifyAfterWrite_StrictDetectsCorruption 核心用例：目标内容被篡改 ⇒ 必须报错。
func TestVerifyAfterWrite_StrictDetectsCorruption(t *testing.T) {
	t.Parallel()
	fs := newFakeWriteFS()
	fs.content["a.bin"] = []byte("CORRECT-CONTENT")
	fs.corruptRead = true
	want := SHA256HexForTest([]byte("CORRECT-CONTENT"))

	err := VerifyAfterWrite(context.Background(), fs, "a.bin", VerifyWant{
		SHA256: want, Mode: VerifyStrict,
	})
	if err == nil {
		t.Fatal("目标内容被篡改 ⇒ 必须报错（否则静默交付损坏数据）")
	}
	if !errors.Is(err, ErrWriteVerifyMismatch) {
		t.Fatalf("应返回 ErrWriteVerifyMismatch，实际 %v", err)
	}
}

// TestVerifyAfterWrite_StrictPassesCorrectContent 内容正确 ⇒ 通过。
func TestVerifyAfterWrite_StrictPassesCorrectContent(t *testing.T) {
	t.Parallel()
	fs := newFakeWriteFS()
	body := []byte("hello-write-verify")
	fs.content["ok.bin"] = body
	if err := VerifyAfterWrite(context.Background(), fs, "ok.bin", VerifyWant{
		SHA256: SHA256HexForTest(body), Mode: VerifyStrict,
	}); err != nil {
		t.Fatalf("内容正确应通过：%v", err)
	}
}

// TestVerifyAfterWrite_IfCheapSkipsWithoutCapability 无低成本能力 ⇒ 跳过且**可观测**（ErrNotVerified）。
func TestVerifyAfterWrite_IfCheapSkipsWithoutCapability(t *testing.T) {
	t.Parallel()
	fs := newFakeWriteFS()
	fs.content["x.bin"] = []byte("data")
	err := VerifyAfterWrite(context.Background(), fs, "x.bin", VerifyWant{
		SHA256: SHA256HexForTest([]byte("data")), Mode: VerifyIfCheap,
	})
	if !errors.Is(err, ErrNotVerified) {
		t.Fatalf("无能力时必须报 ErrNotVerified（可观测，不得静默成功）：%v", err)
	}
	if fs.readCalls != 0 {
		t.Fatalf("IfCheap 模式不得读回（成本约束），实际读 %d 次", fs.readCalls)
	}
}

// fakeBatchFS 提供 BatchVerifier 能力（模拟 baidupcs/secretdata）。
type fakeBatchFS struct {
	*fakeWriteFS
	state VerifyState
	calls int
}

func (f *fakeBatchFS) VerifyMany(_ context.Context, items []VerifyItem) []VerifyResult {
	f.calls++
	out := make([]VerifyResult, len(items))
	for i, it := range items {
		out[i] = VerifyResult{Item: it, State: f.state}
	}
	return out
}

// TestVerifyAfterWrite_PrefersBatchVerifier 有 BatchVerifier ⇒ 走它（不读回）。
func TestVerifyAfterWrite_PrefersBatchVerifier(t *testing.T) {
	t.Parallel()
	base := newFakeWriteFS()
	fs := &fakeBatchFS{fakeWriteFS: base, state: VerifyOK}
	if err := VerifyAfterWrite(context.Background(), fs, "b.bin", VerifyWant{
		SHA256: SHA256HexForTest([]byte("x")), Mode: VerifyIfCheap,
	}); err != nil {
		t.Fatalf("BatchVerifier 通过 ⇒ 应成功：%v", err)
	}
	if fs.calls == 0 {
		t.Fatal("应优先使用 BatchVerifier（零/低传输）")
	}
	if base.readCalls != 0 {
		t.Fatalf("有 BatchVerifier 时不应整文件读回，实际 %d 次", base.readCalls)
	}
}

// TestVerifyAfterWrite_BatchVerifierMismatchIsError BatchVerifier 报不一致 ⇒ 必须报错。
func TestVerifyAfterWrite_BatchVerifierMismatchIsError(t *testing.T) {
	t.Parallel()
	base := newFakeWriteFS()
	fs := &fakeBatchFS{fakeWriteFS: base, state: VerifyMismatch}
	err := VerifyAfterWrite(context.Background(), fs, "c.bin", VerifyWant{
		SHA256: SHA256HexForTest([]byte("x")), Mode: VerifyIfCheap,
	})
	if !errors.Is(err, ErrWriteVerifyMismatch) {
		t.Fatalf("BatchVerifier 不一致必须报 mismatch：%v", err)
	}
}

// fakeMetaFS 提供 meta.Provider（sidecar 分块摘要）。
type fakeMetaFS struct {
	*fakeWriteFS
	fm *meta.FileMeta
}

func (f *fakeMetaFS) FileMeta(context.Context, string) (*meta.FileMeta, error) {
	if f.fm == nil {
		return nil, errors.New("no meta")
	}
	return f.fm, nil
}

// TestVerifyAfterWrite_UsesProviderWhenNoBatchVerifier 无 BatchVerifier 但有 Provider ⇒ 用分块校验。
func TestVerifyAfterWrite_UsesProviderWhenNoBatchVerifier(t *testing.T) {
	t.Parallel()
	body := []byte("provider-content")
	base := newFakeWriteFS()
	base.content["p.bin"] = body
	fs := &fakeMetaFS{fakeWriteFS: base, fm: &meta.FileMeta{
		Version:     1,
		ChunkSize:   int64(len(body)),
		Size:        int64(len(body)),
		TotalSHA256: SHA256HexForTest(body),
		Chunks:      []meta.ChunkMeta{{Size: int64(len(body)), SHA256: SHA256HexForTest(body)}},
	}}
	if err := VerifyAfterWrite(context.Background(), fs, "p.bin", VerifyWant{
		SHA256: SHA256HexForTest(body), Mode: VerifyIfCheap,
	}); err != nil {
		t.Fatalf("Provider 分块校验应通过：%v", err)
	}
	if base.readCalls == 0 {
		t.Fatal("Provider 路径需要一次读回")
	}
}

// SHA256HexForTest 是测试用整文件 SHA-256（hex）。
func SHA256HexForTest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// TestVerifyAfterWrite_ProviderDetectsChunkMismatch Provider 的块摘要与实际内容不符 ⇒ 必须报错。
func TestVerifyAfterWrite_ProviderDetectsChunkMismatch(t *testing.T) {
	t.Parallel()
	body := []byte("provider-content-real")
	base := newFakeWriteFS()
	base.content["q.bin"] = body
	// meta 声明的是**另一份内容**的块摘要 ⇒ 实际读回的块必不符。
	fs := &fakeMetaFS{fakeWriteFS: base, fm: &meta.FileMeta{
		Version:     1,
		ChunkSize:   int64(len(body)),
		Size:        int64(len(body)),
		TotalSHA256: SHA256HexForTest([]byte("different-content!!")),
		Chunks:      []meta.ChunkMeta{{Size: int64(len(body)), SHA256: SHA256HexForTest([]byte("different-content!!"))}},
	}}
	err := VerifyAfterWrite(context.Background(), fs, "q.bin", VerifyWant{Mode: VerifyIfCheap})
	if !errors.Is(err, ErrWriteVerifyMismatch) {
		t.Fatalf("Provider 块摘要不符必须报 mismatch：%v", err)
	}
}

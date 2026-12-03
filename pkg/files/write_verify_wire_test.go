// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// write_verify_wire_test.go 锁定「写内核回接 `VerifyAfterWrite`」的**语义边界**（2026-12-03）。
//
// 背景：#1558 引入 `sync.VerifyAfterWrite` 但**未接任何生产写路径**（能力空转）。
// 回接时必须保证：
//  1. 校验不通过 ⇒ **删除已写内容**并报错（不交付坏数据）；
//  2. 「无法低成本校验」(`ErrNotVerified`) ⇒ **不算失败**（只在 Debug 记一句），
//     因为写路径自身的 checksum 比对已通过，且多数后端在上传内部已复验；
//  3. 成本护栏由 `MaxCheapBytes` 承担（见 pkg/sync 的用例）。

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/cocomhub/sproxy/pkg/files/meta"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// TestWriteVerifyPolicy_NotVerifiedIsNotError 无法校验 ≠ 失败。
func TestWriteVerifyPolicy_NotVerifiedIsNotError(t *testing.T) {
	t.Parallel()
	if err := writeVerifyOutcome(syncpkg.ErrNotVerified); err != nil {
		t.Fatalf("ErrNotVerified 不得视为写失败：%v", err)
	}
}

// TestWriteVerifyPolicy_MismatchIsError 内容不符 ⇒ 必须报错（调用方据此删目标）。
func TestWriteVerifyPolicy_MismatchIsError(t *testing.T) {
	t.Parallel()
	err := writeVerifyOutcome(errors.Join(syncpkg.ErrWriteVerifyMismatch, errors.New("block 3")))
	if err == nil {
		t.Fatal("内容不符必须报错（否则坏数据被交付）")
	}
}

var _ = context.Background

// corruptFS 是「内容被静默篡改」的卷 FS：OpenRead 返回**篡改后**的内容，
// 而 meta.Provider 报的是**写入时正确**的分块摘要 ⇒ 写后校验应判 mismatch。
type corruptFS struct {
	syncpkg.FS
	content []byte // 篡改后的内容
	meta    *meta.FileMeta
}

func (f *corruptFS) OpenRead(context.Context, string) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(f.content)), nil
}

func (f *corruptFS) FileMeta(context.Context, string) (*meta.FileMeta, error) { return f.meta, nil }

// corruptingSink 是「写成功但落盘内容错」的外部卷替身。
type corruptingSink struct {
	*metaCaptureSink
	fs *corruptFS
}

func (s *corruptingSink) MetaFS() syncpkg.FS { return s.fs }

// VerifyKey：域侧 rel 与卷内键同形（替身不做 owner 前缀映射）⇒ identity。
func (s *corruptingSink) VerifyKey(rel string) (string, bool) { return rel, true }

func (s *corruptingSink) WriteFile(ctx context.Context, path string, r io.Reader, size, mt int64) error {
	_ = s.metaCaptureSink.WriteFile(ctx, path, r, size, mt)
	corrupted := append([]byte(nil), s.data...)
	if len(corrupted) > 0 {
		corrupted[0] ^= 0xFF
	}
	s.fs.content = corrupted
	return nil
}

// TestWriteTargetExternalSettle_VerifyMismatchFailsAndRemoves 外部卷写后校验不符 ⇒
// 必须**删除目标并失败**（绝不交付坏数据）。「只比源流哈希」发现不了这种损坏。
func TestWriteTargetExternalSettle_VerifyMismatchFailsAndRemoves(t *testing.T) {
	t.Parallel()
	e := writeTargetEnv(t)
	sink := &corruptingSink{metaCaptureSink: &metaCaptureSink{}}
	payload := []byte("external-verify-payload")
	sum := sha256.Sum256(payload)
	// meta 声明**正确**的分块摘要（写入时的真实内容）；OpenRead 返回被篡改的内容 ⇒ 必 mismatch。
	sink.fs = &corruptFS{meta: &meta.FileMeta{
		Version: 1, ChunkSize: int64(len(payload)), Size: int64(len(payload)),
		TotalSHA256: hex.EncodeToString(sum[:]),
		Chunks:      []meta.ChunkMeta{{Size: int64(len(payload)), SHA256: hex.EncodeToString(sum[:])}},
	}}
	route := UploadRoute{VolumeName: "ext", Sink: sink, Release: func() {}}
	_, err := e.svc.writeTargetExternalSettle(context.Background(), e.logger, "alice", "user/a.bin", "a.bin",
		WriteTargetInput{
			Owner: "alice", RemotePath: "a.bin",
			ClientSize:       int64(len(payload)),
			ExpectedChecksum: hex.EncodeToString(sum[:]), Verify: true,
		}, route, bytes.NewReader(payload))
	if err == nil {
		t.Fatal("目标内容与期望不符 ⇒ 必须失败（否则坏数据被交付）")
	}
}

// TestAttemptExternalTransfer_VerifyMismatchFailsAndRemoves 分块上传 → 外部卷：写完必须
// **校验目标内容**（此前只比大小）。内容被静默篡改 ⇒ 删目标 + 失败。
func TestAttemptExternalTransfer_VerifyMismatchFailsAndRemoves(t *testing.T) {
	t.Parallel()
	payload := []byte("chunked-external-verify")
	sum := sha256.Sum256(payload)
	staging := filepath.Join(t.TempDir(), "staging.bin")
	if err := os.WriteFile(staging, payload, 0o600); err != nil {
		t.Fatalf("写 staging: %v", err)
	}
	// sink 的 MetaFS 报「正确摘要」，但 OpenRead 返回被篡改内容 ⇒ 必 mismatch。
	fs := &corruptFS{meta: &meta.FileMeta{
		Version: 1, ChunkSize: int64(len(payload)), Size: int64(len(payload)),
		TotalSHA256: hex.EncodeToString(sum[:]),
		Chunks:      []meta.ChunkMeta{{Size: int64(len(payload)), SHA256: hex.EncodeToString(sum[:])}},
	}}
	// statSize 必须等于 TotalSize：否则会先被「写后大小复核」拦下，掩盖内容校验的判据。
	sink := &corruptingSink{metaCaptureSink: &metaCaptureSink{statSize: int64(len(payload))}, fs: fs}
	session := &ChunkedUploadSession{
		UploadID: "u1", Filename: "a.bin",
		TotalSize:    int64(len(payload)),
		FileChecksum: hex.EncodeToString(sum[:]),
	}
	svc := newDirsEnv(t).svc
	sum2 := sha256.Sum256(payload)
	md5sum := md5.Sum(payload) //nolint:gosec // 测试向量
	err := svc.attemptExternalTransfer(context.Background(), session, "user/a.bin", staging, sink,
		writeDigest{SHA256: hex.EncodeToString(sum2[:]), MD5: hex.EncodeToString(md5sum[:]), Size: int64(len(payload))})
	if err == nil {
		t.Fatal("目标内容与声明 checksum 不符 ⇒ 必须失败（否则坏数据被交付）")
	}
}

// keyMappingSink 是暴露「校验键映射」的 sink 替身（与 WriteFile 同一映射）。
type keyMappingSink struct {
	*metaCaptureSink
	fs        syncpkg.FS
	mappedKey string
}

func (s *keyMappingSink) MetaFS() syncpkg.FS { return s.fs }

// VerifyKey 让写入面自报「写后校验应使用的卷内键」（与 WriteFile 的键映射同源）。
func (s *keyMappingSink) VerifyKey(string) (string, bool) { return s.mappedKey, true }

// TestVerifyWrittenTarget_UsesSinkVerifyKey **核心**：校验必须用写入面给出的键。
//
// 真机实测教训（2026-12-03）：只传域侧 rel（`user/a/b.bin`）而下层 FS 期望卷内键
// （`<owner>/user/a/b.bin`）⇒ Stat 不可见 ⇒ 被判 mismatch ⇒ **删目标 + 上传 500**
// （把好文件当坏文件）。单测替身曾因「FS 不校验键」而掩盖该缺陷。
func TestVerifyWrittenTarget_UsesSinkVerifyKey(t *testing.T) {
	t.Parallel()
	payload := []byte("mapped-key-payload")
	sum := sha256.Sum256(payload)
	const mapped = "owner/user/a/b.bin"

	// 只有**映射后的键**下才有内容 ⇒ 用错键必然 Stat 失败 ⇒ 可检出「键口径」缺陷。
	fs := &keyAwareFS{content: map[string][]byte{mapped: payload}, meta: &meta.FileMeta{
		Version: 1, ChunkSize: int64(len(payload)), Size: int64(len(payload)),
		TotalSHA256: hex.EncodeToString(sum[:]),
		Chunks:      []meta.ChunkMeta{{Size: int64(len(payload)), SHA256: hex.EncodeToString(sum[:])}},
	}}
	sink := &keyMappingSink{metaCaptureSink: &metaCaptureSink{}, fs: fs, mappedKey: mapped}
	svc := newDirsEnv(t).svc

	err := svc.verifyWrittenTargetBySink(context.Background(), sink, "user/a/b.bin",
		writeDigest{SHA256: hex.EncodeToString(sum[:]), Size: int64(len(payload))}, nil)
	if err != nil {
		t.Fatalf("用映射键应校验通过（用错键会误判 mismatch 并删好文件）：%v", err)
	}
}

// TestVerifyWrittenTarget_NoVerifyKeySkips 写入面不能给出校验键 ⇒ **跳过校验**（fail-open），
// 绝不因为键口径不明而删掉正确文件。
func TestVerifyWrittenTarget_NoVerifyKeySkips(t *testing.T) {
	t.Parallel()
	fs := &keyAwareFS{content: map[string][]byte{}, meta: &meta.FileMeta{
		Version: 1, ChunkSize: 4, Size: 4, TotalSHA256: "x",
		Chunks: []meta.ChunkMeta{{Size: 4, SHA256: "x"}},
	}}
	sink := &metaCaptureSink{metaFS: fs} // 不实现 VerifyKey
	svc := newDirsEnv(t).svc
	if err := svc.verifyWrittenTargetBySink(context.Background(), sink, "user/a.bin",
		writeDigest{SHA256: "x", Size: 4}, nil); err != nil {
		t.Fatalf("键口径未知时应跳过（fail-open），不得报错：%v", err)
	}
}

// keyAwareFS 是「按 key 取内容」的 FS 替身（键不存在 ⇒ OpenRead 报不存在）。
type keyAwareFS struct {
	syncpkg.FS
	content map[string][]byte
	meta    *meta.FileMeta
}

func (f *keyAwareFS) OpenRead(_ context.Context, rel string) (io.ReadCloser, error) {
	b, ok := f.content[rel]
	if !ok {
		return nil, os.ErrNotExist
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

func (f *keyAwareFS) FileMeta(context.Context, string) (*meta.FileMeta, error) { return f.meta, nil }

// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package shardseal

// reencrypt_block_test.go 钉住「单块重加密与整文件加密逐字节一致」（2026-12-04）。
//
// 这是「只重新下载/上传问题块」的正确性前提：重算出的 blob 必须与写路径产出的
// **同名同字节**，才能直接覆盖缺失块而不改 meta。

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"testing"
)

// TestReencryptBlock_MatchesOriginalCiphertext 重算的密文/名字必须与整文件加密一致。
func TestReencryptBlock_MatchesOriginalCiphertext(t *testing.T) {
	t.Parallel()
	secret := []byte("conv-test-volume-key-0001")
	payload := bytes.Repeat([]byte("reencrypt-block-"), 40<<10) // 多块
	outDir := t.TempDir()
	av, aerr := ResolveAlgorithm(AlgorithmNameConvergent)
	if aerr != nil {
		t.Fatalf("ResolveAlgorithm: %v", aerr)
	}
	res, err := EncryptShardsBytes(payload, "a.bin", outDir, secret,
		BlockPolicy{Mode: "random", Min: 64, Max: 128}, 0, av)
	if err != nil {
		t.Fatalf("EncryptShardsBytes: %v", err)
	}
	if len(res.Meta.Chunks) < 2 {
		t.Fatalf("夹具应产生多块（got %d）", len(res.Meta.Chunks))
	}
	cid, derr := hex.DecodeString(res.Meta.Original.SHA256)
	if derr != nil {
		t.Fatalf("CID: %v", derr)
	}
	salt, serr := base64.StdEncoding.DecodeString(res.Meta.Salt)
	if serr != nil {
		t.Fatalf("salt: %v", serr)
	}
	ci := res.Meta.Chunks[1]
	plain := payload[ci.Offset : ci.Offset+ci.OrigSize]
	blk := make([]Blocklet, 0, len(ci.Blocklets))
	for _, b := range ci.Blocklets {
		blk = append(blk, Blocklet{Offset: b.Offset, Size: b.Size})
	}
	name, blob, rerr := ReencryptBlock(secret, res.Meta.AlgoVersion, cid, salt, int64(ci.Index), plain, blk)
	if rerr != nil {
		t.Fatalf("ReencryptBlock: %v", rerr)
	}
	if name != ci.FileName {
		t.Fatalf("分块名不一致：got %s want %s（换成不同名就会留下孤儿且 meta 仍指向缺失块）", name, ci.FileName)
	}
	sum := sha256.Sum256(blob)
	if len(blob) != int(ci.EncSize) {
		t.Fatalf("密文大小不一致：got %d want %d", len(blob), ci.EncSize)
	}
	// 逐字节一致（写路径把该块写成 testdata 外的文件；这里比对整块内容的哈希）
	if got, want := hex.EncodeToString(sum[:]), ci.EncSHA256; got != want {
		t.Fatalf("密文摘要不一致：got %s want %s", got, want)
	}
}

// TestReencryptBlock_RejectsV1 v1（随机档）无法复现同一密文 ⇒ 必须 fail-closed。
func TestReencryptBlock_RejectsV1(t *testing.T) {
	t.Parallel()
	_, _, err := ReencryptBlock([]byte("k"), AlgoV1GCM, make([]byte, 32), []byte("salt"), 0, []byte("x"), nil)
	if err == nil {
		t.Fatal("v1 必须返回 ErrReencryptUnsupported（不得假装可复现）")
	}
}

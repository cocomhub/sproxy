// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cipherstream

// random_access_test.go 覆盖分块加密格式的**随机访问与尺寸探测**能力
// （2026-12 覆盖率核对：`SeekPlain` / `PlaintextSize` 此前 0% 覆盖，
//  而它们是加密卷 Range 读、断点续传、播放器拖动的基础）。
//
// 最关键的不只是"结果对"，还有**性能不变量**：
// 定位到靠后的明文偏移时，不得解密前面的块（只读 4B 长度头 + Seek）——
// 否则 1 GiB 文件读末尾 1 KiB 要解 1 GiB。

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"io"
	"testing"
)

func raTestCfg() Config { return Config{Magic: []byte("RA-MAGIC"), ChunkSize: 256, Label: "ra"} }

// sealBlocks 把 plain 用真实写入路径加密成密文。
func sealBlocks(t *testing.T, cfg Config, plain []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w, err := NewWriter(testKey(), &buf, cfg)
	if err != nil {
		t.Fatalf("NewWriter: %v", err)
	}
	if _, werr := w.Write(plain); werr != nil {
		t.Fatalf("Write: %v", werr)
	}
	if cerr := w.Close(); cerr != nil {
		t.Fatalf("Close: %v", cerr)
	}
	return buf.Bytes()
}

// countingReadSeeker 统计**实际 Read 的字节数**（Seek 不计），用于验证跳过不解密。
type countingReadSeeker struct {
	*bytes.Reader
	readBytes int64
}

func (c *countingReadSeeker) Read(p []byte) (int, error) {
	n, err := c.Reader.Read(p)
	c.readBytes += int64(n)
	return n, err
}

// TestOverheadConstants 长度派生常量必须与真实 GCM 参数一致（防与实现漂移）。
func TestOverheadConstants(t *testing.T) {
	t.Parallel()
	if got, want := SealOverhead(), 12+16; got != want {
		t.Fatalf("SealOverhead = %d, want %d（nonce+GCM tag）", got, want)
	}
	if got, want := ChunkOverhead(), 4+12+16; got != want {
		t.Fatalf("ChunkOverhead = %d, want %d（长度前缀+nonce+tag）", got, want)
	}
	if got, want := HeaderLen([]byte("MAGIC")), len("MAGIC")+4; got != want {
		t.Fatalf("HeaderLen = %d, want %d", got, want)
	}
}

// TestPlaintextSize_MatchesWritten 尺寸探测必须等于真实明文长度（不解密）。
func TestPlaintextSize_MatchesWritten(t *testing.T) {
	t.Parallel()
	cfg := raTestCfg()
	plain := bytes.Repeat([]byte("0123456789"), 100) // 1000B / chunk 256 ⇒ 4 块
	sealed := sealBlocks(t, cfg, plain)

	got, err := PlaintextSize(bytes.NewReader(sealed), cfg.Magic)
	if err != nil {
		t.Fatalf("PlaintextSize: %v", err)
	}
	if got != int64(len(plain)) {
		t.Fatalf("PlaintextSize = %d, want %d", got, len(plain))
	}
}

// TestPlaintextSize_EmptyPlaintext 空明文（只有头，无块）⇒ 0。
func TestPlaintextSize_EmptyPlaintext(t *testing.T) {
	t.Parallel()
	cfg := raTestCfg()
	sealed := sealBlocks(t, cfg, nil)
	got, err := PlaintextSize(bytes.NewReader(sealed), cfg.Magic)
	if err != nil {
		t.Fatalf("PlaintextSize: %v", err)
	}
	if got != 0 {
		t.Fatalf("空明文 PlaintextSize = %d, want 0", got)
	}
}

// TestPlaintextSize_RejectsBadBlockLen 非法块长（< seal 开销）必须报错，不得静默算错长度。
func TestPlaintextSize_RejectsBadBlockLen(t *testing.T) {
	t.Parallel()
	cfg := raTestCfg()
	bad := append([]byte{}, cfg.Magic...)
	var sz [4]byte
	binary.BigEndian.PutUint32(sz[:], uint32(cfg.chunkSize()))
	bad = append(bad, sz[:]...)
	var lb [4]byte
	binary.BigEndian.PutUint32(lb[:], 3) // < SealOverhead
	bad = append(bad, lb[:]...)

	if _, err := PlaintextSize(bytes.NewReader(bad), cfg.Magic); err == nil {
		t.Fatal("非法块长应报错")
	}
}

// TestSeekPlain_ReadsFromAnyOffset 任意明文偏移定位后读到内容必须与原文一致。
func TestSeekPlain_ReadsFromAnyOffset(t *testing.T) {
	t.Parallel()
	cfg := raTestCfg()
	plain := make([]byte, 1000)
	if _, err := rand.Read(plain); err != nil {
		t.Fatalf("rand: %v", err)
	}
	sealed := sealBlocks(t, cfg, plain)

	for _, off := range []int64{0, 1, 255, 256, 257, 500, 999, 1000} {
		r, err := NewReader(testKey(), bytes.NewReader(sealed), cfg)
		if err != nil {
			t.Fatalf("off=%d NewReader: %v", off, err)
		}
		if serr := r.SeekPlain(off); serr != nil {
			t.Fatalf("off=%d SeekPlain: %v", off, serr)
		}
		got, rerr := io.ReadAll(r)
		if rerr != nil {
			t.Fatalf("off=%d ReadAll: %v", off, rerr)
		}
		want := plain[off:]
		if !bytes.Equal(got, want) {
			t.Fatalf("off=%d 内容不一致（got %d B, want %d B）", off, len(got), len(want))
		}
	}
}

// TestSeekPlain_SkipsWithoutReadingBlocks 性能不变量：跳到第 N 块只读前面每块的
// 4B 长度头，**不读**其密文体（否则大文件尾部读取代价与文件大小线性相关）。
func TestSeekPlain_SkipsWithoutReadingBlocks(t *testing.T) {
	t.Parallel()
	cfg := raTestCfg()
	const blocks = 10
	plain := bytes.Repeat([]byte("x"), cfg.chunkSize()*blocks)
	sealed := sealBlocks(t, cfg, plain)

	cs := &countingReadSeeker{Reader: bytes.NewReader(sealed)}
	r, err := NewReader(testKey(), cs, cfg)
	if err != nil {
		t.Fatalf("NewReader: %v", err)
	}
	before := cs.readBytes
	// 定位到最后一块的起始位置（跳过前 9 块的密文体）。
	if serr := r.SeekPlain(int64(cfg.chunkSize() * (blocks - 1))); serr != nil {
		t.Fatalf("SeekPlain: %v", serr)
	}
	skipped := cs.readBytes - before
	// 允许：9 个 4B 长度头 + 目标块整块（密文体 + 4B 头）。
	maxAllowed := int64((blocks-1)*4 + cfg.chunkSize() + ChunkOverhead())
	if skipped > maxAllowed {
		t.Fatalf("跳过时读取了 %d B，超过上限 %d B ⇒ 前面块被整块读入（丧失随机访问收益）",
			skipped, maxAllowed)
	}
}

// TestSeekPlain_NegativeOffsetRejected 负偏移必须报错（不是静默归零）。
func TestSeekPlain_NegativeOffsetRejected(t *testing.T) {
	t.Parallel()
	cfg := raTestCfg()
	sealed := sealBlocks(t, cfg, []byte("abc"))
	r, err := NewReader(testKey(), bytes.NewReader(sealed), cfg)
	if err != nil {
		t.Fatalf("NewReader: %v", err)
	}
	if serr := r.SeekPlain(-1); serr == nil {
		t.Fatal("负偏移应报错")
	}
}

// TestSeekPlain_UnsupportedSeeker 底层不可 Seek ⇒ 明确返回 ErrSeekUnsupported
// （调用方据此回落「顺序读丢弃」路径，不得静默给错数据）。
func TestSeekPlain_UnsupportedSeeker(t *testing.T) {
	t.Parallel()
	cfg := raTestCfg()
	sealed := sealBlocks(t, cfg, []byte("payload"))
	r, err := NewReader(testKey(), io.LimitReader(bytes.NewReader(sealed), int64(len(sealed))), cfg)
	if err != nil {
		t.Fatalf("NewReader: %v", err)
	}
	if serr := r.SeekPlain(1); !errors.Is(serr, ErrSeekUnsupported) {
		t.Fatalf("不可 Seek 应返回 ErrSeekUnsupported, got %v", serr)
	}
}

// TestSeekPlain_BeyondEndErrors 超出明文总长的偏移必须报错（不是静默 EOF）。
func TestSeekPlain_BeyondEndErrors(t *testing.T) {
	t.Parallel()
	cfg := raTestCfg()
	plain := bytes.Repeat([]byte("y"), cfg.chunkSize()+10)
	sealed := sealBlocks(t, cfg, plain)
	r, err := NewReader(testKey(), bytes.NewReader(sealed), cfg)
	if err != nil {
		t.Fatalf("NewReader: %v", err)
	}
	if serr := r.SeekPlain(int64(len(plain)) + 1); serr == nil {
		t.Fatal("超出末尾的偏移应报错")
	}
}

// TestPlaintextSize_RejectsTruncatedHeader 文件短于密文头时不得当作空明文；否则上层会把
// 损坏/截断的加密文件当 0 字节成功响应（客户端静默拿到空文件）。
func TestPlaintextSize_RejectsTruncatedHeader(t *testing.T) {
	t.Parallel()
	cfg := raTestCfg()
	if _, err := PlaintextSize(bytes.NewReader([]byte("short")), cfg.Magic); err == nil {
		t.Fatal("截断密文头应报错")
	}
}

// TestPlaintextSize_RejectsWrongMagic magic 不匹配（错文件/错密钥/损坏）必须 fail-closed。
func TestPlaintextSize_RejectsWrongMagic(t *testing.T) {
	t.Parallel()
	cfg := raTestCfg()
	sealed := sealBlocks(t, cfg, []byte("0123456789"))
	bad := append([]byte("XXXXX"), sealed[len(cfg.Magic):]...)
	if _, err := PlaintextSize(bytes.NewReader(bad), cfg.Magic); err == nil {
		t.Fatal("magic 不匹配应报错")
	}
}

// TestPlaintextSize_RejectsPartialHeader 文件长度达到 magic 但缺少 4B chunk-size 头时
// 不得当作空明文成功；必须按截断密文 fail-closed。
func TestPlaintextSize_RejectsPartialHeader(t *testing.T) {
	t.Parallel()
	cfg := raTestCfg()
	partial := append([]byte{}, cfg.Magic...)
	partial = append(partial, 0x00, 0x00) // 仅 2/4 字节 chunk-size
	if _, err := PlaintextSize(bytes.NewReader(partial), cfg.Magic); err == nil {
		t.Fatal("缺少完整 chunk-size 头应报错")
	}
}

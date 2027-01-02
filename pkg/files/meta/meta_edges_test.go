// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package meta

// meta_edges_test.go 补齐本轮发现的零覆盖/半覆盖分支（80.0%）：
//   - `WrapReader` / `metaReader`（0 覆盖）：边读边算 meta（Read/Calc/Close），
//     Finish 后再读 ⇒ 报错；close 在可关/不可关 reader 上的行为；
//   - `AssertChecksumProvider`（0 覆盖）：能力探测两态；
//   - `IsMetaName`（0 覆盖）：`.meta` 后缀判定；
//   - `NewSingleChunk`（0 覆盖）：presign 直传的单块 meta（Size>0 一块覆盖全文件；
//     Size==0 无分块），且必须通过 `Validate`；
//   - `Validate` / `validateChunkCoverage` / `validateHeader` 的每条拒绝分支；
//   - `Unmarshal` 的两类失败（JSON 畸形 / 结构非法）与 `Marshal` 的分块数上限拒绝。

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"strings"
	"testing"
)

// TestWrapReader_StreamsAndCalc 锁定「边读边算」：读完即可取到与整文件哈希一致的 FileMeta；
// Close 在不可关 reader 上 no-op、在可关 reader 上转发关闭。
func TestWrapReader_StreamsAndCalc(t *testing.T) {
	t.Parallel()
	content := []byte("hello meta calculator stream")
	mr, err := WrapReader(bytes.NewReader(content), int64(len(content)), 8)
	if err != nil {
		t.Fatalf("WrapReader: %v", err)
	}
	got, rerr := io.ReadAll(mr)
	if rerr != nil {
		t.Fatalf("读流: %v", rerr)
	}
	if !bytes.Equal(got, content) {
		t.Fatalf("读回内容不符: %q", got)
	}
	fm := mr.Calc().Finish()
	if fm.Size != int64(len(content)) {
		t.Errorf("Size = %d，want %d", fm.Size, len(content))
	}
	sum := sha256.Sum256(content)
	if fm.TotalSHA256 != hex.EncodeToString(sum[:]) {
		t.Errorf("TotalSHA256 不符: %q", fm.TotalSHA256)
	}
	if len(fm.Chunks) != 4 { // 8 字节块：8+8+8+6
		t.Errorf("分块数 = %d，want 4", len(fm.Chunks))
	}
	if verr := Validate(fm); verr != nil {
		t.Errorf("WrapReader 产出的 meta 应通过 Validate: %v", verr)
	}
	// bytes.Reader 不是 io.Closer ⇒ Close 应为 no-op（nil）。
	if cerr := mr.Close(); cerr != nil {
		t.Errorf("不可关 reader 的 Close 应 nil，got %v", cerr)
	}

	// 可关 reader ⇒ Close 转发。
	rc := &recReadCloser{r: strings.NewReader("abc")}
	mr2, err2 := WrapReader(rc, 3, 4)
	if err2 != nil {
		t.Fatalf("WrapReader(closer): %v", err2)
	}
	if cerr := mr2.Close(); cerr != nil || !rc.closed {
		t.Errorf("Close 应转发到底层 closer: err=%v closed=%v", cerr, rc.closed)
	}

	// size/chunkSize <=0 走自适应默认（ChunkSizeForSize），构造仍成功。
	if _, werr := WrapReader(bytes.NewReader(nil), 0, 0); werr != nil {
		t.Errorf("零 size/chunk 应走默认块大小: %v", werr)
	}
}

// recReadCloser 是可观察关闭的 io.ReadCloser。
type recReadCloser struct {
	r      io.Reader
	closed bool
}

func (c *recReadCloser) Read(p []byte) (int, error) { return c.r.Read(p) }
func (c *recReadCloser) Close() error               { c.closed = true; return nil }

// TestMetaReader_ReadAfterFinishErrors 锁定 Finish 之后再读 ⇒ Write 报错并透传给 Read
// （不得静默把字节吃进去却不计入 meta）。
func TestMetaReader_ReadAfterFinishErrors(t *testing.T) {
	t.Parallel()
	mr, err := WrapReader(strings.NewReader("0123456789"), 10, 4)
	if err != nil {
		t.Fatalf("WrapReader: %v", err)
	}
	_ = mr.Calc().Finish() // 提前收尾
	if _, rerr := mr.Read(make([]byte, 4)); rerr == nil {
		t.Error("Finish 后继续读应报错（Finish 后禁止 Write）")
	}
}

// TestAssertChecksumProvider 锁定轻量 checksum 能力探测：未实现 ⇒ (nil,false)；实现 ⇒ 同一对象。
func TestAssertChecksumProvider(t *testing.T) {
	t.Parallel()
	if p, ok := AssertChecksumProvider(nil); p != nil || ok {
		t.Errorf("nil 应 (nil,false)，got %v/%v", p, ok)
	}
	if p, ok := AssertChecksumProvider(struct{}{}); p != nil || ok {
		t.Errorf("未实现者应 (nil,false)，got %v/%v", p, ok)
	}
	impl := &fakeChecksumFS{}
	if p, ok := AssertChecksumProvider(impl); !ok || p != impl {
		t.Errorf("实现者应识别并返回同一对象，got %v/%v", p, ok)
	}
}

// fakeChecksumFS 是 ChecksumProvider 的最小实现。
type fakeChecksumFS struct{}

func (*fakeChecksumFS) ChecksumAndSize(context.Context, string) (string, int64, error) {
	return "sum", 3, nil
}

// TestIsMetaName 锁定 sidecar 名判定（仅 `.meta` 后缀，大小写敏感）。
func TestIsMetaName(t *testing.T) {
	t.Parallel()
	yes := []string{"a.bin.meta", ".meta", "x/.meta"}
	for _, n := range yes {
		if !IsMetaName(n) {
			t.Errorf("IsMetaName(%q) 应为 true", n)
		}
	}
	no := []string{"a.meta.txt", "a.META", "meta", ""}
	for _, n := range no {
		if IsMetaName(n) {
			t.Errorf("IsMetaName(%q) 应为 false", n)
		}
	}
}

// TestNewSingleChunk 锁定 presign 直传的单块 meta：Size>0 时一块覆盖 [0,Size) 且哈希=总哈希；
// Size==0 时无分块；两种都必须通过 Validate。
func TestNewSingleChunk(t *testing.T) {
	t.Parallel()
	sum := strings.Repeat("a", 64)
	fm := NewSingleChunk(1024, sum, "2026-01-01T00:00:00Z", "2026-01-01T00:00:00Z", map[string]any{"k": "v"})
	if len(fm.Chunks) != 1 {
		t.Fatalf("应恰好 1 个分块，got %d", len(fm.Chunks))
	}
	c := fm.Chunks[0]
	if c.Index != 0 || c.Offset != 0 || c.Size != 1024 || c.SHA256 != sum {
		t.Errorf("单块内容不符: %+v", c)
	}
	if fm.ChunkSize != 1024 {
		t.Errorf("ChunkSize = %d，want 1024", fm.ChunkSize)
	}
	if verr := Validate(fm); verr != nil {
		t.Errorf("单块 meta 应通过 Validate: %v", verr)
	}

	// Size==0：无分块（合法空文件）。
	empty := NewSingleChunk(0, sum, "", "", nil)
	if len(empty.Chunks) != 0 || empty.Size != 0 {
		t.Errorf("零字节不应有分块: %+v", empty)
	}
	if verr := Validate(empty); verr != nil {
		t.Errorf("空文件 meta 应通过 Validate: %v", verr)
	}
}

// TestValidate_RejectBranches 逐条锁定 Validate 的拒绝分支（fail-closed）。
func TestValidate_RejectBranches(t *testing.T) {
	t.Parallel()
	good := NewSingleChunk(10, strings.Repeat("a", 64), "", "", nil)
	if err := Validate(good); err != nil {
		t.Fatalf("基线 meta 应合法: %v", err)
	}
	cases := []struct {
		name string
		mut  func(m *FileMeta)
		want string
	}{
		{"版本未知", func(m *FileMeta) { m.Version = 999 }, "未知版本"},
		{"负 size", func(m *FileMeta) { m.Size = -1 }, "size 非法"},
		{"缺总哈希", func(m *FileMeta) { m.TotalSHA256 = "" }, "SHA-256 缺失"},
		{"分块大小非正", func(m *FileMeta) { m.ChunkSize = 0 }, "分块大小非法"},
		{"分块数超上限", func(m *FileMeta) {
			m.Chunks = make([]ChunkMeta, maxMetaChunks+1)
		}, "超上限"},
		{"Size=0 但有分块", func(m *FileMeta) { m.Size = 0 }, "Size==0 但分块非空"},
		{"分块 index 不连续", func(m *FileMeta) { m.Chunks[0].Index = 5 }, "不连续"},
		{"分块 offset 不连续", func(m *FileMeta) { m.Chunks[0].Offset = 1 }, "偏移"},
		{"分块大小非法", func(m *FileMeta) { m.Chunks[0].Size = 0 }, "大小非法"},
		{"分块缺 SHA", func(m *FileMeta) { m.Chunks[0].SHA256 = "" }, "缺失 SHA-256"},
		{"覆盖和超 Size", func(m *FileMeta) { m.Chunks[0].Size = 11 }, "超出 Size"},
		{"覆盖不足 Size", func(m *FileMeta) { m.Chunks[0].Size = 9 }, "期望"},
	}
	for _, tc := range cases {
		m := *good
		m.Chunks = append([]ChunkMeta(nil), good.Chunks...)
		tc.mut(&m)
		err := Validate(&m)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: 应报含 %q 的错误，got %v", tc.name, tc.want, err)
		}
	}
	if err := Validate(nil); err == nil || !strings.Contains(err.Error(), "nil") {
		t.Errorf("nil meta 应报错，got %v", err)
	}
}

// TestMarshalUnmarshal_FailureBranches 锁定序列化/反序列化的 fail-closed：
// Marshal 对超上限分块数**拒绝序列化**（不落必被读侧拒的 sidecar）；
// Unmarshal 拒绝畸形 JSON 与结构非法（即使 JSON 合法）。
func TestMarshalUnmarshal_FailureBranches(t *testing.T) {
	t.Parallel()
	if _, err := Marshal(nil); err == nil {
		t.Error("Marshal(nil) 应报错")
	}
	tooMany := &FileMeta{
		Version: metaVersion, Size: int64(maxMetaChunks) + 1, TotalSHA256: strings.Repeat("a", 64),
		ChunkSize: 1, Chunks: make([]ChunkMeta, maxMetaChunks+1),
	}
	if _, err := Marshal(tooMany); err == nil || !strings.Contains(err.Error(), "超上限") {
		t.Errorf("超上限分块数应拒绝序列化，got %v", err)
	}
	if _, err := Unmarshal([]byte("{not-json")); err == nil || !strings.Contains(err.Error(), "解析失败") {
		t.Errorf("畸形 JSON 应报解析失败，got %v", err)
	}
	// 合法 JSON 但结构非法（缺 TotalSHA256）⇒ Validate 拒绝。
	if _, err := Unmarshal([]byte(fmt.Sprintf(`{"version":%d,"size":1,"chunk_size":1}`, metaVersion))); err == nil {
		t.Error("缺 TotalSHA256 的 JSON 应被 Validate 拒绝")
	}
}

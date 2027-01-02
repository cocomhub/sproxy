// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package transfer

// transfer_edges_test.go 补齐本轮发现的未覆盖分支（78.8%）：
//   - `AutoRel`（0 覆盖）：basename 派生（空/无斜杠/带目录/尾斜杠）；
//   - `newCipherWriter`：密钥长度非 32 / 未知算法 ⇒ 报错；空 cipher 名走默认；
//   - `unixToTime`：<=0 视为 epoch 0（不伪造时间）；
//   - `Register`：空名 / 重复注册 ⇒ **panic**（装配期 fail-fast）；
//   - `writeTarEntry`：ctx 取消 / nil Reader / 写入错误 ⇒ 报错；
//   - `Pack`：坏算法名（压缩初始化失败）/ 坏密钥（加密 writer 失败）/ 条目错误；
//   - `Execute`：空 entries / nil 目标；
//   - `verifyAfterWrite`：meta 非法（非 mismatch）⇒ 报错但**不删**产物；
//   - `writeUnique`：Stat 非 NotExist 错误 ⇒ fail-closed；WriteIfAbsent 其它错误 ⇒ 删残骸；
//   - `executePacked`：覆盖保护拒绝（ErrExists）时也要 join goroutine 并返回错误。

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/compressx"
	"github.com/cocomhub/sproxy/pkg/files/meta"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// TestAutoRel 锁定目标相对路径的自动派生（源 basename）。
func TestAutoRel(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"":                 "",
		"a.txt":            "a.txt",
		"dir/sub/a.txt":    "a.txt",
		"dir/":             "",
		"/abs/x.bin":       "x.bin",
		"deep/nest/y.go":   "y.go",
		"no-slash-file":    "no-slash-file",
		"trailing-s/x/":    "",
		"double//slash.go": "slash.go",
	}
	for in, want := range cases {
		if got := AutoRel(in); got != want {
			t.Errorf("AutoRel(%q) = %q，want %q", in, got, want)
		}
	}
}

// TestNewCipherWriter_Errors 锁定加密 writer 构造的两条失败：密钥长度非 32、未知算法名；
// 以及 cipher 名为空走默认算法（可正常写）。
func TestNewCipherWriter_Errors(t *testing.T) {
	t.Parallel()
	if _, err := newCipherWriter(&bytes.Buffer{}, "aes-256-gcm", []byte("short")); err == nil || !strings.Contains(err.Error(), "32 字节") {
		t.Errorf("非 32 字节密钥应报错，got %v", err)
	}
	if _, err := newCipherWriter(&bytes.Buffer{}, "bogus-cipher", make([]byte, 32)); err == nil {
		t.Error("未知 cipher 算法应报错")
	}
	// 空 cipher 名 → 默认（aes-256-gcm），可写可关。
	w, err := newCipherWriter(&bytes.Buffer{}, "", make([]byte, 32))
	if err != nil {
		t.Fatalf("默认 cipher 应成功: %v", err)
	}
	if _, werr := w.Write([]byte("data")); werr != nil {
		t.Errorf("写入失败: %v", werr)
	}
	if cerr := w.Close(); cerr != nil {
		t.Errorf("关闭失败: %v", cerr)
	}
}

// TestUnixToTime 锁定时间转换：<=0 ⇒ epoch 0（不伪造时间）；正数 ⇒ 对应时刻。
func TestUnixToTime(t *testing.T) {
	t.Parallel()
	if got := unixToTime(0); !got.Equal(time.Unix(0, 0)) {
		t.Errorf("unixToTime(0) = %v，want epoch 0", got)
	}
	if got := unixToTime(-100); !got.Equal(time.Unix(0, 0)) {
		t.Errorf("unixToTime(-100) = %v，want epoch 0", got)
	}
	if got := unixToTime(1700000000); got.Unix() != 1700000000 {
		t.Errorf("unixToTime(1700000000) = %v", got)
	}
}

// TestRegister_PanicPaths 锁定注册表的 fail-fast：空名与重复注册必须 panic（防静默覆盖）。
// 两个 panic 都在写入 map 之前发生 ⇒ 不污染全局注册表（可并行）。
func TestRegister_PanicPaths(t *testing.T) {
	t.Parallel()
	func() {
		defer func() {
			if recover() == nil {
				t.Error("空名注册必须 panic")
			}
		}()
		Register("", func(PreprocessorConfig) (Preprocessor, error) { return nil, nil })
	}()
	func() {
		defer func() {
			if recover() == nil {
				t.Error("重复注册必须 panic")
			}
		}()
		// "tar" 已由 init() 注册。
		Register("tar", func(PreprocessorConfig) (Preprocessor, error) { return nil, nil })
	}()
}

// errReader 立即报错（模拟源读失败）。
type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }

// TestWriteTarEntry_Errors 锁定 tar 条目写入的三条失败：ctx 取消 / nil Reader / 内容读失败。
// （ctx==nil 走「不检查取消」分支——也要被覆盖。）
func TestWriteTarEntry_Errors(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	tw := tarWriter(&buf)

	// ① ctx 取消 ⇒ ctx.Err()。
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := writeTarEntry(canceled, tw, SourceEntry{Rel: "a.txt", Size: 1, Reader: strings.NewReader("x")}); !errors.Is(err, context.Canceled) {
		t.Errorf("ctx 取消应返回 ctx.Err()，got %v", err)
	}
	// ② nil Reader ⇒ 报错（打包需内容流）。
	if err := writeTarEntry(context.Background(), tw, SourceEntry{Rel: "b.txt", Size: 1}); err == nil || !strings.Contains(err.Error(), "无 Reader") {
		t.Errorf("nil Reader 应报错，got %v", err)
	}
	// ③ 读内容失败 ⇒ 报错。
	boom := errors.New("read boom")
	if err := writeTarEntry(context.Background(), tw, SourceEntry{Rel: "c.txt", Size: 5, Reader: errReader{err: boom}}); err == nil {
		t.Error("源读失败应报错")
	}
	// ④ 正常写一条（ctx==nil 分支：不检查取消）。用**全新** tar writer：
	//    上一步内容读失败已让旧 writer 处于「欠写」状态，后续 WriteHeader 必然报错。
	var buf2 bytes.Buffer
	tw2 := tarWriter(&buf2)
	if err := writeTarEntry(nil, tw2, SourceEntry{Rel: "d.txt", Size: 1, Reader: strings.NewReader("x")}); err != nil { //nolint:staticcheck // nil ctx 是刻意覆盖的「不检查取消」分支
		t.Errorf("正常条目应写入成功: %v", err)
	}
	if cerr := tw2.Close(); cerr != nil {
		t.Errorf("tar 收尾: %v", cerr)
	}
}

// TestPack_Errors 锁定 Pack 的失败分支：坏压缩算法（初始化失败）/ 坏加密密钥 / 条目错误。
func TestPack_Errors(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// ① 未知压缩算法 ⇒ NewWriter 失败（且仍要关掉已套上的加密层，不 panic）。
	p := &TarPreprocessor{Compression: compressx.Algorithm("bogus")}
	if err := p.Pack(ctx, []SourceEntry{{Rel: "a.txt", Size: 1, Reader: strings.NewReader("x")}}, &bytes.Buffer{}); err == nil {
		t.Error("未知压缩算法应报错")
	}
	// ② 带加密但密钥长度错 ⇒ 加密层初始化失败。
	p2 := &TarPreprocessor{Compression: compressx.Gzip, EncryptKey: []byte("short")}
	if err := p2.Pack(ctx, []SourceEntry{{Rel: "a.txt", Size: 1, Reader: strings.NewReader("x")}}, &bytes.Buffer{}); err == nil {
		t.Error("坏密钥应报错")
	}
	// ③ 条目错（nil Reader）⇒ Pack 返回错误（Close 依序执行不 panic）。
	p3 := &TarPreprocessor{Compression: compressx.Gzip, EncryptKey: make([]byte, 32)}
	if err := p3.Pack(ctx, []SourceEntry{{Rel: "a.txt", Size: 1}}, &bytes.Buffer{}); err == nil {
		t.Error("nil Reader 条目应报错")
	}
}

// TestExecute_EmptyAndNilDestination 锁定 Execute 的两个入口守卫。
func TestExecute_EmptyAndNilDestination(t *testing.T) {
	t.Parallel()
	if _, err := Execute(context.Background(), TransferRequest{}); !errors.Is(err, ErrEmptySource) {
		t.Errorf("空 entries 应 ErrEmptySource，got %v", err)
	}
	if _, err := Execute(context.Background(), TransferRequest{
		Entries: []SourceEntry{{Rel: "a.txt", Size: 1, Reader: strings.NewReader("x")}},
	}); !errors.Is(err, ErrNoDestination) {
		t.Errorf("nil 目标应 ErrNoDestination，got %v", err)
	}
}

// tarWriter 建一个 tar.Writer（小 helper，避免每处重复 import 用法）。
func tarWriter(w io.Writer) *tar.Writer { return tar.NewWriter(w) }

// TestVerifyAfterWrite_MetaInvalidDoesNotDelete 锁定「meta 非法 / 读取失败」类错误：
// 报错但**不删**产物（无法证明内容错；只有 mismatch 才删）。
func TestVerifyAfterWrite_MetaInvalidDoesNotDelete(t *testing.T) {
	t.Parallel()
	v := &memVol{memFS: newMemFS(), scheme: "vault", name: "vol1"}
	bad := &badMetaVol{memVol: v}
	_, err := Execute(context.Background(), TransferRequest{
		Entries:     []SourceEntry{{Rel: "a.txt", Size: 1, Reader: strings.NewReader("x")}},
		Destination: bad, Scheme: "vault", Volume: "vol1", Rel: "out.bin",
	})
	if err == nil {
		t.Fatal("meta 非法应报错")
	}
	if _, ok := v.files["out.bin"]; !ok {
		t.Error("meta 非法（非 mismatch）不得删除产物")
	}
}

// badMetaVol 同时提供 VolumeFS 与 meta.Provider（非法 meta）。
type badMetaVol struct {
	*memVol
}

func (b *badMetaVol) FileMeta(context.Context, string) (*meta.FileMeta, error) {
	return &meta.FileMeta{}, nil
}

// statErrFS 的 Stat 恒返回非 NotExist 错误（模拟存在性检查故障）。
// 只嵌 `syncpkg.FS` 接口（不暴露 WriteIfAbsent）以强制走「存在性检查」分支。
type statErrFS struct{ syncpkg.FS }

func (s *statErrFS) Stat(context.Context, string) (*syncpkg.Entry, error) {
	return nil, errors.New("stat boom")
}

// TestWriteUnique_StatErrorFailClosed 锁定「无 WriteIfAbsent 能力 + Stat 报非 NotExist 错」
// 必须 fail-closed（不得把未确认状态当不存在继续写）。
func TestWriteUnique_StatErrorFailClosed(t *testing.T) {
	t.Parallel()
	if err := writeUnique(context.Background(), &statErrFS{FS: newMemFS()}, "a.bin",
		strings.NewReader("x"), 1, 0, false); err == nil || !strings.Contains(err.Error(), "存在性检查失败") {
		t.Errorf("Stat 故障应 fail-closed，got %v", err)
	}
	// Overwrite=true 不做存在性检查（直接 WriteFile）。
	okFS := &statErrFS{FS: newMemFS()}
	if err := writeUnique(context.Background(), okFS, "a.bin", strings.NewReader("x"), 1, 0, true); err != nil {
		t.Errorf("Overwrite=true 应跳过存在性检查直接写: %v", err)
	}
}

// wiaErrFS 的 WriteIfAbsent 返回非 ErrUnsupported 错误（模拟写失败）。
type wiaErrFS struct{ *memFS }

func (w *wiaErrFS) WriteIfAbsent(context.Context, string, io.Reader, int64, int64) (bool, error) {
	return false, errors.New("write-absent boom")
}

// TestWriteUnique_WriteIfAbsentErrorCleansArtifact 锁定 WriteIfAbsent 写失败时**清理残骸**
// （否则重试会因「目标已存在」被永久阻断）；WriteFile 失败时同样清理。
func TestWriteUnique_WriteIfAbsentErrorCleansArtifact(t *testing.T) {
	t.Parallel()
	m := newMemFS()
	wf := &wiaErrFS{memFS: m}
	if err := writeUnique(context.Background(), wf, "a.bin", strings.NewReader("x"), 1, 0, false); err == nil {
		t.Fatal("WriteIfAbsent 失败应报错")
	}
	if _, ok := m.files["a.bin"]; ok {
		t.Error("失败后不得残留目标对象（否则重试被 ErrExists 永久阻断）")
	}
}

// TestExecutePacked_ExistingTargetRejected 锁定打包转存的覆盖保护：
// 目标已存在且 Overwrite=false ⇒ ErrExists（且不阻塞/不泄漏 goroutine）。
func TestExecutePacked_ExistingTargetRejected(t *testing.T) {
	t.Parallel()
	v := &memVol{memFS: newMemFS(), scheme: "vault", name: "vol1"}
	v.files["p.tar.gz"] = []byte("existing")
	_, err := Execute(context.Background(), TransferRequest{
		Entries:     []SourceEntry{{Rel: "a.txt", Size: 1, Reader: strings.NewReader("x")}},
		Preprocess:  &TarPreprocessor{Compression: compressx.Gzip},
		Destination: v, Scheme: "vault", Volume: "vol1", Rel: "p.tar.gz",
	})
	if !errors.Is(err, ErrExists) {
		t.Errorf("目标已存在应 ErrExists，got %v", err)
	}
	if string(v.files["p.tar.gz"]) != "existing" {
		t.Error("被拒时不得改写已有目标")
	}
}

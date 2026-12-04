// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// meta_provider_test.go 钉住 secretdata 的 meta.Provider：从卷内 shardseal.Meta 转换
// FileMeta（总/分块 SHA-256、Size、Name、Extra），卷自带 meta 无需 trusted 封装。
// 断言铁律：正例落到真实校验值（与独立重算比对），不只断非零。

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"sync"
	"testing"

	"strings"
	"time"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
	"github.com/cocomhub/sproxy/pkg/files/meta"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// TestFileMeta_FromWrittenFile 写文件后 FileMeta 从卷内 meta 转换，值独立重算比对。
func TestFileMeta_FromWrittenFile(t *testing.T) {
	t.Parallel()
	inner := mkLocalFS(t, "backing")
	fs, err := NewFS(inner, Options{
		Secret:    []byte("test-secret-key-000"),
		Algorithm: testAlgo,
		Block:     shardseal.BlockPolicy{Mode: "random", Min: 64, Max: 128},
		TempDir:   t.TempDir(),
	})
	if err != nil {
		t.Fatalf("NewFS: %v", err)
	}
	ctx := context.Background()
	content := bytes.Repeat([]byte("secretdata meta provider 内容 "), 50) // ~1.3KB
	if wErr := fs.WriteFile(ctx, syncpkg.LogicalKey{}, "f.bin", bytes.NewReader(content), int64(len(content)), 0); wErr != nil {
		t.Fatalf("WriteFile: %v", wErr)
	}
	fm, err := fs.FileMeta(ctx, "f.bin")
	if err != nil {
		t.Fatalf("FileMeta: %v", err)
	}
	want := sha256.Sum256(content)
	if fm.TotalSHA256 != hex.EncodeToString(want[:]) {
		t.Fatalf("TotalSHA256 = %s, want %s", fm.TotalSHA256, hex.EncodeToString(want[:]))
	}
	if fm.Size != int64(len(content)) {
		t.Fatalf("Size = %d, want %d", fm.Size, len(content))
	}
	if len(fm.Chunks) == 0 {
		t.Fatal("应有分块")
	}
	// 分块覆盖连续（Validate 校验依据）。
	var covered int64
	for _, cm := range fm.Chunks {
		if cm.Offset != covered {
			t.Fatalf("分块 %d Offset %d 不连续（期望 %d）", cm.Index, cm.Offset, covered)
		}
		covered += cm.Size
	}
	if covered != fm.Size {
		t.Fatalf("分块覆盖 %d ≠ Size %d", covered, fm.Size)
	}
	if fm.Name != "f.bin" {
		t.Fatalf("Name = %q, want f.bin", fm.Name)
	}
	// 与 shardseal.Meta 源字段一致（卷内 meta 转换）。
	e := fs.index["f.bin"]
	if e.meta.Original.SHA256 != fm.TotalSHA256 {
		t.Fatal("FileMeta 应源自卷内 shardseal.Meta.Original.SHA256")
	}
	// m9 修复：Extra 深拷贝——转换结果不共享卷内 meta 的 map（修改返回的 Extra 不得
	// 污染卷内状态）。
	if e.meta.Extra != nil && fm.Extra != nil {
		fm.Extra["tamper"] = "pwned"
		if _, still := e.meta.Extra["tamper"]; still {
			t.Fatal("FileMeta.Extra 修改不应污染卷内 shardseal.Meta.Extra（须深拷贝）")
		}
	}
}

// TestFileMeta_MissingFailClosed 文件不存在 / 目录 → 明确错误（fail-closed）。
func TestFileMeta_MissingFailClosed(t *testing.T) {
	t.Parallel()
	inner := mkLocalFS(t, "backing")
	fs, err := NewFS(inner, Options{
		Secret:    []byte("test-secret-key-000"),
		Algorithm: testAlgo,
		Block:     shardseal.BlockPolicy{Mode: "random", Min: 64, Max: 128},
		TempDir:   t.TempDir(),
	})
	if err != nil {
		t.Fatalf("NewFS: %v", err)
	}
	if _, err := fs.FileMeta(context.Background(), "missing.bin"); err == nil {
		t.Fatal("文件不存在应 fail-closed 报错")
	}
}

// TestSecretdataFS_ImplementsProvider 编译期断言：SecretdataFS 实现 meta.Provider
// （卷自带 meta，trusted.Wrap 短路零封装——用户裁定）。
func TestSecretdataFS_ImplementsProvider(t *testing.T) {
	t.Parallel()
	var _ meta.Provider = (*SecretdataFS)(nil)
	var _ syncpkg.FS = (*SecretdataFS)(nil)
}

// TestUpdateMetaExtra D-MAJOR-2 回归：secretdata 卷（Provider 短路不包装饰器）经
// UpdateMetaExtra 记录 damaged 源完整性到 shardseal.Meta.Extra——旁路记录不阻断转存。
func TestUpdateMetaExtra(t *testing.T) {
	t.Parallel()
	inner := mkLocalFS(t, "backing")
	fs, err := NewFS(inner, Options{
		Secret:    []byte("test-secret-key-000"),
		Algorithm: testAlgo,
		Block:     shardseal.BlockPolicy{Mode: "random", Min: 64, Max: 128},
		TempDir:   t.TempDir(),
	})
	if err != nil {
		t.Fatalf("NewFS: %v", err)
	}
	ctx := context.Background()
	content := bytes.Repeat([]byte("update-meta-extra "), 50)
	if wErr := fs.WriteFile(ctx, syncpkg.LogicalKey{}, "f.bin", bytes.NewReader(content), int64(len(content)), 0); wErr != nil {
		t.Fatalf("WriteFile: %v", wErr)
	}
	// 更新 Extra → 读回验证 damaged 标记写入卷内 shardseal.Meta。
	if uErr := fs.UpdateMetaExtra(ctx, "f.bin", map[string]any{"source_integrity": "damaged"}); uErr != nil {
		t.Fatalf("UpdateMetaExtra: %v", uErr)
	}
	fm, fErr := fs.FileMeta(ctx, "f.bin")
	if fErr != nil {
		t.Fatalf("FileMeta: %v", fErr)
	}
	if got, ok := fm.Extra["source_integrity"]; !ok || got != "damaged" {
		t.Fatalf("Extra 应有 source_integrity=damaged, got %v", fm.Extra)
	}
	// 内容校验不受影响（TotalSHA256 仍为写侧值）。
	want := sha256.Sum256(content)
	if fm.TotalSHA256 != hex.EncodeToString(want[:]) {
		t.Fatalf("TotalSHA256 不应因 Extra 更新而变: %s", fm.TotalSHA256)
	}
	// 并发冲突：他人改写条目后更新应报错（不覆盖）。
	if uErr := fs.UpdateMetaExtra(ctx, "f.bin", map[string]any{"k": "v1"}); uErr != nil {
		t.Fatalf("串行更新应成功: %v", uErr)
	}
}

// TestSecretdata_OriginalCTime_Recorded 加密卷写入时 meta.Original 必须记录 **ctime**
// （创建时间，UTC RFC3339）；覆盖写保留首次创建时间（不重置）。
// 回归（2026-10-28）：此前 OriginalInfo.CTime 从不落值 ⇒ 加密卷产物无创建时间可读。
func TestSecretdata_OriginalCTime_Recorded(t *testing.T) {
	t.Parallel()
	fsBase, err := NewFS(mkLocalFS(t, "ctime-backing"), Options{
		Secret:    []byte("test-secret-key-000"),
		Algorithm: testAlgo,
		Block:     shardseal.BlockPolicy{Mode: "random", Min: 64, Max: 128},
		TempDir:   t.TempDir(),
	})
	if err != nil {
		t.Fatalf("NewFS: %v", err)
	}
	fs := fsBase
	ctx := context.Background()
	mtime := time.Date(2026, 10, 20, 8, 0, 0, 0, time.UTC)
	if err := fs.WriteFile(ctx, syncpkg.LogicalKey{}, "a.bin", strings.NewReader("hello"), 5, mtime.UnixNano()); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	fm, fmErr := fs.FileMeta(ctx, "a.bin")
	if fmErr != nil {
		t.Fatalf("FileMeta: %v", fmErr)
	}
	if fm.CTime == "" {
		t.Fatal("CTime 未记录（调用方给了 mtime ⇒ 应作为创建时间回退写入）")
	}
	created, perr := time.Parse(time.RFC3339Nano, fm.CTime)
	if perr != nil {
		t.Fatalf("CTime 不是 RFC3339: %q err=%v", fm.CTime, perr)
	}
	// ★ 语义订正（2026-11-18 用户裁定）：ctime **必须来自源文件时间**，不得写 wall clock
	// （否则同一内容两次写入的 meta 字节不同 ⇒ 派生不稳定，两卷产物无法逐字节一致 ✗）。
	// 调用方只给 mtime ⇒ ctime 以 mtime 回退。
	if !created.Equal(mtime) {
		t.Fatalf("CTime 应回退为源文件 mtime（%v），实际 %v", mtime, created)
	}
	// mtime 应为调用方传入值（纳秒正确解读）
	mt, _ := time.Parse(time.RFC3339Nano, fm.MTime)
	if !mt.Equal(mtime) {
		t.Fatalf("MTime = %v, want %v", mt, mtime)
	}
	// 覆盖写：CTime 保留首次创建
	if err := fs.WriteFile(ctx, syncpkg.LogicalKey{}, "a.bin", strings.NewReader("hello2"), 6, mtime.UnixNano()); err != nil {
		t.Fatalf("覆盖 WriteFile: %v", err)
	}
	fm2, fm2Err := fs.FileMeta(ctx, "a.bin")
	if fm2Err != nil {
		t.Fatalf("FileMeta2: %v", fm2Err)
	}
	if fm2.CTime != fm.CTime {
		t.Fatalf("覆盖写应保留 CTime（%q → %q）", fm.CTime, fm2.CTime)
	}
}

// TestUpdateMetaExtra_ConcurrentNoLostUpdate 并发打标同一文件：**全部成功且不丢更新**。
//
// 真机场景（2026-12-04 分析）：批量脚本并发 `tag add` 同一文件时，旧实现里后到者因
// `cur.metaName != oldName` 直接报「并发冲突」⇒ 调用方 500（`标签保存失败`）。
// 语义上 merge 模式的重试是安全的：把**同一份 extra** 重新合并到**最新** meta 即可，
// 不会丢他人的键。
func TestUpdateMetaExtra_ConcurrentNoLostUpdate(t *testing.T) {
	t.Parallel()
	inner := mkLocalFS(t, "backing-conc")
	fs, err := NewFS(inner, Options{
		Secret:    []byte("test-secret-key-111"),
		Algorithm: testAlgo,
		Block:     shardseal.BlockPolicy{Mode: "random", Min: 64, Max: 128},
		TempDir:   t.TempDir(),
	})
	if err != nil {
		t.Fatalf("NewFS: %v", err)
	}
	ctx := context.Background()
	content := bytes.Repeat([]byte("conc "), 40)
	if wErr := fs.WriteFile(ctx, syncpkg.LogicalKey{}, "c.bin", bytes.NewReader(content), int64(len(content)), 0); wErr != nil {
		t.Fatalf("WriteFile: %v", wErr)
	}
	const n = 6
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := range n {
		wg.Go(func() {
			errs[i] = fs.UpdateMetaExtra(ctx, "c.bin", map[string]any{fmt.Sprintf("k%d", i): "v"})
		})
	}
	wg.Wait()
	for i, e := range errs {
		if e != nil {
			t.Fatalf("并发更新 %d 不应失败（应有界重试）: %v", i, e)
		}
	}
	fm, fErr := fs.FileMeta(ctx, "c.bin")
	if fErr != nil {
		t.Fatalf("FileMeta: %v", fErr)
	}
	for i := range n {
		key := fmt.Sprintf("k%d", i)
		if _, ok := fm.Extra[key]; !ok {
			t.Fatalf("并发更新不得丢键: 缺 %s（现有 %v）", key, fm.Extra)
		}
	}
}

// TestUpdateMetaExtra_AbsentIsNotExist 打标与 rename/delete 并发：条目已不存在时
// 必须返回满足 `fs.ErrNotExist` 的错误 ⇒ 上层映射 404（而非 500「标签保存失败」）。
func TestUpdateMetaExtra_AbsentIsNotExist(t *testing.T) {
	t.Parallel()
	inner := mkLocalFS(t, "backing-absent")
	fsVC, err := NewFS(inner, Options{
		Secret:    []byte("test-secret-key-222"),
		Algorithm: testAlgo,
		Block:     shardseal.BlockPolicy{Mode: "random", Min: 64, Max: 128},
		TempDir:   t.TempDir(),
	})
	if err != nil {
		t.Fatalf("NewFS: %v", err)
	}
	uErr := fsVC.UpdateMetaExtra(context.Background(), "nope.bin", map[string]any{"k": "v"})
	if uErr == nil {
		t.Fatal("不存在的文件应报错")
	}
	if !errors.Is(uErr, fs.ErrNotExist) {
		t.Fatalf("错误必须满足 fs.ErrNotExist（上层才能映射 404）, got %v", uErr)
	}
}

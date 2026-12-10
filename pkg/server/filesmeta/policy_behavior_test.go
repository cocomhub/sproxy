// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package filesmeta

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/files/meta"
	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// fixture 构造「真实本地 Root + 极简 Deps」的夹具（不依赖装配根）。
type fixture struct {
	t    *testing.T
	root *storage.Root
	p    Service
	dir  string
}

func newFixture(t *testing.T, p Service) *fixture {
	t.Helper()
	dir := t.TempDir()
	root, err := storage.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	// os.Root 无 finalizer：不关会让 t.TempDir() 清理在 Windows 上失败（R60）。
	t.Cleanup(func() { _ = root.Close() })
	if p.d.Logger == nil {
		p.d.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if p.d.Config == nil {
		p.d.Config = config.Default
	}
	return &fixture{t: t, root: root, p: p, dir: dir}
}

// writeFile 在 Root 内写文件（自动建目录）。
func (f *fixture) writeFile(rel string, content []byte) {
	f.t.Helper()
	full := filepath.Join(f.dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		f.t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(full, content, 0o644); err != nil {
		f.t.Fatalf("WriteFile: %v", err)
	}
}

// readSidecar 读取并解析 sidecar。
func (f *fixture) readSidecar(rel string) *meta.FileMeta {
	f.t.Helper()
	raw, err := f.p.ReadMetaRaw(context.Background(), f.root, meta.MetaPath(rel))
	if err != nil {
		f.t.Fatalf("ReadMetaRaw: %v", err)
	}
	fm, uerr := meta.Unmarshal(raw)
	if uerr != nil {
		f.t.Fatalf("Unmarshal: %v", uerr)
	}
	return fm
}

// TestApplyExtra_MergesNotReplaces 锁定「默认新增」裁定：覆盖写保留旧 KV 并合并本次新增。
//
// 变异：改成 `fm.Extra = extra` ⇒ 旧键丢失 ⇒ 本用例红。
func TestApplyExtra_MergesNotReplaces(t *testing.T) {
	t.Parallel()
	fm := &meta.FileMeta{Extra: map[string]any{"old": "keep", "same": "old"}}
	ApplyExtra(fm, map[string]any{"same": "new", "added": 42})

	if fm.Extra["old"] != "keep" {
		t.Fatalf("旧键丢失: %v", fm.Extra)
	}
	if fm.Extra["same"] != "new" {
		t.Fatalf("同名键应被更新: %v", fm.Extra)
	}
	if fm.Extra["added"] != 42 {
		t.Fatalf("新键应被加入: %v", fm.Extra)
	}
}

// TestApplyExtra_NilAndEmpty 锁定边界：nil extra 不动、nil Extra 自动分配。
func TestApplyExtra_NilAndEmpty(t *testing.T) {
	t.Parallel()
	fm := &meta.FileMeta{Extra: map[string]any{"a": 1}}
	ApplyExtra(fm, nil)
	ApplyExtra(fm, map[string]any{})
	if len(fm.Extra) != 1 {
		t.Fatalf("空 extra 不应改动: %v", fm.Extra)
	}

	fm2 := &meta.FileMeta{}
	ApplyExtra(fm2, map[string]any{"b": 2})
	if fm2.Extra["b"] != 2 {
		t.Fatalf("nil Extra 应自动分配并写入: %v", fm2.Extra)
	}
}

// TestEnabled_AlwaysTrue 锁定裁定：只关校验不关 meta 生成。
func TestEnabled_AlwaysTrue(t *testing.T) {
	t.Parallel()
	if !New(Deps{}).Enabled() {
		t.Fatal("Enabled 必须恒 true（sidecar 是完整性证据）")
	}
}

// TestWriteMeta_RoundTrip 锁定写入-读回闭环（含 ChunkSize / Size / Checksum）。
func TestWriteMeta_RoundTrip(t *testing.T) {
	t.Parallel()
	f := newFixture(t, New(Deps{}))
	content := []byte("hello meta sidecar")
	f.writeFile("user/a.txt", content)

	if err := f.p.WriteMeta(context.Background(), "alice", f.root, "user/a.txt", map[string]any{"code": "X-1"}); err != nil {
		t.Fatalf("WriteMeta: %v", err)
	}
	fm := f.readSidecar("user/a.txt")
	if fm.Size != int64(len(content)) {
		t.Fatalf("Size=%d want %d", fm.Size, len(content))
	}
	if fm.TotalSHA256 == "" {
		t.Fatal("应记录整文件 SHA-256")
	}
	if fm.ChunkSize <= 0 {
		t.Fatalf("ChunkSize=%d 应 >0", fm.ChunkSize)
	}
	if fm.Extra["code"] != "X-1" {
		t.Fatalf("extra 未写入: %v", fm.Extra)
	}
}

// TestUpdateMetaExtra_NoSidecarRefuses 锁定「sidecar 缺失 ⇒ 拒绝盲写」。
func TestUpdateMetaExtra_NoSidecarRefuses(t *testing.T) {
	t.Parallel()
	f := newFixture(t, New(Deps{}))
	f.writeFile("user/b.txt", []byte("x"))

	err := f.p.UpdateMetaExtra(context.Background(), "alice", f.root, "user/b.txt", map[string]any{"k": "v"})
	if !errors.Is(err, files.ErrMetaUnavailable) {
		t.Fatalf("无 sidecar 应 ErrMetaUnavailable，得到 %v", err)
	}
}

// TestUpdateMetaExtra_StaleSizeRefuses 锁定「主文件大小 ≠ sidecar ⇒ 拒绝」（疑并发覆盖）。
func TestUpdateMetaExtra_StaleSizeRefuses(t *testing.T) {
	t.Parallel()
	f := newFixture(t, New(Deps{}))
	f.writeFile("user/c.txt", []byte("12345"))
	if err := f.p.WriteMeta(context.Background(), "alice", f.root, "user/c.txt", nil); err != nil {
		t.Fatalf("WriteMeta: %v", err)
	}
	// 主文件被改动（大小变化），sidecar 仍是旧基线。
	f.writeFile("user/c.txt", []byte("1234567890"))

	err := f.p.UpdateMetaExtra(context.Background(), "alice", f.root, "user/c.txt", map[string]any{"k": "v"})
	if err == nil {
		t.Fatal("大小不一致必须拒绝 Extra 更新")
	}
	if !strings.Contains(err.Error(), "大小") {
		t.Fatalf("错误应说明大小不一致，得到 %v", err)
	}
}

// TestUpdateMetaTags_WritesAndKeepsExtra 锁定标签写入不重算内容哈希、不丢 extra。
func TestUpdateMetaTags_WritesAndKeepsExtra(t *testing.T) {
	t.Parallel()
	f := newFixture(t, New(Deps{}))
	f.writeFile("user/d.txt", []byte("tagged"))
	if err := f.p.WriteMeta(context.Background(), "alice", f.root, "user/d.txt", map[string]any{"code": "T-1"}); err != nil {
		t.Fatalf("WriteMeta: %v", err)
	}
	before := f.readSidecar("user/d.txt")

	if err := f.p.UpdateMetaTags(context.Background(), "alice", f.root, "user/d.txt", []string{"fav", "hd"}); err != nil {
		t.Fatalf("UpdateMetaTags: %v", err)
	}
	after := f.readSidecar("user/d.txt")
	// 统一存储：有效标签读 Extra["tags"]（历史 FileMeta.Tags 已不再写入）。
	if got := meta.EffectiveTags(after); len(got) != 2 || got[0] != "fav" {
		t.Fatalf("Tags=%v", got)
	}
	if after.TotalSHA256 != before.TotalSHA256 {
		t.Fatal("标签变更不应改动内容哈希")
	}
	if after.Extra["code"] != "T-1" {
		t.Fatalf("标签变更不应丢 extra: %v", after.Extra)
	}
}

// TestVerifyDownload_StaleMetaRejects 锁定读侧校验：内容与 sidecar 长度不符 ⇒ fail-closed。
func TestVerifyDownload_StaleMetaRejects(t *testing.T) {
	t.Parallel()
	f := newFixture(t, New(Deps{}))
	f.writeFile("user/e.bin", []byte("0123456789"))
	if err := f.p.WriteMeta(context.Background(), "alice", f.root, "user/e.bin", nil); err != nil {
		t.Fatalf("WriteMeta: %v", err)
	}
	// 「比 sidecar 短」的流模拟内容被截断。
	if _, err := f.p.VerifyDownload(context.Background(), f.root, "user/e.bin", newSeekReader([]byte("01234"))); err == nil {
		t.Fatal("内容长度与 sidecar 不符必须拒绝（fail-closed）")
	}
}

// TestVerifyDownload_MatchingPasses 锁定正常内容能通过并回绕到起点（可重读）。
func TestVerifyDownload_MatchingPasses(t *testing.T) {
	t.Parallel()
	f := newFixture(t, New(Deps{}))
	content := bytes.Repeat([]byte("ab"), 100)
	f.writeFile("user/g.bin", content)
	if err := f.p.WriteMeta(context.Background(), "alice", f.root, "user/g.bin", nil); err != nil {
		t.Fatalf("WriteMeta: %v", err)
	}

	got, err := f.p.VerifyDownload(context.Background(), f.root, "user/g.bin", newSeekReader(content))
	if err != nil {
		t.Fatalf("校验通过的内容不应报错: %v", err)
	}
	buf := make([]byte, len(content))
	if _, rerr := io.ReadFull(got, buf); rerr != nil {
		t.Fatalf("回绕后读取: %v", rerr)
	}
	if !bytes.Equal(buf, content) {
		t.Fatal("回绕后内容不一致")
	}
	_ = got.Close()
}

// TestSweepMetaTmp_RemovesOrphansAndKeepsSidecar 锁定临时文件清理与本体保留。
func TestSweepMetaTmp_RemovesOrphansAndKeepsSidecar(t *testing.T) {
	t.Parallel()
	f := newFixture(t, New(Deps{}))
	rel := "user/h.txt"
	f.writeFile(rel, []byte("h"))
	if err := f.p.WriteMeta(context.Background(), "alice", f.root, rel, nil); err != nil {
		t.Fatalf("WriteMeta: %v", err)
	}
	mrel := meta.MetaPath(rel)

	orphan := filepath.Join(f.dir, filepath.FromSlash(mrel+".tmp.999"))
	if err := os.WriteFile(orphan, []byte("partial"), 0o644); err != nil {
		t.Fatalf("造孤儿: %v", err)
	}
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(orphan, old, old); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}

	// 用**本地**节流状态（不触碰包级默认状态）⇒ 用例可与其它用例并行且结果不受影响。
	var last atomic.Int64
	f.p.sweepMetaTmpWith(metaTmpSweepDeps{
		last:     &last,
		throttle: time.Minute,
		readDir:  func(r *storage.Root, d string) ([]os.DirEntry, error) { return r.ReadDir(d) },
	}, f.root, mrel)
	if _, err := os.Stat(orphan); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("陈旧 tmp 应被清理, err=%v", err)
	}
	if _, err := f.p.ReadMetaRaw(context.Background(), f.root, mrel); err != nil {
		t.Fatalf("sidecar 不应被误删: %v", err)
	}
}

// TestWriteMeta_QuotaExhaustedRejects 锁定 meta 桶配额耗尽时的拒绝语义。
func TestWriteMeta_QuotaExhaustedRejects(t *testing.T) {
	t.Parallel()
	pool := quota.NewPool(1) // 1 字节额度
	scope := pool.Scope("/tenant/alice/meta", 1)
	f := newFixture(t, New(Deps{
		QuotaScopeFor: func(owner, rel string) *quota.Scope { return scope },
	}))
	f.writeFile("user/q.txt", []byte("quota test content"))

	if err := f.p.WriteMeta(context.Background(), "alice", f.root, "user/q.txt", nil); err == nil {
		t.Fatal("meta 桶配额耗尽时必须拒绝写 sidecar")
	}
}

// TestReadMetaRaw_MissingIsNotExist 锁定缺失 sidecar 的表达（R21：必须 os.ErrNotExist）。
func TestReadMetaRaw_MissingIsNotExist(t *testing.T) {
	t.Parallel()
	f := newFixture(t, New(Deps{}))
	_, err := f.p.ReadMetaRaw(context.Background(), f.root, meta.MetaPath("user/none.txt"))
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("缺失 sidecar 应 errors.Is(os.ErrNotExist)，得到 %v", err)
	}
}

// TestVerifySkipped_PassesThrough 锁定 skip_verify 只关「读侧逐块校验」。
func TestVerifySkipped_PassesThrough(t *testing.T) {
	t.Parallel()
	f := newFixture(t, New(Deps{VerifySkipped: func() bool { return true }}))
	content := []byte("skip-verify")
	f.writeFile("user/s.bin", content)
	if err := f.p.WriteMeta(context.Background(), "alice", f.root, "user/s.bin", nil); err != nil {
		t.Fatalf("WriteMeta: %v", err)
	}
	// 实现语义：skip_verify ⇒ 返回 (nil, nil)（「本路径不提供校验」），调用方直通原流。
	got, err := f.p.VerifyDownload(context.Background(), f.root, "user/s.bin", newSeekReader([]byte("wrong")))
	if err != nil {
		t.Fatalf("skip_verify 开启时不应校验: %v", err)
	}
	if got != nil {
		t.Fatalf("skip_verify 时包装流应为 nil（直通原流），得到 %T", got)
	}
}

// --- 测试替身 ---

// seekReader 是内存里的 SeekReadCloser（模拟下载流）。
type seekReader struct {
	data []byte
	off  int
}

func newSeekReader(b []byte) *seekReader { return &seekReader{data: b} }

func (s *seekReader) Read(p []byte) (int, error) {
	if s.off >= len(s.data) {
		return 0, io.EOF
	}
	n := copy(p, s.data[s.off:])
	s.off += n
	return n, nil
}

func (s *seekReader) Seek(offset int64, whence int) (int64, error) {
	switch whence {
	case io.SeekStart:
		s.off = int(offset)
	case io.SeekCurrent:
		s.off += int(offset)
	case io.SeekEnd:
		s.off = len(s.data) + int(offset)
	}
	if s.off < 0 {
		return 0, errors.New("negative offset")
	}
	return int64(s.off), nil
}

func (s *seekReader) Close() error { return nil }

var _ files.SeekReadCloser = (*seekReader)(nil)

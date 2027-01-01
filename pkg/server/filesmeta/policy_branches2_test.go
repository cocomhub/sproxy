// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package filesmeta

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/files/meta"
	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/server/router"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// TestRoutes_TableShape 锁定本域路由表单一声明点（Phase 6 / 判据 52）：
// PUT 是写面（ClassUser）、GET 是只读（ClassReader），Local 一律 ClassTunnel。
func TestRoutes_TableShape(t *testing.T) {
	t.Parallel()
	p := New(Deps{})
	routes := p.Routes()
	if len(routes) != 2 {
		t.Fatalf("Routes() 应声明 2 条，得到 %d", len(routes))
	}
	want := map[string]struct {
		method string
		server router.Class
	}{
		"/meta|PUT": {"PUT", router.ClassUser},
		"/meta|GET": {"GET", router.ClassReader},
	}
	seen := map[string]bool{}
	for _, rt := range routes {
		key := rt.Path + "|" + rt.Method
		w, ok := want[key]
		if !ok {
			t.Fatalf("未预期的路由 %s", key)
		}
		seen[key] = true
		if rt.Server != w.server {
			t.Errorf("%s Server=%v，want %v", key, rt.Server, w.server)
		}
		if rt.Local != router.ClassTunnel {
			t.Errorf("%s Local=%v，want %v", key, rt.Local, router.ClassTunnel)
		}
		if rt.H == nil {
			t.Errorf("%s handler 不得为 nil", key)
		}
	}
	if len(seen) != len(want) {
		t.Fatalf("路由缺失：见 %v", seen)
	}
}

// TestForTestProbes 覆盖 probes.go 的 5 个装配根测试探针（本包内 0 覆盖）：
// 探针是**薄转发**，但错了会让装配根的存量断言测到别的东西 —— 锁住「转发到同一实现」。
func TestForTestProbes(t *testing.T) {
	t.Parallel()
	f := newFixture(t, New(Deps{}))
	content := []byte("probe content")
	f.writeFile("user/p.txt", content)

	// ① ComputeMetaForTest → 与 WriteMeta 落盘后读回的 sidecar 同口径。
	fm, err := f.p.ComputeMetaForTest(context.Background(), f.root, "user/p.txt")
	if err != nil {
		t.Fatalf("ComputeMetaForTest: %v", err)
	}
	if fm.Size != int64(len(content)) || fm.TotalSHA256 == "" {
		t.Fatalf("计算出的 meta 不完整: size=%d sha=%q", fm.Size, fm.TotalSHA256)
	}

	// ② WriteMetaBlobForTest → 原子落盘且可读回。
	if werr := f.p.WriteMetaBlobForTest(context.Background(), "alice", f.root, meta.MetaPath("user/p.txt"), fm); werr != nil {
		t.Fatalf("WriteMetaBlobForTest: %v", werr)
	}
	if got := f.readSidecar("user/p.txt"); got.Size != fm.Size {
		t.Fatalf("落盘 sidecar size=%d，want %d", got.Size, fm.Size)
	}

	// ③ AtomicWriteMetaForTest → 直接写字节（不经 Marshal）。
	raw := []byte(`{"size":1}`)
	if aerr := f.p.AtomicWriteMetaForTest(f.root, meta.MetaPath("user/raw.txt"), raw); aerr != nil {
		t.Fatalf("AtomicWriteMetaForTest: %v", aerr)
	}
	if got, rerr := f.p.ReadMetaRaw(context.Background(), f.root, meta.MetaPath("user/raw.txt")); rerr != nil || string(got) != string(raw) {
		t.Fatalf("读回原子写入的 sidecar: %q / %v", got, rerr)
	}

	// ④ SeekEndSizeForTest → 返回流长度；不可 Seek 的流报错（调用方据此跳过判据）。
	if n, serr := SeekEndSizeForTest(newSeekReader(content)); serr != nil || n != int64(len(content)) {
		t.Fatalf("SeekEndSizeForTest = %d,%v，want %d", n, serr, len(content))
	}
	if _, serr := SeekEndSizeForTest(failingSeeker{}); serr == nil {
		t.Fatal("Seek 失败的流必须报错")
	}

	// ⑤ SweepMetaTmpWithForTest → 用调用方本地节流状态清扫孤儿（不碰包级 throttle）。
	mrel := meta.MetaPath("user/tmp.txt")
	orphan := filepath.Join(f.dir, filepath.FromSlash(mrel+".tmp.123456"))
	if mk := os.MkdirAll(filepath.Dir(orphan), 0o755); mk != nil {
		t.Fatalf("MkdirAll: %v", mk)
	}
	if werr := os.WriteFile(orphan, []byte("orphan"), 0o644); werr != nil {
		t.Fatalf("WriteFile orphan: %v", werr)
	}
	var last atomic.Int64
	f.p.SweepMetaTmpWithForTest(&last, 0, func(root *storage.Root, dir string) ([]os.DirEntry, error) {
		return root.ReadDir(dir)
	}, f.root, mrel)
	if _, serr := os.Stat(orphan); !os.IsNotExist(serr) {
		t.Fatalf("孤儿 tmp 应被清扫，stat=%v", serr)
	}
	if last.Load() == 0 {
		t.Fatal("清扫应记录本地节流时间戳")
	}
}

// failingSeeker 的 Seek 恒失败（用于验证 SeekEndSize 的错误分支）。
type failingSeeker struct{}

func (failingSeeker) Seek(int64, int) (int64, error) { return 0, errors.New("seek not supported") }

// TestVerifyDownload_EncryptedRootSkips 锁定加密卷跳过下载逐块校验：
// sidecar 由密文算、下载流是明文 ⇒ 必然失配；完整性由卷内 GCM 认证保证。
func TestVerifyDownload_EncryptedRootSkips(t *testing.T) {
	t.Parallel()
	f := newFixture(t, New(Deps{}))
	f.writeFile("user/enc.bin", []byte("cipher-ish"))
	if err := f.root.SetEncryption(make([]byte, 32)); err != nil {
		t.Fatalf("SetEncryption: %v", err)
	}
	if !f.root.IsEncrypted() {
		t.Fatal("夹具应处于加密态")
	}
	got, err := f.p.VerifyDownload(context.Background(), f.root, "user/enc.bin", newSeekReader([]byte("plain")))
	if err != nil {
		t.Fatalf("加密卷不应校验（应直接跳过）: %v", err)
	}
	if got != nil {
		t.Fatalf("加密卷应返回 nil 包装（调用方直通原流），得到 %T", got)
	}
}

// TestVerifyDownload_CorruptSidecarRejected 锁定「sidecar 损坏 ⇒ fail-closed」：
// 不得静默直通（否则损坏内容被洗白成可信态）。
func TestVerifyDownload_CorruptSidecarRejected(t *testing.T) {
	t.Parallel()
	f := newFixture(t, New(Deps{}))
	content := []byte("real content")
	f.writeFile("user/bad.bin", content)
	f.writeFile(meta.MetaPath("user/bad.bin"), []byte("{not-json"))

	got, err := f.p.VerifyDownload(context.Background(), f.root, "user/bad.bin", newSeekReader(content))
	if err == nil {
		t.Fatalf("损坏 sidecar 必须拒绝下发，得到 %T", got)
	}
	if !strings.Contains(err.Error(), "损坏") {
		t.Fatalf("错误应说明 sidecar 损坏，得到 %v", err)
	}
}

// TestWriteMeta_InheritsOldExtraAndTags 锁定覆盖写的继承语义（用户裁定「默认新增而非覆盖」）：
// 重写 sidecar 后旧 extra（含 tags）必须保留，且本次新增键合并进去。
func TestWriteMeta_InheritsOldExtraAndTags(t *testing.T) {
	t.Parallel()
	f := newFixture(t, New(Deps{}))
	f.writeFile("user/h.txt", []byte("v1"))
	if err := f.p.WriteMeta(context.Background(), "alice", f.root, "user/h.txt", map[string]any{"code": "KEEP"}); err != nil {
		t.Fatalf("WriteMeta v1: %v", err)
	}
	if err := f.p.UpdateMetaTags(context.Background(), "alice", f.root, "user/h.txt", []string{"fav", "hd"}); err != nil {
		t.Fatalf("UpdateMetaTags: %v", err)
	}
	// 覆盖写（新内容 + 只带一个新键）⇒ 旧 code / tags 必须继承过来。
	f.writeFile("user/h.txt", []byte("v2-new"))
	if err := f.p.WriteMeta(context.Background(), "alice", f.root, "user/h.txt", map[string]any{"added": "NEW"}); err != nil {
		t.Fatalf("WriteMeta v2: %v", err)
	}
	fm := f.readSidecar("user/h.txt")
	if fm.Extra["code"] != "KEEP" {
		t.Fatalf("旧 extra 未继承: %v", fm.Extra)
	}
	if fm.Extra["added"] != "NEW" {
		t.Fatalf("新 extra 未写入: %v", fm.Extra)
	}
	if got := meta.EffectiveTags(fm); len(got) != 2 || got[0] != "fav" || got[1] != "hd" {
		t.Fatalf("旧 tags 未继承: %v (raw extra=%v)", got, fm.Extra)
	}
	if fm.Size != int64(len("v2-new")) {
		t.Fatalf("Size=%d 应为新内容长度", fm.Size)
	}
}

// TestWriteMeta_CorruptOldSidecarIgnored 锁定继承失败不阻断上传：
// 旧 sidecar 损坏 ⇒ 静默跳过继承（主文件已写成功，不因 meta 问题失败）。
func TestWriteMeta_CorruptOldSidecarIgnored(t *testing.T) {
	t.Parallel()
	f := newFixture(t, New(Deps{}))
	f.writeFile("user/corrupt.txt", []byte("x"))
	f.writeFile(meta.MetaPath("user/corrupt.txt"), []byte("{broken"))

	if err := f.p.WriteMeta(context.Background(), "alice", f.root, "user/corrupt.txt", map[string]any{"k": "v"}); err != nil {
		t.Fatalf("旧 sidecar 损坏不应阻断 WriteMeta: %v", err)
	}
	fm := f.readSidecar("user/corrupt.txt")
	if fm.Extra["k"] != "v" {
		t.Fatalf("新 extra 应写入: %v", fm.Extra)
	}
}

// TestUpdateMeta_CorruptSidecarAndCanceledCtx 锁定两条拒绝路径：
// sidecar 损坏 ⇒ 明确报错；ctx 已取消 ⇒ ReadMetaRaw 的 ctx 错误原样上抛（不被归一到 ErrMetaUnavailable）。
func TestUpdateMeta_CorruptSidecarAndCanceledCtx(t *testing.T) {
	t.Parallel()
	f := newFixture(t, New(Deps{}))
	f.writeFile("user/e.txt", []byte("data"))
	f.writeFile(meta.MetaPath("user/e.txt"), []byte("{broken"))

	err := f.p.UpdateMetaExtra(context.Background(), "alice", f.root, "user/e.txt", map[string]any{"k": "v"})
	if err == nil || !strings.Contains(err.Error(), "损坏") {
		t.Fatalf("损坏 sidecar 应拒绝 Extra 更新，得到 %v", err)
	}
	terr := f.p.UpdateMetaTags(context.Background(), "alice", f.root, "user/e.txt", []string{"t"})
	if terr == nil || !strings.Contains(terr.Error(), "损坏") {
		t.Fatalf("损坏 sidecar 应拒绝标签更新，得到 %v", terr)
	}

	// 正常 sidecar + 已取消 ctx ⇒ 错误必须上抛（非「缺失」语义，不得变成 ErrMetaUnavailable）。
	f.writeFile("user/ok.txt", []byte("data"))
	if werr := f.p.WriteMeta(context.Background(), "alice", f.root, "user/ok.txt", nil); werr != nil {
		t.Fatalf("WriteMeta: %v", werr)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cerr := f.p.UpdateMetaExtra(ctx, "alice", f.root, "user/ok.txt", map[string]any{"k": "v"})
	if cerr == nil {
		t.Fatal("ctx 取消后 UpdateMetaExtra 应报错")
	}
	if errors.Is(cerr, files.ErrMetaUnavailable) {
		t.Fatalf("ctx 取消不得伪装成「meta 不可用」: %v", cerr)
	}
}

// TestWriteMetaBlob_QuotaExhaustedRejects 锁定补录通道同样受 meta 桶配额约束（fail-closed，不落盘）。
func TestWriteMetaBlob_QuotaExhaustedRejects(t *testing.T) {
	t.Parallel()
	scope := quota.NewPool(1).Scope("/tenant/alice/meta", 1) // 1 字节额度
	f := newFixture(t, New(Deps{QuotaScopeFor: func(owner, rel string) *quota.Scope { return scope }}))
	f.writeFile("user/q.txt", []byte("quota blob"))
	if err := f.p.WriteMeta(context.Background(), "alice", f.root, "user/q.txt", nil); err == nil {
		t.Fatal("夹具前提：meta 落盘应已被配额拒绝")
	}
	// 直接走 writeMetaBlob：配额不足同样必须拒绝，且不得留下 sidecar。
	fm := &meta.FileMeta{Size: 1, TotalSHA256: strings.Repeat("a", 64)}
	err := f.p.WriteMetaBlobForTest(context.Background(), "alice", f.root, meta.MetaPath("user/q.txt"), fm)
	if err == nil {
		t.Fatal("配额不足时 writeMetaBlob 必须拒绝")
	}
	if _, serr := f.p.ReadMetaRaw(context.Background(), f.root, meta.MetaPath("user/q.txt")); !os.IsNotExist(serr) {
		t.Fatalf("被拒写后不得残留 sidecar，stat=%v", serr)
	}
}

// TestWriteMeta_PrepareMetaDirFailure 锁定「父目录建不出来 ⇒ 报错且不落盘」：
// 用同路径的普通文件占住 meta 父目录（MkdirAll 必失败）。
func TestWriteMeta_PrepareMetaDirFailure(t *testing.T) {
	t.Parallel()
	f := newFixture(t, New(Deps{}))
	f.writeFile("user/blocked/x.txt", []byte("blocked"))
	// rel 的 user 桶会被 RebucketTo 归一成 meta/<rel> ⇒ sidecar 目录是 meta/blocked；
	// 用普通文件占住它 ⇒ MkdirAll("meta/blocked") 必失败。
	f.writeFile("meta/blocked", []byte("i am a file"))

	err := f.p.WriteMeta(context.Background(), "alice", f.root, "user/blocked/x.txt", nil)
	if err == nil {
		t.Fatal("meta 父目录不可建时必须报错")
	}
	// 注意：父路径是普通文件时，Linux 打开子路径返回 ENOTDIR（Windows 返回 ENOENT），
	// 两者都**不是** os.IsNotExist 能覆盖的 ⇒ 判据用「读不到且非空」而非 IsNotExist。
	if raw, serr := f.p.ReadMetaRaw(context.Background(), f.root, meta.MetaPath("user/blocked/x.txt")); serr == nil {
		t.Fatalf("失败后不得留下 sidecar，却读到 %q", raw)
	}
}

// TestScopeFor_NilDeps 锁定配额解析回调缺失 ⇒ nil scope（无配额能力不记账，不 panic）。
func TestScopeFor_NilDeps(t *testing.T) {
	t.Parallel()
	p := New(Deps{})
	if got := p.scopeFor("alice", "meta/x"); got != nil {
		t.Fatalf("未注入 QuotaScopeFor 应返回 nil，得到 %v", got)
	}
}

// TestReadSidecarFileMeta_Paths 覆盖装配层只读适配器（S3/DAV）复用的 sidecar 读取器：
// nil root / 缺失 / 畸形 ⇒ (nil,nil)（不猜不造）；合法 ⇒ 解析结果；ctx 取消 ⇒ 错误。
func TestReadSidecarFileMeta_Paths(t *testing.T) {
	t.Parallel()
	f := newFixture(t, New(Deps{}))
	f.writeFile("user/r.txt", []byte("read sidecar"))
	mrel := meta.MetaPath("user/r.txt")

	// nil root ⇒ (nil,nil)（不 panic）。
	if fm, err := ReadSidecarFileMeta(context.Background(), nil, mrel); fm != nil || err != nil {
		t.Fatalf("nil root 应返回 (nil,nil)，得到 %v / %v", fm, err)
	}
	// 缺失 ⇒ (nil,nil)。
	if fm, err := ReadSidecarFileMeta(context.Background(), f.root, mrel); fm != nil || err != nil {
		t.Fatalf("缺失 sidecar 应返回 (nil,nil)，得到 %v / %v", fm, err)
	}
	// 合法 ⇒ 解析出 FileMeta。
	if w := f.p.WriteMeta(context.Background(), "alice", f.root, "user/r.txt", map[string]any{"c": "1"}); w != nil {
		t.Fatalf("WriteMeta: %v", w)
	}
	fm, err := ReadSidecarFileMeta(context.Background(), f.root, mrel)
	if err != nil || fm == nil || fm.Extra["c"] != "1" {
		t.Fatalf("应解析出 FileMeta，得到 %v / %v", fm, err)
	}
	// 畸形 ⇒ (nil,nil)（不猜不造）。
	f.writeFile(mrel, []byte("{broken"))
	if fm, err := ReadSidecarFileMeta(context.Background(), f.root, mrel); fm != nil || err != nil {
		t.Fatalf("畸形 sidecar 应返回 (nil,nil)，得到 %v / %v", fm, err)
	}
	// ctx 已取消 ⇒ 错误上抛（不是「缺失」）。
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ReadSidecarFileMeta(ctx, f.root, mrel); err == nil {
		t.Fatal("ctx 取消应返回错误")
	}
}

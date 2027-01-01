// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package filesmeta

// remaining_branch_gaps_test.go 补齐 handlers 与 sidecar 策略的剩余分支：
//   - handler：未装配（Files→nil / Files 返回 nil）503、底层非 ErrMetaUnavailable 错误 409、
//     非 HTTPError 读面错误 500、delete 空键 / merge 空 extra / 缺 filename 400、配置化 extra 上限、
//     bodyValidator EOF 失败 400、`GetMetaInfo` 返回 nil Extra ⇒ 投影 `{}`；
//   - deps：Config 返回 nil 回落默认、Files 返回 nil 回落 nil；
//   - VerifyDownload：sidecar 缺失 ⇒ 直通；sidecar 读失败（非不存在）⇒ fail-closed；
//   - UpdateMetaExtra/Tags：root nil / 无 sidecar / 关闭 root（读失败非不存在）；
//   - writeMetaBlob/WriteMeta：序列化失败、prepareMetaDir 失败、配额成功/覆盖差分/耗尽、
//     写入失败后清理与释放预留（QuotaScopeFor 回调内关闭 root 制造写失败）；
//   - seekEndSize 第二次 Seek 失败、prepareMetaDir 根级直返、sweepMetaTmpWith readDir 失败、
//     WriteMeta 源文件缺失（computeMeta 打开失败）。

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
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

// TestDepsFallbacks：cfg() 在 Config 返回 nil 时回落默认；metaService() 在 Files 返回 nil 时为 nil。
func TestDepsFallbacks(t *testing.T) {
	t.Parallel()
	p := New(Deps{
		Config: func() *config.Config { return nil },
		Files:  func() MetaService { return nil },
	})
	if got := p.cfg(); got == nil || got.MaxFileMetaBytes != config.Default().MaxFileMetaBytes {
		t.Fatalf("Config 返回 nil 应回落默认配置: %+v", got)
	}
	if p.metaService() != nil {
		t.Fatal("Files 返回 nil 时 metaService 应为 nil（handler 据此 503）")
	}
}

// metaBodyErrReader 首次 Read 返回数据，第二次返回错误（模拟 bodyValidator 读失败）。
type metaBodyErrReader struct {
	data   []byte
	served bool
}

func (r *metaBodyErrReader) Read(p []byte) (int, error) {
	if r.served {
		return 0, errors.New("body checksum mismatch")
	}
	r.served = true
	return copy(p, r.data), nil
}
func (r *metaBodyErrReader) Close() error { return nil }

// TestMetaHandlers_RemainingBranches：handler 的 503/409/500/400 与配置化上限分支。
func TestMetaHandlers_RemainingBranches(t *testing.T) {
	t.Parallel()

	// HandleUpdateMeta：Files 回调返回 nil ⇒ 503 未装配。
	{
		p := New(Deps{Files: func() MetaService { return nil }})
		req := httptest.NewRequest(http.MethodPut, "/api/files/meta?filename=a.txt",
			strings.NewReader(`{"extra":{"code":"X"}}`))
		rec := httptest.NewRecorder()
		p.HandleUpdateMeta(rec, req)
		if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "文件服务未装配") {
			t.Fatalf("Files 返回 nil 应 503，got %d（%s）", rec.Code, rec.Body.String())
		}
	}
	// HandleUpdateMeta：底层返回非 ErrMetaUnavailable 错误 ⇒ 409 + 原文。
	{
		svc := &fakeMetaService{updateErr: errors.New("meta: 主文件大小不一致")}
		p := New(Deps{Files: func() MetaService { return svc }})
		req := httptest.NewRequest(http.MethodPut, "/api/files/meta?filename=a.txt",
			strings.NewReader(`{"extra":{"code":"X"}}`))
		rec := httptest.NewRecorder()
		p.HandleUpdateMeta(rec, req)
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "主文件大小不一致") {
			t.Fatalf("通用更新错误应 409，got %d（%s）", rec.Code, rec.Body.String())
		}
	}
	// delete 空键 ⇒ 400；merge 空 extra ⇒ 400。
	{
		svc := &fakeMetaService{}
		p := New(Deps{Files: func() MetaService { return svc }})
		for _, tc := range []struct{ name, body, want string }{
			{"delete_empty", `{"mode":"delete","extra":{}}`, "--delete 至少指定一个键"},
			{"merge_empty", `{"extra":{}}`, "extra 不能为空"},
		} {
			req := httptest.NewRequest(http.MethodPut, "/api/files/meta?filename=a.txt", strings.NewReader(tc.body))
			rec := httptest.NewRecorder()
			p.HandleUpdateMeta(rec, req)
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), tc.want) {
				t.Fatalf("%s: 应 400 含 %q，got %d（%s）", tc.name, tc.want, rec.Code, rec.Body.String())
			}
		}
	}
	// 配置化 extra 上限：MaxFileMetaBytes=32 时超限 ⇒ 400（证明配置被读取）。
	{
		svc := &fakeMetaService{}
		p := New(Deps{
			Files: func() MetaService { return svc },
			Config: func() *config.Config {
				c := config.Default()
				c.MaxFileMetaBytes = 32
				return c
			},
		})
		body := `{"extra":{"blob":"` + strings.Repeat("x", 64) + `"}}`
		req := httptest.NewRequest(http.MethodPut, "/api/files/meta?filename=a.txt", strings.NewReader(body))
		rec := httptest.NewRecorder()
		p.HandleUpdateMeta(rec, req)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "超上限 32") {
			t.Fatalf("配置上限 32 应拒绝超限 extra，got %d（%s）", rec.Code, rec.Body.String())
		}
	}
	// bodyValidator EOF 失败 ⇒ 400。
	{
		svc := &fakeMetaService{}
		p := New(Deps{Files: func() MetaService { return svc }})
		req := httptest.NewRequest(http.MethodPut, "/api/files/meta?filename=a.txt", nil)
		req.Body = &metaBodyErrReader{data: []byte(`{"extra":{"code":"X"}}`)}
		rec := httptest.NewRecorder()
		p.HandleUpdateMeta(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("bodyValidator 读失败应 400，got %d（%s）", rec.Code, rec.Body.String())
		}
	}

	// HandleGetMeta：缺 filename ⇒ 400。
	{
		p := New(Deps{Files: func() MetaService { return &fakeMetaService{} }})
		rec := httptest.NewRecorder()
		p.HandleGetMeta(rec, httptest.NewRequest(http.MethodGet, "/api/files/meta", nil))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("缺 filename 应 400，got %d", rec.Code)
		}
	}
	// HandleGetMeta：Files 返回 nil ⇒ 503。
	{
		p := New(Deps{Files: func() MetaService { return nil }})
		rec := httptest.NewRecorder()
		p.HandleGetMeta(rec, httptest.NewRequest(http.MethodGet, "/api/files/meta?filename=a.txt", nil))
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("Files nil 应 503，got %d", rec.Code)
		}
	}
	// HandleGetMeta：底层非 HTTPError 错误 ⇒ 500。
	{
		svc := &fakeMetaService{getErr: errors.New("boom internal")}
		p := New(Deps{Files: func() MetaService { return svc }})
		rec := httptest.NewRecorder()
		p.HandleGetMeta(rec, httptest.NewRequest(http.MethodGet, "/api/files/meta?filename=a.txt", nil))
		if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "boom internal") {
			t.Fatalf("非 HTTPError 应 500 带原文，got %d（%s）", rec.Code, rec.Body.String())
		}
	}
	// HandleGetMeta：getExtra 为 nil ⇒ 200 且投影 {"extra":{}}。
	{
		svc := &fakeMetaService{getExtra: nil}
		p := New(Deps{Files: func() MetaService { return svc }})
		rec := httptest.NewRecorder()
		p.HandleGetMeta(rec, httptest.NewRequest(http.MethodGet, "/api/files/meta?filename=a.txt", nil))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"extra":{}`) {
			t.Fatalf("nil extra 应投影空对象: %d（%s）", rec.Code, rec.Body.String())
		}
	}
}

// TestVerifyDownload_MissingSidecarAndOpenFailure：缺失 ⇒ 直通；读失败（非不存在）⇒ fail-closed。
func TestVerifyDownload_MissingSidecarAndOpenFailure(t *testing.T) {
	t.Parallel()
	// ① 数据文件存在但无 sidecar ⇒ (nil,nil) 直通（且 Debug 降级）。
	f := newFixture(t, New(Deps{}))
	f.writeFile("user/no-sidecar.bin", []byte("abc"))
	vr, err := f.p.VerifyDownload(context.Background(), f.root, "user/no-sidecar.bin", newSeekReader([]byte("abc")))
	if err != nil || vr != nil {
		t.Fatalf("sidecar 缺失应直通 (nil,nil)，got vr=%v err=%v", vr, err)
	}

	// ② sidecar 路径读取失败（非 NotExist）⇒ fail-closed（关闭 root 制造读失败）。
	dir := t.TempDir()
	root, oerr := storage.OpenRoot(dir)
	if oerr != nil {
		t.Fatalf("OpenRoot: %v", oerr)
	}
	if cerr := root.Close(); cerr != nil {
		t.Fatalf("Close: %v", cerr)
	}
	p := New(Deps{Logger: slog.New(slog.DiscardHandler)})
	vr, err = p.VerifyDownload(context.Background(), root, "user/x.bin", newSeekReader([]byte("x")))
	if err == nil || !strings.Contains(err.Error(), "sidecar 读取失败") {
		t.Fatalf("sidecar 读取失败（非不存在）必须 fail-closed，got vr=%v err=%v", vr, err)
	}
	if vr != nil {
		t.Fatal("fail-closed 时不得返回校验流")
	}
}

// TestUpdateMetaExtraAndTags_Errors：root nil / 无 sidecar / 读失败（非不存在）。
func TestUpdateMetaExtraAndTags_Errors(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p := New(Deps{Logger: slog.New(slog.DiscardHandler)})

	// root nil ⇒ ErrMetaUnavailable（两个入口一致）。
	if err := p.UpdateMetaExtra(ctx, "alice", nil, "a.txt", map[string]any{"k": "v"}); !errors.Is(err, files.ErrMetaUnavailable) {
		t.Fatalf("UpdateMetaExtra root nil 应 ErrMetaUnavailable，got %v", err)
	}
	if err := p.UpdateMetaTags(ctx, "alice", nil, "a.txt", []string{"t"}); !errors.Is(err, files.ErrMetaUnavailable) {
		t.Fatalf("UpdateMetaTags root nil 应 ErrMetaUnavailable，got %v", err)
	}

	f := newFixture(t, p)
	f.writeFile("user/file.txt", []byte("hello"))
	// 无 sidecar ⇒ ErrMetaUnavailable（拒绝凭空造 meta / 标签）。
	if err := p.UpdateMetaExtra(ctx, "alice", f.root, "user/file.txt", map[string]any{"k": "v"}); !errors.Is(err, files.ErrMetaUnavailable) {
		t.Fatalf("UpdateMetaExtra 无 sidecar 应 ErrMetaUnavailable，got %v", err)
	}
	if err := p.UpdateMetaTags(ctx, "alice", f.root, "user/file.txt", []string{"t"}); !errors.Is(err, files.ErrMetaUnavailable) {
		t.Fatalf("UpdateMetaTags 无 sidecar 应 ErrMetaUnavailable，got %v", err)
	}

	// 先建 sidecar，再验证 UpdateMetaExtra 正常路径（merge 落盘并保留 tags）。
	if err := p.WriteMeta(ctx, "alice", f.root, "user/file.txt", nil); err != nil {
		t.Fatalf("WriteMeta: %v", err)
	}
	if err := p.UpdateMetaTags(ctx, "alice", f.root, "user/file.txt", []string{"fav"}); err != nil {
		t.Fatalf("UpdateMetaTags: %v", err)
	}
	if err := p.UpdateMetaExtra(ctx, "alice", f.root, "user/file.txt", map[string]any{"code": "C-1"}); err != nil {
		t.Fatalf("UpdateMetaExtra: %v", err)
	}
	fm := f.readSidecar("user/file.txt")
	if fm.Extra["code"] != "C-1" {
		t.Fatalf("UpdateMetaExtra 应写入 code: %v", fm.Extra)
	}
	if got := meta.EffectiveTags(fm); len(got) != 1 || got[0] != "fav" {
		t.Fatalf("UpdateMetaExtra 不得丢标签: %v", got)
	}

	// 关闭 root（读 sidecar 非 NotExist 错误）⇒ 原样返回错误（非 ErrMetaUnavailable）。
	f2 := newFixture(t, p)
	f2.writeFile("user/z.txt", []byte("z"))
	if err := f2.root.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := p.UpdateMetaTags(ctx, "alice", f2.root, "user/z.txt", []string{"t"}); err == nil || errors.Is(err, files.ErrMetaUnavailable) {
		t.Fatalf("读失败（非不存在）应返回原始错误而非 ErrMetaUnavailable，got %v", err)
	}
	if err := p.UpdateMetaExtra(ctx, "alice", f2.root, "user/z.txt", map[string]any{"k": 1}); err == nil || errors.Is(err, files.ErrMetaUnavailable) {
		t.Fatalf("UpdateMetaExtra 读失败应返回原始错误，got %v", err)
	}
}

// writeBlobFixture 生成有效 FileMeta 与 fixture（取真实 WriteMeta 产出的 sidecar 元数据）。
func writeBlobFixture(t *testing.T, p Service) (*fixture, *meta.FileMeta) {
	t.Helper()
	f := newFixture(t, p)
	f.writeFile("user/src.bin", []byte("blob-content"))
	fp := New(Deps{Logger: slog.New(slog.DiscardHandler)})
	if err := fp.WriteMeta(context.Background(), "alice", f.root, "user/src.bin", nil); err != nil {
		t.Fatalf("WriteMeta: %v", err)
	}
	raw, err := fp.ReadMetaRaw(context.Background(), f.root, meta.MetaPath("user/src.bin"))
	if err != nil {
		t.Fatalf("ReadMetaRaw: %v", err)
	}
	fm, uerr := meta.Unmarshal(raw)
	if uerr != nil {
		t.Fatalf("Unmarshal: %v", uerr)
	}
	return f, fm
}

// TestWriteMetaBlob_Branches：序列化失败 / prepareMetaDir 失败 / 配额成功与覆盖差分 / 写失败回退。
func TestWriteMetaBlob_Branches(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// ① 序列化失败（Extra 塞入不可 JSON 序列化的值）：Validate 通过但 Marshal 失败。
	{
		f, fm := writeBlobFixture(t, New(Deps{Logger: slog.New(slog.DiscardHandler)}))
		fm.Extra = map[string]any{"bad": make(chan int)}
		p := New(Deps{Logger: slog.New(slog.DiscardHandler)})
		if err := p.writeMetaBlob(ctx, "alice", f.root, "meta/x.meta", fm); err == nil || !strings.Contains(err.Error(), "序列化失败") {
			t.Fatalf("不可序列化 meta 应报序列化失败，got %v", err)
		}
	}

	// ② prepareMetaDir 失败（meta 路径被普通文件占据）。
	{
		f, fm := writeBlobFixture(t, New(Deps{Logger: slog.New(slog.DiscardHandler)}))
		if err := os.WriteFile(filepath.Join(f.dir, "blocker"), []byte("x"), 0o644); err != nil {
			t.Fatalf("write blocker: %v", err)
		}
		p := New(Deps{Logger: slog.New(slog.DiscardHandler)})
		// 目标父目录位于普通文件下 ⇒ MkdirAll 必然失败。
		if err := p.writeMetaBlob(ctx, "alice", f.root, "blocker/sub/x.meta", fm); err == nil {
			t.Fatal("prepareMetaDir 失败应返回错误")
		}
	}

	// ③ 配额成功：reservation 预留 → Commit；覆盖写 prev>0 释放旧字节（Usage 只计新字节）。
	{
		scope := quota.NewPool(1<<20).Scope("/tenant/alice/meta", 1<<20)
		p := New(Deps{
			Logger:        slog.New(slog.DiscardHandler),
			QuotaScopeFor: func(owner, rel string) *quota.Scope { return scope },
		})
		f, fm := writeBlobFixture(t, New(Deps{Logger: slog.New(slog.DiscardHandler)}))
		const mrel = "meta/blob.meta"
		if err := p.writeMetaBlob(ctx, "alice", f.root, mrel, fm); err != nil {
			t.Fatalf("writeMetaBlob 首次: %v", err)
		}
		first := scope.Usage()
		raw, rerr := p.ReadMetaRaw(ctx, f.root, mrel)
		if rerr != nil {
			t.Fatalf("sidecar 应已写入: %v", rerr)
		}
		if first != int64(len(raw)) {
			t.Fatalf("首次写入 Usage=%d want sidecar 字节 %d", first, len(raw))
		}
		// 覆盖写（内容略变，prev>0）⇒ 释放旧字节，Usage 只等于新 sidecar 大小（不双计）。
		fm.Extra = map[string]any{"code": "C-2"}
		if err := p.writeMetaBlob(ctx, "alice", f.root, mrel, fm); err != nil {
			t.Fatalf("writeMetaBlob 覆盖: %v", err)
		}
		raw2, rerr := p.ReadMetaRaw(ctx, f.root, mrel)
		if rerr != nil {
			t.Fatalf("覆盖后 sidecar: %v", rerr)
		}
		if got := scope.Usage(); got != int64(len(raw2)) {
			t.Fatalf("覆盖写后 Usage=%d want 新 sidecar 字节 %d（旧字节必须释放）", got, len(raw2))
		}
	}

	// ④ 配额耗尽：TryReserve 失败 ⇒ 返回错误且不落盘。
	{
		scope := quota.NewPool(1).Scope("/tenant/alice/meta", 1)
		p := New(Deps{
			Logger:        slog.New(slog.DiscardHandler),
			QuotaScopeFor: func(owner, rel string) *quota.Scope { return scope },
		})
		f, fm := writeBlobFixture(t, New(Deps{Logger: slog.New(slog.DiscardHandler)}))
		if err := p.writeMetaBlob(ctx, "alice", f.root, "meta/q.meta", fm); err == nil {
			t.Fatal("配额耗尽应拒绝写 sidecar")
		}
	}

	// ⑤ 写入失败（QuotaScopeFor 回调内关闭 root）⇒ 清理 + 释放预留（Usage 归零）。
	{
		scope := quota.NewPool(1<<20).Scope("/tenant/alice/meta", 1<<20)
		f, fm := writeBlobFixture(t, New(Deps{Logger: slog.New(slog.DiscardHandler)}))
		p := New(Deps{
			Logger: slog.New(slog.DiscardHandler),
			QuotaScopeFor: func(owner, rel string) *quota.Scope {
				_ = f.root.Close()
				return scope
			},
		})
		if err := p.writeMetaBlob(ctx, "alice", f.root, "meta/fail.meta", fm); err == nil {
			t.Fatal("root 关闭后写入应失败")
		}
		if got := scope.Usage(); got != 0 {
			t.Fatalf("写失败后预留必须释放，Usage=%d", got)
		}
		if got := scope.Reserved(); got != 0 {
			t.Fatalf("写失败后预留不得残留，Reserved=%d", got)
		}
	}
}

// TestWriteMetaCore_FailureReleasesReservation：WriteMeta 在配额成功后写失败 ⇒ 释放预留。
func TestWriteMetaCore_FailureReleasesReservation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	scope := quota.NewPool(1<<20).Scope("/tenant/alice/meta", 1<<20)
	f := newFixture(t, New(Deps{Logger: slog.New(slog.DiscardHandler)}))
	f.writeFile("user/w.bin", []byte("data-for-meta"))
	p := New(Deps{
		Logger: slog.New(slog.DiscardHandler),
		QuotaScopeFor: func(owner, rel string) *quota.Scope {
			_ = f.root.Close() // reserve 之后写必然失败
			return scope
		},
	})
	if err := p.WriteMeta(ctx, "alice", f.root, "user/w.bin", nil); err == nil {
		t.Fatal("root 关闭后 WriteMeta 应失败")
	}
	if got := scope.Usage(); got != 0 {
		t.Fatalf("WriteMeta 失败后配额应归零，Usage=%d", got)
	}
	if got := scope.Reserved(); got != 0 {
		t.Fatalf("WriteMeta 失败后预留应释放，Reserved=%d", got)
	}
}

// TestPolicyHelperEdges：seekEndSize 第二次 Seek 失败 / prepareMetaDir 根级直返 /
// sweepMetaTmpWith readDir 失败 / WriteMeta 源文件缺失。
func TestPolicyHelperEdges(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// seekEndSize：第二次 Seek（复原到起点）失败 ⇒ 返回错误。
	if _, err := seekEndSize(&failSecondSeek{}); err == nil {
		t.Fatal("第二次 Seek 失败应返回错误")
	}

	// prepareMetaDir：根级 mrel（dir="."）直接返回 nil。
	f := newFixture(t, New(Deps{Logger: slog.New(slog.DiscardHandler)}))
	if err := f.p.prepareMetaDir(f.root, "x.meta"); err != nil {
		t.Fatalf("根级 mrel 应直接返回 nil，got %v", err)
	}

	// sweepMetaTmpWith：readDir 失败 ⇒ 静默返回（不 panic、不清任何文件）。
	var last atomic.Int64
	f.p.sweepMetaTmpWith(metaTmpSweepDeps{
		last:     &last,
		throttle: time.Minute,
		readDir:  func(*storage.Root, string) ([]os.DirEntry, error) { return nil, errors.New("dir gone") },
	}, f.root, "meta/a.meta")

	// WriteMeta 源文件缺失 ⇒ computeMeta 打开失败（不得写入 sidecar）。
	if err := f.p.WriteMeta(ctx, "alice", f.root, "user/missing.bin", nil); err == nil || !strings.Contains(err.Error(), "打开文件") {
		t.Fatalf("源文件缺失应报打开失败，got %v", err)
	}
	if _, err := f.p.ReadMetaRaw(ctx, f.root, meta.MetaPath("user/missing.bin")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("失败后不得留下 sidecar，got %v", err)
	}
}

// failSecondSeek 首次 Seek 成功、第二次失败。
type failSecondSeek struct{ calls int }

func (s *failSecondSeek) Seek(int64, int) (int64, error) {
	s.calls++
	if s.calls == 1 {
		return 42, nil
	}
	return 0, errors.New("seek back failed")
}

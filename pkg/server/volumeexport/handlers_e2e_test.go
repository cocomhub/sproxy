// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumeexport

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// fixture 是「单个本地卷」的导出/导入夹具（真实 Root + 真实文件）。
type fixture struct {
	svc   Service
	root  *storage.Root
	dir   string
	set   *registry.Set
	tnt   *storage.Tenant
	quota *quota.Scope
}

// quotaScopesFunc 把 files.Option 的 QuotaScopeProvider 适配成函数。
type quotaScopesFunc func(owner, rel string) *quota.Scope

func (f quotaScopesFunc) ScopeFor(owner, rel string) *quota.Scope { return f(owner, rel) }

func newFixture(t *testing.T) *fixture {
	t.Helper()
	return newFixtureWithQuotaLimit(t, 0)
}

func newFixtureWithQuotaLimit(t *testing.T, limit int64) *fixture {
	t.Helper()
	dir := t.TempDir()
	tenantDir := filepath.Join(dir, "alice")
	if mkErr := os.MkdirAll(tenantDir, 0o755); mkErr != nil {
		t.Fatalf("MkdirAll: %v", mkErr)
	}
	root, err := storage.OpenRoot(tenantDir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	t.Cleanup(func() { _ = root.Close() })
	tnt, terr := storage.NewTenant("alice", root)
	if terr != nil {
		t.Fatalf("NewTenant: %v", terr)
	}

	local := volume.Volume{Name: "main", Type: volume.TypeLocal}
	set := registry.NewSet([]volume.Volume{local}, nil, nil, nil, "main")
	t.Cleanup(func() { _ = set.Close() })

	pool := quota.NewPool(limit)
	scope := pool.Scope("user", limit)
	s := Service{}
	s.SetDeps(func() *registry.Set { return set },
		func(name, owner string) *storage.Tenant { return tnt },
		func(owner string) *storage.Tenant { return tnt },
		func() *files.Service {
			svc, ferr := files.New(tenantResolverFn(func(string) *storage.Tenant { return tnt }),
				files.WithQuota(quotaScopesFunc(func(string, string) *quota.Scope { return scope })))
			if ferr != nil {
				t.Fatalf("files.New: %v", ferr)
			}
			return svc
		},
		nil,
		func(volName, owner, rel string) (bool, error) {
			// 真实语义：该卷 user 桶下是否存在 rel（这里只有单卷 ⇒ 直接查 root）。
			if _, serr := root.Stat(filepath.ToSlash(rel)); serr != nil {
				return false, nil
			}
			return true, nil
		},

		slog.New(slog.NewTextHandler(io.Discard, nil)),
		func(context.Context, Record) {})
	return &fixture{svc: s, root: root, dir: dir, set: set, tnt: tnt, quota: scope}
}

// writeUserFile 在 `<root>/alice/user/<rel>` 落一个文件。
func (f *fixture) writeUserFile(t *testing.T, rel, body string) {
	t.Helper()
	full := filepath.Join(f.dir, "alice", "user", filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
}

// req 构造带 actor 的请求。
func req(method, target, actor string, body io.Reader) *http.Request {
	r := httptest.NewRequest(method, target, body)
	return r.WithContext(authn.WithActor(r.Context(), actor))
}

// TestHandleExport_WritesFilesAndManifest 锁定导出主路径：
// tar 内含 `user/<rel>` 条目 + 末尾 `manifest.json`（含 path/size/checksum）。
func TestHandleExport_WritesFilesAndManifest(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.writeUserFile(t, "a.txt", "alpha")
	f.writeUserFile(t, "sub/b.txt", "beta!")

	rec := httptest.NewRecorder()
	f.svc.HandleExport(rec, req(http.MethodGet, "/api/volumes/export?volume=main", "alice", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("code=%d want 200（body=%s）", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/x-tar" {
		t.Fatalf("Content-Type=%q", ct)
	}
	if cd := rec.Header().Get("Content-Disposition"); !strings.Contains(cd, "attachment") {
		t.Fatalf("Content-Disposition=%q 应含 attachment", cd)
	}

	files, mf := parseTar(t, rec.Body.Bytes())
	if _, ok := files["user/a.txt"]; !ok {
		t.Fatalf("tar 缺 user/a.txt: %v", keys(files))
	}
	if _, ok := files["user/sub/b.txt"]; !ok {
		t.Fatalf("tar 缺 user/sub/b.txt: %v", keys(files))
	}
	if mf == nil {
		t.Fatal("tar 应含 manifest.json")
	}
	if len(mf.Files) != 2 {
		t.Fatalf("manifest 条目=%d want 2", len(mf.Files))
	}
	for _, e := range mf.Files {
		if e.Size <= 0 || e.Checksum == "" {
			t.Fatalf("manifest 条目应含 size+checksum: %+v", e)
		}
	}
}

// TestHandleExport_UnauthorizedVolumeIs403 锁定未知/无权卷 ⇒ 403（不泄存在性）。
func TestHandleExport_UnauthorizedVolumeIs403(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	rec := httptest.NewRecorder()
	f.svc.HandleExport(rec, req(http.MethodGet, "/api/volumes/export?volume=ghost", "alice", nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("code=%d want 403（body=%s）", rec.Code, rec.Body.String())
	}
}

// TestHandleExport_EmptyVolumeProducesManifestOnly 锁定空卷：仍产出 manifest（0 条）。
func TestHandleExport_EmptyVolumeProducesManifestOnly(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	if err := os.MkdirAll(filepath.Join(f.dir, "alice", "user"), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	rec := httptest.NewRecorder()
	f.svc.HandleExport(rec, req(http.MethodGet, "/api/volumes/export?volume=main", "alice", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("code=%d want 200", rec.Code)
	}
	files, mf := parseTar(t, rec.Body.Bytes())
	if len(files) != 0 {
		t.Fatalf("空卷不应有文件条目: %v", keys(files))
	}
	if mf == nil || len(mf.Files) != 0 {
		t.Fatalf("空卷 manifest 应为 0 条: %+v", mf)
	}
}

// TestHandleImport_WritesFiles 锁定导入：tar 内 `user/<rel>` 落到租户 user 桶。
func TestHandleImport_WritesFiles(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	if err := os.MkdirAll(filepath.Join(f.dir, "alice", "user"), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	body := buildTarBytes(t, map[string]string{
		"user/x.txt":   "imported-x",
		"user/d/y.txt": "imported-y",
	})
	rec := httptest.NewRecorder()
	f.svc.HandleImport(rec, req(http.MethodPost, "/api/volumes/import?volume=main", "alice", bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("code=%d want 200（body=%s）", rec.Code, rec.Body.String())
	}
	for _, p := range []string{"x.txt", "d/y.txt"} {
		full := filepath.Join(f.dir, "alice", "user", filepath.FromSlash(p))
		if _, err := os.Stat(full); err != nil {
			t.Fatalf("导入后应存在 %s: %v", p, err)
		}
	}
}

// TestHandleImport_RejectsPathTraversal 锁定 tar 条目穿越 ⇒ 被拒（不写到桶外）。
func TestHandleImport_RejectsPathTraversal(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	if err := os.MkdirAll(filepath.Join(f.dir, "alice", "user"), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	body := buildTarBytes(t, map[string]string{"../../escape.txt": "x"})
	rec := httptest.NewRecorder()
	f.svc.HandleImport(rec, req(http.MethodPost, "/api/volumes/import?volume=main", "alice", bytes.NewReader(body)))
	// 行为：非法条目被跳过/拒绝，但绝不能写到 alice/user 之外。
	if _, err := os.Stat(filepath.Join(f.dir, "escape.txt")); err == nil {
		t.Fatal("穿越条目不得写到卷根外")
	}
	if _, err := os.Stat(filepath.Join(f.dir, "alice", "escape.txt")); err == nil {
		t.Fatal("穿越条目不得写到 user 桶外")
	}
}

// TestService_NilSafe 锁定 nil Service 两个 handler 都回 503。
func TestService_NilSafe_Handlers(t *testing.T) {
	t.Parallel()
	var nils *Service
	for _, fn := range []http.HandlerFunc{nils.HandleExport, nils.HandleImport} {
		rec := httptest.NewRecorder()
		fn(rec, httptest.NewRequest(http.MethodGet, "/api/volumes/export", nil))
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("nil Service handler=%d want 503", rec.Code)
		}
	}
}

// TestListSources_LegacyNoVolSet 锁定「无卷集」旧装配形态仍可枚举（不 panic）。
func TestListSources_LegacyNoVolSet(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	tenantDir := filepath.Join(dir, "alice")
	if mkErr := os.MkdirAll(tenantDir, 0o755); mkErr != nil {
		t.Fatalf("MkdirAll: %v", mkErr)
	}
	root, err := storage.OpenRoot(tenantDir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	t.Cleanup(func() { _ = root.Close() })
	tnt, terr := storage.NewTenant("alice", root)
	if terr != nil {
		t.Fatalf("NewTenant: %v", terr)
	}
	if err := os.MkdirAll(filepath.Join(dir, "alice", "user"), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "alice", "user", "legacy.txt"), []byte("L"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	s := Service{}
	s.SetDeps(func() *registry.Set { return nil },
		func(name, owner string) *storage.Tenant { return tnt },
		func(owner string) *storage.Tenant { return tnt },
		nil, nil,
		func(volName, owner, rel string) (bool, error) { return false, nil },
		slog.New(slog.NewTextHandler(io.Discard, nil)), nil)

	srcs, lerr := s.ListSources("alice", "")
	if lerr != nil {
		t.Fatalf("旧装配枚举: %v", lerr)
	}
	if len(srcs) != 1 || srcs[0].RelName() != "legacy.txt" {
		t.Fatalf("旧装配枚举=%+v", srcs)
	}
}

// --- 辅助 ---

// parseTar 解析导出流：返回文件映射与 manifest（缺失时 nil）。
func parseTar(t *testing.T, raw []byte) (map[string][]byte, *Manifest) {
	t.Helper()
	files := map[string][]byte{}
	var mf *Manifest
	tr := tar.NewReader(bytes.NewReader(raw))
	for {
		hdr, err := tr.Next()
		if err != nil {
			break
		}
		body, _ := io.ReadAll(tr)
		if hdr.Name == "manifest.json" {
			var m Manifest
			if jerr := json.Unmarshal(body, &m); jerr != nil {
				t.Fatalf("manifest 解析: %v", jerr)
			}
			mf = &m
			continue
		}
		files[hdr.Name] = body
	}
	return files, mf
}

// buildTarBytes 构造 tar 字节流（name → content）。
func buildTarBytes(t *testing.T, entries map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for name, body := range entries {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatalf("WriteHeader: %v", err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatalf("Write: %v", err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	return buf.Bytes()
}

// keys 返回映射键（错误信息用）。
func keys(m map[string][]byte) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// tenantResolverFn 适配 files.TenantResolver（返回固定租户）。
type tenantResolverFn func(owner string) *storage.Tenant

func (f tenantResolverFn) TenantFor(owner string) *storage.Tenant { return f(owner) }

// TestHandleImport_RejectsManifestSizeMismatch manifest 中 size 与 tar 条目实际大小不一致
// （即使 checksum 匹配）必须跳过该条目，不能静默写入与清单不一致的数据。
func TestHandleImport_RejectsManifestSizeMismatch(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	body := "hello"
	sum := sha256.Sum256([]byte(body))
	mf, err := json.Marshal(Manifest{
		Volume: "main",
		Files: []ManifestEntry{{
			Path:     "user/a.txt",
			Size:     int64(len(body)) + 100,
			Checksum: hex.EncodeToString(sum[:]),
		}},
	})
	if err != nil {
		t.Fatalf("manifest 序列化: %v", err)
	}
	tarBody := buildTarBytes(t, map[string]string{
		"user/a.txt":    body,
		"manifest.json": string(mf),
	})
	rec := httptest.NewRecorder()
	f.svc.HandleImport(rec, req(http.MethodPost, "/api/volumes/import", "alice", bytes.NewReader(tarBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("import status=%d body=%s", rec.Code, rec.Body.String())
	}
	var res ImportResult
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("解析导入响应: %v body=%s", err, rec.Body.String())
	}
	if res.Imported != 0 || res.Skipped != 1 {
		t.Fatalf("manifest size 不符应跳过条目: %+v", res)
	}
	if len(res.Errors) == 0 || !strings.Contains(res.Errors[0], "大小") {
		t.Fatalf("错误应说明大小不符: %+v", res.Errors)
	}
	if _, serr := os.Stat(filepath.Join(f.dir, "alice", "user", "a.txt")); !os.IsNotExist(serr) {
		t.Fatalf("size 不符条目不得写入目标: %v", serr)
	}
}

// TestHandleImport_OverwriteCleanlyReplacesOldQuota 锁定 overwrite=true 的导入覆盖语义：
// 覆盖已存在且 checksum 不同的文件时不得绕过领域删除（旧实现 raw Root().Remove 不释放旧配额/
// 不清理 meta/checksum），否则旧占用未释放 + 新写入再计 ⇒ 配额泄漏/覆盖被 507 误拒。
func TestHandleImport_OverwriteCleanlyReplacesOldQuota(t *testing.T) {
	t.Parallel()
	oldBody := "old123" // 6 bytes
	newBody := "new456"
	f := newFixtureWithQuotaLimit(t, 10)

	importBody := func(body string, overwrite bool) ImportResult {
		t.Helper()
		tarBody := buildTarBytes(t, map[string]string{"user/x.txt": body})
		url := "/api/volumes/import"
		if overwrite {
			url += "?overwrite=true"
		}
		rec := httptest.NewRecorder()
		f.svc.HandleImport(rec, req(http.MethodPost, url, "alice", bytes.NewReader(tarBody)))
		if rec.Code != http.StatusOK {
			t.Fatalf("import status=%d body=%s", rec.Code, rec.Body.String())
		}
		var res ImportResult
		if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
			t.Fatalf("解析导入响应失败: %v body=%s", err, rec.Body.String())
		}
		return res
	}

	res1 := importBody(oldBody, false)
	if res1.Imported != 1 || res1.Failed != 0 {
		t.Fatalf("首次导入应成功: %+v", res1)
	}
	if got := f.quota.Usage(); got != int64(len(oldBody)) {
		t.Fatalf("首次导入后配额占用=%d want %d", got, len(oldBody))
	}

	res2 := importBody(newBody, true)
	if res2.Imported != 1 || res2.Skipped != 0 || res2.Failed != 0 {
		t.Fatalf("overwrite 导入应成功: %+v", res2)
	}
	got, err := os.ReadFile(filepath.Join(f.dir, "alice", "user", "x.txt"))
	if err != nil || string(got) != newBody {
		t.Fatalf("覆盖后内容=%q err=%v want %q", got, err, newBody)
	}
	if got := f.quota.Usage(); got != int64(len(newBody)) {
		t.Fatalf("覆盖后配额占用=%d want %d（旧占用须释放）", got, len(newBody))
	}
}

// TestHandleImport_PreservesMtime 锁定备份恢复的元信息完整性：export tar/manifest 记录了
// 源文件 mtime（manifest.MTime + tar header），import 必须把它写回目标文件（旧实现只写内容
// 不传 Mtime ⇒ 恢复后所有文件 mtime=当前时间，增量备份/按时间筛选全部失真）。
func TestHandleImport_PreservesMtime(t *testing.T) {
	t.Parallel()
	src := newFixture(t)
	src.writeUserFile(t, "old.txt", "old-content")
	old := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	full := filepath.Join(src.dir, "alice", "user", "old.txt")
	if err := os.Chtimes(full, old, old); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}

	recExport := httptest.NewRecorder()
	src.svc.HandleExport(recExport, req(http.MethodGet, "/api/volumes/export?volume=main", "alice", nil))
	if recExport.Code != http.StatusOK {
		t.Fatalf("export code=%d", recExport.Code)
	}
	tarBody := append([]byte(nil), recExport.Body.Bytes()...)

	dst := newFixture(t)
	recImport := httptest.NewRecorder()
	dst.svc.HandleImport(recImport, req(http.MethodPost, "/api/volumes/import", "alice", bytes.NewReader(tarBody)))
	if recImport.Code != http.StatusOK {
		t.Fatalf("import code=%d body=%s", recImport.Code, recImport.Body.String())
	}
	st, err := os.Stat(filepath.Join(dst.dir, "alice", "user", "old.txt"))
	if err != nil {
		t.Fatalf("stat imported: %v", err)
	}
	if diff := st.ModTime().Sub(old); diff < -2*time.Second || diff > 2*time.Second {
		t.Fatalf("导入后 mtime=%v want %v (diff=%v)", st.ModTime(), old, diff)
	}
}

// TestHandleImport_MalformedManifestRejectsAllFiles 锁定清单存在但无法解析时必须 fail-closed：
// 旧实现只把解析错误 append 到 Errors，`haveManifest=false` 继续导入所有文件 ⇒ 完整性校验被静默跳过
// 且 Success 仍为 true。
func TestHandleImport_MalformedManifestRejectsAllFiles(t *testing.T) {
	t.Parallel()
	for _, badManifest := range []string{"{not json", "null"} {
		checkMalformedManifestRejected(t, badManifest)
	}
}

func checkMalformedManifestRejected(t *testing.T, badManifest string) {
	t.Helper()
	f := newFixture(t)
	tarBody := buildTarBytes(t, map[string]string{
		"user/a.txt":    "alpha",
		"manifest.json": badManifest,
	})
	rec := httptest.NewRecorder()
	f.svc.HandleImport(rec, req(http.MethodPost, "/api/volumes/import", "alice", bytes.NewReader(tarBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("import status=%d body=%s", rec.Code, rec.Body.String())
	}
	var res ImportResult
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("解析导入响应: %v body=%s", err, rec.Body.String())
	}
	if res.Success {
		t.Fatalf("manifest 畸形时 success 必须为 false: %+v", res)
	}
	if res.Imported != 0 || res.Failed == 0 {
		t.Fatalf("manifest 畸形时不得导入任何文件: %+v", res)
	}
	joined := strings.Join(res.Errors, "\n")
	if !strings.Contains(joined, "manifest") {
		t.Fatalf("errors 应包含 manifest 解析失败原因: %v", res.Errors)
	}
	if _, serr := os.Stat(filepath.Join(f.dir, "alice", "user", "a.txt")); !os.IsNotExist(serr) {
		t.Fatalf("畸形 manifest 时不得写入目标文件: %v", serr)
	}
}

// TestHandleExport_ManifestUsesStreamedEntry 锁定 manifest 的 checksum 必须来自**实际写入 tar
// 的字节流**（单次读取），而不是写完后再次读源文件（旧 buildManifest 二次重算：并发修改/
// 删除会让 manifest 与 tar 内容不一致，且失败跳过的条目仍可能被列进 manifest）。
func TestHandleExport_ManifestUsesStreamedEntry(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.writeUserFile(t, "a.txt", "alpha")
	rec := httptest.NewRecorder()
	f.svc.HandleExport(rec, req(http.MethodGet, "/api/volumes/export?volume=main", "alice", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("export status=%d body=%s", rec.Code, rec.Body.String())
	}
	files, mf := parseTar(t, rec.Body.Bytes())
	if mf == nil || len(mf.Files) != 1 {
		t.Fatalf("manifest 应有 1 条, got %+v", mf)
	}
	want := sha256.Sum256(files["user/a.txt"])
	if mf.Files[0].Checksum != hex.EncodeToString(want[:]) {
		t.Fatalf("manifest checksum=%q, want tar 内容摘要 %q（不得二次重读源文件）",
			mf.Files[0].Checksum, hex.EncodeToString(want[:]))
	}
}

// TestHandleImport_UnauthorizedVolumeIs403BeforeBody 锁定导入的显式卷也必须像导出一样
// 在读取/落盘请求体前做 ACL/存在性拒绝：旧实现不校验显式卷，先 spool 整个 tar，再逐条
// WriteFile 失败，回 200 + failed/errors（且大 body 已写满临时目录）。
func TestHandleImport_UnauthorizedVolumeIs403BeforeBody(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	read := false
	body := readerFunc(func(p []byte) (int, error) { read = true; return 0, io.EOF })
	rec := httptest.NewRecorder()
	f.svc.HandleImport(rec, req(http.MethodPost, "/api/volumes/import?volume=no-such-vol", "alice", body))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("未知/无权显式卷应 403, got %d body=%s", rec.Code, rec.Body.String())
	}
	if read {
		t.Fatal("显式卷校验失败时不得读取请求体（避免无谓 spool 大 tar）")
	}
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

// TestWriteEntries_AbortsOnBrokenTarStream 锁定 tar 流一旦进入条目内容写入阶段后失败（短读/
// 读错误/ctx 取消）必须中止导出：此时 tar.Writer 处于「条目未写满」的损坏态，继续下一条只会
// 让 archive/tar 报 missed writing，非 strict 若把它当 warning 吞掉会返回 200 + 残缺 tar。
func TestWriteEntries_AbortsOnBrokenTarStream(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.writeUserFile(t, "a.txt", "alpha")
	f.writeUserFile(t, "b.txt", "beta")
	sources, err := f.svc.ListSources("alice", "main")
	if err != nil || len(sources) != 2 {
		t.Fatalf("ListSources: %v (%d)", err, len(sources))
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // 让首个条目 WriteHeader 后、字节拷贝阶段立即失败
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if _, _, werr := f.svc.writeEntries(ctx, tw, sources, false); werr == nil {
		t.Fatal("条目内容写入失败后 tar 流已损坏，必须中止（不得以 warning 吞掉继续写）")
	}
}

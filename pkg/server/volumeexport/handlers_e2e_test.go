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

	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// fixture 是「单个本地卷」的导出/导入夹具（真实 Root + 真实文件）。
type fixture struct {
	svc  Service
	root *storage.Root
	dir  string
	set  *registry.Set
	tnt  *storage.Tenant
}

func newFixture(t *testing.T) *fixture {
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

	s := Service{}
	s.SetDeps(func() *registry.Set { return set },
		func(name, owner string) *storage.Tenant { return tnt },
		func(owner string) *storage.Tenant { return tnt },
		func() *files.Service {
			svc, ferr := files.New(tenantResolverFn(func(string) *storage.Tenant { return tnt }))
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
		func(r *storage.Root, rel string) (string, error) {
			// 真实语义：整文件 SHA-256（这里用 Root 读明文）。
			f, oerr := r.Open(rel)
			if oerr != nil {
				return "", oerr
			}
			defer func() { _ = f.Close() }()
			h := sha256.New()
			if _, cerr := io.Copy(h, f); cerr != nil {
				return "", cerr
			}
			return hex.EncodeToString(h.Sum(nil)), nil
		},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		func(context.Context, Record) {})
	return &fixture{svc: s, root: root, dir: dir, set: set, tnt: tnt}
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
		nil, slog.New(slog.NewTextHandler(io.Discard, nil)), nil)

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

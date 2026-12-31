// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package archive

// handler_test.go 覆盖归档 HTTP 面（`HandleArchive` / `HandleArchiveDir` 及 helpers 此前
// **整文件 0%**：只有 `AddFileToTar` 的纯函数用例）。
//
// 契约（迁移逐字保留，写错就「静默缺项 / 静默降级」）：
//   - 请求体严格解析（未知字段 / 尾部多余 / 空 files / 非法路径 / `.__` 内部前缀 ⇒ 400）；
//   - **压缩/加密算法非法值在响应头前 400**（不静默回退 gzip / 不等到 pipe 内报错）；
//   - **不得静默缺项**：文件不在可归档视图或位于外部卷 ⇒ 聚合错误上抛（不是「成功但少文件」）；
//   - 密钥缺失 ⇒ 加密归档 fail-closed（pipe 内报错、body 无有效内容）；
//   - 目录归档：`dirname` 空/非法 400、不存在 404、是文件 400；多卷「存在目录就打包、
//     仅同名文件时才 400、都没有 404」（F6）。

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/testutil"
	"github.com/cocomhub/sproxy/pkg/volume"
)

// archiveFixture 是归档 HTTP 面的最小装配（真实租户根 + 记录审计）。
type archiveFixture struct {
	svc    *Service
	dir    string
	tnt    *storage.Tenant
	audits []string
}

func newArchiveFixture(t *testing.T) *archiveFixture {
	t.Helper()
	dir := t.TempDir()
	root, err := storage.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	t.Cleanup(func() { _ = root.Close() })
	tnt, terr := storage.OpenTenant(root, "alice")
	if terr != nil {
		t.Fatalf("OpenTenant: %v", terr)
	}
	t.Cleanup(func() { _ = tnt.Close() })
	base := tnt.Root().AbsPath()
	for rel, body := range map[string]string{
		"user/one.txt":     "one-body",
		"user/docs/a.txt":  "aaa",
		"user/docs/b.txt":  "bbb",
		"user/docs/sub/c":  "ccc",
		"user/.__secret/x": "hidden",
	} {
		p := filepath.Join(base, filepath.FromSlash(rel))
		if mkErr := os.MkdirAll(filepath.Dir(p), 0o755); mkErr != nil {
			t.Fatalf("mkdir %s: %v", rel, mkErr)
		}
		if werr := os.WriteFile(p, []byte(body), 0o600); werr != nil {
			t.Fatalf("write %s: %v", rel, werr)
		}
	}
	fx := &archiveFixture{dir: dir, tnt: tnt}
	fx.svc = New(Deps{
		TenantFor: func(owner string) *storage.Tenant {
			if owner == "alice" {
				return tnt
			}
			return nil
		},
		ArchiveKey: func() []byte { return nil },
		Audit: func(_ context.Context, action, objectType, object, result, detail string) {
			fx.audits = append(fx.audits, action+"|"+objectType+"|"+object+"|"+result)
		},
		Logger: testutil.DiscardLogger(),
	})
	return fx
}

// archiveReq 构造带 actor 的 POST /api/archive 请求。
func archiveReq(body string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/api/archive", strings.NewReader(body))
	return r.WithContext(authn.WithActor(r.Context(), "alice"))
}

// dirReq 构造带 actor 的 GET /api/archive-dir 请求。
func dirReq(query string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/api/archive-dir"+query, nil)
	return r.WithContext(authn.WithActor(r.Context(), "alice"))
}

// gzipTarNames 解 gzip 后收集 tar 条目名与内容。
func gzipTarNames(t *testing.T, body []byte) (map[string]string, error) {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	out := map[string]string{}
	tr := tar.NewReader(zr)
	for {
		h, nerr := tr.Next()
		if errors.Is(nerr, io.EOF) {
			return out, nil
		}
		if nerr != nil {
			return out, nerr
		}
		data, _ := io.ReadAll(tr)
		out[h.Name] = string(data)
	}
}

// TestHandleArchive_RejectsBadRequests：严格解析与算法校验都在响应头前 400。
func TestHandleArchive_RejectsBadRequests(t *testing.T) {
	t.Parallel()
	fx := newArchiveFixture(t)
	cases := []struct {
		name string
		body string
	}{
		{"未知字段", `{"files":["one.txt"],"typo":1}`},
		{"尾部多余内容", `{"files":["one.txt"]}garbage`},
		{"畸形 JSON", `{bad`},
		{"files 为空", `{"files":[]}`},
		{"缺 files", `{}`},
		{"路径穿越", `{"files":["../etc/passwd"]}`},
		{"绝对路径", `{"files":["/etc/passwd"]}`},
		{"服务端内部前缀", `{"files":[".__secret/x"]}`},
		{"非法压缩算法", `{"files":["one.txt"],"compression":"bogus-algo"}`},
		{"未知加密算法", `{"files":["one.txt"],"encrypt":true,"cipher":"no-such-cipher"}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			fx.svc.HandleArchive(rec, archiveReq(c.body))
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s：应 400，got %d（%s）", c.name, rec.Code, rec.Body.String())
			}
			var out struct {
				Success bool   `json:"success"`
				Message string `json:"message"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				t.Fatalf("%s：错误回包应为 JSON：%v（%s）", c.name, err, rec.Body.String())
			}
			if out.Success {
				t.Fatalf("%s：错误回包 success 必须为 false", c.name)
			}
			if len(fx.audits) != 0 {
				t.Fatalf("%s：拒绝路径不得留成功审计，got %v", c.name, fx.audits)
			}
		})
	}
}

// TestHandleArchive_SingleFileStreamsGzipTar：单文件归档 → gzip+tar 含该文件、名字带 .tar.gz。
func TestHandleArchive_SingleFileStreamsGzipTar(t *testing.T) {
	t.Parallel()
	fx := newArchiveFixture(t)
	rec := httptest.NewRecorder()
	fx.svc.HandleArchive(rec, archiveReq(`{"files":["one.txt"]}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("应 200，got %d（%s）", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/gzip" {
		t.Fatalf("Content-Type = %q，want application/gzip", ct)
	}
	if cd := rec.Header().Get("Content-Disposition"); !strings.Contains(cd, "one.txt.tar.gz") {
		t.Fatalf("Content-Disposition 应含 one.txt.tar.gz，got %q", cd)
	}
	names, err := gzipTarNames(t, rec.Body.Bytes())
	if err != nil {
		t.Fatalf("body 应为合法 gzip+tar：%v", err)
	}
	if got := names["one.txt"]; got != "one-body" {
		t.Fatalf("tar 应含 one.txt 且内容一致，got entries=%v", names)
	}
	if len(fx.audits) != 1 || !strings.Contains(fx.audits[0], "archive|file|one.txt") {
		t.Fatalf("归档开始必须留审计，got %v", fx.audits)
	}
}

// TestHandleArchive_MultiFilesNamedByCommonDir：多文件归档名取公共前缀目录。
func TestHandleArchive_MultiFilesNamedByCommonDir(t *testing.T) {
	t.Parallel()
	fx := newArchiveFixture(t)
	rec := httptest.NewRecorder()
	fx.svc.HandleArchive(rec, archiveReq(`{"files":["docs/a.txt","docs/b.txt","docs/sub/c"]}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("应 200，got %d（%s）", rec.Code, rec.Body.String())
	}
	if cd := rec.Header().Get("Content-Disposition"); !strings.Contains(cd, "docs.tar.gz") {
		t.Fatalf("多文件应取公共目录名 docs.tar.gz，got %q", cd)
	}
	names, err := gzipTarNames(t, rec.Body.Bytes())
	if err != nil {
		t.Fatalf("gzip+tar: %v", err)
	}
	for _, want := range []string{"docs/a.txt", "docs/b.txt", "docs/sub/c"} {
		if _, ok := names[want]; !ok {
			t.Fatalf("缺少条目 %q，got %v", want, names)
		}
	}
}

// TestHandleArchive_MissingFileIsErrorNotSilent：文件不在可归档视图必须聚合报错（不静默缺项）。
func TestHandleArchive_MissingFileIsErrorNotSilent(t *testing.T) {
	t.Parallel()

	// 多卷视图：定位未命中 + 非外部 + 默认卷不允许 ⇒ 返回 nil root（视图内不可见）。
	fx := newArchiveFixture(t)
	fx.svc.d.AllVolumes = func() []volume.Volume { return []volume.Volume{{Name: "main"}} }
	fx.svc.d.LocateOwnerFile = func(string, string) (volume.Resolution, bool) {
		return volume.Resolution{}, false
	}
	fx.svc.d.IsExternalOnly = func(string, string) bool { return false }
	fx.svc.d.DefaultVolumeAllows = func(string) bool { return false }

	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	fileErr, aborted := fx.svc.WriteFilesToTar(tw, archiveReq("{}"), "alice", []string{"ghost.txt"}, testutil.DiscardLogger())
	if aborted != nil {
		t.Fatalf("不应 aborted: %v", aborted)
	}
	if fileErr == nil || !strings.Contains(fileErr.Error(), "不在可归档视图") {
		t.Fatalf("视图不可见文件必须聚合报错（不得静默缺项），got %v", fileErr)
	}
	_ = tw.Close()

	// 旧装配（无卷集合）：回落默认租户后由 stat 失败报错 —— 同样不得静默缺项。
	fx2 := newArchiveFixture(t)
	tw2 := tar.NewWriter(io.Discard)
	fileErr2, aborted2 := fx2.svc.WriteFilesToTar(tw2, archiveReq("{}"), "alice", []string{"ghost.txt"}, testutil.DiscardLogger())
	if aborted2 != nil {
		t.Fatalf("不应 aborted: %v", aborted2)
	}
	if fileErr2 == nil || !strings.Contains(fileErr2.Error(), "ghost.txt") {
		t.Fatalf("缺失文件必须报错并带路径，got %v", fileErr2)
	}
}

// TestWriteFilesToTar_ExternalOnlyFile：文件只在外部卷 ⇒ 明确报「服务端归档不支持」。
func TestWriteFilesToTar_ExternalOnlyFile(t *testing.T) {
	t.Parallel()
	fx := newArchiveFixture(t)
	fx.svc.d.AllVolumes = func() []volume.Volume { return []volume.Volume{{Name: "main"}} }
	fx.svc.d.LocateOwnerFile = func(string, string) (volume.Resolution, bool) {
		return volume.Resolution{}, false
	}
	fx.svc.d.IsExternalOnly = func(string, string) bool { return true }
	fx.svc.d.DefaultVolumeAllows = func(string) bool { return true }

	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	fileErr, aborted := fx.svc.WriteFilesToTar(tw, archiveReq("{}"), "alice", []string{"one.txt"}, testutil.DiscardLogger())
	if aborted != nil {
		t.Fatalf("不应 aborted: %v", aborted)
	}
	if fileErr == nil || !strings.Contains(fileErr.Error(), "外部卷") {
		t.Fatalf("外部卷文件应给出明确原因，got %v", fileErr)
	}
	_ = tw.Close()
}

// TestHandleArchive_EncryptWithoutKeyAborts：密钥缺失 ⇒ 加密归档 fail-closed（body 无有效内容）。
func TestHandleArchive_EncryptWithoutKeyAborts(t *testing.T) {
	t.Parallel()
	fx := newArchiveFixture(t) // ArchiveKey 返回 nil
	rec := httptest.NewRecorder()
	fx.svc.HandleArchive(rec, archiveReq(`{"files":["one.txt"],"encrypt":true}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("（协议：头已写）应 200，got %d", rec.Code)
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("密钥缺失时 pipe 内 fail-closed ⇒ body 应为空，got %d 字节", rec.Body.Len())
	}
}

// TestHandleArchiveDir_RejectStates：dirname 校验与目录存在/类型错误映射。
func TestHandleArchiveDir_RejectStates(t *testing.T) {
	t.Parallel()
	fx := newArchiveFixture(t)
	cases := []struct {
		name string
		q    string
		want int
	}{
		{"缺 dirname", "", http.StatusBadRequest},
		{"非法路径", "?dirname=../x", http.StatusBadRequest},
		{"目录不存在", "?dirname=ghost", http.StatusNotFound},
		{"是文件不是目录", "?dirname=one.txt", http.StatusBadRequest},
	}
	for _, c := range cases {
		rec := httptest.NewRecorder()
		fx.svc.HandleArchiveDir(rec, dirReq(c.q))
		if rec.Code != c.want {
			t.Fatalf("%s：应 %d，got %d（%s）", c.name, c.want, rec.Code, rec.Body.String())
		}
	}
}

// TestHandleArchiveDir_SingleVolumeStreams：单卷目录归档 → gzip+tar 含子目录与文件。
func TestHandleArchiveDir_SingleVolumeStreams(t *testing.T) {
	t.Parallel()
	fx := newArchiveFixture(t)
	rec := httptest.NewRecorder()
	fx.svc.HandleArchiveDir(rec, dirReq("?dirname=docs"))
	if rec.Code != http.StatusOK {
		t.Fatalf("应 200，got %d（%s）", rec.Code, rec.Body.String())
	}
	if cd := rec.Header().Get("Content-Disposition"); !strings.Contains(cd, "docs.tar.gz") {
		t.Fatalf("Content-Disposition 应含 docs.tar.gz，got %q", cd)
	}
	names, err := gzipTarNames(t, rec.Body.Bytes())
	if err != nil {
		t.Fatalf("gzip+tar: %v", err)
	}
	for _, want := range []string{"docs/a.txt", "docs/b.txt", "docs/sub/c"} {
		if _, ok := names[want]; !ok {
			t.Fatalf("缺少条目 %q，got %v", want, names)
		}
	}
}

// TestHandleArchiveDir_MultiVolumeSources：多卷分支（存在目录打包 / 仅同名文件 400 / 都没有 404）。
func TestHandleArchiveDir_MultiVolumeSources(t *testing.T) {
	t.Parallel()
	fx := newArchiveFixture(t)
	fx.svc.d.AllVolumes = func() []volume.Volume { return []volume.Volume{{Name: "main"}} }
	fx.svc.d.VolumeTenant = func(string, string) *storage.Tenant { return fx.tnt }

	// 1) 存在目录 ⇒ 200 且打包成功。
	fx.svc.d.LocalVolumeFileExists = func(string, string, string) (bool, error) { return true, nil }
	rec := httptest.NewRecorder()
	fx.svc.HandleArchiveDir(rec, dirReq("?dirname=docs"))
	if rec.Code != http.StatusOK {
		t.Fatalf("多卷存在目录应 200，got %d（%s）", rec.Code, rec.Body.String())
	}
	if _, err := gzipTarNames(t, rec.Body.Bytes()); err != nil {
		t.Fatalf("多卷归档应为合法 gzip+tar：%v", err)
	}

	// 2) 视图内只有同名文件（notDir 且无目录）⇒ 400。
	rec = httptest.NewRecorder()
	fx.svc.HandleArchiveDir(rec, dirReq("?dirname=one.txt"))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("仅同名文件应 400，got %d（%s）", rec.Code, rec.Body.String())
	}

	// 3) 卷上完全没有该路径 ⇒ 404。
	fx.svc.d.LocalVolumeFileExists = func(string, string, string) (bool, error) { return false, nil }
	rec = httptest.NewRecorder()
	fx.svc.HandleArchiveDir(rec, dirReq("?dirname=ghost"))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("都没有应 404，got %d（%s）", rec.Code, rec.Body.String())
	}
}

// TestCommonArchiveNameAndCipherWriter：归档名推导与加密 writer 的 fail-closed。
func TestCommonArchiveNameAndCipherWriter(t *testing.T) {
	t.Parallel()
	if got := commonArchiveName(nil); got != "archive" {
		t.Fatalf("空列表应为 archive，got %q", got)
	}
	if got := commonArchiveName([]string{"a/b.txt"}); got != "b" {
		t.Fatalf("单文件应取基名去扩展名，got %q", got)
	}
	if got := commonArchiveName([]string{"x/a.txt", "y/b.txt"}); got != "archive" {
		t.Fatalf("无公共目录应回落 archive，got %q", got)
	}
	if got := commonArchiveName([]string{"docs/a.txt", "docs/sub/b.txt"}); got != "docs" {
		t.Fatalf("公共目录应为 docs，got %q", got)
	}

	// cipher writer：未启用加密 ⇒ (nil,nil)；密钥缺失 ⇒ 报错（fail-closed）。
	fx := newArchiveFixture(t)
	pr, pw := io.Pipe()
	defer func() { _ = pr.Close(); _ = pw.Close() }()
	w, err := fx.svc.archiveCipherWriter(Request{Encrypt: false}, pw)
	if w != nil || err != nil {
		t.Fatalf("未加密应返回 (nil,nil)，got (%v,%v)", w, err)
	}
	if w, err = fx.svc.archiveCipherWriter(Request{Encrypt: true}, pw); err == nil || w != nil {
		t.Fatalf("密钥缺失必须报错，got (%v,%v)", w, err)
	}
}

// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package versioning

import (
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
	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// verFixture 是「真实文件 + 真实版本桶」的夹具（走 files.Service 的版本 API 造数据）。
type verFixture struct {
	svc  *Service
	fsvc *files.Service
	root *storage.Root
	tnt  *storage.Tenant
	dir  string
}

func newVerFixture(t *testing.T, maxVersions int) *verFixture {
	t.Helper()
	dir := t.TempDir()
	tenantDir := filepath.Join(dir, "alice")
	if err := os.MkdirAll(tenantDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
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

	cfg := config.Default()
	cfg.StorageRoot = dir
	cfg.Versioning.Enabled = true
	cfg.Versioning.MaxVersions = maxVersions

	fsvc, ferr := files.New(tenantResolverFn(func(string) (*storage.Tenant, bool) { return tnt, true }))
	if ferr != nil {
		t.Fatalf("files.New: %v", ferr)
	}

	s := &Service{}
	s.SetDeps(fsvc, func(string) *storage.Tenant { return tnt },
		nil, nil, nil, nil,
		func() *config.Config { return cfg },
		root,
		nil, nil,
		func(owner, rel string) (func(), bool) { return func() {}, true }, // 无并发夹具：直通锁
		nil,
		func(r *storage.Root, rel string) (string, error) { // 真实整文件 SHA-256
			fh, oerr := r.Open(rel)
			if oerr != nil {
				return "", oerr
			}
			defer func() { _ = fh.Close() }()
			h := sha256.New()
			if _, cerr := io.Copy(h, fh); cerr != nil {
				return "", cerr
			}
			return hex.EncodeToString(h.Sum(nil)), nil
		},
		nil, nil,
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		func(context.Context, Record) {})
	return &verFixture{svc: s, fsvc: fsvc, root: root, tnt: tnt, dir: dir}
}

// writeUser 在 user 桶写文件。
func (f *verFixture) writeUser(t *testing.T, rel, body string) {
	t.Helper()
	full := filepath.Join(f.dir, "alice", "user", filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
}

// saveVersion 用 files.Service 保存一个版本，返回版本 id。
func (f *verFixture) saveVersion(t *testing.T, rel string) int64 {
	t.Helper()
	id, err := f.fsvc.SaveVersion(context.Background(), rel, f.tnt, "alice")
	if err != nil {
		t.Fatalf("SaveVersion: %v", err)
	}
	if id == 0 {
		t.Fatalf("SaveVersion 应产生版本 id（文件存在）: rel=%s", rel)
	}
	return id
}

// vreq 构造带 actor 的版本请求。
func vreq(method, target, actor string, body io.Reader) *http.Request {
	r := httptest.NewRequest(method, target, body)
	return r.WithContext(authn.WithActor(r.Context(), actor))
}

// TestHandleList_WithVersions 锁定列表主路径：真实版本目录 ⇒ 200 + 版本条目 + total/limit/truncated。
func TestHandleList_WithVersions(t *testing.T) {
	t.Parallel()
	f := newVerFixture(t, 10)
	f.writeUser(t, "a.txt", "v1-content")
	f.saveVersion(t, "a.txt")
	f.writeUser(t, "a.txt", "v2-content")
	f.saveVersion(t, "a.txt")

	rec := httptest.NewRecorder()
	f.svc.HandleList(rec, vreq(http.MethodGet, "/api/versions?filename=a.txt", "alice", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("code=%d want 200（body=%s）", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"versions"`) || !strings.Contains(body, `"total"`) {
		t.Fatalf("响应应含 versions/total: %s", body)
	}
	if strings.Contains(body, `"versions":null`) {
		t.Fatalf("versions 不得为 null: %s", body)
	}
	if !strings.Contains(body, `"total":2`) {
		t.Fatalf("应有 2 个版本: %s", body)
	}
}

// TestHandleList_Pagination 锁定分页：limit=1 ⇒ 只回 1 条且 truncated=true。
func TestHandleList_Pagination(t *testing.T) {
	t.Parallel()
	f := newVerFixture(t, 10)
	for _, c := range []string{"a", "b", "c"} {
		f.writeUser(t, "p.txt", c)
		f.saveVersion(t, "p.txt")
	}
	rec := httptest.NewRecorder()
	f.svc.HandleList(rec, vreq(http.MethodGet, "/api/versions?filename=p.txt&limit=1", "alice", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("code=%d want 200（body=%s）", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"total":3`) || !strings.Contains(body, `"truncated":true`) {
		t.Fatalf("limit=1 应 total=3 且 truncated=true: %s", body)
	}
}

// TestHandleDelete_RemovesVersion 锁定删除版本：200 + 该版本从列表消失。
func TestHandleDelete_RemovesVersion(t *testing.T) {
	t.Parallel()
	f := newVerFixture(t, 10)
	f.writeUser(t, "d.txt", "only")
	id := f.saveVersion(t, "d.txt")

	rec := httptest.NewRecorder()
	f.svc.HandleDelete(rec, vreq(http.MethodDelete,
		"/api/versions?filename=d.txt&version_id="+itoa(id), "alice", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("code=%d want 200（body=%s）", rec.Code, rec.Body.String())
	}

	rec2 := httptest.NewRecorder()
	f.svc.HandleList(rec2, vreq(http.MethodGet, "/api/versions?filename=d.txt", "alice", nil))
	if !strings.Contains(rec2.Body.String(), `"total":0`) {
		t.Fatalf("删除后应为 0 个版本: %s", rec2.Body.String())
	}
}

// TestHandleDelete_UnknownVersionIs404 锁定未知版本 id ⇒ 404（不 500）。
func TestHandleDelete_UnknownVersionIs404(t *testing.T) {
	t.Parallel()
	f := newVerFixture(t, 10)
	f.writeUser(t, "e.txt", "x")
	f.saveVersion(t, "e.txt")

	rec := httptest.NewRecorder()
	f.svc.HandleDelete(rec, vreq(http.MethodDelete,
		"/api/versions?filename=e.txt&version_id=999999999999", "alice", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("code=%d want 404（body=%s）", rec.Code, rec.Body.String())
	}
}

// TestHandleRestore_RestoresContent 锁定恢复：文件内容回到该版本。
func TestHandleRestore_RestoresContent(t *testing.T) {
	t.Parallel()
	f := newVerFixture(t, 10)
	f.writeUser(t, "r.txt", "original")
	id := f.saveVersion(t, "r.txt")
	f.writeUser(t, "r.txt", "modified")

	rec := httptest.NewRecorder()
	f.svc.HandleRestore(rec, vreq(http.MethodPost,
		"/api/versions/restore?filename=r.txt&version_id="+itoa(id), "alice", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("code=%d want 200（body=%s）", rec.Code, rec.Body.String())
	}
	got, rerr := os.ReadFile(filepath.Join(f.dir, "alice", "user", "r.txt"))
	if rerr != nil {
		t.Fatalf("读回: %v", rerr)
	}
	if string(got) != "original" {
		t.Fatalf("恢复后内容=%q want original", got)
	}
}

// TestHandleRestore_UnknownVersionIs404 锁定未知版本 ⇒ 404。
func TestHandleRestore_UnknownVersionIs404(t *testing.T) {
	t.Parallel()
	f := newVerFixture(t, 10)
	f.writeUser(t, "r2.txt", "x")
	f.saveVersion(t, "r2.txt")

	rec := httptest.NewRecorder()
	f.svc.HandleRestore(rec, vreq(http.MethodPost,
		"/api/versions/restore?filename=r2.txt&version_id=999999999999", "alice", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("code=%d want 404（body=%s）", rec.Code, rec.Body.String())
	}
}

// TestHandleDelete_RequiresVersionID 锁定缺 version_id ⇒ 400。
func TestHandleDelete_RequiresVersionID(t *testing.T) {
	t.Parallel()
	f := newVerFixture(t, 10)
	f.writeUser(t, "x.txt", "x")
	rec := httptest.NewRecorder()
	f.svc.HandleDelete(rec, vreq(http.MethodDelete, "/api/versions?filename=x.txt", "alice", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("code=%d want 400（body=%s）", rec.Code, rec.Body.String())
	}
}

// itoa 是极简 int64 → 十进制（避免为一行 import strconv 与业务代码混淆）。
func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

// TestHandleList_NewestFirst 锁定列表排序：versions 按 version_id **倒序**（最近在前），
// 与文档及 pageVersions 注释一致（否则 UI 把最旧版本显示为「最新版本」且恢复默认取错）。
func TestHandleList_NewestFirst(t *testing.T) {
	t.Parallel()
	f := newVerFixture(t, 10)
	f.writeUser(t, "n.txt", "one")
	first := f.saveVersion(t, "n.txt")
	f.writeUser(t, "n.txt", "second-long")
	second := f.saveVersion(t, "n.txt")

	rec := httptest.NewRecorder()
	f.svc.HandleList(rec, vreq(http.MethodGet, "/api/versions?filename=n.txt", "alice", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Versions []struct {
			VersionID int64 `json:"version_id"`
			Size      int64 `json:"size"`
		} `json:"versions"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("解析响应失败: %v body=%s", err, rec.Body.String())
	}
	if len(resp.Versions) != 2 {
		t.Fatalf("应有 2 个版本: %s", rec.Body.String())
	}
	if resp.Versions[0].VersionID != second || resp.Versions[1].VersionID != first {
		t.Fatalf("版本应按 id 倒序（最近在前）: got [%d,%d] want [%d,%d]",
			resp.Versions[0].VersionID, resp.Versions[1].VersionID, second, first)
	}
	if resp.Versions[0].Size != int64(len("second-long")) || resp.Versions[1].Size != int64(len("one")) {
		t.Fatalf("大小应与目录顺序对应: %+v", resp.Versions)
	}
}

// TestHandleList_EncryptedVersionSizeLogical 加密卷的版本列表 size 必须是用户可见明文长度：
// 版本文件落盘经 OpenFileEncrypted（含头/分块 tag，物理长度 > 明文）；旧 BuildVersionList
// 直接取 e.Info.Size() ⇒ 列表显示密文字节，与前向恢复/文件列表口径矛盾。
func TestHandleList_EncryptedVersionSizeLogical(t *testing.T) {
	t.Parallel()
	f := newVerFixture(t, 10)
	if err := f.root.SetEncryption(bytes.Repeat([]byte{0x03}, 32)); err != nil {
		t.Fatalf("SetEncryption: %v", err)
	}
	body := "hello"
	sum := sha256.Sum256([]byte(body))
	if _, err := f.fsvc.WriteFile(context.Background(), files.WriteFileInput{
		Owner: "alice", RemotePath: "enc.txt",
		ExpectedChecksum: hex.EncodeToString(sum[:]), ClientSize: int64(len(body)),
	}, strings.NewReader(body)); err != nil {
		t.Fatalf("WriteFile encrypted: %v", err)
	}
	f.saveVersion(t, "enc.txt")

	rec := httptest.NewRecorder()
	f.svc.HandleList(rec, vreq(http.MethodGet, "/api/versions?filename=enc.txt", "alice", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body.String())
	}
	var out struct {
		Versions []struct {
			Size int64 `json:"size"`
		} `json:"versions"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("parse: %v body=%s", err, rec.Body.String())
	}
	if len(out.Versions) != 1 || out.Versions[0].Size != int64(len(body)) {
		t.Fatalf("加密卷版本列表 size=%v want %d（应为明文逻辑长度，不是密文物理长度）", out.Versions, len(body))
	}
}

// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package trash

// handlers_honesty_test.go 钉住回收站列表/清空的**诚实回包**（此前 ListHandler 12.5%、
// EmptyHandler 15% 覆盖）。
//
// 为什么这两条是契约而不是细节：
//   - 回收站是「还剩什么」的**唯一视图**。某卷读不到时若静默跳过，用户会以为
//     「回收站里只有这些」——可能误判「已彻底删干净」，或找不到要恢复的文件。
//     所以必须 `partial:true` + `failed_volumes`。
//   - 「清空」必须说真话：删除 0 条时**不得**声称「已清空」，否则用户无从判断是
//     「本来就没有」还是「清了但没生效」（后者意味着数据仍在盘上）。
//
// 用真实 `files.Service` + 临时目录驱动（`files.New` 只需租户解析），避免造假替身。

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// trashFixture 是一套「真实 files.Service + 真实卷根」的夹具。
type trashFixture struct {
	svc  *Service
	root *storage.Root
	dir  string
	tnt  *storage.Tenant
}

// newTrashFixture 构造夹具：卷根在 t.TempDir()，owner 固定为 alice。
func newTrashFixture(t *testing.T) *trashFixture {
	t.Helper()
	dir := t.TempDir()
	root, err := storage.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	// os.Root 持目录 fd 且无 finalizer：不关会让 t.TempDir() 的 RemoveAll 在 Windows 上失败。
	t.Cleanup(func() { _ = root.Close() })
	tnt, err := storage.NewTenant("alice", root)
	if err != nil {
		t.Fatalf("NewTenant: %v", err)
	}
	fsvc, err := files.New(resolverFunc(func(string) *storage.Tenant { return tnt }),
		files.WithLogger(func() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }))
	if err != nil {
		t.Fatalf("files.New: %v", err)
	}
	svc := New(Deps{
		Files:  func() *files.Service { return fsvc },
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	return &trashFixture{svc: svc, root: root, dir: dir, tnt: tnt}
}

// resolverFunc 把函数适配为 files.TenantResolver（单 owner 夹具）。
type resolverFunc func(owner string) *storage.Tenant

func (f resolverFunc) TenantFor(owner string) *storage.Tenant { return f(owner) }

// putTrashEntry 直接在 trash 桶里放一条扁平条目（模拟软删产物）。
func (f *trashFixture) putTrashEntry(t *testing.T, flat string) {
	t.Helper()
	full := filepath.Join(f.dir, "trash", filepath.FromSlash(flat))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatalf("mkdir trash: %v", err)
	}
	if err := os.WriteFile(full, []byte("payload"), 0o644); err != nil {
		t.Fatalf("write trash entry: %v", err)
	}
}

// list 调用 ListHandler 并解析回包。
func (f *trashFixture) list(t *testing.T, query string) (int, map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	f.svc.ListHandler(rec, httptest.NewRequest(http.MethodGet, "/api/trash"+query, nil))
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("列表回包必须可解析: %v（%s）", err, rec.Body.String())
	}
	return rec.Code, body
}

// empty 调用 EmptyHandler 并解析回包。
func (f *trashFixture) empty(t *testing.T, query string) (int, EmptyResponse) {
	t.Helper()
	rec := httptest.NewRecorder()
	f.svc.EmptyHandler(rec, httptest.NewRequest(http.MethodPost, "/api/trash/empty"+query, nil))
	var resp EmptyResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("清空回包必须可解析: %v（%s）", err, rec.Body.String())
	}
	return rec.Code, resp
}

// TestListHandler_EmptyTrashIsArrayNotNull：空回收站必须是 `[]`（不得 `null`）。
func TestListHandler_EmptyTrashIsArrayNotNull(t *testing.T) {
	t.Parallel()
	f := newTrashFixture(t)
	code, body := f.list(t, "")
	if code != http.StatusOK {
		t.Fatalf("状态 = %d，want 200（body=%v）", code, body)
	}
	entries, ok := body["entries"].([]any)
	if !ok {
		t.Fatalf("entries 必须是数组（不得 null），got %T（%v）", body["entries"], body["entries"])
	}
	if len(entries) != 0 {
		t.Fatalf("空回收站应无条目，got %v", entries)
	}
	if _, partial := body["partial"]; partial {
		t.Fatal("没有读失败的卷时不得标 partial")
	}
}

// TestListHandler_ListsEntryWithDecodedName：条目必须带 trash_rel / 解码后的原 rel / 卷名。
func TestListHandler_ListsEntryWithDecodedName(t *testing.T) {
	t.Parallel()
	f := newTrashFixture(t)
	// 软删产物命名：`<目录>/<base64url(文件名)><deletedSuffix>`（磁盘格式）。
	// 期望值一律经**导出的** `files.UnflattenTrashRel` 求，不在测试里重实现解码。
	flat := "user/series/" + base64.RawURLEncoding.EncodeToString([]byte("ep1.mkv"))
	f.putTrashEntry(t, flat+files.TrashDeletedSuffix())

	code, body := f.list(t, "")
	if code != http.StatusOK {
		t.Fatalf("状态 = %d，want 200", code)
	}
	entries := body["entries"].([]any)
	if len(entries) != 1 {
		t.Fatalf("应列出 1 条，got %v", entries)
	}
	got := entries[0].(map[string]any)
	if got["name"] != files.UnflattenTrashRel(flat) {
		t.Fatalf("name 必须是解码后的原 rel，got %v", got["name"])
	}
	if rel, _ := got["trash_rel"].(string); !strings.HasPrefix(rel, "trash/") {
		t.Fatalf("trash_rel 必须以 trash/ 开头，got %q", rel)
	}
	// volume 字段必须**存在**（多卷汇总视图必需）。未装配卷路由时值为空串
	// （`volume.VolumeForTenant` 无从判定）——这是既有语义，不在此断言非空。
	if _, ok := got["volume"]; !ok {
		t.Fatalf("条目必须带 volume 字段（多卷汇总视图必需），got %v", got)
	}
}

// TestListHandler_DoesNotSkipFileUnderMetaNamedDir：用户目录名含 `.meta` 不得被误判为
// meta sidecar（旧实现用 strings.Contains(rel[:idx], ".meta") 扫整段路径 ⇒ 目录
// `series.meta/` 下的真实回收站条目被隐藏，用户无法从列表找到/恢复）。
func TestListHandler_DoesNotSkipFileUnderMetaNamedDir(t *testing.T) {
	t.Parallel()
	f := newTrashFixture(t)
	flat := "user/series.meta/" + base64.RawURLEncoding.EncodeToString([]byte("ep1.mkv"))
	f.putTrashEntry(t, flat+files.TrashDeletedSuffix())

	code, body := f.list(t, "")
	if code != http.StatusOK {
		t.Fatalf("状态 = %d，want 200", code)
	}
	entries := body["entries"].([]any)
	if len(entries) != 1 {
		t.Fatalf("目录名含 .meta 的真实条目应列出 1 条，got %v", entries)
	}
	got := entries[0].(map[string]any)
	if got["name"] != files.UnflattenTrashRel(flat) {
		t.Fatalf("name = %v, want %q", got["name"], files.UnflattenTrashRel(flat))
	}
}

// TestListHandler_DirContainsDeletedSuffix：用户目录名含 `.__deleted__` 时，列表必须用
// 最后一个删除后缀解析条目（旧实现用 strings.Index 取首个后缀 → Name 解析在目录名处
// 截断，解码错位）。
func TestListHandler_DirContainsDeletedSuffix(t *testing.T) {
	t.Parallel()
	f := newTrashFixture(t)
	const dir = "user/foo.__deleted__dir"
	flat := dir + "/" + base64.RawURLEncoding.EncodeToString([]byte("ep1.mkv"))
	f.putTrashEntry(t, flat+files.TrashDeletedSuffix())

	code, body := f.list(t, "")
	if code != http.StatusOK {
		t.Fatalf("状态 = %d，want 200", code)
	}
	entries := body["entries"].([]any)
	if len(entries) != 1 {
		t.Fatalf("应列出 1 条，got %v", entries)
	}
	got := entries[0].(map[string]any)
	if got["name"] != files.UnflattenTrashRel(flat) {
		t.Fatalf("name = %v, want %q", got["name"], files.UnflattenTrashRel(flat))
	}
	if rel, _ := got["trash_rel"].(string); rel != "trash/"+flat+files.TrashDeletedSuffix() {
		t.Fatalf("trash_rel = %q, want full path", rel)
	}
}

// TestListHandler_SkipsMetaSidecar：meta sidecar 条目不得出现在列表（它不是用户文件）。
func TestListHandler_SkipsMetaSidecar(t *testing.T) {
	t.Parallel()
	f := newTrashFixture(t)
	flat := "user/" + base64.RawURLEncoding.EncodeToString([]byte("a.txt"))
	f.putTrashEntry(t, flat+files.TrashMetaMarker()+files.TrashDeletedSuffix())

	_, body := f.list(t, "")
	if entries := body["entries"].([]any); len(entries) != 0 {
		t.Fatalf("meta sidecar 不应出现在列表，got %v", entries)
	}
}

// TestEmptyHandler_HonestMessageWhenAlreadyEmpty：删除 0 条时不得声称「已清空」。
func TestEmptyHandler_HonestMessageWhenAlreadyEmpty(t *testing.T) {
	t.Parallel()
	f := newTrashFixture(t)
	code, resp := f.empty(t, "")
	if code != http.StatusOK || !resp.Success {
		t.Fatalf("状态/成功位不对: %d %+v", code, resp)
	}
	if resp.Removed != 0 {
		t.Fatalf("空回收站 Removed 应为 0，got %d", resp.Removed)
	}
	if !strings.Contains(resp.Message, "本来就是空的") {
		t.Fatalf("0 条时必须说「本来就是空的」，got %q", resp.Message)
	}
	if strings.Contains(resp.Message, "已清空") {
		t.Fatalf("0 条时不得声称「已清空」，got %q", resp.Message)
	}
}

// TestEmptyHandler_ReportsRemovedCount：有条目时报告真实删除数并清空目录。
func TestEmptyHandler_ReportsRemovedCount(t *testing.T) {
	t.Parallel()
	f := newTrashFixture(t)
	flat := "user/" + base64.RawURLEncoding.EncodeToString([]byte("a.txt"))
	f.putTrashEntry(t, flat+files.TrashDeletedSuffix())

	code, resp := f.empty(t, "")
	if code != http.StatusOK || !resp.Success {
		t.Fatalf("状态/成功位不对: %d %+v", code, resp)
	}
	if resp.Removed != 1 {
		t.Fatalf("应报告删除 1 条，got %d（%q）", resp.Removed, resp.Message)
	}
	if !strings.Contains(resp.Message, "已清空") {
		t.Fatalf("有删除时应声称已清空，got %q", resp.Message)
	}
	// 再列一次必须为空（清空真的生效）。
	_, body := f.list(t, "")
	if entries := body["entries"].([]any); len(entries) != 0 {
		t.Fatalf("清空后列表应为空，got %v", entries)
	}
}

// TestEmptyHandler_AllScopeMessage：all=1 时文案必须体现「全部卷」。
func TestEmptyHandler_AllScopeMessage(t *testing.T) {
	t.Parallel()
	f := newTrashFixture(t)
	flat := "user/" + base64.RawURLEncoding.EncodeToString([]byte("a.txt"))
	f.putTrashEntry(t, flat+files.TrashDeletedSuffix())

	_, resp := f.empty(t, "?all=1")
	if resp.Removed != 1 {
		t.Fatalf("all=1 应删除 1 条，got %d", resp.Removed)
	}
	if !strings.Contains(resp.Message, "全部卷") {
		t.Fatalf("all=1 的文案必须体现全部卷，got %q", resp.Message)
	}
}

// TestTrashEntryOp_RequiresFileParam：restore/purge 缺 file 参数 ⇒ 400（不得 500）。
func TestTrashEntryOp_RequiresFileParam(t *testing.T) {
	t.Parallel()
	f := newTrashFixture(t)
	for name, h := range map[string]http.HandlerFunc{
		"restore": f.svc.RestoreHandler,
		"purge":   f.svc.PurgeHandler,
	} {
		rec := httptest.NewRecorder()
		h(rec, httptest.NewRequest(http.MethodPost, "/api/trash/"+name, nil))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s 缺 file 参数应 400，got %d（%s）", name, rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "file") {
			t.Fatalf("%s 文案应点明 file，got %s", name, rec.Body.String())
		}
	}
}

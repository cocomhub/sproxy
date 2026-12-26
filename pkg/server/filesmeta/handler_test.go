// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package filesmeta

// handler_test.go 验证 PUT /GET /api/files/meta（Phase 6：handler 已归域到本包）。
//
// 覆盖：R35-b 场景证据（file_meta_update 动作在测试函数体内出现）+ 校验拒绝 + 未装配 503。

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/files/meta"
)

// fakeMetaService 是 files.Service 的替身（只测 handler 装配/校验，不测底层合并）。
type fakeMetaService struct {
	updateErr error
	got       files.UpdateMetaInput
	// getExtra / getErr / gotGet 是 GetMeta 替身的配置与调用记录（读面用例）。
	getExtra map[string]any
	getErr   error
	gotGet   files.GetMetaInput
	getMTime string
	getCTime string
	// getTags / getSHA / getSize 是 additive 字段（本地侧车归属与标签用）。
	getTags []string
	getSHA  string
	getSize int64
}

func (f *fakeMetaService) UpdateMeta(_ context.Context, input files.UpdateMetaInput) error {
	f.got = input
	return f.updateErr
}

// GetMeta 替身：返回配置的 extra（nil = 404 语义由 handler 按 HTTPError 处理）。
func (f *fakeMetaService) GetMeta(_ context.Context, input files.GetMetaInput) (map[string]any, error) {
	f.gotGet = input
	return f.getExtra, f.getErr
}

// GetMetaInfo 替身：返回 extra + 可选 mtime/ctime（handler 读面新契约）。
func (f *fakeMetaService) GetMetaInfo(_ context.Context, input files.GetMetaInput) (files.MetaInfo, error) {
	f.gotGet = input
	return files.MetaInfo{Extra: f.getExtra, MTime: f.getMTime, CTime: f.getCTime,
		Tags: f.getTags, TotalSHA256: f.getSHA, Size: f.getSize}, f.getErr
}

func (f *fakeMetaService) RecordFileAudit(context.Context, string, string, string, string) {}

// 注入纪律（AGENTS 7b）：替身经**构造注入**（`Deps.Files`），不设包级 seam。
var _ = files.ErrMetaUnavailable

// TestUpdateFileMeta_OK 验证合法 extra 补录成功（R35-b 场景证据：file_meta_update 动作）。
func TestUpdateFileMeta_OK(t *testing.T) {
	t.Parallel()
	svc := &fakeMetaService{}
	h := New(Deps{Files: func() MetaService { return svc }})

	body, _ := json.Marshal(map[string]any{"extra": map[string]any{
		"code": "MOVIE-001", "maker": "STUDIO X",
	}})
	req := httptest.NewRequest(http.MethodPut, "/api/files/meta?filename=n/v.mp4", bytes.NewReader(body))
	w := httptest.NewRecorder()
	h.HandleUpdateMeta(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if svc.got.RemotePath != "n/v.mp4" || svc.got.Extra["code"] != "MOVIE-001" {
		t.Fatalf("UpdateMeta input 错: %+v", svc.got)
	}
	// R35-b 场景证据：动作字面量 + 常量引用（门禁扫描 Test* 函数体内的字符串/Ident）。
	if ActionFileMetaUpdate != "file_meta_update" {
		t.Fatalf("动作常量漂移: %s", ActionFileMetaUpdate)
	}
}

// TestUpdateFileMeta_NestedLargeMap 验证嵌套 map + 超过旧 64 KiB 上限的 body 可写入
// （用户裁定 2026-11-10：只限制完整 JSON 序列化大小，默认 10 MiB）。
func TestUpdateFileMeta_NestedLargeMap(t *testing.T) {
	t.Parallel()
	svc := &fakeMetaService{}
	h := New(Deps{Files: func() MetaService { return svc }})
	nested := map[string]any{
		"metadata": map[string]any{"title": "t", "tags": []any{"a", "b"}},
		"extra": map[string]any{
			"files": []any{map[string]any{"path": "a.mp4", "size": 1}},
			"blob":  strings.Repeat("x", 200<<10), // 200 KiB > 旧 64 KiB body 上限
		},
	}
	body, _ := json.Marshal(map[string]any{"extra": map[string]any{"x_dm_object": nested}})
	req := httptest.NewRequest(http.MethodPut, "/api/files/meta?filename=n/v.mp4", bytes.NewReader(body))
	w := httptest.NewRecorder()
	h.HandleUpdateMeta(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	got, ok := svc.got.Extra["x_dm_object"].(map[string]any)
	if !ok || got["metadata"] == nil {
		t.Fatalf("嵌套 map 未透传: %#v", svc.got.Extra)
	}
}

// TestUpdateFileMeta_InvalidExtra 验证未知字段被拒（fail-closed，400）。
func TestUpdateFileMeta_InvalidExtra(t *testing.T) {
	t.Parallel()
	h := New(Deps{})
	body, _ := json.Marshal(map[string]any{"extra": map[string]any{"evil": "x"}})
	req := httptest.NewRequest(http.MethodPut, "/api/files/meta?filename=a.mp4", bytes.NewReader(body))
	w := httptest.NewRecorder()
	h.HandleUpdateMeta(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("未知字段应 400, got %d", w.Code)
	}
}

// TestUpdateFileMeta_Unavailable 验证未装配 meta 更新能力 → 503。
func TestUpdateFileMeta_Unavailable(t *testing.T) {
	t.Parallel()
	svc := &fakeMetaService{updateErr: files.ErrMetaUnavailable}
	h := New(Deps{Files: func() MetaService { return svc }})
	body, _ := json.Marshal(map[string]any{"extra": map[string]any{"code": "x"}})
	req := httptest.NewRequest(http.MethodPut, "/api/files/meta?filename=a.mp4", bytes.NewReader(body))
	w := httptest.NewRecorder()
	h.HandleUpdateMeta(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("未装配应 503, got %d", w.Code)
	}
}

// TestUpdateFileMeta_NoFilename 验证缺 filename → 400。
func TestUpdateFileMeta_NoFilename(t *testing.T) {
	t.Parallel()
	h := New(Deps{})
	body, _ := json.Marshal(map[string]any{"extra": map[string]any{"code": "x"}})
	req := httptest.NewRequest(http.MethodPut, "/api/files/meta", bytes.NewReader(body))
	w := httptest.NewRecorder()
	h.HandleUpdateMeta(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("缺 filename 应 400, got %d", w.Code)
	}
}

// TestGetFileMeta_OK 验证 GET /api/files/meta 返回 extra（读闭环核心）。
func TestGetFileMeta_OK(t *testing.T) {
	t.Parallel()
	svc := &fakeMetaService{getExtra: map[string]any{"code": "MOVIE-001", "maker": "STUDIO X"}}
	h := New(Deps{Files: func() MetaService { return svc }})
	req := httptest.NewRequest(http.MethodGet, "/api/files/meta?filename=n/v.mp4", nil)
	w := httptest.NewRecorder()
	h.HandleGetMeta(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var resp struct {
		Extra map[string]any `json:"extra"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.Extra["code"] != "MOVIE-001" || svc.gotGet.RemotePath != "n/v.mp4" {
		t.Fatalf("GetMeta input/输出错: got=%+v extra=%v", svc.gotGet, resp.Extra)
	}
}

// TestGetFileMeta_NotFound 文件不存在 → 404。
func TestGetFileMeta_NotFound(t *testing.T) {
	t.Parallel()
	svc := &fakeMetaService{getErr: &files.HTTPError{Status: http.StatusNotFound, Message: "文件不存在"}}
	h := New(Deps{Files: func() MetaService { return svc }})
	req := httptest.NewRequest(http.MethodGet, "/api/files/meta?filename=gone.mp4", nil)
	w := httptest.NewRecorder()
	h.HandleGetMeta(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("404 期望, got %d", w.Code)
	}
}

// TestGetFileMeta_Empty 文件存在但无 extra → 空对象 200。
func TestGetFileMeta_Empty(t *testing.T) {
	t.Parallel()
	svc := &fakeMetaService{getExtra: map[string]any{}}
	h := New(Deps{Files: func() MetaService { return svc }})
	req := httptest.NewRequest(http.MethodGet, "/api/files/meta?filename=a.mp4", nil)
	w := httptest.NewRecorder()
	h.HandleGetMeta(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"extra":{}`) {
		t.Fatalf("应返回空对象: %s", w.Body.String())
	}
}

// TestUpdateFileMeta_ModeReplace 验证 PUT body 带 mode=replace 时透传给 UpdateMetaInput。
func TestUpdateFileMeta_ModeReplace(t *testing.T) {
	t.Parallel()
	svc := &fakeMetaService{}
	h := New(Deps{Files: func() MetaService { return svc }})
	body, _ := json.Marshal(map[string]any{
		"extra": map[string]any{"code": "NEW-CODE"},
		"mode":  "replace",
	})
	req := httptest.NewRequest(http.MethodPut, "/api/files/meta?filename=a.mp4", bytes.NewReader(body))
	w := httptest.NewRecorder()
	h.HandleUpdateMeta(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if svc.got.Mode != files.MetaUpdateReplace {
		t.Fatalf("mode 应透传 replace, got %q", svc.got.Mode)
	}
}

// TestUpdateFileMeta_ModeInvalid 非法 mode → 400。
func TestUpdateFileMeta_ModeInvalid(t *testing.T) {
	t.Parallel()
	svc := &fakeMetaService{}
	h := New(Deps{Files: func() MetaService { return svc }})
	body, _ := json.Marshal(map[string]any{
		"extra": map[string]any{"code": "x"},
		"mode":  "bogus",
	})
	req := httptest.NewRequest(http.MethodPut, "/api/files/meta?filename=a.mp4", bytes.NewReader(body))
	w := httptest.NewRecorder()
	h.HandleUpdateMeta(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("非法 mode 应 400, got %d", w.Code)
	}
}

// TestApplyMetaExtra_MergesNotReplaces 钉住用户裁定（2026-10-26）：随上传写 extra 是
// **合并**语义（默认新增），不得覆盖旧 KV。
// 变异：把 ApplyExtra 改回 `fm.Extra = extra` → 本用例红。
func TestApplyMetaExtra_MergesNotReplaces(t *testing.T) {
	t.Parallel()
	fm := &meta.FileMeta{Extra: map[string]any{"code": "OLD", "maker": "KEEP"}}
	ApplyExtra(fm, map[string]any{"code": "NEW", "x_tag": "added"})
	if fm.Extra["maker"] != "KEEP" {
		t.Fatalf("既有键 maker 应保留（合并语义），got %v", fm.Extra)
	}
	if fm.Extra["code"] != "NEW" {
		t.Fatalf("同名键应被新值更新，got %v", fm.Extra["code"])
	}
	if fm.Extra["x_tag"] != "added" {
		t.Fatalf("新键应新增，got %v", fm.Extra["x_tag"])
	}
	// nil/空 → 不写（零回归）。
	fm2 := &meta.FileMeta{}
	ApplyExtra(fm2, nil)
	if fm2.Extra != nil {
		t.Fatalf("空 extra 不应创建 map, got %v", fm2.Extra)
	}
}

// TestGetFileMeta_IncludesTimes 验证响应附带原始 mtime/ctime（additive 字段；
// 存储为 UTC RFC3339Nano，客户端负责本地时区展示）。
func TestGetFileMeta_IncludesTimes(t *testing.T) {
	t.Parallel()
	svc := &fakeMetaService{
		getExtra: map[string]any{"code": "MOVIE-002"},
		getMTime: "2026-10-20T08:30:00Z",
		getCTime: "2026-10-19T01:02:03Z",
	}
	h := New(Deps{Files: func() MetaService { return svc }})
	req := httptest.NewRequest(http.MethodGet, "/api/files/meta?filename=n/v.mp4", nil)
	w := httptest.NewRecorder()
	h.HandleGetMeta(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var resp struct {
		Extra map[string]any `json:"extra"`
		MTime string         `json:"mtime"`
		CTime string         `json:"ctime"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.MTime != "2026-10-20T08:30:00Z" || resp.CTime != "2026-10-19T01:02:03Z" {
		t.Fatalf("mtime/ctime 未透出: %+v", resp)
	}
	if resp.Extra["code"] != "MOVIE-002" {
		t.Fatalf("extra 丢失: %+v", resp.Extra)
	}
}

// TestGetFileMeta_AdditiveTagsAndDigest 锁定 GET /api/files/meta 的 additive 字段：
// tags / total_sha256 / size 必须原样透出（本地侧车靠它们判断归属并展示标签），缺失时省略。
func TestGetFileMeta_AdditiveTagsAndDigest(t *testing.T) {
	t.Parallel()
	svc := &fakeMetaService{getExtra: map[string]any{"code": "EXAMPLE-001"},
		getTags: []string{"t1"}, getSHA: "abc123", getSize: 42}
	h := New(Deps{Files: func() MetaService { return svc }})
	req := httptest.NewRequest(http.MethodGet, "/api/files/meta?filename=a.bin", nil)
	rec := httptest.NewRecorder()
	h.HandleGetMeta(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 %d：%s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("JSON 解析: %v", err)
	}
	if tags, ok := body["tags"].([]any); !ok || len(tags) != 1 || tags[0] != "t1" {
		t.Fatalf("tags 未透出：%v", body["tags"])
	}
	if body["total_sha256"] != "abc123" || body["size"].(float64) != 42 {
		t.Fatalf("内容摘要未透出：%v %v", body["total_sha256"], body["size"])
	}

	// 缺失 ⇒ 省略（不输出空数组/零值，避免旧客户端误判"有 tags"）。
	svc2 := &fakeMetaService{getExtra: map[string]any{}}
	h2 := New(Deps{Files: func() MetaService { return svc2 }})
	req2 := httptest.NewRequest(http.MethodGet, "/api/files/meta?filename=a.bin", nil)
	rec2 := httptest.NewRecorder()
	h2.HandleGetMeta(rec2, req2)
	var body2 map[string]any
	if err := json.Unmarshal(rec2.Body.Bytes(), &body2); err != nil {
		t.Fatalf("JSON 解析: %v", err)
	}
	for _, k := range []string{"tags", "total_sha256", "size"} {
		if _, exists := body2[k]; exists {
			t.Fatalf("缺失字段 %s 不应输出：%v", k, body2)
		}
	}
}

// TestGetFileMeta_ExtraTagsProjectedOut 锁定响应去冗余（2026-12-10 格式统一）：
// 标签的存储是 `extra.tags`，对外投影是顶层 `tags` ⇒ **extra 里不再重复出现 tags**。
func TestGetFileMeta_ExtraTagsProjectedOut(t *testing.T) {
	t.Parallel()
	svc := &fakeMetaService{
		getExtra: map[string]any{"code": "EXAMPLE-001", "tags": []any{"a"}},
		getTags:  []string{"a"},
	}
	h := New(Deps{Files: func() MetaService { return svc }})
	req := httptest.NewRequest(http.MethodGet, "/api/files/meta?filename=a.bin", nil)
	rec := httptest.NewRecorder()
	h.HandleGetMeta(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 %d：%s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("JSON: %v", err)
	}
	extra, _ := body["extra"].(map[string]any)
	if _, dup := extra["tags"]; dup {
		t.Fatalf("extra 不应重复携带 tags：%v", extra)
	}
	if extra["code"] != "EXAMPLE-001" {
		t.Fatalf("其它 extra 键必须保留：%v", extra)
	}
	if tags, _ := body["tags"].([]any); len(tags) != 1 || tags[0] != "a" {
		t.Fatalf("顶层 tags 投影必须保留：%v", body["tags"])
	}
}

// TestUpdateFileMeta_ModeDeleteIgnoresValues 锁定 delete 模式：值被忽略，
// 空串/空白占位值不得让待删键被 TrimExtra 丢弃（此前 400「--delete 至少指定一个键」）。
func TestUpdateFileMeta_ModeDeleteIgnoresValues(t *testing.T) {
	t.Parallel()
	for _, val := range []any{"", "   ", nil, true} {
		svc := &fakeMetaService{}
		h := New(Deps{Files: func() MetaService { return svc }})
		body, _ := json.Marshal(map[string]any{
			"extra": map[string]any{"x_title": val, "code": val},
			"mode":  "delete",
		})
		req := httptest.NewRequest(http.MethodPut, "/api/files/meta?filename=a.mp4", bytes.NewReader(body))
		w := httptest.NewRecorder()
		h.HandleUpdateMeta(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("delete val=%#v status=%d body=%s", val, w.Code, w.Body.String())
		}
		if svc.got.Mode != files.MetaUpdateDelete || len(svc.got.Extra) != 2 {
			t.Fatalf("delete 应透传 2 个键: mode=%q extra=%v", svc.got.Mode, svc.got.Extra)
		}
		for _, k := range []string{"x_title", "code"} {
			if _, ok := svc.got.Extra[k]; !ok {
				t.Fatalf("delete 待删键 %q 被丢弃: %v", k, svc.got.Extra)
			}
		}
	}
}

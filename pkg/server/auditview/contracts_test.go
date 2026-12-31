// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package auditview

// contracts_test.go 覆盖审计读面的契约（此前 24.1%：只有路由形状断言）。
//
// 三条「错了不报错」的读面语义：
//   - **权限**：读面仅限管理员（ReadAllowed 裁决），拒绝必须 403；
//   - **历史不完整必须可见**：热段/冷段读失败被跳过 ⇒ `partial` + `partial_reasons`，
//     导出端点 ⇒ `X-Audit-Partial: 1`（否则「读不到」被当成「当时没发生」）；
//   - **冷段定位必须走白名单**（`ListCold` 枚举结果），路径不在表内 404（不区分无权/不存在）；
//     `offset/length` 严格解析（坏值 400），并夹紧到段长（`Content-Range` 不得越界）。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/audit"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// avReq 构造审计读面请求（默认带上 limit 之外的 query）。
func avReq(target string) *http.Request {
	return httptest.NewRequest(http.MethodGet, target, nil)
}

// avAllow 是恒放行的权限裁决。
func avAllow(*http.Request) bool { return true }

// avDeny 是恒拒绝的权限裁决。
func avDeny(*http.Request) bool { return false }

// TestColdRangeParams_ClampAndReject 纯函数：缺省/夹紧/非法三态。
func TestColdRangeParams_ClampAndReject(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		q       string
		size    int64
		wantOff int64
		wantLen int64
		wantOK  bool
	}{
		{"缺省（64KiB）", "", 1 << 20, 0, 64 << 10, true},
		{"显式 offset+length", "?offset=10&length=5", 100, 10, 5, true},
		{"length 超上限被夹紧", "?length=999999999", 1 << 30, 0, maxColdRangeBytes, true},
		{"offset 越界夹到 size", "?offset=999", 10, 10, 0, true},
		{"off+n 超 size 被夹紧", "?offset=8&length=5", 10, 8, 2, true},
		{"offset 非数字", "?offset=abc", 10, 0, 0, false},
		{"offset 负数", "?offset=-1", 10, 0, 0, false},
		{"length 非数字", "?length=x", 10, 0, 0, false},
		{"length 负数", "?length=-2", 10, 0, 0, false},
	}
	for _, c := range cases {
		off, n, ok := coldRangeParams(avReq("/api/audit/cold/seg"+c.q), c.size)
		if ok != c.wantOK {
			t.Fatalf("%s：ok=%v，want %v", c.name, ok, c.wantOK)
		}
		if !ok {
			continue
		}
		if off != c.wantOff || n != c.wantLen {
			t.Fatalf("%s：got (%d,%d)，want (%d,%d)", c.name, off, n, c.wantOff, c.wantLen)
		}
	}
}

// newMemoryAuditSvc 构造内存审计服务并写入 n 条事件（TS 递增）。
func newMemoryAuditSvc(t *testing.T, n int, action string) *audit.Service {
	t.Helper()
	svc, err := audit.New(audit.Options{Journal: audit.NewMemoryJournal()})
	if err != nil {
		t.Fatalf("audit.New: %v", err)
	}
	base := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
	for i := range n {
		if eerr := svc.Emit(context.Background(), audit.Entry{
			Scope: "system", Seq: uint64(i + 1), Kind: audit.KindEvent,
			Action: action, TS: base.Add(time.Duration(i) * time.Minute),
		}); eerr != nil {
			t.Fatalf("Emit: %v", eerr)
		}
	}
	return svc
}

// TestReadHandlers_RequireAdmin 三个读端点统一 403（权限裁决未注入/拒绝）。
func TestReadHandlers_RequireAdmin(t *testing.T) {
	t.Parallel()
	s := New(Deps{ReadAllowed: avDeny})
	cases := []struct {
		name string
		h    func(http.ResponseWriter, *http.Request)
		path string
	}{
		{"list", s.HandleList, "/api/audit"},
		{"export", s.HandleExport, "/api/audit/export"},
		{"cold", s.HandleColdSegment, "/api/audit/cold/seg"},
	}
	for _, c := range cases {
		rec := httptest.NewRecorder()
		c.h(rec, avReq(c.path))
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s：未授权应 403，got %d（%s）", c.name, rec.Code, rec.Body.String())
		}
	}
	// 未装配 ReadAllowed（nil）⇒ fail-closed（403，不是放行）。
	rec := httptest.NewRecorder()
	New(Deps{}).HandleList(rec, avReq("/api/audit"))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("ReadAllowed 未注入应 fail-closed 403，got %d", rec.Code)
	}
}

// TestHandleList_EmptyAndBadSince：未启用审计 ⇒ 200 空 events；since 非法 ⇒ 400。
func TestHandleList_EmptyAndBadSince(t *testing.T) {
	t.Parallel()
	s := New(Deps{ReadAllowed: avAllow})
	rec := httptest.NewRecorder()
	s.HandleList(rec, avReq("/api/audit"))
	if rec.Code != http.StatusOK {
		t.Fatalf("未启用审计应 200（不是 404），got %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), `"events":null`) {
		t.Fatalf("空事件必须序列化为 [] 而非 null：%s", rec.Body.String())
	}
	rec = httptest.NewRecorder()
	s.HandleList(rec, avReq("/api/audit?since=not-a-time"))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("since 非法应 400，got %d", rec.Code)
	}
}

// TestHandleList_NewestFirstTruncatedAndClamp：倒序、limit 截断置 truncated、>500 夹紧。
func TestHandleList_NewestFirstTruncatedAndClamp(t *testing.T) {
	t.Parallel()
	svc := newMemoryAuditSvc(t, 3, "login")
	s := New(Deps{ReadAllowed: avAllow, Service: func() *audit.Service { return svc }})

	rec := httptest.NewRecorder()
	s.HandleList(rec, avReq("/api/audit?limit=2"))
	if rec.Code != http.StatusOK {
		t.Fatalf("list 应 200，got %d", rec.Code)
	}
	var out Response
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("回包 JSON: %v", err)
	}
	if len(out.Events) != 2 || !out.Truncated {
		t.Fatalf("limit=2 且有 3 条 ⇒ 2 条 + truncated=true，got len=%d truncated=%v", len(out.Events), out.Truncated)
	}
	if !out.Events[0].TS.After(out.Events[1].TS) {
		t.Fatalf("列表必须按时间倒序（最新在前）")
	}
	if out.Total != 2 {
		t.Fatalf("Total 应为本次返回条数 2，got %d", out.Total)
	}

	// limit 超上限 ⇒ 夹紧到 500。
	big := newMemoryAuditSvc(t, maxAuditListLimit+2, "login")
	s2 := New(Deps{ReadAllowed: avAllow, Service: func() *audit.Service { return big }})
	rec = httptest.NewRecorder()
	s2.HandleList(rec, avReq("/api/audit?limit=99999"))
	var out2 Response
	_ = json.Unmarshal(rec.Body.Bytes(), &out2)
	if len(out2.Events) != maxAuditListLimit {
		t.Fatalf("limit 应夹紧到 %d，got %d", maxAuditListLimit, len(out2.Events))
	}
	if !out2.Truncated {
		t.Fatal("夹紧后仍有更多历史 ⇒ truncated 必须为 true")
	}
}

// TestHandleExport_AscendingAndInvalidTime：导出为**正序全量**；after_ts 非法 ⇒ 400。
func TestHandleExport_AscendingAndInvalidTime(t *testing.T) {
	t.Parallel()
	svc := newMemoryAuditSvc(t, 3, "login")
	s := New(Deps{ReadAllowed: avAllow, Service: func() *audit.Service { return svc }})
	rec := httptest.NewRecorder()
	s.HandleExport(rec, avReq("/api/audit/export"))
	if rec.Code != http.StatusOK {
		t.Fatalf("export 应 200，got %d", rec.Code)
	}
	var events []audit.AuditEvent
	if err := json.Unmarshal(rec.Body.Bytes(), &events); err != nil {
		t.Fatalf("导出应为 JSON 数组: %v（%s）", err, rec.Body.String())
	}
	if len(events) != 3 {
		t.Fatalf("导出应含全部 3 条，got %d", len(events))
	}
	for i := 1; i < len(events); i++ {
		if events[i].TS.Before(events[i-1].TS) {
			t.Fatalf("导出必须按时间**升序**：第 %d 条 %v < 第 %d 条 %v", i, events[i].TS, i-1, events[i-1].TS)
		}
	}
	rec = httptest.NewRecorder()
	s.HandleExport(rec, avReq("/api/audit/export?after_ts=nope"))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("after_ts 非法应 400，got %d", rec.Code)
	}
}

// failingListFS 让 ListDir 恒失败（模拟冷段存储不可用）；其余方法透传真 FS
// （嵌入空接口会 nil panic——WalkEntries 会先调 Stat）。
type failingListFS struct{ syncpkg.FS }

func (failingListFS) ListDir(context.Context, string) ([]syncpkg.Entry, error) {
	return nil, os.ErrPermission
}

// TestHandleList_ColdFailureMarksPartial：冷段读取失败 ⇒ **partial=true + 原因**（不得静默成「没有历史」）。
//
// 冷段只有在**热段 journal 已装配**（readFromJournal 路径）时才会被读；内存索引分支不碰冷段。
func TestHandleList_ColdFailureMarksPartial(t *testing.T) {
	t.Parallel()
	j, jerr := audit.NewFileJournal(audit.FileJournalConfig{
		Dir:        t.TempDir(),
		Layout:     audit.LayoutGlobal,
		GlobalName: "audit.log",
		SyncMode:   audit.SyncNone,
	})
	if jerr != nil {
		t.Fatalf("NewFileJournal: %v", jerr)
	}
	t.Cleanup(func() { _ = j.Close() })
	if aerr := j.Append(audit.Entry{Scope: "system", Seq: 1, Kind: audit.KindEvent,
		Action: "login", TS: time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)}); aerr != nil {
		t.Fatalf("Append: %v", aerr)
	}

	var warns []string
	s := New(Deps{
		ReadAllowed: avAllow,
		Journal:     func() *audit.FileJournal { return j },
		ColdFS:      func() syncpkg.FS { return failingListFS{syncpkg.NewLocalFS(t.TempDir(), nil)} },
		Warn:        func(msg string, err error) { warns = append(warns, msg) },
	})
	rec := httptest.NewRecorder()
	s.HandleList(rec, avReq("/api/audit"))
	if rec.Code != http.StatusOK {
		t.Fatalf("冷段失败不应中断读面（200 + partial），got %d（%s）", rec.Code, rec.Body.String())
	}
	var out Response
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("回包 JSON: %v", err)
	}
	if !out.Partial || len(out.PartialReasons) == 0 {
		t.Fatalf("冷段失败必须标 partial + 原因，got partial=%v reasons=%v", out.Partial, out.PartialReasons)
	}
	if len(out.Events) != 1 {
		t.Fatalf("热段那条仍应返回，got %d 条", len(out.Events))
	}
	if len(warns) == 0 {
		t.Fatal("读面降级必须留告警（warn）")
	}
	// 导出端点：用响应头标注不完整。
	expRec := httptest.NewRecorder()
	s.HandleExport(expRec, avReq("/api/audit/export"))
	if expRec.Code != http.StatusOK {
		t.Fatalf("export 应 200，got %d", expRec.Code)
	}
	if expRec.Header().Get("X-Audit-Partial") != "1" {
		t.Fatalf("导出不完整必须带 X-Audit-Partial: 1，headers=%v", expRec.Header())
	}
}

// writeColdSeg 在 dir 下写一个冷段（JSONL）并返回相对路径。
func writeColdSeg(t *testing.T, dir string, lines int) string {
	t.Helper()
	base := time.Date(2026, 10, 19, 0, 0, 0, 0, time.UTC)
	var b strings.Builder
	for i := range lines {
		e := audit.Entry{Scope: "system", Seq: uint64(i + 1), Kind: audit.KindEvent,
			Action: "act", TS: base.Add(time.Duration(i) * time.Hour)}
		line, _ := json.Marshal(e)
		b.Write(line)
		b.WriteString("\n")
	}
	rel := filepath.Join("audit-archive", "20261019", "audit.log.2")
	abs := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(abs), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(abs, []byte(b.String()), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	return filepath.ToSlash(rel)
}

// TestHandleColdSegment_WhitelistAndRange：白名单命中 + 区间读 + 404/400 拒绝。
func TestHandleColdSegment_WhitelistAndRange(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	rel := writeColdSeg(t, dir, 3)
	fsys := syncpkg.NewLocalFS(dir, nil)
	s := New(Deps{ReadAllowed: avAllow, ColdFS: func() syncpkg.FS { return fsys }})

	// 未启用归档（ColdFS=nil）⇒ 404。
	rec := httptest.NewRecorder()
	New(Deps{ReadAllowed: avAllow}).HandleColdSegment(rec, avReq("/api/audit/cold/seg?path=x"))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("未启用归档应 404，got %d", rec.Code)
	}

	// 路径不在白名单（目录穿越）⇒ 404（不区分「不存在」与「无权」）。
	rec = httptest.NewRecorder()
	s.HandleColdSegment(rec, avReq("/api/audit/cold/seg?path=../../etc/passwd"))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("白名单外路径应 404，got %d（%s）", rec.Code, rec.Body.String())
	}

	// 坏 offset ⇒ 400。
	rec = httptest.NewRecorder()
	s.HandleColdSegment(rec, avReq("/api/audit/cold/seg?path="+rel+"&offset=abc"))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("坏 offset 应 400，got %d", rec.Code)
	}

	// 合法区间：返回对应字节 + Content-Range + X-Audit-Segment-Size。
	rec = httptest.NewRecorder()
	s.HandleColdSegment(rec, avReq("/api/audit/cold/seg?path="+rel+"&offset=0&length=16"))
	if rec.Code != http.StatusOK {
		t.Fatalf("冷段区间读应 200，got %d（%s）", rec.Code, rec.Body.String())
	}
	if got := rec.Body.Len(); got != 16 {
		t.Fatalf("区间长度应为 16，got %d", got)
	}
	if cr := rec.Header().Get("Content-Range"); !strings.HasPrefix(cr, "bytes 0-15/") {
		t.Fatalf("Content-Range 不符：%q", cr)
	}
	if rec.Header().Get("X-Audit-Segment-Size") == "" {
		t.Fatal("应带 X-Audit-Segment-Size（客户端续读需要）")
	}

	// length=0（空区间）⇒ 200 空体且不设倒置的 Content-Range。
	rec = httptest.NewRecorder()
	s.HandleColdSegment(rec, avReq("/api/audit/cold/seg?path="+rel+"&length=0"))
	if rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("空区间应 200 空体，got %d len=%d", rec.Code, rec.Body.Len())
	}
	if rec.Header().Get("Content-Range") != "" {
		t.Fatalf("空区间不得设 Content-Range（会倒置），got %q", rec.Header().Get("Content-Range"))
	}
}

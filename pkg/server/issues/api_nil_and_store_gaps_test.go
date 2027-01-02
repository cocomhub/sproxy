// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package issues

// api_nil_and_store_gaps_test.go 补齐：
//   - **回归**：nil *API 的 Snapshot/audit 与全部 handler（此前 Snapshot 先解引用 a.mu 触发 panic，
//     外层 `a == nil` 检查永远到不了）；Routes 绑定 handler 在 nil API 下也应 503；
//   - handler 分支：resolve/reopen/detail 的缺参/不存在/成功 + 审计；scanner 未注入 501 / 注入成功 200；
//   - FileStore Load/Save：nil/空路径、不存在、空文件、坏 JSON、稳定排序、目录创建失败；
//   - Manager：statusForRetryable、backoffFor 上限、itemMatchesQuery 大小写；Load 失败记录 loadErr；
//     Save 失败不致命但记 loadErr；persistLocked Store=nil；ReportStorageIssue 落盘失败仍登记；
//   - runPendingVerify 校验/转发分支。

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestIssuesAPI_NilReceiverNoPanic(t *testing.T) {
	t.Parallel()
	var a *API
	a.audit(context.Background(), "act", "obj", "id", "error", "detail")
	if c, sc := a.Snapshot(); c != nil || sc != nil {
		t.Fatal("nil API Snapshot 应 (nil,nil)")
	}
	handlers := []struct {
		name, method, path string
		h                  http.HandlerFunc
	}{
		{"list", http.MethodGet, "/api/issues", a.handleList},
		{"stats", http.MethodGet, "/api/issues/stats", a.handleStats},
		{"detail", http.MethodGet, "/api/issues/detail?id=x", a.handleDetail},
		{"resolve", http.MethodPost, "/api/issues/resolve?id=x&note=n", a.handleResolve},
		{"reopen", http.MethodPost, "/api/issues/reopen?id=x", a.handleReopen},
		{"scan", http.MethodPost, "/api/issues/scan", a.handleScan},
	}
	for _, c := range handlers {
		rec := httptest.NewRecorder()
		c.h(rec, httptest.NewRequest(c.method, c.path, nil))
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("nil API %s 应 503 不 panic，got %d body=%s", c.name, rec.Code, rec.Body.String())
		}
	}
	// Routes 绑定的 handler 同样来自 nil API：逐个调用应 503。
	for _, rt := range a.Routes() {
		rec := httptest.NewRecorder()
		rt.H(rec, httptest.NewRequest(rt.Method, rt.Path, nil))
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("nil API route %s %s 应 503，got %d", rt.Method, rt.Path, rec.Code)
		}
	}
	// setter/mutator 对 nil 安全。
	a.SetCenter(nil)
	a.SetScanner(nil)
	a.SetAuditor(nil)
}

func TestIssuesAPI_HandlerBranches(t *testing.T) {
	t.Parallel()
	center := NewIssueCenter("")
	center.ReportStorageIssue("volA", string(KindBlobCleanupFailed), "c1/blob", "detail", true)
	id := center.Manager().List(ListFilter{})[0].ID
	api := NewIssuesAPI(center)
	var audits []string
	api.SetAuditor(func(_ context.Context, action, objectType, object, result, detail string) {
		audits = append(audits, action+"|"+object+"|"+result)
	})

	// detail：缺 id 400 / 不存在 404 / 命中 200。
	rec := httptest.NewRecorder()
	api.handleDetail(rec, httptest.NewRequest(http.MethodGet, "/api/issues/detail", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("detail 缺 id 应 400，got %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	api.handleDetail(rec, httptest.NewRequest(http.MethodGet, "/api/issues/detail?id=missing", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("detail 不存在应 404，got %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	api.handleDetail(rec, httptest.NewRequest(http.MethodGet, "/api/issues/detail?id="+id, nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), id) {
		t.Fatalf("detail 命中应 200，got %d body=%s", rec.Code, rec.Body.String())
	}

	// resolve：缺 id 400 / 缺 note 400 / 未知 id 404 + error 审计 / 成功 200 + success 审计。
	for _, c := range []struct {
		target string
		want   int
	}{
		{"/api/issues/resolve", http.StatusBadRequest},
		{"/api/issues/resolve?id=" + id, http.StatusBadRequest},
		{"/api/issues/resolve?id=missing&note=done", http.StatusNotFound},
	} {
		rec = httptest.NewRecorder()
		api.handleResolve(rec, httptest.NewRequest(http.MethodPost, c.target, nil))
		if rec.Code != c.want {
			t.Fatalf("resolve %s 应 %d，got %d", c.target, c.want, rec.Code)
		}
	}
	rec = httptest.NewRecorder()
	api.handleResolve(rec, httptest.NewRequest(http.MethodPost, "/api/issues/resolve?id="+id+"&note=done", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("resolve 成功应 200，got %d body=%s", rec.Code, rec.Body.String())
	}
	if len(audits) < 2 || !strings.Contains(strings.Join(audits, "\n"), "issue_resolve|missing|error") ||
		!strings.Contains(strings.Join(audits, "\n"), "issue_resolve|"+id+"|success") {
		t.Fatalf("resolve 审计不符: %v", audits)
	}

	// reopen：缺 id 400 / 未知 404 / 成功 200。
	rec = httptest.NewRecorder()
	api.handleReopen(rec, httptest.NewRequest(http.MethodPost, "/api/issues/reopen", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("reopen 缺 id 应 400，got %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	api.handleReopen(rec, httptest.NewRequest(http.MethodPost, "/api/issues/reopen?id=missing&force=true", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("reopen 未知应 404，got %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	api.handleReopen(rec, httptest.NewRequest(http.MethodPost, "/api/issues/reopen?id="+id+"&force=1", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("reopen 成功应 200，got %d body=%s", rec.Code, rec.Body.String())
	}

	// scan：未注入 scanner ⇒ 501；注入后 ⇒ 200 + audit。
	rec = httptest.NewRecorder()
	api.handleScan(rec, httptest.NewRequest(http.MethodPost, "/api/issues/scan", nil))
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("scanner 未注入应 501，got %d", rec.Code)
	}
	api.SetScanner(func(context.Context) ScanStats {
		return ScanStats{Volumes: 2, Skipped: 1, Nodes: 3, Reported: 1}
	})
	rec = httptest.NewRecorder()
	api.handleScan(rec, httptest.NewRequest(http.MethodPost, "/api/issues/scan", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"reported":1`) {
		t.Fatalf("scanner 注入后应 200，got %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestFileStoreLoadSaveBranches(t *testing.T) {
	t.Parallel()
	var nilStore *FileStore
	if items, err := nilStore.Load(); err != nil || items != nil {
		t.Fatalf("nil FileStore Load 应 (nil,nil): %v %v", items, err)
	}
	if err := nilStore.Save(nil); err != nil {
		t.Fatalf("nil FileStore Save 应 nil: %v", err)
	}
	if items, err := (&FileStore{}).Load(); err != nil || items != nil {
		t.Fatalf("空路径 Load 应 (nil,nil): %v %v", items, err)
	}
	if err := (&FileStore{}).Save([]Item{{ID: "x"}}); err != nil {
		t.Fatalf("空路径 Save 应 nil: %v", err)
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "issues.json")
	store := NewFileStore(path)
	if items, err := store.Load(); err != nil || items != nil {
		t.Fatalf("不存在文件 Load 应 (nil,nil): %v %v", items, err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if items, err := store.Load(); err != nil || items != nil {
		t.Fatalf("空文件 Load 应 (nil,nil): %v %v", items, err)
	}
	if err := os.WriteFile(path, []byte("{bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load(); err == nil || !strings.Contains(err.Error(), "解析") {
		t.Fatalf("坏 JSON 应报解析错误，got %v", err)
	}
	// Save 稳定排序并可 Load 回读。
	if err := store.Save([]Item{{ID: "b"}, {ID: "a"}}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	first, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if serr := store.Save([]Item{{ID: "a"}, {ID: "b"}}); serr != nil {
		t.Fatalf("Save 重排: %v", serr)
	}
	second, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, second) {
		t.Fatalf("Save 应按 ID 稳定排序（两次字节一致）:\n%s\n---\n%s", first, second)
	}
	items, err := store.Load()
	if err != nil || len(items) != 2 || items[0].ID != "a" || items[1].ID != "b" {
		t.Fatalf("Load 回读不符: %+v err=%v", items, err)
	}
	// 目录创建失败（父路径是普通文件）⇒ 报错。
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := NewFileStore(filepath.Join(blocker, "x.json")).Save([]Item{{ID: "a"}}); err == nil || !strings.Contains(err.Error(), "创建目录") {
		t.Fatalf("父路径为文件应报创建目录失败，got %v", err)
	}
}

type failingIssuesStore struct {
	loadErr error
	saveErr error
	saves   int
}

func (f *failingIssuesStore) Load() ([]Item, error) { return nil, f.loadErr }
func (f *failingIssuesStore) Save([]Item) error     { f.saves++; return f.saveErr }

func TestManagerDefaultsAndPersistenceFailures(t *testing.T) {
	t.Parallel()
	if statusForRetryable(true) != StatusOpen || statusForRetryable(false) != StatusNeedsHuman {
		t.Fatal("statusForRetryable 映射不符")
	}

	m := New(Options{RetryBackoff: time.Minute, MaxBackoff: 5 * time.Minute})
	if got := m.backoffFor(1); got != time.Minute {
		t.Fatalf("attempts=1 应 1m，got %v", got)
	}
	if got := m.backoffFor(2); got != 2*time.Minute {
		t.Fatalf("attempts=2 应 2m，got %v", got)
	}
	if got := m.backoffFor(10); got != 5*time.Minute {
		t.Fatalf("attempts=10 应封顶 5m，got %v", got)
	}

	it := &Item{ID: "id1", Volume: "volA", Path: "dir/x", Kind: KindBlobCleanupFailed, Status: StatusOpen, Detail: "DetailText", LastError: "ErrText"}
	for _, q := range []string{"", "  ", "ID1", "vola", "DIR/X", "blob_cleanup_failed", "open", "detailtext", "errtext"} {
		if !itemMatchesQuery(it, q) {
			t.Fatalf("itemMatchesQuery(%q) 应命中", q)
		}
	}
	if itemMatchesQuery(it, "nope") {
		t.Fatal("不相关查询不应命中")
	}

	// Load 失败 ⇒ loadErr 记录、不登记半截事项。
	loadFail := &failingIssuesStore{loadErr: errors.New("load boom")}
	mLoad := New(Options{Store: loadFail})
	if !errors.Is(mLoad.LoadError(), loadFail.loadErr) {
		t.Fatalf("Load 失败应记 loadErr，got %v", mLoad.LoadError())
	}

	// Save 失败 ⇒ 不致命（事项仍登记）但 loadErr 记录；ReportStorageIssue 同样可见。
	saveFail := &failingIssuesStore{saveErr: errors.New("save boom")}
	center := NewIssueCenter("")
	center.manager = New(Options{Store: saveFail})
	center.ReportStorageIssue("volA", string(KindBlobCleanupFailed), "c1/blob", "d", true)
	if saveFail.saves == 0 {
		t.Fatal("ReportStorageIssue 应触发落盘尝试")
	}
	if !errors.Is(center.Manager().LoadError(), saveFail.saveErr) {
		t.Fatalf("Save 失败应记 loadErr，got %v", center.Manager().LoadError())
	}
	if len(center.Manager().List(ListFilter{})) != 1 {
		t.Fatal("落盘失败不得丢弃内存事项")
	}
	// persistLocked 对 Store=nil 直接返回。
	(&Manager{items: map[string]*Item{}}).persistLocked()
}

func TestRunPendingVerify_ValidationAndForward(t *testing.T) {
	t.Parallel()
	if err := runPendingVerify(context.Background(), ExecutorDeps{}, Item{Path: "p"}); err == nil || !strings.Contains(err.Error(), "缺少卷名") {
		t.Fatalf("缺卷名应报错，got %v", err)
	}
	if err := runPendingVerify(context.Background(), ExecutorDeps{}, Item{Volume: "v"}); err == nil || !strings.Contains(err.Error(), "缺少卷内路径") {
		t.Fatalf("缺路径应报错，got %v", err)
	}
	if err := runPendingVerify(context.Background(), ExecutorDeps{}, Item{Volume: "v", Path: "p"}); err == nil || !strings.Contains(err.Error(), "未注入待复核重校验执行器") {
		t.Fatalf("未注入执行器应报错，got %v", err)
	}
	var gotVol, gotPath string
	err := runPendingVerify(context.Background(), ExecutorDeps{
		ReverifyPendingBlob: func(_ context.Context, vol, path string) error {
			gotVol, gotPath = vol, path
			return nil
		},
	}, Item{Volume: "v1", Path: "user/a.txt"})
	if err != nil || gotVol != "v1" || gotPath != "user/a.txt" {
		t.Fatalf("应转发 (volume,path): %q %q err=%v", gotVol, gotPath, err)
	}
	boom := errors.New("复核失败")
	if err := runPendingVerify(context.Background(), ExecutorDeps{
		ReverifyPendingBlob: func(context.Context, string, string) error { return boom },
	}, Item{Volume: "v1", Path: "p"}); !errors.Is(err, boom) {
		t.Fatalf("执行器错误应传播，got %v", err)
	}
}

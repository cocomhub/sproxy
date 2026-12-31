// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cloudtasks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/cloud"
	"github.com/cocomhub/sproxy/pkg/quota"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
)

// 本文件锁云任务 CRUD 编排入口（P1-c S2a）的**包内契约**：成功路径的响应字节与
// owner 透传、错误分支的状态码、审计动作/结果。跨层的完整行为仍由 pkg/server 的
// 既有 HTTP 测试驱动（路由 → cloudTaskHandler → Service）。

// stubTasks 是 Tasks 的可控替身：只实现本文件用到的判定所需字段，其余保持零值。
type stubTasks struct {
	allowPrivate bool
	maxBatch     int
	tasks        map[string]*cloud.CloudTask
	listResult   []*cloud.CloudTask
	listTotal    int
	submitResult *cloud.CloudTask
	submitErr    error
	// submitHook 按 URL 决定逐条结果（批量「部分失败」场景）；非 nil 时优先于 submitErr。
	submitHook  func(url string) (*cloud.CloudTask, error)
	cancelErr   error
	deleteErr   error
	resumeErr   error
	actionID    string
	actionValue string
	actionOwner string
	actionErr   error
	actionURL   string
	retrySel    cloud.RetrySelector
	retryIDs    []string
	retryErrs   map[string]error
	retryForce  bool

	// 入参取证
	listOwner       string
	listStatus      string
	snapshotID      string
	submittedURLs   []string
	submittedParams []cloud.TaskParams
	submittedOwners []string
	submittedSizes  []int64
	submittedCtx    []context.Context
	cancelID        string
	cancelOwner     string
	deleteID        string
	deleteOwner     string
	resumeID        string
	resumeForce     bool
	resumeOwner     string
}

func (s *stubTasks) AllowPrivate() bool { return s.allowPrivate }

func (s *stubTasks) MaxBatchURLs() int { return s.maxBatch }

func (s *stubTasks) SubmitAndStart(_, url, _ string, totalSize int64, syncCtx context.Context, owner string, params cloud.TaskParams) (*cloud.CloudTask, error) {
	s.submittedURLs = append(s.submittedURLs, url)
	s.submittedParams = append(s.submittedParams, params)
	s.submittedOwners = append(s.submittedOwners, owner)
	s.submittedSizes = append(s.submittedSizes, totalSize)
	s.submittedCtx = append(s.submittedCtx, syncCtx)
	if s.submitHook != nil {
		return s.submitHook(url)
	}
	if s.submitErr != nil {
		return nil, s.submitErr
	}
	return s.submitResult, nil
}

func (s *stubTasks) SnapshotTask(id, _ string) (*cloud.CloudTask, bool) {
	s.snapshotID = id
	t, ok := s.tasks[id]
	return t, ok
}

func (s *stubTasks) SnapshotTasks(_ []string, _ string) []*cloud.CloudTask { return nil }

func (s *stubTasks) ListTasks(status string, _, _ int, owner string) ([]*cloud.CloudTask, int) {
	s.listStatus = status
	s.listOwner = owner
	return s.listResult, s.listTotal
}

func (s *stubTasks) CancelTask(id, owner string) error {
	s.cancelID, s.cancelOwner = id, owner
	return s.cancelErr
}

func (s *stubTasks) DeleteTask(id, owner string) error {
	s.deleteID, s.deleteOwner = id, owner
	return s.deleteErr
}

func (s *stubTasks) ResumeTask(id string, force bool, owner string) error {
	s.resumeID, s.resumeForce, s.resumeOwner = id, force, owner
	return s.resumeErr
}

// ApplyTaskActionRequest 记录带参数的动作调用（retry_from_url 的 url）。
func (s *stubTasks) ApplyTaskActionRequest(id string, req cloud.TaskActionRequest, owner string) (*cloud.CloudTask, error) {
	s.actionID, s.actionValue, s.actionOwner = id, string(req.Action), owner
	s.actionURL = req.URL
	if s.actionErr != nil {
		return nil, s.actionErr
	}
	return &cloud.CloudTask{ID: id, Status: "pending"}, nil
}

// ApplyTaskAction 记录动作调用（细粒度人工处理）。
func (s *stubTasks) ApplyTaskAction(id string, action cloud.TaskAction, owner string) (*cloud.CloudTask, error) {
	s.actionID, s.actionValue, s.actionOwner = id, string(action), owner
	if s.actionErr != nil {
		return nil, s.actionErr
	}
	return &cloud.CloudTask{ID: id, Status: "pending"}, nil
}

// SelectRetryable 记录选择器并返回预设的可重试任务 ID（测试用）。
func (s *stubTasks) SelectRetryable(sel cloud.RetrySelector) []string {
	s.retrySel = sel
	return s.retryIDs
}

// RetryTasks 记录调用并返回预设结果（测试用）。
func (s *stubTasks) RetryTasks(sel cloud.RetrySelector, force bool) ([]string, map[string]error) {
	s.retrySel = sel
	s.retryForce = force
	return s.retryIDs, s.retryErrs
}

// auditCall 是一次审计调用取证。
type auditCall struct {
	action, objectType, object, result, detail string
}

// stubAudit 记录审计调用（Audit 的唯一用途是记录，故只存参数）。
type stubAudit struct {
	calls []auditCall
}

func (a *stubAudit) Record(_ context.Context, action, objectType, object, result, detail string) {
	a.calls = append(a.calls, auditCall{action: action, objectType: objectType, object: object, result: result, detail: detail})
}

// stubVolumes 是 Volumes 的可控替身：ACL 判定 + 转存目标 FS/卷/本地池/物理足迹。
// 零值即「无任何卷装配、ACL 全拒、非本地卷」，与既有用例的最小形态一致。
type stubVolumes struct {
	allowed map[string]bool // key = owner + "\x00" + volume

	// 转存目标（nil ⇒ TransferFS 报未装配）。
	fs     syncpkg.FS
	scheme string
	vol    volume.Volume
	local  bool
	pool   *quota.Pool

	// footprint 是卷自报物理足迹（key = volume+"\x00"+owner+"\x00"+userRel）。
	footprint map[string]int64
	// footprintHook 覆盖 footprint 查表（写前/写后需不同值时由用例按调用序号返回）。
	footprintHook func() (int64, bool)
}

func (v stubVolumes) Allowed(owner, volume string) bool {
	return v.allowed[owner+"\x00"+volume]
}

func (v stubVolumes) TransferFS(string, string) (syncpkg.FS, string, volume.Volume, bool) {
	if v.fs == nil {
		return nil, "", volume.Volume{}, false
	}
	return v.fs, v.scheme, v.vol, true
}

func (v stubVolumes) IsLocal(string, string) bool { return v.local }

func (v stubVolumes) LocalPool(string, string) *quota.Pool { return v.pool }

func (v stubVolumes) PhysFootprint(volume, owner, userRel string) (int64, bool) {
	if v.footprintHook != nil {
		return v.footprintHook()
	}
	n, ok := v.footprint[volume+"\x00"+owner+"\x00"+userRel]
	return n, ok
}

// decodeBody 解析响应 JSON（失败即 t.Fatalf，避免各用例重复样板）。
func decodeBody(t *testing.T, rec *httptest.ResponseRecorder, dst any) {
	t.Helper()
	if err := json.Unmarshal(rec.Body.Bytes(), dst); err != nil {
		t.Fatalf("响应不是合法 JSON（%v）：%s", err, rec.Body.String())
	}
}

// TestListTasks_PassesOwnerAndFillsTotal 锁列表语义：owner 透传给 Tasks、status 原样
// 下传、响应是 {tasks,total} 且 total 取自 Tasks（不受分页影响）。
func TestListTasks_PassesOwnerAndFillsTotal(t *testing.T) {
	t.Parallel()
	tasks := &stubTasks{
		listResult: []*cloud.CloudTask{{ID: "t1", Owner: "alice", Status: "completed"}},
		listTotal:  7,
	}
	svc := New(Deps{Tasks: tasks})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/cloud/tasks?status=completed&offset=2&limit=1", nil)

	svc.ListTasks(rec, req, "alice")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if tasks.listOwner != "alice" || tasks.listStatus != "completed" {
		t.Fatalf("列表入参 = (owner=%q, status=%q)，owner/status 必须原样透传", tasks.listOwner, tasks.listStatus)
	}
	var body struct {
		Tasks []cloud.CloudTask `json:"tasks"`
		Total int               `json:"total"`
	}
	decodeBody(t, rec, &body)
	if body.Total != 7 || len(body.Tasks) != 1 || body.Tasks[0].ID != "t1" {
		t.Fatalf("响应 = %+v，want tasks=[t1] total=7", body)
	}
}

// TestGetTask_NotFoundMaps404 锁「不可见/不存在统一 404」的既有语义（不泄漏存在性）。
func TestGetTask_NotFoundMaps404(t *testing.T) {
	t.Parallel()
	svc := New(Deps{Tasks: &stubTasks{}})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/cloud/tasks/missing", nil)
	req.SetPathValue("id", "missing")

	svc.GetTask(rec, req, "alice")

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
	var body map[string]string
	decodeBody(t, rec, &body)
	if body["error"] != cloud.ErrTaskNotFound.Error() {
		t.Fatalf("error = %q, want %q（判定走哨兵，文案可本地化）", body["error"], cloud.ErrTaskNotFound.Error())
	}
}

// TestCancelTask_NotFoundMaps404AndAuditsFailure 锁取消路径：错误文案含 not found ⇒ 404
// （其它 ⇒ 400），且失败分支必须留审计（action/object/result/detail 逐字）。
func TestCancelTask_NotFoundMaps404AndAuditsFailure(t *testing.T) {
	t.Parallel()
	audit := &stubAudit{}
	svc := New(Deps{Tasks: &stubTasks{cancelErr: fmt.Errorf("%w", cloud.ErrTaskNotFound)}, Audit: audit})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/cloud/tasks/t1/cancel", nil)
	req.SetPathValue("id", "t1")

	svc.CancelTask(rec, req, "alice")

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
	if len(audit.calls) != 1 {
		t.Fatalf("审计调用 %d 次，want 1", len(audit.calls))
	}
	got := audit.calls[0]
	want := auditCall{action: "cloud_cancel", objectType: "task", object: "t1", result: auditResultError, detail: cloud.ErrTaskNotFound.Error()}
	if got != want {
		t.Fatalf("审计 = %+v，want %+v", got, want)
	}
}

// TestCancelTask_SuccessAuditsWithoutDetail 锁成功分支：200 + status=cancelled，审计
// result=success 且 detail 为空（既有契约）。
func TestCancelTask_SuccessAuditsWithoutDetail(t *testing.T) {
	t.Parallel()
	audit := &stubAudit{}
	svc := New(Deps{Tasks: &stubTasks{}, Audit: audit})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/cloud/tasks/t1/cancel", nil)
	req.SetPathValue("id", "t1")

	svc.CancelTask(rec, req, "alice")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var body map[string]string
	decodeBody(t, rec, &body)
	if body["status"] != "cancelled" {
		t.Fatalf("status 字段 = %q, want cancelled", body["status"])
	}
	want := auditCall{action: "cloud_cancel", objectType: "task", object: "t1", result: auditResultSuccess}
	if len(audit.calls) != 1 || audit.calls[0] != want {
		t.Fatalf("审计 = %+v，want [%+v]", audit.calls, want)
	}
}

// TestDeleteTask_AnyErrorMaps404 锁删除路径的非直觉映射：任何错误都是 404（不是 400/500）。
func TestDeleteTask_AnyErrorMaps404(t *testing.T) {
	t.Parallel()
	svc := New(Deps{Tasks: &stubTasks{deleteErr: errors.New("internal io failure")}, Audit: &stubAudit{}})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodDelete, "/api/cloud/tasks/t9", nil)
	req.SetPathValue("id", "t9")

	svc.DeleteTask(rec, req, "alice")

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404（删除失败恒 404 是既有语义）", rec.Code)
	}
}

// TestCreateDownload_InvalidBodyMaps400 锁请求体错误分支（不再进入任何依赖调用）。
func TestCreateDownload_InvalidBodyMaps400(t *testing.T) {
	t.Parallel()
	tasks := &stubTasks{}
	svc := New(Deps{Tasks: tasks})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/cloud/download", strings.NewReader("{not json"))
	req.SetPathValue("id", "x")

	svc.CreateDownload(rec, req, "alice")

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
	var body map[string]string
	decodeBody(t, rec, &body)
	if body["error"] != msgInvalidRequestBody {
		t.Fatalf("error = %q, want %q", body["error"], msgInvalidRequestBody)
	}
}

// TestCreateDownload_TransferACLRejectedMaps403 锁转存目标卷 ACL 拒绝的 403 与文案
// （单条/批量/组三条入口共用同一文案，漂移即回归）。
func TestCreateDownload_TransferACLRejectedMaps403(t *testing.T) {
	t.Parallel()
	svc := New(Deps{Tasks: &stubTasks{}, Volumes: stubVolumes{allowed: map[string]bool{}}})
	rec := httptest.NewRecorder()
	body := `{"url":"https://example.com/file.zip","transfer":{"volume":"private-vault"}}`
	req := httptest.NewRequest(http.MethodPost, "/api/cloud/download", strings.NewReader(body))

	svc.CreateDownload(rec, req, "alice")

	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
	var resp map[string]string
	decodeBody(t, rec, &resp)
	want := `转存目标卷 "private-vault" 对当前用户不可用（ACL 拒绝）`
	if resp["error"] != want {
		t.Fatalf("error = %q, want %q", resp["error"], want)
	}
}

// TestCreateDownload_SuccessReturnsSnapshot 锁成功路径：URL/文件名规范化 + spx_target
// 叠加后提交任务，响应是任务快照（200）。
func TestCreateDownload_SuccessReturnsSnapshot(t *testing.T) {
	t.Parallel()
	tasks := &stubTasks{submitResult: &cloud.CloudTask{ID: "t1", Owner: "alice"}, tasks: map[string]*cloud.CloudTask{"t1": {ID: "t1", Owner: "alice", Status: "pending"}}}
	svc := New(Deps{Tasks: tasks})
	rec := httptest.NewRecorder()
	body := `{"url":"https://example.com/file.zip","target_file":"EXAMPLE-001A.mp4"}`
	req := httptest.NewRequest(http.MethodPost, "/api/cloud/download", strings.NewReader(body))

	svc.CreateDownload(rec, req, "alice")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200（body=%s）", rec.Code, rec.Body.String())
	}
	var task cloud.CloudTask
	decodeBody(t, rec, &task)
	if task.ID != "t1" {
		t.Fatalf("响应任务 = %+v，want 快照 t1", task)
	}
}

// TestWithShareTarget 验证 spx_target 参数叠加（已有 query 保留、同键覆盖）。
func TestWithShareTarget(t *testing.T) {
	t.Parallel()
	cases := []struct{ in, target, want string }{
		{"https://example.com/s/EXAMPLE-001", "EXAMPLE-001A.mp4", "spx_target=EXAMPLE-001A.mp4"},
		{"https://example.com/s/EXAMPLE-001?x=1", "b.mp4", "spx_target=b.mp4"},
		{"https://example.com/magnet:?xt=urn:btih:ab", "m.mp4", "spx_target=m.mp4"},
	}
	for _, c := range cases {
		got := withShareTarget(c.in, c.target)
		if !strings.Contains(got, c.want) {
			t.Fatalf("withShareTarget(%q, %q) = %q, want contains %q", c.in, c.target, got, c.want)
		}
		if !strings.HasPrefix(got, strings.SplitN(c.in, "?", 2)[0]) {
			t.Fatalf("withShareTarget 改变了 URL 路径: %q -> %q", c.in, got)
		}
	}
}

// 编译期断言：测试替身覆盖被依赖的接口（防接口加方法后替身静默失效）。
var (
	_ Tasks   = (*stubTasks)(nil)
	_ Audit   = (*stubAudit)(nil)
	_ Volumes = stubVolumes{}
)

// TestTaskNotFound_JudgedBySentinel_NotByText 钉住「404 判定走哨兵，不走文案」。
//
// 背景（2026-12-03）：`CancelTask`/`ResumeTask`/`CancelGroup` 等此前用
// `strings.Contains(err.Error(), "task not found")` 决定 404 —— 一旦文案变化（如本地化），
// 就静默退化成 400（本轮实测：把 `not found` 改成「未找到」后两个用例立刻红）。
// 现在判据是 `errors.Is(err, cloud.ErrTaskNotFound)`：**文案随便改，语义不变**。
func TestTaskNotFound_JudgedBySentinel_NotByText(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		err  error
		want int
	}{
		// 文案完全不含 "task not found"，但带哨兵 ⇒ 仍应 404。
		{name: "哨兵 + 中文文案", err: fmt.Errorf("%w：任务 %s 不存在", cloud.ErrTaskNotFound, "t1"), want: http.StatusNotFound},
		// 含旧文案但**没有哨兵** ⇒ 不得当 404（防止再次退化成文案匹配）。
		{name: "旧文案但无哨兵", err: errors.New("task not found"), want: http.StatusBadRequest},
	}
	for _, c := range cases {
		svc := New(Deps{Tasks: &stubTasks{cancelErr: c.err}, Audit: &stubAudit{}})
		req := httptest.NewRequest(http.MethodPost, "/api/cloud/tasks/t1/cancel", nil)
		req.SetPathValue("id", "t1")
		rec := httptest.NewRecorder()
		svc.CancelTask(rec, req, "")
		if rec.Code != c.want {
			t.Fatalf("%s: status = %d, want %d（body=%s）", c.name, rec.Code, c.want, rec.Body.String())
		}
	}
}

// TestCreateTaskEndpoints_RejectUnsafeFallbackURL 锁定 fallback_urls 必须与主 URL 走同一
// SSRF/格式校验（旧实现直接透传：主源失败轮换到私网地址即可绕过创建时的 ValidateURLHost）。
func TestCreateTaskEndpoints_RejectUnsafeFallbackURL(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		path string
		body string
	}{
		{
			"single",
			"/api/cloud/download",
			`{"url":"https://example.com/a.mp4","fallback_urls":["http://127.0.0.1/secret.mp4"]}`,
		},
		{
			"batch",
			"/api/cloud/download/batch",
			`{"urls":[{"url":"https://example.com/a.mp4"}],"fallback_urls":["file:///etc/passwd"]}`,
		},
	}
	for _, tc := range cases {
		tasks := &stubTasks{maxBatch: 10, submitResult: &cloud.CloudTask{ID: "t1", Status: "pending"},
			tasks: map[string]*cloud.CloudTask{"t1": {ID: "t1", Status: "pending"}}}
		svc := &Service{deps: Deps{Tasks: tasks, Audit: &stubAudit{}}}
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
		if tc.name == "single" {
			svc.CreateDownload(rec, req, "o")
		} else {
			svc.CreateBatchDownload(rec, req, "o")
		}
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: 非法 fallback URL 应 400, got %d body=%s", tc.name, rec.Code, rec.Body.String())
		}
		if len(tasks.submittedParams) != 0 {
			t.Fatalf("%s: 校验失败不得提交任务, got %d", tc.name, len(tasks.submittedParams))
		}
	}
}

// captureQuerierTasks 记录 ListTasks 构造的 TaskFilter（嵌入 stubTasks 复用接口实现）。
type captureQuerierTasks struct {
	*stubTasks
	got cloud.TaskFilter
}

func (c *captureQuerierTasks) QueryTasks(f cloud.TaskFilter, _ string) ([]*cloud.CloudTask, int) {
	c.got = f
	return nil, 0
}

func (c *captureQuerierTasks) VolumeCounts(cloud.TaskFilter, string) map[string]int { return nil }

// TestListTasks_NoSinceMeansZeroFilter 锁定 since 缺省不得构造成 1970 过滤时间：
// 旧实现 parseInt64Param("")=0 ⇒ time.Unix(0,0) 非零 ⇒ 会静默滤掉 UpdatedAt 为零值的
// 历史/合成任务（与「Since 非零时才过滤」契约不符）。
func TestListTasks_NoSinceMeansZeroFilter(t *testing.T) {
	t.Parallel()
	cases := []struct {
		query string
		zero  bool
		unix  int64
	}{
		{"", true, 0},
		{"status=completed", true, 0},
		{"since=100", false, 100},
	}
	for _, tc := range cases {
		ct := &captureQuerierTasks{stubTasks: &stubTasks{}}
		svc := &Service{deps: Deps{Tasks: ct, Audit: &stubAudit{}}}
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/cloud/tasks?"+tc.query, nil)
		svc.ListTasks(rec, req, "o")
		if rec.Code != http.StatusOK {
			t.Fatalf("query=%q status=%d", tc.query, rec.Code)
		}
		if ct.got.Since.IsZero() != tc.zero {
			t.Fatalf("query=%q Since.IsZero=%v, want %v (got %v)", tc.query, ct.got.Since.IsZero(), tc.zero, ct.got.Since)
		}
		if !tc.zero && ct.got.Since.Unix() != tc.unix {
			t.Fatalf("query=%q Since.Unix=%d, want %d", tc.query, ct.got.Since.Unix(), tc.unix)
		}
	}
}

// actionBodyEOFReader 首次给出完整 JSON，第二次读返回错误（模拟 bodyValidator EOF 哈希失败）。
type actionBodyEOFReader struct {
	data []byte
	off  int
}

func (r *actionBodyEOFReader) Read(p []byte) (int, error) {
	if r.off < len(r.data) {
		n := copy(p, r.data[r.off:])
		r.off += n
		return n, nil
	}
	return 0, errors.New("body checksum mismatch")
}
func (r *actionBodyEOFReader) Close() error { return nil }

// TestTaskActions_StrictRequestBody 锁定任务动作端点请求体严格解析：未知字段/尾部 JSON 不得
// 静默忽略（动作会改变执行路径/切源），且必须读至 EOF 触发 SproxySig bodyValidator 校验。
func TestTaskActions_StrictRequestBody(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		method string
		body   string
	}{
		{"single_unknown_field", http.MethodPost, `{"action":"rotate_source","bogus":1}`},
		{"single_trailing_json", http.MethodPost, `{"action":"rotate_source"}{"x":1}`},
		{"batch_unknown_field", http.MethodPost, `{"action":"rotate_source","ids":["t1"],"bogus":1}`},
		{"batch_trailing_json", http.MethodPost, `{"action":"rotate_source","ids":["t1"]}{"x":1}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tasks := &stubTasks{tasks: map[string]*cloud.CloudTask{"t1": {ID: "t1", Owner: "owner-1"}}}
			svc := New(Deps{Tasks: tasks, Audit: &stubAudit{}})
			req := httptest.NewRequest(tc.method, "/api/cloud/tasks/t1/actions", strings.NewReader(tc.body))
			req.SetPathValue("id", "t1")
			rec := httptest.NewRecorder()
			if strings.HasPrefix(tc.name, "batch_") {
				svc.ApplyTaskActionsBatch(rec, req, "owner-1")
			} else {
				svc.ApplyTaskAction(rec, req, "owner-1")
			}
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s: status=%d want 400 body=%s", tc.name, rec.Code, rec.Body.String())
			}
			if tasks.actionID != "" {
				t.Fatalf("%s: 非法请求不得执行动作（actionID=%q）", tc.name, tasks.actionID)
			}
		})
	}
	t.Run("body_validator_eof_error", func(t *testing.T) {
		tasks := &stubTasks{tasks: map[string]*cloud.CloudTask{"t1": {ID: "t1", Owner: "owner-1"}}}
		svc := New(Deps{Tasks: tasks, Audit: &stubAudit{}})
		req := httptest.NewRequest(http.MethodPost, "/api/cloud/tasks/t1/actions", nil)
		req.Body = &actionBodyEOFReader{data: []byte(`{"action":"rotate_source"}`)}
		req.SetPathValue("id", "t1")
		rec := httptest.NewRecorder()
		svc.ApplyTaskAction(rec, req, "owner-1")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("bodyValidator EOF error 应 400, got %d", rec.Code)
		}
	})
}

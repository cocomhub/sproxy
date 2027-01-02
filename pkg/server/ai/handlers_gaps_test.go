// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package ai

// handlers_gaps_test.go 补齐 AI 域 HTTP 面的成功面/权限/隐私/路由覆盖：
//   - insightEndpoint 成功路径（summarize/tag）、缓存命中与 mtime 失效、配额 429、LLM 502、
//     抽样错误映射、审计明细；
//   - 回归修复：缓存未注入（NewAIInsightWithGate）时 enabled 端点此前 `ins.Cache().Get` nil panic，
//     现跳过缓存继续返回 200；
//   - HandlePrivacy / HandlePrivacyPurge：未启用 400、Root 缺失 500、列出/清除 + 审计 + 幂等；
//   - HandleQuota 管理员跨 owner 查询/非管理员 403；aiIsAdmin 角色口径；
//   - Routes / Endpoints 路由表形状与 Mutating 标记。

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/accesskey"
	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/llmgate"
	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/server/router"
)

type aiGapAudit struct {
	action, objectType, object, result, detail string
}

type aiGapAuditLog struct {
	mu   sync.Mutex
	rows []aiGapAudit
}

func (l *aiGapAuditLog) record(_ context.Context, action, objectType, object, result, detail string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.rows = append(l.rows, aiGapAudit{action: action, objectType: objectType, object: object, result: result, detail: detail})
}

func (l *aiGapAuditLog) snapshot() []aiGapAudit {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]aiGapAudit, len(l.rows))
	copy(out, l.rows)
	return out
}

// aiGapNewLLM 启动本地假 LLM 服务（127.0.0.1），按请求体内容返回 content(body)。
func aiGapNewLLM(t *testing.T, content func(body string) string) (*llmgate.Client, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":` + strconv.Quote(content(string(body))) + `}}]}`))
	}))
	t.Cleanup(srv.Close)
	client := llmgate.New(llmgate.Config{
		Provider: "openai",
		BaseURL:  srv.URL,
		APIKey:   "test-key",
		Model:    "test-model",
		Timeout:  5 * time.Second,
	})
	return client, &calls
}

// TestAIHTTPHandlers_SuccessCacheQuotaAndErrors 使用真实 context 签名构造成功/失败/缓存/配额面。
func TestAIHTTPHandlers_SuccessCacheQuotaAndErrors(t *testing.T) {
	t.Parallel()
	client, calls := aiGapNewLLM(t, func(body string) string {
		if strings.Contains(body, "tag.txt") {
			return "aa, bb, aa"
		}
		return strings.Repeat("x", MaxSummaryRunes+10)
	})
	ins := NewAIInsightWithGate(client)
	ins.cache = NewInsightCache(t.TempDir(), slog.Default())

	var sampleMu sync.Mutex
	sampleText := "sample-text"
	sampleMtime := int64(100)
	var sampleErr error
	var sampleCalls int
	var lastOwner, lastRel, lastVol string
	auditLog := &aiGapAuditLog{}
	h := NewHTTPHandlers(HTTPDeps{
		Insight: func() *AIInsight { return ins },
		Sample: func(ctx context.Context, owner, rel, volumeHint string) (string, int64, error) {
			sampleMu.Lock()
			defer sampleMu.Unlock()
			sampleCalls++
			lastOwner, lastRel, lastVol = owner, rel, volumeHint
			return sampleText, sampleMtime, sampleErr
		},
		Audit: func(ctx context.Context, action, objectType, object, result, detail string) {
			auditLog.record(ctx, action, objectType, object, result, detail)
		},
	})
	// ① 成功：摘要截断到 MaxSummaryRunes + 审计 success。
	rec := httptest.NewRecorder()
	h.HandleSummarize(rec, aiReq(http.MethodPost, "/api/ai/summarize?filename=sum.txt", "ownerA"))
	if rec.Code != http.StatusOK {
		t.Fatalf("summarize 成功应 200，got %d body=%s", rec.Code, rec.Body.String())
	}
	var sumResp map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &sumResp); err != nil {
		t.Fatalf("summarize 响应非 JSON: %v", err)
	}
	if n := len([]rune(sumResp["summary"])); n != MaxSummaryRunes {
		t.Fatalf("摘要应截断到 %d runes，got %d", MaxSummaryRunes, n)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("首次应调用 LLM 1 次，got %d", got)
	}
	rows := auditLog.snapshot()
	if len(rows) != 1 || rows[0].action != ActionAISummarize || rows[0].result != auditResultSuccess || rows[0].object != "sum.txt" {
		t.Fatalf("summarize 审计不符: %+v", rows)
	}
	if lastOwner != "ownerA" || lastRel != "sum.txt" {
		t.Fatalf("sample 参数 owner/rel=%q/%q", lastOwner, lastRel)
	}

	// ② 缓存命中：mtime 未变 ⇒ 不再调用 LLM，sample 仍被调用。
	rec = httptest.NewRecorder()
	h.HandleSummarize(rec, aiReq(http.MethodPost, "/api/ai/summarize?filename=sum.txt", "ownerA"))
	if rec.Code != http.StatusOK || calls.Load() != 1 {
		t.Fatalf("缓存命中应 200 且不调 LLM: code=%d calls=%d", rec.Code, calls.Load())
	}
	if sampleCalls != 2 {
		t.Fatalf("sample 每次请求都应调用，got %d", sampleCalls)
	}
	// ③ mtime 变化 ⇒ 缓存失效重新调用 LLM。
	sampleMu.Lock()
	sampleMtime = 200
	sampleMu.Unlock()
	rec = httptest.NewRecorder()
	h.HandleSummarize(rec, aiReq(http.MethodPost, "/api/ai/summarize?filename=sum.txt", "ownerA"))
	if rec.Code != http.StatusOK || calls.Load() != 2 {
		t.Fatalf("mtime 变更应重调 LLM: code=%d calls=%d", rec.Code, calls.Load())
	}

	// ④ tag 成功 + volume 提示透传 + 标签规范化。
	rec = httptest.NewRecorder()
	h.HandleTag(rec, aiReq(http.MethodPost, "/api/ai/tag?filename=tag.txt&volume=vol1", "ownerA"))
	if rec.Code != http.StatusOK {
		t.Fatalf("tag 应 200，got %d body=%s", rec.Code, rec.Body.String())
	}
	var tagResp struct {
		Tags []string `json:"tags"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &tagResp); err != nil {
		t.Fatalf("tag 响应非 JSON: %v", err)
	}
	if len(tagResp.Tags) != 2 || tagResp.Tags[0] != "aa" || tagResp.Tags[1] != "bb" {
		t.Fatalf("标签规范化不符: %+v", tagResp.Tags)
	}
	if lastVol != "vol1" {
		t.Fatalf("volume 提示应透传，got %q", lastVol)
	}

	// ⑤ 抽样失败映射：非文本 400 / 不存在 404 / 其它 500；均不调用 LLM。
	beforeCalls := calls.Load()
	for _, c := range []struct {
		name string
		err  error
		want int
	}{
		{"not_text", ErrNotTextFile, http.StatusBadRequest},
		{"not_found", fs.ErrNotExist, http.StatusNotFound},
		{"io_error", errors.New("boom"), http.StatusInternalServerError},
	} {
		sampleMu.Lock()
		sampleErr = c.err
		sampleMu.Unlock()
		rec = httptest.NewRecorder()
		h.HandleSummarize(rec, aiReq(http.MethodPost, "/api/ai/summarize?filename=err.txt", "ownerA"))
		if rec.Code != c.want {
			t.Fatalf("%s: code=%d want %d", c.name, rec.Code, c.want)
		}
	}
	if calls.Load() != beforeCalls {
		t.Fatal("抽样失败不得调用 LLM")
	}
	sampleMu.Lock()
	sampleErr = nil
	sampleMu.Unlock()

	// ⑥ 配额超限：DailyCalls=1，第二次（不同文件绕过缓存）⇒ 429 + quota_exceeded 审计，不调 LLM。
	ins.SetQuota(NewAIQuota(config.AIQuotaConfig{
		Enabled: true,
		Default: config.AILimit{DailyCalls: 1},
	}, slog.Default()))
	rec = httptest.NewRecorder()
	h.HandleSummarize(rec, aiReq(http.MethodPost, "/api/ai/summarize?filename=quota1.txt", "ownerQ"))
	if rec.Code != http.StatusOK {
		t.Fatalf("配额内首次应 200，got %d", rec.Code)
	}
	afterQuota := calls.Load()
	rec = httptest.NewRecorder()
	h.HandleSummarize(rec, aiReq(http.MethodPost, "/api/ai/summarize?filename=quota2.txt", "ownerQ"))
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("超限应 429，got %d body=%s", rec.Code, rec.Body.String())
	}
	if calls.Load() != afterQuota {
		t.Fatal("超限不得调用 LLM")
	}
	foundQuotaAudit := false
	for _, row := range auditLog.snapshot() {
		if row.result == "quota_exceeded" && row.action == ActionAISummarize {
			foundQuotaAudit = true
		}
	}
	if !foundQuotaAudit {
		t.Fatalf("应记录 quota_exceeded 审计: %+v", auditLog.snapshot())
	}
}

// TestAIHTTPHandlers_LLMErrorAndNilCache 覆盖 LLM 502 与缓存未注入（回归：nil cache panic）。
func TestAIHTTPHandlers_LLMErrorAndNilCache(t *testing.T) {
	t.Parallel()
	// ① 502：假 LLM 返回 500。
	badSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(badSrv.Close)
	badGate := llmgate.New(llmgate.Config{Provider: "openai", BaseURL: badSrv.URL, APIKey: "k", Timeout: 5 * time.Second})
	auditLog := &aiGapAuditLog{}
	hBad := NewHTTPHandlers(HTTPDeps{
		Insight: func() *AIInsight { return NewAIInsightWithGate(badGate) },
		Sample: func(_ context.Context, _, _, _ string) (string, int64, error) {
			return "text", 1, nil
		},
		Audit: func(ctx context.Context, action, objectType, object, result, detail string) {
			auditLog.record(ctx, action, objectType, object, result, detail)
		},
	})
	rec := httptest.NewRecorder()
	hBad.HandleSummarize(rec, aiReq(http.MethodPost, "/api/ai/summarize?filename=a.txt", "ownerA"))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("LLM 失败应 502，got %d body=%s", rec.Code, rec.Body.String())
	}
	rows := auditLog.snapshot()
	if len(rows) != 1 || rows[0].result != auditResultError {
		t.Fatalf("LLM 失败应记 error 审计: %+v", rows)
	}

	// ② 回归：enabled 但缓存未注入（NewAIInsightWithGate）⇒ 不 panic，正常 200。
	goodClient, _ := aiGapNewLLM(t, func(string) string { return "summary-ok" })
	hNilCache := NewHTTPHandlers(HTTPDeps{
		Insight: func() *AIInsight { return NewAIInsightWithGate(goodClient) },
		Sample: func(_ context.Context, _, _, _ string) (string, int64, error) {
			return "text", 1, nil
		},
	})
	rec = httptest.NewRecorder()
	hNilCache.HandleSummarize(rec, aiReq(http.MethodPost, "/api/ai/summarize?filename=b.txt", "ownerA"))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "summary-ok") {
		t.Fatalf("缓存未注入应跳过缓存返回 200，got %d body=%s", rec.Code, rec.Body.String())
	}
	// 同请求第二次仍 200（不会因 Put nil cache panic）。
	rec = httptest.NewRecorder()
	hNilCache.HandleSummarize(rec, aiReq(http.MethodPost, "/api/ai/summarize?filename=b.txt", "ownerA"))
	if rec.Code != http.StatusOK {
		t.Fatalf("缓存未注入第二次也应 200，got %d", rec.Code)
	}
}

// TestAIHTTPHandlers_NilSampleDependency 未注入 Sample ⇒ 404（访问器回落 fs.ErrNotExist）。
func TestAIHTTPHandlers_NilSampleDependency(t *testing.T) {
	t.Parallel()
	client, _ := aiGapNewLLM(t, func(string) string { return "x" })
	h := NewHTTPHandlers(HTTPDeps{Insight: func() *AIInsight { return NewAIInsightWithGate(client) }})
	rec := httptest.NewRecorder()
	h.HandleSummarize(rec, aiReq(http.MethodPost, "/api/ai/summarize?filename=a.txt", "ownerA"))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("未注入 Sample 应 404，got %d", rec.Code)
	}
}

// TestAIHTTPHandlers_QuotaOwnerAccessAndAdmin 覆盖 HandleQuota 跨 owner 权限与 aiIsAdmin 角色口径。
func TestAIHTTPHandlers_QuotaOwnerAccessAndAdmin(t *testing.T) {
	t.Parallel()
	ins := NewAIInsightWithGate(nil)
	ins.SetQuota(NewAIQuota(config.AIQuotaConfig{Enabled: true, Default: config.AILimit{DailyCalls: 5}}, slog.Default()))
	h := NewHTTPHandlers(HTTPDeps{Insight: func() *AIInsight { return ins }})

	// 非管理员查他人 ⇒ 403。
	req := aiReq(http.MethodGet, "/api/ai/quota?owner=bob", "alice")
	rec := httptest.NewRecorder()
	h.HandleQuota(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("非管理员查他人应 403，got %d", rec.Code)
	}
	// 管理员查他人 ⇒ 200 且 owner 归一。
	req = aiReq(http.MethodGet, "/api/ai/quota?owner=bob", "alice")
	req = req.WithContext(authn.WithPrincipal(req.Context(), &authn.Principal{Role: string(accesskey.RoleAdmin)}))
	rec = httptest.NewRecorder()
	h.HandleQuota(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"owner":"bob"`) {
		t.Fatalf("管理员查他人应 200 bob，got %d body=%s", rec.Code, rec.Body.String())
	}
	// 查自己（未带 owner 参数）⇒ 200。
	rec = httptest.NewRecorder()
	h.HandleQuota(rec, aiReq(http.MethodGet, "/api/ai/quota", "alice"))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"owner":"alice"`) {
		t.Fatalf("查自己应 200 alice，got %d body=%s", rec.Code, rec.Body.String())
	}

	if aiIsAdmin(nil) {
		t.Fatal("nil Principal 不是 admin")
	}
	if aiIsAdmin(&authn.Principal{}) {
		t.Fatal("空角色按 user，不是 admin")
	}
	if !aiIsAdmin(&authn.Principal{Role: string(accesskey.RoleAdmin)}) {
		t.Fatal("RoleAdmin 应判定 admin")
	}
	if aiIsAdmin(&authn.Principal{Role: string(accesskey.RoleUser)}) {
		t.Fatal("RoleUser 不是 admin")
	}
}

// TestAIPrivacyHandlers_ListPurgeAndGuards 覆盖隐私端点的未启用/无根/成功列出与清除。
func TestAIPrivacyHandlers_ListPurgeAndGuards(t *testing.T) {
	t.Parallel()
	// 未启用（nil / Enabled=false）⇒ 400。
	for _, p := range []*AIPrivacy{nil, NewAIPrivacy(false, nil, nil)} {
		h := NewHTTPHandlers(HTTPDeps{Privacy: func() *AIPrivacy { return p }})
		for _, c := range []struct {
			method  string
			handler http.HandlerFunc
		}{
			{http.MethodGet, h.HandlePrivacy},
			{http.MethodPost, h.HandlePrivacyPurge},
		} {
			rec := httptest.NewRecorder()
			c.handler(rec, aiReq(c.method, "/api/ai/privacy", "alice"))
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s 未启用应 400，got %d", c.method, rec.Code)
			}
		}
	}
	// 启用但 Root 未装配 ⇒ 500。
	noRoot := NewAIPrivacy(true, nil, testAILogger())
	hNoRoot := NewHTTPHandlers(HTTPDeps{Privacy: func() *AIPrivacy { return noRoot }})
	for _, c := range []struct {
		method  string
		handler http.HandlerFunc
	}{
		{http.MethodGet, hNoRoot.HandlePrivacy},
		{http.MethodPost, hNoRoot.HandlePrivacyPurge},
	} {
		rec := httptest.NewRecorder()
		c.handler(rec, aiReq(c.method, "/api/ai/privacy", "alice"))
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("%s Root 缺失应 500，got %d", c.method, rec.Code)
		}
	}

	// 启用 + Root：alice 有 1 个产物，bob 无；列出/清除按 owner 隔离 + 审计 + 幂等。
	root := newEncryptedRoot(t)
	priv := NewAIPrivacy(true, root, testAILogger())
	if err := priv.StoreAI(root, "tags", "alice", "a.txt", []byte("x")); err != nil {
		t.Fatalf("StoreAI: %v", err)
	}
	auditLog := &aiGapAuditLog{}
	h := NewHTTPHandlers(HTTPDeps{
		Privacy: func() *AIPrivacy { return priv },
		Audit: func(ctx context.Context, action, objectType, object, result, detail string) {
			auditLog.record(ctx, action, objectType, object, result, detail)
		},
	})
	rec := httptest.NewRecorder()
	h.HandlePrivacy(rec, aiReq(http.MethodGet, "/api/ai/privacy", "alice"))
	if rec.Code != http.StatusOK {
		t.Fatalf("privacy 应 200，got %d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{`"enabled":true`, `"key_source":"volume-master-key"`, `"kind":"tags"`, `"rel":"a.txt"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("privacy 响应缺 %s: %s", want, body)
		}
	}
	// bob 看不到 alice 的产物。
	rec = httptest.NewRecorder()
	h.HandlePrivacy(rec, aiReq(http.MethodGet, "/api/ai/privacy", "bob"))
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "a.txt") {
		t.Fatalf("bob 不应看到 alice 产物: %d %s", rec.Code, rec.Body.String())
	}
	// alice 清除 ⇒ deleted=1 + 审计；再清 ⇒ deleted=0（幂等）。
	rec = httptest.NewRecorder()
	h.HandlePrivacyPurge(rec, aiReq(http.MethodPost, "/api/ai/privacy/purge", "alice"))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"deleted":1`) {
		t.Fatalf("purge 应 deleted=1，got %d body=%s", rec.Code, rec.Body.String())
	}
	rows := auditLog.snapshot()
	if len(rows) != 1 || rows[0].action != "ai.privacy_purge" || rows[0].result != auditResultSuccess || rows[0].detail != "deleted=1" {
		t.Fatalf("purge 审计不符: %+v", rows)
	}
	rec = httptest.NewRecorder()
	h.HandlePrivacyPurge(rec, aiReq(http.MethodPost, "/api/ai/privacy/purge", "alice"))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"deleted":0`) {
		t.Fatalf("重复 purge 应 deleted=0，got %d body=%s", rec.Code, rec.Body.String())
	}
}

// TestAIRoutesAndEndpoints_Shape 锁定路由表（方法/路径/分类/Mutating）与 Endpoints 绑定。
func TestAIRoutesAndEndpoints_Shape(t *testing.T) {
	t.Parallel()
	var calls []string
	mk := func(name string) http.HandlerFunc {
		return func(http.ResponseWriter, *http.Request) { calls = append(calls, name) }
	}
	eps := Endpoints{
		Summarize:    mk("summarize"),
		Tag:          mk("tag"),
		Quota:        mk("quota"),
		Privacy:      mk("privacy"),
		PrivacyPurge: mk("purge"),
	}
	routes := Routes(eps)
	if len(routes) != 5 {
		t.Fatalf("应声明 5 条路由，got %d", len(routes))
	}
	want := []router.Route[http.HandlerFunc]{
		{Method: "POST", Path: "/summarize", Server: router.ClassNone, Local: router.ClassTunnel},
		{Method: "POST", Path: "/tag", Server: router.ClassNone, Local: router.ClassTunnel},
		{Method: "GET", Path: "/quota", Server: router.ClassPublic, Local: router.ClassTunnel},
		{Method: "GET", Path: "/privacy", Server: router.ClassPublic, Local: router.ClassTunnel},
		{Method: "POST", Path: "/privacy/purge", Server: router.ClassPublic, Local: router.ClassTunnel, Mutating: true},
	}
	for i, w := range want {
		got := routes[i]
		if got.Method != w.Method || got.Path != w.Path || got.Server != w.Server || got.Local != w.Local || got.Mutating != w.Mutating {
			t.Fatalf("route[%d] 不符: got=%+v want=%+v", i, got, w)
		}
		if got.H == nil {
			t.Fatalf("route[%d] handler 不应为 nil", i)
		}
		got.H(httptest.NewRecorder(), httptest.NewRequest(got.Method, got.Path, nil))
	}
	if len(calls) != 5 {
		t.Fatalf("5 条路由 handler 均应被绑定，got %v", calls)
	}

	// Endpoints() 返回五个非 nil 处理器。
	h := NewHTTPHandlers(HTTPDeps{})
	all := h.Endpoints()
	if all.Summarize == nil || all.Tag == nil || all.Quota == nil || all.Privacy == nil || all.PrivacyPurge == nil {
		t.Fatalf("Endpoints() 应返回全部非 nil handler: %+v", all)
	}
}

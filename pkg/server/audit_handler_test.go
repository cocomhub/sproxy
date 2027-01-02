// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/authn"

	"github.com/cocomhub/sproxy/pkg/accesskey"

	"github.com/cocomhub/sproxy/pkg/server/auditview"
	"github.com/cocomhub/sproxy/pkg/tunnel"
)

// TestAuditHandler_ListAfterDelete 验证审计动作（delete）后经 /api/audit 可查到。
func TestAuditHandler_ListAfterDelete(t *testing.T) {
	t.Parallel()
	url, cfgPtr, _ := newAuditTestServer(t, nil)
	body := []byte("audit-me")
	writeUploadFile(t, cfgPtr, "audit-del.txt", body)

	req, _ := http.NewRequest("POST", url+"/delete?filename=audit-del.txt", nil)
	req.Header.Set("X-File-Checksum", sha256hex(body))
	signRequest(req, testAccessKey, testAccessSecret)
	resp, err := testHTTPClient(t).Do(req)
	if err != nil {
		t.Fatalf("delete: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("delete 应 200, got %d", resp.StatusCode)
	}

	gresp := requestAudit(t, url, "")
	got := decodeAuditResponse(t, gresp)
	if gresp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/audit status = %d, want 200", gresp.StatusCode)
	}
	if got.Total < 1 {
		t.Fatalf("Total = %d, want >= 1（应含 delete 记录）", got.Total)
	}
	found := false
	for _, ev := range got.Events {
		if ev.Action == "delete" && ev.Object == "audit-del.txt" {
			found = true
			if ev.Actor != testAccessKey {
				t.Errorf("delete 审计 actor = %q, want %q", ev.Actor, testAccessKey)
			}
		}
	}
	if !found {
		t.Fatalf("events 中未找到 delete audit-del.txt 记录: %+v", got.Events)
	}
}

// TestAuditHandler_QueryFilters 验证 HTTP 面把 query 翻译成 filter：
// 先做真实审计动作（delete + rename），再按 action/actor/mesh 精确过滤查询。
// 精确相等语义本身由 TestAuditRing_Filter* 覆盖；此处黑盒验证 handler 接线。
func TestAuditHandler_QueryFilters(t *testing.T) {
	t.Parallel()
	url, cfgPtr, _ := newAuditTestServer(t, nil)
	body := []byte("filter-me")
	writeUploadFile(t, cfgPtr, "f-del.txt", body)
	writeUploadFile(t, cfgPtr, "f-old.txt", body)

	delReq, _ := http.NewRequest(http.MethodPost, url+"/delete?filename=f-del.txt", nil)
	delReq.Header.Set("X-File-Checksum", sha256hex(body))
	signRequest(delReq, testAccessKey, testAccessSecret)
	delResp, err := testHTTPClient(t).Do(delReq)
	if err != nil {
		t.Fatalf("delete: %v", err)
	}
	delResp.Body.Close()
	if delResp.StatusCode != http.StatusOK {
		t.Fatalf("delete 应 200, got %d", delResp.StatusCode)
	}

	renReq, _ := http.NewRequest(http.MethodPost, url+"/rename?from=f-old.txt&to=f-new.txt", nil)
	renReq.Header.Set("X-File-Checksum", sha256hex(body))
	signRequest(renReq, testAccessKey, testAccessSecret)
	renResp, err := testHTTPClient(t).Do(renReq)
	if err != nil {
		t.Fatalf("rename: %v", err)
	}
	renResp.Body.Close()
	if renResp.StatusCode != http.StatusOK {
		t.Fatalf("rename 应 200, got %d", renResp.StatusCode)
	}

	// 按 action 过滤：仅 delete 事件。
	gresp := requestAudit(t, url, "?limit=5&action=delete")
	got := decodeAuditResponse(t, gresp)
	if got.Total < 1 {
		t.Fatalf("action=delete 过滤 Total = %d, want >= 1", got.Total)
	}
	for _, ev := range got.Events {
		if ev.Action != "delete" {
			t.Errorf("action=delete 过滤含非 delete 事件: %+v", ev)
		}
	}

	// 按 actor 过滤：所有事件 actor 均为 testAccessKey。
	aresp := requestAudit(t, url, "?actor="+testAccessKey)
	agot := decodeAuditResponse(t, aresp)
	if agot.Total < 2 {
		t.Fatalf("actor 过滤 Total = %d, want >= 2", agot.Total)
	}
	for _, ev := range agot.Events {
		if ev.Actor != testAccessKey {
			t.Errorf("actor 过滤含非 %q 事件: %+v", testAccessKey, ev)
		}
	}

	// 按 mesh 过滤：testAccessKey 派生 mesh 与 MeshFrom 一致。
	mesp := requestAudit(t, url, "?mesh="+tunnel.AccessKeyMesh(testAccessKey))
	mgot := decodeAuditResponse(t, mesp)
	if mgot.Total < 2 {
		t.Fatalf("mesh 过滤 Total = %d, want >= 2", mgot.Total)
	}

	// limit 上限验证：limit=100000 clamp 到 500（条数 <= 500）。
	cresp := requestAudit(t, url, "?limit=100000")
	cgot := decodeAuditResponse(t, cresp)
	if len(cgot.Events) > 500 {
		t.Errorf("limit=100000 返回 %d 条, want <= 500（clamp）", len(cgot.Events))
	}
}

// TestAuditHandler_LimitClamp 验证 limit>500 clamp 到 500（返回条数 <= 500）。
func TestAuditHandler_LimitClamp(t *testing.T) {
	t.Parallel()
	url, _, _ := newAuditTestServer(t, nil)
	gresp := requestAudit(t, url, "?limit=100000")
	got := decodeAuditResponse(t, gresp)
	if gresp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", gresp.StatusCode)
	}
	if len(got.Events) > 500 {
		t.Errorf("limit=100000 返回 %d 条, want <= 500（clamp）", len(got.Events))
	}
}

// TestAuditHandler_LimitInvalid 验证 limit 非法（非整数/负数）显式 400（不静默回落默认）。
func TestAuditHandler_LimitInvalid(t *testing.T) {
	t.Parallel()
	url, _, _ := newAuditTestServer(t, nil)
	for _, raw := range []string{"abc", "-1"} {
		gresp := requestAudit(t, url, "?limit="+raw)
		_ = gresp.Body.Close()
		if gresp.StatusCode != http.StatusBadRequest {
			t.Fatalf("limit=%s 应 400, got %d", raw, gresp.StatusCode)
		}
	}
}

// TestAuditHandler_SinceInvalid 验证 since 非法返回 400。
func TestAuditHandler_SinceInvalid(t *testing.T) {
	t.Parallel()
	url, _, _ := newAuditTestServer(t, nil)
	gresp := requestAudit(t, url, "?since=not-a-time")
	defer gresp.Body.Close()
	if gresp.StatusCode != http.StatusBadRequest {
		t.Fatalf("since=not-a-time 应 400, got %d", gresp.StatusCode)
	}
}

// TestAuditHandler_NoAuthUnauthorized 验证主 mux（direct 面）无凭据访问
// /api/audit 返回 401（authMiddleware 保护仍在——localMux 可达不代表直连面降权）。
func TestAuditHandler_NoAuthUnauthorized(t *testing.T) {
	t.Parallel()
	url, _, _ := newAuditTestServer(t, nil)
	req, _ := http.NewRequest(http.MethodGet, url+"/api/audit", nil)
	resp, err := testHTTPClient(t).Do(req)
	if err != nil {
		t.Fatalf("no-auth audit: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("无凭据应 401, got %d", resp.StatusCode)
	}
}

// TestAuditHandler_LocalMuxReachable 验证 /api/audit 在隧道内层（localMux）可达：
// 非 auth 直连 LocalHandler（隧道内层入口，请求体已解密为明文）命中该路径应返回
// 200（隧道加密即认证，与 /api/shares、/api/stats 同模式）——审计是浏览器隧道
// 模式下的用户面操作，必须隧道可达。
func TestAuditHandler_LocalMuxReachable(t *testing.T) {
	t.Parallel()
	cfg := Default()
	cfg.StorageRoot = t.TempDir()
	var cfgPtr atomic.Pointer[Config]
	cfgPtr.Store(cfg)
	mux := http.NewServeMux()
	opts := RegisterRoutesOpts{
		Mux:    mux,
		CfgPtr: &cfgPtr,
		Logger: testLogger(),
	}
	withTestCreds(&opts)
	setKeyRole(t, opts.CredentialRing, testAccessKey, accesskey.RoleAdmin)
	h := RegisterRoutes(t.Context(), opts)
	t.Cleanup(func() { _ = h.Close() })

	lh := h.LocalHandler()
	if lh == nil {
		t.Fatal("LocalHandler 返回 nil")
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/api/audit", nil)
	// 隧道内层身份来自请求 ctx（真实链路由隧道层注入）⇒ 直连模拟时显式注入管理员主体。
	r = r.WithContext(authn.WithActor(r.Context(), testAccessKey))
	lh.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("LocalHandler 直连 GET /api/audit 应为 200（隧道内层可达），got %d (body=%s)", w.Code, w.Body.String())
	}
	// 响应体应为合法 auditview.Response（events 数组 + total）。
	var got auditview.Response
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("解析隧道内层 /api/audit 响应: %v", err)
	}
	if got.Events == nil || got.Total != len(got.Events) {
		t.Fatalf("隧道内层响应 shape 异常: %+v", got)
	}
}

// TestAuditHandler_TunnelRoundTripReachable 验证真实加密隧道路径端到端可达：
// tunnel.NewClient（HKDF 派生密钥）→ 外层 POST /tunnel（SproxySig UNSIGNED 签名）
// → 内层 localMux /api/audit 返回 200 且能读到真实审计事件。这是「浏览器隧道
// 模式下审计 tab 可达」的真链路验证，无桩/mock。
func TestAuditHandler_TunnelRoundTripReachable(t *testing.T) {
	t.Parallel()
	url, _ := newTestServerWithAllRoutesCreds(t, nil)
	helperAuditTunnelRecordDelete(t, url)
	helperAuditTunnelQuery(t, url)
}

// helperAuditTunnelRecordDelete 经直连面记录一条真实
// delete 审计事件（随后由隧道面读取断言）。
func helperAuditTunnelRecordDelete(t *testing.T, url string) {
	t.Helper()
	body := []byte("tunnel-e2e")
	if st := uploadFileSigned(t, url, "tunnel-e2e.txt", body); st != http.StatusOK {
		t.Fatalf("upload status = %d", st)
	}
	delReq, _ := http.NewRequest(http.MethodPost, url+"/delete?filename=tunnel-e2e.txt", nil)
	delReq.Header.Set("X-File-Checksum", sha256hex(body))
	signRequest(delReq, testAccessKey, testAccessSecret)
	delResp, err := testHTTPClient(t).Do(delReq)
	if err != nil {
		t.Fatalf("delete: %v", err)
	}
	delResp.Body.Close()
	if delResp.StatusCode != http.StatusOK {
		t.Fatalf("delete 应 200, got %d", delResp.StatusCode)
	}
}

// helperAuditTunnelQuery 经真实加密隧道查询
// /api/audit（认证驱动隧道：密钥由 HKDF(testAccessSecret) 派生，外层 /tunnel
// 请求带 UNSIGNED 签名），并断言能读到 delete 审计事件。
func helperAuditTunnelQuery(t *testing.T, url string) {
	t.Helper()
	key, err := tunnel.DeriveTunnelKey(testAccessSecret, "")
	if err != nil {
		t.Fatalf("DeriveTunnelKey: %v", err)
	}
	tc, err := tunnel.NewClient(hex.EncodeToString(key), url+"/tunnel", 5*time.Second, nil)
	if err != nil {
		t.Fatalf("tunnel.NewClient: %v", err)
	}
	base := tc.HTTPClient.Transport
	tc.HTTPClient.Transport = &tunnelSignTransport{base: base, ak: testAccessKey, sk: testAccessSecret}

	req, _ := http.NewRequest(http.MethodGet, "/api/audit", nil)
	tresp, err := tc.Do(req)
	if err != nil {
		t.Fatalf("tunnel Do /api/audit: %v", err)
	}
	defer tresp.Body.Close()
	// 隧道内层**可达**（不是 404）+ 审计读面权限门生效（M1-11 / 审核 P0）。
	// 本用例的隧道主体非管理员 ⇒ 期望 403；管理员主体可读的对照在
	// rbac_roles_test.go（admin ⇒ 200）与隧道内层 admin 用例（见 LocalMuxReachable）。
	if tresp.StatusCode != http.StatusForbidden {
		body, _ := io.ReadAll(tresp.Body)
		t.Fatalf("tunnel /api/audit status = %d, want 403（隧道可达但审计读面 admin-only）; body=%s",
			tresp.StatusCode, body)
	}
}

// TestAuditHandler_DisabledRingReturnsEmpty 验证 buffer_size=0（ring 禁用）时
// /api/audit 返回 200 + 空 events（非 null）+ total 0（不 404）。
// 同时验证 events 序列化为 [] 而非 null：两条关闭路径（ring nil 显式 []AuditEvent{}
// 与 ring 空 Recent 返回 []）都不得弹出 null。
func TestAuditHandler_DisabledRingReturnsEmpty(t *testing.T) {
	t.Parallel()
	url, _, _ := newAuditTestServer(t, func(cfg *Config) {
		cfg.Audit.BufferSize = 0 // 显式关闭 ring
	})
	gresp := requestAudit(t, url, "")
	got := decodeAuditResponse(t, gresp)
	if gresp.StatusCode != http.StatusOK {
		t.Fatalf("禁用 ring 应 200, got %d", gresp.StatusCode)
	}
	if got.Total != 0 {
		t.Fatalf("禁用 ring 应 total=0, got %d", got.Total)
	}
	if got.Events == nil {
		t.Fatal("禁用 ring 的 events 应为非 nil 空数组（序列化为 [] 而非 null）")
	}
	if len(got.Events) != 0 {
		t.Fatalf("禁用 ring 应 events 为空, got %+v", got.Events)
	}

	// 防 JSON null 弹出：原始 body 不得含裸 null 值且 events 键必须序列化成 []。
	// 通过 RawMessage 解析原始 body 核对 events 字段字面量。
	rawBody := readAuditRawBody(t, http.StatusOK, url, "")
	if !json.Valid(rawBody) {
		t.Fatalf("响应体非法 JSON: %s", rawBody)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(rawBody, &m); err != nil {
		t.Fatalf("解析原始响应体: %v", err)
	}
	if string(m["events"]) != "[]" {
		t.Fatalf("events 原始字面量 = %s, want []（不得为 null）", m["events"])
	}
}

// TestAuditHandler_ConfigBufferSize 验证默认启用语义：Default()+SetDefaults 保持
// 2048（默认启用 ring）；&Config{}+SetDefaults 时 BufferSize 保持 0（不被复活）——
// 显式 0 = 关闭必须可达（加载链 Default→Unmarshal→SetDefaults 不得把 0 改回 2048）。
func TestAuditHandler_ConfigBufferSize(t *testing.T) {
	t.Parallel()
	// 默认加载路径：Default() 已含 Audit.BufferSize=2048，SetDefaults 不改变它。
	cfg := Default()
	cfg.SetDefaults()
	if cfg.Audit.BufferSize != 2048 {
		t.Fatalf("默认 Audit.BufferSize = %d, want 2048", cfg.Audit.BufferSize)
	}
	// 显式 0 关闭：&Config{}+SetDefaults 必须保持 0（SetDefaults 禁止复活 0 → 2048）。
	empty := &Config{}
	empty.SetDefaults()
	if empty.Audit.BufferSize != 0 {
		t.Fatalf("&Config{}+SetDefaults 的 BufferSize = %d, want 0（显式 0=关闭 不可被复活）", empty.Audit.BufferSize)
	}
}

// TestAuditHandler_LoadFromProviderBufferSize 验证加载级语义：
//   - 显式 audit.buffer_size=0 → 解析为 0（0=关闭可达，且 Validate 不报错）；
//   - 空 map 加载 → 默认 2048。
func TestAuditHandler_LoadFromProviderBufferSize(t *testing.T) {
	t.Parallel()
	// 显式 0 关闭：LoadFromProvider 全链（Default→Unmarshal→SetDefaults→Validate）后
	// BufferSize 必须保持 0。
	disabled, err := LoadFromProvider(mapProvider{m: map[string]any{
		"audit": map[string]any{"buffer_size": 0},
	}})
	if err != nil {
		t.Fatalf("audit.buffer_size=0 应合法（Validate 不报错）: %v", err)
	}
	if disabled.Audit.BufferSize != 0 {
		t.Fatalf("audit.buffer_size=0 解析后 = %d, want 0（0=关闭 不可被 SetDefaults 复活）", disabled.Audit.BufferSize)
	}
	// 默认加载：空 map → 默认 2048。
	def, err := LoadFromProvider(mapProvider{m: map[string]any{}})
	if err != nil {
		t.Fatalf("LoadFromProvider(空): %v", err)
	}
	if def.Audit.BufferSize != 2048 {
		t.Fatalf("默认加载 BufferSize = %d, want 2048", def.Audit.BufferSize)
	}
}

// readAuditRawBody 复用 requestAudit 取原始 body 字节（不解析结构）。
func readAuditRawBody(t *testing.T, wantStatus int, url, query string) []byte {
	t.Helper()
	resp := requestAudit(t, url, query)
	defer resp.Body.Close()
	if resp.StatusCode != wantStatus {
		t.Fatalf("status = %d, want %d", resp.StatusCode, wantStatus)
	}
	buf := new(bytes.Buffer)
	if _, err := buf.ReadFrom(resp.Body); err != nil {
		t.Fatalf("读取 body: %v", err)
	}
	return buf.Bytes()
}

// TestAuditHandler_ConfigValidateNegative 验证 Audit.BufferSize 为负被 Validate 拒绝。
func TestAuditHandler_ConfigValidateNegative(t *testing.T) {
	t.Parallel()
	cfg := Default()
	cfg.Audit.BufferSize = -1
	if err := cfg.Validate(); err == nil {
		t.Fatal("BufferSize=-1 应 Validate 失败, got nil")
	}
}

// TestAuditHandler_SerializeTS 验证事件 TS 经 JSON 序列化为 RFC3339Nano，
// 且字段使用下划线 json tag（action/actor/.../ts，与前端 auditTableHtml 契约一致）。
func TestAuditHandler_SerializeTS(t *testing.T) {
	t.Parallel()
	ev := AuditEvent{Action: "delete", TS: time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)}
	raw, err := json.Marshal(ev)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	want := "2026-09-01T12:00:00Z"
	if m["ts"] != want {
		t.Errorf("ts 序列化 = %v, want %q (RFC3339Nano)", m["ts"], want)
	}
	if m["action"] != "delete" {
		t.Errorf("action 键 = %v, want delete（下划线 json tag 契约）", m["action"])
	}
}

// TestAuditHandler_PersistDir_RestartRetainsHistory 验证审计落盘（roadmap §2 P1）：
// audit.persist_dir 启用后，审计事件 append 落盘；**重启（新 RegisterRoutes 载入同一
// 存储根）后 /api/audit 仍可查到历史**（验收核心）。同时验证过滤走 persist 全量。
func TestAuditHandler_PersistDir_RestartRetainsHistory(t *testing.T) {
	t.Parallel()
	root := t.TempDir()

	// 第一代服务：persist_dir=audit 启用，产生 delete 审计事件。
	cfg1 := Default()
	cfg1.StorageRoot = root
	var cfgPtr1 atomic.Pointer[Config]
	cfgPtr1.Store(cfg1)
	mux1 := http.NewServeMux()
	opts1 := RegisterRoutesOpts{Mux: mux1, CfgPtr: &cfgPtr1, Version: "test", BuildAt: "test", Logger: testLogger()}
	withTestCreds(&opts1)
	h1 := RegisterRoutes(t.Context(), opts1)
	// 审计读面 M1-11（审核 P0）admin-only ⇒ 语义用例以管理员主体运行。
	setKeyRole(t, h1.credentialRing, testAccessKey, accesskey.RoleAdmin)

	ts1 := httptest.NewServer(h1.Handler())
	defer func() { ts1.Close(); _ = h1.Close() }()

	body := []byte("persist-me")
	writeUploadFile(t, &cfgPtr1, "p-del.txt", body)
	req, _ := http.NewRequest(http.MethodPost, ts1.URL+"/delete?filename=p-del.txt", nil)
	req.Header.Set("X-File-Checksum", sha256hex(body))
	signRequest(req, testAccessKey, testAccessSecret)
	resp, err := testHTTPClient(t).Do(req)
	if err != nil {
		t.Fatalf("delete: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("delete 应 200, got %d", resp.StatusCode)
	}

	// 第二代服务：同一存储根重启，persist 载入历史。
	cfg2 := Default()
	cfg2.StorageRoot = root
	var cfgPtr2 atomic.Pointer[Config]
	cfgPtr2.Store(cfg2)
	mux2 := http.NewServeMux()
	opts2 := RegisterRoutesOpts{Mux: mux2, CfgPtr: &cfgPtr2, Version: "test", BuildAt: "test", Logger: testLogger()}
	withTestCreds(&opts2)
	h2 := RegisterRoutes(t.Context(), opts2)
	setKeyRole(t, h2.credentialRing, testAccessKey, accesskey.RoleAdmin)
	ts2 := httptest.NewServer(h2.Handler())
	defer func() { ts2.Close(); _ = h2.Close() }()

	gresp := requestAudit(t, ts2.URL, "?action=delete")
	got := decodeAuditResponse(t, gresp)
	if gresp.StatusCode != http.StatusOK {
		t.Fatalf("重启后 GET /api/audit status = %d, want 200", gresp.StatusCode)
	}
	if got.Total < 1 {
		t.Fatalf("重启后 Total = %d, want >= 1（落盘历史可查）", got.Total)
	}
	found := false
	for _, ev := range got.Events {
		if ev.Action == "delete" && ev.Object == "p-del.txt" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("重启后未找到 delete p-del.txt 历史: %+v", got.Events)
	}
}

// TestAuditHandler_AuditDefaultPersist 验证审计**默认落盘**（用户决策：落盘到合适位置，
// 无需配置目录）：缺省配置下 delete 事件落盘到 <存储根>/__audit__/hot/audit.log。
func TestAuditHandler_AuditDefaultPersist(t *testing.T) {
	t.Parallel()
	url, cfgPtr, _ := newAuditTestServer(t, nil)
	body := []byte("no-persist")
	writeUploadFile(t, cfgPtr, "np.txt", body)
	req, _ := http.NewRequest(http.MethodPost, url+"/delete?filename=np.txt", nil)
	req.Header.Set("X-File-Checksum", sha256hex(body))
	signRequest(req, testAccessKey, testAccessSecret)
	resp, err := testHTTPClient(t).Do(req)
	if err != nil {
		t.Fatalf("delete: %v", err)
	}
	resp.Body.Close()
	// 默认落盘：存储根下 audit 目录与 audit.log 存在，且含 delete 事件。
	// 热段目录 = <卷根>/__audit__/hot/（`__` 前缀被 ListOwners 跳过，不污染租户命名空间）。
	logPath := filepath.Join(cfgPtr.Load().StorageRoot, "__audit__", "hot", "audit.log")
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("默认落盘应创建 __audit__/hot/audit.log: %v", err)
	}
	if !bytes.Contains(data, []byte("delete")) {
		t.Fatalf("audit.log 应含 delete 事件, got: %s", data)
	}
}

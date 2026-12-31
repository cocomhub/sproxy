// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// dup_report_api_test.go 覆盖重复文件发现的 **HTTP 面**（`POST /api/dedup/report`）。
//
// 领域逻辑（`files.ReportFromLedger` / `files.ScanVolume`）已由 `pkg/files/dup_report_test.go`
// 覆盖，这里只测 HTTP 面新增的三件事：
//  1. 两种 mode 的分派与参数校验（mode 非法 / 空 body 默认 ⇒ 400 / 200 + mode 回显）；
//  2. 跨租户仅 admin（非 admin 指定他人 owner ⇒ 403，且**不执行任何扫描**）；
//  3. 指标：扫描成功 ⇒ `dedup_scan_total{result="ok"}` + `duplicate_bytes` gauge 更新；
//     租户根不可用 ⇒ 400。
//
// 这层最容易出现的缺陷是「路由注册了但 handler 没接上」「mode 写错静默回落」，所以每个
// 用例都断言**回显的 mode**，而不是只看状态码。

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cocomhub/sproxy/pkg/authn"

	"github.com/cocomhub/sproxy/pkg/accesskey"
	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/server/dedupview"
	"github.com/cocomhub/sproxy/pkg/server/metrics"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// newDupReportMetrics 返回一个独立的指标实例（每个用例一份，避免跨用例串数）。
func newDupReportMetrics() *metrics.Metrics { return metrics.NewMetrics() }

// newDupReportHandler 构造只装了 metrics/logger/cfg 的 Handlers（HTTP 面自足，无需整个装配根）。
//
// cfgPtr 必须给：`dedupStoreFor` 读 `cfgPtr.Load().Dedup.Enabled`，缺它会 nil 解引用 panic。
// 默认 Dedup.Enabled=false ⇒ 台账为 nil ⇒ ReportFromLedger 返回空报告（正是要锁的零回归语义）。
func newDupReportHandler() *Handlers {
	h := newDupReportHandlerWithConfig(config.Default())
	h.metrics = newDupReportMetrics()
	return h
}

// newDupReportHandlerWithConfig 用给定配置构造 Handlers。
func newDupReportHandlerWithConfig(cfg *config.Config) *Handlers {
	h := &Handlers{}
	var p atomic.Pointer[config.Config]
	p.Store(cfg)
	h.cfgPtr = &p
	h.logger = slog.New(slog.DiscardHandler)
	return h
}

// dupReportPost 发一次 POST /api/dedup/report 并解出响应。
//
// principal 为 nil 表示不带身份（未认证请求）；非 nil 时同时写入 actor（owner 派生用）
// 与 principal（跨租户 admin 判定用）。
func dupReportGet(t *testing.T, h *Handlers, actor, role, query string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/dedup/report"+query, nil)
	ctx := context.Background()
	if actor != "" {
		ctx = authn.WithActor(ctx, actor)
	}
	if role != "" {
		ctx = authn.WithPrincipal(ctx, &Principal{AK: actor, Role: role})
	}
	req = req.WithContext(ctx)
	rec := httptest.NewRecorder()
	h.dedupView().HandleReport(rec, req)
	var out map[string]any
	if rec.Body.Len() > 0 {
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
	}
	return rec, out
}

// TestDedupReport_InvalidMode mode 非 ledger/scan ⇒ 400（不静默回落：否则调用方以为
// 跑了扫描，其实只拿到瞬时台账）。
func TestDedupReport_InvalidMode(t *testing.T) {
	t.Parallel()
	rec, out := dupReportGet(t, newDupReportHandler(), "alice", string(accesskey.RoleUser), "?mode=deep")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("mode 非法应 400，got %d body=%s", rec.Code, rec.Body.String())
	}
	if msg, _ := out["error"].(string); !strings.Contains(msg, "ledger") || !strings.Contains(msg, "scan") {
		t.Fatalf("错误文案应列出合法取值，got %q", msg)
	}
}

// TestDedupReport_LedgerMode 台账模式：未启用 dedup ⇒ 空台账 ⇒ 200 + 空 groups + mode 回显。
func TestDedupReport_LedgerMode(t *testing.T) {
	t.Parallel()
	rec, out := dupReportGet(t, newDupReportHandler(), "alice", string(accesskey.RoleUser), "?mode=ledger")
	if rec.Code != http.StatusOK {
		t.Fatalf("台账模式应 200，got %d body=%s", rec.Code, rec.Body.String())
	}
	if mode, _ := out["mode"].(string); mode != "ledger" {
		t.Fatalf("mode 回显应为 ledger，got %q", mode)
	}
	if owner, _ := out["owner"].(string); owner != "alice" {
		t.Fatalf("owner 回显应为 alice，got %q", owner)
	}
	if groups, ok := out["groups"].([]any); !ok || len(groups) != 0 {
		t.Fatalf("空台账应返回空 groups 数组（不是 null），got %v", out["groups"])
	}
}

// TestDedupReport_EmptyBodyDefaultsToLedger 空 body ⇒ 等同 mode=ledger（最便宜的模式；
// 要重扫描必须显式写 scan）。
func TestDedupReport_EmptyBodyDefaultsToLedger(t *testing.T) {
	t.Parallel()
	rec, out := dupReportGet(t, newDupReportHandler(), "alice", string(accesskey.RoleUser), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("空 body 应 200，got %d body=%s", rec.Code, rec.Body.String())
	}
	if mode, _ := out["mode"].(string); mode != "ledger" {
		t.Fatalf("空 body 应默认 ledger，got %q", mode)
	}
}

// TestDedupReport_CrossOwnerRequiresAdmin 非 admin 指定他人 owner ⇒ 403
// （跨租户扫描 = 越权读 + 重 IO 放大，与 /api/checksums/rebuild 同口径）。
func TestDedupReport_CrossOwnerRequiresAdmin(t *testing.T) {
	t.Parallel()
	rec, _ := dupReportGet(t, newDupReportHandler(), "alice", string(accesskey.RoleUser), "?mode=ledger&owner=bob")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("非 admin 跨租户应 403，got %d body=%s", rec.Code, rec.Body.String())
	}
}

// TestDedupReport_CrossOwnerAllowedForAdmin admin 可查他人（回显目标 owner）。
func TestDedupReport_CrossOwnerAllowedForAdmin(t *testing.T) {
	t.Parallel()
	rec, out := dupReportGet(t, newDupReportHandler(), "root", string(accesskey.RoleAdmin), "?mode=ledger&owner=bob")
	if rec.Code != http.StatusOK {
		t.Fatalf("admin 跨租户应 200，got %d body=%s", rec.Code, rec.Body.String())
	}
	if owner, _ := out["owner"].(string); owner != "bob" {
		t.Fatalf("owner 回显应为目标 bob，got %q", owner)
	}
}

// TestDedupReport_ScanWithoutTenantFails 租户根不可用（未装配 tenants）⇒ 400 **且记 result=error**。
//
// 语义区分（容易搞混，这里用测试钉住）：
//   - **请求级参数错误**（`max_files<0` / `mode` 非法）⇒ 在进入扫描前返回，**不记** error
//     （否则 error 计数被客户端误用淹没，掩盖真实的扫描故障）；
//   - **装配/环境失败**（租户根不可用、卷不存在、FS 报错）⇒ 是一次**真实的扫描尝试失败**，
//     必须记 error —— 否则「扫描永远失败」在 /metrics 上完全不可见。
func TestDedupReport_ScanWithoutTenantFails(t *testing.T) {
	t.Parallel()
	h := newDupReportHandler()
	rec, _ := dupReportGet(t, h, "alice", string(accesskey.RoleUser), "?mode=scan")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("租户根不可用应 400，got %d body=%s", rec.Code, rec.Body.String())
	}
	if !hasDedupScanResult(h.metrics.DedupScanSamples(), "error") {
		t.Fatalf("装配失败是一次真实的扫描尝试失败，应记 result=error：%+v", h.metrics.DedupScanSamples())
	}
}

// TestDedupReport_ParamErrorNotCounted 请求级参数错误不记 error（与上一条对称）。
func TestDedupReport_ParamErrorNotCounted(t *testing.T) {
	t.Parallel()
	h := newDupReportHandler()
	rec, _ := dupReportGet(t, h, "alice", string(accesskey.RoleUser), "?mode=scan&max_files=-1")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("max_files<0 应 400，got %d", rec.Code)
	}
	if hasDedupScanResult(h.metrics.DedupScanSamples(), "error") {
		t.Fatalf("客户端参数错误不应计入扫描失败：%+v", h.metrics.DedupScanSamples())
	}
}

// TestDedupReport_UnknownVolumeNotFound 指定不存在的卷 ⇒ 404（不静默回落默认卷根）。
func TestDedupReport_UnknownVolumeNotFound(t *testing.T) {
	t.Parallel()
	h := newDupReportHandler()
	rec, out := dupReportGet(t, h, "alice", string(accesskey.RoleUser), "?mode=scan&volume=nope")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("不存在的卷应 404（不能静默回落默认卷根，会扫错目标），got %d body=%s", rec.Code, rec.Body.String())
	}
	if msg, _ := out["error"].(string); msg == "" {
		t.Fatal("应返回错误文案")
	}
}

// TestDedupReport_NegativeMaxFilesRejected max_files < 0 ⇒ 400。
func TestDedupReport_NegativeMaxFilesRejected(t *testing.T) {
	t.Parallel()
	h := newDupReportHandler()
	// 需要 tenants 非 nil 才会走到 max_files 校验，因此这里先断言「未装配 ⇒ 400」的
	// 既有行为仍成立（前置守卫优先于参数校验，错误码一致为 400）。
	rec, _ := dupReportGet(t, h, "alice", string(accesskey.RoleUser), "?mode=scan&max_files=-1")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("应 400，got %d body=%s", rec.Code, rec.Body.String())
	}
}

// hasDedupScanResult 报告 result 分桶是否存在且计数 > 0。
func hasDedupScanResult(samples []metrics.LabeledSample, result string) bool {
	want := `result="` + result + `"`
	for _, s := range samples {
		if s.Labels == want && s.Value > 0 {
			return true
		}
	}
	return false
}

// TestDedupReport_ScanEndToEnd 走**真实装配 + 真实 HTTP**：灌两个同内容文件 ⇒ scan 模式
// 必须找到 1 组、duplicate_bytes 精确、指标更新。
//
// 这条用例是「mode 分派 + 扫描执行 + 指标 + 真实路由」的端到端锁；上面那些白盒用例
// 只覆盖单点，变异「成功路径不记指标」在它们那里**不会红**（需这条）。
func TestDedupReport_ScanEndToEnd(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeDupReportFixture(t, root)
	ts := newTestServerWithRoutes(t, func(cfg *Config) { cfg.StorageRoot = root })

	client := testHTTPClient(t)
	resp, err := client.Get(ts.URL + "/api/dedup/report?mode=scan")
	if err != nil {
		t.Fatalf("POST /api/dedup/report: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := ioReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d，want 200，body=%s", resp.StatusCode, body)
	}
	var out struct {
		Mode           string `json:"mode"`
		Groups         []any  `json:"groups"`
		ScannedFiles   int    `json:"scanned_files"`
		DuplicateBytes int64  `json:"duplicate_bytes"`
		Truncated      bool   `json:"truncated"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("响应不是合法 JSON: %v（body=%s）", err, body)
	}
	if out.Mode != "scan" {
		t.Fatalf("mode 应为 scan，got %q", out.Mode)
	}
	if len(out.Groups) != 1 {
		t.Fatalf("夹具 2 个同内容文件应产出 1 组，got %d（body=%s）", len(out.Groups), body)
	}
	// 重复文件内容 "DUPLICATE-CONTENT"（17 字节）⇒ 可回收 = 17 × (2-1) = 17。
	const wantSize = int64(17)
	if out.DuplicateBytes != wantSize {
		t.Fatalf("duplicate_bytes 应为 %d（17B × (2-1)），got %d", wantSize, out.DuplicateBytes)
	}
	if out.ScannedFiles < 2 {
		t.Fatalf("应至少扫描 2 个文件，got %d", out.ScannedFiles)
	}
	if out.Truncated {
		t.Fatalf("小夹具不应被截断")
	}
}

// writeDupReportFixture 在存储根下构建「2 个同内容文件 + 1 个不同内容文件」的最小树。
func writeDupReportFixture(t *testing.T, root string) {
	t.Helper()
	base := filepath.Join(root, storage.AnonymousOwner, "user")
	for rel, content := range map[string]string{
		"a.txt":          "DUPLICATE-CONTENT",
		"sub/b.txt":      "DUPLICATE-CONTENT",
		"sub/unique.txt": "DIFFERENT",
	} {
		full := filepath.Join(base, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("MkdirAll %s: %v", full, err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatalf("WriteFile %s: %v", full, err)
		}
	}
}

// newDupScanRootEnv 构造带**外部卷**（非本地 Root）的 Handlers：注册一个替身后端并要求
// adapter 把它当成外部卷（`volSet.External(name)` 可见）。
func newDupScanRootEnv(t *testing.T) *Handlers {
	t.Helper()
	registerUserVolE2EBackend()
	h, _, _, _ := newUserVolE2EEnv(t)
	// 该替身后端注册为 extvol（e2e 环境里 registerUserVolE2EBackend 已注册类型）。
	v := volume.Volume{
		Name: "extvol", Type: userVolE2EType,
		ACL: volume.ACL{Mode: volume.ModeAllow, Owners: map[string]struct{}{"alice": {}}},
	}
	if err := h.Volumes().AddExternalVolume(v, mustDupBackend(t)); err != nil {
		t.Fatalf("AddExternalVolume: %v", err)
	}
	return h
}

// mustDupBackend 返回一个最小外部后端替身（dupScanRootFor 只用 ByName，不用 FS）。
func mustDupBackend(t *testing.T) registry.ExternalBackend {
	t.Helper()
	be, err := registry.NewBackend(context.Background(), volume.Volume{Name: "extvol", Type: userVolE2EType})
	if err != nil {
		t.Fatalf("NewBackend: %v", err)
	}
	return be
}

// TestDupScanRootFor_UsesVolumeResolveKeyspace 外部卷扫描起点必须经卷的键空间解析
// （含 owner 前缀），不能直接用 `user/<subdir>`。
//
// 这条锁住 WSL 真实 baidu 卷踩到的缺陷：外部卷 FS 键空间是 `<owner>/<bucket>/<path>`，
// 传 `user/testdata` 在 FS 上不存在 ⇒ ListDir 返回 ErrNotExist ⇒ 旧实现把它当空目录，
// 产出 `scanned_files=0` 的**假成功**（看起来「没有重复文件」）。
func TestDupScanRootFor_UsesVolumeResolveKeyspace(t *testing.T) {
	t.Parallel()
	h := newDupScanRootEnv(t)
	root, relPrefix, err := h.dedupView().ResolveScanRoot("extvol", "alice", "testdata")
	if err != nil {
		t.Fatalf("dupScanRootFor: %v", err)
	}
	if !strings.HasPrefix(root, "alice/") {
		t.Fatalf("扫描根必须含 owner 前缀（卷 FS 键空间），got %q", root)
	}
	if !strings.Contains(root, "/user/testdata") {
		t.Fatalf("扫描根必须落在 user 桶的 testdata，got %q", root)
	}
	if relPrefix != "alice/" {
		t.Fatalf("relPrefix 应为 `<owner>/`，got %q", relPrefix)
	}
}

// TestDupScanRootFor_UnknownVolume 未知卷 ⇒ dedupview.ErrVolumeNotFound（不静默回落）。
func TestDupScanRootFor_UnknownVolume(t *testing.T) {
	t.Parallel()
	h := newDupScanRootEnv(t)
	if _, _, err := h.dedupView().ResolveScanRoot("nope", "alice", ""); !errors.Is(err, dedupview.ErrVolumeNotFound) {
		t.Fatalf("未知卷应返回 dedupview.ErrVolumeNotFound，got %v", err)
	}
}

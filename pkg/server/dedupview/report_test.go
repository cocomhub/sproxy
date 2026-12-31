// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package dedupview

// report_test.go 覆盖重复文件报告 HTTP 面的契约（此前 23.7%：只有 routes_test 的
// 路由形状断言）。
//
// 三条属于「错了不报错」类：
//   - **跨租户扫描仅 admin**（非 admin 指定他 owner ⇒ 403）——否则任何已认证主体可触发
//     他租户的重 IO 扫描（越权读 + 放大攻击面）；
//   - **`max_files` 负数/非数字 ⇒ 400**（解析失败编码成负值，由 handler 显式拒绝）；
//   - **卷名给了却找不到 ⇒ 404**（不静默回落默认卷根——那会扫错目标且看起来成功）。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/accesskey"
	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/testutil"
	"github.com/cocomhub/sproxy/pkg/volume"
)

// dedupRecorder 记录指标回调。
type dedupRecorder struct {
	scans     []string
	dupBytes  int64
	dupCalled bool
}

func (d *dedupRecorder) RecordDedupScan(result string) { d.scans = append(d.scans, result) }
func (d *dedupRecorder) SetDedupDuplicateBytes(n int64) {
	d.dupBytes = n
	d.dupCalled = true
}

// reportReq 构造带 actor 与可选 principal 的请求。
func reportReq(target, actor string, p *authn.Principal) *http.Request {
	r := httptest.NewRequest(http.MethodGet, target, nil)
	ctx := authn.WithActor(context.Background(), actor)
	if p != nil {
		ctx = authn.WithPrincipal(ctx, p)
	}
	return r.WithContext(ctx)
}

// TestResolveOwner_CrossTenantRequiresAdmin 跨租户只允许 admin；空角色按 user 口径。
func TestResolveOwner_CrossTenantRequiresAdmin(t *testing.T) {
	t.Parallel()
	s := New(Deps{})
	admin := &authn.Principal{Role: string(accesskey.RoleAdmin)}
	user := &authn.Principal{Role: string(accesskey.RoleUser)}

	cases := []struct {
		name string
		q    string
		p    *authn.Principal
		want string
		ok   bool
		code int
	}{
		{"无 owner ⇒ 自身", "", user, "alice", true, 0},
		{"owner=自身", "?owner=alice", user, "alice", true, 0},
		{"跨租户非 admin ⇒ 403", "?owner=bob", user, "", false, http.StatusForbidden},
		{"跨租户空角色 ⇒ 403", "?owner=bob", &authn.Principal{}, "", false, http.StatusForbidden},
		{"跨租户 nil 主体 ⇒ 403", "?owner=bob", nil, "", false, http.StatusForbidden},
		{"跨租户 admin ⇒ 放行", "?owner=bob", admin, "bob", true, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			got, ok := s.resolveOwner(rec, reportReq("/api/dedup/report"+c.q, "alice", c.p), "alice")
			if ok != c.ok || got != c.want {
				t.Fatalf("%s：resolveOwner=(%q,%v)，want (%q,%v)", c.name, got, ok, c.want, c.ok)
			}
			if !ok && rec.Code != c.code {
				t.Fatalf("%s：拒绝应回 %d，got %d", c.name, c.code, rec.Code)
			}
		})
	}
}

// TestHandleReport_InvalidModeAndMaxFiles：非法 mode / 负 max_files（含非数字）⇒ 400。
func TestHandleReport_InvalidModeAndMaxFiles(t *testing.T) {
	t.Parallel()
	s := New(Deps{})
	cases := []struct {
		name   string
		target string
	}{
		{"非法 mode", "/api/dedup/report?mode=bogus"},
		{"负 max_files", "/api/dedup/report?mode=scan&max_files=-1"},
		{"非数字 max_files 编码成负值", "/api/dedup/report?mode=scan&max_files=abc"},
	}
	for _, c := range cases {
		rec := httptest.NewRecorder()
		s.HandleReport(rec, reportReq(c.target, "alice", nil))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s：应 400，got %d（%s）", c.name, rec.Code, rec.Body.String())
		}
	}
}

// TestHandleReport_LedgerEmptyStore：未启用去重（Store=nil）⇒ 200 + 空 groups 数组（非 null）。
func TestHandleReport_LedgerEmptyStore(t *testing.T) {
	t.Parallel()
	rec := dedupRecorder{}
	s := New(Deps{Metrics: &rec})
	rr := httptest.NewRecorder()
	s.HandleReport(rr, reportReq("/api/dedup/report", "alice", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("ledger 模式应 200，got %d（%s）", rr.Code, rr.Body.String())
	}
	if strings.Contains(rr.Body.String(), `"groups":null`) {
		t.Fatalf("空集合不得序列化成 null：%s", rr.Body.String())
	}
	var out Response
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("回包 JSON: %v", err)
	}
	if out.Mode != "ledger" || out.Owner != "alice" {
		t.Fatalf("回包应回显 mode/owner，got %+v", out)
	}
	if len(out.Groups) != 0 {
		t.Fatalf("空台账应 0 组，got %d", len(out.Groups))
	}
	if len(rec.scans) != 0 {
		t.Fatalf("ledger 快照不记扫描指标，got %v", rec.scans)
	}
}

// TestHandleReport_ScanUnknownVolume404：给了卷名但找不到 ⇒ 404（不得静默回落默认卷根）。
func TestHandleReport_ScanUnknownVolume404(t *testing.T) {
	t.Parallel()
	s := New(Deps{ExternalFS: func(string) (syncpkg.FS, bool) { return nil, false }})
	rr := httptest.NewRecorder()
	s.HandleReport(rr, reportReq("/api/dedup/report?mode=scan&volume=ghost", "alice", nil))
	if rr.Code != http.StatusNotFound {
		t.Fatalf("未知卷应 404，got %d（%s）", rr.Code, rr.Body.String())
	}
}

// TestHandleReport_ScanNoTenant400：租户根不可用 ⇒ 400（不是 500）。
func TestHandleReport_ScanNoTenant400(t *testing.T) {
	t.Parallel()
	s := New(Deps{TenantFor: func(string) *storage.Tenant { return nil }})
	rr := httptest.NewRecorder()
	s.HandleReport(rr, reportReq("/api/dedup/report?mode=scan", "alice", nil))
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("租户不可用应 400，got %d（%s）", rr.Code, rr.Body.String())
	}
}

// TestHandleReport_ScanLocalTenantCountsDuplicates：本地卷扫描能把内容相同的文件成组，
// 并记 `ok` 指标与可回收字节。
func TestHandleReport_ScanLocalTenantCountsDuplicates(t *testing.T) {
	t.Parallel()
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
	if mkErr := tnt.Root().MkdirAll("user", 0o755); mkErr != nil {
		t.Fatalf("mkdir user: %v", mkErr)
	}
	for _, name := range []string{"a.txt", "b.txt"} {
		f, ferr := tnt.Root().OpenFile(filepath.Join("user", name), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if ferr != nil {
			t.Fatalf("创建 %s: %v", name, ferr)
		}
		if _, werr := f.WriteString("duplicate-payload"); werr != nil {
			t.Fatalf("写 %s: %v", name, werr)
		}
		if cerr := f.Close(); cerr != nil {
			t.Fatalf("关闭 %s: %v", name, cerr)
		}
	}
	rec := dedupRecorder{}
	s := New(Deps{
		TenantFor: func(string) *storage.Tenant { return tnt },
		Metrics:   &rec,
		Logger:    testutil.DiscardLogger(),
	})
	rr := httptest.NewRecorder()
	s.HandleReport(rr, reportReq("/api/dedup/report?mode=scan", "alice", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("本地卷扫描应 200，got %d（%s）", rr.Code, rr.Body.String())
	}
	var out Response
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("回包 JSON: %v", err)
	}
	if out.Mode != "scan" || out.Owner != "alice" {
		t.Fatalf("回包应回显 mode/owner：%+v", out)
	}
	if len(out.Groups) != 1 {
		t.Fatalf("两个相同内容文件应成 1 组，got %d 组", len(out.Groups))
	}
	if out.DuplicateBytes <= 0 {
		t.Fatalf("应报出可回收字节 > 0，got %d", out.DuplicateBytes)
	}
	if len(rec.scans) != 1 || rec.scans[0] != "ok" {
		t.Fatalf("应记一次 ok 指标，got %v", rec.scans)
	}
	if !rec.dupCalled || rec.dupBytes != out.DuplicateBytes {
		t.Fatalf("gauge 应设为可回收字节 %d，got called=%v %d", out.DuplicateBytes, rec.dupCalled, rec.dupBytes)
	}
}

// TestHandleReport_ScanExternalVolumeUsesResolvedRoot：外部卷经 ResolveScanRoot 定位到
// `<owner>/user/<subdir>` 键空间并扫描（键不对会得到「扫到 0 个文件」的假成功）。
func TestHandleReport_ScanExternalVolumeUsesResolvedRoot(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	// 外部卷 FS 键空间：<owner>/user/<subdir>/<file>
	for _, name := range []string{"x.txt", "y.txt"} {
		p := filepath.Join(base, "alice", "user", "docs", name)
		if mkErr := os.MkdirAll(filepath.Dir(p), 0o755); mkErr != nil {
			t.Fatalf("mkdir: %v", mkErr)
		}
		if werr := os.WriteFile(p, []byte("same-content"), 0o600); werr != nil {
			t.Fatalf("write: %v", werr)
		}
	}
	rec := dedupRecorder{}
	s := New(Deps{
		ExternalFS: func(string) (syncpkg.FS, bool) { return syncpkg.NewLocalFS(base, nil), true },
		VolumeByName: func(owner, name string) (volume.Volume, bool) {
			if name != "ext" {
				return volume.Volume{}, false
			}
			return volume.Volume{Name: "ext", Type: "ext", Owner: owner}, true
		},
		Metrics: &rec,
		Logger:  testutil.DiscardLogger(),
	})
	rr := httptest.NewRecorder()
	s.HandleReport(rr, reportReq("/api/dedup/report?mode=scan&volume=ext&subdir=docs", "alice", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("外部卷扫描应 200，got %d（%s）", rr.Code, rr.Body.String())
	}
	var out Response
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("回包 JSON: %v", err)
	}
	if len(out.Groups) != 1 {
		t.Fatalf("外部卷子目录内两文件应成 1 组（键空间错会得 0 组），got %d：%s", len(out.Groups), rr.Body.String())
	}
	// Rel 应是用户可见形态（剥掉 owner 前缀）。
	if len(out.Groups[0].Refs) > 0 && strings.HasPrefix(out.Groups[0].Refs[0].Rel, "alice/") {
		t.Fatalf("Rel 应剥掉 owner 前缀（用户可见形态），got %q", out.Groups[0].Refs[0].Rel)
	}
}

// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package ops

// du_handler_test.go 覆盖 `GET /api/du` 的 HTTP 面（`HandleDu` / `duExternalVolume` 此前
// 0% 覆盖，只有 `WalkRoot`/`WalkFS` 的纯遍历用例）。
//
// 几条「错了不报错」的契约：
//   - 路径穿越/非法名 ⇒ 400；租户不可用 ⇒ 400；卷/路径定位未命中 ⇒ **404**（不泄卷存在性）；
//   - **卷 URI 语义**：以 `/` 开头 = 卷根起算（`du <卷>:/a/b`）—— 旧实现直接拒绝对路径 ⇒ 恒 400；
//   - **外部卷**（无本地 Root）走外部 FS 递归统计（旧实现恒 404）；
//   - 遍历 IO 错误 ⇒ **500 + success:false**（fail-closed：不得把部分结果当完整结果）。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
)

// duLocalFixture 建一个带 user/ 文件的真实租户根，并返回 (tenant, dir)。
func duLocalFixture(t *testing.T) (*storage.Tenant, string) {
	t.Helper()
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
	base := tnt.Root().AbsPath()
	for p, body := range map[string]string{
		"user/a.txt":       "12345",
		"user/docs/b.txt":  "123",
		"user/docs/c.txt":  "12",
		"user/.__trash/x":  "999999", // 魔法目录必须跳过
		"user/meta.yaml":   "1234567",
		"user/docs/d.json": "1",
	} {
		full := filepath.Join(base, filepath.FromSlash(p))
		if mkErr := os.MkdirAll(filepath.Dir(full), 0o755); mkErr != nil {
			t.Fatalf("mkdir %s: %v", p, mkErr)
		}
		if werr := os.WriteFile(full, []byte(body), 0o600); werr != nil {
			t.Fatalf("write %s: %v", p, werr)
		}
	}
	return tnt, dir
}

// duReq 构造带 actor 的 du 请求。
func duReq(target string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, target, nil)
	return r.WithContext(authn.WithActor(r.Context(), "alice"))
}

// decodeDu 解析 DuResponse。
func decodeDu(t *testing.T, rec *httptest.ResponseRecorder) DuResponse {
	t.Helper()
	var out DuResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("回包 JSON: %v（%s）", err, rec.Body.String())
	}
	return out
}

// TestHandleDu_TenantUnavailableIs400：租户根不可用 ⇒ 400（不是 500）。
func TestHandleDu_TenantUnavailableIs400(t *testing.T) {
	t.Parallel()
	d := NewDu(DuDeps{TenantFor: func(string) *storage.Tenant { return nil }})
	rec := httptest.NewRecorder()
	d.HandleDu(rec, duReq("/api/du"))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("租户不可用应 400，got %d（%s）", rec.Code, rec.Body.String())
	}
	if out := decodeDu(t, rec); out.Success {
		t.Fatal("失败回包 success 必须为 false")
	}
}

// TestHandleDu_InvalidPathIs400：穿越/非法文件名 ⇒ 400 + `无效的文件名`。
func TestHandleDu_InvalidPathIs400(t *testing.T) {
	t.Parallel()
	tnt, _ := duLocalFixture(t)
	d := NewDu(DuDeps{TenantFor: func(string) *storage.Tenant { return tnt }})
	for _, p := range []string{"../etc/passwd", "a/../../b"} {
		rec := httptest.NewRecorder()
		d.HandleDu(rec, duReq("/api/du?path="+p))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("path=%q 应 400，got %d（%s）", p, rec.Code, rec.Body.String())
		}
	}
}

// TestHandleDu_LeadingSlashIsVolumeRoot：`/` 开头 = 卷根起算（旧实现恒 400）。
func TestHandleDu_LeadingSlashIsVolumeRoot(t *testing.T) {
	t.Parallel()
	tnt, _ := duLocalFixture(t)
	d := NewDu(DuDeps{
		TenantFor:           func(string) *storage.Tenant { return tnt },
		LocateForRead:       func(owner, rel, explicitVol string) (volume.Resolution, bool) { return volume.Resolution{}, false },
		DefaultVolumeAllows: func(string) bool { return true },
	})
	for _, q := range []string{"/api/du", "/api/du?path=/", "/api/du?path=/docs"} {
		rec := httptest.NewRecorder()
		d.HandleDu(rec, duReq(q))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s：卷 URI（前导 /）必须被接受，got %d（%s）", q, rec.Code, rec.Body.String())
		}
	}
}

// TestHandleDu_LocalStatsSkipMagicDirs：本地统计跳过魔法目录（假数据非零则不报错）。
func TestHandleDu_LocalStatsSkipMagicDirs(t *testing.T) {
	t.Parallel()
	tnt, _ := duLocalFixture(t)
	d := NewDu(DuDeps{
		TenantFor: func(string) *storage.Tenant { return tnt },
		LocateForRead: func(owner, rel, explicitVol string) (volume.Resolution, bool) {
			return volume.Resolution{VolumeName: "main", Tenant: tnt}, true
		},
	})
	rec := httptest.NewRecorder()
	d.HandleDu(rec, duReq("/api/du?path=docs"))
	if rec.Code != http.StatusOK {
		t.Fatalf("应 200，got %d（%s）", rec.Code, rec.Body.String())
	}
	out := decodeDu(t, rec)
	if !out.Success || out.Data == nil {
		t.Fatalf("应成功并带 data，got %+v", out)
	}
	// docs 下 3 个文件（b.txt 3B、c.txt 2B、d.json 1B）= 6 字节。
	if out.Data.Files != 3 || out.Data.Size != 6 {
		t.Fatalf("docs 统计应为 3 文件 / 6 字节，got files=%d size=%d", out.Data.Files, out.Data.Size)
	}
}

// TestHandleDu_LocateMissIs404：显式卷未命中 / 默认卷不允许 ⇒ 404（不泄卷存在性）。
func TestHandleDu_LocateMissIs404(t *testing.T) {
	t.Parallel()
	tnt, _ := duLocalFixture(t)
	base := DuDeps{
		TenantFor:     func(string) *storage.Tenant { return tnt },
		LocateForRead: func(string, string, string) (volume.Resolution, bool) { return volume.Resolution{}, false },
	}
	cases := []struct {
		name    string
		q       string
		allowed bool
	}{
		{"显式卷未命中", "/api/du?volume=ghost", true},
		{"默认卷不允许", "/api/du", false},
	}
	for _, c := range cases {
		deps := base
		deps.DefaultVolumeAllows = func(string) bool { return c.allowed }
		rec := httptest.NewRecorder()
		NewDu(deps).HandleDu(rec, duReq(c.q))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s：应 404，got %d（%s）", c.name, rec.Code, rec.Body.String())
		}
	}
}

// TestHandleDu_DefaultFallbackChecksExistence：全视图未命中回落默认租户时仍要 stat 探测，
// 不存在 ⇒ 404（与 download 回落语义一致）。
func TestHandleDu_DefaultFallbackChecksExistence(t *testing.T) {
	t.Parallel()
	tnt, _ := duLocalFixture(t)
	d := NewDu(DuDeps{
		TenantFor:           func(string) *storage.Tenant { return tnt },
		LocateForRead:       func(string, string, string) (volume.Resolution, bool) { return volume.Resolution{}, false },
		DefaultVolumeAllows: func(string) bool { return true },
	})
	rec := httptest.NewRecorder()
	d.HandleDu(rec, duReq("/api/du?path=ghost-dir"))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("回落路径不存在应 404，got %d（%s）", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	d.HandleDu(rec, duReq("/api/du?path=docs"))
	if rec.Code != http.StatusOK {
		t.Fatalf("回落路径存在应 200，got %d（%s）", rec.Code, rec.Body.String())
	}
}

// failingDuFS 让 ListDir 恒失败（其余透传），模拟外部卷不可用。
type failingDuFS struct{ syncpkg.FS }

func (failingDuFS) ListDir(context.Context, string) ([]syncpkg.Entry, error) {
	return nil, os.ErrPermission
}

// TestHandleDu_ExternalVolume：外部卷（无本地 Root）走外部 FS 递归统计。
func TestHandleDu_ExternalVolume(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	for _, p := range []string{"alice/user/docs/x.txt", "alice/user/docs/y.txt"} {
		full := filepath.Join(base, filepath.FromSlash(p))
		if mkErr := os.MkdirAll(filepath.Dir(full), 0o755); mkErr != nil {
			t.Fatalf("mkdir: %v", mkErr)
		}
		if werr := os.WriteFile(full, []byte("abcd"), 0o600); werr != nil {
			t.Fatalf("write: %v", werr)
		}
	}
	tnt, _ := duLocalFixture(t)
	extVol := volume.Volume{Name: "ext", Type: "ext", Owner: "alice"}
	deps := DuDeps{
		TenantFor: goTenant(tnt),
		ExternalVolumeByName: func(owner, name string) (volume.Volume, bool) {
			if name != "ext" {
				return volume.Volume{}, false
			}
			return extVol, true
		},
		HasLocalRoot: func(string, string) bool { return false },
		ExternalFS:   func(name string) (syncpkg.FS, bool) { return syncpkg.NewLocalFS(base, nil), name == "ext" },
	}

	// 成功：外部卷 docs 下 2 文件 / 8 字节；Path 归一为 `/docs`。
	rec := httptest.NewRecorder()
	NewDu(deps).HandleDu(rec, duReq("/api/du?volume=ext&path=docs"))
	if rec.Code != http.StatusOK {
		t.Fatalf("外部卷 du 应 200，got %d（%s）", rec.Code, rec.Body.String())
	}
	out := decodeDu(t, rec)
	if !out.Success || out.Data == nil {
		t.Fatalf("应成功并带 data，got %+v", out)
	}
	if out.Data.Files != 2 || out.Data.Size != 8 {
		t.Fatalf("外部卷统计应为 2 文件 / 8 字节，got files=%d size=%d", out.Data.Files, out.Data.Size)
	}
	if out.Data.Path != "/docs" {
		t.Fatalf("外部卷 Path 应归一为 /docs，got %q", out.Data.Path)
	}

	// ExternalFS 未装配 ⇒ 404（视为不存在，不静默 0 字节成功）。
	noFS := deps
	noFS.ExternalFS = func(string) (syncpkg.FS, bool) { return nil, false }
	rec = httptest.NewRecorder()
	NewDu(noFS).HandleDu(rec, duReq("/api/du?volume=ext&path=docs"))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("外部卷 FS 不可用应 404，got %d", rec.Code)
	}

	// 遍历失败 ⇒ 500（fail-closed：不得把部分/空结果当成功）。
	broken := deps
	broken.ExternalFS = func(string) (syncpkg.FS, bool) {
		return failingDuFS{syncpkg.NewLocalFS(base, nil)}, true
	}
	rec = httptest.NewRecorder()
	NewDu(broken).HandleDu(rec, duReq("/api/du?volume=ext&path=docs"))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("外部卷遍历失败应 500，got %d（%s）", rec.Code, rec.Body.String())
	}
	if out := decodeDu(t, rec); out.Success {
		t.Fatal("遍历失败时 success 必须为 false")
	}
}

// goTenant 把固定租约包装成 TenantFor 回调。
func goTenant(tnt *storage.Tenant) func(string) *storage.Tenant {
	return func(string) *storage.Tenant { return tnt }
}

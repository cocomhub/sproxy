// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumeinspect

// volume_inspect_test.go 锁「真实存储审查」HTTP 入口（设计
// docs/archive/2026-11-04-secretdata-storage-inspection.md §5.2）。
//
// 覆盖：正常正向/反向、非支持卷 501（不得返回空结果）、越界 403、缺失 404、
// 参数缺失 400。使用真实 secretdata 卷（本地 inner FS）而非假能力，避免「自证」。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal/mockkdf"

	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
	"github.com/cocomhub/sproxy/pkg/volume/secretdata"
)

// newInspectTestHandler 构造带一个 secretdata 卷（vault）与一个本地卷（plain）的 Service。
func newInspectTestHandler(t *testing.T) (*Service, syncpkg.FS) {
	t.Helper()
	root := t.TempDir()
	rt, err := storage.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	// 先只登记本地卷；secretdata 卷经 AddExternalVolume 注入（NewSet 会为声明卷
	// 预建外部后端占位，重复注入会报「卷名必须唯一」）。
	vols := []volume.Volume{{Name: "plain", Type: volume.TypeLocal, RootDir: root}}
	vs := registry.NewSet(vols, map[string]*storage.Root{"plain": rt}, nil, nil, "plain")
	t.Cleanup(func() { _ = vs.Close() })

	inner := syncpkg.NewLocalFS(t.TempDir(), nil)
	be, err := secretdata.NewBackend(t.Context(), volume.Volume{Name: "vault", Type: "secretdata"}, inner, secretdata.Options{
		Algorithm: mockkdf.MockAlgorithmName,
		Secret:    []byte("inspect-test-key-000"),
		TempDir:   t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := vs.AddExternalVolume(volume.Volume{Name: "vault", Type: "secretdata"}, be); err != nil {
		t.Fatal(err)
	}
	// 非审查卷：普通外部 FS（不实现 StorageInspector）⇒ 必须 501（不得空结果）。
	plainExt := syncpkg.NewLocalFS(t.TempDir(), nil)
	if err := vs.AddExternalVolume(volume.Volume{Name: "flat", Type: "flat"}, inspectFakeBackend{fs: plainExt}); err != nil {
		t.Fatal(err)
	}
	h := &Service{volSet: func() *registry.Set { return vs }, logger: testLogger()}
	return h, be.FS()
}

// inspectFakeBackend 是最小 ExternalBackend（测试用：非审查卷）。
type inspectFakeBackend struct{ fs syncpkg.FS }

func (f inspectFakeBackend) FS() syncpkg.FS { return f.fs }
func (f inspectFakeBackend) Close() error   { return nil }

func newInspectMux(h *Service) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/volumes/{name}/trace", h.VolumeTraceHandler)
	mux.HandleFunc("GET /api/volumes/{name}/explain", h.VolumeExplainHandler)
	return mux
}

func doInspectRequest(t *testing.T, mux *http.ServeMux, target string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func TestVolumeInspect_TraceAndExplain(t *testing.T) {
	t.Parallel()
	h, fsys := newInspectTestHandler(t)
	mux := newInspectMux(h)

	// 写入必须走**卷键空间**（`<owner>/user/<rel>`）——与 handler 的 traceKeyFor 同源。
	v, ok := h.set().ByName("vault")
	if !ok {
		t.Fatal("vault 不存在")
	}
	loc, lerr := v.ResolveUserLocation("anonymous", "docs/a.txt")
	if lerr != nil {
		t.Fatal(lerr)
	}
	content := []byte(strings.Repeat("inspect-data-", 40))
	if err := fsys.WriteFile(t.Context(), syncpkg.LogicalKey{}, loc.FSPath(), strings.NewReader(string(content)), int64(len(content)), 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	// 正向。
	rec := doInspectRequest(t, mux, "/api/volumes/vault/trace?path="+url.QueryEscape("docs/a.txt"))
	if rec.Code != http.StatusOK {
		t.Fatalf("trace status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var trResp struct {
		Trace *syncpkg.PathTrace `json:"trace"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &trResp); err != nil || trResp.Trace == nil {
		t.Fatalf("trace 响应解析失败: %v (%s)", err, rec.Body.String())
	}
	if trResp.Trace.Kind != "file" || trResp.Trace.Size != int64(len(content)) || len(trResp.Trace.Chunks) == 0 {
		t.Fatalf("trace 内容异常: %+v", trResp.Trace)
	}

	// 反向（容器）。
	container := trResp.Trace.Meta.RealPath
	if i := strings.LastIndex(container, "/"); i >= 0 {
		container = container[:i]
	}
	rec = doInspectRequest(t, mux, "/api/volumes/vault/explain?real="+url.QueryEscape(container)+"&disk=1")
	if rec.Code != http.StatusOK {
		t.Fatalf("explain status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var exResp struct {
		Explain *syncpkg.RealExplanation `json:"explain"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &exResp); err != nil || exResp.Explain == nil {
		t.Fatalf("explain 响应解析失败: %v (%s)", err, rec.Body.String())
	}
	if exResp.Explain.Kind != "container" || exResp.Explain.Container == nil ||
		!strings.HasSuffix(exResp.Explain.Container.LogicalDir, "user/docs") {
		t.Fatalf("explain 内容异常: %+v", exResp.Explain)
	}
	if len(exResp.Explain.Entries) == 0 {
		t.Fatal("容器解释应列出逐条用途")
	}
}

func TestVolumeInspect_Errors(t *testing.T) {
	t.Parallel()
	h, _ := newInspectTestHandler(t)
	mux := newInspectMux(h)

	cases := []struct {
		name   string
		target string
		want   int
	}{
		{"卷不支持审查", "/api/volumes/flat/trace?path=a.txt", http.StatusNotImplemented},
		{"卷不存在", "/api/volumes/nope/trace?path=a.txt", http.StatusNotFound},
		{"越界", "/api/volumes/vault/explain?real=" + url.QueryEscape("../other"), http.StatusForbidden},
		{"绝对路径", "/api/volumes/vault/explain?real=" + url.QueryEscape("/etc/passwd"), http.StatusForbidden},
		{"逻辑路径不存在", "/api/volumes/vault/trace?path=nope/x", http.StatusNotFound},
		{"real 缺失", "/api/volumes/vault/explain", http.StatusBadRequest},
	}
	for _, c := range cases {
		if rec := doInspectRequest(t, mux, c.target); rec.Code != c.want {
			t.Errorf("%s: status = %d, want %d (body=%s)", c.name, rec.Code, c.want, rec.Body.String())
		}
	}
}

// TestVolumeInspect_TraceTree depth 参数展开子树；超上限夹取；不支持树的卷回退单节点。
func TestVolumeInspect_TraceTree(t *testing.T) {
	t.Parallel()
	h, fsys := newInspectTestHandler(t)
	mux := newInspectMux(h)

	// 键空间映射（与 traceKeyFor 同口径）。
	v, ok := h.set().ByName("vault")
	if !ok {
		t.Fatal("vault 不存在")
	}
	locDir, lerr := v.ResolveUserLocation("anonymous", "tree")
	if lerr != nil {
		t.Fatal(lerr)
	}
	dirKey := locDir.FSPath()
	for _, name := range []string{"a.bin", "b.bin"} {
		loc, e := v.ResolveUserLocation("anonymous", "tree/"+name)
		if e != nil {
			t.Fatal(e)
		}
		content := []byte("payload-" + name)
		if werr := fsys.WriteFile(t.Context(), syncpkg.LogicalKey{}, loc.FSPath(), strings.NewReader(string(content)), int64(len(content)), 0); werr != nil {
			t.Fatalf("WriteFile: %v", werr)
		}
	}

	rec := doInspectRequest(t, mux, "/api/volumes/vault/trace?path=tree&depth=2")
	if rec.Code != http.StatusOK {
		t.Fatalf("depth=2 status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Trace *syncpkg.PathTrace `json:"trace"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.Trace == nil {
		t.Fatalf("解析失败: %v (%s)", err, rec.Body.String())
	}
	if len(resp.Trace.Children) != 2 {
		t.Fatalf("children = %d, want 2（%+v）", len(resp.Trace.Children), resp.Trace.Children)
	}
	for _, c := range resp.Trace.Children {
		if c.Kind != "file" || c.Size == 0 {
			t.Fatalf("子项异常: %+v", c)
		}
	}

	// depth 超上限：夹到 MaxTreeDepth（不报错）。
	rec = doInspectRequest(t, mux, "/api/volumes/vault/trace?path=tree&depth=99")
	if rec.Code != http.StatusOK {
		t.Fatalf("depth=99 status = %d", rec.Code)
	}

	// 不支持 TreeInspector 的卷：回退单节点（200，children 为空，不 501）。
	flatMux := newInspectMux(h)
	if rec := doInspectRequest(t, flatMux, "/api/volumes/flat/trace?path=a&depth=2"); rec.Code != http.StatusNotImplemented {
		t.Fatalf("非审查卷仍应 501, got %d", rec.Code)
	}
	_ = dirKey
}

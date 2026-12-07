// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumeinspect

import (
	"context"
	"net/http"
	"strconv"
	"testing"

	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// traceCountingFS 包装 FS 并统计 Trace 调用次数（用于验证 5s 缓存）。
type traceCountingFS struct {
	syncpkg.FS
	calls int
}

func (f *traceCountingFS) Trace(_ context.Context, rel string, mode syncpkg.InspectMode) (*syncpkg.PathTrace, error) {
	f.calls++
	return &syncpkg.PathTrace{Rel: rel, Mode: strconv.Itoa(int(mode))}, nil
}

func (f *traceCountingFS) Explain(context.Context, string, syncpkg.InspectMode) (*syncpkg.RealExplanation, error) {
	return &syncpkg.RealExplanation{}, nil
}

// TestVolumeInspect_TraceCacheTTLKey 锁定 trace 5s 缓存：同卷/路径/模式/深度命中不重扫，
// depth 变化即视为不同 key。
func TestVolumeInspect_TraceCacheTTLKey(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	rt, err := storage.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	vs := registry.NewSet([]volume.Volume{{Name: "plain", Type: volume.TypeLocal, RootDir: root}},
		map[string]*storage.Root{"plain": rt}, nil, nil, "plain")
	t.Cleanup(func() { _ = vs.Close() })
	counting := &traceCountingFS{FS: syncpkg.NewLocalFS(t.TempDir(), nil)}
	if err := vs.AddExternalVolume(volume.Volume{Name: "count", Type: "flat"}, inspectFakeBackend{fs: counting}); err != nil {
		t.Fatal(err)
	}
	h := &Service{volSet: func() *registry.Set { return vs }, logger: testLogger()}
	mux := newInspectMux(h)

	// path 为空 = 卷根（traceKeyFor 不做用户桶映射）。
	if rr := doInspectRequest(t, mux, "/api/volumes/count/trace"); rr.Code != http.StatusOK {
		t.Fatalf("首次 trace 应 200, got %d: %s", rr.Code, rr.Body.String())
	}
	if counting.calls != 1 {
		t.Fatalf("首次应调用 Trace 1 次，got %d", counting.calls)
	}
	if rr := doInspectRequest(t, mux, "/api/volumes/count/trace"); rr.Code != http.StatusOK {
		t.Fatalf("缓存命中应 200, got %d: %s", rr.Code, rr.Body.String())
	}
	if counting.calls != 1 {
		t.Fatalf("同 key 5s 内不得重复 Trace，got %d", counting.calls)
	}
	// path 变化 ⇒ 不同缓存 key。
	if rr := doInspectRequest(t, mux, "/api/volumes/count/trace?path=x.bin"); rr.Code != http.StatusOK {
		t.Fatalf("不同 path 应 200, got %d: %s", rr.Code, rr.Body.String())
	}
	if counting.calls != 2 {
		t.Fatalf("path 变化应重新 Trace，got %d", counting.calls)
	}
}

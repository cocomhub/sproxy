// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumeinspect

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

type ownerTagTraceFS struct {
	syncpkg.FS
	tag   string
	calls int
}

func (f *ownerTagTraceFS) Trace(_ context.Context, _ string, _ syncpkg.InspectMode) (*syncpkg.PathTrace, error) {
	f.calls++
	return &syncpkg.PathTrace{Rel: f.tag}, nil
}

func (f *ownerTagTraceFS) Explain(context.Context, string, syncpkg.InspectMode) (*syncpkg.RealExplanation, error) {
	return &syncpkg.RealExplanation{}, nil
}

// TestVolumeTrace_CacheIsolatedByOwner 同名用户卷（alice/vault、bob/vault）的 trace
// 短时缓存必须按 owner 隔离：bob 不得命中 alice 的缓存条目（5s 内返回他人存储路径）。
func TestVolumeTrace_CacheIsolatedByOwner(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	rt, err := storage.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	vs := registry.NewSet([]volume.Volume{{Name: "plain", Type: volume.TypeLocal, RootDir: root}},
		map[string]*storage.Root{"plain": rt}, nil, nil, "plain")
	t.Cleanup(func() { _ = vs.Close() })
	fsA := &ownerTagTraceFS{FS: syncpkg.NewLocalFS(t.TempDir(), nil), tag: "alice-vault"}
	fsB := &ownerTagTraceFS{FS: syncpkg.NewLocalFS(t.TempDir(), nil), tag: "bob-vault"}
	for owner, fsys := range map[string]*ownerTagTraceFS{"alice": fsA, "bob": fsB} {
		acl := volume.ACL{Mode: volume.ModeAllow, Owners: map[string]struct{}{owner: {}}}
		if err := vs.AddExternalVolume(volume.Volume{Name: "vault", Owner: owner, Type: "flat", ACL: acl}, inspectFakeBackend{fs: fsys}); err != nil {
			t.Fatal(err)
		}
	}
	h := &Service{volSet: func() *registry.Set { return vs }, logger: testLogger()}
	mux := newInspectMux(h)

	traceFor := func(owner string) *syncpkg.PathTrace {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/volumes/vault/trace", nil)
		req = req.WithContext(authn.WithActor(req.Context(), owner))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s trace status=%d body=%s", owner, rec.Code, rec.Body.String())
		}
		var out struct {
			Trace *syncpkg.PathTrace `json:"trace"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.Trace == nil {
			t.Fatalf("%s trace decode: %v (%s)", owner, err, rec.Body.String())
		}
		return out.Trace
	}
	if tr := traceFor("alice"); tr.Rel != "alice-vault" {
		t.Fatalf("alice trace rel=%q want alice-vault", tr.Rel)
	}
	if tr := traceFor("bob"); tr.Rel != "bob-vault" {
		t.Fatalf("bob 命中 alice 缓存（跨 owner 泄漏）：rel=%q want bob-vault", tr.Rel)
	}
	if fsA.calls != 1 || fsB.calls != 1 {
		t.Fatalf("每 owner 应各调用自己的 Trace 1 次，got alice=%d bob=%d", fsA.calls, fsB.calls)
	}
}

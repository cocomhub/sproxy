// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package metaaudit

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cocomhub/sproxy/pkg/authn"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

type auditTagFS struct {
	syncpkg.FS
	tag string
}

func (f *auditTagFS) AuditMeta(context.Context) (syncpkg.MetaAuditReport, error) {
	return syncpkg.MetaAuditReport{Containers: 1}, nil
}

type auditTagBackend struct{ fs syncpkg.FS }

func (b auditTagBackend) FS() syncpkg.FS { return b.fs }
func (b auditTagBackend) Close() error   { return nil }

// TestHandler_SameNameUserVolumesUseOwnerScopedJob 同名用户卷（alice/vault、bob/vault）
// 的 meta-audit 必须按 (owner, name) 取卷视图与任务键：旧实现 VolumeView(仅卷名) 歧义 ⇒ 404。
func TestHandler_SameNameUserVolumesUseOwnerScopedJob(t *testing.T) {
	t.Parallel()
	vs := registry.NewSet(nil, nil, nil, nil, "")
	t.Cleanup(func() { _ = vs.Close() })
	for _, owner := range []string{"alice", "bob"} {
		acl := volume.ACL{Mode: volume.ModeAllow, Owners: map[string]struct{}{owner: {}}}
		v := volume.Volume{Name: "vault", Owner: owner, Type: "flat", ACL: acl}
		if err := vs.AddExternalVolume(v, auditTagBackend{fs: &auditTagFS{FS: syncpkg.NewLocalFS(t.TempDir(), nil), tag: owner}}); err != nil {
			t.Fatal(err)
		}
	}
	s := New(Deps{VolSet: func() *registry.Set { return vs }})
	for _, owner := range []string{"alice", "bob"} {
		req := httptest.NewRequest(http.MethodGet, "/api/volumes/vault/meta-audit", nil)
		req = req.WithContext(authn.WithActor(req.Context(), owner))
		req.SetPathValue("name", "vault")
		rec := httptest.NewRecorder()
		s.Handler(rec, req)
		if rec.Code != http.StatusAccepted && rec.Code != http.StatusOK {
			t.Fatalf("%s 同名用户卷 meta-audit 应成功（202/200），got %d body=%s", owner, rec.Code, rec.Body.String())
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body["success"] != true {
			t.Fatalf("%s 响应非法: %v (%s)", owner, err, rec.Body.String())
		}
	}
}

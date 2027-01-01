// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package ops

import (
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

func duOwnerFixture(t *testing.T, owner, payload string) syncpkg.FS {
	t.Helper()
	base := t.TempDir()
	full := filepath.Join(base, filepath.FromSlash(owner+"/user/docs/x.txt"))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(payload), 0o600); err != nil {
		t.Fatal(err)
	}
	return syncpkg.NewLocalFS(base, nil)
}

// TestHandleDu_SameNameUserVolumeUsesOwnerFS 同名用户卷（alice/vault 与 bob/vault）的
// 外部卷 du 必须按 (owner, name) 取各自 FS：通用 ExternalFS(仅卷名) 在重名歧义下不可用，
// 旧实现因此对两者都 404（或可能取错他人卷）。
func TestHandleDu_SameNameUserVolumeUsesOwnerFS(t *testing.T) {
	t.Parallel()
	tnt, _ := duLocalFixture(t)
	aliceFS := duOwnerFixture(t, "alice", "1234")
	bobFS := duOwnerFixture(t, "bob", "12345678")
	volFor := func(owner, name string) (volume.Volume, bool) {
		if name != "vault" || (owner != "alice" && owner != "bob") {
			return volume.Volume{}, false
		}
		return volume.Volume{Name: "vault", Owner: owner, Type: "ext",
			ACL: volume.ACL{Mode: volume.ModeAllow, Owners: map[string]struct{}{owner: {}}}}, true
	}
	deps := DuDeps{
		TenantFor: func(owner string) *storage.Tenant {
			if owner == "alice" {
				return tnt
			}
			return tnt
		},
		LocateForRead:        func(string, string, string) (volume.Resolution, bool) { return volume.Resolution{}, false },
		DefaultVolumeAllows:  func(string) bool { return false },
		ExternalVolumeByName: volFor,
		HasLocalRoot:         func(string, string) bool { return false },
		// 模拟生产旧装配：仅按卷名取 FS；同名多 owner 歧义 ⇒ false。
		ExternalFS: func(name string) (syncpkg.FS, bool) { return nil, false },
		ExternalFSFor: func(owner, name string) (syncpkg.FS, bool) {
			if name != "vault" {
				return nil, false
			}
			switch owner {
			case "alice":
				return aliceFS, true
			case "bob":
				return bobFS, true
			}
			return nil, false
		},
	}
	for _, tc := range []struct {
		owner string
		bytes int64
	}{
		{"alice", 4},
		{"bob", 8},
	} {
		req := httptest.NewRequest(http.MethodGet, "/api/du?volume=vault&path=docs", nil)
		req = req.WithContext(authn.WithActor(req.Context(), tc.owner))
		rec := httptest.NewRecorder()
		NewDu(deps).HandleDu(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s 同名用户卷 du 应 200，got %d（%s）", tc.owner, rec.Code, rec.Body.String())
		}
		out := decodeDu(t, rec)
		if !out.Success || out.Data == nil || out.Data.Size != tc.bytes {
			t.Fatalf("%s du 应统计 %d 字节，got %+v", tc.owner, tc.bytes, out)
		}
	}
}

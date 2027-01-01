// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"errors"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

type ownerHealthBackend struct{ err error }

func (b *ownerHealthBackend) FS() syncpkg.FS { return nil }
func (b *ownerHealthBackend) Close() error   { return nil }
func (b *ownerHealthBackend) Ping(context.Context) error {
	return b.err
}

// TestVolumeStatusMeta_HealthCacheIsolatedByOwner 同名用户卷（alice/vault、bob/vault）
// 的外部卷健康探测缓存必须按卷实例（owner+name）隔离：旧实现 `externalVolumeState(v.Name)`
// 仅按显示名缓存 ⇒ 先探测 alice healthy 后 bob 直接命中 healthy（掩盖 bob 实际 degraded）。
func TestVolumeStatusMeta_HealthCacheIsolatedByOwner(t *testing.T) {
	t.Parallel()
	vs := registry.NewSet(nil, nil, nil, nil, "")
	t.Cleanup(func() { _ = vs.Close() })
	for owner, pingErr := range map[string]error{"alice": nil, "bob": errors.New("bob backend down")} {
		v := volume.Volume{Name: "vault", Owner: owner, Type: "flat",
			ACL: volume.ACL{Mode: volume.ModeAllow, Owners: map[string]struct{}{owner: {}}}}
		if err := vs.AddExternalVolume(v, &ownerHealthBackend{err: pingErr}); err != nil {
			t.Fatal(err)
		}
	}
	h := &Handlers{volSet: vs}
	va := volume.Volume{Name: "vault", Owner: "alice", Type: "flat"}
	vb := volume.Volume{Name: "vault", Owner: "bob", Type: "flat"}
	if _, _, st := h.volumeStatusMeta(va, "alice"); st != volumeStateHealthy {
		t.Fatalf("alice/vault 应 healthy，got %q", st)
	}
	if _, _, st := h.volumeStatusMeta(vb, "bob"); st != volumeStateDegraded {
		t.Fatalf("bob/vault 命中 alice 健康缓存：got %q want degraded", st)
	}
}

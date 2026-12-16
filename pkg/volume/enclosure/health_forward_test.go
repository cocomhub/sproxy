// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package enclosure

import (
	"context"
	"errors"
	"testing"

	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

type healthProbeBackend struct {
	fs   syncpkg.FS
	ping func(context.Context) error
}

func (b *healthProbeBackend) FS() syncpkg.FS { return b.fs }
func (b *healthProbeBackend) Close() error   { return nil }
func (b *healthProbeBackend) Ping(ctx context.Context) error {
	if b.ping != nil {
		return b.ping(ctx)
	}
	return nil
}

type bareHealthBackend struct{ fs syncpkg.FS }

func (b *bareHealthBackend) FS() syncpkg.FS { return b.fs }
func (b *bareHealthBackend) Close() error   { return nil }

func TestSealAndOwnerFacingBackend_PingForwarded(t *testing.T) {
	t.Parallel()
	fs := syncpkg.NewLocalFS(t.TempDir(), nil)
	calls := 0
	inner := &healthProbeBackend{fs: fs, ping: func(context.Context) error { calls++; return nil }}
	sealed := SealBackend(inner, []storage.SealRule{{Path: "vault", Wrapper: "w", Mode: storage.SealHidden}})
	hp, ok := sealed.(registry.HealthProbe)
	if !ok {
		t.Fatalf("sealBackend 应转发 HealthProbe，got %T", sealed)
	}
	if err := hp.Ping(context.Background()); err != nil || calls != 1 {
		t.Fatalf("sealBackend.Ping err=%v calls=%d", err, calls)
	}
	// 内层不实现 HealthProbe ⇒ 明确 ErrUnsupported，不伪装健康。
	sealedBare := SealBackend(&bareHealthBackend{fs: fs}, []storage.SealRule{{Path: "vault", Wrapper: "w", Mode: storage.SealHidden}})
	if err := sealedBare.(registry.HealthProbe).Ping(context.Background()); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Fatalf("sealBackend 对内层不支持应返回 ErrUnsupported，got %v", err)
	}
	// owner 限定视图同样转发。
	owned := WrapOwnerFacing(inner, Decl{Vol: "v", Owner: "alice", Sub: "user", Wrapper: "w"})
	if err := owned.(registry.HealthProbe).Ping(context.Background()); err != nil || calls != 2 {
		t.Fatalf("ownerFacingBackend.Ping err=%v calls=%d", err, calls)
	}
	ownedBare := WrapOwnerFacing(&bareHealthBackend{fs: fs}, Decl{Vol: "v", Owner: "alice", Sub: "user", Wrapper: "w"})
	if err := ownedBare.(registry.HealthProbe).Ping(context.Background()); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Fatalf("ownerFacingBackend 对内层不支持应返回 ErrUnsupported，got %v", err)
	}
}

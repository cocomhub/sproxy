// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

import (
	"context"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

func TestBackend_PingUsesSourceFS(t *testing.T) {
	t.Parallel()
	inner := syncpkg.NewLocalFS(t.TempDir(), nil)
	b := &backend{fs: &SecretdataFS{inner: inner}}
	hp, ok := any(b).(registry.HealthProbe)
	if !ok {
		t.Fatal("secretdata backend 应实现 HealthProbe")
	}
	if err := hp.Ping(context.Background()); err != nil {
		t.Fatalf("Ping 本地源应成功: %v", err)
	}
	var nilB *backend
	if err := nilB.Ping(context.Background()); err == nil {
		t.Fatal("nil backend Ping 应 fail-closed")
	}
}

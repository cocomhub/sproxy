// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"bytes"
	"context"
	"testing"

	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// TestReadMetaForRemote_OwnerScopedSameNameExternalVolumes 锁定远程 meta 面按 (owner,卷名)
// 取卷视图：alice/vault 与 bob/vault 是两个独立同名用户卷，旧的 name-only
// VolumeView("vault") 在同名多 owner 时 fail-closed 返回 false ⇒ 两边都 404（元数据校验退化）。
func TestReadMetaForRemote_OwnerScopedSameNameExternalVolumes(t *testing.T) {
	t.Parallel()
	root, err := storage.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	t.Cleanup(func() { _ = root.Close() })
	vs := registry.NewSet(
		[]volume.Volume{{Name: "main"}},
		map[string]*storage.Root{"main": root},
		nil, nil, "main",
	)
	t.Cleanup(func() { _ = vs.Close() })
	raws := map[string][]byte{}
	for _, owner := range []string{"alice", "bob"} {
		raw := buildSidecar(t, []byte(owner+" meta body"))
		raws[owner] = raw
		fs := &missingFS{extFS: &extFS{files: map[string]string{
			owner + "/meta/f.bin.meta": string(raw),
		}}}
		acl := volume.ACL{Mode: volume.ModeAllow, Owners: map[string]struct{}{owner: {}}}
		if aerr := vs.AddExternalVolume(volume.Volume{Name: "vault", Owner: owner, Type: "baidupcs", ACL: acl}, &fsBackend{fs: fs}); aerr != nil {
			t.Fatalf("AddExternalVolume(%s): %v", owner, aerr)
		}
	}
	h := &Handlers{volSet: vs, logger: testLogger()}
	for _, owner := range []string{"alice", "bob"} {
		got, rerr := h.readMetaForRemote(context.Background(), owner, "vault", "f.bin")
		if rerr != nil {
			t.Fatalf("%s/vault readMetaForRemote: %v", owner, rerr)
		}
		if !bytes.Equal(got, raws[owner]) {
			t.Fatalf("%s/vault 读到的 sidecar 不属于自己（串 owner）：got %q want %q", owner, got, raws[owner])
		}
	}
}

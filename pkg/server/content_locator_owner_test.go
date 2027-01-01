// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"reflect"
	"testing"

	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

type locFakeBackend struct{ fs syncpkg.FS }

func (b locFakeBackend) FS() syncpkg.FS { return b.fs }
func (b locFakeBackend) Close() error   { return nil }

type locTagFS struct {
	syncpkg.FS
	path string
}

func (f *locTagFS) LookupByChecksum(string) []string { return []string{f.path} }

// TestContentLocator_LocateByChecksumUsesOwner：按内容反查外部卷必须按 (owner, name)
// 取卷视图；同名用户卷（alice/vault、bob/vault）旧实现按卷名歧义 ⇒ supported=false。
func TestContentLocator_LocateByChecksumUsesOwner(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	rt, err := storage.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	vs := registry.NewSet([]volume.Volume{{Name: "plain", Type: volume.TypeLocal, RootDir: root}},
		map[string]*storage.Root{"plain": rt}, nil, nil, "plain")
	t.Cleanup(func() { _ = vs.Close() })
	for owner, path := range map[string]string{"alice": "alice/user/a.bin", "bob": "bob/user/b.bin"} {
		fs := &locTagFS{FS: syncpkg.NewLocalFS(t.TempDir(), nil), path: path}
		acl := volume.ACL{Mode: volume.ModeAllow, Owners: map[string]struct{}{owner: {}}}
		if err := vs.AddExternalVolume(volume.Volume{Name: "vault", Owner: owner, Type: "flat", ACL: acl}, locFakeBackend{fs: fs}); err != nil {
			t.Fatal(err)
		}
	}
	c := contentLocator{h: &Handlers{volSet: vs}}
	for owner, want := range map[string]string{"alice": "alice/user/a.bin", "bob": "bob/user/b.bin"} {
		got, ok := c.LocateByChecksum(context.Background(), "vault", owner, "sum1")
		if !ok || !reflect.DeepEqual(got, []string{want}) {
			t.Fatalf("%s LocateByChecksum got (%v,%v) want ([%s],true)", owner, got, ok, want)
		}
	}
}

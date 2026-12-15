// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package searchview

import (
	"context"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

type testSet struct {
	v     volume.Volume
	be    registry.ExternalBackend
	local bool
}

func (s testSet) ByNameFor(string, string) (volume.Volume, bool)      { return s.v, true }
func (s testSet) ExternalFor(string, string) registry.ExternalBackend { return s.be }
func (s testSet) HasLocalRootFor(string, string) bool                 { return s.local }

type testBackend struct{ fs syncpkg.FS }

func (b testBackend) FS() syncpkg.FS { return b.fs }
func (b testBackend) Close() error   { return nil }

func TestExternalFS_NilAndLocal(t *testing.T) {
	t.Parallel()
	if got := ExternalFS(nil, true, "owner", "v"); got != nil {
		t.Fatalf("nil set 应返回 nil，got %T", got)
	}
	fs := syncpkg.NewLocalFS(t.TempDir(), nil)
	set := testSet{v: volume.Volume{Name: "v"}, local: true, be: testBackend{fs: fs}}
	if got := ExternalFS(set, true, "owner", "v"); got != nil {
		t.Fatalf("本地卷应返回 nil，got %T", got)
	}
}

func TestListAll_UnsupportedCapabilityFallsBack(t *testing.T) {
	t.Parallel()
	fs := syncpkg.NewLocalFS(t.TempDir(), nil)
	set := testSet{v: volume.Volume{Name: "v"}, be: testBackend{fs: fs}}
	entries, supported, err := ListAll(context.Background(), set, true, "v", "owner")
	if err != nil || supported || entries != nil {
		t.Fatalf("无 ListAllEntries 应 unsupported: entries=%v supported=%v err=%v", entries, supported, err)
	}
}

// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// newAmbiguityEnv 构造 default(本地) + v1/v2(外部) 的多卷环境（外部卷接缝为 fakeExternalOps）。
func newAmbiguityEnv(t *testing.T, ops *fakeExternalOps) *dirsEnv {
	t.Helper()
	env := newDirsEnv(t)
	env.externalOps = ops
	env.enableVolumes(t, "default")
	env.volSet = registry.NewSet(
		[]volume.Volume{
			{Name: "default", RootDir: env.root},
			{Name: "v1", RootDir: t.TempDir()}, // 无本地 Root ⇒ 外部卷
			{Name: "v2", RootDir: t.TempDir()}, // 无本地 Root ⇒ 外部卷
		},
		map[string]*storage.Root{"default": env.volRoots["default"]}, nil, env.pools, "default")
	t.Cleanup(func() { _ = env.volSet.Close() })
	env.enableWriteDefaults()
	return env
}

// TestDeleteFile_ImplicitVolumeAmbiguousExternal 未指定 volume 且同一路径同时存在于两个
// 外部卷 ⇒ 409 要求显式 volume，且不得触碰任何卷数据（禁止任取首个删除）。
func TestDeleteFile_ImplicitVolumeAmbiguousExternal(t *testing.T) {
	t.Parallel()
	ops := &fakeExternalOps{delOK: true, statByVol: map[string]int64{"v1": 10, "v2": 10}}
	env := newAmbiguityEnv(t, ops)

	_, err := env.svc.DeleteFile(context.Background(), DeleteFileInput{
		Owner: "alice", RemotePath: "a.bin", SkipChecksumVerify: true,
	})
	var he *HTTPError
	if !errors.As(err, &he) || he.Status != 409 || he.Reason != reasonVolumeRequired {
		t.Fatalf("歧义删除应为 409/%s, got err=%v he=%+v", reasonVolumeRequired, err, he)
	}
	if !strings.Contains(he.Message, "volume") {
		t.Fatalf("提示应指路显式 volume, got %q", he.Message)
	}
	if len(ops.deletes) != 0 {
		t.Fatalf("歧义拒绝时不得调用 ExternalDelete, got %d", len(ops.deletes))
	}

	// 显式指定卷后正常删除（不受歧义检查影响）。
	if _, err := env.svc.DeleteFile(context.Background(), DeleteFileInput{
		Owner: "alice", RemotePath: "a.bin", ExplicitVol: "v1", SkipChecksumVerify: true,
	}); err != nil {
		t.Fatalf("显式卷删除失败: %v", err)
	}
	if len(ops.deletes) != 1 || ops.deletes[0].vol != "v1" {
		t.Fatalf("显式卷删除应恰好删 v1, got %+v", ops.deletes)
	}
}

// TestRenameFile_ImplicitVolumeAmbiguousExternal 未指定 volume 且源文件同时存在于两个
// 外部卷 ⇒ 409 要求显式 volume，且不得改名任何卷数据。
func TestRenameFile_ImplicitVolumeAmbiguousExternal(t *testing.T) {
	t.Parallel()
	ops := &fakeExternalOps{renOK: true, statByVol: map[string]int64{"v1": 10, "v2": 10}}
	env := newAmbiguityEnv(t, ops)

	_, err := env.svc.RenameFile(context.Background(), RenameFileInput{
		Owner: "alice", From: "a.bin", To: "b.bin",
		ExpectedChecksum: strings.Repeat("a", 64),
	})
	var he *HTTPError
	if !errors.As(err, &he) || he.Status != 409 || he.Reason != reasonVolumeRequired {
		t.Fatalf("歧义改名应为 409/%s, got err=%v he=%+v", reasonVolumeRequired, err, he)
	}
	if len(ops.renames) != 0 {
		t.Fatalf("歧义拒绝时不得调用 ExternalRename, got %v", ops.renames)
	}
}

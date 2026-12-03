// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// volume_name_diag_test.go 锁定「告警必须能定位到卷」（2026-12-04 部署实测）。
//
// 现象：`卷非空但无任何容器目录 meta 可解密` 的 ERROR 只有 `containers=N`，3 天 64 条却
// 无法判断是哪个卷；进一步发现其中一条来自**内部凭据存储**（pikpak-secrets）——它是同一个
// FS 实现、`VolumeName` 为空、也未注入上报器 ⇒ 看起来像「上报逻辑失效」，实为匿名 FS。

import (
	"testing"
)

// TestSecretdataFS_VolumeNameFromOptions VolumeName 必须可读（日志/事项靠它定位）。
func TestSecretdataFS_VolumeNameFromOptions(t *testing.T) {
	t.Parallel()
	s := &SecretdataFS{opts: Options{VolumeName: "vol-a", Algorithm: testAlgo}}
	if got := s.VolumeName(); got != "vol-a" {
		t.Fatalf("VolumeName() = %q, want vol-a", got)
	}
	if got := (&SecretdataFS{}).VolumeName(); got != "" {
		t.Fatalf("匿名 FS 应返回空卷名（不得伪造）：%q", got)
	}
	var nilFS *SecretdataFS
	if got := nilFS.VolumeName(); got != "" {
		t.Fatalf("nil FS 应安全返回空：%q", got)
	}
}

// TestUndecryptableVolumeLogArgs_CarriesVolume 告警字段必须含卷名（缺它就无法定位）。
func TestUndecryptableVolumeLogArgs_CarriesVolume(t *testing.T) {
	t.Parallel()
	args := undecryptableVolumeLogArgs("vaultlocal", 3)
	if len(args) != 4 {
		t.Fatalf("字段数应为 4（volume/值/containers/值）：%v", args)
	}
	if args[0] != "volume" || args[1] != "vaultlocal" {
		t.Fatalf("首个字段必须是卷名：%v", args)
	}
	if args[2] != "containers" || args[3] != 3 {
		t.Fatalf("必须保留 containers 字段：%v", args)
	}
}

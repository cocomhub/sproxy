// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// ad4_external_volume_test.go 锁定「显式卷唯一性查重（AD-4）在**外部卷**上生效」。
//
// 背景（2026-12-01，nightly 连续三次失败取证）：
//
//	TestOverwriteConsistencyRealVolumes/s3
//	  显式卷上同名不同内容的上传应被拒绝（AD-4 卷唯一性查重），实际成功
//
// 根因：`Handlers.volumeFileExists` 只查 `h.volSet.Root(name)`，而 `registry.Set.Root`
// **只含本地卷**（其注释明写「外部卷不在 roots」）⇒ 外部卷恒判「不存在」⇒ 显式卷上传的
// AD-4 查重对 s3/secretdata 等**完全失效**，同名不同内容被静默覆盖。
//
// 本用例用既有外部卷测试环境（`newExternalTestEnvFS`，真实 registry + opsFS 桩）直接锁契约：
// 外部卷上**已有**同 rel 时，`checkVolumeUniqueness` 必须返回 409。

import (
	"errors"
	"net"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/volume"
)

// TestAD4_ExternalVolumeConflictDetected 外部卷已有同 rel ⇒ 唯一性查重必须报冲突。
func TestAD4_ExternalVolumeConflictDetected(t *testing.T) {
	t.Parallel()
	fs := newOpsFS()
	fs.put("alice/user/dup.bin", "x") // 外部卷上已存在
	h, v := newOpsEnv(t, fs)

	view := []volume.Volume{v}
	err := h.checkVolumeUniqueness("alice", "user/dup.bin", v.Name, view)
	if err == nil {
		t.Fatalf("外部卷（%s）上已有同 rel 时 AD-4 查重必须报冲突，实际放行（会静默覆盖）", v.Name)
	}
	// checkVolumeUniqueness 返回装配层 routeError（HTTP 层再翻成 *files.HTTPError），
	// 这里断言其 status=409 即可。
	var re *routeError
	if !errors.As(err, &re) || re.status != 409 {
		t.Fatalf("期望 409 冲突，got %v", err)
	}
}

// TestAD4_ExternalVolumeAbsentIsNotConflict 外部卷上不存在 ⇒ 不报冲突（正常放行）。
func TestAD4_ExternalVolumeAbsentIsNotConflict(t *testing.T) {
	t.Parallel()
	fs := newOpsFS()
	h, v := newOpsEnv(t, fs)
	if err := h.checkVolumeUniqueness("alice", "user/new.bin", v.Name, []volume.Volume{v}); err != nil {
		t.Fatalf("外部卷上不存在的文件不应报冲突，got %v", err)
	}
}

// TestAD4_ExternalVolumeProbeFailureFailsClosed 探测失败（非「不存在」）⇒ 500 fail-closed。
func TestAD4_ExternalVolumeProbeFailureFailsClosed(t *testing.T) {
	t.Parallel()
	fs := newOpsFS()
	fs.statErr["alice/user/boom.bin"] = errors.New("probe boom")
	h, v := newOpsEnv(t, fs)
	err := h.checkVolumeUniqueness("alice", "user/boom.bin", v.Name, []volume.Volume{v})
	if err == nil {
		t.Fatalf("探测失败时不得当成「不存在」放行（应 fail-closed 报 500）")
	}
	var re *routeError
	if !errors.As(err, &re) || re.status != 500 {
		t.Fatalf("期望 500 fail-closed，got %v", err)
	}
}

// TestAD4_OtherVolumeUnreachableErrorActionable：视图里**其它卷**不可达时，AD-4 探测
// fail-closed（502）且错误必须点名卷并提供可操作提示（检查网络/凭据或删除/停用该卷）。
func TestAD4_OtherVolumeUnreachableErrorActionable(t *testing.T) {
	t.Parallel()
	fs := newOpsFS()
	h, v := newOpsEnv(t, fs)
	// 同一 owner 视图里的另一外部卷后端探测失败（网络不可达）。
	otherFS := newOpsFS()
	otherFS.statErr["alice/user/blocked.bin"] = &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("unreachable")}
	other := volume.Volume{Name: "other", Type: "ops-ext"}
	if err := h.volSet.AddExternalVolume(other, &opsBackend{fs: otherFS}); err != nil {
		t.Fatalf("AddExternalVolume(other): %v", err)
	}
	err := h.checkVolumeUniqueness("alice", "user/blocked.bin", v.Name, []volume.Volume{v, other})
	var re *routeError
	if !errors.As(err, &re) || re.status != 502 {
		t.Fatalf("期望 502（其它卷不可达 fail-closed），got %v", err)
	}
	if msg := re.msg; !strings.Contains(msg, "other") || !strings.Contains(msg, "外部存储不可达") ||
		!strings.Contains(msg, "删除/停用该卷") {
		t.Fatalf("不可达错误应点名卷并给出可操作提示，got %q", msg)
	}
}

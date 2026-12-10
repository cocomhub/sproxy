// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package media

import (
	"os/exec"
	"testing"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
)

// TestFFprobeAvailable_MatchesLookPath 锁定探测语义：
// 结果必须与 `exec.LookPath("ffprobe")` 一致（不得硬编码 true/false）。
func TestFFprobeAvailable_MatchesLookPath(t *testing.T) {
	t.Parallel()
	_, err := exec.LookPath("ffprobe")
	want := err == nil
	if got := FFprobeAvailable(); got != want {
		t.Fatalf("FFprobeAvailable()=%v want %v（应与 LookPath 一致）", got, want)
	}
}

// TestKeyframeProviderFor_KindByFFprobePresence 锁定选型：
// 无 ffprobe ⇒ 精确 `video/mp4`（go-mp4）；有 ffprobe ⇒ 通配 `video`（覆盖全容器）。
func TestKeyframeProviderFor_KindByFFprobePresence(t *testing.T) {
	t.Parallel()
	no := KeyframeProviderFor(false)
	if no.Kind != "video/mp4" || no.Manager != "go-mp4" {
		t.Fatalf("无 ffprobe 应 go-mp4 + video/mp4，得到 %+v", no)
	}
	if len(no.Fallback) != 0 {
		t.Fatalf("无 ffprobe 时不应有 fallback，得到 %d 个", len(no.Fallback))
	}

	yes := KeyframeProviderFor(true)
	if yes.Kind != "video" || yes.Manager != "ffprobe" {
		t.Fatalf("有 ffprobe 应 ffprobe + video，得到 %+v", yes)
	}
}

// TestSetKeyframeMetricHooks_NilAndFunc 锁定 hook 注入：nil 与函数都不 panic。
func TestSetKeyframeMetricHooks_NilAndFunc(t *testing.T) {
	t.Parallel()
	SetKeyframeMetricHooks(nil)
	called := false
	SetKeyframeMetricHooks(func() { called = true })
	// 清理：置回 nil，避免影响同包其它用例。
	t.Cleanup(func() { SetKeyframeMetricHooks(nil) })
	_ = called // hook 由解析器内部触发，此处只验证注入不 panic
}

// TestRegisterKeyframeProvider_Registers 锁定注册：注册后能被 shardseal 选型解析到。
//
// 用**独立的 mode/kind**（不与生产 `video-keyframe` 冲突）⇒ 不影响其它用例与全局装配。
func TestRegisterKeyframeProvider_Registers(t *testing.T) {
	t.Parallel()
	const mode, kind = "test-keyframe-mode", "test/kind"
	p := shardseal.BlockletModeProvider{Mode: mode, Kind: kind, Manager: "test-mgr"}
	RegisterKeyframeProvider(p)
	t.Cleanup(func() { shardseal.UnregisterBlockletMode(mode, kind) })

	got, err := shardseal.ResolveBlockletMode(kind)
	if err != nil {
		t.Fatalf("注册后应能解析: %v", err)
	}
	if got.Mode != mode || got.Manager != "test-mgr" {
		t.Fatalf("解析结果不符: %+v", got)
	}
}

// TestRegisterKeyframeBackends_Idempotent 锁定装配幂等：重复调用不 panic（sync.Once）。
func TestRegisterKeyframeBackends_Idempotent(t *testing.T) { // sproxy:serial: 操作包级 sync.Once + 全局注册表，与同包用例串行
	// 不能 t.Parallel：本函数操作**包级 sync.Once + 全局注册表**。
	RegisterKeyframeBackends()
	RegisterKeyframeBackends() // 第二次应被 Once 短路
	// 无论 ffprobe 是否存在，`video/mp4` 精确提供者必须已注册可解析。
	if _, err := shardseal.ResolveBlockletMode("video/mp4"); err != nil {
		t.Fatalf("装配后 video/mp4 应可解析: %v", err)
	}
}

// TestMediaKindOfDelegate_DelegatesToShardseal 锁定扩展名→媒体类型委托
// （本函数是 shardseal 的薄转发，断言两边结果一致即可，不重复枚举表）。
func TestMediaKindOfDelegate_DelegatesToShardseal(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"a.mp4", "b.mkv", "c.bin", "D.MP4", ""} {
		if got, want := MediaKindOfDelegate(name), shardseal.MediaKindOf(name); got != want {
			t.Fatalf("MediaKindOfDelegate(%q)=%q want %q", name, got, want)
		}
	}
}

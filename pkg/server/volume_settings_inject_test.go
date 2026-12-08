// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// volume_settings_inject_test.go 钉住「注入持久化后端」的三态语义（2026-12-05）。
// 真机噪声：`注入持久化后端失败 volume=mykeys`（后端未实现可选能力）每天刷 10 条 WARN。
// 约定：能力缺口 ⇒ 记一次状态、不再重试、不 WARN；真失败 ⇒ 不落缓存、下次重试、保留 WARN。

import (
	"errors"
	"sync/atomic"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/volumesettings"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// injectProbeBackend 是只实现 SettingsStoreSetter 的替身（记录调用次数与返回错误）。
type injectProbeBackend struct {
	registry.ExternalBackend
	calls atomic.Int32
	err   error
}

func (b *injectProbeBackend) SetSettingsStore(registry.SettingsStore) error {
	b.calls.Add(1)
	return b.err
}

// TestEnsureSettingsStoreInjected_UnsupportedIsTerminal 未实现 ⇒ 只尝试一次（不再重试）。
func TestEnsureSettingsStoreInjected_UnsupportedIsTerminal(t *testing.T) {
	t.Parallel()
	h := &Handlers{volumeSettings: &volumesettings.Service{}}
	be := &injectProbeBackend{err: syncpkg.ErrUnsupported}
	h.ensureSettingsStoreInjected("probe-unsupported", be)
	h.ensureSettingsStoreInjected("probe-unsupported", be)
	if got := be.calls.Load(); got != 1 {
		t.Fatalf("能力缺口应只尝试一次（后续跳过），实际 %d 次", got)
	}
	v, ok := volumesettings.StoreInjected.Load(volumesettings.InjectKey("probe-unsupported", be))
	if !ok || v != volumesettings.InjectUnsupported {
		t.Fatalf("应记录为「不支持」终态：%v %v", ok, v)
	}
}

// TestEnsureSettingsStoreInjected_RealErrorRetries 真失败 ⇒ 不落缓存（下次仍重试）。
func TestEnsureSettingsStoreInjected_RealErrorRetries(t *testing.T) {
	t.Parallel()
	h := &Handlers{volumeSettings: &volumesettings.Service{}}
	be := &injectProbeBackend{err: errors.New("state store down")}
	h.ensureSettingsStoreInjected("probe-error", be)
	h.ensureSettingsStoreInjected("probe-error", be)
	if got := be.calls.Load(); got != 2 {
		t.Fatalf("真失败必须下次重试，实际 %d 次", got)
	}
	if _, ok := volumesettings.StoreInjected.Load(volumesettings.InjectKey("probe-error", be)); ok {
		t.Fatal("真失败不得写入终态缓存")
	}
}

// TestEnsureSettingsStoreInjected_AppliedIsTerminal 注入成功 ⇒ 只调用一次。
func TestEnsureSettingsStoreInjected_AppliedIsTerminal(t *testing.T) {
	t.Parallel()
	h := &Handlers{volumeSettings: &volumesettings.Service{}}
	be := &injectProbeBackend{}
	h.ensureSettingsStoreInjected("probe-ok", be)
	h.ensureSettingsStoreInjected("probe-ok", be)
	if got := be.calls.Load(); got != 1 {
		t.Fatalf("成功后应跳过重复注入，实际 %d 次", got)
	}
}

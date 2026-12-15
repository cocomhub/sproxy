// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package chunkrepair

import (
	"context"
	"errors"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/server/issues"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// --- Enabled / Execute 的「未装配 / 未配置」判据 ---

// TestEnabled_FalseWhenNotWired 锁定 Enabled 的前置条件（缺任一 ⇒ false）。
//
// 判据：自动修复是**写数据**的动作，任何前置缺失都必须显式 false，
// 绝不能「缺配置就当能修」（会静默失败并把重试额度白白烧掉）。
func TestEnabled_FalseWhenNotWired(t *testing.T) {
	t.Parallel()
	withCfg := Deps{Cfg: func() *config.Config { c := config.Default(); c.RepairAutoBackupDir = "/bak"; return c }}
	cases := []struct {
		name string
		d    Deps
		vol  string
	}{
		{"零值 Deps", Deps{}, "v1"},
		{"缺 Cfg", Deps{VolSet: func() *registry.Set { return nil }}, "v1"},
		{"缺 VolSet", Deps{Cfg: withCfg.Cfg}, "v1"},
		{"卷名为空", withCfg, ""},
		{"未配置备份目录", Deps{Cfg: config.Default, VolSet: withCfg.VolSet}, "v1"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if Enabled(c.d, c.vol) {
				t.Fatal("前置缺失时必须 false")
			}
		})
	}
}

// TestOwnerFromRelPath 锁定索引键形态的 owner 提取（`<owner>/user/...` 才有效）。
func TestOwnerFromRelPath(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"alice/user/a.bin": "alice",
		"bob/user":         "bob",
		"user/a.bin":       "",
		"alice/cloud/a":    "",
		"bad/owner/user/x": "",
		"plain":            "",
	}
	for in, want := range cases {
		if got := ownerFromRelPath(in); got != want {
			t.Fatalf("ownerFromRelPath(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestEnabled_FalseWhenBackendLacksCapability 锁定「卷存在但后端不支持自愈 ⇒ false」。
func TestEnabled_FalseWhenBackendLacksCapability(t *testing.T) {
	t.Parallel()
	set := registry.NewSet(nil, nil, map[string]registry.ExternalBackend{"v1": &fakeBackendPlain{}}, nil, "")
	t.Cleanup(func() { _ = set.Close() })
	d := Deps{
		Cfg:    func() *config.Config { c := config.Default(); c.RepairAutoBackupDir = "/bak"; return c },
		VolSet: func() *registry.Set { return set },
	}
	if Enabled(d, "v1") {
		t.Fatal("后端不支持自愈时必须 false")
	}
}

// TestExecute_NotApplicableWhenNotWired 锁定未装配/未配置 ⇒ `issues.ErrNotApplicable`。
//
// 为什么必须这个哨兵：引擎据此**立即转人工、不消耗重试额度** ——
// 返回普通 error 会让人工介入的项被反复重试。
func TestExecute_NotApplicableWhenNotWired(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		d    Deps
	}{
		{"零值 Deps", Deps{}},
		{"缺 Cfg", Deps{VolSet: func() *registry.Set { return nil }}},
		{"缺 VolSet", Deps{Cfg: config.Default}},
		{"未配置备份目录", Deps{
			Cfg:    config.Default,
			VolSet: func() *registry.Set { return nil },
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := Execute(context.Background(), c.d, "v1", "user/a.bin")
			if !errors.Is(err, issues.ErrNotApplicable) {
				t.Fatalf("err = %v, want issues.ErrNotApplicable", err)
			}
		})
	}
}

// TestExecute_NotApplicableWhenNoSource 锁定「后端不支持 parity 且未开来源解析 ⇒ NotApplicable」。
func TestExecute_NotApplicableWhenNoSource(t *testing.T) {
	t.Parallel()
	set := registry.NewSet(nil, nil, map[string]registry.ExternalBackend{"v1": &fakeBackendPlain{}}, nil, "")
	t.Cleanup(func() { _ = set.Close() })
	d := Deps{
		Cfg:    func() *config.Config { c := config.Default(); c.RepairAutoBackupDir = "/bak"; return c },
		VolSet: func() *registry.Set { return set },
	}
	err := Execute(context.Background(), d, "v1", "user/a.bin")
	if !errors.Is(err, issues.ErrNotApplicable) {
		t.Fatalf("err = %v, want issues.ErrNotApplicable", err)
	}
}

// TestExternalBackend_NilSafe 锁定未装配卷集 ⇒ nil（不 panic）。
func TestExternalBackend_NilSafe(t *testing.T) {
	t.Parallel()
	if be := externalBackend(Deps{}, "v1"); be != nil {
		t.Fatalf("未装配应 nil, got %v", be)
	}
	if be := externalBackend(Deps{VolSet: func() *registry.Set { return nil }}, "v1"); be != nil {
		t.Fatalf("nil 卷集应 nil, got %v", be)
	}
}

// TestService_BuildDepsReflectsInjection 锁定 Service.buildDeps 把注入的卷集/配置透传。
func TestService_BuildDepsReflectsInjection(t *testing.T) {
	t.Parallel()
	set := registry.NewSet(nil, nil, nil, nil, "")
	t.Cleanup(func() { _ = set.Close() })
	s := &Service{}
	s.SetVolSet(set)
	d := s.buildDeps()
	if d.VolSet == nil || d.VolSet() != set {
		t.Fatal("buildDeps 未透传注入的卷集")
	}
	// 未注入配置指针 ⇒ Cfg() 返回 nil（不 panic）。
	if d.Cfg() != nil {
		t.Fatal("未注入配置时应返回 nil")
	}
}

// TestService_ChunkMissingAutoRepairEnabled_NilSafe 锁定零值 Service 的 false 契约。
func TestService_ChunkMissingAutoRepairEnabled_NilSafe(t *testing.T) {
	t.Parallel()
	var nils *Service
	if nils.ChunkMissingAutoRepairEnabled("v1") {
		t.Fatal("nil Service 必须 false")
	}
	if (&Service{}).ChunkMissingAutoRepairEnabled("v1") {
		t.Fatal("零值 Service 必须 false（未注入配置）")
	}
}

// TestService_RepairChunkMissing_NotApplicable 锁定未装配 ⇒ ErrNotApplicable（不是普通 error）。
func TestService_RepairChunkMissing_NotApplicable(t *testing.T) {
	t.Parallel()
	var nils *Service
	if err := nils.RepairChunkMissing(context.Background(), "v1", "user/a.bin"); !errors.Is(err, issues.ErrNotApplicable) {
		t.Fatalf("nil Service err = %v, want ErrNotApplicable", err)
	}
	if err := (&Service{}).RepairChunkMissing(context.Background(), "v1", "user/a.bin"); !errors.Is(err, issues.ErrNotApplicable) {
		t.Fatalf("零值 Service err = %v, want ErrNotApplicable", err)
	}
}

// TestEnabled_TrueForParityRepairer 锁定实现 ChunkParityRepairer 的后端 ⇒ true。
func TestEnabled_TrueForParityRepairer(t *testing.T) {
	t.Parallel()
	set := registry.NewSet(nil, nil, map[string]registry.ExternalBackend{
		"v1": &fakeBackendWithParityRepair{fakeParityRepairer: &fakeParityRepairer{}},
	}, nil, "")
	t.Cleanup(func() { _ = set.Close() })
	d := Deps{
		Cfg:    func() *config.Config { c := config.Default(); c.RepairAutoBackupDir = "/bak"; return c },
		VolSet: func() *registry.Set { return set },
	}
	if !Enabled(d, "v1") {
		t.Fatal("实现 ChunkParityRepairer 的后端应为 true")
	}
}

// TestExecute_UsesParityWhenCapable 锁定 Execute 优先走 parity 并把备份目录透传。
func TestExecute_UsesParityWhenCapable(t *testing.T) {
	t.Parallel()
	pr := &fakeParityRepairer{}
	set := registry.NewSet(nil, nil, map[string]registry.ExternalBackend{
		"v1": &fakeBackendWithParityRepair{fakeParityRepairer: pr},
	}, nil, "")
	t.Cleanup(func() { _ = set.Close() })
	d := Deps{
		Cfg:    func() *config.Config { c := config.Default(); c.RepairAutoBackupDir = "/bak"; return c },
		VolSet: func() *registry.Set { return set },
	}
	if err := Execute(context.Background(), d, "v1", "user/a.bin"); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if pr.parityCalls != 1 {
		t.Fatalf("parity 调用次数 = %d, want 1", pr.parityCalls)
	}
}

// TestEnabled_OwnerScopedSameNameCandidates 跨 owner 同名用户卷：Enabled 应检查全部候选卷
// （任一具备自愈能力即可），Execute 按 rel owner 命中对应后端。
func TestEnabled_OwnerScopedSameNameCandidates(t *testing.T) {
	t.Parallel()
	pr := &fakeParityRepairer{}
	set := registry.NewSet(nil, nil, nil, nil, "")
	t.Cleanup(func() { _ = set.Close() })
	if err := set.AddExternalVolume(volume.Volume{Name: "shared", Owner: "alice", Type: "secretdata"},
		&fakeBackendWithParityRepair{fakeParityRepairer: pr}); err != nil {
		t.Fatalf("AddExternalVolume(alice): %v", err)
	}
	if err := set.AddExternalVolume(volume.Volume{Name: "shared", Owner: "bob", Type: "secretdata"},
		&fakeBackendPlain{}); err != nil {
		t.Fatalf("AddExternalVolume(bob): %v", err)
	}
	d := Deps{
		Cfg:    func() *config.Config { c := config.Default(); c.RepairAutoBackupDir = "/bak"; return c },
		VolSet: func() *registry.Set { return set },
	}
	if !Enabled(d, "shared") {
		t.Fatal("同名候选中任一支持 parity 应 Enabled=true")
	}
	if err := Execute(context.Background(), d, "shared", "alice/user/a.bin"); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if pr.parityCalls != 1 {
		t.Fatalf("应按 alice owner 命中 parity 后端 1 次，got %d", pr.parityCalls)
	}
}

// TestExecute_ParityFailureWithoutResolveSourceReturnsError 锁定「parity 失败且未开来源解析 ⇒ 直接返回错误」。
func TestExecute_ParityFailureWithoutResolveSourceReturnsError(t *testing.T) {
	t.Parallel()
	set := registry.NewSet(nil, nil, map[string]registry.ExternalBackend{
		"v1": &fakeBackendWithParityRepair{
			fakeParityRepairer: &fakeParityRepairer{},
			parityURL:          &fakeParityRepairerErr{err: errors.New("boom")},
		},
	}, nil, "")
	t.Cleanup(func() { _ = set.Close() })
	d := Deps{
		Cfg:    func() *config.Config { c := config.Default(); c.RepairAutoBackupDir = "/bak"; return c },
		VolSet: func() *registry.Set { return set },
	}
	if err := Execute(context.Background(), d, "v1", "user/a.bin"); err == nil {
		t.Fatal("parity 失败且未开来源解析时必须返回错误（不能伪装成功）")
	}
}

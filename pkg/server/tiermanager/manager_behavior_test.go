// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package tiermanager

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/testutil"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// rec 记录一次降级迁移。
type rec struct {
	owner, rel, from, to string
}

// fixture 组装「hot + cold 两卷」的 Manager（全部 Deps 用记录式替身）。
type fixture struct {
	m        *Manager
	set      *registry.Set
	mu       sync.Mutex
	moves    []rec
	files    map[string][]FileEntry // vol → 文件
	failMove bool
}

func newFixture(t *testing.T, policy config.TierPolicyConfig, vols ...volume.Volume) *fixture {
	t.Helper()
	set := registry.NewSet(vols, nil, nil, nil, vols[0].Name)
	t.Cleanup(func() { _ = set.Close() })

	f := &fixture{set: set, files: map[string][]FileEntry{}}
	f.m = New(Deps{
		VolSet:     func() *registry.Set { return set },
		TierPolicy: func() config.TierPolicyConfig { return policy },
		Config:     config.Default,
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
		MoveFile: func(_ *http.Request, owner, relName, fromVol, toVol string) (int, Resp) {
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.failMove {
				return http.StatusInternalServerError, Resp{Message: "move failed"}
			}
			f.moves = append(f.moves, rec{owner: owner, rel: relName, from: fromVol, to: toVol})
			return http.StatusOK, Resp{Success: true}
		},
		ListUserFiles: func(volName, owner string) ([]FileEntry, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.files[volName], nil
		},
		RecordAudit: func(context.Context, Event) {},
	}, time.Minute)
	return f
}

// TestColdVolumes_FiltersLocalAndTier 锁定 cold 卷筛选：只取本地 + tier=cold。
func TestColdVolumes_FiltersLocalAndTier(t *testing.T) {
	t.Parallel()
	f := newFixture(t, config.TierPolicyConfig{},
		volume.Volume{Name: "hot1", Type: volume.TypeLocal, Tier: "hot"},
		volume.Volume{Name: "cold1", Type: volume.TypeLocal, Tier: "cold"},
		volume.Volume{Name: "ext1", Type: "ops-ext", Tier: "cold"}, // 外部卷不参与
	)
	got := f.m.coldVolumes()
	if len(got) != 1 || got[0] != "cold1" {
		t.Fatalf("ColdVolumes=%v want [cold1]", got)
	}
}

// TestPickColdTarget_ExcludesSource 锁定「目标必须是 cold 且不是源卷」。
func TestPickColdTarget_ExcludesSource(t *testing.T) {
	t.Parallel()
	f := newFixture(t, config.TierPolicyConfig{},
		volume.Volume{Name: "hot1", Type: volume.TypeLocal, Tier: "hot"},
		volume.Volume{Name: "cold1", Type: volume.TypeLocal, Tier: "cold"},
	)
	if got := f.m.PickColdTarget("anonymous", "hot1"); got != "cold1" {
		t.Fatalf("PickColdTarget=%q want cold1", got)
	}
	// 源卷本身是 cold ⇒ 不得选自己。
	if got := f.m.PickColdTarget("anonymous", "cold1"); got != "" {
		t.Fatalf("不得把 cold 卷自身作为降级目标，得到 %q", got)
	}
}

// TestScanOnce_DisabledByZeroInterval 锁定 policy.Interval<=0 ⇒ 不扫描（防御）。
func TestScanOnce_DisabledByZeroInterval(t *testing.T) {
	t.Parallel()
	f := newFixture(t, config.TierPolicyConfig{Interval: 0},
		volume.Volume{Name: "hot1", Type: volume.TypeLocal, Tier: "hot"},
		volume.Volume{Name: "cold1", Type: volume.TypeLocal, Tier: "cold"},
	)
	f.files["hot1"] = []FileEntry{{RelName: "a.bin", Size: 1 << 20, MTime: time.Now().Add(-48 * time.Hour)}}
	f.m.ScanOnce()
	if len(f.moves) != 0 {
		t.Fatalf("未启用不应迁移，得到 %v", f.moves)
	}
}

// TestScanOnce_NoColdNoWarm 锁定「无 cold 也无 warm ⇒ 无处分层，直接返回」。
func TestScanOnce_NoColdNoWarm(t *testing.T) {
	t.Parallel()
	f := newFixture(t, config.TierPolicyConfig{Interval: time.Minute},
		volume.Volume{Name: "hot1", Type: volume.TypeLocal, Tier: "hot"},
		volume.Volume{Name: "hot2", Type: volume.TypeLocal, Tier: "hot"},
	)
	f.m.ScanOnce()
	if len(f.moves) != 0 {
		t.Fatalf("无 cold/warm 不应迁移，得到 %v", f.moves)
	}
}

// TestScanOnce_HotDowngradesOldBigFile 锁定主路径：hot 卷的「够旧 + 够大」文件迁到 cold。
func TestScanOnce_HotDowngradesOldBigFile(t *testing.T) {
	t.Parallel()
	policy := config.TierPolicyConfig{
		Interval:   time.Minute,
		MaxAgeHot:  time.Hour,
		MinSizeHot: 1024,
	}
	f := newFixture(t, policy,
		volume.Volume{Name: "hot1", Type: volume.TypeLocal, Tier: "hot"},
		volume.Volume{Name: "cold1", Type: volume.TypeLocal, Tier: "cold"},
	)
	f.files["hot1"] = []FileEntry{
		{RelName: "old-big.bin", Size: 1 << 20, MTime: time.Now().Add(-48 * time.Hour)},
		{RelName: "fresh.bin", Size: 1 << 20, MTime: time.Now()},                 // 不够旧
		{RelName: "small.txt", Size: 10, MTime: time.Now().Add(-48 * time.Hour)}, // 不够大
	}
	f.m.ScanOnce()

	if len(f.moves) != 1 {
		t.Fatalf("应只迁移 old-big.bin，得到 %v", f.moves)
	}
	got := f.moves[0]
	if got.rel != "old-big.bin" || got.from != "hot1" || got.to != "cold1" {
		t.Fatalf("迁移目标不符: %+v", got)
	}
	if got.owner != "anonymous" {
		t.Fatalf("owner 应归一为 anonymous，得到 %q", got.owner)
	}
}

// TestScanOnce_MoveFailureDoesNotAbort 锁定单文件移动失败不中断整轮（best-effort）。
func TestScanOnce_MoveFailureDoesNotAbort(t *testing.T) {
	t.Parallel()
	policy := config.TierPolicyConfig{Interval: time.Minute, MaxAgeHot: time.Hour, MinSizeHot: 1024}
	f := newFixture(t, policy,
		volume.Volume{Name: "hot1", Type: volume.TypeLocal, Tier: "hot"},
		volume.Volume{Name: "cold1", Type: volume.TypeLocal, Tier: "cold"},
	)
	f.failMove = true
	f.files["hot1"] = []FileEntry{
		{RelName: "a.bin", Size: 1 << 20, MTime: time.Now().Add(-48 * time.Hour)},
		{RelName: "b.bin", Size: 1 << 20, MTime: time.Now().Add(-48 * time.Hour)},
	}
	f.m.ScanOnce() // 不应 panic；失败只记日志
	if len(f.moves) != 0 {
		t.Fatalf("移动失败不应记录成功，得到 %v", f.moves)
	}
}

// TestScanOnce_WarmDowngradesToCold 锁定 warm→cold 二级降级链。
func TestScanOnce_WarmDowngradesToCold(t *testing.T) {
	t.Parallel()
	policy := config.TierPolicyConfig{
		Interval:    time.Minute,
		MaxAgeWarm:  time.Hour,
		MinSizeWarm: 1024,
	}
	f := newFixture(t, policy,
		volume.Volume{Name: "warm1", Type: volume.TypeLocal, Tier: "warm"},
		volume.Volume{Name: "cold1", Type: volume.TypeLocal, Tier: "cold"},
	)
	f.files["warm1"] = []FileEntry{
		{RelName: "old.bin", Size: 1 << 20, MTime: time.Now().Add(-48 * time.Hour)},
	}
	f.m.ScanOnce()

	if len(f.moves) != 1 || f.moves[0].from != "warm1" || f.moves[0].to != "cold1" {
		t.Fatalf("warm→cold 迁移不符: %v", f.moves)
	}
}

// TestTierThresholds_PerTier 锁定阈值按来源档位选择（hot / warm 各一套）。
func TestTierThresholds_PerTier(t *testing.T) {
	t.Parallel()
	policy := config.TierPolicyConfig{
		MaxAgeHot: time.Hour, MinSizeHot: 100,
		MaxAgeWarm: 2 * time.Hour, MinSizeWarm: 200,
	}
	age, size := tierThresholds(policy, "hot")
	if age != time.Hour || size != 100 {
		t.Fatalf("hot 阈值 = (%v,%v)", age, size)
	}
	age, size = tierThresholds(policy, "warm")
	if age != 2*time.Hour || size != 200 {
		t.Fatalf("warm 阈值 = (%v,%v)", age, size)
	}
}

// TestManager_RunStopsOnClose 锁定生命周期：Close 后 Run 退出（不泄漏 goroutine）。
func TestManager_RunStopsOnClose(t *testing.T) {
	t.Parallel()
	f := newFixture(t, config.TierPolicyConfig{Interval: 10 * time.Millisecond},
		volume.Volume{Name: "hot1", Type: volume.TypeLocal, Tier: "hot"},
		volume.Volume{Name: "cold1", Type: volume.TypeLocal, Tier: "cold"},
	)
	// ticker 间隔调短（默认夹具 1 分钟，首轮 tick 太慢）。
	f.m.interval = 10 * time.Millisecond
	// 用「首轮已运行」信号替代 sleep（R14 睡眠棘轮：测试零 sleep）。
	first := make(chan struct{})
	var once sync.Once
	f.m.d.ListUserFiles = func(volName, owner string) ([]FileEntry, error) {
		once.Do(func() { close(first) })
		return nil, nil
	}
	done := make(chan struct{})
	go func() { f.m.Run(context.Background()); close(done) }()
	select {
	case <-first:
	case <-time.After(testutil.ScaleTimeout(5 * time.Second)):
		t.Fatal("Manager 未在预期时间内运行首轮")
	}
	f.m.Close()
	select {
	case <-done:
	case <-time.After(testutil.ScaleTimeout(2 * time.Second)):
		t.Fatal("Close 后 Run 应及时退出")
	}
}

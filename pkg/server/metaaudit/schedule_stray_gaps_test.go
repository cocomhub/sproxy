// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package metaaudit

// schedule_stray_gaps_test.go 补 `schedule.go` 的生产适配器与注册成功路径，以及
// `stray_preview.go` 的候选解析/预检全部分支（此前 `setMetaAuditLister.Names`/`UserFS` 0%、
// `RegisterMetaAuditTask` 22.2%、`resolveStrayBackend` 52.4%、`PreviewStrayMetaReclaim` 64.3%）：
//
//   - `setMetaAuditLister` 适配 registry.Set：`Names` 跳过空名、`UserFS` 走 `VolumeView`；
//   - `RegisterMetaAuditTask`：装配成功注册 `meta-audit`（重复注册报错），Run 闭包真跑
//     `auditVolumesOnce`；全部卷不支持（Volumes==0）时静默返回；
//   - `resolveStrayBackend`：actor owner 优先 → 全局 → 唯一候选 → 多候选中**恰有一个**
//     `StrayMetaReclaimer` → 否则 fail-closed（0 个 / 多个 / 缺后端 各自明确报错）；
//   - `PreviewStrayMetaReclaim`：nil 卷集 / 非回收后端 / 回收报错 / Candidates==0（空串）/
//     Candidates>0 摘要含数量与卷名；且**恒为 dry-run**（backupDir 空）。

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/server/scheduler"
	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/testutil"
	"github.com/cocomhub/sproxy/pkg/volume"
	volreg "github.com/cocomhub/sproxy/pkg/volume/registry"
)

// discardLogger 返回丢弃输出的测试日志器。
func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// auditBackend 是只暴露给定 FS 的最小 ExternalBackend。
type auditBackend struct{ fs syncpkg.FS }

func (b auditBackend) FS() syncpkg.FS { return b.fs }
func (b auditBackend) Close() error   { return nil }

// TestSetMetaAuditLister_NamesAndUserFS：适配器枚举卷（跳过空名）与用户视图解析。
func TestSetMetaAuditLister_NamesAndUserFS(t *testing.T) {
	t.Parallel()
	set := volreg.NewSet(
		[]volume.Volume{{Name: "v1", Type: "x"}, {Name: "v2", Type: "y"}, {Name: "", Type: "z"}}, // 空名必须被跳过
		nil,
		map[string]volreg.ExternalBackend{"v1": auditBackend{fs: &auditFS{}}, "v2": auditBackend{fs: plainFS{}}},
		nil, "v1")
	t.Cleanup(func() { _ = set.Close() })
	l := setMetaAuditLister{set: set}
	names := l.Names()
	if len(names) != 2 || names[0] != "v1" || names[1] != "v2" {
		t.Fatalf("Names 应返回 v1,v2（跳过空名），got %v", names)
	}
	if fs, ok := l.UserFS("v1"); !ok || fs == nil {
		t.Fatalf("UserFS(v1) 应命中: ok=%v", ok)
	}
	if fs, ok := l.UserFS("ghost"); ok || fs != nil {
		t.Fatalf("未知卷 UserFS 应 (nil,false)，got ok=%v fs=%v", ok, fs)
	}
}

// TestRegisterMetaAuditTask_SuccessAndRunClosure：成功注册 meta-audit（重复注册报错），
// Run 闭包真跑审计；全部卷不支持时静默（Volumes==0 分支）。
func TestRegisterMetaAuditTask_SuccessAndRunClosure(t *testing.T) {
	t.Parallel()

	// 依赖缺失/间隔非法 ⇒ 不注册（返回 nil）。
	if err := New(Deps{}).RegisterMetaAuditTask(time.Minute); err != nil {
		t.Fatalf("nil 依赖应返回 nil: %v", err)
	}
	schedOnly := scheduler.NewScheduler(discardLogger())
	t.Cleanup(schedOnly.Stop)
	if err := New(Deps{Scheduler: func() *scheduler.Scheduler { return schedOnly }}).RegisterMetaAuditTask(time.Minute); err != nil {
		t.Fatalf("无 VolSet 应返回 nil: %v", err)
	}
	if err := New(Deps{Scheduler: func() *scheduler.Scheduler { return schedOnly }, VolSet: func() *volreg.Set { return nil }}).RegisterMetaAuditTask(0); err != nil {
		t.Fatalf("interval<=0 应返回 nil: %v", err)
	}
	if err := New(Deps{Scheduler: func() *scheduler.Scheduler { return schedOnly }, VolSet: func() *volreg.Set { return nil }}).RegisterMetaAuditTask(time.Minute); err != nil {
		t.Fatalf("VolSet 返回 nil 应返回 nil: %v", err)
	}

	// 正常装配：注册 meta-audit，Run 闭包周期执行审计。
	fs := &auditFS{report: syncpkg.MetaAuditReport{}}
	set := volreg.NewSet([]volume.Volume{{Name: "v1", Type: volume.TypeLocal}}, nil, nil, nil, "v1")
	t.Cleanup(func() { _ = set.Close() })
	if err := set.RegisterStorageVolume(&auditVolume{name: "v1", fs: fs}); err != nil {
		t.Fatalf("RegisterStorageVolume: %v", err)
	}
	sched := scheduler.NewScheduler(discardLogger())
	t.Cleanup(sched.Stop)
	svc := New(Deps{
		VolSet:    func() *volreg.Set { return set },
		Scheduler: func() *scheduler.Scheduler { return sched },
		Logger:    discardLogger(),
	})
	if err := svc.RegisterMetaAuditTask(20 * time.Millisecond); err != nil {
		t.Fatalf("RegisterMetaAuditTask: %v", err)
	}
	if err := svc.RegisterMetaAuditTask(20 * time.Millisecond); err == nil {
		t.Fatal("重复注册 meta-audit 应报错")
	}
	sched.Start()
	if !testutil.WaitForBool(testutil.ScaleTimeout(5*time.Second), func() bool { return fs.auditCount() >= 1 }) {
		t.Fatal("周期任务 Run 闭包未执行审计")
	}
	sched.Stop()

	// 全部卷不支持（不含 MetaAuditor）也能正常注册（周期任务容忍空审计）。
	plainSet := volreg.NewSet([]volume.Volume{{Name: "p1", Type: "x"}}, nil,
		map[string]volreg.ExternalBackend{"p1": auditBackend{fs: plainFS{}}}, nil, "p1")
	t.Cleanup(func() { _ = plainSet.Close() })
	sched2 := scheduler.NewScheduler(discardLogger())
	t.Cleanup(sched2.Stop)
	svc2 := New(Deps{
		VolSet:    func() *volreg.Set { return plainSet },
		Scheduler: func() *scheduler.Scheduler { return sched2 },
	})
	if err := svc2.RegisterMetaAuditTask(10 * time.Millisecond); err != nil {
		t.Fatalf("RegisterMetaAuditTask(plain): %v", err)
	}
}

// errStrayBackend 在 fakeStrayReclaimer 基础上让回收报错。
type errStrayBackend struct {
	*fakeStrayReclaimer
	err error
}

func (e *errStrayBackend) ReclaimStrayMetas(context.Context, string, bool) (volreg.StrayReclaimReport, error) {
	return volreg.StrayReclaimReport{}, e.err
}

// TestPreviewStrayMetaReclaim_AllBranches：预检入口与候选解析的全部分支。
func TestPreviewStrayMetaReclaim_AllBranches(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// nil 卷集 ⇒ 明确错误。
	if _, err := PreviewStrayMetaReclaim(ctx, nil, "v1"); err == nil || !strings.Contains(err.Error(), "卷集合未装配") {
		t.Fatalf("nil 卷集应报错，got %v", err)
	}

	// 全局外部卷：Candidates==0 ⇒ 空串（无预检摘要 = 事项可能已失效）。
	beZero := &fakeStrayReclaimer{report: volreg.StrayReclaimReport{Candidates: 0}}
	setZero := volreg.NewSet([]volume.Volume{{Name: "v1", Type: "x"}}, nil,
		map[string]volreg.ExternalBackend{"v1": beZero}, nil, "v1")
	t.Cleanup(func() { _ = setZero.Close() })
	if s, err := PreviewStrayMetaReclaim(ctx, setZero, "v1"); err != nil || s != "" {
		t.Fatalf("Candidates==0 应返回空串: s=%q err=%v", s, err)
	}
	if dry, bdir := beZero.snapshot(); !dry || bdir != "" {
		t.Fatalf("预检必须 dry-run 且无备份目录: dry=%v backupDir=%q", dry, bdir)
	}

	// Candidates>0 ⇒ 摘要含数量与卷名。
	beMany := &fakeStrayReclaimer{report: volreg.StrayReclaimReport{Candidates: 3}}
	setMany := volreg.NewSet([]volume.Volume{{Name: "v1", Type: "x"}}, nil,
		map[string]volreg.ExternalBackend{"v1": beMany}, nil, "v1")
	t.Cleanup(func() { _ = setMany.Close() })
	s, err := PreviewStrayMetaReclaim(ctx, setMany, "v1")
	if err != nil || !strings.Contains(s, "预检发现 3 个索引外 meta 可回收") || !strings.Contains(s, "v1") {
		t.Fatalf("摘要不符: s=%q err=%v", s, err)
	}

	// 卷不存在 ⇒ 明确错误。
	if _, err := PreviewStrayMetaReclaim(ctx, setMany, "nope"); err == nil || !strings.Contains(err.Error(), "不存在") {
		t.Fatalf("未知卷应报错，got %v", err)
	}

	// 后端存在但不支持回收 ⇒ 明确错误（不是「无候选」）。
	setPlain := volreg.NewSet([]volume.Volume{{Name: "v1", Type: "x"}}, nil,
		map[string]volreg.ExternalBackend{"v1": plainBackend{}}, nil, "v1")
	t.Cleanup(func() { _ = setPlain.Close() })
	if _, err := PreviewStrayMetaReclaim(ctx, setPlain, "v1"); err == nil || !strings.Contains(err.Error(), "不支持回收索引外 meta") {
		t.Fatalf("非回收后端应报不支持，got %v", err)
	}

	// 回收报错 ⇒ 原样上抛。
	beErr := &errStrayBackend{fakeStrayReclaimer: &fakeStrayReclaimer{}, err: errors.New("扫描失败")}
	setErr := volreg.NewSet([]volume.Volume{{Name: "v1", Type: "x"}}, nil,
		map[string]volreg.ExternalBackend{"v1": beErr}, nil, "v1")
	t.Cleanup(func() { _ = setErr.Close() })
	if _, err := PreviewStrayMetaReclaim(ctx, setErr, "v1"); !errors.Is(err, beErr.err) {
		t.Fatalf("回收错误应原样上抛，got %v", err)
	}

	// actor owner 优先：alice 的同名卷后端按 owner 维度解析。
	beAlice := &fakeStrayReclaimer{report: volreg.StrayReclaimReport{Candidates: 1}}
	setActor := volreg.NewSet(nil, nil, nil, nil, "")
	t.Cleanup(func() { _ = setActor.Close() })
	if aerr := setActor.AddExternalVolume(volume.Volume{Name: "dup", Owner: "alice", Type: "x"}, beAlice); aerr != nil {
		t.Fatalf("AddExternalVolume(alice/dup): %v", aerr)
	}
	actx := authn.WithActor(ctx, storage.NormalizeOwner("alice"))
	if s, err := PreviewStrayMetaReclaim(actx, setActor, "dup"); err != nil || !strings.Contains(s, "预检发现 1 个") {
		t.Fatalf("应选 actor owner 的后端（Candidates=1）: s=%q err=%v", s, err)
	}

	// 无 actor：唯一候选（owner=bob 的同名卷）⇒ 可解析。
	beBob := &fakeStrayReclaimer{report: volreg.StrayReclaimReport{Candidates: 2}}
	setSingle := volreg.NewSet(nil, nil, nil, nil, "")
	t.Cleanup(func() { _ = setSingle.Close() })
	if aerr := setSingle.AddExternalVolume(volume.Volume{Name: "only", Owner: "bob", Type: "x"}, beBob); aerr != nil {
		t.Fatalf("AddExternalVolume(bob/only): %v", aerr)
	}
	if s, err := PreviewStrayMetaReclaim(ctx, setSingle, "only"); err != nil || !strings.Contains(s, "预检发现 2 个") {
		t.Fatalf("唯一候选应可解析: s=%q err=%v", s, err)
	}

	// 唯一候选但后端未装配 ⇒ 明确错误。
	setNoBe := volreg.NewSet([]volume.Volume{{Name: "only", Owner: "bob", Type: "x"}}, nil, nil, nil, "only")
	t.Cleanup(func() { _ = setNoBe.Close() })
	if _, err := PreviewStrayMetaReclaim(ctx, setNoBe, "only"); err == nil || !strings.Contains(err.Error(), "不存在或未装配后端") {
		t.Fatalf("缺后端应报错，got %v", err)
	}

	// 多候选：恰有一个实现 StrayMetaReclaimer ⇒ 选它（Candidates=4）。
	beCap := &fakeStrayReclaimer{report: volreg.StrayReclaimReport{Candidates: 4}}
	setMultiOne := volreg.NewSet(nil, nil, nil, nil, "")
	t.Cleanup(func() { _ = setMultiOne.Close() })
	if aerr := setMultiOne.AddExternalVolume(volume.Volume{Name: "multi", Owner: "a", Type: "x"}, beCap); aerr != nil {
		t.Fatalf("AddExternalVolume(a/multi): %v", aerr)
	}
	if aerr := setMultiOne.AddExternalVolume(volume.Volume{Name: "multi", Owner: "b", Type: "x"}, plainBackend{}); aerr != nil {
		t.Fatalf("AddExternalVolume(b/multi): %v", aerr)
	}
	if s, err := PreviewStrayMetaReclaim(ctx, setMultiOne, "multi"); err != nil || !strings.Contains(s, "预检发现 4 个") {
		t.Fatalf("多候选中唯一可回收者应被选中: s=%q err=%v", s, err)
	}

	// 多候选：全部不具备回收能力 ⇒ fail-closed 明确错误（不任取其一）。
	setMultiNone := volreg.NewSet(nil, nil, nil, nil, "")
	t.Cleanup(func() { _ = setMultiNone.Close() })
	for _, owner := range []string{"a", "b"} {
		if aerr := setMultiNone.AddExternalVolume(volume.Volume{Name: "multi", Owner: owner, Type: "x"}, plainBackend{}); aerr != nil {
			t.Fatalf("AddExternalVolume(%s/multi): %v", owner, aerr)
		}
	}
	if _, err := PreviewStrayMetaReclaim(ctx, setMultiNone, "multi"); err == nil || !strings.Contains(err.Error(), "存在多个同名候选") {
		t.Fatalf("多候选无能力者应 fail-closed，got %v", err)
	}
}

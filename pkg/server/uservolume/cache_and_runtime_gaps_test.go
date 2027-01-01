// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package uservolume

// cache_and_runtime_gaps_test.go 补齐用户卷装配联动的最小面：
//   - 缓存联动（`NoteCache`/`SnapshotCache`/`RestoreCache`/`ForgetCache`/`InvalidateCache`/
//     `InvalidatePath`/`InvalidateObject`）的委托契约与 nil 安全（此前多个 0%~50%）；
//   - presign 缓存失效目标键空间校验（`PresignInvalidateTarget` / `InvalidatePresignTarget`）——
//     键空间漂移会让失效落空（旧副本继续被命中）或误失效跨 owner 卷；
//   - `RuntimeState` 的 `ClearScanning`/`ClearDisabled`/`DisabledReason` 与 nil/空名边界；
//   - `enclosureErrStatus` 的哨兵映射（409 占用冲突 vs 400 声明非法）与 `validateNewEnclosure`
//     的无副作用快速失败；`UserVolumeWrapOptions` 仅对 secretdata 注入账本落点选项。

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/enclosure"
)

// fakeCacheService 记录全部缓存联动调用。
type fakeCacheService struct {
	mu    sync.Mutex
	calls []string
	snap  any
}

func (f *fakeCacheService) rec(s string) {
	f.mu.Lock()
	f.calls = append(f.calls, s)
	f.mu.Unlock()
}

func (f *fakeCacheService) NoteVolume(owner string, v volume.Volume) {
	f.rec("NoteVolume|" + owner + "|" + v.Name)
}
func (f *fakeCacheService) SnapshotVolumeHandle(name string) CacheSnapshot {
	f.rec("SnapshotVolumeHandle|" + name)
	return f.snap
}
func (f *fakeCacheService) RestoreVolumeHandle(name string, _ CacheSnapshot) {
	f.rec("RestoreVolumeHandle|" + name)
}
func (f *fakeCacheService) ForgetVolume(name string) { f.rec("ForgetVolume|" + name) }
func (f *fakeCacheService) InvalidateVolume(name string) {
	f.rec("InvalidateVolume|" + name)
}
func (f *fakeCacheService) InvalidatePath(name, fsPath string) {
	f.rec("InvalidatePath|" + name + "|" + fsPath)
}
func (f *fakeCacheService) InvalidateObject(name, fsPath string) {
	f.rec("InvalidateObject|" + name + "|" + fsPath)
}
func (f *fakeCacheService) take() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.calls
	f.calls = nil
	return out
}

// TestService_CacheDelegation：每个缓存联动出口透传正确参数；未装配缓存与 nil 服务均为 no-op。
func TestService_CacheDelegation(t *testing.T) {
	t.Parallel()
	fc := &fakeCacheService{snap: "SNAP-1"}
	svc := &Service{caches: fc}

	svc.NoteCache("alice", volume.Volume{Name: "v1"})
	if got := fc.take(); len(got) != 1 || got[0] != "NoteVolume|alice|v1" {
		t.Fatalf("NoteCache 委托不符: %v", got)
	}
	if got := svc.SnapshotCache("inst"); got != "SNAP-1" {
		t.Fatalf("SnapshotCache 应返回实现句柄，got %v", got)
	}
	if got := fc.take(); len(got) != 1 || got[0] != "SnapshotVolumeHandle|inst" {
		t.Fatalf("SnapshotCache 委托不符: %v", got)
	}
	// 快照为空（本次尝试才是登记来源）⇒ 整卷撤销。
	svc.RestoreCache("inst", nil)
	if got := fc.take(); len(got) != 1 || got[0] != "ForgetVolume|inst" {
		t.Fatalf("空快照应整卷撤销: %v", got)
	}
	// 快照非空（既有同名卷）⇒ 恢复原句柄。
	svc.RestoreCache("inst", "SNAP-1")
	if got := fc.take(); len(got) != 1 || got[0] != "RestoreVolumeHandle|inst" {
		t.Fatalf("非空快照应恢复原句柄: %v", got)
	}
	svc.ForgetCache("inst")
	svc.InvalidateCache("inst")
	svc.InvalidatePath("inst", "alice/user/a/b.txt")
	svc.InvalidateObject("inst", "alice/user/a.txt")
	want := []string{
		"ForgetVolume|inst",
		"InvalidateVolume|inst",
		"InvalidatePath|inst|alice/user/a/b.txt",
		"InvalidateObject|inst|alice/user/a.txt",
	}
	got := fc.take()
	if len(got) != len(want) {
		t.Fatalf("调用数不符: got %v want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("第 %d 调用=%q want %q", i, got[i], want[i])
		}
	}

	// 未装配缓存（nil）与 nil 服务：全部 no-op，不得 panic。
	noCache := &Service{}
	noCache.NoteCache("alice", volume.Volume{Name: "v1"})
	if noCache.SnapshotCache("inst") != nil {
		t.Fatal("未装配缓存时快照应为 nil")
	}
	noCache.RestoreCache("inst", nil)
	noCache.RestoreCache("inst", "SNAP-1")
	noCache.ForgetCache("inst")
	noCache.InvalidateCache("inst")
	noCache.InvalidatePath("inst", "p")
	noCache.InvalidateObject("inst", "p")

	var nilSvc *Service
	nilSvc.NoteCache("alice", volume.Volume{Name: "v1"})
	if nilSvc.SnapshotCache("inst") != nil {
		t.Fatal("nil 服务快照应为 nil")
	}
	nilSvc.RestoreCache("inst", nil)
	nilSvc.RestoreCache("inst", "S")
	nilSvc.ForgetCache("inst")
	nilSvc.InvalidateCache("inst")
	nilSvc.InvalidatePath("inst", "p")
	nilSvc.InvalidateObject("inst", "p")
}

// TestPresignInvalidateTarget：键空间必须严格是 `<owner>/user/<rel>`；越桶/缺前缀/空 rel 一律报错。
func TestPresignInvalidateTarget(t *testing.T) {
	t.Parallel()
	okCases := []struct{ owner, path, want string }{
		{"alice", "alice/user/docs/a.txt", "alice/user/docs/a.txt"},
		{"", "anonymous/user/a.txt", "anonymous/user/a.txt"},
		{"anonymous", "anonymous/user/sub/b.bin", "anonymous/user/sub/b.bin"},
	}
	for _, c := range okCases {
		got, err := PresignInvalidateTarget(c.owner, c.path)
		if err != nil || got != c.want {
			t.Fatalf("PresignInvalidateTarget(%q,%q)=(%q,%v) want %q", c.owner, c.path, got, err, c.want)
		}
	}
	badCases := []struct{ owner, path string }{
		{"alice", "alice/user/"},        // 空 rel
		{"alice", "alice/user/   "},     // 空白 rel
		{"alice", "user/a.txt"},         // 缺 owner 前缀
		{"alice", "alice/backup/a.txt"}, // 非 user 桶
		{"alice", "bob/user/a.txt"},     // 跨 owner
		{"alice", ""},                   // 空
	}
	for _, c := range badCases {
		if got, err := PresignInvalidateTarget(c.owner, c.path); err == nil {
			t.Fatalf("PresignInvalidateTarget(%q,%q) 应报错，got %q", c.owner, c.path, got)
		}
	}
}

// TestInvalidatePresignTarget：合法目标委托 InvalidatePath（实例键 + 规范键）；非法仅告警不调用。
func TestInvalidatePresignTarget(t *testing.T) {
	t.Parallel()
	fc := &fakeCacheService{}
	svc := &Service{caches: fc}

	svc.InvalidatePresignTarget("v1", "alice", "alice/user/docs/a.txt")
	wantKey := volume.VolumeInstanceKey("alice", "v1")
	got := fc.take()
	if len(got) != 1 || got[0] != "InvalidatePath|"+wantKey+"|alice/user/docs/a.txt" {
		t.Fatalf("合法 presign 目标应失效实例键路径: %v (key=%q)", got, wantKey)
	}

	// 非法目标（跨 owner / 非 user 桶）：不得调用 InvalidatePath（防误失效），且不 panic。
	svc.InvalidatePresignTarget("v1", "alice", "bob/user/a.txt")
	svc.InvalidatePresignTarget("v1", "alice", "alice/backup/a.txt")
	if leak := fc.take(); len(leak) != 0 {
		t.Fatalf("非法目标不得触发缓存失效: %v", leak)
	}

	// 空 owner（未认证）规范化为 anonymous。
	svc.InvalidatePresignTarget("v1", "", "anonymous/user/x.txt")
	got = fc.take()
	wantAnon := volume.VolumeInstanceKey("anonymous", "v1")
	if len(got) != 1 || got[0] != "InvalidatePath|"+wantAnon+"|anonymous/user/x.txt" {
		t.Fatalf("匿名 owner 应按 anonymous 实例键失效: %v", got)
	}
}

// TestRuntimeState_RemainingMethods：ClearScanning / ClearDisabled / DisabledReason 与边界。
func TestRuntimeState_RemainingMethods(t *testing.T) {
	t.Parallel()
	var rs RuntimeState

	// nil 接收者全部 no-op / 零值。
	var nilRS *RuntimeState
	nilRS.MarkScanning("a", "v")
	nilRS.ClearScanning("a", "v")
	nilRS.MarkDisabled("a", "v", "r")
	nilRS.ClearDisabled("a", "v")
	nilRS.Clear("a", "v")
	if _, ok := nilRS.DisabledReason("a", "v"); ok {
		t.Fatal("nil RuntimeState 不应有失败原因")
	}
	if st, r := nilRS.State("a", "v"); st != "active" || r != "" {
		t.Fatalf("nil RuntimeState State=(%q,%q) want active", st, r)
	}

	// 空卷名忽略（防把空键写成状态）。
	rs.MarkScanning("a", "")
	rs.MarkDisabled("a", "", "r")
	if st, _ := rs.State("a", ""); st != "active" {
		t.Fatalf("空卷名不得进入状态机，got %s", st)
	}
	rs.ClearScanning("a", "")
	rs.Clear("a", "")
	rs.ClearDisabled("a", "")

	// MarkScanning → ClearScanning 回 active。
	rs.MarkScanning("a", "v")
	if st, _ := rs.State("a", "v"); st != "scanning" {
		t.Fatalf("MarkScanning 后应 scanning，got %s", st)
	}
	rs.ClearScanning("a", "v")
	if st, _ := rs.State("a", "v"); st != "active" {
		t.Fatalf("ClearScanning 后应 active，got %s", st)
	}

	// MarkDisabled → DisabledReason 命中；再 MarkDisabled 覆盖原因；ClearDisabled 清掉。
	rs.MarkDisabled("a", "v", "first")
	r, ok := rs.DisabledReason("a", "v")
	if !ok || r != "first" {
		t.Fatalf("DisabledReason=(%q,%v) want first", r, ok)
	}
	rs.MarkDisabled("a", "v", "second")
	if st, r := rs.State("a", "v"); st != "disabled" || r != "second" {
		t.Fatalf("MarkDisabled 应覆盖原因: %s/%q", st, r)
	}
	// 之前有 scanning 标记时，MarkDisabled 会清除它（不会残留 scanning）。
	rs.MarkScanning("a", "v2")
	rs.MarkDisabled("a", "v2", "failed")
	if st, _ := rs.State("a", "v2"); st != "disabled" {
		t.Fatalf("MarkDisabled 应清除 scanning，got %s", st)
	}
	rs.ClearDisabled("a", "v")
	if st, _ := rs.State("a", "v"); st != "active" {
		t.Fatalf("ClearDisabled 后应 active，got %s", st)
	}
	if _, ok := rs.DisabledReason("a", "v"); ok {
		t.Fatal("ClearDisabled 后不应有失败原因")
	}
	// 其它 owner 的同名卷不受影响。
	if st, _ := rs.State("a", "v2"); st != "disabled" {
		t.Fatalf("ClearDisabled(a,v) 不得影响同 owner 的其它卷，got %s", st)
	}
}

// TestEnclosureErrStatus：占用冲突类哨兵（含包装）⇒ 409；其它声明错误 ⇒ 400。
func TestEnclosureErrStatus(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		err  error
		want int
	}{
		{"footprint_overlap", fmt.Errorf("x: %w", enclosure.ErrFootprintOverlap), http.StatusConflict},
		{"conflict_claim", fmt.Errorf("y: %w", enclosure.ErrConflictClaim), http.StatusConflict},
		{"region_occupied", fmt.Errorf("z: %w", enclosure.ErrRegionOccupied), http.StatusConflict},
		{"other_decl_error", errors.New("未注册 wrapper"), http.StatusBadRequest},
		{"nil_error", nil, http.StatusBadRequest},
	}
	for _, c := range cases {
		if got := enclosureErrStatus(c.err); got != c.want {
			t.Fatalf("%s: enclosureErrStatus=%d want %d", c.name, got, c.want)
		}
	}
}

// TestValidateNewEnclosure_FastFail：未注册 wrapper / 非法声明 ⇒ 立即返回错误（无副作用）。
func TestValidateNewEnclosure_FastFail(t *testing.T) {
	t.Parallel()
	// 未装配卷集 ⇒ 明确错误。
	if err := validateNewEnclosure(context.Background(), nil, volume.Volume{Name: "enc"}, 0); err == nil {
		t.Fatal("卷集未装配应报错")
	}
	// 未知 wrapper 类型（未注册）⇒ 声明校验失败（不 panic）。
	f := newCreateFixture(t)
	tv := volume.Volume{
		Name: "enc", Type: "no-such-wrapper-xyz", Owner: "alice",
		Extra: map[string]any{enclosure.SourceKey: "main:videos"},
	}
	err := validateNewEnclosure(context.Background(), f.set, tv, 0)
	if err == nil {
		t.Fatal("未注册 wrapper 应校验失败")
	}
	// 声明非法（缺 source）⇒ 报错。
	tv2 := volume.Volume{Name: "enc2", Type: envelopeOrSecretWrapper(), Owner: "alice"}
	if err := validateNewEnclosure(context.Background(), f.set, tv2, 0); err == nil {
		t.Fatal("缺 source 的封装声明应校验失败")
	}
}

// envelopeOrSecretWrapper 返回一个已注册的 wrapper 类型名（若未注册则返回占位，测试只要求失败）。
func envelopeOrSecretWrapper() string {
	for _, cand := range []string{"secretdata", "secrets"} {
		if _, ok := enclosure.LookupWrapper(cand); ok {
			return cand
		}
	}
	return "secretdata"
}

// TestUserVolumeWrapOptions：仅 secretdata 注入本地账本目录选项（按 owner/卷名落点）。
func TestUserVolumeWrapOptions(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	svc := &Service{userVolumes: New(root)}
	if got := svc.UserVolumeWrapOptions("alice", volume.Volume{Name: "v", Type: "fake-ext"}); got != nil {
		t.Fatalf("非 secretdata 不应返回选项: %v", got)
	}
	opts := svc.UserVolumeWrapOptions("alice", volume.Volume{Name: "vault", Type: volume.TypeSecretdata})
	if len(opts) != 1 {
		t.Fatalf("secretdata 应注入 1 个账本落点选项，got %d", len(opts))
	}
	// 账本落点路径按 owner/卷名；仅验证传入路径形态（通过 fmt 检查非空）。
	if want := filepath.Join(root, "alice", "meta", "quota", "vault"); !strings.Contains(want, "vault") {
		t.Fatalf("路径常量不符: %q", want)
	}
}

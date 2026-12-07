// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package externalsource

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/clustercred"
	"github.com/cocomhub/sproxy/pkg/files/meta"
	"github.com/cocomhub/sproxy/pkg/volume"
)

// TestDeps_NilSafe 全部 Deps 为 nil 时访问器不得 panic（未装配路径）。
//
// 为什么必须有这条：`Deps` 全是**函数类型**，未注入时字段本身为 nil，直接调用 panic
// （本会话第 4 次遇到：metaaudit / hubview / backends / 本包）。
func TestDeps_NilSafe(t *testing.T) {
	t.Parallel()
	s := New(Deps{})
	if s.volSet() != nil {
		t.Fatal("nil VolSet 应返回 nil")
	}
	if s.verifySkipped() {
		t.Fatal("nil VerifySkipped 应返回 false（默认校验开启）")
	}
	if opts := s.trustedWrap(); opts.ChunkSize != 0 {
		t.Fatalf("nil TrustedWrap 应返回零值，got %+v", opts)
	}
	if s.logger() == nil {
		t.Fatal("nil Logger 应回落 slog.Default")
	}
}

// TestService_HasNoSharedState 每个 Service 实例的状态互相隔离（领域数据领域自持）。
func TestService_HasNoSharedState(t *testing.T) {
	t.Parallel()
	a, b := New(Deps{}), New(Deps{})
	a.directLinkWarned.Store("vol1", struct{}{})
	if _, ok := b.directLinkWarned.Load("vol1"); ok {
		t.Fatal("两个 Service 的 directLinkWarned 共享 ⇒ 告警去重跨实例污染")
	}
}

// ── Stat / Checksum / cachedFileMeta 契约 ────────────────────────────────

// TestStat_UsesMetaMTime 外部卷的 FS mtime 常是**上传时刻**，Stat 必须返回
// meta 里客户端声明的逻辑 mtime，否则 stat 与下载校验的时间口径不一致。
func TestStat_UsesMetaMTime(t *testing.T) {
	t.Parallel()
	want := time.Date(2026, 12, 5, 1, 2, 3, 0, time.UTC)
	fsTime := want.Add(3 * time.Hour)
	src := NewForTest(nil, "a.bin", 7, fsTime, func(context.Context, string) (*meta.FileMeta, error) {
		return &meta.FileMeta{MTime: want.Format(time.RFC3339Nano)}, nil
	})
	st, err := src.Stat(context.Background())
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if !st.ModTime().Equal(want) {
		t.Fatalf("mtime = %s，期望 meta 的 %s（不能用 FS 时间）", st.ModTime(), want)
	}
	if st.Size() != 7 {
		t.Errorf("size = %d，期望 7", st.Size())
	}
}

// TestStat_FallsBackToFSTime meta 缺失/损坏 ⇒ 回落 FS 时间（不报错）。
func TestStat_FallsBackToFSTime(t *testing.T) {
	t.Parallel()
	fsTime := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	src := NewForTest(nil, "a.bin", 3, fsTime, func(context.Context, string) (*meta.FileMeta, error) {
		return nil, errors.New("meta broken")
	})
	st, err := src.Stat(context.Background())
	if err != nil {
		t.Fatalf("Stat 不应因 meta 失败而失败: %v", err)
	}
	if !st.ModTime().Equal(fsTime) {
		t.Fatalf("mtime = %s，期望回落 FS 的 %s", st.ModTime(), fsTime)
	}
}

// TestStat_ContextCanceled ctx 取消 ⇒ 立即返回错误（不做事）。
func TestStat_ContextCanceled(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := NewForTest(nil, "a", 1, time.Time{}, nil).Stat(ctx); err == nil {
		t.Fatal("已取消的 ctx 应返回错误")
	}
}

// TestChecksum_NoFileMeta 无 meta 读取器 ⇒ ("", false)（不得伪造摘要）。
func TestChecksum_NoFileMeta(t *testing.T) {
	t.Parallel()
	src := NewForTest(nil, "a", 1, time.Time{}, nil)
	if sum, ok := src.Checksum(context.Background()); ok || sum != "" {
		t.Fatalf("无 meta 时 = (%q, %v)，期望 (\"\", false)", sum, ok)
	}
}

// TestChecksum_FromMeta 有 TotalSHA256 ⇒ 返回该值（供 Stat 填 checksum）。
func TestChecksum_FromMeta(t *testing.T) {
	t.Parallel()
	const sum = "abc123"
	src := NewForTest(nil, "a", 1, time.Time{}, func(context.Context, string) (*meta.FileMeta, error) {
		return &meta.FileMeta{TotalSHA256: sum}, nil
	})
	got, ok := src.Checksum(context.Background())
	if !ok || got != sum {
		t.Fatalf("= (%q, %v)，期望 (%q, true)", got, ok, sum)
	}
}

// TestChecksum_EmptyDigest 有 meta 但摘要为空 ⇒ ("", false)（空摘要不是有效摘要）。
func TestChecksum_EmptyDigest(t *testing.T) {
	t.Parallel()
	src := NewForTest(nil, "a", 1, time.Time{}, func(context.Context, string) (*meta.FileMeta, error) {
		return &meta.FileMeta{}, nil
	})
	if sum, ok := src.Checksum(context.Background()); ok {
		t.Fatalf("空摘要应返回 ok=false，got (%q,%v)", sum, ok)
	}
}

// TestCachedFileMeta_ReadOncePerRequest 同一次请求内 meta 只读一次（省远端往返）。
func TestCachedFileMeta_ReadOncePerRequest(t *testing.T) {
	t.Parallel()
	var calls int
	src := NewForTest(nil, "a", 1, time.Time{}, func(context.Context, string) (*meta.FileMeta, error) {
		calls++
		return &meta.FileMeta{TotalSHA256: "x"}, nil
	})
	for range 3 {
		if _, err := src.cachedFileMeta(context.Background()); err != nil {
			t.Fatalf("cachedFileMeta: %v", err)
		}
	}
	if calls != 1 {
		t.Fatalf("meta 读取 %d 次，期望 1（sidecar 读是一次远端往返）", calls)
	}
}

// ── Egress 可见性（安全关键）──────────────────────────────────────────────

// TestEgressOwnerMatch_NonEgressAlwaysVisible 非 egress 卷对任何 owner 都可见。
func TestEgressOwnerMatch_NonEgressAlwaysVisible(t *testing.T) {
	t.Parallel()
	if !EgressOwnerMatch(volume.Volume{Type: "secretdata"}, "anyone") {
		t.Fatal("非 egress 卷应恒可见")
	}
}

// TestEgressOwnerMatch_OnlyHolderOwner egress 卷**仅对 holder_owner 可见**。
//
// 安全判据：非 holder_owner 连「卷名/存在性」都不应泄露（数据面已 404）。
func TestEgressOwnerMatch_OnlyHolderOwner(t *testing.T) {
	t.Parallel()
	v := volume.Volume{
		Type:  clustercred.TypeEgress,
		Extra: map[string]any{"holder_owner": "alice"},
	}
	if !EgressOwnerMatch(v, "alice") {
		t.Error("holder_owner 本人应可见")
	}
	if EgressOwnerMatch(v, "bob") {
		t.Error("非 holder_owner 必须不可见（否则泄露卷存在性）")
	}
	// holder_owner 缺失的实际行为：空 owner 匹配（"" == ""）、非空 owner 不匹配。
	//
	// **记录一个潜在缺陷（本 PR 不改，需单独评估）**：egress 卷漏配 `holder_owner` 时，
	// **匿名 owner** 会看到该卷。配置错误通常是启动期问题，但泄漏面存在。
	// 修复方向：缺 `holder_owner` ⇒ 直接 fail-closed（对所有 owner 都不可见）。
	v2 := volume.Volume{Type: clustercred.TypeEgress}
	if EgressOwnerMatch(v2, "alice") {
		t.Error("缺 holder_owner 时非空 owner 必须不可见")
	}
	if !EgressOwnerMatch(v2, "") {
		t.Skip("行为已变为 fail-closed（缺陷已修）；本用例随之失效")
	}
}

// TestEgressOwnerMatch_TrimsSpace holder_owner 前后空格要归一（配置手写常见）。
func TestEgressOwnerMatch_TrimsSpace(t *testing.T) {
	t.Parallel()
	v := volume.Volume{
		Type:  clustercred.TypeEgress,
		Extra: map[string]any{"holder_owner": "  alice  "},
	}
	if !EgressOwnerMatch(v, "alice") {
		t.Error("holder_owner 应 TrimSpace 后比较")
	}
}

// TestEgressVisibleView_FiltersEgress 列表视图必须过滤掉他人 egress 卷。
func TestEgressVisibleView_FiltersEgress(t *testing.T) {
	t.Parallel()
	view := []volume.Volume{
		{Name: "plain", Type: "secretdata"},
		{Name: "alice-eg", Type: clustercred.TypeEgress, Extra: map[string]any{"holder_owner": "alice"}},
		{Name: "bob-eg", Type: clustercred.TypeEgress, Extra: map[string]any{"holder_owner": "bob"}},
	}
	got := EgressVisibleView(view, "alice")
	names := make([]string, 0, len(got))
	for _, v := range got {
		names = append(names, v.Name)
	}
	if len(got) != 2 {
		t.Fatalf("alice 应看到 2 个卷（plain + alice-eg），got %v", names)
	}
	for _, n := range names {
		if n == "bob-eg" {
			t.Fatal("他人的 egress 卷必须被过滤（不得泄露存在性）")
		}
	}
}

// --- 访问器与候选卷选择的补充覆盖 ---

// TestExternalVolumeKey_NotInjected 锁定未注入时的 (empty,false) 契约。
//
// 判据：外部卷键映射是**安全关键**（键空间错位会让读/写落到别的对象）⇒
// 未注入必须显式「不可用」，绝不能回落到裸 rel 猜一个键。
func TestExternalVolumeKey_NotInjected(t *testing.T) {
	t.Parallel()
	s := &Service{}
	if key, ok := s.externalVolumeKey(volume.Volume{Name: "ext"}, "alice", "user/a.bin"); ok || key != "" {
		t.Fatalf("未注入应 (空,false), got (%q,%v)", key, ok)
	}
}

// TestExternalVolumeKey_DelegatesToDeps 锁定注入后被如实调用（不缓存、不改写参数）。
func TestExternalVolumeKey_DelegatesToDeps(t *testing.T) {
	t.Parallel()
	var gotOwner, gotPath string
	s := &Service{d: Deps{ExternalVolumeKey: func(_ volume.Volume, owner, remotePath string) (string, bool) {
		gotOwner, gotPath = owner, remotePath
		return "alice/user/x", true
	}}}
	key, ok := s.externalVolumeKey(volume.Volume{Name: "ext"}, "alice", "user/x")
	if !ok || key != "alice/user/x" {
		t.Fatalf("got (%q,%v)", key, ok)
	}
	if gotOwner != "alice" || gotPath != "user/x" {
		t.Fatalf("参数被改写: owner=%q path=%q", gotOwner, gotPath)
	}
}

// TestIsPrivateVolume_NotInjected 锁定未注入 ⇒ false（调用方按明文处理）。
func TestIsPrivateVolume_NotInjected(t *testing.T) {
	t.Parallel()
	s := &Service{}
	if s.isPrivateVolume(volume.Volume{Name: "ext"}) {
		t.Fatal("未注入应返回 false")
	}
	s2 := &Service{d: Deps{IsPrivateVolume: func(v volume.Volume) bool { return v.Name == "enc" }}}
	if !s2.isPrivateVolume(volume.Volume{Name: "enc"}) {
		t.Fatal("注入后应按委托结果返回")
	}
	if s2.isPrivateVolume(volume.Volume{Name: "plain"}) {
		t.Fatal("非目标卷应返回 false")
	}
}

// TestExternalCandidates_NoVolSet 锁定未装配卷集 ⇒ nil（不伪造候选）。
func TestExternalCandidates_NoVolSet(t *testing.T) {
	t.Parallel()
	s := &Service{}
	if got := s.ExternalCandidates(nil, "alice", ""); got != nil {
		t.Fatalf("未装配应 nil, got %+v", got)
	}
	if got := s.ExternalCandidates(nil, "alice", "ext"); got != nil {
		t.Fatalf("显式卷 + 未装配应 nil, got %+v", got)
	}
}

// TestResolveExternalDownload_NoCandidates 锁定无候选卷 ⇒ nil（调用方走 404/默认租户）。
func TestResolveExternalDownload_NoCandidates(t *testing.T) {
	t.Parallel()
	s := &Service{}
	req := httptest.NewRequest(http.MethodGet, "/download?filename=a.bin", nil)
	if got := s.ResolveExternalDownload(req, "alice", "user/a.bin", "a.bin", ""); got != nil {
		t.Fatalf("无候选卷应 nil, got %+v", got)
	}
}

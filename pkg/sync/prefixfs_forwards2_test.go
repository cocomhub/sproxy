// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sync

// prefixfs_forwards2_test.go 续补 PrefixFS 的其余可选能力转发（Move/Copy/Link/ReserveSpace/
// OpenRangeRead/DirectURL/FileMeta/IsLocalVolume/ExemptStagingQuota/WithStagingQuota 此前
// 全部 0 覆盖）：漏转发 ⇒ 消费方拿到「不支持」而退化成昂贵回退路径（服务端拷贝变全网重传、
// 直链变转发、staging 配额失效）。同时钉住 SourceStatVia 的 fallback 语义。

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/files/meta"
)

// allForwardsFS 实现本轮涉及的**全部**可选能力（值带识别标记），用于验证 PrefixFS 转发。
type allForwardsFS struct {
	bareCapsFS
	calls    []string
	gotQuota bool
}

func (f *allForwardsFS) log(op, key string) { f.calls = append(f.calls, op+":"+key) }

func (f *allForwardsFS) Move(_ context.Context, from, to string) error {
	f.log("Move", from+"->"+to)
	return nil
}
func (f *allForwardsFS) Copy(_ context.Context, from, to string) error {
	f.log("Copy", from+"->"+to)
	return nil
}
func (f *allForwardsFS) Link(_ context.Context, from, to string) error {
	f.log("Link", from+"->"+to)
	return nil
}
func (f *allForwardsFS) ReserveSpace(_ context.Context, rel string, _ int64) error {
	f.log("ReserveSpace", rel)
	return nil
}
func (f *allForwardsFS) OpenRangeRead(_ context.Context, path string, _, size int64) (io.ReadCloser, error) {
	f.log("OpenRangeRead", path)
	return io.NopCloser(strings.NewReader(strings.Repeat("x", int(size)))), nil
}
func (f *allForwardsFS) DirectURL(_ context.Context, rel string) (string, bool, error) {
	f.log("DirectURL", rel)
	return "https://example.com/" + rel, true, nil
}
func (f *allForwardsFS) FileMeta(_ context.Context, rel string) (*meta.FileMeta, error) {
	f.log("FileMeta", rel)
	return &meta.FileMeta{Size: 7}, nil
}
func (f *allForwardsFS) IsLocalVolume() bool { return true }
func (f *allForwardsFS) ExemptStagingQuota() bool {
	return true
}
func (f *allForwardsFS) WithStagingQuota(q StagingQuotaTracker) {
	f.log("WithStagingQuota", "set")
	if q != nil {
		f.gotQuota = true
	}
}

func TestPrefixFSForwards_RemainingCapabilities(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var inner allForwardsFS
	pf := NewPrefixFS(&inner, "alice/user/")

	if err := pf.Move(ctx, "a", "b"); err != nil {
		t.Fatalf("Move: %v", err)
	}
	if err := pf.Copy(ctx, "a", "b"); err != nil {
		t.Fatalf("Copy: %v", err)
	}
	if err := pf.Link(ctx, "a", "b"); err != nil {
		t.Fatalf("Link: %v", err)
	}
	if err := pf.ReserveSpace(ctx, "big.bin", 1024); err != nil {
		t.Fatalf("ReserveSpace: %v", err)
	}
	rc, err := pf.OpenRangeRead(ctx, "a", 0, 3)
	if err != nil {
		t.Fatalf("OpenRangeRead: %v", err)
	}
	body, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(body) != "xxx" {
		t.Errorf("OpenRangeRead 应透传区间内容，got %q", body)
	}
	u, ok, err := pf.DirectURL(ctx, "a")
	if err != nil || !ok || u != "https://example.com/alice/user/a" {
		t.Errorf("DirectURL 应加前缀并透传: %q/%v/%v", u, ok, err)
	}
	fm, err := pf.FileMeta(ctx, "a")
	if err != nil || fm == nil || fm.Size != 7 {
		t.Errorf("FileMeta 应透传: %+v / %v", fm, err)
	}
	if !pf.IsLocalVolume() {
		t.Error("IsLocalVolume 应转发 true")
	}
	if !pf.ExemptStagingQuota() {
		t.Error("ExemptStagingQuota 应转发 true")
	}
	tracker := &fakeStagingQuota{}
	pf.WithStagingQuota(tracker)
	if !inner.gotQuota {
		t.Error("WithStagingQuota 必须转发到内层（否则 staging 配额静默失效）")
	}

	want := []string{
		"Move:alice/user/a->alice/user/b",
		"Copy:alice/user/a->alice/user/b",
		"Link:alice/user/a->alice/user/b",
		"ReserveSpace:alice/user/big.bin",
		"OpenRangeRead:alice/user/a",
		"DirectURL:alice/user/a",
		"FileMeta:alice/user/a",
		"WithStagingQuota:set",
	}
	if strings.Join(inner.calls, ",") != strings.Join(want, ",") {
		t.Fatalf("转发键映射不符:\n got  %v\n want %v", inner.calls, want)
	}
}

// TestPrefixFSForwards_UnsupportedFallbacks 锁定「内层无能力 ⇒ 明确表达不支持」：
// Move/Copy/Link/ReserveSpace/OpenRangeRead/DirectURL/FileMeta 一律 **ErrUnsupported**
// （不得伪装成功，否则调用方会以为搬过去了）；
// IsLocalVolume/ExemptStagingQuota ⇒ **false**（「未实现默认外部卷/默认强制配额 gate」）。
func TestPrefixFSForwards_UnsupportedFallbacks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pf := NewPrefixFS(&bareCapsFS{}, "alice/user/")

	if err := pf.Move(ctx, "a", "b"); !errors.Is(err, ErrUnsupported) {
		t.Errorf("Move 无能力应 ErrUnsupported，got %v", err)
	}
	if err := pf.Copy(ctx, "a", "b"); !errors.Is(err, ErrUnsupported) {
		t.Errorf("Copy 无能力应 ErrUnsupported，got %v", err)
	}
	if err := pf.Link(ctx, "a", "b"); !errors.Is(err, ErrUnsupported) {
		t.Errorf("Link 无能力应 ErrUnsupported，got %v", err)
	}
	if err := pf.ReserveSpace(ctx, "a", 1); !errors.Is(err, ErrUnsupported) {
		t.Errorf("ReserveSpace 无能力应 ErrUnsupported，got %v", err)
	}
	if _, err := pf.OpenRangeRead(ctx, "a", 0, 1); !errors.Is(err, ErrUnsupported) {
		t.Errorf("OpenRangeRead 无能力应 ErrUnsupported，got %v", err)
	}
	if _, _, err := pf.DirectURL(ctx, "a"); !errors.Is(err, ErrUnsupported) {
		t.Errorf("DirectURL 无能力应 ErrUnsupported，got %v", err)
	}
	if _, err := pf.FileMeta(ctx, "a"); !errors.Is(err, ErrUnsupported) {
		t.Errorf("FileMeta 无能力应 ErrUnsupported，got %v", err)
	}
	if pf.IsLocalVolume() {
		t.Error("内层未自述本地卷 ⇒ IsLocalVolume 必须 false（默认外部卷）")
	}
	if pf.ExemptStagingQuota() {
		t.Error("内层未自述豁免 ⇒ ExemptStagingQuota 必须 false（默认强制 gate）")
	}
	// 无能力时 WithStagingQuota 不得 panic（仅跳过）。
	pf.WithStagingQuota(&fakeStagingQuota{})
}

// TestSourceStatVia_FallbackSemantics 锁定 SourceStatVia 的三态：
// 底层实现 SourceStatter ⇒ 用底层；未实现 + 传入 fallback ⇒ 用 **fallback**（保留本层 stat 语义，
// 如 dav 补算 checksum）；未实现 + fallback nil ⇒ 回落 inner.Stat。
func TestSourceStatVia_FallbackSemantics(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// ① 底层实现 ⇒ 直接用底层（不调 fallback）。
	sf := &srcStatFS{Entry: &Entry{Path: "p", Size: 9}}
	got, err := SourceStatVia(ctx, sf, "p", func(context.Context, string) (*Entry, error) {
		t.Error("底层有 SourceStat 时不得调 fallback")
		return nil, nil
	})
	if err != nil || got == nil || got.Size != 9 {
		t.Fatalf("应走底层 SourceStat: %+v / %v", got, err)
	}

	// ② 底层无能力 + fallback ⇒ 用 fallback。
	plain := &statFallbackFS{}
	got2, err2 := SourceStatVia(ctx, plain, "p", func(_ context.Context, _ string) (*Entry, error) {
		return &Entry{Path: "p", Size: 42}, nil
	})
	if err2 != nil || got2 == nil || got2.Size != 42 {
		t.Fatalf("应走 fallback stat: %+v / %v", got2, err2)
	}
	if plain.statCalls != 0 {
		t.Errorf("传了 fallback 就不该再调底层 Stat，got %d 次", plain.statCalls)
	}

	// ③ 底层无能力 + fallback nil ⇒ 回落 inner.Stat。
	got3, err3 := SourceStatVia(ctx, plain, "p", nil)
	if err3 != nil || got3 == nil || got3.Size != 1 || plain.statCalls != 1 {
		t.Fatalf("应回落 inner.Stat: %+v / %v / calls=%d", got3, err3, plain.statCalls)
	}
}

// fakeStagingQuota 是 StagingQuotaTracker 的空实现。
type fakeStagingQuota struct{}

func (fakeStagingQuota) ReserveUsage(context.Context, int64) error { return nil }
func (fakeStagingQuota) ReleaseUsage(int64)                        {}

// srcStatFS 同时实现 FS 基础面与 SourceStatter。
type srcStatFS struct {
	bareCapsFS
	*Entry
}

func (s *srcStatFS) SourceStat(context.Context, string) (*Entry, error) { return s.Entry, nil }

// statFallbackFS 不实现 SourceStatter，只记录 Stat 调用次数。
type statFallbackFS struct {
	bareCapsFS
	statCalls int
}

func (s *statFallbackFS) Stat(_ context.Context, _ string) (*Entry, error) {
	s.statCalls++
	return &Entry{Size: 1}, nil
}

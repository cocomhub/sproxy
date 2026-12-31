// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package trusted

// guard_capabilities_test.go 补 `MetaBucketGuard` 其余可选能力的**转发 + 桶守卫**断言
// （`OpenRangeRead` / `DirectURL` / `SourceStat` / `ChecksumAndSize` / `RegisterMeta`
// 此前 0%）。
//
// 为什么逐条断言「meta 桶路径拒绝且内层根本没被调用」：守卫的价值就是**在到达内层前**
// 挡掉保留桶访问；只断言「返回错误」分不清是守卫拒的还是内层自己拒的。
//
// 缺陷（本次修）：`MetaBucketGuard.RegisterMeta` 未调 `guardPath(rel)` —— 它是**写路径**
// （经内层写 `meta/<rel>.meta`），与 `UpdateMetaExtra`/`WriteFromStagedPath` 等同类
// 却少了守卫 ⇒ 传 `../x` / `meta/x` 这类路径会穿透到内层（守卫自身 fail-closed 承诺失守）。

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// recorded 记录某能力是否被调到以及参数。
type recorded struct {
	byName map[string]string
}

func newRecorded() *recorded { return &recorded{byName: map[string]string{}} }

func (r *recorded) mark(name, arg string) { r.byName[name] = arg }

// capRecorderExt 在 capRecorder 之上补 DirectURL / RegisterMeta（其余复用）。
type capRecorderExt struct {
	*capRecorder
	reg *recorded
}

func (c *capRecorderExt) DirectURL(_ context.Context, rel string) (string, bool, error) {
	c.rec("DirectURL", rel)
	return "https://example.com/direct", true, nil
}

func (c *capRecorderExt) RegisterMeta(_ context.Context, rel string, size int64, sha256 string, _ int64, _ map[string]any) error {
	c.reg.mark("RegisterMeta", rel)
	if size < 0 || len(strings.TrimSpace(sha256)) != 64 {
		return errors.New("bad args")
	}
	return nil
}

// newCapRecorderExt 构造扩展记录器。
func newCapRecorderExt(t *testing.T) *capRecorderExt {
	t.Helper()
	return &capRecorderExt{capRecorder: newCapRecorder(t), reg: newRecorded()}
}

// TestGuard_RemainingCapabilitiesForwarded：五个此前 0% 的能力必须转发到内层。
func TestGuard_RemainingCapabilitiesForwarded(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rec := newCapRecorderExt(t)
	g := &MetaBucketGuard{inner: rec}

	if _, err := g.OpenRangeRead(ctx, "user/a.bin", 1, 2); err != nil {
		t.Fatalf("OpenRangeRead: %v", err)
	}
	assertCalled(t, rec.capRecorder, "OpenRangeRead", "user/a.bin")

	if d, ok, err := g.DirectURL(ctx, "user/a.bin"); err != nil || !ok || d == "" {
		t.Fatalf("DirectURL: d=%q ok=%v err=%v", d, ok, err)
	}
	assertCalled(t, rec.capRecorder, "DirectURL", "user/a.bin")

	if _, err := g.SourceStat(ctx, "user/a.bin"); err != nil {
		t.Fatalf("SourceStat: %v", err)
	}
	assertCalled(t, rec.capRecorder, "SourceStat", "user/a.bin")

	if sum, n, err := g.ChecksumAndSize(ctx, "user/a.bin"); err != nil || sum != "sum" || n != 3 {
		t.Fatalf("ChecksumAndSize: sum=%q n=%d err=%v", sum, n, err)
	}
	assertCalled(t, rec.capRecorder, "ChecksumAndSize", "user/a.bin")

	sha := strings.Repeat("a", 64)
	if err := g.RegisterMeta(ctx, "user/ok.bin", 1, sha, 0, nil); err != nil {
		t.Fatalf("RegisterMeta: %v", err)
	}
	if rec.reg.byName["RegisterMeta"] != "user/ok.bin" {
		t.Fatalf("RegisterMeta 未转发，got %v", rec.reg.byName)
	}
}

// TestGuard_RemainingCapabilitiesDenyMetaBucket：meta 桶 / 逃逸路径必须在**到达内层前**被拒。
func TestGuard_RemainingCapabilitiesDenyMetaBucket(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	sha := strings.Repeat("b", 64)
	for _, p := range []string{"meta/x", "alice/meta/x", "../evil", "user/../meta/x"} {
		rec := newCapRecorderExt(t)
		g := &MetaBucketGuard{inner: rec}

		if _, err := g.OpenRangeRead(ctx, p, 0, 1); err == nil {
			t.Fatalf("OpenRangeRead(%q) 应拒", p)
		}
		if _, _, err := g.DirectURL(ctx, p); err == nil {
			t.Fatalf("DirectURL(%q) 应拒", p)
		}
		if _, err := g.SourceStat(ctx, p); err == nil {
			t.Fatalf("SourceStat(%q) 应拒", p)
		}
		if _, _, err := g.ChecksumAndSize(ctx, p); err == nil {
			t.Fatalf("ChecksumAndSize(%q) 应拒", p)
		}
		if err := g.RegisterMeta(ctx, p, 1, sha, 0, nil); err == nil {
			t.Fatalf("RegisterMeta(%q) 应拒（守卫 fail-closed）", p)
		}
		// 守卫拒绝时内层**不得**被调用（否则「守卫」形同虚设）。
		if len(rec.calls) != 0 {
			t.Fatalf("路径 %q 被拒却已调用内层：%v", p, rec.calls)
		}
		if len(rec.reg.byName) != 0 {
			t.Fatalf("路径 %q 被拒却已转发 RegisterMeta：%v", p, rec.reg.byName)
		}
	}
}

// TestGuard_UnsupportedOptionalCapabilities：内层未实现 ⇒ ErrUnsupported（不静默零值）。
func TestGuard_UnsupportedOptionalCapabilities(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	// bareFS 只满足基础 FS（不实现可选能力）。
	g := &MetaBucketGuard{inner: bareFS{FS: syncpkg.NewLocalFS(t.TempDir(), nil)}}

	if _, err := g.OpenRangeRead(ctx, "user/a", 0, 1); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Fatalf("OpenRangeRead 未实现应 ErrUnsupported，got %v", err)
	}
	if _, _, err := g.DirectURL(ctx, "user/a"); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Fatalf("DirectURL 未实现应 ErrUnsupported，got %v", err)
	}
	if _, _, err := g.ChecksumAndSize(ctx, "user/a"); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Fatalf("ChecksumAndSize 未实现应 ErrUnsupported，got %v", err)
	}
	if err := g.RegisterMeta(ctx, "user/a", 1, strings.Repeat("c", 64), 0, nil); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Fatalf("RegisterMeta 未实现应 ErrUnsupported，got %v", err)
	}
	// SourceStat 的契约不同：未实现 ⇒ 回落普通 Stat（不报 ErrUnsupported）。
	if _, err := g.SourceStat(ctx, "user"); err != nil {
		t.Fatalf("SourceStat 未实现应回落 Stat，got %v", err)
	}
	_ = io.Discard
}

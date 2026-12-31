// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package registry

// blob_resolver_test.go 覆盖**内容处理层的 blob→logical 解析器登记**（`blob_resolver.go`
// 此前整文件 0%）与推迟装配标记。
//
// 登记语义（写错即缓存前缀错位 / 静默覆盖）：
//   - 同一物理卷**首个登记为准**，后续重复登记返回 false（不可静默覆盖）；
//   - `Prefix` 去首尾斜杠（缓存路径 = `<Prefix>/<resolver 内部路径>`）；
//   - 从后端能力登记时：后端不实现 `BlobResolverProvider` / 返回 nil 解析器 / 目标为
//     `local` 或空 ⇒ 不登记（返回 false）；
//   - `ParseTargetSpec` 把 `<卷名>[/<子路径>]` 拆为 (卷名, 子路径)，空/`/` ⇒ ("","").

import (
	"context"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// fakeBlobResolver 是最小 BlobToLogicalResolver 替身。
type fakeBlobResolver struct{ tag string }

func (f fakeBlobResolver) ResolveBlob(context.Context, string) (syncpkg.BlobMapping, error) {
	return syncpkg.BlobMapping{LogicalVolume: f.tag}, nil
}

// fakeBlobProvider 把解析器作为后端可选能力暴露（nil ⇒ 未就绪）。
type fakeBlobProvider struct{ r syncpkg.BlobToLogicalResolver }

func (f fakeBlobProvider) FS() syncpkg.FS { return nil }
func (f fakeBlobProvider) Close() error   { return nil }
func (f fakeBlobProvider) BlobResolver() syncpkg.BlobToLogicalResolver {
	return f.r
}

// fakePlainBackend 不实现 BlobResolverProvider。
type fakePlainBackend struct{}

func (fakePlainBackend) FS() syncpkg.FS { return nil }
func (fakePlainBackend) Close() error   { return nil }

// TestParseTargetSpec：`<卷名>[/<子路径>]` 拆分与归一。
func TestParseTargetSpec(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in, wantVol, wantPrefix string
	}{
		{"", "", ""},
		{"/", "", ""},
		{"mydisk", "mydisk", ""},
		{"mydisk/", "mydisk", ""},
		{"/mydisk/", "mydisk", ""},
		{"mydisk/s", "mydisk", "s"},
		{"mydisk/a/b", "mydisk", "a/b"},
		{"mydisk/./a", "mydisk", "a"},
		{"  mydisk/sub  ", "mydisk", "sub"},
	}
	for _, c := range cases {
		vol, prefix := ParseTargetSpec(c.in)
		if vol != c.wantVol || prefix != c.wantPrefix {
			t.Fatalf("ParseTargetSpec(%q) = (%q,%q)，want (%q,%q)", c.in, vol, prefix, c.wantVol, c.wantPrefix)
		}
	}
}

// TestRegisterBlobResolver_FirstWins：首个登记生效，重复登记返回 false 且不覆盖。
func TestRegisterBlobResolver_FirstWins(t *testing.T) {
	t.Parallel()
	set := NewSet(nil, nil, nil, nil, "")
	t.Cleanup(func() { _ = set.Close() })
	first := fakeBlobResolver{tag: "first"}
	second := fakeBlobResolver{tag: "second"}

	if ok := set.RegisterBlobResolver("phys", "/sub/", first); !ok {
		t.Fatal("首次登记应成功")
	}
	if ok := set.RegisterBlobResolver("phys", "other", second); ok {
		t.Fatal("重复登记同一物理卷必须返回 false（不得静默覆盖）")
	}
	b, ok := set.BlobResolver("phys")
	if !ok {
		t.Fatal("应能取到已登记绑定")
	}
	if b.Prefix != "sub" {
		t.Fatalf("Prefix 应去首尾斜杠，got %q", b.Prefix)
	}
	if got, err := b.Resolver.ResolveBlob(context.Background(), "x"); err != nil || got.LogicalVolume != "first" {
		t.Fatalf("重复登记后必须保留首个解析器，got (%+v,%v)", got, err)
	}

	// 未登记物理卷 ⇒ false。
	if _, ok := set.BlobResolver("ghost"); ok {
		t.Fatal("未登记物理卷应返回 false")
	}
	// 非法参数 ⇒ false。
	if set.RegisterBlobResolver("", "", first) {
		t.Fatal("空物理卷名必须拒绝")
	}
	if set.RegisterBlobResolver("phys2", "", nil) {
		t.Fatal("nil 解析器必须拒绝")
	}
	var nilSet *Set
	if nilSet.RegisterBlobResolver("x", "", first) {
		t.Fatal("nil Set 必须返回 false")
	}
	if _, ok := nilSet.BlobResolver("x"); ok {
		t.Fatal("nil Set 查询必须返回 false")
	}
}

// TestRegisterBlobResolverForBackend：后端能力登记三态（未实现/未就绪/目标 local）。
func TestRegisterBlobResolverForBackend(t *testing.T) {
	t.Parallel()
	set := NewSet(nil, nil, nil, nil, "")
	t.Cleanup(func() { _ = set.Close() })
	r := fakeBlobResolver{tag: "r"}

	// 后端未实现能力 ⇒ false。
	if set.RegisterBlobResolverForBackend("mydisk/s", fakePlainBackend{}) {
		t.Fatal("未实现 BlobResolverProvider 的后端不得登记")
	}
	// 能力返回 nil（卷未就绪）⇒ false。
	if set.RegisterBlobResolverForBackend("mydisk/s", fakeBlobProvider{}) {
		t.Fatal("解析器为 nil 不得登记")
	}
	// 目标 local / 空 ⇒ 不登记（无物理卷可归属）。
	for _, spec := range []string{"", "local", "local/sub"} {
		if set.RegisterBlobResolverForBackend(spec, fakeBlobProvider{r: r}) {
			t.Fatalf("目标 %q 不应登记（无物理卷可归属）", spec)
		}
	}
	// 合法：绑定到物理卷 + 前缀。
	if !set.RegisterBlobResolverForBackend("mydisk/s", fakeBlobProvider{r: r}) {
		t.Fatal("合法目标应登记成功")
	}
	b, ok := set.BlobResolver("mydisk")
	if !ok || b.Prefix != "s" {
		t.Fatalf("绑定应为 (mydisk, 前缀 s)，got %+v ok=%v", b, ok)
	}
	// 重复登记同一物理卷 ⇒ false（首个为准）。
	if set.RegisterBlobResolverForBackend("mydisk/t", fakeBlobProvider{r: r}) {
		t.Fatal("同一物理卷重复登记应返回 false")
	}
	// nil 入参 / nil Set ⇒ false。
	if set.RegisterBlobResolverForBackend("mydisk", nil) {
		t.Fatal("nil 后端应返回 false")
	}
	var nilSet *Set
	if nilSet.RegisterBlobResolverForBackend("mydisk", fakeBlobProvider{r: r}) {
		t.Fatal("nil Set 应返回 false")
	}
}

// TestDeferredTypeMarking：推迟装配标记幂等、可查、可清；空类型 panic（编程错误 fail-fast）。
func TestDeferredTypeMarking(t *testing.T) {
	t.Parallel()
	const typ = "test-deferred-type-a"
	if IsDeferredType(typ) {
		t.Fatalf("未标记前 %q 不应是推迟类型", typ)
	}
	MarkDeferredType(typ)
	t.Cleanup(func() { UnmarkDeferredTypeForTest(typ) })
	if !IsDeferredType(typ) {
		t.Fatal("标记后应为推迟类型")
	}
	MarkDeferredType(typ) // 重复标记幂等（不得 panic）
	if !IsDeferredType(typ) {
		t.Fatal("重复标记后仍应为推迟类型")
	}
	UnmarkDeferredTypeForTest(typ)
	if IsDeferredType(typ) {
		t.Fatal("清理后不应是推迟类型")
	}
	// 空类型 ⇒ panic（fail-fast）。
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("空类型标记必须 panic")
			}
		}()
		MarkDeferredType("")
	}()
}

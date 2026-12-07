// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumecache

// volume_cache_dynamic_test.go 锁定最终审查 Important-2/Important-3 的语义：
//
//   - **装饰时刻不固化密文前缀**：目标卷先被装饰、secretdata 之后（运行期）才登记前缀时，
//     缓存判定必须立即生效；删除该 secretdata 后目标卷回到 nocache。
//   - **前缀按 owner 划界**：用户面 `target: base/<子路径>` 的子路径首段必须属于调用者
//     owner，跨租户前缀 fail-closed。
//   - **前缀按 wrapper 引用计数撤销**：两个 wrapper 引用同一前缀时，删除其中一个不得撤销。

import (
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/server/uservolume"

	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

// livePrefixPolicy 返回目标卷当前生效的策略（与生产装饰链同一构造入口）。
func livePrefixPolicy(t *testing.T, w *Service, name string, allowPrivate bool) *cache.Policy {
	t.Helper()
	policy, err := w.PolicyForForTest(cacheWiringTestPool, name, allowPrivate, w.cipherPrefixesProvider(name))
	if err != nil {
		t.Fatalf("policyFor(%s): %v", name, err)
	}
	return policy
}

// TestWiring_CipherPrefixRegisteredAfterDecorateTakesEffect 装饰先于前缀登记时仍立即生效，
// 删除 wrapper 后立即回到 nocache（Important-2：前缀是请求期实时判据）。
func TestWiring_CipherPrefixRegisteredAfterDecorateTakesEffect(t *testing.T) {
	t.Parallel()
	w := newCacheWiringFixture(t, func(cfg *config.Config) {
		cfg.Volumes = append(cfg.Volumes,
			config.VolumeConfig{Name: "base", Type: "webdav", Extra: cacheWiringExtra(false)},
		)
	})
	// ① 装饰在前（此刻无任何 secretdata 指向 base）。
	raw := &extFS{files: map[string]string{}}
	if _, ok := w.Decorate("base", raw).(*cache.CachedFS); !ok {
		t.Fatal("base 应被装饰（私密卷恒装饰，策略默认 nocache）")
	}
	priv := cache.EntryContext{Private: true}
	const rel = "alice/user/docs/dirhash/blobhash"
	if d := livePrefixPolicy(t, w, "base", false).Decide(rel, 10, priv); d.Action != cache.ActionNoCache {
		t.Fatalf("未登记前缀时不得缓存密文子树，got %v", d.Action)
	}

	// ② 运行期新建 secretdata 指向 base ⇒ 前缀立即生效（装饰链不重建）。
	w.NoteVolume("", volume.Volume{Name: "sd", Type: volume.TypeSecretdata, Extra: map[string]any{
		"target": "base/alice/user/docs",
	}})
	if d := livePrefixPolicy(t, w, "base", false).Decide(rel, 10, priv); d.Action != cache.ActionCache {
		t.Fatalf("运行期登记的密文前缀应立即可缓存，got %v", d.Action)
	}
	// 同卷其余明文路径仍 nocache（前缀级放行，不整卷）。
	if d := livePrefixPolicy(t, w, "base", false).Decide("alice/user/other/a.bin", 10, priv); d.Action != cache.ActionNoCache {
		t.Fatalf("前缀之外不得放行，got %v", d.Action)
	}

	// ③ 删除 secretdata ⇒ 前缀撤销，目标卷回到 nocache。
	w.ForgetVolume("sd")
	if got := w.cipherPrefixes("base"); len(got) != 0 {
		t.Fatalf("删除 wrapper 后前缀应被撤销，got %v", got)
	}
	if d := livePrefixPolicy(t, w, "base", false).Decide(rel, 10, priv); d.Action != cache.ActionNoCache {
		t.Fatalf("wrapper 删除后不得继续缓存密文子树，got %v", d.Action)
	}
}

// TestWiring_CipherPrefixOwnerScopeEnforced 用户面前缀首段必须等于调用者 owner（Important-3）。
func TestWiring_CipherPrefixOwnerScopeEnforced(t *testing.T) {
	t.Parallel()
	w := newCacheWiringFixture(t, nil)
	store := uservolume.New(t.TempDir())
	// bob 拥有的目标卷（同 owner 存在 ⇒ 只有前缀 owner 段判定会拒绝）。
	if err := store.Create("bob", uservolume.Volume{Name: "bobbucket", Owner: "bob", Type: "webdav", Extra: cacheWiringExtra(true)}); err != nil {
		t.Fatalf("Create: %v", err)
	}
	w.BindUserVolumeStore(store)
	// 跨 owner 前缀：目标卷存在，但子路径首段是 alice。
	w.NoteVolume("bob", volume.Volume{Name: "sd-cross", Type: volume.TypeSecretdata, Extra: map[string]any{
		"target": "bobbucket/alice/user/docs",
	}})
	if got := w.cipherPrefixes("bobbucket"); len(got) != 0 {
		t.Fatalf("跨 owner 前缀必须被拒绝，got %v", got)
	}
	// 同 owner 前缀正常登记。
	w.NoteVolume("bob", volume.Volume{Name: "sd-ok", Type: volume.TypeSecretdata, Extra: map[string]any{
		"target": "bobbucket/bob/user/docs",
	}})
	if got := w.cipherPrefixes("bobbucket"); len(got) != 1 || got[0] != "bob/user/docs" {
		t.Fatalf("同 owner 前缀应登记，got %v", got)
	}
}

// TestWiring_CipherPrefixReferenceCounted 两个 wrapper 共享同一前缀：删除其一时不得撤销
// （Important-3：前缀登记按 wrapper 索引并引用计数）。
func TestWiring_CipherPrefixReferenceCounted(t *testing.T) {
	t.Parallel()
	w := newCacheWiringFixture(t, func(cfg *config.Config) {
		cfg.Volumes = append(cfg.Volumes,
			config.VolumeConfig{Name: "base", Type: "webdav", Extra: cacheWiringExtra(false)},
		)
	})
	extra := map[string]any{"target": "base/alice/user/docs"}
	w.NoteVolume("", volume.Volume{Name: "sd1", Type: volume.TypeSecretdata, Extra: extra})
	w.NoteVolume("", volume.Volume{Name: "sd2", Type: volume.TypeSecretdata, Extra: extra})
	// 重复登记同一 wrapper 不得抬高计数。
	w.NoteVolume("", volume.Volume{Name: "sd1", Type: volume.TypeSecretdata, Extra: extra})
	if got := w.cipherPrefixes("base"); len(got) != 1 || got[0] != "alice/user/docs" {
		t.Fatalf("前缀登记不符: %v", got)
	}

	w.ForgetVolume("sd1")
	if got := w.cipherPrefixes("base"); len(got) != 1 {
		t.Fatalf("仍有 wrapper 引用时不得撤销前缀，got %v", got)
	}
	w.ForgetVolume("sd2")
	if got := w.cipherPrefixes("base"); len(got) != 0 {
		t.Fatalf("最后一个引用删除后应撤销前缀，got %v", got)
	}
}

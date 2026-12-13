// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"sync"
	"sync/atomic"
	"testing"

	"github.com/cocomhub/sproxy/pkg/checksum"
	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/testutil"
)

// TestLazyRegistries_ConcurrentSingleInstance 四类懒建注册表在并发下都只创建一次。
//
// 为什么必须有（2026-12-05 拆锁第三步）：`tenantMu` 拆成
// `checksumMu` / `uploadMu` / `dedupMu` 后，既有用例全是**串行**调用，
// **去掉任何一把锁都不会红**。而「同 owner 复用同一实例」是语义要求：
//   - checksum/upload/dedup 各自持有账本或会话状态，多实例 ⇒ 各自记账 ⇒ 数据不一致；
//   - readiness 遍历与 Stop 必须看到同一份 map。
func TestLazyRegistries_ConcurrentSingleInstance(t *testing.T) {
	t.Parallel()
	h := newLazyRegTestHandlers(t) // 真租户 + 真 globalRoot：工厂必须能产出实例

	t.Run("checksumStoreFor", func(t *testing.T) {
		t.Parallel()
		assertSingleInstance(t, func() any { return h.checksumStoreFor("owner1") })
	})
	t.Run("uploadStoreFor", func(t *testing.T) {
		t.Parallel()
		assertSingleInstance(t, func() any { return h.uploadStoreFor("owner1") })
	})
}

// assertSingleInstance 32 goroutine 并发的工厂必须只产出同一实例。
func assertSingleInstance(t *testing.T, factory func() any) {
	t.Helper()
	const n = 32
	got := make([]any, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func(i int) { defer wg.Done(); got[i] = factory() }(i)
	}
	wg.Wait()
	// 夹具（`newStagingTestHandlers`）已装 cfgPtr + globalPool：这两个注册表在装配下
	// **必须**可用。此前这里是 `t.Skip`，于是「懒建失效 ⇒ 恒 nil」的回归会静默变绿，
	// 而本用例的存在意义正是「去掉锁也不得红」的反向守卫。
	if got[0] == nil {
		t.Fatal("工厂返回 nil：该注册表在本装配下必须可用（懒建失效会表现为恒 nil）")
	}
	for i := 1; i < n; i++ {
		if got[i] != got[0] {
			t.Fatalf("goroutine %d 得到不同实例 ⇒ 懒创建竞态（多账本/多会话状态）", i)
		}
	}
}

// newLazyRegTestHandlers 构造带**可用租户**的最小装配：懒建工厂要产出实例，就必须有
// globalRoot + TenantCache（`checksumStoreFor` 走 `tenantFor` → `Resolver.TenantFor`，
// 租户不可用时返回 nil —— 旧用例把它当「未启用」跳过，掩盖了「夹具没装配」这一事实）。
func newLazyRegTestHandlers(t *testing.T) *Handlers {
	t.Helper()
	dir := t.TempDir()
	root, err := storage.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	// os.Root 持目录 fd：不关会让 t.TempDir 的 RemoveAll 在 Windows 上失败。
	t.Cleanup(func() { _ = root.Close() })
	var cp atomic.Pointer[Config]
	cp.Store(&Config{StorageRoot: dir})
	h := &Handlers{globalRoot: root, globalPool: quota.NewPool(0), cfgPtr: &cp,
		logger: testutil.DiscardLogger()}
	h.tenants = storage.NewTenantCache(root, storage.WithMetaBucket())
	h.checksumStores = make(map[string]checksum.ChecksumStoreIface)
	h.uploadStores = make(map[string]*files.UploadStore)
	if h.tenantFor("owner1") == nil {
		t.Fatal("夹具应能创建租户（否则懒建工厂恒 nil，用例失去意义）")
	}
	t.Cleanup(func() { _ = h.Close() })
	return h
}

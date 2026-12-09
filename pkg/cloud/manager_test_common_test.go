// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// manager_test_common_test.go 提供 pkg/cloud 域级用例的测试基座。
//
// 设计取法：本包的用例**只驱动领域对象**（`*CloudDownloadManager`），不经过装配层的
// HTTP 路由与 `Handlers`。故需要一个最小的 `cloudTestEnv`：它实现域声明的三个窄函数
// 类型（`TenantResolver`/`ChecksumResolver`/`QuotaResolver`）+ 租户扫描，并复刻装配层
// 中与云任务相关的那部分配额装配（租户 Scope + 功能桶子 Scope）。
//
// 边界（刻意不复制的东西）：
//   - 不做 HTTP 路由 / 认证（那是装配层的断言对象，相关用例留在 pkg/server）；
//   - 不复制 `bucket_limits` 的段树装配（云任务的配额只走功能桶根，本环境按同一挂载
//     语义建 5 个功能桶根 Scope，上限 0 = 不限量，与装配层 `ensureTenantQuotaLocked`
//     的默认形态一致）；
//   - `setOwnerQuota` 对应装配层的 `setTestOwnerQuota`（改 owner 配额后由 `quotaFor`
//     懒建的 Scope 上限生效——与本包用例的使用方式一致）。
package cloud

import (
	"fmt"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/checksum"
	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/storage/capacity"
	"github.com/cocomhub/sproxy/pkg/testutil"
)

// testLogger 返回静默的测试 logger（与 pkg/server 的 testLogger 同款：只放行 Error）。
func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError}))
}

// quotaBucketNames 是参与配额归集的功能桶名（与装配层的同名白名单一致）。
//
// 测试**允许**导入子包 `pkg/storage/capacity`：门禁 R2 只约束生产代码（archcheck 解析
// `go list` 的非测试导入集），这正是本环境能构造真实 `*capacity.StorageManager` 的原因。
var quotaBucketNames = []string{"user", "cloud", "archive", "chunk", "version", "meta"}

// cloudTestEnv 是域级用例的最小环境：真实租户缓存 + 真实 checksum 台账 + 真实配额 Scope。
type cloudTestEnv struct {
	root       string
	tenants    *storage.TenantCache
	globalPool *quota.Pool

	mu             sync.Mutex
	checksumStores map[string]*checksum.ChecksumStore
	quotaScopes    map[string]*quota.Scope
	quotaBuckets   map[string]map[string]*quota.Scope
	ownerQuotas    map[string]int64
}

// newCloudTestEnv 在 storageRoot 下装配最小环境。
func newCloudTestEnv(t *testing.T, storageRoot string) *cloudTestEnv {
	t.Helper()
	root, err := storage.OpenRoot(storageRoot)
	if err != nil {
		t.Fatalf("打开存储根失败: %v", err)
	}
	t.Cleanup(func() { _ = root.Close() })
	tenants := storage.NewTenantCache(root, storage.WithMetaBucket(), storage.WithLogger(testLogger()))
	// LIFO：本清理晚于 root.Close 注册 ⇒ 先关各租户子根，再关存储根
	// （Windows 上遗留打开的目录句柄会让 TempDir 清理失败）。
	t.Cleanup(func() { _ = tenants.Close() })
	env := &cloudTestEnv{
		root:           storageRoot,
		tenants:        tenants,
		globalPool:     quota.NewPool(0),
		checksumStores: map[string]*checksum.ChecksumStore{},
		quotaScopes:    map[string]*quota.Scope{},
		quotaBuckets:   map[string]map[string]*quota.Scope{},
		ownerQuotas:    map[string]int64{},
	}
	// checksum 台账带 debounce 落盘协程（savemerger）：不 Close 会在测试结束后仍写一次，
	// 与 t.TempDir() 的 RemoveAll 撞车（Windows 实测 `The directory is not empty`）。
	// LIFO：本清理**晚于** tenants.Close 注册 ⇒ 先停协程，再关租户/根句柄。
	t.Cleanup(func() {
		for _, cs := range env.checksumStores {
			if cs != nil {
				_ = cs.Close()
			}
		}
	})
	return env
}

// tenantFor 实现 TenantResolver（空 owner 归一为 anonymous，与领域约定一致）。
func (e *cloudTestEnv) tenantFor(owner string) *storage.Tenant {
	return e.tenants.TenantFor(storage.NormalizeOwner(owner))
}

// checksumStoreFor 实现 ChecksumResolver：per-tenant meta 桶下的 checksums.json。
// 返回类型放宽为 ChecksumStoreIface（与装配层 h.checksumStoreFor 一致；本地实现
// *ChecksumStore 自动满足）。
func (e *cloudTestEnv) checksumStoreFor(owner string) checksum.ChecksumStoreIface {
	owner = storage.NormalizeOwner(owner)
	e.mu.Lock()
	defer e.mu.Unlock()
	if cs, ok := e.checksumStores[owner]; ok {
		return cs
	}
	tnt := e.tenants.TenantFor(owner)
	if tnt == nil {
		return nil
	}
	// 复刻生产：台账经租户**卷句柄** + "meta/checksums.json" 相对路径。
	cs := checksum.NewChecksumStore(tnt.Root(), "meta/checksums.json", testLogger())
	e.checksumStores[owner] = cs
	return cs
}

// listTenantIDs 实现租户扫描（重启恢复用例使用）。
func (e *cloudTestEnv) listTenantIDs() []string {
	root, err := storage.OpenRoot(e.root)
	if err != nil {
		return nil
	}
	defer func() { _ = root.Close() }()
	return storage.ListOwners(root)
}

// setOwnerQuota 设置 owner 的租户配额上限（等价于装配层测试的 setTestOwnerQuota）。
// 仅对**之后**懒创建的 Scope 生效（与既有语义一致：Scope 一旦创建即固化上限）。
func (e *cloudTestEnv) setOwnerQuota(owner string, bytes int64) {
	e.mu.Lock()
	e.ownerQuotas[owner] = bytes
	e.mu.Unlock()
}

// ensureTenantQuota 懒建 owner 的租户 Scope 与功能桶子 Scope（复刻装配层语义的简化版）。
func (e *cloudTestEnv) ensureTenantQuota(owner string) (*quota.Scope, map[string]*quota.Scope) {
	if s, ok := e.quotaScopes[owner]; ok {
		return s, e.quotaBuckets[owner]
	}
	s := e.globalPool.Scope("/tenant/"+owner, e.ownerQuotas[owner])
	buckets := make(map[string]*quota.Scope, len(quotaBucketNames))
	for _, b := range quotaBucketNames {
		buckets[b] = s.Mount(b, 0)
	}
	e.quotaScopes[owner] = s
	e.quotaBuckets[owner] = buckets
	return s, buckets
}

// quotaFor 返回 owner 的租户 Scope（等价于装配层 Handlers.quotaFor）。
func (e *cloudTestEnv) quotaFor(owner string) *quota.Scope {
	e.mu.Lock()
	defer e.mu.Unlock()
	s, _ := e.ensureTenantQuota(storage.NormalizeOwner(owner))
	return s
}

// quotaBucketFor 返回 owner 下指定功能桶的 Scope（等价于装配层 Handlers.quotaBucketFor
// 的「单个功能桶名」用法——云任务只消费 cloud 桶）。
func (e *cloudTestEnv) quotaBucketFor(owner, bucket string) *quota.Scope {
	e.mu.Lock()
	defer e.mu.Unlock()
	_, buckets := e.ensureTenantQuota(storage.NormalizeOwner(owner))
	if buckets == nil {
		return nil
	}
	return buckets[bucket]
}

// cloudTestStorageManager 把真实 `*capacity.StorageManager` 适配为领域窄接口
// `StorageManager`。**只在测试中存在**：生产侧的同类适配器在 pkg/server
// （cloudStorageManager）——本包不得导入装配层，故测试自备一份（类别同样固定为 CategoryCloud）。
type cloudTestStorageManager struct{ m *capacity.StorageManager }

func (a cloudTestStorageManager) TryReserveCloud(n int64) error {
	return a.m.TryReserve(n, capacity.CategoryCloud)
}
func (a cloudTestStorageManager) ReleaseCloud(n int64) { a.m.Release(n, capacity.CategoryCloud) }
func (a cloudTestStorageManager) Usage() int64         { return a.m.Usage() }
func (a cloudTestStorageManager) MaxBytes() int64      { return a.m.MaxBytes() }

// newCloudTestManager 创建领域管理器（等价于 pkg/server 的同名测试辅助，但只依赖本环境的
// 窄函数，不经过 Handlers）。签名刻意与装配层版本一致（接收真实 `*capacity.StorageManager`
// 并在此包装），使迁入的用例零改动。返回 (manager, 环境)。
// newCloudTestManager 创建测试 CloudDownloadManager（env 自动装配）。
// opts 可选：测试注入构造 opt（如 RemoveFile）——**只能在创建时注入**（用户裁定
// 2026-10-07：禁止测试依赖全局函数/并发修改包级 seam，注入走结构体内部变量）。
// mustTaskDir 返回 owner/task 的**云端任务目录**；租户未装配属于**夹具缺陷**（不是可跳过的
// 环境条件）——测试管理器必须能解析 tenants，否则「造产物」的用例会静默跳过、失去覆盖。
//
// 为什么要 helper（2026-12-09 收敛）：此前 10 处各写一遍
//
//	dir := mgr.TaskDirFor(...)
//	if dir == "" { t.Skip("租户目录不可用（测试环境）") }
//
// —— 一是重复，二是 `t.Skip` 会把**夹具回归**伪装成「环境不支持」，让覆盖悄悄消失。
func mustTaskDir(t *testing.T, mgr *CloudDownloadManager, owner, taskID string) string {
	t.Helper()
	dir := mgr.TaskDirFor(owner, taskID)
	if dir == "" {
		t.Fatalf("夹具缺陷：TaskDirFor(%q,%q) 返回空（测试管理器必须装配 tenants）", owner, taskID)
	}
	return dir
}

func newCloudTestManager(t *testing.T, storageRoot string, sm *capacity.StorageManager, cfg *CloudDownloadConfig, opts ...CloudManagerOptions) (*CloudDownloadManager, *cloudTestEnv) {
	t.Helper()
	env := newCloudTestEnv(t, storageRoot)
	return newCloudTestManagerInEnv(t, env, sm, env.tenantFor, cfg, opts...), env
}

// newCloudTestManagerInEnv 与 newCloudTestManager 同构，但把租户解析器作为参数暴露：
// 用例可包装 env.tenantFor（例如「需要时返回 nil」）以确定性地制造「租户在任务存活期间
// 变不可用」这类状态，而不必依赖真实目录故障或时序。tenantFor 为 nil 时退回 env.tenantFor。
// opts 透传构造 opt（测试注入 RemoveFile 等实例字段，创建时一次性设置）。
func newCloudTestManagerInEnv(t *testing.T, env *cloudTestEnv, sm *capacity.StorageManager, tenantFor TenantResolver, cfg *CloudDownloadConfig, opts ...CloudManagerOptions) *CloudDownloadManager {
	t.Helper()
	if tenantFor == nil {
		tenantFor = env.tenantFor
	}
	var storageCap StorageManager
	if sm != nil {
		storageCap = cloudTestStorageManager{m: sm}
	}
	o := CloudManagerOptions{
		UploadsDir: env.root, Storage: storageCap, TenantFor: tenantFor,
		ChecksumStoreFor: env.checksumStoreFor, ListTenants: env.listTenantIDs,
		Logger: testLogger(), Config: cfg,
		QuotaFor: []QuotaResolver{func(owner string) *quota.Scope { return env.quotaBucketFor(owner, "cloud") }},
	}
	if len(opts) > 0 && opts[0].RemoveFile != nil {
		// RemoveFile 构造 opt（测试注入）：随构造器一次性设置，运行期不可变。
		o.RemoveFile = opts[0].RemoveFile
	}
	if len(opts) > 0 && opts[0].TransferFSFor != nil {
		o.TransferFSFor = opts[0].TransferFSFor // 转存目标卷解析（测试注入本地卷）
	}
	if len(opts) > 0 && opts[0].VolumeFor != nil {
		o.VolumeFor = opts[0].VolumeFor // 卷元信息（创建期转存路径校验用）
	}
	mgr := NewCloudDownloadManager(o)
	t.Cleanup(func() { mgr.Close() })
	return mgr
}

// waitUsage 等待配额 Scope 的 Usage 收敛到 want（有界超时）。
//
// 用途：DeleteTask/CancelTask 后的配额释放是**最终一致**（下载 goroutine 在 persist I/O
// 之后才经 cleanupRunning 执行 releaseAbandonedTaskScope；DeleteTask 观察到 running 为真时
// 把释放推迟到 goroutine 退出路径——见 manager_query.go DeleteTask 与 manager_task.go
// cleanupRunning）。测试不能在释放完成前断言 Usage，否则 CI 繁忙/慢环境（如 +Vault）下
// 偶发读到中间态（quota_sink_criteria_test.go 的 `tenant.Usage()=120 want 60` 即此类窗口）。
//
// 条件等待不掩盖真泄漏：若释放路径缺失，超时后 Usage 仍为旧值 → Fatalf（变异验证命中）。
func waitUsage(t *testing.T, s *quota.Scope, want int64, what string) {
	t.Helper()
	var got int64
	testutil.WaitFor(t, 10*time.Second, func() bool {
		got = s.Usage()
		return got == want
	}, func() string { return fmt.Sprintf("%s 等待 Usage 收敛到 %d，最后观测 %d", what, want, got) })
}

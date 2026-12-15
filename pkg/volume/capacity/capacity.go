// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package capacity 提供外部卷**卷级容量记账与强制**（C2 外部卷容量纳管）。
//
// 用户定案（2026-09-18 / 2026-10-10）：外部卷（配置卷 volumes[] 与用户卷
// /api/volumes/user，含 baidupcs/webdav/s3/secretdata）的本系统可用限额用**卷级计数**
// 强制——写入累计（超限 fail-closed 拒绝）、删除/覆盖/改名释放；与本地卷（owner_quotas
// 物理资源）不同，外部卷不占本机磁盘，限额是「本系统授权占用外部卷的额度」。
//
// **记账位于 FS 层**（`CapacityFS` 包在 backend FS 之外）：凡经 `be.FS()` 的写路径
// （HTTP 上传、云转存、同步 push、备份、服务端 Copy/Move）都被同一卷级计数器拦截，
// 从而保证「所有用户在该卷的占用之和 ≤ 卷限额」。
//
// **唯一实现**（用户裁定 2026-10-17：避免多套同时存在导致复杂性）：卷级记账由
// **分片日志账本**（`ledger.go` 的 `LedgerCounter`）承担 —— 此前两套「单写者假设」的
// 持久化计数器（`VolumeCapacityCounter`、`PoolCounter`）已**删除** ✗：多进程共享同一卷时
// 二者都会丢失更新 ⇒ 可同时通过 ⇒ 总和超限。
//
// 组件：
//   - Counter：卷级计数抽象（TryAdd/Release/Used/Capacity）。
//   - LedgerCounter：分片日志账本适配（**唯一实现**，跨进程正确）。
//   - CapacityFS：sync.FS 装饰器（覆盖写差分 + 透传全部可选能力 + 变更后持久化）。
//   - Backend：把 ExternalBackend 的 FS 包为 CapacityFS 的 backend 包装。
package capacity

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/cocomhub/sproxy/internal/sourcepath"
	"github.com/cocomhub/sproxy/pkg/files/meta"
	"github.com/cocomhub/sproxy/pkg/quota"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// ErrVolumeFull 是卷容量超限哨兵（fail-closed：调用方 errors.Is 识别并映射 507）。
var ErrVolumeFull = errors.New("volume capacity exceeded")

// FSDecorator 是**整卷数据面**的 FS 装饰器：把 `WrapStorageVolume` 内**一次取得**的原始卷 FS
// 包成装饰后视图（如「远程卷本地缓存卷」的 cache FS）。
//
// 设计要点（避免新增卷 FS 直连点）：装饰在 `WrapStorageVolume` **唯一入口内部**应用 ⇒
// 全部 4 个装配入口零改动自动继承，且卷 FS 仍只取一次；R27 门禁预算不上调。
//
// `raw` 是未装饰的原始卷 FS；返回 nil 视为「不装饰」（按原始 FS 处理）。
type FSDecorator func(volumeName string, raw syncpkg.FS) syncpkg.FS

// 进程级 FS 装饰器（装配期一次性设置；并发安全）。局部注入走 `WithFSDecorator`，优先于此处。
var (
	fsDecoratorMu sync.RWMutex
	fsDecorator   FSDecorator
)

// SetFSDecorator 设置**进程级** FS 装饰器（装配期一次性；传 nil 清除），并发安全。
//
// 4 个装配入口经 `WrapStorageVolume` 自动继承，无需逐个改动。测试应优先用
// `WithFSDecorator` 做局部注入（避免全局状态污染，可 `t.Parallel`）。
func SetFSDecorator(fn FSDecorator) {
	fsDecoratorMu.Lock()
	fsDecorator = fn
	fsDecoratorMu.Unlock()
}

// currentFSDecorator 读取当前进程级装饰器（并发安全）。
func currentFSDecorator() FSDecorator {
	fsDecoratorMu.RLock()
	defer fsDecoratorMu.RUnlock()
	return fsDecorator
}

// Counter 是卷级容量记账抽象。
//
// TryAdd 在写入前累计 size，超限返回（包装 ErrVolumeFull）且不改变 used；
// Release 在删除/覆盖/改名后释放；Used/Capacity 供查询。
type Counter interface {
	TryAdd(size int64) error
	Release(size int64)
	Used() int64
	Capacity() int64
	// Flush 是落盘钩子（幂等；账本实现为 no-op）。
	//
	// **账本策略（2026-10-17 唯一实现）**：每次增减**即时追加**分片日志（Add 同步落盘），
	// 崩溃最多丢「未 flush 的增量」= 少计（fail-open 方向，由对账周期收敛）；减少方向由
	// Release 钳制防负漂移。旧单文件计数器的「减少节流」策略已随其删除。
	Flush() error
}

// syncDir fsync 目录项（best-effort；Windows 上打开目录可能失败 → 忽略）。
func syncDir(dir string) error {
	d, err := os.Open(dir) //nolint:gosec // 目录路径由调用方给定（卷内元数据目录）
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	if serr := d.Sync(); serr != nil {
		// 部分平台不支持目录 fsync（EINVAL/Windows）：非致命，忽略。
		return nil //nolint:nilerr // 目录 fsync 不支持的平台视为成功
	}
	return nil
}

// CapacityFS 是外部卷 sync.FS 装饰器（卷级记账强制 + 能力透传）。
//
// 记账规则（覆盖所有 FS 变更面，防重复计数）：
//   - WriteFile：stat 旧文件大小 prev，净增 delta=size-prev；delta>0 先 TryAdd（超限拒绝），
//     写成功后若 delta<0 释放；写失败回滚 delta。
//   - WriteIfAbsent：目标不存在先 TryAdd(size)，返回 (false,nil)/err 时回滚。
//   - Delete：stat 旧大小，删除成功后释放。
//   - Rename/Move：目标旧大小在成功后释放（源已在账上）。
//   - Copy：先 TryAdd(源大小)，成功后释放目标旧大小；失败回滚。
//   - Link：硬链接共享 inode，不新增字节，不计。
//
// 变更后 best-effort 持久化（counter 实现 Save 时）。
type CapacityFS struct {
	inner   syncpkg.FS
	counter Counter
}

// Wrap 包装 fs 为带卷级计数的 FS（counter 为任意 Counter 实现）。
func Wrap(fs syncpkg.FS, c Counter) *CapacityFS {
	return &CapacityFS{inner: fs, counter: c}
}

// WrapStorageVolume 是「**整卷容量** + **配额层**」的**唯一构造入口**（设计 §9.1 片 3b）。
//
// **为何收敛到一处**：整卷记账此前散在 **5 个装配点**各自 `WrapBackend`（配置卷 / 用户卷 /
// 封装卷 / secretdata / 恢复）⇒ **漏一处即「静默无限额」** ✗（新卷型、新装配路径不会报错）——
// 这正是设计 §0 的根因形态：记账是**横切关注点**却实现成 **N 个调用点各自的义务**。
// 本函数把「`CapacityFS` 执行 + `QuotaVolume` 持有」绑定为**一个原子动作** ⇒ **不可能只做一半** ✓；
// 并由 R29 门禁钉住（非测试源码不得直接调 `WrapBackend`）。
//
// **单账本保证**（**不是**两个账本 ✗）：`QuotaVolume` 与 `CapacityFS` 共享**同一个 `counter`
// 实例** ✓ ⇒ ① **执行**（写路径拦截、fail-closed）由 `CapacityFS` 负责；② **查询与结算**
// （`Capacity`/`VolumeUsed`/`Reserve` 的整卷侧）由 `QuotaVolume` 负责 —— 二者是同一本账 ✓。
// 故本函数不得传入两个不同来源的计数器 ✗。
//
// 分工边界（避免误改）：本函数**不**改变写路径的强制点（仍在 `CapacityFS` ✓）⇒ 行为不变 ✓；
// 当写内核改由 `QuotaVolume.Reserve` 统一预占时（设计片 5/6），才**同片删除** `CapacityFS`
// 的重复强制 ✗（现在删就是丢强制 ✗）。
func WrapStorageVolume(name string, be registry.ExternalBackend, scopes registry.UserScopeResolver, pool *quota.Pool, maxBytes, baselineUsed int64, opts ...WrapOption) registry.ExternalBackend {
	if be == nil {
		return nil
	}
	cfg := wrapConfig{}
	for _, o := range opts {
		if o != nil {
			o(&cfg)
		}
	}
	// **唯一实现**：卷级记账 = 分片日志账本。账本底座默认是**原始**卷 FS（不经 `CapacityFS`
	// ⇒ 天然不自记账）；加密卷（secretdata）经 `WithLedgerDir` 改落**节点本地**明文目录
	// （写加密卷上会被加密成随机 blob，污染卷物理布局 ✗）。节点标识**内部自算**（hostname+pid）
	// ⇒ 装配点无选项 plumbing ⇒ **不可能漏接**（此前 5 个装配点各自 NewPoolCounter* 正是
	// 「漏一处即静默无限额」的根因）。
	var counter *LedgerCounter
	// `be.FS()` 只取一次（同一实例），既作数据面也（默认）作账本底座 ⇒ **不新增直连调用**。
	raw := be.FS()
	// **数据面**可套 FS 装饰器（缓存等横切装饰的唯一应用点）：局部 option 优先于进程级。
	// **账本底座**始终用未装饰的 `raw`（见下）⇒ 账本自身不自记账、不被装饰层改写。
	data := raw
	decorator := cfg.fsDecorator
	if decorator == nil {
		decorator = currentFSDecorator()
	}
	if decorator != nil {
		// 装饰器返回 nil 视为「不装饰」（防御：nil 内层会让后续 FS 调用 panic）。
		decoratorName := name
		if cfg.decoratorKey != "" {
			decoratorName = cfg.decoratorKey
		}
		if decorated := decorator(decoratorName, raw); decorated != nil {
			data = decorated
		}
	}
	switch {
	case cfg.ledgerDir != "":
		counter = newVolumeLedgerCounterLocal(cfg.ledgerDir, maxBytes, pool, baselineUsed)
	case cfg.ledgerDirIfLocal != "":
		// 本地性探测在此（已取 raw）：仅本地卷落节点本地账本；共享卷账本留卷 FS。
		if lv, ok := raw.(syncpkg.LocalVolume); ok && lv.IsLocalVolume() {
			counter = newVolumeLedgerCounterLocal(cfg.ledgerDirIfLocal, maxBytes, pool, baselineUsed)
		} else {
			counter = newVolumeLedgerCounter(raw, maxBytes, pool, baselineUsed)
		}
	default:
		counter = newVolumeLedgerCounter(raw, maxBytes, pool, baselineUsed)
	}
	qv := registry.NewQuotaVolume(storageVolumeOf{name: name, ExternalBackend: be}, scopes, pool, counter, nil)
	// 🔴 **能力透传必须走原后端 `be`**（不是 `qv`）：`Backend` 以**内嵌**方式转发后端级可选能力
	// （`HealthProbe` / `Presigner` / `URLResolver` / `VolumeStatsProvider` / `StagingQuota*`）——
	// 若内嵌 `qv`（只有 Name/Kind/FS/Close ✗），这些能力会**静默丢失** ✗（实测：外部卷探针由
	// healthy/degraded 退化为 unknown ✗，`volumes_probe_test.go` 当场拦下 ✓）。
	// ⇒ **数据面**取装饰后的 FS（无装饰器时即 `raw`/`qv.FS()` 同一实例 ✓）、**能力面**取原后端 ✓。
	// `quota` 字段暴露配额层（统一查询面 ✓），与 `fs` 的 counter 共享同一实例 ✓（单账本）。
	// `fs` 包**装饰后**的数据面 `data`；账本底座 `counter` 建在未装饰的 `raw` 上。
	return &Backend{ExternalBackend: be, fs: Wrap(data, counter), quota: qv}
}

// WrapOption 定制 WrapStorageVolume 的装配行为。
type WrapOption func(*wrapConfig)

type wrapConfig struct {
	// ledgerDir 非空 ⇒ 账本落**节点本地**明文目录（否则默认建在卷 FS 上）。
	ledgerDir string
	// ledgerDirIfLocal 非空 ⇒ 账本落**节点本地**明文目录——**仅当卷 FS 自述本地**
	// （单实例专用）时；非本地（共享底层）⇒ 账本留卷 FS。
	ledgerDirIfLocal string
	// fsDecorator 非 nil ⇒ 数据面套该 FS 装饰器（局部注入，优先于进程级 SetFSDecorator）。
	fsDecorator FSDecorator
	// decoratorKey 非空 ⇒ 传给 FSDecorator 的卷身份键（用户维度卷命名空间：用户卷传
	// VolumeInstanceKey(owner,name)，全局配置卷用默认 name 保持零回归）。
	decoratorKey string
}

// WithFSDecoratorKey 为本次 WrapStorageVolume 指定传给 FS 装饰器的卷身份键
// （仅影响装饰器查卷事实/策略的键，不改变对外卷名与配额键）。
func WithFSDecoratorKey(key string) WrapOption {
	return func(c *wrapConfig) { c.decoratorKey = key }
}

// WithLedgerDir 指定账本的**节点本地**落点（明文目录）。
//
// 默认账本建在卷 FS 上（`be.FS()`）；对**加密卷**（secretdata）必须传：账本写加密卷上
// 会被加密成随机名**内容分块** ⇒ 污染卷物理布局（E2E「内容分块清空」断言实测拦截）✗。
// 本地目录语义：secretdata `target: local` 为**单实例**专用（无跨进程共享需求）⇒
// 落节点本地目录正确，重启仍从已占用起算 ✓。
func WithLedgerDir(dir string) WrapOption {
	return func(c *wrapConfig) { c.ledgerDir = dir }
}

// WithLedgerDirIfLocal 指定账本的**节点本地**落点——**仅当卷 FS 自述本地**时生效。
//
// **为什么按本地性而非卷类型门控**（安全评审 2026-10-18）：加密卷（secretdata）在卷 FS 上
// 写账本会被加密成随机 blob（污染卷物理布局，E2E 断言拦截）⇒ 需要落本地；但若该加密卷的
// 底层是**共享卷**（多实例并发访问），落节点本地会**失去跨进程可见性** ⇒ 各实例独立计数
// ⇒ 配额强制被绕过（可超限）。故仅**本地**卷落本地账本；共享卷保留卷内账本（跨进程正确，
// 代价是 blob 形态——共享卷无「内容分块清空」判据）。
//
// 本地性探测在 `WrapStorageVolume` **内部**完成（已取卷 FS 一次）⇒ 装配点不再出现
// 卷 FS 直连（R27 门禁：`internal/archcheck/external_fs_calls.tsv` 无新增登记）。
func WithLedgerDirIfLocal(dir string) WrapOption {
	return func(c *wrapConfig) { c.ledgerDirIfLocal = dir }
}

// WithFSDecorator **局部注入**数据面 FS 装饰器（优先于进程级 `SetFSDecorator`）。
//
// 装配期生产路径用进程级 setter（一次设置、4 入口自动继承）；测试用本 option 局部注入
// ⇒ 不触碰全局状态、可 `t.Parallel`。语义同 `FSDecorator`：返回 nil 视为不装饰。
func WithFSDecorator(fn FSDecorator) WrapOption {
	return func(c *wrapConfig) { c.fsDecorator = fn }
}

// storageVolumeOf 把「外部后端 + 已知卷名」提升为**统一存储卷视图**。
//
// 为何需要：`registry.ExternalBackend` 只有 `FS()+Close()`（无 `Name()`/`Kind()` ✗）而
// `registry.StorageVolume` 要求四方法。上游装配点本就知道卷名 ⇒ **显式传入**
// （禁从 FS 反推卷名 ✗：那会把存储身份变成隐式契约）。
//
// **Kind 恒为 `KindStorage`**：本入口**仅**用于承载真实字节的存储卷
// （配置卷/用户卷/secretdata 底层卷等）。封装卷（`KindWrapper`）按设计 §1.4
// **零配额代码** ✗ ⇒ 它们不走本入口（保留 `WrapBackend`，见 R29 登记理由）。
type storageVolumeOf struct {
	registry.ExternalBackend
	name string
}

func (s storageVolumeOf) Name() string      { return s.name }
func (s storageVolumeOf) Kind() volume.Kind { return volume.KindStorage }

// Counter 返回底层计数器（查询/持久化）。
func (f *CapacityFS) Counter() Counter { return f.counter }

// NewVolumeCounter 在**原始**卷 FS 上构造卷级计数器（分片日志账本）。
//
// 供**不走** `WrapStorageVolume` 的装配路径使用（封装卷 `WrapBackend` 等）：语义与
// `WrapStorageVolume` 内部完全一致（同一实现、同一落点、同一节点标识）⇒ **仍只有一套**。
func NewVolumeCounter(raw syncpkg.FS, maxBytes int64, pool *quota.Pool) Counter {
	return newVolumeLedgerCounter(raw, maxBytes, pool, 0)
}

// NewLocalVolumeCounter 在**节点本地明文目录**上构造卷级计数器（分片日志账本）。
//
// 语义与 `newVolumeLedgerCounterLocal` 完全一致（`WrapStorageVolume` 的 `WithLedgerDir` 内部
// 实现）：节点本地目录建账本失败 = 环境故障（权限/磁盘）⇒ **不得降级内存**（降级 ⇒ 重启后
// 账本空、used 回到陈旧基线 ⇒ 限额放宽 fail-open）⇒ 按 fail-closed 拒写 + Degraded 告警。
//
// 供 `WrapBackend` 装配路径（封装卷）在**底层为外部卷**（网盘/对象存储：`IsLocalVolume()` 恒
// false、账本写卷 FS = 加密 blob/远端对象不可解析 ⇒ 恒 degraded 拒写）时把账本落**节点本地**
// （与 `pkg/server/volumes.go` 对 baidupcs 外部卷无条件落本地同构）。
func NewLocalVolumeCounter(dir string, maxBytes int64, pool *quota.Pool) Counter {
	return newVolumeLedgerCounterLocal(dir, maxBytes, pool, 0)
}

// VolumeLimitPath 返回用户卷**上限**的持久化路径（**F6 继承来源**）。
//
// 为什么上限**不放在账本里**（设计 §3.6.1）：账本必须落在**共享卷**上（跨进程可见 ✓），
// 而卷 FS 可能承载不了账本（⇒ 运行时降级为内存 ⇒ **不持久** ✗）⇒ 若上限依赖账本，
// F6（`delete+recreate` 以 `capacity:0` 继承旧上限）就会在那些卷上**静默失效** ✗。
// 上限是**配置**（非计数）⇒ 落**节点本地存储根**（恒可写 ✓、与卷 FS 能力无关 ✓）。
func VolumeLimitPath(storageRoot, owner, name string) string {
	return filepath.Join(storageRoot, owner, "meta", "volume", name+".limit")
}

// LoadVolumeLimit 返回创建用户卷时应使用的**上限**（**F6 语义唯一落点**，用户裁定 2026-10-12）：
//   - `unlimited` ⇒ 0（显式不限；调用方随后以 0 覆盖持久化值）；
//   - `capacity > 0` ⇒ 该值；
//   - `capacity == 0` 且未 unlimited ⇒ **继承已持久化上限**（否则 `delete+recreate` 写
//     `capacity:0` 即**解除上限** ✗ —— 远端字节仍在）。
//
// 读不到（不存在/损坏）⇒ 0（语义与「从未有过」一致）。
func LoadVolumeLimit(path string, capacity int64, unlimited bool) int64 {
	if unlimited || capacity > 0 {
		return capacity
	}
	b, err := os.ReadFile(path) //nolint:gosec // 路径由装配层给定的存储根拼接
	if err != nil {
		return 0
	}
	// 状态文件是**两行**（limit / used）⇒ 只取第一行（曾因整段 TrimSpace 后解析两行而恒 0 ✗）。
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	n, perr := strconv.ParseInt(strings.TrimSpace(lines[0]), 10, 64)
	if perr != nil || n < 0 {
		return 0
	}
	return n
}

// LoadVolumeUsed 读回已持久化的**用量基线**（不存在/损坏 ⇒ 0）。
//
// 为什么用量也要落本地（设计 §3.6.3）：卷内账本是**best-effort**（卷 FS 可能承载不了 ⇒ 内存降级
// ⇒ 不持久 ✗）；而「delete+recreate 不得归零绕过限额」是**硬要求** ✓ ⇒ 必须有**恒可用**的
// 本地基线 ✓（节点本地 POSIX 文件系统 ✓ 不依赖任何卷 FS 能力 ✓）。
// 账本仍是**权威**（强制与查询都用它 ✓）；本文件只是**创建时注入的种子** ✓。
func LoadVolumeUsed(path string) int64 {
	b, err := os.ReadFile(path) //nolint:gosec // 路径由装配层给定的存储根拼接
	if err != nil {
		return 0
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) < 2 {
		return 0
	}
	n, perr := strconv.ParseInt(strings.TrimSpace(lines[1]), 10, 64)
	if perr != nil || n < 0 {
		return 0
	}
	return n
}

// WriteVolumeState 持久化用户卷的**生效上限 + 当前用量基线**（best-effort；单文件两行）。
//
// 单文件而非两个：二者同生命周期（随卷元数据一起保留/删除）⇒ 一份状态、一次原子写 ✓。
func WriteVolumeState(path string, limit, used int64) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	body := strconv.FormatInt(limit, 10) + "\n" + strconv.FormatInt(used, 10) + "\n"
	// **原子写**（评审 S4）：直接 os.WriteFile 崩溃会留下残缺文件 ⇒ `LoadVolumeLimit`
	// 解析失败返回 0 ⇒ 已持久化上限被抹成「不限」（`delete+recreate` 绕过限额，fail-open ✗）。
	// tmp + rename 原子替换 ⇒ 正式文件恒为完整两行；失败清理 tmp、旧文件保持。
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(body), 0o644); err != nil { //nolint:gosec // 同上
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// volumeNodeID 返回本进程的账本节点标识（hostname + pid）。
//
// 为何含 pid：同主机多进程必须写**不同分片**（否则共享分片 ⇒ 远端 FS 上读-改-写互相覆盖 ✗）。
// 代价：每次重启产生新分片（旧分片仍在 ⇒ 和仍正确），由对账后的分片回收收敛。
func volumeNodeID() string {
	h, err := os.Hostname()
	if err != nil || h == "" {
		h = "unknown"
	}
	if id := stableLedgerNodeID(h); id != "" {
		return id
	}
	// 槽位全部被占用（同主机并发进程过多）/本地缓存目录不可用：回退到进程唯一 ID。
	return h + "-" + strconv.Itoa(os.Getpid())
}

// newVolumeLedgerCounter 在**原始**卷 FS 上建账本并适配为卷级计数器，同时持久化**上限**
// （F6 的继承来源）。建账本失败**不得静默无额度** ✗ ⇒ 返回降级计数器（所有写 fail-closed
// 并计入可观测指标，直到运维介入）。
func newVolumeLedgerCounter(raw syncpkg.FS, maxBytes int64, pool *quota.Pool, baselineUsed int64) *LedgerCounter {
	led, err := OpenLedgerFS(raw, LedgerDirName, volumeNodeID())
	if err != nil {
		// 卷 FS 承载不了账本（不支持建目录/列目录）⇒ **退回内存账本**：
		// 进程内上限**仍然强制**（不静默放宽 ✗），只是失去跨进程可见性 ⇒ 计数 + 告警。
		ledgerMemFallback.Add(1)
		mem, merr := OpenMemLedger(volumeNodeID())
		if merr != nil {
			return &LedgerCounter{max: maxBytes, initErr: merr}
		}
		if baselineUsed > 0 {
			if aerr := mem.Add(baselineUsed); aerr != nil {
				ledgerBaselineFail.Add(1)
				return &LedgerCounter{max: maxBytes, initErr: fmt.Errorf("capacity: 基线注入失败（内存账本）: %w", aerr)}
			}
		}
		return NewLedgerCounter(mem, maxBytes).WithPool(pool)
	}
	// 基线注入（幂等）：仅当账本**当前为空**时写入 ⇒ 不会因重复装配而翻倍 ✓。
	if baselineUsed > 0 {
		if cur, ok := led.Total(); ok && cur == 0 {
			if aerr := led.Add(baselineUsed); aerr != nil {
				// 注入失败 ⇒ **基线丢失** ⇒ 同名重建后从 0 起算 ⇒ 限额放宽（fail-open，本包最危险
				// 形态）⇒ 按 fail-closed 拒写 + 计数可观测（独立审核 P2，2026-10-18）。
				ledgerBaselineFail.Add(1)
				return &LedgerCounter{max: maxBytes, initErr: fmt.Errorf("capacity: 基线注入失败: %w", aerr)}
			}
		}
	}
	return NewLedgerCounter(led, maxBytes).WithPool(pool)
}

// newVolumeLedgerCounterLocal 在**节点本地**明文目录上建账本并适配为卷级计数器
// （加密卷专用；语义与 newVolumeLedgerCounter 一致，只是落点不经卷 FS）。
//
// 供**加密卷**（secretdata）使用：账本若写在加密卷 FS 上，分片/索引文件会被加密为
// 随机名**内容分块** ⇒ 卷物理布局被污染（E2E「内容分块清空」断言实测拦截），且干扰
// 卷内对账/GC。secretdata `target: local` 是**单实例**专用（无跨进程共享需求）⇒
// 落节点本地目录语义正确，重启仍从已占用起算 ✓。
func newVolumeLedgerCounterLocal(dir string, maxBytes int64, pool *quota.Pool, baselineUsed int64) *LedgerCounter {
	led, err := OpenLedger(dir, volumeNodeID())
	if err != nil {
		// 节点本地目录（节点盘）建账本失败 = **环境故障**（权限/磁盘）。**不得降级内存** ✗：
		// 降级 ⇒ 重启后账本空、used 回到陈旧基线 ⇒ 限额放宽（fail-open，本包最危险形态）。
		// 按 fail-closed：该卷拒绝新写入（`initErr` ⇒ TryAdd 拒 + Degraded 告警），
		// 直到运维修复本地目录。与卷 FS 版（newVolumeLedgerCounter）区分：卷 FS 承载不了
		// ⇒ 内存降级（跨进程 best-effort）；节点盘失败 ⇒ 全局故障，必须 fail-closed。
		return &LedgerCounter{max: maxBytes, initErr: err}
	}
	// 基线注入（幂等）：仅当账本**当前为空**时写入 ⇒ 不会因重复装配而翻倍 ✓。
	if baselineUsed > 0 {
		if cur, ok := led.Total(); ok && cur == 0 {
			if aerr := led.Add(baselineUsed); aerr != nil {
				// 注入失败 ⇒ **基线丢失** ⇒ 同名重建后从 0 起算 ⇒ 限额放宽（fail-open，本包最危险
				// 形态）⇒ 按 fail-closed 拒写 + 计数可观测（独立审核 P2，2026-10-18）。
				ledgerBaselineFail.Add(1)
				return &LedgerCounter{max: maxBytes, initErr: fmt.Errorf("capacity: 基线注入失败: %w", aerr)}
			}
		}
	}
	return NewLedgerCounter(led, maxBytes).WithPool(pool)
}

// WriteFromStagedPath staging 路径复用 + **卷级记账**（与 WriteFile 同一预留/结算内核）。
//
// 为什么不能只转发（审查 Important A）：下层 `WriteFromStagedPath` 不经 reader，若本层直接
// 委托则主文件**不进卷账本**——`vol_capacity` 的 fail-closed `TryAdd` 对该路径失效、池 usage
// 偏低且无兜底（基线走 WriteFile 是记账的 ⇒ 行为回归）。
//
// 口径与 WriteFile 一致：覆盖写先取 prev（物理占用），声明长度已知则按 physBound 预留、
// 写失败走 `settleAfterWriteError` 复核（远端可能已提交），成功后以**实测物理占用**结算，
// 实测不可用时回落「声明大小 / staged 文件大小」。未知长度（size<=0）不预留、写后按实测
// 结算（超限则删除对象并返回错误）。
func (f *CapacityFS) WriteFromStagedPath(ctx context.Context, relPath, stagedPath string, size, mtime int64) error {
	sp, ok := f.inner.(syncpkg.StagedPathReuse)
	if !ok {
		return fmt.Errorf("capacity: 底层未实现 WriteFromStagedPath: %w", syncpkg.ErrUnsupported)
	}
	prev := f.physSize(ctx, relPath)
	reserved := int64(0)
	if size > 0 {
		if d := f.physBound(size) - prev; d > 0 {
			if err := f.counter.TryAdd(d); err != nil {
				return err
			}
			reserved = d
		}
	}
	if err := sp.WriteFromStagedPath(ctx, relPath, stagedPath, size, mtime); err != nil {
		f.settleAfterWriteError(ctx, relPath, prev, reserved, size)
		return err
	}
	effective := f.physSize(ctx, relPath)
	if effective <= 0 {
		effective = stagedLogicalSize(stagedPath, size)
	}
	if effective <= 0 && size > 0 {
		effective = size
	}
	return f.settle(ctx, relPath, prev, reserved, effective, size)
}

// stagedLogicalSize 返回 staged 文件的逻辑大小（物理占用不可得时的记账回落）。
// 声明 size>0 优先采信调用方（与 WriteFile 的 size 口径一致）；否则 stat 暂存文件。
func stagedLogicalSize(stagedPath string, size int64) int64 {
	if size > 0 {
		return size
	}
	if fi, err := os.Stat(stagedPath); err == nil && fi.Mode().IsRegular() {
		return fi.Size()
	}
	return 0
}

// Inner 返回被包装的底层 FS（透明装饰器下探标记——trusted.Wrap 据此区分「转发层」
// 与「卷自带 meta」，避免把 CapacityFS 的 FileMeta 转发误判为自带 Provider）。
func (f *CapacityFS) Inner() syncpkg.FS { return f.inner }

// Flush 把待落盘的变更写入快照（关机/卸载卷/对账前调用；幂等）。
// **F9 说明**：`CapacityFS` 自身不再在每次写/删后落盘——落盘策略由计数器决定（增加恒同步、
// 减少节流），见 `Counter.Flush` 文档。
func (f *CapacityFS) Flush() error { return f.counter.Flush() }

// innerSize 返回 rel 当前大小（不存在/目录 → 0）。
func (f *CapacityFS) innerSize(ctx context.Context, rel string) int64 {
	if e, err := f.inner.Stat(ctx, rel); err == nil && e != nil && !e.IsDir {
		return e.Size
	}
	return 0
}

func (f *CapacityFS) ListDir(ctx context.Context, p string) ([]syncpkg.Entry, error) {
	return f.inner.ListDir(ctx, p)
}

func (f *CapacityFS) Stat(ctx context.Context, p string) (*syncpkg.Entry, error) {
	return f.inner.Stat(ctx, p)
}

// SourceStat 转发「非合成 Stat」（R21/R24）：本层不改写 Stat，故等价转发；内层无该能力时回落普通 Stat。

func (f *CapacityFS) SourceStat(ctx context.Context, p string) (*syncpkg.Entry, error) {
	return syncpkg.SourceStatVia(ctx, f.inner, p, nil)
}
func (f *CapacityFS) OpenRead(ctx context.Context, p string) (io.ReadCloser, error) {
	return f.inner.OpenRead(ctx, p)
}

func (f *CapacityFS) WriteFile(ctx context.Context, key syncpkg.LogicalKey, relPath string, r io.Reader, size, mtime int64) error {
	// **物理口径**（用户裁定 2026-10-29）：prev/预留/结算一律按卷自报实际占用
	// （加密卷含 chunk 头/meta pad/parity）；无物理能力的卷回落逻辑字节（零回归）。
	prev := f.physSize(ctx, relPath)
	// 声明长度已知（>0）时先预留（超限 fail-closed 拒绝写入）；未知/非法（<=0，如
	// 分块传输 ContentLength=-1 / copyMeta）不预留，写后按**实测字节**结算。
	reserved := int64(0)
	if size > 0 {
		if d := f.physBound(size) - prev; d > 0 {
			if err := f.counter.TryAdd(d); err != nil {
				return err
			}
			reserved = d
		}
	}
	cr, src := newCountingReader(r)
	if err := f.inner.WriteFile(ctx, key, relPath, src, size, mtime); err != nil {
		// **写错误 ≠ 未落盘**（评审 F2）：远端后端无原子 rename，响应超时/连接中断时对象
		// 可能已提交——此前一律 Release(reserved) 假定未落盘 ⇒ used 永久偏低（限额可穿透）。
		// 改为 Stat 复核实测并结算（无法复核则保留预留，宁可偏高）。
		f.settleAfterWriteError(ctx, relPath, prev, reserved, size)
		return err
	}
	// 结算：以写后**实测物理占用**为准（物理能力可用时），否则用实际被读取的逻辑字节；
	// effective <= 0 时才回落声明值（inner 忽略 reader 但仍写 size 字节的极端实现）。
	effective := f.physSize(ctx, relPath)
	if effective <= 0 {
		effective = cr.n
	}
	if effective <= 0 && size > 0 {
		effective = size
	}
	if serr := f.settle(ctx, relPath, prev, reserved, effective, size); serr != nil {
		return serr
	}
	return nil
}

// settleAfterWriteError 是**写失败后**的记账复核（评审 F2）：远端后端（baidupcs/s3 等）
// 无原子 rename，「写错误」不代表「未落盘」——响应超时/连接中断时对象可能已提交。故不用
// 「释放预留」假定未落盘，而是 Stat 复核实测值并结算到实测（本地卷/未提交场景 Stat 仍见旧
// 对象 → 结算回旧口径，不泄漏占用）。
//
// **Stat 无法复核时保留预留不清账**（宁可偏高——限额宁紧勿松，运维可对账；绝不静默少计）。
func (f *CapacityFS) settleAfterWriteError(ctx context.Context, relPath string, prev, reserved, size int64) {
	actual, ok := f.physSizeChecked(ctx, relPath)
	if !ok {
		return
	}
	if serr := f.settle(ctx, relPath, prev, reserved, actual, size); serr != nil {
		// `settle` 在「未知长度 + 补记失败」时**已删除对象**恢复「Σ占用 ≤ 卷限额」不变量
		// 并返回错误 —— 此处**只退回预留**。
		//
		// 历史缺陷（2026-12-11 覆盖率补洼时发现）：这里曾再 `inner.Delete` 一次 ⇒
		// 超限时对同一 rel **重复删除**（远端卷多一次 API 调用/限流，且第一次删除失败、
		// 第二次成功时语义混乱）。对象是否删除由 `settle` 唯一决定。
		f.counter.Release(reserved)
	}
}

// innerSizeChecked 返回 rel 的实测大小；ok=false = Stat 调用失败（**与「不存在」区分**——
// 不存在是 (0, true)，用于「复核不可用 → 宁可偏高」的判据）。
func (f *CapacityFS) innerSizeChecked(ctx context.Context, rel string) (int64, bool) {
	e, err := f.inner.Stat(ctx, rel)
	if err != nil {
		return 0, false
	}
	if e == nil || e.IsDir {
		return 0, true
	}
	return e.Size, true
}

// settle 写后结算：按实测补记/退还。未知长度路径（size<=0）无法写前 fail-closed——
// 若补记失败（超出卷限额），删除刚写对象并返回错误，恢复「Σ占用 ≤ 卷限额」不变量。
// 声明长度路径写前已预留，补记失败仅可能是并发漂移，记不了即保留（不误删已成功写入）。
func (f *CapacityFS) settle(ctx context.Context, relPath string, prev, reserved, effective, size int64) error {
	switch adj := (effective - prev) - reserved; {
	case adj > 0:
		if err := f.counter.TryAdd(adj); err != nil {
			if size <= 0 {
				_ = f.inner.Delete(ctx, relPath)
				return err
			}
		}
	case adj < 0:
		f.counter.Release(-adj) // 覆盖写变小 / 多预留
	}
	return nil
}

// countingReader 记录底层实际被读取的字节（记账以实测为准，防声明长度撒谎）。
// r 为 nil（仅声明长度的写，无内容源）时按空流处理——否则对 nil 解引用 panic。
type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	if c.r == nil {
		return 0, io.EOF
	}
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// newCountingReader 返回记账包装 **及** 交给下游的写源。
//
// 底层同时实现 `io.ReaderAt` + `io.Seeker`（`*os.File`/`multipart.File`/`bytes.Reader` 等
// 可随机读源）时，交给下游的是**能力保留包装** `countingReadAtReader` —— 否则下游流式卷
// （`secretdata.canStream`）会因包装只暴露 `Read` 而误判「不可流式」⇒ 大文件整读进内存
// （实测 1.5 GiB 源 ⇒ RSS +3.3 GB，与文件大小线性 ⇒ OOM）。
//
// **只在底层确有该能力时**才暴露（不可 seek 源仍回 `countingReader`）：Go 接口是静态的，
// 若无条件实现 `ReadAt`/`Seek`，不可 seek 源也会被 `canStream` 判为可流式而送入流式路径
// 失败。判据形态与 `pkg/files.limitReader` 同一先例。
func newCountingReader(r io.Reader) (*countingReader, io.Reader) {
	cr := &countingReader{r: r}
	ra, aok := r.(io.ReaderAt)
	sk, sok := r.(io.Seeker)
	if aok && sok {
		return cr, &countingReadAtReader{countingReader: cr, ra: ra, s: sk}
	}
	return cr, cr
}

// countingReadAtReader 在记账之上**透传 io.ReaderAt + io.Seeker + SourcePath**（见
// newCountingReader）：使包装对下游「能力透明」，流式卷仍能按 seek 能力选路。
// `ReadAt` 与 `Read` 同口径计入记账（记的是实际被消费的字节）；`Seek` 不读数据、不计数。
type countingReadAtReader struct {
	*countingReader
	ra io.ReaderAt
	s  io.Seeker
}

func (c *countingReadAtReader) ReadAt(p []byte, off int64) (int, error) {
	n, err := c.ra.ReadAt(p, off)
	c.n += int64(n)
	return n, err
}

func (c *countingReadAtReader) Seek(offset int64, whence int) (int64, error) {
	return c.s.Seek(offset, whence)
}

// SourcePath 透传内层的**本地可重读路径**（若有）：`secretdata.replayableSourcePath` 按它
// 判定「批量校验失败可自动重试」——与 `pkg/files.rateLimitReadAtReader.SourcePath` 同一
// 结构化约定（双方各自声明接口，避免跨包反向依赖）。
func (c *countingReadAtReader) SourcePath() string {
	return sourcepath.PathFrom(c.r)
}

// WriteIfAbsent 原子唯一写 + 卷级记账（与 WriteFile 同口径：声明长度已知则写前预留，
// 未知/非法长度（<=0，如 copyMeta / 流式）不预留、写后按**实测**结算）。
func (f *CapacityFS) WriteIfAbsent(ctx context.Context, relPath string, r io.Reader, size, mtime int64) (bool, error) {
	// 不复用 syncpkg.WriteIfAbsentVia：本层要按 reserved/effective 记账，需分派后
	// 自己结算（未实现 ⇒ 直接上抛，不预留）。
	pia, ok := f.inner.(syncpkg.WriteIfAbsent)
	if !ok {
		return false, fmt.Errorf("capacity: 底层未实现 WriteIfAbsent: %w", syncpkg.ErrUnsupported)
	}
	prev := f.physSize(ctx, relPath)
	reserved := int64(0)
	if size > 0 {
		if d := f.physBound(size) - prev; d > 0 {
			if err := f.counter.TryAdd(d); err != nil {
				return false, err
			}
			reserved = d
		}
	}
	cr, src := newCountingReader(r)
	written, err := pia.WriteIfAbsent(ctx, relPath, src, size, mtime)
	if err != nil {
		f.settleAfterWriteError(ctx, relPath, prev, reserved, size)
		return written, err
	}
	if !written {
		// **明确的未落盘答复**（幂等命中已存在对象）→ 回滚预留在本口径下是安全的
		// （与「写返回错误但可能已提交」区分开——后者走 settleAfterWriteError 复核）。
		if reserved > 0 {
			f.counter.Release(reserved)
		}
		return written, nil
	}
	effective := f.physSize(ctx, relPath)
	if effective <= 0 {
		effective = cr.n
	}
	if effective <= 0 && size > 0 {
		effective = size
	}
	if serr := f.settle(ctx, relPath, prev, reserved, effective, size); serr != nil {
		return false, serr
	}
	return true, nil
}

func (f *CapacityFS) Rename(ctx context.Context, from, to string) error {
	targetOld := f.physSize(ctx, to) // 覆盖目标旧字节（成功后释放；物理口径）
	if err := f.inner.Rename(ctx, from, to); err != nil {
		return err
	}
	f.counter.Release(targetOld)
	return nil
}

func (f *CapacityFS) MakeDir(ctx context.Context, relPath string) error {
	return f.inner.MakeDir(ctx, relPath)
}

func (f *CapacityFS) Delete(ctx context.Context, relPath string) error {
	size := f.physSize(ctx, relPath)
	if err := f.inner.Delete(ctx, relPath); err != nil {
		return err
	}
	f.counter.Release(size)
	return nil
}

// ---- 可选能力透传（装饰器透明转发，否则包装后能力静默降级）----

// Move 委托 inner（Mover）；成功后释放目标旧字节。
func (f *CapacityFS) Move(ctx context.Context, from, to string) error {
	// 不复用 syncpkg.MoveVia：成功后要 Release(to 的旧足迹)，需在委托前后记账。
	mv, ok := f.inner.(syncpkg.Mover)
	if !ok {
		return fmt.Errorf("capacity: 底层未实现 Move: %w", syncpkg.ErrUnsupported)
	}
	targetOld := f.physSize(ctx, to)
	if err := mv.Move(ctx, from, to); err != nil {
		return err
	}
	f.counter.Release(targetOld)
	return nil
}

// Copy 委托 inner（Copier）；先预留源大小，成功后释放目标旧字节。
func (f *CapacityFS) Copy(ctx context.Context, from, to string) error {
	// 不复用 syncpkg.CopyVia：需先按源大小 TryAdd、失败回滚。
	cp, ok := f.inner.(syncpkg.Copier)
	if !ok {
		return fmt.Errorf("capacity: 底层未实现 Copy: %w", syncpkg.ErrUnsupported)
	}
	targetOld := f.physSize(ctx, to)
	added := f.physSize(ctx, from)
	if added > 0 {
		if err := f.counter.TryAdd(added); err != nil {
			return err
		}
	}
	if err := cp.Copy(ctx, from, to); err != nil {
		if added > 0 {
			f.counter.Release(added)
		}
		return err
	}
	f.counter.Release(targetOld)
	return nil
}

// Link 委托 inner（Linker）；硬链接共享 inode，不新增字节（不计）。
func (f *CapacityFS) Link(ctx context.Context, from, to string) error {
	return syncpkg.LinkVia(ctx, f.inner, from, to)
}

// ReserveSpace 卷容量预检（写前 fail-closed；只读，不预留——权威预留由写路径 TryAdd 完成）。
//
// 三级判定（独立审核 P2，2026-10-18 根因修复）：
//  1. 内层实现（真实网盘后端的配额 API）⇒ 用它的**权威**判断；它返回 ErrUnsupported 才继续；
//  2. 否则用**本层池**的只读可用额度（Capacity − Used）判断——本层就是该卷容量的权威，
//     这是「本地/加密卷依赖 Volume.Capacity」的实际落地（此前只转发 ⇒ 恒 ErrUnsupported ⇒
//     调用点静默跳过 ⇒ 文档宣称的「双层配额预检」实际是 no-op）；
//  3. 无池/无上限（Capacity<=0）= 卷无独立配额概念 ⇒ ErrUnsupported（调用方跳过）。
//
// 注：size 为**预期落盘**大小。调用方对压缩/加密后尺寸未知时传**源大小** ⇒ 判定偏保守（fail-closed
// 方向）；但若目标卷实际落盘远小于源大小（如高压缩比归档），本预检可能**假拒**（对调用方表现为
// 507/ErrStorageFull，而写入本可成功）——这是 fail-closed 的可用性代价（独立复审 P2 如实标注）。
// 为什么不复用 `syncpkg.ReserveSpaceVia`：本层**不是纯转发** —— inner 的 unsupported
// 不是终点，而是「回落到本层池账本」的信号（见上方 1/2/3 的判定顺序）。用了 helper
// 就会把 unsupported 原样上抛，退回到文档批评过的「双层配额预检实际是 no-op」。
func (f *CapacityFS) ReserveSpace(ctx context.Context, p string, size int64) error {
	if rs, ok := f.inner.(syncpkg.ReserveSpace); ok {
		if err := rs.ReserveSpace(ctx, p, size); !errors.Is(err, syncpkg.ErrUnsupported) {
			return err
		}
	}
	capacity := f.counter.Capacity()
	if capacity <= 0 {
		return fmt.Errorf("capacity: 卷 %q 无容量上限（无卷级配额概念）: %w", p, syncpkg.ErrUnsupported)
	}
	if size <= 0 {
		return nil
	}
	if left := capacity - f.counter.Used(); left < size {
		return fmt.Errorf("capacity: 卷 %q 容量不足（可用 %d < 需要 %d）", p, left, size)
	}
	return nil
}

// IsLocalVolume 委托 inner（未实现默认外部）。

func (f *CapacityFS) IsLocalVolume() bool {
	return syncpkg.IsLocalVolumeVia(f.inner)
}

// OpenRangeRead 委托 inner（RangeReader）。

func (f *CapacityFS) OpenRangeRead(ctx context.Context, p string, offset, size int64) (io.ReadCloser, error) {
	return syncpkg.OpenRangeReadVia(ctx, f.inner, p, offset, size)
}

// DirectURL 委托 inner（DirectURLProvider）。

func (f *CapacityFS) DirectURL(ctx context.Context, relPath string) (string, bool, error) {
	return syncpkg.DirectURLVia(ctx, f.inner, relPath)
}

// FileMeta 委托 inner（meta.Provider：卷自带/装饰器 meta）。

func (f *CapacityFS) FileMeta(ctx context.Context, rel string) (*meta.FileMeta, error) {
	return syncpkg.FileMetaVia(ctx, f.inner, rel)
}

// ChecksumAndSize 转发可选能力（R21）。

func (f *CapacityFS) ChecksumAndSize(ctx context.Context, rel string) (string, int64, error) {
	return syncpkg.ChecksumAndSizeVia(ctx, f.inner, rel)
}

// RegisterMeta 委托 inner（presign 直传 meta 登记）。

func (f *CapacityFS) RegisterMeta(ctx context.Context, rel string, size int64, sha256 string, mtime int64, extra map[string]any) error {
	return syncpkg.RegisterMetaVia(ctx, f.inner, rel, size, sha256, mtime, extra)
}

// UpdateMetaExtra 委托 inner（damaged/transfer_verified 旁路标记）。

func (f *CapacityFS) UpdateMetaExtra(ctx context.Context, rel string, extra map[string]any) error {
	return syncpkg.UpdateMetaExtraVia(ctx, f.inner, rel, extra)
}

// WithStagingQuota 委托 inner（StagingQuotaCapable 自管；per-instance 语义）。
func (f *CapacityFS) WithStagingQuota(q syncpkg.StagingQuotaTracker) {
	if qc, ok := f.inner.(syncpkg.StagingQuotaCapable); ok {
		qc.WithStagingQuota(q)
	}
}

// ExemptStagingQuota 委托 inner（StagingQuotaExempt 显式豁免）。
func (f *CapacityFS) ExemptStagingQuota() bool {
	if ex, ok := f.inner.(syncpkg.StagingQuotaExempt); ok {
		return ex.ExemptStagingQuota()
	}
	return false
}

// Backend 把外部卷 backend 的 FS 包为 CapacityFS（卷级记账），并暴露 Usage/Capacity 供
// 查询（registry.UsageProvider）。**内嵌 registry.ExternalBackend**：backend 级可选能力
// （HealthProbe/VolumeStatsProvider/Presigner/URLResolver）透明转发，不因记账包装而隐藏。
type Backend struct {
	registry.ExternalBackend
	fs    *CapacityFS
	quota *registry.QuotaVolume // 非 nil = 经唯一入口 WrapStorageVolume 构造（配额层可达 ✓）
}

// WrapBackend 包装外部卷 backend（FS 经 CapacityFS 记账）。
func WrapBackend(be registry.ExternalBackend, c Counter) *Backend {
	return &Backend{ExternalBackend: be, fs: Wrap(be.FS(), c)}
}

// Quota 返回该卷的**配额层**（`WrapStorageVolume` 构造时为非 nil ✓；经 `WrapBackend` 直包时为 nil ✗）。
//
// **为何需要它**（用户裁定 2026-10-16：「接线到真实消费者」）：`QuotaVolume` 是「整卷容量 +
// 每用户配额」的**统一查询面**（`Capacity`/`VolumeUsed`/`VolumeStats` ✓）；装配时若不暴露它，
// 消费方只能各自拼「池 Usage + 后端 UsageProvider」（全仓已有**两份重复** ✗）⇒ 多源即多漂移面 ✗。
//
// 单账本保证：`Quota()` 的 counter 与 `fs` 的 `CapacityFS` **共享同一实例** ✓（见 `WrapStorageVolume`）。
func (b *Backend) Quota() *registry.QuotaVolume {
	if b == nil {
		return nil
	}
	return b.quota
}

// FS 返回带卷级记账的 FS。
func (b *Backend) FS() syncpkg.FS { return b.fs }

// Flush 把卷级计数器的待落盘变更写入快照（关机 / 卸载卷 / 对账前调用；幂等）。
// F9：`Release` 是节流的——不 flush 会让本次进程的删除量丢失，下次启动 used 偏高 → 伪 507。
func (b *Backend) Flush() error { return b.fs.Flush() }

// Usage 返回本系统已占用该卷的字节（registry.UsageProvider，权威源 = 本层计数器）。
func (b *Backend) Usage() int64 { return b.fs.Counter().Used() }

// Capacity 返回本系统可用限额（0 = 不限）。
func (b *Backend) Capacity() int64 { return b.fs.Counter().Capacity() }

// Counter 返回底层计数器。
func (b *Backend) Counter() Counter { return b.fs.Counter() }

// ---- backend 级可选能力透传（inner 未实现 → syncpkg.ErrUnsupported 哨兵，
// 消费方 errors.Is 识别后按「不支持」处理，避免包装后能力静默降级）----

// Ping 委托 inner（HealthProbe）。
func (b *Backend) Ping(ctx context.Context) error {
	if hp, ok := b.ExternalBackend.(registry.HealthProbe); ok {
		return hp.Ping(ctx)
	}
	return fmt.Errorf("capacity: backend 未实现 Ping: %w", syncpkg.ErrUnsupported)
}

// Stats 委托 inner（VolumeStatsProvider）。
func (b *Backend) Stats(ctx context.Context) (*registry.VolumeStats, error) {
	if sp, ok := b.ExternalBackend.(registry.VolumeStatsProvider); ok {
		return sp.Stats(ctx)
	}
	return nil, fmt.Errorf("capacity: backend 未实现 Stats: %w", syncpkg.ErrUnsupported)
}

// OpenURL 委托 inner（URLResolver）。
func (b *Backend) OpenURL(ctx context.Context, url string) (io.ReadCloser, error) {
	if ur, ok := b.ExternalBackend.(registry.URLResolver); ok {
		return ur.OpenURL(ctx, url)
	}
	return nil, fmt.Errorf("capacity: backend 未实现 OpenURL: %w", syncpkg.ErrUnsupported)
}

// PresignedURL 委托 inner（Presigner）。
func (b *Backend) PresignedURL(ctx context.Context, relPath, method string, expires int64) (string, error) {
	if p, ok := b.ExternalBackend.(registry.Presigner); ok {
		return p.PresignedURL(ctx, relPath, method, expires)
	}
	return "", fmt.Errorf("capacity: backend 未实现 PresignedURL: %w", syncpkg.ErrUnsupported)
}

// Settings 委托 inner（registry.SettingsProvider，卷设置分区只读面）。
//
// **为什么必须转发**（审查 Critical）：装配层经 `Set.External(卷名)` 只拿得到**容量包装器**，
// 断言失败 ⇒ `GET /api/volumes/{name}/detail|settings` 恒空、`PUT .../settings/*` 恒 405、
// StateStore 也注入不进去，整个「卷设置分区」能力在生产装配路径上是死的。与
// Ping/Stats/OpenURL/PresignedURL 同模式：恒实现 + inner 未实现时返回 ErrUnsupported
// （调用方据此判「该卷无可调配置」，而不是把能力缺失说成故障）。
func (b *Backend) Settings(ctx context.Context) ([]registry.VolumeSettings, error) {
	if sp, ok := b.ExternalBackend.(registry.SettingsProvider); ok {
		return sp.Settings(ctx)
	}
	return nil, fmt.Errorf("capacity: backend 未实现 Settings: %w", syncpkg.ErrUnsupported)
}

// UpdateSettings 委托 inner（registry.SettingsWriter，卷设置写入）。
func (b *Backend) UpdateSettings(ctx context.Context, section string, payload json.RawMessage) error {
	if sw, ok := b.ExternalBackend.(registry.SettingsWriter); ok {
		return sw.UpdateSettings(ctx, section, payload)
	}
	return fmt.Errorf("capacity: backend 未实现 UpdateSettings: %w", syncpkg.ErrUnsupported)
}

// RefreshIndex 委托 inner（registry.IndexRefresher，refresh 重建内存索引）。
//
// **必须转发**（审查 2026-11-27 第三次同类问题）：`refreshExternalVolume` 先断言本能力，
// 包装器不实现 ⇒ 直接走「状态缓存已清空」早返回 ⇒ 索引重建与卷设置重载**双双不执行**，
// 新写的三态/审计成了不可达代码。
func (b *Backend) RefreshIndex(ctx context.Context) error {
	if rr, ok := b.ExternalBackend.(registry.IndexRefresher); ok {
		return rr.RefreshIndex(ctx)
	}
	return fmt.Errorf("capacity: backend 未实现 RefreshIndex: %w", registry.ErrIndexRefreshNotImplemented)
}

// BlobResolver 委托 inner（registry.BlobResolverProvider）：密文 blob → 原始文件的映射
// 属于**内容处理层**能力，记账包装不得隐藏（否则装配层拿到的包装器上断言恒 false）。
func (b *Backend) BlobResolver() syncpkg.BlobToLogicalResolver {
	if p, ok := b.ExternalBackend.(registry.BlobResolverProvider); ok {
		return p.BlobResolver()
	}
	return nil
}

// StartMetaPrewarm 委托 inner（registry.MetaPrewarmer，启动后台预热元数据缓存）。
//
// 该能力接口无返回值 ⇒ 未实现时静默 no-op（调用方无从判断「不支持」，这是接口本身的
// 语义限制；本转发保证「inner 实现了就一定会被调用」）。
func (b *Backend) StartMetaPrewarm(ctx context.Context) {
	if mp, ok := b.ExternalBackend.(registry.MetaPrewarmer); ok {
		mp.StartMetaPrewarm(ctx)
	}
}

// RefreshPhase 转发 inner 的重建阶段（未实现 ⇒ 空串，端点只报 running）。
func (b *Backend) RefreshPhase() string {
	if rp, ok := b.ExternalBackend.(registry.RefreshPhaseReporter); ok {
		return rp.RefreshPhase()
	}
	return ""
}

// RepairChunksFromMetaSource 委托 inner（解析 meta.source_url 后修复）。
func (b *Backend) RepairChunksFromMetaSource(ctx context.Context, rel, backupDir string, dryRun bool,
	resolve func(ctx context.Context, sourceURL string, size int64, name string) (string, error)) (registry.ChunkRepairReport, error) {
	if cr, ok := b.ExternalBackend.(registry.ChunkMetaSourceRepairer); ok {
		return cr.RepairChunksFromMetaSource(ctx, rel, backupDir, dryRun, resolve)
	}
	return registry.ChunkRepairReport{}, fmt.Errorf("capacity: 该卷后端不支持按 meta 来源修复: %w", syncpkg.ErrUnsupported)
}

// RepairChunksFromParity 委托 inner（registry.ChunkParityRepairer，从 parity 自愈）。
func (b *Backend) RepairChunksFromParity(ctx context.Context, rel, backupDir string, dryRun bool) (registry.ChunkRepairReport, error) {
	if cr, ok := b.ExternalBackend.(registry.ChunkParityRepairer); ok {
		return cr.RepairChunksFromParity(ctx, rel, backupDir, dryRun)
	}
	return registry.ChunkRepairReport{}, fmt.Errorf("capacity: 该卷后端不支持从 parity 修复: %w", syncpkg.ErrUnsupported)
}

// RunGC 委托 inner（registry.GarbageCollector，显式触发一次卷内 GC）。
func (b *Backend) RunGC(ctx context.Context) (int, error) {
	if gc, ok := b.ExternalBackend.(registry.GarbageCollector); ok {
		return gc.RunGC(ctx)
	}
	return 0, fmt.Errorf("capacity: 该卷后端不支持 GC: %w", syncpkg.ErrUnsupported)
}

// ReclaimOrphanChunks 委托 inner（registry.OrphanChunkReclaimer，回收孤儿块）。
func (b *Backend) ReclaimOrphanChunks(ctx context.Context, backupDir string, dryRun bool) (registry.OrphanReclaimReport, error) {
	if rc, ok := b.ExternalBackend.(registry.OrphanChunkReclaimer); ok {
		return rc.ReclaimOrphanChunks(ctx, backupDir, dryRun)
	}
	return registry.OrphanReclaimReport{}, fmt.Errorf("capacity: 该卷后端不支持回收孤儿块: %w", syncpkg.ErrUnsupported)
}

// ReclaimStrayMetas 委托 inner（registry.StrayMetaReclaimer，回收索引外 meta）。
func (b *Backend) ReclaimStrayMetas(ctx context.Context, backupDir string, dryRun bool) (registry.StrayReclaimReport, error) {
	if rc, ok := b.ExternalBackend.(registry.StrayMetaReclaimer); ok {
		return rc.ReclaimStrayMetas(ctx, backupDir, dryRun)
	}
	return registry.StrayReclaimReport{}, fmt.Errorf("capacity: 该卷后端不支持回收索引外 meta: %w", syncpkg.ErrUnsupported)
}

// RepairChunksFromVolumeCopy 委托 inner（registry.ChunkVolumeCopyRepairer，用卷内同内容副本补块）。
func (b *Backend) RepairChunksFromVolumeCopy(ctx context.Context, rel, backupDir string, dryRun bool) (registry.ChunkRepairReport, error) {
	if cr, ok := b.ExternalBackend.(registry.ChunkVolumeCopyRepairer); ok {
		return cr.RepairChunksFromVolumeCopy(ctx, rel, backupDir, dryRun)
	}
	return registry.ChunkRepairReport{}, fmt.Errorf("capacity: 该卷后端不支持用卷内副本修复: %w", syncpkg.ErrUnsupported)
}

// RepairChunksFromURL 委托 inner（registry.ChunkURLRepairer，远端直链补缺失分块）。
func (b *Backend) RepairChunksFromURL(ctx context.Context, rel, rawURL string, allowHosts []string,
	backupDir string, dryRun bool) (registry.ChunkRepairReport, error) {
	if cr, ok := b.ExternalBackend.(registry.ChunkURLRepairer); ok {
		return cr.RepairChunksFromURL(ctx, rel, rawURL, allowHosts, backupDir, dryRun)
	}
	return registry.ChunkRepairReport{}, fmt.Errorf("capacity: backend 未实现远端源修复: %w", syncpkg.ErrUnsupported)
}

// RepairChunksFromLocalSource 委托 inner（registry.ChunkRepairer，只修缺失分块）。
//
// **必须转发**（与 MetaPrewarmer/SettingsReloader 同因）：装配层只拿得到容量包装器 ⇒
// 漏转发会让 `/api/volumes/{name}/repair-chunks` 恒 501（能力生产不可达）。
func (b *Backend) RepairChunksFromLocalSource(ctx context.Context, rel, sourcePath, backupDir string, dryRun bool) (registry.ChunkRepairReport, error) {
	if cr, ok := b.ExternalBackend.(registry.ChunkRepairer); ok {
		return cr.RepairChunksFromLocalSource(ctx, rel, sourcePath, backupDir, dryRun)
	}
	return registry.ChunkRepairReport{}, fmt.Errorf("capacity: 该卷后端不支持只修缺失分块: %w", syncpkg.ErrUnsupported)
}

// ReloadSettings 委托 inner（registry.SettingsReloader，运维 refresh 触发的严格重载）。
//
// **必须转发**（安全审查 2026-11-27，与 Settings 三能力同一类错误）：装配层只拿得到容量
// 包装器；漏转发 ⇒ refresh 落回「吞错的 Setter 兼容路径」⇒「重载失败可见」在生产上等于没修。
func (b *Backend) ReloadSettings(ctx context.Context) error {
	if rl, ok := b.ExternalBackend.(registry.SettingsReloader); ok {
		return rl.ReloadSettings(ctx)
	}
	return fmt.Errorf("capacity: backend 未实现 ReloadSettings: %w", registry.ErrSettingsReloadNotImplemented)
}

// SetSettingsStore 委托 inner（registry.SettingsStoreSetter，装配层注入持久化后端）。
func (b *Backend) SetSettingsStore(store registry.SettingsStore) error {
	if ss, ok := b.ExternalBackend.(registry.SettingsStoreSetter); ok {
		return ss.SetSettingsStore(store)
	}
	return fmt.Errorf("capacity: backend 未实现 SetSettingsStore: %w", syncpkg.ErrUnsupported)
}

// SecretsManagerAny 委托 inner（secrets 卷的 Manager 反取）。
// 用 any 而非具体类型，避免本包依赖具体 secrets 实现；装配层 secrets.ManagerOfExternal
// 反取（未实现 → nil）。修对抗评审 P1：
// 此前 WrapBackend 只提升 {FS,Close}，动态值的 SecretsManager 不在提升集 →
// ManagerOfExternal 断言恒失败 → 配置的 `type: secrets` 卷不可达、密钥被写到默认卷。
func (b *Backend) SecretsManagerAny() any {
	if sp, ok := b.ExternalBackend.(interface{ SecretsManagerAny() any }); ok {
		return sp.SecretsManagerAny()
	}
	return nil
}

// 编译期断言：CapacityFS 实现 sync.FS 与**全部可选能力接口**（能力透传契约，防未来
// 新增能力接口后遗漏——装饰器不转发会让上层断言恒 false → 静默降级）。
// BlockAccessor 有意不实现（documented）：直接转发会让 sync 引擎对无该能力的底层
// 也走块级路径（ErrUnsupported 无法表达「未实现」），需 Capability 探测语义，见
// docs/archive/2026-10-10-trusted-volume.md §8。
var (
	_ syncpkg.FS = (*CapacityFS)(nil)
	_ Counter    = (*LedgerCounter)(nil)

	_ meta.Provider               = (*CapacityFS)(nil)
	_ syncpkg.WriteIfAbsent       = (*CapacityFS)(nil)
	_ syncpkg.ReserveSpace        = (*CapacityFS)(nil)
	_ syncpkg.LocalVolume         = (*CapacityFS)(nil)
	_ syncpkg.Mover               = (*CapacityFS)(nil)
	_ syncpkg.Copier              = (*CapacityFS)(nil)
	_ syncpkg.Linker              = (*CapacityFS)(nil)
	_ syncpkg.RangeReader         = (*CapacityFS)(nil)
	_ syncpkg.DirectURLProvider   = (*CapacityFS)(nil)
	_ syncpkg.StagingQuotaCapable = (*CapacityFS)(nil)
	_ syncpkg.StagedPathReuse     = (*CapacityFS)(nil)
	_ syncpkg.StagingQuotaExempt  = (*CapacityFS)(nil)
)

// ListDirNames 转发轻量列举（未实现时回落 ListDir）。

func (c *CapacityFS) ListDirNames(ctx context.Context, p string) ([]syncpkg.Entry, error) {
	return syncpkg.ListDirNamesVia(ctx, c.inner, p, nil)
}

// ListDirWithMD5 转发带摘要列举（未实现时回落 ListDir）：与 ListDirNames 同理，
// 装饰器漏转发 ⇒ 消费方退回昂贵路径（baidupcs 逐文件 meta，实测 41.8s vs 0.44s）。

func (c *CapacityFS) ListDirWithMD5(ctx context.Context, p string) ([]syncpkg.Entry, error) {
	return syncpkg.ListDirWithMD5Via(ctx, c.inner, p, nil)
}

// _ 能力断言：漏转发会让上层静默降级。
var (
	_ syncpkg.NameLister = (*CapacityFS)(nil)

	_ syncpkg.MD5Lister = (*CapacityFS)(nil)
)

// 编译期能力断言（门禁 R21）：透明装饰器必须声明全部 `pkg/sync` 可选能力，否则上层
// `fs.(能力)` 断言恒 false ⇒ **静默降级**（批量校验 / 秒传刷新被悄悄跳过）。
var (
	_ syncpkg.BatchVerifier  = (*CapacityFS)(nil)
	_ syncpkg.RapidRefresher = (*CapacityFS)(nil)
)

// VerifyMany 转发批量校验（透明装饰器必须转发，否则上层 `AssertBatchVerifier` 恒 false）。
//
// 底层未实现该能力 ⇒ 返回 **nil**：调用方（secretdata.verifyBatchAndRepair）已有「结果长度
// 与请求不符 ⇒ 无法判定 ⇒ 跳过批量校验」的防御分支，且 Put 内部本就逐块即时复核 ⇒ 零回归。
// **不得**返回「全部 mismatch」——那会被读成需要重传而触发无谓重传。

func (f *CapacityFS) VerifyMany(ctx context.Context, items []syncpkg.VerifyItem) []syncpkg.VerifyResult {
	return syncpkg.VerifyManyVia(ctx, f.inner, items)
}

// RapidRefresh 转发秒传刷新（零传输刷新远端 meta）；底层未实现 ⇒ ErrUnsupported（调用方回落重传）。

func (f *CapacityFS) RapidRefresh(ctx context.Context, item syncpkg.VerifyItem) (bool, error) {
	return syncpkg.RapidRefreshVia(ctx, f.inner, item)
}

// ---- 存储审查能力转发（2026-11-11 能力下沉 pkg/sync 后必须转发）----
//
// 为什么必须转发：装饰器不实现这两个接口时，上层 `fs.(StorageInspector)` 断言恒 false ⇒
// **静默降级**（把"底层支持审查"误判为"不支持"）。底层未实现 ⇒ 返回 ErrUnsupported，
// 由调用方按"未实现"处置，而**不是**让断言失败。

func (f *CapacityFS) Trace(ctx context.Context, rel string, mode syncpkg.InspectMode) (*syncpkg.PathTrace, error) {
	return syncpkg.TraceVia(ctx, f.inner, rel, mode)
}

func (f *CapacityFS) Explain(ctx context.Context, realRel string, mode syncpkg.InspectMode) (*syncpkg.RealExplanation, error) {
	return syncpkg.ExplainVia(ctx, f.inner, realRel, mode)
}

func (f *CapacityFS) TraceTree(ctx context.Context, rel string, depth int, mode syncpkg.InspectMode) (*syncpkg.PathTrace, error) {
	return syncpkg.TraceTreeVia(ctx, f.inner, rel, depth, mode)
}

// CleanupStaleDirMeta 转发目录 meta 残留清理（2026-11-12 能力下沉 pkg/sync 后必须转发）。
//
// 与审查能力同口径：不转发 ⇒ 上层 `fs.(syncpkg.DirMetaCleaner)` 断言恒 false ⇒ 静默降级。

func (f *CapacityFS) CleanupStaleDirMeta(ctx context.Context, container string) (int, error) {
	return syncpkg.CleanupStaleDirMetaVia(ctx, f.inner, container)
}

// InvalidateCachedObject 转发缓存失效（R21 透明装饰器契约）：卷层在检测到解密/校验失败时
// 调用它让缓存失效并回源重取；本层不判定内容（只看密文窗口，不知道边界）。

func (f *CapacityFS) InvalidateCachedObject(ctx context.Context, rel string) error {
	return syncpkg.InvalidateCachedObjectVia(ctx, f.inner, rel)
}

var (
	_ syncpkg.StorageInspector = (*CapacityFS)(nil)
	_ syncpkg.TreeInspector    = (*CapacityFS)(nil)
	_ syncpkg.DirMetaCleaner   = (*CapacityFS)(nil)
	_ syncpkg.MetaRegistrar    = (*CapacityFS)(nil)
)

// 编译期契约：本装饰器必须支持 `DecoratorCapabilities` 的**全部**共同可选能力
// ⇒ 新增可选能力（加入该聚合接口）会**在此处编译失败**，强制补齐转发。
var (
	_ syncpkg.DecoratorCapabilities = (*CapacityFS)(nil)
	_ syncpkg.SourceStatter         = (*CapacityFS)(nil)
)

// LookupByChecksum 转发「按内容反查」可选能力（R21/R24：透明装饰器必须转发，否则装配链上断言恒失败 ⇒ 功能静默不可用 ✗）。
func (c *CapacityFS) LookupByChecksum(checksum string) []string {
	return syncpkg.LookupByChecksumVia(c.inner, checksum)
}

// 编译期断言：CapacityFS 必须转发「按内容反查」（R21/R24，漏转发会静默降级）；
// Backend 必须转发卷设置**四**能力（同上，漏转发会让「卷设置分区」在生产装配路径整块失效；
// ReloadSettings 漏转发会让 refresh 的重载失败不可见）。
var (
	_ syncpkg.ContentLocator       = (*CapacityFS)(nil)
	_ registry.SettingsProvider    = (*Backend)(nil)
	_ registry.SettingsWriter      = (*Backend)(nil)
	_ registry.SettingsStoreSetter = (*Backend)(nil)
	_ registry.SettingsReloader    = (*Backend)(nil)
	_ registry.IndexRefresher      = (*Backend)(nil)
	_ registry.MetaPrewarmer       = (*Backend)(nil)
	_ registry.ChunkRepairer       = (*Backend)(nil)
)

// OrphanChunks 转发「孤儿审计」可选能力（R21/R24：聚合接口强制，漏转发编译期失败）。
// 只读、无副作用 ⇒ 直接委托；底层未实现 ⇒ ErrUnsupported（调用方按"不支持"处理）。
func (c *CapacityFS) OrphanChunks(ctx context.Context) (syncpkg.OrphanReport, error) {
	return syncpkg.OrphanChunksVia(ctx, c.inner)
}

// 编译期断言：必须转发「孤儿审计」能力（R21/R24）。
var (
	_ syncpkg.OrphanAuditor = (*CapacityFS)(nil)
)

// AuditMeta 转发「元数据审计」可选能力（R21/R24：聚合接口强制）。
func (c *CapacityFS) AuditMeta(ctx context.Context) (syncpkg.MetaAuditReport, error) {
	return syncpkg.AuditMetaVia(ctx, c.inner)
}

// 编译期断言：必须转发「元数据审计」能力（R21/R24）。
var (
	_ syncpkg.MetaAuditor = (*CapacityFS)(nil)
)

// 编译期断言：本装饰器必须转发「缓存条目失效」（R21/R24：聚合接口强制，漏转发编译期失败）。
var (
	_ syncpkg.CacheInvalidator = (*CapacityFS)(nil)
)

// ListAllEntries 透传内层的搜索索引直读能力（只读，不参与容量记账）。
func (c *CapacityFS) ListAllEntries(ctx context.Context, prefix string) ([]syncpkg.Entry, error) {
	if l, ok := c.inner.(interface {
		ListAllEntries(context.Context, string) ([]syncpkg.Entry, error)
	}); ok {
		return l.ListAllEntries(ctx, prefix)
	}
	return nil, syncpkg.ErrUnsupported
}

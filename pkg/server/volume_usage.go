// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// volume_usage.go —— 卷用量的**单一查询面**（统一存储卷模型「接线」步，2026-10-16 用户裁定
// 「QuotaVolume 接线到真实消费者」）。
//
// **为何收敛**：此前 `volumeStatusMeta`（`volumes_api.go`）与 `volumeUsageOf`（`metrics.go`）
// 各持一份**重复**逻辑（「容量池 `Pool.Usage()` + 外部卷 `UsageProvider` 覆盖」）⇒ **多源即多漂移面**
// （改一处漏一处）—— 正是设计 §0 的根因形态（横切关注点实现成 N 个调用点义务）。
//
// **配额层为第一优先级**：经唯一入口 `capacity.WrapStorageVolume` 装配的卷其 `QuotaVolume` 可达
// （`capacity.Backend.Quota()`）⇒ 用量从配额层读（其 counter 与 `CapacityFS` **共享同一实例** ⇒
// 与旧路径同值 ✓，但**查询面统一** ✓，为后续「整卷 + 每用户」查询收敛到一处铺路 ✓）。

import (
	"time"

	"github.com/cocomhub/sproxy/pkg/server/ops"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

func (h *Handlers) volumeQuotaLayer(name string) *registry.QuotaVolume {
	if h == nil || h.volSet == nil {
		return nil
	}
	return h.volSet.QuotaVolumeFor("", name)
}

// quotaView 返回跨卷配额视图载体（`GET /api/quota` 的 HTTP 面，Phase 6 归域 pkg/server/ops）。
func (h *Handlers) quotaView() *ops.QuotaView {
	return ops.NewQuotaView(ops.QuotaViewDeps{
		Volumes:    func() *registry.Set { return h.volSet },
		QuotaLayer: h.volumeQuotaLayer,
	})
}

// duView 返回目录用量统计载体（`GET /api/du` 的 HTTP 面，Phase 6 归域 pkg/server/ops）。
func (h *Handlers) duView() *ops.Du {
	return ops.NewDu(ops.DuDeps{
		TenantFor: h.tenantFor,
		LocateForRead: func(owner, rel, explicitVol string) (volume.Resolution, bool) {
			return h.locateForRead(owner, rel, explicitVol)
		},
		DefaultVolumeAllows: h.defaultVolumeAllows,
		ExternalVolumeByName: func(owner, name string) (volume.Volume, bool) {
			if h.volSet == nil {
				return volume.Volume{}, false
			}
			return h.volSet.ByNameFor(owner, name)
		},
		HasLocalRoot: func(owner, name string) bool {
			if h.volSet == nil {
				return false
			}
			return h.volSet.HasLocalRootFor(owner, name)
		},
		ExternalFS: h.externalFSFor,
		Logger:     h.logger,
	})
}

// volumeUsage 返回卷当前已用字节（**唯一实现**，供列表/指标等消费）。
//
// 优先级：① **配额层**（`QuotaVolume.VolumeUsed`，其 counter 即卷容量池 ⇒ 与 ② 同值 ✓）；
// ② 容量池 `Pool.Usage()`（本地卷 / 未接线卷）；③ 外部卷后端 `UsageProvider.Usage()`
// （后端真值优先，覆盖前两者 —— 与既有语义一致 ✓）。
// 返回 (usage, known)：`known=false` 表示**没有任何权威来源报出用量** ⇒ usage 的 0 是零值
// 占位，调用方必须显示「未知」而不是「已用 0 B」（读面契约：未知 ≠ 0）。
// 卷用量是**报告值**，不是写入判定依据（配额强制走 counter 的实时路径）。某些后端
// （vaultlocal 的 Ledger 账本）一次用量扫描要 3.9 s ⇒ 按调用场景给不同 TTL：
// 指标 60 s（面板容忍采样滞后）、普通 API 2 s（上传后很快可见，突发只扫一次）。
const (
	metricsVolumeUsageTTL = 60 * time.Second
	apiVolumeUsageTTL     = 2 * time.Second
)

func (h *Handlers) volumeUsage(v volume.Volume) (usage int64, known bool) {
	return h.volumeUsageCached(v, apiVolumeUsageTTL)
}

// volumeUsageCached 是 `volumeUsage` 的带 TTL 版本：指标面用更长 TTL（账本扫描昂贵），
// 普通 API 用短 TTL（兼顾上传后可见性）。缓存只作用于**报告查询**，强制路径不受影响。
//
// **stale-while-revalidate**：过期但未超 maxStale（ttl×4）时立即返回旧值，并触发一次
// 后台刷新（单飞）。否则「2s TTL + 轮询间隔 5s」会让每次 API 调用都重新等 3.9s 扫描。
func (h *Handlers) volumeUsageCached(v volume.Volume, ttl time.Duration) (usage int64, known bool) {
	return h.volumeUsageCachedWith(v, ttl, func() (int64, bool) { return h.volumeUsageUncached(v) })
}

// volumeUsageCachedWith 允许注入加载函数（测试确定性；生产恒为 volumeUsageUncached）。
func (h *Handlers) volumeUsageCachedWith(v volume.Volume, ttl time.Duration, load func() (int64, bool)) (usage int64, known bool) {
	key := v.Name
	if v.Owner != "" {
		key = v.Owner + "\x00" + v.Name
	}
	if cached, cachedKnown, fresh, stale := h.usage.Read(key, ttl, ttl*4); fresh {
		return cached, cachedKnown
	} else if stale {
		if h.usage.TryBeginRefresh(key) {
			go func() {
				defer h.usage.EndRefresh(key)
				u, k := load()
				h.usage.Put(key, u, k)
			}()
		}
		return cached, cachedKnown
	}
	usage, known = load()
	h.usage.Put(key, usage, known)
	return usage, known
}

func (h *Handlers) volumeUsageUncached(v volume.Volume) (usage int64, known bool) {
	if q := h.volSet.QuotaVolumeFor(v.Owner, v.Name); q != nil {
		if used, ok := q.VolumeUsed(); ok {
			usage, known = used, true
		}
	} else if p := h.volSet.PoolFor(v.Owner, v.Name); p != nil {
		usage, known = p.Usage(), true
	}
	if v.Type != "" && v.Type != volume.TypeLocal {
		if be := h.volSet.ExternalFor(v.Owner, v.Name); be != nil {
			if up, ok := be.(registry.UsageProvider); ok {
				usage, known = up.Usage(), true
			}
		}
	}
	return usage, known
}

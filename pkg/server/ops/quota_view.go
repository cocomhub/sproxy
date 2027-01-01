// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package ops

// quota_view.go —— 配额查询**联邦化**（片 5，设计 docs/archive/2026-10-16-quota-volume-layer.md §1.5）。
//
// **口径**（用户裁定 2026-10-16）：用户配额**按卷持有**（在各卷的配额层 ✓）；**用户视图 =
// 对「该用户可访问的卷」求和** ✓ —— 本文件是**唯一实现**（逐卷读取 + 汇总 ✓）。
//
// 三条不可省的性质 ✓：
//  1. **ACL 收敛**：只遍历 `volume.AllowedVolumes(owner)` ⇒ 不可访问的卷**既不出现也不计入**
//     （否则等于向用户泄露他人卷用量 = doxxing ✗）；
//  2. **未知显式**（禁当 0 ✗）：无每用户权威的卷 `HasQuota=false`，且整体 `Partial=true`
//     —— 与 `QuotaVolume.UserUsage` 的 `ok=false` 语义同型 ✓；
//  3. **上限 0 = 不限**：任一卷不限 ⇒ 总量 `Unlimited=true`（**不得**把 0 当普通值相加 ✗）。
//
// 迁移史（Phase 6）：此前位于装配根 `pkg/server/quota_federated.go`；该文件的汇总只依赖
// 「卷集合 + 配额层查找」两个能力（无装配态耦合），故整体归位到用量统计域 `ops`。

import (
	"net/http"
	"time"

	"github.com/cocomhub/sproxy/internal/httpjson"
	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/client"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// VolumeQuotaView 是**别名**到 `client.VolumeQuota`（唯一实现，2026-12-09 收敛）：
// 配额视图就是 SDK 消费的 wire 契约，双份定义只会漂移。
type VolumeQuotaView = client.VolumeQuota

// QuotaWaitView 是**等待队列可观测**快照（S4）：跨卷汇总 `pkg/waitq` 统计。
// 语义：只统计**有配额池**的可访问卷（`volumes` 为参与卷数）；`volumes=0` ⇒ 无观测面。
type QuotaWaitView struct {
	Volumes     int    `json:"volumes"`
	Waiting     int    `json:"waiting"`     // 当前等待者
	MaxWaiting  int    `json:"max_waiting"` // 历史峰值
	Acquired    uint64 `json:"acquired"`    // 成功获取次数
	TimedOut    uint64 `json:"timed_out"`   // 超时次数
	Canceled    uint64 `json:"canceled"`    // 取消次数
	QueueFull   uint64 `json:"queue_full"`  // 背压拒绝（队列已满 ⇒ 429）
	TooLarge    uint64 `json:"too_large"`   // 不可满足（超容量 ⇒ 不排队）
	TotalWaitMS int64  `json:"total_wait_ms"`
}

// FederatedQuotaResponse 是 owner 的**跨卷汇总**视图。
type FederatedQuotaResponse struct {
	Owner string `json:"owner"`
	// Used = Σ 有权威卷的用量（无权威的卷**不计入** ⇒ 见 Partial）。
	Used int64 `json:"used"`
	// Capacity = Σ 有权威且**有上限**的卷的上限（不含不限的卷 ⇒ 见 Unlimited）。
	Capacity int64 `json:"capacity"`
	// Unlimited=true ⇒ 至少一个可访问卷对该 owner **不限**（上限 0）⇒ 总量不限。
	Unlimited bool `json:"unlimited"`
	// Partial=true ⇒ 至少一个**可访问**卷无每用户权威（或读上限失败）⇒ Used/Capacity
	// **不完整**（未知部分未计入）。消费方必须显式处置（禁当完整值 ✗）。
	Partial bool              `json:"partial"`
	Volumes []VolumeQuotaView `json:"volumes"`
	// Wait 是等待队列可观测快照（S4；跨可访问卷汇总）。
	Wait QuotaWaitView `json:"wait"`
}

// addWaitStats 把单卷的等待队列统计累加进跨卷视图（S4 等待可观测）。
// 拆成 helper 只为把 FederatedUserQuota 的认知复杂度留在阈值内（判定语义不变）。
func addWaitStats(dst *QuotaWaitView, q *registry.QuotaVolume) {
	ws, ok := q.WaitStats()
	if !ok {
		return // 该卷无配额池 ⇒ 无观测面（不计入卷数，不伪造零等待）
	}
	dst.Volumes++
	dst.Waiting += ws.Waiting
	if ws.MaxWaiting > dst.MaxWaiting {
		dst.MaxWaiting = ws.MaxWaiting
	}
	dst.Acquired += ws.Acquired
	dst.TimedOut += ws.TimedOut
	dst.Canceled += ws.Canceled
	dst.QueueFull += ws.QueueFull
	dst.TooLarge += ws.TooLarge
	dst.TotalWaitMS += int64(ws.TotalWait / time.Millisecond)
}

// QuotaViewDeps 是配额视图的窄能力（惰性访问器，判据 51）。
type QuotaViewDeps struct {
	// Volumes 返回卷集合；nil = 未装配（返回空视图）。
	Volumes func() *registry.Set
	// QuotaLayer 按 (owner, 卷名) 返回配额层（nil = 该卷无每用户权威）。
	// 必须带 owner：不同 owner 可有同名用户卷（key = owner\x00name），只按卷名查会
	// 漏掉用户卷（恒 Partial/用量漏记）或错配同名全局卷。
	QuotaLayer func(owner, name string) *registry.QuotaVolume
}

// QuotaView 是跨卷配额视图的载体（含 `GET /api/quota` 的 HTTP 面）。
type QuotaView struct{ d QuotaViewDeps }

// NewQuotaView 构造配额视图载体。
func NewQuotaView(d QuotaViewDeps) *QuotaView { return &QuotaView{d: d} }

// HandleQuota 返回**认证用户自己**的跨卷配额视图（`GET /api/quota`）。
//
// owner **恒取自请求认证**（`authn.ActorFrom` ⇒ 经 `storage.NormalizeOwner` ✓）—— **不接受**
// 请求参数指定 owner（否则等于允许任意用户窥探他人配额 ✗）。
func (qv *QuotaView) HandleQuota(w http.ResponseWriter, r *http.Request) {
	owner := storage.NormalizeOwner(authn.ActorFrom(r.Context()))
	httpjson.Send(w, http.StatusOK, qv.FederatedUserQuota(owner))
}

// FederatedUserQuota 汇总 owner 在**所有可访问卷**上的每用户配额（片 5 的**唯一**汇总入口）。
//
// `owner` 须为**归一化**后的 owner（调用方经 `storage.NormalizeOwner` ✓ —— 本层不再归一，
// 避免双口径）。
func (qv *QuotaView) FederatedUserQuota(owner string) FederatedQuotaResponse {
	resp := FederatedQuotaResponse{Owner: owner, Volumes: []VolumeQuotaView{}}
	if qv == nil || qv.d.Volumes == nil {
		return resp
	}
	set := qv.d.Volumes()
	if set == nil {
		return resp
	}
	for _, v := range volume.AllowedVolumes(set.All(), owner) {
		view := VolumeQuotaView{Volume: v.Name, Kind: registry.KindOf(v).String()}
		q := qv.quotaLayer(owner, v.Name)
		if q == nil {
			// 该卷无配额层 ⇒ 无每用户权威（**未知**，不是 0 ✗）。
			resp.Partial = true
			resp.Volumes = append(resp.Volumes, view)
			continue
		}
		addWaitStats(&resp.Wait, q)
		used, ok := q.UserUsage(owner)
		if !ok {
			resp.Partial = true
			resp.Volumes = append(resp.Volumes, view)
			continue
		}
		view.HasQuota = true
		view.Used = used
		resp.Used += used

		capBytes, cok := q.UserCapacity(owner)
		if !cok {
			// 用量有权威但上限读不到 ⇒ 数值不完整（保守标记 Partial ✗ 禁静默）。
			resp.Partial = true
		} else {
			view.Capacity = capBytes
			if capBytes == 0 {
				resp.Unlimited = true // 0 = 不限（不参与求和 ✗）
			} else {
				resp.Capacity += capBytes
			}
		}
		resp.Volumes = append(resp.Volumes, view)
	}
	return resp
}

// quotaLayer 是 nil 安全访问器（Deps 字段是函数类型）。
func (qv *QuotaView) quotaLayer(owner, name string) *registry.QuotaVolume {
	if qv == nil || qv.d.QuotaLayer == nil {
		return nil
	}
	return qv.d.QuotaLayer(owner, name)
}

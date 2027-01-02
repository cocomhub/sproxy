// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package ops

// stats_handler.go 是 `GET /api/stats` 的 HTTP 面与统计装配（Phase 6：HTTP 面归域）。
//
// 迁移史：此前位于装配根 `pkg/server/stats.go`。响应的 wire 契约（`StatsResponse` /
// `DiskUsageStats` / `RequestCounts` / `QuotaStatus`）本来就定义在本包，文件数/大小遍历
// （`WalkUploadStats` / `WalkUploadStatsByCategory` / `DiskStats`）也在这里 —— 所以只剩
// 装配回调（配置/租户/池/存储管理器）与读写组合逻辑在根侧。
//
// 读面契约（迁移逐字保留，判据 32）：
//   - 文件数/总大小走轻量遍历（只统计 user 桶用户文件，跳过内部桶）；
//   - **不完整必须可见**：遍历有跳过 / 磁盘统计失败 ⇒ `partial` + `partial_reasons`；
//   - owner 非空 ⇒ 按本租户 quota Scope 归集（防跨租户泄露）；空 owner（admin）⇒ 全局聚合；
//   - storageMgr 报告「尚未完成首次扫描」⇒ 503（消息逐字）。

import (
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"time"

	"github.com/cocomhub/sproxy/internal/httpjson"
	"github.com/cocomhub/sproxy/internal/slogutil"
	"github.com/cocomhub/sproxy/pkg/accesskey"
	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/server/metrics"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/storage/capacity"
)

// StatsDeps 是 stats 端点的窄能力（装配态经回调注入，判据 51）。
type StatsDeps struct {
	// Config 返回当前配置快照（nil = 未就绪）。
	Config func() *config.Config
	// Metrics 是运行时指标（nil = 不填运行时字段）。
	Metrics *metrics.Metrics
	// TenantFor 解析 owner 的默认卷租户（nil = 不可用）。
	TenantFor func(owner string) *storage.Tenant
	// GlobalRoot 返回全局存储根（nil = 未装配）。
	GlobalRoot func() *storage.Root
	// GlobalPool 返回全局配额池（nil = 未装配）。
	GlobalPool func() *quota.Pool
	// StorageMgr 返回存储管理器（nil = 未装配）。
	StorageMgr func() *capacity.StorageManager
	// QuotaFor 返回 owner 的配额作用域（nil = 未装配）。
	QuotaFor func(owner string) *quota.Scope
	// DefaultVolumeRoot 裁决默认卷物理挂载根（装配层的 resolveDefaultVolumeRoot）。
	DefaultVolumeRoot func(cfg *config.Config) string
	// Logger 是业务日志器（nil → slog.Default）。
	Logger *slog.Logger
}

// StatsView 是 GET /api/stats 的载体。
type StatsView struct{ d StatsDeps }

// NewStatsView 构造 stats 端点载体。
func NewStatsView(d StatsDeps) *StatsView { return &StatsView{d: d} }

// log 是 logger 的别名（保留原调用点语义：归一化后才传给 DiskStats）。
func (s *StatsView) log() *slog.Logger { return s.logger() }

// logger 是归一化日志器（nil → slog.Default，与 slogutil.Default 同义）。
func (s *StatsView) logger() *slog.Logger {
	if s == nil {
		return slogutil.Default(nil)
	}
	return slogutil.Default(s.d.Logger)
}

func (s *StatsView) config() *config.Config {
	if s == nil || s.d.Config == nil {
		return nil
	}
	return s.d.Config()
}

func (s *StatsView) metrics() *metrics.Metrics {
	if s == nil {
		return nil
	}
	return s.d.Metrics
}

func (s *StatsView) tenantFor(owner string) *storage.Tenant {
	if s == nil || s.d.TenantFor == nil {
		return nil
	}
	return s.d.TenantFor(owner)
}

func (s *StatsView) globalRoot() *storage.Root {
	if s == nil || s.d.GlobalRoot == nil {
		return nil
	}
	return s.d.GlobalRoot()
}

func (s *StatsView) globalPool() *quota.Pool {
	if s == nil || s.d.GlobalPool == nil {
		return nil
	}
	return s.d.GlobalPool()
}

func (s *StatsView) storageMgr() *capacity.StorageManager {
	if s == nil || s.d.StorageMgr == nil {
		return nil
	}
	return s.d.StorageMgr()
}

func (s *StatsView) quotaFor(owner string) *quota.Scope {
	if s == nil || s.d.QuotaFor == nil {
		return nil
	}
	return s.d.QuotaFor(owner)
}

// defaultVolumeRoot 裁决默认卷物理挂载根（未注入回调 ⇒ 空串）。
func (s *StatsView) defaultVolumeRoot(cfg *config.Config) string {
	if s == nil || s.d.DefaultVolumeRoot == nil || cfg == nil {
		return ""
	}
	return s.d.DefaultVolumeRoot(cfg)
}

// statsRootFor 返回 stats 遍历的根目录：认证用户/匿名 → 租户根（<默认卷根>/<owner>/）；
// admin（owner 空）→ 存储根（<默认卷根>/）。
// globalRoot 未装配时回退默认卷根
// （显式 volumes[0].root ≠ storage_root 分叉时，stats 必须遍历默认卷而非 cfg.StorageRoot）。
//
// 排除面边界（F3 review 成文）：stats 聚合属默认卷 ACL 排除面的**设计内例外**——默认卷被排除时
// 仍返回 owner 默认卷根的聚合总量（文件数/字节，无文件名/内容）。
func (s *StatsView) statsRootFor(owner string) string {
	if owner != "" {
		if tnt := s.tenantFor(owner); tnt != nil {
			if abs, ok := tnt.Root().Abs(""); ok {
				return abs
			}
		}
		// 租户不可用（globalRoot 未装配的旧测试装配 / 非法 owner fail-closed）时，
		// 按段名校验派生旧布局路径（<默认卷根>/<owner>/）；非法 owner 返回空（无统计根）。
		if !storage.ValidSegmentName(owner) {
			return ""
		}
		if cfg := s.config(); cfg != nil {
			return filepath.Join(s.defaultVolumeRoot(cfg), owner)
		}
		return ""
	}
	if gr := s.globalRoot(); gr != nil {
		if abs, ok := gr.Abs(""); ok {
			return abs
		}
	}
	if cfg := s.config(); cfg != nil {
		return s.defaultVolumeRoot(cfg)
	}
	return ""
}

// HandleStats 处理 GET /api/stats。
// 文件数/总大小通过轻量 WalkDir 遍历获取（仅统计 user 桶用户文件，跳过内部桶）。
// 存储分类用量：认证用户/匿名（owner 非空）→ 本租户 quota Scope 的 Usage()/UsageByBucket()
// （防跨租户泄露）；空 owner（admin）→ GlobalPool.Usage() + UsageByBucket() 聚合
// （运维指标）。未装配 quota/globalPool 时回退磁盘遍历分类（旧测试/旧装配兼容）。
// statsOwnerFor 解析 stats 的 owner 维度：actor 非空用 actor；空 actor 且 Principal 为
// 非 admin 角色（无认证兜底合成的 user）⇒ anonymous 租户隔离；无 Principal / admin 角色 ⇒ 全局。
func statsOwnerFor(r *http.Request) string {
	// admin 角色优先于 actor：经 SproxySig 认证的管理员带非空 actor（AK 名），仍返回全局
	// 聚合（否则会被当成该 AK 名下的普通租户，文档契约「admin 角色返回全局」失效）。
	if p := authn.PrincipalFrom(r.Context()); p != nil && p.Role == string(accesskey.RoleAdmin) {
		return ""
	}
	if actor := authn.ActorFrom(r.Context()); actor != "" {
		return actor
	}
	// 回环无认证兜底（handleNoCredentials）会合成 Principal{Role:user}：按匿名租户隔离。
	// 无 Principal（旧单用户/admin 直调测试）保留全局聚合（零回归）。
	if p := authn.PrincipalFrom(r.Context()); p != nil {
		return storage.AnonymousOwner
	}
	return ""
}

func (s *StatsView) HandleStats(w http.ResponseWriter, r *http.Request) {
	cfg := s.config()
	m := s.metrics()

	owner := statsOwnerFor(r)
	root := s.statsRootFor(owner)
	totalFiles, totalSize, skipped := WalkUploadStats(root, s.logger())

	resp := StatsResponse{
		DiskUsage: DiskUsageStats{
			StorageRoot: s.defaultVolumeRoot(cfg),
			TotalFiles:  totalFiles,
			TotalSize:   totalSize,
		},
	}

	// 读面契约：遍历有跳过 ⇒ 数字偏小，必须标 partial（否则用户把少算当真实占用）。
	ApplyStatsPartial(&resp, skipped, nil)

	if scannedAt, ok := s.scannedAt(); !ok {
		httpjson.Send(w, http.StatusServiceUnavailable, map[string]any{
			"success": false, "message": "存储统计尚未完成首次扫描，请稍后重试",
		})
		return
	} else if scannedAt != nil {
		resp.ScannedAt = scannedAt
	}

	if owner != "" {
		// 认证用户：分类用量与总用量按 owner 租户 quota Scope 归集（防跨租户泄露）。
		s.fillOwnerStatsUsage(&resp, owner, root)
	} else {
		// admin：全局聚合（quota 权威；storageMgr 回退）。
		s.fillAdminStatsUsage(&resp)
	}
	s.fillMaxBytes(&resp)

	if m != nil {
		resp.ActiveConns = m.ActiveConnections.Load()
		resp.FilesUploaded = m.FilesUploaded.Load()
		resp.FilesDownloaded = m.FilesDownloaded.Load()
		resp.FilesDeleted = m.FilesDeleted.Load()
		resp.BytesUploaded = m.BytesUploaded.Load()
		resp.BytesDownloaded = m.BytesDownloaded.Load()
		resp.RequestCounts = RequestCounts{
			Total:     m.RequestsTotal.Load(),
			Status2xx: m.Requests2XX.Load(),
			Status4xx: m.Requests4XX.Load(),
			Status5xx: m.Requests5XX.Load(),
		}
	}

	// 磁盘统计（默认卷根——分叉配置下 stats 反映默认卷所在磁盘，而非 cfg.StorageRoot）
	// s.log()：直接构造的替身 logger 可能为 nil，归一后再传给 DiskStats。
	total, free, used, err := DiskStats(r.Context(), s.defaultVolumeRoot(cfg), s.log())
	if err != nil {
		s.log().WarnContext(r.Context(), "stats: 获取磁盘统计失败", "error", err)
		ApplyStatsPartial(&resp, 0, err)
	} else {
		resp.DiskTotal = total
		resp.DiskFree = free
		resp.DiskUsed = used
	}

	httpjson.Send(w, http.StatusOK, resp)
}

// ApplyStatsPartial 把「本次统计不完整」的事实写进响应（读面契约，唯一实现）：
//   - skipped>0：遍历有路径读不到 ⇒ 文件数/大小偏小；
//   - diskErr!=nil：磁盘容量统计失败 ⇒ `disk_*` 为零值（不是真实容量）。
//
// 纯函数（便于单测）：调用方只负责把真实事实传进来，措辞在这里统一。
func ApplyStatsPartial(resp *StatsResponse, skipped int, diskErr error) {
	if resp == nil {
		return
	}
	if skipped > 0 {
		resp.Partial = true
		resp.PartialReasons = append(resp.PartialReasons,
			fmt.Sprintf("有 %d 个路径读取失败被跳过，文件数与大小可能偏小", skipped))
	}
	if diskErr != nil {
		resp.Partial = true
		resp.PartialReasons = append(resp.PartialReasons, "磁盘容量统计失败（disk_* 字段为零值，非真实容量）")
	}
}

// scannedAt 返回最近一次存储扫描时间与可用标记（storageMgr 未装配 → 可用但无时间）。
func (s *StatsView) scannedAt() (*time.Time, bool) {
	mgr := s.storageMgr()
	if mgr == nil {
		return nil, true
	}
	scannedAt := mgr.LastScanTime()
	if scannedAt == nil {
		return nil, false
	}
	return scannedAt, true
}

// fillOwnerStatsUsage 填充认证用户的分类/总量用量（quota Scope 权威；未装配回退磁盘遍历分类）。
func (s *StatsView) fillOwnerStatsUsage(resp *StatsResponse, owner, root string) {
	if scope := s.quotaFor(owner); scope != nil {
		uf, cl, ch, ve := CategoriesFromBuckets(scope.UsageByBucket())
		resp.StorageUserFiles = uf
		resp.StorageCloud = cl
		resp.StorageChunked = ch
		resp.StorageVersions = ve
		resp.StorageUsage = scope.Usage()
		resp.Quota = QuotaStatusOf(scope)
		return
	}
	// 未装配 quota：回退磁盘遍历分类（遍历跳过同样让分类数字偏小 ⇒ 一并标 partial）。
	uf, ch, ve, cl, skipped := WalkUploadStatsByCategory(root, s.logger())
	if skipped > 0 && !resp.Partial {
		ApplyStatsPartial(resp, skipped, nil)
	}
	resp.StorageUserFiles = uf
	resp.StorageCloud = cl
	resp.StorageChunked = ch
	resp.StorageVersions = ve
	resp.StorageUsage = uf + cl + ch + ve
}

// fillAdminStatsUsage 填充 admin 的全局聚合分类用量（globalPool 权威；storageMgr 回退）。
func (s *StatsView) fillAdminStatsUsage(resp *StatsResponse) {
	if pool := s.globalPool(); pool != nil {
		uf, cl, ch, ve := CategoriesFromBuckets(pool.UsageByBucket())
		resp.StorageUserFiles = uf
		resp.StorageCloud = cl
		resp.StorageChunked = ch
		resp.StorageVersions = ve
		resp.StorageUsage = pool.Usage()
		return
	}
	if mgr := s.storageMgr(); mgr != nil {
		usageByCat := mgr.UsageByCategory()
		resp.StorageUserFiles = usageByCat[capacity.CategoryUserFiles]
		resp.StorageChunked = usageByCat[capacity.CategoryChunked]
		resp.StorageVersions = usageByCat[capacity.CategoryVersions]
		resp.StorageCloud = usageByCat[capacity.CategoryCloud]
		resp.StorageUsage = mgr.Usage()
	}
}

// fillMaxBytes 填充存储上限（优先 globalPool，回退 storageMgr）。
func (s *StatsView) fillMaxBytes(resp *StatsResponse) {
	if pool := s.globalPool(); pool != nil {
		resp.MaxStorageBytes = pool.MaxBytes()
	} else if mgr := s.storageMgr(); mgr != nil {
		resp.MaxStorageBytes = mgr.MaxBytes()
	}
}

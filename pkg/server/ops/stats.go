// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package ops

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/storage/capacity"
)

type DiskUsageStats struct {
	StorageRoot string `json:"storage_root"`
	TotalFiles  int    `json:"total_files"`
	TotalSize   int64  `json:"total_size"`
}

// RequestCounts 请求计数统计。
type RequestCounts struct {
	Total     int64 `json:"total"`
	Status2xx int64 `json:"2xx"`
	Status4xx int64 `json:"4xx"`
	Status5xx int64 `json:"5xx"`
}

// StatsResponse 是 GET /api/stats 的响应体。
type StatsResponse struct {
	DiskUsage       DiskUsageStats `json:"disk_usage"`
	RequestCounts   RequestCounts  `json:"request_counts"`
	ActiveConns     int64          `json:"active_connections"`
	FilesUploaded   int64          `json:"files_uploaded"`
	FilesDownloaded int64          `json:"files_downloaded"`
	FilesDeleted    int64          `json:"files_deleted"`
	BytesUploaded   int64          `json:"bytes_uploaded"`
	BytesDownloaded int64          `json:"bytes_downloaded"`

	// 存储空间统计
	MaxStorageBytes  int64      `json:"max_storage_bytes"`
	StorageUsage     int64      `json:"storage_usage"`
	StorageUserFiles int64      `json:"storage_user_files"`
	StorageChunked   int64      `json:"storage_chunked"`
	StorageVersions  int64      `json:"storage_versions"`
	StorageCloud     int64      `json:"storage_cloud"`
	ScannedAt        *time.Time `json:"scanned_at"`

	// 磁盘统计
	DiskTotal int64 `json:"disk_total"`
	DiskFree  int64 `json:"disk_free"`
	DiskUsed  int64 `json:"disk_used"`

	// 配额水位（roadmap P2 配额预警残余）：认证用户 → 本租户使用量/上限/水位。
	Quota QuotaStatus `json:"quota"`

	// Partial 表示**本次统计不完整**（2026-12-04 读面契约）：遍历有路径读不到、或磁盘统计失败。
	// 此时数字是**偏小/为零**的近似值，UI 不得当成真值展示。
	Partial bool `json:"partial,omitempty"`
	// PartialReasons 是具体原因（用户可读，供 UI/排障直接展示）。
	PartialReasons []string `json:"partial_reasons,omitempty"`
}

// QuotaStatus 是 per-owner 配额水位（admin 空 owner = 全局聚合）。
type QuotaStatus struct {
	Usage     int64 `json:"usage"`
	MaxBytes  int64 `json:"max_bytes"`
	Watermark int   `json:"watermark"` // 百分比 0-100；MaxBytes<=0（不限）= 0
}

// QuotaStatusOf 计算配额水位（nil scope 或 MaxBytes<=0 = 不限 → watermark 0）。
func QuotaStatusOf(scope *quota.Scope) QuotaStatus {
	if scope == nil {
		return QuotaStatus{}
	}
	usage := scope.Usage()
	maxB := scope.MaxBytes()
	wm := 0
	if maxB > 0 {
		wm = int(usage * 100 / maxB)
	}
	return QuotaStatus{Usage: usage, MaxBytes: maxB, Watermark: wm}
}

// IsStorageBucket 判断是否为新布局功能桶名（user/cloud/archive/chunk/version/meta）。
func IsStorageBucket(bucket string) bool {
	switch bucket {
	case "user", "cloud", "archive", "chunk", "version", "meta", "backup":
		return true
	}
	return false
}

// BucketOf 返回统计遍历路径的桶段：兼容两种遍历根——
//   - 租户根相对路径（user/f.txt、version/doc/v1）：首段即功能桶名；
//   - 存储根相对路径（alice/user/f.txt）：第 2 段为功能桶名（复用 capacity.StorageBucketOf）。
//
// 已知功能桶名优先按首段识别（租户根遍历），否则回退 capacity.StorageBucketOf；未知返回 ""。
func BucketOf(rel string) string {
	if before, _, ok := strings.Cut(rel, "/"); ok {
		if IsStorageBucket(before) {
			return before
		}
	} else if IsStorageBucket(rel) {
		return rel
	}
	return capacity.StorageBucketOf(rel)
}

// walkUploadStats 是 `WalkUploadStats` 与 `WalkUploadStatsByCategory` 的**共享遍历骨架**：
// 统一处理「遍历错误记 skipped」「魔法目录 `.__`/`__` 跳过」「`checksums.json` 跳过」
// 「Info 失败跳过」，把「目录层额外跳过」与「文件计入策略」交给调用方注入。
//
// 为什么收敛（2026-12-09）：两条路径此前各写一份约 20 行的守卫（逐字重复），而**跳过规则
// 本身是配额口径的一部分** —— 两份漂移会让 `/api/stats` 与分类用量对不上账。
func walkUploadStats(logger *slog.Logger, root string, skipped *int, skipDir func(relSlash string) bool,
	visit func(relSlash string, size int64, name string)) func(path string, d os.DirEntry, err error) error {
	return func(path string, d os.DirEntry, err error) error {
		if err != nil {
			logger.Warn("stats: WalkDir 遍历错误，跳过", "path", path, "error", err)
			*skipped++
			return nil
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		if d.IsDir() {
			return walkStatsDirDecision(d, relSlash, skipDir)
		}
		if d.Name() == "checksums.json" {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil {
			logger.Warn("stats: 获取文件信息失败，跳过", "path", path, "error", ierr)
			return nil
		}
		visit(relSlash, info.Size(), d.Name())
		return nil
	}
}

// walkStatsDirDecision 是目录层判定：魔法目录恒跳过；其余交给调用方的 skipDir 策略。
func walkStatsDirDecision(d os.DirEntry, relSlash string, skipDir func(relSlash string) bool) error {
	if strings.HasPrefix(d.Name(), ".__") || strings.HasPrefix(d.Name(), "__") {
		return filepath.SkipDir
	}
	if skipDir != nil && skipDir(relSlash) {
		return filepath.SkipDir
	}
	return nil
}

// WalkUploadStats 遍历 root，返回**用户可见文件数**与总字节数，以及「读不到而跳过」的路径数。
//
// 口径（与配额/容量扫描对齐）：跳过遗留魔法目录（`.__`/`__`）、新布局的非 user 功能桶
// （cloud/archive/chunk/version/meta）、`checksums.json` 与布局版本标记 `LAYOUT_VERSION`；
// 无桶结构的旧布局平铺文件按用户文件计入。skipped>0 ⇒ 调用方须标记「统计不完整」。
func WalkUploadStats(root string, logger *slog.Logger) (totalFiles int, totalSize int64, skipped int) {
	acc := &uploadStatsAccumulator{}
	skipDir := func(relSlash string) bool {
		b := BucketOf(relSlash)
		return IsStorageBucket(b) && b != "user"
	}
	visit := func(relSlash string, size int64, name string) {
		b := BucketOf(relSlash)
		switch {
		case b == "user":
			acc.files++
			acc.size += size
		case IsStorageBucket(b):
			// 目录层已跳过，兜底不计入。
		case name == "LAYOUT_VERSION":
			// 布局版本标记（storage.OpenRoot 写入）不计入。
		default:
			acc.files++
			acc.size += size
		}
	}
	_ = filepath.WalkDir(root, walkUploadStats(logger, root, &acc.skipped, skipDir, visit)) // 遍历错误已逐项计入 skipped
	return acc.files, acc.size, acc.skipped
}

// uploadStatsAccumulator 是 `WalkUploadStats` 的累计器（文件数 + 字节）。
type uploadStatsAccumulator struct {
	files int
	size  int64
	// skipped 是遍历中「读不到而跳过」的路径数（非用户内容跳过，如内部桶，不计入）。
	skipped int
}

// uploadCategoryAccum 是 `WalkUploadStatsByCategory` 的累计器。
type uploadCategoryAccum struct {
	userFiles, chunked, versions, cloud int64
	// skipped 是遍历中「读不到而跳过」的路径数（分类数字同样偏小）。
	skipped int
}

// WalkUploadStatsByCategory 遍历 root，按**新布局桶前缀**分类统计字节数。
//
// 跳过 meta 桶与遗留魔法目录（对齐 pkg/storage/capacity 的扫描口径）；backup 桶不计入
// 用户/分类用量；无桶结构的旧布局平铺文件按用户用量计入。skipped>0 ⇒ 数字同样偏小。
func WalkUploadStatsByCategory(root string, logger *slog.Logger) (userFiles, chunked, versions, cloud int64, skipped int) {
	acc := &uploadCategoryAccum{}
	skipDir := func(relSlash string) bool { return BucketOf(relSlash) == "meta" }
	visit := func(relSlash string, size int64, _ string) {
		switch bucket := BucketOf(relSlash); bucket {
		case "user":
			acc.userFiles += size
		case "cloud", "archive":
			acc.cloud += size
		case "chunk":
			acc.chunked += size
		case "version":
			acc.versions += size
		case "meta", "backup":
			// meta 目录层已 SkipDir；backup 是服务端内部账本桶，均不计入。
		default:
			// 无桶结构的旧布局平铺文件按用户用量计入。
			acc.userFiles += size
		}
	}
	_ = filepath.WalkDir(root, walkUploadStats(logger, root, &acc.skipped, skipDir, visit)) // 遍历错误已逐项计入 skipped
	return acc.userFiles, acc.chunked, acc.versions, acc.cloud, acc.skipped
}

// CategoriesFromBuckets 把 UsageByBucket 的 path→bytes 映射聚合为 stats 分类字节数。
// 路径末段即桶名：user/chunk/version 单列，cloud+archive 并入 storage_cloud，meta 忽略。
func CategoriesFromBuckets(buckets map[string]int64) (userFiles, cloud, chunked, versions int64) {
	for path, size := range buckets {
		bucket := path
		if i := strings.LastIndexByte(path, '/'); i >= 0 {
			bucket = path[i+1:]
		}
		switch bucket {
		case "user":
			userFiles += size
		case "cloud", "archive":
			cloud += size
		case "chunk":
			chunked += size
		case "version":
			versions += size
		}
	}
	return userFiles, cloud, chunked, versions
}

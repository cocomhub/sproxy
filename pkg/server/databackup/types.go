// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package databackup 实现 sproxy 整机数据备份的离线计划/归档/校验核心（Phase 1）。
//
// 归档格式 v1：sproxy-backup.tar.gz，tar 内条目固定前缀 sproxy-backup/：
// header.json → 各 root 相对文件（稳定顺序）→ config/sproxy.yaml（可选）→ 末尾 manifest.json。
// 清单记录 root 逻辑 ID、相对路径、类型/大小/SHA-256/权限/mtime；安全校验拒绝路径穿越和
// 越界 symlink/hardlink。恢复（restore）在独立切片实现，本包只负责计划与创建/校验。
package databackup

import "time"

const (
	// Format 是归档格式标识（manifest/header 共用）。
	Format = "sproxy-backup/v1"
	// ArchivePrefix 是 tar 内条目统一前缀。
	ArchivePrefix = "sproxy-backup/"
	// HeaderArchivePath / ManifestArchivePath / ConfigArchivePath 是固定归档条目名。
	HeaderArchivePath   = ArchivePrefix + "header.json"
	ManifestArchivePath = ArchivePrefix + "manifest.json"
	ConfigArchivePath   = ArchivePrefix + "config/sproxy.yaml"
)

// Profile 是备份范围档位。
// CacheScope 控制 full 备份中缓存池物理内容的归档范围。
type CacheScope string

const (
	CacheScopeFull    CacheScope = "full"    // 归档全部缓存物理文件（默认兼容）
	CacheScopePending CacheScope = "pending" // 仅归档 awaiting_upload 唯一副本物理文件
	CacheScopeConfig  CacheScope = "config"  // 仅迁移缓存配置/状态，不归档缓存物理文件
)

type Profile string

const (
	ProfileFull   Profile = "full"
	ProfileConfig Profile = "config"
	ProfileMeta   Profile = "meta"
)

// RootKind 是逻辑 root 类型。
type RootKind string

const (
	RootStorage       RootKind = "storage_root"
	RootVolume        RootKind = "volume_root"
	RootSecrets       RootKind = "secrets_root"
	RootCache         RootKind = "cache_pool"
	RootCluster       RootKind = "cluster_state"
	RootStateStore    RootKind = "state_store"
	RootExternalFiles RootKind = "external_files"
)

// ExternalFileSpec 记录显式纳入归档的外部文件（opt-in），ArchivePath 为 external_files root 内相对路径。
type ExternalFileSpec struct {
	Name         string `json:"name"`
	OriginalPath string `json:"original_path"`
	ArchivePath  string `json:"archive_path"`
}

// RootSpec 是一个被识别到的逻辑 root（含被外层覆盖的嵌套逻辑 root）。
type RootSpec struct {
	ID           string   `json:"id"`
	Kind         RootKind `json:"kind"`
	OriginalPath string   `json:"original_path"`
	LayoutVer    string   `json:"layout_version,omitempty"`
	CoveredBy    string   `json:"covered_by,omitempty"`
	RelativePath string   `json:"relative_path,omitempty"`
	Exists       bool     `json:"exists"`
}

// ExternalDependency 是无法由本机归档承载的外部依赖/引用。
type ExternalDependency struct {
	Type     string `json:"type"`
	Name     string `json:"name,omitempty"`
	Path     string `json:"path,omitempty"`
	Detail   string `json:"detail,omitempty"`
	Required bool   `json:"required,omitempty"`
}

// ExcludedRule 描述显式排除项（如内部运行锁）。
type ExcludedRule struct {
	Root    string `json:"root"`
	Pattern string `json:"pattern"`
	Reason  string `json:"reason"`
}

// CachePendingSummary 汇总缓存池中不可丢弃的 awaiting_upload 条目（唯一本地副本）。
// full 归档当前保守包含整个缓存 root，因此不会静默丢失；这里用于计划/审计可见性。
type CachePendingSummary struct {
	Pool    string   `json:"pool"`
	Count   int      `json:"count"`
	Samples []string `json:"samples,omitempty"`
}

// Plan 是一次备份计划（plan/create 共用）。
type Plan struct {
	Profile              Profile               `json:"profile"`
	StorageRoot          string                `json:"storage_root"`
	Roots                []RootSpec            `json:"roots"`
	ExternalDependencies []ExternalDependency  `json:"external_dependencies,omitempty"`
	CachePending         []CachePendingSummary `json:"cache_pending,omitempty"`
	Blockers             []string              `json:"blockers,omitempty"`
	Excluded             []ExcludedRule        `json:"excluded,omitempty"`
	ExternalFiles        []ExternalFileSpec    `json:"external_files,omitempty"`
	Warnings             []string              `json:"warnings,omitempty"`
	MetaLayout           *MetaProfileLayout    `json:"meta_layout,omitempty"`
	CacheScope           CacheScope            `json:"cache_scope,omitempty"`
	PathBaseDir          string                `json:"path_base_dir,omitempty"`
	PathVariables        map[string]string     `json:"path_variables,omitempty"`
}

// Manifest 是归档末尾的自证清单。
type Manifest struct {
	Format               string                `json:"format"`
	Profile              Profile               `json:"profile"`
	CreatedAt            string                `json:"created_at"`
	ToolVersion          string                `json:"tool_version,omitempty"`
	SourceOS             string                `json:"source_os,omitempty"`
	WorkDir              string                `json:"work_dir,omitempty"`
	ConfigVersion        int                   `json:"config_version"`
	Roots                []RootSpec            `json:"roots"`
	Entries              []Entry               `json:"entries"`
	Config               *ConfigRecord         `json:"config,omitempty"`
	Excluded             []ExcludedRule        `json:"excluded,omitempty"`
	ExternalDependencies []ExternalDependency  `json:"external_dependencies,omitempty"`
	ExternalFiles        []ExternalFileSpec    `json:"external_files,omitempty"`
	CachePending         []CachePendingSummary `json:"cache_pending,omitempty"`
	Warnings             []string              `json:"warnings,omitempty"`
	CacheScope           CacheScope            `json:"cache_scope,omitempty"`
	PathBaseDir          string                `json:"path_base_dir,omitempty"`
	PathVariables        map[string]string     `json:"path_variables,omitempty"`
}

// ConfigRecord 是归档内配置文件记录。
// 归档条目类型使用跨平台统一常量（manifest/verify/restore 一致性单一口径）。
const (
	EntryTypeFile     = "file"
	EntryTypeDir      = "dir"
	EntryTypeSymlink  = "symlink"
	EntryTypeHardlink = "hardlink"
)

type ConfigRecord struct {
	OriginalPath string `json:"original_path"`
	ArchivePath  string `json:"archive_path"`
	Size         int64  `json:"size"`
	SHA256       string `json:"sha256"`
}

// Entry 是根内一个文件系统条目的清单记录。
type Entry struct {
	Root    string `json:"root"`
	Path    string `json:"path"` // 相对 root，正斜杠，不含前导 /
	Type    string `json:"type"` // EntryTypeFile|EntryTypeDir|EntryTypeSymlink|EntryTypeHardlink
	Size    int64  `json:"size,omitempty"`
	Mode    uint32 `json:"mode,omitempty"`
	MtimeNS int64  `json:"mtime_ns,omitempty"`
	SHA256  string `json:"sha256,omitempty"`
	Target  string `json:"target,omitempty"` // symlink 相对目标 / hardlink 相对 root 目标
}

// Header 是归档首条元信息。
type Header struct {
	Format      string   `json:"format"`
	Profile     Profile  `json:"profile"`
	ToolVersion string   `json:"tool_version,omitempty"`
	RootIDs     []string `json:"root_ids"`
}

// CreateOptions 控制归档创建。
type CreateOptions struct {
	ToolVersion   string
	SourceOS      string
	WorkDir       string
	ConfigVersion int
	ConfigPath    string
	ConfigData    []byte
	CreatedAt     time.Time
	// AcceptExternalState 显式确认外部 StateStore/cluster 状态已独立快照（仅豁免 plan.Blockers）。
	AcceptExternalState bool
	// Progress 可选：每写入一个归档条目回调一次（回调实现方负责节流；错误不影响归档）。
	Progress func(Progress)
}

// VerifyReport 是归档校验结果。
type VerifyReport struct {
	Format        string        `json:"format"`
	Profile       Profile       `json:"profile"`
	SourceOS      string        `json:"source_os,omitempty"`
	CreatedAt     string        `json:"created_at,omitempty"`
	Entries       int           `json:"entries"`
	Roots         int           `json:"roots"`
	ConfigSHA256  string        `json:"config_sha256,omitempty"`
	ArchiveSHA256 string        `json:"archive_sha256,omitempty"`
	ArchiveBytes  int64         `json:"archive_bytes,omitempty"`
	Stats         ManifestStats `json:"stats"`
	Warnings      []string      `json:"warnings,omitempty"`
}

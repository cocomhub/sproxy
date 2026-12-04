// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package sync 提供节点间文件同步/复制的纯逻辑核心：
// 目录枚举、差异计算、冲突决策与同步编排，不包含任何网络传输实现。
package sync

// Direction 表示同步方向。
type Direction string

const (
	DirectionPush Direction = "push" // 本地推送到远程
	DirectionPull Direction = "pull" // 从远程拉取到本地
	DirectionBoth Direction = "both" // 双向：push+pull 一次任务
)

// Status 表示同步任务状态。
type Status string

const (
	StatusPending   Status = "pending"
	StatusSyncing   Status = "syncing"
	StatusCompleted Status = "completed"
	StatusFailed    Status = "failed"
	StatusCancelled Status = "cancelled"
)

// ConflictPolicy 表示冲突处理策略。
type ConflictPolicy string

const (
	ConflictSkip      ConflictPolicy = "skip"
	ConflictOverwrite ConflictPolicy = "overwrite"
	ConflictLWW       ConflictPolicy = "lww"
	ConflictRename    ConflictPolicy = "conflict_rename"
	// ConflictMerge3 文本冲突三方合并（base+ours+theirs diff3）：目标已存在且内容不同时
	// 自动合并；冲突段写标记文件 + 登记索引（engine.syncFile 接入，二进制回退 conflict_rename）。
	ConflictMerge3 ConflictPolicy = "merge3"
)

// DeletePolicy 表示源端删除的传播策略。
type DeletePolicy string

const (
	// DeleteSkip 默认零回归：源端删除不传播到目标（旧行为）。
	DeleteSkip DeletePolicy = "skip"
	// DeletePropagate 传播源端删除：目标中「源已不存在」的文件被删除。
	DeletePropagate DeletePolicy = "propagate"
)

// Filter 表示一条 include/exclude glob 过滤器。
type Filter struct {
	Pattern string // glob 模式，path.Match 语义
	Exclude bool   // true=排除；false=包含
}

// Progress 表示同步进度。
type Progress struct {
	FilesDone  int64
	FilesTotal int64
	BytesDone  int64
	BytesTotal int64
	// FilesDeleted 是删除传播删除的目标文件数（DeletePolicy=propagate 时统计）。
	FilesDeleted int64
}

// Action 表示单个条目的同步结果动作。
type Action string

const (
	ActionCreated         Action = "created"          // 新文件
	ActionUpdated         Action = "updated"          // 覆盖/更新
	ActionSkipped         Action = "skipped"          // 相同跳过
	ActionSkippedConflict Action = "skipped_conflict" // 冲突且策略跳过
	ActionSkippedSymlink  Action = "skipped_symlink"  // 符号链接跳过
	ActionConflictRenamed Action = "conflict_renamed" // 目标被改名保留
	ActionDeleted         Action = "deleted"          // 删除传播：目标被删除（源已不存在）
	ActionError           Action = "error"
)

// FileResult 表示单个文件的同步结果。
type FileResult struct {
	Path   string // 目标侧路径
	Action Action
	Error  string
	// ErrClass 是失败的**分类**（`ErrClassNetwork` / `ErrClassFatal`；空 = 未知/历史数据）。
	//
	// 为什么必须有（2026-12-03）：`Error` 是字符串，错误链在 engine 用 `%v` 拼文案时就丢了，
	// 于是「整批失败是否可重试」只能靠 `strings.Contains(errText, "connection refused")` 之类
	// 文本特征判定 —— 文案一改（本地化/润色）判定就静默失灵。分类在**还有 error 的时候**
	// 算出来存在这里，消费方用字段而不是文案。
	//
	// 兼容：历史持久化任务没有该字段（空串）⇒ 消费方回落到旧的文本启发式。
	ErrClass string
	Size     int64
	MTime    int64
	Checksum string
}

// FileResult.ErrClass 的取值。
const (
	// ErrClassNetwork 传输层瞬时故障（连接拒绝/重置/超时/DNS/5xx）——**可重试**。
	ErrClassNetwork = "network"
	// ErrClassFatal 确定性失败（权限/校验/目标非法/覆盖目录等）——重试无用。
	ErrClassFatal = "fatal"
)

// RemoteRef 描述远程节点与寻址信息（供任务展示/持久化；Engine 不感知网络）。
type RemoteRef struct {
	Node string
	Addr string
}

// Job 描述一次同步任务。
type Job struct {
	ID             string
	Direction      Direction
	Src, Dst       string
	Recursive      bool
	Filters        []Filter
	ConflictPolicy ConflictPolicy
	SyncEmptyDirs  bool // 空目录是否在目标创建（默认 false=跳过）
	FollowSymlinks bool // 是否跟随符号链接（默认 false=跳过）
	// DeletePolicy 源端删除传播策略（默认 skip=不传播，零回归）。
	DeletePolicy DeletePolicy
	// VerifyAfter 同步完成后校验核对（重读目标 checksum 与源比对，默认 false 零回归）。
	VerifyAfter bool
	Status      Status
	Stats       Progress
	Results     []FileResult
	Remote      RemoteRef
}

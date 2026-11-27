// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package cache 实现远程卷的本地缓存池：以本地存储目录按远端相对路径 1:1 落盘，
// 远程卷开启后读写自动加速（设计见 docs/designs/2026-11-27-remote-cache-volume.md）。
//
// 本文件定义条目身份与物理名（EntryRef/Part/Entry/State）以及落盘前的路径安全校验。
// 物理名不变量：完整条目的物理名**严格等于**远端相对路径（满足「完整文件名与远端一致」），
// 部分条目在完整名后追加对齐窗口位点后缀。
package cache

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/cocomhub/sproxy/pkg/storage"
)

// partNameMarker 是部分条目物理名的固定中缀。完整条目名 = Path，
// 部分条目名 = Path + partNameMarker + "<W>.W<Off>-<End>"。
const partNameMarker = ".sproxy-part."

// Part 标识一个完整条目内的**对齐窗口**位点（缓存池的部分条目）。
//
// End 为开区间（End exclusive），即区间为 [Off, End)。
type Part struct {
	Window int
	Off    int64
	End    int64
}

// EntryRef 是缓存条目的身份：卷内路径 + 可选的部分位点。
//
// Path 是远端卷内相对路径（含 owner 首段），以 "/" 分隔；Part 为 nil 表示完整条目。
// Owner/Volume 与 Path 一起构成条目的稳定身份（状态库以四元组为键）。
type EntryRef struct {
	Owner  string
	Volume string
	Path   string
	Part   *Part
}

// State 是条目在本地缓存中的持久状态。
//
// 只有以下三种持久状态；「写入中」（staging 中间文件）由物理后缀派生，不入状态库。
type State string

const (
	// StateClean 表示本地内容已与远端一致，可参与 LRU 淘汰与显式清空。
	StateClean State = "clean"
	// StateLocalOnly 表示数据已落本地但尚未成功上传远端：可读、**不可淘汰**，必须补传。
	StateLocalOnly State = "local_only"
	// StateUnverified 表示重建后尚未与远端核对：可读、**不可淘汰**，核对后才可转 clean。
	StateUnverified State = "unverified"
)

// Entry 是状态库中一条缓存记录的持久形态（JSON 快照）。
//
// 字段与物理布局的对应关系：LocalName 由 Owner/Volume/Path/Part 派生，Storage 是所落
// 本地盘的索引，AccessAt/LastVerifyAt 是 LRU 与核对的时间戳（Unix 秒）。
type Entry struct {
	Owner, Volume, Path string
	Part                *Part `json:",omitempty"`
	Size, MTime         int64
	ETag                string `json:",omitempty"`
	LocalHash           string
	State               State
	Storage             int
	AccessAt            int64
	LastVerifyAt        int64
	Rebuilt             bool
}

// LocalName 返回条目在本地存储中的相对物理名。
//
// 完整条目（Part == nil）严格返回 Path；部分条目追加
// ".sproxy-part.<W>.W<Off>-<End>"（End 为开区间）。
func (r EntryRef) LocalName() string {
	if r.Part == nil {
		return r.Path
	}
	return r.Path + partNameMarker +
		strconv.Itoa(r.Part.Window) +
		".W" + strconv.FormatInt(r.Part.Off, 10) +
		"-" + strconv.FormatInt(r.Part.End, 10)
}

// Validate 校验条目身份可安全落盘：Owner/Volume/Path 的每个路径段都必须是安全段名，
// Path 非空且不以 "/" 开头。
//
// 校验通过只是**必要条件**（如大小写不敏感冲突需在落盘前另用
// ConflictsCaseInsensitive 检测）；不通过的条目不得写入缓存，调用方可 fail-open 直连远端。
func (r EntryRef) Validate() error {
	if !SafeSegment(r.Owner) {
		return fmt.Errorf("cache: 非法 owner %q", r.Owner)
	}
	if !SafeSegment(r.Volume) {
		return fmt.Errorf("cache: 非法 volume %q", r.Volume)
	}
	if r.Path == "" {
		return fmt.Errorf("cache: path 为空")
	}
	if strings.HasPrefix(r.Path, "/") {
		return fmt.Errorf("cache: path %q 不得以 / 开头", r.Path)
	}
	for _, seg := range strings.Split(r.Path, "/") {
		if !SafeSegment(seg) {
			return fmt.Errorf("cache: 非法路径段 %q（path=%q）", seg, r.Path)
		}
	}
	if r.Part != nil {
		if r.Part.Window < 0 {
			return fmt.Errorf("cache: 非法窗口号 %d", r.Part.Window)
		}
		if r.Part.Off < 0 || r.Part.End <= r.Part.Off {
			return fmt.Errorf("cache: 非法位点 [%d,%d)（须 0<=Off<End）", r.Part.Off, r.Part.End)
		}
	}
	return nil
}

// SafeSegment 报告 s 是否可作为缓存条目物理路径的单个段。
//
// 判据沿用 pkg/storage.ValidSegmentName（全仓段名校验单一权威）：拒绝空串、"."/".."、
// 含路径分隔符、Windows 非法字符与控制字符、".__" 魔法前缀、Windows 保留设备名
// （CON/NUL/PRN/AUX/COM1-9/LPT1-9，含 CON.txt 形式）、尾随点/空格、长度 > 255。
// 这里不重写规则，避免与租户路径校验出现第二份保留名/非法字符表。
func SafeSegment(s string) bool {
	return storage.ValidSegmentName(s)
}

// ConflictsCaseInsensitive 在 names 中查找首个「仅在大小写上不同」的重名，返回导致冲突的
// 那个名字与 true；无冲突返回 ("", false)。
//
// 用于落盘前检测：Windows/macOS 等大小写不敏感文件系统会把仅大小写不同的两个物理名映射到
// 同一目录项，从而互相覆盖。完全相同的一对名字同样视为冲突。
func ConflictsCaseInsensitive(names []string) (string, bool) {
	seen := make(map[string]struct{}, len(names))
	for _, name := range names {
		key := strings.ToLower(name)
		if _, ok := seen[key]; ok {
			return name, true
		}
		seen[key] = struct{}{}
	}
	return "", false
}

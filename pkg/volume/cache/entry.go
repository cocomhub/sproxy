// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package cache 实现远程卷的本地缓存池：以本地存储目录按远端相对路径 1:1 落盘，
// 远程卷开启后读写自动加速（设计见 docs/designs/2026-11-27-remote-cache-volume.md）。
//
// 本文件定义条目身份与物理名（EntryRef/Part/Entry/State）以及落盘前的路径安全校验。
// 物理名不变量（布局 v1，物理路径含卷名）：
//   - 完整条目 = `<卷名>/<远端相对路径>`（卷名段在前，使同一池内多卷同路径互不覆盖，
//     且重建可仅凭物理名确定性归属卷）；
//   - 部分条目落在缓存根下的保留命名空间 `.sproxy-parts/<卷名>/<远端相对路径>.W...`；
//   - staging 中间文件 = `.sproxy-staging/<卷名>/<远端相对路径>.<nonce>.tmp`。
//
// 旧布局（master 早期版本，物理名不含卷名段：完整条目即远端相对路径、部分条目即
// `.sproxy-parts/<路径>.W...`）由 `Rebuild` 的一次性迁移升级（见 rebuild.go 的
// `migrateLayout`）；`Entry.LegacyPath` 标记迁移失败后仍留在旧布局的条目。
package cache

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/cocomhub/sproxy/pkg/storage"
)

// 部分条目放在缓存根下的**保留命名空间** partsNamespace 中，与完整条目隔离，避免远端
// 真实存在的同名文件与部分条目互相覆盖（缓存投毒/别名）。命名空间内再以 Volume 分段：
// `.sproxy-parts/<Volume>/<Path>.W...`，使同池多卷的同路径部分条目互不覆盖。
// reservedNamePrefix 是该命名空间及 staging 等内部目录的保留前缀：远端 Path 的任一
// 路径段（以及 Owner/Volume 段）以它开头即拒绝缓存（nocache），保证保留目录不会被远端
// 路径或卷名穿透/别名。
const (
	partsNamespace     = ".sproxy-parts"
	reservedNamePrefix = ".sproxy-"
)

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
	// StateAwaitingUpload 表示数据已落本地但**尚未成功上传远端**：可读、不可淘汰，必须补传。
	//
	// 旧名 `local_only`（2026-12-03 更名）：字面容易被误解为「只在本地有一份」——读路径从
	// 远端回填的窗口片段同样是「本地有」，但它是远端内容的拷贝（clean）。本状态专指
	// **远端写入失败后的唯一本地副本**，故改为 `awaiting_upload`（待上传）。
	StateAwaitingUpload State = "awaiting_upload"
	// StateUnverified 表示重建后尚未与远端核对：可读、**不可淘汰**，核对后才可转 clean。
	StateUnverified State = "unverified"
)

// validStates 是全部合法状态（唯一事实源：`ValidState` 与 HTTP 层的参数校验共用）。
//
// 为什么需要它：状态是**闭集**，但查询参数是自由文本。缺少校验时 `?state=bogus` 会与
// 「确实没有该状态的条目」返回同形的 `total=0`（2026-12-04 生产实测）⇒ 运维把参数拼错
// 误判成「缓存是空的」。
var validStates = []State{StateAwaitingUpload, StateUnverified, StateClean}

// ValidState 报告 s 是否是合法状态值（空串表示「不过滤」，同样合法）。
func ValidState(s string) bool {
	if s == "" {
		return true
	}
	for _, v := range validStates {
		if string(v) == s {
			return true
		}
	}
	return false
}

// ValidStateList 返回合法状态的逗号分隔串（供错误文案直接回显，避免与 validStates 漂移）。
func ValidStateList() string {
	out := make([]string, 0, len(validStates))
	for _, v := range validStates {
		out = append(out, string(v))
	}
	return strings.Join(out, "/")
}

// Entry 是状态库中一条缓存记录的持久形态（JSON 快照）。
//
// 字段与物理布局的对应关系：LocalName 由 Owner/Volume/Path/Part 派生，Storage 是所落
// 本地盘的索引，AccessAt/LastVerifyAt 是 LRU 与核对的时间戳（Unix 秒）。
type Entry struct {
	Owner, Volume, Path string
	Part                *Part `json:",omitempty"`
	Size, MTime         int64
	ETag                string `json:",omitempty"`
	// RemoteMTime 是**远端对象**的 mtime（UnixNano；0 = 尚未记录基线/后端不提供）。
	//
	// 与 MTime 的区别：MTime 是本地副本的落盘时刻（见 WriteHandle.Commit），RemoteMTime
	// 是远端对象的修改时间，由后台核对在**首轮通过时记录为基线**，此后「远端 mtime 变了」
	// 即判陈旧（见 verify.go）。两者不同源，不可互相替代。
	RemoteMTime int64 `json:",omitempty"`
	// LocalHash 是**本地副本内容的** sha256 hex，写穿收口为 local_only 时计算。
	//
	// 用途**仅限补传前的内容一致性校验**（recover.go：本地文件实算 hash 必须等于它，
	// 否则视为内容已被外部替换/损坏 ⇒ 不补传、不转正）。**不做读路径损坏检测**：读路径
	// 命中不回源、也不校验内容 hash（成本高且会抵消缓存收益）；本地内容被带外篡改时的
	// 收敛通道是后台核对（`ttl_verify` 按远端大小/mtime 基线判陈旧）。
	LocalHash    string
	State        State
	Storage      int
	AccessAt     int64
	LastVerifyAt int64
	// MissingRounds 是**连续**「远端核对判定不存在」的轮次（成功核对即归零）。
	//
	// 为什么需要（2026-11-30 生产实测）：外部后端（百度网盘）的元信息查询可能瞬时不可靠
	// ——对**存在**的对象返回「不存在」（启动期索引未就绪尤甚）。旧实现一轮判定即删条目，
	// 实测把刚写穿缓存的 4/5 个条目清空（缓存形同不存在）。改为**两轮佐证**才删。
	MissingRounds int `json:",omitempty"`
	// StaleRounds 是**连续**「远端核对判定内容已变（大小不符 / mtime 偏离基线）」的轮次。
	//
	// 为什么与 MissingRounds 分开（2026-12-01）：两者的证据强度不同——「不存在」是二值事实，
	// 「内容变了」依赖后端报的**大小与 mtime**，而外部网盘这两项都可能滞后/近似（新对象可见性
	// 延迟、统计口径不同、mtime 按请求时间生成）。#1374 为缺失加了双轮佐证，但陈旧路径仍是
	// **单轮**判定 ⇒ 一次瞬时错报大小就删掉有效缓存，用户下次读要整份回源。
	// 分开计数而非共用一个计数器：两种错报独立发生（远端可见但大小暂错 vs 完全查不到），
	// 合并计数会让交替出现的两类抖动**互相抵消**（各自清零对方），反而更难收敛。
	// 语义与 MissingRounds 对称：任一轮核对一致（或该轮未命中本判据）即清零。
	StaleRounds int `json:",omitempty"`
	Rebuilt     bool
	// RemoteExisted 记录「写穿失败转 local_only 时，远端是否已存在该对象」。
	//
	// 为什么需要它（不得用「本进程是否写过」代替）：写穿失败后本地留下的副本无法自证
	// 「远端曾有过这个对象」。若远端当时就有（他人已写入 v1，本次 v2 失败）而事后被用户
	// 带外删除，重启补传会把它**复活**。判定只在补传的「远端 ErrNotExist」分支使用：
	// 仅当 RemoteExisted=false 且 !Rebuilt 才允许上传（真正的首次写入失败重试）。
	// 语义保守：写穿收口时远端 Stat 返回**任何非「明确不存在」**的回应（含错误）都记 true
	// ——「无法证明不存在」一律按「可能已存在」处理，宁可不补传也不复活。
	RemoteExisted bool `json:",omitempty"`
	// LegacyPath 表示该条目的物理文件仍留在**旧布局**路径（不含卷名段），迁移时
	// rename 失败（磁盘错误/权限等）而**特意保留**的唯一本地副本（仅 local_only）。
	//
	// 读路径/补传对该类条目**先试新路径、再试旧路径**（见 Pool.entryLocalNames）；
	// 迁移成功后清回 false。clean/unverified 的迁移失败直接丢弃记录（可重建），不会置位。
	LegacyPath bool `json:",omitempty"`
}

// LocalName 返回条目在本地存储中的相对物理名（布局 v1：卷名段在前）。
//
// 完整条目（Part == nil）返回 `<Volume>/<Path>`；部分条目返回
// ".sproxy-parts/<Volume>/<Path>.W<Window>.<Off>-<End>"（End 为开区间），落在保留
// 命名空间内，与完整条目物理名永不重叠，且同池不同卷的同路径条目互不覆盖。
func (r EntryRef) LocalName() string {
	if r.Part == nil {
		return r.Volume + "/" + r.Path
	}
	return partsNamespace + "/" + r.Volume + "/" + r.Path +
		".W" + strconv.Itoa(r.Part.Window) +
		"." + strconv.FormatInt(r.Part.Off, 10) +
		"-" + strconv.FormatInt(r.Part.End, 10)
}

// legacyLocalName 返回条目在**旧布局**（物理名不含卷名段）下的相对物理名。
//
// 仅供一次性迁移与 `Entry.LegacyPath` 的双路径兜底使用；新写入一律走 LocalName。
// 完整条目为 `<Path>`；部分条目为 ".sproxy-parts/<Path>.W<Window>.<Off>-<End>"。
func (r EntryRef) legacyLocalName() string {
	if r.Part == nil {
		return r.Path
	}
	return partsNamespace + "/" + r.Path +
		".W" + strconv.Itoa(r.Part.Window) +
		"." + strconv.FormatInt(r.Part.Off, 10) +
		"-" + strconv.FormatInt(r.Part.End, 10)
}

// entryLocalNames 返回条目在盘上可能存在的物理名，**新布局在前**。
//
// 常态只有新布局名；`LegacyPath=true` 的条目（旧布局迁移时 rename 失败而特意保留的
// local_only 唯一副本）追加旧布局名，读路径/补传按序尝试（双路径兜底）。新名与旧名在
// 正常情况下不同（旧布局无卷名段），仅当 Volume 为空时相同——此时仍去重。
func entryLocalNames(e Entry) []string {
	ref := e.Ref()
	newName := ref.LocalName()
	if !e.LegacyPath {
		return []string{newName}
	}
	legacy := ref.legacyLocalName()
	if legacy == newName {
		return []string{newName}
	}
	return []string{newName, legacy}
}

// Validate 校验条目身份可安全落盘：Owner/Volume/Path 的每个路径段都必须是安全段名，
// Path 非空且不以 "/" 开头。
//
// 段名判据沿用 pkg/storage.ValidSegmentName（全仓段名校验单一权威）：拒绝空串、"."/".."、
// 含路径分隔符、Windows 非法字符与控制字符、".__" 魔法前缀、Windows 保留设备名
// （CON/NUL/PRN/AUX/COM1-9/LPT1-9，含 CON.txt 形式）、尾随点/空格、长度 > 255。
//
// **Owner/Volume 段额外拒绝缓存保留前缀**（`.sproxy-`，大小写不敏感）：物理名以 Volume 为
// 首段（`.sproxy-parts/<Volume>/...`、`.sproxy-staging/<Volume>/...`），若 Volume 为
// `.sproxy-parts` 就会别名到内部命名空间（缓存投毒/串卷）；Owner 虽不入物理名首段，但
// 与 Volume 同属身份键，同口径拒绝以维持一致性。
//
// 校验通过只是**必要条件**（如大小写不敏感冲突需在落盘前另用
// ConflictsCaseInsensitive 检测）；不通过的条目不得写入缓存，调用方可 fail-open 直连远端。
func (r EntryRef) Validate() error {
	if err := validateNameSegments(r); err != nil {
		return err
	}
	if err := validatePathSegments(r.Path); err != nil {
		return err
	}
	return r.Part.validate()
}

// validateNameSegments 校验身份键中的 Owner/Volume 单段名（安全段名 + 拒绝保留前缀）。
func validateNameSegments(r EntryRef) error {
	if !storage.ValidSegmentName(r.Owner) {
		return fmt.Errorf("cache: 非法 owner %q", r.Owner)
	}
	if hasReservedPrefix(r.Owner) {
		return fmt.Errorf("cache: owner %q 命中缓存保留前缀 %q", r.Owner, reservedNamePrefix)
	}
	if !storage.ValidSegmentName(r.Volume) {
		return fmt.Errorf("cache: 非法 volume %q", r.Volume)
	}
	if hasReservedPrefix(r.Volume) {
		return fmt.Errorf("cache: volume %q 命中缓存保留前缀 %q（物理名以卷名为首段）",
			r.Volume, reservedNamePrefix)
	}
	return nil
}

// validatePathSegments 校验 Path 非空、不以 "/" 开头且每段是安全段名（拒绝保留前缀）。
func validatePathSegments(path string) error {
	if path == "" {
		return fmt.Errorf("cache: path 为空")
	}
	if strings.HasPrefix(path, "/") {
		return fmt.Errorf("cache: path %q 不得以 / 开头", path)
	}
	for seg := range strings.SplitSeq(path, "/") {
		if !storage.ValidSegmentName(seg) {
			return fmt.Errorf("cache: 非法路径段 %q（path=%q）", seg, path)
		}
		// 保留命名空间（.sproxy-parts/、.sproxy-staging/ 等）：大小写不敏感地拒绝，
		// 否则 Windows/macOS 上 `.SPROXY-PARTS` 会别名到内部目录（缓存投毒）。
		if hasReservedPrefix(seg) {
			return fmt.Errorf("cache: 路径段 %q 命中缓存保留前缀 %q（path=%q）",
				seg, reservedNamePrefix, path)
		}
	}
	return nil
}

// validate 校验部分条目位点（nil 视为合法）。
// WindowIndex 返回窗口序号（nil/窗口条目以外 ⇒ nil，调用方按「非窗口条目」处理）。
func (p *Part) WindowIndex() *int {
	if p == nil {
		return nil
	}
	w := p.Window
	return &w
}

// StartOffset 返回窗口起点（blob 内偏移；nil ⇒ nil）。
func (p *Part) StartOffset() *int64 {
	if p == nil {
		return nil
	}
	off := p.Off
	return &off
}

// StopOffset 返回窗口终点（blob 内偏移；nil ⇒ nil）。
func (p *Part) StopOffset() *int64 {
	if p == nil {
		return nil
	}
	end := p.End
	return &end
}

func (p *Part) validate() error {
	if p == nil {
		return nil
	}
	if p.Window < 0 {
		return fmt.Errorf("cache: 非法窗口号 %d", p.Window)
	}
	if p.Off < 0 || p.End <= p.Off {
		return fmt.Errorf("cache: 非法位点 [%d,%d)（须 0<=Off<End）", p.Off, p.End)
	}
	return nil
}

// hasReservedPrefix 报告段名是否以缓存保留前缀开头（大小写不敏感：Windows/macOS 会把
// `.SPROXY-PARTS` 与 `.sproxy-parts` 视作同一目录项）。
func hasReservedPrefix(seg string) bool {
	return len(seg) >= len(reservedNamePrefix) &&
		strings.EqualFold(seg[:len(reservedNamePrefix)], reservedNamePrefix)
}

// ConflictsCaseInsensitive 在 names 中查找首个「仅在大小写上不同」的重名，返回导致冲突的
// 那个名字与 true；无冲突返回 ("", false)。
//
// 这是落盘前的**内存预检辅助，不是唯一防线**：归一键只做 Unicode 简单小写（strings.ToLower），
// 不覆盖文件系统的完整 case folding 与 NFD/NFC 归一化。最终判定必须以真实文件系统的
// os.Lstat 探测为准（由 Pool.BeginWrite 在写盘前执行）；本函数用于尽早把明显冲突的批次
// 降级为 nocache（fail-open），避免先写后覆盖。完全相同的一对名字同样视为冲突。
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

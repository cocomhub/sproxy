// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sync

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// batchverify.go —— **批量延迟校验**（2026-11-04，用户设计）。
//
// 背景：某些远端（百度网盘）对**新建目录树**存在强一致性延迟——`ls`（ListDir）立即可见，
// 但 `meta`（Stat）延迟 5–10 分钟。若每次写入后立即 Stat 复核，新目录场景必然反复超时重传
// （实测 90s×3 后失败，整体 9m38s 后 500）。
//
// 用户设计（2026-11-04）：
//   - **目录**：`ls` 存在即可（不等 Stat）；
//   - **文件**：Stat 与 md5 **必须一致**才算成功（不放宽）；
//   - **时机**：批量上传完成后**统一校验**（此时索引已建立，几乎全命中）；
//   - **不一致**：自动重传（本地副本仍在）而非直接失败；重传耗尽后失败，但**源文件保留 ⇒
//     重跑即可恢复**。
//
// 本文件只定义**跨后端中性**的能力接口与 ctx 标记（后端按自身协议实现；未实现 ⇒ 调用方回落
// 逐次校验，行为零变化）。

// BlockMD5Size 是 `VerifyItem.BlockMD5s` 的**分块大小**（4 MiB）。
//
// 取值来源：百度网盘分片上传的固定分块大小（`baidupcs.uploadBlockSize`；实测远端 `block_list`
// 与之同构且上传后 **T+0 可用**，见 docs/external-dependencies.md §7.8.5）。生产方（如 secretdata
// 写路径）按本常量切分 `BlockMD5s`，消费方（后端 `VerifyMany`）与远端 `block_list` 对账
// （`reconcileBlockList`）⇒ 两侧同源。baidupcs 侧有编译期断言锁定与上传分块大小一致。
const BlockMD5Size = 4 << 20

// VerifyItem 是一项待校验的对象（键 = 后端存储层 key）。
type VerifyItem struct {
	// Key 是对象键（相对卷根，正斜杠）。
	Key string
	// MD5 是期望的整内容 md5（hex；空 = 只能校验存在性/大小）。
	MD5 string
	// Size 是期望的字节数（<=0 = 不校验大小）。
	Size int64
	// CRC32 是内容的 CRC32 IEEE（无符号十进制字符串；秒传类后端的刷新参数，可空）。
	CRC32 string
	// BlockMD5s 是按 BlockMD5Size 切分的**本地逐块内容 md5**（hex 顺序列表；可空）。
	//
	// 为什么需要（2026-11-17）：远端 `md5` 字段对 **≥ BlockMD5Size（4 MiB）的分片上传**不可靠
	// （是分片组合值或标注「可能不正确」）⇒ **大对象不得以 md5 相等作为通过判据**；应以远端
	// `block_list`（按 4 MiB 的逐块 md5，T+0 可用）与本列表逐块对账。小对象（< BlockMD5Size）
	// 仍用 md5/size。生产方须与实际用于上传的分块大小一致（见 BlockMD5Size 注释）。
	BlockMD5s []string
}

// VerifyState 是单项校验结果。
type VerifyState string

// ErrStillInvisible 是「重校验时对象仍不可见」的哨兵（不是真不一致）。
//
// ★ 语义（用户裁定 2026-12-01）：百度新目录树对**已写入对象**的元数据/列举可见性可能长期滞后
// （实测：`BaiduPCS-Go ls -l <容器>` 报 31066，但同一文件经 sproxy 完整下载成功且
// SHA-256 与 meta.checksum 完全一致、分块成功率 100%）。
// ⇒ 「不可见」**不代表内容丢失**，重传/等待即可收敛 ⇒ **不得计入失败次数**
// （否则会被"远端迟迟不可见"耗尽重试额度，转 needs_human 后永远没人处理）。
//
// 调用方（issues.Manager）据此**只做退避重排、不累加 attempts**；真 Mismatch 仍照常计失败。
var ErrStillInvisible = errors.New("sync: 对象仍不可见（元数据延迟，非内容丢失）")

const (
	// VerifyOK 表示对象存在且（在可判定时）内容摘要一致。
	VerifyOK VerifyState = "ok"
	// VerifyMismatch 表示对象可见但摘要/大小不一致（内容可能损坏/被覆盖）⇒ 应重传。
	VerifyMismatch VerifyState = "mismatch"
	// VerifyInvisible 表示对象在等待窗口内不可见 ⇒ 应重试或入待恢复清单。
	VerifyInvisible VerifyState = "invisible"
)

// VerifyResult 是单项校验结果明细（便于日志/重传定位）。
type VerifyResult struct {
	Item  VerifyItem
	State VerifyState
	// RemoteETag 是远端摘要（空 = 远端未提供，如新目录一致性延迟窗口）。
	RemoteETag string
	// RemoteSize 是远端大小（<=0 = 未知）。
	RemoteSize int64
	// Reason 是人类可读原因（日志用）。
	Reason string
	// Refreshed 表示后端已用「秒传刷新」自愈（零传输刷新远端 md5）并复验通过。
	// 使用方无需理解刷新细节：看到 State==OK 即可。
	Refreshed bool
	// MD5Converged 表示本次校验同时确认了「远端 md5 已权威且与期望一致」。
	// 大对象（≥4MiB 分片）远端 md5 字段不可靠：block_list 一致但 md5 未权威时为 false
	// （内容 OK 但需后台收敛；上传记录据此统计首传收敛/待收敛）。
	MD5Converged bool
}

// BatchVerifier 是**可选**能力：批量延迟校验。
//
// 语义契约：
//   - 对每个 item 返回恰好一条结果（顺序与输入一致）；
//   - 允许后端内部并发（实现方自行限流）；
//   - **不得**因为单项不可见而返回整体错误（逐项表达）；
//   - **允许后端自愈**：发现摘要不一致时，后端**应当**先尝试「秒传刷新」（零传输刷新远端
//     md5，见 docs/external-dependencies.md §7.6）并复验；自愈成功则返回 State=OK +
//     Refreshed=true。这样**使用方无需理解/编排刷新逻辑**（避免每个消费方各写一遍）。
//   - 不得因单项不可见而返回整体错误（逐项表达）。
type BatchVerifier interface {
	VerifyMany(ctx context.Context, items []VerifyItem) []VerifyResult
}

// AssertBatchVerifier 查询后端是否支持批量校验（未实现 ⇒ ok=false，调用方回落逐次校验）。
func AssertBatchVerifier(fs FS) (BatchVerifier, bool) {
	v, ok := fs.(BatchVerifier)
	return v, ok
}

// RapidRefresher 是**可选**能力：用「秒传（rapidupload）」**零传输刷新**远端 meta。
//
// 场景（实测 2026-11-04，详 docs/external-dependencies.md）：百度网盘分片上传后记录的
// md5 **可能不可靠**，而内容其实已在盘 ⇒ 用内容 md5/size/crc32 调 rapidupload 命中后，
// 远端 md5 会被刷新为权威整文件 md5。**这是修复「ETag 不一致」的首选手段**——
// 比整块/整文件重传快几个数量级（零传输）。
//
// 契约：命中返回 (true, nil)；未命中返回 (false, nil)（调用方回落重传）；错误仅表示调用失败。
type RapidRefresher interface {
	RapidRefresh(ctx context.Context, item VerifyItem) (bool, error)
}

// AssertRapidRefresher 查询后端是否支持秒传刷新（未实现 ⇒ ok=false，调用方回落重传）。
func AssertRapidRefresher(fs FS) (RapidRefresher, bool) {
	v, ok := fs.(RapidRefresher)
	return v, ok
}

// AllVerified 判定**批量校验结果是否全部通过**（用户裁定 2026-11-12）。
//
// 为什么必须有它：`VerifyMany` 只逐条表达结果、**不做聚合判定**。若调用方忘了判断，就会出现
// 「批量里有一条不一致却整体返回成功」⇒ 使用方拿到"成功"却带着不一致的 md5 —— 这是**绝不允许**
// 的形态（用户原话：「必须由使用方检查所有一致才返回成功，绝不能出现不一致的 md5」）。
// 统一用本函数判定，把"全绿才算成功"变成**显式、无法遗忘**的一步：
//   - `len(results) != want`（后端漏返回）⇒ 失败（视为未校验，不得放过）；
//   - **白名单判定**：只认 `VerifyOK`，其余（Mismatch/Invisible/未知新态）一律失败；
//   - 全部 OK ⇒ 返回 nil。
//
// 失败时错误信息带**具体项的 key 与状态/原因**，便于定位与重传。
func AllVerified(results []VerifyResult, want int) error {
	if len(results) != want {
		return fmt.Errorf("批量校验结果条数不匹配: got %d, want %d（后端漏返回 ⇒ 视为未校验）", len(results), want)
	}
	bad := make([]string, 0, len(results))
	for _, r := range results {
		if r.State == VerifyOK {
			continue
		}
		if r.Reason != "" {
			bad = append(bad, fmt.Sprintf("%s(state=%s: %s)", r.Item.Key, r.State, r.Reason))
		} else {
			bad = append(bad, fmt.Sprintf("%s(state=%s)", r.Item.Key, r.State))
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("批量校验未全部通过（%d/%d 项未通过）: %s", len(bad), want, strings.Join(bad, "; "))
	}
	return nil
}

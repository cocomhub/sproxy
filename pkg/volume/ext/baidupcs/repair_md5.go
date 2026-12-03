// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// repair_md5.go 实现「存量 blob 远端 md5 不可靠」的批量修复（用户要求 2026-12-01）。
//
// 背景：百度对**分片上传**（>4 MiB）的对象会把 md5 标注为「(可能不正确)」——这是 PCS API 的
// 已知缺陷（社区佐证：BaiduPCS #15、bypy 文档）。修复手段 = **同名覆盖重传一次**（第二次通常
// 命中秒传，0B）⇒ 百度用整文件 md5 重建元数据 ⇒ 标注消失。
//
// 为什么由后端自己做（而不是外部脚本）：
//   - blob 名 = 内容哈希 ⇒ **同名覆盖零副作用**；
//   - 复用既有 `PutFromStagedPath`（内含「上传 → Stat 复核 → 秒传自愈 → 有界重传」）；
//   - 失败可登记到既有 issues 闭环（`blob_md5_unconverged`），不新造状态机；
//   - 不依赖外部 BaiduPCS-Go 二进制（生产环境未必安装）。
package baidupcs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"sync"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
)

// RepairMD5Options 是存量 md5 修复的选项（零值即安全默认）。
type RepairMD5Options struct {
	// Prefix 是扫描前缀（卷内相对 key，如 "s/pEvN4..."）。空串 = 从卷根扫（谨慎：可能很大）。
	Prefix string
	// Concurrency 是并发修复数（默认 2：百度侧对高频写敏感，且每条约需读回+重传）。
	Concurrency int
	// DryRun 为 true 时只统计「需修复」的条目，不实际重传。
	DryRun bool
	// Limit >0 时最多处理该条数（分批执行的入口）。
	Limit int
	// Progress 可选进度回调（每处理完一条调用调用一次；并发安全由调用方负责）。
	Progress func(RepairMD5Progress)
	// OnlyKeys 非空时**只处理这些 key**（卷内相对路径），跳过枚举。
	//
	// 用途：issues 执行器按事项的 `Path`（= 卷内 rel）逐个修复存量 blob ——
	// 存量对象**没有本地副本**（`RetryBlobMD5Reconcile` 需要副本，故不适用），
	// 而本路径自带「读回密文 → 同名覆盖 → 复验」，无需副本。
	OnlyKeys []string
}

// RepairMD5Progress 是单条处理进度（供 CLI/HTTP 面渲染）。
type RepairMD5Progress struct {
	Key      string // 卷内相对 key
	Size     int64  // 对象字节数
	Repaired bool   // 本次是否修复成功（md5 已权威）
	Reason   string // Repaired=false 时的原因
}

// RepairMD5Report 是整批修复的结果汇总。
type RepairMD5Report struct {
	Scanned  int   // 枚举到的对象数
	Bad      int   // 远端 md5 不可靠的对象数（需修复）
	Repaired int   // 修复成功数
	Failed   int   // 修复失败数（仍然不可靠）
	Skipped  int   // 跳过数（DryRun / 达 Limit）
	Bytes    int64 // 已修复对象的总字节数
	Errors   []string
}

// RepairUnreliableMD5 扫描 prefix 下**所有**远端 md5 不可靠的对象，并逐个同名覆盖重传修复。
//
// 判据与写入路径**同源**：`ObjectMeta.MD5Unreliable`（由 binary `meta`/`ls -l` 输出中的
// 「(可能不正确)」注记派生）。
//
// 每条修复流程：
//  1. `Download` 把密文读回本地临时文件（完整性由 adapter 保证；失败即跳过该条）；
//  2. `PutFromStagedPath` **同名覆盖**上传（内部含 Stat 复核 + 秒传自愈 + 有界重传）；
//  3. `Stat` 复验：`MD5Unreliable` 仍为 true ⇒ 用 RetryBlobMD5Reconcile 的同款「再传一次」
//     策略（复用 `retryUploadTimes` 常量，不新造数字）；
//  4. 仍不可靠 ⇒ 计入 Failed 并记 Error 摘要（**不中断整批**）；
//  5. 无论成败都清理临时文件。
//
// 幂等：重复执行安全（已修复的对象不再出现在 Bad 集合里）。
func (s *Storage) RepairUnreliableMD5(ctx context.Context, opts RepairMD5Options) (RepairMD5Report, error) {
	if opts.Concurrency <= 0 {
		opts.Concurrency = 2
	}
	var rep RepairMD5Report

	if len(opts.OnlyKeys) > 0 {
		return s.repairOnlyKeys(ctx, opts)
	}

	objs, err := s.listAllForRepair(ctx, opts.Prefix)
	if err != nil {
		return rep, fmt.Errorf("枚举 %q: %w", opts.Prefix, err)
	}
	rep.Scanned = len(objs)

	bad := filterUnreliable(objs)
	rep.Bad = len(bad)
	if opts.DryRun {
		rep.Skipped = len(bad)
		return rep, nil
	}
	if opts.Limit > 0 && len(bad) > opts.Limit {
		rep.Skipped = len(bad) - opts.Limit
		bad = bad[:opts.Limit]
	}

	s.repairAll(ctx, bad, opts, &rep)
	return rep, nil
}

// repairOnlyKeys 只修复 opts.OnlyKeys 指定的对象（不枚举；供 issues 执行器按 rel 调用）。
func (s *Storage) repairOnlyKeys(ctx context.Context, opts RepairMD5Options) (RepairMD5Report, error) {
	var rep RepairMD5Report
	rep.Scanned = len(opts.OnlyKeys)
	rep.Bad = len(opts.OnlyKeys)
	for _, k := range opts.OnlyKeys {
		if err := ctx.Err(); err != nil {
			return rep, err
		}
		ok, rerr := s.repairOneUnreliableMD5(ctx, k)
		mergeRepairOne(&rep, ObjectMeta{Key: k}, ok, rerr)
		if opts.Progress != nil {
			opts.Progress(RepairMD5Progress{Key: k, Repaired: ok, Reason: errString(rerr)})
		}
	}
	return rep, nil
}

// ScanUnreliableMD5 扫描 prefix 下**远端 md5 不可靠**的对象 key（只扫描不修）。
//
// 与 `RepairUnreliableMD5(DryRun)` 的区别：只返回 key 列表（供装配层登记为事项），
// 不做任何修复动作。
func (s *Storage) ScanUnreliableMD5(ctx context.Context, prefix string) ([]string, error) {
	objs, err := s.listAllForRepair(ctx, prefix)
	if err != nil {
		return nil, err
	}
	bad := filterUnreliable(objs)
	out := make([]string, 0, len(bad))
	for _, o := range bad {
		out = append(out, o.Key)
	}
	return out, nil
}

// RepairOne 修复**单个**对象（供 issues 执行器调用）：读回密文 → 同名覆盖 → 复验。
//
// 与 `RetryBlobMD5Reconcile` 的区别：后者需要**本地副本**（上传时保留的），
// 而存量对象没有副本 ⇒ 本方法自带「读回」，不依赖副本。
func (s *Storage) RepairOne(ctx context.Context, key string) error {
	ok, err := s.repairOneUnreliableMD5(ctx, key)
	if ok {
		return nil
	}
	if err != nil {
		return err
	}
	return fmt.Errorf("修复后远端 md5 仍不可靠")
}

// filterUnreliable 只保留「远端 md5 不可靠」的 **sproxy blob** 条目。
//
// 三条过滤（缺一不可）：
//  1. 非目录；
//  2. `MD5Unreliable`（百度标了「(可能不正确)」）；
//  3. **名字必须是 sproxy 的 blob 形态**（`isSproxyBlobName`）。
//
// 第 3 条不是洁癖，是安全边界（2026-12-03 WSL 真实 baidu 卷实测遗漏）：
// 用户网盘上有大量**人类命名**的普通文件，百度对它们同样标 `(可能不正确)`。若不按名字过滤，
// 这些文件会被登记成 `blob_md5_unconverged`，而执行器 `RepairOne` 会
// **读回整个文件 → 同名覆盖重传** —— 实测该卷上有 1.82GB / 456MB / 4.57GB 三个这样的文件
// ⇒ 一次「修复」= 6.8GB 下载 + 6.8GB 上传，并且**改写用户数据**（sproxy 本不该碰）。
func filterUnreliable(objs []ObjectMeta) []ObjectMeta {
	out := make([]ObjectMeta, 0, len(objs))
	for _, o := range objs {
		if o.IsDir || !o.MD5Unreliable || !isSproxyBlobName(path.Base(o.Key)) {
			continue
		}
		out = append(out, o)
	}
	return out
}

// isSproxyBlobName 报告 name（**basename**，不含目录）是否是 sproxy 写入的 blob 文件名。
//
// 注意入参必须是 basename：`ObjectMeta.Key` 是**完整远端路径**（`ListWithMD5` 用
// `path.Join(remotePath, name)` 拼），直接对 Key 判形态会因含 `/` 恒不匹配。
//
// 判据与 `shardseal.SplitRandSegments` 同源（**单一事实源**：只看长度映射，不复制字符集常量）：
// blob 名 = 27 字符 core + 8–16 字符随机段 ⇒ 长度 35–43，且全为 base64url 字符
// （`[A-Za-z0-9_-]`，无填充）。
//
// 为什么还要查字符集：仅长度判据会把「48 位 hex 备份文件名」之类的用户文件也算进来，
// 虽然概率低，但一旦命中就是"改写用户数据"。字符集判据把误判面压到可忽略。
func isSproxyBlobName(name string) bool {
	// 1) 长度必须在 blob 合法区间（SplitRandSegments 对该区间之外的输入返回错误）。
	if _, err := shardseal.SplitRandSegments(name); err != nil {
		return false
	}
	// 2) 字符集必须落在 base64url（无填充）。
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-', c == '_':
		default:
			return false
		}
	}
	return true
}

// repairAll 并发执行修复并汇总到 rep（拆出以控 gocognit）。
func (s *Storage) repairAll(ctx context.Context, bad []ObjectMeta, opts RepairMD5Options, rep *RepairMD5Report) {
	var mu sync.Mutex
	sem := make(chan struct{}, opts.Concurrency)
	var wg sync.WaitGroup
	for _, o := range bad {
		wg.Add(1)
		sem <- struct{}{}
		go func(o ObjectMeta) {
			defer wg.Done()
			defer func() { <-sem }()
			ok, rerr := s.repairOneUnreliableMD5(ctx, o.Key)
			mu.Lock()
			defer mu.Unlock()
			mergeRepairOne(rep, o, ok, rerr)
			if opts.Progress != nil {
				opts.Progress(RepairMD5Progress{
					Key: o.Key, Size: o.Size, Repaired: ok, Reason: errString(rerr),
				})
			}
		}(o)
	}
	wg.Wait()
}

// mergeRepairOne 把单条的修复结果计入汇总。
func mergeRepairOne(rep *RepairMD5Report, o ObjectMeta, ok bool, rerr error) {
	if ok {
		rep.Repaired++
		rep.Bytes += o.Size
		return
	}
	rep.Failed++
	if rerr != nil {
		rep.Errors = append(rep.Errors, fmt.Sprintf("%s: %v", o.Key, rerr))
		return
	}
	rep.Errors = append(rep.Errors, o.Key)
}

// listAllForRepair 递归枚举 prefix 下的所有对象（目录展开）。
//
// 用 `List` + 逐层下钻：List 不递归，而 blob 分布在容器树的深层目录里。
func (s *Storage) listAllForRepair(ctx context.Context, prefix string) ([]ObjectMeta, error) {
	var out []ObjectMeta
	queue := []string{prefix}
	for len(queue) > 0 {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		cur := queue[0]
		queue = queue[1:]
		// ★ 用 ListWithMD5（`ls -l` 一次拿全 md5+可靠性）：若走 List（exactSizes）
		// 每个文件要一次 `meta`（每批 50）⇒ 3 万 blob 需 600+ 次 CLI 调用、20+ 分钟；
		// ListWithMD5 每目录一次调用 ⇒ 同范围约 2 分钟（实测）。
		entries, err := s.ListWithMD5(ctx, cur)
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				continue
			}
			return out, err
		}
		for _, e := range entries {
			if e.IsDir {
				queue = append(queue, e.Key)
				continue
			}
			out = append(out, e)
		}
	}
	return out, nil
}

// repairOneUnreliableMD5 修复单个对象的 md5（读回 → 覆盖重传 → 复验，最多 retryUploadTimes 次）。
//
// 返回 (true, nil) 表示 md5 已权威；(false, err) 表示仍未修复（err 供上层汇总）。
func (s *Storage) repairOneUnreliableMD5(ctx context.Context, key string) (bool, error) {
	tmp, err := os.CreateTemp(s.temp, "md5repair-*")
	if err != nil {
		return false, fmt.Errorf("建临时文件: %w", err)
	}
	tmpPath := tmp.Name()
	_ = tmp.Close()
	defer os.Remove(tmpPath)

	remote, err := s.remotePath(key)
	if err != nil {
		return false, err
	}
	if derr := s.adapter.Download(ctx, remote, tmpPath); derr != nil {
		return false, fmt.Errorf("读回: %w", mapPCSError(derr))
	}
	fi, serr := os.Stat(tmpPath)
	if serr != nil {
		return false, fmt.Errorf("读回后 stat: %w", serr)
	}
	if fi.Size() <= 0 {
		return false, fmt.Errorf("读回得到空文件")
	}

	var lastErr error
	for i := range retryUploadTimes {
		// 同名覆盖写：PutFromStagedPath 内部已含「上传 → Stat 复核 → 秒传自愈 → 有界重传」。
		if _, perr := s.PutFromStagedPath(ctx, key, tmpPath, fi.Size(), nil); perr != nil {
			lastErr = fmt.Errorf("第 %d/%d 次覆盖重传: %w", i+1, retryUploadTimes, perr)
			continue
		}
		meta, merr := s.Stat(ctx, key)
		if merr != nil {
			lastErr = fmt.Errorf("重传后 Stat: %w", merr)
			continue
		}
		if meta != nil && !meta.MD5Unreliable {
			s.log.Info("存量 blob md5 已修复", "key", key, "size", fi.Size(), "attempt", i+1)
			return true, nil
		}
		lastErr = fmt.Errorf("第 %d/%d 次后远端 md5 仍不可靠", i+1, retryUploadTimes)
	}
	s.log.Warn("存量 blob md5 修复未收敛（保留原对象，可再次执行）", "key", key, "error", lastErr)
	return false, lastErr
}

// errString 把 error 转成可读字符串（nil ⇒ 空串）。
func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

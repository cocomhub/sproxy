// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sync

// writeverify.go 提供**通用「写后读回校验」**（2026-12-03）。
//
// 背景：此前所有「写后校验」都只**读源算哈希**（`pkg/files` 的 `feedChecksumRewindable`）——
// 它只能证明「源读进来时没损坏」，**不能证明目标卷落盘的内容正确**：
//
//	hasher := sha256.New()
//	passSrc, _ := feedChecksumRewindable(src, hasher)  // 读【源】
//	sink.WriteFile(ctx, rel, limitedSrc, ...)          // 写目标
//	serverChecksum := hex.EncodeToString(hasher.Sum(nil))
//	if serverChecksum != expected { 400 }              // 源 vs 声明，与目标无关
//
// 后果：跨卷 Move 在**目标未校验**时就删源 ⇒ 复制到坏目标再删源 = **静默丢数据**。
//
// 判据优先级（第一个可用者生效，成本从低到高）：
//  1. `BatchVerifier`（baidupcs 用 md5/block_list、secretdata 用逐块 SHA-256）——零/低传输；
//  2. `meta.Provider`（sidecar 分块摘要）——一次全量读回，逐块定位损坏；
//  3. 都没有 ⇒ `VerifyStrict` 读回算整文件 sha256；`VerifyIfCheap` 跳过并返回 `ErrNotVerified`。

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"

	"github.com/cocomhub/sproxy/pkg/files/meta"
)

// ErrWriteVerifyMismatch 是「目标内容与期望不符」的哨兵（写入损坏/截断/并发覆盖）。
var ErrWriteVerifyMismatch = errors.New("sync: 写后校验不一致（目标内容与期望不符）")

// ErrNotVerified 表示「无低成本校验能力、且未要求严格校验」⇒ **未校验**（可观测，非成功）。
//
// 调用方（写路径）据此记录 `write_verify: unverified` 标记 + 日志 Warn；
// 需要强保证的场景显式使用 `VerifyStrict`。
var ErrNotVerified = errors.New("sync: 目标卷无低成本校验能力（未校验）")

// WriteVerifyMode 决定「无低成本能力」时的行为。
type WriteVerifyMode string

const (
	// VerifyIfCheap 只在有 BatchVerifier / meta.Provider 时校验（**默认**，零成本回归）。
	VerifyIfCheap WriteVerifyMode = "if_cheap"
	// VerifyStrict 无条件校验：无能力时**读回算整文件 sha256**（保证强，代价是整文件传输）。
	VerifyStrict WriteVerifyMode = "strict"
	// VerifyOff 不校验（调用方显式关闭，等同于既有 `skip_verify`）。
	VerifyOff WriteVerifyMode = "off"
)

// VerifyWant 是写后校验的期望（零值 = 仅校验存在性/可读）。
type VerifyWant struct {
	// SHA256 是期望的**明文整文件** SHA-256（hex；空 = 不比对内容）。
	SHA256 string
	// MD5 是期望的**整对象 md5**（hex；空 = 该判据不可用）。
	//
	// 为什么必须单独传：baidupcs 的权威判据是「远端 ETag(**md5**) == 期望 md5」
	// （`verifySmallObject`）；只给 Size 会退化成**只比大小** ⇒ 同大小内容错被放过。
	// 写明「这里要的是 md5 而非 sha256」：跨算法比较必然 mismatch（历史缺陷 #1513）。
	MD5 string
	// BlockMD5s 是按 `BlockMD5Size`（4 MiB）切分的**逐块 md5**（大对象走远端 block_list 对账）。
	// 大对象（≥4 MiB）的远端整文件 md5 不可靠（百度分片上传语义），必须以 block_list 为准。
	BlockMD5s []string
	// Size 是期望大小（<=0 = 不校验）。
	Size int64
	// Mode 决定无低成本能力时的行为（空 = VerifyIfCheap）。
	Mode WriteVerifyMode
	// OnJudge 可选：报告**实际使用的判据**（成功/未校验都调用；nil = 不报告）。
	//
	// 为什么需要（2026-12-03）：判据有三档（BatchVerifier / Provider / 整文件读回），
	// 成功时旧实现完全静默 ⇒ 线上无法回答「这次上传比了 md5 还是只比了大小」。
	// 历史上正是「日志说在校验、实际只比大小」的盲区，故把判据做成可观测信号。
	OnJudge func(judge string)
	// MaxCheapBytes 是「**低成本**校验」的尺寸上限（仅 VerifyIfCheap 生效；<=0 = 不限）。
	//
	// 为什么必须：`meta.Provider` 路径要**整文件读回**——secretdata 6 GiB 上传后再读一遍是
	// 纯浪费（它写路径本就逐块复验）。写内核默认给一个小上限，超限按「未校验」处理
	// （`ErrNotVerified`，非失败）。`VerifyStrict` 显式要求强校验时忽略本上限。
	MaxCheapBytes int64
}

// VerifyAfterWrite 在写入成功后校验目标内容。
//
// 语义：
//   - 返回 nil = **校验通过**；
//   - 返回 `ErrWriteVerifyMismatch` 的包装 = 内容不符（调用方必须删目标 + 报错）；
//   - 返回 `ErrNotVerified` = 无低成本能力且非 strict（调用方记「未校验」标记，不算失败）。
//
// 注意：`VerifyOff` 返回 nil（调用方显式关闭）。
func VerifyAfterWrite(ctx context.Context, fs FS, rel string, want VerifyWant) error {
	mode := want.Mode
	if mode == "" {
		mode = VerifyIfCheap
	}
	if mode == VerifyOff {
		reportJudge(want, "未校验（显式关闭 VerifyOff）")
		return nil
	}
	if fs == nil {
		return fmt.Errorf("sync: 写后校验目标 FS 为 nil")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// ① 批量校验能力（零/低传输）：baidupcs 的 md5/block_list、secretdata 的逐块摘要。
	if decided, err := verifyByBatch(ctx, fs, rel, want); decided {
		return err
	}
	// ② sidecar 分块摘要（一次读回，逐块定位）。**成本护栏**：IfCheap 下超限跳过（不读回）。
	if overCheapCap(mode, want) {
		reportJudge(want, "未校验（超出低成本上限）")
		return fmt.Errorf("%w: %s 大小 %d 超过低成本校验上限 %d", ErrNotVerified, rel, want.Size, want.MaxCheapBytes)
	}
	if err := verifyByProvider(ctx, fs, rel, want); err == nil {
		reportJudge(want, "sidecar 分块摘要（meta.Provider）")
		return nil
	} else if !errors.Is(err, ErrNotVerified) {
		return err
	}
	// ③ 无低成本能力：strict 才读回整文件。
	if mode == VerifyStrict {
		reportJudge(want, "整文件读回 sha256（strict）")
		return verifyByFullRead(ctx, fs, rel, want)
	}
	reportJudge(want, "未校验（目标卷无低成本校验能力）")
	return fmt.Errorf("%w: %s", ErrNotVerified, rel)
}

// reportJudge 报告实际使用的判据（nil 回调安全）。
func reportJudge(want VerifyWant, judge string) {
	if want.OnJudge != nil {
		want.OnJudge(judge)
	}
}

// overCheapCap 判断 IfCheap 模式下是否超出低成本校验的尺寸上限（strict 忽略上限）。
func overCheapCap(mode WriteVerifyMode, want VerifyWant) bool {
	return mode == VerifyIfCheap && want.MaxCheapBytes > 0 && want.Size > want.MaxCheapBytes
}

// verifyByBatch 尝试批量校验；decided=true 表示该档给出结论（已报告判据）。
func verifyByBatch(ctx context.Context, fs FS, rel string, want VerifyWant) (decided bool, err error) {
	bv, ok := AssertBatchVerifier(fs)
	if !ok {
		return false, nil
	}
	res := bv.VerifyMany(ctx, []VerifyItem{{
		Key: rel, MD5: want.MD5, Size: want.Size, BlockMD5s: want.BlockMD5s,
	}})
	if len(res) != 1 {
		return false, nil // 结果长度不符 = 能力不可判定 ⇒ 继续走下一档
	}
	reportJudge(want, "批量校验（后端判据："+res[0].Reason+"）")
	switch res[0].State {
	case VerifyOK:
		return true, nil
	case VerifyMismatch:
		return true, fmt.Errorf("%w: %s（%s）", ErrWriteVerifyMismatch, rel, res[0].Reason)
	case VerifyInvisible:
		// 「不可见」不是内容错（远端元数据延迟），但也不能算通过。
		return true, fmt.Errorf("%w: %s 写入后不可见（%s）", ErrWriteVerifyMismatch, rel, res[0].Reason)
	}
	return false, nil
}

// verifyByProvider 用 `meta.Provider` 的分块摘要校验（逐块 SHA-256 + 尾排余量检查）。
// 无 Provider / meta 不可读 ⇒ `ErrNotVerified`（可回落）。
func verifyByProvider(ctx context.Context, fs FS, rel string, want VerifyWant) error {
	pv, ok := fs.(meta.Provider)
	if !ok {
		return ErrNotVerified
	}
	fm, err := pv.FileMeta(ctx, rel)
	if err != nil || fm == nil {
		return ErrNotVerified
	}
	if verr := meta.Validate(fm); verr != nil {
		return fmt.Errorf("%w: %s 的 meta 非法：%v", ErrWriteVerifyMismatch, rel, verr)
	}
	rc, rerr := fs.OpenRead(ctx, rel)
	if rerr != nil {
		return fmt.Errorf("%w: 读回 %s 失败：%v", ErrWriteVerifyMismatch, rel, rerr)
	}
	defer func() { _ = rc.Close() }()
	total := sha256.New()
	for i, c := range fm.Chunks {
		block := sha256.New()
		n, ierr := io.CopyN(io.MultiWriter(block, total), rc, c.Size)
		if ierr != nil || n != c.Size {
			return fmt.Errorf("%w: %s 分块 %d 短读（%d/%d）", ErrWriteVerifyMismatch, rel, i, n, c.Size)
		}
		if got := hex.EncodeToString(block.Sum(nil)); got != c.SHA256 {
			return fmt.Errorf("%w: %s 分块 %d 内容不符", ErrWriteVerifyMismatch, rel, i)
		}
	}
	// 尾排余量：目标比 meta 长 ⇒ 尾部有垃圾。
	if trailing, terr := io.Copy(io.Discard, rc); terr != nil || trailing != 0 {
		return fmt.Errorf("%w: %s 尾部有 %d 字节多余内容", ErrWriteVerifyMismatch, rel, trailing)
	}
	if want.SHA256 != "" && fm.TotalSHA256 != "" && !strEqualFold(fm.TotalSHA256, want.SHA256) {
		return fmt.Errorf("%w: %s 整文件 SHA-256 不符", ErrWriteVerifyMismatch, rel)
	}
	return nil
}

// verifyByFullRead 读回整文件算 sha256（最贵但通用；VerifyStrict 专用）。
func verifyByFullRead(ctx context.Context, fs FS, rel string, want VerifyWant) error {
	rc, rerr := fs.OpenRead(ctx, rel)
	if rerr != nil {
		return fmt.Errorf("%w: 读回 %s 失败：%v", ErrWriteVerifyMismatch, rel, rerr)
	}
	defer func() { _ = rc.Close() }()
	h := sha256.New()
	n, cerr := io.Copy(h, rc)
	if cerr != nil {
		return fmt.Errorf("%w: 读取 %s 失败：%v", ErrWriteVerifyMismatch, rel, cerr)
	}
	if want.Size > 0 && n != want.Size {
		return fmt.Errorf("%w: %s 大小不符（%d != %d）", ErrWriteVerifyMismatch, rel, n, want.Size)
	}
	if want.SHA256 != "" && !strEqualFold(hex.EncodeToString(h.Sum(nil)), want.SHA256) {
		return fmt.Errorf("%w: %s 整文件 SHA-256 不符", ErrWriteVerifyMismatch, rel)
	}
	return nil
}

// strEqualFold 是大小写不敏感的等值比较（hex 摘要比较用；避免引入 strings 开销争议）。
func strEqualFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		x, y := a[i], b[i]
		if 'A' <= x && x <= 'Z' {
			x += 'a' - 'A'
		}
		if 'A' <= y && y <= 'Z' {
			y += 'a' - 'A'
		}
		if x != y {
			return false
		}
	}
	return true
}

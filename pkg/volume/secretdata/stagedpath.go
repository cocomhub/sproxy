// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	storagepkg "github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// stagedpath.go 接入仓库既有的**本地 staging 路径复用**机制（`syncpkg.StagedPathReuse`，
// 2026-10-18）：调用方若已把上传内容暂存到本地文件，本卷**直接以该路径为源**加密，不再要求
// 调用方把内容再经 Reader 喂一遍（对不可 seek 的源，写路径会回退「整读进内存」⇒ 峰值 1× 内存 ✗）。
//
// 与 `StagingQuotaCapable` 的分工（两个关注点显式分离）：
//   - `StagingQuotaCapable`：本卷**自身**的加密分块临时目录（≈ 明文）纳入本地 staging 配额；
//   - `StagedPathReuse`：**调用方**已暂存的源文件被本卷直接复用（只读），省掉「再拷一份源」。
//     该源文件的空间已由调用方（经 gate 按 1×）预留 ⇒ 本卷**不**为它重复预留（避免双计）。
var _ syncpkg.StagedPathReuse = (*SecretdataFS)(nil)

// WriteFromStagedPath 把调用方已落盘的本地 staging 文件 stagedPath 加密写入 relPath。
//
// 生命周期契约（见 pkg/sync/stagedpath.go）：stagedPath **只读**——本实现不移动/删除/改写它，
// 清理由调用方负责（本实现返回前可能仍在读它）。size<=0 = 未知，按实际文件大小结算。
func (s *SecretdataFS) WriteFromStagedPath(ctx context.Context, relPath, stagedPath string, size, mtime int64) error {
	if stagedPath == "" {
		return fmt.Errorf("secretdata: WriteFromStagedPath 需要已暂存的本地路径")
	}
	return s.writeFileFromStagedPath(ctx, strings.TrimPrefix(relPath, "/"), stagedPath, size, mtime)
}

// writeFileFromStagedPath 以本地暂存文件为源加密写入（WriteFromStagedPath 的实现内核）。
//
// 为什么先清掉继承来的 staged ctx（C1 修复，任务 15 审查）：本卷的写路径会**嵌套调用**内层
// 并复用同一 ctx（分块/密文 blob 上传里大量使用 `syncpkg.WithStagedLocalPath` 把**密文**
// 临时文件交给内层）。若调用方这一层也带了 `WithStagedLocalPath`（明文源），内层会把它误当
// 成要上传的内容 ⇒ **密文块位置收到明文**（明文进入远端）。因此：
//   - 明文源**只经本函数参数**进入（不经 ctx 下传）；
//   - 嵌套写路径重新设置的 staged ctx 是内层自己的密文文件 ⇒ 语义正确。
func (s *SecretdataFS) writeFileFromStagedPath(ctx context.Context, relPath, stagedPath string, size, mtime int64) error {
	f, err := os.Open(stagedPath) // 只读打开（不碰调用方的文件）
	if err != nil {
		return fmt.Errorf("secretdata: 打开已暂存文件 %s 失败: %w", stagedPath, err)
	}
	defer f.Close()
	if size <= 0 {
		if fi, serr := f.Stat(); serr == nil {
			size = fi.Size()
		}
	}
	// 以可 seek 的 *os.File 为源 ⇒ 写路径走**流式加密**（内存峰值 O(单块上限)），
	// 而不是把整份内容读进内存。
	return s.writeFileOpt(syncpkg.WithoutStagedLocalPath(ctx), relPath, f, size, mtime, -1, false)
}

// deliverStaged 把**本卷产出的密文本地文件**交给内层写入 dst（写穿的唯一交付拨杆）。
//
// 为什么必须优先走能力接口（Important-1，两路审查独立确认）：内层若是 `CachedFS`，它的
// `sync.StagedPathReuse` 实现会把 staged 文件 `copyStagedInto` 回填到本地缓存条目；而它的
// `WriteFile` 只是「把 tee 交给更内层」——更内层（如 baidupcs `StorageFS.WriteFile`）见 ctx
// 带 staged 路径会**直接 PutFromStagedPath、不读 tee** ⇒ 写穿回填永不发生，且 settle 把
// 「本地不完整」判为 Abort 并强清该对象的旧条目（每次写多一次强清）。
//
// 直接调 `WriteFromStagedPath` 后，CachedFS 先把内容复制进缓存中间文件再委托更内层，
// baidupcs 与缓存层都消费同一份路径 ⇒ 回填与远端写都成立。
//
// ctx **必须剥离**继承来的 staged 路径：本层交给内层的「内容」是**密文本地产物**，只经
// 参数表达；若 ctx 仍带着调用方的明文源路径，内层会把它当成要上传的内容（明文进入密文
// 位置）。`WriteFromStagedPath` 的双方契约也正是 `stagedPath` 只读、生命周期归调用方。
//
// 内层未实现 `StagedPathReuse` ⇒ 保持既有 ctx 通道（`WriteFile` + ctx 里的本层密文暂存
// 路径）：那些内层（自定义包装/测试替身）只认 ctx，剥离会让它们二次拷贝。
// skipExistingConvergentBlob 报告「可以跳过上传」：**仅收敛档**且目标 blob 已存在且大小一致。
//
// 为什么安全（2026-12-04，回答「重传能否只传缺失分块」）：
//   - 收敛档（AlgoV2GCM）下分块密文与名字都由 (卷密钥, 明文 CID, 序号) 确定性派生 ⇒
//     **同名 ⇔ 同内容**；名字本身还编码了密文哈希的首尾段（Hash48Pair）⇒ 同名但内容不同概率可忽略；
//   - 再加**大小一致**这道廉价校验（防止极端截断/占位目录）。
//
// 因此重传同一源文件时，已存在的分块**零传输**（只传缺失的那块），修复成本从整文件降到缺块。
//
// 非收敛档（v1 随机）**一律不跳过**：随机名不会命中，且跳过语义没有「同名=同内容」的保证。
func (s *SecretdataFS) skipExistingConvergentBlob(ctx context.Context, dst string, size int64) bool {
	if s == nil || !s.convergent {
		return false
	}
	st, err := s.inner.Stat(ctx, dst)
	if err != nil || st == nil || st.IsDir {
		return false
	}
	return st.Size == size
}

func deliverStaged(ctx context.Context, inner syncpkg.FS, dst, stagedPath string, f *os.File, size, mtime int64) error {
	sp, ok := inner.(syncpkg.StagedPathReuse)
	if !ok {
		return inner.WriteFile(ctx, storagepkg.LogicalKey{}, dst, f, size, mtime)
	}
	if err := sp.WriteFromStagedPath(syncpkg.WithoutStagedLocalPath(ctx), dst, stagedPath, size, mtime); err == nil ||
		!errors.Is(err, syncpkg.ErrUnsupported) {
		return err
	}
	if _, serr := f.Seek(0, io.SeekStart); serr != nil {
		return fmt.Errorf("secretdata: 回退流式写前回绕源失败: %w", serr)
	}
	return inner.WriteFile(ctx, storagepkg.LogicalKey{}, dst, f, size, mtime)
}

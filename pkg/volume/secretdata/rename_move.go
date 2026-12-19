// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

import (
	"context" //nolint:gosec // 密文块 md5（baidupcs ETag 复核/秒传基准），非安全用途
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path"
	"strings"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
)

// **物理嵌套**（2026-10-14 用户口径）：子容器落在**父容器目录内** ⇒ 底层目录树与逻辑目录树同形
// （此前所有容器都是卷根下的随机名兄弟目录 ⇒ 存储上看不出父子关系）。卷根容器（parentContainer==""）
// 仍在卷根（顶层）——逻辑树根无父容器。**旧扁平布局不支持、无兼容**：加载侧校验卷根容器唯一
// （`validateNestedContainers`），违反即 fail-closed 拒绝挂载。
func (s *SecretdataFS) createContainerLocked(ctx context.Context, dirPath, parentContainer string, mtime int64) (string, string, string, int64, error) {
	// **确定性容器名**（2026-11-06 修复「重复容器」）：原为 RandDirName（随机）⇒ 同一逻辑目录
	// 被创建两次（中断重试/并发/缓存丢失）会得到两个容器、同时声明同一逻辑路径 ⇒ 装配期
	// dirSegs 静默覆盖 ⇒ 卷拒绝挂载。确定性派生使重复创建天然幂等（同名复用）。
	// 详见 shardseal.DirNameFor 注释。
	c, cerr := shardseal.DirNameFor(s.secret, dirNameOf(dirPath))
	if cerr != nil {
		return "", "", "", 0, cerr
	}
	if parentContainer != "" {
		c = path.Join(parentContainer, c)
	}
	// 显式建容器目录（幂等 MkdirAll）：嵌套层级下不能依赖「写文件隐式建父目录」（部分后端只建
	// 一级），且**空目录**也必须有容器目录存在。
	if merr := s.inner.MakeDir(ctx, c); merr != nil {
		return "", "", "", 0, fmt.Errorf("secretdata: 创建容器目录 %s 失败: %w", c, merr)
	}
	s.noteRecentContainerLocked(c)
	// 确定性 dir_id（2026-11-18）：同一密钥 + 同一逻辑目录 ⇒ 同一 ID（否则目录 meta 字节/名字
	// 每次不同 ⇒ 两卷产物不一致 ✗）。dir_id 只存于**加密**的目录 meta 内，HMAC 派生无泄露。
	dirID, iderr := shardseal.DirIDFor(s.secret, dirNameOf(dirPath))
	if iderr != nil {
		return "", "", "", 0, iderr
	}
	dm := dirMeta{Version: 1, Algorithm: s.opts.Algorithm, KDF: "scrypt", Type: "dir",
		Name: logicalDirName(dirPath), DirID: dirID, MTime: mtimeString(mtime)}
	dmJSON, merr := json.Marshal(dm)
	if merr != nil {
		return "", "", "", 0, merr
	}
	// 盐**确定性派生自 meta 明文 + 卷密钥**（2026-11-16，设计 §9 第 7 项）：原为 RandSalt
	// （随机）⇒ 同一容器的 meta blob 字节/名随盐变化、无法复用。同明文同卷 ⇒ 同盐。
	salt, serr := shardseal.DeriveBytes(s.secret, dirMetaSaltLabel, dmJSON, shardseal.SaltLen)
	if serr != nil {
		return "", "", "", 0, serr
	}
	key, kerr := shardseal.DeriveKey(s.secret, salt, s.algoVer)
	if kerr != nil {
		return "", "", "", 0, kerr
	}
	blob, berr := shardseal.EncryptMetaJSON(key, salt, dmJSON, s.metaPadTargetFor(dmJSON), s.convergent)
	if berr != nil {
		return "", "", "", 0, berr
	}
	// 命名：首/末段 = 同一加密 dir-meta blob 的两窗口（offset 0/16）base62，
	// 自包含可不解密验证密文完整；中段 = 目录 id（base62 9 字符）。
	// conv（v2）走确定性命名（同 blob ⇒ 同名）。
	name, nerr := dirMetaNameFor(s.convergent, blob, dirID)
	if nerr != nil {
		return "", "", "", 0, nerr
	}
	// **dir meta 必须走「暂存 + DeferVerify」**（2026-12 收敛，用户裁定接受本地暂存）：
	// 内存直传的即时 ETag 复核在新目录树上必然拿不到（远端可见性延迟 5–10 分钟）⇒ 3 次
	// 重试后 500，而 `uploadBlob` 的直传路径对 meta 无法延迟。
	if werr := s.uploadBlobStagedDeferred(ctx, dirPath, c, name, blob, s.blobMTime(mtime)); werr != nil {
		return "", "", "", 0, fmt.Errorf("secretdata: 写目录 meta %s 失败: %w", name, werr)
	}
	return c, dirID, name, int64(len(blob)), nil
}

// ensureContainerLocked 是 ensureContainer 的持锁实现（递归建祖先链；调用方持 s.mu）。
func (s *SecretdataFS) ensureContainerLocked(ctx context.Context, dirPath string, mtime int64) (string, []dirCreation, error) {
	if c, ok := s.dirSegs[dirPath]; ok {
		return c, nil, nil
	}
	var created []dirCreation
	var parentContainer string
	if dirPath != "" {
		parent := parentDirOf(dirPath)
		pc, pcreated, perr := s.ensureContainerLocked(ctx, parent, mtime)
		if perr != nil {
			return "", nil, perr
		}
		created = append(created, pcreated...)
		parentContainer = pc
	}
	c, dirID, name, blobLen, cerr := s.createContainerLocked(ctx, dirPath, parentContainer, mtime)
	if cerr != nil {
		return "", nil, cerr
	}
	s.dirPhysTotal += blobLen
	s.dirSegs[dirPath] = c
	s.dirIDs[dirPath] = dirID
	if dirPath != "" {
		s.dirs[dirPath] = struct{}{}
		s.dirParents[dirPath] = parentDirOf(dirPath)
		s.dirMTime[dirPath] = mtime
	}
	created = append(created, dirCreation{dirPath: dirPath, container: c, dmName: name})
	return c, created, nil
}

// renameDirLocked 目录移动/改名：仅重写本目录容器 meta 的 Name/ParentDirID（一个文件），
// 子树内其它目录/文件 blob 零改动（子树父引用指向本 dir_id 不变，按 dir_id 解耦）。
// 调用方须持有 s.mu 且已校验 to 不存在、目标父目录存在（fail-closed，不落半态：先写新
// 后删旧，成功才提交内存态）。
func (s *SecretdataFS) renameDirLocked(ctx context.Context, from, to string) error {
	container := s.dirSegs[from]
	if container == "" {
		return fmt.Errorf("secretdata: 目录 %q 无对应容器，无法移动", from)
	}
	toParent := parentDirOf(to)
	toName := path.Base(to)
	var toParentID string
	if toParent != "" {
		toParentID = s.dirIDs[toParent]
		if toParentID == "" {
			return fmt.Errorf("secretdata: 目标父目录 %q 不存在或无目录 ID", toParent)
		}
	} else {
		toParentID = s.dirIDs[""]
		if toParentID == "" {
			return fmt.Errorf("secretdata: 根目录容器未就绪")
		}
	}
	// **物理树镜像逻辑树**（用户口径 2026-10-14）：目录移动时把**容器目录**一并搬到新父目录的容器内
	// ——用**底层卷的 mv**（`s.inner.Rename`）做真实目录搬移，子树随之整体移动（一次 rename，内容零改动）。
	// 同父改名（仅 basename 变化）无需搬容器。
	oldContainer := container
	newContainer := oldContainer
	// **顺序：先重写目录 meta、后物理搬容器**（P1 修复，2026-10-18）。
	//
	// 为什么必须先写 meta：目录移动是**两步**，进程崩在两步之间会留下「物理位置 ≠ meta 声明位置」
	// 的中间态。先写 meta ⇒ 该中间态**可被加载侧确定性修复**（meta 是逻辑树的持久声明，新名与新父
	// 都在其中、信息不丢 ⇒ 修复方向恒为「向 meta 收敛」= **完成**该移动，见
	// repairInterruptedDirMoves）；旧序（先搬容器、后写 meta）崩在中间时**新名只存在于尚未写出的
	// meta 里** ⇒ 既无法完成、也无法保住改名意图，而旧实现直接 fail-closed ⇒ **整卷拒绝挂载 =
	// 服务启动失败** ✗（确定性用例
	// TestRenameDir_InterruptedMove_CrashAtAnyStep_MountsAndKeepsData 逐崩溃点实证）。
	if werr := s.rewriteDirMetaRef(ctx, oldContainer, toName, from, to); werr != nil {
		return werr // meta 未变 ⇒ 物理未动 ⇒ 无中间态（无需回滚）
	}
	// 容器名是**随机名**（与逻辑 basename 无关）⇒ 同父改名时目标容器路径**与源相同**，此时不得
	// 调 Rename（`rename X X` 会报 file exists）——只在路径真的变化（跨父目录）时才搬。
	if cand := path.Join(s.dirSegs[toParent], path.Base(oldContainer)); cand != oldContainer {
		if rerr := s.inner.Rename(ctx, oldContainer, cand); rerr != nil {
			return fmt.Errorf("secretdata: 搬移容器 %s → %s 失败: %w（目录 meta 已按新名/新父写好，"+
				"加载侧会按 meta 声明位置自动修复该中间态）", oldContainer, cand, rerr)
		}
		newContainer = cand
	}
	// 容器路径变化 ⇒ 子树所有容器路径前缀 rebase（dirSegs 值），再迁移键。
	if newContainer != oldContainer {
		s.rebaseContainerPathsLocked(oldContainer, newContainer)
	}
	// 内存态整链迁移（dirSegs/dirIDs/index 键）+ dirs/dirParents 重建。
	s.applyDirMoveLocked(from, to)
	s.volVersion++
	return nil
}

// rewriteDirMetaRef 重写容器内目录 meta 的 **Name**（改名；一个文件，子树零改动）。
// 移动（同名）**无需重写**：父级由物理嵌套表达（2026-11-18）。内容变化 → 目录 meta 名内嵌哈希变化，故生成新随机盐
// 与新 blob 名：先写新、后删旧（同容器内，无半态）。无变化则跳过（目标同名同父）。
func (s *SecretdataFS) rewriteDirMetaRef(ctx context.Context, container, newName, srcRel, dstRel string) error {
	oldName, oldBlob, err := findDirMetaBlob(ctx, s.inner, container)
	if err != nil {
		return err
	}
	dm, derr := s.decryptDirMeta(oldBlob)
	if derr != nil {
		return derr
	}
	if dm.Name == newName {
		return nil
	}
	dm.Name = newName
	// **版本单调递增**（P1 修复，2026-10-21）：改名/移动会给同一目录写**新** meta 并删旧 meta；
	// 若删旧失败，容器内并存两个 meta（同一 DirID、不同 Name/Parent）。仲裁需要「哪个更新」的
	// 权威信号——文件系统 mtime 在不同后端分辨率/精度不可靠（本地卷实测可出现相等，退化成按
	// 随机盐文件名排序 ⇒ 约 50% 概率回退旧名）。Version 是 meta 自身字段，单调 +1 即确定。
	dm.Version++
	newName, werr := s.writeDirMetaLocked(ctx, container, dm)
	if werr != nil {
		return werr
	}
	if newName != oldName {
		// **有界 + 可见**（P2 修复，2026-10-21）：此前用调用方 ctx 且 `_ =` 吞错 ⇒ 客户端在
		// 两步之间断开/远端 5xx 时留下**新旧两个目录 meta**，重启时按 ListDir 顺序任取其一
		// ⇒ 改名「静默回退」（可能来回翻覆）；且无任何日志，运维无从发现。清理必须不随调用方
		// 取消而放弃（否则必然失败）且有界（锁内远端 I/O 不能无限等待）。
		cctx, cancel := boundedCleanupCtx(ctx)
		if derr := s.inner.Delete(cctx, path.Join(container, oldName)); derr != nil && !errors.Is(derr, os.ErrNotExist) {
			slog.Warn("secretdata: 删除旧目录 meta 失败，容器内将短暂并存两个目录 meta（加载期按最新时间仲裁）",
				"container", container, "old", oldName, "new", newName, "error", derr)
			// 登记为**可自动重试**事项（用户裁定 2026-11-10）：该容器当前有两个 dir-meta，
			// 引擎按 Version 仲裁可继续工作，但布局已异常（`sclient volume explain` 会报
			// dir_meta_ambiguous）⇒ 必须让人能看见，并由机制**定期重试清理**直到成功。
			// **Path 存容器路径**（而非逻辑路径）：这是重试执行器 `CleanupStaleDirMeta(ctx, container)`
			// 需要的入参；逻辑路径已写在 Detail 里供人工阅读（"位置"列给机器、"详细原因"列给人）。
			s.reportStorageIssue(issueKindDirMetaCleanupFailed, container,
				fmt.Sprintf("改名/移动后删除旧目录 meta 失败：逻辑路径 %q → %q；container=%s old_blob=%s new_blob=%s；err=%v。该容器现有两个目录 meta（引擎按 Version 仲裁可继续工作，但布局异常）；应重试删除旧 blob 直到成功，成功后本事项自动解除；成功前请勿手工删除该容器。",
					srcRel, dstRel, container, oldName, newName, derr),
				true)
		}
		cancel()
		// 注：独立审核曾疑「改名不更新 dirPhysTotal ⇒ 真值漂移」——**已实测证伪**（2026-10-18）：
		// 目录 meta blob 的落盘长度与内容无关（pad 目标随机但最终长度恒定，实测 5 次改名恒 353B）
		// ⇒ 改名不产生漂移，故**不引入**额外的 Stat/累计更新（避免无收益 I/O 与推测性代码）。
	}
	return nil
}

// applyDirMoveLocked 提交目录移动后的内存态（调用方持 s.mu）：dirSegs/dirIDs/index 键
// 整体迁移（旧键删、新键留，避免 ListDir 幽灵目录与 split-brain）；dirs/dirParents 由
// dirSegs 全量重建（逻辑路径全决定，不删漏）。
// rebaseContainerPathsLocked 把 dirSegs 中所有以 old 为前缀的容器路径改写到 new（目录移动搬容器后，
// 子树容器随父容器整体移动 ⇒ 其路径前缀随之变化）。调用方持 s.mu。
func (s *SecretdataFS) rebaseContainerPathsLocked(oldC, newC string) {
	rebase := func(c string) string {
		switch {
		case c == oldC:
			return newC
		case strings.HasPrefix(c, oldC+"/"):
			return newC + c[len(oldC):]
		}
		return c
	}
	for dir, c := range s.dirSegs {
		s.dirSegs[dir] = rebase(c)
	}
	// **索引条目也持有容器路径**（每个文件 meta 记录其所在容器 `dirSeg`）⇒ 必须同步，否则
	// 文件读/删会指向已搬走（不存在）的旧路径（实测：目录移动后子树文件 dirSeg 未 rebase ⇒ 读失败）。
	for _, e := range s.index {
		if e != nil {
			e.dirSeg = rebase(e.dirSeg)
		}
	}
}

// shiftDirKey 把单个目录键按「from → to」做前缀迁移（子树整体 rebase）：等于 from ⇒ to；
// 在 from 子树内 ⇒ 前缀替换；其余不变。目录移动的 dirSegs/dirIDs/dirMTime 三张表共用。
func shiftDirKey(oldDir, from, to, prefix string) string {
	switch {
	case oldDir == from:
		return to
	case strings.HasPrefix(oldDir, prefix):
		return to + oldDir[len(from):]
	}
	return oldDir
}

// shiftDirKeys 按 shiftDirKey 规则迁移一张「目录键 → V」表（返回新表，不改原表）。
func shiftDirKeys[V any](m map[string]V, from, to, prefix string) map[string]V {
	out := make(map[string]V, len(m))
	for k, v := range m {
		out[shiftDirKey(k, from, to, prefix)] = v
	}
	return out
}

func (s *SecretdataFS) applyDirMoveLocked(from, to string) {
	prefix := from + "/"
	// dirSegs / dirIDs / dirMTime：键迁移（新旧路径同容器/同 dir_id/同 mtime）——三张表共用同一规则。
	s.dirSegs = shiftDirKeys(s.dirSegs, from, to, prefix)
	s.dirIDs = shiftDirKeys(s.dirIDs, from, to, prefix)
	s.dirMTime = shiftDirKeys(s.dirMTime, from, to, prefix)
	// index：from 下文件键迁移。
	newIndex := make(map[string]*metaEntry, len(s.index))
	for key, e := range s.index {
		if strings.HasPrefix(key, prefix) {
			nk := to + key[len(from):]
			if e != nil {
				e.rel = nk
			}
			newIndex[nk] = e
		} else {
			newIndex[key] = e
		}
	}
	s.index = newIndex
	// dirs / dirParents 由 dirSegs 重建（根不入 dirs/dirParents）。
	s.dirs = make(map[string]struct{}, len(s.dirSegs))
	s.dirParents = make(map[string]string, len(s.dirSegs))
	for d := range s.dirSegs {
		if d == "" {
			continue
		}
		s.dirs[d] = struct{}{}
		s.dirParents[d] = parentDirOf(d)
	}
}

// renameFileLocked 文件跨目录移动（basename 不变）：blob 自包含 → 物理复制分块 + 文件
// meta 到目标容器（blob 内容零改动，首段哈希不变、重启后在新容器路径解析）→ 删源副本
// （best-effort，残留孤儿交由 GC 上收）→ 索引迁移。文件改名（basename 变）返回错误引导
// 走 delete+write。调用方持有 s.mu；失败不落半态（先复制全部成功再删源，失败回滚已复制）。
//
// **乐观锁版本语义（Imp-1 对齐）**：文件移动是「内容零改动」——meta.BaseVersion 保持
// 原值落盘（复制不变），卷版本内存推进仅用于同进程后续写 CAS。跨进程/重启 CAS 以**内容
// 版本**为基准：移动不改内容 → 磁盘 meta.BaseVersion 不变 → 另一进程重启后 loadIndex
// volVersion 从磁盘恢复与移动前一致，后续写 expected 基于内容版本仍成立（与写/删推进
// 内容版本不同，移动不产生新内容版本，故不落盘推进——设计 §6.2「零改内容、哈希不变」）。
func (s *SecretdataFS) renameFileLocked(ctx context.Context, from, to string) error {
	e, ok := s.index[from]
	if !ok || e.meta == nil {
		return fmt.Errorf("secretdata: 文件 %q 不存在", from)
	}
	targetParent := parentDirOf(to)
	targetContainer := s.dirSegs[targetParent]
	if targetContainer == "" {
		return fmt.Errorf("secretdata: 目标目录 %q 不存在或无容器", targetParent)
	}
	if _, exists := s.index[to]; exists {
		return fmt.Errorf("secretdata: 目标 %q 已是文件", to)
	}
	sameBase := path.Base(from) == path.Base(to)
	if sameBase && e.dirSeg == targetContainer {
		return nil // 同容器同 basename 同路径（from==to 已早退），防御性无操作
	}

	// **改名 = 只重写 meta blob**（文件名只存在于加密 meta 内 ⇒ `Original.Name`）：
	// 分块内容零改动、**不重加密文件内容**（用户口径 2026-10-13）。理由与安全性：
	//   - 分块 blob 名 = 密文内容哈希，与逻辑名无关 ⇒ 改名不必动分块；
	//   - meta blob 名（`MetaName`）派生自密文内容 ⇒ 改名后必须换名重写（新 salt 沿用
	//     `m.Salt`，故**不改内容密钥**、不动分块）；
	//   - **先写新 meta 成功、再删旧 meta**：崩溃窗口最多留下两份 meta（重启后旧路径仍可读，
	//     多一个副本而已），绝不出现「两份都没有」的丢数据方向。
	moved := *e
	if !sameBase {
		name, nm, merr := s.writeRenamedMetaLocked(ctx, e, targetContainer, path.Base(to))
		if merr != nil {
			return merr
		}
		moved.meta = nm
		moved.metaName = name
	}
	if rerr := s.relocateRenamedBlobsLocked(ctx, from, e, targetContainer, sameBase); rerr != nil {
		if !sameBase {
			// 回滚刚写的新 meta（避免重启后新路径出现重影条目）。
			s.deleteBlobOrReport(ctx, path.Join(targetContainer, moved.metaName))
		}
		return rerr
	}
	moved.dirSeg = targetContainer
	moved.rel = to
	delete(s.index, from)
	s.index[to] = &moved
	addDirKeysLocked(s.dirs, to)
	// 源目录若因移出最后一个文件而成空 → 一并回收（Imp-1 空目录语义一致）。
	s.pruneEmptyDirsLocked(ctx, parentDirOf(from))
	s.volVersion++
	return nil
}

// writeRenamedMetaLocked 按新 basename **只重加密 meta blob**（分块内容零改动），写入
// 目标容器并返回 (新 meta blob 名, 新 meta)。沿用原 `Salt` ⇒ 内容密钥与分块均不变。
// 先写成功才返回 ⇒ 崩溃窗口最多多一份 meta（不丢数据）。
// 调用方持有 s.mu。
func (s *SecretdataFS) writeRenamedMetaLocked(ctx context.Context, e *metaEntry, targetContainer, newBase string) (string, *shardseal.Meta, error) {
	nm := cloneMeta(e.meta)
	nm.Original.Name = newBase
	name, blob, merr := s.encryptMetaBlob(nm)
	if merr != nil {
		return "", nil, merr
	}
	// **失败即清理**（P2 修复，2026-10-19）：改名新 meta 是「写后登记」族漏点——内层写成功但
	// 复核失败时该 blob 已落远端，调用方的回滚只在**后续步骤**失败时执行 ⇒ 这里是唯一收口点。
	if werr := s.uploadAndCleanupOnFail(ctx, path.Join(targetContainer, name), blob, e.mtime); werr != nil {
		return "", nil, werr
	}
	return name, nm, nil
}

// relocateRenamedBlobsLocked 处理改名后的 blob 布局（调用方已按需写好新 meta），并删源：
//   - 同容器：分块原地不动，只删旧 meta（**O(meta)**，不重加密内容）；
//   - 跨容器 + 同 basename：meta 原样随迁（名字未变，无需重写）；
//   - 跨容器 + 改名：只搬内容分块（**绝不复制旧 meta**——否则重启会按旧 basename 重建幽灵条目）。
//
// 删源为 best-effort（残留孤儿交 GC）；调用方持有 s.mu。
func (s *SecretdataFS) relocateRenamedBlobsLocked(ctx context.Context, from string, e *metaEntry, targetContainer string, sameBase bool) error {
	if e.dirSeg == targetContainer {
		s.deleteBlobOrReport(ctx, path.Join(e.dirSeg, e.metaName))
		return nil
	}
	// **共享集合搬不动，只能复制一份**（独立审核 P1，2026-10-18）：同容器复制会让两份 meta
	// 引用**同一批分块 blob**（存在即引用）。若此处按 mv 物理搬走分块，兄弟条目的 meta 仍指向
	// **原容器**里的分块名 ⇒ 其 OpenRead 报「读底层分块失败」，而 ListDir/Stat 仍可见（size
	// 正常）⇒ 用户侧表现为**静默数据丢失**（幽灵条目）。⇒ 被兄弟引用时改**字节拷贝**（内容
	// 零改动、不重加密），原分块留给兄弟；且**不得** `deleteFileBlobs`（那会删掉兄弟的分块）。
	if s.chunkSetStillReferenced(from, e) {
		// 已复制项**不**在此回滚：后续步骤（meta 搬移）失败时残留的目标 blob 交既有可选 GC 上收
		// ——目标容器可能已有**同内容** blob（内容寻址命名）被他人引用，盲目删除会破坏他人条目。
		if _, cerr := s.copyContentBlobs(ctx, e, targetContainer); cerr != nil {
			return cerr
		}
		srcMeta := path.Join(e.dirSeg, e.metaName)
		if sameBase {
			// meta 名派生自分块内容 ⇒ 改名/改路径不换名 ⇒ 必须搬到目标容器，否则目标条目解析不到。
			if merr := s.inner.Rename(ctx, srcMeta, path.Join(targetContainer, e.metaName)); merr != nil {
				return fmt.Errorf("secretdata: 搬移 meta blob 失败: %w", merr)
			}
		} else {
			// 新 meta 已由 writeRenamedMetaLocked 写好 ⇒ 删源 meta（**只删 meta**，不碰分块）。
			s.deleteBlobOrReport(ctx, srcMeta)
		}
		return nil
	}
	// **崩溃安全：复制分块 → 搬/换 meta → 最后删源分块**（P1 修复，2026-10-18）。
	//
	// 旧实现逐个 blob 调 `s.inner.Rename`（**真 mv，源立刻消失**）且 **meta 最后**搬 ⇒ 崩在
	// 中途时：源容器 meta 仍在、其引用的分块却已被搬走（源 `OpenRead` 报「读底层分块失败」，
	// 但 `Stat`/`ListDir` 仍可见 ⇒ 静默数据丢失），目标容器的分块又无任何 meta 引用 ⇒ 开启 GC
	// 后被当孤儿**物理清扫** ⇒ **单文件永久不可恢复** ✗。确定性用例
	// `TestRename_CrossContainer_CrashAtAnyStep_NoDataLoss` 枚举**每一个**崩溃点实证（修复前
	// k=1..8 全部「源与目标都不可读」）；该用例同时钉住与文档 §5「文件移动 = 物理**复制**分块
	// → 删源副本」以及本函数旧注释「先复制全部成功再删源」的一致性。
	//
	// 新序的每个崩溃点都保底：① 复制内容分块 + parity 时**源完好**（失败回滚已复制项）；
	// ② 搬/换 meta 是**单文件原子**步；③ **最后**才删源分块。⇒ 崩溃后要么源完整、要么目标
	// 完整，**不丢数据**。代价：同卷跨容器移动不再是零拷贝 mv 而是字节复制（正确性优先；
	// 跨容器移动是低频操作，**同容器改名/移动**仍走 O(meta) 零 blob 写路径）。
	// 已复制项不在此回滚（同上：目标容器可能已有同内容 blob 被他人引用；残留交 GC）。
	if _, cerr := s.copyContentBlobs(ctx, e, targetContainer); cerr != nil {
		return cerr
	}
	if sameBase {
		// meta blob 名派生自其内容 ⇒ 改名/改路径不换名 ⇒ 必须搬到目标容器（单文件原子）。
		if merr := s.inner.Rename(ctx, path.Join(e.dirSeg, e.metaName),
			path.Join(targetContainer, e.metaName)); merr != nil {
			return fmt.Errorf("secretdata: 搬移 meta blob 失败: %w", merr)
		}
	} else {
		// 新 meta 已由 writeRenamedMetaLocked 写好 ⇒ 删源 meta（**只删 meta**，不碰分块）。
		s.deleteBlobOrReport(ctx, path.Join(e.dirSeg, e.metaName))
	}
	// **最后**删源内容分块（+parity）：此刻目标已自洽 ⇒ 删除失败/崩溃只留下孤儿分块
	// （可选 GC 上收），不会造成任何一侧不可读。
	s.deleteContentBlobs(ctx, e)
	return nil
}

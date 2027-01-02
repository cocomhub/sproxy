// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// trash.go 是回收站/软删除（roadmap P2 回收站）：
//
//   - DeleteFile SoftDelete=true：checksum 校验成功后把 quarantine 重命名到 trash 桶
//     （FeatureRel("trash", rel+".__deleted__<nano>")，文件名保留原 rel 供恢复解析）。
//   - RestoreTrash / EmptyTrash / CleanupTrash：恢复 / 清空 / TTL 清理（保留期）。
//   - 语义：软删不释放配额（防误删后可恢复）；恢复回 user/ 原路径。

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cocomhub/sproxy/pkg/files/meta"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/volume"
)

// trashDefaultTTL 是回收站默认保留期（7d）。
const trashDefaultTTL = 7 * 24 * time.Hour

// trashDeletedSuffix 是 trash 桶文件名的删除标记（恢复时解析原 rel）。
const trashDeletedSuffix = ".__deleted__"

// TrashDeletedSuffix 导出删除标记（server 侧列表解析用）。
func TrashDeletedSuffix() string { return trashDeletedSuffix }

// UnflattenTrashRel 导出扁平条目 → 原 rel 的解码（server 侧列表展示用；与
// RestoreTrash 同解码——B-m3 修复：列表名不得用裸 ReplaceAll，否则含 `_` 的
// 文件名展示错位/歧义）。
func UnflattenTrashRel(flat string) string { return unflattenRel(flat) }

// trashMetaMarker 是 trash 桶内 meta sidecar 条目的文件名标记（软删时随主文件入 trash，
// 供恢复/清理识别——EmptyTrash/CleanupTrash 逐条目删除自然一并清理，无孤儿）。
const trashMetaMarker = ".meta"

// TrashMetaMarker 导出 trash 桶内 meta sidecar 条目标记（server 侧列表解析过滤用）。
func TrashMetaMarker() string { return trashMetaMarker }

// softDeleteToTrash 软删：校验成功后把 quarantine 移到 trash 桶（非 Remove）。
// 在 DeleteFile 的 checksum 匹配分支调用；返回 (trashRel, err)。
// flattenRel / unflattenRel 是 trash 桶条目原 rel 的可逆编解码（D-C1 修复）：
// 顶层扁平命名需把 `/` 转单字符，但 `strings.ReplaceAll(rel,"/","_")` 对文件名含 `_`
// 的 rel（`user/a_b/c.txt`）双射破坏——恢复时 `_`→`/` 会把 a_b 还原成 a/b 两级目录
// （数据错位/409 永久丢失）。可逆规则：`/` → `_`；`_` → `__`（转义）。解码先合并
// `__`→`_` 再单 `_`→`/`，与编码互逆。
// flattenRel 把 user/ 相对路径编码为 trash 内条目路径（用户裁定 2026-10-09：
// **目录镜像 + 文件名编码**）：
//   - 目录段**保留原文**（`trash/user/dir1/dir2/` 镜像 user 树——目录名本来合法、
//     天然不超 NAME_MAX，且恢复时直接拼接、可读）；
//   - 仅**文件名 base64**（字符集 A-Za-z0-9-_，无 `/` 与 `.`——防与 sidecar `.meta`
//     标记、`__deleted__` 后缀、用户真实 `.meta` 文件名冲突）。
//
// C-MAJOR-2 修复：原整条 rel 单文件 base64 深路径（100 段×5 字 → ~670 字符）超
// NAME_MAX(255) → ENAMETOOLONG 软删半途失败。目录镜像后单段恒 ≤255（文件名本身
// 受 ValidSegmentName 约束），无超长风险。
// 例：user/a/b.txt → `user/a/<base64(b.txt)>`。
func flattenRel(rel string) string {
	dir, file := path.Split(rel)
	return strings.TrimSuffix(dir, "/") + "/" + base64.RawURLEncoding.EncodeToString([]byte(file))
}

// unflattenRel 把 trash 条目路径还原为原 rel（与 flattenRel 互逆；文件名段非法编码
// 返回 ""）。目录段原样拼接、仅最后一段 base64 解码。
// E-MAJOR 修复：base64 解码失败（**存量旧编码条目**——升级前用 `_` 扁平时代
// `user_a_b.txt` 形态）回退旧 `_`→`/` 解码——否则升级后旧 trash 条目永久无法恢复 +
// 配额永不释放（EmptyTrash 删磁盘字节后原 rel 配额虚高假 507）。
func unflattenRel(flat string) string {
	dir, file := path.Split(flat)
	b, err := base64.RawURLEncoding.DecodeString(file)
	if err == nil {
		return strings.TrimSuffix(dir, "/") + "/" + string(b)
	}
	// 回退旧编码：`_` 分隔的扁平 rel（`user_a_b.txt` → `user/a/b.txt`；仅文件名段解码）。
	legacy := strings.ReplaceAll(strings.TrimSuffix(dir, "/")+"/"+file, "_", "/")
	legacy = strings.TrimPrefix(legacy, "/")
	if !storage.ValidSegmentName(path.Base(legacy)) {
		return "" // 回退名也非法（非 trash 条目形态）
	}
	return legacy
}

// M2 修复：meta sidecar 随主文件一起移到 trash 桶（生命周期一致）——软删保留 meta
// 供恢复；trash 条目随清理一起删（无孤儿）；同 rel 新文件不受影响（其 meta 是新的，
// 不在此路径移动）。
func (s *Service) softDeleteToTrash(ctx context.Context, root *storage.Root, quarRel, rel string, info os.FileInfo) (string, error) {
	// trash 桶相对路径：trash/<分层扁平>.__deleted__<nano>（C-MAJOR-2：逐段 base64 保留
	// 目录层级，单文件名不超 NAME_MAX——整条 rel 编码深路径会 ENAMETOOLONG）。
	flatRel := flattenRel(rel)
	nano := strconv.FormatInt(time.Now().UnixNano(), 10)
	trashRel := trashPrefix + flatRel + trashDeletedSuffix + nano
	// trash 条目父目录逐级创建（分层树：trash/<dir1>/<dir2>/...——rename 目标父目录必须已建）。
	if dir := filepath.ToSlash(filepath.Dir(trashRel)); dir != "." {
		if err := root.MkdirAll(dir, 0o755); err != nil {
			return "", fmt.Errorf("trash 目录: %w", err)
		}
	}
	if err := atomicRenameRoot(root, quarRel, trashRel); err != nil {
		return "", fmt.Errorf("trash rename: %w", err)
	}
	// meta sidecar 随迁（best-effort：源 meta 不存在则跳过——读侧不校验；恢复时
	// 随主文件一起回 meta 桶）。meta 条目与主文件同 flat 目录（+.meta 标记）。
	// **同代 nano**：主文件与 meta 共享同一 nano，恢复时按同代精确配对（P1：此前各
	// 自 time.Now() → 多代软删后恢复取到最旧一代 meta → 主文件/meta 错代不可读）。
	// R14 C9：meta 随迁失败必须可见（此前 `_ =` 静默）——后果是「恢复后该文件失去可信校验
	// （sidecar 缺失走不校验直通）」，属于**能力降级**而非不可读，必须留下可查证据。
	if merr := atomicRenameRoot(root, meta.MetaPath(rel), trashPrefix+flatRel+trashMetaMarker+trashDeletedSuffix+nano); merr != nil {
		s.rt.logger().Warn("回收站：meta sidecar 随迁失败（恢复后该文件将失去完整性校验）",
			"trash_rel", trashRel, "error", merr.Error())
	}
	_ = info // 保留（未来恢复时用大小）
	return trashRel, nil
}

// RestoreTrash 恢复回收站文件回 user/ 原路径（trashRel 形如 trash/<orig>.__deleted__<nano>）。
func (s *Service) RestoreTrash(ctx context.Context, owner, trashRel string) error {
	return s.RestoreTrashIn(ctx, owner, "", trashRel)
}

// TrashVolumeRoot 是回收站操作的**单卷视图**（卷名 + 该 owner 的租户根）。
type TrashVolumeRoot struct {
	Volume string
	Root   *storage.Root
}

// TrashRoots 返回回收站操作应遍历的卷视图（用户裁定 2026-10-19 ③：**各卷独立 + 汇总展示**）：
//
//   - volume != "" ⇒ 只该卷（须为**本地根形态**且 owner 可访问；否则明确报错，不静默回落）；
//   - volume == "" ⇒ **汇总**：owner 允许的**全部本地卷**（默认卷在前）。
//
// 为什么必须遍历各卷：软删落**文件所在卷**的 trash（`softDeleteToTrash(root=<文件所在卷>)`），
// 而此前列表/恢复/清空只认默认卷 ⇒ 其它卷（user 卷/外部卷）的条目**不可见、不可恢复**（记档缺陷）。
func (s *Service) TrashRoots(owner, volumeName string) ([]TrashVolumeRoot, error) {
	owner = normalizeOwner(owner)
	if volumeName != "" {
		return s.trashRootForVolume(owner, volumeName)
	}
	return s.trashRootsAll(owner)
}

// trashRootForVolume 解析**指定卷**的回收站视图（须本地根形态且 owner 可访问；否则明确报错，
// 不静默回落默认卷——回落会让调用方以为操作的是目标卷）。
func (s *Service) trashRootForVolume(owner, volumeName string) ([]TrashVolumeRoot, error) {
	vs := s.rt.volSet()
	if vs != nil && !s.volHasLocalRoot(owner, volumeName) {
		return nil, &HTTPError{Status: 400, Message: "该卷不支持回收站（非本地卷）"}
	}
	tnt := s.rt.volumeTenant(volumeName, owner)
	if tnt == nil || tnt.Root() == nil {
		return nil, &HTTPError{Status: 404, Message: "卷不存在或无权访问"}
	}
	return []TrashVolumeRoot{{Volume: volumeName, Root: tnt.Root()}}, nil
}

// trashRootsAll 解析**汇总**视图：默认卷在前（单卷客户端看到的顺序不变）+ owner 允许的其余
// 本地卷（按声明序去重）。
func (s *Service) trashRootsAll(owner string) ([]TrashVolumeRoot, error) {
	vs := s.rt.volSet()
	var out []TrashVolumeRoot
	seen := map[string]bool{}
	add := func(name string, root *storage.Root) {
		if root == nil || seen[name] {
			return
		}
		seen[name] = true
		out = append(out, TrashVolumeRoot{Volume: name, Root: root})
	}
	if tnt := s.rt.tenantOf(owner); tnt != nil && tnt.Root() != nil {
		add(volumeNameForTenant(vs, tnt), tnt.Root())
	}
	if vs != nil {
		for _, v := range volume.AllowedVolumes(vs.All(), owner) {
			if !s.volHasLocalRoot(v.Owner, v.Name) {
				continue // 外部/封装卷无本地根 ⇒ 无 trash 桶可遍历
			}
			if tnt := s.rt.volumeTenant(v.Name, owner); tnt != nil {
				add(v.Name, tnt.Root())
			}
		}
	}
	if len(out) == 0 {
		return nil, &HTTPError{Status: 400, Message: "无效的路径"}
	}
	return out, nil
}

// validTrashEntryPath 校验回收站条目路径：必须严格位于 trash/ 下且已是归一形态
// （拒绝 `..` / `.` / 重复斜杠 / 尾斜杠）。os.Root 允许 `..` 留在租户根内，不校验会让
// `trash/../user/x` 这类路径把 trash 外的真实文件当回收站条目删除/恢复。
func validTrashEntryPath(p string) bool {
	return p != "" && strings.HasPrefix(p, trashPrefix) && path.Clean(p) == p
}

// RestoreTrashIn 按卷恢复回收站条目：volume != "" ⇒ 只在该卷；volume == "" ⇒ **跨卷定位**
// （条目只存在于软删时所在的卷）。
//
// 定位判据是**先存在性探测**（`trashEntryExists`）而非「尝试后按错误分类」：底层
// `Root.AtomicRename` 的「源不存在」会被其**重试层包装**成不可用 `os.IsNotExist` 分类的形态
// （实测文案「重命名失败（已达最大重试次数 5）: … cannot find the file specified」）⇒ 依赖错误
// 分类会把「该卷没有此条目」误判为真实故障（500）。存在性探测与底层错误措辞解耦，确定且可诊断。
func (s *Service) RestoreTrashIn(ctx context.Context, owner, volumeName, trashRel string) error {
	if !validTrashEntryPath(trashRel) {
		return &HTTPError{Status: 400, Message: "无效的回收站条目"}
	}
	// meta sidecar 不可单独恢复：它没有主文件，恢复会把 meta 写到 user/ 原路径污染数据。
	if trashRelIsMeta(trashRel) {
		return &HTTPError{Status: 400, Message: "无效的回收站条目"}
	}
	roots, rerr := s.TrashRoots(owner, volumeName)
	if rerr != nil {
		return rerr
	}
	for _, vr := range roots {
		if !s.trashEntryExists(vr.Root, trashRel) {
			continue
		}
		if err := s.restoreTrashAt(ctx, owner, vr.Volume, vr.Root, trashRel); err != nil {
			s.auditTrash(ctx, "trash_restore", trashRel, auditResultError, "volume="+vr.Volume)
			return err
		}
		s.auditTrash(ctx, "trash_restore", trashRel, auditResultSuccess, "volume="+vr.Volume)
		return nil
	}
	return &HTTPError{Status: 404, Message: "回收站条目不存在"}
}

// trashEntryExists 报告该卷的 trash 桶里是否存在该条目（跨卷定位判据，见 RestoreTrashIn）。
func (s *Service) trashEntryExists(root *storage.Root, trashRel string) bool {
	if root == nil || trashRel == "" {
		return false
	}
	_, err := root.Stat(trashRel)
	return err == nil
}

// splitTrashEntryTail 按**最后一个** `.__deleted__` 切分回收站条目名（不含 trash/ 前缀）：
// 返回 (flat, 后缀之后的 nano 段, ok)。目录名/旧文件名本身可合法包含 `.__deleted__`
// （ValidSegmentName 只禁 `.__` 前缀），用首个匹配会截错位置（列表 Name/恢复目标/配额释放
// 全部错位）。
func splitTrashEntryTail(entry string) (before, after string, ok bool) {
	idx := strings.LastIndex(entry, trashDeletedSuffix)
	if idx < 0 {
		return "", "", false
	}
	return entry[:idx], entry[idx+len(trashDeletedSuffix):], true
}

// restoreTrashAt 在给定卷根上恢复条目（原 RestoreTrash 主体）。
func (s *Service) restoreTrashAt(ctx context.Context, owner, volumeName string, root *storage.Root, trashRel string) error {
	// 解析原 rel：去掉 trash/ 前缀 + __deleted__ 后缀。
	if !validTrashEntryPath(trashRel) || trashRelIsMeta(trashRel) {
		return &HTTPError{Status: 400, Message: "无效的回收站路径"}
	}
	inner := strings.TrimPrefix(trashRel, trashPrefix)
	before, nano, ok := splitTrashEntryTail(inner)
	if !ok {
		return &HTTPError{Status: 400, Message: "无效的回收站条目"}
	}
	flat := before // 分层扁平（逐段 base64，含 user 段；C-MAJOR-2：保留目录层级防单名超长）
	// flat → 原 rel（逐段可逆解码）。
	origRel := unflattenRel(flat)
	if !strings.HasPrefix(origRel, "user/") {
		return &HTTPError{Status: 400, Message: "无效的回收站条目"}
	}
	// 目标已存在 → 409。
	if _, err := root.Stat(origRel); err == nil {
		return &HTTPError{Status: 409, Message: "目标文件已存在"}
	}
	// 父目录确保存在。
	if dir := filepath.ToSlash(filepath.Dir(origRel)); dir != "." {
		if err := root.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("恢复目录: %w", err)
		}
	}
	if err := atomicRenameRoot(root, trashRel, origRel); err != nil {
		if os.IsNotExist(err) {
			return &HTTPError{Status: 404, Message: "回收站条目不存在"}
		}
		return fmt.Errorf("恢复失败: %w", err)
	}
	// M2 修复：meta sidecar 随主文件一起恢复（软删时已随迁 trash 桶；这里回 meta 桶）。
	if err := s.restoreTrashMetaAt(root, flat, nano, origRel, trashRel); err != nil {
		return err
	}
	// 软删时校验和台账已释放；恢复必须对称补回，否则列表 checksum 为空 ⇒ 该文件后续
	// 删除/分享等依赖校验和的操作恒失败（数据源 = 随迁 meta sidecar 的 TotalSHA256）。
	s.restoreChecksumFromMeta(ctx, owner, volumeName, root, origRel)
	return nil
}

// restoreTrashMetaAt 把同代 nano 的 meta sidecar 从 trash 搬回 meta 桶。
// 搬回失败必须报错并回滚主文件（不得静默恢复出无 sidecar 的文件）：
// 主文件已离开回收站但 meta 还在 trash ⇒ 恢复只是「半个条目」，且下次恢复因目标已存在 409。
func (s *Service) restoreTrashMetaAt(root *storage.Root, flat, nano, origRel, trashRel string) error {
	mt := restoreTrashMetaSuffix(root, flat, nano)
	if mt == "" {
		return nil
	}
	srcMeta := trashPrefix + flat + trashMetaMarker + trashDeletedSuffix + mt
	if merr := atomicRenameRoot(root, srcMeta, meta.MetaPath(origRel)); merr != nil {
		s.rt.logger().Warn("回收站恢复：meta sidecar 搬回失败，回滚主文件到回收站",
			"trash_rel", trashRel, "meta_trash_rel", srcMeta, "error", merr.Error())
		if rberr := atomicRenameRoot(root, origRel, trashRel); rberr != nil {
			return errors.Join(fmt.Errorf("恢复 meta sidecar 失败: %w", merr),
				fmt.Errorf("回滚主文件失败: %w", rberr))
		}
		return fmt.Errorf("恢复 meta sidecar 失败: %w", merr)
	}
	return nil
}

// restoreChecksumFromMeta 用恢复后的 meta sidecar 重建 checksum 台账（键口径与写内核一致：
// 卷维度键 `user/<rel>`）。sidecar 缺失/损坏/未启用 meta / 台账未装配 ⇒ 静默跳过（读侧零校验语义）。
func (s *Service) restoreChecksumFromMeta(ctx context.Context, owner, volumeName string, root *storage.Root, origRel string) {
	if !s.rt.fileMetaEnabled() {
		return
	}
	raw, err := s.rt.readMetaSidecar(ctx, root, meta.MetaPath(origRel))
	if err != nil {
		return
	}
	var fm meta.FileMeta
	if json.Unmarshal(raw, &fm) != nil || fm.TotalSHA256 == "" {
		return
	}
	cs := s.rt.checksumStore(owner)
	if cs == nil {
		return
	}
	checksumSet(cs, volumeName, origRel, fm.TotalSHA256)
}

// restoreTrashMetaSuffix 定位 trash 桶中对应 flat 的 meta 条目并返回其删除后缀段。
// **只接受同代 nano 精确匹配**（主文件与 meta 软删时共享同一 nano）。
//
// 不要回落「首个前缀命中」：条目名不区分「sidecar」与「名字以 .meta 结尾的用户文件」——
// `user/x` 的 sidecar 软删为 `x.meta.__deleted__<n1>`，而用户文件 `user/x.meta` 软删为
// `x.meta.__deleted__<n3>`，**两者共享同一前缀**；回落会把另一个文件的回收站条目搬进 meta
// 桶（该文件永久不可恢复，数据丢失），或搬入上一代 sidecar（恢复后文件哈希失配 → 下载
// 恒 fail-closed）。精确未命中就不搬 meta（等价于「无 meta」，读路径直通，安全）。
func restoreTrashMetaSuffix(root *storage.Root, flat, nano string) string {
	if nano == "" {
		return ""
	}
	// flat 可能是 user/<...>/<base>（分层）——meta 条目与主文件同目录，basename 前加 .meta。
	base := path.Base(flat)
	dir := path.Dir(flat)
	if dir == "." || dir == "" {
		dir = "trash"
	} else {
		dir = "trash/" + dir
	}
	trashAbs, ok := root.Abs(dir)
	if !ok {
		return ""
	}
	entries, err := os.ReadDir(trashAbs)
	if err != nil {
		return ""
	}
	want := base + trashMetaMarker + trashDeletedSuffix + nano
	for _, e := range entries {
		if e.Name() == want {
			return nano
		}
	}
	return ""
}

// auditTrash 是回收站域审计的**唯一出口**（R35-a 棘轮：域内新增动作不得再增加
// recordFileAudit 散点）。action ∈ trash_restore / trash_purge / trash_empty。
func (s *Service) auditTrash(ctx context.Context, action, target, result, detail string) {
	s.rt.recordFileAudit(ctx, action, target, result, detail)
}

// PurgeTrashEntry 彻底删除**单个**回收站条目（回收站内的删除恒为硬删，不受软删配置影响）。
//
// 语义与 EmptyTrash 的逐条目处理一致：先按**原 rel** 释放配额（软删时保留，硬删即对称释放），
// 再删除主文件**与同代 meta sidecar**（同代 = 同一 __deleted__ 后缀 nano；多代软删时不得
// 误删别代的 meta）。volume 缺省 ⇒ 跨卷定位（条目只存在于软删时所在卷）。
//
// 为什么不能用「恢复 + 硬删」两步实现：那会把文件暴露回 user/ 原路径（短暂可见、
// 可能与并发上传竞争），且第二步失败会留下「已恢复但没删掉」的中间态。这里在原地删除。
func (s *Service) PurgeTrashEntry(ctx context.Context, owner, volumeName, trashRel string) error {
	// 只允许**主条目**：meta sidecar 路径不得单独清理（否则会先删 meta、留下无 meta 数据）。
	if !validTrashEntryPath(trashRel) || trashEntryOrigRel(trashRel) == "" {
		return &HTTPError{Status: 400, Message: "无效的回收站条目"}
	}
	roots, rerr := s.TrashRoots(owner, volumeName)
	if rerr != nil {
		return rerr
	}
	for _, vr := range roots {
		if !s.trashEntryExists(vr.Root, trashRel) {
			continue
		}
		if err := s.purgeTrashAt(owner, vr.Volume, vr.Root, trashRel); err != nil {
			s.auditTrash(ctx, "trash_purge", trashRel, auditResultError, "volume="+vr.Volume)
			return err
		}
		s.auditTrash(ctx, "trash_purge", trashRel, auditResultSuccess, "volume="+vr.Volume)
		return nil
	}
	return &HTTPError{Status: 404, Message: "回收站条目不存在"}
}

// purgeTrashAt 在给定卷根上彻底删除单个条目（主文件 + 同代 meta sidecar）。
func (s *Service) purgeTrashAt(owner, volumeName string, root *storage.Root, trashRel string) error {
	if !validTrashEntryPath(trashRel) || trashEntryOrigRel(trashRel) == "" {
		return &HTTPError{Status: 400, Message: "无效的回收站路径"}
	}
	// 配额释放与 EmptyTrash 同口径（按原 rel，宁少放不多放）；先算释放量再删除，
	// 仅在主条目删除成功后应用（删除失败时入场仍占盘，不得先释放配额/重试双放）；
	// 同代 meta sidecar 成功删除后同样释放其 meta 桶配额。
	mainRelease := s.planTrashEntryQuotaRelease(owner, volumeName, root, trashRel)
	metaRel := trashRelMetaSibling(trashRel)
	metaRelease := func() {}
	if metaRel != "" {
		metaRelease = s.planTrashEntryQuotaRelease(owner, volumeName, root, metaRel)
	}
	if err := root.Remove(trashRel); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("删除回收站条目: %w", err)
	}
	mainRelease()
	if metaRel != "" {
		if merr := root.Remove(metaRel); merr != nil && !os.IsNotExist(merr) {
			s.rt.logger().Warn("回收站条目已删，但同代 meta 删除失败（残留 meta 待重试）",
				"trash_rel", trashRel, "meta_rel", metaRel, "error", merr.Error())
		} else {
			metaRelease()
		}
	}
	// 用户标签：键是 `sha256(原 rel)`，与 trash 条目名（flattenRel + nano 后缀）不同源
	// ⇒ 必须经 `unflattenRel` 还原原 rel 才能算对哈希；不清理则永久孤儿
	// （`docs/derived-data.md` 原记的已知边界，2026-12 补齐）。
	if origRel := trashEntryOrigRel(trashRel); origRel != "" {
		s.removeTagsByRel(owner, origRel)
	}
	return nil
}

// trashEntryOrigRel 由回收站条目路径还原**原 rel**（含 `user/` 前缀）。
// meta 条目（`<flat>.meta.__deleted__<nano>`）返回 ""（meta 不产生标签）。
func trashEntryOrigRel(entryName string) string {
	if !validTrashEntryPath(entryName) {
		return ""
	}
	inner := strings.TrimPrefix(entryName, trashPrefix)
	before, _, ok := splitTrashEntryTail(inner)
	if !ok {
		return ""
	}
	if _, isMeta := strings.CutSuffix(before, trashMetaMarker); isMeta {
		return ""
	}
	orig := unflattenRel(before)
	if !strings.HasPrefix(orig, "user/") {
		return ""
	}
	return orig
}

// trashRelMetaSibling 由主条目路径推出同代 meta 条目路径；形态不符返回 ""。
func trashRelMetaSibling(trashRel string) string {
	idx := strings.LastIndex(trashRel, trashDeletedSuffix)
	if idx < 0 || !strings.HasPrefix(trashRel, trashPrefix) {
		return ""
	}
	return trashRel[:idx] + trashMetaMarker + trashRel[idx:]
}

// EmptyTrash 清空回收站（删除全部 trash 桶文件）。
// B-MAJOR-3 修复：删除条目时按**原 rel** 释放配额——软删时主文件/meta 配额保留
// （可恢复），清空即永久删除，磁盘字节释放但配额键仍在原 user/meta 路径 → 必须
// ReleaseUsage 对称（否则 owner Scope 永久虚高直至重启）。
// C-MAJOR-2：trash 条目为**分层树**（逐段 base64 保留目录层级）——递归遍历清理。
// 返回值是**本次真正删除的条目数**（0 = 回收站本来就是空的）。调用方据此说真话：
// 「已清空 N 个条目」/「回收站本来就是空的」，而不是对空回收站也回一句「已清空」。
func (s *Service) EmptyTrash(ctx context.Context, owner string) (int, error) {
	return s.EmptyTrashIn(ctx, owner, "", false)
}

// EmptyTrashIn 清空回收站：volume != "" ⇒ 只清该卷；all ⇒ **汇总清空全部卷**；
// 二者皆无 ⇒ 只清**默认卷**（既有语义，零回归——破坏性默认不静默扩大）。
func (s *Service) EmptyTrashIn(ctx context.Context, owner, volumeName string, all bool) (int, error) {
	if volumeName == "" && !all {
		tnt := s.rt.tenantOf(normalizeOwner(owner))
		if tnt == nil || tnt.Root() == nil {
			return 0, &HTTPError{Status: 400, Message: "无效的路径"}
		}
		vol := volumeNameForTenant(s.rt.volSet(), tnt)
		n, err := s.emptyTrashAt(owner, vol, tnt.Root())
		if err != nil {
			s.auditTrash(ctx, "trash_empty", owner, auditResultError, "volume="+vol)
			return 0, err
		}
		s.auditTrash(ctx, "trash_empty", owner, auditResultSuccess, "volume="+vol+" scope=default")
		return n, nil
	}
	roots, rerr := s.TrashRoots(owner, volumeName)
	if rerr != nil {
		return 0, rerr
	}
	total := 0
	for _, vr := range roots {
		n, err := s.emptyTrashAt(owner, vr.Volume, vr.Root)
		if err != nil {
			s.auditTrash(ctx, "trash_empty", owner, auditResultError, "volume="+vr.Volume)
			return total, err
		}
		total += n
		s.auditTrash(ctx, "trash_empty", owner, auditResultSuccess, "volume="+vr.Volume+" all=true")
	}
	return total, nil
}

// emptyTrashAt 清空给定卷根的 trash 桶（原 EmptyTrash 主体；volumeName 供配额释放同口径）。
func (s *Service) emptyTrashAt(owner, volumeName string, root *storage.Root) (int, error) {
	trashAbs, ok := root.Abs("trash")
	if !ok {
		return 0, nil
	}
	// 两遍扫描：先删主数据文件（失败即中止），再删 meta sidecar；不在内存收集
	// 全量条目（trash 可能很大），保持 O(1) 内存。meta pass 对「主文件仍存在」的
	// 新条目跳过（并发软删可能在上遍结束后写入新的 main+meta 对）。
	removed, err := s.emptyTrashPass(trashAbs, false, owner, volumeName, root)
	if err != nil {
		return removed, err
	}
	n, err := s.emptyTrashPass(trashAbs, true, owner, volumeName, root)
	removed += n
	if err != nil {
		return removed, err
	}
	// 删除后清空可能残留的空目录（分层树剪枝）。
	pruneEmptyTrashDirs(trashAbs)
	return removed, nil
}

// emptyTrashPass 扫描 trash 一遍：wantMeta=false 删主数据条目，true 删 meta sidecar。
func (s *Service) emptyTrashPass(trashAbs string, wantMeta bool, owner, volumeName string, root *storage.Root) (int, error) {
	removed := 0
	werr := filepath.WalkDir(trashAbs, func(absPath string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			if os.IsNotExist(walkErr) {
				return nil
			}
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		isMeta := trashEntryIsMeta(absPath, trashAbs)
		if isMeta != wantMeta {
			return nil
		}
		if isMeta && !trashMetaSafeToDelete(absPath, trashAbs, root) {
			return nil // 主文件仍在/状态不可判定 ⇒ meta 保留待重试（不抢先删）
		}
		rm, werr := s.emptyOneTrashEntry(absPath, d, nil, owner, volumeName, root, trashAbs)
		removed += rm
		return werr
	})
	if werr != nil && !os.IsNotExist(werr) {
		return removed, werr
	}
	return removed, nil
}

// trashMetaSafeToDelete 判断 meta 条目对应主文件是否**已不存在**（才可删 meta）。
func trashMetaSafeToDelete(absPath, trashAbs string, root *storage.Root) bool {
	mainRel := trashMainRelFromMeta(trashEntryRel(trashAbs, absPath))
	if mainRel == "" {
		return true
	}
	_, serr := root.Stat(mainRel)
	return os.IsNotExist(serr)
}

// trashEntryIsMeta 判断 trash 条目是否为 meta sidecar（`<flat>.meta.__deleted__<nano>`）。
func trashEntryIsMeta(absPath, trashAbs string) bool {
	return trashRelIsMeta(trashEntryRel(trashAbs, absPath))
}

// trashRelIsMeta 判断含 trash/ 前缀的条目路径是否为 meta sidecar。
func trashRelIsMeta(trashRel string) bool {
	inner := strings.TrimPrefix(trashRel, trashPrefix)
	before, _, ok := splitTrashEntryTail(inner)
	if !ok {
		return false
	}
	_, isMeta := strings.CutSuffix(before, trashMetaMarker)
	return isMeta
}

// trashMainRelFromMeta 由 meta 条目推导主文件条目（`<flat>.meta.__deleted__<n>` →
// `<flat>.__deleted__<n>`）；形态不符返回空。
func trashMainRelFromMeta(metaRel string) string {
	idx := strings.LastIndex(metaRel, trashDeletedSuffix)
	if idx < 0 {
		return ""
	}
	before, nano := metaRel[:idx], metaRel[idx:]
	if !strings.HasSuffix(before, trashMetaMarker) {
		return ""
	}
	return strings.TrimSuffix(before, trashMetaMarker) + nano
}

// emptyOneTrashEntry 处理 walk 命中的单个路径：目录跳过；文件删条目 + 释放配额 + 清标签。
// 返回 (计为删除的条目数, 错误)：计数口径与 `GET /api/trash` 一致——只数**主文件条目**
// （meta sidecar `<flat>.meta.__deleted__<nano>` 不列、也不计）。
func (s *Service) emptyOneTrashEntry(absPath string, d os.DirEntry, walkErr error, owner, volumeName string, root *storage.Root, trashAbs string) (int, error) {
	if walkErr != nil {
		if os.IsNotExist(walkErr) {
			return 0, nil
		}
		return 0, walkErr
	}
	if d.IsDir() {
		return 0, nil // 目录内容由子条目处理，目录自身由收尾剪枝处理
	}
	entryRel := trashEntryRel(trashAbs, absPath)
	origRel := trashEntryOrigRel(entryRel)
	// 释放量必须与**预留量**同口径（用户可见逻辑长度，非磁盘密文长度）——见
	// trashEntryReleaseSize；删除前先规划（文件仍在故 LogicalSize/足迹可取），
	// 删除成功后再应用，失败不释放。
	release := s.planTrashEntryQuotaRelease(owner, volumeName, root, entryRel)
	if rmErr := root.Remove(entryRel); rmErr != nil && !os.IsNotExist(rmErr) {
		return 0, fmt.Errorf("清空回收站条目 %q 失败: %w", entryRel, rmErr)
	}
	release()
	counted := 0
	if origRel != "" {
		counted = 1 // 不存在也算「不在了」（删除幂等；且该条目已在 walk 快照里）
	}
	// 标签按原 rel 派生（与 trash 条目名不同源）⇒ 主文件删除成功后才清理。
	if origRel != "" {
		s.removeTagsByRel(owner, origRel)
	}
	return counted, nil
}

// pruneEmptyTrashDirs 只删**空目录**（自深向浅），**绝不** RemoveAll。
//
// 为什么不能用 RemoveAll（2026-12-04 竞态审计）：清空回收站是「WalkDir 快照 → 逐条删 →
// 收尾清目录」，期间可能有**并发软删除**把新条目移进同一 trash 桶（快照里没有它，条目名
// 形如 `<flat>.__deleted__<nano>`）。`RemoveAll(trashAbs)` 会把那条**唯一副本**一起删掉——
// 而它的原文件早已被 rename 走 ⇒ 数据永久丢失（用户只是点了「清空回收站」，不涉及这份文件）。
// 用 `os.Remove`：非空返回 ENOTEMPTY ⇒ 停在该层，把并发写入的目录整条保留。
func pruneEmptyTrashDirs(trashAbs string) {
	var dirs []string
	_ = filepath.WalkDir(trashAbs, func(p string, d os.DirEntry, werr error) error { // 只尽力删空目录：少删几个无害
		if werr != nil {
			return nil // 不存在/权限：无可删
		}
		if d.IsDir() {
			dirs = append(dirs, p)
		}
		return nil
	})
	// 自深向浅：先删叶子，父目录才可能变空。
	sort.Slice(dirs, func(i, j int) bool { return len(dirs[i]) > len(dirs[j]) })
	for _, d := range dirs {
		_ = os.Remove(d) // 非空（ENOTEMPTY）⇒ 保留（含并发写入的条目）
	}
}

// trashEntryRel 把 WalkDir 的绝对路径映射为「含 trash/ 前缀的完整条目相对路径」
// （releaseTrashEntryQuota 的 TrimPrefix 契约）。
func trashEntryRel(trashAbs, absPath string) string {
	rel, err := filepath.Rel(trashAbs, absPath)
	if err != nil {
		return trashPrefix + filepath.ToSlash(filepath.Base(absPath))
	}
	return trashPrefix + filepath.ToSlash(rel)
}

// planTrashEntryQuotaRelease 按 trash 条目名还原原 rel 并**规划**配额释放量（B-MAJOR-3）：
// 主条目 `trash/<flat>.__deleted__` → 原 rel=user/...（ReleaseUsage user 桶）；
// meta 条目 `trash/<flat>.meta.__deleted__` → meta/<origRel>.meta（ReleaseUsage meta 桶）。
//
// 返回闭包**只在条目确实删除成功后调用**（删除失败不得先释放，否则重试双放/配额低估）。
// 释放量必须在删除前算（条目此刻仍在 trash 路径：LogicalSize / PhysFootprint 按 rel 索引随迁）；
// 解析失败（flat 编码异常）返回 no-op——配额由 reconcile 自愈。
func (s *Service) planTrashEntryQuotaRelease(owner, volName string, root *storage.Root, entryName string) func() {
	noop := func() {}
	size := trashEntryReleaseSize(root, entryName)
	if size <= 0 || !strings.HasPrefix(entryName, trashPrefix) {
		return noop
	}
	inner := strings.TrimPrefix(entryName, trashPrefix)
	before, _, ok := splitTrashEntryTail(inner)
	if !ok {
		return noop
	}
	// **释放金额与写入/结算同源**（独立复审「释放≠结算」类根治，2026-10-18）：
	// 此前只用公式折算 ⇒ 对 `footprint ≠ 公式` 的卷（secretdata 的 parity + meta pad）
	// **少释放** ⇒ 幽灵占用/假 507。能力缺失/条目不在索引 ⇒ 回落原公式。
	if before0, ok0 := strings.CutSuffix(before, trashMetaMarker); ok0 {
		origRel := unflattenRel(before0)
		mrel := meta.MetaPath(origRel)
		scope := s.rt.quotaScope(owner, mrel)
		if scope == nil {
			return noop
		}
		charge := s.releaseChargeFor(volName, owner, entryName, size)
		if charge <= 0 {
			return noop
		}
		return func() { scope.ReleaseUsage(charge) }
	}
	origRel := unflattenRel(before)
	scope := s.rt.quotaScope(owner, origRel)
	if scope == nil {
		return noop
	}
	charge := s.releaseChargeFor(volName, owner, entryName, physicalCharge(root, size))
	if charge <= 0 {
		return noop
	}
	return func() { scope.ReleaseUsage(charge) }
}

// trashEntryReleaseSize 返回回收站条目应按**用户可见逻辑长度**释放的字节数。
//
// 为什么不能用 `os.Stat(条目).Size()`：at-rest 加密卷上磁盘字节是**密文**（容器头部 + 每分块
// tag/padding 膨胀），而写路径预留、软删保留的配额都是**逻辑长度** ⇒ 按磁盘字节释放会让 owner
// 配额漂移——密文 > 逻辑时**多释放**（配额虚低 → 超限写入通过），反之留幽灵占用（假 507）。
// `Root.LogicalSize` 与写路径同口径（明文长度）。
//
// 取不到（文件已被并发删除、非加密卷路径异常）→ 返回 0 = **宁少放不多放**：释放不足偏向
// 「配额偏高」，可由对账自愈；过度释放会让超限写入通过，属不安全方向。
func trashEntryReleaseSize(root *storage.Root, rel string) int64 {
	if root == nil {
		return 0
	}
	size, err := root.LogicalSize(rel)
	if err != nil || size < 0 {
		return 0
	}
	return size
}

// CleanupTrash 清理过期回收站条目（保留期 ttl；0 = 立即全部清理）。
// 返回清理条数。按 mtime 判定（软删时的 mtime 由 rename 保持）。
// C-MAJOR-2：trash 条目为**分层树**——递归遍历，过期条目（文件）删除 + 释放配额。
func (s *Service) CleanupTrash(ctx context.Context, owner string, ttl time.Duration) (int, error) {
	return s.CleanupTrashIn(ctx, owner, "", false, ttl)
}

// CleanupTrashIn 按卷 TTL 清理（语义同 EmptyTrashIn：volume 指定卷 / all 全部卷 / 皆无 = 默认卷）。
func (s *Service) CleanupTrashIn(ctx context.Context, owner, volumeName string, all bool, ttl time.Duration) (int, error) {
	if volumeName == "" && !all {
		tnt := s.rt.tenantOf(normalizeOwner(owner))
		if tnt == nil || tnt.Root() == nil {
			return 0, nil
		}
		return s.cleanupTrashAt(owner, volumeNameForTenant(s.rt.volSet(), tnt), tnt.Root(), ttl)
	}
	roots, rerr := s.TrashRoots(owner, volumeName)
	if rerr != nil {
		return 0, rerr
	}
	total := 0
	for _, vr := range roots {
		n, err := s.cleanupTrashAt(owner, vr.Volume, vr.Root, ttl)
		if err != nil {
			return total, err
		}
		total += n
	}
	return total, nil
}

// cleanupTrashAt 在给定卷根上做 TTL 清理（原 CleanupTrash 主体）。
// 两遍扫描与 EmptyTrash 同序：先删主数据（过期），再删过期 meta sidecar；元数据删除
// 前置判据 `trashMetaSafeToDelete` 保证主文件仍在时绝不先删 meta（mtime 可不同/删主失败），
// 否则恢复后丢失 sidecar 完整性校验。返回计数只数主条目（与 GET /api/trash 一致）。
func (s *Service) cleanupTrashAt(owner, volumeName string, root *storage.Root, ttl time.Duration) (int, error) {
	trashAbs, ok := root.Abs("trash")
	if !ok {
		return 0, nil
	}
	base := trashCleanupJob{owner: owner, volumeName: volumeName, root: root, trashAbs: trashAbs, ttl: ttl, now: time.Now()}
	mainJob := base
	mainJob.wantMeta = false
	cleaned, err := s.cleanupTrashPass(&mainJob)
	if err != nil {
		return cleaned, err
	}
	metaJob := base
	metaJob.wantMeta = true
	if _, err = s.cleanupTrashPass(&metaJob); err != nil {
		return cleaned, err
	}
	return cleaned, nil
}

// trashCleanupJob 是单遍 TTL 清理的参数集合（S107：避免 Walk 回调参数继续膨胀）。
type trashCleanupJob struct {
	owner, volumeName string
	root              *storage.Root
	trashAbs          string
	ttl               time.Duration
	now               time.Time
	wantMeta          bool
}

// cleanupTrashPass 单遍扫描：wantMeta=false 清理过期主条目，true 清理过期 meta sidecar。
func (s *Service) cleanupTrashPass(j *trashCleanupJob) (int, error) {
	cleaned := 0
	err := filepath.WalkDir(j.trashAbs, s.cleanupTrashWalk(j, &cleaned))
	if err != nil && !os.IsNotExist(err) {
		return cleaned, err
	}
	return cleaned, nil
}

// cleanupTrashWalk 是 CleanupTrash 的 WalkDir 回调（S107 拆分降 gocognit）：过期文件
// 删除 + 释放原 rel 配额（与 EmptyTrash 对称）；目录跳过（内容由子条目处理）。
func (s *Service) cleanupTrashWalk(j *trashCleanupJob, cleaned *int) fs.WalkDirFunc {
	return func(absPath string, d os.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if s.cleanupTrashFile(j, absPath, d) {
			*cleaned++
		}
		return nil
	}
}

// cleanupTrashFile 处理单个 trash 条目并返回是否删除了一条主条目（meta 不计入返回计数）。
func (s *Service) cleanupTrashFile(j *trashCleanupJob, absPath string, d os.DirEntry) bool {
	if d.IsDir() {
		return false
	}
	isMeta := trashEntryIsMeta(absPath, j.trashAbs)
	if isMeta != j.wantMeta {
		return false
	}
	if isMeta && !trashMetaSafeToDelete(absPath, j.trashAbs, j.root) {
		return false // 主文件仍在/状态不可判定 ⇒ meta 保留待重试
	}
	info, err := os.Stat(absPath)
	if err != nil {
		return false
	}
	if j.ttl > 0 && j.now.Sub(info.ModTime()) <= j.ttl {
		return false // 未过期
	}
	entryRel := trashEntryRel(j.trashAbs, absPath)
	release := s.planTrashEntryQuotaRelease(j.owner, j.volumeName, j.root, entryRel)
	if j.root.Remove(entryRel) != nil {
		return false
	}
	release()
	return !isMeta
}

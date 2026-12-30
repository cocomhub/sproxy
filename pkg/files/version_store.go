// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// version_store.go 是文件版本族的**存储侧**：版本 ID 生成、版本文件落盘与删除、
// 跨卷版本目录定位与列举、覆盖写前的版本备份。
//
// 分工（判据）：`/api/versions` 的 HTTP 处理器（list/restore/delete）属**附属 API 面**，
// 留在装配层 `pkg/server`；本文件只承载「存」的部分，装配层经 `Service` 的导出方法消费
// （`SaveVersion` / `ReleaseVersionUsage` / `FindVersionFile` / `CollectVersionEntries` /
// `SaveVersionBeforeOverwrite` / `VersionIDTime`）——版本存储不是能力接口项，故既不设
// `SaveVersion` 接口方法，也不提供 `WithSaveVersion` Option。

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/volume"
)

// 版本 ID 生成器的进程内单调兜底状态。
var (
	versionIDMu   sync.Mutex
	lastVersionID int64
)

// newVersionID 生成新的文件版本 ID：**毫秒时间戳 ×1000 + 3 位随机后缀（0-999），
// 冲突时单调递增兜底**。
//
// 溢出修复：旧实现为 time.Now().UnixNano()*1000 + rand.IntN(1000)。UnixNano()≈1.76e18，
// ×1000 后≈1.76e21，远超 int64 上限 9.22e18 —— 约每 213.5 天回绕一次且符号各半，当前
// 时段生成的 ID 恒为负（客户端/服务端按正数语义消费时不可用）。改用毫秒精度 ×1000 后
// 最大约 1.79e15，远小于 int64 上限，正数可用至约 29 万年。
//
// 唯一性：同一毫秒内提供 1000 个随机后缀槽位。但无节流的连续调用可在同一毫秒内产生
// 远超 1000 次调用（实测 10000 次仅得 1000 个唯一值），故在进程内加锁保证严格单调递增
// ——候选值不前进时取 lastVersionID+1，使高频连续调用下 ID 仍唯一。
//
// 范围界定：lastVersionID 的单调性仅在**本进程内**成立，跨进程或跨重启不保证全局单调；
// 那些场景由「毫秒时间戳 + 随机后缀」本身的低碰撞概率，以及落盘侧
// O_CREATE|O_EXCL（已存在则报错）兜底，不会静默覆盖既有版本。
func newVersionID() int64 {
	id := time.Now().UnixMilli()*1000 + int64(rand.IntN(1000))
	versionIDMu.Lock()
	if id <= lastVersionID {
		id = lastVersionID + 1
	}
	lastVersionID = id
	versionIDMu.Unlock()
	return id
}

// parseVersionID 解析版本目录项名（或请求参数 version_id）为版本 ID。
//
// **领域不变量：version > 0**——版本号在语义上必须为正（见 newVersionID：毫秒时间戳×1000 +
// 随机后缀，恒正）。历史上 `UnixMilli*1000` 之前的纳秒实现会回绕出**非正** ID，那些条目是
// **无效/损坏数据**，本函数一律不承认（既不列出、也不可操作，两侧共用本判据保证一致）。
//
// 同时充当**路径安全闸门**：`ParseInt` base=10 只接受 `[+-]?[0-9]`，含 `/`、`\`、`.`、空白、
// NUL 的形状触发 ErrSyntax、超长触发 ErrRange，故通过本函数的值恒为**单一路径段**，
// 不可能构造出越出 version/<file>/ 子目录的路径（见 FindVersionFile 的构造点）。
func parseVersionID(s string) (int64, bool) {
	id, err := strconv.ParseInt(s, 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

// VersionIDTime 由版本 ID 还原其创建时间。
// 版本 ID = 毫秒时间戳 ×1000 + 3 位随机后缀（见 newVersionID），故 /1000 得毫秒时间戳。
// 历史遗留 ID 均无法可靠还原时间，回落 fallback（调用方传版本文件 mtime）：
//   - 非正 ID：旧纳秒 ×1000 回绕为负；
//   - 正的巨值 ID：旧纳秒 ×1000 回绕为正（约一半概率），/1000 后解码为 ~公元 10500 年。
//
// 导出理由：`/api/versions` 列表处理器（装配层）用它把版本 ID 渲染为 created_at；
// 装配层不再重复 ID↔时间语义。
func VersionIDTime(versionID int64, fallback time.Time) time.Time {
	if versionID <= 0 {
		return fallback
	}
	ts := time.UnixMilli(versionID / 1000)
	// 合理上限：ID 派生时间不应显著超前于当前——拦截上述回绕为正的巨值遗留 ID，
	// 避免把版本显示成遥远的未来时间。
	if ts.After(time.Now().Add(24 * time.Hour)) {
		return fallback
	}
	return ts
}

// SaveVersion 在上传覆盖前保存当前文件版本。
// 返回保存的版本 ID（毫秒时间戳×1000 + 随机后缀，见 newVersionID），如果没有旧文件则返回 0。
// userRel 是相对 user 桶的路径（如 dir/f.txt，无 user/ 前缀）；tnt 为请求者租户。
// 版本文件落 version 桶（version/<userRel>/<id>），checksum key = version/<userRel>/<id>
// （相对租户根，无 owner 前缀，per-tenant store）——消除旧 __version__ 前缀的 R4 碰撞。
//
// 导出理由：本包 SaveVersionBeforeOverwrite（供装配层上传覆盖写调用）与装配层的版本恢复
// （恢复前备份）都调它；版本存储在本包内，故不再是接缝项。
func (s *Service) SaveVersion(ctx context.Context, userRel string, tnt *storage.Tenant, owner string) (int64, error) {
	if tnt == nil || tnt.Root() == nil {
		return 0, fmt.Errorf("保存版本: 租户不可用")
	}
	root := tnt.Root()
	fullRel, ok := tnt.UserRel(userRel)
	if !ok {
		return 0, fmt.Errorf("保存版本: 无效的文件路径: %s", userRel)
	}
	srcInfo, statErr := root.Stat(fullRel)
	if os.IsNotExist(statErr) {
		return 0, nil // 新文件，无需保存版本
	} else if statErr != nil {
		return 0, fmt.Errorf("检查源文件失败: %w", statErr)
	}
	srcSize := srcInfo.Size()
	// 记账口径（与写路径 `settleSize` **同源**）：**卷自报实测足迹优先**——secretdata 的 meta
	// blob pad 与 XOR parity 无法由 Stat/公式推出（其 Stat 只含内容容器）。能力缺失 ⇒ 回落
	// Stat 尺寸（明文/加密本地两口径本就一致）。
	// 版本是源文件的**同内容拷贝**（同卷同内容 ⇒ 同足迹），故预留直接取源文件足迹。
	volName := volumeNameForTenant(s.rt.volSet(), tnt)
	reserveSize := srcSize
	if n, hasFoot := s.physChargeFor(volName, owner, userRel); hasFoot {
		reserveSize = n
	}

	versionID := newVersionID()
	verDir, ok := tnt.FeatureRel("version", userRel)
	if !ok {
		return 0, fmt.Errorf("保存版本: 无效的版本目录路径: %s", userRel)
	}
	if err := root.MkdirAll(verDir, 0o755); err != nil {
		return 0, fmt.Errorf("创建版本目录失败: %w", err)
	}
	verRel := verDir + "/" + strconv.FormatInt(versionID, 10)

	// P5 版本桶配额（双账本 reserve-then-commit，AD-7）：写版本文件前在 owner 全局 version 桶
	// Scope 与 home 卷容量池**同时预留**源文件大小（版本是旧文件拷贝，字节计入 version 桶
	// Scope + 该卷容量池），写入成功后 Commit(actual)；失败/放弃双 Release。任一侧配额不足即
	// 拒绝保存版本（调用方语义与单卷 owner 全局 version Scope 满一致：覆盖写 best-effort 跳过
	// 版本、恢复路径 500 中止）——卷容量对版本字节由预留封顶（T6c 安全②：不再事后 Adjust
	// fail-open，防借版本反复写把卷堆满）。
	// srcSize 来自 Stat（加密卷上已是**物理**长度），而版本文件是源文件的同内容拷贝 ⇒ 物理大小相同
	// ⇒ 预留直接用 srcSize（不再折算）；提交侧 written 是**明文**字节 ⇒ 由 commitVersionQuota 折算。
	scopeRes, poolRes, release, err := s.reserveVersionQuota(ctx, owner, tnt, reserveSize)
	if err != nil {
		return 0, err
	}
	written, err := s.copyVersionFile(root, fullRel, verRel, userRel, owner, release)
	if err != nil {
		return 0, err
	}

	// P5 配额对账：双 Commit(actual)（多预留部分自动归还，预留转 committed）。
	// 提交量按**与写入侧同源**的口径取（版本文件自身路径的卷自报足迹优先）。
	commitVersionQuota(scopeRes, poolRes, s.versionCommitCharge(volName, owner, verRel, root, written))

	// 清理超出上限的旧版本（删除的旧版本按文件大小释放 version 桶 Scope + 卷容量池）。
	s.cleanupOldVersions(userRel, tnt, owner)

	s.rt.logger().Info("文件版本已保存", "file_name", userRel, "version_id", versionID)
	return versionID, nil
}

// reserveVersionQuota 在 version 桶 Scope 与卷容量池**同时预留**版本字节（双账本，
// reserve-then-commit，AD-7）。任一侧配额不足即释放已预留的另一侧并返回错误。返回
// release 供调用方在失败/放弃时双 Release。
func (s *Service) reserveVersionQuota(ctx context.Context, owner string, tnt *storage.Tenant, srcSize int64) (*quota.Reservation, *quota.Reservation, func(), error) {
	pool := volumePoolForTenant(s.rt.volSet(), tnt)
	var scopeRes, poolRes *quota.Reservation
	if scope := s.rt.quotaScope(owner, "version"); scope != nil {
		rr, reserveErr := scope.WaitReserve(ctx, srcSize, s.rt.waitTimeout())
		if reserveErr != nil {
			return nil, nil, nil, fmt.Errorf("保存版本: 存储配额不足: %w", reserveErr)
		}
		scopeRes = rr
	}
	if pool != nil {
		rr, reserveErr := pool.WaitReserve(ctx, srcSize, s.rt.waitTimeout())
		if reserveErr != nil {
			if scopeRes != nil {
				scopeRes.Release()
			}
			return nil, nil, nil, fmt.Errorf("保存版本: 卷容量不足: %w", reserveErr)
		}
		poolRes = rr
	}
	release := func() {
		if scopeRes != nil {
			scopeRes.Release()
		}
		if poolRes != nil {
			poolRes.Release()
		}
	}
	return scopeRes, poolRes, release, nil
}

// copyVersionFile 复制源文件到版本文件（O_EXCL 防覆盖）并流式计算 SHA-256，写入
// checksumStore 后 fsync。失败时删除半成品版本文件并经 release 释放预留配额。
// 保持原顺序：复制 → checksum 记录 → fsync（崩溃时版本不丢，checksum 先行）。
func (s *Service) copyVersionFile(root *storage.Root, fullRel, verRel, userRel, owner string, release func()) (int64, error) {
	// 用户可见语义：加密卷源读**明文**、版本目标写**透明加密**（raw Open/OpenFile 会把
	// 密文版本存进 version 桶，恢复回原 rel 时又写一次明文 ⇒ 版本内容不可用/错位）。
	src, err := root.OpenDecrypted(fullRel)
	if err != nil {
		release()
		return 0, fmt.Errorf("打开源文件失败: %w", err)
	}
	defer src.Close()

	dst, err := root.OpenFileEncrypted(verRel, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		release()
		return 0, fmt.Errorf("创建版本文件失败: %w", err)
	}
	closed := false
	defer func() {
		if !closed {
			_ = dst.Close()
		}
	}()
	cleanup := func() {
		_ = root.Remove(verRel)
		release()
	}

	// 流式计算 checksum：一边复制一边计算 SHA-256，避免重复读取。
	// 审查 #9 结论（勿再分析）：此处是**单遍**复制+哈希（io.MultiWriter），并无
	// "先哈希再复制"的重复读取；old 文件 checksum 记录须独立重算（旧版本删过
	// checksum，store 中无可靠值），新文件由上传方提供 expectedChecksum 校验。
	// 无重复哈希可省，维持现状。
	hasher := sha256.New()
	multiWriter := io.MultiWriter(dst, hasher)
	written, err := io.Copy(multiWriter, src)
	if err != nil {
		cleanup()
		return 0, fmt.Errorf("复制版本文件失败: %w", err)
	}
	checksum := hex.EncodeToString(hasher.Sum(nil))

	// 显式 fsync + close 版本文件，确保崩溃时不会丢失已保存的版本；两者都成功后才写
	// checksumStore——否则 Sync/Close 失败会删除半成品文件，却留下一个指向不存在版本的
	// checksum 记录（陈旧台账）。
	if serr := syncVersionOutput(dst); serr != nil {
		cleanup()
		return 0, fmt.Errorf("同步版本文件失败: %w", serr)
	}
	if cerr := dst.Close(); cerr != nil {
		cleanup()
		return 0, fmt.Errorf("关闭版本文件失败: %w", cerr)
	}
	closed = true

	// 写入 checksumStore（per-tenant store，key = version/<userRel>/<id>，无 owner 前缀）
	if cs := s.rt.checksumStore(owner); cs != nil {
		cs.Set(verRel, checksum)
	} else {
		s.rt.logger().Warn("per-tenant checksum store 不可用，跳过版本 checksum 记录", "file_name", userRel)
	}
	return written, nil
}

// syncVersionOutput fsync 可同步的写入端；不支持 Sync 视为成功（内存/包装写端）。
// 单独抽出以便测试失败原因不被旧代码里的 `err`（上一步 io.Copy 的 nil）吞掉。
func syncVersionOutput(w io.Writer) error {
	if syncer, ok := w.(interface{ Sync() error }); ok {
		return syncer.Sync()
	}
	return nil
}

// commitVersionQuota 写盘成功后按实际字节双 Commit（多预留部分自动归还，预留转 committed）。
// charge 由调用方按**与写路径同源**的口径算好（`Service.versionCommitCharge`：卷自报足迹优先、
// 公式回落）——本函数**不再折算**：折算只允许发生在单一入口，否则「谁折算了」不可知 ⇒
// 双重折算（过度释放/幽灵占用）或漏折算（配额虚低 ⇒ 超限写入通过）都是静默错。
func commitVersionQuota(scopeRes, poolRes *quota.Reservation, charge int64) {
	if scopeRes != nil {
		scopeRes.Commit(charge)
	}
	if poolRes != nil {
		poolRes.Commit(charge)
	}
}

// versionCommitCharge 返回版本文件提交时应记账的字节（口径与写路径 `settleSize` 同源）：
// ① 卷自报实测足迹（版本文件**自身路径**——与预留同源、与释放同源）；② 回落公式折算。
func (s *Service) versionCommitCharge(volName, owner, remotePath string, root *storage.Root, written int64) int64 {
	if n, ok := s.physChargeFor(volName, owner, remotePath); ok {
		return n
	}
	return physicalCharge(root, written)
}

// ReleaseChargeFor 返回对象在**释放时**应归还的记账字节：卷自报**实测足迹**优先（与写入/结算
// `settleSize` 同源），能力缺失/对象不可测 ⇒ 回落 fallback。
//
// **装配层必须在删除/改名之前调用**（对象存在 ⇒ 足迹可测）——否则对 `footprint ≠ 公式` 的卷
// （secretdata 的 parity + meta pad）会**少释放** ⇒ 幽灵占用/假 507（独立复审「释放≠结算」类
// 根治，2026-10-18：pkg/server 的版本删除/回收清理此前直接用 `root.Stat` 尺寸）。
func (s *Service) ReleaseChargeFor(tnt *storage.Tenant, owner, rel string, fallback int64) int64 {
	return s.releaseChargeFor(volumeNameForTenant(s.rt.volSet(), tnt), owner, rel, fallback)
}

// ReleaseVersionUsage 释放 version 桶 Scope 中已确认占用的版本文件字节（P5）。
// 删除版本文件后按删除前 stat 的文件大小释放，避免 version 桶 committed 虚高
// 依赖周期扫描自愈。tnt 为版本文件所在卷租户——版本字节同时释放所在卷容量池
// （T6c 发现-3 双账本，与 SaveVersion 写侧 Adjust 对称）。size<=0 时为空操作。
func (s *Service) ReleaseVersionUsage(tnt *storage.Tenant, owner string, size int64) {
	if size <= 0 {
		return
	}
	// size 由调用方从版本文件 Stat 取得（加密卷上已是**物理**长度）⇒ 与写入侧物理口径一致，
	// **不再折算**（折算会双重计数）。
	if scope := s.rt.quotaScope(owner, "version"); scope != nil {
		scope.ReleaseUsage(size)
	}
	if pool := volumePoolForTenant(s.rt.volSet(), tnt); pool != nil {
		pool.ReleaseCommitted(size)
	}
}

// cleanupOldVersions 删除超出 max_versions 的旧版本，以及超过保留期（versioning.retention）
// 的过期版本。userRel 为相对 user 桶的路径；版本文件在 version/<userRel>/ 目录下。
// P5：删除的旧版本按文件大小释放 version 桶 Scope（不依赖周期扫描自愈）。
//
// 双维顺序（写路径被动清理）：先按保留期删过期版本（retention<=0 跳过），再按 max_versions
// 截断（<=0 跳过）——两维互不替代：保留期回收长时间无写入文件的历史版本，上限防单文件
// 版本数无限膨胀。删除走与上限截断同一路径（root.Remove + ReleaseVersionUsage）。
func (s *Service) cleanupOldVersions(userRel string, tnt *storage.Tenant, owner string) {
	maxVersions := s.rt.versioningMaxVersions()
	retention := s.rt.versioningRetention()
	if maxVersions <= 0 && retention <= 0 {
		return
	}
	if tnt == nil || tnt.Root() == nil {
		return
	}
	root := tnt.Root()
	verDir, ok := tnt.FeatureRel("version", userRel)
	if !ok {
		return
	}
	entries, ok := s.readVersionDirEntries(root, verDir)
	if !ok {
		return
	}

	// 按文件名（版本 ID 为单调递增数值）排序，删除最旧的
	// 使用 ParseInt 解析为 int64 后做数值比较，消除字符串字典序与数值序不一致的隐患。
	// 使用 SliceStable 保持相等元素的原始顺序，避免排序不稳定带来的不确定性。
	sort.SliceStable(entries, func(i, j int) bool { return versionEntryIDLess(entries[i].Name(), entries[j].Name()) })

	// 第一维：保留期清理（retention>0 时启用）。版本 ID = 毫秒时间戳×1000+随机后缀，
	// VersionIDTime 还原创建时间；早于 cutoff 的视为过期删除。
	// 非正/巨值（历史回绕遗留）由 VersionIDTime 回落 fallback（零值）——早于任何 cutoff，
	// 落入删除集合（损坏数据不占保留名额，与 CollectVersionEntries 的过滤语义互补）。
	if retention > 0 {
		entries = s.cleanupVersionsByRetention(entries, verDir, root, tnt, owner, retention)
		if len(entries) == 0 {
			return
		}
	}

	// 第二维：上限截断（原有逻辑）。entries 已按 ID 升序，删除最旧的多余部分。
	s.truncateVersionsByMax(entries, verDir, root, tnt, owner, maxVersions)
}

// readVersionDirEntries 读取版本目录项（边界说明见 cleanupOldVersions：Abs 派生后由
// os.ReadDir 直接访问，不经 os.Root 防护；verDir 由租户派生，非攻击者可控）。
//
// **只返回常规文件**：版本目录项恒为版本 blob（`<id>` 文件）；子目录属于**更深层 rel** 的
// 版本目录（分层嵌套布局 `version/<rel>/<id>`，rel 可含 '/'，故 `version/<rel>` 下可同时
// 存在更深的子目录），不是本目录的版本项——纳入会被当作「非法条目」误判（尝试删除上级
// 目录）并挤占 max_versions 名额。更深的版本由各自的 rel 单独清理（见 VersionDirs 递归枚举）。
func (s *Service) readVersionDirEntries(root *storage.Root, verDir string) ([]os.DirEntry, bool) {
	abs, ok := root.Abs(verDir)
	if !ok {
		return nil, false
	}
	entries, err := os.ReadDir(abs)
	if err != nil {
		return nil, false
	}
	files := entries[:0]
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		files = append(files, e)
	}
	return files, true
}

// versionEntryIDLess 按版本 ID 数值序比较两个目录项名（ParseInt 失败项排后）。
func versionEntryIDLess(a, b string) bool {
	vi, erri := strconv.ParseInt(a, 10, 64)
	vj, errj := strconv.ParseInt(b, 10, 64)
	if erri != nil && errj != nil {
		return false
	}
	if erri != nil {
		return false
	}
	if errj != nil {
		return true
	}
	return vi < vj
}

// cleanupVersionsByRetention 删除任一 hint 目录项（非正/巨值或早于 cutoff 的过期版本），
// 返回剩余条目；损坏数据不占保留名额（与 CollectVersionEntries 过滤语义互补）。
func (s *Service) cleanupVersionsByRetention(entries []os.DirEntry, verDir string, root *storage.Root, tnt *storage.Tenant, owner string, retention time.Duration) []os.DirEntry {
	cutoff := time.Now().Add(-retention)
	kept := entries[:0]
	for _, e := range entries {
		vid, valid := parseVersionID(e.Name())
		if !valid || VersionIDTime(vid, time.Time{}).Before(cutoff) {
			s.removeVersionEntry(verDir, root, e.Name(), tnt, owner)
			continue
		}
		kept = append(kept, e)
	}
	return kept
}

// truncateVersionsByMax 删除超出 maxVersions 的最旧版本（entries 已按 ID 升序）。
func (s *Service) truncateVersionsByMax(entries []os.DirEntry, verDir string, root *storage.Root, tnt *storage.Tenant, owner string, maxVersions int) {
	if maxVersions > 0 && len(entries) > maxVersions {
		excess := len(entries) - maxVersions
		for i := range excess {
			s.removeVersionEntry(verDir, root, entries[i].Name(), tnt, owner)
		}
	}
}

// removeVersionEntry 删除一个版本目录项并释放其配额占用（P5）。
// 删除前记录文件大小，删除后释放 version 桶 Scope 与所在卷容量池（ReleaseVersionUsage）。
func (s *Service) removeVersionEntry(verDir string, root *storage.Root, name string, tnt *storage.Tenant, owner string) {
	delRel := verDir + "/" + name
	var delSize int64
	if info, sErr := root.Stat(delRel); sErr == nil {
		delSize = info.Size()
	}
	// 释放口径必须与**提交同源**（见 versionCommitCharge）：卷自报实测足迹优先——否则
	// secretdata 卷提交按足迹、释放按 Stat/公式 ⇒ 每次版本回收都泄漏 (足迹 − 公式) 的幽灵占用。
	// 仍在 `root.Remove` **之前**取（对象存在 ⇒ 足迹可测）。
	if n, ok := s.physChargeFor(volumeNameForTenant(s.rt.volSet(), tnt), owner, delRel); ok {
		delSize = n
	}
	if err := root.Remove(delRel); err != nil {
		s.rt.logger().Warn("删除旧版本文件失败", "path", delRel, "error", err)
		return
	}
	// 与版本删除 API 同口径：版本文件删除后清理 checksum 台账，否则 GC 每次回收都残留
	// 一条指向不存在版本的 key（长期运行会让 checksum store 只增不减）。
	if cs := s.rt.checksumStore(owner); cs != nil {
		cs.Delete(delRel)
	}
	s.ReleaseVersionUsage(tnt, owner, delSize)
}

// VersionLocation 是一次版本定位结果：版本（目录）所在卷名 + 该卷上 owner 租户。
// VolumeName 空 = 旧装配路径（VolSet 未装配，唯一根无卷语义）。
type VersionLocation struct {
	VolumeName string
	Tenant     *storage.Tenant
}

// versionDirLocations 返回 owner 视图内**存在** version/<remotePath> 目录的卷位置（卷声明序，
// 默认卷在前）。跨卷版本可见性（A2-D）：文件被跨卷 move 到别的卷后，其版本仍留在原卷——
// 此处不再只认「user 文件的 home 卷」，而是扫描 owner 视图各卷的版本目录，使 list/restore/
// delete 在文件位于任意卷时都可用（版本字节不迁移、配额仍计在原卷池 + owner 全局）。
//
// ACL（AD-6）：仅 owner 视图内卷参与扫描，默认卷被排除则不列（不泄无权卷版本）。
// 只读：先以卷根 Stat 探测版本目录，存在才经接缝 VolumeTenant 取租户（目录已在 →
// MkdirAll 空操作，GET 不会凭空创建租户目录）。
// VolSet 未装配（旧装配单卷唯一根）：直接返回默认租户（唯一根，零回归）。
func (s *Service) versionDirLocations(owner, remotePath string) []*VersionLocation {
	owner = normalizeOwner(owner)
	baseTnt := s.rt.tenantOf(owner)
	if baseTnt == nil || baseTnt.Root() == nil {
		return nil
	}
	verDir, ok := baseTnt.FeatureRel("version", remotePath)
	if !ok {
		return nil
	}
	if s.rt.volSet() == nil {
		return []*VersionLocation{{Tenant: baseTnt}}
	}
	var out []*VersionLocation
	for _, v := range volume.AllowedVolumes(s.rt.volSet().All(), owner) {
		rt := s.volRoot(v.Owner, v.Name)
		if rt == nil {
			continue
		}
		// 卷根下路径 = <owner>/<功能桶 rel>（verDir 是租户根相对路径）。
		if _, err := rt.Stat(owner + "/" + verDir); err != nil {
			continue // 该卷无此版本目录（正常：版本随文件原卷）
		}
		tnt := s.rt.volumeTenant(v.Name, owner)
		if tnt == nil || tnt.Root() == nil {
			continue
		}
		out = append(out, &VersionLocation{VolumeName: v.Name, Tenant: tnt})
	}
	return out
}

// FindVersionFile 跨卷定位 version/<remotePath>/<versionIDStr>（owner 视图，卷声明序默认卷优先）。
// 返回版本文件所在位置、其相对卷根的 rel 与文件信息；未命中 found=false；stat 非「不存在」错误
// （权限/IO）→ err 非空（调用方 500 fail-closed，不把探测失败当「版本不存在」）。
// 同一 version id 若异常地出现在多卷，首次命中（默认卷优先）胜出（版本文件不跨卷复制，
// 正常不可达；见 A2-D 报告）。
//
// **前置条件**：`remotePath` 须由调用方先**校验**（装配层侧为 `pathguard.ValidateFilePath`，
// 拒 `..`/绝对路径/空字节等）——本函数**不重复校验** `remotePath`，只校验 `versionIDStr`。
// 该函数是新导出面，调用方不得把未校验的用户输入直接传进来。
//
// **versionIDStr 必须通过 `parseVersionID`**（十进制整数 **且 > 0**）：用它拼出的 verRel
// （verDir + "/" + <规范化 id>）若来自未经校验的输入，`"../../meta/x"` 会越出 version/<file>/
// 子目录落到**同租户**的其它桶（os.Root 只保证不逃出**租户根**，不保证不越出子目录）——
// 读侧可把该文件拷回 user/ 桶下载，删侧直接 Remove，绕过 /delete 的 checksum 门禁。
//
// 两道拒绝各自独立、都要保留：① `ParseInt` 失败（非十进制/含分隔符/空白/NUL/超长）——
// **路径安全闸门**；② `id <= 0`——**领域不变量**（version 必须为正，非正值是历史回绕产出的
// 无效数据，不是"可以通融的限制"）。被拒形态与「版本不存在」走**同一条** not-found 路径（404）。
//
// **路径段由解析出的 id 生成**（`strconv.FormatInt(id, 10)`），**不拼接已校验的原始字符串**
// ——"不要验证、要构造"：输入只用于**解析**，落盘路径只由**生成值**构成。由此得到的实际保证
// （**不含任何"恒"字面上的夸大**）：
//
//   - **可操作 ⟹ 列出**：命中的目录项名必为规范形态 `FormatInt(id)`，`CollectVersionEntries`
//     用同一 `parseVersionID` 解析它必得同一 id ⇒ 该条目必被列出；
//   - **列出 ⟹ 可操作**：对**规范命名**（写侧 `SaveVersion` 唯一产出的形态）精确成立；
//     对盘上被外部篡改的**非规范名**（`+5`、`007` 这类服务端从不写出的名字）**不成立**——
//     列表会按解析出的 id 报告该条目，而本函数只按规范名定位。这是刻意的取舍：**服务端只对
//     自己生成的路径段动手**，不因为盘上有个畸形名就去访问它。
func (s *Service) FindVersionFile(owner, remotePath, versionIDStr string) (*VersionLocation, string, os.FileInfo, bool, error) {
	verID, valid := parseVersionID(versionIDStr)
	if !valid {
		return nil, "", nil, false, nil
	}
	verName := strconv.FormatInt(verID, 10)
	for _, loc := range s.versionDirLocations(owner, remotePath) {
		verDir, ok := loc.Tenant.FeatureRel("version", remotePath)
		if !ok {
			continue
		}
		verRel := verDir + "/" + verName
		info, err := loc.Tenant.Root().Stat(verRel)
		if err == nil {
			return loc, verRel, info, true, nil
		}
		if !os.IsNotExist(err) {
			return nil, "", nil, false, fmt.Errorf("stat 版本文件失败（卷 %q）: %w", loc.VolumeName, err)
		}
	}
	return nil, "", nil, false, nil
}

// VersionEntry 是合并列表中的一个版本条目：版本 ID + 目录项原始名（checksum key 用）+ 文件信息。
type VersionEntry struct {
	VersionID int64
	Name      string
	Info      os.FileInfo
	// LogicalSize 是用户可见（明文）长度；HasLogicalSize=false 表示未填充（回落 Info.Size）。
	// 加密卷上 Info.Size() 是密文物理长度（含分块头/tag），列表/配额展示必须用 LogicalSize。
	LogicalSize    int64
	HasLogicalSize bool
}

// CollectVersionEntries 合并 owner 各卷 version/<remotePath> 目录条目（卷声明序 + 各卷
// ReadDir 名序）。**只承认 `parseVersionID` 通过的条目**（十进制且 > 0）：非十进制（损坏名）
// 与 **<= 0**（历史回绕产物）一律跳过——后者是无效数据，不应出现在列表里，也不可 restore/delete
// （操作侧同判据）。同一 version id 重复（异常）时首次命中胜出。
// ReadDir 遇「目录不存在」（IsNotExist，路径被并发删除/从不存在的探查残留）→ 按空目录跳过；
// 其它错误（权限/IO）→ 返回错误（调用方 500 fail-closed，不把「读不到」当「无版本」静默给空列表）。
//
// **前置条件**：`remotePath` 须由调用方先**校验**（装配层侧为 `pathguard.ValidateFilePath`）——
// 本函数**不重复校验**它。这与"本函数用 `parseVersionID` 过滤目录项**名**"是两件事：
// 前者是**调用方对请求输入的职责**，后者是本函数对**磁盘内容**的自我防护（盘上的名字不由
// 请求方决定，故必须自己过滤）。
func (s *Service) CollectVersionEntries(owner, remotePath string) ([]VersionEntry, error) {
	return s.collectVersionEntries(owner, remotePath, "")
}

// CollectVersionEntriesForVolume 仅收集**指定卷**上的 version/<remotePath> 目录条目
// （卷级 retention 必须只看本卷：旧实现合并全部可见卷条目，会用本卷租户去删其它卷的
// 版本名，且其它卷目录读取失败会阻塞本卷清理）。
func (s *Service) CollectVersionEntriesForVolume(owner, remotePath, volumeName string) ([]VersionEntry, error) {
	return s.collectVersionEntries(owner, remotePath, volumeName)
}

// collectVersionEntries 是合并/按卷版本条目收集的统一实现（volumeName 空 = 合并全部卷）。
func (s *Service) collectVersionEntries(owner, remotePath, volumeName string) ([]VersionEntry, error) {
	var out []VersionEntry
	seen := make(map[int64]bool)
	for _, loc := range s.versionDirLocations(owner, remotePath) {
		// 单卷视图必须按卷过滤；旧装配（VolSet 未装配）loc.VolumeName 为空表示唯一根，放行。
		if volumeName != "" && loc.VolumeName != "" && loc.VolumeName != volumeName {
			continue
		}
		entries, err := collectVolumeVersionEntries(loc, remotePath, seen)
		if err != nil {
			return nil, err
		}
		out = append(out, entries...)
	}
	return out, nil
}

// collectVolumeVersionEntries 读取单个卷 version/<remotePath> 目录的全部有效条目
// （parseVersionID 过滤 + seen 去重；同一 version id 重复时首次命中胜出）。目录不存在
// （IsNotExist，路径被并发删除/从不存在的探查残留）→ 空；其它错误（权限/IO）→ 返回错误
// （调用方 500 fail-closed，不把「读不到」当「无版本」静默给空列表）。
func collectVolumeVersionEntries(loc *VersionLocation, remotePath string, seen map[int64]bool) ([]VersionEntry, error) {
	verDir, ok := loc.Tenant.FeatureRel("version", remotePath)
	if !ok {
		return nil, nil
	}
	// 边界：同 cleanupOldVersions——Abs 派生后由 os.ReadDir 直接访问，不经 os.Root 的符号
	// 链接防护；verDir 由租户句柄派生（非攻击者可控），故当前无可利用面。
	abs, ok := loc.Tenant.Root().Abs(verDir)
	if !ok {
		return nil, nil
	}
	dirEntries, err := os.ReadDir(abs)
	if os.IsNotExist(err) {
		return nil, nil // 目录不存在 → 空目录（容忍「Stat 之后被删」竞态；VolSet 未装配旧装配 Get 不退化 500）
	}
	if err != nil {
		return nil, fmt.Errorf("读取卷 %q 版本目录失败: %w", loc.VolumeName, err)
	}
	var out []VersionEntry
	for _, e := range dirEntries {
		versionID, ok := parseVersionID(e.Name())
		if !ok || seen[versionID] {
			continue
		}
		info, ierr := e.Info()
		if ierr != nil {
			continue
		}
		seen[versionID] = true
		ve := VersionEntry{VersionID: versionID, Name: e.Name(), Info: info}
		if n, lerr := loc.Tenant.Root().LogicalSize(verDir + "/" + e.Name()); lerr == nil && n >= 0 {
			ve.LogicalSize, ve.HasLogicalSize = n, true
		}
		out = append(out, ve)
	}
	return out, nil
}

// SaveVersionBeforeOverwrite 在文件即将被覆盖前保存旧版本。
// 在 upload handler 中调用，如果版本管理启用则保存当前版本。tnt 为旧文件实际所在卷的租户
// （覆盖写 stay-home 定位后的 home 卷；单卷 = 默认租户）。version/ 桶随 user/ 文件同卷（AD-5）。
func (s *Service) SaveVersionBeforeOverwrite(r *http.Request, remotePath string, tnt *storage.Tenant) {
	s.saveVersionBeforeOverwrite(r.Context(), s.rt.actorOf(r), remotePath, tnt)
}

// saveVersionBeforeOverwrite 是 owner **显式**的域内实现：写面域操作（WriteFile）不需要
// HTTP 请求，只需 owner。保留上面的 request 形状包装以兼容既有调用方（装配层与测试）。
func (s *Service) saveVersionBeforeOverwrite(ctx context.Context, owner, remotePath string, tnt *storage.Tenant) {
	if !s.rt.versioningEnabled() {
		return
	}
	if tnt == nil || tnt.Root() == nil {
		s.rt.logger().Warn("saveVersionBeforeOverwrite: 租户不可用", "remote_path", remotePath)
		return
	}
	fullRel, ok := tnt.UserRel(remotePath)
	if !ok {
		s.rt.logger().Warn("saveVersionBeforeOverwrite: 无效路径", "remote_path", remotePath)
		return
	}
	if _, err := tnt.Root().Stat(fullRel); err != nil {
		if os.IsNotExist(err) {
			return
		}
		s.rt.logger().Warn("saveVersionBeforeOverwrite: 检查文件失败", "remote_path", remotePath, "error", err)
		return
	}
	userRel := strings.TrimPrefix(fullRel, tnt.UserRoot()+"/")
	if _, err := s.SaveVersion(ctx, userRel, tnt, owner); err != nil {
		s.rt.logger().Warn("保存文件版本失败", "file_name", remotePath, "error", err)
	}
}

// volumeNameForTenant 委托 `pkg/volume` 的**唯一实现**（2026-12-09 收敛：此前 pkg/files 与 pkg/server
// 各有逐字同构的定位循环，靠源码体断言守卫）。
func volumeNameForTenant(vs VolumeSet, tnt *storage.Tenant) string {
	return volume.VolumeForTenant(vs, tnt)
}

// volumePoolForTenant 委托 `pkg/volume` 的**唯一实现**（2026-12-09 收敛：此前 pkg/files 与 pkg/server
// 各有逐字同构的定位循环，靠源码体断言守卫）。
func volumePoolForTenant(vs VolumeSet, tnt *storage.Tenant) *quota.Pool {
	return volume.PoolForTenant(vs, tnt)
}

// GCExpiredVersions 对单个 version/<rel> 目录执行保留期清理（仅保留期维度；上限截断仍随
// 写入路径被动执行）。retention<=0 或目录不存在时为空操作。供装配层整仓周期 GC 调用。
func (s *Service) GCExpiredVersions(owner, rel string) {
	if s.rt.versioningRetention() <= 0 {
		return
	}
	baseTnt := s.rt.tenantOf(owner)
	if baseTnt == nil || baseTnt.Root() == nil {
		return
	}
	for _, loc := range s.versionDirLocations(owner, rel) {
		s.cleanupOldVersions(rel, loc.Tenant, owner)
	}
}

// VersionDir 是一次版本目录扫描结果：owner + 相对 user 桶的 rel（供整仓 GC 逐目录清理）。
type VersionDir struct {
	Owner string
	Rel   string
}

// VersionDirs 返回 owner 视图各卷中**存在** version/<rel> 目录的全部 rel 列表（跨卷同 rel
// 只报一次）。实现：先取默认卷租户的 version 桶根，**递归**枚举其下每个真实版本目录的 rel，
// 对每个 rel 用 versionDirLocations 确认跨卷存在性并入列。供装配层整仓周期 GC 枚举。
//
// **为何递归**：版本桶是分层嵌套布局（`version/<rel>/<id>`，rel 为相对 user 桶的文件路径，
// 可含 '/'，见 SaveVersion 的 `FeatureRel("version", userRel)`）。故「version 桶顶层条目名」
// 只是 rel 的**第一段**——只列顶层会把子目录内文件的版本目录整片漏掉，使保留期 GC 对其
// 永不收敛（版本无限累积）。递归枚举由 VersionDirRels 完成（纯容器目录不入列）。
func (s *Service) VersionDirs(owner string) []VersionDir {
	owner = normalizeOwner(owner)
	vs := s.rt.volSet()
	if vs == nil {
		// 旧装配（单卷唯一根）：只扫默认租户根。
		baseTnt := s.rt.tenantOf(owner)
		if baseTnt == nil || baseTnt.Root() == nil {
			return nil
		}
		return s.appendVersionDirsFromTenant(owner, baseTnt, map[string]bool{}, nil)
	}
	var out []VersionDir
	seen := map[string]bool{}
	for _, v := range volume.AllowedVolumes(vs.All(), owner) {
		// 版本桶只在本地根形态卷上（外部卷无本地 version 目录）。
		if s.volRoot(v.Owner, v.Name) == nil {
			continue
		}
		tnt := s.rt.volumeTenant(v.Name, owner)
		if tnt == nil || tnt.Root() == nil {
			continue
		}
		out = s.appendVersionDirsFromTenant(owner, tnt, seen, out)
	}
	return out
}

// appendVersionDirsFromTenant 枚举该租户根 version 桶下的全部真实版本目录（按 rel 去重）。
func (s *Service) appendVersionDirsFromTenant(owner string, tnt *storage.Tenant, seen map[string]bool, out []VersionDir) []VersionDir {
	verBucket, ok := tnt.FeatureRel("version", "")
	if !ok {
		return out
	}
	abs, ok := tnt.Root().Abs(verBucket)
	if !ok {
		return out
	}
	rels, err := VersionDirRels(abs)
	if err != nil {
		if os.IsNotExist(err) {
			return out
		}
		s.rt.logger().Warn("读取版本桶失败", "owner", owner, "error", err)
		return out
	}
	for _, rel := range rels {
		if seen[rel] {
			continue
		}
		seen[rel] = true
		out = append(out, VersionDir{Owner: owner, Rel: rel})
	}
	return out
}

// VersionOwners 返回 owner 视图各本地卷根下全部可见租户名（并集，排序去重）。
// 全局版本 GC 需要跨卷 owner 发现：只在非默认卷落盘的 owner 不在默认卷根 ListOwners 中。
func (s *Service) VersionOwners() []string {
	vs := s.rt.volSet()
	if vs == nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, v := range vs.All() {
		root := s.volRoot(v.Owner, v.Name)
		if root == nil {
			continue
		}
		for _, owner := range storage.ListOwners(root) {
			if !seen[owner] {
				seen[owner] = true
				out = append(out, owner)
			}
		}
	}
	sort.Strings(out)
	return out
}

// VersionDirRels 递归枚举版本桶（abs = <租户根>/version 的绝对路径）下每个**真实版本目录**
// 相对桶根的路径（rel，可含 '/'，如 "dir/f.txt"）。
//
// 判定「真实版本目录」＝该目录**直接**含至少一个非目录条目（版本 blob 恒为文件，见
// readVersionDirEntries）。纯容器目录（只含子目录，即更深层 rel 的中间层，如
// `version/dir` 只装着 `dir/f.txt` 的版本目录）不是版本目录，不入列。损坏的历史条目
// （非正/巨值 ID）仍是常规文件 ⇒ 所在目录照常入列，由保留期清理收口。
//
// 容错：桶根不可读时返回错误（调用方判定不存在/权限）；**子目录**不可读（权限/并发竞态）
// 只跳过该子树，不阻断整仓 GC。
//
// 导出理由：整仓 GC（`VersionDirs`）与卷级 retention（`pkg/server`）都需要「递归枚举版本
// 目录」——单一实现，避免两处语义漂移（此前两处各自「只列顶层」，对分层嵌套布局同时失效）。
func VersionDirRels(abs string) ([]string, error) {
	var out []string
	if err := walkVersionDirRels(abs, "", &out); err != nil {
		return nil, err
	}
	return out, nil
}

// walkVersionDirRels 递归枚举 dir（对应相对桶根的 rel）下的真实版本目录，追加到 out。
// rel=="" 表示桶根：其不可读即返回错误（调用方判定不存在/权限）；更深层子目录不可读
// （权限/并发竞态）只跳过该子树，不阻断整仓 GC（返回 nil）。
func walkVersionDirRels(dir, rel string, out *[]string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if rel == "" {
			return err
		}
		return nil
	}
	if rel != "" && hasRegularFile(entries) {
		*out = append(*out, rel)
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if err := walkVersionDirRels(filepath.Join(dir, e.Name()), path.Join(rel, e.Name()), out); err != nil {
			return err
		}
	}
	return nil
}

// hasRegularFile 报告目录项中是否存在**非目录**条目（版本 blob 恒为文件）。
func hasRegularFile(entries []os.DirEntry) bool {
	for _, e := range entries {
		if !e.IsDir() {
			return true
		}
	}
	return false
}

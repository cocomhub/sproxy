// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

import (
	"bytes"
	"context" //nolint:gosec // 密文块 md5（baidupcs ETag 复核/秒传基准），非安全用途
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// ---- sync.FS 接口 ----

// splitDirPrefix 把 rel 规范化为目录前缀（含尾部 /；根为 ""）。
func splitDirPrefix(rel string) string {
	p := strings.Trim(rel, "/")
	if p == "" {
		return ""
	}
	return p + "/"
}

// entryOf 构造逻辑条目（正斜杠相对路径）。
// entryOf 构造一个条目。mtime 是**逻辑层原始 mtime（UnixNano）**——上层
// pkg/server/files_service 直接把它当 ModTime（`list --json`/`meta` 的 mod_time 来源），
// 不填会让加密卷的 mod_time 恒为 0（P2 修复，2026-10-18）。
// 目录条目暂不携带 mtime（目录 mtime 不在内存索引 dirs 集合里，属已知残余，见 ListDir 注释）。
func entryOf(rel, seg string, size, mtime int64, isDir bool) syncpkg.Entry {
	p := path.Join(rel, seg)
	return syncpkg.Entry{Name: seg, Path: p, Size: size, MTime: mtime, IsDir: isDir}
}

// entryOfChecked 构造**带整文件 SHA-256** 的逻辑文件条目（S2，2026-10-27）：从 index 的加密
// meta 直接取 `Original.SHA256`（纯内存字段，O(1)、零额外 I/O）——让 secretdata 卷的**列举**
// 也能直接带 checksum。此前 ExternalList 填充的 FileInfo.Checksum 恒空 ⇒ Web UI 行
// data-checksum 为空 ⇒ 前端必须每次 HEAD stat 兜底（n 次往返）。
//
// checksum 是「内容寻址派生值」（设计文档 A 类）：本进程写/删会同步更新内存 meta ⇒ 与对象
// 内容强一致；外部侧改动由 loadIndex 语义 + 文档约束覆盖（见 docs/archive/
// 2026-10-27-remote-derived-state-cache.md §6）。目录条目不携带 checksum（目录无哈希）。
func entryOfChecked(rel, seg string, e *metaEntry) syncpkg.Entry {
	ent := entryOf(rel, seg, e.size, e.mtime, false)
	// 热字段优先（快照已携带，无需加载冷结构 meta）。
	if ck := e.hotOrigSHA256(); ck != "" {
		ent.Checksum = ck
		ent.ChecksumType = "sha256"
		ent.Checksums = map[string]string{"sha256": ent.Checksum}
	}
	return ent
}

// ListDir 列出逻辑 rel 目录下的直接子项（透明子目录可发现/进入）。
// 索引只存完整逻辑路径文件键；这里对每个路径把下一段作为子项聚合，
// 跨段前缀呈现为目录条目（审查 F-2：ListDir 永不返回子目录）。
// collectChildSegmentsChecked 聚合子条目：**目录集合优先**（`dirs` 是真实目录的事实源），再用
// index（文件键首段）补齐——**按名字跨源去重**。文件条目经 entryOfChecked 携带整文件
// SHA-256（S2，2026-10-27：secretdata 列表直接给 checksum，消除 ExternalList 的 A 类产出
// 缺口）；目录条目不携带 checksum（目录无哈希）。
//
// 为什么必须跨源去重（用户实测 2026-10-14：secretdata 卷 `list 1/` 输出两个 `2/`）：同一个子目录
// 会**同时**出现在两处——
//   - `dirs` 含 `1/2`（目录键，来自 dir meta 加载）⇒ `collectDirSegments` 产出目录 `2`；
//   - `index` 含 `1/2/f.bin`（文件键）⇒ `collectIndexSegmentsChecked` 由首段推出**目录** `2`。
//
// 两个函数各自内部去重（`seenDirs`）但**互不知道对方** ⇒ 简单 append 必然重复。这里改为
// 「先目录集合、后 index 补齐 + 共享 seen」：index 推出的目录仅在 `dirs` 缺失时才作为兜底出现
// （容器/目录 meta 缺失的部分加载场景仍可见），已由 `dirs` 覆盖的名字不再重复。
func collectChildSegmentsChecked(paths map[string]*metaEntry, dirs map[string]struct{}, dirMTime map[string]int64, prefix, rel string, entryInfo func(*metaEntry) (size, mtime int64)) []syncpkg.Entry {
	out := collectDirSegments(dirs, dirMTime, prefix, rel)
	seen := make(map[string]bool, len(out))
	for _, e := range out {
		seen[e.Name] = true
	}
	for _, e := range collectIndexSegmentsChecked(paths, prefix, rel, entryInfo) {
		if seen[e.Name] {
			continue // 已由目录集合贡献（同名不重复；目录是事实源，优先）
		}
		seen[e.Name] = true
		out = append(out, e)
	}
	return out
}

// collectIndexSegmentsChecked 从 index 文件键聚合：首段为目录则目录条目，否则文件条目；
// 文件条目经 entryOfChecked 携带整文件 SHA-256（S2），meta 缺失（兜底路径）则回落无哈希形态。
func collectIndexSegmentsChecked(paths map[string]*metaEntry, prefix, rel string, entryInfo func(*metaEntry) (size, mtime int64)) []syncpkg.Entry {
	var out []syncpkg.Entry
	seenDirs := map[string]bool{}
	for p := range paths {
		if !strings.HasPrefix(p, prefix) || len(p) <= len(prefix) {
			continue
		}
		rest := p[len(prefix):]
		if before, _, has := strings.Cut(rest, "/"); has {
			if !seenDirs[before] {
				out = append(out, entryOf(rel, before, 0, 0, true))
				seenDirs[before] = true
			}
			continue
		}
		if e := paths[p]; e != nil && e.meta != nil {
			out = append(out, entryOfChecked(rel, rest, e))
			continue
		}
		size, mtime := entryInfo(paths[p])
		out = append(out, entryOf(rel, rest, size, mtime, false))
	}
	return out
}

// collectDirSegments 从 dirs 目录键聚合：只贡献目录条目（空/字节目录可见性）。
func collectDirSegments(dirs map[string]struct{}, dirMTime map[string]int64, prefix, rel string) []syncpkg.Entry {
	var out []syncpkg.Entry
	seenDirs := map[string]bool{}
	for d := range dirs {
		if !strings.HasPrefix(d, prefix) || len(d) <= len(prefix) {
			continue
		}
		rest := d[len(prefix):]
		if before, _, has := strings.Cut(rest, "/"); has {
			if !seenDirs[before] {
				out = append(out, entryOf(rel, before, 0, 0, true))
				seenDirs[before] = true
			}
			continue
		}
		if !seenDirs[rest] {
			out = append(out, entryOf(rel, rest, 0, dirMTime[path.Join(rel, rest)], true))
			seenDirs[rest] = true
		}
	}
	return out
}

func (s *SecretdataFS) ListDir(ctx context.Context, rel string) ([]syncpkg.Entry, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	oprefix := splitDirPrefix(rel)
	out := collectChildSegmentsChecked(s.index, s.dirs, s.dirMTime, oprefix, rel, func(e *metaEntry) (int64, int64) {
		if e == nil {
			return 0, 0
		}
		return e.size, e.mtime
	})
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsDir != out[j].IsDir {
			return out[i].IsDir // 目录在前
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

func (s *SecretdataFS) Stat(ctx context.Context, rel string) (*syncpkg.Entry, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	key := strings.TrimPrefix(rel, "/")
	if _, ok := s.dirs[key]; ok {
		return &syncpkg.Entry{Name: path.Base(rel), Path: rel, Size: 0, MTime: s.dirMTime[key], IsDir: true}, nil
	}
	e, ok := s.index[key]
	if !ok {
		return nil, nil
	}
	// Stat 也带整文件 SHA-256（S2，2026-10-27）：与 ListDir 同源（内存 meta 直取），
	// 但 meta 可能为 nil（旧条目/降级路径）⇒ 防御：nil 时 checksum 留空（调用方 stat 兜底）。
	// P1：checksum 优先取热字段 origSHA256（快照携带）——**不**为自报 checksum 加载冷结构 meta。
	ent := &syncpkg.Entry{Name: path.Base(rel), Path: rel, Size: e.size, MTime: e.mtime, IsDir: false}
	if ck := e.hotOrigSHA256(); ck != "" {
		ent.Checksum = ck
		ent.ChecksumType = "sha256"
		ent.Checksums = map[string]string{"sha256": ent.Checksum}
	}
	return ent, nil
}

func (s *SecretdataFS) OpenRead(ctx context.Context, rel string) (io.ReadCloser, error) {
	return s.openRead(ctx, strings.TrimPrefix(rel, "/"))
}

// OpenRangeRead 随机读取逻辑文件 rel 的 [offset, offset+size) 区间：按 meta 定位块 →
// 定位 blocklet。**下载粒度 = 整块（chunk），解密粒度 = blocklet 段**（M-3 纠偏）：
// readChunkBlob 对含目标范围的块整块 io.ReadAll 读入内存（底层无 range-read 时下载
// 整块密文），仅解密到含目标范围的 blocklet 段（视频关键帧随机访问：省去**解密**非目标
// blocklet 的 CPU，但**下载**仍是整块粒度——200MB 块随机访问某 4MB 段仍需下载 200MB，
// 设计 §6.2 与旧注释「只下载 blocklet 段」对下载粒度夸大，已按实现写明）。返回覆盖
// 区间的明文读流。区间越出文件 fail-closed。
func (s *SecretdataFS) OpenRangeRead(ctx context.Context, rel string, offset, size int64) (io.ReadCloser, error) {
	key := strings.TrimPrefix(rel, "/")
	s.mu.RLock()
	e, ok := s.index[key]
	s.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("secretdata: 文件 %q 不存在: %w", rel, os.ErrNotExist)
	}
	if e.meta == nil {
		// meta 缺失（旧条目/快照降级）⇒ 从权威 blob 回源自愈（并回填缓存）；失败才按目录语义报错。
		if merr := s.ensureEntryMeta(ctx, e); merr != nil {
			return nil, fmt.Errorf("secretdata: %q 是目录", rel)
		}
	}
	// **本函数是既有「按需随机读」原语**（blocklet 级定位 + 最小下载 + erasure 感知），
	// 由 `sync.RangeSeeker`（通用 RangeReader→io.ReadSeeker 适配器，4MiB 窗口）与 DAV/Range
	// 消费方共用 ⇒ **不重复实现定位/解密**。
	if size < 0 || offset < 0 || size > e.meta.Original.Size-offset {
		return nil, fmt.Errorf("secretdata: 区间 [%d,%d) 越出文件（size=%d）", offset, offset+size, e.meta.Original.Size)
	}
	if size == 0 {
		return io.NopCloser(bytes.NewReader(nil)), nil
	}
	// ctx 早检查（2026-10-21）：取消/超时的请求**不得**构造读流——即使惰性流会在首次 Read
	// 才做 I/O，提前拒绝可让调用方立即拿到可识别的 context.Canceled（且不白建状态）。
	if cerr := ctx.Err(); cerr != nil {
		return nil, fmt.Errorf("secretdata: 随机读被取消（不构造读流）: %w", cerr)
	}
	// 复用 fileLevelKey（salt 解码 + 一次派生）——**唯一**的文件级密钥派生入口，避免各处重复。
	keyBytes, salt, kerr := s.fileLevelKey(e)
	if kerr != nil {
		return nil, kerr
	}
	// **惰性流式（2026-10-21 缺陷修复）**：旧实现 `rangeReadBytes` 把窗口内全部分块
	// 先下载+解密成 []byte 再包流 ⇒ 首帧要等整个 4MiB 窗口物化（网盘场景数秒）。
	// 现改为 `rangeStream`（逐块「读→解→交」，首字节只需第一块）——crypto 层段级解密
	// 能力（DecryptBlockletSegmentStandalone/decryptBlockletAt）本就支持，这里只做流式接线。
	return newRangeStream(ctx, s, e, keyBytes, salt, key, offset, size), nil
}

// readChunkBlob 读取底层单个分块 blob（仅含目标区间的块被下载）。去重引用文件的数据
// 分块在卷级去重容器（e.dataDir），非去重在 e.dirSeg。
func (s *SecretdataFS) readChunkBlob(ctx context.Context, e *metaEntry, ci shardseal.ChunkInfo) ([]byte, error) {
	rc, rerr := s.inner.OpenRead(ctx, path.Join(s.dataSeg(e), ci.FileName))
	if rerr != nil {
		return nil, fmt.Errorf("secretdata: 读底层分块 %s 失败: %w", ci.FileName, rerr)
	}
	blob, berr := io.ReadAll(rc)
	rc.Close()
	if berr != nil {
		return nil, fmt.Errorf("secretdata: 读底层分块 %s 失败: %w", ci.FileName, berr)
	}
	return blob, nil
}

// dataSeg 返回条目的数据分块容器（去重引用文件的 dataDir；否则 dirSeg）。
func (s *SecretdataFS) dataSeg(e *metaEntry) string {
	if e.dataDir != "" {
		return e.dataDir
	}
	return e.dirSeg
}

// decryptRangeBlocklet 按 meta 段描述跳读只解密含目标区间的单个 blocklet，返回
// [offset,end)∩blocklet 的明文切片；blocklet meta 与 blob 自描述不一致 fail-closed。
func decryptRangeBlocklet(keyBytes, salt, blob []byte, blockOffset int64, bl shardseal.BlockletInfo, offset, end int64) ([]byte, error) {
	plain, got, derr := shardseal.DecryptBlockletAt(keyBytes, salt, blob, blockOffset, bl)
	if derr != nil {
		return nil, fmt.Errorf("secretdata: 解密 blocklet（offset=%d）失败: %w", bl.Offset, derr)
	}
	if got.Offset != bl.Offset || int64(len(plain)) != bl.Size {
		return nil, fmt.Errorf("secretdata: blocklet meta 与 blob 不一致（offset=%d size=%d，got %+v len=%d）", bl.Offset, bl.Size, got, len(plain))
	}
	segStart := max(offset, bl.Offset)
	segEnd := end
	if blEnd := bl.Offset + bl.Size; segEnd > blEnd {
		segEnd = blEnd
	}
	return plain[segStart-bl.Offset : segEnd-bl.Offset], nil
}

func (s *SecretdataFS) WriteFile(ctx context.Context, key syncpkg.LogicalKey, rel string, r io.Reader, size, mtime int64) error {
	if err := s.guardWritable(); err != nil {
		return err
	}
	return s.writeFile(ctx, strings.TrimPrefix(rel, "/"), r, size, mtime, -1)
}

// IsLocalVolume 封装卷本地性自述（syncpkg.LocalVolume 能力接口，用户裁定 2026-10-05）：
// **封装卷必须实现并委派被封装的底层卷**——「只要有一层是外部就是外部」。底层卷
// 实现 `IsLocalVolume()==true`（内部，如 LocalFS）→ 本卷内部（走用户配额）；否则
// 默认外部（远程，容量/配额由底层自管）。**不靠类型名硬编码**——secretdata 封装 s3
// 即外部、封装本地即内部，层层判断自动正确。
func (s *SecretdataFS) IsLocalVolume() bool {
	if rv, ok := s.inner.(syncpkg.LocalVolume); ok {
		return rv.IsLocalVolume()
	}
	// 底层未自述 → 默认外部（registry 域内未实现接口的都是外部卷后端）。
	return false
}

// WriteIfAbsent 实现 pkg/sync.WriteIfAbsent（W1/W3：转存目标须唯一、拒绝静默覆盖）。
// 存在性判定与写入在**同一把锁**内（commitEntry 持锁时校验 ifAbsent），无 TOCTOU 窗口；
// 并发双写者恰好一胜一败——败者在提交时刻发现 rel 已被他人写入，回滚本次上传的
// blob 并返回 (false,nil)，不留孤儿、不覆盖他人。目标已存在返回 (false,nil) 不覆盖。
func (s *SecretdataFS) WriteIfAbsent(ctx context.Context, rel string, r io.Reader, size, mtime int64) (bool, error) {
	if err := s.guardWritable(); err != nil {
		return false, err
	}
	rel = strings.TrimPrefix(rel, "/")
	// 快速路径：目标已存在则直接拒绝（免做加密/上传开销；最终以提交时刻为准）。
	s.mu.RLock()
	_, exists := s.index[rel]
	s.mu.RUnlock()
	if exists {
		return false, nil
	}
	if err := s.writeFileIfAbsent(ctx, rel, r, size, mtime); err != nil {
		if errors.Is(err, errEntryExists) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// WriteFileIfVersion 带乐观锁的写入：expected < 0 表示不校验；expected ≥ 0 时只有
// 卷当前版本 == expected 才写入（多进程 CAS），否则返回 ErrVersionConflict。
// 成功后该文件 meta.BaseVersion 与卷版本 +1。
//
// **乐观锁标注（方案 A）**：多进程**预留 API**（远程卷/多进程共享场景）；单进程路径内建
// 版本（writeFile 落盘 meta.BaseVersion = newVer，单实例写路径天然版本单调，无需外部
// expected 参与）。未验证的并发多写者不在单实例承诺内。
func (s *SecretdataFS) WriteFileIfVersion(ctx context.Context, rel string, r io.Reader, size, mtime, expected int64) error {
	if err := s.guardWritable(); err != nil {
		return err
	}
	return s.writeFile(ctx, strings.TrimPrefix(rel, "/"), r, size, mtime, expected)
}

// Rename 移动/重命名逻辑路径（task10 目录解耦）。
//
// 目录移动语义（用户需求 4/5，方案 B）：目录 meta 存 {name, parent_dir_id} 父引用模型，
// 移动 = 仅改根容器 meta 的 Name/ParentDirID（一个文件重写），子树内其它目录/文件 blob
// 零改动（子树父引用指向本 dir_id 不变）→ 最理想仅移动相关文件即可用。目标必须为已存在
// 目录下的新名（或根）；失败不落半态（先校验目标合法）。
// 文件移动语义（跨目录、basename 不变）：文件 blob 自包含 → 物理复制分块 + 文件 meta 到
// 目标容器（内容零改动）→ 删源副本 → 索引迁移，重启后在新容器路径解析。文件改名
// （basename 变）仍返回错误，引导走 delete+write。
func (s *SecretdataFS) Rename(ctx context.Context, from, to string) error {
	if err := s.guardWritable(); err != nil {
		return err
	}
	f := strings.Trim(strings.TrimPrefix(from, "/"), "/")
	t := strings.Trim(strings.TrimPrefix(to, "/"), "/")
	if f == "" || t == "" {
		return fmt.Errorf("secretdata: Rename 路径不能为空")
	}
	if f == t {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// 改名会改变索引/目录映射 ⇒ 索引快照失效（失败路径多删一次，无副作用）。
	defer s.invalidateIndexSnapshot()
	// 先校验 to 不存在（fail-closed，不落半态），并禁止移入自身子树（成环）。
	if _, ok := s.index[t]; ok {
		return fmt.Errorf("secretdata: 目标 %q 已是文件", t)
	}
	if _, ok := s.dirs[t]; ok {
		return fmt.Errorf("secretdata: 目标 %q 已是目录", t)
	}
	if strings.HasPrefix(t+"/", f+"/") {
		return fmt.Errorf("secretdata: 不能把 %q 移入其自身子树", f)
	}
	if _, isDir := s.dirs[f]; isDir {
		return s.renameDirLocked(ctx, f, t)
	}
	if _, ok := s.index[f]; ok {
		return s.renameFileLocked(ctx, f, t)
	}
	return fmt.Errorf("secretdata: 待移动 %q 不存在", f)
}

// Delete 删除逻辑文件：**即时物理删（方案 A 默认路径，删即释放）**——持锁一次删完
// meta + 全部分块（+ parity + 去重引用递减），不再写墓碑。usage 与去重引用计数在删除时
// 同步释放。openRead 与 Delete 同持 s.mu 门禁在途读取一致性（无真正并发读半态）。
//
// 墓碑语义收敛（方案 A 裁决）：墓碑仅在「多进程共享卷 + GC 启用」场景保留（跨进程并发
// 读需要分块保护）；单实例即时删后无需墓碑。本路径**不再生成墓碑**；GC 作为可选维护
// 工具仍保留对磁盘既有墓碑 meta / 孤儿分块的清理能力（见 features.go），但正确性不再
// 依赖 GC——删即释放。
func (s *SecretdataFS) Delete(ctx context.Context, rel string) error {
	if err := s.guardWritable(); err != nil {
		return err
	}
	return s.deleteFile(ctx, strings.TrimPrefix(rel, "/"), -1)
}

// DeleteIfVersion 带乐观锁的删除：expected ≥ 0 时须匹配该条目 baseVersion，否则
// ErrVersionConflict。expected < 0 不校验。
func (s *SecretdataFS) DeleteIfVersion(ctx context.Context, rel string, expected int64) error {
	if err := s.guardWritable(); err != nil {
		return err
	}
	return s.deleteFile(ctx, strings.TrimPrefix(rel, "/"), expected)
}

// deleteFile 实现删除：即时物理删 + 移出索引 + 账本/版本一次性提交（merge）。
// 方案 A：不再写墓碑——锁内完成去重/共享裁决并移出索引，锁外**先删数据文件**
// （分块/parity/去重池 blob），全部成功后才删 meta（最后一步）；数据删失败保留 meta，
// 不再出现「meta 已清、数据残留」的孤儿方向。物理删 best-effort：失败已上报可重试事项，
// 账本与索引一次性提交，重试幂等不重复扣。
func (s *SecretdataFS) deleteFile(ctx context.Context, key string, expected int64) error {
	s.mu.Lock()
	e, ok := s.index[key]
	if !ok {
		s.mu.Unlock()
		return nil // 幂等：不存在视为已删
	}
	if expected >= 0 && expected != e.baseVersion {
		s.mu.Unlock()
		return fmt.Errorf("secretdata: 删除版本冲突：条目版本 %d，调用方期望 %d: %w", e.baseVersion, expected, ErrVersionConflict)
	}
	// 去重/共享判定在锁内完成；数据文件物理删延后到锁外，**meta 最后删**（见下）。
	del := s.removeVersionMetaDeferred(ctx, key, e)
	// 失效该文件全部 blocklet 缓存（防陈旧明文被后续读命中）。
	s.invalidateBlockletCache(e)
	// 一次性提交内存态：移出索引、扣 usage、推进版本（原子，无半态）。
	delete(s.index, key)
	s.volVersion++
	// 删除改变了卷内容 ⇒ 索引快照必须失效（否则重启后该文件"复活"）。
	s.invalidateIndexSnapshot()
	s.usage -= e.size
	if s.usage < 0 {
		s.usage = 0
	}
	s.mu.Unlock()

	// **锁外**先并行删数据文件（分块/parity），全部成功后才删 meta（最后一步）。
	prune := s.applyDeferredDeletion(ctx, key, e, del)
	// 仅在「数据全删 + meta 删成功」后回收空目录：失败时保留容器/meta，给重试留锚点；
	// 提前 prune 会经容器列举把残留数据/meta 一并删掉，破坏上述顺序。
	if prune {
		s.mu.Lock()
		s.pruneEmptyDirsLocked(ctx, parentDirOf(key))
		s.mu.Unlock()
	}
	return nil
}

// applyDeferredDeletion 执行 entryDeletion：先删数据文件，全部成功后才删 meta。
// 返回是否 meta 已删成功（调用方才可回收空目录）。物理删除在锁外执行。
func (s *SecretdataFS) applyDeferredDeletion(ctx context.Context, key string, e *metaEntry, del entryDeletion) bool {
	if len(del.blobs) > 0 {
		cctx, cancel := boundedCleanupCtx(ctx)
		defer cancel()
		if del.dataOK && s.deleteBlobsReport(cctx, del.blobs) {
			return s.deleteMetaPath(cctx, key, e)
		}
		return false
	}
	if del.dataOK && del.meta != "" {
		return s.deleteMetaPath(ctx, key, e)
	}
	return false
}

// RemoveDir 删除**空**目录（非空 → 错误；子树递归删由调用方先清空）。
//
// 为什么必须单独提供：卷内**目录不参与文件索引**（`s.index` 只含文件条目）⇒ `Delete` 对目录键
// 是 no-op（历史上空目录只能靠「最后一个文件被删」时的 `pruneEmptyDirsLocked` 顺带回收）⇒
// 显式删空目录必须走本方法：删掉该目录自己的容器（目录 meta + 残留文件）并向上回收变空的祖先。
// 这是 `syncpkg.FS` 之外的**可选能力**（Delete 的删除语义只对文件成立），调用方按类型断言使用。
func (s *SecretdataFS) RemoveDir(ctx context.Context, rel string) error {
	if err := s.guardWritable(); err != nil {
		return err
	}
	key := strings.TrimPrefix(rel, "/")
	if key == "" {
		return fmt.Errorf("secretdata: 不允许删除卷根目录")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	container, ok := s.dirSegs[key]
	if !ok {
		return nil // 幂等：目录不存在（含纯虚拟中间目录）
	}
	if s.dirHasContentLocked(key) {
		return fmt.Errorf("secretdata: 目录 %q 非空，拒绝删除", key)
	}
	s.removeEmptyContainerLocked(ctx, container, key)
	s.pruneEmptyDirsLocked(ctx, parentDirOf(key))
	s.volVersion++
	s.invalidateIndexSnapshot()
	return nil
}

// MakeDir 创建逻辑空目录：递归创建随机容器目录 + 目录 meta（q 标记，{name, parent_dir_id}
// 父引用模型），不再提若干层（旧 inner.MakeDir(rel) 会向底层泄漏目录名，违背目录名保密）。
func (s *SecretdataFS) MakeDir(ctx context.Context, rel string) error {
	if err := s.guardWritable(); err != nil {
		return err
	}
	key := strings.TrimPrefix(rel, "/")
	// 目录 mtime = 创建时刻（与 LocalFS 新建目录语义一致，P2 修复 2026-10-18）：此前传 0 ⇒ 目录
	// meta 的 mtime 为空串 ⇒ Stat/ListDir 的目录条目 mod_time 恒 0（`list --json` 目录行不可读）。
	_, _, err := s.ensureContainer(ctx, key, time.Now().UnixNano())
	return err
}

var _ syncpkg.FS = (*SecretdataFS)(nil)

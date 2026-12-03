// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// dup_report_fs.go 是重复文件发现的 **FS 抽象版本**（外部卷/加密卷用）。
//
// ## 为什么需要它
//
// 原 `ScanVolume` 只接受 `*storage.Root`（本地卷根的直读接口），因此**外部卷（baidupcs /
// S3 / WebDAV…）与加密卷扫不了**——而「真实网盘上的重复文件」恰恰是用户最想清理的场景
// （1.9 TB 的网盘上重复几个 GB 是常态）。
//
// 本文件把扫描逻辑**只依赖 `sync.FS`**（卷的统一抽象）：
//   - 枚举走 `ListDir`（与 du/搜索同一层）；
//   - 内容哈希优先用 `Entry.Checksums["sha256"]`（外部卷的 `metaByExactList` 会带 md5/sha256），
//     **拿不到才 OpenRead 流式算** —— 这一步对外部卷是数量级的差别（百 MB 文件不必下载）。
//
// 与 `ScanVolume`（Root 版）的关系：两者**同语义**（同跳过规则、同分组合并、同 savings 公式），
// 由测试 `TestDupReport_FSMatchesRoot` 锁住一致性；Root 版保留是因为本地热路径不必经过
// 一层接口分发（且既有单测/调用点已覆盖）。

import (
	"context"
	"errors"
	"fmt"
	"os"
	pathpkg "path"
	"strings"

	"github.com/cocomhub/sproxy/pkg/checksum"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// ScanFSOptions 是 ScanFS 的选项。
type ScanFSOptions struct {
	// FS 是卷的用户面视图（`VolumeView(name, ViewUser)` 或 LocalFS）。必须非 nil。
	FS syncpkg.FS
	// Root 是扫描起点，必须是**卷 FS 的键**（含 owner 前缀，形如 `<owner>/user/<subdir>`）。
	//
	// 为什么不能直接传 `user/<subdir>`：外部卷的 FS 键空间是 `<owner>/<bucket>/<path>`
	// （见 `volume.Location.FSPath`），`user/...` 在 FS 上**不存在** ⇒ ListDir 返回
	// ErrNotExist。若把它当「空目录」吞掉，就会得到 `scanned_files=0` 的**假成功**
	// （WSL 真实 baidu 卷实测踩到）。调用方必须经 `Volume.ResolveUserLocation(owner, subdir).FSPath()`
	// 解析（与 du/stat 同一入口）。
	Root string
	// RelPrefix 是写进 DupRef.Rel 时要剥掉的键前缀（通常是 `<owner>/`），
	// 使报告里的路径仍是用户可见形态（`user/<subdir>/...`）。
	RelPrefix string
	// Volume 是引用里记录的卷名（只用于报告回显）。
	Volume string
	// MaxFiles 是文件数上限（<=0 ⇒ 不限）。达到上限即停止并置 `Truncated=true`。
	//
	// 为什么需要它：外部卷的 ListDir/OpenRead 都走网络，一次全量扫描可能跑数小时。
	// HTTP 面必须有可预期的上界（`max_files` 参数），否则一次误触发就能拖住进程。
	MaxFiles int
}

// ScanFS 在任意 `sync.FS` 上扫描重复文件（外部卷 / 加密卷 / 本地卷通用）。
//
// 语义与 `ScanVolume`（Root 版）一致：
//   - 只扫用户文件（跳过 `meta`/`cloud`/`archive`/`chunk`/`version`/`trash` 桶与
//     `.__`/`__` 魔法目录）；
//   - 不跟随 symlink；
//   - 单文件读/哈希失败记 `ScanError` 但**不中断**整体扫描；
//   - ctx 取消/超时 ⇒ 返回已扫部分 + `Truncated=true`（fail-open：已扫的是有效数据）。
//
// 与 Root 版的**唯一差异**：文件数上限由 `MaxFiles` 控制（Root 版靠 ctx 超时）。
func ScanFS(ctx context.Context, opts ScanFSOptions) (*Report, error) {
	if opts.FS == nil {
		return nil, errors.New("duplicate scan: FS 未装配（FS 不能为 nil）")
	}
	root := strings.TrimSpace(opts.Root)
	if root == "" {
		root = "user"
	}
	if verr := validateDupSubdir(strings.TrimPrefix(root, "user/")); verr != nil {
		return nil, fmt.Errorf("duplicate scan: 起点非法: %w", verr)
	}

	s := &dupFSScan{
		fs:        opts.FS,
		volume:    opts.Volume,
		relPrefix: opts.RelPrefix,
		maxFiles:  opts.MaxFiles,
		rep:       &Report{Groups: []DupGroup{}},
		groups:    map[string]*DupGroup{},
	}
	if err := s.walkRoot(ctx, root); err != nil {
		// ctx 取消/超时 ⇒ 已扫部分有效（与 Root 版同语义）；文件数上限同理。
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
			errors.Is(err, errDupScanFileLimit) {
			s.rep.Truncated = true
			s.finalize()
			return s.rep, nil
		}
		return nil, err
	}
	s.finalize()
	return s.rep, nil
}

// errDupScanFileLimit 是「达到 MaxFiles 上限」的内部哨兵（对外表现为 Truncated，不是错误）。
var errDupScanFileLimit = errors.New("duplicate scan: 达到文件数上限")

// dupFSScan 是一次 ScanFS 遍历的共享状态（S107：收敛 6+ 参数为结构体）。
//
// **不持有 ctx**（containedctx 门禁）：ctx 是"调用作用域"而非扫描器的状态，
// 每个方法显式收 ctx 参数，语义更清楚、也不会出现"用错 ctx"的隐患。
type dupFSScan struct {
	fs        syncpkg.FS
	volume    string
	relPrefix string
	maxFiles  int
	rep       *Report
	groups    map[string]*DupGroup
}

// walkRoot 处理扫描**根**：根不存在必须**报错**（不能当空目录）。
//
// 这是对上面 Root 注释那个静默错误的直接修复：根路径算错时，
// 「当空目录」会产出 `scanned_files=0` 的假成功；fail-closed 才能暴露键空间错误。
func (s *dupFSScan) walkRoot(ctx context.Context, root string) error {
	// **必须用 Stat 探测，不能用 ListDir**：`SecretdataFS.ListDir` 对不存在的目录返回
	// **空切片 + nil**（内存索引里没有就是空），LocalFS 才返回 ErrNotExist ⇒ 用 ListDir
	// 探测会在加密卷上把「路径算错」判成「空目录」，正是要防的假成功形态
	// （WSL 真实 baidu 卷实测：`subdir=nonexistent-dir` 返回 200 + scanned_files=0）。
	//
	// Stat 的两种「不存在」形态都要处理：错误（LocalFS/baidupcs）与 (nil, nil)
	// （SecretdataFS 的内存索引）。
	ent, err := s.fs.Stat(ctx, root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%w: %s", ErrDupRootMissing, root)
		}
		return err
	}
	if ent == nil {
		return fmt.Errorf("%w: %s", ErrDupRootMissing, root)
	}
	if !ent.IsDir {
		return fmt.Errorf("%w: %s（不是目录）", ErrDupRootMissing, root)
	}
	return s.walk(ctx, root)
}

// ErrDupRootMissing 是扫描根在卷 FS 上不存在的哨兵（handler 映射 404）。
//
// 导出是因为跨包（server 层）要 errors.Is 判它映射状态码。
var ErrDupRootMissing = errors.New("扫描起点在卷上不存在")

// walk 递归一个目录层。**子目录**不存在 ⇒ 空（子项在列举与递归之间被删属正常竞态）。
func (s *dupFSScan) walk(ctx context.Context, dir string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	entries, lerr := s.fs.ListDir(ctx, dir)
	if lerr != nil {
		if errors.Is(lerr, os.ErrNotExist) {
			return nil
		}
		// 列出失败：记错误但继续（单个子目录不可读不该让整次扫描失败）。
		s.rep.Errors = append(s.rep.Errors, ScanError{Rel: dir, Reason: lerr.Error()})
		return nil
	}
	for _, e := range entries {
		if err := s.visit(ctx, dir, e); err != nil {
			return err
		}
	}
	return nil
}

// visit 处理单个条目：目录递归（跳过非用户桶）、文件哈希登记。
func (s *dupFSScan) visit(ctx context.Context, dir string, e syncpkg.Entry) error {
	child := joinDupPath(dir, e.Name)
	if e.IsDir {
		if dupScanSkipDir(e.Name) {
			return nil
		}
		return s.walk(ctx, child)
	}
	if e.IsSymlink {
		return nil // 不跟随
	}
	return s.scanFile(ctx, child, e)
}

// scanFile 对单个文件：优先用 Entry 自带的 sha256，缺失才流式算。
func (s *dupFSScan) scanFile(ctx context.Context, p string, e syncpkg.Entry) error {
	if s.maxFiles > 0 && s.rep.ScannedFiles >= s.maxFiles {
		return errDupScanFileLimit
	}
	cs, cerr := s.checksumOf(ctx, p, e)
	if cerr != nil {
		s.rep.Errors = append(s.rep.Errors, ScanError{Rel: p, Reason: cerr.Error()})
		return nil // 单文件失败不中断
	}
	s.rep.ScannedFiles++
	s.rep.TotalBytes += e.Size
	g, ok := s.groups[cs]
	if !ok {
		g = &DupGroup{Checksum: cs, Size: e.Size}
		s.groups[cs] = g
	}
	s.addRef(g, p, e.MTime)
	return nil
}

// addRef 把引用加入组。Rel 用**卷内键去掉 user/ 前缀**（与 Root 版一致：Root 版的
// rel 起点是 Root，故其 Rel 也带 user/ 前缀——两者必须同形态，否则 ledger/scan 对不上）。
func (s *dupFSScan) addRef(g *DupGroup, p string, mtime int64) {
	rel := p
	if s.relPrefix != "" {
		rel = strings.TrimPrefix(rel, s.relPrefix)
	}
	g.Refs = append(g.Refs, DupRef{Volume: s.volume, Rel: rel, ModTime: mtime})
}

// checksumOf 返回文件内容校验和：优先远端已给出的 sha256（零下载），否则流式算。
//
// 这一步是外部卷扫描可用与否的关键：baidupcs 的 `ListDir` 经 `metaByExactList` 会带
// md5/sha256（`Entry.Checksums`），有它就不必为每个文件下载几百 MB 只为算哈希。
func (s *dupFSScan) checksumOf(ctx context.Context, p string, e syncpkg.Entry) (string, error) {
	if v := e.Checksums["sha256"]; v != "" {
		return v, nil
	}
	if e.ChecksumType == "sha256" && e.Checksum != "" {
		return e.Checksum, nil
	}
	rc, oerr := s.fs.OpenRead(ctx, p)
	if oerr != nil {
		return "", oerr
	}
	defer func() { _ = rc.Close() }()
	return checksum.Reader(rc)
}

// finalize 过滤 refs<2 的组、计算可回收字节、按 checksum 稳定排序。
func (s *dupFSScan) finalize() {
	for _, g := range s.groups {
		if len(g.Refs) < 2 {
			continue
		}
		s.rep.Groups = append(s.rep.Groups, *g)
		s.rep.DuplicateBytes += g.Size * int64(len(g.Refs)-1)
	}
	sortDupGroups(s.rep.Groups)
}

// joinDupPath 拼接卷内键（正斜杠、无重复分隔符）。
func joinDupPath(dir, name string) string {
	if dir == "" || dir == "." {
		return name
	}
	return pathpkg.Join(dir, name)
}

// DupSubdirToRoot 把用户可见子目录转成扫描起点（卷内键）：`""` ⇒ `user`，`a/b` ⇒ `user/a/b`。
//
// 与 `ScanVolume` 的 Subdir 归一保持同一条规则（两处必须一致，否则 scan 的
// `subdir` 参数在外部卷上会扫错目录）。
//
// **分隔符必须显式归一，不能靠 `filepath.ToSlash`**：它在 Linux 上是空操作（只把 `\`
// 转 `/` 的实现仅存在于 Windows 构建），而卷内键空间恒为正斜杠、Windows 客户端会传
// 反斜杠。实测：CI（Linux）上 `DupSubdirToRoot("a")` 返回 `user/a` ⇒ 扫描到不存在的
// 目录 ⇒ 报告「0 重复」却不报错（本地 Windows 通过、CI 红，是最典型的跨平台漏测）。
func DupSubdirToRoot(subdir string) string {
	clean := pathpkg.Clean("/" + strings.ReplaceAll(strings.TrimSpace(subdir), "\\", "/"))
	clean = strings.Trim(clean, "/")
	if clean == "" || clean == "." {
		return "user"
	}
	return pathpkg.Join("user", clean)
}

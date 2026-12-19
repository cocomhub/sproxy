// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// read_ops.go 是**只读面的域操作 API**：列表 / 搜索 / stat / 打开。
//
// 与 `read.go` 的分工（D-2 的核心约定）：
//
//	read_ops.go  领域逻辑：ACL 视图 → 卷聚合 → 条目标注 → 排序分页 / 打开与元信息
//	read.go      HTTP 薄适配：解析请求参数 → 调域方法 → 写状态码/响应头/JSON
//
// 为什么要有这一层：新表面（Y 一期的跨节点只读、二期的跨节点写）必须**复用**同一份
// 只读语义，而不是"改写 HTTP 请求再打回处理器"。域方法的入参出参里**没有任何 HTTP 类型**
// （除 `DownloadPath`——它是装配层注入的**策略结果**：kind 白名单/跨卷读定位/云任务归属），
// 因此隧道内的远程只读面可以直接调用它们。
//
// 错误语义：域方法用 `*HTTPError{Status, Message}` 表达"应映射成某个 HTTP 状态"的失败
// （与既有 writeHTTPPathError 同一惯例），调用方据此写响应，不自行发明状态码。
package files

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/cocomhub/sproxy/pkg/checksum"
	"github.com/cocomhub/sproxy/pkg/files/meta"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/volume"
)

// ListQuery 是列表查询的领域入参。
type ListQuery struct {
	// Owner 是操作主体（空 → anonymous；本方法内经 NormalizeOwner 归一）。
	Owner string
	// VolName 是 `?volume=` 过滤（空 = 全部可见卷；未知/不在视图 → 404）。
	VolName string
	// Subdir 是 user 桶内相对子目录（前导 `/` 容忍；非法 → 400）。
	Subdir string
	// SortBy / SortOrder 是排序参数（SortOrder 非 "desc" 一律按 asc，与既有语义一致）。
	SortBy    string
	SortOrder string
	Offset    int
	Limit     int
}

// ListResult 是列表与搜索共用的领域出参。
//
// Files **恒为非 nil**：空结果必须序列化为 `"files":[]` 而非 `null`——这是既有 HTTP
// 契约的一部分（客户端按数组解码）。
type ListResult struct {
	Files  []FileInfo
	Total  int
	Offset int
	Limit  int
	// Partial 表示「本次结果不完整」：聚合视图下**至少一个卷列举失败**（已记 Warn 后跳过）。
	//
	// 为什么必须有（2026-12-04 读面契约）：聚合视图的失败隔离此前只写日志 —— 用户看到的是
	// 一个更短的列表，与「真的只有这些文件」完全无法区分（把「读不到」显示成「没有」）。
	// 显式单卷（`?volume=`）仍走 502，不走本标记（单卷失败必须整体失败，见 mergeVolumeViewError）。
	Partial bool
	// FailedVolumes 是列举失败、被跳过的卷名（供 UI 明示「哪张卷没读到」）。
	FailedVolumes []string
	// Truncated 表示**搜索结果被预算截断**（外部卷遍历达到条目数/超时上限）。
	// 与 Partial 的区别：Partial = 某卷读不到（失败）；Truncated = 读得到但没读完（成本上限）。
	Truncated bool
}

// SearchQuery 是搜索的领域入参（搜索无常规分页：Offset/Limit 回填为结果总数）。
type SearchQuery struct {
	Owner string
	// Offset / Limit 是**可选分页**（审计 2026-10-29 P3）：默认 0/0 = 不分页（返回全部，
	// 与既有契约一致）；`Limit > 0` 时按排序后切片，`Total` 恒为**全部命中数**。
	Offset int
	Limit  int
	// Query 是文件名子串（大小写不敏感）。与 Tag 可组合（AND）。
	// 空（或全空白）且 Tag 也为空 → *HTTPError{400}。
	Query string
	// Tag 是标签精确过滤（roadmap 11.10-④）：非空时只返回含该标签的文件。
	Tag string
	// Volume 非空时只搜索该卷（空 = 全卷）。用于避免大外部卷拖慢搜索；
	// 卷不存在/无权限由外部卷候选过滤自然返回空，不泄露存在性。
	Volume string
	// VolumeTimeout 是单卷遍历上限（0 = 默认 3s；显式更长可拿到完整慢卷结果，
	// 上限由 HTTP/CLI 层钳制）。本地卷不受影响。
	VolumeTimeout time.Duration
}

// FileStat 是单条目元信息的领域出参（不含任何 HTTP 头：由调用方决定怎么对外表达）。
type FileStat struct {
	IsDir    bool
	Size     int64
	MTime    int64  // UnixNano
	Checksum string // 可能为空：checksum 台账未装配，或未命中且实时计算失败
}

// OpenedFile 是打开后的句柄与元信息。
//
// Range / 206 / Content-Range **不在本层**：那由 HTTP 层的 http.ServeContent 承担；
// 隧道内的远程读面直接把 File 流出去即可（对端自行决定要不要 Range）。
type OpenedFile struct {
	File     io.ReadCloser
	Info     os.FileInfo
	Checksum string // 同上：可能为空
}

// List 实现 GET /api/files 的领域逻辑：owner 可见卷 → 逐卷 ReadDir 聚合 → 标注卷名与
// checksum → 排序 → 分页。
//
// 错误语义：
//   - `*HTTPError{400}`：owner 不可用 / 派生 user 桶失败 / subdir 非法（同 List 的 subdir 分支）
//   - `*HTTPError{404}`：`?volume=` 未知或不在 owner 视图（fail-closed，不泄露存在性）
//   - 其他 error：目录读取失败（仅旧装配路径会走到）
func (s *Service) List(ctx context.Context, q ListQuery) (ListResult, error) {
	owner := normalizeOwner(q.Owner)
	subdir := strings.TrimPrefix(q.Subdir, "/")
	empty := ListResult{Files: []FileInfo{}, Offset: q.Offset, Limit: q.Limit}

	// owner 租户不可用 → 400（与旧实现一致，先于索引访问）。
	tnt0 := s.rt.tenantOf(owner)
	if tnt0 == nil || tnt0.Root() == nil {
		s.rt.logger().Warn("租户不可用", "owner", owner)
		return empty, &HTTPError{Status: http.StatusBadRequest, Message: errMsgInvalidPath}
	}

	// subdir 校验（与旧实现一致）：ValidateFilePath + UserRel 派生 rel。
	rel, ok := s.listRelForOwner(owner, subdir)
	if !ok {
		return ListResult{Files: []FileInfo{}}, &HTTPError{Status: http.StatusBadRequest, Message: errMsgInvalidPath}
	}

	// 多卷聚合：?volume= 过滤（先 ACL，不在视图 → 404）。
	volFilter := ""
	if q.VolName != "" {
		if s.rt.volSet() == nil {
			// 旧装配（无卷集合）：任意 ?volume= 都视为未知 → 404（与既有多卷分支一致）。
			return empty, &HTTPError{Status: http.StatusNotFound, Message: errMsgFileNotFound}
		}
		v, ok := s.volByName(owner, q.VolName)
		if !ok || !v.Authorize(owner) {
			return empty, &HTTPError{Status: http.StatusNotFound, Message: errMsgFileNotFound}
		}
		volFilter = q.VolName
	}

	// 注：被封装卷占用的源区间（`source: "<卷>:<子路径>"`）直查**保持读路径不拦**——
	// 该区间位于**卷根命名空间**（客户端经 `<owner>/user/...` 寻址不到），故对基础卷的
	// 用户视图而言它通常就是空目录（200）。写侧由 `storage.Root` 封印恒拒（ErrSealed）。

	// 数据源（§15.2 步骤 3，2026-10-29）：视图不可用时**实时扫描**（`listFallback`）——
	// `searchIndex` 不再承担 list（它只服务搜索）。可见性由装配层卷状态缓存负责：默认永不过期 +
	// 事件写穿 + 显式 `volume refresh`；`volume_state.disable: true` ⇒ 每次回源（强一致）。
	if res, handled, lerr := s.listFromVolumeViews(ctx, q, owner, subdir, volFilter); handled {
		return res, lerr
	}
	allFiles := s.listFallback(ctx, owner, subdir, q.VolName, rel)
	if allFiles == nil {
		allFiles = []FileInfo{} // 契约：空结果必须是空数组（JSON `[]`），不能是 null
	}
	sortFileEntries(allFiles, q.SortBy, q.SortOrder)
	return ListResult{
		Files: paginateEntries(allFiles, q.Offset, q.Limit), Total: len(allFiles),
		Offset: q.Offset, Limit: q.Limit,
	}, nil
}

// volumeCategoryWrapper 是 wrapper 分类的展示值（**跨层 JSON 契约**：Web UI 卷徽标按它显示
// 🔒；与 registry 的 schema category 字面量同值）。空串 = 不填（`omitempty` 不出现在 JSON）。
const volumeCategoryWrapper = "wrapper"

// volumeCategoryFor 从卷后端类型推导展示分类：wrapper 加密/封装卷 → "wrapper"，其余类型 →
// ""（不填，omitempty 不出现）。
//
// **分类事实源是装配层注入的 VolumeTypeClassifier**（转发 `registry.CategoryOf`——它含
// wrapper 处理层注册表的动态投影，新增 wrapper 类型只须在 registry 侧登记即可被识别）；
// pkg/files 是**另一个领域**，不得 import pkg/volume/registry（门禁 R2），故经能力接口取用。
//
// **未注入时回落内置基线名单**（secretdata/secrets/egress）：仅供测试与旧装配路径零回归，
// 生产装配恒注入（pkg/server handlers.go 的 `WithVolumeTypeClassifier`）。
func (s *Service) volumeCategoryFor(typ string) string {
	if tc := s.rt.volTypeClassifier(); tc != nil {
		if tc.CategoryOf(typ) == volumeCategoryWrapper {
			return volumeCategoryWrapper
		}
		return ""
	}
	switch typ {
	case "secretdata", "secrets", "egress":
		return volumeCategoryWrapper
	}
	return ""
}

// listFromVolumeViews 探测「经卷视图列举」能力并委派（能力缺失/门控关闭 ⇒ false，走索引）。
func (s *Service) listFromVolumeViews(ctx context.Context, q ListQuery, owner, subdir, volFilter string) (ListResult, bool, error) {
	lister, ok := s.rt.volSet().(VolumeViewLister)
	if !ok || lister == nil {
		return ListResult{}, false, nil
	}
	return s.listViaVolumeViews(ctx, q, owner, subdir, volFilter, lister)
}

// volumeViewTargets 返回本次要列举的卷：owner 可见卷中**有本地根**的那些（外部卷的默认聚合
// 从不包含它们；显式 ?volume= 已由 listExternalVolume 处理）。
// volumeViewTargets 返回本次要列举的卷：显式 ?volume=（本地/外部均可，单卷）或 owner 可见卷中
// **有本地根**的那些（默认聚合从不含外部卷——与历史语义一致）。
func (s *Service) volumeViewTargets(owner, volFilter string) []volume.Volume {
	vs := s.rt.volSet()
	if vs == nil {
		return nil
	}
	if volFilter != "" {
		if v, ok := s.volByName(owner, volFilter); ok {
			return []volume.Volume{v}
		}
		return nil
	}
	all := volume.AllowedVolumes(vs.All(), owner)
	out := make([]volume.Volume, 0, len(all))
	for _, v := range all {
		if s.volHasLocalRoot(v.Owner, v.Name) {
			out = append(out, v)
		}
	}
	return out
}

// listViaVolumeViews 经卷视图列举本地卷（每卷一次 ListDir，含缓存装饰），聚合语义与
// `listFallback` 一致：目录条目跨卷去重（Volume 空）、文件条目带卷名与 checksum、在途临时
// 文件不对外可见。handled=false 表示「本层不提供该能力」⇒ 调用方回落索引路径。
func (s *Service) listViaVolumeViews(ctx context.Context, q ListQuery, owner, subdir, volFilter string,
	lister VolumeViewLister) (ListResult, bool, error) {
	allFiles, failed, ok, lerr := s.collectVolumeViewEntries(ctx, lister, s.volumeViewTargets(owner, volFilter),
		owner, subdir, volFilter != "")
	if !ok {
		return ListResult{}, false, nil
	}
	if lerr != nil {
		// **显式单卷**列举失败必须上抛（此前与聚合路径一样只记 Warn 后 continue ⇒
		// 后端不可达时返回 200 + 空列表 = 把「读不到」显示成「目录是空的」）。
		// handled=true：否则调用方会**回落实时扫描**并返回 200 空列表，缺陷照旧。
		return ListResult{}, true, lerr
	}
	// 显式单卷（含外部/封装卷）时补展示分类（wrapper → "wrapper"，Web UI 卷徽标用）。
	if volFilter != "" {
		if v, ok := s.volByName(owner, volFilter); ok {
			cat := s.volumeCategoryFor(v.Type)
			for i := range allFiles {
				allFiles[i].VolumeCategory = cat
			}
		}
	}
	sortFileEntries(allFiles, q.SortBy, q.SortOrder)
	return ListResult{
		Files: paginateEntries(allFiles, q.Offset, q.Limit), Total: len(allFiles),
		Offset: q.Offset, Limit: q.Limit,
		Partial: len(failed) > 0, FailedVolumes: failed,
	}, true, nil
}

// collectVolumeViewEntries 逐卷列举并聚合；supported=false ⇒ 整层能力不可用（调用方回落）。
// listVolumeConcurrency 是多卷列举的**有界并发**数（性能项 P0.2）。
//
// 为何并行：`collectVolumeViewEntries` 原本逐卷串行 `ListDirView`——多本地卷 / 显式 `?volume=`
// 场景下延迟随卷数线性叠加（每卷一次 FS 列举 + S2 sidecar 补 checksum）。有界并发后延迟 ≈ 1/N。
// 为何有界：避免卷多时瞬时创建大量 goroutine/压垮卷后端（与 sidecar 读同口径）。
const listVolumeConcurrency = 4

// collectVolumeViewEntries 逐卷列举（**有界并发**取数）后再**按 vols 顺序串行归并**。
//
// 归并必须保序：目录跨卷去重是「先到先得」语义（`seenDirs`），输出顺序也被上层排序依赖之前
// 的稳定性；因此并发只用在**取数**阶段，归并一律按 `vols` 下标顺序执行。
// explicit=true 表示请求**显式指定了单个卷**：此时该卷的失败必须上抛（否则用户把
// 「后端不可达」看成「目录是空的」）；聚合视图（多卷）保持失败隔离——一个坏卷不该
// 藏起其它卷的内容。
func (s *Service) collectVolumeViewEntries(ctx context.Context, lister VolumeViewLister,
	vols []volume.Volume, owner, subdir string, explicit bool) ([]FileInfo, []string, bool, error) {
	type volResult struct {
		entries   []ExternalEntry
		supported bool
		err       error
	}
	results := make([]volResult, len(vols))
	work := make(chan int)
	var wg sync.WaitGroup
	for range min(listVolumeConcurrency, len(vols)) {
		wg.Go(func() {
			for i := range work {
				entries, supported, err := lister.ListDirView(ctx, vols[i].Name, owner, subdir)
				results[i] = volResult{entries: entries, supported: supported, err: err}
			}
		})
	}
	for i := range vols {
		work <- i
	}
	close(work)
	wg.Wait()

	// 按 vols 顺序串行归并（确定性：去重先到先得、输出顺序与串行实现一致）。
	seenDirs := make(map[string]bool)
	var out []FileInfo
	var failed []string
	for i := range vols {
		r := results[i]
		if !r.supported {
			return nil, nil, false, nil
		}
		if r.err != nil {
			if err := s.mergeVolumeViewError(vols[i].Name, subdir, r.err, explicit); err != nil {
				return nil, nil, true, err
			}
			// 聚合视图：该卷被跳过 ⇒ 结果不完整（调用方据此置 Partial）。
			failed = append(failed, vols[i].Name)
			continue
		}
		out = append(out, s.fileInfosFromViewEntries(ctx, owner, r.entries, vols[i].Name, subdir, seenDirs)...)
	}
	return out, failed, true, nil
}

// mergeVolumeViewError 决定「某卷列举失败」如何处置：返回 error ⇒ 整次列举失败（上抛）；
// 返回 nil ⇒ 该卷按空目录计入（跳过）。
//
// 语义（2026-12-03 部署实测后定稿）：
//   - 目录不存在（os.ErrNotExist）⇒ 空列表（正常语义，两条路径一致）；
//   - **显式单卷**（`?volume=`）+ 其它错误 ⇒ **上抛 502**（后端不可达时若只跳过，
//     用户看到的是「空目录」= 把「读不到」显示成「没有文件」）；
//   - **聚合视图**（多卷）⇒ 记 Warn 后跳过（一个坏卷不该藏起其它卷的内容）。
func (s *Service) mergeVolumeViewError(volName, subdir string, err error, explicit bool) error {
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	s.rt.logger().Warn("卷视图列举失败", "volume", volName, "subdir", subdir, "error", err.Error())
	if !explicit {
		return nil
	}
	return &HTTPError{
		Status:  http.StatusBadGateway,
		Message: "卷 " + volName + " 读取失败（后端不可达或返回错误）",
	}
}

// fileInfosFromViewEntries 把一个卷的视图条目转成领域列表条目（目录跨卷去重；在途临时文件
// 不对外可见——与索引/回退路径同一语义）。
func (s *Service) fileInfosFromViewEntries(ctx context.Context, owner string, entries []ExternalEntry,
	volName, subdir string, seenDirs map[string]bool) []FileInfo {
	// 台账**惰性**获取（性能）：`checksumStoreReady` 在台账为空时会触发 `RebuildChecksums`——
	// 那是**全卷遍历 + 逐文件读 sidecar** 级开销。条目已自报 checksum（S2 本地卷 / secretdata /
	// s3）时**不应**再触达台账，否则一次列表白跑一次全卷重建。
	var csAt func(string) string
	ledger := func() func(string) string {
		if csAt == nil {
			csAt = checksumGetter(s.checksumStoreReady(ctx, owner), volName)
		}
		return csAt
	}
	out := make([]FileInfo, 0, len(entries))
	for _, e := range entries {
		if e.IsDir {
			if seenDirs[e.Name] {
				continue
			}
			seenDirs[e.Name] = true
			out = append(out, FileInfo{Name: e.Name, IsDir: true})
			continue
		}
		if IsInflightTempName(e.Name) {
			continue
		}
		relName := e.Name
		if subdir != "" {
			relName = strings.Trim(subdir, "/") + "/" + e.Name
		}
		fi := FileInfo{Name: e.Name, Size: e.Size, ModTime: e.MTime, Volume: volName}
		// 读口径（docs/archive/2026-11-11-checksum-ledger-read-path.md §S1）：**卷自报
		// checksum 优先**（装配层 ListDirView 仅在 `ChecksumType=="sha256"` 时透传，
		// 与 search 路径同口径），未自报时回落台账（过渡期；台账只读化后此兜底随 S3 删）。
		if e.Checksum != "" {
			fi.Checksum = e.Checksum
		} else {
			fi.Checksum = ledger()(relName)
		}
		out = append(out, fi)
	}
	return out
}

// listFallback 是 List 的实时扫描回退（索引不可用时）：逐卷 ReadDir 聚合，语义与索引化前
// 逐字一致（目录条目去重、文件条目带卷名、checksum 按 user/<rel> 键）。仅 index nil 的
// 零值 Service 走此路径；生产装配（New 构造）恒有索引。
func (s *Service) listFallback(ctx context.Context, owner, subdir, volName, rel string) []FileInfo {
	if s.rt.volSet() == nil {
		// 单卷：唯一根 ReadDir（rel 相对租户根）；checksum 走全量台账（无卷维度可区分）。
		return s.listFallbackSingle(owner, subdir, rel,
			checksumGetter(s.checksumStoreReady(ctx, owner), ""))
	}
	// 多卷：owner 视图逐卷聚合（?volume= 已在上层校验）。
	var allFiles []FileInfo
	seenDirs := make(map[string]bool)
	vols := volume.AllowedVolumes(s.rt.volSet().All(), owner)
	if volName != "" {
		vols = []volume.Volume{{Name: volName}}
	}
	for _, v := range vols {
		allFiles = append(allFiles, s.listVolumeDirEntries(ctx, v, owner, subdir, rel, seenDirs)...)
	}
	return allFiles
}

// listFallbackSingle 是单卷回退：唯一根 ReadDir（rel 相对租户根）。
func (s *Service) listFallbackSingle(owner, subdir, rel string, csAt func(rel string) string) []FileInfo {
	tnt := s.rt.tenantOf(owner)
	if tnt == nil || tnt.Root() == nil {
		return nil
	}
	entries, err := tnt.Root().ReadDir(rel)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		s.rt.logger().Warn("读取卷目录失败", "dir", rel, "error", err)
		return nil
	}
	return s.buildFileListEntries(entries, csAt, subdir, tnt.Root())
}

// listVolumeDirEntries 聚合多卷回退中单个卷的目录条目：目录条目去重、文件条目带卷名。
func (s *Service) listVolumeDirEntries(ctx context.Context, v volume.Volume, owner, subdir, rel string,
	seenDirs map[string]bool) []FileInfo {
	// 按卷**逐条**取 checksum（§15.1.1：卷维度键优先，旧键兜底）——同名文件不串值；
	// 不再为每次目录列举拷贝全量台账（O(全库) → O(本目录条目)）。
	csAt := checksumGetter(s.checksumStoreReady(ctx, owner), v.Name)
	var out []FileInfo
	tnt := s.rt.volumeTenant(v.Name, owner)
	if tnt == nil || tnt.Root() == nil {
		return out
	}
	entries, err := tnt.Root().ReadDir(rel)
	if os.IsNotExist(err) {
		return out
	}
	if err != nil {
		s.rt.logger().Warn("读取卷目录失败", "volume", v.Name, "dir", rel, "error", err)
		return out
	}
	for _, e := range s.buildFileListEntries(entries, csAt, subdir, tnt.Root()) {
		if e.IsDir {
			if seenDirs[e.Name] {
				continue
			}
			seenDirs[e.Name] = true
			out = append(out, e)
			continue
		}
		e.Volume = v.Name
		out = append(out, e)
	}
	return out
}

// Search 实现 GET /api/files/search 的领域逻辑：owner 可见卷内按文件名子串递归匹配，
// 可选按标签精确过滤（SearchQuery.Tag 非空时与 Query AND 组合）。
//
// 错误语义：`*HTTPError{400}` = 搜索词与标签都为空 / owner 不可用 / 派生搜索根失败。
func (s *Service) Search(ctx context.Context, q SearchQuery) (ListResult, error) {
	query := strings.TrimSpace(q.Query)
	qLower := strings.ToLower(query)
	tag := strings.TrimSpace(q.Tag)
	// 标签过滤语义（roadmap 11.10-④）：tag 非空时允许 q 为空（按标签过滤全部）；
	// 两者都空 → 400（零回归：缺 q 不得退化为"列全部"）。
	if query == "" && tag == "" {
		return ListResult{Files: []FileInfo{}}, &HTTPError{Status: http.StatusBadRequest, Message: errMsgInvalidPath}
	}
	owner := normalizeOwner(q.Owner)
	// checksum 逐条惰性取（§15.1.1：卷维度键优先、旧键兜底）——不再每请求全量拷贝台账。
	cs := s.checksumLookupFor(ctx, owner)

	// 索引化（roadmap P0）：搜索走内存增量索引（首次全量构建 + 写路径增量维护）。
	// 与旧 WalkDir 实现**逐字一致的语义**由 search_index_test.go 钉住：子串匹配 base name
	// 不区分大小写；目录条目 IsDir=true 只列一次不绑卷；文件 name=完整相对路径带
	// size/mtime/checksum/volume；在途临时文件不参与。owner 租户不可用 → 400（与旧语义
	// 相同：Search 的 400 分支只由空 q 与租户不可用触发）。
	if tnt := s.rt.tenantOf(owner); tnt == nil || tnt.Root() == nil {
		return ListResult{Files: []FileInfo{}}, &HTTPError{Status: http.StatusBadRequest, Message: errMsgInvalidPath}
	}
	results := s.index.search(owner, qLower, tag, cs)
	if vol := strings.TrimSpace(q.Volume); vol != "" {
		filtered := results[:0]
		for _, f := range results {
			if f.Volume == vol {
				filtered = append(filtered, f)
			}
		}
		results = filtered
	}

	var truncated bool
	results, truncated = s.appendExternalVolumeHits(ctx, owner, qLower, tag, q.Volume, q.VolumeTimeout, results)

	// 可选分页（默认 0/0 = 返回全部，兼容既有契约）：Total 恒为全部命中数。
	total := len(results)
	page := paginateEntries(results, q.Offset, q.Limit)
	limit := q.Limit
	if limit <= 0 {
		limit = total // 不分页 ⇒ Limit = Total（既有契约 TestReadContract_SearchLimitEqualsTotal）
	}
	return ListResult{Files: page, Total: total, Offset: q.Offset, Limit: limit, Truncated: truncated}, nil
}

// appendExternalVolumeHits 把 owner 可见**外部卷**的命中项并入 results（设计 2026-10-30 D4）：
// 经 `VolumeViewLister`（装配层视图，含卷状态缓存）递归列举并聚合；缓存命中后为内存遍历。
// 标签是本地卷元数据（外部卷无标签语义）⇒ tag 非空时不遍历外部卷。
func (s *Service) appendExternalVolumeHits(ctx context.Context, owner, qLower, tag, volumeFilter string, volumeTimeout time.Duration, results []FileInfo) ([]FileInfo, bool) {
	// 远端卷递归搜索**默认开启**（功能完整性：远端卷文件必须能被搜到）；仅当运维显式
	// 配置 `volume_state.disable_remote_search: true` 时跳过。成本由
	// search_external.go 的目录缓存 + 深度/条目/超时三重上限控制。
	if s.rt.remoteSearchDisabled() {
		return results, false
	}
	if tag != "" {
		return results, false
	}
	lister, ok := s.rt.volSet().(VolumeViewLister)
	if !ok || lister == nil {
		return results, false
	}
	seenDirs := make(map[string]bool, len(results))
	for _, f := range results {
		if f.IsDir {
			seenDirs[f.Name] = true
		}
	}
	ext, truncated := s.searchExternalVolumes(ctx, lister, owner, strings.TrimSpace(volumeFilter), qLower, seenDirs, volumeTimeout)
	results = append(results, ext...)
	sortSearchResults(results)
	return results, truncated
}

// StatPath 对**已解析**的下载路径取元信息。
//
// `dp` 由装配层的 DownloadPathResolver 能力解析（含 kind 白名单 / 跨卷读定位 / 云任务归属校验）——
// 那属装配层策略，领域侧只消费结果（见包文档「只读面的分工」）。
//
// 错误语义：`*HTTPError{404}` 不存在；`*HTTPError{500}` 其他 IO 错。
// LocateByChecksum 按**内容 sha256** 反查卷内路径（供"重入校验/删除本地原件"等场景解耦改名/搬移）。
//
// rel 为用户桶内相对路径以外的**卷内 rel**（不含 owner 前缀，与卷索引一致）。
// 返回 (paths, supported)：supported=false 表示**未注入该能力**（调用方必须按"不支持"处理，
// 不得当作"无命中"✗，否则会误删/误判）。
func (s *Service) LocateByChecksum(ctx context.Context, volumeName, owner, checksum string) ([]string, bool) {
	l := s.rt.contentLocatorFor()
	if l == nil {
		return nil, false
	}
	return l.LocateByChecksum(ctx, volumeName, owner, checksum)
}

func (s *Service) StatPath(ctx context.Context, dp DownloadPath) (FileStat, error) {
	// **外部卷读源（2026-10-05）**：dp.Source 非 nil → 经装配层服务端读取源 Stat。
	if dp.Source != nil {
		return statExternalSource(ctx, s.rt.logger(), dp)
	}
	info, err := dp.Tenant.Root().Stat(dp.Rel)
	if err != nil {
		if os.IsNotExist(err) {
			return FileStat{}, &HTTPError{Status: http.StatusNotFound, Message: "not found"}
		}
		s.rt.logger().Error(errMsgStatFailed, "file_name", dp.Filename, "error", err.Error())
		return FileStat{}, &HTTPError{Status: http.StatusInternalServerError, Message: "stat error"}
	}
	st := FileStat{IsDir: info.IsDir(), Size: logicalSizeFor(dp.Tenant.Root(), dp.Rel, info), MTime: info.ModTime().UnixNano()}
	// **密文导出模式（?ciphertext=1）**：实体是存储原样密文 ⇒ size 必须用**密文**长度（info.Size()，
	// 而非 logicalSizeFor 的明文长度），且不回明文 checksum；否则客户端「先 stat 再分块」会按
	// 明文坐标规划区间，与 /download/chunk?ciphertext=1 的密文 Content-Range 判据矛盾。
	if dp.Ciphertext && dp.Tenant != nil && dp.Tenant.Root() != nil && dp.Tenant.Root().IsEncrypted() {
		st.Size = info.Size()
		return st, nil
	}
	st.Checksum = s.statChecksumFor(ctx, dp, info, st.Size)
	return st, nil
}

// statChecksumFor 解析 stat 的整文件 checksum（台账 → sidecar → 仅小文件内容哈希）。
// 抽离以控 StatPath 认知复杂度，并集中「不读大文件」的成本判据。
func (s *Service) statChecksumFor(ctx context.Context, dp DownloadPath, info fs.FileInfo, size int64) string {
	csStore, csKey := s.checksumStoreForRead(dp)
	if csStore == nil {
		return ""
	}
	// 卷维度键优先（§15.1.1），旧键由 GetInVolume 内部兜底。
	if cs, ok := checksumGet(csStore, dp.VolumeName, csKey); ok {
		return cs
	}
	if info.IsDir() {
		return ""
	}
	// 台账缺失：先读 meta sidecar（不读内容）；仅**小文件**保留旧的内容哈希回退
	// （checksum.File 会解密并读完整文件：大文件 stat 数分钟，HEAD 可被用作放大攻击）。
	if cs := s.checksumFromSidecar(ctx, dp.Tenant.Root(), dp.Rel); cs != "" {
		return cs
	}
	if size <= statChecksumMaxBytes {
		if cs, cerr := fileChecksumRoot(dp.Tenant.Root(), dp.Rel); cerr == nil {
			return cs
		}
	}
	return ""
}

// statChecksumMaxBytes 是 stat 允许「无台账/无 sidecar 时读内容算哈希」的硬上限：
// 只为兼容既有小文件客户端行为，避免大文件 stat / HEAD 触发整文件读取。
const statChecksumMaxBytes = 1 << 20

// checksumFromSidecar 读本地卷 meta sidecar 的整文件 SHA-256（**不读文件内容**）。
// sidecar 缺失/损坏/无摘要 ⇒ 空（stat 不为此付出整文件读取代价）。
func (s *Service) checksumFromSidecar(ctx context.Context, root *storage.Root, rel string) string {
	if root == nil {
		return ""
	}
	raw, rerr := s.rt.readMetaSidecar(ctx, root, meta.MetaPath(rel))
	if rerr != nil {
		return ""
	}
	fm, uerr := meta.Unmarshal(raw)
	if uerr != nil || fm == nil {
		return ""
	}
	return fm.TotalSHA256
}

// statExternalSource 对外部卷读取源取元信息（可选能力 `ChecksumSource` 生效时一并取
// **明文**整文件 SHA-256——加密卷实体是加密容器，`Stat` 拿不到明文哈希，但可信外部卷经
// meta.Provider 能就地给出 ⇒ 客户端 `mv` 的源校验和门禁与 `X-File-Checksum` 据此工作；
// 无该能力 → 保持旧行为（空，不伪造））。
func statExternalSource(ctx context.Context, logger *slog.Logger, dp DownloadPath) (FileStat, error) {
	info, serr := dp.Source.Stat(ctx)
	if serr != nil {
		logger.Error("外部卷 stat 失败", "file_name", dp.Filename, "volume", dp.VolumeName, "error", serr.Error())
		return FileStat{}, &HTTPError{Status: http.StatusInternalServerError, Message: "stat error"}
	}
	st := FileStat{IsDir: info.IsDir(), Size: info.Size(), MTime: info.ModTime().UnixNano()}
	if cs, ok := dp.Source.(ChecksumSource); ok {
		if sum, ok2 := cs.Checksum(ctx); ok2 {
			st.Checksum = sum
		}
	}
	return st, nil
}

// OpenPath 打开**已解析**的下载路径供读取（调用方负责 Close）。
//
// 与 StatPath 同一分工：`dp` 来自装配层解析。Range/206 由 HTTP 层的 ServeContent 承担，
// 本方法只保证「打开 + 元信息 + checksum（台账命中或实时计算）」。
//
// 错误语义：`*HTTPError{404}` 不存在（errMsgFileNotFound）；`*HTTPError{500}` 打开或
// stat 失败（errMsgOpenFileFailed / "stat 失败"）。
func (s *Service) OpenPath(ctx context.Context, dp DownloadPath) (OpenedFile, error) {
	// **外部卷读源（2026-10-05 通用文件获取）**：dp.Source 非 nil = secretdata 加密卷
	// / 私密外部卷——绕过 Tenant.Root()，经装配层注入的服务端读取源打开（解密转发）。
	if dp.Source != nil {
		return s.openExternalSource(ctx, dp)
	}
	// 所有下载 kind 均经租户根打开（root 相对，防符号链接逃逸）。
	// 先 Stat（加密卷 Stat 返回密文大小，调用方按 opaque 处理），再打开解密流。
	info, serr := dp.Tenant.Root().Stat(dp.Rel)
	if serr != nil {
		if os.IsNotExist(serr) {
			return OpenedFile{}, &HTTPError{Status: http.StatusNotFound, Message: errMsgFileNotFound}
		}
		s.rt.logger().Error("stat 文件失败", "file_name", dp.Filename, "error", serr.Error())
		return OpenedFile{}, &HTTPError{Status: http.StatusInternalServerError, Message: errMsgStatFailed}
	}
	// 审查 P3：目录不可下载——显式 400（此前 ServeContent 对目录 seek 失败返回
	// 平台相关的 403/500，语义不统一）。目录下载是用户误操作，明确拒绝。
	if info.IsDir() {
		return OpenedFile{}, &HTTPError{Status: http.StatusBadRequest, Message: msgChunkIsDir}
	}
	// 显式请求密文（?ciphertext=1）：at-rest 加密卷返回**存储原样**字节（不解密）——
	// 加密只在存储层，用户常规访问恒为明文；此开关供备份/迁移/带外校验。
	if dp.Ciphertext && dp.Tenant.Root().IsEncrypted() {
		return s.openCiphertext(dp, info)
	}
	file, err := dp.Tenant.Root().OpenDecrypted(dp.Rel)
	if err != nil {
		if os.IsNotExist(err) {
			return OpenedFile{}, &HTTPError{Status: http.StatusNotFound, Message: errMsgFileNotFound}
		}
		s.logReadFailureThrottled(dp.Filename, "", err)
		return OpenedFile{}, &HTTPError{Status: http.StatusInternalServerError, Message: errMsgOpenFileFailed}
	}
	if file == nil {
		s.rt.logger().Error("OpenDecrypted 返回 nil 句柄", "file_name", dp.Filename)
		return OpenedFile{}, &HTTPError{Status: http.StatusInternalServerError, Message: errMsgOpenFileFailed}
	}

	// 信任保证演进：下载流逐分块校验（读回比对 meta，异常 fail-closed）。装配层未注入
	// meta 能力 / skip_verify / meta 缺失 → 返回 nil 直通（零回归）。仅可 Seek 流可校验
	// （ServeContent 需求一致——不可 Seek 不校验，后续断言 500）。
	if srf, ok := file.(SeekReadCloser); ok {
		if vf, verr := s.rt.verifyDownload(ctx, dp.Tenant.Root(), dp.Rel, srf); verr != nil {
			_ = file.Close()
			s.rt.logger().Error("下载校验装配失败", "file_name", dp.Filename, "error", verr.Error())
			return OpenedFile{}, &HTTPError{Status: http.StatusInternalServerError, Message: errMsgOpenFileFailed}
		} else if vf != nil {
			file = vf
		}
	}

	out := OpenedFile{File: file, Info: info}
	s.attachChecksum(dp, file, &out)
	return out, nil
}

// openCiphertext 打开 at-rest 加密卷的**存储原样**字节（?ciphertext=1，不解密）——
// info 为上方 raw Stat（真实密文大小，raw *os.File 原生可 Seek，Range/Content-Length 正确）；
// 不接明文的 meta 校验与 checksum 台账（那份描述明文，不适用于密文响应）。
func (s *Service) openCiphertext(dp DownloadPath, info os.FileInfo) (OpenedFile, error) {
	raw, oerr := dp.Tenant.Root().Open(dp.Rel)
	if oerr != nil {
		if os.IsNotExist(oerr) {
			return OpenedFile{}, &HTTPError{Status: http.StatusNotFound, Message: errMsgFileNotFound}
		}
		s.rt.logger().Error("打开密文文件失败", "file_name", dp.Filename, "error", oerr.Error())
		return OpenedFile{}, &HTTPError{Status: http.StatusInternalServerError, Message: errMsgOpenFileFailed}
	}
	return OpenedFile{File: raw, Info: info}, nil
}

// attachChecksum 为 OpenedFile 填充 SHA-256 checksum（台账命中或实时计算，零额外 I/O）。
func (s *Service) attachChecksum(dp DownloadPath, file io.Reader, out *OpenedFile) {
	// 统一 per-tenant store + 根内相对路径 key（无 owner 前缀，与写端 checksumStoreFor 一致）。
	csStore, csKey := s.checksumStoreForRead(dp)
	if csStore == nil {
		return
	}
	if cs, ok := checksumGet(csStore, dp.VolumeName, csKey); ok {
		out.Checksum = cs
		return
	}
	if cs, cerr := checksumReader(file); cerr == nil {
		checksumSet(csStore, dp.VolumeName, csKey, cs)
		out.Checksum = cs
	} else {
		s.rt.logger().Warn("计算文件 checksum 失败", "error", cerr.Error(), "file_name", dp.Filename)
	}
}

// openExternalSource 打开外部卷服务端读取源（2026-10-05 通用文件获取 A/C 态）：
// dp.Source 非 nil = secretdata 加密卷 / 私密明文外部卷——绕过 Tenant.Root()，
// 经装配层注入的服务端读取源 Stat + Open（解密转发 / 整流）。ctx 贯穿（评审 I-3
// 修复：此前用 Background 丢弃请求 ctx，client 断开不中止在途解密读）。
func (s *Service) openExternalSource(ctx context.Context, dp DownloadPath) (OpenedFile, error) {
	info, serr := dp.Source.Stat(ctx)
	if serr != nil {
		s.rt.logger().Error("外部卷 stat 文件失败", "file_name", dp.Filename, "volume", dp.VolumeName, "error", serr.Error())
		return OpenedFile{}, &HTTPError{Status: http.StatusInternalServerError, Message: errMsgStatFailed}
	}
	if info.IsDir() {
		return OpenedFile{}, &HTTPError{Status: http.StatusBadRequest, Message: msgChunkIsDir}
	}
	seeker, oerr := dp.Source.Open(ctx)
	if oerr != nil {
		s.logReadFailureThrottled(dp.Filename, dp.VolumeName, oerr)
		return OpenedFile{}, &HTTPError{Status: http.StatusInternalServerError, Message: errMsgOpenFileFailed}
	}
	out := OpenedFile{File: seeker, Info: info}
	// 外部读取源声明 ChecksumSource（secretdata/trusted 的明文 SHA-256）时一并透出：
	// 供 `/download` 写 X-File-Checksum 与强 ETag（If-Range 条件请求/断点续传依赖）。
	// Open 通常已读并缓存同一次请求的 FileMeta ⇒ 这里再取是零额外远端读。
	if cs, ok := dp.Source.(ChecksumSource); ok && !dp.Ciphertext {
		if sum, ok2 := cs.Checksum(ctx); ok2 {
			out.Checksum = sum
		}
	}
	return out, nil
}

// checksumStoreReady 返回可用于**逐条**查询的台账（未装配 ⇒ nil）；台账为空时按 owner
// 触发**一次**自愈重建。判空用 O(1) 的 Len（不再 GetAll 全量拷贝）。
func (s *Service) checksumStoreReady(ctx context.Context, owner string) checksum.ChecksumStoreIface {
	st := s.rt.checksumStore(owner)
	if st == nil {
		return nil
	}
	if lc, ok := st.(checksum.LenCounter); ok && lc.Len() == 0 && s.checksumRebuildAllowed(owner) {
		if n, err := s.RebuildChecksums(ctx, owner); err == nil && n > 0 {
			s.rt.logger().Info("checksum 台账已从对象 meta 重建", "owner", owner, "entries", n)
		}
	}
	return st
}

// checksumLookupFor 返回搜索期**逐条惰性**取 checksum 的查找器（O(1)/次，无全量拷贝）：
// 卷维度键优先、旧无卷键兜底（§15.1.1 迁移兼容）。台账为空时按 owner **一次**自愈重建
// （与既有全量入口同语义；判空用 O(1) 的 Len，避免 GetAll 拷贝）。
func (s *Service) checksumLookupFor(ctx context.Context, owner string) checksumLookup {
	st := s.checksumStoreReady(ctx, owner)
	if st == nil {
		return nil
	}
	return func(vol, rel string) string {
		if sum, ok := checksumGet(st, vol, "user/"+rel); ok {
			return sum
		}
		return ""
	}
}

// asHTTPError 取出 *HTTPError（非该类型返回 nil）。
func asHTTPError(err error) *HTTPError {
	if he, ok := errors.AsType[*HTTPError](err); ok {
		return he
	}
	return nil
}

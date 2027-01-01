// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// tags.go 是文件标签系统（roadmap 11.10-④ / docs/archive/2026-09-24-file-tags.md）
// 的领域实现：
//
//   - tagsStore：per-owner 持久化（meta 桶 <owner>/meta/tags/<sha256(rel)>.json，
//     单文件原子写），是标签的**权威事实源**（内存索引只是缓存：索引丢失/失效重建时
//     从 store 重新合并，见 search_index.go 的 walkUserRoot / buildLocked）；
//     **经 storage.Root 读写**（at-rest 加密卷 → 标签密文落盘；封印路径 → 恒拒）。
//     此前是裸 os I/O + 绝对路径：标签属**用户数据**，在加密卷上明文落盘使加密承诺落空，
//     且绕过封印（整卷封装下仍能往被封装区间写标签）；
//   - TagFiles：写路径增量——store 原子写（成功才继续）→ index.setTags（COW 替换指针）；
//   - SearchQuery.Tag：search?tag= 精确匹配（与 q 的 base/contentTokens 匹配 AND 组合）。
//
// 校验规则：标签 `[A-Za-z0-9_\p{L}-]{1,32}`（1-32 字符），每文件 ≤20 个（去重后），
// 自动去重排序。文件不存在 → 404；标签非法/超量 → 400（**整批拒绝**，不部分成功）；
// store 写失败 → 500 且索引不更新（索引只是缓存，下次构建以 store 为准）。

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/cocomhub/sproxy/internal/httpx"
	"github.com/cocomhub/sproxy/pkg/files/meta"
	"github.com/cocomhub/sproxy/pkg/pathguard"
	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"

	"github.com/cocomhub/sproxy/pkg/volume/metastore"
)

// errMsgTagsInvalid / errMsgTagsTooMany / errMsgFileNotFound 是标签族的失败响应文案。
const (
	errMsgTagsInvalid = "标签非法：仅允许字母/数字/下划线/中划线/Unicode 字母，长度 1-32"
	errMsgTagsTooMany = "标签数量超限：每个文件最多 20 个标签"
)

// maxTagsPerFile 是每个文件的最大标签数（设计文档：≤20）。
const maxTagsPerFile = 20

// tagPattern 是标签合法性正则（设计文档：`[A-Za-z0-9_\p{L}-]{1,32}`）。
// Go 的 regexp 用 `\pL`（无花括号）表 Unicode 字母段。
var tagPattern = regexp.MustCompile(`^[A-Za-z0-9_\pL-]{1,32}$`)

// TagsRequest 是 POST /api/tags 的 JSON body 批量形态（{files, tags}）。
type TagsRequest struct {
	Files []string `json:"files"`
	Tags  []string `json:"tags"`
}

// normalizeTags 校验并规范化标签列表：去重、排序；非法/超量返回错误。
// 入参可含重复（幂等）；空列表合法（清空标签）。
func normalizeTags(tags []string) ([]string, error) {
	if len(tags) > maxTagsPerFile {
		return nil, errors.New(errMsgTagsTooMany)
	}
	seen := make(map[string]struct{}, len(tags))
	out := make([]string, 0, len(tags))
	for _, t := range tags {
		t = strings.TrimSpace(t)
		if t == "" {
			continue // 空串忽略（与去重同幂等语义）
		}
		if !tagPattern.MatchString(t) {
			return nil, errors.New(errMsgTagsInvalid)
		}
		if _, ok := seen[t]; ok {
			continue
		}
		seen[t] = struct{}{}
		out = append(out, t)
	}
	slices.Sort(out)
	return out, nil
}

// tagsContain 判断标签列表是否精确含 tag（搜索 tag= 过滤用）。
func tagsContain(tags []string, tag string) bool {
	return slices.Contains(tags, tag)
}

// ---- tagsStore（权威事实源） ----

// tagStoreFile 是单文件 store 的 JSON 结构（未来可扩展，当前仅 tags）。
type tagStoreFile struct {
	Tags []string `json:"tags"`
}

// tagsStoreRel 返回某文件标签文件的租户根相对路径：`meta/user/<rel>.tags`。
// rel 是相对 user 桶的路径（如 sub/f.txt）。
//
// **为什么从哈希派生改为路径派生**（2026-12 用户裁定）：旧形态
// `meta/tags/<sha256(rel)>.json` 把 rel 揉进哈希，导致三类反复出现的缺陷：
//   - rename 必须**逐文件重算哈希**（目录改名要遍历整棵子树）；
//   - 删除/回收站清空要**两处同步**（漏一处即成永久孤儿，实测修过 3 次）；
//   - 标签与 meta（`meta/<rel>.meta`，路径派生）无法用同一套迁移逻辑。
//
// 新形态与 meta **同目录同前缀、同派生方式**（`meta/user/<rel>.{meta,tags}`）⇒
// rename 只需整文件改名、删除与 meta 同一处、心智模型统一。
//
// 仍留在**默认卷租户根**（不跟随文件所在卷）：外部卷后端（baidupcs/pikpak/s3/cluster）
// 都不实现 `UpdateMetaExtra`，若把标签塞进卷内 meta 则外部卷文件将无法打标。
func tagsStoreRel(rel string) string {
	return filepath.ToSlash(filepath.Join("meta", "user", filepath.ToSlash(rel))) + ".tags"
}

// maxTagsFileBytes 是标签文件读取上界（防注入超大 JSON 的 OOM；标签本身有 ≤20×32 字符
// 的校验上限，1MiB 已远超正常体量）。超限 = 视为损坏 → 与「未打标」同语义。
const maxTagsFileBytes = 1 << 20

// tagRelKey 把用户可见路径归一为**纯用户 rel**（去 user/ 桶前缀），与打标的 relKey 同口径，
// 但不做存在性探测（读取标签不需要——未打标即空）。
func (s *Service) tagRelKey(tnt *storage.Tenant, filename string) (string, error) {
	remotePath, verr := pathguard.ValidateFilePath(filename)
	if verr != nil {
		return "", verr
	}
	userRel, ok := tnt.UserRel(remotePath)
	if !ok {
		return "", errors.New(errMsgInvalidPath)
	}
	relKey := strings.TrimPrefix(userRel, tnt.UserRoot()+"/")
	if relKey == userRel {
		return "", errors.New(errMsgInvalidPath)
	}
	return relKey, nil
}

// tagBackend 是「某个文件的标签读写后端」——由 tagBackendFor 按**能力协商**选出。
type tagBackend interface {
	load(ctx context.Context) []string
	store(ctx context.Context, tags []string) error
}

// tagBackendFor 是**唯一的标签存储协商点**（用户裁定 2026-12：
// 「先检查实现能力接口就直接用卷能力，否则用通用逻辑管理 meta」）：
//
//  1. **卷自带 meta 能力**（`meta.Provider` + `MetaExtraUpdater`，如 secretdata / trusted）
//     ⇒ 直接用卷能力，标签进**该卷原生 meta** 的 `Extra["tags"]`（**不产生额外 .meta 文件**）；
//  2. **本地卷**（`FileMetaPolicy` 的 `MetaTagsUpdater`）⇒ meta 桶 `FileMeta.Tags`
//     （有 meta 桶配额记账，是唯一会记账的通道）；
//  3. **裸外部卷**（有 FS、无原生 meta，如直接挂载的 s3/baidupcs）⇒ 通用逻辑：
//     `pkg/volume/metastore` 在**该卷**写 `.meta`（原子 tmp→rename）；
//  4. 都不行（只读卷等）⇒ 本地默认卷的 `.tags` 文件（功能兜底）。
func (s *Service) tagBackendFor(owner string, tnt *storage.Tenant, rel string) tagBackend {
	v, ok := s.resolveTagVolume(context.Background(), owner, userRelKey(rel))
	if !ok && tnt != nil && tnt.Root() != nil {
		// 索引与外部探测都不命中，但调用方明确给了本地租户 ⇒ 按本地卷处理（保持旧语义）。
		v = tagVolume{Tnt: tnt}
	}
	return tagBackendForVolume(v, s.rt.fileMeta, owner, rel)
}

// nativeMetaTags 用卷自带的原生 meta 承载标签（`Extra["tags"]`）。
// `rel` 是**卷内完整路径**（含 owner 前缀，如 `<owner>/user/testdata/x.bin`）——
// 与卷自身索引键同源，**不得**再套 `userRelKey`。
type nativeMetaTags struct {
	prov meta.Provider
	upd  syncpkg.MetaExtraUpdater
	rel  string
}

// extraTagsKey 是 `meta.TagsExtraKey` 的包内别名（历史引用点；单一事实源在 meta 包）。
const extraTagsKey = meta.TagsExtraKey

func (b nativeMetaTags) load(ctx context.Context) []string {
	fm, err := b.prov.FileMeta(ctx, b.rel)
	if err != nil || fm == nil {
		return nil
	}
	return meta.EffectiveTags(fm)
}

func (b nativeMetaTags) store(ctx context.Context, tags []string) error {
	if len(tags) == 0 {
		ctx = syncpkg.WithMetaUpdateMode(ctx, syncpkg.MetaUpdateDelete)
		return b.upd.UpdateMetaExtra(ctx, b.rel, map[string]any{meta.TagsExtraKey: nil})
	}
	return b.upd.UpdateMetaExtra(ctx, b.rel, map[string]any{meta.TagsExtraKey: tags})
}

// localMetaTags 用本地卷 meta 桶（`FileMeta.Tags`），带配额记账；meta 缺失时回落 `.tags`。
type localMetaTags struct {
	upd      MetaTagsUpdater
	policy   FileMetaPolicy
	root     *storage.Root
	owner    string
	rel      string
	fallback fileTags
}

func (b localMetaTags) load(ctx context.Context) []string {
	// 读走 FileMetaPolicy.ReadMetaRaw（与写通道同一 policy，避免第二条读路径）。
	if p := b.policy; p != nil {
		if raw, err := p.ReadMetaRaw(ctx, b.root, meta.MetaPath(userRelKey(b.rel))); err == nil {
			if fm, uerr := meta.Unmarshal(raw); uerr == nil {
				if tags := meta.EffectiveTags(fm); len(tags) > 0 {
					return tags
				}
			}
		}
	}
	return b.fallback.load(ctx)
}

func (b localMetaTags) store(ctx context.Context, tags []string) error {
	err := b.upd.UpdateMetaTags(ctx, b.owner, b.root, userRelKey(b.rel), tags)
	if err == nil {
		return nil
	}
	if !errors.Is(err, ErrMetaUnavailable) {
		return err // 真失败：不回落，避免"一半在 meta 一半在文件"
	}
	return b.fallback.store(ctx, tags)
}

// fsMetaTags 用通用逻辑：在外部卷上写 `.meta`（原子 tmp→rename + Validate）。
type fsMetaTags struct {
	st  metastore.Store
	rel string
}

func (b fsMetaTags) load(ctx context.Context) []string {
	raw, err := b.st.Read(ctx, meta.MetaPath(userRelKey(b.rel)))
	if err != nil {
		return nil
	}
	fm, uerr := meta.Unmarshal(raw)
	if uerr != nil {
		return nil
	}
	return meta.EffectiveTags(fm)
}

func (b fsMetaTags) store(ctx context.Context, tags []string) error {
	mrel := meta.MetaPath(userRelKey(b.rel))
	raw, err := b.st.Read(ctx, mrel)
	if err != nil {
		return err // 无基线：不凭空造
	}
	fm, uerr := meta.Unmarshal(raw)
	if uerr != nil {
		return uerr
	}
	meta.SetTags(fm, tags)
	if verr := meta.Validate(fm); verr != nil {
		return verr
	}
	data, merr := meta.Marshal(fm)
	if merr != nil {
		return merr
	}
	return b.st.Write(ctx, mrel, data)
}

// fileTags 是兜底：本地默认卷的 `.tags` 文件（只读卷等无 meta 通道时）。
type fileTags struct {
	tnt *storage.Tenant
	rel string
}

func (b fileTags) load(ctx context.Context) []string { return loadTagsFromStore(b.tnt, b.rel) }

func (b fileTags) store(ctx context.Context, tags []string) error {
	return saveTagsToStore(b.tnt, b.rel, tags)
}

// tagsFor 读取某文件的标签（**生产路径唯一入口**）。
func (s *Service) tagsFor(owner string, tnt *storage.Tenant, rel string) []string {
	if tnt == nil || tnt.Root() == nil {
		return nil
	}
	if tags, ok := s.cachedTagRead(owner, rel); ok {
		return tags
	}
	tags := s.tagBackendFor(owner, tnt, rel).load(context.Background())
	s.cacheTagRead(owner, rel, tags)
	return tags
}

// setTagsFor 写入某文件的标签（**生产路径唯一入口**）。
func (s *Service) setTagsFor(owner string, tnt *storage.Tenant, rel string, tags []string) error {
	if tnt == nil || tnt.Root() == nil {
		return errors.New("标签存储路径派生失败")
	}
	if err := s.tagBackendFor(owner, tnt, rel).store(context.Background(), tags); err != nil {
		return err
	}
	s.invalidateTagRead(owner, rel)
	return nil
}

// metaAssertProvider 断言 FS 是否提供卷原生 meta 读取（secretdata / trusted 等）。
func metaAssertProvider(fs syncpkg.FS) (meta.Provider, bool) {
	p, ok := fs.(meta.Provider)
	return p, ok
}

// userRelKey 把纯用户 rel 转成 meta 键空间（含 `user/` 前缀）。
func userRelKey(rel string) string {
	if strings.HasPrefix(rel, "user/") {
		return rel
	}
	return "user/" + rel
}

// loadTagsFromStore 读取某文件的标签（缺失/损坏 → nil，与「未打标」同语义）。
func loadTagsFromStore(t *storage.Tenant, rel string) []string {
	if t == nil || t.Root() == nil {
		return nil
	}
	// 经 Root 的解密读（非加密卷 = 普通读；加密卷 = 透明解密）。
	// 注：旧形态（`meta/tags/<sha256>.json`）的兼容回落已移除——本仓只有单实例测试环境，
	// 存量数据用一次性脚本迁移（见 PR 说明），不再长期保留兼容代码。
	if tags, ok := readTagsAt(t, tagsStoreRel(rel)); ok {
		return tags
	}
	return nil
}

// readTagsAt 读取指定路径的标签文件（缺失/损坏/超限 → (nil,false)，与「未打标」同语义）。
func readTagsAt(t *storage.Tenant, storeRel string) ([]string, bool) {
	rc, err := t.Root().OpenDecrypted(storeRel)
	if err != nil {
		return nil, false // 缺失/不可读/（加密卷上的）历史明文标签 → 未打标
	}
	data, rerr := io.ReadAll(io.LimitReader(rc, maxTagsFileBytes+1))
	_ = rc.Close()
	if rerr != nil || len(data) > maxTagsFileBytes {
		return nil, false
	}
	var f tagStoreFile
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, false
	}
	if len(f.Tags) == 0 {
		return nil, false
	}
	slices.Sort(f.Tags)
	return f.Tags, true
}

// saveTagsToStore 原子写某文件的标签（tmp + rename；meta/tags 目录自动建）。
// 空标签 = 删除该标签文件（幂等；避免空文件残留）。
func saveTagsToStore(t *storage.Tenant, rel string, tags []string) error {
	if t == nil || t.Root() == nil {
		return errors.New("标签存储路径派生失败")
	}
	root := t.Root()
	storeRel := tagsStoreRel(rel)
	if len(tags) == 0 {
		if err := root.Remove(storeRel); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	data, err := json.Marshal(tagStoreFile{Tags: tags})
	if err != nil {
		return err
	}
	if dir := filepath.ToSlash(filepath.Dir(storeRel)); dir != "." && dir != "" {
		if err := root.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	tmpRel := storeRel + ".tmp"
	// 经 Root 的加密写（非加密卷 = 普通写）+ tmp→rename 原子替换（AtomicRename 处理
	// Windows「目标已存在」语义）。
	w, werr := root.OpenFileEncrypted(tmpRel, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if werr != nil {
		return werr
	}
	if _, cerr := w.Write(data); cerr != nil {
		_ = w.Close()
		_ = root.Remove(tmpRel)
		return cerr
	}
	if cerr := w.Close(); cerr != nil {
		_ = root.Remove(tmpRel)
		return cerr
	}
	if rerr := atomicRenameRoot(root, tmpRel, storeRel); rerr != nil {
		_ = root.Remove(tmpRel) // Windows 并发 rename 失败：清理 tmp 残留
		return rerr
	}
	return nil
}

// deleteTagsFromStore 删除某文件的标签文件（rmdir 子树清理 / rename 搬移旧键用）。
func deleteTagsFromStore(t *storage.Tenant, rel string) {
	if t == nil || t.Root() == nil {
		return
	}
	_ = t.Root().Remove(tagsStoreRel(rel))
}

// tagsTenant 返回 owner 的标签权威租户（默认卷 = 唯一根；多卷时默认卷持有
// meta/tags——与 checksum 台账同一「默认卷权威」约定）。
func (s *Service) tagsTenant(owner string) *storage.Tenant {
	owner = normalizeOwner(owner)
	return s.rt.tenantOf(owner)
}

// TagFiles 打标/清空标签：store 原子写（成功才继续）→ index.setTags（COW 替换指针）。
//
// 错误语义（*HTTPError）：
//   - 400：标签非法 / 超量（**整批拒绝**，不部分成功）；
//   - 404：任一文件不存在（**整批拒绝**）；
//   - 500：tagsStore 写失败（索引不更新——索引只是缓存，下次构建以 store 为准）。
func (s *Service) TagFiles(owner string, rels, tags []string) error {
	owner = normalizeOwner(owner)
	normTags, err := normalizeTags(tags)
	if err != nil {
		return &HTTPError{Status: http.StatusBadRequest, Message: err.Error()}
	}
	if len(rels) == 0 {
		return &HTTPError{Status: http.StatusBadRequest, Message: "文件列表不能为空"}
	}
	// 租户校验（owner 不可用 → 400）。
	tnt := s.tagsTenant(owner)
	if tnt == nil || tnt.Root() == nil {
		return &HTTPError{Status: http.StatusBadRequest, Message: errMsgInvalidPath}
	}
	// 路径校验 + 存在性检查（整批拒绝：任一非法/不存在 → 整体失败，不部分成功）。
	// 存在性经卷定位（locateForRead 语义：owner 视图内任意卷命中即存在）。
	keys, err := s.validateTagRels(owner, tnt, rels)
	if err != nil {
		return err
	}
	// 批量写 store（每文件原子写）；任一失败 → 500（已写的不回滚：索引未更新，
	// 下次构建以 store 为准——与设计文档「索引只是缓存」一致）。见 applyTagsToStoreAndIndex。
	return s.applyTagsToStoreAndIndex(owner, tnt, keys, normTags)
}

// tagSaveHTTPError 把「标签写入失败」映射为 HTTP 错误（**唯一实现**，纯函数便于单测）。
//
// 并发语义（2026-12-04）：打标与 rename/delete 并发时条目可能已被移走 ⇒ 这是客户端可见的
// 「文件不存在」（404），不是服务器内部错误（500）。判据用标准哨兵 `fs.ErrNotExist`
// （`syncpkg.IsNotExist`），不新增私有哨兵。
func tagSaveHTTPError(err error) *HTTPError {
	if syncpkg.IsNotExist(err) {
		return &HTTPError{Status: http.StatusNotFound, Message: errMsgFileNotFound}
	}
	// 能力缺失 ≠ 服务器内部故障（2026-12-10 真机实测：外部卷 baidupcs 未实现 MetaExtraUpdater，
	// 打标返回 500 ⇒ 用户以为服务坏了）。501 语义明确，客户端可判定「该卷不支持」并跳过。
	if errors.Is(err, syncpkg.ErrUnsupported) {
		return &HTTPError{Status: http.StatusNotImplemented,
			Message: "该卷不支持标签（后端未实现 meta 扩展更新）；请在支持 sidecar meta 的卷上使用"}
	}
	return &HTTPError{Status: http.StatusInternalServerError, Message: "标签保存失败"}
}

// validateTagRels 校验 + 规范化打标文件列表（路径校验 + UserRel + 存在性检查），
// 整批拒绝：任一非法/不存在 → 整体失败，不部分成功。存在性经卷定位（locateForRead
// 语义：owner 视图内任意卷命中即存在）。返回相对 user 桶的 key 列表。
func (s *Service) validateTagRels(owner string, tnt *storage.Tenant, rels []string) ([]string, error) {
	keys := make([]string, 0, len(rels))
	userRels := make([]string, 0, len(rels))
	// 路径校验先串行完成（错误优先级：非法路径 > 不存在；保持原语义）。
	for _, rel := range rels {
		remotePath, vErr := pathguard.ValidateFilePath(rel)
		if vErr != nil {
			return nil, &HTTPError{Status: http.StatusBadRequest, Message: vErr.Error()}
		}
		userRel, ok := tnt.UserRel(remotePath)
		if !ok {
			return nil, &HTTPError{Status: http.StatusBadRequest, Message: errMsgInvalidPath}
		}
		relKey := strings.TrimPrefix(userRel, tnt.UserRoot()+"/")
		if relKey == userRel {
			return nil, &HTTPError{Status: http.StatusBadRequest, Message: errMsgInvalidPath}
		}
		keys = append(keys, relKey)
		userRels = append(userRels, userRel)
	}
	// 存在性检查并行（外部卷每次 ~0.5s RTT；批量打标 N 个文件串行会累加 N×RTT）。
	if !parallelExists(len(userRels), tagProbeConcurrency, func(i int) bool {
		return s.fileExistsForTag(owner, userRels[i])
	}) {
		return nil, &HTTPError{Status: http.StatusNotFound, Message: errMsgFileNotFound}
	}
	return keys, nil
}

// tagProbeConcurrency 是打标前逐文件存在性探测的并发上限（与 rmdir 探测同量级）。
const tagProbeConcurrency = 8

// parallelExists 对 [0,n) 做有界并行判定，全部为 true 才返回 true。
func parallelExists(n, limit int, fn func(int) bool) bool {
	if n == 0 {
		return true
	}
	if limit < 1 {
		limit = 1
	}
	var allTrue atomic.Bool
	allTrue.Store(true)
	sem := make(chan struct{}, limit)
	var wg sync.WaitGroup
	for i := range n {
		sem <- struct{}{}
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			defer func() { <-sem }()
			if !fn(i) {
				allTrue.Store(false)
			}
		}(i)
	}
	wg.Wait()
	return allTrue.Load()
}

// tagWriteConcurrency 是批量打标的并发上限：远端 meta 原子写是延迟大头，4 路足以隐藏
// 单次 RTT，又不会对网盘/后端造成明显压力（并发过大反而触发限流）。
const tagWriteConcurrency = 4

// dedupeTagKeys 按首次出现顺序去重（客户端可能重复提交同一文件）。
func dedupeTagKeys(keys []string) []string {
	if len(keys) < 2 {
		return keys
	}
	seen := make(map[string]struct{}, len(keys))
	out := keys[:0]
	for _, k := range keys {
		if _, ok := seen[k]; ok {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, k)
	}
	return out
}

// tagWriteParallel 以最多 limit 路并发执行 fn，返回**首个**错误；出错后不再启动新任务
// （已在跑的任务让它们自然结束，避免半途取消远端写导致状态不明）。
func tagWriteParallel(keys []string, limit int, fn func(string) error) error {
	if limit < 1 {
		limit = 1
	}
	var (
		wg       sync.WaitGroup
		once     sync.Once
		firstErr error
		stop     atomic.Bool
	)
	sem := make(chan struct{}, limit)
	for _, key := range keys {
		if stop.Load() {
			break
		}
		sem <- struct{}{}
		if stop.Load() { // 等待令牌期间已有任务失败 ⇒ 不再启动
			<-sem
			break
		}
		wg.Add(1)
		go func(k string) {
			defer wg.Done()
			defer func() { <-sem }()
			if err := fn(k); err != nil {
				once.Do(func() { firstErr = err })
				stop.Store(true)
			}
		}(key)
	}
	wg.Wait()
	return firstErr
}

// applyTagsToStoreAndIndex 批量写 store（每文件原子写）与索引写路径增量（COW 替换指针）：
// 任一 store 写失败 → 500（已写的不回滚：索引未更新，下次构建以 store 为准——与设计
// 文档「索引只是缓存」一致）；索引未构建（nil 索引）时跳过——首次搜索会全量构建并从
// store 合并。
func (s *Service) applyTagsToStoreAndIndex(owner string, tnt *storage.Tenant, keys, normTags []string) error {
	keys = dedupeTagKeys(keys)
	// 并行写不同文件的 meta（远端原子写 ~0.2-0.5s/个；串行会让批量打标 5s+）。
	// 任一失败 ⇒ 停止启动新写入（已写不回滚，与既有语义一致）。
	err := tagWriteParallel(keys, tagWriteConcurrency, func(key string) error {
		if werr := s.setTagsFor(owner, tnt, key, normTags); werr != nil {
			// **不得丢弃真实原因**（2026-12-03 真机教训：只回「标签保存失败」导致无法定位，
			// 实际是 `UpdateMetaExtra 文件不存在` 来自卷内路径口径错误）。
			s.rt.logger().Error("标签保存失败", "rel", key, "error", werr.Error())
			return werr
		}
		return nil
	})
	if err != nil {
		return tagSaveHTTPError(err)
	}
	if s.index != nil {
		for _, key := range keys {
			s.index.setTags(owner, key, normTags)
		}
	}
	return nil
}

// fileExistsForTag 探测 owner 视图内 userRel 是否已存在（目录不算——打标对象是文件）。
// 经 locateForRead 全视图定位（AD-6 ACL 收口，默认卷被排除不得回落）。
func (s *Service) fileExistsForTag(owner, userRel string) bool {
	v, ok := s.resolveTagVolume(context.Background(), owner, userRel)
	if !ok {
		return false
	}
	if v.Tnt != nil && v.Tnt.Root() != nil {
		info, err := v.Tnt.Root().Stat(userRel)
		return err == nil && !info.IsDir()
	}
	// 外部卷：已由 ExternalStat 确认存在（且非目录无法区分，打标按文件处理）。
	return true
}

// Tags 处理 POST /api/tags。
//
// 两种形态（设计文档）：
//   - 查询参数：POST /api/tags?filename=<name>&tags=a,b,c（单个文件）；
//   - JSON body：{"files": [...], "tags": [...]}（批量，body 存在时优先）。
//
// 成功 → 200 {"success":true,"message":"标签已更新"}；失败按 *HTTPError 状态码回包。
// TagsRead 是 `GET /api/tags?filename=<rel>`：读单个文件的标签（2026-12，
// 配套 sclient 命令行 meta/tags 能力）。返回 `{"tags":[...]}`（空 = 未打标）。
//
// 只读：不改任何状态；`filename` 缺失 ⇒ 400。
func (s *Service) TagsRead(w http.ResponseWriter, r *http.Request) {
	owner := s.rt.actorOf(r)
	filename := r.URL.Query().Get("filename")
	if filename == "" {
		s.sendJSON(w, UploadResponse{Success: false, Message: "filename 不能为空"}, http.StatusBadRequest)
		return
	}
	// **只做路径合法性校验，不做存在性校验**：读取是幂等的（未打标 = 空），
	// 且存在性探测依赖卷索引——外部卷（baidupcs/secretdata）刚上传的文件可能尚未进索引，
	// 用打标那套 `validateTagRels` 会把"存在但未索引"误报成 404（实测踩到）。
	tnt := s.tagsTenant(owner)
	if tnt == nil || tnt.Root() == nil {
		s.sendJSON(w, UploadResponse{Success: false, Message: errMsgInvalidPath}, http.StatusBadRequest)
		return
	}
	relKey, perr := s.tagRelKey(tnt, filename)
	if perr != nil {
		s.sendJSON(w, UploadResponse{Success: false, Message: perr.Error()}, http.StatusBadRequest)
		return
	}
	tags := s.tagsFor(owner, tnt, relKey)
	if tags == nil {
		tags = []string{}
	}
	s.sendJSON(w, map[string]any{"success": true, "tags": tags}, http.StatusOK)
}

func (s *Service) Tags(w http.ResponseWriter, r *http.Request) {
	owner := s.rt.actorOf(r)
	rels, tags, handled := s.parseTagsBody(w, r)
	if handled {
		return
	}
	// 查询参数形态兜底（body 未提供批量或 body 为空）。
	if len(rels) == 0 {
		filename := r.URL.Query().Get("filename")
		if filename == "" {
			s.sendJSON(w, UploadResponse{Success: false, Message: "filename 不能为空"}, http.StatusBadRequest)
			return
		}
		rels = []string{filename}
		if raw := r.URL.Query().Get("tags"); raw != "" {
			tags = strings.Split(raw, ",")
		}
	}
	if err := s.TagFiles(owner, rels, tags); err != nil {
		if he := asHTTPError(err); he != nil {
			s.sendJSON(w, UploadResponse{Success: false, Message: he.Message}, he.Status)
			return
		}
		s.sendJSON(w, UploadResponse{Success: false, Message: "标签操作失败"}, http.StatusInternalServerError)
		return
	}
	// 审计：标签更新成功（元数据变更）。TagFiles 无 ctx，故在唯一 HTTP 入口记；
	// 批量形态逐文件记（每个 rel 一行，便于按文件追溯）。
	for _, rel := range rels {
		s.rt.recordFileAudit(r.Context(), "tags_update", rel, auditResultSuccess, "tags="+strings.Join(tags, ","))
	}
	s.sendJSON(w, UploadResponse{Success: true, Message: "标签已更新"}, http.StatusOK)
}

// parseTagsBody 解析批量形态的 JSON body（body 存在且 files 非空 → 批量形态，返回
// (rels, tags, handled=false)）。body 解析失败且无查询参数兜底 → 400（body 非空但非法，
// handled=true 表示已回包）；body 非法但查询参数可兜底时放行（handled=false，调用方走
// 查询参数形态）。
func (s *Service) parseTagsBody(w http.ResponseWriter, r *http.Request) (rels, tags []string, handled bool) {
	if r.Body == nil {
		return nil, nil, false
	}
	var req TagsRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)) // 1MB
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err == nil {
		if terr := dec.Decode(&struct{}{}); terr != io.EOF {
			s.sendJSON(w, UploadResponse{Success: false, Message: "请求体含多余内容"}, http.StatusBadRequest)
			return nil, nil, true
		}
		if verr := httpx.DrainAndVerifyBody(r); verr != nil {
			s.sendJSON(w, UploadResponse{Success: false, Message: "请求体校验失败"}, http.StatusBadRequest)
			return nil, nil, true
		}
		// body 解析成功且 files 非空 → 批量形态。
		if len(req.Files) > 0 {
			return req.Files, req.Tags, false
		}
		return nil, nil, false
	}
	if len(r.URL.Query().Get("filename")) != 0 {
		return nil, nil, false // body 解析失败但查询参数可兜底
	}
	// body 解析失败且无查询参数兜底 → 400（body 非空但非法）。
	if err := httpx.DrainAndVerifyBody(r); err == nil {
		s.sendJSON(w, UploadResponse{Success: false, Message: "无法解析请求体"}, http.StatusBadRequest)
		return nil, nil, true
	}
	return nil, nil, false
}

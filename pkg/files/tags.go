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

	"github.com/cocomhub/sproxy/pkg/files/meta"
	"github.com/cocomhub/sproxy/pkg/pathguard"
	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/metastore"
)

// errMsgTagsInvalid / errMsgTagsTooMany / errMsgTagsFileNotFound 是标签族的失败响应文案。
const (
	errMsgTagsInvalid      = "标签非法：仅允许字母/数字/下划线/中划线/Unicode 字母，长度 1-32"
	errMsgTagsTooMany      = "标签数量超限：每个文件最多 20 个标签"
	errMsgTagsFileNotFound = "文件不存在"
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
	// 1. 卷自带原生 meta ⇒ 优先用卷能力。
	if loc, found := s.locateForRead(owner, userRelKey(rel), ""); found && loc.Tenant == nil && loc.VolumeName != "" {
		if p, ok := AssertExternalFS(s.rt.volSet()); ok {
			if fs := p.ExternalFS(loc.VolumeName); fs != nil {
				prov, hasProv := metaAssertProvider(fs)
				upd, hasUpd := syncpkg.AssertMetaExtraUpdater(fs)
				if hasProv && hasUpd {
					return nativeMetaTags{prov: prov, upd: upd, rel: rel}
				}
				// 2. 无原生 meta 但有 FS ⇒ 通用逻辑（额外 .meta，原子）。
				return fsMetaTags{st: metastore.NewFSStoreRaw(fs), rel: rel}
			}
		}
	}
	// 3. 本地卷（或无法定位）⇒ meta 桶 / `.tags` 兜底。
	if upd, ok := AssertMetaTagsUpdater(s.rt.fileMeta); ok && upd != nil && tnt != nil && tnt.Root() != nil {
		return localMetaTags{upd: upd, policy: s.rt.fileMeta, root: tnt.Root(), owner: owner, rel: rel, fallback: fileTags{tnt: tnt, rel: rel}}
	}
	return fileTags{tnt: tnt, rel: rel}
}

// nativeMetaTags 用卷自带的原生 meta 承载标签（`Extra["tags"]`）。
type nativeMetaTags struct {
	prov meta.Provider
	upd  syncpkg.MetaExtraUpdater
	rel  string
}

func (b nativeMetaTags) load(ctx context.Context) []string {
	fm, err := b.prov.FileMeta(ctx, userRelKey(b.rel))
	if err != nil || fm == nil {
		return nil
	}
	return extraTagsOf(fm.Extra)
}

func (b nativeMetaTags) store(ctx context.Context, tags []string) error {
	if len(tags) == 0 {
		ctx = syncpkg.WithMetaUpdateMode(ctx, syncpkg.MetaUpdateDelete)
		return b.upd.UpdateMetaExtra(ctx, userRelKey(b.rel), map[string]any{extraTagsKey: nil})
	}
	return b.upd.UpdateMetaExtra(ctx, userRelKey(b.rel), map[string]any{extraTagsKey: tags})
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
			if fm, uerr := meta.Unmarshal(raw); uerr == nil && len(fm.Tags) > 0 {
				return fm.Tags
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
	return fm.Tags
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
	fm.Tags = tags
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
	return s.tagBackendFor(owner, tnt, rel).load(context.Background())
}

// setTagsFor 写入某文件的标签（**生产路径唯一入口**）。
func (s *Service) setTagsFor(owner string, tnt *storage.Tenant, rel string, tags []string) error {
	if tnt == nil || tnt.Root() == nil {
		return errors.New("标签存储路径派生失败")
	}
	return s.tagBackendFor(owner, tnt, rel).store(context.Background(), tags)
}

// metaAssertProvider 断言 FS 是否提供卷原生 meta 读取（secretdata / trusted 等）。
func metaAssertProvider(fs syncpkg.FS) (meta.Provider, bool) {
	p, ok := fs.(meta.Provider)
	return p, ok
}

// extraTagsOf 从 Extra map 读 tags（JSON 反序列化后是 []any；容忍 []string）。
func extraTagsOf(extra map[string]any) []string {
	if extra == nil {
		return nil
	}
	switch v := extra[extraTagsKey].(type) {
	case []string:
		return v
	case []any:
		out := make([]string, 0, len(v))
		for _, x := range v {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// extraTagsKey 是「原生 meta Extra」里承载标签的键（secretdata / trusted 等自带 meta 的卷）。
const extraTagsKey = "tags"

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

// validateTagRels 校验 + 规范化打标文件列表（路径校验 + UserRel + 存在性检查），
// 整批拒绝：任一非法/不存在 → 整体失败，不部分成功。存在性经卷定位（locateForRead
// 语义：owner 视图内任意卷命中即存在）。返回相对 user 桶的 key 列表。
func (s *Service) validateTagRels(owner string, tnt *storage.Tenant, rels []string) ([]string, error) {
	keys := make([]string, 0, len(rels))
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
		if !s.fileExistsForTag(owner, userRel) {
			return nil, &HTTPError{Status: http.StatusNotFound, Message: errMsgTagsFileNotFound}
		}
		keys = append(keys, relKey)
	}
	return keys, nil
}

// applyTagsToStoreAndIndex 批量写 store（每文件原子写）与索引写路径增量（COW 替换指针）：
// 任一 store 写失败 → 500（已写的不回滚：索引未更新，下次构建以 store 为准——与设计
// 文档「索引只是缓存」一致）；索引未构建（nil 索引）时跳过——首次搜索会全量构建并从
// store 合并。
func (s *Service) applyTagsToStoreAndIndex(owner string, tnt *storage.Tenant, keys, normTags []string) error {
	for _, key := range keys {
		if err := s.setTagsFor(owner, tnt, key, normTags); err != nil {
			return &HTTPError{Status: http.StatusInternalServerError, Message: "标签保存失败"}
		}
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
	loc, found := s.locateForRead(owner, userRel, "")
	if found && loc.Tenant != nil && loc.Tenant.Root() != nil {
		if info, err := loc.Tenant.Root().Stat(userRel); err == nil && !info.IsDir() {
			return true
		}
	}
	// **外部卷兜底**（2026-12 实测缺陷）：`locateForRead` 依赖**卷索引**，而 secretdata /
	// 刚上传的文件可能尚未进索引（`ls` 可见但探测不到）⇒ 打标被误报 404。
	// 这里对外部卷**直连后端**再探一次（`ExternalStat`，size>=0 = 存在），不依赖索引。
	if ops := s.rt.externalVolOps(); ops != nil && s.rt.volSet() != nil {
		// 注意：`ExternalStat` 取的是**用户可见相对路径**（不含 `user/` 桶前缀），
		// 而本函数的 `userRel` 含前缀（`tnt.UserRel` 的结果）⇒ 必须剥掉，否则恒不命中
		// （实测踩到：兜底写了但 ExternalStat 一次都没命中）。
		visible := strings.TrimPrefix(userRel, "user/")
		for _, v := range volume.AllowedVolumes(s.rt.volSet().All(), owner) {
			sz, _, serr := ops.ExternalStat(context.Background(), owner, v.Name, visible)
			if serr == nil && sz >= 0 {
				return true
			}
		}
	}
	return false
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
	if err := dec.Decode(&req); err == nil {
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
	if err := drainAndVerifyBody(r); err == nil {
		s.sendJSON(w, UploadResponse{Success: false, Message: "无法解析请求体"}, http.StatusBadRequest)
		return nil, nil, true
	}
	return nil, nil, false
}

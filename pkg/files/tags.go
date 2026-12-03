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

// tagsFor 读取某文件的标签（**生产路径唯一入口**）：`meta.Tags` 优先，回落独立 `.tags` 文件。
//
// 分工（2026-12 用户裁定：tags 与 meta 同源）：
//   - policy 支持 `MetaTagsUpdater` 且 meta 存在 ⇒ 从 `FileMeta.Tags` 读（一次读）；
//   - 否则（测试替身未实现 / 只读卷 / 外部卷过渡期 / meta 缺失）⇒ 回落 `.tags` 文件；
//   - **惰性迁移**：命中 `.tags` 而 meta 可用时，写回 meta 并删旧文件（best-effort）。
//
// 为什么不直接改 loadTagsFromStore 的签名：它是包级函数、测试大量直接调用（读 `.tags`
// 的语义），保留它作为"回落实现"，由本方法决定优先级。
func (s *Service) tagsFor(owner string, tnt *storage.Tenant, rel string) []string {
	if tnt == nil || tnt.Root() == nil {
		return nil
	}
	upd, ok := AssertMetaTagsUpdater(s.rt.fileMeta)
	if ok && upd != nil {
		if tags, err := readMetaTags(s.rt.fileMeta, tnt, rel); err == nil && len(tags) > 0 {
			return tags
		}
	}
	// 外部卷：读该卷自己的 meta（**meta 跟随数据**，2026-12 用户裁定）。
	if store, isExt := s.metaStoreFor(owner, rel); isExt {
		if tags, xerr := s.readExternalMetaTags(context.Background(), store, rel); xerr == nil && len(tags) > 0 {
			return tags
		}
	}
	return loadTagsFromStore(tnt, rel)
}

// setTagsFor 写入某文件的标签（**生产路径唯一入口**）：meta 优先，不支持/无基线时回落 `.tags`。
func (s *Service) setTagsFor(owner string, tnt *storage.Tenant, rel string, tags []string) error {
	if tnt == nil || tnt.Root() == nil {
		return errors.New("标签存储路径派生失败")
	}
	if upd, ok := AssertMetaTagsUpdater(s.rt.fileMeta); ok && upd != nil {
		err := upd.UpdateMetaTags(context.Background(), owner, tnt.Root(), userRelKey(rel), tags)
		if err == nil {
			return nil
		}
		if !errors.Is(err, ErrMetaUnavailable) {
			return err // 真失败（损坏/配额/IO）：不回落，避免"一半在 meta 一半在文件"
		}
		// 本地卷 meta 缺失：外部卷分支也走不到（loc.Tenant != nil）⇒ 直接回落独立文件。
		return saveTagsToStore(tnt, rel, tags)
	}
	// 外部卷：写该卷自己的 meta（原子 tmp→rename + Validate）。
	if store, isExt := s.metaStoreFor(owner, rel); isExt {
		if xerr := s.writeExternalMetaTags(context.Background(), store, rel, tags); xerr == nil {
			return nil
		}
		// 外部卷 meta 不可用（未生成/损坏）⇒ 回落独立 `.tags`（功能不丢）。
	}
	return saveTagsToStore(tnt, rel, tags)
}

// metaStoreFor 返回该文件 meta 的读写存储——**仅外部卷**（本地卷返回 nil，由
// `MetaTagsUpdater` 走 `*storage.Root` 通道并做 meta 桶配额记账）。
//
// 为什么需要：打标要访问**文件所在卷**的存储；外部卷没有 `*storage.Root`，只能经卷后端
// FS（`VolumeSet` 的可选能力 `ExternalFSProvider`）。
func (s *Service) metaStoreFor(owner, rel string) (metastore.Store, bool) {
	loc, found := s.locateForRead(owner, userRelKey(rel), "")
	if !found || loc.Tenant != nil || loc.VolumeName == "" {
		return nil, false // 本地卷 / 未命中 ⇒ 走既有路径
	}
	p, ok := AssertExternalFS(s.rt.volSet())
	if !ok {
		return nil, false
	}
	fs := p.ExternalFS(loc.VolumeName)
	if fs == nil {
		return nil, false
	}
	return metastore.NewFSStoreRaw(fs), true
}

// readExternalMetaTags / writeExternalMetaTags 在外部卷的 meta 上做「读-改-写」。
//
// 原子性：`metastore` 的 Write 是 tmp→rename 覆盖；写入前 `meta.Validate` 自检
// ⇒ 中断绝不破坏既有 meta（与 #1570 的写入通道同口径）。
func (s *Service) readExternalMetaTags(ctx context.Context, store metastore.Store, rel string) ([]string, error) {
	raw, err := store.Read(ctx, meta.MetaPath(userRelKey(rel)))
	if err != nil {
		return nil, err
	}
	fm, uerr := meta.Unmarshal(raw)
	if uerr != nil {
		return nil, uerr
	}
	return fm.Tags, nil
}

func (s *Service) writeExternalMetaTags(ctx context.Context, store metastore.Store, rel string, tags []string) error {
	mrel := meta.MetaPath(userRelKey(rel))
	raw, err := store.Read(ctx, mrel)
	if err != nil {
		return err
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
	return store.Write(ctx, mrel, data)
}

// userRelKey 把纯用户 rel 转成 meta 键空间（含 `user/` 前缀）。
func userRelKey(rel string) string {
	if strings.HasPrefix(rel, "user/") {
		return rel
	}
	return "user/" + rel
}

// readMetaTags 从 meta sidecar 读 Tags（policy 未装配 / meta 缺失 ⇒ 错误）。
func readMetaTags(p FileMetaPolicy, tnt *storage.Tenant, rel string) ([]string, error) {
	if p == nil || tnt == nil || tnt.Root() == nil {
		return nil, ErrMetaUnavailable
	}
	raw, err := p.ReadMetaRaw(context.Background(), tnt.Root(), meta.MetaPath(userRelKey(rel)))
	if err != nil {
		return nil, err
	}
	fm, uerr := meta.Unmarshal(raw)
	if uerr != nil {
		return nil, uerr
	}
	return fm.Tags, nil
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
	if !found || loc.Tenant == nil || loc.Tenant.Root() == nil {
		return false
	}
	info, err := loc.Tenant.Root().Stat(userRel)
	if err != nil || info.IsDir() {
		return false
	}
	return true
}

// Tags 处理 POST /api/tags。
//
// 两种形态（设计文档）：
//   - 查询参数：POST /api/tags?filename=<name>&tags=a,b,c（单个文件）；
//   - JSON body：{"files": [...], "tags": [...]}（批量，body 存在时优先）。
//
// 成功 → 200 {"success":true,"message":"标签已更新"}；失败按 *HTTPError 状态码回包。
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

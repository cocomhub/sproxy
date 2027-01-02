// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package databackup

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

type archiveWriter struct {
	tw               *tar.Writer
	manifest         *Manifest
	hardLinks        map[string]map[string]string // rootID -> file identity -> first rel
	cacheScope       CacheScope
	pendingCacheFile map[string]map[string]struct{} // rootID -> allowed rel paths (pending scope)
	progress         Progress
	progressFn       func(Progress)
}

func (aw *archiveWriter) recordEntry(e Entry) {
	aw.manifest.Entries = append(aw.manifest.Entries, e)
	aw.progress.record(e)
	if aw.progressFn != nil {
		aw.progressFn(aw.progress)
	}
}

// Create 将 plan+配置写入 tar.gz 流。调用方负责输出文件权限与外部 sha256 sidecar。
func Create(ctx context.Context, plan *Plan, opts CreateOptions, w io.Writer) (Manifest, error) {
	if err := validateCreateInput(plan, opts); err != nil {
		return Manifest{}, err
	}
	m := buildManifest(plan, opts)
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	aw := &archiveWriter{tw: tw, manifest: &m, hardLinks: map[string]map[string]string{}, progressFn: opts.Progress}
	scope, err := normalizeCacheScope(plan.CacheScope)
	if err != nil {
		return Manifest{}, err
	}
	aw.cacheScope = scope
	if err := aw.prepareCacheScope(plan); err != nil {
		return Manifest{}, err
	}
	if err := aw.writeHeader(plan); err != nil {
		return Manifest{}, err
	}
	if err := aw.writeRoots(ctx, plan); err != nil {
		return Manifest{}, err
	}
	if err := aw.writeConfigIfPresent(opts, m.CreatedAt); err != nil {
		return Manifest{}, err
	}
	if err := writeJSONToTar(tw, ManifestArchivePath, m, time.Time{}); err != nil {
		return Manifest{}, err
	}
	if err := tw.Close(); err != nil {
		return Manifest{}, fmt.Errorf("databackup: 关闭 tar 失败: %w", err)
	}
	if err := gz.Close(); err != nil {
		return Manifest{}, fmt.Errorf("databackup: 关闭 gzip 失败: %w", err)
	}
	return m, nil
}

func validateCreateInput(plan *Plan, opts CreateOptions) error {
	if plan == nil {
		return fmt.Errorf("databackup: plan 为空")
	}
	if plan.Profile != ProfileFull && plan.Profile != ProfileConfig && plan.Profile != ProfileMeta {
		return fmt.Errorf("databackup: 不支持的 profile %q", plan.Profile)
	}
	if len(plan.Blockers) > 0 && !opts.AcceptExternalState {
		return fmt.Errorf("databackup: 备份存在外部状态阻断项，请先处理并在确认后显式接受: %s", strings.Join(plan.Blockers, "; "))
	}
	if len(plan.Roots) > maxArchiveRoots {
		return fmt.Errorf("databackup: 备份 root 数量过多（%d > %d）", len(plan.Roots), maxArchiveRoots)
	}
	scope, err := normalizeCacheScope(plan.CacheScope)
	if err != nil {
		return err
	}
	if scope == CacheScopeConfig && len(plan.CachePending) > 0 {
		return fmt.Errorf("databackup: cache-scope=config 不允许存在 awaiting_upload 唯一副本（待上传缓存池: %d 个）；请改用 pending/full", len(plan.CachePending))
	}
	return nil
}

func buildManifest(plan *Plan, opts CreateOptions) Manifest {
	created := opts.CreatedAt
	if created.IsZero() {
		created = time.Now()
	}
	sourceOS := strings.TrimSpace(opts.SourceOS)
	if sourceOS == "" {
		sourceOS = runtime.GOOS
	}
	return Manifest{
		Format: Format, Profile: plan.Profile, CreatedAt: created.UTC().Format(time.RFC3339),
		ToolVersion: opts.ToolVersion, SourceOS: sourceOS, WorkDir: opts.WorkDir, ConfigVersion: opts.ConfigVersion,
		Roots:                append([]RootSpec(nil), plan.Roots...),
		Excluded:             append([]ExcludedRule(nil), plan.Excluded...),
		ExternalDependencies: append([]ExternalDependency(nil), plan.ExternalDependencies...),
		ExternalFiles:        append([]ExternalFileSpec(nil), plan.ExternalFiles...),
		CachePending:         append([]CachePendingSummary(nil), plan.CachePending...),
		Warnings:             append([]string(nil), plan.Warnings...),
		CacheScope:           plan.CacheScope,
		PathBaseDir:          plan.PathBaseDir,
		PathVariables:        clonePathVariables(plan.PathVariables),
	}
}

func (aw *archiveWriter) writeHeader(plan *Plan) error {
	return writeJSONToTar(aw.tw, HeaderArchivePath, Header{
		Format: Format, Profile: plan.Profile, ToolVersion: aw.manifest.ToolVersion,
		RootIDs: physicalRootIDs(plan.Roots, plan.Profile),
	}, time.Time{})
}

func (aw *archiveWriter) writeRoots(ctx context.Context, plan *Plan) error {
	if plan.Profile == ProfileConfig {
		return nil
	}
	if plan.Profile == ProfileMeta {
		return aw.writeMetaRoots(ctx, plan)
	}
	for _, root := range plan.Roots {
		if root.CoveredBy != "" {
			continue
		}
		if root.Kind == RootCache && aw.cacheScope != CacheScopeFull {
			if err := aw.walkScopedCacheRoot(ctx, root); err != nil {
				return err
			}
			continue
		}
		if !root.Exists {
			return fmt.Errorf("databackup: 物理 root %s 不存在: %s", root.ID, root.OriginalPath)
		}
		if err := aw.walkRoot(ctx, root); err != nil {
			return err
		}
	}
	return nil
}

func (aw *archiveWriter) writeConfigIfPresent(opts CreateOptions, createdAt string) error {
	if opts.ConfigData == nil {
		return nil
	}
	mt, err := time.Parse(time.RFC3339, createdAt)
	if err != nil {
		mt = time.Now()
	}
	return aw.writeConfig(opts.ConfigPath, opts.ConfigData, mt)
}

func physicalRootIDs(roots []RootSpec, profile Profile) []string {
	if profile == ProfileConfig {
		return nil
	}
	var ids []string
	for _, r := range roots {
		if r.CoveredBy == "" && r.Exists {
			ids = append(ids, r.ID)
		}
	}
	return ids
}

func (aw *archiveWriter) writeConfig(originalPath string, data []byte, mt time.Time) error {
	if len(data) == 0 {
		return fmt.Errorf("databackup: 配置内容为空")
	}
	sum := sha256Hex(data)
	hdr := &tar.Header{
		Name: ConfigArchivePath, Mode: 0o600, Size: int64(len(data)), ModTime: mt,
		Typeflag: tar.TypeReg, Format: tar.FormatPAX,
	}
	if err := aw.tw.WriteHeader(hdr); err != nil {
		return fmt.Errorf("databackup: 写配置头失败: %w", err)
	}
	if _, err := aw.tw.Write(data); err != nil {
		return fmt.Errorf("databackup: 写配置内容失败: %w", err)
	}
	aw.manifest.Config = &ConfigRecord{
		OriginalPath: originalPath, ArchivePath: ConfigArchivePath, Size: int64(len(data)), SHA256: sum,
	}
	return nil
}

func (aw *archiveWriter) writeMetaRoots(ctx context.Context, plan *Plan) error {
	for _, root := range plan.Roots {
		if root.CoveredBy != "" {
			continue
		}
		if !root.Exists {
			return fmt.Errorf("databackup: 物理 root %s 不存在: %s", root.ID, root.OriginalPath)
		}
		if err := aw.walkMetaRoot(ctx, root); err != nil {
			return err
		}
	}
	return nil
}

func (aw *archiveWriter) walkMetaRoot(ctx context.Context, root RootSpec) error {
	if root.Kind == RootStateStore || root.Kind == RootSecrets {
		return aw.walkRoot(ctx, root)
	}
	base := root.OriginalPath
	aw.hardLinks[root.ID] = map[string]string{}
	return filepath.WalkDir(base, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return aw.walkMetaEntry(ctx, root, base, p, d)
	})
}

func (aw *archiveWriter) walkMetaEntry(ctx context.Context, root RootSpec, base, p string, d os.DirEntry) error {
	if cerr := ctx.Err(); cerr != nil {
		return cerr
	}
	relOS, rerr := filepath.Rel(base, p)
	if rerr != nil {
		return rerr
	}
	if relOS == "." {
		return nil
	}
	rel := filepath.ToSlash(relOS)
	if d.IsDir() {
		if skipMetaDir(rel) {
			return filepath.SkipDir
		}
		return aw.addEntry(root, p, rel)
	}
	if !includeMetaFile(rel) {
		return nil
	}
	return aw.addEntry(root, p, rel)
}

func skipMetaDir(rel string) bool {
	parts := strings.Split(rel, "/")
	if len(parts) == 1 {
		name := parts[0]
		if name == metaLayoutMetaDir || name == metaLayoutLegacyState {
			return false
		}
		if name == "__local_volumes" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "__") {
			return true
		}
		return isExcludedMetaBucket(name)
	}
	if len(parts) == 2 {
		if parts[0] == metaLayoutLegacyState && isOwnerStateDataBucket(parts[1]) {
			// top-level state 同时可能是 owner=state 的租户根：跳过其数据桶，保护用户内容不被 meta 归档带入。
			return true
		}
		if parts[0] != metaLayoutMetaDir && parts[0] != metaLayoutLegacyState {
			return parts[1] != metaLayoutOwnerMetaDir
		}
	}
	return false
}

func isOwnerStateDataBucket(seg string) bool {
	return seg != metaLayoutOwnerMetaDir && isExcludedMetaBucket(seg)
}

func includeMetaFile(rel string) bool {
	if rel == metaLayoutVersionFile {
		return true
	}
	parts := strings.Split(rel, "/")
	switch {
	case len(parts) >= 2 && parts[0] == metaLayoutLegacyState:
		return len(parts) < 3 || !isOwnerStateDataBucket(parts[1])
	case len(parts) >= 2 && parts[0] == metaLayoutMetaDir:
		return true
	case len(parts) >= 3 && parts[1] == metaLayoutOwnerMetaDir && !isExcludedMetaBucket(parts[0]):
		return true
	default:
		return false
	}
}

func (aw *archiveWriter) walkRoot(ctx context.Context, root RootSpec) error {
	base := root.OriginalPath
	if !rootExists(base) {
		return fmt.Errorf("databackup: root %s 不存在或不是目录: %s", root.ID, base)
	}
	aw.hardLinks[root.ID] = map[string]string{}
	return filepath.WalkDir(base, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		relOS, rerr := filepath.Rel(base, p)
		if rerr != nil {
			return rerr
		}
		if relOS == "." {
			return nil
		}
		rel := filepath.ToSlash(relOS)
		if root.ID == "storage" && rel == internalLockDir && d.IsDir() {
			return filepath.SkipDir
		}
		return aw.addEntry(root, p, rel)
	})
}

func (aw *archiveWriter) addEntry(root RootSpec, fullPath, rel string) error {
	if len(aw.manifest.Entries) >= maxArchiveEntries {
		return fmt.Errorf("databackup: 归档条目数超过上限 %d", maxArchiveEntries)
	}
	info, err := os.Lstat(fullPath)
	if err != nil {
		return fmt.Errorf("databackup: lstat %s: %w", fullPath, err)
	}
	mode := info.Mode()
	switch {
	case mode&os.ModeSymlink != 0:
		return aw.addSymlink(root, fullPath, rel, info)
	case mode.IsDir():
		return aw.addDir(root, rel, info)
	case mode.IsRegular():
		return aw.addRegular(root, fullPath, rel, info)
	default:
		return fmt.Errorf("databackup: 不支持的条目类型（%s；不支持归档，请移除或替换为普通文件/目录，mode=%s）: %s",
			describeUnsupportedEntry(fullPath, mode), mode.String(), fullPath)
	}
}

func (aw *archiveWriter) addDir(root RootSpec, rel string, info os.FileInfo) error {
	arcName := archiveRootPath(root.ID, rel)
	if !strings.HasSuffix(arcName, "/") {
		arcName += "/"
	}
	hdr, err := tar.FileInfoHeader(info, "")
	if err != nil {
		return err
	}
	hdr.Format = tar.FormatPAX
	hdr.Name = arcName
	hdr.Mode = int64(canonicalArchiveModeForOS(info.Mode(), EntryTypeDir, runtime.GOOS))
	if werr := aw.tw.WriteHeader(hdr); werr != nil {
		return fmt.Errorf("databackup: 写目录头 %s: %w", rel, werr)
	}
	aw.recordEntry(entryFromInfo(root.ID, rel, EntryTypeDir, info, ""))
	return nil
}

func (aw *archiveWriter) addSymlink(root RootSpec, fullPath, rel string, info os.FileInfo) error {
	target, err := os.Readlink(fullPath)
	if err != nil {
		return fmt.Errorf("databackup: 读取符号链接 %s: %w", fullPath, err)
	}
	// 统一归档内符号链接目标为正斜杠相对路径（Windows 源 os.Readlink 可能返回反斜杠；
	// 跨系统恢复时据此还原目标分隔符，避免把反斜杠当字面文件名字符）。
	target = normalizeArchiveSymlinkTarget(target)
	if terr := validateSymlinkTarget(rel, target); terr != nil {
		if runtime.GOOS == "windows" && isAbsArchivedLinkTarget(target) {
			return fmt.Errorf("databackup: Windows 符号链接/目录联接（junction）%s 目标 %q 为绝对路径，不安全且不支持归档（请移除或替换为普通目录/相对符号链接）: %w", rel, target, terr)
		}
		return fmt.Errorf("databackup: 符号链接 %s 目标 %q 不安全: %w", rel, target, terr)
	}
	hdr, err := tar.FileInfoHeader(info, target)
	if err != nil {
		return err
	}
	hdr.Format = tar.FormatPAX
	hdr.Name = archiveRootPath(root.ID, rel)
	hdr.Linkname = target
	hdr.Mode = int64(canonicalArchiveModeForOS(info.Mode(), EntryTypeSymlink, runtime.GOOS))
	if werr := aw.tw.WriteHeader(hdr); werr != nil {
		return fmt.Errorf("databackup: 写符号链接头 %s: %w", rel, werr)
	}
	e := entryFromInfo(root.ID, rel, EntryTypeSymlink, info, "")
	e.Target = target
	aw.recordEntry(e)
	return nil
}

func (aw *archiveWriter) addRegular(root RootSpec, fullPath, rel string, info os.FileInfo) error {
	if id, ok := fileIdentity(fullPath, info); ok {
		if prior, seen := aw.hardLinks[root.ID][id]; seen {
			return aw.addHardlink(root, rel, prior, info)
		} else {
			aw.hardLinks[root.ID][id] = rel
		}
	}
	hdr, err := tar.FileInfoHeader(info, "")
	if err != nil {
		return err
	}
	hdr.Format = tar.FormatPAX
	hdr.Name = archiveRootPath(root.ID, rel)
	hdr.Mode = int64(canonicalArchiveModeForOS(info.Mode(), EntryTypeFile, runtime.GOOS))
	if werr := aw.tw.WriteHeader(hdr); werr != nil {
		return fmt.Errorf("databackup: 写文件头 %s: %w", rel, werr)
	}
	f, err := os.Open(fullPath)
	if err != nil {
		return fmt.Errorf("databackup: 打开 %s: %w", fullPath, err)
	}
	defer f.Close()
	h := sha256.New()
	dst := io.Writer(io.MultiWriter(aw.tw, h))
	if aw.progressFn != nil && info.Size() >= progressByteStep {
		base := aw.progress.TotalBytes
		inner := dst
		dst = newByteProgressWriter(inner, info.Size(), func(done int64) {
			p := aw.progress
			p.TotalBytes = base + done
			p.Root, p.Path = root.ID, rel
			aw.progressFn(p)
		})
	}
	n, cerr := io.Copy(dst, f)
	if cerr != nil {
		return fmt.Errorf("databackup: 复制 %s: %w", fullPath, cerr)
	}
	if n != info.Size() {
		return fmt.Errorf("databackup: 文件在备份中被修改（%s 预期 %d 实际 %d）", fullPath, info.Size(), n)
	}
	post, serr := f.Stat()
	if serr != nil {
		return fmt.Errorf("databackup: 复查文件状态 %s 失败: %w", fullPath, serr)
	}
	if cerr := checkFileUnchanged(fullPath, info, post); cerr != nil {
		return cerr
	}
	e := entryFromInfo(root.ID, rel, EntryTypeFile, info, hex.EncodeToString(h.Sum(nil)))
	aw.recordEntry(e)
	return nil
}

func (aw *archiveWriter) addHardlink(root RootSpec, rel, targetRel string, info os.FileInfo) error {
	hdr, err := tar.FileInfoHeader(info, "")
	if err != nil {
		return err
	}
	hdr.Format = tar.FormatPAX
	hdr.Name = archiveRootPath(root.ID, rel)
	hdr.Typeflag = tar.TypeLink
	hdr.Linkname = archiveRootPath(root.ID, targetRel)
	hdr.Mode = int64(canonicalArchiveModeForOS(info.Mode(), EntryTypeHardlink, runtime.GOOS))
	hdr.Size = 0
	if werr := aw.tw.WriteHeader(hdr); werr != nil {
		return fmt.Errorf("databackup: 写硬链接头 %s: %w", rel, werr)
	}
	e := entryFromInfo(root.ID, rel, EntryTypeHardlink, info, "")
	e.Target = targetRel
	e.Size = 0
	aw.recordEntry(e)
	return nil
}

func checkFileUnchanged(fullPath string, before, after os.FileInfo) error {
	if after.Size() != before.Size() {
		return fmt.Errorf("databackup: 文件在备份中被修改（%s 大小 %d -> %d）", fullPath, before.Size(), after.Size())
	}
	if !after.ModTime().Equal(before.ModTime()) {
		return fmt.Errorf("databackup: 文件在备份中被修改（%s mtime %s -> %s）",
			fullPath, before.ModTime().Format(time.RFC3339Nano), after.ModTime().Format(time.RFC3339Nano))
	}
	return nil
}

func entryFromInfo(rootID, rel, typ string, info os.FileInfo, sum string) Entry {
	size := info.Size()
	if typ != EntryTypeFile {
		size = 0
	}
	return Entry{
		Root: rootID, Path: rel, Type: typ, Size: size, Mode: canonicalArchiveModeForOS(info.Mode(), typ, runtime.GOOS),
		MtimeNS: info.ModTime().UnixNano(), SHA256: sum,
	}
}

func archiveRootPath(rootID, rel string) string {
	return ArchivePrefix + "roots/" + archiveRootSegment(rootID) + "/" + rel
}

// archiveRootSegment 把逻辑 root ID 编码为跨平台安全的 path 段：
// 安全字符（字母数字/._-）原样保留；含 ":" 等不安全字符时用 "~" + base64url
// （"~" 不在安全字符集内，因此无碰撞，且可在读取时无损还原）。
func archiveRootSegment(rootID string) string {
	if isSafeRootSegment(rootID) {
		return rootID
	}
	return "~" + base64.RawURLEncoding.EncodeToString([]byte(rootID))
}

func isSafeRootSegment(seg string) bool {
	if seg == "" || seg == "." || seg == ".." {
		return false
	}
	for i := 0; i < len(seg); i++ {
		c := seg[i]
		ok := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-'
		if !ok {
			return false
		}
	}
	return true
}

func decodeRootArchiveSegment(seg string) (string, error) {
	if !strings.HasPrefix(seg, "~") {
		if !isSafeRootSegment(seg) {
			return "", fmt.Errorf("databackup: 非法 root ID 段 %q", seg)
		}
		return seg, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(seg, "~"))
	if err != nil || len(raw) == 0 {
		return "", fmt.Errorf("databackup: 非法编码 root ID 段 %q", seg)
	}
	id := string(raw)
	if id == "" || strings.ContainsAny(id, "/\\") || strings.IndexByte(id, 0) >= 0 {
		return "", fmt.Errorf("databackup: 非法 root ID %q", id)
	}
	return id, nil
}

func writeJSONToTar(tw *tar.Writer, name string, v any, mt time.Time) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("databackup: 序列化 %s: %w", name, err)
	}
	if mt.IsZero() {
		mt = time.Unix(0, 0).UTC()
	}
	hdr := &tar.Header{Name: name, Mode: 0o600, Size: int64(len(data)), ModTime: mt, Typeflag: tar.TypeReg, Format: tar.FormatPAX}
	if err := tw.WriteHeader(hdr); err != nil {
		return fmt.Errorf("databackup: 写 %s 头: %w", name, err)
	}
	if _, err := tw.Write(data); err != nil {
		return fmt.Errorf("databackup: 写 %s: %w", name, err)
	}
	return nil
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func normalizeArchiveSymlinkTarget(target string) string {
	return strings.ReplaceAll(target, `\`, "/")
}

func validateSymlinkTarget(rel, target string) error {
	t := strings.ReplaceAll(target, "\\", "/")
	if t == "" || path.IsAbs(t) || filepath.IsAbs(target) || strings.HasPrefix(t, "/") || isWindowsDriveAbsolutePath(t) {
		return fmt.Errorf("目标必须为相对路径")
	}
	joined := path.Clean(path.Join(path.Dir(rel), t))
	if joined == ".." || strings.HasPrefix(joined, "../") {
		return fmt.Errorf("目标逃逸 root")
	}
	return nil
}

func isAbsArchivedLinkTarget(target string) bool {
	t := normalizeArchiveSymlinkTarget(target)
	if strings.HasPrefix(t, "/") || isWindowsDriveAbsolutePath(t) {
		return true
	}
	if strings.HasPrefix(t, "?/") {
		return true
	}
	return filepath.IsAbs(target)
}

func isWindowsDriveAbsolutePath(p string) bool {
	return len(p) >= 3 && ((p[0] >= 'A' && p[0] <= 'Z') || (p[0] >= 'a' && p[0] <= 'z')) &&
		p[1] == ':' && (p[2] == '\\' || p[2] == '/')
}

func clonePathVariables(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	maps.Copy(out, in)
	return out
}

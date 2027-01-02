// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package databackup

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/cocomhub/sproxy/internal/atomicfile"
)

const (
	maxMetaEntryBytes        = 32 << 20 // header/config/manifest 单条元数据上限（防畸形归档 OOM）
	maxArchiveRoots          = 1024
	maxArchiveEntries        = 1_000_000
	maxArchiveEntryNameBytes = 8192
)

// verifyGzipTail 在 tar EOF 后读取至多 1 字节：正常归档应只有 gzip 尾部并校验通过返回 EOF；
// 若还有任何解压后数据（0 字节以外的尾随内容）直接拒绝，避免无界复制解压炸弹。
func verifyGzipTail(gz io.Reader) error {
	var b [1]byte
	n, err := io.ReadFull(gz, b[:])
	if n > 0 {
		return fmt.Errorf("databackup: 归档 tar 末尾存在多余数据")
	}
	if err == nil || errors.Is(err, io.EOF) {
		return nil
	}
	return fmt.Errorf("databackup: 归档 gzip 尾部校验失败: %w", err)
}

// Verify 流式校验 tar.gz 归档：header、条目哈希/结构、末尾 manifest 与 config 一致性。
func Verify(r io.Reader) (VerifyReport, error) {
	_, report, err := VerifyArchive(r)
	return report, err
}

// VerifyArchive 与 Verify 相同，但额外返回解析出的 Manifest（供 restore 使用）。
func VerifyArchive(r io.Reader) (Manifest, VerifyReport, error) {
	return VerifyArchiveWithOptions(r, VerifyOptions{})
}

// VerifyArchiveWithOptions 同 VerifyArchive，并支持进度回调。
func VerifyArchiveWithOptions(r io.Reader, opts VerifyOptions) (Manifest, VerifyReport, error) {
	var report VerifyReport
	gz, err := gzip.NewReader(r)
	if err != nil {
		return Manifest{}, report, fmt.Errorf("databackup: 非有效 gzip 归档: %w", err)
	}
	defer gz.Close()
	v := &archiveVerifier{tr: tar.NewReader(gz), actual: map[string]Entry{}, roots: map[string]RootSpec{}, progressFn: opts.Progress}
	if err := v.run(); err != nil {
		return Manifest{}, report, err
	}
	// tar EOF 后读到 gzip 流末尾：校验 CRC/ISIZE 并拒绝尾随垃圾/拼接成员。
	if derr := verifyGzipTail(gz); derr != nil {
		return Manifest{}, report, derr
	}
	if v.manifest == nil {
		return Manifest{}, report, errors.New("databackup: 归档缺少 manifest.json")
	}
	if v.header == nil {
		return Manifest{}, report, errors.New("databackup: 归档缺少 header.json")
	}
	if err := v.checkHeaderAndManifest(); err != nil {
		return Manifest{}, report, err
	}
	if err := validateManifestLimits(*v.manifest); err != nil {
		return Manifest{}, report, err
	}
	report = VerifyReport{
		Format: v.manifest.Format, Profile: v.manifest.Profile,
		SourceOS: v.manifest.SourceOS, CreatedAt: v.manifest.CreatedAt,
		Entries: len(v.manifest.Entries), Roots: len(v.manifest.Roots),
		Stats: SummarizeManifest(*v.manifest), Warnings: v.manifest.Warnings,
	}
	if v.manifest.Config != nil {
		report.ConfigSHA256 = v.manifest.Config.SHA256
	}
	return *v.manifest, report, nil
}

type archiveVerifier struct {
	tr           *tar.Reader
	header       *Header
	manifest     *Manifest
	manifestSeen bool
	configSeen   bool
	configSize   int64
	configSHA    string
	actual       map[string]Entry
	roots        map[string]RootSpec
	progress     Progress
	progressFn   func(Progress)
}

func (v *archiveVerifier) run() error {
	for {
		hdr, err := v.tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("databackup: 读取 tar 失败: %w", err)
		}
		name, nerr := cleanArchiveEntryName(hdr.Name)
		if nerr != nil {
			return nerr
		}
		if v.header == nil && name != HeaderArchivePath {
			return fmt.Errorf("databackup: header.json 必须是归档首条（发现 %s）", name)
		}
		if v.manifestSeen {
			return fmt.Errorf("databackup: manifest.json 必须是归档最后一条（发现后续条目 %s）", name)
		}
		if err := v.handleEntry(name, hdr); err != nil {
			return err
		}
	}
}

func (v *archiveVerifier) handleEntry(name string, hdr *tar.Header) error {
	switch name {
	case HeaderArchivePath:
		return v.readHeader(hdr)
	case ManifestArchivePath:
		return v.readManifest(hdr)
	case ConfigArchivePath:
		return v.readConfig(hdr)
	default:
		return v.readRootEntry(name, hdr)
	}
}

func (v *archiveVerifier) readHeader(hdr *tar.Header) error {
	if v.header != nil {
		return errors.New("databackup: 重复 header.json")
	}
	if hdr.Typeflag != tar.TypeReg {
		return errors.New("databackup: header.json 必须为普通文件")
	}
	data, err := readLimitedPayload(v.tr, hdr.Size, "header.json")
	if err != nil {
		return err
	}
	var h Header
	if jerr := json.Unmarshal(data, &h); jerr != nil {
		return fmt.Errorf("databackup: 解析 header.json: %w", jerr)
	}
	if h.Format != Format {
		return fmt.Errorf("databackup: 不支持的归档格式 %q", h.Format)
	}
	v.header = &h
	return nil
}

func (v *archiveVerifier) readManifest(hdr *tar.Header) error {
	if v.manifest != nil {
		return errors.New("databackup: 重复 manifest.json")
	}
	if hdr.Typeflag != tar.TypeReg {
		return errors.New("databackup: manifest.json 必须为普通文件")
	}
	data, err := readLimitedPayload(v.tr, hdr.Size, "manifest.json")
	if err != nil {
		return err
	}
	var m Manifest
	if jerr := json.Unmarshal(data, &m); jerr != nil {
		return fmt.Errorf("databackup: 解析 manifest.json: %w", jerr)
	}
	if m.Format != Format {
		return fmt.Errorf("databackup: 不支持的 manifest 格式 %q", m.Format)
	}
	if m.Profile != ProfileFull && m.Profile != ProfileConfig && m.Profile != ProfileMeta {
		return fmt.Errorf("databackup: 非法 profile %q", m.Profile)
	}
	for _, r := range m.Roots {
		if r.ID == "" {
			return errors.New("databackup: manifest root 缺少 ID")
		}
		if _, dup := v.roots[r.ID]; dup {
			return fmt.Errorf("databackup: manifest root ID 重复 %q", r.ID)
		}
		v.roots[r.ID] = r
	}
	v.manifest = &m
	v.manifestSeen = true
	return nil
}

func (v *archiveVerifier) readConfig(hdr *tar.Header) error {
	if v.configSeen {
		return errors.New("databackup: 重复 config 条目")
	}
	if hdr.Typeflag != tar.TypeReg {
		return errors.New("databackup: config 必须是普通文件")
	}
	sum := sha256.New()
	n, err := io.Copy(sum, v.tr)
	if err != nil {
		return fmt.Errorf("databackup: 读取 config 失败: %w", err)
	}
	if n != hdr.Size {
		return fmt.Errorf("databackup: config 截断（预期 %d 实际 %d）", hdr.Size, n)
	}
	v.configSeen, v.configSize, v.configSHA = true, n, hex.EncodeToString(sum.Sum(nil))
	return nil
}

func (v *archiveVerifier) readRootEntry(name string, hdr *tar.Header) error {
	rootID, rel, err := parseRootArchivePath(name)
	if err != nil {
		return err
	}
	entry, targetSeen, err := v.decodeRootEntry(rootID, rel, hdr)
	if err != nil {
		return err
	}
	key := entryKey(rootID, rel)
	if _, dup := v.actual[key]; dup {
		return fmt.Errorf("databackup: 重复归档条目 %s/%s", rootID, rel)
	}
	if entry.Type == EntryTypeHardlink && !targetSeen {
		return fmt.Errorf("databackup: 硬链接 %s/%s 指向不存在/非普通文件的 %q", rootID, rel, entry.Target)
	}
	v.actual[key] = entry
	if v.progressFn != nil {
		v.progress.record(entry)
		v.progressFn(v.progress)
	}
	return nil
}

func (v *archiveVerifier) decodeRootEntry(rootID, rel string, hdr *tar.Header) (Entry, bool, error) {
	e := Entry{Root: rootID, Path: rel, Mode: uint32(hdr.Mode & 0o7777), MtimeNS: hdr.ModTime.UnixNano()}
	switch hdr.Typeflag {
	case tar.TypeDir:
		e.Type = EntryTypeDir
		return e, false, v.drainEmpty(hdr.Size)
	case tar.TypeReg:
		e.Type = EntryTypeFile
		sum := sha256.New()
		dst := io.Writer(sum)
		if v.progressFn != nil && hdr.Size >= progressByteStep {
			base := v.progress.TotalBytes
			dst = newByteProgressWriter(sum, hdr.Size, func(done int64) {
				p := v.progress
				p.TotalBytes = base + done
				p.Root, p.Path = rootID, rel
				v.progressFn(p)
			})
		}
		n, err := io.Copy(dst, v.tr)
		if err != nil {
			return Entry{}, false, fmt.Errorf("databackup: 读取 %s/%s 失败: %w", rootID, rel, err)
		}
		if n != hdr.Size {
			return Entry{}, false, fmt.Errorf("databackup: 条目 %s/%s 截断（预期 %d 实际 %d）", rootID, rel, hdr.Size, n)
		}
		e.Size, e.SHA256 = n, hex.EncodeToString(sum.Sum(nil))
		return e, false, nil
	case tar.TypeSymlink:
		target := normalizeArchiveSymlinkTarget(hdr.Linkname)
		if err := validateSymlinkTarget(rel, target); err != nil {
			return Entry{}, false, fmt.Errorf("databackup: 符号链接 %s/%s 目标不安全: %w", rootID, rel, err)
		}
		e.Type, e.Target = EntryTypeSymlink, target
		return e, false, v.drainEmpty(hdr.Size)
	case tar.TypeLink:
		targetRoot, targetRel, perr := parseRootArchivePath(hdr.Linkname)
		if perr != nil || targetRoot != rootID {
			return Entry{}, false, fmt.Errorf("databackup: 硬链接 %s/%s 目标非法 %q", rootID, rel, hdr.Linkname)
		}
		target, ok := v.actual[entryKey(rootID, targetRel)]
		e.Type, e.Target = EntryTypeHardlink, targetRel
		return e, ok && target.Type == EntryTypeFile, v.drainEmpty(hdr.Size)
	default:
		return Entry{}, false, fmt.Errorf("databackup: 不支持的 tar 条目类型 %d（%s/%s）", hdr.Typeflag, rootID, rel)
	}
}

func (v *archiveVerifier) drainEmpty(size int64) error {
	if size <= 0 {
		return nil
	}
	n, err := io.Copy(io.Discard, v.tr)
	if err != nil {
		return err
	}
	if n != 0 && size > 0 {
		return fmt.Errorf("databackup: 非普通条目携带非法内容（%d 字节）", n)
	}
	return nil
}

func (v *archiveVerifier) checkHeaderAndManifest() error {
	m := v.manifest
	if v.header.Format != m.Format || v.header.Profile != m.Profile {
		return errors.New("databackup: header 与 manifest 的 format/profile 不一致")
	}
	if want := physicalRootIDs(m.Roots, m.Profile); !sameStringSet(v.header.RootIDs, want) {
		return fmt.Errorf("databackup: header root_ids 与 manifest 不一致: %v vs %v", v.header.RootIDs, want)
	}
	if err := validateRootCoverageGraph(m.Roots); err != nil {
		return err
	}
	if err := v.checkConfigRecord(); err != nil {
		return err
	}
	if err := validateExternalFileRecords(*m, v.actual); err != nil {
		return err
	}
	expected, err := v.expectedEntries()
	if err != nil {
		return err
	}
	if len(v.actual) != len(expected) {
		return fmt.Errorf("databackup: 条目数不符（归档 %d，manifest %d）", len(v.actual), len(expected))
	}
	return v.compareExpectedEntries(expected)
}

func (v *archiveVerifier) expectedEntries() (map[string]Entry, error) {
	expected := make(map[string]Entry, len(v.manifest.Entries))
	for _, e := range v.manifest.Entries {
		if err := v.validateExpectedEntry(e); err != nil {
			return nil, err
		}
		key := entryKey(e.Root, e.Path)
		if _, dup := expected[key]; dup {
			return nil, fmt.Errorf("databackup: manifest 重复条目 %s/%s", e.Root, e.Path)
		}
		expected[key] = e
	}
	return expected, nil
}

func (v *archiveVerifier) validateExpectedEntry(e Entry) error {
	root, ok := v.roots[e.Root]
	if !ok {
		return fmt.Errorf("databackup: 条目引用未知 root %q", e.Root)
	}
	if root.CoveredBy != "" {
		return fmt.Errorf("databackup: 条目不应属于被覆盖的嵌套 root %q", e.Root)
	}
	if err := validateRelEntryPath(e.Path); err != nil {
		return err
	}
	return validateEntrySchema(e)
}

// validateEntrySchema 校验条目类型与字段的跨平台标准形态，拒绝未知/矛盾类型。
func validateEntrySchema(e Entry) error {
	switch e.Type {
	case EntryTypeFile:
		return validateFileEntrySchema(e)
	case EntryTypeDir:
		return validateDirEntrySchema(e)
	case EntryTypeSymlink:
		return validateSymlinkEntrySchema(e)
	case EntryTypeHardlink:
		return validateHardlinkEntrySchema(e)
	default:
		return fmt.Errorf("databackup: 条目 %s/%s 类型未知或不受支持: %q", e.Root, e.Path, e.Type)
	}
}

func validateFileEntrySchema(e Entry) error {
	if e.Target != "" {
		return fmt.Errorf("databackup: 普通文件条目 %s/%s 不应有 target", e.Root, e.Path)
	}
	return nil
}

func validateDirEntrySchema(e Entry) error {
	if e.Target != "" || e.Size != 0 {
		return fmt.Errorf("databackup: 目录条目 %s/%s 不应有 target/size", e.Root, e.Path)
	}
	return nil
}

func validateSymlinkEntrySchema(e Entry) error {
	if e.Size != 0 || strings.Contains(e.Target, "\\") {
		return fmt.Errorf("databackup: 符号链接条目 %s/%s 字段非法（target 需正斜杠且 size=0）", e.Root, e.Path)
	}
	if err := validateSymlinkTarget(e.Path, e.Target); err != nil {
		return fmt.Errorf("databackup: 符号链接条目 %s/%s 目标不安全: %w", e.Root, e.Path, err)
	}
	return nil
}

func validateHardlinkEntrySchema(e Entry) error {
	if e.Size != 0 || e.Target == "" || strings.Contains(e.Target, "\\") {
		return fmt.Errorf("databackup: 硬链接条目 %s/%s 字段非法（target 需正斜杠且 size=0）", e.Root, e.Path)
	}
	if err := validateRelEntryPath(e.Target); err != nil {
		return fmt.Errorf("databackup: 硬链接条目 %s/%s target 非法: %w", e.Root, e.Path, err)
	}
	if e.Target == e.Path {
		return fmt.Errorf("databackup: 硬链接条目 %s/%s 不能指向自身", e.Root, e.Path)
	}
	return nil
}

func (v *archiveVerifier) compareExpectedEntries(expected map[string]Entry) error {
	for k, exp := range expected {
		act, ok := v.actual[k]
		if !ok {
			return fmt.Errorf("databackup: 归档缺少条目 %s", k)
		}
		if err := compareEntries(exp, act); err != nil {
			return err
		}
	}
	return nil
}

func (v *archiveVerifier) checkConfigRecord() error {
	m := v.manifest
	if m.Config == nil {
		if v.configSeen {
			return errors.New("databackup: 归档含 config 但 manifest.Config 为空")
		}
		return nil
	}
	if !v.configSeen {
		return errors.New("databackup: manifest 声明了 config 但归档缺失")
	}
	if v.configSize != m.Config.Size || v.configSHA != m.Config.SHA256 || m.Config.ArchivePath != ConfigArchivePath {
		return fmt.Errorf("databackup: config 校验不符（size=%d sha=%s）", v.configSize, v.configSHA)
	}
	return nil
}

func validateManifestLimits(m Manifest) error {
	if len(m.Roots) > maxArchiveRoots {
		return fmt.Errorf("databackup: manifest roots 数量过多（%d > %d）", len(m.Roots), maxArchiveRoots)
	}
	if len(m.Entries) > maxArchiveEntries {
		return fmt.Errorf("databackup: manifest entries 数量过多（%d > %d）", len(m.Entries), maxArchiveEntries)
	}
	for _, e := range m.Entries {
		if len(e.Path) > maxArchiveEntryNameBytes {
			return fmt.Errorf("databackup: manifest 条目路径过长（%d 字节）", len(e.Path))
		}
	}
	return nil
}

func validateExternalFileRecords(m Manifest, entries map[string]Entry) error {
	if len(m.ExternalFiles) == 0 {
		return nil
	}
	seenName := map[string]struct{}{}
	seenPath := map[string]struct{}{}
	for _, spec := range m.ExternalFiles {
		if spec.Name == "" || spec.OriginalPath == "" || spec.ArchivePath == "" {
			return fmt.Errorf("databackup: external_files 记录字段缺失: %+v", spec)
		}
		rel := path.Clean(spec.ArchivePath)
		if rel == "." || path.IsAbs(rel) || strings.HasPrefix(rel, "../") || strings.Contains(rel, "/../") {
			return fmt.Errorf("databackup: external_files archive_path 非法: %q", spec.ArchivePath)
		}
		if _, dup := seenName[spec.Name]; dup {
			return fmt.Errorf("databackup: external_files 重复 name: %q", spec.Name)
		}
		if _, dup := seenPath[rel]; dup {
			return fmt.Errorf("databackup: external_files 重复 archive_path: %q", spec.ArchivePath)
		}
		seenName[spec.Name], seenPath[rel] = struct{}{}, struct{}{}
		entry, ok := entries[entryKey(ExternalFilesRootID, filepath.ToSlash(rel))]
		if !ok || entry.Type != EntryTypeFile {
			return fmt.Errorf("databackup: manifest.ExternalFiles 缺少对应归档条目: %s/%s", ExternalFilesRootID, spec.ArchivePath)
		}
	}
	return nil
}

func compareEntries(exp, act Entry) error {
	if exp.Type != act.Type {
		return fmt.Errorf("databackup: 条目 %s/%s 类型不符（manifest=%s 实际=%s）", exp.Root, exp.Path, exp.Type, act.Type)
	}
	if !modeCompatible(exp.Mode, act.Mode) {
		return fmt.Errorf("databackup: 条目 %s/%s 权限不符（manifest=%o 实际=%o）", exp.Root, exp.Path, exp.Mode, act.Mode)
	}
	if exp.MtimeNS != 0 && act.MtimeNS != 0 && exp.MtimeNS != act.MtimeNS {
		return fmt.Errorf("databackup: 条目 %s/%s mtime 不符（manifest=%d 实际=%d）", exp.Root, exp.Path, exp.MtimeNS, act.MtimeNS)
	}
	switch exp.Type {
	case EntryTypeFile:
		if exp.Size != act.Size || exp.SHA256 != act.SHA256 {
			return fmt.Errorf("databackup: 文件 %s/%s 校验不符（size=%d/%d sha=%s/%s）",
				exp.Root, exp.Path, exp.Size, act.Size, exp.SHA256, act.SHA256)
		}
	case EntryTypeHardlink, EntryTypeSymlink:
		if exp.Target != act.Target {
			return fmt.Errorf("databackup: 链接 %s/%s 目标不符（manifest=%q 实际=%q）", exp.Root, exp.Path, exp.Target, act.Target)
		}
	}
	return nil
}

func readLimitedPayload(r io.Reader, size int64, label string) ([]byte, error) {
	if size < 0 || size > maxMetaEntryBytes {
		return nil, fmt.Errorf("databackup: %s 过大或非法（%d 字节）", label, size)
	}
	data := make([]byte, size)
	if _, err := io.ReadFull(r, data); err != nil {
		return nil, fmt.Errorf("databackup: 读取 %s 失败: %w", label, err)
	}
	return data, nil
}

func cleanArchiveEntryName(name string) (string, error) {
	if name == "" || strings.Contains(name, "\\") || strings.HasPrefix(name, "/") {
		return "", fmt.Errorf("databackup: 非法归档路径 %q", name)
	}
	if len(name) > maxArchiveEntryNameBytes {
		return "", fmt.Errorf("databackup: 归档路径过长（%d 字节 > %d）", len(name), maxArchiveEntryNameBytes)
	}
	raw := strings.TrimSuffix(name, "/")
	for seg := range strings.SplitSeq(raw, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("databackup: 非法归档路径段 %q", name)
		}
	}
	if raw != HeaderArchivePath && raw != ManifestArchivePath && raw != ConfigArchivePath &&
		!strings.HasPrefix(raw, ArchivePrefix+"roots/") {
		return "", fmt.Errorf("databackup: 未知归档条目 %q", name)
	}
	return raw, nil
}

func parseRootArchivePath(archivePath string) (rootID, rel string, err error) {
	if !strings.HasPrefix(archivePath, ArchivePrefix+"roots/") {
		return "", "", fmt.Errorf("databackup: 非 root 条目路径 %q", archivePath)
	}
	rest := strings.TrimPrefix(archivePath, ArchivePrefix+"roots/")
	i := strings.IndexByte(rest, '/')
	if i <= 0 || i == len(rest)-1 {
		return "", "", fmt.Errorf("databackup: 缺 root/rel 的归档路径 %q", archivePath)
	}
	rootID, err = decodeRootArchiveSegment(rest[:i])
	if err != nil {
		return "", "", err
	}
	rel = rest[i+1:]
	if err := validateRelEntryPath(rel); err != nil {
		return "", "", err
	}
	return rootID, rel, nil
}

func validateRelEntryPath(rel string) error {
	if rel == "" || strings.HasPrefix(rel, "/") || strings.Contains(rel, "\\") {
		return fmt.Errorf("databackup: 非法条目相对路径 %q", rel)
	}
	clean := path.Clean(rel)
	if clean != rel || clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return fmt.Errorf("databackup: 非法条目相对路径 %q", rel)
	}
	return nil
}

func entryKey(root, rel string) string { return root + "\x00" + rel }

func sameStringSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	m := make(map[string]int, len(a))
	for _, s := range a {
		m[s]++
	}
	for _, s := range b {
		m[s]--
		if m[s] < 0 {
			return false
		}
	}
	return true
}

// SHA256File 返回文件的 sha256 hex。
func SHA256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// WriteSHA256Sidecar 写 <archive>.sha256（sha256sum 兼容格式，0600）。
func WriteSHA256Sidecar(archivePath, digest string) error {
	sidecar := archivePath + ".sha256"
	line := fmt.Sprintf("%s  %s\n", digest, filepath.Base(archivePath))
	if err := atomicfile.WriteFile(sidecar, []byte(line), 0o600); err != nil {
		return fmt.Errorf("databackup: 写 sha256 sidecar 失败: %w", err)
	}
	return nil
}

// ReadSHA256Sidecar 读取并解析 <archive>.sha256；不存在返回 ("", false, nil)。
func ReadSHA256Sidecar(archivePath string) (string, bool, error) {
	data, err := os.ReadFile(archivePath + ".sha256")
	if err != nil {
		if os.IsNotExist(err) {
			return "", false, nil
		}
		return "", false, err
	}
	fields := strings.Fields(string(data))
	if len(fields) == 0 || len(fields[0]) != 64 {
		return "", true, fmt.Errorf("databackup: sidecar 格式非法")
	}
	if _, err := hex.DecodeString(fields[0]); err != nil {
		return "", true, fmt.Errorf("databackup: sidecar 摘要不是合法 hex: %w", err)
	}
	return fields[0], true, nil
}

// VerifyArchiveFile 打开归档文件并在同一次读取流中校验内容结构 + 原始字节 SHA-256。
// expectedSHA 非空时要求磁盘字节摘要一致（大小写不敏感），避免先算摘要再另行打开的 TOCTOU。
func VerifyArchiveFile(path string, key []byte, expectedSHA string) (Manifest, VerifyReport, error) {
	return VerifyArchiveFileWithOptions(path, key, expectedSHA, VerifyOptions{})
}

// VerifyArchiveFileWithOptions 同 VerifyArchiveFile，并支持进度回调。
func VerifyArchiveFileWithOptions(path string, key []byte, expectedSHA string, opts VerifyOptions) (Manifest, VerifyReport, error) {
	f, err := os.Open(path)
	if err != nil {
		return Manifest{}, VerifyReport{}, fmt.Errorf("databackup: 打开归档 %q 失败: %w", path, err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return Manifest{}, VerifyReport{}, fmt.Errorf("databackup: 读取归档 %q 元数据失败: %w", path, err)
	}
	h := sha256.New()
	raw := io.TeeReader(f, h)
	rd, err := OpenArchiveReader(raw, key)
	if err != nil {
		return Manifest{}, VerifyReport{}, err
	}
	manifest, report, err := VerifyArchiveWithOptions(rd, opts)
	if err != nil {
		return Manifest{}, VerifyReport{}, err
	}
	if _, derr := io.Copy(io.Discard, raw); derr != nil {
		return Manifest{}, VerifyReport{}, fmt.Errorf("databackup: 读取归档剩余数据失败: %w", derr)
	}
	actual := hex.EncodeToString(h.Sum(nil))
	report.ArchiveSHA256 = actual
	report.ArchiveBytes = fi.Size()
	expected := strings.TrimSpace(expectedSHA)
	if expected != "" && !strings.EqualFold(expected, actual) {
		return Manifest{}, VerifyReport{}, fmt.Errorf("databackup: 归档 sha256 不匹配: 期望 %s 实际 %s", expected, actual)
	}
	return manifest, report, nil
}

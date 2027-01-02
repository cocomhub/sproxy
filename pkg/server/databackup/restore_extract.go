// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package databackup

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
)

type restoreExtractVerifier struct {
	expected     map[string]Entry
	seen         map[string]bool
	manifest     *Manifest
	headerSeen   bool
	manifestSeen bool
	configSeen   bool
	hooks        restoreHooks
	progress     Progress
	progressFn   func(Progress)
}

func newRestoreExtractVerifier(manifest *Manifest) *restoreExtractVerifier {
	expected := make(map[string]Entry, len(manifest.Entries))
	for _, e := range manifest.Entries {
		expected[entryKey(e.Root, e.Path)] = e
	}
	return &restoreExtractVerifier{expected: expected, seen: map[string]bool{}, manifest: manifest}
}

func readRestoreTar(ctx context.Context, tr *tar.Reader, roots map[string]*os.Root, manifest *Manifest, hooks restoreHooks, progressFn func(Progress)) ([]byte, error) {
	v := newRestoreExtractVerifier(manifest)
	v.hooks = hooks
	v.progressFn = progressFn
	v.hooks.fileProgress = func(rootID, rel string, done int64) {
		if v.progressFn == nil {
			return
		}
		p := v.progress
		p.TotalBytes += done
		p.Root, p.Path = rootID, rel
		v.progressFn(p)
	}
	normalizeLegacyModes := detectManifestOldPathFlavor(*manifest) == oldPathWindows && runtime.GOOS != "windows"
	var configRaw []byte
	for {
		hdr, terr := tr.Next()
		if errors.Is(terr, io.EOF) {
			return v.finish(configRaw)
		}
		if terr != nil {
			return nil, fmt.Errorf("databackup: 读取归档 tar 失败: %w", terr)
		}
		if cerr := ctx.Err(); cerr != nil {
			return nil, cerr
		}
		data, cfg, err := v.handleEntry(tr, roots, hdr, normalizeLegacyModes)
		if err != nil {
			return nil, err
		}
		if cfg {
			configRaw = data
		}
	}
}

func (v *restoreExtractVerifier) finish(configRaw []byte) ([]byte, error) {
	if !v.headerSeen {
		return nil, errors.New("databackup: 归档缺少 header.json")
	}
	if !v.manifestSeen {
		return nil, errors.New("databackup: 归档缺少 manifest.json")
	}
	if (v.manifest.Config != nil) != v.configSeen {
		return nil, errors.New("databackup: 归档配置条目与 manifest 不一致")
	}
	if len(v.seen) != len(v.expected) {
		return nil, fmt.Errorf("databackup: 归档条目数 %d 与 manifest %d 不一致", len(v.seen), len(v.expected))
	}
	return configRaw, nil
}

func (v *restoreExtractVerifier) handleEntry(tr io.Reader, roots map[string]*os.Root, hdr *tar.Header, normalizeLegacyModes bool) ([]byte, bool, error) {
	if v.manifestSeen {
		return nil, false, fmt.Errorf("databackup: manifest.json 后存在多余条目 %q", hdr.Name)
	}
	name, err := cleanArchiveEntryName(hdr.Name)
	if err != nil {
		return nil, false, err
	}
	if !v.headerSeen && name != HeaderArchivePath {
		return nil, false, fmt.Errorf("databackup: header.json 必须是归档首条（发现 %s）", name)
	}
	switch name {
	case HeaderArchivePath:
		return nil, false, v.handleHeader(tr, hdr)
	case ManifestArchivePath:
		return nil, false, v.handleManifest(tr, hdr)
	case ConfigArchivePath:
		return v.handleConfig(tr, hdr)
	default:
		return nil, false, v.handleRootEntry(tr, roots, name, hdr, normalizeLegacyModes)
	}
}

func (v *restoreExtractVerifier) handleHeader(tr io.Reader, hdr *tar.Header) error {
	if v.headerSeen {
		return errors.New("databackup: 重复 header.json")
	}
	if hdr.Typeflag != tar.TypeReg {
		return errors.New("databackup: header.json 必须为普通文件")
	}
	data, err := readLimitedPayload(tr, hdr.Size, "header.json")
	if err != nil {
		return err
	}
	var h Header
	if jerr := json.Unmarshal(data, &h); jerr != nil {
		return fmt.Errorf("databackup: 解析 header.json 失败: %w", jerr)
	}
	if h.Format != v.manifest.Format || h.Profile != v.manifest.Profile {
		return errors.New("databackup: header 与 manifest 不一致")
	}
	if !sameStringSet(h.RootIDs, physicalRootIDs(v.manifest.Roots, v.manifest.Profile)) {
		return errors.New("databackup: header root_ids 与 manifest 不一致")
	}
	v.headerSeen = true
	return nil
}

func (v *restoreExtractVerifier) handleManifest(tr io.Reader, hdr *tar.Header) error {
	if v.manifestSeen {
		return errors.New("databackup: 重复 manifest.json")
	}
	if hdr.Typeflag != tar.TypeReg {
		return errors.New("databackup: manifest.json 必须为普通文件")
	}
	payload, err := readLimitedPayload(tr, hdr.Size, "manifest.json")
	if err != nil {
		return err
	}
	var m Manifest
	if jerr := json.Unmarshal(payload, &m); jerr != nil {
		return fmt.Errorf("databackup: 解析 manifest.json 失败: %w", jerr)
	}
	if m.Format != v.manifest.Format || m.Profile != v.manifest.Profile {
		return errors.New("databackup: manifest.json 格式/profile 与预期不一致")
	}
	v.manifestSeen = true
	return nil
}

func (v *restoreExtractVerifier) handleConfig(tr io.Reader, hdr *tar.Header) ([]byte, bool, error) {
	if v.configSeen {
		return nil, false, errors.New("databackup: 重复 config 条目")
	}
	if hdr.Typeflag != tar.TypeReg {
		return nil, false, errors.New("databackup: config 条目必须为普通文件")
	}
	if v.manifest.Config == nil {
		return nil, false, errors.New("databackup: 归档配置条目不在 manifest 中")
	}
	payload, err := readLimitedPayload(tr, hdr.Size, "config")
	if err != nil {
		return nil, false, err
	}
	if int64(len(payload)) != v.manifest.Config.Size || sha256Hex(payload) != v.manifest.Config.SHA256 {
		return nil, false, errors.New("databackup: 归档配置与 manifest 不一致")
	}
	v.configSeen = true
	return payload, true, nil
}

func (v *restoreExtractVerifier) handleRootEntry(tr io.Reader, roots map[string]*os.Root, name string, hdr *tar.Header, normalizeLegacyModes bool) error {
	rootID, rel, err := parseRootArchivePath(name)
	if err != nil {
		return err
	}
	key := entryKey(rootID, rel)
	exp, ok := v.expected[key]
	if !ok {
		return fmt.Errorf("databackup: 归档条目 %s/%s 不在 manifest 中", rootID, rel)
	}
	if v.seen[key] {
		return fmt.Errorf("databackup: 重复归档条目 %s/%s", rootID, rel)
	}
	if exp.MtimeNS != 0 && hdr.ModTime.UnixNano() != exp.MtimeNS {
		return fmt.Errorf("databackup: 归档条目 %s/%s mtime 与 manifest 不一致", rootID, rel)
	}
	v.seen[key] = true
	root, ok := roots[rootID]
	if !ok {
		return fmt.Errorf("databackup: 归档条目 %s/%s 无对应 staging root", rootID, rel)
	}
	if err := extractOneRootEntry(root, rootID, filepath.FromSlash(rel), hdr, tr, exp, v.hooks, normalizeLegacyModes); err != nil {
		return err
	}
	v.progress.record(exp)
	if v.progressFn != nil {
		v.progressFn(v.progress)
	}
	return nil
}

func closeRootMap(roots map[string]*os.Root) {
	for _, r := range roots {
		_ = r.Close()
	}
}

func effectiveRestoreHeader(hdr *tar.Header, exp Entry, normalizeLegacyWindowsMode bool) *tar.Header {
	if !normalizeLegacyWindowsMode {
		return hdr
	}
	eff := *hdr
	eff.Mode = int64(normalizeLegacyWindowsModeForEntry(exp.Mode, exp.Type))
	return &eff
}

func extractOneRootEntry(root *os.Root, rootID, relOS string, hdr *tar.Header, tr io.Reader, exp Entry, hooks restoreHooks, normalizeLegacyWindowsMode bool) error {
	effHdr := effectiveRestoreHeader(hdr, exp, normalizeLegacyWindowsMode)
	switch hdr.Typeflag {
	case tar.TypeDir:
		if exp.Type != EntryTypeDir || hdr.Size != 0 || !modeCompatible(exp.Mode, uint32(hdr.Mode&0o7777)) {
			return fmt.Errorf("databackup: 目录条目 %s/%s 与 manifest 不一致", rootID, filepath.ToSlash(relOS))
		}
		return extractDir(root, relOS, effHdr)
	case tar.TypeReg:
		if exp.Type != EntryTypeFile || hdr.Size != exp.Size || !modeCompatible(exp.Mode, uint32(hdr.Mode&0o7777)) {
			return fmt.Errorf("databackup: 文件条目 %s/%s 与 manifest 不一致", rootID, filepath.ToSlash(relOS))
		}
		return extractFile(root, relOS, effHdr, tr, exp, hooks)
	case tar.TypeSymlink:
		target := normalizeArchiveSymlinkTarget(hdr.Linkname)
		if exp.Type != EntryTypeSymlink || target != exp.Target {
			return fmt.Errorf("databackup: 符号链接 %s/%s 与 manifest 不一致", rootID, filepath.ToSlash(relOS))
		}
		return extractSymlink(root, relOS, target)
	case tar.TypeLink:
		targetRoot, targetRel, err := parseRootArchivePath(hdr.Linkname)
		if err != nil || targetRoot != rootID || exp.Type != EntryTypeHardlink || targetRel != exp.Target {
			return fmt.Errorf("databackup: 硬链接 %s/%s 目标非法或与 manifest 不一致", rootID, filepath.ToSlash(relOS))
		}
		return extractHardlink(root, rootID, relOS, targetRel)
	default:
		return fmt.Errorf("databackup: 不支持的 tar 条目类型 %d（%s/%s）", hdr.Typeflag, rootID, filepath.ToSlash(relOS))
	}
}

func extractDir(root *os.Root, rel string, hdr *tar.Header) error {
	// 提取阶段目录先保持 owner 可写（0700 叠加），最终权限/时间在全部子文件与记录改写完成后
	// 由 restoreStagingDirMetadata 回填；否则只读目录（如 0555）会阻止随后创建子文件。
	mode := os.FileMode(hdr.Mode).Perm() | 0o700
	if err := root.MkdirAll(rel, mode); err != nil {
		return fmt.Errorf("databackup: 创建目录 %s 失败: %w", rel, err)
	}
	_ = root.Chmod(rel, mode)
	return nil
}

func extractFile(root *os.Root, rel string, hdr *tar.Header, tr io.Reader, exp Entry, hooks restoreHooks) error {
	if err := root.MkdirAll(filepath.Dir(rel), 0o755); err != nil {
		return fmt.Errorf("databackup: 创建文件父目录 %s 失败: %w", rel, err)
	}
	f, err := root.OpenFile(rel, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(hdr.Mode).Perm()|0o600)
	if err != nil {
		return fmt.Errorf("databackup: 创建文件 %s 失败: %w", rel, err)
	}
	cerr := writeExtractedFile(f, rel, hdr, tr, exp, hooks)
	if cbErr := f.Close(); cerr == nil {
		cerr = cbErr
	}
	if cerr != nil {
		return fmt.Errorf("databackup: 写文件 %s 失败: %w", rel, cerr)
	}
	_ = root.Chmod(rel, fileModeFromTarMode(hdr.Mode))
	_ = root.Chtimes(rel, hdr.ModTime, hdr.ModTime)
	return nil
}

func writeExtractedFile(f *os.File, rel string, hdr *tar.Header, tr io.Reader, exp Entry, hooks restoreHooks) error {
	relSlash := filepath.ToSlash(rel)
	if hooks.failExtractWrite != nil {
		if err := hooks.failExtractWrite(relSlash); err != nil {
			return err
		}
	}
	h := sha256.New()
	dst := io.Writer(f)
	if hooks.fileProgress != nil && hdr.Size >= progressByteStep {
		dst = newByteProgressWriter(f, hdr.Size, func(done int64) {
			hooks.fileProgress(exp.Root, relSlash, done)
		})
	}
	n, err := io.Copy(io.MultiWriter(dst, h), tr)
	if err != nil {
		return err
	}
	if n != hdr.Size {
		return fmt.Errorf("写入字节数 %d != 头大小 %d", n, hdr.Size)
	}
	if hex.EncodeToString(h.Sum(nil)) != exp.SHA256 {
		return errors.New("内容 sha256 与 manifest 不一致")
	}
	if hooks.failFileSync != nil {
		if serr := hooks.failFileSync(relSlash); serr != nil {
			return serr
		}
	}
	return f.Sync()
}

func extractSymlink(root *os.Root, rel, target string) error {
	target = normalizeArchiveSymlinkTarget(target)
	if err := validateSymlinkTarget(filepath.ToSlash(rel), target); err != nil {
		return fmt.Errorf("databackup: 符号链接 %s 目标 %q 不安全: %w", rel, target, err)
	}
	if err := root.MkdirAll(filepath.Dir(rel), 0o755); err != nil {
		return err
	}
	if err := root.Symlink(filepath.FromSlash(target), rel); err != nil {
		if runtime.GOOS == "windows" {
			return fmt.Errorf("databackup: 创建符号链接 %s 失败（Windows 需管理员或开发者模式符号链接权限）: %w", rel, err)
		}
		return fmt.Errorf("databackup: 创建符号链接 %s 失败: %w", rel, err)
	}
	return nil
}

func extractHardlink(root *os.Root, rootID, rel, targetRel string) error {
	if err := root.MkdirAll(filepath.Dir(rel), 0o755); err != nil {
		return err
	}
	if err := root.Link(filepath.FromSlash(targetRel), rel); err != nil {
		if runtime.GOOS == "windows" {
			return fmt.Errorf("databackup: 创建硬链接 %s/%s -> %s/%s 失败（目标文件系统需支持硬链接，如 NTFS/ReFS；FAT/exFAT 不支持）: %w",
				rootID, filepath.ToSlash(rel), rootID, targetRel, err)
		}
		return fmt.Errorf("databackup: 创建硬链接 %s/%s -> %s/%s 失败: %w", rootID, filepath.ToSlash(rel), rootID, targetRel, err)
	}
	return nil
}

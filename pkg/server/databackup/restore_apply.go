// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package databackup

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/cocomhub/sproxy/internal/atomicfile"
)

// ApplyRestore 校验归档并执行多 root 事务恢复（staging → journal → switch；失败自动回滚）。
func ApplyRestore(ctx context.Context, archivePath string, opts RestoreOptions) (*RestoreReport, error) {
	manifest, err := verifyArchiveFile(archivePath, opts.EncryptKey)
	if err != nil {
		return nil, err
	}
	plan, err := BuildRestorePlan(archivePath, manifest, opts)
	if err != nil {
		return nil, err
	}
	if _, serr := os.Stat(plan.JournalPath); serr == nil {
		return nil, fmt.Errorf("databackup: 已存在未完成的恢复 journal %q（请先执行 restore recover）", plan.JournalPath)
	} else if !os.IsNotExist(serr) {
		return nil, fmt.Errorf("databackup: 检查 journal 路径 %q 失败: %w", plan.JournalPath, serr)
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	journal, err := prepareRestoreJournal(plan, now)
	if err != nil {
		return nil, err
	}
	if werr := writeRestoreJournal(plan.JournalPath, journal); werr != nil {
		_ = rollbackRestoreJournal(journal)
		return nil, werr
	}
	report, err := runRestoreStages(ctx, archivePath, plan, journal, opts)
	if err != nil {
		return nil, failRestoreWithRollback(plan.JournalPath, journal, err)
	}
	return report, nil
}

func verifyArchiveFile(path string, key []byte) (Manifest, error) {
	f, err := os.Open(path)
	if err != nil {
		return Manifest{}, fmt.Errorf("databackup: 打开归档 %q 失败: %w", path, err)
	}
	defer f.Close()
	rd, err := OpenArchiveReader(f, key)
	if err != nil {
		return Manifest{}, err
	}
	manifest, _, err := VerifyArchive(rd)
	return manifest, err
}

func prepareRestoreJournal(plan *RestorePlan, now time.Time) (*RestoreJournal, error) {
	suffix := now.UTC().Format("20060102-150405.000000000")
	j := &RestoreJournal{
		Format: RestoreJournalFormat, StartedAt: now.UTC().Format(time.RFC3339), ArchivePath: plan.ArchivePath,
	}
	for _, r := range plan.Roots {
		if r.CoveredBy != "" || !r.Exists {
			continue
		}
		if err := appendJournalTarget(j, r, suffix); err != nil {
			_ = rollbackRestoreJournal(j)
			return nil, err
		}
	}
	if plan.ConfigOut != "" {
		if err := appendJournalConfig(j, plan.ConfigOut, suffix); err != nil {
			_ = rollbackRestoreJournal(j)
			return nil, err
		}
	}
	return j, nil
}

func appendJournalTarget(j *RestoreJournal, r RestoreRoot, suffix string) error {
	if err := os.MkdirAll(filepath.Dir(r.Target), 0o755); err != nil {
		return fmt.Errorf("databackup: 创建目标父目录失败: %w", err)
	}
	staging := filepath.Join(filepath.Dir(r.Target), ".sproxy-restore-"+safeRootID(r.RootID)+"-"+suffix)
	if err := os.MkdirAll(staging, 0o700); err != nil {
		return fmt.Errorf("databackup: 创建 staging 目录失败: %w", err)
	}
	jt := JournalTarget{RootID: r.RootID, Target: r.Target, Staging: staging, State: JournalStateStaged}
	exists, err := pathExistsDir(r.Target)
	if err != nil {
		return fmt.Errorf("databackup: 检查目标 %q 失败: %w", r.Target, err)
	}
	if exists {
		jt.TargetExisted = true
		jt.PreRestore = uniquePreRestorePath(r.Target, suffix)
	}
	j.Targets = append(j.Targets, jt)
	return nil
}

func appendJournalConfig(j *RestoreJournal, configOut, suffix string) error {
	if err := os.MkdirAll(filepath.Dir(configOut), 0o755); err != nil {
		return fmt.Errorf("databackup: 创建配置输出目录失败: %w", err)
	}
	staging := filepath.Join(filepath.Dir(configOut), ".sproxy-restore-config-"+suffix+".tmp")
	jf := &JournalFile{Target: configOut, Staging: staging, State: JournalStateStaged}
	_, err := os.Stat(configOut)
	if err == nil {
		jf.Existed = true
		jf.PreRestore = uniquePreRestorePath(configOut, suffix)
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("databackup: 检查配置输出 %q 失败: %w", configOut, err)
	}
	j.Config = jf
	return nil
}

func pathExistsDir(path string) (bool, error) {
	_, err := os.Stat(path)
	if err == nil {
		return true, nil
	}
	if os.IsNotExist(err) {
		return false, nil
	}
	return false, err
}

func uniquePreRestorePath(target, suffix string) string {
	base := target + ".pre-restore-" + suffix
	p := base
	for i := 1; ; i++ {
		if _, err := os.Stat(p); os.IsNotExist(err) {
			return p
		}
		p = fmt.Sprintf("%s-%d", base, i)
	}
}

func safeRootID(id string) string {
	base := strings.NewReplacer(":", "-", "/", "-", "\\", "-").Replace(id)
	sum := sha256.Sum256([]byte(id))
	// 追加原 ID 摘要后缀，避免不同 root ID 消毒后碰撞导致 staging/pre-restore 同路径。
	return base + "-" + hex.EncodeToString(sum[:4])
}

func runRestoreStages(ctx context.Context, archivePath string, plan *RestorePlan, journal *RestoreJournal, opts RestoreOptions) (*RestoreReport, error) {
	report := &RestoreReport{
		JournalPath: plan.JournalPath, ArchivePath: archivePath, Profile: plan.Profile,
		Roots: plan.Roots, ConfigOut: plan.ConfigOut, Warnings: plan.Warnings,
	}
	configRaw, err := extractRestoreArchive(ctx, archivePath, plan, journal, opts.EncryptKey)
	if err != nil {
		return nil, err
	}
	stagingRoots := make([]string, 0, len(journal.Targets))
	for _, t := range journal.Targets {
		stagingRoots = append(stagingRoots, t.Staging)
	}
	n, err := rewriteStagedVolumeRecords(stagingRoots, plan)
	if err != nil {
		return nil, err
	}
	report.VolumeRecordsRewritten = n
	if serr := stageRestoreConfig(plan, journal, configRaw, opts); serr != nil {
		return nil, serr
	}
	if synErr := syncRestoreStaging(journal); synErr != nil {
		return nil, synErr
	}
	if werr := writeRestoreJournal(plan.JournalPath, journal); werr != nil {
		return nil, werr
	}
	preBackups, err := promoteRestore(plan.JournalPath, journal)
	report.PreRestoreBackups = preBackups
	if err != nil {
		return nil, err
	}
	if err := os.Remove(plan.JournalPath); err != nil && !os.IsNotExist(err) {
		report.Warnings = append(report.Warnings, "清理 restore journal 失败: "+err.Error())
	}
	return report, nil
}

// syncRestoreStaging 在切换前对 staging 目录树与配置 staging 父目录做目录 fsync（Unix），
// 配合逐文件 Sync 保证 rename 前目录项已持久化；Windows 目录 fsync 不支持（数据文件已 Sync）。
func syncRestoreStaging(journal *RestoreJournal) error {
	if journal == nil {
		return nil
	}
	for _, t := range journal.Targets {
		if t.Staging == "" {
			continue
		}
		if err := syncTreeDirs(t.Staging); err != nil {
			return fmt.Errorf("databackup: 同步 staging 目录 %q 失败: %w", t.Staging, err)
		}
	}
	if journal.Config != nil && journal.Config.Staging != "" {
		if err := syncDir(filepath.Dir(journal.Config.Staging)); err != nil {
			return fmt.Errorf("databackup: 同步配置 staging 目录失败: %w", err)
		}
	}
	return nil
}

func syncTreeDirs(root string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	var dirs []string
	if err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			dirs = append(dirs, p)
		}
		return nil
	}); err != nil {
		return err
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		if err := syncDir(dirs[i]); err != nil {
			return err
		}
	}
	return nil
}

func syncDir(path string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	d, err := os.Open(path)
	if err != nil {
		return err
	}
	if serr := d.Sync(); serr != nil {
		_ = d.Close()
		return serr
	}
	return d.Close()
}

func failRestoreWithRollback(journalPath string, j *RestoreJournal, cause error) error {
	if rerr := rollbackRestoreJournal(j); rerr != nil {
		_ = writeRestoreJournal(journalPath, j)
		return fmt.Errorf("%w（自动回滚失败，已保留 journal %s 供 recover: %v）", cause, journalPath, rerr)
	}
	_ = os.Remove(journalPath)
	return cause
}

func extractRestoreArchive(ctx context.Context, archivePath string, plan *RestorePlan, journal *RestoreJournal, key []byte) ([]byte, error) {
	f, err := os.Open(archivePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	rd, err := OpenArchiveReader(f, key)
	if err != nil {
		return nil, err
	}
	gz, err := gzip.NewReader(rd)
	if err != nil {
		return nil, fmt.Errorf("databackup: 打开归档 gzip 失败: %w", err)
	}
	defer gz.Close()
	roots, err := openStagingRoots(journal)
	if err != nil {
		return nil, err
	}
	defer closeRootMap(roots)
	configRaw, rerr := readRestoreTar(ctx, tar.NewReader(gz), roots)
	if rerr != nil {
		return nil, rerr
	}
	if derr := verifyGzipTail(gz); derr != nil {
		return nil, derr
	}
	return configRaw, nil
}

func openStagingRoots(journal *RestoreJournal) (map[string]*os.Root, error) {
	roots := map[string]*os.Root{}
	for _, t := range journal.Targets {
		rt, err := os.OpenRoot(t.Staging)
		if err != nil {
			closeRootMap(roots)
			return nil, fmt.Errorf("databackup: 打开 staging root %q 失败: %w", t.Staging, err)
		}
		roots[t.RootID] = rt
	}
	return roots, nil
}

func readRestoreTar(ctx context.Context, tr *tar.Reader, roots map[string]*os.Root) ([]byte, error) {
	var configRaw []byte
	for {
		hdr, terr := tr.Next()
		if errors.Is(terr, io.EOF) {
			return configRaw, nil
		}
		if terr != nil {
			return nil, fmt.Errorf("databackup: 读取归档 tar 失败: %w", terr)
		}
		if cerr := ctx.Err(); cerr != nil {
			return nil, cerr
		}
		data, cfg, err := handleRestoreTarEntry(tr, roots, hdr)
		if err != nil {
			return nil, err
		}
		if cfg {
			configRaw = data
		}
	}
}

func handleRestoreTarEntry(tr io.Reader, roots map[string]*os.Root, hdr *tar.Header) (data []byte, isConfig bool, err error) {
	name, nerr := cleanArchiveEntryName(hdr.Name)
	if nerr != nil {
		return nil, false, nerr
	}
	switch name {
	case HeaderArchivePath, ManifestArchivePath:
		return nil, false, nil
	case ConfigArchivePath:
		payload, rerr := readLimitedPayload(tr, hdr.Size, "config")
		return payload, true, rerr
	default:
		return nil, false, extractOneRootEntry(roots, name, hdr, tr)
	}
}

func closeRootMap(roots map[string]*os.Root) {
	for _, r := range roots {
		_ = r.Close()
	}
}

func extractOneRootEntry(roots map[string]*os.Root, name string, hdr *tar.Header, tr io.Reader) error {
	rootID, rel, err := parseRootArchivePath(name)
	if err != nil {
		return err
	}
	root, ok := roots[rootID]
	if !ok {
		return fmt.Errorf("databackup: 归档条目 %s/%s 无对应 staging root（可能属于被覆盖的嵌套 root）", rootID, rel)
	}
	relOS := filepath.FromSlash(rel)
	switch hdr.Typeflag {
	case tar.TypeDir:
		return extractDir(root, relOS, hdr)
	case tar.TypeReg:
		return extractFile(root, relOS, hdr, tr)
	case tar.TypeSymlink:
		return extractSymlink(root, relOS, hdr)
	case tar.TypeLink:
		return extractHardlink(root, rootID, relOS, hdr)
	default:
		return fmt.Errorf("databackup: 不支持的 tar 条目类型 %d（%s/%s）", hdr.Typeflag, rootID, rel)
	}
}

func extractDir(root *os.Root, rel string, hdr *tar.Header) error {
	if err := root.MkdirAll(rel, os.FileMode(hdr.Mode).Perm()); err != nil {
		return fmt.Errorf("databackup: 创建目录 %s 失败: %w", rel, err)
	}
	_ = root.Chmod(rel, os.FileMode(hdr.Mode).Perm())
	_ = root.Chtimes(rel, hdr.ModTime, hdr.ModTime)
	return nil
}

func extractFile(root *os.Root, rel string, hdr *tar.Header, tr io.Reader) error {
	if err := root.MkdirAll(filepath.Dir(rel), 0o755); err != nil {
		return fmt.Errorf("databackup: 创建文件父目录 %s 失败: %w", rel, err)
	}
	f, err := root.OpenFile(rel, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(hdr.Mode).Perm())
	if err != nil {
		return fmt.Errorf("databackup: 创建文件 %s 失败: %w", rel, err)
	}
	n, cerr := io.Copy(f, tr)
	if cerr == nil && n != hdr.Size {
		cerr = fmt.Errorf("写入字节数 %d != 头大小 %d", n, hdr.Size)
	}
	if cerr == nil {
		cerr = f.Sync()
	}
	if cbErr := f.Close(); cerr == nil {
		cerr = cbErr
	}
	if cerr != nil {
		return fmt.Errorf("databackup: 写文件 %s 失败: %w", rel, cerr)
	}
	_ = root.Chmod(rel, os.FileMode(hdr.Mode).Perm())
	_ = root.Chtimes(rel, hdr.ModTime, hdr.ModTime)
	return nil
}

func extractSymlink(root *os.Root, rel string, hdr *tar.Header) error {
	if err := validateSymlinkTarget(filepath.ToSlash(rel), hdr.Linkname); err != nil {
		return fmt.Errorf("databackup: 符号链接 %s 目标 %q 不安全: %w", rel, hdr.Linkname, err)
	}
	if err := root.MkdirAll(filepath.Dir(rel), 0o755); err != nil {
		return err
	}
	if err := root.Symlink(hdr.Linkname, rel); err != nil {
		return fmt.Errorf("databackup: 创建符号链接 %s 失败: %w", rel, err)
	}
	return nil
}

func extractHardlink(root *os.Root, rootID, rel string, hdr *tar.Header) error {
	targetRoot, targetRel, err := parseRootArchivePath(hdr.Linkname)
	if err != nil || targetRoot != rootID {
		return fmt.Errorf("databackup: 硬链接 %s/%s 目标非法 %q", rootID, rel, hdr.Linkname)
	}
	if err := root.MkdirAll(filepath.Dir(rel), 0o755); err != nil {
		return err
	}
	if err := root.Link(filepath.FromSlash(targetRel), rel); err != nil {
		return fmt.Errorf("databackup: 创建硬链接 %s -> %s 失败: %w", rel, targetRel, err)
	}
	return nil
}

func stageRestoreConfig(plan *RestorePlan, journal *RestoreJournal, raw []byte, opts RestoreOptions) error {
	if plan.ConfigOut == "" {
		if journal.Config != nil {
			return errors.New("databackup: 内部错误：配置 staging 存在但 ConfigOut 为空")
		}
		return nil
	}
	if journal.Config == nil {
		return errors.New("databackup: 缺少配置 journal 条目")
	}
	if raw == nil {
		return errors.New("databackup: 归档 manifest 声明配置但未读取到配置内容")
	}
	rewritten, err := rewriteRestoreConfig(raw, plan, opts.KeepUnknown)
	if err != nil {
		return err
	}
	if err := atomicfile.WriteFile(journal.Config.Staging, rewritten, 0o600); err != nil {
		return fmt.Errorf("databackup: 写配置 staging 失败: %w", err)
	}
	return nil
}

func promoteRestore(journalPath string, j *RestoreJournal) ([]string, error) {
	var backups []string
	for i := range j.Targets {
		t := &j.Targets[i]
		if err := promoteJournalTarget(journalPath, j, i, t); err != nil {
			return backups, err
		}
		if t.PreRestore != "" {
			backups = append(backups, t.PreRestore)
		}
	}
	if j.Config != nil {
		if err := promoteJournalFile(journalPath, j); err != nil {
			return backups, err
		}
		if j.Config.PreRestore != "" {
			backups = append(backups, j.Config.PreRestore)
		}
	}
	return backups, nil
}

func promoteJournalTarget(journalPath string, j *RestoreJournal, idx int, t *JournalTarget) error {
	prev := t.State
	if t.TargetExisted {
		if err := transitionJournalState(journalPath, j, func() { t.State = JournalStateOldMoved }); err != nil {
			return err
		}
		if err := os.Rename(t.Target, t.PreRestore); err != nil {
			t.State = prev
			return fmt.Errorf("databackup: 备份旧目标 %q -> %q 失败: %w", t.Target, t.PreRestore, err)
		}
	}
	if err := transitionJournalState(journalPath, j, func() { t.State = JournalStatePromoted }); err != nil {
		return err
	}
	if err := os.Rename(t.Staging, t.Target); err != nil {
		return fmt.Errorf("databackup: 切换 staging %q -> 目标 %q 失败: %w", t.Staging, t.Target, err)
	}
	return nil
}

func promoteJournalFile(journalPath string, j *RestoreJournal) error {
	f := j.Config
	prev := f.State
	if f.Existed {
		if err := transitionJournalState(journalPath, j, func() { f.State = JournalStateOldMoved }); err != nil {
			return err
		}
		if err := os.Rename(f.Target, f.PreRestore); err != nil {
			f.State = prev
			return fmt.Errorf("databackup: 备份旧配置 %q 失败: %w", f.Target, err)
		}
	}
	if err := transitionJournalState(journalPath, j, func() { f.State = JournalStatePromoted }); err != nil {
		return err
	}
	if err := os.Rename(f.Staging, f.Target); err != nil {
		return fmt.Errorf("databackup: 切换配置 staging -> %q 失败: %w", f.Target, err)
	}
	return nil
}

func transitionJournalState(path string, j *RestoreJournal, mutate func()) error {
	mutate()
	if err := writeRestoreJournal(path, j); err != nil {
		return err
	}
	return nil
}

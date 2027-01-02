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
	"hash"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cocomhub/sproxy/internal/atomicfile"
)

// restoreHooks 仅包内测试注入的确定性崩溃点回调（生产始终为 nil；不导出、无全局可变状态）。
type restoreHooks struct {
	beforeRename     func(oldPath, newPath string)
	afterRename      func(oldPath, newPath string)
	beforeRemove     func(path string)
	failWrite        func(path string) error
	failRename       func(oldPath, newPath string) error
	failRemove       func(path string) error
	failExtractWrite func(rel string) error
	failFileSync     func(rel string) error
	failSync         func(path string) error
	fileProgress     func(rootID, rel string, done int64)
}

// ApplyRestore 校验归档并执行多 root 事务恢复（staging → journal → switch；失败自动回滚）。
func ApplyRestore(ctx context.Context, archivePath string, opts RestoreOptions) (*RestoreReport, error) {
	return applyRestoreWithHooks(ctx, archivePath, opts, restoreHooks{})
}

// ApplyRestoreWithPlan 使用已校验归档构建的 plan 直接执行恢复。
// 调用方必须已用 VerifyArchiveFile 校验同一 archivePath 并用 BuildRestorePlan 得到 plan；
// 提取阶段仍会按 plan.Manifest 逐条校验 tar 结构、大小、sha256、mtime、config 摘要与 gzip 尾部，
// 但不再做一遍完整归档预校验（避免大归档重复读取）。
func ApplyRestoreWithPlan(ctx context.Context, archivePath string, plan *RestorePlan, opts RestoreOptions) (*RestoreReport, error) {
	return applyRestorePlanWithHooks(ctx, archivePath, plan, opts, restoreHooks{})
}

func applyRestoreWithHooks(ctx context.Context, archivePath string, opts RestoreOptions, hooks restoreHooks) (*RestoreReport, error) {
	manifest, _, err := VerifyArchiveFile(archivePath, opts.EncryptKey, opts.ArchiveSHA256)
	if err != nil {
		return nil, err
	}
	plan, err := BuildRestorePlan(archivePath, manifest, opts)
	if err != nil {
		return nil, err
	}
	return applyRestorePlanWithHooks(ctx, archivePath, plan, opts, hooks)
}

func applyRestorePlanWithHooks(ctx context.Context, archivePath string, plan *RestorePlan, opts RestoreOptions, hooks restoreHooks) (*RestoreReport, error) {
	if plan == nil {
		return nil, errors.New("databackup: plan 为空")
	}
	if plan.Manifest.Format != Format {
		return nil, fmt.Errorf("databackup: plan manifest 格式非法 %q", plan.Manifest.Format)
	}
	if plan.ArchivePath != "" && filepath.Clean(plan.ArchivePath) != filepath.Clean(archivePath) {
		return nil, fmt.Errorf("databackup: plan 归档路径 %q 与执行路径 %q 不一致", plan.ArchivePath, archivePath)
	}
	locks, err := acquireRestoreLocks(restorePlanLockPaths(plan))
	if err != nil {
		return nil, err
	}
	defer releaseRestoreLocks(locks)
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
	if sha := strings.TrimSpace(opts.ArchiveSHA256); sha != "" {
		journal.ArchiveSHA256 = sha
	}
	if werr := writeRestoreJournalWithHooks(plan.JournalPath, journal, hooks); werr != nil {
		_ = rollbackRestoreJournal(journal)
		return nil, werr
	}
	report, err := runRestoreStages(ctx, archivePath, plan, journal, opts, hooks)
	if err != nil {
		return nil, failRestoreWithRollback(plan.JournalPath, journal, err, hooks)
	}
	return report, nil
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
	if err := ensureRestoreDir(j, filepath.Dir(r.Target)); err != nil {
		return fmt.Errorf("databackup: 创建目标父目录失败: %w", err)
	}
	staging := filepath.Join(filepath.Dir(r.Target), ".sproxy-restore-"+safeRootID(r.RootID)+"-"+suffix)
	if err := os.Mkdir(staging, 0o700); err != nil {
		return fmt.Errorf("databackup: 创建 staging 目录失败: %w", err)
	}
	jt := JournalTarget{RootID: r.RootID, Target: r.Target, Staging: staging, State: JournalStateStaged}
	exists, err := pathExistsDir(r.Target)
	if err != nil {
		_ = os.RemoveAll(staging)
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
	if err := ensureRestoreDir(j, filepath.Dir(configOut)); err != nil {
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
	if _, lerr := os.Lstat(jf.Staging); lerr == nil {
		return fmt.Errorf("databackup: 配置 staging 路径已存在: %s", jf.Staging)
	} else if !os.IsNotExist(lerr) {
		return fmt.Errorf("databackup: 检查配置 staging 路径失败: %w", lerr)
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

func runRestoreStages(ctx context.Context, archivePath string, plan *RestorePlan, journal *RestoreJournal, opts RestoreOptions, hooks restoreHooks) (*RestoreReport, error) {
	report := &RestoreReport{
		JournalPath: plan.JournalPath, ArchivePath: archivePath, Profile: plan.Profile,
		Roots: plan.Roots, ConfigOut: plan.ConfigOut, PathsOut: plan.PathsOut,
		ArchiveSHA256: strings.TrimSpace(opts.ArchiveSHA256),
		Stats:         SummarizeManifest(plan.Manifest), Warnings: plan.Warnings,
	}
	configRaw, err := extractRestoreArchiveWithHooks(ctx, archivePath, plan, journal, opts.EncryptKey, opts.ArchiveSHA256, hooks, opts.Progress)
	if err != nil {
		return nil, err
	}
	stagingRoots := make([]string, 0, len(journal.Targets))
	for _, t := range journal.Targets {
		stagingRoots = append(stagingRoots, t.Staging)
	}
	n, recordWarnings, err := rewriteStagedVolumeRecords(stagingRoots, plan)
	if err != nil {
		return nil, err
	}
	report.VolumeRecordsRewritten = n
	report.Warnings = append(report.Warnings, recordWarnings...)
	uiWarnings, err := rewriteStagedUIPools(stagingRoots, plan)
	if err != nil {
		return nil, err
	}
	report.Warnings = append(report.Warnings, uiWarnings...)
	cfgWarnings, pathBindings, serr := stageRestoreConfig(plan, journal, configRaw, opts, hooks)
	if serr != nil {
		return nil, serr
	}
	report.Warnings = append(report.Warnings, cfgWarnings...)
	if len(pathBindings) > 0 {
		report.PathVariables = pathBindings
	}
	if synErr := syncRestoreStaging(journal, hooks); synErr != nil {
		return nil, synErr
	}
	if derr := restoreStagingDirMetadata(journal, &plan.Manifest); derr != nil {
		return nil, derr
	}
	if werr := writeRestoreJournalWithHooks(plan.JournalPath, journal, hooks); werr != nil {
		return nil, werr
	}
	preBackups, err := promoteRestore(plan.JournalPath, journal, hooks)
	report.PreRestoreBackups = preBackups
	if err != nil {
		return nil, err
	}
	if hooks.beforeRemove != nil {
		hooks.beforeRemove(plan.JournalPath)
	}
	if err := removeRestorePath(plan.JournalPath, hooks); err != nil && !os.IsNotExist(err) {
		report.Warnings = append(report.Warnings, "清理 restore journal 失败: "+err.Error())
	}
	if opts.PreRestoreKeep > 0 {
		pruned, pw := pruneOldPreRestoreBackups(plan, opts.PreRestoreKeep)
		report.PrunedPreRestore = pruned
		report.Warnings = append(report.Warnings, pw...)
	}
	return report, nil
}

const preRestoreTimestampLayout = "20060102-150405.000000000"

// pruneOldPreRestoreBackups 在恢复成功后按目标/配置分别保留最新 keep 份 .pre-restore-* 备份；
// 只删除同一父目录下严格 base+".pre-restore-<timestamp>" 命名的条目，解析失败的一律不删除。
func pruneOldPreRestoreBackups(plan *RestorePlan, keep int) ([]string, []string) {
	if plan == nil || keep <= 0 {
		return nil, nil
	}
	var pruned, warnings []string
	seen := map[string]struct{}{}
	for _, target := range restorePreRestoreScanTargets(plan) {
		if _, dup := seen[target]; dup {
			continue
		}
		seen[target] = struct{}{}
		p, ws := prunePreRestoreForTarget(target, keep)
		pruned = append(pruned, p...)
		warnings = append(warnings, ws...)
	}
	sort.Strings(pruned)
	return pruned, warnings
}

type preRestoreCandidate struct {
	path string
	ts   string
	seq  int
}

func parsePreRestoreCandidate(parent, name, prefix string) (preRestoreCandidate, bool) {
	if !strings.HasPrefix(name, prefix) {
		return preRestoreCandidate{}, false
	}
	rest := strings.TrimPrefix(name, prefix)
	if len(rest) < len(preRestoreTimestampLayout) {
		return preRestoreCandidate{}, false
	}
	ts := rest[:len(preRestoreTimestampLayout)]
	if _, err := time.Parse(preRestoreTimestampLayout, ts); err != nil {
		return preRestoreCandidate{}, false
	}
	seq := 0
	if tail := rest[len(preRestoreTimestampLayout):]; tail != "" {
		if !strings.HasPrefix(tail, "-") {
			return preRestoreCandidate{}, false
		}
		n, err := strconv.Atoi(strings.TrimPrefix(tail, "-"))
		if err != nil || n < 1 {
			return preRestoreCandidate{}, false
		}
		seq = n
	}
	return preRestoreCandidate{path: filepath.Join(parent, name), ts: ts, seq: seq}, true
}

func prunePreRestoreForTarget(target string, keep int) ([]string, []string) {
	parent := filepath.Dir(target)
	prefix := filepath.Base(target) + ".pre-restore-"
	entries, err := os.ReadDir(parent)
	if err != nil {
		return nil, []string{fmt.Sprintf("扫描 pre-restore 备份目录 %q 失败: %v", parent, err)}
	}
	var cands []preRestoreCandidate
	for _, e := range entries {
		if c, ok := parsePreRestoreCandidate(parent, e.Name(), prefix); ok {
			cands = append(cands, c)
		}
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].ts != cands[j].ts {
			return cands[i].ts > cands[j].ts
		}
		return cands[i].seq > cands[j].seq
	})
	if len(cands) <= keep {
		return nil, nil
	}
	var pruned, warnings []string
	for _, c := range cands[keep:] {
		if rerr := removePreRestoreEntry(c.path); rerr != nil {
			warnings = append(warnings, fmt.Sprintf("清理旧 pre-restore 备份 %q 失败: %v", c.path, rerr))
			continue
		}
		pruned = append(pruned, c.path)
	}
	return pruned, warnings
}

func removePreRestoreEntry(path string) error {
	fi, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if fi.IsDir() {
		if werr := makeTreeWritable(path); werr != nil && !os.IsNotExist(werr) {
			return werr
		}
		return os.RemoveAll(path)
	}
	// Windows 下只读属性文件（如旧配置备份）会阻止 os.Remove；删除前先解除只读（Unix 无副作用）。
	if fi.Mode().Perm()&0o200 == 0 {
		_ = os.Chmod(path, 0o600)
	}
	return os.Remove(path)
}

// syncRestoreStaging 在切换前对 staging 目录树与配置 staging 父目录做目录 fsync（Unix），
// 配合逐文件 Sync 保证 rename 前目录项已持久化；Windows 目录 fsync 不支持（数据文件已 Sync）。
// restoreStagingDirMetadata 在所有子文件/记录改写完成后回填目录最终权限与 mtime（按路径深度倒序），
// 避免创建子文件/改写记录把目录 mtime 覆盖为当前时间，并让只读目录在所有子项写完后才收权。
func restoreStagingDirMetadata(journal *RestoreJournal, manifest *Manifest) error {
	if journal == nil || manifest == nil {
		return nil
	}
	stagingByRoot := make(map[string]string, len(journal.Targets))
	for _, t := range journal.Targets {
		stagingByRoot[t.RootID] = t.Staging
	}
	normalizeLegacyModes := detectManifestOldPathFlavor(*manifest) == oldPathWindows && runtime.GOOS != "windows"
	dirsByRoot := map[string][]Entry{}
	for _, e := range manifest.Entries {
		if e.Type == EntryTypeDir {
			if normalizeLegacyModes {
				e.Mode = normalizeLegacyWindowsModeForEntry(e.Mode, EntryTypeDir)
			}
			dirsByRoot[e.Root] = append(dirsByRoot[e.Root], e)
		}
	}
	for rootID, entries := range dirsByRoot {
		staging := stagingByRoot[rootID]
		if staging == "" {
			continue
		}
		if err := applyStagingDirMtimes(staging, entries); err != nil {
			return err
		}
	}
	return nil
}

func applyStagingDirMtimes(staging string, entries []Entry) error {
	sorted := append([]Entry(nil), entries...)
	sort.Slice(sorted, func(i, j int) bool {
		return strings.Count(sorted[i].Path, "/") > strings.Count(sorted[j].Path, "/")
	})
	root, err := os.OpenRoot(staging)
	if err != nil {
		return fmt.Errorf("databackup: 打开 staging root 回填目录时间失败: %w", err)
	}
	defer func() { _ = root.Close() }()
	for _, e := range sorted {
		rel := filepath.FromSlash(e.Path)
		if cerr := root.Chmod(rel, fileModeFromEntryMode(e.Mode)); cerr != nil {
			return fmt.Errorf("databackup: 回填目录权限 %s 失败: %w", e.Path, cerr)
		}
		if e.MtimeNS == 0 {
			continue
		}
		t := time.Unix(0, e.MtimeNS)
		if cerr := root.Chtimes(rel, t, t); cerr != nil {
			return fmt.Errorf("databackup: 回填目录 mtime %s 失败: %w", e.Path, cerr)
		}
	}
	return nil
}

func syncRestoreStaging(journal *RestoreJournal, hooks restoreHooks) error {
	if journal == nil {
		return nil
	}
	for _, t := range journal.Targets {
		if t.Staging == "" {
			continue
		}
		if err := syncTreeDirs(t.Staging, hooks); err != nil {
			return fmt.Errorf("databackup: 同步 staging 目录 %q 失败: %w", t.Staging, err)
		}
	}
	if journal.Config != nil && journal.Config.Staging != "" {
		if err := syncDir(filepath.Dir(journal.Config.Staging), hooks); err != nil {
			return fmt.Errorf("databackup: 同步配置 staging 目录失败: %w", err)
		}
	}
	return nil
}

func syncTreeDirs(root string, hooks restoreHooks) error {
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
	for _, dir := range slices.Backward(dirs) {
		if err := syncDir(dir, hooks); err != nil {
			return err
		}
	}
	return nil
}

func syncDir(path string, hooks restoreHooks) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	if hooks.failSync != nil {
		if err := hooks.failSync(path); err != nil {
			return err
		}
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

func failRestoreWithRollback(journalPath string, j *RestoreJournal, cause error, hooks restoreHooks) error {
	if rerr := rollbackRestoreJournalWithHooks(j, hooks); rerr != nil {
		_ = writeRestoreJournal(journalPath, j)
		return fmt.Errorf("%w（自动回滚失败，已保留 journal %s 供 recover: %v）", cause, journalPath, rerr)
	}
	_ = os.Remove(journalPath)
	return cause
}

func extractRestoreArchive(ctx context.Context, archivePath string, plan *RestorePlan, journal *RestoreJournal, key []byte) ([]byte, error) {
	return extractRestoreArchiveWithHooks(ctx, archivePath, plan, journal, key, "", restoreHooks{}, nil)
}

func extractRestoreArchiveWithHooks(ctx context.Context, archivePath string, plan *RestorePlan, journal *RestoreJournal, key []byte, expectedSHA string, hooks restoreHooks, progressFn func(Progress)) ([]byte, error) {
	f, err := os.Open(archivePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	h := sha256.New()
	raw := io.TeeReader(f, h)
	rd, err := OpenArchiveReader(raw, key)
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
	configRaw, rerr := readRestoreTar(ctx, tar.NewReader(gz), roots, &plan.Manifest, hooks, progressFn)
	if rerr != nil {
		return nil, preferDigestMismatchOnError(archivePath, expectedSHA, rerr)
	}
	if derr := verifyGzipTail(gz); derr != nil {
		return nil, derr
	}
	if derr := verifyExtractedArchiveDigest(raw, h, expectedSHA); derr != nil {
		return nil, derr
	}
	return configRaw, nil
}

func checkArchiveDigest(expectedSHA, actual string) error {
	if expectedSHA == "" || strings.EqualFold(strings.TrimSpace(expectedSHA), actual) {
		return nil
	}
	return fmt.Errorf("databackup: 归档 sha256 不匹配: 期望 %s 实际 %s", expectedSHA, actual)
}

func preferDigestMismatchOnError(archivePath, expectedSHA string, cause error) error {
	if expectedSHA != "" {
		if actual, err := SHA256File(archivePath); err == nil {
			if derr := checkArchiveDigest(expectedSHA, actual); derr != nil {
				return derr
			}
		}
	}
	return cause
}

func verifyExtractedArchiveDigest(raw io.Reader, h hash.Hash, expectedSHA string) error {
	if expectedSHA == "" {
		return nil
	}
	if _, err := io.Copy(io.Discard, raw); err != nil {
		return fmt.Errorf("databackup: 读取归档剩余数据失败: %w", err)
	}
	return checkArchiveDigest(expectedSHA, hex.EncodeToString(h.Sum(nil)))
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

func stageRestoreConfig(plan *RestorePlan, journal *RestoreJournal, raw []byte, opts RestoreOptions, hooks restoreHooks) ([]string, map[string]string, error) {
	if plan.ConfigOut == "" {
		if journal.Config != nil {
			return nil, nil, errors.New("databackup: 内部错误：配置 staging 存在但 ConfigOut 为空")
		}
		return nil, nil, nil
	}
	if journal.Config == nil {
		return nil, nil, errors.New("databackup: 缺少配置 journal 条目")
	}
	if raw == nil {
		return nil, nil, errors.New("databackup: 归档 manifest 声明配置但未读取到配置内容")
	}
	rewritten, warnings, bindings, err := rewriteRestoreConfig(raw, plan, opts.KeepUnknown)
	if err != nil {
		return nil, bindings, err
	}
	if err := writeRestoreFileWithHooks(journal.Config.Staging, rewritten, 0o600, hooks); err != nil {
		return nil, bindings, fmt.Errorf("databackup: 写配置 staging 失败: %w", err)
	}
	return warnings, bindings, nil
}

func promoteRestore(journalPath string, j *RestoreJournal, hooks restoreHooks) ([]string, error) {
	var backups []string
	for i := range j.Targets {
		t := &j.Targets[i]
		if err := promoteJournalTarget(journalPath, j, i, t, hooks); err != nil {
			return backups, err
		}
		if t.PreRestore != "" {
			backups = append(backups, t.PreRestore)
		}
	}
	if j.Config != nil {
		if err := promoteJournalFile(journalPath, j, hooks); err != nil {
			return backups, err
		}
		if j.Config.PreRestore != "" {
			backups = append(backups, j.Config.PreRestore)
		}
	}
	return backups, nil
}

func promoteJournalTarget(journalPath string, j *RestoreJournal, idx int, t *JournalTarget, hooks restoreHooks) error {
	prev := t.State
	if t.TargetExisted {
		if err := transitionJournalState(journalPath, j, func() { t.State = JournalStateOldMoved }, hooks); err != nil {
			return err
		}
		if err := renameRestorePath(t.Target, t.PreRestore, hooks); err != nil {
			t.State = prev
			return fmt.Errorf("databackup: 备份旧目标 %q -> %q 失败: %w", t.Target, t.PreRestore, err)
		}
	}
	if err := transitionJournalState(journalPath, j, func() { t.State = JournalStatePromoted }, hooks); err != nil {
		return err
	}
	if err := renameRestorePath(t.Staging, t.Target, hooks); err != nil {
		return fmt.Errorf("databackup: 切换 staging %q -> 目标 %q 失败: %w", t.Staging, t.Target, err)
	}
	return nil
}

func promoteJournalFile(journalPath string, j *RestoreJournal, hooks restoreHooks) error {
	f := j.Config
	prev := f.State
	if f.Existed {
		if err := transitionJournalState(journalPath, j, func() { f.State = JournalStateOldMoved }, hooks); err != nil {
			return err
		}
		if err := renameRestorePath(f.Target, f.PreRestore, hooks); err != nil {
			f.State = prev
			return fmt.Errorf("databackup: 备份旧配置 %q 失败: %w", f.Target, err)
		}
	}
	if err := transitionJournalState(journalPath, j, func() { f.State = JournalStatePromoted }, hooks); err != nil {
		return err
	}
	if err := renameRestorePath(f.Staging, f.Target, hooks); err != nil {
		return fmt.Errorf("databackup: 切换配置 staging -> %q 失败: %w", f.Target, err)
	}
	return nil
}

func writeRestoreFileWithHooks(path string, data []byte, perm os.FileMode, hooks restoreHooks) error {
	if hooks.failWrite != nil {
		if err := hooks.failWrite(path); err != nil {
			return err
		}
	}
	return atomicfile.WriteFile(path, data, perm)
}

func removeRestorePath(path string, hooks restoreHooks) error {
	if hooks.failRemove != nil {
		if err := hooks.failRemove(path); err != nil {
			return err
		}
	}
	return os.Remove(path)
}

func renameRestorePath(oldPath, newPath string, hooks restoreHooks) error {
	if hooks.failRename != nil {
		if err := hooks.failRename(oldPath, newPath); err != nil {
			return err
		}
	}
	if hooks.beforeRename != nil {
		hooks.beforeRename(oldPath, newPath)
	}
	if err := os.Rename(oldPath, newPath); err != nil {
		return err
	}
	if hooks.afterRename != nil {
		hooks.afterRename(oldPath, newPath)
	}
	return nil
}

func transitionJournalState(path string, j *RestoreJournal, mutate func(), hooks restoreHooks) error {
	mutate()
	if err := writeRestoreJournalWithHooks(path, j, hooks); err != nil {
		return err
	}
	return nil
}

// state-write-exempt: 备份恢复的原始配置/卷记录/journal staging 写盘，不属 StateStore 状态存储。
// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package databackup

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

const RestoreJournalFormat = "sproxy-restore-journal/v1"

const (
	maxRestoreJournalBytes       = 4 << 20
	maxRestoreJournalTargets     = 4096
	maxRestoreJournalCreatedDirs = 4096
)

const (
	JournalStateStaged     = "staged"
	JournalStateOldMoved   = "old_moved"
	JournalStatePromoted   = "promoted"
	JournalStateRolledBack = "rolled_back"
)

// RecoverOptions 控制 restore recover 行为。
type RecoverOptions struct {
	// DryRun 仅校验并读取 journal 输出摘要，不修改目标/staging/journal。
	DryRun bool
}

// RecoverReport 是 restore recover 的结果摘要。
type RecoverReport struct {
	JournalPath   string `json:"journal_path"`
	DryRun        bool   `json:"dry_run,omitempty"`
	ArchivePath   string `json:"archive_path,omitempty"`
	ArchiveSHA256 string `json:"archive_sha256,omitempty"`
	StartedAt     string `json:"started_at,omitempty"`
	Targets       int    `json:"targets"`
	HasConfig     bool   `json:"has_config,omitempty"`
	CreatedDirs   int    `json:"created_dirs,omitempty"`
}

// RestoreJournal 是恢复切换事务日志（崩溃后可 rollback/recover）。
type RestoreJournal struct {
	Format        string          `json:"format"`
	StartedAt     string          `json:"started_at"`
	ArchivePath   string          `json:"archive_path"`
	ArchiveSHA256 string          `json:"archive_sha256,omitempty"`
	Targets       []JournalTarget `json:"targets"`
	Config        *JournalFile    `json:"config,omitempty"`
	// CreatedDirs 记录本次恢复为 staging/target/config 父目录新建的空目录（由浅到深）；
	// 失败回滚/崩溃恢复时按逆序仅删除仍为空的目录，避免遗留空父目录。
	CreatedDirs []string `json:"created_dirs,omitempty"`
}

// JournalTarget 是单个物理 root 的切换状态。
type JournalTarget struct {
	RootID        string `json:"root_id"`
	Target        string `json:"target"`
	Staging       string `json:"staging"`
	PreRestore    string `json:"pre_restore,omitempty"`
	TargetExisted bool   `json:"target_existed"`
	State         string `json:"state"`
}

// JournalFile 是配置文件切换状态。
type JournalFile struct {
	Target     string `json:"target"`
	Staging    string `json:"staging"`
	PreRestore string `json:"pre_restore,omitempty"`
	Existed    bool   `json:"existed"`
	State      string `json:"state"`
}

// RestoreReport 是恢复成功报告。
type RestoreReport struct {
	JournalPath            string            `json:"journal_path"`
	ArchivePath            string            `json:"archive_path"`
	Profile                Profile           `json:"profile"`
	Roots                  []RestoreRoot     `json:"roots"`
	ConfigOut              string            `json:"config_out,omitempty"`
	VolumeRecordsRewritten int               `json:"volume_records_rewritten"`
	PreRestoreBackups      []string          `json:"pre_restore_backups,omitempty"`
	PrunedPreRestore       []string          `json:"pruned_pre_restore_backups,omitempty"`
	ArchiveSHA256          string            `json:"archive_sha256,omitempty"`
	PathsOut               string            `json:"paths_out,omitempty"`
	PathVariables          map[string]string `json:"path_variables,omitempty"`
	Stats                  ManifestStats     `json:"stats"`
	Warnings               []string          `json:"warnings,omitempty"`
}

func writeRestoreJournal(path string, j *RestoreJournal) error {
	return writeRestoreJournalWithHooks(path, j, restoreHooks{})
}

func writeRestoreJournalWithHooks(path string, j *RestoreJournal, hooks restoreHooks) error {
	data, err := json.MarshalIndent(j, "", "  ")
	if err != nil {
		return fmt.Errorf("databackup: 序列化 restore journal 失败: %w", err)
	}
	dir := filepath.Dir(path)
	if mkErr := os.MkdirAll(dir, 0o700); mkErr != nil {
		return fmt.Errorf("databackup: 创建 journal 目录失败: %w", mkErr)
	}
	if werr := writeRestoreFileWithHooks(path, data, 0o600, hooks); werr != nil {
		return fmt.Errorf("databackup: 写 restore journal 失败: %w", werr)
	}
	return nil
}

func readRestoreJournal(path string) (*RestoreJournal, error) {
	data, err := readRestoreJournalBytes(path)
	if err != nil {
		return nil, err
	}
	var j RestoreJournal
	if err := json.Unmarshal(data, &j); err != nil {
		return nil, fmt.Errorf("databackup: 解析 restore journal: %w", err)
	}
	if j.Format != RestoreJournalFormat {
		return nil, fmt.Errorf("databackup: 不支持的 restore journal 格式 %q", j.Format)
	}
	if err := validateRestoreJournalLimits(&j); err != nil {
		return nil, err
	}
	seenRoots := make(map[string]struct{}, len(j.Targets))
	for i := range j.Targets {
		if err := validateJournalTargetPaths(&j.Targets[i]); err != nil {
			return nil, err
		}
		if _, dup := seenRoots[j.Targets[i].RootID]; dup {
			return nil, fmt.Errorf("databackup: restore journal 重复 root_id %q", j.Targets[i].RootID)
		}
		seenRoots[j.Targets[i].RootID] = struct{}{}
	}
	if j.Config != nil {
		if err := validateJournalConfigPaths(j.Config); err != nil {
			return nil, err
		}
	}
	if err := validateJournalPathUniqueness(&j); err != nil {
		return nil, err
	}
	if err := validateJournalStates(&j); err != nil {
		return nil, err
	}
	if err := validateJournalCreatedDirs(&j); err != nil {
		return nil, err
	}
	return &j, nil
}

func readRestoreJournalBytes(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("databackup: 读取 restore journal %q 失败: %w", path, err)
	}
	data, rerr := io.ReadAll(io.LimitReader(f, maxRestoreJournalBytes+1))
	cerr := f.Close()
	if rerr != nil {
		return nil, fmt.Errorf("databackup: 读取 restore journal %q 失败: %w", path, rerr)
	}
	if cerr != nil {
		return nil, fmt.Errorf("databackup: 关闭 restore journal %q 失败: %w", path, cerr)
	}
	if len(data) > maxRestoreJournalBytes {
		return nil, fmt.Errorf("databackup: restore journal 过大（超过 %d 字节）", maxRestoreJournalBytes)
	}
	return data, nil
}

func validateRestoreJournalLimits(j *RestoreJournal) error {
	if len(j.Targets) > maxRestoreJournalTargets {
		return fmt.Errorf("databackup: restore journal 目标数量过多（%d > %d）", len(j.Targets), maxRestoreJournalTargets)
	}
	if len(j.CreatedDirs) > maxRestoreJournalCreatedDirs {
		return fmt.Errorf("databackup: restore journal created_dirs 数量过多（%d > %d）", len(j.CreatedDirs), maxRestoreJournalCreatedDirs)
	}
	return nil
}

func validateJournalStates(j *RestoreJournal) error {
	for i := range j.Targets {
		if !validJournalState(j.Targets[i].State) {
			return fmt.Errorf("databackup: restore journal target[%d] 未知 state %q", i, j.Targets[i].State)
		}
	}
	if j.Config != nil && !validJournalState(j.Config.State) {
		return fmt.Errorf("databackup: restore journal config 未知 state %q", j.Config.State)
	}
	return nil
}

func validJournalState(state string) bool {
	switch state {
	case "", JournalStateStaged, JournalStateOldMoved, JournalStatePromoted, JournalStateRolledBack:
		return true
	default:
		return false
	}
}

func validateJournalCreatedDirs(j *RestoreJournal) error {
	if len(j.CreatedDirs) == 0 {
		return nil
	}
	parents, blocked := collectJournalCreatedDirAnchors(j)
	seen := make(map[string]struct{}, len(j.CreatedDirs))
	for _, p := range j.CreatedDirs {
		if err := validateOneCreatedDir(p, parents, blocked, seen); err != nil {
			return err
		}
	}
	return nil
}

func collectJournalCreatedDirAnchors(j *RestoreJournal) (parents, blocked []string) {
	for i := range j.Targets {
		t := &j.Targets[i]
		parents = append(parents, filepath.Dir(t.Target))
		blocked = append(blocked, t.Target, t.Staging, t.PreRestore)
	}
	if j.Config != nil {
		parents = append(parents, filepath.Dir(j.Config.Target))
		blocked = append(blocked, j.Config.Target, j.Config.Staging, j.Config.PreRestore)
	}
	return parents, blocked
}

func validateOneCreatedDir(p string, parents, blocked []string, seen map[string]struct{}) error {
	if !validJournalAbsPath(p) || isFilesystemRoot(p) {
		return fmt.Errorf("databackup: restore journal created_dirs 路径非法: %q", p)
	}
	if _, dup := seen[p]; dup {
		return fmt.Errorf("databackup: restore journal created_dirs 重复: %q", p)
	}
	seen[p] = struct{}{}
	for _, b := range blocked {
		if b != "" && p == filepath.Clean(b) {
			return fmt.Errorf("databackup: restore journal created_dirs 与目标/切换路径冲突: %q", p)
		}
	}
	for _, parent := range parents {
		if _, ok := pathWithin(parent, p); ok {
			return nil
		}
	}
	return fmt.Errorf("databackup: restore journal created_dirs 非目标父目录祖先: %q", p)
}

// ensureRestoreDir 创建目录并记录本次新建的空目录（由浅到深），供失败回滚清理。
func ensureRestoreDir(j *RestoreJournal, dir string) error {
	dir = filepath.Clean(dir)
	var missing []string
	cur := dir
	for {
		if _, err := os.Stat(cur); err == nil {
			break
		} else if !os.IsNotExist(err) {
			return err
		}
		missing = append(missing, cur)
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	for _, m := range slices.Backward(missing) {
		j.CreatedDirs = append(j.CreatedDirs, m)
	}
	return os.MkdirAll(dir, 0o755)
}

// cleanupCreatedRestoreDirs 逆序删除仍为空的本次新建父目录（非空或被替换则保留）。
func cleanupCreatedRestoreDirs(j *RestoreJournal) error {
	var errs []error
	for _, p := range slices.Backward(j.CreatedDirs) {
		fi, err := os.Lstat(p)
		if err != nil {
			if !os.IsNotExist(err) {
				errs = append(errs, fmt.Errorf("databackup: 检查新建父目录 %q 失败: %w", p, err))
			}
			continue
		}
		if !fi.IsDir() {
			continue
		}
		entries, rerr := os.ReadDir(p)
		if rerr != nil {
			errs = append(errs, fmt.Errorf("databackup: 检查新建父目录 %q 内容失败: %w", p, rerr))
			continue
		}
		if len(entries) != 0 {
			continue
		}
		if rerr := os.Remove(p); rerr != nil && !os.IsNotExist(rerr) {
			errs = append(errs, fmt.Errorf("databackup: 清理新建父目录 %q 失败: %w", p, rerr))
		}
	}
	return errors.Join(errs...)
}

func validateJournalTargetPaths(t *JournalTarget) error {
	if t.RootID == "" || !validJournalAbsPath(t.Target) || !validJournalAbsPath(t.Staging) ||
		(t.PreRestore != "" && !validJournalAbsPath(t.PreRestore)) {
		return fmt.Errorf("databackup: restore journal target 路径非法: %+v", t)
	}
	if isFilesystemRoot(t.Target) || t.Staging == t.Target ||
		filepath.Dir(t.Staging) != filepath.Dir(t.Target) ||
		!strings.HasPrefix(filepath.Base(t.Staging), ".sproxy-restore-") {
		return fmt.Errorf("databackup: restore journal staging 路径结构非法: %+v", t)
	}
	if t.PreRestore != "" && (t.PreRestore == t.Target || t.PreRestore == t.Staging ||
		filepath.Dir(t.PreRestore) != filepath.Dir(t.Target) ||
		!strings.HasPrefix(filepath.Base(t.PreRestore), filepath.Base(t.Target)+".pre-restore-")) {
		return fmt.Errorf("databackup: restore journal pre_restore 路径结构非法: %+v", t)
	}
	return nil
}

func validateJournalConfigPaths(f *JournalFile) error {
	if !validJournalAbsPath(f.Target) || !validJournalAbsPath(f.Staging) ||
		(f.PreRestore != "" && !validJournalAbsPath(f.PreRestore)) {
		return fmt.Errorf("databackup: restore journal config 路径非法: %+v", f)
	}
	if isFilesystemRoot(f.Target) || f.Staging == f.Target ||
		filepath.Dir(f.Staging) != filepath.Dir(f.Target) ||
		!strings.HasPrefix(filepath.Base(f.Staging), ".sproxy-restore-config-") {
		return fmt.Errorf("databackup: restore journal config staging 路径结构非法: %+v", f)
	}
	if f.PreRestore != "" && (f.PreRestore == f.Target || f.PreRestore == f.Staging ||
		filepath.Dir(f.PreRestore) != filepath.Dir(f.Target) ||
		!strings.HasPrefix(filepath.Base(f.PreRestore), filepath.Base(f.Target)+".pre-restore-")) {
		return fmt.Errorf("databackup: restore journal config pre_restore 路径结构非法: %+v", f)
	}
	return nil
}

type journalPathClaim struct {
	path  string
	label string
}

func journalPathClaims(j *RestoreJournal) []journalPathClaim {
	claims := make([]journalPathClaim, 0, len(j.Targets)*3+3)
	for i := range j.Targets {
		t := &j.Targets[i]
		prefix := fmt.Sprintf("target[%d](root_id=%s).", i, t.RootID)
		claims = append(claims,
			journalPathClaim{path: t.Target, label: prefix + "target"},
			journalPathClaim{path: t.Staging, label: prefix + "staging"},
			journalPathClaim{path: t.PreRestore, label: prefix + "pre_restore"},
		)
	}
	if j.Config != nil {
		claims = append(claims,
			journalPathClaim{path: j.Config.Target, label: "config.target"},
			journalPathClaim{path: j.Config.Staging, label: "config.staging"},
			journalPathClaim{path: j.Config.PreRestore, label: "config.pre_restore"},
		)
	}
	return claims
}

func validateJournalPathUniqueness(j *RestoreJournal) error {
	claims := journalPathClaims(j)
	seen := make(map[string]string, len(claims))
	accepted := make([]journalPathClaim, 0, len(claims))
	for _, c := range claims {
		if c.path == "" {
			continue
		}
		if prev, dup := seen[c.path]; dup {
			return fmt.Errorf("databackup: restore journal 路径冲突（%s 与 %s 指向同一路径 %q）", prev, c.label, c.path)
		}
		if err := checkJournalPathOverlap(accepted, c); err != nil {
			return err
		}
		seen[c.path] = c.label
		accepted = append(accepted, c)
	}
	return nil
}

func checkJournalPathOverlap(accepted []journalPathClaim, cur journalPathClaim) error {
	for _, prev := range accepted {
		if pathOverlaps(prev.path, cur.path) {
			return fmt.Errorf("databackup: restore journal 路径重叠（%s=%q 与 %s=%q 互相包含）", prev.label, prev.path, cur.label, cur.path)
		}
	}
	return nil
}

func validJournalAbsPath(p string) bool {
	return p != "" && filepath.IsAbs(p) && p == filepath.Clean(p)
}

func isFilesystemRoot(p string) bool {
	return filepath.Dir(p) == p
}

// rollbackRestoreJournal 逆序撤销已发生的切换，清理 staging 并恢复 pre-restore 备份。
func rollbackRestoreJournal(j *RestoreJournal) error {
	return rollbackRestoreJournalWithHooks(j, restoreHooks{})
}

func rollbackRestoreJournalWithHooks(j *RestoreJournal, hooks restoreHooks) error {
	if j == nil {
		return nil
	}
	var errs []error
	if j.Config != nil {
		if err := rollbackJournalFileWithHooks(j.Config, hooks); err != nil {
			errs = append(errs, err)
		}
	}
	for i := len(j.Targets) - 1; i >= 0; i-- {
		if err := rollbackJournalTargetWithHooks(&j.Targets[i], hooks); err != nil {
			errs = append(errs, err)
		}
	}
	if err := cleanupCreatedRestoreDirs(j); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func rollbackJournalTarget(t *JournalTarget) error {
	return rollbackJournalTargetWithHooks(t, restoreHooks{})
}

func rollbackJournalTargetWithHooks(t *JournalTarget, hooks restoreHooks) error {
	if t == nil {
		return nil
	}
	switch t.State {
	case JournalStateStaged:
		if err := removeDirIfSet(t.Staging, "staging"); err != nil {
			return err
		}
	case JournalStateOldMoved:
		if err := restorePreRestoreWithHooks(t.Target, t.PreRestore, hooks); err != nil {
			return err
		}
		if err := removeDirIfSet(t.Staging, "staging"); err != nil {
			return err
		}
	case JournalStatePromoted:
		if err := removeDirIfSet(t.Target, "新目标"); err != nil {
			return err
		}
		if err := removeDirIfSet(t.Staging, "staging"); err != nil {
			return err
		}
		if err := restorePreRestoreWithHooks(t.Target, t.PreRestore, hooks); err != nil {
			return err
		}
	case "", JournalStateRolledBack:
		return nil
	default:
		return fmt.Errorf("databackup: 未知 journal state %q", t.State)
	}
	t.State = JournalStateRolledBack
	return nil
}

func rollbackJournalFileWithHooks(f *JournalFile, hooks restoreHooks) error {
	if f == nil {
		return nil
	}
	switch f.State {
	case JournalStateStaged, JournalStateOldMoved:
		if f.State == JournalStateOldMoved {
			if err := restorePreRestoreWithHooks(f.Target, f.PreRestore, hooks); err != nil {
				return err
			}
		}
		if err := removeFileIfSet(f.Staging, "config staging"); err != nil {
			return err
		}
	case JournalStatePromoted:
		if err := removeFileIfSet(f.Target, "新配置"); err != nil {
			return err
		}
		if err := removeFileIfSet(f.Staging, "config staging"); err != nil {
			return err
		}
		if err := restorePreRestoreWithHooks(f.Target, f.PreRestore, hooks); err != nil {
			return err
		}
	case "", JournalStateRolledBack:
		return nil
	default:
		return fmt.Errorf("databackup: 未知 journal state %q", f.State)
	}
	f.State = JournalStateRolledBack
	return nil
}

func removeDirIfSet(path, label string) error {
	if path == "" {
		return nil
	}
	if err := makeTreeWritable(path); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("databackup: 清理%s %q 前解除只读失败: %w", label, path, err)
	}
	if err := os.RemoveAll(path); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("databackup: 清理%s %q 失败: %w", label, path, err)
	}
	return nil
}

// makeTreeWritable 在删除只读目录树（恢复后可能保留 0555/0444）前先恢复 owner 写权限；
// 使用 os.Root 做 containment，且不跟随符号链接，避免影响恢复目标之外的文件。
func makeTreeWritable(rootPath string) error {
	fi, err := os.Lstat(rootPath)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return nil
	}
	rt, err := os.OpenRoot(rootPath)
	if err != nil {
		return err
	}
	defer func() { _ = rt.Close() }()
	if err := rt.Chmod(".", 0o700); err != nil {
		return err
	}
	return makeRootTreeWritable(rt, ".")
}

func makeRootTreeWritable(rt *os.Root, dir string) error {
	f, err := rt.Open(filepath.FromSlash(dir))
	if err != nil {
		return err
	}
	entries, rerr := f.ReadDir(-1)
	_ = f.Close()
	if rerr != nil {
		return rerr
	}
	for _, e := range entries {
		relFS := path.Join(dir, e.Name())
		relOS := filepath.FromSlash(relFS)
		if e.Type()&os.ModeSymlink != 0 {
			continue
		}
		if e.IsDir() {
			if err := rt.Chmod(relOS, 0o700); err != nil {
				return err
			}
			if err := makeRootTreeWritable(rt, relFS); err != nil {
				return err
			}
			continue
		}
		_ = rt.Chmod(relOS, 0o600)
	}
	return nil
}

func removeFileIfSet(path, label string) error {
	if path == "" {
		return nil
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("databackup: 清理%s %q 失败: %w", label, path, err)
	}
	return nil
}

func restorePreRestoreWithHooks(target, preRestore string, hooks restoreHooks) error {
	if preRestore == "" {
		return nil
	}
	if _, err := os.Stat(preRestore); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("databackup: 检查 pre-restore 备份 %q 失败: %w", preRestore, err)
	}
	if err := renameRestorePath(preRestore, target, hooks); err != nil {
		return fmt.Errorf("databackup: 恢复 pre-restore 备份 %q -> %q 失败: %w", preRestore, target, err)
	}
	return nil
}

func validateRestoreJournalFile(path string) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("databackup: 检查 restore journal %q 失败: %w", path, err)
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("databackup: restore journal 必须是普通文件（拒绝符号链接/目录）: %s", path)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("databackup: restore journal 权限过宽（要求 0600）: %s", path)
	}
	return nil
}

// RecoverRestoreJournal 读取 journal 并执行回滚清理（restore recover CLI 入口）。
func RecoverRestoreJournal(journalPath string) error {
	_, err := RecoverRestoreJournalWithOptions(journalPath, RecoverOptions{})
	return err
}

// RecoverRestoreJournalWithOptions 支持 DryRun 只读预演 journal 回滚内容。
func RecoverRestoreJournalWithOptions(journalPath string, opts RecoverOptions) (*RecoverReport, error) {
	if err := validateRestoreJournalFile(journalPath); err != nil {
		return nil, err
	}
	j, err := readRestoreJournal(journalPath)
	if err != nil {
		return nil, err
	}
	report := &RecoverReport{
		JournalPath: journalPath, DryRun: opts.DryRun, ArchivePath: j.ArchivePath,
		ArchiveSHA256: j.ArchiveSHA256, StartedAt: j.StartedAt,
		Targets: len(j.Targets), HasConfig: j.Config != nil, CreatedDirs: len(j.CreatedDirs),
	}
	if opts.DryRun {
		return report, nil
	}
	locks, err := acquireRestoreLocks(restoreJournalLockPaths(journalPath, j))
	if err != nil {
		return nil, err
	}
	defer releaseRestoreLocks(locks)
	// 持锁后重新读取，避免等锁期间 journal 已被其它恢复进程更新/删除。
	j, err = readRestoreJournal(journalPath)
	if err != nil {
		return nil, err
	}
	report.Targets = len(j.Targets)
	report.HasConfig = j.Config != nil
	if err := rollbackRestoreJournal(j); err != nil {
		_ = writeRestoreJournal(journalPath, j)
		return nil, fmt.Errorf("databackup: journal 回滚失败（保留 journal 供人工处理）: %w", err)
	}
	if err := os.Remove(journalPath); err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("databackup: 删除已回滚 journal 失败: %w", err)
	}
	return report, nil
}

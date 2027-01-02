// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/cocomhub/sproxy/pkg/leader"
	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/server/databackup"
	"github.com/spf13/cobra"
)

type backupPlanOptions struct {
	Profile               string
	ExternalStateSnapshot string
	CacheScope            string
	IncludeExternalFiles  bool
	JSON                  bool
}

type backupCreateOptions struct {
	Profile               string
	Output                string
	CacheScope            string
	Offline               bool
	AllowPlaintext        bool
	AcceptExternalState   bool
	ExternalStateSnapshot string
	EncryptKeyFile        string
	IncludeExternalFiles  bool
	JSON                  bool
	Progress              bool
	ProgressOut           io.Writer
	Verify                bool
}

type backupVerifyOptions struct {
	Archive        string
	SHA256         string
	AllowNoSHA256  bool
	EncryptKeyFile string
	JSON           bool
	Progress       bool
	ProgressOut    io.Writer
}

func newCmdBackup() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "backup",
		Short: "离线数据备份（计划/创建/校验；归档为流式 tar.gz + manifest + sha256 sidecar）",
		// 不走根服务 Provider 预加载：backup 自己读原始配置（不应用 env/flag 覆盖；避免把运行态覆盖固化）。
		PersistentPreRunE: func(*cobra.Command, []string) error { return nil },
	}
	cmd.AddCommand(newCmdBackupPlan(), newCmdBackupCreate(), newCmdBackupVerify())
	return cmd
}

func newCmdBackupPlan() *cobra.Command {
	opts := backupPlanOptions{}
	cmd := &cobra.Command{
		Use:          "plan",
		Short:        "输出备份计划（root 图、排除项、外部依赖；只读）",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runBackupPlan(cfgFile, opts, cmd.OutOrStdout())
		},
	}
	cmd.Flags().StringVar(&opts.Profile, "profile", string(databackup.ProfileFull), "备份范围：full|meta|config")
	cmd.Flags().StringVar(&opts.ExternalStateSnapshot, "external-state-snapshot", "", "外部 StateStore/集群状态快照目录（如 mongodump 输出目录；纳入归档并豁免 state_store 阻断项）")
	cmd.Flags().StringVar(&opts.CacheScope, "cache-scope", string(databackup.CacheScopeFull), "缓存池归档范围：full（全部）|pending（仅 awaiting_upload 唯一副本）|config（仅配置/状态）")
	cmd.Flags().BoolVar(&opts.IncludeExternalFiles, "include-external-files", false, "在计划中列出将纳入的外部文件（与 backup create 对齐）")
	cmd.Flags().BoolVar(&opts.JSON, "json", false, "JSON 输出")
	return cmd
}

func newCmdBackupCreate() *cobra.Command {
	opts := backupCreateOptions{}
	cmd := &cobra.Command{
		Use:          "create",
		Short:        "创建离线备份归档（要求服务已停止：--offline + 进程锁）",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if opts.Progress && opts.ProgressOut == nil {
				opts.ProgressOut = cmd.ErrOrStderr()
			}
			return runBackupCreate(cmd.Context(), cfgFile, opts, cmd.OutOrStdout())
		},
	}
	cmd.Flags().StringVar(&opts.Profile, "profile", string(databackup.ProfileFull), "备份范围：full|meta|config")
	cmd.Flags().StringVar(&opts.Output, "output", "", "归档输出路径（不得位于任何被备份 root 内）")
	cmd.Flags().BoolVar(&opts.Offline, "offline", false, "确认服务已停止（配合存储根进程锁校验）")
	cmd.Flags().BoolVar(&opts.AllowPlaintext, "allow-plaintext", false, "显式允许未加密归档（0600 权限）；生产备份建议使用 --encrypt-key-file")
	cmd.Flags().BoolVar(&opts.AcceptExternalState, "accept-external-state", false, "确认外部 StateStore/集群状态已独立快照（仅豁免 full 备份阻断项）")
	cmd.Flags().StringVar(&opts.ExternalStateSnapshot, "external-state-snapshot", "", "外部 StateStore/集群状态快照目录（纳入归档并豁免 state_store 阻断项）")
	cmd.Flags().StringVar(&opts.EncryptKeyFile, "encrypt-key-file", "", "32B 原始 AES-256 归档加密密钥文件（0600，须在备份 root 外；替代 --allow-plaintext）")
	cmd.Flags().StringVar(&opts.CacheScope, "cache-scope", string(databackup.CacheScopeFull), "缓存池归档范围：full（全部）|pending（仅 awaiting_upload 唯一副本）|config（仅配置/状态）")
	cmd.Flags().BoolVar(&opts.IncludeExternalFiles, "include-external-files", false, "将 TLS/密钥/Hub/卷密钥等外部文件复制纳入归档（恢复需映射 external_files root）")
	cmd.Flags().BoolVar(&opts.Progress, "progress", false, "向 stderr 输出进度（节流约 1s；不污染 --json stdout）")
	cmd.Flags().BoolVar(&opts.Verify, "verify", false, "归档提交后立即完整校验内容与 sha256（大归档会多读一遍；默认关闭）")
	cmd.Flags().BoolVar(&opts.JSON, "json", false, "JSON 输出摘要")
	return cmd
}

func newCmdBackupVerify() *cobra.Command {
	opts := backupVerifyOptions{}
	cmd := &cobra.Command{
		Use:          "verify",
		Short:        "校验备份归档（sha256 sidecar/显式期望摘要 + manifest/条目哈希）",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if opts.Progress && opts.ProgressOut == nil {
				opts.ProgressOut = cmd.ErrOrStderr()
			}
			return runBackupVerify(opts, cmd.OutOrStdout())
		},
	}
	cmd.Flags().StringVar(&opts.Archive, "archive", "", "备份归档路径")
	cmd.Flags().StringVar(&opts.SHA256, "sha256", "", "显式期望的归档 sha256（优先于 sidecar）")
	cmd.Flags().BoolVar(&opts.AllowNoSHA256, "allow-no-sha256", false, "无 sidecar/期望摘要时仍允许仅校验归档内容")
	cmd.Flags().StringVar(&opts.EncryptKeyFile, "encrypt-key-file", "", "加密归档的 32B 原始 AES-256 密钥文件")
	cmd.Flags().BoolVar(&opts.Progress, "progress", false, "向 stderr 输出进度（节流约 1s；不污染 --json stdout）")
	cmd.Flags().BoolVar(&opts.JSON, "json", false, "JSON 输出报告")
	return cmd
}

func runBackupPlan(configPath string, opts backupPlanOptions, out io.Writer) (retErr error) {
	defer func() { emitCLIJSONErrorIf(opts.JSON, out, retErr) }()
	cfg, err := config.LoadConfig(configPath)
	if err != nil {
		return err
	}
	plan, err := databackup.BuildPlanWithOptions(cfg, databackup.Profile(opts.Profile), databackup.PlanOptions{
		ExternalStateSnapshot: opts.ExternalStateSnapshot,
		CacheScope:            databackup.CacheScope(opts.CacheScope),
	})
	if err != nil {
		return err
	}
	if opts.IncludeExternalFiles {
		specs, warnings, cerr := databackup.CollectExternalFiles(cfg, plan)
		if cerr != nil {
			return cerr
		}
		plan.ExternalFiles = specs
		plan.Warnings = append(plan.Warnings, warnings...)
	}
	if opts.JSON {
		return json.NewEncoder(out).Encode(plan)
	}
	printBackupPlan(out, plan)
	return nil
}

func validateBackupCreateOptions(opts backupCreateOptions) error {
	if strings.TrimSpace(opts.Output) == "" {
		return errors.New("--output 必填")
	}
	if !opts.Offline {
		return errors.New("backup create 需要显式 --offline（确认服务已停止；进程锁仍会校验）")
	}
	if opts.AllowPlaintext && opts.EncryptKeyFile != "" {
		return errors.New("--allow-plaintext 与 --encrypt-key-file 不能同时使用")
	}
	if !opts.AllowPlaintext && opts.EncryptKeyFile == "" {
		return errors.New("归档包含配置/数据：请用 --encrypt-key-file 加密，或显式 --allow-plaintext（未加密归档权限 0600）")
	}
	return nil
}

func acquireBackupCreateLock(cfg *config.Config, profile databackup.Profile) (*leader.FileLock, error) {
	if profile == databackup.ProfileConfig {
		if err := checkStorageTargetStopped(cfg.StorageRoot); err != nil {
			return nil, err
		}
		return nil, nil // config 归档不动数据根；锁文件不存在时亦不创建 .__locks 污染存储根
	}
	if !dirExistsCLI(cfg.StorageRoot) {
		return nil, fmt.Errorf("storage_root 不存在或不是目录: %s", cfg.StorageRoot)
	}
	return acquireServerProcessLock(cfg.StorageRoot)
}

func loadBackupCreateKey(plan *databackup.Plan, keyFile string) ([]byte, error) {
	if keyFile == "" {
		return nil, nil
	}
	if err := plan.CheckPathOutsideRoots(keyFile, "加密密钥文件"); err != nil {
		return nil, err
	}
	return loadArchiveKey(keyFile)
}

func ensureBackupOutputAbsent(output string) error {
	cleaned := filepath.Clean(output)
	if _, err := os.Stat(cleaned); err == nil {
		return fmt.Errorf("输出文件已存在（拒绝覆盖）: %s", cleaned)
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("检查输出路径 %q: %w", cleaned, err)
	}
	return nil
}

func ensureBackupOutputPairAbsent(output string) error {
	if err := ensureBackupOutputAbsent(output); err != nil {
		return err
	}
	sidecar := filepath.Clean(output) + ".sha256"
	if _, err := os.Stat(sidecar); err == nil {
		return fmt.Errorf("摘要 sidecar 已存在（拒绝覆盖）: %s", sidecar)
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("检查摘要 sidecar 路径 %q: %w", sidecar, err)
	}
	return nil
}

func runBackupCreate(ctx context.Context, configPath string, opts backupCreateOptions, out io.Writer) (retErr error) {
	defer func() { emitCLIJSONErrorIf(opts.JSON, out, retErr) }()
	if err := validateBackupCreateOptions(opts); err != nil {
		return err
	}
	if err := ensureBackupOutputPairAbsent(opts.Output); err != nil {
		return err
	}
	rawCfg, err := os.ReadFile(configPath)
	if err != nil {
		return fmt.Errorf("读取配置 %q 失败（full/config 归档须包含配置）: %w", configPath, err)
	}
	cfg, err := config.LoadConfigBytesWithOptions(rawCfg, config.PathLoadOptions{ConfigDir: filepath.Dir(configPath)})
	if err != nil {
		return err
	}
	lock, err := acquireBackupCreateLock(cfg, databackup.Profile(opts.Profile))
	if err != nil {
		return fmt.Errorf("无法确认服务已停止: %w", err)
	}
	if lock != nil {
		defer func() { _ = lock.Release() }()
	}
	plan, err := databackup.BuildPlanWithOptions(cfg, databackup.Profile(opts.Profile), databackup.PlanOptions{
		ExternalStateSnapshot: opts.ExternalStateSnapshot,
		CacheScope:            databackup.CacheScope(opts.CacheScope),
	})
	if err != nil {
		return err
	}
	if oerr := plan.CheckOutputPath(opts.Output); oerr != nil {
		return oerr
	}
	key, err := loadBackupCreateKey(plan, opts.EncryptKeyFile)
	if err != nil {
		return err
	}
	cleanupExternal := func() {}
	if opts.IncludeExternalFiles {
		cleanupExternal, err = prepareExternalFilesForBackup(plan, cfg, opts.Output)
		if err != nil {
			return err
		}
	}
	defer cleanupExternal()
	var progressFn func(databackup.Progress)
	if opts.Progress {
		progressFn = newProgressReporter(opts.ProgressOut).report
	}
	archivePath, digest, manifest, err := writeBackupArchive(ctx, configPath, rawCfg, cfg, plan, opts.Output, opts.AcceptExternalState, key, progressFn)
	if err != nil {
		return err
	}
	if err := finalizeBackupArchive(archivePath, digest, key, opts.Verify, progressFn); err != nil {
		return err
	}
	return emitBackupCreateSummary(out, opts.JSON, archivePath, digest, plan, manifest)
}

func emitBackupCreateSummary(out io.Writer, jsonOut bool, archivePath, digest string, plan *databackup.Plan, manifest databackup.Manifest) error {
	stats := databackup.SummarizeManifest(manifest)
	var archiveBytes int64
	if fi, statErr := os.Stat(archivePath); statErr == nil {
		archiveBytes = fi.Size()
	}
	if jsonOut {
		m := map[string]any{
			"archive": archivePath, "sha256": digest, "profile": plan.Profile, "cache_scope": plan.CacheScope,
			"source_os": manifest.SourceOS, "created_at": manifest.CreatedAt,
			"archive_bytes": archiveBytes, "stats": stats,
		}
		if len(manifest.Warnings) > 0 {
			m["warnings"] = manifest.Warnings
		}
		return json.NewEncoder(out).Encode(m)
	}
	fmt.Fprintf(out, "备份完成：%s\nsha256：%s\n", archivePath, digest)
	fmt.Fprintf(out, "统计：entries=%d files=%d dirs=%d symlinks=%d hardlinks=%d total_bytes=%d archive_bytes=%d\n",
		stats.Entries, stats.Files, stats.Dirs, stats.Symlinks, stats.Hardlinks, stats.TotalBytes, archiveBytes)
	for _, w := range manifest.Warnings {
		fmt.Fprintf(out, "  warning: %s\n", w)
	}
	return nil
}

func finalizeBackupArchive(archivePath, digest string, key []byte, verify bool, progressFn func(databackup.Progress)) error {
	if verify {
		if verr := verifyCreatedBackupArchive(archivePath, key, digest, progressFn); verr != nil {
			return rollbackCommittedArchive(archivePath, fmt.Errorf("归档创建后自检失败: %w", verr))
		}
	}
	return commitBackupSidecar(archivePath, digest)
}

func verifyCreatedBackupArchive(archivePath string, key []byte, digest string, progressFn func(databackup.Progress)) error {
	_, _, err := databackup.VerifyArchiveFileWithOptions(archivePath, key, digest, databackup.VerifyOptions{Progress: progressFn})
	return err
}

func prepareExternalFilesForBackup(plan *databackup.Plan, cfg *config.Config, output string) (func(), error) {
	specs, warnings, err := databackup.CollectExternalFiles(cfg, plan)
	if err != nil {
		return nil, err
	}
	plan.Warnings = append(plan.Warnings, warnings...)
	if len(specs) == 0 {
		return func() {}, nil
	}
	dir := filepath.Dir(filepath.Clean(output))
	if derr := os.MkdirAll(dir, 0o700); derr != nil {
		return nil, fmt.Errorf("创建输出目录失败: %w", derr)
	}
	extDir, terr := os.MkdirTemp(dir, ".sproxy-backup-external-*")
	if terr != nil {
		return nil, fmt.Errorf("创建外部文件 staging 目录失败: %w", terr)
	}
	cleanup := func() { _ = os.RemoveAll(extDir) }
	if serr := databackup.StageExternalFiles(specs, extDir); serr != nil {
		cleanup()
		return nil, serr
	}
	canon, err := filepath.Abs(extDir)
	if err != nil {
		cleanup()
		return nil, err
	}
	if resolved, rerr := filepath.EvalSymlinks(canon); rerr == nil {
		canon = resolved
	}
	plan.ExternalFiles = specs
	plan.Roots = append(plan.Roots, databackup.RootSpec{
		ID: databackup.ExternalFilesRootID, Kind: databackup.RootExternalFiles, OriginalPath: canon, Exists: true,
	})
	return cleanup, nil
}

func writeBackupArchive(ctx context.Context, configPath string, rawCfg []byte, cfg *config.Config, plan *databackup.Plan, output string, acceptExternal bool, key []byte, progressFn func(databackup.Progress)) (string, string, databackup.Manifest, error) {
	output = filepath.Clean(output)
	if oerr := ensureBackupOutputAbsent(output); oerr != nil {
		return "", "", databackup.Manifest{}, oerr
	}
	dir := filepath.Dir(output)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", "", databackup.Manifest{}, fmt.Errorf("创建输出目录失败: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".sproxy-backup-*.tmp")
	if err != nil {
		return "", "", databackup.Manifest{}, fmt.Errorf("创建临时归档失败: %w", err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if cerr := tmp.Chmod(0o600); cerr != nil {
		_ = tmp.Close()
		return "", "", databackup.Manifest{}, cerr
	}
	h := sha256.New()
	workDir, _ := os.Getwd()
	dst := io.Writer(io.MultiWriter(tmp, h))
	var enc io.WriteCloser
	if len(key) > 0 {
		enc, err = databackup.NewArchiveEncryptWriter(key, dst)
		if err != nil {
			_ = tmp.Close()
			return "", "", databackup.Manifest{}, err
		}
		dst = enc
	}
	manifest, err := databackup.Create(ctx, plan, databackup.CreateOptions{
		ToolVersion: Version, WorkDir: workDir, ConfigVersion: cfg.ConfigVersion, ConfigPath: configPath, ConfigData: rawCfg,
		AcceptExternalState: acceptExternal, Progress: progressFn,
	}, dst)
	if err != nil {
		_ = tmp.Close()
		return "", "", databackup.Manifest{}, err
	}
	if enc != nil {
		if cerr := enc.Close(); cerr != nil {
			_ = tmp.Close()
			return "", "", databackup.Manifest{}, fmt.Errorf("加密归档收尾失败: %w", cerr)
		}
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return "", "", databackup.Manifest{}, fmt.Errorf("同步归档失败: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return "", "", databackup.Manifest{}, err
	}
	if err := commitBackupArchive(tmpName, output); err != nil {
		return "", "", databackup.Manifest{}, err
	}
	return output, hex.EncodeToString(h.Sum(nil)), manifest, nil
}

// commitBackupArchive 以不覆盖已存在目标的方式提交归档：优先硬链接原子占位（目标存在必失败），
// 不支持硬链接的文件系统在确认目标不存在后回落 rename。
func commitBackupArchive(tmpName, output string) error {
	if lerr := os.Link(tmpName, output); lerr == nil {
		if rerr := os.Remove(tmpName); rerr != nil && !os.IsNotExist(rerr) {
			return fmt.Errorf("提交归档后清理临时文件失败: %w", rerr)
		}
		return nil
	}
	if _, serr := os.Lstat(output); serr == nil {
		return fmt.Errorf("输出文件已存在（拒绝覆盖）: %s", output)
	} else if !os.IsNotExist(serr) {
		return fmt.Errorf("检查输出路径 %q: %w", output, serr)
	}
	if rerr := os.Rename(tmpName, output); rerr != nil {
		return fmt.Errorf("提交归档失败: %w", rerr)
	}
	return nil
}

func writeBackupSidecarTemp(archivePath, digest string) (string, error) {
	dir := filepath.Dir(archivePath)
	f, err := os.CreateTemp(dir, ".sproxy-backup-sidecar-*.tmp")
	if err != nil {
		return "", fmt.Errorf("创建 sidecar 临时文件失败: %w", err)
	}
	name := f.Name()
	cleanup := func() { _ = os.Remove(name) }
	if cerr := f.Chmod(0o600); cerr != nil {
		_ = f.Close()
		cleanup()
		return "", cerr
	}
	line := fmt.Sprintf("%s  %s\n", digest, filepath.Base(archivePath))
	if _, werr := f.WriteString(line); werr != nil {
		_ = f.Close()
		cleanup()
		return "", fmt.Errorf("写入 sidecar 临时文件失败: %w", werr)
	}
	if serr := f.Sync(); serr != nil {
		_ = f.Close()
		cleanup()
		return "", fmt.Errorf("同步 sidecar 临时文件失败: %w", serr)
	}
	if cerr := f.Close(); cerr != nil {
		cleanup()
		return "", cerr
	}
	return name, nil
}

func rollbackCommittedArchive(archivePath string, cause error) error {
	if rerr := os.Remove(archivePath); rerr != nil && !os.IsNotExist(rerr) {
		return fmt.Errorf("%w（清理已提交归档失败: %v）", cause, rerr)
	}
	return cause
}

func commitBackupSidecar(archivePath, digest string) error {
	tmp, err := writeBackupSidecarTemp(archivePath, digest)
	if err != nil {
		return rollbackCommittedArchive(archivePath, err)
	}
	defer func() { _ = os.Remove(tmp) }()
	if cerr := commitBackupArchive(tmp, archivePath+".sha256"); cerr != nil {
		return rollbackCommittedArchive(archivePath, fmt.Errorf("提交 sha256 sidecar 失败: %w", cerr))
	}
	return nil
}

func runBackupVerify(opts backupVerifyOptions, out io.Writer) (retErr error) {
	defer func() { emitCLIJSONErrorIf(opts.JSON, out, retErr) }()
	if strings.TrimSpace(opts.Archive) == "" {
		return errors.New("--archive 必填")
	}
	archive := filepath.Clean(opts.Archive)
	expectedSHA, err := expectedArchiveDigest(archive, opts.SHA256, opts.AllowNoSHA256)
	if err != nil {
		return err
	}
	key, err := loadArchiveKey(opts.EncryptKeyFile)
	if err != nil {
		return err
	}
	var progressFn func(databackup.Progress)
	if opts.Progress {
		progressFn = newProgressReporter(opts.ProgressOut).report
	}
	_, rep, err := databackup.VerifyArchiveFileWithOptions(archive, key, expectedSHA, databackup.VerifyOptions{Progress: progressFn})
	if err != nil {
		return err
	}
	if opts.JSON {
		return json.NewEncoder(out).Encode(rep)
	}
	fmt.Fprintf(out, "校验通过：%s（format=%s profile=%s entries=%d roots=%d）\n",
		archive, rep.Format, rep.Profile, rep.Entries, rep.Roots)
	if rep.ArchiveSHA256 != "" {
		fmt.Fprintf(out, "sha256：%s\n", rep.ArchiveSHA256)
	}
	fmt.Fprintf(out, "统计：entries=%d files=%d dirs=%d symlinks=%d hardlinks=%d total_bytes=%d archive_bytes=%d\n",
		rep.Stats.Entries, rep.Stats.Files, rep.Stats.Dirs, rep.Stats.Symlinks, rep.Stats.Hardlinks, rep.Stats.TotalBytes, rep.ArchiveBytes)
	for _, w := range rep.Warnings {
		fmt.Fprintf(out, "  warning: %s\n", w)
	}
	return nil
}

func expectedArchiveDigest(archive, expected string, allowNoSHA256 bool) (string, error) {
	expected = strings.TrimSpace(expected)
	if expected != "" {
		return expected, nil
	}
	sd, ok, err := databackup.ReadSHA256Sidecar(archive)
	if err != nil {
		return "", err
	}
	if ok {
		return sd, nil
	}
	if !allowNoSHA256 {
		return "", errors.New("缺少 sha256 sidecar（用 --sha256 指定期望摘要，或 --allow-no-sha256 降级仅校验内容）")
	}
	return "", nil
}

func printBackupPlan(out io.Writer, plan *databackup.Plan) {
	fmt.Fprintf(out, "备份计划：profile=%s storage_root=%s\n", plan.Profile, plan.StorageRoot)
	for _, r := range plan.Roots {
		extra := ""
		if r.CoveredBy != "" {
			extra = " covered_by=" + r.CoveredBy + " rel=" + r.RelativePath
		}
		if !r.Exists {
			extra += " (missing)"
		}
		fmt.Fprintf(out, "  root %s kind=%s path=%s%s\n", r.ID, r.Kind, r.OriginalPath, extra)
	}
	for _, d := range plan.ExternalDependencies {
		fmt.Fprintf(out, "  external %s %s path=%s required=%v %s\n", d.Type, d.Name, d.Path, d.Required, d.Detail)
	}
	if plan.MetaLayout != nil {
		fmt.Fprintf(out, "  meta-layout version_file=%s top_roots=%s owner_meta=%s excluded_buckets=%s\n",
			plan.MetaLayout.LayoutVersionFile,
			strings.Join(plan.MetaLayout.TopLevelRoots, ","),
			plan.MetaLayout.OwnerMetaSubdir,
			strings.Join(plan.MetaLayout.ExcludedBuckets, ","))
	}
	for _, w := range plan.Warnings {
		fmt.Fprintf(out, "  warning: %s\n", w)
	}
}

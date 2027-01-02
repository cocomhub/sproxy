// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/cocomhub/sproxy/pkg/leader"
	"github.com/cocomhub/sproxy/pkg/server/databackup"
	"github.com/spf13/cobra"
)

type restorePlanOptions struct {
	Archive        string
	TargetMap      []string
	TargetBase     string
	TargetOS       string
	PortableConfig bool
	PathsOut       string
	ConfigOut      string
	Journal        string
	Force          bool
	PreRestoreKeep int
	SHA256         string
	AllowNoSHA256  bool
	EncryptKeyFile string
	JSON           bool
	Progress       bool
	ProgressOut    io.Writer
}

type restoreApplyOptions struct {
	Archive        string
	TargetMap      []string
	TargetBase     string
	TargetOS       string
	PortableConfig bool
	PathsOut       string
	ConfigOut      string
	Journal        string
	Force          bool
	PreRestoreKeep int
	Offline        bool
	KeepUnknown    bool
	SHA256         string
	AllowNoSHA256  bool
	EncryptKeyFile string
	JSON           bool
	Progress       bool
	ProgressOut    io.Writer
}

type restoreRecoverOptions struct {
	Journal string
	DryRun  bool
	JSON    bool
}

func newCmdRestore() *cobra.Command {
	cmd := &cobra.Command{
		Use:               "restore",
		Short:             "离线备份恢复（计划/事务执行/崩溃恢复）",
		PersistentPreRunE: func(*cobra.Command, []string) error { return nil },
	}
	cmd.AddCommand(newCmdRestorePlan(), newCmdRestoreApply(), newCmdRestoreRecover())
	return cmd
}

func newCmdRestorePlan() *cobra.Command {
	opts := restorePlanOptions{}
	cmd := &cobra.Command{
		Use:          "plan",
		Short:        "校验归档并输出恢复计划（不写目标）",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if opts.Progress && opts.ProgressOut == nil {
				opts.ProgressOut = cmd.ErrOrStderr()
			}
			return runRestorePlan(opts, cmd.OutOrStdout())
		},
	}
	flags := cmd.Flags()
	flags.StringVar(&opts.Archive, "archive", "", "备份归档路径")
	flags.StringArrayVar(&opts.TargetMap, "target-map", nil, "物理 root 映射，格式 rootID=/new/path（可重复；如 storage=/new/data）")
	flags.StringVar(&opts.TargetBase, "target-base", "", "统一目标基目录（绝对路径）：为未显式 target-map 的 root 自动推导目标路径")
	flags.StringVar(&opts.TargetOS, "target-os", "", "恢复目标平台预检口径：linux|darwin|windows（空=当前平台）")
	flags.BoolVar(&opts.PortableConfig, "portable-config", false, "保留 base_dir/相对路径与单变量模板（需配合 --paths-out）")
	flags.StringVar(&opts.PathsOut, "paths-out", "", "portable-config 生成的新机器路径变量文件（绝对路径）")
	flags.StringVar(&opts.ConfigOut, "config-out", "", "恢复配置输出路径（归档含配置时必填）")
	flags.StringVar(&opts.Journal, "journal", "", "恢复 journal 路径（默认目标父目录 .sproxy-restore-journal.json）")
	flags.BoolVar(&opts.Force, "force", false, "允许覆盖已存在目标/配置（先备份为 .pre-restore-*）")
	flags.IntVar(&opts.PreRestoreKeep, "pre-restore-keep", 0, "成功恢复后每个目标保留最新 N 份 .pre-restore-* 备份（0=保留全部不清理）")
	flags.StringVar(&opts.SHA256, "sha256", "", "显式期望归档 sha256")
	flags.BoolVar(&opts.AllowNoSHA256, "allow-no-sha256", false, "无 sidecar/摘要时允许仅校验归档内容")
	flags.StringVar(&opts.EncryptKeyFile, "encrypt-key-file", "", "加密归档的 32B 原始 AES-256 密钥文件")
	flags.BoolVar(&opts.Progress, "progress", false, "向 stderr 输出校验进度（节流约 1s；不污染 --json stdout）")
	flags.BoolVar(&opts.JSON, "json", false, "JSON 输出")
	return cmd
}

func newCmdRestoreApply() *cobra.Command {
	opts := restoreApplyOptions{}
	cmd := &cobra.Command{
		Use:          "apply",
		Short:        "离线执行恢复（staging + journal 事务；失败自动回滚）",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if opts.Progress && opts.ProgressOut == nil {
				opts.ProgressOut = cmd.ErrOrStderr()
			}
			return runRestoreApply(cmd.Context(), opts, cmd.OutOrStdout())
		},
	}
	flags := cmd.Flags()
	flags.StringVar(&opts.Archive, "archive", "", "备份归档路径")
	flags.StringArrayVar(&opts.TargetMap, "target-map", nil, "物理 root 映射，格式 rootID=/new/path（可重复）")
	flags.StringVar(&opts.TargetBase, "target-base", "", "统一目标基目录（绝对路径）：为未显式 target-map 的 root 自动推导目标路径")
	flags.StringVar(&opts.TargetOS, "target-os", "", "恢复目标平台预检口径：linux|darwin|windows（空=当前平台）")
	flags.BoolVar(&opts.PortableConfig, "portable-config", false, "保留 base_dir/相对路径与单变量模板（需配合 --paths-out）")
	flags.StringVar(&opts.PathsOut, "paths-out", "", "portable-config 生成的新机器路径变量文件（绝对路径）")
	flags.StringVar(&opts.ConfigOut, "config-out", "", "恢复配置输出路径（归档含配置时必填）")
	flags.StringVar(&opts.Journal, "journal", "", "恢复 journal 路径")
	flags.BoolVar(&opts.Force, "force", false, "允许覆盖已存在目标/配置（先备份为 .pre-restore-*）")
	flags.IntVar(&opts.PreRestoreKeep, "pre-restore-keep", 0, "成功恢复后每个目标保留最新 N 份 .pre-restore-* 备份（0=保留全部不清理）")
	flags.BoolVar(&opts.Offline, "offline", false, "确认服务已停止（必需）")
	flags.BoolVar(&opts.KeepUnknown, "keep-unknown", false, "恢复配置时保留未知键（默认拒绝）")
	flags.StringVar(&opts.SHA256, "sha256", "", "显式期望归档 sha256")
	flags.BoolVar(&opts.AllowNoSHA256, "allow-no-sha256", false, "无 sidecar/摘要时允许仅校验归档内容")
	flags.StringVar(&opts.EncryptKeyFile, "encrypt-key-file", "", "加密归档的 32B 原始 AES-256 密钥文件")
	flags.BoolVar(&opts.Progress, "progress", false, "向 stderr 输出进度（节流约 1s；不污染 --json stdout）")
	flags.BoolVar(&opts.JSON, "json", false, "JSON 输出")
	return cmd
}

func newCmdRestoreRecover() *cobra.Command {
	opts := restoreRecoverOptions{}
	cmd := &cobra.Command{
		Use:          "recover",
		Short:        "按未完成的 restore journal 回滚/清理（崩溃恢复）",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runRestoreRecover(opts, cmd.OutOrStdout())
		},
	}
	cmd.Flags().StringVar(&opts.Journal, "journal", "", "restore journal 路径")
	cmd.Flags().BoolVar(&opts.DryRun, "dry-run", false, "仅校验并预演 journal（不修改目标/staging/journal）")
	cmd.Flags().BoolVar(&opts.JSON, "json", false, "JSON 输出")
	return cmd
}

func runRestorePlan(opts restorePlanOptions, out io.Writer) (retErr error) {
	defer func() { emitCLIJSONErrorIf(opts.JSON, out, retErr) }()
	plan, err := buildCLIRestorePlan(opts)
	if err != nil {
		return err
	}
	if opts.JSON {
		return json.NewEncoder(out).Encode(plan)
	}
	printRestorePlan(out, plan)
	return nil
}

func buildCLIRestorePlan(opts restorePlanOptions) (*databackup.RestorePlan, error) {
	plan, _, err := buildCLIRestorePlanWithDigest(opts)
	return plan, err
}

func buildCLIRestorePlanWithDigest(opts restorePlanOptions) (*databackup.RestorePlan, string, error) {
	if strings.TrimSpace(opts.Archive) == "" {
		return nil, "", errors.New("--archive 必填")
	}
	archive := filepath.Clean(opts.Archive)
	expectedSHA, err := expectedArchiveDigest(archive, opts.SHA256, opts.AllowNoSHA256)
	if err != nil {
		return nil, "", err
	}
	key, err := loadArchiveKey(opts.EncryptKeyFile)
	if err != nil {
		return nil, "", err
	}
	var verifyProgress func(databackup.Progress)
	if opts.Progress && opts.ProgressOut != nil {
		verifyProgress = newProgressReporter(opts.ProgressOut).report
	}
	manifest, _, err := databackup.VerifyArchiveFileWithOptions(archive, key, expectedSHA, databackup.VerifyOptions{Progress: verifyProgress})
	if err != nil {
		return nil, "", err
	}
	targets, err := parseRestoreTargetMap(opts.TargetMap)
	if err != nil {
		return nil, "", err
	}
	plan, err := databackup.BuildRestorePlan(archive, manifest, databackup.RestoreOptions{
		TargetMap: targets, TargetBase: opts.TargetBase, TargetOS: opts.TargetOS,
		PortableConfig: opts.PortableConfig, PathsOut: opts.PathsOut,
		ConfigOut: opts.ConfigOut, JournalPath: opts.Journal, Force: opts.Force,
		PreRestoreKeep: opts.PreRestoreKeep,
	})
	if err != nil {
		return nil, "", err
	}
	return plan, expectedSHA, nil
}

func runRestoreApply(ctx context.Context, opts restoreApplyOptions, out io.Writer) (retErr error) {
	defer func() { emitCLIJSONErrorIf(opts.JSON, out, retErr) }()
	plan, expectedSHA, err := prepareRestoreApply(opts)
	if err != nil {
		return err
	}
	return applyPreparedRestore(ctx, opts, plan, expectedSHA, out)
}

func applyPreparedRestore(ctx context.Context, opts restoreApplyOptions, plan *databackup.RestorePlan, expectedSHA string, out io.Writer) error {
	if cerr := checkRestoreStorageNotRunning(plan); cerr != nil {
		return cerr
	}
	key, err := loadArchiveKey(opts.EncryptKeyFile)
	if err != nil {
		return err
	}
	if opts.PathsOut != "" {
		if perr := precheckPortablePathsOut(opts.PathsOut, opts.Force); perr != nil {
			return perr
		}
	}
	var progressFn func(databackup.Progress)
	if opts.Progress {
		progressFn = newProgressReporter(opts.ProgressOut).report
	}
	report, err := databackup.ApplyRestoreWithPlan(ctx, filepath.Clean(opts.Archive), plan, databackup.RestoreOptions{
		TargetMap: planTargetMap(plan), TargetBase: opts.TargetBase, TargetOS: opts.TargetOS,
		PortableConfig: opts.PortableConfig, PathsOut: opts.PathsOut,
		ConfigOut: opts.ConfigOut, JournalPath: opts.Journal,
		Force: opts.Force, KeepUnknown: opts.KeepUnknown, EncryptKey: key, ArchiveSHA256: expectedSHA,
		PreRestoreKeep: opts.PreRestoreKeep, Progress: progressFn,
	})
	if err != nil {
		return err
	}
	if opts.PathsOut != "" {
		if werr := writePortablePathsOut(opts.PathsOut, report.PathVariables, opts.Force); werr != nil {
			return fmt.Errorf("数据/配置已恢复完成，但写入 --paths-out 失败: %w；请修复后手动保存路径变量（%v）", werr, report.PathVariables)
		}
	}
	return emitRestoreReport(out, opts.JSON, report)
}

func prepareRestoreApply(opts restoreApplyOptions) (*databackup.RestorePlan, string, error) {
	if !opts.Offline {
		return nil, "", errors.New("restore apply 需要显式 --offline（确认服务已停止）")
	}
	return buildCLIRestorePlanWithDigest(restorePlanOptions{
		Archive: opts.Archive, TargetMap: opts.TargetMap, TargetBase: opts.TargetBase, TargetOS: opts.TargetOS,
		PortableConfig: opts.PortableConfig, PathsOut: opts.PathsOut, ConfigOut: opts.ConfigOut,
		Journal: opts.Journal, Force: opts.Force, PreRestoreKeep: opts.PreRestoreKeep, SHA256: opts.SHA256,
		AllowNoSHA256: opts.AllowNoSHA256, EncryptKeyFile: opts.EncryptKeyFile,
		Progress: opts.Progress, ProgressOut: opts.ProgressOut,
	})
}

func planTargetMap(plan *databackup.RestorePlan) map[string]string {
	targets := map[string]string{}
	if plan == nil {
		return targets
	}
	for _, r := range plan.Roots {
		if r.CoveredBy == "" {
			targets[r.RootID] = r.Target
		}
	}
	return targets
}

func emitRestoreReport(out io.Writer, jsonOut bool, report *databackup.RestoreReport) error {
	if jsonOut {
		return json.NewEncoder(out).Encode(report)
	}
	fmt.Fprintf(out, "恢复完成：profile=%s archive=%s\n", report.Profile, report.ArchivePath)
	if report.ArchiveSHA256 != "" {
		fmt.Fprintf(out, "sha256：%s\n", report.ArchiveSHA256)
	}
	fmt.Fprintf(out, "统计：entries=%d files=%d dirs=%d symlinks=%d hardlinks=%d total_bytes=%d\n",
		report.Stats.Entries, report.Stats.Files, report.Stats.Dirs, report.Stats.Symlinks, report.Stats.Hardlinks, report.Stats.TotalBytes)
	for _, r := range report.Roots {
		if r.CoveredBy == "" {
			fmt.Fprintf(out, "  %s -> %s\n", r.RootID, r.Target)
		}
	}
	if report.ConfigOut != "" {
		fmt.Fprintf(out, "  config -> %s\n", report.ConfigOut)
	}
	if report.PathsOut != "" {
		fmt.Fprintf(out, "  paths-out -> %s\n", report.PathsOut)
	}
	if report.VolumeRecordsRewritten > 0 {
		fmt.Fprintf(out, "  用户卷记录 root 已改写：%d\n", report.VolumeRecordsRewritten)
	}
	for _, b := range report.PreRestoreBackups {
		fmt.Fprintf(out, "  pre-restore 备份：%s\n", b)
	}
	for _, b := range report.PrunedPreRestore {
		fmt.Fprintf(out, "  已清理旧 pre-restore 备份：%s\n", b)
	}
	for _, w := range report.Warnings {
		fmt.Fprintf(out, "  warning: %s\n", w)
	}
	return nil
}

func runRestoreRecover(opts restoreRecoverOptions, out io.Writer) (retErr error) {
	defer func() { emitCLIJSONErrorIf(opts.JSON, out, retErr) }()
	if strings.TrimSpace(opts.Journal) == "" {
		return errors.New("--journal 必填")
	}
	report, err := databackup.RecoverRestoreJournalWithOptions(filepath.Clean(opts.Journal), databackup.RecoverOptions{DryRun: opts.DryRun})
	if err != nil {
		return err
	}
	if opts.JSON {
		return json.NewEncoder(out).Encode(map[string]any{
			"success": true, "journal": opts.Journal, "dry_run": opts.DryRun,
			"archive": report.ArchivePath, "targets": report.Targets, "has_config": report.HasConfig,
		})
	}
	if opts.DryRun {
		fmt.Fprintf(out, "恢复预演（dry-run，未修改目标/journal）：%s archive=%s targets=%d has_config=%v\n",
			opts.Journal, report.ArchivePath, report.Targets, report.HasConfig)
		return nil
	}
	fmt.Fprintf(out, "已按 journal 回滚/清理：%s\n", opts.Journal)
	return nil
}

func parseRestoreTargetMap(raw []string) (map[string]string, error) {
	out := map[string]string{}
	for _, item := range raw {
		id, path, ok := strings.Cut(item, "=")
		id, path = strings.TrimSpace(id), strings.TrimSpace(path)
		if !ok || id == "" || path == "" {
			return nil, fmt.Errorf("--target-map 格式非法 %q（需要 rootID=/abs/path）", item)
		}
		if _, dup := out[id]; dup {
			return nil, fmt.Errorf("--target-map 重复 root ID %q", id)
		}
		out[id] = path
	}
	return out, nil
}

func checkRestoreStorageNotRunning(plan *databackup.RestorePlan) error {
	if plan == nil {
		return nil
	}
	for _, r := range plan.Roots {
		if r.CoveredBy != "" || r.Target == "" {
			continue
		}
		if err := checkStorageTargetStopped(r.Target); err != nil {
			return err
		}
	}
	return nil
}

func checkStorageTargetStopped(target string) error {
	if !dirExistsCLI(target) {
		return nil // 目标不存在：不可能有服务在运行
	}
	path := serverProcessLockPath(target)
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return nil // 服务启动必创建锁文件；锁文件不存在 ⇒ 无运行实例，避免创建 .__locks 污染旧目标
		}
		return err
	}
	lock, err := leader.AcquireFileLockNonBlocking(path)
	if err == nil {
		return lock.Release()
	}
	if errors.Is(err, leader.ErrFileLockBusy) {
		return fmt.Errorf("目标存储根 %q 正被 sproxy 实例占用（请先停止服务）", target)
	}
	return err
}

func dirExistsCLI(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.IsDir()
}

func printRestorePlan(out io.Writer, plan *databackup.RestorePlan) {
	fmt.Fprintf(out, "恢复计划：profile=%s archive=%s\n", plan.Profile, plan.ArchivePath)
	fmt.Fprintf(out, "统计：entries=%d files=%d dirs=%d symlinks=%d hardlinks=%d total_bytes=%d\n",
		plan.Stats.Entries, plan.Stats.Files, plan.Stats.Dirs, plan.Stats.Symlinks, plan.Stats.Hardlinks, plan.Stats.TotalBytes)
	for _, r := range plan.Roots {
		extra := ""
		if r.CoveredBy != "" {
			extra = " (covered_by=" + r.CoveredBy + ")"
		}
		fmt.Fprintf(out, "  %s -> %s%s\n", r.RootID, r.Target, extra)
	}
	if plan.ConfigOut != "" {
		fmt.Fprintf(out, "  config -> %s\n", plan.ConfigOut)
	}
	fmt.Fprintf(out, "  journal -> %s\n", plan.JournalPath)
	if plan.PreRestoreKeep > 0 {
		fmt.Fprintf(out, "  pre-restore-keep -> %d\n", plan.PreRestoreKeep)
	}
	for _, d := range plan.External {
		fmt.Fprintf(out, "  external %s %s required=%v %s\n", d.Type, d.Name, d.Required, d.Detail)
	}
	for _, w := range plan.Warnings {
		fmt.Fprintf(out, "  warning: %s\n", w)
	}
}

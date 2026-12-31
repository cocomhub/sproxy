// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/cocomhub/sproxy/internal/atomicfile"
	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/spf13/cobra"
)

type configMigrateOptions struct {
	Output      string
	Check       bool
	KeepUnknown bool
	JSON        bool
}

func newCmdConfig() *cobra.Command {
	var opts configMigrateOptions
	cmd := &cobra.Command{
		Use:   "config",
		Short: "配置工具（schema 版本迁移）",
		// 不走根服务的 Provider 预加载：config migrate 必须读取未经验证的原始 YAML，
		// 且不得把 env/flag 覆盖写回配置。
		PersistentPreRunE: func(*cobra.Command, []string) error { return nil },
	}
	migrate := &cobra.Command{
		Use:          "migrate",
		Short:        "将原始配置文件迁移到当前 config_version（--check 仅检查；--output 另存；省略则就地写回并备份原文件）",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runConfigMigrate(cfgFile, opts, cmd.OutOrStdout())
		},
	}
	migrate.Flags().StringVar(&opts.Output, "output", "", "输出配置文件路径（省略则就地写回并备份原文件）")
	migrate.Flags().BoolVar(&opts.Check, "check", false, "仅检查/打印迁移报告，不写文件")
	migrate.Flags().BoolVar(&opts.KeepUnknown, "keep-unknown", false, "保留当前模型未识别的配置键（默认拒绝未知键）")
	migrate.Flags().BoolVar(&opts.JSON, "json", false, "以 JSON 输出迁移报告")
	cmd.AddCommand(migrate)
	return cmd
}

func runConfigMigrate(configPath string, opts configMigrateOptions, out io.Writer) error {
	if err := validateConfigMigrateOptions(&configPath, opts); err != nil {
		return err
	}
	raw, err := os.ReadFile(configPath)
	if err != nil {
		return fmt.Errorf("读取配置文件 %q 失败: %w", configPath, err)
	}
	migrated, report, err := config.MigrateRawYAML(raw, config.MigrateOptions{KeepUnknown: opts.KeepUnknown})
	if err != nil {
		emitConfigMigrateError(out, opts.JSON, report, err)
		return err
	}
	if len(report.Blockers) > 0 {
		berr := fmt.Errorf("配置迁移存在需要人工/数据迁移处理的阻断项: %s", strings.Join(report.Blockers, "; "))
		emitConfigMigrateError(out, opts.JSON, report, berr)
		return berr
	}
	if opts.Check {
		return emitConfigMigrateReport(out, opts.JSON, report, []string{"检查通过（未写入文件）"})
	}
	target := strings.TrimSpace(opts.Output)
	if target == "" {
		target = configPath
	}
	target = filepath.Clean(target)
	backupPath, err := backupAndWriteConfig(target, migrated)
	if err != nil {
		return err
	}
	lines := []string{"已写入：" + target}
	if backupPath != "" {
		lines = append(lines, "原配置备份："+backupPath)
	}
	return emitConfigMigrateReport(out, opts.JSON, report, lines)
}

func validateConfigMigrateOptions(configPath *string, opts configMigrateOptions) error {
	*configPath = strings.TrimSpace(*configPath)
	if *configPath == "" {
		return errors.New("缺少 --config <path>")
	}
	if opts.Check && strings.TrimSpace(opts.Output) != "" {
		return errors.New("--check 不能与 --output 同用")
	}
	return nil
}

func resolveConfigWriteTarget(target string) (string, error) {
	fi, err := os.Lstat(target)
	if err != nil {
		if os.IsNotExist(err) {
			return target, nil
		}
		return "", fmt.Errorf("检查目标路径 %q 失败: %w", target, err)
	}
	if fi.Mode()&os.ModeSymlink == 0 {
		return target, nil
	}
	resolved, err := filepath.EvalSymlinks(target)
	if err != nil {
		return "", fmt.Errorf("解析配置符号链接 %q 失败: %w", target, err)
	}
	return filepath.Clean(resolved), nil
}

func backupAndWriteConfig(target string, migrated []byte) (string, error) {
	target, err := resolveConfigWriteTarget(target)
	if err != nil {
		return "", err
	}
	var backupPath string
	if _, serr := os.Stat(target); serr == nil {
		backupPath = target + ".bak-" + time.Now().UTC().Format("20060102-150405.000000000")
		data, rerr := os.ReadFile(target)
		if rerr != nil {
			return "", fmt.Errorf("读取待备份配置 %q 失败: %w", target, rerr)
		}
		if werr := atomicfile.WriteFile(backupPath, data, 0o600); werr != nil {
			return "", fmt.Errorf("备份配置到 %q 失败: %w", backupPath, werr)
		}
	} else if !os.IsNotExist(serr) {
		return "", fmt.Errorf("检查输出路径 %q 失败: %w", target, serr)
	}
	if werr := atomicfile.WriteFile(target, migrated, 0o600); werr != nil {
		return "", fmt.Errorf("写入迁移后配置 %q 失败: %w", target, werr)
	}
	return backupPath, nil
}

func emitConfigMigrateError(out io.Writer, jsonOut bool, report config.ConfigMigrationReport, cause error) {
	if !jsonOut || cause == nil {
		return
	}
	report.Error = cause.Error()
	_ = json.NewEncoder(out).Encode(report)
}

func emitConfigMigrateReport(out io.Writer, jsonOut bool, report config.ConfigMigrationReport, lines []string) error {
	if jsonOut {
		return json.NewEncoder(out).Encode(report)
	}
	printConfigMigrationReport(out, report)
	for _, line := range lines {
		fmt.Fprintln(out, line)
	}
	return nil
}

func printConfigMigrationReport(out io.Writer, report config.ConfigMigrationReport) {
	fmt.Fprintf(out, "配置迁移报告：config_version %d → %d\n", report.FromVersion, report.ToVersion)
	for _, s := range report.Steps {
		fmt.Fprintf(out, "  step: %s\n", s)
	}
	for _, c := range report.Changes {
		fmt.Fprintf(out, "  change: %s\n", c)
	}
	for _, w := range report.Warnings {
		fmt.Fprintf(out, "  warning: %s\n", w)
	}
	for _, b := range report.Blockers {
		fmt.Fprintf(out, "  blocker: %s\n", b)
	}
}

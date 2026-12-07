// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"path/filepath"

	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/cocomhub/sproxy/pkg/client"
	"github.com/spf13/cobra"
)

// cloud_download_items.go 收敛「云任务原始文件」下载项的构造与批量下载收尾（唯一实现）。
//
// 为什么收敛（2026-12-05）：`cloud download`、`cloud group download`、`download-archive`
// 三处各自拼 DownloadItem 并重复「打印进度 → DownloadItems → ✓ 全部下载完成」。
// 尤其是 **kind + 远端路径约定**（审查 C1：内部桶路径不直接透传，改用
// kind=cloud_task/cloud_archive + <id>/<file>，由服务端按 owner 拼接）—— 约定抄三份，
// 任何一处漏改就会让该入口绕过服务端校验或读到错误路径。

// cloudTaskDownloadItem 构造「云任务原始文件」下载项。
//
// 约定（审查 C1）：云任务产物存服务端租户 cloud 桶（**内部桶**），普通下载不开放内部桶
// 路径访问 ⇒ 远端用 `kind=cloud_task` + `<taskID>/<filename>`，服务端校验任务 owner 后
// 拼接内部路径。本函数**不接受用户传入的远端路径**（避免把内部路径信成用户输入）。
func cloudTaskDownloadItem(task *client.CloudTask, taskID, outputDir string) client.DownloadItem {
	return client.DownloadItem{
		RemotePath: taskID + "/" + task.Filename,
		LocalPath:  filepath.Join(outputDir, task.Filename),
		Kind:       client.DownloadKindCloudTask,
	}
}

// cloudArchiveDownloadItem 构造「归档文件」下载项。
//
// 约定：归档存服务端租户 archive 桶（**内部桶**）⇒ 远端只传**归档名**
// （`filepath.Base` 同时中和用户输入的路径穿越组件），由服务端按 owner 拼接。
func cloudArchiveDownloadItem(archiveFile, outputDir string) client.DownloadItem {
	base := filepath.Base(archiveFile)
	return client.DownloadItem{
		RemotePath: base,
		LocalPath:  filepath.Join(outputDir, base),
		Kind:       client.DownloadKindCloudArchive,
	}
}

// downloadItemsAndReport 执行批量下载并打印统一收尾（`✓ 全部下载完成`）。
//
// 进度头由调用方打印（各命令文案不同），但「下载 + 失败包装 + 完成」只有这一份，
// 避免某个入口忘了返回错误或忘了并发参数。
func downloadItemsAndReport(cmd *cobra.Command, ios cli.IOStreams, svc *client.FileClient,
	items []client.DownloadItem, concurrency int) error {
	opts := []client.DownloadOption{client.WithDownloadConcurrency(concurrency)}
	if derr := svc.DownloadItems(cmd.Context(), items, opts...); derr != nil {
		return fmt.Errorf("批量下载失败: %w", derr)
	}
	ios.WriteOutLine("  ✓ 全部下载完成")
	return nil
}

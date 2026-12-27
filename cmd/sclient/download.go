// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/e2ee"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/clientfactory"
	"github.com/cocomhub/sproxy/cmd/sclient/internal/state"
	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/cocomhub/sproxy/pkg/client"
	"github.com/spf13/cobra"
)

// NewCmdDownload 创建独立的 download 命令工厂函数，使用 state.State 替代全局 currentDir。
func NewCmdDownload(factory clientfactory.Factory, ios cli.IOStreams, st *state.State) *cobra.Command {
	cmd := &cobra.Command{SilenceUsage: true, SilenceErrors: true,
		Use:   "download <filename> [output]",
		Short: "下载文件",
		Long: `从 sproxy 服务端下载文件。
			filename 可以包含路径，如 "dir/file.txt" 下载对应子目录下的文件。
			output 指定本地保存路径，省略时使用文件名。`,
		// 一次一个文件（第二参数是 output）。3+ 参数此前被**静默忽略**（用户以为批量下载）⇒ 明确报错指路。
		Args: validateDownloadArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runDownload(cmd, ios, factory, st, args)
		},
	}
	cmd.Flags().Bool("chunked", false, "启用分块下载模式")
	// 目录下载（与 upload --recursive 对称）：默认只接受文件。
	cmd.Flags().BoolP("recursive", "r", false, "递归下载目录（保留目录内相对结构）")
	cmd.Flags().Int("jobs", 1, "并发下载文件数（>1 时逐文件输出隔离，失败汇总）")
	cmd.Flags().Bool("decrypt", false, "客户端 E2EE：下载后 AES-256-GCM 解密（零知识）")
	cmd.Flags().String("e2ee-key", "", "客户端 E2EE 密钥（64 hex 字符 = 32B）")
	cmd.Flags().Int64("chunk-size", 0, "分块大小 (默认 4MB)")
	cmd.Flags().Int("concurrency", 0, "下载并发数 (默认 4)")
	cmd.Flags().String(flagDownloadManifest, "", "批量下载清单（JSONL：{\"remote\":\"...\",\"local\":\"...\"}；本地路径省略则取文件名）")
	cmd.Flags().Bool(flagWithMeta, false, "下载后把服务端 meta 写成本地侧车 `<output>.spxmeta.json`")
	cmd.Flags().Bool("skip-existing", false, "本地已存在且大小与远端一致时跳过（不重传、不覆盖）；支持单文件、-r 与带 size 的 --manifest；decrypt/区间不支持")
	cmd.Flags().Int64("offset", 0, "区间下载起点（字节；需配合 --length，优先于 --chunked）")
	cmd.Flags().Int64("length", 0, "区间下载长度（字节；>0 启用区间模式，输出到文件或 stdout）")
	return cmd
}

// resolveOutputDest 计算输出路径：--output flag 优先，否则取 args[1]（省略时为空）。
func resolveOutputDest(cmd *cobra.Command, args []string) string {
	outputPath, _ := cmd.Flags().GetString("output")
	if outputPath == "" && len(args) > 1 {
		outputPath = args[1]
	}
	return outputPath
}

// resolveChunkedMode 判断是否启用分块下载：--chunked 显式指定则采用（含显式 false 关闭自动分块）；
// 未指定时根据远端文件大小是否达到自动分块阈值判定（Stat 失败保持默认 false）。
func resolveChunkedMode(cmd *cobra.Command, svc *client.FileClient, filename string) bool {
	chunkedMode, _ := cmd.Flags().GetBool("chunked")
	changed := cmd.Flags().Changed("chunked")
	if !chunkedMode && !changed {
		if info, statErr := svc.Stat(cmdContext(cmd), filename); statErr == nil && info.Size > 0 {
			return chooseChunkedMode(chunkedMode, changed, info.Size, true)
		}
	}
	return chooseChunkedMode(chunkedMode, changed, 0, false)
}

// runChunkedDownload 执行分块下载并输出传输统计（成功即校验通过，大小取本地落盘）。
// 续传**恒开启**（用户 2026-11-07 明示：移除 `--resume`，无需传入）：失败保留已收分块与
// sidecar，重入自动跳过已完成块；sidecar 的远端身份（checksum/size/mtime/chunk_size）与
// 当前远端不一致 ⇒ 丢弃断点从零下载（绝不拼接不同文件的字节）。
func runChunkedDownload(cmd *cobra.Command, ios cli.IOStreams, svc *client.FileClient, filename, outputPath string, dec downloadDecryptor) error {
	chunkSize, _ := cmd.Flags().GetInt64("chunk-size")
	concurrency, _ := cmd.Flags().GetInt("concurrency")
	chunkOpts := []client.ChunkedOption{
		client.WithChunkedResume(true),
	}
	if chunkSize > 0 {
		chunkOpts = append(chunkOpts, client.WithChunkedChunkSize(chunkSize))
	}
	if concurrency > 0 {
		chunkOpts = append(chunkOpts, client.WithChunkedConcurrency(concurrency))
	}
	stats := NewTransferStats()
	fileStart := time.Now()
	if err := svc.ChunkedDownload(cmdContext(cmd), filename, outputPath, chunkOpts...); err != nil {
		// **单一前缀层**：路径前缀由 `runDownload` 统一补（client 错误已含「分块下载失败 …」）。
		return err
	}
	// 分块路径此前**忽略 --decrypt**（真机 2026-12-11）⇒ 与 plain 共用同一解密实现。
	if derr := dec.apply(outputPath); derr != nil {
		return derr
	}
	stats.SetChunkSuccessRate(totalChunksFor(fileSizeOr(outputPath), downloadChunkSize(cmd)), 0)
	stats.AddFileDetail(outputPath, filename, fileSizeOr(outputPath), time.Since(fileStart), "")
	stats.Finalize()
	buildFormatterWithWriter(ios.Out, cmd).PrintTransferStats(stats)
	return nil
}

// runPlainDownload 执行普通下载；--decrypt 时下载后 E2EE 解密回写。
// 续传**恒开启**：走 DownloadResumable —— 失败保留断点与 sidecar，重入/重试自动续传；
// 远端身份（etag/sha256、大小、mtime）不一致或校验失败 ⇒ 丢弃断点从零重下。
func runPlainDownload(cmd *cobra.Command, ios cli.IOStreams, svc *client.FileClient, filename, outputPath string, dec downloadDecryptor) error {
	stats := NewTransferStats()
	fileStart := time.Now()
	// runPlainDownload 只走单流（显式 --chunked=false 时 client 内部也不得自动切换分块）。
	dlErr := svc.DownloadResumableNoAutoChunk(cmdContext(cmd), filename, outputPath)
	if dlErr != nil {
		// client 错误已含「下载失败 (状态码: xxx)」，路径由 `runDownload` 统一补。
		return dlErr
	}
	// 客户端 E2EE：下载后解密（所有路径共用同一实现）。
	if derr := dec.apply(outputPath); derr != nil {
		return derr
	}
	stats.AddFileDetail(outputPath, filename, fileSizeOr(outputPath), time.Since(fileStart), "")
	stats.Finalize()
	buildFormatterWithWriter(ios.Out, cmd).PrintTransferStats(stats)
	return nil
}

// totalChunksOr 估算下载分块总数（远端文件大小 / 默认分块大小，向上取整）。
// Stat 失败或大小未知时返回 0（成功率段省略，零回归）。
// 注意：这是尽力而为的估算——分块下载内部真实块数由服务端会话决定，
// 客户端仅用于展示分块成功率（成功 = 下载成功即全成功）。
// totalChunksFor 按**本地已下载大小**与块大小算分块数（纯函数，无网络）。
//
// 此前用 `svc.Stat` 取远端大小 ⇒ 多一次往返（外部卷可达 2.5s），只为算成功率分母。
func totalChunksFor(size, chunkSize int64) int {
	if size <= 0 || chunkSize <= 0 {
		return 0
	}
	return int((size + chunkSize - 1) / chunkSize)
}

// decryptFileInPlace 解密文件（下载 E2EE）：读密文 → 解密 → 原子替换。
func decryptFileInPlace(path string, key []byte) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("e2ee: 打开密文: %w", err)
	}
	dr, derr := e2ee.NewDecryptReader(key, f)
	if derr != nil {
		f.Close()
		return derr
	}
	tmp := path + ".e2ee"
	tf, err := os.Create(tmp)
	if err != nil {
		f.Close()
		return fmt.Errorf("e2ee: 创建临时文件: %w", err)
	}
	if _, err := io.Copy(tf, dr); err != nil {
		f.Close()
		tf.Close()
		os.Remove(tmp)
		return fmt.Errorf("e2ee: 解密失败: %w", err)
	}
	f.Close()
	tf.Close()
	if err := renameReplace(tmp, path); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("e2ee: 替换文件: %w", err)
	}
	return nil
}

// renameReplace 把 tmp 原子替换为 dst（覆盖语义）。
//
// Windows 上覆盖被占用的目标会瞬时失败（“Access is denied”/sharing violation：句柄
// 释放、杀毒/索引器扫描存在滞后），POSIX 上恒成功 ⇒ 有界退避重试。与
// pkg/storage.AtomicRename / pkg/tunnel/hub.renameWithRetry 同策略：**只重试 rename，
// 绝不先删目标**（先删会在快路径因任何原因失败时销毁目标 ⇒ 数据丢失）。
// E2E 实测：`--decrypt` 的最终替换在 Windows 上约 2/5 概率瞬时失败，退避重试后稳定。
func renameReplace(tmp, dst string) error {
	return renameReplaceWith(os.Rename, tmp, dst)
}

// renameReplaceWith 是 renameReplace 的可注入实现（rename 传入便于单测重试逻辑）。
func renameReplaceWith(rename func(string, string) error, tmp, dst string) error {
	const maxAttempts = 8
	const baseDelay = 20 * time.Millisecond
	var lastErr error
	for i := range maxAttempts {
		if lastErr = rename(tmp, dst); lastErr == nil {
			return nil
		}
		if i < maxAttempts-1 {
			time.Sleep(baseDelay << i)
		}
	}
	return lastErr
}

// resolveRangeFlags 解析区间下载参数：length>0 启用区间模式（offset 默认 0）；
// 只给 offset 不给 length 视为用法错误；负值拒绝。
func resolveRangeFlags(cmd *cobra.Command) (offset, length int64, enabled bool, err error) {
	offset, _ = cmd.Flags().GetInt64("offset")
	length, _ = cmd.Flags().GetInt64("length")
	if offset < 0 || length < 0 {
		return 0, 0, false, fmt.Errorf("--offset/--length 不能为负（offset=%d length=%d）", offset, length)
	}
	if length == 0 {
		if offset != 0 {
			return 0, 0, false, fmt.Errorf("指定 --offset 时必须同时给 --length")
		}
		return 0, 0, false, nil
	}
	return offset, length, true, nil
}

// runRangeDownload 执行区间下载：无输出路径时写 stdout（纯字节，不打印附加信息），
// 有路径时原子写（.tmp → rename），失败清理临时文件。
func runRangeDownload(cmd *cobra.Command, ios cli.IOStreams, svc *client.FileClient, filename string, offset, length int64, outputPath string) error {
	ctx := cmdContext(cmd)
	if outputPath == "" {
		// `--json` 下 stdout 只能有一个 JSON 文档 ⇒ 与「纯字节到 stdout」互斥，显式拒绝。
		if useJSONOutput(cmd) {
			return fmt.Errorf("--json 不能与「无 output 的区间下载」同用（stdout 既要写纯字节又要输出 JSON）；" +
				"请加 output 指定本地文件")
		}
		return svc.DownloadRange(ctx, filename, offset, length, ios.Out)
	}
	start := time.Now()
	tmp := outputPath + ".tmp"
	out, err := os.Create(tmp)
	if err != nil {
		return fmt.Errorf("创建临时文件失败: %w", err)
	}
	if derr := svc.DownloadRange(ctx, filename, offset, length, out); derr != nil {
		_ = out.Close()
		_ = os.Remove(tmp)
		return derr
	}
	if cerr := out.Close(); cerr != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("关闭文件失败: %w", cerr)
	}
	if rerr := os.Rename(tmp, outputPath); rerr != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("重命名文件失败: %w", rerr)
	}
	if useJSONOutput(cmd) {
		// `--json` 契约：stdout 必须有一个机器可解析文档（此前打印一行中文，破坏 JSON）。
		st := NewTransferStats()
		st.AddFileDetail(outputPath, filename, fileSizeOr(outputPath), time.Since(start), "")
		st.Finalize()
		buildFormatterWithWriter(ios.Out, cmd).PrintTransferStats(st)
		return nil
	}
	fmt.Fprintf(progressWriter(cmd, ios), "已下载区间 [%d, %d) 到: %s\n", offset, offset+length, outputPath)
	return nil
}

// runDownload 是 download 命令的执行体（与 cobra 解耦以控制认知复杂度）。
func runDownload(cmd *cobra.Command, ios cli.IOStreams, factory clientfactory.Factory, st *state.State, args []string) error {
	sim, err := prepareDownload(cmd, factory, st, args)
	if err != nil {
		return err
	}
	svc, manifestEntries, dec := sim.svc, sim.manifestEntries, sim.decryptor
	// 传输进度（大文件此前零输出直到结束）。分块下载每块回调 → 限频渲染器。
	pr := newProgressPrinterFor(cmd, ios)
	svc.SetProgress(pr.Report)
	defer pr.Finish()

	// 清单模式（与 upload --meta-manifest 对称）：精确控制每条 remote→local。
	// **必须在读取 args[0] 之前**——清单模式允许零位置参数（否则 panic: index out of range）。
	if manifestEntries != nil {
		return runManifestDownload(cmd, ios, svc, manifestEntries, manifestPathOf(cmd), downloadOpts{
			jobs: jobsOf(cmd), withMeta: withMetaOf(cmd), skipExisting: skipExistingOf(cmd), dec: dec,
		})
	}
	filename, err := st.ResolveRemotePathOrErr(args[0])
	if err != nil {
		return err
	}
	outputPath := resolveOutputDest(cmd, args)

	// 目录下载（2026-12-10）：远端路径是目录时必须显式 `-r/--recursive`；
	// 语义与 upload 对称（默认只接受文件，避免误操作拉整棵树）。
	if recursive, _ := cmd.Flags().GetBool("recursive"); recursive {
		return dispatchRecursiveDownload(cmd, ios, svc, filename, outputPath, dec)
	}

	offset, length, rangeMode, rerr := prepareSingleDownload(cmd, outputPath)
	if rerr != nil {
		return rerr
	}
	if rangeMode {
		return runRangeDownload(cmd, ios, svc, filename, offset, length, outputPath)
	}

	// **本地落点统一解析**（`--output` 省略 ⇒ 远端相对路径）：下游（跳过判据、分块/普通下载、
	// 解密、统计 `files[].path`、侧车、提示行）**全部**用它——此前各自拿原始 outputPath（空串），
	// 导致打印空落点、侧车写到 `./.spxmeta.json`、`--decrypt` 打不开 ""、stats.path 为空。
	localPath := resolveDownloadLocal(filename, outputPath)

	// `--skip-existing`（单文件）：已完整 ⇒ 打印一行并返回（判据与 `-r` 同源）。
	if done, serr := skipSingleDownload(cmd, ios, svc, filename, localPath); serr != nil || done {
		return serr
	}

	// **唯一的路径前缀层**（与 upload 同构）：`sclient: <remote>: 下载失败 (状态码: 404): …`
	if resolveChunkedMode(cmd, svc, filename) {
		if derr := runChunkedDownload(cmd, ios, svc, filename, localPath, dec); derr != nil {
			return annotateDownloadError(cmdContext(cmd), svc, filename, derr)
		}
	} else if derr := runPlainDownload(cmd, ios, svc, filename, localPath, dec); derr != nil {
		return annotateDownloadError(cmdContext(cmd), svc, filename, derr)
	}

	fmt.Fprintf(progressWriter(cmd, ios), "文件已下载到: %s\n", localPath)
	// --with-meta：把服务端 meta 落成本地侧车（与 upload --meta-sidecar 对称）。
	if withMeta, _ := cmd.Flags().GetBool(flagWithMeta); withMeta {
		if merr := writeMetaSidecarForDownload(cmdContext(cmd), progressWriter(cmd, ios), ios, svc, filename, localPath); merr != nil {
			return fmt.Errorf("%s: meta 侧车: %w", filename, merr)
		}
	}
	return nil
}

// runRecursiveDownload 递归下载远端目录到本地 outputDir（保留目录内相对结构）。
//
// 语义与 `upload -r` 对称：**必须显式 --recursive**（默认只接受文件），避免一次误操作拉整棵树。
// 单文件失败即中止并报错（部分下载会留下不完整目录树，用户可重跑——已存在文件由下载器覆盖）。
func runRecursiveDownload(cmd *cobra.Command, ios cli.IOStreams, svc *client.FileClient,
	remoteDir, outputDir string, jobs int, dec downloadDecryptor) error {
	// **落点预检**：`-r` 的输出必须是目录；若该路径是已存在文件 ⇒ 建子目录时只会得到
	// `mkdir <path>: not a directory`（难懂）⇒ 下载前直接指路。
	if ast, aerr := os.Stat(outputDir); aerr == nil && !ast.IsDir() {
		return fmt.Errorf("%s 是文件，不能作为 `-r` 的输出目录；请给目录路径，或去掉 `-r` 下载单文件",
			outputDir)
	}
	// **必须用命令的 context**（此前用 Background ⇒ 调用方取消/超时都不生效）。
	ctx := cmdContext(cmd)
	total := 0
	withMeta, _ := cmd.Flags().GetBool(flagWithMeta)
	var stats *TransferStats
	planned := 0
	if derr := walkLocalTargets(ctx, cmd, ios, svc, remoteDir, outputDir, &planned, &total, jobs, withMeta, &stats, dec); derr != nil {
		// 部分失败：**已成功的文件统计仍要可见**（否则用户只看到失败汇总，不知道成功了多少）。
		// `--json` 下不打印：stdout 只能有一个文档（错误对象由 main 输出）。
		printPartialStats(cmd, ios, stats)
		return derr
	}
	if planned == 0 {
		return emptyRemoteDirError(ctx, svc, remoteDir)
	}
	// 批量且未开并发 ⇒ 一次性提示（stderr，不污染 `--json` 的 stdout）。
	if shouldSuggestJobs(cmd, jobs, planned) {
		ios.WriteErrLine("提示：%d 个文件正在串行下载；可用 --jobs 4 并发", planned)
	}
	if total == 0 {
		// 全部跳过（planned>0 且成功数 0）⇒ 明确说「无需下载」，避免「已下载 0 个文件」被误读成失败。
		fmt.Fprintf(progressWriter(cmd, ios), "无需下载：%d 个文件已是最新（本地已存在且大小一致）\n", planned)
	} else {
		fmt.Fprintf(progressWriter(cmd, ios), "已下载 %d 个文件到: %s\n", total, outputDir)
	}
	printTransferStats(cmd, ios, stats)
	return nil
}

// printTransferStats 输出传输统计（**唯一实现**：递归/清单/单文件共用）。
//
// 2026-12-11 回归：`runRecursiveDownload` 的统计打印在某次重构中丢失 ⇒ `download -r --json`
// 的 stdout 完全为空（脚本 `json.load` 报 `Expecting value: line 1 column 1`）。
func printTransferStats(cmd *cobra.Command, ios cli.IOStreams, stats *TransferStats) {
	if stats == nil {
		return
	}
	buildFormatterWithWriter(ios.Out, cmd).PrintTransferStats(stats)
}

// remoteTree 是递归下载所需的**最小远端能力**（*client.FileClient 满足；测试可注入替身）。
type remoteTree interface {
	List(ctx context.Context, subdirs ...string) ([]client.FileInfo, error)
}

// remoteDownloader 是「下载 + 读 meta」的最小能力（递归/清单/侧车共用；测试可注入替身）。
type remoteDownloader interface {
	DownloadResumable(ctx context.Context, remote, local string) error
	GetFileMetaInfo(ctx context.Context, filename string) (client.FileMetaInfo, error)
}

// remoteRecursiveDownloader 是递归下载所需的接口组合（列目录 + 下载 + meta）。
type remoteRecursiveDownloader interface {
	remoteTree
	remoteDownloader
}

// walkLocalTargets 递归规划落点（目录先建）并按 jobs 并发下载。
//
// 两阶段：① 递归列举建目录并收集 (remote → local)；② 并发下载文件。
// 失败**不中断其余文件**（批量场景尽最大努力），最后汇总（含失败清单）。
func walkLocalTargets(ctx context.Context, cmd *cobra.Command, ios cli.IOStreams, svc remoteRecursiveDownloader,
	remoteDir, localDir string, planned, total *int, jobs int, withMeta bool, outStats **TransferStats, dec downloadDecryptor) error {
	items, err := planLocalTargets(ctx, svc, remoteDir, localDir)
	if err != nil {
		return err
	}
	// **空目录判定必须用「规划出的目标数」**（`#2335` 真机回归）：全部文件都被 `--skip-existing`
	// 跳过时下载成功数 = 0，若用成功数判定会把「无事可做」误报成「远端目录为空或不存在」。
	*planned = len(items)
	n, stats, derr := downloadTargetsConcurrently(ctx, progressIOStreams(cmd, ios), svc, items, downloadOpts{jobs: jobs, withMeta: withMeta, skipExisting: skipExistingOf(cmd), dec: dec})
	*total = n
	*outStats = stats
	return derr
}

// downloadTargetsConcurrently 并发下载给定目标（每文件隔离输出、失败汇总、可选 meta 侧车）。
//
// 唯一实现：递归目录下载与清单下载共用（避免两份并发/汇总逻辑漂移）。
// 失败**不中断其余文件**（批量尽最大努力），末尾汇总全部失败项。
func downloadTargetsConcurrently(ctx context.Context, ios cli.IOStreams, svc remoteDownloader,
	items []localTarget, opts downloadOpts) (int, *TransferStats, error) {
	jobs := max(opts.jobs, 1)
	sortTargetsByRemote(items) // 输出/汇总顺序稳定（与完成顺序无关）
	// 并发下**关闭字节级进度**（与 upload --jobs 同语义）：全局单回调会交错，改逐文件结果行。
	if jobs > 1 {
		if sp, ok := svc.(progressSettable); ok {
			sp.SetProgress(nil)
		}
	}
	stats := NewTransferStats()
	sem := make(chan struct{}, jobs)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var failed []string
	ok := 0
	done := 0
	for _, it := range items {
		wg.Add(1)
		sem <- struct{}{}
		go func(it localTarget) {
			defer wg.Done()
			defer func() { <-sem }()
			downloadWorker(ctx, downloadWorkerCtx{
				ios: ios, svc: svc, it: it, opts: opts, stats: stats, mu: &mu,
				done: &done, ok: &ok, failed: &failed, total: len(items),
			})
		}(it)
	}
	wg.Wait()
	stats.Finalize()
	if len(failed) > 0 {
		return ok, stats, fmt.Errorf("批量下载：%d/%d 个文件失败：%s", len(failed), len(items), strings.Join(failed, "; "))
	}
	return ok, stats, nil
}

// localTarget 是一个待下载文件（远端路径 → 本地落点）。
type localTarget struct {
	remote string
	local  string
	// size 是远端文件大小（-1 = 未知）：`--skip-existing` 用它判「本地已完整」。
	size int64
}

// planLocalTargets 递归列举远端目录并建本地目录，返回待下载文件清单（保留相对结构）。
// planConcurrency 是递归规划阶段的**目录列举并发上限**。
//
// 为什么限 4（2026-12-11）：单次 `List` 是一次网络往返（外部卷 0.3–2.5s），深目录树此前
// **串行**遍历 ⇒ 耗时 = 目录数 × 往返。并发 4 在真机（baidupcs）未触发限流，同时避免
// 对网盘/外部卷发起过量并发列举。
const planConcurrency = 4

// planLocalTargets 递归列举远端目录并建本地目录，返回待下载文件清单（保留相对结构）。
//
// 并发化（2026-12-11）：子目录并行列举（上限 planConcurrency），结果**按目录条目的原始顺序**
// 合并 ⇒ 输出稳定（与并发度无关）。
func planLocalTargets(ctx context.Context, svc remoteTree, remoteDir, localDir string) ([]localTarget, error) {
	sem := make(chan struct{}, planConcurrency)
	return planLocalTargetsUnder(ctx, svc, remoteDir, localDir, sem)
}

// planLocalTargetsUnder 是 planLocalTargets 的递归体（sem 在整棵树内共享）。
func planLocalTargetsUnder(ctx context.Context, svc remoteTree, remoteDir, localDir string, sem chan struct{}) ([]localTarget, error) {
	entries, err := svc.List(ctx, remoteDir)
	if err != nil {
		return nil, fmt.Errorf("列出远端目录 %s: %w", remoteDir, err)
	}
	if merr := os.MkdirAll(localDir, 0o755); merr != nil {
		return nil, fmt.Errorf("创建本地目录 %s: %w", localDir, merr)
	}
	// slots[i] 保存第 i 个条目的结果（文件 1 项 / 目录 N 项），最后按原顺序合并。
	slots := make([][]localTarget, len(entries))
	var wg sync.WaitGroup
	var mu sync.Mutex
	var firstErr error
	for i, e := range entries {
		rp := path.Join(remoteDir, e.Name)
		lp := filepath.Join(localDir, filepath.FromSlash(e.Name))
		if !e.IsDir {
			slots[i] = []localTarget{{remote: rp, local: lp, size: e.Size}}
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, rp, lp string) {
			defer wg.Done()
			defer func() { <-sem }()
			sub, serr := planLocalTargetsUnder(ctx, svc, rp, lp, sem)
			if serr != nil {
				mu.Lock()
				if firstErr == nil {
					firstErr = serr
				}
				mu.Unlock()
				return
			}
			slots[i] = sub
		}(i, rp, lp)
	}
	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}
	out := make([]localTarget, 0, len(entries))
	for _, s := range slots {
		out = append(out, s...)
	}
	return out, nil
}

// writeMetaSidecarForDownload 读取服务端 meta 并写本地侧车（extra + tags）。
//
// 只写用户可见字段（extra/tags）+ 内容摘要（判断侧车是否属于当前内容）；服务端结构字段不落本地。
func writeMetaSidecarForDownload(ctx context.Context, w io.Writer, ios cli.IOStreams, svc *client.FileClient,
	remotePath, outputPath string) error {
	info, err := svc.GetFileMetaInfo(ctx, remotePath)
	if err != nil {
		ios.WriteErrLine("提示：文件已下载，但读取 meta 失败（%v），未写侧车", err)
		return fmt.Errorf("读取 meta 失败（文件已下载）: %w", err)
	}
	sc := buildSidecarMeta(info, outputPath)
	if len(sc.Extra) == 0 {
		ios.WriteErrLine("提示：该文件无 meta（无 extra/tags），未写侧车")
		return nil
	}
	if werr := writeSidecarMeta(outputPath, sc); werr != nil {
		ios.WriteErrLine("提示：文件已下载，但侧车写入失败（%v）", werr)
		return werr
	}
	fmt.Fprintf(w, "meta 侧车已写入: %s\n", sidecarPathFor(outputPath))
	return nil
}

// writeMetaSidecarForDownloadQuiet 与 writeMetaSidecarForDownload 同语义，但**不打印**进度行
// （并发场景逐文件输出会交错；失败由调用方汇总，成功静默）。
func writeMetaSidecarForDownloadQuiet(ctx context.Context, svc remoteDownloader, remotePath, outputPath string) error {
	info, err := svc.GetFileMetaInfo(ctx, remotePath)
	if err != nil {
		return fmt.Errorf("读取 meta: %w", err)
	}
	sc := buildSidecarMeta(info, outputPath)
	if len(sc.Extra) == 0 {
		return nil // 无 meta ⇒ 不写侧车（不是失败）
	}
	return writeSidecarMeta(outputPath, sc)
}

// loadManifestIfRequested 在 `--manifest` 指定时加载清单并按清单确定卷上下文（创建客户端之前）。
func loadManifestIfRequested(cmd *cobra.Command) ([]downloadManifestEntry, error) {
	path, _ := cmd.Flags().GetString(flagDownloadManifest)
	if path == "" {
		return nil, nil
	}
	entries, err := loadDownloadManifest(path)
	if err != nil {
		return nil, err
	}
	if verr := applyManifestVolume(cmd, entries); verr != nil {
		return nil, verr
	}
	return entries, nil
}

// manifestPathOf / jobsOf / withMetaOf 读取清单模式所需的三个 flag（集中读取，避免重复空值忽略）。
func manifestPathOf(cmd *cobra.Command) string {
	v, _ := cmd.Flags().GetString(flagDownloadManifest)
	return v
}
func jobsOf(cmd *cobra.Command) int      { v, _ := cmd.Flags().GetInt("jobs"); return v }
func withMetaOf(cmd *cobra.Command) bool { v, _ := cmd.Flags().GetBool(flagWithMeta); return v }

// downloadSession 是下载前的一次性装配（清单卷确定 + 客户端创建）。
type downloadSession struct {
	svc             *client.FileClient
	manifestEntries []downloadManifestEntry
	decryptor       downloadDecryptor
}

// startDownload 装配下载会话：清单模式**先**确定卷（清单里可带卷 URI）再创建客户端。
//
// 顺序不可交换（真机 2026-12-10）：清单无位置参数 ⇒ 卷只能来自清单/`cd`；
// 若先建客户端再读清单，请求会打到默认卷（整批 404）。
func startDownload(cmd *cobra.Command, factory clientfactory.Factory) (downloadSession, error) {
	manifestEntries, merr := loadManifestIfRequested(cmd)
	if merr != nil {
		return downloadSession{}, merr
	}
	// E2EE 解密能力**所有下载路径共用**（单文件/分块/递归/清单），构造期 fail-fast。
	decryptFlag, _ := cmd.Flags().GetBool("decrypt")
	keyHex, _ := cmd.Flags().GetString("e2ee-key")
	dec, derr := newDownloadDecryptor(decryptFlag, keyHex)
	if derr != nil {
		return downloadSession{}, derr
	}
	svc, err := factory.NewClient(cmd)
	if err != nil {
		// 不再在此打印：RunE 返回的错误由 main 单点打印（避免重复刷屏）。
		return downloadSession{}, fmt.Errorf(errFmtInitClient, err)
	}
	return downloadSession{svc: svc, manifestEntries: manifestEntries, decryptor: dec}, nil
}

// progressSettable 是「可设置字节进度回调」的最小能力（*client.FileClient 满足）。
//
// 签名必须与 `client.FileClient.SetProgress` **逐字一致**（`label` 参数不能省）——
// 真机 2026-12-11：少写 label 参数导致接口断言恒 false，并发时进度回调没被清掉。
type progressSettable interface {
	SetProgress(fn func(label string, read, total int64))
}

// 编译期断言：`*client.FileClient` 必须满足该能力。
//
// 为什么需要（2026-12-11 真机）：接口签名抄错（少 `label`）时**类型断言恒 false**，
// 编译器毫无提示，行为静默失效；一行业务型断言把这种错误变成编译失败。
var _ progressSettable = (*client.FileClient)(nil)

// downloadOneTarget 下载单个目标（可选 meta 侧车）。
//
// 侧车失败不回滚已下载文件，但**必须计入失败**（不谎报成功）。
func downloadOneTarget(ctx context.Context, svc remoteDownloader, it localTarget, withMeta bool, dec downloadDecryptor) error {
	if err := svc.DownloadResumable(ctx, it.remote, it.local); err != nil {
		return err
	}
	// 并发路径此前**忽略 --decrypt**（真机 2026-12-11）：与单文件共用同一实现。
	if derr := dec.apply(it.local); derr != nil {
		return derr
	}
	if withMeta {
		if merr := writeMetaSidecarForDownloadQuiet(ctx, svc, it.remote, it.local); merr != nil {
			return fmt.Errorf("meta 侧车: %w", merr)
		}
	}
	return nil
}

// prepareDownload 是 runDownload 的前置编排：参数组合校验 → 卷上下文 → 客户端/解密器装配。
//
// 顺序不可交换：参数冲突必须在任何网络请求前报错（fail-fast）。
func prepareDownload(cmd *cobra.Command, factory clientfactory.Factory, st *state.State, args []string) (downloadSession, error) {
	if cerr := validateDownloadFlagCombos(cmd); cerr != nil {
		return downloadSession{}, cerr
	}
	// 卷 URI 寻址（`<卷名>:/<路径>` ⇒ --volume + 纯路径；用户要求 2026-10-13）。
	if err := applyVolumeContext(cmd, st, args); err != nil {
		return downloadSession{}, err
	}
	return startDownload(cmd, factory)
}

// downloadChunkSize 返回本次分块下载实际使用的块大小（未显式指定 ⇒ client 默认 4 MiB）。
func downloadChunkSize(cmd *cobra.Command) int64 {
	const defaultChunk = 4 * 1024 * 1024 // 与 client 默认一致
	if v, _ := cmd.Flags().GetInt64("chunk-size"); v > 0 {
		return v
	}
	return defaultChunk
}

// buildSidecarMeta 构造侧车内容（**唯一实现**：extra + tags + 归属摘要）。
//
//   - 标签统一落 `extra.tags`（与服务端存储同形态）；
//   - `source_size` 用**本地已下载文件**的可靠大小兜底（外部卷 `GetMetaInfo` 无 size）；
//   - `source_sha256` 只取服务端权威值（不把 etag/md5 当 sha256）。
func buildSidecarMeta(info client.FileMetaInfo, outputPath string) sidecarMeta {
	extra := map[string]any{}
	maps.Copy(extra, info.Extra)
	if tags := info.Tags; len(tags) > 0 {
		vals := make([]any, len(tags))
		for i, t := range tags {
			vals[i] = t
		}
		extra["tags"] = vals
	}
	srcSize := info.Size
	if srcSize <= 0 {
		if sz, serr := os.Stat(outputPath); serr == nil {
			srcSize = sz.Size()
		}
	}
	return sidecarMeta{Extra: extra, SourceSHA256: info.TotalSHA256, SourceSize: srcSize}
}

// validateDownloadArgs 是 download 的位置参数校验（**唯一实现**：清单互斥/个数/顺序写反）。
func validateDownloadArgs(cmd *cobra.Command, args []string) error {
	if manifest, _ := cmd.Flags().GetString(flagDownloadManifest); manifest != "" {
		if len(args) > 0 {
			return fmt.Errorf("--%s 模式不接受位置参数（清单已指定远端→本地映射）", flagDownloadManifest)
		}
		return nil
	}
	if len(args) == 0 {
		return fmt.Errorf("缺少远端文件名")
	}
	if len(args) > 2 {
		return fmt.Errorf("一次只能下载一个文件（含 output 最多 2 个参数，收到 %d 个）；批量下载请用 `sclient download <远端目录> <本地目录> -r`", len(args))
	}
	// 同时给位置参数 <output> 与 `--output`/`-o`：旧行为是 flag 胜出、位置参数被**静默忽略**
	// （用户以为写了两处更保险，其实第二处被丢弃）⇒ 显式拒绝。
	if len(args) == 2 && flagString(cmd, "output") != "" {
		return fmt.Errorf("同时给了位置参数 <output> 与 --output（%s）：请只用一种指定本地落点",
			flagString(cmd, "output"))
	}
	// **顺序写反**（2026-12-11）：`download ./local vaultlocal:/x` ⇒ 第 1 个参数被当远端路径
	// ⇒ 服务端 404，用户以为是远端文件不存在。
	if len(args) == 2 {
		if _, _, firstIsURI := splitVolumeURI(args[0]); !firstIsURI {
			if _, _, secondIsURI := splitVolumeURI(args[1]); secondIsURI {
				return fmt.Errorf("参数顺序可能写反了：第一个应是**远端路径**、第二个是本地落点（检测到第二个参数是卷 URI）")
			}
		}
	}
	return nil
}

// downloadOpts 是批量下载的可选行为（打包成结构体：参数 >7 会触发 S107，且便于后续扩展）。
type downloadOpts struct {
	jobs         int
	withMeta     bool
	skipExisting bool
	dec          downloadDecryptor
}

// skipExistingLocal 判断「本地已有完整文件，可跳过下载」。
//
// 判据：**远端大小已知且本地文件大小相同**（不比对内容——那需要读全文件，失去跳过的意义）。
// 远端大小未知（`size < 0`）⇒ 不跳过（保守：宁可重下也不留残缺文件）。
func skipExistingLocal(ios cli.IOStreams, it localTarget, enabled bool) (bool, error) {
	if !enabled || it.size < 0 {
		return false, nil
	}
	st, err := os.Stat(it.local)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	if st.IsDir() {
		return false, fmt.Errorf("本地落点是目录（不是文件）: %s", it.local)
	}
	return st.Size() == it.size, nil
}

// skipExistingOf 读 `--skip-existing`（下载侧与上传侧 `--skip-existing` 对称）。
func skipExistingOf(cmd *cobra.Command) bool {
	if cmd == nil {
		return false
	}
	v, _ := cmd.Flags().GetBool("skip-existing")
	return v
}

// downloadWorkerCtx 是单个下载 worker 的共享状态（打包避免参数过多）。
type downloadWorkerCtx struct {
	ios    cli.IOStreams
	svc    remoteDownloader
	it     localTarget
	opts   downloadOpts
	stats  *TransferStats
	mu     *sync.Mutex
	done   *int
	ok     *int
	failed *[]string
	total  int
}

// downloadWorker 下载一个目标（或按 `--skip-existing` 跳过），并把结果计入共享统计。
func downloadWorker(ctx context.Context, w downloadWorkerCtx) {
	start := time.Now()
	// `--skip-existing`：本地已存在且**大小与远端一致** ⇒ 跳过（不重传、不覆盖）。
	if skipped, serr := skipExistingLocal(w.ios, w.it, w.opts.skipExisting); serr != nil {
		w.mu.Lock()
		*w.failed = append(*w.failed, fmt.Sprintf("%s: %v", w.it.remote, serr))
		w.mu.Unlock()
		return
	} else if skipped {
		// 跳过 ≠ 什么都不做：`--with-meta` 时本地文件仍需要侧车（否则「跳过的文件没有 meta」）。
		if w.opts.withMeta {
			if merr := writeMetaSidecarForDownloadQuiet(ctx, w.svc, w.it.remote, w.it.local); merr != nil {
				w.mu.Lock()
				*w.failed = append(*w.failed, fmt.Sprintf("%s: meta 侧车: %v", w.it.remote, merr))
				w.mu.Unlock()
				return
			}
		}
		// 打印必须在锁内：`done` 是共享计数（锁外读会与其它 goroutine 的 `done++` 竞争）。
		w.mu.Lock()
		*w.done++
		w.stats.AddSkipped(w.it.remote)
		w.ios.WriteOutLine("[%d/%d] 跳过（本地已存在且大小一致）: %s", *w.done, w.total, w.it.local)
		w.mu.Unlock()
		return
	}
	derr := downloadOneTarget(ctx, w.svc, w.it, w.opts.withMeta, w.opts.dec)
	// 完成即打印一行（互斥）：并发时用户能看到「第几个 / 哪个文件」，而不是静默到底。
	w.mu.Lock()
	*w.done++
	w.ios.WriteOutLine("[%d/%d] 下载: %s → %s", *w.done, w.total, w.it.remote, w.it.local)
	w.mu.Unlock()
	if derr != nil {
		w.mu.Lock()
		*w.failed = append(*w.failed, fmt.Sprintf("%s: %v", w.it.remote, derr))
		w.mu.Unlock()
		return
	}
	w.stats.AddFileDetail(w.it.local, w.it.remote, fileSizeOr(w.it.local), time.Since(start), "")
	w.mu.Lock()
	*w.ok++
	w.mu.Unlock()
}

// resolveDownloadLocal 返回单文件下载的**本地落点**（与 client 的默认规则一致：
// `--output` 为空时直接用远端路径）。
func resolveDownloadLocal(remote, outputPath string) string {
	if outputPath != "" {
		return outputPath
	}
	return filepath.FromSlash(remote)
}

// skipExistingSingle 判断单文件下载能否跳过（`--skip-existing` 的单文件路径）。
//
// 判据与 `-r` **完全同源**（`skipExistingLocal`：远端大小已知且本地大小相同），
// 只是大小需要额外一次 `Stat`（递归路径从目录列举里就有）。
func skipExistingSingle(ctx context.Context, svc *client.FileClient, ios cli.IOStreams,
	remote, outputPath string) (bool, error) {
	info, err := svc.Stat(ctx, remote)
	if err != nil {
		return false, err
	}
	it := localTarget{remote: remote, local: resolveDownloadLocal(remote, outputPath), size: info.Size}
	return skipExistingLocal(ios, it, true)
}

// skipSingleDownload 处理单文件 `--skip-existing`：已完整 ⇒ 打印一行并返回 done=true。
func skipSingleDownload(cmd *cobra.Command, ios cli.IOStreams, svc *client.FileClient,
	remote, outputPath string) (bool, error) {
	if !skipExistingOf(cmd) {
		return false, nil
	}
	skipped, err := skipExistingSingle(cmdContext(cmd), svc, ios, remote, outputPath)
	if err != nil {
		return false, fmt.Errorf("%s: %w", remote, err)
	}
	if !skipped {
		return false, nil
	}
	fmt.Fprintf(progressWriter(cmd, ios), "跳过（本地已存在且大小一致）: %s\n",
		resolveDownloadLocal(remote, outputPath))
	// 跳过 ≠ 什么都不做：`--with-meta` 时本地文件仍需要侧车（与 `-r` 的跳过分支一致）。
	if withMeta, _ := cmd.Flags().GetBool(flagWithMeta); withMeta {
		if merr := writeMetaSidecarForDownloadQuiet(cmdContext(cmd), svc, remote,
			resolveDownloadLocal(remote, outputPath)); merr != nil {
			// 与正常下载路径一致：错误带 `<remote>: ` 前缀（否则用户看不出是哪个文件）。
			return true, fmt.Errorf("%s: meta 侧车: %w", remote, merr)
		}
	}
	// **`--json` 契约**：跳过的单文件也必须输出一个 stats 文档（此前 stdout 为 0 字节，
	// 脚本拿不到任何东西）。跳过计入 `skipped`，与 `-r` 的统计口径一致。
	st := NewTransferStats()
	st.AddSkipped(remote)
	st.Finalize()
	printTransferStats(cmd, ios, st)
	return true, nil
}

// printPartialStats 在批量操作**部分失败**时输出已成功项的统计（仅文本模式）。
//
// `--json` 模式必须保持 stdout 单文档（错误对象由 main 的 reportError 输出）⇒ 这里跳过。
func printPartialStats(cmd *cobra.Command, ios cli.IOStreams, stats *TransferStats) {
	if stats == nil || stats.FileCount == 0 {
		return
	}
	if flagBool(cmd, "json") {
		// 交给 main 的错误对象一起输出（stdout 保持单文档）。
		setPartialStats(stats)
		return
	}
	printTransferStats(cmd, ios, stats)
}

// partialStats 暂存「批量部分失败」时的已成功项统计，供 `main.reportError` 合并进错误对象。
//
// 进程内只有一个命令在跑 ⇒ 单槽即可；用 atomic 是为了 `main` 与命令 goroutine 的安全交接。
var partialStats atomic.Pointer[TransferStats]

// setPartialStats 记录待合并的统计（`--json` 部分失败路径）。
func setPartialStats(st *TransferStats) { partialStats.Store(st) }

// takePartialStats 取走并清空（幂等：重复调用返回 nil）。
func takePartialStats() *TransferStats { return partialStats.Swap(nil) }

// rejectDirDownloadOutput 拒绝「下载输出路径是已存在目录」的用法（单文件/区间/分块/普通下载共用）。
//
// 为什么在下载前判：否则会先把整文件下到 `<dir>.part` 再在 rename 时失败，白白花带宽且
// 错误文案（`rename … file exists`）无法看出该怎么改。
func rejectDirDownloadOutput(outputPath string) error {
	if outputPath == "" {
		return nil
	}
	// 以路径分隔符结尾 = 用户意图是目录（即使该目录还不存在）：单文件下载需要**文件路径**。
	// 真机（2026-12-26）：`download vault:/a.bin ./newdir/` 会先把整文件下完，再在 rename 处
	// 报 `rename …/newdir/.part …/newdir/: file exists`，并且顺手建了空目录。
	if strings.HasSuffix(outputPath, "/") || strings.HasSuffix(outputPath, string(filepath.Separator)) {
		return fmt.Errorf("%s 以路径分隔符结尾（表示目录），不能作为单文件下载的输出路径；"+
			"请给出文件路径（如 %s），下载整个目录请用 `download -r`",
			outputPath, filepath.Join(outputPath, "<文件名>"))
	}
	st, err := os.Stat(outputPath)
	if err != nil || !st.IsDir() {
		return nil
	}
	return fmt.Errorf("%s 是目录，不能作为单文件下载的输出路径；"+
		"请给文件路径（如 %s），下载整个目录请用 `download -r`",
		outputPath, filepath.Join(outputPath, "<文件名>"))
}

// prepareSingleDownload 是单文件下载的前置步骤：**落点预检** + 解析区间参数。
//
// 落点预检在下载之前：输出路径已有同名目录时，别等整文件下完才在 rename 时失败
// （真机：`download vault:/a.bin ./outdir` 下满后报 `rename … .part /outdir: file exists`）。
func prepareSingleDownload(cmd *cobra.Command, outputPath string) (offset, length int64, rangeMode bool, err error) {
	if derr := rejectDirDownloadOutput(outputPath); derr != nil {
		return 0, 0, false, derr
	}
	return resolveRangeFlags(cmd)
}

// emptyRemoteDirError 为「`-r` 没规划到任何文件」给出准确的错误：
// 远端路径其实是**文件**时（`download -r vault:/a.bin out`），旧文案「远端目录为空或不存在」
// 会误导用户以为路径写错；补一次 Stat 区分「文件」与「空/不存在」。
func emptyRemoteDirError(ctx context.Context, svc *client.FileClient, remoteDir string) error {
	if info, err := svc.Stat(ctx, remoteDir); err == nil && info != nil && !info.IsDir {
		return fmt.Errorf("%s 是文件，不是目录：下载单文件请**去掉 -r**；下载目录请给目录路径", remoteDir)
	}
	return fmt.Errorf("远端目录为空或不存在: %s（用 `sclient list` 确认路径）", remoteDir)
}

// dispatchRecursiveDownload 校验并启动 `-r` 目录下载。
//
// `-r` 是**目录到目录**：缺本地目录参数时旧代码一路走到 `os.MkdirAll("")`
// ⇒ `创建本地目录 : mkdir : no such file or directory`（看不出要补参数）。
func dispatchRecursiveDownload(cmd *cobra.Command, ios cli.IOStreams, svc *client.FileClient,
	filename, outputPath string, dec downloadDecryptor) error {
	if outputPath == "" {
		return fmt.Errorf("--recursive 需要本地目录参数：`sclient download -r <远端目录> <本地目录>`")
	}
	jobs, _ := cmd.Flags().GetInt("jobs")
	return runRecursiveDownload(cmd, ios, svc, filename, outputPath, jobs, dec)
}

// annotateDownloadError 给单文件下载错误补「远端是目录」提示并加路径前缀。
//
// 真机：`download vault:/dir out.bin`（远端其实是目录、没加 -r）只报
// `下载失败 (状态码: 404): 文件不存在` ⇒ 用户以为路径写错。404 时补一次 Stat 区分。
func annotateDownloadError(ctx context.Context, svc *client.FileClient, remote string, err error) error {
	if errors.Is(err, client.ErrNotFound) && remoteIsDir(ctx, svc, remote) {
		return fmt.Errorf("%s: 是目录，不能作为单个文件下载；下载整个目录请用 `download -r <远端目录> <本地目录>`", remote)
	}
	return fmt.Errorf("%s: %w", remote, err)
}

// remoteIsDir 判断下载失败的远端路径是否其实是**目录**。
//
// 先 `Stat`（普通卷 IsDir 头）；某些卷（secretdata 等）对目录的 `Stat` 也返回 404
// （真机复验：`download --skip-existing v:/dir` 得 `not found: dir`）⇒ 再用 `List` 探测：
// 能列出内容即目录（空目录无法区分，退回原始 404 文案）。
func remoteIsDir(ctx context.Context, svc *client.FileClient, remote string) bool {
	if info, serr := svc.Stat(ctx, remote); serr == nil && info != nil && info.IsDir {
		return true
	}
	entries, lerr := svc.List(ctx, remote)
	return lerr == nil && len(entries) > 0
}

// shouldSuggestJobs 判断是否该提示「可用 --jobs 4」：未显式设置 `--jobs` 且串行且多于一个文件。
//
// 显式 `--jobs 1` 是用户的选择（带宽/配额可控）⇒ 不再反向安利 4（此前会自相矛盾地提示）。
func shouldSuggestJobs(cmd *cobra.Command, jobs, n int) bool {
	return !flagChanged(cmd, "jobs") && jobs <= 1 && n > 1
}

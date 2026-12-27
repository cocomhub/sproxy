// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0
//
// state-write-exempt: 本文件仅 flag 名/文案含 "meta-extra"/".meta"（无 os 写 meta/state
// 路径段——upload 走 client.Upload；meta 由服务端 sidecar 管理）。门禁误报逃生口。

package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/clientfactory"
	"github.com/cocomhub/sproxy/cmd/sclient/internal/state"
	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/cocomhub/sproxy/pkg/client"
	"github.com/spf13/cobra"
)

// uploadOptions 汇总 upload 命令的 flag 选项。
type uploadOptions struct {
	// skipExisting 把「目标已存在（409）」当**跳过**而非失败（批量重传的常用需求）。
	skipExisting bool
	metaExtra    map[string]any
	// metaManifest 非 nil ⇒ 按文件匹配清单里的 extra（优先于 metaExtra）。
	metaManifest *metaManifest
	// metaSidecar ⇒ 读取本地 `<file>.spxmeta.json`（显式 flag 更优先）。
	metaSidecar bool
	chunked     bool
	chunkedSet  bool
	concurrency int
	chunkSize   int64
	resume      bool
	encrypt     bool
	e2eeKeyHex  string
}

// NewCmdUpload 创建独立的 upload 命令工厂函数，使用 clientfactory.Factory 替代 buildFileClient。
func NewCmdUpload(factory clientfactory.Factory, ios cli.IOStreams, st *state.State) *cobra.Command {
	cmd := &cobra.Command{SilenceUsage: true, SilenceErrors: true,
		Use:   "upload <file1> [file2...]",
		Short: "上传一个或多个文件",
		Long: `上传一个或多个文件到 sproxy 服务端。
		文件路径中的目录结构会被保留。
		如：sclient upload dir/file.txt 会将文件保存到服务端的 storage_root/dir/file.txt

		受当前目录 (cd) 影响：相对路径会拼接当前目录前缀。
		使用 / 开头的绝对路径可以绕过当前目录。`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			targetDir, rest, perr := prepareUploadArgs(cmd, ios, st, args)
			if perr != nil {
				return perr
			}
			return runUpload(cmd, rest, factory, ios, st, targetDir)
		},
	}

	cmd.Flags().Bool("chunked", false, "启用分块上传模式")
	cmd.Flags().Bool("encrypt", false, "客户端 E2EE：上传前 AES-256-GCM 加密（零知识）")
	cmd.Flags().String("e2ee-key", "", "客户端 E2EE 密钥（64 hex 字符 = 32B）")
	cmd.Flags().Int64("chunk-size", 0, "分块大小 (默认 4MB)")
	cmd.Flags().Int("concurrency", 0, "上传并发数 (默认 4)")
	cmd.Flags().Bool("resume", true, "续传模式")
	// 目录上传（2026-12-10）：默认只接受文件——避免误把整棵树传上去；显式 --recursive 才递归。
	cmd.Flags().BoolP("recursive", "r", false, "递归上传目录（保留目录内相对结构）")
	cmd.Flags().Int("jobs", 1, "并发上传文件数（>1 时逐文件输出隔离，失败汇总）")
	cmd.Flags().String(flagMetaExtra, "", "随上传写入 .meta 的自定义元数据（JSON 或 @file.json；多文件时为全局一份）")
	cmd.Flags().Bool(flagMetaSidecar, false, "读取本地 `<file>.spxmeta.json` 并随上传写入（显式 --meta-extra/--meta-manifest 优先）")
	cmd.Flags().Bool("skip-existing", false, "目标已存在（服务端 409「同名文件」，与内容是否相同无关）时跳过并计为「跳过」，不判失败（默认仍按失败处理）")
	cmd.Flags().String(flagMetaManifest, "", "逐文件 meta 清单（JSONL：{\"path\":\"...\",\"extra\":{...}}；与 --meta-extra 互斥）")

	return cmd
}

// extraFor 返回某个上传文件应携带的 extra。优先级（显式 → 隐式）：
//
//	--meta-manifest（逐文件显式） > --meta-extra（全局显式） > 本地侧车（隐式）
//
// 侧车放最后：它是「默认随文件携带」，显式 flag 表达的是本次运行的覆盖意图。
// 侧车读取失败/非法 ⇒ 返回 error（绝不静默跳过用户数据）。
func (o uploadOptions) extraFor(it uploadItem) (map[string]any, error) {
	if o.metaManifest != nil {
		if e := o.metaManifest.extraFor(it); e != nil {
			return e, nil
		}
	}
	if len(o.metaExtra) > 0 {
		return o.metaExtra, nil
	}
	if !o.metaSidecar {
		return nil, nil
	}
	sc, err := loadSidecarMeta(it.local)
	if err != nil {
		return nil, err
	}
	if sc == nil {
		return nil, nil
	}
	return sc.Extra, nil
}

// sidecarTagsFor 返回该文件侧车里的 tags（仅 --meta-sidecar 时读取；无侧车 ⇒ nil）。
func (o uploadOptions) sidecarTagsFor(it uploadItem) ([]string, error) {
	if !o.metaSidecar {
		return nil, nil
	}
	sc, err := loadSidecarMeta(it.local)
	if err != nil {
		return nil, err
	}
	if sc == nil {
		return nil, nil
	}
	return sc.sidecarTags(), nil
}

// runUpload 执行 upload 命令主体。
func runUpload(cmd *cobra.Command, args []string, factory clientfactory.Factory, ios cli.IOStreams, st *state.State, targetDir string) error {
	svc, err := factory.NewClient(cmd)
	if err != nil {
		ios.WriteErrLine(errFmtInitClientPrint, err)
		return fmt.Errorf(errFmtInitClient, err)
	}

	chunkedFlag, _ := cmd.Flags().GetBool("chunked")
	chunkedSet := cmd.Flags().Changed("chunked")
	concurrency, _ := cmd.Flags().GetInt("concurrency")
	chunkSize, _ := cmd.Flags().GetInt64("chunk-size")
	resume, _ := cmd.Flags().GetBool("resume")
	recursive, _ := cmd.Flags().GetBool("recursive")
	jobs, _ := cmd.Flags().GetInt("jobs")
	encrypt, _ := cmd.Flags().GetBool("encrypt")
	e2eeKeyHex, _ := cmd.Flags().GetString("e2ee-key")
	metaExtraRaw, _ := cmd.Flags().GetString("meta-extra")
	metaExtra, merr := parseMetaExtraFlag(metaExtraRaw)
	if merr != nil {
		ios.WriteErrLine("--meta-extra 无效: %v", merr)
		return merr
	}
	manifest, merr2 := resolveMetaManifest(cmd, metaExtraRaw, ios)
	if merr2 != nil {
		return merr2
	}
	metaSidecar, _ := cmd.Flags().GetBool(flagMetaSidecar)
	skipExisting, _ := cmd.Flags().GetBool("skip-existing")
	opts := uploadOptions{skipExisting: skipExisting, metaExtra: metaExtra, metaManifest: manifest, metaSidecar: metaSidecar, chunked: chunkedFlag, chunkedSet: chunkedSet, concurrency: concurrency, chunkSize: chunkSize, resume: resume, encrypt: encrypt, e2eeKeyHex: e2eeKeyHex}

	// 传输进度（GB 级文件此前零输出直到结束）：client 的分块回调 → 限频渲染器。
	pr := newProgressPrinterFor(cmd, ios)
	svc.SetProgress(pr.Report)
	defer pr.Finish()

	ctx := cmdContext(cmd)
	// 传输统计收集（--json 输出 stats 字段；表格追加统计行）。
	stats := NewTransferStats()
	items, xerr := expandUploadArgs(args, recursive)
	if xerr != nil {
		return xerr
	}
	// 批量上传且未开并发 ⇒ 一次性提示（stderr，不污染 `--json` 的 stdout）。
	// 实测（本地加密卷，20×256KiB）：jobs=1 27.0s / jobs=4 14.4s / jobs=8 15.4s ⇒ 4 是拐点。
	if recursive && shouldSuggestJobs(cmd, jobs, len(items)) {
		ios.WriteErrLine("提示：%d 个文件正在串行上传；可用 --jobs 4 并发（实测约快 2×）", len(items))
	}
	// **远端路径冲突预检**（2026-12-11 数据完整性）：`upload a/x.txt b/x.txt <目标目录>` 时
	// 带目录/绝对本地路径只保留末段 ⇒ 两者远端都是 `<目标>/x.txt` ⇒ 后者静默覆盖前者。
	if cerr := detectRemotePathCollisions(items, st, targetDir); cerr != nil {
		return cerr
	}
	if jobs > 1 {
		if jerr := uploadItemsConcurrently(ctx, svc, items, progressIOStreams(cmd, ios), st, opts, stats, targetDir, jobs); jerr != nil {
			// 部分失败：已成功项的统计仍要可见（`--json` 除外，见 printPartialStats）。
			stats.Finalize()
			printPartialStats(cmd, ios, stats)
			return jerr
		}
	} else {
		progIO := progressIOStreams(cmd, ios)
		for _, it := range items {
			fmt.Fprintf(progIO.Out, "上传: %s\n", it.local)
			if uerr := uploadOneFile(ctx, svc, it, progIO, st, opts, stats, targetDir); uerr != nil {
				stats.Finalize()
				printPartialStats(cmd, ios, stats)
				return uerr
			}
		}
	}
	if verr := verifyManifestAllUsed(manifest, ios); verr != nil {
		return verr
	}
	stats.Finalize()
	printUploadSummary(cmd, ios, stats)
	return nil
}

// uploadItem 是一个待上传文件（remote 非空表示「由目录递归给出的相对路径」）。
type uploadItem struct {
	local  string
	remote string
}

// expandUploadArgs 展开命令行参数：文件原样透传；目录需 `--recursive`（保留目录内相对结构）。
//
// 为什么默认不递归：`upload <目录>` 若默认递归，误敲一次就会把整棵树传上去（不可撤销的配额消耗）。
// 目录 + 未加 --recursive ⇒ **明确报错**（此前是 "is a directory" 的底层错误，用户无从下手）。
func expandUploadArgs(args []string, recursive bool) ([]uploadItem, error) {
	out := make([]uploadItem, 0, len(args))
	for _, a := range args {
		info, err := os.Stat(a)
		if err != nil {
			if gerr := reversedUploadTargetError(a); gerr != nil {
				return nil, gerr
			}
			return nil, fmt.Errorf("无法访问 %s: %w", a, err)
		}
		if aerr := rejectExplicitUploadArtifact(a); aerr != nil {
			return nil, aerr
		}
		if !info.IsDir() {
			out = append(out, uploadItem{local: a})
			continue
		}
		if !recursive {
			return nil, fmt.Errorf("%s 是目录：上传目录内容请加 --recursive（默认只接受文件，避免误传整棵树）", a)
		}
		sub, derr := collectDirOrFail(a, recursive)
		if derr != nil {
			return nil, derr
		}
		out = append(out, sub...)
	}
	return out, nil
}

// collectDirUploadItems 递归收集目录下的普通文件（远端相对路径保留目录内结构）。
func collectDirUploadItems(dir string) ([]uploadItem, error) {
	base := filepath.Base(filepath.Clean(dir))
	var items []uploadItem
	werr := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		// 本地元数据/传输残留不是内容，绝不能上传（否则卷里出现 *.spxmeta.json / *.part 垃圾文件）：
		// 侧车是 meta（`upload --meta-sidecar` 才随源写入），`.part` 是下载/上传中断的残留。
		if isTransferArtifactPath(p) {
			return nil
		}
		rel, rerr := filepath.Rel(dir, p)
		if rerr != nil {
			return rerr
		}
		items = append(items, uploadItem{local: p, remote: path.Join(base, filepath.ToSlash(rel))})
		return nil
	})
	if werr != nil {
		return nil, fmt.Errorf("遍历目录 %s: %w", dir, werr)
	}
	return items, nil
}

// uploadOneFile 计算远端路径并分发到分块/加密分支上传。
func uploadOneFile(ctx context.Context, svc *client.FileClient, it uploadItem, ios cli.IOStreams, st *state.State, opts uploadOptions, stats *TransferStats, targetDir string) error {
	filePath := it.local
	useChunked := opts.chunked
	if !useChunked && !opts.chunkedSet {
		if stat, err := os.Stat(filePath); err == nil {
			useChunked = chooseChunkedMode(opts.chunked, opts.chunkedSet, stat.Size(), true)
		}
	}

	resolvePath := it.remote
	if resolvePath == "" {
		resolvePath = filePath
	}
	remotePath, err := resolveUploadRemotePath(st, resolvePath, targetDir)
	if err != nil {
		return fmt.Errorf("%s: %w", filePath, err)
	}
	fmt.Fprintf(ios.Out, "远端路径: %s\n", remotePath)

	// meta 相关失败也带路径：与上传/下载错误同一前缀层，调用方无需再从别处推断是哪个文件。
	extra, xerr := opts.extraFor(it)
	if xerr != nil {
		return fmt.Errorf("%s: %w", filePath, xerr)
	}
	tags, terr := opts.sidecarTagsFor(it)
	if terr != nil {
		return fmt.Errorf("%s: %w", filePath, terr)
	}
	var uerr error
	if useChunked {
		uerr = uploadChunked(ctx, svc, filePath, remotePath, ios, opts, stats, extra)
	} else {
		uerr = uploadPlain(ctx, svc, filePath, remotePath, ios, opts, stats, extra)
	}
	if uerr != nil {
		// `--skip-existing`：目标已有同名文件 ⇒ **跳过**（计为 skipped，不判失败）。
		if opts.skipExisting && errors.Is(uerr, client.ErrAlreadyExists) {
			reportSkippedUpload(ios, stats, filePath, remotePath, extra, tags)
			return nil
		}
		// **唯一的路径前缀层**：`sclient: <path>: 上传失败 (HTTP 409): …`。
		return fmt.Errorf("%s: %w", filePath, uerr)
	}
	return applySidecarTags(ctx, svc, remotePath, tags, ios)
}

// resolveUploadRemotePath 计算上传的**远端目标路径**：
//   - 给了目标 URI 目录（`upload <本地…> <卷>:/<目录>`）⇒ 远端 = 目标目录 + **本地相对路径**
//     （保留目录结构；目标目录已由调用方解析为**卷根起算**的绝对路径）；
//   - 未给 ⇒ 回落既有语义（相对路径拼当前工作目录，`/` 开头绕过 cwd）。
func resolveUploadRemotePath(st *state.State, filePath, targetDir string) (string, error) {
	return resolveUploadRemotePathWith(st, filePath, targetDir, runtime.GOOS == "windows")
}

// resolveUploadRemotePathWith 是 resolveUploadRemotePath 的可测实现（windows 显式传入，
// 使盘符判定在两个平台上都能被断言）。
func resolveUploadRemotePathWith(st *state.State, filePath, targetDir string, windows bool) (string, error) {
	local := filepath.ToSlash(filepath.Clean(filePath))
	absolute := localPathIsAbsolute(local, windows)
	if targetDir == "" {
		// 绝对本地路径只保留末段：否则远端会变成 `<cwd>/D:/work/a.txt`（实测被服务端
		// 以「文件名包含非法字符 ':'」400 拒绝）。与下方目标 URI 分支语义一致。
		if absolute {
			return st.ResolveRemotePathOrErr(path.Base(local))
		}
		return st.ResolveRemotePathOrErr(local)
	}
	base := strings.TrimLeft(local, "/")
	if absolute {
		// 绝对本地路径：只保留末段（避免把本地根写进远端）。
		base = path.Base(local)
	}
	// **上传接口要求相对路径**（服务端拒绝绝对路径：`文件名不能是绝对路径`）⇒ 目标 URI 目录与本地
	// 相对结构拼接后去掉前导 `/`（`vault:/` ⇒ `d.bin`；`vault:/sub` ⇒ `sub/a/d.bin`）。
	joined := path.Join(strings.TrimPrefix(targetDir, "/"), base)
	return strings.TrimPrefix(joined, "/"), nil
}

// localPathIsAbsolute 判定本地路径是否绝对（POSIX `/…` 或 Windows 盘符 `C:/…`）。
// windows 显式传入，便于两个平台都断言盘符分支。
func localPathIsAbsolute(p string, windows bool) bool {
	return strings.HasPrefix(p, "/") || isWindowsDrivePath(p, windows)
}

// uploadChunked 以分块模式上传单个文件并把结果写入传输统计。
func uploadChunked(ctx context.Context, svc *client.FileClient, filePath, remotePath string, ios cli.IOStreams, opts uploadOptions, stats *TransferStats, extra map[string]any) error {
	chunkOpts := []client.ChunkedOption{
		client.WithChunkedResume(opts.resume),
	}
	chunkOpts = appendChunkedMetaExtra(chunkOpts, extra)
	if opts.chunkSize > 0 {
		chunkOpts = append(chunkOpts, client.WithChunkedChunkSize(opts.chunkSize))
	}
	if opts.concurrency > 0 {
		chunkOpts = append(chunkOpts, client.WithChunkedConcurrency(opts.concurrency))
	}
	fileStart := time.Now()
	// **分块路径也必须加密**（2026-12-11 真机：此前完全忽略 --encrypt ⇒ 上传明文）。
	upPath, srcMTime, cleanup, perr := prepareUploadSource(filePath, opts.encrypt, opts.e2eeKeyHex, opts.resume)
	if perr != nil {
		return perr
	}
	defer cleanup()
	if srcMTime > 0 {
		chunkOpts = append(chunkOpts, client.WithChunkedMTime(srcMTime))
	}
	result, err := svc.ChunkedUpload(ctx, upPath, remotePath, chunkOpts...)
	if err != nil {
		// `--skip-existing` 命中「目标已存在」时由调用方按跳过处理 ⇒ 此处不打印失败行
		// （否则用户在「跳过」之前先看到一句「分块上传失败」，误以为出错了）。
		if isSkipHandledUploadError(opts, err) {
			return err
		}
		fmt.Fprintf(ios.ErrOut, "分块上传失败: %s %v\n", filePath, err)
		// 路径前缀由 `uploadOneFile` **统一加一层**（否则「单文件 + 并发汇总」会三重重复）。
		return err
	}
	// 分块成功率：totalChunks 已知 + 最终 mismatch 为空 = 全成功；
	// 失败路径已 return，此处成功分支 mismatch 恒为空（成功率 100%）。
	if result.TotalChunks > 0 {
		stats.SetChunkSuccessRate(result.TotalChunks, len(result.MismatchChunks))
	}
	stats.AddFileDetail(remotePath, remotePath, fileSizeOr(filePath), time.Since(fileStart), result.Outcome)
	fmt.Fprintf(ios.Out, "成功%s: %v, 消息: %s\n", outcomeLabel(result.Outcome), result.Success, result.Message)
	if result.FileChecksum != "" {
		fmt.Fprintf(ios.Out, "文件 SHA-256: %s\n", result.FileChecksum)
	}
	return nil
}

// uploadPlain 以普通模式上传单个文件（可选客户端 E2EE 加密）。
func uploadPlain(ctx context.Context, svc *client.FileClient, filePath, remotePath string, ios cli.IOStreams, opts uploadOptions, stats *TransferStats, extra map[string]any) error {
	fileStart := time.Now()
	upPath, srcMTime, cleanup, perr := prepareUploadSource(filePath, opts.encrypt, opts.e2eeKeyHex, opts.resume)
	if perr != nil {
		return perr
	}
	defer cleanup()
	result, err := svc.Upload(ctx, upPath, remotePath, client.WithMetaExtra(extra), client.WithFileMTime(srcMTime))
	if err != nil {
		// 同上：会按跳过处理时不打印失败行（否则用户先看到「上传失败」噪声）。
		if isSkipHandledUploadError(opts, err) {
			return err
		}
		fmt.Fprintf(ios.ErrOut, "上传失败: %s %v\n", filePath, err)
		if result != nil {
			fmt.Fprintf(ios.ErrOut, "服务端消息: %s\n", result.Message)
		}
		// 同上：路径由调用方统一补。
		return err
	}
	stats.AddFileDetail(remotePath, remotePath, fileSizeOr(filePath), time.Since(fileStart), result.Outcome)
	fmt.Fprintf(ios.Out, "成功%s: %v, 消息: %s\n", outcomeLabel(result.Outcome), result.Success, result.Message)
	if result.Checksum != "" {
		fmt.Fprintf(ios.Out, "文件 SHA-256: %s\n", result.Checksum)
	}
	return nil
}

// fileSizeOr 返回本地文件的字节大小；stat 失败返回 0（传输统计尽力而为，不阻塞上传）。
func fileSizeOr(path string) int64 {
	st, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return st.Size()
}

// e2eeKeyFromHex 解析 64 hex 字符密钥（32B）。
func e2eeKeyFromHex(hexStr string) ([]byte, error) {
	if len(hexStr) != 64 {
		return nil, fmt.Errorf("e2ee: 密钥必须 64 hex 字符（32B）")
	}
	key, err := hex.DecodeString(hexStr)
	if err != nil || len(key) != 32 {
		return nil, fmt.Errorf("e2ee: 密钥必须 64 hex 字符（32B）")
	}
	return key, nil
}

// uploadItemsConcurrently 并发上传多个文件（`--jobs>1`）。
//
// 输出隔离：每个文件的进度/成功行写进独立 buffer，**完成后一次性打印**（并发下不交错）。
// 进度回调在并发模式关闭（client 级回调是全局的，多文件同时回调会把百分比混成一个数）。
// 失败**不中断其余文件**（批量场景尽最大努力），最后汇总返回（含失败文件清单）。
func uploadItemsConcurrently(ctx context.Context, svc *client.FileClient, items []uploadItem,
	ios cli.IOStreams, st *state.State, opts uploadOptions, stats *TransferStats, targetDir string, jobs int) error {
	if jobs < 2 {
		jobs = 2
	}
	if sp, ok := any(svc).(progressSettable); ok {
		sp.SetProgress(nil)
	}
	type res struct {
		out string
		err error
		it  uploadItem
	}
	results := make([]res, len(items))
	sem := make(chan struct{}, jobs)
	var wg sync.WaitGroup
	var mu sync.Mutex
	printed := 0
	for i, it := range items {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, it uploadItem) {
			defer wg.Done()
			defer func() { <-sem }()
			var buf bytes.Buffer
			fileIO := cli.IOStreams{Out: &buf, ErrOut: &buf}
			err := uploadOneFile(ctx, svc, it, fileIO, st, opts, stats, targetDir)
			results[i] = res{out: buf.String(), err: err, it: it}
			// 完成即打印（带互斥），避免全部结束后才一口气输出。
			mu.Lock()
			printed++
			prefix := fmt.Sprintf("[%d/%d] 上传: %s", printed, len(items), it.local)
			ios.WriteOutLine("%s", prefix)
			for ln := range strings.SplitSeq(strings.TrimRight(buf.String(), "\n"), "\n") {
				if ln != "" {
					ios.WriteOutLine("  %s", ln)
				}
			}
			mu.Unlock()
		}(i, it)
	}
	wg.Wait()
	var failed []string
	for _, r := range results {
		if r.err != nil {
			// **带原因**（与 download 的 `remote: err` 对称）：`r.err` 已含文件路径
			// （由 `uploadOneFile` 统一加），这里不能再拼 local（否则 `path: path: …`）。
			failed = append(failed, r.err.Error())
		}
	}
	return uploadFailureSummary(failed, len(items))
}

// uploadFailureSummary 汇总并发上传的失败项（唯一实现，便于单测）。
func uploadFailureSummary(failed []string, total int) error {
	if len(failed) == 0 {
		return nil
	}
	return fmt.Errorf("并发上传：%d/%d 个文件失败：%s", len(failed), total, strings.Join(failed, "; "))
}

// appendChunkedMetaExtra 在 extra 非空时追加 init 阶段的 meta_extra 选项。
//
// 为什么单独成函数（2026-12-10）：`--meta-extra` 此前只走 plain 路径，超过自动分块阈值的
// 文件**静默丢弃** meta；抽出来使其可被单测锁定（防再次漏接）。
func appendChunkedMetaExtra(opts []client.ChunkedOption, extra map[string]any) []client.ChunkedOption {
	if len(extra) == 0 {
		return opts
	}
	return append(opts, client.WithChunkedMetaExtra(extra))
}

// resolveMetaManifest 解析 `--meta-manifest`（与 `--meta-extra` 互斥）。
func resolveMetaManifest(cmd *cobra.Command, metaExtraRaw string, ios cli.IOStreams) (*metaManifest, error) {
	path, _ := cmd.Flags().GetString(flagMetaManifest)
	if path == "" {
		return nil, nil
	}
	if metaExtraRaw != "" {
		ios.WriteErrLine("--%s 与 --%s 互斥（全局一份 vs 逐文件一份）", flagMetaManifest, flagMetaExtra)
		return nil, fmt.Errorf("--%s 与 --%s 互斥", flagMetaManifest, flagMetaExtra)
	}
	m, err := loadMetaManifest(path)
	if err != nil {
		ios.WriteErrLine("meta 清单无效: %v", err)
		return nil, err
	}
	return m, nil
}

// verifyManifestAllUsed 上传结束后校验清单每条都被匹配（防 path 写错导致静默漏 meta）。
func verifyManifestAllUsed(m *metaManifest, ios cli.IOStreams) error {
	if m == nil {
		return nil
	}
	unused := m.unusedKeys()
	if len(unused) == 0 {
		return nil
	}
	ios.WriteErrLine("meta 清单有 %d 条未被任何上传文件匹配（检查 path）: %s", len(unused), strings.Join(unused, ", "))
	return fmt.Errorf("meta 清单有未匹配条目")
}

// applySidecarTags 在上传成功后写入侧车携带的 tags。
//
// 为什么在上传后单独写：tags 是一等公民字段（`POST /api/files/meta/tags`），上传请求体不携带；
// 失败时**不谎报成功**——文件已上传，明确提示可重试的补救命令。
func applySidecarTags(ctx context.Context, svc *client.FileClient, remotePath string, tags []string, ios cli.IOStreams) error {
	if len(tags) == 0 {
		return nil
	}
	if err := svc.SetTags(ctx, remotePath, tags); err != nil {
		// 能力缺失（HTTP 501）是**该卷的限制**，不是本次上传失败：明确提示并跳过。
		if errors.Is(err, client.ErrUnsupported) {
			ios.WriteErrLine("提示：该卷不支持标签（服务端 501），已跳过 tags；上传本身成功")
			return nil
		}
		ios.WriteErrLine("提示：文件已上传，但 tags 写入失败（%v）；可重试 `sclient meta set %s --extra ...` 或重新上传", err, remotePath)
		return fmt.Errorf("写入 tags 失败（文件已上传）: %w", err)
	}
	return nil
}

// prepareUploadArgs 解析 `upload <本地…> [<卷>:/<目录>]` 的卷寻址与前置校验（fail-fast）。
//
// 卷寻址（用户口径 2026-10-14：唯一方式 = 路径内卷 URI，无 --volume）：
//   - 位置参数是**本地文件路径** ⇒ 目标卷/目录由**目标 URI** 给出（最后一个含 `:/` 的参数）；
//   - 未给目标 URI ⇒ 用当前工作目录所在卷（`cd <卷名>:/…`），否则 auto。
func prepareUploadArgs(cmd *cobra.Command, ios cli.IOStreams, st *state.State, args []string) (string, []string, error) {
	targetDir := ""
	if n := len(args); n > 0 {
		if vol, path, ok := splitVolumeURI(args[n-1]); ok {
			if err := setSourceVolume(cmd, vol); err != nil {
				return "", nil, err
			}
			targetDir = path
			args = args[:n-1]
			if len(args) == 0 {
				ios.WriteErrLine("缺少本地文件参数（目标 URI %q 之后无文件）", vol+":"+path)
				return "", nil, fmt.Errorf("上传参数不足")
			}
		}
	}
	if err := applyStateVolume(cmd, st); err != nil {
		return "", nil, err
	}
	if verr := validateUploadFlagCombos(cmd); verr != nil {
		return "", nil, verr
	}
	return targetDir, args, nil
}

// reversedUploadTargetError 识别「把目标 URI 放到前面」的误用并指路（**唯一实现**）。
//
// `upload -r vaultlocal:/x ./src` 会把远端 URI 当本地路径 stat ⇒ 此前只说
// 「无法访问 vaultlocal:/x: no such file」，用户误以为远端不存在（2026-12-11 实测）。
func reversedUploadTargetError(arg string) error {
	vol, path, ok := splitVolumeURI(arg)
	if !ok {
		return nil
	}
	return fmt.Errorf("%q 是远端路径（卷 %s:/%s）；**目标 URI 必须放在最后一个参数**："+
		"`sclient upload <本地文件…> %s:/<目录>`", arg, vol, strings.TrimPrefix(path, "/"), vol)
}

// collectDirOrFail 收集目录文件；空目录**显式报错**（2026-12-11：此前静默成功，
// 与 `download -r` 的「远端目录为空」报错对称）。
func collectDirOrFail(dir string, recursive bool) ([]uploadItem, error) {
	if !recursive {
		return nil, fmt.Errorf("%s 是目录：上传目录内容请加 --recursive（默认只接受文件，避免误传整棵树）", dir)
	}
	sub, derr := collectDirUploadItems(dir)
	if derr != nil {
		return nil, derr
	}
	if len(sub) == 0 {
		return nil, fmt.Errorf("目录 %s 内没有可上传的文件（已跳过 meta 侧车 `*.spxmeta.json` 与传输残留 `*.part`；"+
			"请检查路径或去掉 --recursive）", dir)
	}
	return sub, nil
}

// detectRemotePathCollisions 预检「多个本地文件映射到同一远端路径」并报错（唯一实现）。
//
// 冲突判据与实际上传完全同源：复用 `resolveUploadRemotePath`（不另写一套路径规则）。
func detectRemotePathCollisions(items []uploadItem, st *state.State, targetDir string) error {
	seen := make(map[string]string, len(items))
	for _, it := range items {
		resolvePath := it.remote
		if resolvePath == "" {
			resolvePath = it.local
		}
		remote, err := resolveUploadRemotePath(st, resolvePath, targetDir)
		if err != nil {
			return err
		}
		// **同一本地文件重复传**不算冲突（幂等重传，既有行为；E2E 里有此用法）。
		if prev, dup := seen[remote]; dup && prev != it.local {
			return fmt.Errorf("多个本地文件会写到同一远端路径 %q：%v 与 %v（请改用不同目标目录或调整本地文件名）",
				remote, prev, it.local)
		}
		seen[remote] = it.local
	}
	return nil
}

// isPartialDownloadPath 判断路径是否是「传输残留」（`.part` 工作文件）。
func isPartialDownloadPath(p string) bool {
	return strings.HasSuffix(strings.ToLower(filepath.Base(p)), ".part")
}

// isTransferArtifactPath 判断递归上传时应**静默跳过**的本地文件（元数据 / 传输残留）。
//
// 为什么静默跳过而不是报错：目录里出现这些文件是正常现象（下载未完成、meta 侧车同目录），
// 逐个报错会让「上传整棵树」不可用。
func isTransferArtifactPath(p string) bool {
	return isMetaSidecarPath(p) || isPartialDownloadPath(p)
}

// rejectExplicitUploadArtifact 对**显式指定**的本地元数据/传输残留报错并指路。
//
// 为什么报错而不是静默跳过：用户明确点了这个文件 ⇒ 静默忽略会让他以为已上传成功。
// 递归上传则由 `isTransferArtifactPath` 静默跳过（同目录出现这些文件是常态）。
func rejectExplicitUploadArtifact(path string) error {
	if isMetaSidecarPath(path) {
		return fmt.Errorf("%s 是 meta 侧车文件（本地元数据，不上传）；用 --meta-sidecar 让它随源文件一起写入", path)
	}
	if isPartialDownloadPath(path) {
		return fmt.Errorf("%s 是未完成的下载残留（.part）：请先完成/删除该下载，再上传完整文件", path)
	}
	return nil
}

// printUploadSummary 输出「全部跳过」总结行 + 传输统计（唯一实现）。
//
// 全部被跳过（`--skip-existing`）时明确说「无需上传」，否则「文件 0」会被误读成失败；
// 与 download 的「无需下载」对称。
func printUploadSummary(cmd *cobra.Command, ios cli.IOStreams, stats *TransferStats) {
	if stats.FileCount == 0 && stats.Skipped > 0 {
		fmt.Fprintf(progressWriter(cmd, ios), "无需上传：%d 个文件已存在（目标已有同名文件）\n", stats.Skipped)
	}
	buildFormatterWithWriter(ios.Out, cmd).PrintTransferStats(stats)
}

// reportSkippedUpload 输出 `--skip-existing` 跳过信息并记入统计。
//
// 跳过时**没有发出写请求** ⇒ 本次给出的 meta/tags 都没落到远端（此前静默丢弃）；
// 有这类请求时补一行提示与更新入口（`meta set` / `tag set`）。
func reportSkippedUpload(ios cli.IOStreams, stats *TransferStats, filePath, remotePath string,
	extra map[string]any, tags []string) {
	stats.AddSkipped(remotePath)
	fmt.Fprintf(ios.Out, "跳过（目标已存在）: %s → %s\n", filePath, remotePath)
	if len(extra) > 0 || len(tags) > 0 {
		fmt.Fprintf(ios.Out, "  注意：本次的 meta/tags 未应用到远端（未上传）；"+
			"如需更新请用 `sclient meta set` / `sclient tag set`\n")
	}
}

// isSkipHandledUploadError 判断该错误是否会被 `--skip-existing` 当作「跳过」处理
// （命中时不应先打印「上传失败」噪声）。
func isSkipHandledUploadError(opts uploadOptions, err error) bool {
	return opts.skipExisting && errors.Is(err, client.ErrAlreadyExists)
}

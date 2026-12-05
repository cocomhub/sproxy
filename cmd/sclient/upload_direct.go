// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"net/http"

	"github.com/cocomhub/sproxy/internal/httpx"

	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/clientfactory"
	"github.com/cocomhub/sproxy/cmd/sclient/internal/state"
	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/cocomhub/sproxy/pkg/client"
	"github.com/cocomhub/sproxy/pkg/httpc"
	"github.com/spf13/cobra"
)

// NewCmdUploadDirect 创建 `upload-direct <backend> <file> [file2...]` 命令：
// 经服务端签发 PUT 预签名 URL → 客户端直传 S3 → 服务端 complete 登记。
// 大文件绕过服务端带宽（roadmap 3.3 签名 v4 直传闭环）。
func NewCmdUploadDirect(factory clientfactory.Factory, ios cli.IOStreams, st *state.State) *cobra.Command {
	var remotePath string
	var metaExtraRaw string
	cmd := &cobra.Command{SilenceUsage: true, SilenceErrors: true,
		Annotations: map[string]string{clientfactory.AnnotationAPIOnly: "true"},
		Use:         "upload-direct <backend> <file1> [file2...]",
		Short:       "直传文件到外部后端（S3 预签名，绕过服务端）",
		Long: `经服务端签发 PUT 预签名 URL，客户端直传对象存储（当前 s3），完成后服务端登记。
		<backend> 是已注册后端类型（GET /api/backends 可查，如 s3）。
		受当前目录 (cd) 影响：相对路径会拼接当前目录前缀。
		如：sclient upload-direct s3 dir/file.txt`,
		Args: cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			svc, err := factory.NewClient(cmd)
			if err != nil {
				ios.WriteErrLine(errFmtInitClientPrint, err)
				return fmt.Errorf(errFmtInitClient, err)
			}
			metaExtra, merr := parseMetaExtraFlag(metaExtraRaw)
			if merr != nil {
				ios.WriteErrLine("--meta-extra 无效: %v", merr)
				return merr
			}
			backend := args[0]
			ctx := cmd.Context()
			for _, filePath := range args[1:] {
				rel := remotePath
				if rel == "" {
					rel = filepath.ToSlash(filepath.Clean(filePath))
				}
				if resolved, err := st.ResolveRemotePathOrErr(rel); err == nil {
					rel = resolved
				}
				if err := directUpload(ctx, svc, backend, filePath, rel, metaExtra, ios); err != nil {
					return err
				}
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&remotePath, "remote-path", "", "服务端卷内目标路径（默认 = 本地相对路径）")
	cmd.Flags().StringVar(&metaExtraRaw, "meta-extra", "", "随直传登记写入的元数据（JSON 或 @file.json）")
	return cmd
}

// directUpload 单个文件：签发 → 直传 → 登记。
// directUploadMaxRetries 是直传 PUT 失败的最大重试次数（前 N-1 次失败 + 最后一次）。
const directUploadMaxRetries = 3

// directUploadRetryDelay 是第 attempt 次重试前的退避延迟（指数：1s、2s、4s）。
// 测试注入为毫秒级（见 upload_direct_retry_test.go init）。
var directUploadRetryDelay = func(attempt int) time.Duration {
	return time.Duration(1<<attempt) * time.Second
}

// directUpload 单个文件：签发 → 直传 → 登记。PUT 5xx/网络失败自动重试
// （指数退避 + 每次重试前重新签发——presigned URL 有有效期，过期需新签名）。
func directUpload(ctx context.Context, svc *client.FileClient, backend, localPath, rel string, metaExtra map[string]any, ios cli.IOStreams) error {
	f, err := os.Open(localPath)
	if err != nil {
		return fmt.Errorf("打开文件: %w", err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return fmt.Errorf("stat 文件: %w", err)
	}
	fileSize := st.Size()
	// 内容摘要：complete 登记必需（2026-10-14 P0）——服务端无法在直传后廉价读取对象内容，
	// 故由客户端声明 size + sha256，服务端据此记账（双账本）并写入 checksum 台账。
	sha, shaErr := fileSHA256(localPath)
	if shaErr != nil {
		return fmt.Errorf("计算内容摘要: %w", shaErr)
	}

	// 隔离 transport（不共享默认客户端——测试铁律；netutil.IsolatedTransport 无全局状态）。
	putClient := httpc.NewHTTPClient(httpc.Options{Isolated: true})
	defer putClient.CloseIdleConnections()

	// PUT 5xx/网络失败自动重试（指数退避 + 每次重试前重新签发——presigned URL 有
	// 有效期，过期需新签名）。
	var putErr error
	for attempt := 1; attempt <= directUploadMaxRetries; attempt++ {
		attemptErr, fatal := directUploadAttempt(ctx, svc, putClient, backend, localPath, rel, fileSize)
		if fatal {
			return attemptErr
		}
		putErr = attemptErr
		if putErr != nil && attempt < directUploadMaxRetries {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(directUploadRetryDelay(attempt)):
			}
			continue
		}
		break
	}
	if putErr != nil {
		return putErr
	}

	// 3. complete 登记（服务端校验存在性/size + 双账本记账 + 元数据/checksum 台账）。
	if err := completeDirectUpload(ctx, svc, backend, rel, fileSize, sha, st.ModTime(), metaExtra); err != nil {
		return err
	}
	fmt.Fprintf(ios.Out, "直传完成: %s → %s/%s\\n", localPath, backend, rel)
	return nil
}

// completeDirectUpload 只做 presign complete 登记（含 mtime/meta-extra 头）。
func completeDirectUpload(ctx context.Context, svc *client.FileClient, backend, rel string, fileSize int64, sha string, mtime time.Time, metaExtra map[string]any) error {
	completeURL := "/api/backends/" + backend + "/presign/complete?path=" + rel +
		"&size=" + strconv.FormatInt(fileSize, 10) + "&sha256=" + sha
	headers := make(http.Header)
	headers.Set(httpx.HeaderFileMTime, strconv.FormatInt(mtime.UnixNano(), 10))
	if encoded, encErr := client.EncodeMetaExtraHeader(metaExtra); encErr != nil {
		return fmt.Errorf("meta-extra 编码: %w", encErr)
	} else if encoded != "" {
		headers.Set("X-File-Meta-Extra", encoded)
	}
	var completeResp map[string]string
	if err := svc.DoJSONWithHeaders(ctx, "POST", completeURL, headers, nil, &completeResp); err != nil {
		return fmt.Errorf("直传登记: %w", err)
	}
	return nil
}

// fileSHA256 计算本地文件 SHA-256（小写十六进制）。直传登记用：服务端据 size+sha256
// 记账并写入 checksum 台账（服务端不重算——重算需完整下载对象，成本不可接受）。
func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// directUploadAttempt 一次直传尝试：签发 PUT 预签名 URL（每次重试重新签发——防 URL
// 过期）→ 直传 S3（普通 HTTP PUT；预签名 URL 自带鉴权）→ 判定结果。
// 返回 (err, fatal)：fatal=true 表示不可重试错误（签发失败/4xx），调用方立即返回；
// fatal=false 且 err 非 nil 表示 5xx/网络失败（可重试）；两者皆 nil 表示成功。
func directUploadAttempt(ctx context.Context, svc *client.FileClient, putClient *http.Client, backend, localPath, rel string, fileSize int64) (error, bool) {
	// 1. 签发 PUT 预签名 URL（每次重试重新签发——防 URL 过期）。
	var presign struct {
		URL string `json:"url"`
	}
	if err := svc.DoJSON(ctx, "POST", "/api/backends/"+backend+"/presign?path="+rel+"&method=PUT", nil, &presign); err != nil {
		return fmt.Errorf("签发预签名 URL: %w", err), true
	}
	if presign.URL == "" {
		return fmt.Errorf("服务端返回空预签名 URL"), true
	}

	// 2. 直传 S3（普通 HTTP PUT；预签名 URL 自带鉴权）。**每次重试用新文件句柄**
	// （http.Transport 会 Close *os.File 请求体——重试必须重开，不能复用已关句柄）。
	putFile, perr := os.Open(localPath)
	if perr != nil {
		return fmt.Errorf("重开文件: %w", perr), true
	}
	putReq, perr := http.NewRequestWithContext(ctx, http.MethodPut, presign.URL, putFile)
	if perr != nil {
		putFile.Close()
		return fmt.Errorf("构造 PUT 请求: %w", perr), true
	}
	putReq.ContentLength = fileSize
	putReq.Header.Set("Content-Type", "application/octet-stream")
	putResp, perr := putClient.Do(putReq)
	_ = putFile.Close() // 请求体已消费（成功或失败），句柄回收（幂等）
	if perr != nil {
		return fmt.Errorf("直传 PUT: %w", perr), false
	}
	_, _ = io.Copy(io.Discard, putResp.Body)
	putResp.Body.Close()
	if putResp.StatusCode >= 300 {
		if putResp.StatusCode >= 500 {
			return fmt.Errorf("直传失败 %d（可重试）", putResp.StatusCode), false
		}
		b, _ := io.ReadAll(io.LimitReader(putResp.Body, 4096))
		return fmt.Errorf("直传失败 %d: %s", putResp.StatusCode, string(b)), true
	}
	return nil, false
}

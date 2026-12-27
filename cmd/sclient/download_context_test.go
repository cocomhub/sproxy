// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/cocomhub/sproxy/pkg/client"
)

// ctxAwareDownloader 记录是否观察到已取消的 ctx（用于验证命令 context 被真正传入）。
type ctxAwareDownloader struct {
	sawCanceled atomic.Bool
}

func (d *ctxAwareDownloader) DownloadResumable(ctx context.Context, remote, local string) error {
	if err := ctx.Err(); err != nil {
		d.sawCanceled.Store(true)
		return err
	}
	return os.WriteFile(local, []byte("x"), 0o644)
}

func (d *ctxAwareDownloader) GetFileMetaInfo(ctx context.Context, filename string) (client.FileMetaInfo, error) {
	return client.FileMetaInfo{}, nil
}

// TestRunManifestDownload_UsesCommandContext 锁定清单下载**使用命令 context**：
// 此前传 `context.Background()` ⇒ 调用方取消/超时都不生效。
func TestRunManifestDownload_UsesCommandContext(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cmd := &cobra.Command{}
	cmd.SetContext(ctx)

	size := int64(1)
	entries := []downloadManifestEntry{
		{Remote: "v/a.bin", Local: filepath.Join(t.TempDir(), "a.bin"), Size: &size},
	}
	d := &ctxAwareDownloader{}
	ios := cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}
	err := runManifestDownload(cmd, ios, d, entries, "m.jsonl", downloadOpts{jobs: 1})
	if err == nil {
		t.Fatal("ctx 已取消时应失败")
	}
	if !d.sawCanceled.Load() {
		t.Fatalf("下载应收到已取消的 ctx（命令 context 未传下去）：%v", err)
	}
}

// TestRunRecursiveDownload_UsesCommandContext 同上（`-r` 路径此前用 context.Background()）。
func TestRunRecursiveDownload_UsesCommandContext(t *testing.T) {
	t.Parallel()
	hit := make(chan struct{}, 1)
	release := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case hit <- struct{}{}:
		default:
		}
		select {
		case <-r.Context().Done(): // 请求被取消才返回
		case <-release: // 测试收尾时放行，避免 ts.Close 等挂起请求
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"files":[]}`))
		}
	}))
	t.Cleanup(ts.Close)
	t.Cleanup(func() { close(release) }) // LIFO：先放行再关 server

	ctx, cancel := context.WithCancel(context.Background())
	cmd := &cobra.Command{}
	cmd.SetContext(ctx)
	svc := client.NewFileClient(ts.URL)

	done := make(chan error, 1)
	go func() {
		done <- runRecursiveDownload(cmd, cli.IOStreams{Out: io.Discard, ErrOut: io.Discard},
			svc, "v/dir", t.TempDir(), 1, downloadDecryptor{})
	}()
	// 等请求到达后取消；若 ctx 未下传，下载会一直挂住（下面超时即失败）。
	select {
	case <-hit:
	case <-time.After(2 * time.Second):
		t.Fatal("未发出列举请求")
	}
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("ctx 取消后应返回错误")
		}
		if !strings.Contains(err.Error(), "context canceled") && !strings.Contains(err.Error(), "canceled") {
			t.Logf("返回错误（可接受）：%v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("runRecursiveDownload 未响应 context 取消（可能仍用 Background）")
	}
}

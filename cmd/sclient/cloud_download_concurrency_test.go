// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"io"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/clientfactory"
	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/cocomhub/sproxy/pkg/client"
)

// TestCloudDownloadCmd_RejectsNegativeConcurrency 锁定三个 cloud 下载命令的 --concurrency
// 负数必须报错（不得静默当 0 = 不限制）：旧实现 `client.WithDownloadConcurrency(n)` 在
// `limit <= 0` 时按不限制处理，用户传 -1 反而得到最大并发。
func TestCloudDownloadCmd_RejectsNegativeConcurrency(t *testing.T) {
	t.Parallel()
	ios := cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}
	factory := clientfactory.NewMock(client.NewFileClient("http://127.0.0.1:1"), nil)
	cmds := []struct {
		name string
		run  func() error
	}{
		{"download", func() error {
			c := NewCmdCloudDownloadFile(factory, ios, nil)
			c.SetArgs([]string{"--concurrency", "-1", "t1"})
			return c.Execute()
		}},
		{"download-archive", func() error {
			c := NewCmdCloudDownloadArchive(factory, ios, nil)
			c.SetArgs([]string{"--concurrency", "-1", "a.tar.gz"})
			return c.Execute()
		}},
		{"group-download", func() error {
			c := NewCmdCloudGroupDownload(factory, ios, nil)
			c.SetArgs([]string{"--concurrency", "-1", "g1", "s1"})
			return c.Execute()
		}},
	}
	for _, tc := range cmds {
		err := tc.run()
		if err == nil || !strings.Contains(err.Error(), "--concurrency") {
			t.Fatalf("%s --concurrency -1 应报错并提及 --concurrency, got %v", tc.name, err)
		}
	}
}

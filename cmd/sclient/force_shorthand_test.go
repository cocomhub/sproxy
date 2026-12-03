// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

// force_shorthand_test.go 钉住「`--force` 同时可用 Linux 习惯的 `-f`」
// （2026-12 易用性：贴近 cp/rm/mv 的单字母 shorthand）。
//
// 为什么需要：cobra 的 `BoolP` 漏写 shorthand（或与既有 flag 冲突）编译期不报错，
// 只有用户传 `-f` 时才暴露；存在性测试（`Lookup("force") != nil`）也抓不到。

import (
	"io"
	"testing"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/clientfactory"
	"github.com/cocomhub/sproxy/cmd/sclient/internal/state"
	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/spf13/pflag"
)

// TestForceHasShorthand 带 --force 的命令必须都能用 -f。
func TestForceHasShorthand(t *testing.T) {
	t.Parallel()
	ios := cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}
	factory := clientfactory.NewMock(nil, nil)
	st := &state.State{}

	cases := []struct {
		name string
		flag *pflag.Flag
	}{
		{"cp", NewCmdCp(factory, ios, st).Flags().Lookup("force")},
		{"rmdir", NewCmdRmdir(factory, ios, st).Flags().Lookup("force")},
		{"upgrade", NewCmdUpgrade(ios).Flags().Lookup("force")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.flag == nil || tc.flag.Shorthand != "f" {
				t.Fatalf("%s: --force 应映射到 -f，got %+v", tc.name, tc.flag)
			}
		})
	}
}

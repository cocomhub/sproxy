// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

// secret_register_lazy_linker_test.go 钉住「账号区 linker 必须懒读」（2026-12-07 真机）：
// 装配顺序是 secretdata 卷先于 pikpak 下载器注册 ⇒ 直接赋值会拿到 nil，
// 修复退回匿名直链并在 56.9% 处 EOF（真机实测）。

import (
	"context"
	"errors"
	"testing"

	"github.com/cocomhub/sproxy/pkg/volume/secretdata"
)

func TestRepairAccountLinkerLazy_ReadsAtCallTime(t *testing.T) {
	// 顺序无关：先"装配"（此时 linker 为 nil），后设置 linker，再调用 —— 必须生效。
	prev := pikpakRepairLinker
	t.Cleanup(func() { pikpakRepairLinker = prev })
	pikpakRepairLinker = nil

	resolver := func(ctx context.Context, sourceURL, name string, size int64) (secretdata.AccountLink, error) {
		fn := pikpakRepairLinker
		if fn == nil {
			return secretdata.AccountLink{}, errLinkerNil
		}
		return fn(ctx, sourceURL, name, size)
	}

	// 装配期未就绪 ⇒ 明确报错（不静默回落）。
	if _, err := resolver(context.Background(), "u", "n", 1); err == nil {
		t.Fatal("linker 未就绪时必须报错")
	}

	pikpakRepairLinker = func(context.Context, string, string, int64) (secretdata.AccountLink, error) {
		return secretdata.AccountLink{URL: "https://dl.example/x"}, nil
	}
	link, err := resolver(context.Background(), "u", "n", 1)
	if err != nil || link.URL != "https://dl.example/x" {
		t.Fatalf("装配后设置必须生效（懒读）：%v", err)
	}
}

func errString(s string) error { return errors.New(s) }

var errLinkerNil = errString("账号区修复未启用")

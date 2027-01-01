// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package viperload

// viperload_test.go 钉住「零配置可启动」的判据（2026-12-05 收敛）：
// 文件不存在**不是错误**（否则每个没写配置的部署都启动失败），而存在的文件必须被读到。

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/spf13/viper"
)

func TestNew_MissingFileIsNotAnError(t *testing.T) {
	t.Parallel()
	v := New(filepath.Join(t.TempDir(), "absent.yaml"), "EXAMPLE")
	if v == nil {
		t.Fatal("文件不存在必须仍返回可用的 viper 实例")
	}
	if got := v.GetString("anything"); got != "" {
		t.Fatalf("空配置应读出零值, got %q", got)
	}
}

func TestNew_ReadsExistingFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "cfg.yaml")
	if err := os.WriteFile(path, []byte("addr: 127.0.0.1:1\nnested:\n  key: v\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	v := New(path, "EXAMPLE")
	if got := v.GetString("addr"); got != "127.0.0.1:1" {
		t.Fatalf("addr = %q, want 127.0.0.1:1", got)
	}
	if got := v.GetString("nested.key"); got != "v" {
		t.Fatalf("nested.key = %q, want v", got)
	}
}

// TestNew_EnvPrefix 锁环境变量前缀：设了前缀才读对应变量（避免两个二进制互相污染）。
func TestNew_EnvPrefix(t *testing.T) {
	// 不并行：t.Setenv 与 t.Parallel 互斥（进程级环境变量）。serial 豁免条件①即
	// 「用例体内含 t.Setenv」，由 internal/archcheck 的串行棘轮自动识别。
	t.Setenv("EXAMPLEUNIQUE_ADDR", "env-value")
	v := New(filepath.Join(t.TempDir(), "absent.yaml"), "EXAMPLEUNIQUE")
	// AutomaticEnv 只对「已知键」生效（viper 语义）⇒ 先 SetDefault 声明该键存在。
	v.SetDefault("addr", "")
	if got := v.GetString("addr"); got != "env-value" {
		t.Fatalf("环境变量未生效: addr = %q, want env-value", got)
	}
}

// TestNew_WithViperOptionsDecodeHook 锁定「构造选项真的透传给 viper」（此前 0 覆盖）：
// 调用方（cmd/sproxy provider）靠它注入 decode hook 做配置类型转换；透传失效时会静默
// 退回「没有钩子」⇒ 类型化字段解析失败，而单看签名不会发现。
func TestNew_WithViperOptionsDecodeHook(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "cfg.yaml")
	if err := os.WriteFile(path, []byte("addr: expand\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	hook := func(_, _ reflect.Type, data any) (any, error) {
		if s, ok := data.(string); ok && s == "expand" {
			return "expanded-by-hook", nil
		}
		return data, nil
	}
	v := New(path, "", WithViperOptions(viper.WithDecodeHook(hook)))
	var out struct {
		Addr string `mapstructure:"addr"`
	}
	if err := v.Unmarshal(&out); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if out.Addr != "expanded-by-hook" {
		t.Fatalf("decode hook 未生效: addr = %q", out.Addr)
	}
}

// TestNew_EmptyEnvPrefixSkipsEnv 锁定「envPrefix 为空 ⇒ 不读环境变量」（保留给纯文件场景）：
// 设了同名环境变量也不得被读入，否则两个二进制的配置会互相污染。
func TestNew_EmptyEnvPrefixSkipsEnv(t *testing.T) {
	t.Setenv("ADDR", "from-env")
	v := New(filepath.Join(t.TempDir(), "absent.yaml"), "")
	v.SetDefault("addr", "from-file")
	if got := v.GetString("addr"); got != "from-file" {
		t.Fatalf("空 envPrefix 不应读环境变量: addr = %q", got)
	}
}

// TestNew_UnreadableFileWarns 锁定「存在但读不出来只 Warn、不中断启动」（零配置可启动的
// 兄弟判据：非 not-found 的读入错误同样不得 panic/返回 nil）。
func TestNew_UnreadableFileWarns(t *testing.T) {
	t.Parallel()
	// 路径是目录 ⇒ ReadInConfig 报非 not-found 错误（走到 Warn 分支）。
	v := New(t.TempDir(), "EXAMPLE")
	if v == nil {
		t.Fatal("读入失败仍必须返回可用的 viper 实例")
	}
}

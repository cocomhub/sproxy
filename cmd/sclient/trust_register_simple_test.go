// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

// trust_register_simple_test.go 覆盖默认注册模式（force_totp=false，简单 AK/SK）的
// CLI 注册闭环，以及零配置（无 config.yaml）用 `--server` 一步初始化的引导。
//
// 背景（2026-12-15 实测）：`trust register` 原为 TOTP-only，简单模式下服务端返回
// {ak, sk, skey_id}，CLI 打印空的 base32/otpauth 并提示 trust login（没有 TOTP 密钥
// 永远登不上）⇒ 默认部署的 CLI 首登不可用；SDK 响应结构也丢失了 sk/skey_id。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/clientfactory"
	"github.com/cocomhub/sproxy/cmd/sclient/internal/contextcfg"
	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/cocomhub/sproxy/pkg/client"
	"github.com/spf13/cobra"
)

const (
	simpleTestAK     = "ak-simple-0123456789abcdef"
	simpleTestSK     = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	simpleTestSkeyID = "skey-simple-aabbccdd"
)

// newSimpleRegisterServer 起一个只处理 /api/credentials/register 的 mock 服务（简单模式响应）。
func newSimpleRegisterServer(t *testing.T, gotAuth *[]string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/credentials/register", func(w http.ResponseWriter, r *http.Request) {
		if gotAuth != nil {
			*gotAuth = append(*gotAuth, r.Header.Get("Authorization"))
		}
		var body struct {
			Owner string `json:"owner"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		owner := body.Owner
		if owner == "" {
			owner = "tenant-simple"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ak":      simpleTestAK,
			"owner":   owner,
			"admin":   false,
			"sk":      simpleTestSK,
			"skey_id": simpleTestSkeyID,
		})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// TestTrustRegister_SimpleModeBackfillsSecretAndKeyID：简单模式注册后应打印一次 Secret/Key ID
// 并**全部回填**到当前 context 的 user 段（无需再 trust login），且 RPC 不带 Authorization。
func TestTrustRegister_SimpleModeBackfillsSecretAndKeyID(t *testing.T) {
	t.Parallel()
	var auths []string
	srv := newSimpleRegisterServer(t, &auths)

	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	ccfg := contextcfg.NewDefault()
	ccfg.CurrentContext = "sg"
	ccfg.Environments = append(ccfg.Environments, &contextcfg.Environment{Name: "sg", ServerURL: srv.URL})
	ccfg.Users = append(ccfg.Users, &contextcfg.User{Name: "alice"})
	ccfg.Contexts = append(ccfg.Contexts, &contextcfg.Context{Name: "sg", Environment: "sg", User: "alice"})
	if err := contextcfg.Save(ccfg, cfgPath); err != nil {
		t.Fatalf("save config: %v", err)
	}

	var out, errOut strings.Builder
	ios := cli.IOStreams{Out: &out, ErrOut: &errOut, In: strings.NewReader("")}
	cfg := client.DefaultConfig()
	cfg.ServerURL = srv.URL
	cmd := NewCmdTrust(clientfactory.NewMock(client.NewFileClient(srv.URL), nil), ios, &testConfigProvider{cfg: cfg}, &cfgPath)
	cmd.SetArgs([]string{"register", "alice"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("trust register failed: %v (errOut=%s)", err, errOut.String())
	}
	o := out.String()
	if !strings.Contains(o, "简单 AK/SK 模式") {
		t.Errorf("输出应标明简单 AK/SK 模式: %s", o)
	}
	if !strings.Contains(o, simpleTestSK) || !strings.Contains(o, simpleTestSkeyID) {
		t.Errorf("输出应展示一次 Secret / Key ID: %s", o)
	}
	if strings.Contains(o, "trust login") {
		t.Errorf("简单模式不应再要求 trust login: %s", o)
	}
	for i, a := range auths {
		if a != "" {
			t.Errorf("RPC #%d 不应带 Authorization 头, got %q", i, a)
		}
	}

	reloaded, err := contextcfg.Load(cfgPath)
	if err != nil {
		t.Fatalf("reload config: %v", err)
	}
	cur := reloaded.FindContext(reloaded.CurrentContext)
	if cur == nil {
		t.Fatalf("current context 丢失: %+v", reloaded)
	}
	u := reloaded.FindUser(cur.User)
	if u == nil {
		t.Fatalf("回填后找不到用户 %q", cur.User)
	}
	if u.AccessKey != simpleTestAK || u.AccessKeySecret != simpleTestSK || u.AccessKeyID != simpleTestSkeyID {
		t.Errorf("user 回填不完整: ak=%q sk=%q id=%q", u.AccessKey, u.AccessKeySecret, u.AccessKeyID)
	}
}

// TestTrustRegister_ZeroConfigWithServerFlagBootstrap：无 config.yaml 时用 root 的
// `--server` + `--insecure` 一步完成「创建默认 env/user/context + 注册 + 回填全部凭据」。
func TestTrustRegister_ZeroConfigWithServerFlagBootstrap(t *testing.T) {
	t.Parallel()
	srv := newSimpleRegisterServer(t, nil)
	cfgPath := filepath.Join(t.TempDir(), "config.yaml") // 不存在

	var out, errOut strings.Builder
	ios := cli.IOStreams{Out: &out, ErrOut: &errOut, In: strings.NewReader("")}
	root := &cobra.Command{Use: "sclient", SilenceUsage: true, SilenceErrors: true}
	root.PersistentFlags().String("server", "", "")
	root.PersistentFlags().Bool("insecure", false, "")
	root.PersistentFlags().String("ca-file", "", "")
	root.AddCommand(NewCmdTrust(clientfactory.NewMock(client.NewFileClient(srv.URL), nil), ios, &testConfigProvider{cfg: client.DefaultConfig()}, &cfgPath))
	root.SetArgs([]string{"--insecure", "--server", srv.URL, "trust", "register", "alice"})
	if err := root.Execute(); err != nil {
		t.Fatalf("zero-config register failed: %v (errOut=%s)", err, errOut.String())
	}
	reloaded, err := contextcfg.Load(cfgPath)
	if err != nil {
		t.Fatalf("load bootstrapped config: %v", err)
	}
	if len(reloaded.Environments) != 1 || len(reloaded.Users) != 1 || len(reloaded.Contexts) != 1 {
		t.Fatalf("应初始化 env/user/context 各一个: %+v", reloaded)
	}
	env := reloaded.Environments[0]
	if env.Name != "default" || env.ServerURL != srv.URL || !env.Insecure {
		t.Errorf("env 默认初始化不完整: %+v", env)
	}
	if reloaded.CurrentContext != "default" {
		t.Errorf("current-context = %q, want default", reloaded.CurrentContext)
	}
	u := reloaded.FindUser("alice")
	if u == nil || u.AccessKey != simpleTestAK || u.AccessKeySecret != simpleTestSK || u.AccessKeyID != simpleTestSkeyID {
		t.Errorf("user 回填不完整: %+v", u)
	}
	if !strings.Contains(out.String(), "已初始化默认 context") {
		t.Errorf("输出应告知初始化了默认 context: %s", out.String())
	}
}

// TestTrustRegister_NoServerURLGuidesBootstrap：既无配置也无 --server 时给出可复制的初始化命令。
func TestTrustRegister_NoServerURLGuidesBootstrap(t *testing.T) {
	t.Parallel()
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	var out, errOut strings.Builder
	ios := cli.IOStreams{Out: &out, ErrOut: &errOut, In: strings.NewReader("")}
	cmd := NewCmdTrust(clientfactory.NewMock(client.NewFileClient("http://127.0.0.1:1"), nil), ios, &testConfigProvider{cfg: client.DefaultConfig()}, &cfgPath)
	cmd.SetArgs([]string{"register", "alice"})
	err := cmd.Execute()
	if err == nil {
		t.Fatal("无 server_url 应失败")
	}
	if !strings.Contains(err.Error(), "trust register") || !strings.Contains(err.Error(), "--server") {
		t.Errorf("错误信息应给出 --server 初始化指引: %v", err)
	}
}

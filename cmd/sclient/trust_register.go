// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/clientfactory"
	"github.com/cocomhub/sproxy/cmd/sclient/internal/contextcfg"
	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/cocomhub/sproxy/pkg/client"
	"github.com/spf13/cobra"
)

// ---- trust register（注册；按服务端 registration.force_totp 分 TOTP / 简单 AK/SK）----

// newCmdTrustRegister 创建 trust register 命令：向服务端注册新账号。
//
// 两种注册形态（服务端 `registration.force_totp` 决定）：
//   - **简单 AK/SK 模式（默认 force_totp=false）**：响应带 `ak / sk / skey_id`（sk 只返回
//     一次）。本命令打印一次并**全部回填**到当前 context 的 user 段（access_key /
//     access_key_secret / access_key_id），随后即可直接使用 sclient 各命令，无需 TOTP login。
//   - **TOTP 模式（force_totp=true）**：响应带 base32_secret / otpauth_uri；打印一次，
//     回填 access_key，提示录入 Authenticator 后 `trust login <用户名>` 完成绑定。
//
// 零配置引导：`max` 省略 config.yaml 时可用 root 的 `--server <url>` 一步初始化
// 默认 environment / user / context（配合 `--insecure` / `--ca-file` 会一并写入 env 段）。
//
// RPC 用显式无凭据客户端（M14，同 trust login）：公开端点直达，不带签名头。
func newCmdTrustRegister(factory clientfactory.Factory, ios cli.IOStreams, cfgSvc ConfigProvider, cfgFile *string) *cobra.Command {
	cmd := &cobra.Command{SilenceUsage: true, SilenceErrors: true,
		Use:   "register [username]",
		Short: "注册新账号（简单 AK/SK 模式回填凭据；TOTP 模式打印密钥后用 trust login 绑定）",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			username := ""
			if len(args) == 1 {
				username = args[0]
			}
			return runTrustRegister(cmd.Context(), cmd, ios, cfgSvc, cfgFile, username)
		},
	}
	return cmd
}

// trustRegisterServerURL 解析注册目标地址：显式 `--server` flag 优先，否则取当前
// context 的 environment.server_url。两者都无 → 给出可复制的初始化命令指引。
func trustRegisterServerURL(cmd *cobra.Command, cfgFile *string) (string, bool, error) {
	if cmd != nil {
		if f := cmd.Flags().Lookup("server"); f != nil {
			if s, _ := cmd.Flags().GetString("server"); s != "" {
				return s, true, nil
			}
		}
	}
	u, err := trustServerURLFromConfig(cfgFile)
	if err == nil {
		return u, false, nil
	}
	if errors.Is(err, errConfigNotFound) || errors.Is(err, errTrustNoServerURL) {
		return "", false, fmt.Errorf("未配置 server_url：请用 `sclient --server https://<host>:<port> trust register [用户名]`（自动初始化默认环境/用户/context），或先配置 config.yaml")
	}
	return "", false, err
}

// runTrustRegister 执行 trust register 全流程（注册 → 打印一次凭据 → 回填 context 配置）。
func runTrustRegister(ctx context.Context, cmd *cobra.Command, ios cli.IOStreams, cfgSvc ConfigProvider, cfgFile *string, owner string) error {
	serverURL, fromFlag, err := trustRegisterServerURL(cmd, cfgFile)
	if err != nil {
		ios.WriteErrLine("加载配置失败: %v", err)
		return fmt.Errorf("加载配置失败: %w", err)
	}

	caFlag, insecureOn := trustLoginTLSFlags(cmd)
	if caFlag != "" && insecureOn {
		return fmt.Errorf("--ca-file 与 --insecure 互斥，不能同时使用")
	}
	noAuthOpts := []client.Option{client.WithSendNoAuth(true)}
	if caFlag != "" {
		noAuthOpts = append(noAuthOpts, client.WithCAFile(caFlag))
	} else if insecureOn {
		noAuthOpts = append(noAuthOpts, client.WithInsecureTLS())
	}
	noAuth := client.NewFileClient(serverURL, noAuthOpts...)

	res, rerr := noAuth.RegisterTOTP(ctx, owner)
	if rerr != nil {
		ios.WriteErrLine("注册失败: %v", rerr)
		return fmt.Errorf("注册失败: %w", rerr)
	}
	trustRegisterPrintResult(ios, res)

	return trustRegisterBackfillContext(cfgFile, res, trustRegisterBackfillOpts{
		ServerURL:      serverURL,
		ServerFromFlag: fromFlag,
		Insecure:       insecureOn,
		CAFile:         caFlag,
	}, ios)
}

// trustRegisterPrintResult 打印注册结果（凭据材料只展示这一次，不落日志）。
//   - 简单 AK/SK 模式（res.SK 非空）：打印 Secret / Key ID（已写入本机配置）；
//   - TOTP 模式：打印 base32 / otpauth，提示录入 Authenticator 后 trust login。
func trustRegisterPrintResult(ios cli.IOStreams, res *client.TOTPRegisterResult) {
	if res.SK != "" {
		fmt.Fprintf(ios.Out, "注册成功: ak=%s owner=%s（简单 AK/SK 模式）\n", res.AK, res.Owner)
		if res.Admin {
			fmt.Fprintln(ios.Out, "您是首个注册用户，将成为 admin")
		}
		// SK 属凭据（S49）：只展示这一次，不落日志。
		fmt.Fprintf(ios.Out, "Secret（只展示这一次，已写入本机配置）: %s\nKey ID: %s\n", res.SK, res.SkeyID)
		return
	}
	fmt.Fprintf(ios.Out, "注册成功: ak=%s owner=%s\n", res.AK, res.Owner)
	// base32_secret 属凭据（S49）：唯一一次展示，不落日志。
	fmt.Fprintf(ios.Out, "请在 Authenticator 中录入以下密钥（只展示这一次）:\n  base32: %s\n  otpauth: %s\n",
		res.Base32Secret, res.OTPAuthURI)
	if res.Admin {
		// S2：首个注册用户（服务端原子授予 admin）。
		fmt.Fprintln(ios.Out, "您是首个注册用户，将成为 admin")
	}
	fmt.Fprintln(ios.Out, "录入完成后请运行 `trust login "+res.Owner+"`（或 --ak "+res.AK+"）完成登录绑定")
}

// trustRegisterBackfillOpts 是注册回填时用到的连接面选项（来自 `--server` 与 TLS flag）。
type trustRegisterBackfillOpts struct {
	ServerURL      string
	ServerFromFlag bool
	Insecure       bool
	CAFile         string
}

// trustRegisterBackfillContext 把注册结果回填到 context 配置：
//   - 无 config/context 时**初始化默认环境/用户/context**（需要 ServerURL 非空，来自 --server
//     或既有 env）；`--insecure`/`--ca-file` 写入新环境的 TLS 策略，后续命令免重复传 flag；
//   - 用户段：access_key / owner 必填；简单模式同时回填 access_key_secret / access_key_id；
//   - 当前 context 的 user 自动切到新用户（设计 §4.2）→ Save config.yaml。
func trustRegisterBackfillContext(cfgFile *string, res *client.TOTPRegisterResult, opts trustRegisterBackfillOpts, ios cli.IOStreams) error {
	if cfgFile == nil || *cfgFile == "" {
		return fmt.Errorf("配置文件路径为空，无法回填注册的 access_key")
	}
	cfg, cerr := contextcfg.Load(*cfgFile)
	if cerr != nil {
		ios.WriteErrLine("加载 context 配置失败: %v", cerr)
		return fmt.Errorf("加载 context 配置失败: %w", cerr)
	}
	userName := res.Owner
	if userName == "" {
		userName = res.AK
	}

	envName, env, envErr := trustRegisterApplyEnv(cfg, opts, ios)
	if envErr != nil {
		return envErr
	}
	simple := trustRegisterApplyUser(cfg, res, userName)
	bootstrapped := trustRegisterApplyContext(cfg, envName, userName)

	if err := contextcfg.Save(cfg, *cfgFile); err != nil {
		ios.WriteErrLine("保存 context 配置失败: %v", err)
		return fmt.Errorf("保存 context 配置失败: %w", err)
	}
	if bootstrapped {
		fmt.Fprintf(ios.Out, "已初始化默认 context %q（env=%s, server_url=%s）\n", cfg.CurrentContext, envName, env.ServerURL)
	}
	if simple {
		fmt.Fprintf(ios.Out, "已回填凭据到用户 %s（access_key_secret / access_key_id 已写入；当前 context 用户已切换；配置：%s）\n",
			userName, *cfgFile)
	} else {
		fmt.Fprintf(ios.Out, "已回填 access_key=%s（context 用户已切换为 %s；待登录成功后回填 access_key_secret；配置：%s）\n",
			res.AK, userName, *cfgFile)
	}
	return nil
}

// trustRegisterApplyEnv 选择/创建回填目标 environment，并按需填充 server_url 与 TLS 策略。
func trustRegisterApplyEnv(cfg *contextcfg.Config, opts trustRegisterBackfillOpts, ios cli.IOStreams) (string, *contextcfg.Environment, error) {
	envName, env := trustRegisterPickEnvironment(cfg, opts)
	if env == nil {
		return "", nil, fmt.Errorf("无法初始化配置：缺少 server_url（请用 `--server` 指定）")
	}
	if env.ServerURL == "" && opts.ServerURL != "" {
		env.ServerURL = opts.ServerURL
	}
	if env.ServerURL != "" && opts.ServerFromFlag && opts.ServerURL != "" && env.ServerURL != opts.ServerURL {
		// 注册 RPC 用的是 --server 覆盖值；配置里已有别的地址时不静默改写，只提示。
		fmt.Fprintf(ios.ErrOut, "注意：注册使用 --server %s，但配置中 env %q 的 server_url=%s（保持不变）\n",
			opts.ServerURL, envName, env.ServerURL)
	}
	// TLS 策略只在 env 未配置时填充（显式 flag 变成持久默认）。
	if opts.Insecure && !env.Insecure && env.CAFile == "" {
		env.Insecure = true
	}
	if opts.CAFile != "" && env.CAFile == "" && !env.Insecure {
		env.CAFile = opts.CAFile
	}
	return envName, env, nil
}

// trustRegisterApplyUser 写入/更新注册用户；简单模式一并回填 secret / key id。返回是否简单模式。
func trustRegisterApplyUser(cfg *contextcfg.Config, res *client.TOTPRegisterResult, userName string) bool {
	u := cfg.FindUser(userName)
	if u == nil {
		cfg.Users = append(cfg.Users, &contextcfg.User{Name: userName})
		u = cfg.FindUser(userName)
	}
	u.AccessKey = res.AK
	u.Owner = res.Owner
	if res.SK == "" {
		return false
	}
	u.AccessKeySecret = res.SK
	u.AccessKeyID = res.SkeyID
	return true
}

// trustRegisterApplyContext 把当前 context 的 user 切到注册用户；无 context 时创建 default。
// 返回是否新建了默认 context。
func trustRegisterApplyContext(cfg *contextcfg.Config, envName, userName string) bool {
	if len(cfg.Contexts) == 0 {
		ctxName := "default"
		if cfg.FindContext(ctxName) != nil {
			ctxName = "default-" + userName
		}
		cfg.Contexts = append(cfg.Contexts, &contextcfg.Context{
			Name: ctxName, Environment: envName, User: userName,
		})
		cfg.CurrentContext = ctxName
		return true
	}
	if cfg.CurrentContext == "" {
		cfg.CurrentContext = cfg.Contexts[0].Name
	}
	if cur := cfg.FindContext(cfg.CurrentContext); cur != nil {
		cur.User = userName
		if cur.Environment == "" || cfg.FindEnvironment(cur.Environment) == nil {
			cur.Environment = envName
		}
	}
	return false
}

// trustRegisterPickEnvironment 选择回填目标 environment：优先当前 context 的 env，
// 其次已有 env 的第一个；都没有但给了 ServerURL ⇒ 新建默认 env `default`。
func trustRegisterPickEnvironment(cfg *contextcfg.Config, opts trustRegisterBackfillOpts) (string, *contextcfg.Environment) {
	if cfg == nil {
		return "", nil
	}
	if cur := cfg.FindContext(cfg.CurrentContext); cur != nil {
		if env := cfg.FindEnvironment(cur.Environment); env != nil {
			return env.Name, env
		}
	}
	if len(cfg.Environments) > 0 {
		return cfg.Environments[0].Name, cfg.Environments[0]
	}
	if opts.ServerURL == "" {
		return "", nil
	}
	env := &contextcfg.Environment{Name: "default", ServerURL: opts.ServerURL}
	cfg.Environments = append(cfg.Environments, env)
	return env.Name, env
}

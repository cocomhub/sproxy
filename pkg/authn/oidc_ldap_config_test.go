// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package authn

// oidc_ldap_config_test.go 钉住 OIDC / LDAP 配置的**yaml 键名**。
//
// 为什么需要：这两个形状从 `pkg/server/config`（有 tag）与 `pkg/authn/ext/oidcldap`
// （无 tag）两份定义收敛为 `pkg/authn` 一份。收敛时**最容易出的错是 tag 写错/漏写**——
// 字段名一致时编译照样通过、认证器测试也照样绿（它直接构造结构体），只有「读配置文件」
// 这条路径会静默拿不到值（viper 找不到键 ⇒ 零值 ⇒ 认证器未启用）。
//
// 所以这里用 yaml 往返断言**线上配置键**，任何 tag 改动都会红。

import (
	"testing"

	"gopkg.in/yaml.v3"
)

// TestOIDCConfig_YAMLKeys：OIDC 段的键名与历史一致（改 tag 必须同时改本用例与文档）。
func TestOIDCConfig_YAMLKeys(t *testing.T) {
	t.Parallel()
	in := OIDCConfig{Enabled: true, Issuer: "https://idp.example.com", ClientID: "cid",
		ClientSecret: "sec", RedirectURL: "https://sproxy.example.com/auth/oidc/callback",
		ClaimOwner: "email", AutoProvision: true}
	b, err := yaml.Marshal(in)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var back map[string]any
	if uerr := yaml.Unmarshal(b, &back); uerr != nil {
		t.Fatalf("unmarshal: %v", uerr)
	}
	want := map[string]any{
		"enabled": true, "issuer": "https://idp.example.com", "client_id": "cid",
		"client_secret": "sec", "redirect_url": "https://sproxy.example.com/auth/oidc/callback",
		"claim_owner": "email", "auto_provision": true,
	}
	for k, v := range want {
		if got, ok := back[k]; !ok || got != v {
			t.Fatalf("yaml 键 %q = %v（存在=%v），want %v（完整输出: %s）", k, got, ok, v, b)
		}
	}
	if len(back) != len(want) {
		t.Fatalf("yaml 键数量 = %d，want %d（多出的键说明 tag 写错）: %s", len(back), len(want), b)
	}
}

// TestLDAPConfig_YAMLKeys：LDAP 段的键名与历史一致。
func TestLDAPConfig_YAMLKeys(t *testing.T) {
	t.Parallel()
	in := LDAPConfig{Enabled: true, URL: "ldaps://ldap.example.com:636", BindDN: "cn=svc,dc=x",
		BindPassword: "pw", BaseDN: "ou=users,dc=x", UserFilter: "(&(uid={{username}}))",
		UsernameAttr: "uid"}
	b, err := yaml.Marshal(in)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var back map[string]any
	if uerr := yaml.Unmarshal(b, &back); uerr != nil {
		t.Fatalf("unmarshal: %v", uerr)
	}
	want := map[string]any{
		"enabled": true, "url": "ldaps://ldap.example.com:636", "bind_dn": "cn=svc,dc=x",
		"bind_password": "pw", "base_dn": "ou=users,dc=x",
		"user_filter": "(&(uid={{username}}))", "username_attr": "uid",
	}
	for k, v := range want {
		if got, ok := back[k]; !ok || got != v {
			t.Fatalf("yaml 键 %q = %v（存在=%v），want %v（完整输出: %s）", k, got, ok, v, b)
		}
	}
	if len(back) != len(want) {
		t.Fatalf("yaml 键数量 = %d，want %d: %s", len(back), len(want), b)
	}
}

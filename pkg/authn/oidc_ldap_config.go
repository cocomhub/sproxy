// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package authn

// oidc_ldap_config.go 是 OIDC / LDAP 认证配置的**唯一定义**。
//
// 为什么放在能力包而不是 `pkg/server/config`：这两个形状同时被两侧使用 ——
//   - 服务端配置（`pkg/server/config`，需要 yaml/mapstructure tag 供 viper 绑定）；
//   - 认证插件（`pkg/authn/ext/oidcldap`，需要字段供认证器构造）。
//
// 此前两侧**各定义一份**（7 字段 × 2），字段名/顺序一致但没有任何编译期约束：
// 任何一侧加字段都会让另一侧静默丢配置（配置读到了、认证器拿不到）。集中到 `pkg/authn`
// 后两侧都只是别名 —— 加字段必须同时改唯一真身，漂移不可能发生。
//
// 纪律：本文件**只放数据形状**（struct + 序列化 tag），不放方法、不放校验逻辑。

// OIDCConfig 是 OIDC 外部认证配置（`external_auth.oidc` 段）。
// Enabled=false（缺省）⇒ 不装配（零回归：无 /auth/oidc/* 端点、认证链无 OIDC 成员）。
//
// 序列化 tag 同时带 yaml（配置文件）与 mapstructure（viper 解码）。
type OIDCConfig struct {
	// Enabled 为 false 表示不启用该提供者（零回归）。
	Enabled bool `yaml:"enabled" mapstructure:"enabled"`
	// Issuer 是 OIDC discovery 基址（http(s)://…，追加 /.well-known/openid-configuration）。
	Issuer string `yaml:"issuer" mapstructure:"issuer"`
	// ClientID / ClientSecret 是 OIDC 客户端凭据（Authorization Code + PKCE）。
	ClientID     string `yaml:"client_id" mapstructure:"client_id"`
	ClientSecret string `yaml:"client_secret" mapstructure:"client_secret"`
	// RedirectURL 是授权码回调地址（必须是本服务可达的 /auth/oidc/callback）。
	RedirectURL string `yaml:"redirect_url" mapstructure:"redirect_url"`
	// ClaimOwner 是映射 owner 的 claim（默认 email，回退 sub）。
	ClaimOwner string `yaml:"claim_owner" mapstructure:"claim_owner"`
	// AutoProvision 声明「首次登录自动建本地凭据」的**意图**——**预留（未接线）**：
	// 该值会传进 `oidcldap.OIDCAuthenticator.autoProvision`，但 OIDC 回调**从不读取**它，
	// 也不存在建凭据的实现（该认证器没有 credential store 依赖）⇒ 当前行为恒为
	// 「仅映射既有 owner」，与字段值无关。真实默认值 = 零值 false。
	//
	// 启用该能力需单独 PR：为认证器注入凭据存储 + 首次登录建条目 + 安全评审
	// （自动建凭据意味着任何能通过 OIDC 认证者即获得文件系统访问权）。
	AutoProvision bool `yaml:"auto_provision" mapstructure:"auto_provision"`
}

// LDAPConfig 是 LDAP 绑定认证配置（`external_auth.ldap` 段）。
// Enabled=false（缺省）⇒ 不装配（零回归：无 /auth/ldap/* 端点、认证链无 LDAP 成员）。
type LDAPConfig struct {
	Enabled bool `yaml:"enabled" mapstructure:"enabled"`
	// URL 是 ldap:// 或 ldaps:// 服务地址（ldaps 严格校验证书，不提供 InsecureSkipVerify）。
	URL string `yaml:"url" mapstructure:"url"`
	// BindDN / BindPassword 是服务账号绑定（可空 = 匿名 search）。
	BindDN       string `yaml:"bind_dn" mapstructure:"bind_dn"`
	BindPassword string `yaml:"bind_password" mapstructure:"bind_password"`
	// BaseDN 是用户搜索基 DN。
	BaseDN string `yaml:"base_dn" mapstructure:"base_dn"`
	// UserFilter 是用户搜索过滤器（默认 (&(objectClass=inetOrgPerson)(uid={{username}}))；
	// {{username}} 占位符替换为登录用户名）。
	UserFilter string `yaml:"user_filter" mapstructure:"user_filter"`
	// UsernameAttr 是用户名属性（默认 uid）。
	UsernameAttr string `yaml:"username_attr" mapstructure:"username_attr"`
}

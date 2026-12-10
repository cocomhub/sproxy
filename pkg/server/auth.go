// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"

	"github.com/cocomhub/sproxy/pkg/authn/sproxyauth"

	"github.com/cocomhub/sproxy/pkg/server/relaystream"

	"github.com/cocomhub/sproxy/internal/slogutil"
	"github.com/cocomhub/sproxy/pkg/accesskey"
	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/netutil"
	"github.com/cocomhub/sproxy/pkg/tunnel"
)

// withMesh 把 mesh 写入请求 ctx。
func withMesh(ctx context.Context, mesh string) context.Context {
	return relaystream.WithMesh(ctx, mesh)
}

// MeshFrom 返回请求 ctx 中的 mesh（未设置时返回 ""）。
// authMiddleware 在 SproxySig 验签成功后按命中 AK 派生 mesh 写入 ctx；
// 供 /api/hub/nodes、信令、metrics 按 mesh 过滤。
func MeshFrom(ctx context.Context) string {
	mesh := relaystream.MeshFrom(ctx)
	return mesh
}

// meshFromRequest 从请求 ctx 读取调用方所属 mesh（无则返回 ""）。
func meshFromRequest(r *http.Request) string {
	return MeshFrom(r.Context())
}

// Principal 是认证成功后的调用方身份（认证面插件化的输出，DEC-C）。
//
// 类型别名：pkg/authn.Principal（G0 契约包，2026-09-25 OIDC/LDAP 提取）——独立
// go module 的 ext 认证器（ext/oidcldap）实现 pkg/authn.Authenticator，装配层以本
// 别名引用，既有调用点（&Principal{...}）零改动。
type Principal = authn.Principal

// Authenticator 是认证面插件化接口：把一个 HTTP 请求认证为 Principal（DEC-C）。
// authMiddleware 遍历链：任一成员成功 → 返回的 Principal 入 ctx 并放行；全部失败 →
// 401（或 ring 空时走 allow_insecure_loopback 兜底）。
//
// 类型别名：pkg/authn.Authenticator（同上）。
type Authenticator = authn.Authenticator

// RingAuthenticator / RingAuthOption 是 SproxySig 认证器在装配层的**类型别名**
// （实现在 `pkg/authn/sproxyauth`；别名让既有字段声明与测试零改动）。
type RingAuthenticator = sproxyauth.RingAuthenticator
type RingAuthOption = sproxyauth.RingAuthOption

type authResult int

const (
	authResultOK        authResult = iota // 匹配成功且权限允许
	authResultForbidden                   // 匹配成功但权限不足
	authResultDenied                      // 不匹配任何 key
)

// permissionAllowed 检查给定的权限是否允许执行所需操作。
// PermissionRead 权限可执行 GET/HEAD 请求；PermissionWrite 权限可执行所有操作。
// 空字符串（""）按 PermissionWrite 处理（兼容旧配置）。
func permissionAllowed(permission, method string) bool {
	if permission == PermissionWrite || permission == "" {
		return true
	}
	if permission == PermissionRead {
		switch method {
		case http.MethodGet, http.MethodHead:
			return true
		}
		return false
	}
	return false
}

// matchAPIKey 遍历 API 密钥列表，尝试匹配 token。
// 返回 authResultOK — 匹配成功且权限允许（同时返回该 key 的操作主体名）；
// 返回 authResultForbidden — 匹配成功但权限不足（主体名空串）；
// 返回 authResultDenied — 不匹配任何 key（主体名空串）。
func matchAPIKey(token, method string, keys []APIKey) (authResult, string) {
	for _, key := range keys {
		if key.Key == "" {
			continue
		}
		if subtle.ConstantTimeCompare([]byte(token), []byte(key.Key)) == 1 {
			if permissionAllowed(key.Permission, method) {
				// actor 优先用 key 名（便于多用户识别）；Name 为空时用 key 的
				// SHA-256 摘要前缀（key_<12hex>）——**绝不把原始 API key 落日志**
				// （安全审查 MEDIUM：原始 key 是 Bearer 凭据，泄露即被冒用）。
				name := key.Name
				if name == "" {
					sum := sha256.Sum256([]byte(key.Key))
					name = "key_" + hex.EncodeToString(sum[:6])
				}
				return authResultOK, name
			}
			return authResultForbidden, ""
		}
	}
	return authResultDenied, ""
}

// log 返回本 Handlers 的有效 logger：h.logger 经 internal/slogutil.Default 归一
// （nil → slog.Default()）。
//
// 为什么需要归一：认证中间件与 stats 磁盘统计会在**直接构造的 Handlers** 上执行
// （单元测试常写 &Handlers{cfgPtr: ...}，不经 RegisterRoutes 装配 ⇒ logger 为 nil），
// 而 *slog.Logger 的 nil 接收者会 panic——包级 slog 时代没有这个风险。
func (h *Handlers) log() *slog.Logger { return slogutil.Default(h.logger) }

// handleNoBearerToken 处理缺少 Bearer Authorization 头的情况（仅多用户 APIKeys 场景）。
func handleNoBearerToken(w http.ResponseWriter, r *http.Request, cfg *Config, next http.HandlerFunc, log *slog.Logger) {
	if cfg.APIKeys.Enabled {
		log.WarnContext(r.Context(), "auth: missing bearer token",
			"remote", r.RemoteAddr,
			"method", r.Method,
			"path", r.URL.Path,
		)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	next(w, r)
}

// authenticateAPIKey 校验多用户 API 密钥（Bearer，独立特性）。
func (h *Handlers) authenticateAPIKey(w http.ResponseWriter, r *http.Request, cfg *Config, token string, next http.HandlerFunc) {
	switch res, name := matchAPIKey(token, r.Method, cfg.APIKeys.Keys); res {
	case authResultOK:
		// 阶段6-B：把操作主体（APIKey 名）写入 ctx 与响应包装器，供审计与请求日志使用。
		r = r.WithContext(authn.WithActor(r.Context(), name))
		// 4B-2：api_keys 是 user 级凭据——合成最小 Principal 入 ctx，供 requireRole
		// 文件组门禁放行（api_keys 无角色分档，恒 user；AK 用 key 名，保持按名落桶）。
		r = r.WithContext(authn.WithPrincipal(r.Context(), &Principal{AK: name, Role: string(accesskey.RoleUser)}))
		setResponseActor(w, name)
		next(w, r)
	case authResultForbidden:
		h.log().WarnContext(r.Context(), "auth: permission denied",
			"remote", r.RemoteAddr,
			"method", r.Method,
			"path", r.URL.Path,
		)
		http.Error(w, "permission denied", http.StatusForbidden)
	default:
		// authResultDenied: APIKeys 已启用但 token 不匹配任何 key，直接拒绝
		h.log().WarnContext(r.Context(), "auth: no matching api key",
			"remote", r.RemoteAddr,
			"method", r.Method,
			"path", r.URL.Path,
		)
		sendJSONResponse(w, UploadResponse{Success: false, Message: "unauthorized"}, http.StatusUnauthorized)
	}
}

// drainAndVerifyBody 强制消费请求体剩余部分，触发 SproxySig bodyValidator 的 EOF 哈希比对（I-3）。
// json.Decoder / ParseMultipartForm 读到自身需要的数据后即返回、不读到 EOF，导致 bodyValidator
// 的哈希比对永不触发；此处兜底读完整个 body——body 被篡改（哈希不匹配）时返回错误，
// 调用方应在响应前拒绝（400）。合法 body 读到 EOF 校验通过，无副作用。
var (
	// errUnauthorized 是 requireRole 对未认证 principal（nil）返回的错误（401 语义）。
	errUnauthorized = errors.New("unauthorized")
	// errForbidden 是 requireRole 对角色不足返回的错误（403 语义）。
	errForbidden = errors.New("permission denied")
)

// requireRole 门禁辅助（DEC-C）：判定 principal.Role 是否属于目标门禁组的允许角色
// 集合。门禁组（spec §7.2）：reader 组（只读子组）= {reader, user, admin}；user 组
// （文件操作）= {user, admin}；node 组（mesh/hub/relay）= {node, admin}；admin 组 =
// {admin}。**node 是 mesh 专属角色，不参与文件操作**（node 账号文件访问策略列后续 PR）。
//
// 角色层级 reader ≤ user ≤ node ≤ admin：admin 属于所有组；node 属于 node/admin 组；
// user 属于 reader/user 组；reader 仅属于 reader 组。minRole 参数指明目标门禁组：
//   - minRole=reader（只读子组）→ 放行 reader/user/admin，拒绝 node；
//   - minRole=user（文件组）→ 放行 user/admin，拒绝 node；
//   - minRole=node（mesh 组）→ 放行 node/admin，拒绝 user；
//   - minRole=admin → 仅放行 admin；
//   - 未知 minRole（拼错组名等）→ **fail-closed 拒绝（403）**，防未来接线意外放行。
//
// Role 空值归一 RoleUser 后判定（R3-M4，含 UpsertAK 直建的空 Role key——经 GetKey
// 读 Role 后归一，与 getRole 语义一致）。principal 为 nil（未认证且非回环直通）→
// errUnauthorized（401）；角色不属于该组 → errForbidden（403）；属于 → nil。
//
// 接线语义：文件操作路由组要求 Role∈{user,admin}（minRole=user）；只读子组
// （声明分类 ClassReader，RBAC 细分 11.5-①）要求 Role∈{reader,user,admin}
// （minRole=reader）；mesh/hub 组接线点列后续。回环直通路径已由 handleNoCredentials
// 合成最小 Principal（R4-I2），放行。
func requireRole(principal *Principal, minRole string) error {
	if principal == nil {
		return errUnauthorized
	}
	role := principal.Role
	if role == "" {
		role = string(accesskey.RoleUser)
	}
	switch minRole {
	case string(accesskey.RoleReader): // 只读子组：放行 reader/user/admin，拒绝 node
		if role == string(accesskey.RoleReader) || role == string(accesskey.RoleUser) || role == string(accesskey.RoleAdmin) {
			return nil
		}
	case string(accesskey.RoleUser): // 文件操作组：放行 user/admin，拒绝 node
		if role == string(accesskey.RoleUser) || role == string(accesskey.RoleAdmin) {
			return nil
		}
	case string(accesskey.RoleNode): // mesh/hub 组：放行 node/admin，拒绝 user
		if role == string(accesskey.RoleNode) || role == string(accesskey.RoleAdmin) {
			return nil
		}
	case string(accesskey.RoleAdmin): // admin 组：仅放行 admin
		if role == string(accesskey.RoleAdmin) {
			return nil
		}
	default:
		// 未知 minRole（拼错组名等）→ fail-closed 拒绝（403），防未来接线意外放行。
		return errForbidden
	}
	return errForbidden
}

// verifySproxySigFromRing 校验 SproxySig 请求签名（查 Ring，无 yaml 回退）。
// 成功时返回命中的 *verifiedCredential（供隧道密钥派生复用），并用 body 哈希校验
// reader 包装 r.Body：流式接收、EOF 与声明比对（防 body 篡改；验签已在 body 接收前
// 用声明哈希完成，失败即 401 无回滚）。
//
// 凭据定位（凭据 store 化 / 多 SK，v2 强制必传）：
//   - 请求头必须携带 skey-id=<skeyID>（ParseHeader(AllowMissingSkeyID) + 下方必传判定；
//     缺失 → error）；
//   - ring.GetEntry(ak, skeyID) 精确取条目；条目不存在/非存活 → error。
//   - **无试签回退**：不再对 AK 全部 alive 条目逐条试签。
//
// 唯一例外：自 renew 引导（POST /api/credentials/{selfAK}/renew）允许缺 skey-id，
// 按「该 AK 唯一存活条目」定位（客户端首次 `trust renew` 取首个 skeyID 的入口）；
// 多个存活条目或缺 skey-id 的非 renew 路径 → error（fail-closed）。
//
// mesh 由命中 AK 派生（accesskey.ParseMesh，与 pkg/tunnel.AccessKeyMesh 语义一致）。
//
// 供 allow_insecure_loopback 本地无认证调试兜底使用。
func (h *Handlers) handleNoCredentials(w http.ResponseWriter, r *http.Request, cfg *Config, next http.HandlerFunc) {
	// 兜底开关读取优先级：opts 瞬态注入（测试）> cfg.AllowInsecureLoopback（生产配置）。
	allow := h.allowInsecureLoopback || cfg.AllowInsecureLoopback
	if allow && sproxyauth.IsLoopbackRemote(r.RemoteAddr) {
		// R4-I2：回环直通合成最小 Principal 写入 ctx，使 requireRole(principal, user)
		// 放行该路径（4A 回环读取语义零回归）。AK 留空 → 按 anonymous 租户落桶。
		role := string(accesskey.RoleUser)
		if h.insecureLoopbackRole != "" {
			// 装配/测试瞬态（如管理员类 e2e）：默认 user，生产不设置 ⇒ 零影响。
			role = h.insecureLoopbackRole
		}
		r = r.WithContext(authn.WithPrincipal(r.Context(), &Principal{Role: role}))
		next(w, r)
		return
	}
	h.log().WarnContext(r.Context(), "auth: 未配置任何凭据且不允许无认证访问",
		"remote", r.RemoteAddr, "method", r.Method, "path", r.URL.Path,
		"allow_insecure_loopback", allow)
	http.Error(w, "unauthorized", http.StatusUnauthorized)
}

// authMiddleware 验证请求认证（认证面插件化，DEC-C）：
//   - api_keys.enabled → 多用户 API 密钥（Bearer，独立特性，链前优先）；
//   - 否则遍历 h.authenticators 认证链：任一成功 → Principal 入 ctx 并放行；
//   - 链全失败且 ring 空 → allow_insecure_loopback 兜底（见 handleNoCredentials）；
//   - 链全失败且 ring 非空 → 统一 401。
//
// 认证前 IP 门（roadmap 11.5-②）：cfg.Auth.AllowIPs 非空时本中间件**最前**先过
// ipGate——未授权来源（含合法签名/Bearer）直接 403，不泄露认证面；门放行后才走
// 下方认证链。allow_ips 空 = 特性不启用（零回归）。
func (h *Handlers) authMiddleware(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		cfg := h.cfgPtr.Load()
		if cfg == nil {
			h.log().ErrorContext(r.Context(), "auth: server configuration not loaded")
			http.Error(w, "server configuration not loaded", http.StatusInternalServerError)
			return
		}

		// IP 门在认证链**最前**（含 api_keys Bearer 链前分支之前）：白名单未命中 → 403。
		if !h.ipGateAllowed(w, r, cfg) {
			return
		}

		// api_keys Bearer 链前独立检查（优先，不查 store，保留既有逻辑）。
		if cfg.APIKeys.Enabled {
			h.authenticateAPIKeyRequest(w, r, cfg, next)
			return
		}

		// Authenticator 链先跑：任一成功 → Principal 入 ctx 并放行；链全失败且 ring 空
		// → 无认证兜底（allow_insecure_loopback 或 401）；ring 非空 → 统一 401。
		h.runAuthenticatorChain(w, r, cfg, next)
	}
}

// ipGateAllowed 执行认证前 IP 门（roadmap 11.5-②）：cfg.Auth.AllowIPs 非空时本中间件
// **最前**先过 ipGate——未授权来源（含合法签名/Bearer）直接 403，不泄露认证面；门放行
// 后才走认证链。allow_ips 空 = 特性不启用（零回归）。命中放行返回 true，未命中已写 403
// 响应并返回 false。
func (h *Handlers) ipGateAllowed(w http.ResponseWriter, r *http.Request, cfg *Config) bool {
	if len(cfg.Auth.AllowIPs) > 0 {
		ip := h.clientIPFromRequest(r)
		if !inAnyNet(net.ParseIP(ip), netutil.ParseIPNets(cfg.Auth.AllowIPs)) {
			h.log().WarnContext(r.Context(), "auth: ip not allowed",
				"remote", r.RemoteAddr, "ip", ip, "method", r.Method, "path", r.URL.Path)
			http.Error(w, "forbidden: ip not allowed", http.StatusForbidden)
			return false
		}
	}
	return true
}

// authenticateAPIKeyRequest 处理 api_keys Bearer 链前独立分支：解析 Authorization 头，
// 前缀不合法或 token 为空直接回拒，否则交 authenticateAPIKey 完成认证/权限分派并放行。
func (h *Handlers) authenticateAPIKeyRequest(w http.ResponseWriter, r *http.Request, cfg *Config, next http.HandlerFunc) {
	auth := r.Header.Get("Authorization")
	if !strings.HasPrefix(auth, "Bearer ") {
		handleNoBearerToken(w, r, cfg, next, h.log())
		return
	}
	token := strings.TrimPrefix(auth, "Bearer ")
	if token == "" {
		h.log().WarnContext(r.Context(), "auth: empty bearer token",
			"remote", r.RemoteAddr,
			"method", r.Method,
			"path", r.URL.Path,
		)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	h.authenticateAPIKey(w, r, cfg, token, next)
}

// runAuthenticatorChain 执行 Authenticator 认证链（含默认链回退）：任一成功 →
// authenticated 放行；链全失败且 ring 空 → handleNoCredentials 兜底（allow_insecure_
// loopback 或 401）；ring 非空 → 统一 401（R4-I3：响应收敛到此处统一写）。
func (h *Handlers) runAuthenticatorChain(w http.ResponseWriter, r *http.Request, cfg *Config, next http.HandlerFunc) {
	// Authenticator 链先跑：任一成功 → Principal 入 ctx 并放行。**不因 ring 空而
	// 短路**（R3-I2）——宿主注入的 Authenticator 与 ring 无关，零凭据窗口内仍可
	// 认证；handleNoCredentials 只是「链全失败且 ring 空」的最终兜底。
	//
	// 兼容直接构造 Handlers（不经 RegisterRoutes 装配）的既有调用方（单元测试 /
	// 旧嵌入）：authenticators 字段为 nil（未装配）且 ring 非 nil 时回退默认链
	// [RingAuthenticator]。注意：**显式注入的空链（非 nil 空切片）不回退**——
	// 语义为「无任何 authenticator → 所有请求未认证」（走 handleNoCredentials
	// 兜底），宿主 replace 成空链不得被默认链覆盖。
	authenticators := h.authenticators
	if h.authenticators == nil && h.credentialRing != nil {
		authenticators = []Authenticator{sproxyauth.NewRingAuthenticator(h.credentialRing, h.noncePool,
			sproxyauth.WithRingLogger(h.log()), sproxyauth.WithURLSigTTLFunc(h.credentials.URLSigTTLFromCfg))}
	}
	if len(authenticators) > 0 {
		var lastErr error
		for _, a := range authenticators {
			principal, aerr := a.Authenticate(r.Context(), r)
			if aerr != nil {
				lastErr = aerr
				continue
			}
			if principal == nil {
				// 防御：宿主 Authenticator 违反接口契约返回 (nil, nil)——跳过该
				// 成员继续尝试后续（与 R4-I3 链失败继续语义一致），不 panic。
				lastErr = fmt.Errorf("auth: %s authenticator returned nil principal", a.Name())
				continue
			}
			h.authenticated(w, r, principal, next)
			return
		}
		// 链全失败：ring 空 → 无认证兜底（allow_insecure_loopback 或 401）；
		// ring 非空 → 统一 401（R4-I3：响应收敛到此处统一写）。
		ring := h.credentialRing
		if ring == nil || ring.Len() == 0 {
			h.handleNoCredentials(w, r, cfg, next)
			return
		}
		h.log().WarnContext(r.Context(), "auth: 认证链全部失败",
			"remote", r.RemoteAddr, "method", r.Method, "path", r.URL.Path, "error", lastErr)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	// 防御：认证链未装配且 ring 为 nil，或显式空链（正常为前者；空链语义 =
	// 无任何 authenticator → 未认证）→ 无认证兜底。
	h.handleNoCredentials(w, r, cfg, next)
}

// authenticated 在认证链某成员成功后执行：把 Principal 写入 ctx（并回填既有
// authn.ActorFrom/MeshFrom/authn.EntryIDFrom 兼容键）、填充响应 actor、派生隧道密钥（/tunnel）
// 并放行 next。
func (h *Handlers) authenticated(w http.ResponseWriter, r *http.Request, principal *Principal, next http.HandlerFunc) {
	// 写入 ctx：Principal + 既有消费方兼容键（R4-M1：authn.WithActor 统一写 Principal.AK——
	// RingAuthenticator = cred.ak，宿主 = 其放入的桶 ID）。
	r = r.WithContext(authn.WithPrincipal(r.Context(), principal))
	r = r.WithContext(withMesh(r.Context(), principal.Mesh))
	r = r.WithContext(authn.WithActor(r.Context(), principal.AK))
	if principal.EntryID != "" {
		r = r.WithContext(authn.WithEntryID(r.Context(), principal.EntryID))
	}
	setResponseActor(w, principal.AK)

	// I-3：bodyValidator 只在读到 io.EOF 时比对哈希，而 JSON 端点用 json.Decoder、
	// 上传用 ParseMultipartForm 都不读到 EOF，哈希比对永不触发。handler 完成后强制
	// 消费剩余 body 触发 EOF 校验；不匹配记 Warn（响应已发，无法改状态码，但防篡改
	// 意图得以执行并留痕）。
	defer func() {
		if _, derr := io.Copy(io.Discard, r.Body); derr != nil {
			h.log().WarnContext(r.Context(), "auth: body 哈希校验失败", "method", r.Method, "path", r.URL.Path, "remote", r.RemoteAddr, "error", derr)
		}
		// multipart 落盘的临时文件必须显式清理：ParseMultipartForm 超过内存阈值时会把
		// 文件写到 <Temp>/multipart-*，Go 标准库**不会**自动删除（此前全仓无 RemoveAll
		// 调用 ⇒ 实测 Temp 残留大量 multipart-*）。
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()
	// /tunnel：用 Principal.Secret + Principal.Mesh 派生隧道密钥放入 ctx（R5-I1），
	// 隧道 handler 用 ctx 密钥解密 metadata 与 body；普通 API 请求走下面分支。
	// 宿主 Authenticator 未填充 Secret → 不派生（无 SproxySig 凭据不建立隧道）。
	if r.URL.Path == "/tunnel" {
		p := authn.PrincipalFrom(r.Context())
		if p == nil || len(p.Secret) == 0 {
			h.log().WarnContext(r.Context(), "auth: 无 SproxySig 凭据，拒绝建立隧道",
				"remote", r.RemoteAddr, "method", r.Method, "path", r.URL.Path)
			http.Error(w, "无 SproxySig 凭据，不建立隧道", http.StatusUnauthorized)
			return
		}
		sepKey, err := h.tunnelDerivedKey(p.Secret, p.Mesh)
		if err != nil {
			h.log().WarnContext(r.Context(), "auth: 派生隧道密钥失败", "error", err)
			http.Error(w, "隧道密钥派生失败", http.StatusInternalServerError)
			return
		}
		next(w, r.WithContext(tunnel.SetTunnelKey(r.Context(), sepKey)))
		return
	}
	next(w, r)
}

// tunnelDerivedKey 用命中条目 SK（32B 字节）经 HKDF 派生隧道密钥。
// 客户端与服务端用同一 64-hex SK（Ring 内存储 32B 字节，此处换算回 hex 再派生，
// 与 legacy 客户端 access_key_secret 直接传 64-hex 完全一致）；mesh 用共享
// accesskey.ParseMesh(ak) 解析（与 pkg/tunnel.AccessKeyMesh 语义一致，消除配置漂移）。
func (h *Handlers) tunnelDerivedKey(secret []byte, mesh string) ([]byte, error) {
	return tunnel.DeriveTunnelKey(sproxyauth.SKHex(secret), mesh)
}

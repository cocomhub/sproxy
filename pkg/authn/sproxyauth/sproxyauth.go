// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sproxyauth

// sproxyauth.go 是 **SproxySig 认证器**（Authenticator 契约的唯一生产实现之一）。
//
// 为什么住在 `pkg/authn/sproxyauth` 而不是装配根（2026-12 上移）：它是
// `authn.Authenticator` 的一个**实现**，与 oidcldap（`pkg/authn/ext/`）同级；
// 住在装配根会让「认证器实现」与「装配」混为一谈，且任何需要复用验签的层
// （gateway / tools / sclient-mcp）都得 import 装配根（R6 反向依赖）。

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/cocomhub/sproxy/internal/slogutil"
	"github.com/cocomhub/sproxy/pkg/accesskey"
	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/sproxysig"
)

// RingAuthenticator 是默认 Authenticator：包装 SproxySig v2 验签
// （verifySproxySigFromRing）。成功时返回 Principal（Secret 填充命中条目 SK，
// R5-I1——供 /tunnel 密钥派生）；无 Authorization 头或验签失败返回 error
// （不写响应，R4-I3）。
type RingAuthenticator struct {
	ring      *accesskey.Ring
	noncePool *sproxysig.NoncePool
	// logger 是认证路径的日志器。RegisterRoutes 经 WithRingLogger 注入与 Handlers
	// **同一**实例（已被 telemetry.WithContextHandler 包装 ⇒ WarnContext 带
	// trace_id）；零值（裸构造）由构造函数归一为 slogutil.Default（slog.Default）。
	// 存在的理由：包级 slog 既不受 RegisterRoutesOpts.Logger 控制（测试/基准注入的
	// discard/缓冲 logger 关不掉），也不经 WithContextHandler（丢 trace_id）。
	logger *slog.Logger
	// urlSigTTLValue 是 **URL 票形态**（`?spx_sig=`）的 TTL 上限（2026-10-21）：默认 1h
	// （`registration.download_token_ttl` 可配，0/缺省走 defaultURLSigTTL）。
	// 仅作用于 URL 形态（请求头形态仍用 sproxysig 默认 5min）。由 opts 注入。
	//
	// urlSigTTLFunc 是**惰性**取值形式（推荐）：装配顺序/配置热加载都不会把 TTL
	// 固化在认证链构造时刻（2026-12-11 实测：`WithURLSigTTL` 在配置 getter 注入前
	// 求值 ⇒ 恒取默认 1h，导致 `download_token_ttl: 3h` 下视频预览 URL 票被
	// ErrTTLTooLong 拒绝，`<video>` 全程 401）。两者同时存在时 Func 优先。
	urlSigTTLValue time.Duration
	urlSigTTLFunc  func() time.Duration
}

// urlSigTTL 返回 URL 票 TTL 上限（0/负值 → defaultURLSigTTL）。
func (a *RingAuthenticator) urlSigTTL() time.Duration {
	if a.urlSigTTLFunc != nil {
		if ttl := a.urlSigTTLFunc(); ttl > 0 {
			return ttl
		}
	}
	if a.urlSigTTLValue <= 0 {
		return defaultURLSigTTL
	}
	return a.urlSigTTLValue
}

// RingAuthOption 是 NewRingAuthenticator 的可选配置（变参 —— 既有两参调用点无需改动）。
type RingAuthOption func(*RingAuthenticator)

// WithRingLogger 注入 RingAuthenticator 的认证日志器（nil 回退 slogutil.Default）。
func WithRingLogger(l *slog.Logger) RingAuthOption {
	return func(a *RingAuthenticator) { a.logger = slogutil.Default(l) }
}

// WithURLSigTTL 注入 URL 票形态（`?spx_sig=`）的 TTL 上限（2026-10-21）：
// 来自配置 registration.download_token_ttl（0/缺省走 defaultURLSigTTL=1h）。
// 仅作用于 URL 形态（请求头形态仍用 sproxysig 默认 5min）。
func WithURLSigTTL(ttl time.Duration) RingAuthOption {
	return func(a *RingAuthenticator) { a.urlSigTTLValue = ttl }
}

// WithURLSigTTLFunc 注入 **惰性** URL 票 TTL 提供者（推荐生产使用）：
// 每次验签时求值，避免把装配时刻的配置快照固化进认证链（配置 getter 尚未注入、
// SIGHUP/PUT 更新后都应反映最新值）。返回 <=0 时回落 WithURLSigTTL/默认值。
func WithURLSigTTLFunc(fn func() time.Duration) RingAuthOption {
	return func(a *RingAuthenticator) { a.urlSigTTLFunc = fn }
}

// NewRingAuthenticator 构造 RingAuthenticator（ring = SproxySig 凭据表；
// noncePool 为 SproxySig nonce 防重放池，可为 nil）。
func NewRingAuthenticator(ring *accesskey.Ring, noncePool *sproxysig.NoncePool, opts ...RingAuthOption) *RingAuthenticator {
	a := &RingAuthenticator{ring: ring, noncePool: noncePool}
	for _, opt := range opts {
		if opt != nil { // 变参允许传 nil（如条件构造选项），跳过以免空指针 panic
			opt(a)
		}
	}
	a.logger = slogutil.Default(a.logger)
	return a
}

// Name 返回认证器名称。
func (a *RingAuthenticator) Name() string { return "sproxysig" }

// log 返回认证路径的日志器（零值回退默认，防裸构造时的 nil 解引用）。
func (a *RingAuthenticator) log() *slog.Logger { return slogutil.Default(a.logger) }

// Authenticate 校验请求 SproxySig 签名，成功后映射为 Principal。
func (a *RingAuthenticator) Authenticate(_ context.Context, r *http.Request) (*authn.Principal, error) {
	cred, err := a.verifySproxySigFromRing(r)
	if err != nil {
		return nil, err
	}
	p := &authn.Principal{
		AK:      cred.ak,
		Mesh:    cred.mesh,
		Secret:  cred.secret,
		Role:    string(accesskey.RoleUser),
		EntryID: cred.entryID,
	}
	if a.ring != nil {
		if k, ok := a.ring.GetKey(cred.ak); ok {
			p.Owner = k.Owner
			// R3-M4：Key.Role 空值（UpsertAK 直建 / 旧 credentials.json）归一 user，
			// 与 getRole 语义一致。
			if k.Role != "" {
				p.Role = string(k.Role)
			}
		}
	}
	return p, nil
}

// authResult 表示 API key 匹配结果。

// verifiedCredential 是 SproxySig 验签命中的凭据（AK + 匹配条目的 SK + mesh + 条目 ID）。
type verifiedCredential struct {
	ak     string
	secret []byte // 命中 SK 条目的 32B 密钥字节（HKDF / 隧道派生用）
	mesh   string
	// entryID 是这次验签**实际命中**的 SK 条目 ID（skeyID）。v2 协议要求客户端在
	// skey-id= 段显式携带该 ID，服务端以 (ak, skeyID) 精确定位（无试签回退）。
	// 供 renew 等端点识别调用方的 wrap key（用命中条目 SK）。
	entryID string
}

// skHex 返回 SK 条目的 64-hex 表示（SproxySig HMAC 与 DeriveTunnelKey 都以 64-hex
// 字符串为输入；Ring 内部存 32B 字节，对外换算保持与 legacy 客户端一致）。
func SKHex(sk []byte) string {
	return hex.EncodeToString(sk)
}

// 认证门禁哨兵错误：requireRole 返回给调用方，调用方按错误映射 HTTP 状态码
// （errUnauthorized → 401，errForbidden → 403）。

// R4-I3：失败路径**不写响应**——全部失败收敛为返回 error（由 authMiddleware 在链
// 全失败后统一写 401），否则链前/链中失败已写 401，后续 authenticator 被短路。
func (a *RingAuthenticator) verifySproxySigFromRing(r *http.Request) (*verifiedCredential, error) {
	auth := r.Header.Get("Authorization")
	renewAK := r.PathValue("ak")
	isSelfRenew := renewAK != "" && r.URL.Path == "/api/credentials/"+renewAK+"/renew"

	// **URL 票形态（2026-10-21，方案 B'）**：浏览器原生标签（`<video>`/`<img>`/下载链接）
	// 无法自定义请求头 ⇒ 用 `?spx_sig=<URL 编码的 SproxySig 头>` 承载授权。语义差异：
	// 不查 nonce 池（video 多 Range 请求复用同一 URL）+ TTL 放宽（默认 1h）。
	// 未带票/验签失败均静默回落（过期 URL 残留不误伤请求头认证）。
	if cred := a.tryURLSig(r); cred != nil {
		return cred, nil
	}

	// 未携带 Authorization 头：不是「非法头」，而是「未提供凭据」——认证链的常规
	// 失败路径（后续成员仍可认证；全失败由 authMiddleware 统一 401 或回环兜底）。
	// 此处**必须静默**：无头请求是基准 / 健康探测 / 匿名直连的常态，旧行为对它打
	// 「非法 SproxySig 头」WARN，CI Benchmark job 每趟因此刷出 39868 行（P0 误报）。
	if auth == "" {
		return nil, ErrMissingAuthorization
	}

	hdr, err := a.parseSproxySigHeader(r, auth, isSelfRenew)
	if err != nil {
		return nil, err
	}

	// v2 协议 skey-id 强制必传。唯一例外：自 renew 引导——客户端首次 `trust renew`
	// 尚无 access_key_id（取首个 skeyID 的入口），允许缺 skey-id 由下方「唯一存活
	// 条目」定位（只验 AK+该条目，不试签）。其余路径缺段即 error（fail-closed）。
	//
	// **entryID 单独持有，绝不回填 hdr.EntryID**：v2 canonical 串含 EntryID
	// （`Header.Canonical`），客户端缺段签名时签的就是**空段**；若把查到的条目 ID
	// 写回 hdr 再 Verify，canonical 变了 ⇒ 自 renew 引导**永远**「签名不匹配」
	// （实测：`trust renew` 首次引导 100% 失败）。entryID 只用于取条目与返回凭证。
	entryID := hdr.EntryID
	if entryID == "" && !isSelfRenew {
		a.log().WarnContext(r.Context(), "auth: 缺少 skey-id 段（v2 必传）",
			"remote", r.RemoteAddr, "method", r.Method, "path", r.URL.Path, "ak", hdr.AK)
		return nil, ErrMissingSkeyID
	}
	if entryID == "" {
		// 自 renew 引导：仅允许该 AK 唯一存活条目（不试签；多条目必须显式 skey-id）。
		entries, ok := a.ring.Lookup(hdr.AK)
		if !ok || len(entries) != 1 {
			a.log().WarnContext(r.Context(), "auth: 缺少 skey-id 且 AK 非唯一存活条目（v2 必传）",
				"remote", r.RemoteAddr, "method", r.Method, "path", r.URL.Path, "ak", hdr.AK, "alive", len(entries))
			return nil, ErrMissingSkeyID
		}
		entryID = entries[0].ID
	}

	var nonceSeen func(ak, nonce string, expMs int64) bool
	if a.noncePool != nil {
		nonceSeen = a.noncePool.Seen
	}
	method := r.Method
	path := r.URL.EscapedPath()
	query := r.URL.RawQuery

	// bodyValidator 在读到 EOF 时比对哈希（防 body 篡改）。
	defer func() { r.Body = io.NopCloser(sproxysig.NewBodyValidator(r.Body, hdr.BodySHA256)) }()

	// (ak, skeyID) 精确取条目（无试签）。
	entry, alive, gerr := a.ring.GetEntry(hdr.AK, entryID)
	if gerr != nil || !alive {
		a.log().WarnContext(r.Context(), "auth: SproxySig 条目未找到或不可用", "ak", hdr.AK, "entry", entryID, "error", gerr)
		return nil, fmt.Errorf("auth: SproxySig 条目未找到或不可用: %w", gerr)
	}
	if verr := sproxysig.Verify(SKHex(entry.SK), hdr, sproxysig.Request{Method: method, Path: path, Query: query}, time.Now(), 0, 0, nonceSeen); verr != nil {
		a.log().WarnContext(r.Context(), "auth: SproxySig 校验失败", "ak", hdr.AK, "entry", entryID, "error", verr)
		return nil, fmt.Errorf("auth: SproxySig 校验失败: %w", verr)
	}

	return &verifiedCredential{ak: hdr.AK, secret: entry.SK, mesh: accesskey.ParseMesh(hdr.AK), entryID: entryID}, nil
}

// parseSproxySigHeader 解析 Authorization 头为 SproxySig Header：自 renew 引导允许缺
// skey-id 段（ParseHeaderAllowMissingSkeyID），其余路径严格解析（v2 必传段校验留待
// 调用方）；头非法时记 Warn 并返回包装错误（不写响应，R4-I3）。
func (a *RingAuthenticator) parseSproxySigHeader(r *http.Request, auth string, isSelfRenew bool) (sproxysig.Header, error) {
	var hdr sproxysig.Header
	var err error
	if isSelfRenew {
		hdr, err = sproxysig.ParseHeaderAllowMissingSkeyID(auth)
	} else {
		hdr, err = sproxysig.ParseHeader(auth)
	}
	if err != nil {
		a.log().WarnContext(r.Context(), "auth: 非法 SproxySig 头",
			"remote", r.RemoteAddr, "method", r.Method, "path", r.URL.Path, "error", err)
		return sproxysig.Header{}, fmt.Errorf("auth: 非法 SproxySig 头: %w", err)
	}
	return hdr, nil
}

// isLoopbackRemote 判断请求来源是否为 loopback（127.0.0.1 / ::1 / localhost）。

func IsLoopbackRemote(remoteAddr string) bool {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		// 非 host:port（如 httptest 直接 RemoteAddr 为空）——按非回环 fail-closed。
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// handleNoCredentials 处理「认证链全失败 且 ring 为空（无任何凭据）」的最终兜底
// （R3-I2：**不再前置拦截链**——宿主注入的 Authenticator 与 ring 无关，零凭据窗口
// 内仍可认证；仅链全失败且 ring 空才进入本函数）：
//   - AllowInsecureLoopback=true → 回环来源任意方法放行（本地无认证调试，等价旧
//     --allow-no-auth 全放行语义；非回环来源拒绝）；
//   - AllowInsecureLoopback=false（默认，生产）→ 全部 401（/healthz、/version 挂裸
//     路由不经本中间件，天然放行；/metrics 亦为裸路由）。
//
// defaultURLSigTTL 是 URL 票形态（`?spx_sig=`）的默认 TTL 上限（1h）。
const defaultURLSigTTL = time.Hour

// ErrMissingAuthorization / ErrMissingSkeyID 是 SproxySig 解析期的显式拒绝哨兵。
var (
	ErrMissingAuthorization = errors.New("auth: 缺少 Authorization 头")
	ErrMissingSkeyID        = errors.New("auth: 缺少 skey-id 段（v2 必传）")
)

func urlSigFromRequest(u *url.URL, header string) (string, bool) {
	if u != nil {
		if raw := u.Query().Get(URLSigQueryKey); raw != "" {
			// url.Values 已解码一次；若客户端二次编码（`%253D` 等）则此处再解一次以容错
			// （签名计算基于**解码后**的路径/查询，故解码是必须的）。
			if dec, derr := url.QueryUnescape(raw); derr == nil && dec != "" {
				return dec, true
			}
			return raw, true
		}
	}
	if header != "" {
		return header, true
	}
	return "", false
}

// urlSigRequestPath 返回用于验签的 (method, path, query)：**剥离票参数后的**路径与查询。
//
// 为什么必须剥离：`sproxysig.Sign` 的 canonical 含 query 段，而票本身就在 query 里
// （`?spx_sig=...`）⇒ 若不剥离，签名计算会自引用（客户端签的是「不带票的 URL」，
// 服务端也必须按「不带票」验）。剥离后语义清晰：**票签名覆盖业务参数**
// （`filename`/`volume`/`subdir` 等），攻击者改这些参数即签名不符。
func urlSigRequestPath(method string, u *url.URL) (m, path, query string) {
	if u == nil {
		return method, "", ""
	}
	q := u.Query()
	q.Del(URLSigQueryKey)
	// 保持其余参数的原顺序（RawQuery 顺序影响 canonical——直接重建会乱序导致误判）。
	query = stripQueryKey(u.RawQuery, URLSigQueryKey)
	return method, u.EscapedPath(), query
}

// stripQueryKey 从原始 RawQuery（`a=1&b=2`）中删除指定 key 的段，**保留其余段的原顺序与
// 原编码**（不重建 → 不改动客户端签名时的 query 串）。
func stripQueryKey(rawQuery, key string) string {
	if rawQuery == "" {
		return ""
	}
	parts := strings.Split(rawQuery, "&")
	out := parts[:0]
	for _, p := range parts {
		if p == "" {
			continue
		}
		k, _, _ := strings.Cut(p, "=")
		if k == key {
			continue
		}
		out = append(out, p)
	}
	return strings.Join(out, "&")
}

// verifyURLSig 校验 URL 票（供 RingAuthenticator 的 URL 形态分支调用）。
// 返回命中条目（含 SK/mesh/entryID）或错误。**nonceSeen 恒 nil**（允许重放，见文件头）。
func (a *RingAuthenticator) verifyURLSig(raw string, method string, u *url.URL, maxTTL time.Duration) (*verifiedCredential, error) {
	hdr, err := sproxysig.ParseHeader(raw)
	if err != nil {
		return nil, err
	}
	if hdr.EntryID == "" {
		return nil, ErrMissingSkeyID
	}
	entry, alive, gerr := a.ring.GetEntry(hdr.AK, hdr.EntryID)
	if gerr != nil || !alive {
		return nil, gerr
	}
	if maxTTL <= 0 {
		maxTTL = defaultURLSigTTL
	}
	m, path, query := urlSigRequestPath(method, u)
	// nonceSeen = nil：URL 票**允许同一 URL 多次请求**（video 多 Range 请求复用同一 src）。
	// 请求头形态仍查池（防重放未被削弱，见 TestHeaderForm_ReplayBlocked）。
	if verr := sproxysig.Verify(SKHex(entry.SK), hdr, sproxysig.Request{Method: m, Path: path, Query: query},
		time.Now(), maxTTL, 0, nil); verr != nil {
		return nil, verr
	}
	return &verifiedCredential{ak: hdr.AK, secret: entry.SK, mesh: accesskey.ParseMesh(hdr.AK), entryID: hdr.EntryID}, nil
}

// tryURLSig 尝试 **URL 票形态**（`?spx_sig=` / `X-Sproxy-Sig` 头，方案 B'，2026-10-21）：
// 浏览器原生标签（`<video>`/`<img>`/下载链接）无法自定义请求头 ⇒ 用 URL 承载 SproxySig。
// 语义差异：不查 nonce 池（video 多 Range 请求复用同一 URL）+ TTL 放宽（默认 1h）。
//
// **方法限制（2026-10-21 P2 修复）**：仅 GET/HEAD（浏览器原生标签场景）；其余方法（含
// 带 body 的 PUT/POST/COPY 等）**不认 URL 票**——URL 形态无 body 完整性校验（bodyValidator
// 只在请求头形态挂载），放开写操作会让已捕获的 URL 形态请求可被改 body 而不被发现。
// 未带票或验签失败均返回 nil（**静默回落**到请求头形态/链成员——过期 URL 残留不误伤）。
func (a *RingAuthenticator) tryURLSig(r *http.Request) *verifiedCredential {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return nil // 仅浏览器原生标签读取（GET/HEAD）；写方法回落请求头形态（保留 body 校验）
	}
	urlRaw, ok := urlSigFromRequest(r.URL, r.Header.Get(URLSigHeaderKey))
	if !ok {
		return nil
	}
	cred, err := a.verifyURLSig(urlRaw, r.Method, r.URL, a.urlSigTTL())
	if err != nil {
		return nil
	}
	return cred
}

// URLSigQueryKey / URLSigHeaderKey 是 URL 票形态的两个载体（查询参数 / 备用请求头）。
const (
	URLSigQueryKey  = "spx_sig"
	URLSigHeaderKey = "X-Sproxy-Sig"
)

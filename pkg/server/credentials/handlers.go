// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package credentials

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/cocomhub/sproxy/pkg/authn"

	"github.com/cocomhub/sproxy/internal/httpjson"
	"github.com/cocomhub/sproxy/internal/httpx"
	"github.com/cocomhub/sproxy/pkg/accesskey"
)

// 凭据管理端点（/api/credentials*）的实现。
//
// 权限分档：
//   - 本人操作（renew / 查询/删除/过期自己 AK 的 sk 条目）：认证通过即视为本人——
//     Ring 的 SK 条目即访问凭据，能签名访问即持有某 SK，等价于该 AK 的所有者。
//   - admin-only（GET /api/credentials 全量列表 / POST 新增 AK / DELETE 整个 AK）：
//     依赖账号级 `Key.Role=="admin"` 判定（getRole，4B-1 起，DEC-A）。4A 无 role 字段
//     的旧数据载入时由 Replace 归一为 RoleUser → admin-only 端点恒 403。

// 审计 action 常量（凭据管理域）。
const (
	AuditActionCredRenew       = "credential_renew"
	AuditActionCredSKList      = "credential_sk_list"
	AuditActionCredSKDelete    = "credential_sk_delete"
	AuditActionCredSKExpire    = "credential_sk_expire"
	AuditActionCredAKList      = "credential_ak_list"
	AuditActionCredAKAdd       = "credential_ak_add"
	AuditActionCredAKDelete    = "credential_ak_delete"
	AuditActionCredPersistFail = "credential_persist_error"
)

// CredentialWrapContext 是同源页面请求与管理端点共享的 wrap context 前缀。
// 实际派生用 `CredentialWrapContext + "#" + mesh`（mesh 为空时保持该前缀不带井号），
// 使不同 mesh 派生不同信封密钥（spec 7.4 明令 wrapKey(旧SK, mesh)——wrap 参数绑定
// mesh，防止跨 mesh 复用）。renew 与 sk 列表 per-key wrap 共用同一拼法，调用方用
// 同一旧 SK 可解出自己的信封。
//
// 值收归 pkg/accesskey.WrapContextCredentials（唯一事实源，M5）——本名作别名引用，
// 与客户端 pkg/client.CredentialWrapContextPrefix 保持同一常量，杜绝双端字面量漂移。
const CredentialWrapContext = accesskey.WrapContextCredentials

// credentialWrapKey 派生 wrap 信封密钥（HKDF）：context = CredentialWrapContext[#mesh]。
// 与 accesskey.DeriveWrapKey(entry.SK, ak, ctx) 联动——包裹与解开必须用同一条目 SK +
// 同一 mesh 派生。
func credentialWrapKey(sk []byte, ak, mesh string) ([]byte, error) {
	ctx := CredentialWrapContext
	if mesh != "" {
		ctx = CredentialWrapContext + "#" + mesh
	}
	return accesskey.DeriveWrapKey(sk, ak, ctx)
}

// credentialTTLFromCfg 返回服务端控制的新 SK 条目有效期（renew 用，客户端传的 ttl 被忽略）。
func (s *Service) CredentialTTLFromCfg() time.Duration {
	if s == nil {
		return 0
	}
	ttl := 30 * 24 * time.Hour // 默认 30d（与 Config.SetDefaults 一致）
	if cfg := s.cfg(); cfg != nil && cfg.CredentialTTL > 0 {
		ttl = cfg.CredentialTTL
	}
	return ttl
}

// getRole 返回请求者在凭据 Ring 中的账号级角色。
//
// 角色判定（4B-1 起，DEC-A）：读 `ring.GetKey(ak).Role`（账号级 Key.Role），
// `Role==RoleAdmin` → "admin"，其余（user/node/空）→ 按 Key.Role 原值返回。
// 不再遍历存活条目 `Meta.Type=="admin"`（Meta.Type 仅登录来源 provenance）。
// AK 不存在 / ring 为 nil → "user"。admin 角色是操作级判定，逐请求实时，不缓存
// （删除 admin 账号后角色立即失效）。
func (s *Service) GetRole(ak string) string {
	if s == nil {
		return ""
	}
	if s.ring == nil {
		return "user"
	}
	k, ok := s.ring.GetKey(ak)
	if !ok {
		return "user"
	}
	if k.Role == "" {
		return "user"
	}
	return string(k.Role)
}

// renewCredentialRequest 是 POST /api/credentials/{ak}/renew 的请求体（白名单）。
// 当前为空结构：客户端 body 传递的所有字段（含历史草案里的 ttl/mesh）都被忽略——
// TTL 由服务端控（cfg.CredentialTTL），wrap context 恒由服务端从调用方 AK 派生 mesh。
type renewCredentialRequest struct{}

// RenewCredentialResponse 是 renew 成功的响应体。
// wrapped_secret 结构与 accesskey.WrappedSecret 的 json tag 对齐
// （kind/wrap_key_id/nonce/ciphertext）。
type RenewCredentialResponse struct {
	AK            string                   `json:"ak"`
	SKID          string                   `json:"sk_id"`
	Kind          accesskey.Kind           `json:"kind"`
	WrapKeyAK     string                   `json:"wrap_key_ak"`
	ExpiresAt     time.Time                `json:"expires_at"`
	WrappedSecret *accesskey.WrappedSecret `json:"wrapped_secret"`
}

// renewCredentialHandler 处理 POST /api/credentials/{ak}/renew——为调用方的 AK 追加
// 一条新 SK 条目（信封加密包裹，wrap 用「调用方签名命中的条目 SK」）。
//
// 语义（任务 5 裁定 + 修复轮 1）：
//   - 仅允许本人 AK renew（调用方 AK == 目标 AK）。
//   - 新 SK 的有效期由服务端控制：从 cfg.CredentialTTL 读取（默认 30d），客户端 body
//     传的字段一律忽略（只解析白名单字段，当前无白名单字段）。
//   - newSK = 32B crypto/rand；wrapKey = credentialWrapKey(命中条目SK, ak, mesh)；
//     信封 = EncryptSecret(ak, newSK, wrapKey)。**wrap 用调用方本次签名命中的条目 SK
//     （authn.EntryIDFrom(ctx)）**——调用方回放旧 SK 重复 renew（未保存上一轮新 SK，断链自愈
//     重发）时，命中的仍是旧条目，能解开本次信封（不断盲盒）。localMux/隧道内层无
//     entryID → 回退 CoreEntry（最新 alive 条目；隧道内层无验签主体，不依赖亲缘性）。
//   - 持久化：Store.Save(ring.Snapshot()) 失败 → RecordAudit(credential_persist_error)
//   - 500（不丢内存态：ring 已更新，后续请求仍可用新 SK）。
func (s *Service) HandleRenewCredential(w http.ResponseWriter, r *http.Request) {
	// nil 安全（判据 16）：装配层以 `h.credentials.X(...)` 直调，而部分测试/降级路径
	// 未装配本服务 ⇒ 不判 nil 就 panic（曾以 E2E `EOF` 暴露）。
	if s == nil {
		http.Error(w, msgCredRingMissing, http.StatusServiceUnavailable)
		return
	}
	targetAK := r.PathValue("ak")
	actor := authn.ActorFrom(r.Context())
	if actor == "" || actor != targetAK {
		// 非本人：按 404 处理（不泄露目标 AK 是否存在）。
		http.Error(w, msgNotFound, http.StatusNotFound)
		return
	}

	// 解析 body：只取白名单字段（当前空，任何字段都被忽略）；body 为空也允许。
	var req renewCredentialRequest
	if r.Body != nil {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			sendJSONResponse(w, map[string]any{"error": msgInvalidRequestBody}, http.StatusBadRequest)
			return
		}
	}
	if err := httpx.DrainAndVerifyBody(r); err != nil {
		sendJSONResponse(w, map[string]any{"error": msgBadRequest}, http.StatusBadRequest)
		return
	}

	mesh := accesskey.ParseMesh(actor)
	resp, err := s.RenewCredential(actor, mesh, authn.EntryIDFrom(r.Context()), r.RemoteAddr)
	if err != nil {
		// 持久化失败优先单独留痕（credential_persist_error + 500）：与其他变异端点
		// （sk 删除/过期、ak 增删）一致，且不向客户端回传含服务器路径的原始错误。
		if errors.Is(err, errCredentialPersistFailed) {
			s.recordAudit(r.Context(), AuditRecord{
				Action: AuditActionCredPersistFail, ObjectType: "credential", Object: targetAK,
				// Detail 用固定文案（不带 err.Error() 里 %w 包装的存储绝对路径——
				// 服务器路径不落审计留痕；resp 尚未赋值，取不到 sk_id，用字面文案保留可检索性）。
				Result: auditResultError, Detail: "持久化失败",
			})
			sendJSONResponse(w, map[string]any{"error": "持久化失败"}, http.StatusInternalServerError)
			return
		}
		s.recordAudit(r.Context(), AuditRecord{
			Action: AuditActionCredRenew, ObjectType: "credential", Object: targetAK,
			Result: auditResultError, Detail: err.Error(),
		})
		status := http.StatusBadRequest
		switch {
		case errors.Is(err, accesskey.ErrNotFound) || errors.Is(err, accesskey.ErrExpired):
			status = http.StatusNotFound
		case errors.Is(err, ErrCredentialRingUnavailable):
			// 凭据 Ring 未装配是服务端配置错误（非客户端错误）→ 500。
			status = http.StatusInternalServerError
		}
		sendJSONResponse(w, map[string]any{"error": err.Error()}, status)
		return
	}

	s.recordAudit(r.Context(), AuditRecord{
		Action: AuditActionCredRenew, ObjectType: "credential", Object: targetAK,
		Result: auditResultSuccess,
		Detail: fmt.Sprintf("sk_id=%s kind=%s wrap_key_ak=%s", resp.SKID, resp.Kind, resp.WrapKeyAK),
	})
	sendJSONResponse(w, resp, http.StatusOK)
}

// ErrCredentialRingUnavailable 是「凭据 Ring 未装配」的哨兵错误（服务端配置错误，
// renew 出错映射为 500，见 renewCredentialHandler）。
var ErrCredentialRingUnavailable = errors.New(msgCredRingMissing)

// errCredentialPersistFailed 是「凭据持久化失败」的哨兵错误（由 renewCredential
// 在 Store.Save 失败时返回；renewCredentialHandler 据其映射为
// credential_persist_error 审计 + 500，见该 handler）。
var errCredentialPersistFailed = errors.New("凭据持久化失败")

// renewCredential 执行 renew 的核心逻辑（含持久化），返回响应体。
//
// entryID 是调用方签名命中的 SK 条目 ID（authn.EntryIDFrom(ctx)，本地路由 / 隧道内层为空串）。
// 非空时用该条目 SK 作 wrap key（取条目当前 SK，验签已证明调用方持有它）。为空（仅
// 本地路由 / 隧道内层 / 引导 renew）回退 CoreEntry（最新 alive 条目）。GetEntry 命中
// 失败（已被并发删除/过期）同样回退 CoreEntry——竞态可用性优先（入口必传校验已在
// auth 层执行，此处回退不失安全性）。
func (s *Service) RenewCredential(ak, mesh, entryID, remoteAddr string) (RenewCredentialResponse, error) {
	if s == nil {
		return RenewCredentialResponse{}, ErrCredentialRingUnavailable
	}
	if s.ring == nil {
		return RenewCredentialResponse{}, ErrCredentialRingUnavailable
	}

	// wrap SK 选择：优先签名命中的条目（有 entryID），否则回退最新 alive（CoreEntry）。
	var wrapEntry *accesskey.SKEntry
	if entryID != "" {
		entry, alive, gerr := s.ring.GetEntry(ak, entryID)
		// 条目此刻可能已被并发删除/过期——GetEntry(ErrExpired/ErrNotFound) 回退 CoreEntry
		// （验签在请求进入时已证明持有；此处属竞态窗口，回退保持可用性）。
		if gerr == nil && alive {
			cp := entry
			wrapEntry = &cp
		}
	}
	if wrapEntry == nil {
		wrapEntry = s.ring.CoreEntry(ak)
	}
	if wrapEntry == nil {
		return RenewCredentialResponse{}, accesskey.ErrNotFound
	}
	wrapSK := cloneSK(wrapEntry.SK)

	// 新 SK 生成收归 pkg/accesskey 唯一事实源（M5 后统一：RandomHexHex 32B 随机 hex
	// 解码为 32B——同 akAddHandler 的 secret 生成路径，禁止本包直接 crypto/rand）。
	skHexStr, err := accesskey.RandomHexHex(32)
	if err != nil {
		return RenewCredentialResponse{}, fmt.Errorf("生成新 SK 失败: %w", err)
	}
	newSK, err := hex.DecodeString(skHexStr)
	if err != nil {
		return RenewCredentialResponse{}, fmt.Errorf("解码新 SK 失败: %w", err)
	}

	envelopeKey, err := credentialWrapKey(wrapSK, ak, mesh)
	if err != nil {
		return RenewCredentialResponse{}, fmt.Errorf("派生信封密钥失败: %w", err)
	}
	envelope, err := accesskey.EncryptSecret(ak, newSK, envelopeKey)
	if err != nil {
		return RenewCredentialResponse{}, fmt.Errorf("信封加密新 SK 失败: %w", err)
	}

	// 同一个 now：条目 ExpiresAt 与响应 expires_at 共用，消除两次 time.Now() 的毫秒漂移。
	now := time.Now()
	ttl := s.CredentialTTLFromCfg()
	id, err := s.ring.AddKey(ak, newSK,
		accesskey.WithKind(accesskey.KindSecretWrap),
		accesskey.WithWrapKeyID(ak),
		accesskey.WithExpiresAt(now.Add(ttl)),
		accesskey.WithMeta(accesskey.Meta{Type: "renew", IP: remoteIP(remoteAddr)}),
	)
	if err != nil {
		return RenewCredentialResponse{}, fmt.Errorf("追加新 SK 条目失败: %w", err)
	}

	if err := s.PersistCredentials(); err != nil {
		// 归拢为哨兵错误，handler 端按持久化失败映射（500 + credential_persist_error），
		// 不把含路径的原始错误回给客户端。
		return RenewCredentialResponse{}, fmt.Errorf("%w: %v", errCredentialPersistFailed, err)
	}

	return RenewCredentialResponse{
		AK:            ak,
		SKID:          id,
		Kind:          envelope.Kind,
		WrapKeyAK:     envelope.WrapKeyID,
		ExpiresAt:     now.Add(ttl),
		WrappedSecret: envelope,
	}, nil
}

// cloneSK 复制 SK 字节（renew 取 wrap 条目后可能被并发的 AddKey 重排，复制避免竞态）。
func cloneSK(sk []byte) []byte {
	return append([]byte(nil), sk...)
}

// persistCredentials 把 ring 快照持久化到 credentialStore（Save 已原子）。
// store 为 nil（纯内存场景）时静默跳过（与 bootstrapCredentials 同语义）。
// 失败返回 error（调用方负责 RecordAudit(credential_persist_error) + 500）。
func (s *Service) PersistCredentials() error {
	if s == nil {
		return ErrCredentialRingUnavailable
	}
	if s.store == nil {
		return nil
	}
	if err := s.store.Save(s.ring.Snapshot()); err != nil {
		return fmt.Errorf("持久化凭据失败: %w", err)
	}
	return nil
}

// remoteIP 提取 RemoteAddr 的 host 段（不含端口）。
func remoteIP(remoteAddr string) string {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return remoteAddr
	}
	return host
}

// skEntrySummary 是 GET /api/credentials/{ak}/sk 的每条目摘要（不下发明文 SK，
// 仅元数据 + 按条 SK 包裹的信封）。
type skEntrySummary struct {
	SKID          string                   `json:"sk_id"`
	Created       time.Time                `json:"created"`
	Expires       time.Time                `json:"expires"`
	Status        accesskey.Status         `json:"status"`
	MetaType      string                   `json:"meta_type"`
	WrappedSecret *accesskey.WrappedSecret `json:"wrapped_secret"`
}

// SkListResponse 是 GET /api/credentials/{ak}/sk 的响应体。
type SkListResponse struct {
	AK    string           `json:"ak"`
	SKs   []skEntrySummary `json:"sk"`
	Total int              `json:"total"`
	Admin bool             `json:"admin"`
}

// skListHandler 处理 GET /api/credentials/{ak}/sk——列出目标 AK 的全部 SK 条目元数据。
//
// 可见性（裁定）：调用方 AK == 目标 AK 或调用方为 admin → 可查；每条 wrapped_secret
// 用「该条目的 SK」作 wrap key（deriveEnvelopeKey(entry.SK, ak, mesh)），调用方若持有
// 该条目 SK（如自己的 SK）可解、否则不可解（按 key 隔离秘密可见性）。list 主要给
// admin/审计用元数据；调用方想拿到自己新 SK 用 renew 返回即可。
func (s *Service) HandleSkList(w http.ResponseWriter, r *http.Request) {
	// nil 安全（判据 16）：装配层以 `h.credentials.X(...)` 直调，而部分测试/降级路径
	// 未装配本服务 ⇒ 不判 nil 就 panic（曾以 E2E `EOF` 暴露）。
	if s == nil {
		http.Error(w, msgCredRingMissing, http.StatusServiceUnavailable)
		return
	}
	targetAK := r.PathValue("ak")
	actor := authn.ActorFrom(r.Context())
	if actor == "" || (actor != targetAK && s.GetRole(actor) != "admin") {
		http.Error(w, msgNotFound, http.StatusNotFound)
		return
	}
	if s.ring == nil {
		sendJSONResponse(w, map[string]any{"error": msgCredRingMissing}, http.StatusInternalServerError)
		return
	}

	keys := s.ring.Snapshot()
	var target *accesskey.Key
	for i := range keys {
		if keys[i].AK == targetAK {
			target = &keys[i]
			break
		}
	}
	if target == nil {
		http.Error(w, msgNotFound, http.StatusNotFound)
		return
	}

	mesh := accesskey.ParseMesh(targetAK)
	summaries := make([]skEntrySummary, 0, len(target.Entries))
	for i := range target.Entries {
		e := target.Entries[i]
		s := skEntrySummary{
			SKID:     e.ID,
			Created:  e.CreatedAt,
			Expires:  e.ExpiresAt,
			Status:   e.Status,
			MetaType: e.Meta.Type,
		}
		// per-key wrap：用该条目的 SK 作 wrap key（不依赖调用方持有的旧 SK）。
		if wk, err := credentialWrapKey(e.SK, targetAK, mesh); err == nil {
			if env, err := accesskey.EncryptSecret(targetAK, e.SK, wk); err == nil {
				s.WrappedSecret = env
			}
		}
		summaries = append(summaries, s)
	}

	s.recordAudit(r.Context(), AuditRecord{
		Action: AuditActionCredSKList, ObjectType: "credential", Object: targetAK,
		Result: auditResultSuccess, Detail: fmt.Sprintf("sk_count=%d", len(summaries)),
	})
	sendJSONResponse(w, SkListResponse{AK: targetAK, SKs: summaries, Total: len(summaries), Admin: s.GetRole(actor) == "admin"}, http.StatusOK)
}

// skDeleteHandler 处理 DELETE /api/credentials/{ak}/sk/{skID}——删除目标 AK 的单条 SK。
//
// 权限：调用方 AK == 目标 AK 或 admin。可删除任何条目（不检查存活）。
// 幂等：条目不存在返回 404（与 Ring.DeleteKey 的 ErrNotFound 语义一致）。
func (s *Service) HandleSkDelete(w http.ResponseWriter, r *http.Request) {
	// nil 安全（判据 16）：装配层以 `h.credentials.X(...)` 直调，而部分测试/降级路径
	// 未装配本服务 ⇒ 不判 nil 就 panic（曾以 E2E `EOF` 暴露）。
	if s == nil {
		http.Error(w, msgCredRingMissing, http.StatusServiceUnavailable)
		return
	}
	targetAK := r.PathValue("ak")
	skID := r.PathValue("skID")
	actor := authn.ActorFrom(r.Context())
	if actor == "" || (actor != targetAK && s.GetRole(actor) != "admin") {
		http.Error(w, msgNotFound, http.StatusNotFound)
		return
	}

	if err := s.ring.DeleteKey(targetAK, skID); err != nil {
		s.recordAudit(r.Context(), AuditRecord{
			Action: AuditActionCredSKDelete, ObjectType: "credential", Object: targetAK,
			Detail: skID, Result: auditResultError,
		})
		http.Error(w, msgNotFound, http.StatusNotFound)
		return
	}

	if err := s.PersistCredentials(); err != nil {
		s.recordAudit(r.Context(), AuditRecord{
			Action: AuditActionCredPersistFail, ObjectType: "credential", Object: targetAK,
			Detail: skID, Result: auditResultError,
		})
		sendJSONResponse(w, map[string]any{"error": "持久化失败"}, http.StatusInternalServerError)
		return
	}

	s.recordAudit(r.Context(), AuditRecord{
		Action: AuditActionCredSKDelete, ObjectType: "credential", Object: targetAK,
		Detail: skID, Result: auditResultSuccess,
	})
	sendJSONResponse(w, map[string]any{"success": true}, http.StatusOK)
}

// skExpireRequest 是 POST /api/credentials/{ak}/sk/{skID}/expire 的请求体。
type skExpireRequest struct {
	// Until 过期截止时间（RFC3339）。空串 = 恢复永久有效（永不过期）。
	Until string `json:"until"`
}

// skExpireHandler 处理 POST /api/credentials/{ak}/sk/{skID}/expire——设单条 SK 生效截止。
//
// until RFC3339；空串 = 永不过期。权限与删除一致（本人或 admin）。
func (s *Service) HandleSkExpire(w http.ResponseWriter, r *http.Request) {
	// nil 安全（判据 16）：装配层以 `h.credentials.X(...)` 直调，而部分测试/降级路径
	// 未装配本服务 ⇒ 不判 nil 就 panic（曾以 E2E `EOF` 暴露）。
	if s == nil {
		http.Error(w, msgCredRingMissing, http.StatusServiceUnavailable)
		return
	}
	targetAK := r.PathValue("ak")
	skID := r.PathValue("skID")
	actor := authn.ActorFrom(r.Context())
	if actor == "" || (actor != targetAK && s.GetRole(actor) != "admin") {
		http.Error(w, msgNotFound, http.StatusNotFound)
		return
	}

	var req skExpireRequest
	if r.Body != nil {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			sendJSONResponse(w, map[string]any{"error": msgInvalidRequestBody}, http.StatusBadRequest)
			return
		}
	}
	if err := httpx.DrainAndVerifyBody(r); err != nil {
		sendJSONResponse(w, map[string]any{"error": msgBadRequest}, http.StatusBadRequest)
		return
	}

	var until time.Time
	if req.Until != "" {
		t, err := time.Parse(time.RFC3339, req.Until)
		if err != nil {
			sendJSONResponse(w, map[string]any{"error": "until 需为 RFC3339 时间（如 2026-09-01T12:00:00Z）"}, http.StatusBadRequest)
			return
		}
		until = t
	}

	if err := s.ring.ExpireKey(targetAK, skID, until); err != nil {
		s.recordAudit(r.Context(), AuditRecord{
			Action: AuditActionCredSKExpire, ObjectType: "credential", Object: targetAK,
			Detail: skID, Result: auditResultError,
		})
		http.Error(w, msgNotFound, http.StatusNotFound)
		return
	}

	if err := s.PersistCredentials(); err != nil {
		s.recordAudit(r.Context(), AuditRecord{
			Action: AuditActionCredPersistFail, ObjectType: "credential", Object: targetAK,
			Detail: skID, Result: auditResultError,
		})
		sendJSONResponse(w, map[string]any{"error": "持久化失败"}, http.StatusInternalServerError)
		return
	}

	s.recordAudit(r.Context(), AuditRecord{
		Action: AuditActionCredSKExpire, ObjectType: "credential", Object: targetAK,
		Detail: skID, Result: auditResultSuccess,
	})
	sendJSONResponse(w, map[string]any{"success": true, "until": req.Until}, http.StatusOK)
}

// AkSummary 是 GET /api/credentials 的单个 AK 摘要（admin-only）。
type AkSummary struct {
	AK      string `json:"ak"`
	Owner   string `json:"owner"`
	SKCount int    `json:"sk_count"`
	AliveSK int    `json:"alive_sk"`
}

// akListResponse 是 GET /api/credentials 的响应体。
type akListResponse struct {
	AKs   []AkSummary `json:"ak"`
	Total int         `json:"total"`
}

// akListHandler 处理 GET /api/credentials——admin 全量 AK 列表（不下发明文 SK）。
func (s *Service) HandleAkList(w http.ResponseWriter, r *http.Request) {
	// nil 安全（判据 16）：装配层以 `h.credentials.X(...)` 直调，而部分测试/降级路径
	// 未装配本服务 ⇒ 不判 nil 就 panic（曾以 E2E `EOF` 暴露）。
	if s == nil {
		http.Error(w, msgCredRingMissing, http.StatusServiceUnavailable)
		return
	}
	actor := authn.ActorFrom(r.Context())
	if actor == "" || s.GetRole(actor) != "admin" {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if s.ring == nil {
		sendJSONResponse(w, map[string]any{"error": msgCredRingMissing}, http.StatusInternalServerError)
		return
	}

	keys := s.ring.Snapshot()
	summaries := make([]AkSummary, 0, len(keys))
	now := time.Now()
	for i := range keys {
		alive := 0
		for _, e := range keys[i].Entries {
			if isAlive(e, now) {
				alive++
			}
		}
		summaries = append(summaries, AkSummary{
			AK:      keys[i].AK,
			Owner:   keys[i].Owner,
			SKCount: len(keys[i].Entries),
			AliveSK: alive,
		})
	}

	s.recordAudit(r.Context(), AuditRecord{
		Action: AuditActionCredAKList, ObjectType: "credential", Object: "*",
		Result: auditResultSuccess, Detail: fmt.Sprintf("ak_count=%d", len(summaries)),
	})
	sendJSONResponse(w, akListResponse{AKs: summaries, Total: len(summaries)}, http.StatusOK)
}

// isAlive 判定条目是否存活（与 accesskey.Ring aliveLocked 同语义的本地副本，
// 供 akListHandler 摘要计算使用）。
func isAlive(e accesskey.SKEntry, now time.Time) bool {
	if e.Status == accesskey.StatusDisabled {
		return false
	}
	if e.ExpiresAt.IsZero() {
		return true
	}
	return now.Before(e.ExpiresAt)
}

// AkAddRequest 是 POST /api/credentials 的请求体（admin-only，4B 注册启用）。
type AkAddRequest struct {
	AK     string `json:"ak"`
	Owner  string `json:"owner"`
	Secret string `json:"secret,omitempty"`
	// Role 账号级角色（node/user，默认 user；admin AK 不可经此创建——role:"admin"
	// 拒绝/降级，防管理端点产生二主，I6/DEC-A）。
	Role string `json:"role,omitempty"`
}

// akAddHandler 处理 POST /api/credentials——admin 新增 AK（4B 注册用；4A 无 admin → 403）。
// 实现保留（任务 5 端点表）；4A 因恒无 admin 条目，逻辑上不可达，但仍完整实现供 4B 启用。
func (s *Service) HandleAkAdd(w http.ResponseWriter, r *http.Request) {
	// nil 安全（判据 16）：装配层以 `h.credentials.X(...)` 直调，而部分测试/降级路径
	// 未装配本服务 ⇒ 不判 nil 就 panic（曾以 E2E `EOF` 暴露）。
	if s == nil {
		http.Error(w, msgCredRingMissing, http.StatusServiceUnavailable)
		return
	}
	req, ok := s.ReadAKAddRequest(w, r)
	if !ok {
		return
	}
	sk, ok := akAddResolveSecret(w, req)
	if !ok {
		return
	}
	skBytes, _ := hex.DecodeString(sk)
	role, ok := parseAKAddRole(w, req.Role)
	if !ok {
		return
	}

	if err := s.ring.UpsertAK(req.AK, req.Owner); err != nil {
		sendJSONResponse(w, map[string]any{"error": err.Error()}, http.StatusBadRequest)
		return
	}
	if role != accesskey.RoleUser {
		// 非默认角色：登记后回写 Key.Role（Snapshot+Replace 是公开改写路径；akAdd
		// 由 admin 调用，覆盖 UpsertAK 直建的空 Role 无害——replace 归一空为 user，
		// 显式非 user 角色回写）。
		if err := s.SetAKRole(req.AK, role); err != nil {
			sendJSONResponse(w, map[string]any{"error": err.Error()}, http.StatusBadRequest)
			return
		}
	}
	newID, err := s.ring.AddKey(req.AK, skBytes, accesskey.WithMeta(accesskey.Meta{Type: "initial"}))
	if err != nil {
		sendJSONResponse(w, map[string]any{"error": err.Error()}, http.StatusBadRequest)
		return
	}

	if err := s.PersistCredentials(); err != nil {
		s.recordAudit(r.Context(), AuditRecord{
			Action: AuditActionCredPersistFail, ObjectType: "credential", Object: req.AK,
			Detail: newID, Result: auditResultError,
		})
		sendJSONResponse(w, map[string]any{"error": "持久化失败"}, http.StatusInternalServerError)
		return
	}

	s.recordAudit(r.Context(), AuditRecord{
		Action: AuditActionCredAKAdd, ObjectType: "credential", Object: req.AK,
		Result: auditResultSuccess, Detail: fmt.Sprintf("sk_id=%s", newID),
	})
	if req.Secret == "" {
		// 仅未显式提供 secret 时单次返回生成的秘密。
		sendJSONResponse(w, map[string]any{"ak": req.AK, "sk_id": newID, "secret": sk}, http.StatusOK)
		return
	}
	sendJSONResponse(w, map[string]any{"ak": req.AK, "sk_id": newID}, http.StatusOK)
}

// readAKAddRequest 校验 admin 角色 + Ring 装配，并解析 ak add 请求体（MaxBytesReader
// 上限 + drain 哈希校验 + ak 非空）。失败已写响应，返回 false。
func (s *Service) ReadAKAddRequest(w http.ResponseWriter, r *http.Request) (*AkAddRequest, bool) {
	actor := authn.ActorFrom(r.Context())
	if actor == "" || s.GetRole(actor) != "admin" {
		http.Error(w, "forbidden", http.StatusForbidden)
		return nil, false
	}
	if s.ring == nil {
		sendJSONResponse(w, map[string]any{"error": msgCredRingMissing}, http.StatusInternalServerError)
		return nil, false
	}

	r.Body = http.MaxBytesReader(w, r.Body, MaxCredentialsBodyBytes)
	var req AkAddRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		sendJSONResponse(w, map[string]any{"error": CredentialBodyDecodeError(err)}, http.StatusBadRequest)
		return nil, false
	}
	if err := httpx.DrainAndVerifyBody(r); err != nil {
		sendJSONResponse(w, map[string]any{"error": msgBadRequest}, http.StatusBadRequest)
		return nil, false
	}
	if req.AK == "" {
		sendJSONResponse(w, map[string]any{"error": "ak 不能为空"}, http.StatusBadRequest)
		return nil, false
	}
	return &req, true
}

// akAddResolveSecret 解析新增 AK 的 SK：显式 secret 需为 64-hex（32 字节）；未给则
// accesskey.RandomHexHex 生成 32B 随机（收归随机段生成），返回给 admin 一次。非法返回 false。
func akAddResolveSecret(w http.ResponseWriter, req *AkAddRequest) (string, bool) {
	var sk string
	if req.Secret != "" {
		dec, derr := hex.DecodeString(req.Secret)
		if derr != nil || len(dec) != 32 {
			sendJSONResponse(w, map[string]any{"error": "secret 需为 64-hex（32 字节）"}, http.StatusBadRequest)
			return "", false
		}
		sk = req.Secret
	} else {
		gen, gerr := accesskey.RandomHexHex(32)
		if gerr != nil {
			sendJSONResponse(w, map[string]any{"error": "生成 secret 失败"}, http.StatusInternalServerError)
			return "", false
		}
		sk = gen
	}
	return sk, true
}

// parseAKAddRole 解析 AK 角色（I6/IP）：'node'/'user'/'空' 合法（”/user → user）；
// role:"admin" 拒绝（400）——admin 只经 register 首条原子授予，管理端点不可创建（防二主接管）。
func parseAKAddRole(w http.ResponseWriter, r string) (accesskey.Role, bool) {
	role := accesskey.RoleUser
	if r == string(accesskey.RoleNode) {
		role = accesskey.RoleNode
	} else if r != "" && r != string(accesskey.RoleUser) {
		sendJSONResponse(w, map[string]any{"error": "role 仅支持 node/user（admin 不可经此创建）"}, http.StatusBadRequest)
		return "", false
	}
	return role, true
}

// akDeleteRequest 是 DELETE /api/credentials/{ak} 的请求体（admin + 二次确认）。
type akDeleteRequest struct {
	Confirm string `json:"confirm"`
	Force   bool   `json:"force"`
}

// setAKRole 经公开 Snapshot+Replace 改写指定 AK 的账号级角色（akAddHandler 非 user
// 角色回写用）。AK 不存在返回 ErrNotFound 语义错误。
func (s *Service) SetAKRole(ak string, role accesskey.Role) error {
	if s == nil {
		return ErrCredentialRingUnavailable
	}
	if s.ring == nil {
		return ErrCredentialRingUnavailable
	}
	snap := s.ring.Snapshot()
	found := false
	for i := range snap {
		if snap[i].AK == ak {
			snap[i].Role = role
			found = true
			break
		}
	}
	if !found {
		return accesskey.ErrNotFound
	}
	return s.ring.Replace(snap)
}

// akDeleteHandler 处理 DELETE /api/credentials/{ak}——admin 删除整个 AK。
//
// 二次确认：confirm 必须等于目标 AK（不匹配 400）；有活跃 SK（Lookup 非空）且非 force
// → 400；confirm+force → Ring.DeleteAK + Store.Save + RecordAudit(credential_ak_delete)。
// 删除后该 AK 下所有 SK 立即失效（认证 401）。
func (s *Service) HandleAkDelete(w http.ResponseWriter, r *http.Request) {
	// nil 安全（判据 16）：装配层以 `h.credentials.X(...)` 直调，而部分测试/降级路径
	// 未装配本服务 ⇒ 不判 nil 就 panic（曾以 E2E `EOF` 暴露）。
	if s == nil {
		http.Error(w, msgCredRingMissing, http.StatusServiceUnavailable)
		return
	}
	targetAK := r.PathValue("ak")
	actor := authn.ActorFrom(r.Context())
	if actor == "" || s.GetRole(actor) != "admin" {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if s.ring == nil {
		sendJSONResponse(w, map[string]any{"error": msgCredRingMissing}, http.StatusInternalServerError)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, MaxCredentialsBodyBytes)
	var req akDeleteRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		sendJSONResponse(w, map[string]any{"error": CredentialBodyDecodeError(err)}, http.StatusBadRequest)
		return
	}
	if err := httpx.DrainAndVerifyBody(r); err != nil {
		sendJSONResponse(w, map[string]any{"error": msgBadRequest}, http.StatusBadRequest)
		return
	}

	if req.Confirm != targetAK {
		sendJSONResponse(w, map[string]any{"error": "confirm 必须等于目标 AK"}, http.StatusBadRequest)
		return
	}

	// I6：admin 角色 AK 不可删除（防唯一 admin 自删→系统无 admin、下一次注册者
	// 即 admin 的接管竞态）。检查放在 confirm 之后（先过确认门槛），直接查 Ring。
	if k, ok := s.ring.GetKey(targetAK); ok && k.Role == accesskey.RoleAdmin {
		s.recordAudit(r.Context(), AuditRecord{
			Action: AuditActionCredAKDelete, ObjectType: "credential", Object: targetAK,
			Result: auditResultDenied, Detail: "admin role ak not deletable",
		})
		sendJSONResponse(w, map[string]any{"error": "admin 角色 AK 不可删除"}, http.StatusBadRequest)
		return
	}

	// 活跃 SK 检查（Lookup 非空 = 至少一个 alive 条目）；有活跃 SK 且非 force → 400。
	if entries, ok := s.ring.Lookup(targetAK); ok && len(entries) > 0 && !req.Force {
		sendJSONResponse(w, map[string]any{"error": "该 AK 有活跃 SK，需 force=true 才能删除"}, http.StatusBadRequest)
		return
	}

	if err := s.ring.DeleteAK(targetAK); err != nil {
		if errors.Is(err, accesskey.ErrNotFound) {
			s.recordAudit(r.Context(), AuditRecord{
				Action: AuditActionCredAKDelete, ObjectType: "credential", Object: targetAK,
				Result: auditResultError, Detail: msgNotFound,
			})
			http.Error(w, msgNotFound, http.StatusNotFound)
			return
		}
		sendJSONResponse(w, map[string]any{"error": err.Error()}, http.StatusInternalServerError)
		return
	}

	if err := s.PersistCredentials(); err != nil {
		s.recordAudit(r.Context(), AuditRecord{
			Action: AuditActionCredPersistFail, ObjectType: "credential", Object: targetAK,
			Result: auditResultError, Detail: "ak delete",
		})
		sendJSONResponse(w, map[string]any{"error": "持久化失败"}, http.StatusInternalServerError)
		return
	}

	s.recordAudit(r.Context(), AuditRecord{
		Action: AuditActionCredAKDelete, ObjectType: "credential", Object: targetAK,
		Result: auditResultSuccess, Detail: fmt.Sprintf("force=%v", req.Force),
	})
	sendJSONResponse(w, map[string]any{"success": true, "ak": targetAK}, http.StatusOK)
}

// MaxCredentialsBodyBytes 是 ak add/delete 请求体的上限（1 KiB——ak/owner/secret/
// confirm/force 字段都很小；超限直接拒绝，避免恶意大 body）。
const MaxCredentialsBodyBytes = 1 << 10

// CredentialBodyDecodeError 区分两类 JSON 解析错误信息：
//   - 请求体超过 MaxBytesReader 上限 → 明确提示"请求体过大"（而非泛化 invalid body）；
//   - 其余语法/类型错误 → invalid request body。
func CredentialBodyDecodeError(err error) string {
	if err != nil && errors.Is(err, http.ErrBodyReadAfterClose) {
		// MaxBytesReader 超限后首次读取即返回该错误——提示体量过大。
		return "request body too large (max 1 KiB)"
	}
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		return "request body too large (max 1 KiB)"
	}
	return msgInvalidRequestBody
}

// urlSigTTLFromCfg 返回 URL 票形态的 TTL 上限（`registration.download_token_ttl`；
// 0/缺省 → defaultURLSigTTL=1h）。装配后只读。
func (s *Service) URLSigTTLFromCfg() time.Duration {
	if s == nil {
		return 0
	}
	if cfg := s.cfg(); cfg != nil && cfg.Registration.DownloadTokenTTL > 0 {
		return cfg.Registration.DownloadTokenTTL
	}
	return 0 // 0 → RingAuthenticator.urlSigTTL() 回落 defaultURLSigTTL
}

// sendJSONResponse 写出 JSON 响应（唯一实现 internal/httpjson；参数顺序 body→code）。
func sendJSONResponse(w http.ResponseWriter, body any, code int) {
	httpjson.Send(w, code, body)
}

// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretsview

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/cocomhub/sproxy/internal/httpjson"
	"github.com/cocomhub/sproxy/internal/httpx"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
	"github.com/cocomhub/sproxy/pkg/volume/secrets"

	"github.com/cocomhub/sproxy/pkg/api"
)

// secrets_api.go 是 **per-owner 默认 secrets 卷** 的 HTTP 管理面（CLI/Web 创建/列表/导出/删除
// secret）。
//
// 寻址模型（用户裁定 2026-10-15）：默认 secrets 卷**不是 registry 里的已装配卷**，而是每个
// owner 租户根下 **meta 桶内的** `meta/secrets/` 目录（`<storage_root>/<owner>/meta/secrets/`）
// ——由**请求 owner** 唯一决定（`secretsManagerFor`）。owner 首次使用即自动派生该目录（免声明）。
//
// **为什么在 meta 桶内（2026-10-15 追加裁定）**：此前落租户根下的裸 `secrets/` 段——它**不在
// 功能桶白名单内**，于是 `stats`/`du` 与容量扫描按「未知段 → 用户文件」兜底，把密钥字节（每个
// 60+ 字节）算进该 owner 的**用户用量**（污染配额水位与文件数）。meta 桶是**服务端内部账本桶**
// （与 `<owner>/meta/credentials.json` 同族）：天然不计入用户文件数/分类用量（仅计入租户
// `totalUsage` 与 meta 子 Scope），且仍受同一 `storage.Root` 的 at-rest 加解密与封印语义。
//
// 与通用文件 API 的关系（客观约束，2026-10-04 核实）：通用 /upload /download /api/files 的
// `?volume=` 与 `?subdir=` 只解析**功能桶**映射的用户面路径（恒在 `user/` 桶内），meta 桶既不由
// 用户面路径映射触达（`remote_read` 等内部面才读写 meta）。故 secret 管理必须走**专用
// /api/secrets 端点**——这同时是正确安全设计（secret 不混入普通文件列表、不被通用删除/列表误管）。
//
// 服务端只做「校验 + 落盘到 owner 的 secrets 桶」，**不参与任何口令/密钥派生**：
//   - mode=random：服务端 crypto/rand 生成 32B→hex，返回给创建者（供立即备份）。
//   - mode=import / passphrase：客户端传 `value`（本地派生结果），服务端校验 64-hex 后写盘。
//
// 原始口令永不传输到本层。

// secretsBucketDir 是 per-owner 默认 secrets 桶在**租户根**下的相对目录（斜杠分隔）：密钥文件落
// `<storage_root>/<owner>/meta/secrets/<name>`（用户裁定 2026-10-15：每个 owner 各自的默认
// secrets 卷——同名 per-owner 隔离、免声明、owner 首次使用时自动派生）。
//
// **在 meta 桶内**（见文件头「为什么在 meta 桶内」）：secret 字节属服务端内部账本口径，
// 不得计入该 owner 的用户用量/文件数（`stats`/`du`/容量扫描按功能桶分类，未知段会兜底成用户文件）。
const secretsBucketDir = "meta/secrets"

// ErrSecretsTenantUnavailable 标记「请求者租户不可用」（未装配存储根 / 非法 owner）——
// handler 据此回 503（能力不可用）而非 500（服务端故障）。
var ErrSecretsTenantUnavailable = errors.New("secrets: owner 租户不可用")

// ReadOwnerDefaultSecret 读取 **owner 默认 secrets 桶**里的一个 secret（一次性：打开租户 →
// 归属校验/读取 → 关闭），供**服务级解析器**在有 owner 上下文时使用
// （`secret_url: secrets://default-secrets/<名>` 的运行期解析）。
//
// 与 `Handlers.secretsManagerFor` 的差别是租户来源：本函数经 `storage.OpenTenant` **临时**打开
// `<默认卷根>/<owner>`（用完即关）——**刻意不建第二份租户缓存**：默认卷的租户缓存权威由
// `s.tenants`（`Handlers.tenantFor`）单一持有（约定见 `registry.Set.Tenant` 与
// `Handlers.volumeTenant`：默认卷一律走 `tenantFor`，避免同路径双句柄/双缓存）。
// 加解密态与封印规则继承自同一父根（`set.DefaultRoot()`）⇒ 与 HTTP 面读写的是同一批字节。
//
// 失败 fail-closed：卷集未装配 / 默认卷无本地根 / owner 非法 → `ErrSecretsTenantUnavailable`；
// 桶内无该 secret → 底层读错误（调用方包装）。
func ReadOwnerDefaultSecret(ctx context.Context, set *registry.Set, owner, name string, logger *slog.Logger) ([]byte, error) {
	if set == nil || set.DefaultRoot() == nil {
		return nil, fmt.Errorf("%w: 卷集未装配或默认卷无本地根（owner %q）", ErrSecretsTenantUnavailable, storage.NormalizeOwner(owner))
	}
	tnt, err := storage.OpenTenant(set.DefaultRoot(), storage.NormalizeOwner(owner))
	if err != nil {
		return nil, fmt.Errorf("%w: owner %q: %w", ErrSecretsTenantUnavailable, storage.NormalizeOwner(owner), err)
	}
	defer func() { _ = tnt.Root().Close() }() // 临时句柄：用完即关（不参与默认卷租户缓存）
	mgr, merr := secretsManagerFromTenant(tnt, logger)
	if merr != nil {
		return nil, merr
	}
	return mgr.Read(ctx, name)
}

// secretsManagerFromTenant 在 owner 的租户根上派生默认 secrets 桶并构造 Manager：
//  1. 首次使用**自动派生**桶：`<tenantRoot>/meta/secrets/`（MkdirAll 0700，幂等）；
//  2. 经 `NewRootSecretsFS` 取视图（at-rest 透明加解密 + 封印 + 用户可见长度）并注入 0600
//     加固回调 —— 与既有「卷内 secrets/ 目录」口径一致（R26 登记项闭环）。
func secretsManagerFromTenant(tnt *storage.Tenant, logger *slog.Logger) (*secrets.Manager, error) {
	// nil 安全（判据 16）：调用方有守卫，但本函数也可能被新调用点直接使用 ——
	// 不判 nil 就是 `tnt.Root()` 解引用 panic（另一个 nil 租户形态还会在 err 路径解 tnt.ID）。
	if tnt == nil || tnt.Root() == nil {
		return nil, fmt.Errorf("%w: 租户根不可用", ErrSecretsTenantUnavailable)
	}
	rt := tnt.Root()
	if err := rt.MkdirAll(secretsBucketDir, 0o700); err != nil {
		return nil, fmt.Errorf("secrets: 派生 owner %q 的默认 secrets 桶失败: %w", tnt.ID, err)
	}
	fs := NewRootSecretsFS(rt, secretsBucketDir, logger)
	var opts []secrets.ManagerOption
	if c, ok := fs.(interface{ ChmodSecret(name string) error }); ok {
		opts = append(opts, secrets.WithLocalChmod(c.ChmodSecret))
	}
	return secrets.NewManager(fs, secrets.DefaultVolumeName, true, opts...), nil
}

// secretsManagerFor 返回 **owner 的默认 secrets 卷** Manager（HTTP 管理面：租户来自
// `s.tenantFor`，空 owner 归一 anonymous）。解析步骤见 secretsManagerFromTenant。
func (s *Service) SecretsManagerFor(owner string) (*secrets.Manager, error) {
	tnt := s.tenantFor(owner)
	if tnt == nil || tnt.Root() == nil {
		return nil, fmt.Errorf("%w: owner %q", ErrSecretsTenantUnavailable, storage.NormalizeOwner(owner))
	}
	return secretsManagerFromTenant(tnt, s.loggerOrDefault())
}

// secretManagerOrFail 解析**请求者 owner** 的默认 secrets 卷 Manager；失败时已写响应并返回 nil
// （四个 handler 共用同一 owner 贯穿与错误分类，避免各写一份）。
func (s *Service) secretManagerOrFail(w http.ResponseWriter, r *http.Request) *secrets.Manager {
	owner := s.requestOwner(r)
	mgr, err := s.SecretsManagerFor(owner)
	if err == nil {
		return mgr
	}
	if errors.Is(err, ErrSecretsTenantUnavailable) {
		s.loggerOrDefault().WarnContext(r.Context(), "secrets: 请求者租户不可用（默认 secrets 桶无法解析）",
			"owner", storage.NormalizeOwner(owner), "err", err)
		http.Error(w, msgSecretsUnavailable, http.StatusServiceUnavailable)
		return nil
	}
	s.loggerOrDefault().Error("secrets: 默认 secrets 桶派生失败", "owner", storage.NormalizeOwner(owner), "err", err)
	http.Error(w, "secrets 卷不可用", http.StatusInternalServerError)
	return nil
}

// CreateSecretRequest 是 POST /api/secrets 请求体。
//   - mode: "random"（缺省）→ 服务端生成随机 secret（origin=random），响应返回 value 供备份；
//   - mode: "import"/"passphrase" → 客户端传 `value`（32B hex 本地派生结果）到 secrets 卷。
type CreateSecretRequest struct {
	Name   string `json:"name"`
	Mode   string `json:"mode"`
	Value  string `json:"value"`
	Origin string `json:"origin"` // 来源标注（random/passphrase/import）；信息性，不影响落盘内容
}

type SecretCreateResponse = api.SecretCreateResponse

// createSecretHandler 处理 POST /api/secrets：创建（追加/覆盖）一个 secret。
// 客户端负责派生/生成，本 handler 只校验+落盘。
//
// 错误分类（Important-2 修复，哨兵错误替代脆弱文案匹配）：
//   - 客户端输入错误（非法名/非法值/未知 mode）→ 400；
//   - 服务端 IO/落盘故障 → 500（不误归为客户端错误）。
//
// **响应脱敏 + 服务端日志记原始错误**（2026-10-04 用户要求可排障）：客户端只见
// 脱敏文案（不泄漏 FS 路径/内部细节）；原始错误（含 %w 链）经 s.loggerOrDefault().Error 落服务端
// 日志——安全与可排查性兼得，不违反「禁止静默失败」纪律。
// msgSecretsUnavailable 是默认 secrets 桶不可解析（请求者租户不可用）的共用错误文案（S1192 收敛）。
const msgSecretsUnavailable = "secrets 卷不可用（请求者租户未装配存储根）"

func (s *Service) HandleCreateSecret(w http.ResponseWriter, r *http.Request) {
	mgr := s.secretManagerOrFail(w, r)
	if mgr == nil {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var req CreateSecretRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields() // 未知字段不得静默忽略（创建/覆盖密钥入口）
	if err := dec.Decode(&req); err != nil {
		http.Error(w, "请求体解析失败", http.StatusBadRequest)
		return
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		http.Error(w, "请求体含多余内容", http.StatusBadRequest)
		return
	}
	// 读至 EOF 触发 SproxySig bodyValidator 哈希比对（Decode 不保证读到 EOF）。
	if err := httpx.DrainAndVerifyBody(r); err != nil {
		http.Error(w, "请求体校验失败", http.StatusBadRequest)
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	switch strings.ToLower(strings.TrimSpace(req.Mode)) {
	case "random", "":
		s.createSecretRandom(w, r, mgr, req.Name)
	case "import", "passphrase":
		s.createSecretImport(w, r, mgr, req)
	default:
		http.Error(w, fmt.Sprintf("未知 mode %q（random/import/passphrase）", strings.ToLower(strings.TrimSpace(req.Mode))), http.StatusBadRequest)
	}
}

// auditSecretFailed 为**失败**的 secret 操作补一条审计（成功路径已各自埋点）。
//
// 安全语义（设计 §9.1）：`secret_export` 的失败——尤其 400（非法名/路径穿越）——是**攻击信号**，
// 必须留痕；反之 Detail **只写状态码**，绝不写入 secret 值或其派生（审计条目本身是低权限可读面
// 的潜在扩散点，见 §5.7）。
func (s *Service) auditSecretFailed(r *http.Request, action, name string, status int) {
	s.recordAudit(r.Context(), Event{
		Action: action, ObjectType: "secret", Object: name, Result: auditResultError,
		Detail: fmt.Sprintf("失败（HTTP %d）", status),
	})
}

// createSecretRandom 处理 mode=random：服务端生成随机 secret，返回 value 供备份。
func (s *Service) createSecretRandom(w http.ResponseWriter, r *http.Request, mgr *secrets.Manager, name string) {
	key, err := mgr.Create(r.Context(), name)
	if err != nil {
		if errors.Is(err, secrets.ErrInvalidSecretName) {
			s.auditSecretFailed(r, "secret_create", name, http.StatusBadRequest)
			http.Error(w, "secret 创建失败", http.StatusBadRequest)
			return
		}
		s.loggerOrDefault().Error("创建随机 secret 落盘失败", "name", name, "err", err)
		s.auditSecretFailed(r, "secret_create", name, http.StatusInternalServerError)
		http.Error(w, "secret 创建失败", http.StatusInternalServerError)
		return
	}
	s.recordAudit(r.Context(), Event{
		Action: "secret_create", ObjectType: "secret", Object: name, Result: auditResultSuccess,
		Detail: "mode=random",
	})
	sendJSONResponse(w, SecretCreateResponse{
		Name: name, Value: string(key), Origin: "random",
	}, http.StatusOK)
}

// createSecretImport 处理 mode=import/passphrase：客户端上传本地派生结果，校验后落盘。
func (s *Service) createSecretImport(w http.ResponseWriter, r *http.Request, mgr *secrets.Manager, req CreateSecretRequest) {
	if strings.TrimSpace(req.Value) == "" {
		http.Error(w, "import/passphrase 模式需提供 value（64 位小写 hex）", http.StatusBadRequest)
		return
	}
	_, err := mgr.Import(r.Context(), req.Name, []byte(req.Value))
	if err != nil {
		if errors.Is(err, secrets.ErrInvalidSecretName) || errors.Is(err, secrets.ErrInvalidSecretValue) {
			s.auditSecretFailed(r, "secret_create", req.Name, http.StatusBadRequest)
			http.Error(w, "secret 导入失败", http.StatusBadRequest)
			return
		}
		s.loggerOrDefault().Error("导入 secret 落盘失败", "name", req.Name, "err", err)
		s.auditSecretFailed(r, "secret_create", req.Name, http.StatusInternalServerError)
		http.Error(w, "secret 导入失败", http.StatusInternalServerError)
		return
	}
	origin := req.Origin
	if origin == "" {
		origin = "import"
	}
	s.recordAudit(r.Context(), Event{
		Action: "secret_create", ObjectType: "secret", Object: req.Name, Result: auditResultSuccess,
		Detail: "mode=" + origin,
	})
	sendJSONResponse(w, SecretCreateResponse{
		Name: req.Name, Origin: origin, Message: "ok",
	}, http.StatusOK)
}

// SecretsListResponse 是 GET /api/secrets 响应。
type SecretsListResponse struct {
	Secrets []string `json:"secrets"`
}

// listSecretsHandler 处理 GET /api/secrets：列出卷内全部 secret 名（排序）。
func (s *Service) HandleListSecrets(w http.ResponseWriter, r *http.Request) {
	mgr := s.secretManagerOrFail(w, r)
	if mgr == nil {
		return
	}
	names, err := mgr.List(r.Context())
	if err != nil {
		s.loggerOrDefault().Error("secrets 列表失败", "err", err)
		http.Error(w, "secrets 列表失败", http.StatusInternalServerError)
		return
	}
	if names == nil {
		names = []string{} // 空集合是 `[]`，不是 `null`
	}
	sendJSONResponse(w, SecretsListResponse{Secrets: names}, http.StatusOK)
}

// exportSecretHandler 处理 GET /api/secrets/{name}：导出 secret 内容（明文 hex）。
// 供备份/迁移（CLI secret export / web 下载）。不存在 fail-closed。
func (s *Service) HandleExportSecret(w http.ResponseWriter, r *http.Request) {
	mgr := s.secretManagerOrFail(w, r)
	if mgr == nil {
		return
	}
	name := r.PathValue("name")
	data, err := mgr.Read(r.Context(), name)
	if err != nil {
		// 非法名（路径穿越等）→ 400；不存在 → 404；IO 故障 → 500。
		status := http.StatusNotFound
		if errors.Is(err, secrets.ErrInvalidSecretName) {
			status = http.StatusBadRequest
		} else if !errors.Is(err, secrets.ErrNotFound) {
			status = http.StatusInternalServerError
			s.loggerOrDefault().Error("读取 secret 失败", "name", name, "err", err)
		}
		s.auditSecretFailed(r, "secret_export", name, status)
		http.Error(w, "读取 secret 失败", status)
		return
	}
	// 明文返回（hex 文本）；调用方负责后续保护（默认加密/自保管）。
	// 导出 = 明文外泄风险点（安全敏感，必须可追溯）。
	s.recordAudit(r.Context(), Event{
		Action: "secret_export", ObjectType: "secret", Object: name, Result: auditResultSuccess,
	})
	sendJSONResponse(w, SecretCreateResponse{
		Name: name, Value: string(data), Origin: "export",
	}, http.StatusOK)
}

// deleteSecretHandler 处理 DELETE /api/secrets/{name}：删除 secret。
// 不存在 fail-closed（不静默 no-op）。
func (s *Service) HandleDeleteSecret(w http.ResponseWriter, r *http.Request) {
	mgr := s.secretManagerOrFail(w, r)
	if mgr == nil {
		return
	}
	name := r.PathValue("name")
	// 先确认存在（fail-closed：删除不存在返回 404，不静默成功）。
	exists, err := mgr.Exists(r.Context(), name)
	if err != nil || !exists {
		status := http.StatusNotFound
		if err != nil && errors.Is(err, secrets.ErrInvalidSecretName) {
			status = http.StatusBadRequest
		}
		if err != nil && !errors.Is(err, secrets.ErrInvalidSecretName) {
			s.loggerOrDefault().Error("删除前探测 secret 失败", "name", name, "err", err)
		}
		s.auditSecretFailed(r, "secret_delete", name, status)
		http.Error(w, "secret 不存在", status)
		return
	}
	// 被卷引用中的密钥不得删除：否则引用卷会静默不可解锁（前端已有引导，后端兜底防绕过 UI/CLI）。
	owner := storage.NormalizeOwner(s.requestOwner(r))
	if refs := s.secretReferencesFor(owner, name); len(refs) > 0 {
		msg := "密钥正被以下卷引用，无法删除：" + strings.Join(refs, "、")
		s.auditSecretFailed(r, "secret_delete", name, http.StatusConflict)
		sendJSONResponse(w, map[string]string{"error": msg}, http.StatusConflict)
		return
	}
	// secrets.Manager 唯一句柄经 fs.Delete 删除（name 已由 Exists 确认合法）。
	if err := mgr.Remove(r.Context(), name); err != nil {
		s.loggerOrDefault().Error("删除 secret 失败", "name", name, "err", err)
		http.Error(w, "删除 secret 失败", http.StatusInternalServerError)
		return
	}
	s.recordAudit(r.Context(), Event{
		Action: "secret_delete", ObjectType: "secret", Object: name, Result: auditResultSuccess,
	})
	sendJSONResponse(w, map[string]string{"name": name, "deleted": "true"}, http.StatusOK)
}

// sendJSONResponse 写出 JSON 响应（唯一实现 internal/httpjson；参数顺序 body→code）。
func sendJSONResponse(w http.ResponseWriter, body any, code int) {
	httpjson.Send(w, code, body)
}

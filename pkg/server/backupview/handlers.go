// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// backup_api.go 是备份服务端端点（roadmap 12.2-3 备份 P2）：
// POST /api/backup —— 源=本地卷 user 桶 sync.FS → 目标=配置卷（本地卷或外部卷
// federated 写面，经 registry.ExternalBackend.FS() 取远端写面）。
// 复用 pkg/backup 引擎（#619 P1，Run 签名 + Report 结构——本文件只做装配/接线，
// 不改引擎）。增量语义由引擎 manifest 比对（size+mtime）保证；配额记账经
// backupQuotaFS 逐文件写前预留（owner user 桶 Scope + 目标卷容量池）。
// 部分失败：HTTP 200 + Report JSON（failed/errors 显式化，不静默）。

package backupview

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"path/filepath"
	"strings"

	"github.com/cocomhub/sproxy/internal/httpx"
	backupengine "github.com/cocomhub/sproxy/pkg/backup"
	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/storage/capacity"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
	"github.com/cocomhub/sproxy/pkg/volume/trusted"
)

// BackupRequest 是 POST /api/backup 的请求体。
type BackupRequest struct {
	// Target 是目标卷名（必填）：外部卷（federated/baidupcs 等）走其写面 FS；
	// 本地卷写该卷 owner user 桶。ACL 校验：请求者 owner 必须在目标卷视图内。
	Target string `json:"target"`
	// Source 是源卷名（可选；空 = 默认卷）。源恒为本地卷（owner user 桶）。
	Source string `json:"source,omitempty"`
	// Verify 传输后对目标 Stat 校验 size（对齐引擎 Options.Verify）。
	Verify bool `json:"verify,omitempty"`
	// Concurrent 并发传输文件数（<=0 = 引擎默认 4）。
	Concurrent int `json:"concurrent,omitempty"`
	// Exclude 排除 glob 模式（path.Match 语义，对齐 pkg/sync ParseFilters）。
	Exclude []string `json:"exclude,omitempty"`
}

// APIReport 是服务端备份响应（引擎 Report 的 JSON 化：Err 序列化为字符串，
// 避免 error 接口在 JSON 里序列化空对象）。
type APIReport struct {
	Files     int      `json:"files"`   // 成功传输文件数
	Bytes     int64    `json:"bytes"`   // 成功传输字节数
	Skipped   int      `json:"skipped"` // manifest 命中（size+mtime 相同）跳过
	Failed    int      `json:"failed"`  // 失败文件数（含校验失败与 manifest 写失败）
	Errors    []string `json:"errors,omitempty"`
	Truncated bool     `json:"truncated"` // ctx 取消/超时：仅部分完成
}

// ReportToAPI 把引擎 Report 转成 JSON 友好的 API 报告。
//
// nil 安全（判据 16/39）：引擎未执行（装配失败/提前返回）时可能给出 nil 报告，
// 仍需回一个「全 0」的 API 报告而不是 panic。
func ReportToAPI(rep *backupengine.Report) *APIReport {
	if rep == nil {
		return &APIReport{}
	}
	out := &APIReport{
		Files: rep.Files, Bytes: rep.Bytes,
		Skipped: rep.Skipped, Failed: rep.Failed, Truncated: rep.Truncated,
	}
	for _, fe := range rep.Errors {
		msg := fe.Path
		if fe.Err != nil {
			msg += ": " + fe.Err.Error()
		}
		out.Errors = append(out.Errors, msg)
	}
	return out
}

// backupHandler 处理 POST /api/backup（主 mux 经 authMiddleware；隧道内层裸注册）。
func (s *Service) HandleBackup(w http.ResponseWriter, r *http.Request) {
	if s == nil {
		sendJSON(w, Resp{Success: false, Message: "备份功能未装配"}, http.StatusServiceUnavailable)
		return
	}
	req, ok := ParseBackupRequest(w, r)
	if !ok {
		return
	}
	owner := normalizeOwner(ownerFromRequest(r))

	// 源=本地卷 user 桶（backup 引擎泛化于 sync.FS，远端源不在本端点范围）。
	srcTnt, srcAbs, ok := s.SourceRoot(w, owner, req)
	if !ok {
		return
	}
	// **源经 `storage.Root`**（评审 P0 残余闭环）：键空间与目标一致（`user/<rel>` 前缀映射，
	// 源条目仍是裸 rel）；经 Root 即自动获得 **at-rest 透明解密**与**封印**语义
	// ——此前源是裸 `NewLocalFS(srcAbs)`（纯 os I/O）⇒ 加密卷源读到密文（备份产物不可用），
	// 故当时对加密源显式 409 拒绝；now 该拒绝不再需要（加密卷与封印卷均可作为备份源）。
	srcFS := syncpkg.NewPrefixFS(NewRootFS(srcTnt.Root()), srcTnt.UserRoot()+"/")

	// 自备份守卫：源与目标为同一实体时拒绝（与 manifest 落点无关的独立防线）。
	if s.SelfTarget(owner, req.Target, srcAbs) {
		sendJSON(w, Resp{Success: false, Message: "备份源与目标为同一卷（不支持自备份）"}, http.StatusBadRequest)
		return
	}

	// 目标卷：ACL + 装配（外部卷写面 / 本地卷 user 桶）+ 配额记账包装。
	if !s.allowed(owner, req.Target) {
		sendJSON(w, Resp{Success: false, Message: msgVolumeNotAllowed}, http.StatusForbidden)
		return
	}
	tgt, err := s.TargetFS(r.Context(), owner, req.Target)
	if err != nil {
		s.SendFSError(w, err)
		return
	}

	rep, err := backupengine.Run(r.Context(), srcFS, tgt.data, backupengine.Options{
		Concurrent: req.Concurrent,
		Verify:     req.Verify,
		Exclude:    req.Exclude,
		// manifest 落**独立 backup 功能桶**（用户 API 不可寻址的命名空间）：
		// 否则 manifest 是用户可读写路径（可覆写/伪造 → 增量静默跳过、覆盖用户同名文件）。
		ManifestFS:  tgt.manifest,
		ManifestRel: ManifestKey,
	})
	if err != nil {
		// 日志器未注入（SetDeps 的 logger=nil = 未装配）时不得 panic——错误路径本身要能回 500。
		if s.logger != nil {
			s.logger.Error("备份执行失败", "target", req.Target, "error", err)
		}
		sendJSON(w, Resp{Success: false, Message: "备份执行失败"}, http.StatusInternalServerError)
		return
	}

	// 审计（部分失败/截断 → error 结果，与 verify 同款语义）。
	s.RecordAudit(r.Context(), req.Target, rep)
	sendJSON(w, ReportToAPI(rep), http.StatusOK)
}

// ParseBackupRequest 解析备份请求体（MaxBytesReader 上限 + drain 哈希校验 + target 非空）。
// 失败已写响应，返回 false。
func ParseBackupRequest(w http.ResponseWriter, r *http.Request) (*BackupRequest, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1 MiB
	var req BackupRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields() // 未知字段不得静默忽略（拼写错误会悄悄改变备份行为）
	if err := dec.Decode(&req); err != nil {
		sendJSON(w, Resp{Success: false, Message: "无法解析请求体"}, http.StatusBadRequest)
		return nil, false
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		sendJSON(w, Resp{Success: false, Message: "请求体含多余内容"}, http.StatusBadRequest)
		return nil, false
	}
	// I-3：读完全部 body 触发 bodyValidator EOF 哈希校验（Decode 不读到 EOF）。
	if err := httpx.DrainAndVerifyBody(r); err != nil {
		sendJSON(w, Resp{Success: false, Message: msgBadRequest}, http.StatusBadRequest)
		return nil, false
	}
	if strings.TrimSpace(req.Target) == "" {
		sendJSON(w, Resp{Success: false, Message: "target 卷名不能为空"}, http.StatusBadRequest)
		return nil, false
	}
	for _, pat := range req.Exclude {
		if strings.TrimSpace(pat) == "" {
			continue
		}
		if _, err := path.Match(pat, ""); err != nil {
			sendJSON(w, Resp{Success: false, Message: "exclude 模式非法: " + pat}, http.StatusBadRequest)
			return nil, false
		}
	}
	return &req, true
}

// backupSourceRoot 解析备份源卷：显式 Source 或默认卷；ACL 收口（AD-6：无权卷不泄不写），
// 并返回源卷租户（供经 Root 构造源视图）与 user 桶绝对路径（自备份判据用）。
// 失败已写响应，返回 false。
func (s *Service) SourceRoot(w http.ResponseWriter, owner string, req *BackupRequest) (*storage.Tenant, string, bool) {
	if s == nil {
		return nil, "", false
	}
	// 源卷：显式 Source 或默认卷；ACL 收口（AD-6：无权卷不泄不写）。
	srcVol := req.Source
	if srcVol == "" && s.volSet != nil {
		srcVol = s.volSet.Default().Name
	}
	if srcVol == "" || !s.allowed(owner, srcVol) {
		sendJSON(w, Resp{Success: false, Message: msgVolumeNotAllowed}, http.StatusForbidden)
		return nil, "", false
	}
	srcTnt := s.tenant(srcVol, owner)
	if srcTnt == nil || srcTnt.Root() == nil {
		sendJSON(w, Resp{Success: false, Message: "源卷根不可用"}, http.StatusBadRequest)
		return nil, "", false
	}
	srcAbs, ok := srcTnt.Root().Abs(srcTnt.UserRoot())
	if !ok {
		sendJSON(w, Resp{Success: false, Message: "源卷根不可用"}, http.StatusBadRequest)
		return nil, "", false
	}
	return srcTnt, srcAbs, true
}

// backupSelfTarget 报告备份目标是否与源为**同一实体**（自备份）。
// 判据：目标为本地卷（外部卷恒异体）且其租户根 == 源的租户根（= 源 user 桶根的父目录）。
// 自备份无意义且危险：manifest/数据回灌源命名空间、目标产物被再次枚举。
func (s *Service) SelfTarget(owner, target, srcUserRootAbs string) bool {
	if s == nil {
		return false
	}
	if s.volSet == nil || s.volSet.ExternalFor(owner, target) != nil {
		return false
	}
	tnt := s.tenant(target, owner)
	if tnt == nil || tnt.Root() == nil {
		return false
	}
	rootAbs, ok := tnt.Root().Abs("")
	if !ok {
		return false
	}
	src := filepath.Clean(filepath.FromSlash(srcUserRootAbs))
	dst := filepath.Clean(filepath.FromSlash(rootAbs))
	return dst == filepath.Dir(src)
}

// ErrTargetUnreachable 标记「备份目标卷远端不可达/拨号失败」。
//
// 为什么用哨兵（2026-12-03）：此前 `sendBackupFSError` 靠
// `strings.Contains(err.Error(), "不可达") || strings.Contains(err.Error(), "拨号")` 判定 502 ——
// 文案一改（本地化/润色）就静默退化成 400。判据与文案必须解耦。
var ErrTargetUnreachable = errors.New("backup target unreachable")

// sendBackupFSError 写备份目标卷装配错误（远端不可达/拨号失败 → 502，显式报错不静默）。
func (s *Service) SendFSError(w http.ResponseWriter, err error) {
	status := http.StatusBadRequest
	// 判据：本包哨兵 / 底层网络错误链（不再按文案）。
	if errors.Is(err, ErrTargetUnreachable) || files.IsBackendUnreachable(err) {
		status = http.StatusBadGateway
	}
	sendJSON(w, Resp{Success: false, Message: err.Error()}, status)
}

// recordBackupAudit 记录备份审计（部分失败/截断 → 失败结果，与 verify 同款语义）。
func (s *Service) RecordAudit(ctx context.Context, target string, rep *backupengine.Report) {
	detail := fmt.Sprintf("target=%s files=%d bytes=%d skipped=%d failed=%d truncated=%t",
		target, rep.Files, rep.Bytes, rep.Skipped, rep.Failed, rep.Truncated)
	result := AuditResultSuccess
	if rep.Failed > 0 || rep.Truncated {
		result = AuditResultError
	}
	s.audit(ctx, Record{
		Action: "backup", ObjectType: "volume", Object: target,
		Result: result, Detail: detail,
	})
}

// ManifestBucket 是备份 manifest 的**功能桶名**（与 pkg/storage 的 featureBuckets
// "backup" 对齐）：本地卷落在 `<租户根>/backup/`，外部卷落在 `<owner>/backup/`。
// 用户 API 只寻址 user 桶 ⇒ 用户看不到/改不了 manifest（可信备份正确性的前提）。
const ManifestBucket = "backup"

// ManifestKey 是 manifest 在功能桶内的键。
const ManifestKey = "manifest.json"

// Target 是备份目标的装配结果：数据写面 + manifest 写面（两个命名空间）。
type Target struct {
	data     syncpkg.FS // 数据写面（已包配额记账）
	manifest syncpkg.FS // manifest 功能桶写面（独立命名空间；不包配额——manifest 体量有界）
}

// Data / Manifest 是 Target 的只读访问器（跨包测试与调用方取两面；字段保持私有以防误改）。
func (t Target) Data() syncpkg.FS     { return t.data }
func (t Target) Manifest() syncpkg.FS { return t.manifest }

// backupTargetFS 装配备份目标：
//   - 外部卷（federated/baidupcs 等）：registry.ExternalBackend.FS()（写面随后端装配，
//     federated WithWriter(remote.Client.FS(ref)) 已由后端构造注入）；装配失败
//     （远端不可达）显式报错，绝不静默回落。
//   - 本地卷：owner user 桶 LocalFS。
//
// 返回的 data 已包 quota 记账（backupQuotaFS）：owner user 桶 Scope + 目标卷容量池
// 逐文件写前预留（外部卷无 owner 桶，仅卷池；两者均未装配 = 不记账）。
func (s *Service) TargetFS(ctx context.Context, owner, target string) (Target, error) {
	if s == nil {
		return Target{}, fmt.Errorf("卷功能未装配")
	}
	if s.volSet == nil {
		return Target{}, fmt.Errorf("卷功能未装配")
	}
	fs, mfs, err := s.TargetFSBase(ctx, owner, target)
	if err != nil {
		return Target{}, err
	}
	// 配额记账：备份占用目标卷配额（owner user 桶 + 目标卷容量池）。
	// **外部卷不再叠加卷池**：卷池由 FS 层 capacity.CapacityFS 权威记账（backupQuotaFS
	// 与共享 Pool 双预留会使 committed += 2×size，Delete 只释放 1× → 池单调膨胀至该卷
	// 全部写被误拒；P2 对抗评审）。本地卷目标无 CapacityFS，保留 pool 记账。
	scope := s.scopeFor(owner, "user")
	pool := s.volSet.PoolFor(owner, target)
	var sm *capacity.StorageManager
	if s.volSet.ExternalFor(owner, target) != nil {
		pool = nil
	} else {
		// M9b（强一致）：本地卷目标的**持久容量账本**（capacity.StorageManager——/stats 与
		// ScanAndRecalculate 的权威账本）必须随写同步记账。原先只有 Scope/卷池两条内存账，
		// 无 vol_capacity 的本地卷靠周期扫描对账 ⇒ 扫描前统计低估（与云端归档/云下载的
		// storageMgr 结算语义对齐）。
		sm = s.storageMgr
	}
	if scope != nil || pool != nil || sm != nil {
		// 记账口径：**本地卷目标**按该卷的物理口径折算（加密卷 = 密文长度；明文卷 = 恒等）；
		// 外部卷无本地密文语义（远端 Stat 即真值）⇒ 恒等。必须与上传路径同源（`files.RootPhysSizer`）。
		var phys func(int64) int64
		if s.volSet.ExternalFor(owner, target) == nil {
			if tnt := s.tenant(target, owner); tnt != nil {
				phys = files.RootPhysSizer(tnt.Root())
			}
		}
		fs = NewQuotaFS(fs, scope, pool, sm, capacity.CategoryChunked, s.logger, s.quotaWaitTimeout, phys)
	}
	return Target{data: fs, manifest: mfs}, nil
}

// backupTargetFSBase 装配备份目标的裸 FS：数据写面（未包配额）与 manifest 功能桶写面。
//   - 外部卷（federated/baidupcs 等）：registry.ExternalBackend.FS()（写面随后端装配，
//     federated WithWriter(remote.Client.FS(ref)) 已由后端构造注入）；装配失败
//     （远端不可达）显式报错，绝不静默回落。
//   - 本地卷：owner user 桶 LocalFS。
func (s *Service) TargetFSBase(ctx context.Context, owner, target string) (syncpkg.FS, syncpkg.FS, error) {
	if s == nil {
		return nil, nil, fmt.Errorf("卷功能未装配")
	}
	if be := s.volSet.ExternalFor(owner, target); be != nil {
		if probe, ok := be.(registry.HealthProbe); ok {
			if perr := probe.Ping(ctx); perr != nil && !errors.Is(perr, syncpkg.ErrUnsupported) {
				return nil, nil, fmt.Errorf("%w: 备份目标卷 %q 探测失败: %w", ErrTargetUnreachable, target, perr)
			}
		}
		raw := be.FS()
		if raw == nil {
			return nil, nil, fmt.Errorf("%w: 备份目标卷 %q 无文件系统视图（装配错误）", ErrTargetUnreachable, target)
		}
		// P1-9 修复：备份写外部卷也须 Wrap（meta 恒生成，与上传/转存一致）；
		// P1-4 修复：Guard 现透传 StagingQuotaExempt/Capable，s3 豁免/baidupcs 自管可命中。
		// FS-CORE-3 修复：经 prefixFS 把源相对路径映射到外部卷桶键空间 `<owner>/user/...`
		// （否则 Guard 误判 meta 目录、sidecar 落用户可见目录、跨 owner 同名互覆）。
		fs := syncpkg.FS(trusted.Guard(trusted.Wrap(raw, s.wrapOpts())))
		fs = syncpkg.NewPrefixFS(fs, storage.NormalizeOwner(owner)+"/user/")
		// manifest 写面：同后端键空间的功能桶 `<owner>/backup/`（不 Wrap：manifest 不需 sidecar），
		// 仍经 Guard（防意外触碰 meta 桶；标签桶非 meta，正常放行）。
		mfs := syncpkg.FS(trusted.Guard(raw))
		mfs = syncpkg.NewPrefixFS(mfs, storage.NormalizeOwner(owner)+"/"+ManifestBucket+"/")
		// 本地 staging 配额强制接线（用户裁定 2026-10-10：外部卷统一过独立 staging
		// 配额——备份写本地暂存防打满；s3 流式显式 Exempt，baidupcs 自管 StagingQuotaCapable）。
		return s.stagingFor(owner, fs), mfs, nil
	}
	tnt := s.tenant(target, owner)
	if tnt == nil || tnt.Root() == nil {
		return nil, nil, fmt.Errorf("备份目标卷 %q 不可用", target)
	}
	// 本地卷目标：root 在 tenant 根（`<storage_root>/<owner>`），键空间 = `user/<rel>`。
	// 经 Guard(Wrap)（TV-BACKUP-LOCAL-BYPASS 修复：本地目标同样建 sidecar，与上传/转存
	// 一致）；prefixFS 把源相对路径 rel 映射到 `user/rel`，Wrap 写 sidecar 到 `meta/rel.meta`。
	if _, ok := tnt.Root().Abs(""); !ok {
		return nil, nil, fmt.Errorf("备份目标卷 %q 根不可用", target)
	}
	// **经 Root 适配器**（评审第 2 轮 P1）：裸 LocalFS 会在加密目标卷上写明文、并绕过封印。
	fs := trusted.Guard(trusted.Wrap(NewRootFS(tnt.Root()), s.wrapOpts()))
	// manifest 写面：租户根的 `backup/` 功能桶（与 user/meta 并列，用户 API 不可寻址）；
	// 同经 Root（manifest 含文件名，加密卷上不应明文落盘）。
	mfs := syncpkg.NewPrefixFS(NewRootFS(tnt.Root()), ManifestBucket+"/")
	// 封装卷封印由底座统一收口：写经 Root（本地卷封印在装配层注入；外部卷封印在装配处套
	// SealFS）⇒ 命中封印象限的写恒拒 ErrSealed（阶段 2 迁移删除了过渡层在此叠加的装饰器）。
	return syncpkg.NewPrefixFS(fs, "user/"), mfs, nil
}

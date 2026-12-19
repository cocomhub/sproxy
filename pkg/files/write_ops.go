// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// 写面的域操作 API（`*_ops.go` 族）：上传（`WriteFile`）、目录（`MakeDir` / `RemoveDir`）、
// 重命名（`RenameFile`）、删除（`DeleteFile`）、统一写内核（`WriteTarget`）。
//
// 文件分工（2026-12 按文件内既有分节标记拆分，**纯行区间搬移、零代码改动**）：
//
//	write_ops.go        上传族：WriteFile 及其 settle / dedup 辅助
//	mkdir_ops.go        目录族：MakeDir / RemoveDir
//	rename_ops.go       重命名族：RenameFile（含跨卷/配额转移）
//	delete_ops.go       删除族：DeleteFile 及外部卷/隔离/软删分支
//	write_target_ops.go 统一写内核：WriteTarget 及其 settle
//
// 与 `write.go` / `dirs.go` / `rename.go` / `delete.go` 的分工（同 read_ops.go）：本族承载
// 领域逻辑（路径校验 → 并发互斥 → 重复/版本 → 卷路由与双账本 → 原子写与哈希 → 结算；
// 以及重命名/删除的跨卷定位、checksum 门禁、配额与台账释放），四个 HTTP 文件只做
// 「解析请求/头 → 调域方法 → 写状态码与响应体」。
//
// 为什么必须抽出：远程写（Y 二期）与任何新表面都要复用**同一份**写语义——checksum 门禁、
// mtime、原子改名、版本保存、配额双账本、文件级锁、卷路由、审计。若各写一份，这些不变量必然分叉。
package files

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/cocomhub/sproxy/pkg/files/meta"
	"github.com/cocomhub/sproxy/pkg/pathguard"
	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume/metastore"
)

// WriteFileInput 是上传（写文件）的领域入参。**不含任何 HTTP 类型**：`Mtime` 由调用方从
// `X-File-MTime` 头解析后传入（0 = 不设置）。
type WriteFileInput struct {
	// Owner 是操作主体（空 → anonymous，本方法内归一）。
	Owner string
	// RemotePath 是用户可见相对路径（含子目录）。
	RemotePath string
	// ExplicitVol 是 `?volume=` 显式卷（空 = 按 ACL/placement 自动路由）。
	ExplicitVol string
	// ExpectedChecksum 是客户端声明的 SHA-256（**必填**；不符即 400 并删除已写内容）。
	ExpectedChecksum string
	// ClientSize 是客户端声明的大小（用于成功文案与路由预检）。
	ClientSize int64
	// Mtime 是写入后要设置的文件修改时间（UnixNano；0 = 不设置）。
	Mtime int64
	// MetaExtra 是随上传一并写入 .meta sidecar 的自定义元数据（A/B/C 档字段，
	// 见 pkg/files/meta 的 Extra 白名单；nil = 不写，零回归）。本地卷、外部卷
	// （trusted.Wrap sidecar）与 secretdata（卷内加密 meta）统一生效。
	MetaExtra map[string]any
}

// WriteFileResult 是上传的领域结果。
type WriteFileResult struct {
	// VolumeName 是落盘卷名（空 = 无卷语义；调用方按需回 `X-Volume` 头）。
	VolumeName string
	// Checksum 是服务端计算的 SHA-256（幂等命中时为客户端声明的值）。
	Checksum string
	// Size 是落盘字节数（幂等命中时为已存在文件的大小）。
	Size int64
	// Idempotent 表示「同名同 checksum 已存在、未写盘」（历史语义：200 成功）。
	Idempotent bool
	// Outcome 是**机器可判定**的成功语义（历史缺口：三种成功只靠中文文案区分，调用方
	// 只能解析文案——正是本项目禁止的「判定绑文案」；且「覆盖」与「新建」文案完全相同，
	// 解析也区分不出来）。取值见 UploadOutcome* 常量；空 = 未标注（调用方不得当 created）。
	Outcome string
	// Message 是面向客户端的成功文案。
	//
	// **刻意由域侧给出**：两条成功路径的历史文案不同（幂等为「文件已上传成功，size: N」，
	// 正常为「文件上传成功，size: N」），把它们留在域侧可避免调用方各自拼文案而分叉。
	Message string
}

// 上传成功语义（机器可判定，禁止让调用方解析中文文案）。
const (
	// UploadOutcomeCreated 表示新条目（此前该路径不存在）。
	UploadOutcomeCreated = "created"
	// UploadOutcomeReplaced 表示覆盖既有条目（versioning 开启，旧内容已存版本）。
	UploadOutcomeReplaced = "replaced"
	// UploadOutcomeUnchanged 表示幂等命中：已存在且 checksum 相同，**未写盘**。
	UploadOutcomeUnchanged = "unchanged"
)

// WriteFile 把 src 写入目标卷租户根内的 `input.RemotePath`（原子写 + 流式哈希）。
//
// 执行顺序（与既有实现逐字一致，勿重排——顺序本身是不变量）：
//
//  1. 路径校验（pathguard + UserRel）→ 400
//  2. 文件级互斥（同 owner 同 rel 并发写拒绝）→ 409
//  3. 写前 home 定位 + 重复检测/版本保存（幂等 200 / 冲突 409 / 版本化覆盖）
//  4. 卷路由 + 双账本预留（ACL/placement/容量）→ 403/409/507/500
//  5. 建中间目录 → 原子写入 → 校验和比对（不符即删并 400）→ 双账本结算
//  6. checksum 台账写入 + mtime 落地
//
// 失败一律以 `*HTTPError` 表达（含可选 `Checksum`：上传冲突时附带服务端实际 checksum，
// 方便客户端决策——历史契约的一部分），调用方据此写响应。
func (s *Service) WriteFile(ctx context.Context, input WriteFileInput, src io.Reader) (WriteFileResult, error) {
	owner := normalizeOwner(input.Owner)
	logger := s.rt.logger()
	// 上游（HTTP 上传处理器）已创建 trace 时沿用；WriteFile/WriteTarget 直接调用时兜底创建。
	ctx, trace := syncpkg.EnsureUploadTrace(ctx, "simple")
	trace.SetBytes(input.ClientSize)
	routeStart := time.Now()

	remotePath, rel, err := s.resolveWritePath(owner, input.RemotePath)
	if err != nil {
		return WriteFileResult{}, err
	}
	logger.DebugContext(ctx, "上传路径", "remote_path", remotePath)

	// 服务端写入阶段进度（二期 T4）：**单次上传主路径**（POST /upload → 本函数 →
	// writeFileSettle → writeTargetSettle）不经过 `WriteTarget`，故此处必须自行注入回调，
	// 否则卷层（加密/远端）的 `ReportUploadProgress` 全为 no-op ⇒ 上层按 filename 轮询
	// `/upload/status` 永远看不到阶段进度。键口径与 `WriteTarget` **完全相同**（`rel`）。
	// inject-if-absent：上层已装配更细回调时**不覆盖**（不会双重注入）；未装配时一切上报 no-op
	// （零回归）。
	ctx = s.withUploadProgress(ctx, rel)

	// 并发上传防护：防止同一 owner 同 rel 被多个上传请求同时写入导致 OOM。
	// 键空间与 delete / move / 分块 complete 共用（FileLocks 实现负责归一 owner 与分隔符）。
	releaseUpload, acquired := s.rt.fileLocks().TryMark(owner, rel, uploadingLockUpload)
	if !acquired {
		logger.WarnContext(ctx, "文件正在上传中，拒绝并发上传", "file_name", remotePath)
		return WriteFileResult{}, &HTTPError{Status: http.StatusConflict, Message: "文件正在上传中"}
	}
	defer releaseUpload()

	out := WriteFileResult{}

	// 重复检测与版本管理（自动路由）：先做「写前视图定位」确认 rel 的真实 home 卷（F1-A/B），
	// **只在 home 命中时**对其根做幂等/冲突/版本检查——幂等同 checksum 重传在容量/配额检查前
	// 直接 200（不因卷满误拒）；命中 → 覆盖写必须 stay-home 到 home 卷（容量路由只用于新文件，
	// 否则同 rel 跨卷双份 + owner 双计）。显式 volume 不做此检查：其语义是新文件定位，同名已
	// 存在（含同 checksum）一律由 routeUpload 唯一性 409。
	//
	// F-1（AD-6 写侧闭合）：home 以 owner 卷视图为界（LocateOwnerFile 只搜 AllowedVolumes）。
	// locate miss（rel 不在 owner 视图任何卷，含「默认卷被 ACL 排除但仍留 owner 遗留」）→
	// 该 rel 不属于 owner 逻辑树，**跳过 dup-check 视为新文件**交容量路由——不得对无权卷的
	// 遗留做版本化覆盖写（泄漏到无权卷 version/）或假 409/假幂等（误伤新写入）。
	// 写前 home 定位 + 重复检测/版本管理（自动路由）。详细语义见 resolveWriteHome。
	forceHomeVol, handled, dupRes, dupErr := s.resolveWriteHomeHandled(ctx, owner, rel, remotePath, input, logger)
	if handled {
		return dupRes, dupErr
	}
	// dupRes.Outcome=="replaced" 表示 home 卷命中且将覆盖既有条目（versioning 开启）：
	// 该事实只在此处可得（后续各写路径都只看到「写成功」），故由本函数补齐到最终结果。
	overwrote := dupRes.Outcome == UploadOutcomeReplaced

	// 卷路由 + 双账本预留（T4/T5）：RouteUpload 按 ACL/placement 选目标卷，在 owner 全局
	// Scope + 卷容量池双 TryReserve；显式 volume= 时做 ACL 校验与唯一性查重（403/409）；
	// forceHomeVol 非空时强制该 home 卷单候选（容量不足 507 不换卷）。
	route, routeErr := s.routeWriteUpload(ctx, logger, owner, rel, input, forceHomeVol, remotePath)
	if routeErr != nil {
		return WriteFileResult{}, routeErr
	}
	trace.RecordPhase(syncpkg.PhaseRoute, routeStart, time.Now(), 0)
	out.VolumeName = route.VolumeName
	// **外部卷写入（2026-10-05 用户裁定：普通上传进外部卷）**：route.Sink 非 nil =
	// 目标卷是外部后端（baidupcs/secretdata）。外部卷无本地 inode 语义——跳过原子写
	// （临时+rename）、硬链接去重、版本管理（这些依赖 *storage.Root）；直接
	// MakeDir + WriteFile 整流 + 校验和比对 + 双账本结算（简单路径，无去重/版本/台账）。
	if route.Sink != nil {
		writeStart := time.Now()
		res, werr := s.writeExternalSettle(ctx, logger, externalWriteArgs{
			owner: owner, rel: rel, input: input, route: route, src: src, remotePath: remotePath,
		})
		trace.RecordPhase(syncpkg.PhaseWrite, writeStart, time.Now(), input.ClientSize)
		if werr != nil {
			return WriteFileResult{}, werr
		}
		res.VolumeName = route.VolumeName
		s.attachProgressPhases(trace, rel)
		// 审计：外部/远端 sink 直写路径上传成功（上传记录含阶段耗时与 MD5 统计）。
		s.rt.recordFileAudit(WithAuditVolume(ctx, route.VolumeName), "upload", remotePath, auditResultSuccess, "volume="+route.VolumeName+" sink=true")
		return normalizeUploadOutcome(res, overwrote), nil
	}
	root := route.Tenant.Root()

	if mkdirErr := root.MkdirAll(filepath.Dir(rel), 0755); mkdirErr != nil {
		route.Release()
		logger.ErrorContext(ctx, errMsgCreateDirFailed, "error", mkdirErr.Error())
		return WriteFileResult{}, dirCreateHTTPError(mkdirErr)
	}

	// 覆盖写场景先统计旧文件大小 prev（双 Adjust 差分用）。
	measuredPrev := int64(0)
	if stat, statErr := root.Stat(rel); statErr == nil {
		measuredPrev = stat.Size()
	}
	prev := s.prevCharge(route, owner, remotePath, measuredPrev)

	// 内容寻址去重（roadmap P1，dedup.enabled）：
	//   - 覆盖写（prev>0）：先从台账摘除本 rel 的旧内容引用（旧 checksum 可能另有引用；
	//     归零时旧 inode 由后续写盘原子替换自然释放——旧物理文件被 rename 覆盖）。
	//     但硬链接引用下「rename 覆盖」会断开链接关系：本 rel 是链接时需先摘除再真删旧
	//     inode（否则 rename 覆盖的是 inode 自身，另一引用仍指向旧内容 → 链接断裂）。
	//   - 新文件（prev==0）：查同卷已有同 checksum → 硬链接零拷贝 + 台账追加引用；
	//     配额只计首份物理占用。命中时回滚本次预留并直接结算。
	//
	// 安全边界：台账 per-tenant（owner 隔离）；只同卷硬链（跨卷不合并）。
	f := &fileOp{ctx: ctx, root: root, owner: owner, remotePath: remotePath, logger: logger}
	dedupStart := time.Now()
	if res, handled, dedupErr := s.tryDedupUploadHandled(f, rel, prev, input, route); handled {
		trace.RecordPhase(syncpkg.PhaseWrite, dedupStart, time.Now(), input.ClientSize)
		// 审计：去重命中（零拷贝硬链）也属成功上传，必须可追溯（与主路径同 action）。
		s.rt.recordFileAudit(WithAuditVolume(ctx, route.VolumeName), "upload", remotePath, auditResultSuccess, "volume="+route.VolumeName+" dedup=true")
		if dedupErr != nil {
			return res, dedupErr
		}
		return normalizeUploadOutcome(res, overwrote), nil
	}

	// 原子写入 + 流式哈希（目标卷 root）+ SHA-256 比对 + 双账本结算 + 成功副作用。
	writeStart := time.Now()
	res, err := s.writeFileSettle(f, rel, prev, input, route, src)
	trace.RecordPhase(syncpkg.PhaseWrite, writeStart, time.Now(), input.ClientSize)
	if err != nil {
		return WriteFileResult{}, err
	}
	res.VolumeName = route.VolumeName
	s.attachProgressPhases(trace, rel)
	// 审计（域层 ⇒ 覆盖 HTTP/DAV/S3/CLI）：新文件上传成功（含物理占用与卷归属）。
	s.rt.recordFileAudit(WithAuditVolume(ctx, route.VolumeName), "upload", remotePath, auditResultSuccess, "volume="+route.VolumeName)
	return normalizeUploadOutcome(res, overwrote), nil
}

// fileOp 是单文件写/删操作（upload dedup / delete）的共享上下文（S107：收敛 write_ops
// 系列多参数函数）。只承载单文件操作全程不变的 ctx/root/owner/remotePath/logger，
// 各函数差异化参数（rel/input/route/prev/homeVol/quarRef/info 等）仍走方法签名。
type fileOp struct {
	//nolint:containedctx // S8242 已评估：单文件操作作用域共享 ctx（S107 收敛后），非请求侧驻留——与下行 NOSONAR 同源双抑制
	ctx        context.Context // NOSONAR: S8242 — 单文件写/删操作全程不变的共享 ctx（S107 收敛），非请求侧驻留
	root       *storage.Root
	owner      string
	remotePath string
	logger     *slog.Logger
}

// externalWriteArgs 是外部卷写入参数组（S107 收敛：writeExternalSettle 8 参数 → 3）。
type externalWriteArgs struct {
	owner      string
	rel        string
	input      WriteFileInput
	route      UploadRoute
	src        io.Reader
	remotePath string
}

// feedChecksumRewindable 构造交给 sink 的写源，同时把**完整明文**喂给 hasher 算 SHA-256：
//   - 可 seek 源（io.Seeker）：独立一遍读满喂 hasher（O(1) 内存），Seek(0) 后返回**原**
//     （可 seek）源——sink 若为 secretdata 等流式卷可逐块 ReadAt 多遍随机读。tee 只捕获经
//     Read 的字节，多遍 ReadAt 下 hasher 收不到内容（#763 回归）。
//   - 不可 seek 源：退回 io.TeeReader（单遍，sink 必读全文）。
//
// 供 writeExternalSettle（HTTP 上传外部卷）与 writeTargetExternalSettle（S3/DAV 等统一
// 写内核外部卷）共用，避免两处再漂移。
func feedChecksumRewindable(src io.Reader, hasher io.Writer) (io.Reader, error) {
	if sec, ok := src.(io.Seeker); ok {
		if _, err := io.CopyBuffer(hasher, src, make([]byte, 128<<10)); err != nil {
			return nil, err
		}
		if _, err := sec.Seek(0, io.SeekStart); err != nil {
			return nil, err
		}
		return src, nil
	}
	return io.TeeReader(src, hasher), nil
}

// writeExternalSettle 外部卷整流写入（2026-10-05 用户裁定：普通上传进外部卷）：
// MakeDir + WriteFile + 流式哈希 + SHA-256 比对（不符删回 400）+ 双账本结算。
// 无原子写/去重/版本/台账——外部卷是远程后端，这些本地 inode 语义天然不适用。
// writeExternalMetaSidecar 在外部卷写入成功后写同卷侧车 meta。
//
// 为什么必须写（用户裁定 2026-12）：外部卷的文件必须自带元数据，否则「文件在远端、
// meta/tags 只在服务器本地」⇒ 本地数据丢失/迁移后元数据即失效。
//
// **原子性（用户强制要求）**：绝不直接覆盖目标路径——统一经 `pkg/volume/metastore`
// （写 `<base>.<nano>.tmp` → 校验 → `Rename` 覆盖；失败清理临时名）。与本地卷
// `atomicWriteMeta` 同语义：**中断绝不破坏既有 meta**。
//
// **校验后替换（用户强制要求）**：提交前先 `meta.Validate` + `Unmarshal` 自检落盘字节，
// 只有确认是**合法 meta** 才 Rename；否则清理临时文件、保留旧 meta 不动。
//
// sink 不暴露 FS（无 Rename 能力）⇒ **跳过并 Warn**，绝不退化为非原子直写。
func (s *Service) writeExternalMetaSidecar(ctx context.Context, logger *slog.Logger, sink UploadSink,
	rel, checksum string, size, mtime int64) {
	if sink == nil || checksum == "" {
		return
	}
	fsSink, ok := AssertUploadSinkFS(sink)
	if !ok || fsSink.MetaFS() == nil {
		logger.WarnContext(ctx, "外部卷 sink 未暴露 FS（无原子 Rename），跳过 meta 写入", "file_name", rel)
		return
	}
	// **自带原生 meta 的卷跳过额外 `.meta`**（2026-12 用户裁定：单一能力协商点）。
	// secretdata / trusted 的标签与元信息由卷自身承载，写额外 `.meta` 必然失败
	// （trusted meta 桶隔离 ⇒ 实测刷 `外部卷 meta 原子写入失败` WARN），且产生无人读取的垃圾。
	if hasNativeMeta(fsSink.MetaFS()) {
		return
	}
	fm := meta.NewSingleChunk(size, strings.ToLower(checksum), formatMetaTime(mtime), "", nil)
	if verr := meta.Validate(fm); verr != nil {
		logger.WarnContext(ctx, "外部卷 meta 校验失败（跳过，不写非法数据）", "file_name", rel, "error", verr.Error())
		return
	}
	data, merr := meta.Marshal(fm)
	if merr != nil {
		logger.WarnContext(ctx, "外部卷 meta 序列化失败（跳过）", "file_name", rel, "error", merr.Error())
		return
	}
	if _, uerr := meta.Unmarshal(data); uerr != nil {
		logger.WarnContext(ctx, "外部卷 meta 字节自检失败（跳过）", "file_name", rel, "error", uerr.Error())
		return
	}
	// 用 **raw 模式** + `meta.MetaPath`：路径派生权威只有一处（`user/` 桶 → `meta/` 桶），
	// 与本地卷 sidecar 完全同一落点；`NewFSStore(prefix)` 会拼成 `meta/user/...` 而非
	// `meta/...`（实测踩到）。
	mrel := meta.MetaPath(rel)
	store := metastore.NewFSStoreRaw(fsSink.MetaFS())
	if werr := store.Write(ctx, mrel, data); werr != nil {
		logger.WarnContext(ctx, "外部卷 meta 原子写入失败（已清理临时文件，旧 meta 保持不变）",
			"meta", mrel, "error", werr.Error())
	}
}

// formatMetaTime 把 UnixNano 转成 meta 的时间字符串（RFC3339Nano UTC；<=0 = 未知 → 空）。
func formatMetaTime(nano int64) string {
	if nano <= 0 {
		return ""
	}
	return time.Unix(0, nano).UTC().Format(time.RFC3339Nano)
}

func (s *Service) writeExternalSettle(ctx context.Context, logger *slog.Logger, a externalWriteArgs) (WriteFileResult, error) {
	// 外部卷/secretdata 写面与本地卷对齐：随上传 meta_extra 经 ctx 透传，由卷装饰器
	// （trusted.Wrap / secretdata）合并进 FileMeta.Extra。普通 multipart 上传走本函数
	// （不是 writeTargetExternalSettle），两处都必须透传，否则外部卷静默丢失 meta_extra。
	ctx = syncpkg.WithUploadMetaExtra(ctx, a.input.MetaExtra)
	// 覆盖写场景先统计旧文件大小 prev（双 Adjust 差分用）。
	measuredPrev := int64(0)
	if sz, ok, serr := a.route.Sink.Stat(ctx, a.rel); serr == nil && ok {
		measuredPrev = sz
	}
	// 旧值必须与结算同源（见 prevCharge 注释）：卷自报足迹优先，否则测量值。
	prev := s.prevCharge(a.route, a.input.Owner, a.remotePath, measuredPrev)
	if derr := a.route.Sink.MakeDir(ctx, path.Dir(a.rel)); derr != nil {
		a.route.Release()
		logger.ErrorContext(ctx, errMsgCreateDirFailed, "error", derr.Error(), "file_name", a.remotePath)
		return WriteFileResult{}, dirCreateHTTPError(derr)
	}
	// checksum 计算与底层写入解耦（修复 #763 回归）：外部卷无原子写，需写后比对 SHA-256。
	// 可 seek 源会被独立一遍读满算 checksum，再原（可 seek）源交给 sink（见 feedChecksumRewindable）。
	// **三摘要一次流过**：sha256（本仓权威）+ md5（baidupcs ETag 判据）+ 逐 4 MiB 块 md5
	// （大对象 block_list 对账）。只算 sha256 时写后校验在 baidupcs 上只能比大小。
	dg := syncpkg.NewWriteDigest()
	passSrc, ferr := feedChecksumRewindable(a.src, dg.Writer())
	if ferr != nil {
		a.route.Release()
		return WriteFileResult{}, &HTTPError{Status: http.StatusInternalServerError, Message: errMsgSaveFailed}
	}
	limitedSrc := limitReader(s.rt.bandwidthLimiter(), a.owner, passSrc)
	start := time.Now()
	if werr := a.route.Sink.WriteFile(ctx, a.rel, limitedSrc, a.input.ClientSize, a.input.Mtime); werr != nil {
		a.route.Release()
		// 统一错误映射（writeTargetError 是**唯一收口**）：能力边界 → 400（如 secretdata 不支持
		// 0 字节）、后端不可达 → 502、目标不可写 → 500+原因、封印 → 409。此前只映射了 unsupported
		// ⇒ 后端不可达（网盘/WebDAV 连不上）仍是 500「保存文件失败」，用户与运维无从判断。
		return WriteFileResult{}, writeTargetError(logger, ctx, a.remotePath, false, werr)
	}
	shaHex, md5Hex, blockMD5s, _ := dg.Result()
	serverChecksum := shaHex
	if serverChecksum != a.input.ExpectedChecksum {
		_ = a.route.Sink.Remove(ctx, a.rel)
		a.route.Release()
		logger.WarnContext(ctx, "外部卷文件 SHA-256 校验失败", "server", serverChecksum, "client", a.input.ExpectedChecksum, "file_name", a.remotePath)
		return WriteFileResult{}, &HTTPError{Status: http.StatusBadRequest, Message: errMsgChecksumMismatch}
	}
	// **写后校验目标内容**（2026-12-03，与 writeTargetExternalSettle 同一收口）：
	// 上面只比的是**源流哈希**，不证明**存下来的字节**对。有低成本能力（baidupcs
	// md5/block_list、可信卷 sidecar）时校验目标；不符 ⇒ 删目标 + 失败。
	// 「无法低成本校验」（无能力/超 32 MiB）不算失败。
	if verr := s.verifyWrittenTargetBySink(ctx, a.route.Sink, a.rel,
		writeDigest{SHA256: serverChecksum, MD5: md5Hex, BlockMD5s: blockMD5s, Size: a.input.ClientSize}, logger); verr != nil {
		_ = a.route.Sink.Remove(ctx, a.rel)
		a.route.Release()
		logger.ErrorContext(ctx, "外部卷写后校验失败（已删除目标）", "rel", a.rel, "error", verr.Error())
		return WriteFileResult{}, &HTTPError{Status: http.StatusInternalServerError, Message: errMsgSaveFailed}
	}
	// 双账本结算：覆盖写 Adjust(prev, written) + Release；新文件 Commit(written)。
	// 口径：**实测物理足迹**优先（卷自报；secretdata 含 parity/meta pad）⇒ 与释放侧同口径。
	a.route.Commit(prev, s.settleSize(a.route, a.input.Owner, a.remotePath, a.input.ClientSize))
	// **不在此记全局上传计量**：本函数只从 HTTP `POST /upload`（`WriteFile` 外部卷分支）到达，
	// 该请求的**唯一**计量落点是处理器成功尾部（write.go 的 RecordUpload/RecordUploadForOwner）。
	// 此处若再记一次，上传到外部卷时全局 BytesUploaded/FilesUploaded 恒翻倍（本地卷不经本分支）。
	// **meta 跟随数据**（2026-12 用户裁定）：外部卷上传成功后同卷写侧车 meta，
	// 否则文件在远端而元数据只在服务器本地 ⇒ 本地数据清理/重建后元数据（含标签）即丢失。
	// 复用上面**已算好的整文件 SHA-256**（单块 meta，零额外哈希）；失败只 Warn
	// （读侧缺 meta 会退化为"不校验"，不影响文件可用性）。
	s.writeExternalMetaSidecar(ctx, logger, a.route.Sink, a.rel, serverChecksum, a.input.ClientSize, a.input.Mtime)
	logger.DebugContext(ctx, "外部卷上传成功", "file_name", a.remotePath, "size", a.input.ClientSize, "elapsed", time.Since(start))
	return WriteFileResult{Checksum: serverChecksum, Size: a.input.ClientSize, Message: "文件上传成功"}, nil
}

// writeFileSettle 原子写入 + 流式哈希 + SHA-256 比对（不符删文件回 400）+ 双账本结算
// + checksum 台账 + mtime 落地 + 去重新内容登记。返回最终成功结果。
func (s *Service) writeFileSettle(f *fileOp, rel string, prev int64, input WriteFileInput, route UploadRoute, src io.Reader) (WriteFileResult, error) {
	// 统一写内核（writeTargetSettle）：原子写 + checksum 比对 + 双账本 + sidecar + 台账
	// 全部内聚。HTTP 上传特有的差异只在**限速**（带宽限速器按 owner 包一层）与 **dedup
	// 台账登记**（本函数额外做）——落盘/结算/副作用与 S3/DAV/版本恢复同一内核。
	limitedSrc := limitReader(s.rt.bandwidthLimiter(), f.owner, src)
	res, werr := s.writeTargetSettle(f.ctx, f.owner, rel, f.remotePath, WriteTargetInput{
		Owner: f.owner, RemotePath: input.RemotePath, Volume: input.ExplicitVol,
		Verify: true, ExpectedChecksum: input.ExpectedChecksum,
		ClientSize: input.ClientSize, Mtime: input.Mtime,
		MetaExtra: input.MetaExtra, // 单次上传的 meta_extra 透传（本地卷 sidecar / 外部卷 ctx）
		// HTTP `POST /upload` 的唯一计量落点是处理器成功尾部（write.go）⇒ 抑制内核上报，
		// 否则本地卷上传被处理器与内核（writeTargetSettleCommon）双重计数（字节恒翻倍）。
		NoUploadMetric: true,
	}, route, limitedSrc, f.logger)
	if werr != nil {
		return WriteFileResult{}, werr
	}
	if ds := s.rt.dedupStore(f.owner); s.rt.dedupEnabled() && ds != nil {
		// 新文件与覆盖写都登记新 checksum 引用（覆盖写已在上方 prev>0 分支摘除旧引用；
		// 本处登记新内容引用，使后续去重可命中）。幂等/409 提前返回不经过此处。
		ds.Add(rel, route.VolumeName, res.Checksum)
	}
	return WriteFileResult{Checksum: res.Checksum, Size: res.Size,
		Message: fmt.Sprintf("文件上传成功, size: %d", input.ClientSize)}, nil
}

// resolveWritePath 校验并映射写路径（pathguard + UserRel），失败以 *HTTPError{400} 表达。
//
// 与 read_ops 的差异：写路径的非法错误**沿用 pathguard 的原始文案**（历史契约：客户端看到
// 的是 ValidateFilePath 的具体原因），而 UserRel 失败回统一 errMsgInvalidPath。
// linkFile 在 root 内创建硬链接 oldRel → newRel。
// 测试接缝：s.linkFunc 非 nil 时委托它（FAT/exFAT 回退用例注入失败）；
// 生产（nil）走 root.Link 真实行为。
func (s *Service) linkFile(root *storage.Root, oldRel, newRel string) error {
	if s.linkFunc != nil {
		return s.linkFunc(oldRel, newRel)
	}
	return root.Link(oldRel, newRel)
}

// dedupFallbackCopy 在硬链接不可用（FAT/exFAT）时把 srcRel 内容原子复制到 rel。
// 返回复制后 checksum 与实际写入字节数；失败时清理临时文件并回滚。
func (s *Service) dedupFallbackCopy(ctx context.Context, root *storage.Root, srcRel, rel string) (string, int64, error) {
	srcFile, err := root.OpenDecrypted(srcRel)
	if err != nil {
		return "", 0, fmt.Errorf("打开去重源文件失败: %w", err)
	}
	defer func() { _ = srcFile.Close() }()
	// 复用原子写路径（临时文件 + fsync + rename）：复制 = 与普通上传相同的落盘语义。
	checksum, written, err := writeFileAtomicallyRoot(ctx, root, rel, srcFile)
	if err != nil {
		return "", 0, fmt.Errorf("去重回退复制失败: %w", err)
	}
	return checksum, written, nil
}

// tryDedupUpload 尝试内容寻址去重（dedup.enabled）：覆盖写（prev>0）先摘除旧引用；
// 新文件（prev==0）查同卷已有同 checksum → 硬链接零拷贝（成功回滚预留直接结算）/
// 回退复制（FAT/exFAT，按实际占用结算）。返回 handled=true 表示已产出最终结果
// （err 非 nil 时调用方直接返回该错误）。
func (s *Service) tryDedupUpload(f *fileOp, rel string, prev int64, input WriteFileInput, route UploadRoute) (WriteFileResult, bool, error) {
	ds := s.rt.dedupStore(f.owner)
	if !s.rt.dedupEnabled() || ds == nil {
		return WriteFileResult{}, false, nil
	}
	if prev > 0 {
		// 摘除旧引用（旧 checksum 从文件校验或台账 RelExists 判定）。
		// 本 rel 是硬链接（台账中该 rel 属于某 checksum 且非首份）时：rename 覆盖会
		// 断开 inode 链接（新内容替换该目录项，原 inode 仍被另一引用持有但目录项已
		// 脱离）→ 先移除本 rel 目录项（unlink），再以新内容原子写（原 inode 若归零
		// 即释放）。unlink 后 rename 覆盖即新 inode，无链接断裂。
		if oldCS, ok := ds.RelCS(rel, route.VolumeName); ok {
			ds.RemoveRef(rel, route.VolumeName, oldCS)
		}
	}
	if prev == 0 {
		if srcRel, ok := ds.FirstRel(route.VolumeName, input.ExpectedChecksum); ok {
			// 命中：先不释放预留（Link 成功 = 硬链接零拷贝不占新配额 → Release 回滚；
			// Link 失败 = 回退复制占实际配额 → Commit）。
			return s.tryDedupNewFile(f, srcRel, rel, input, route, ds)
		}
	}
	return WriteFileResult{}, false, nil
}

// tryDedupNewFile 新文件去重命中处理：硬链接零拷贝（成功回滚预留直接结算）/
// 回退复制（FAT/exFAT，按实际占用结算）。返回 handled=true 表示已产出最终结果。
func (s *Service) tryDedupNewFile(f *fileOp, srcRel, rel string, input WriteFileInput, route UploadRoute, ds *DedupStore) (WriteFileResult, bool, error) {
	linkErr := s.linkFile(f.root, srcRel, rel)
	if linkErr != nil {
		// FAT/exFAT 无硬链接（ENOTSUP/EPERM/EXDEV）：回退普通复制——
		// 源内容流式复制到 rel（原子写 + 流式哈希），台账仍登记引用计数，
		// 配额按实际占用量结算（复制形态 = 每文件独立物理，双计）。
		f.logger.WarnContext(f.ctx, "去重硬链接不可用，回退复制", "error", linkErr.Error(), "file_name", f.remotePath)
		fallbackChecksum, size, copyErr := s.dedupFallbackCopy(f.ctx, f.root, srcRel, rel)
		if copyErr != nil {
			route.Release()
			f.logger.ErrorContext(f.ctx, "去重回退复制失败", "error", copyErr.Error(), "file_name", f.remotePath)
			s.rt.recordFileAudit(f.ctx, "upload", f.remotePath, auditResultError, "去重回退复制失败")
			return WriteFileResult{}, true, &HTTPError{Status: http.StatusInternalServerError, Message: errMsgSaveFailed}
		}
		if fallbackChecksum != input.ExpectedChecksum {
			route.Release()
			_ = f.root.Remove(rel)
			f.logger.WarnContext(f.ctx, "去重回退复制校验失败", "file_name", f.remotePath)
			return WriteFileResult{}, true, &HTTPError{Status: http.StatusInternalServerError, Message: errMsgSaveFailed}
		}
		route.Commit(0, s.settleSize(route, f.owner, f.remotePath, size))
		ds.Add(rel, route.VolumeName, input.ExpectedChecksum)
		s.recordUploadSuccess(f.root, f.owner, f.remotePath, rel, route.VolumeName, input.ExpectedChecksum, input.Mtime, f.logger)
		// 可信卷：去重回退复制路径也建 meta（C-MAJOR-3 修复——去重 rel 与普通上传一致有 sidecar）。
		if s.rt.fileMetaEnabled() {
			if mErr := s.rt.writeMetaSidecar(f.ctx, f.owner, f.root, rel, input.MetaExtra); mErr != nil {
				f.logger.Warn("可信卷 meta 落盘失败（去重回退复制）", "file_name", rel, "error", mErr)
			}
		}
		return WriteFileResult{Checksum: input.ExpectedChecksum, Size: size, Message: fmt.Sprintf("文件上传成功, size: %d", input.ClientSize)}, true, nil
	}
	// 硬链接成功：零拷贝不占新配额 → 回滚预留。
	route.Release()
	ds.Add(rel, route.VolumeName, input.ExpectedChecksum)
	s.recordUploadSuccess(f.root, f.owner, f.remotePath, rel, route.VolumeName, input.ExpectedChecksum, input.Mtime, f.logger)
	// 可信卷：去重硬链接路径同样建 meta（M2 修复——回退复制分支有、硬链接分支此前
	// 漏建，违反「新文件到达立刻建 meta」不变量；与 srcRel 内容一致，读侧不校验）。
	if s.rt.fileMetaEnabled() {
		if mErr := s.rt.writeMetaSidecar(f.ctx, f.owner, f.root, rel, input.MetaExtra); mErr != nil {
			f.logger.Warn("可信卷 meta 落盘失败（去重硬链接）", "file_name", rel, "error", mErr)
		}
	}
	// 引用文件大小 = 已存首份大小（从硬链接目标 stat）。
	var linkedSize int64
	if fi, statErr := f.root.Stat(rel); statErr == nil {
		linkedSize = fi.Size()
	}
	return WriteFileResult{Checksum: input.ExpectedChecksum, Size: linkedSize, Message: fmt.Sprintf("文件上传成功, size: %d", input.ClientSize)}, true, nil
}

func (s *Service) resolveWritePath(owner, filename string) (remotePath, rel string, err error) {
	remotePath, vErr := pathguard.ValidateFilePath(filename)
	if vErr != nil {
		return "", "", &HTTPError{Status: http.StatusBadRequest, Message: vErr.Error()}
	}
	tnt := s.rt.tenantOf(owner)
	if tnt == nil {
		return "", "", &HTTPError{Status: http.StatusBadRequest, Message: errMsgInvalidPath}
	}
	// 服务端内部目录访问防护收敛到 UserRel（逐段 ValidSegmentName 拒绝 .__ 前缀）：
	// 用户显式上传/重命名不得落到服务端内部目录，user/ 桶内 .__ 前缀段已被
	// ValidSegmentName 拒绝，无需再单独内部目录守卫。
	rel, ok := tnt.UserRel(remotePath)
	if !ok {
		return "", "", &HTTPError{Status: http.StatusBadRequest, Message: errMsgInvalidPath}
	}
	return remotePath, rel, nil
}

// duplicateOutcome 是「同名已存在且 checksum 匹配」的幂等结果（非 nil 表示已处理完、无需写盘）。
type duplicateOutcome struct {
	Checksum string
	Size     int64
	Message  string
}

// normalizeUploadOutcome 给成功结果补齐机器可判定的 `outcome`：各写路径（普通/外部卷/去重）
// 只知道自己「写成功了」，唯一分叉点是「是否覆盖了既有条目」（由写前重复检测给出）。
func normalizeUploadOutcome(res WriteFileResult, overwrote bool) WriteFileResult {
	if res.Outcome != "" {
		return res
	}
	if overwrote {
		res.Outcome = UploadOutcomeReplaced
		return res
	}
	res.Outcome = UploadOutcomeCreated
	return res
}

// resolveWriteHome 写前视图定位 + 重复检测/版本管理：
// 只在 home 命中时对其根做幂等/冲突/版本检查——幂等同 checksum 重传在容量/配额检查前
// 直接 200（不因卷满误拒）；命中 → 覆盖写必须 stay-home 到 home 卷（容量路由只用于新文件，
// 否则同 rel 跨卷双份 + owner 双计）。
//
// **显式 volume 也跑同一检查，但只在该卷内**（2026-12-04 修正）：
// `?volume=` 的语义是「目标卷限定」，**不是**「必须新文件」。此前它对显式卷整段跳过检查 ⇒
// ① 同名同 checksum 重传被 routeUpload 唯一性判 409（用户只是重试，什么都没变）；
// ② versioning 开启时也无法版本化覆盖 —— 而 Web UI **必须**带具体卷（聚合视图无法定目标）
// ⇒ 幂等/版本化两条既有能力**在唯一 UI 上不可达**。
// 判据：仅当「同名文件确实位于该显式卷」时才做检查（在别的卷 ⇒ 与目标卷无关，交路由）。
//
// F-1（AD-6 写侧闭合）：home 以 owner 卷视图为界（LocateOwnerFile 只搜 AllowedVolumes）。
// locate miss（rel 不在 owner 视图任何卷，含「默认卷被 ACL 排除但仍留 owner 遗留」）→
// 该 rel 不属于 owner 逻辑树，**跳过 dup-check 视为新文件**交容量路由——不得对无权卷的
// 遗留做版本化覆盖写（泄漏到无权卷 version/）或假 409/假幂等（误伤新写入）。
// 返回 (forceHomeVol, handled, result, err)——handled=true 表示已产出最终结果。
func (s *Service) resolveWriteHome(ctx context.Context, owner, rel, remotePath string, input WriteFileInput, logger *slog.Logger) (string, bool, WriteFileResult, error) {
	loc, found := s.rt.locateOwnerFile(owner, rel)
	if input.ExplicitVol != "" && (!found || loc.VolumeName != input.ExplicitVol) {
		// 显式卷里没有同名文件 ⇒ 与重复检测无关（交路由；唯一性检查不会命中）。
		return "", false, WriteFileResult{}, nil
	}
	if !found || loc.Tenant == nil {
		// locate miss → 新文件：交容量路由（无 dup-check；VolSet==nil 唯一根下 stat miss
		// 等价旧行为——handleDuplicateFile 在 miss 时本就返回 false）。
		return "", false, WriteFileResult{}, nil
	}
	forceHomeVol := loc.VolumeName
	if input.ExplicitVol != "" {
		forceHomeVol = input.ExplicitVol // 显式卷 = 用户指定的目标（上面已确认同名就在该卷）
	}
	idem, existed, dupErr := s.handleDuplicateFile(ctx, owner, loc.Tenant, rel, input.ExpectedChecksum, remotePath)
	if dupErr != nil {
		return "", true, WriteFileResult{}, dupErr
	}
	if idem != nil { // 幂等命中：已存在且 checksum 匹配，直接成功（不写盘）
		return forceHomeVol, true, WriteFileResult{
			VolumeName: forceHomeVol,
			Checksum:   idem.Checksum,
			Size:       idem.Size,
			Idempotent: true,
			Outcome:    UploadOutcomeUnchanged,
			Message:    idem.Message,
		}, nil
	}
	// existed=true = home 卷命中且继续（版本化覆盖写）→ stay-home（forceHomeVol 保留，
	// 容量不足 RouteUpload 直接 507 不换卷）。existed=false 是 locate 命中与 dup-check
	// 间 TOCTOU 的防御（理论竞态）→ 交容量路由。
	if !existed {
		// locate 命中与 dup-check 之间的 TOCTOU 防御（理论竞态）→ 交容量路由（视为新文件）。
		return "", false, WriteFileResult{}, nil
	}
	// existed=true 且非幂等命中 ⇒ 版本化覆盖写（handleDuplicateFile 已保存旧版本 + 记审计）。
	return forceHomeVol, false, WriteFileResult{Outcome: UploadOutcomeReplaced}, nil
}

// resolveWriteHomeHandled 写前 home 定位 + 重复检测/版本管理（WriteFile 步骤 3）的
// handled 归一化：把「重复输出」折叠为 (handled=true, result, err) 形状，供调用方直接
// 返回（err 非 nil 时 result 为零值）。未处理（handled=false）时原样透传 forceHomeVol。
func (s *Service) resolveWriteHomeHandled(ctx context.Context, owner, rel, remotePath string, input WriteFileInput, logger *slog.Logger) (string, bool, WriteFileResult, error) {
	forceHomeVol, handled, dupRes, dupErr := s.resolveWriteHome(ctx, owner, rel, remotePath, input, logger)
	if !handled {
		// 未处理：dupRes 只承载「将覆盖」这一事实（Outcome=replaced），供调用方标注最终结果。
		return forceHomeVol, false, dupRes, nil
	}
	return forceHomeVol, true, dupRes, dupErr
}

// routeWriteUpload 卷路由 + 双账本预留（WriteFile 步骤 4）：RouteUpload 按 ACL/placement
// 选目标卷，在 owner 全局 Scope + 卷容量池双 TryReserve。失败返回 *HTTPError
// （路由拒绝按类型映射 403/409/507，内部错误 → 500）；route.Tenant 不可用 → 400。
// 返回的 route 必满足 route.Tenant 与 route.Tenant.Root() 非 nil（调用方可直接落盘）。
func (s *Service) routeWriteUpload(ctx context.Context, logger *slog.Logger, owner, rel string, input WriteFileInput, forceHomeVol, remotePath string) (UploadRoute, error) {
	route, routeErr := s.rt.routeUpload(ctx, owner, rel, input.ExplicitVol, input.ClientSize, forceHomeVol)
	if routeErr != nil {
		logger.WarnContext(ctx, "上传卷路由拒绝", "file_name", remotePath, "error", routeErr.Error())
		if he, ok := errors.AsType[*HTTPError](routeErr); ok {
			return UploadRoute{}, he
		}
		logger.ErrorContext(ctx, "上传卷路由失败", "file_name", remotePath, "error", routeErr.Error())
		return UploadRoute{}, &HTTPError{Status: http.StatusInternalServerError, Message: errMsgSaveFailed}
	}
	if route.Tenant == nil && route.Sink == nil {
		// 空 route = 路由实现未装配/未命中（既无租户也无 sink）⇒ 仍 fail-closed 400。
		// Release 可能为 nil（空 route 的常态）⇒ 不得直接调用（nil func 调用会 panic）。
		if route.Release != nil {
			route.Release()
		}
		return UploadRoute{}, &HTTPError{Status: http.StatusBadRequest, Message: errMsgInvalidPath}
	}
	return route, nil
}

// tryDedupUploadHandled 内容寻址去重（WriteFile 步骤 6）的 handled 归一化：返回 handled=true
// 表示已产出最终结果（dedupErr 非 nil 时调用方直接返回该错误）。
func (s *Service) tryDedupUploadHandled(f *fileOp, rel string, prev int64, input WriteFileInput, route UploadRoute) (WriteFileResult, bool, error) {
	res, handled, dedupErr := s.tryDedupUpload(f, rel, prev, input, route)
	if !handled {
		return WriteFileResult{}, false, nil
	}
	return res, true, dedupErr
}

// handleDuplicateFile 检查文件是否存在，处理重复上传和版本管理逻辑。
//
// 返回：
//   - (非 nil, _, nil)：幂等命中（已存在且 checksum 匹配）——调用方直接回成功，不写盘；
//   - (nil, true, nil)：home 卷命中且应继续「覆盖写」（版本化启用时已保存旧版本）；
//   - (nil, false, nil)：未命中（新文件 / 非本卷 home）——继续正常上传；
//   - (nil, _, err)：冲突且 versioning 关闭 → *HTTPError{409}（可能附服务端 checksum）。
//
// homeTnt 为已定位的 home 卷租户；rel 为租户根内相对路径。
func (s *Service) handleDuplicateFile(ctx context.Context, owner string, homeTnt *storage.Tenant, rel, expectedChecksum, remotePath string) (*duplicateOutcome, bool, error) {
	if homeTnt == nil || homeTnt.Root() == nil {
		return nil, false, nil
	}
	root := homeTnt.Root()
	stat, statErr := root.Stat(rel)
	if statErr != nil {
		return nil, false, nil // 文件不存在，继续正常上传（新文件或非本卷 home）
	}
	if verifyFileWithChecksumRoot(root, rel, expectedChecksum) {
		// 幂等上传：文件已存在且 checksum 匹配，直接返回成功（不保存版本）
		return &duplicateOutcome{
			Checksum: expectedChecksum,
			Size:     stat.Size(),
			Message:  fmt.Sprintf("文件已上传成功, size: %d", stat.Size()),
		}, true, nil
	}
	// 与基线 `cfg := h.cfgPtr.Load(); if cfg.Versioning.Enabled` 逐字同源（接缝的
	// VersioningEnabled 即该形态，cfg 未装配时同样 panic——见 pkg/server/handlers.go 的
	// 接缝注释），故本处**无控制流残差**。
	if s.rt.versioningEnabled() {
		// 版本管理启用时，checksum 不匹配视为有意覆盖旧版本（homeTnt 即旧文件所在卷）
		s.saveVersionBeforeOverwrite(ctx, owner, remotePath, homeTnt)
		// 审查 I-3：覆盖动作记审计（含旧版本已保存的信息）。
		s.rt.recordFileAudit(ctx, "overwrite", remotePath, auditResultSuccess, "覆盖现有文件（版本已保存）")
		return nil, true, nil // 继续执行写入流程，用新内容覆盖现有文件（home=本卷）
	}
	// checksum 不匹配：冲突，需保留现有文件
	s.rt.logger().WarnContext(ctx, "文件已存在，但校验失败", "file_name", remotePath)
	// 审查 I-3：versioning 关闭时同名覆盖是静默数据丢失，记审计（当前走冲突拒绝
	// 分支——保留现有文件，不覆盖；此处为 denied 留痕）。
	s.rt.recordFileAudit(ctx, "overwrite", remotePath, auditResultDenied, "文件已存在且 checksum 不匹配（versioning 关闭，拒绝覆盖）")
	// 附带服务端文件的实际 checksum，方便客户端决策
	he := &HTTPError{Status: http.StatusConflict, Message: "文件已存在，但校验失败"}
	if serverCS, csErr := fileChecksumRoot(root, rel); csErr == nil {
		he.Checksum = serverCS
	}
	return nil, true, he
}

// recordUploadSuccess 记录上传成功后的领域副作用：checksum 台账写入 + mtime 落地。
//
// 抽自原 setUploadResponseHeaders（其"写响应头"部分留回处理器，领域只保留台账与落盘副作用）。
func (s *Service) recordUploadSuccess(root *storage.Root, owner, remotePath, rel, vol, serverChecksum string, mtime int64, logger *slog.Logger) {
	if cs := s.rt.checksumStore(owner); cs != nil {
		// 卷维度键（设计 §15.1.1）：同一 owner 在多卷上的同名文件各自保留 checksum。
		checksumSet(cs, vol, rel, serverChecksum)
	} else {
		logger.WarnContext(context.Background(), "per-tenant checksum store 不可用，跳过记录", "file_name", remotePath)
	}
	s.applyUploadMTime(root, remotePath, rel, mtime, logger)
	// 搜索索引**不在此维护**（设计 2026-10-30 Phase 2）：写入经 `storage.Root` 的原子落位
	// （tmp + rename）发 `MutationRename` ⇒ `ApplyRootMutation` 是唯一索引入口。
	// 文件变更事件（roadmap §2 P1）：upload 成功（含覆盖写/分块 complete 共用本函数）。
	s.rt.publishFileEvent(EventUpload, owner, rel, func() int64 {
		if fi, err := root.Stat(rel); err == nil {
			return fi.Size()
		}
		return 0
	}())
}

// applyUploadMTime 应用客户端声明的文件修改时间（mtime==0 表示不设置）。
// 这是「上传成功副作用」中 mtime 的唯一实现：单次/分块/块写路径都经它落地，
// 避免各路径复制的 epoch 语义分叉；archcheck R8 以 Chtimes 唯一调用点守护。
func (s *Service) applyUploadMTime(root *storage.Root, remotePath, rel string, mtime int64, logger *slog.Logger) {
	if mtime <= 0 {
		return
	}
	modTime := time.Unix(0, mtime)
	if err := root.Chtimes(rel, modTime, modTime); err != nil {
		logger.WarnContext(context.Background(), "设置文件时间戳失败", "file_name", remotePath, "error", err)
	}
}

// volumeNameForRoot 返回 root 所在卷名（多卷）；旧装配（volSet nil）或未命中返回空。
// 用于索引条目记录物理归属（与搜索结果 volume 字段语义一致：目录为空，文件带卷名）。
//
// 判定**不得只比指针**（D2）：多卷装配下同一逻辑根会有多个实例——自动路由写入用的 root 与
// 卷根访问器返回的 root 并非同一指针（租户缓存 / OpenRoot 各建一次）⇒ 指针相等恒 false，上传
// 落库的卷归属恒为空（/api/files 不显示卷 badge、「过滤卷 = main」漏掉这些文件）。
// 改为**物理路径比对**：root 是该卷根自身**或**其下租户根（`<卷根>/<owner>`）即归属该卷；
// 多卷根互为嵌套时取**最长匹配**（最具体者胜）。
func (s *Service) volumeNameForRoot(root *storage.Root) string {
	vs := s.rt.volSet()
	if root == nil || vs == nil {
		return ""
	}
	rootAbs, ok := root.Abs("")
	if !ok {
		return ""
	}
	best, bestLen := "", -1
	for _, v := range vs.All() {
		vr := s.volRoot(v.Owner, v.Name)
		if vr == nil {
			continue
		}
		if vr == root {
			return v.Name // 快路径：同一实例
		}
		volAbs, vok := vr.Abs("")
		if !vok || !pathUnder(volAbs, rootAbs) {
			continue
		}
		if len(volAbs) > bestLen {
			best, bestLen = v.Name, len(volAbs)
		}
	}
	return best
}

// pathUnder 报告 p（规范绝对路径）是否等于 base 或位于 base 之下（子路径）。
func pathUnder(base, p string) bool {
	base, p = filepath.Clean(base), filepath.Clean(p)
	if base == p {
		return true
	}
	rel, err := filepath.Rel(base, p)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

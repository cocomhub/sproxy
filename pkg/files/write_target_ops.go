// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/cocomhub/sproxy/pkg/errtext"

	"github.com/cocomhub/sproxy/internal/iocopy"
	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// WriteTargetInput 是统一写内核（WriteTarget）的入参：把「锁 + 目标解析 + 记账 + 原子写 +
// checksum + sidecar + 台账」内聚为单一入口，供 S3/DAV/版本恢复/归档/HTTP 上传共用。
//
// 与 WriteFileInput 的差异（参数化行为）：
//   - Volume：显式目标卷名（S3 bucket=卷名 / DAV·版本·归档=默认卷；空 = 自动路由按 ACL/placement）；
//   - Verify：是否比对客户端校验和（HTTP 上传/版本恢复=true；S3/归档聚合=false——服务端自算只记录）；
//   - Exclusive：O_EXCL 新建（归档输出：同名已存在 → 409 errArchiveExists 语义），且不建 sidecar；
//   - NoLock：调用方已持锁（multipart complete 会话内；跳过内部 upload 锁）；
//   - NoQuota：账目已由调用方结算（multipart complete 的「parts→目标」转移、版本恢复的
//     reserveRestoreQuota 已预留）——WriteTarget 只落盘 + sidecar + 台账，不再 TryReserve/Commit；
//   - 不做 HTTP 上传专属的幂等/版本/dedup 预处理（那些留在 WriteFile 内部；WriteTarget 是
//     「写」的单一事实源，预处理是外围策略）。
type WriteTargetInput struct {
	// Owner 是操作主体（空 → anonymous，本方法内归一）。
	Owner string
	// RemotePath 是用户可见相对路径（含子目录；WriteTarget 内校验）。
	RemotePath string
	// Volume 是显式目标卷名（空 = 自动路由）。
	Volume string
	// Verify 为 true 时按 ExpectedChecksum 比对（不符即 400 并删除已写内容）。
	Verify bool
	// ExpectedChecksum 是客户端声明的 SHA-256（Verify=true 时必填）。
	ExpectedChecksum string
	// Exclusive 为 true 时 O_EXCL 新建（同名已存在 → 409；不建 sidecar）。
	Exclusive bool
	// NoLock 为 true 时跳过内部 upload 锁（调用方已持锁）。
	NoLock bool
	// NoQuota 为 true 时跳过双账本预留/结算（调用方已结算）。
	NoQuota bool
	// NoRecord 为 true 时跳过成功副作用（upload 事件/checksum 台账/索引 upsert/mtime）——
	// 调用方自己发布语义事件（如版本恢复发布 version 事件、S3 由协议层处理）。sidecar 仍内置。
	NoRecord bool
	// NoUploadMetric 为 true 时跳过内核的**上传计量**上报（全局 RecordUpload + per-owner
	// RecordUploadForOwner）。HTTP `POST /upload` 的**唯一**计量落点是处理器成功尾部
	// （write.go）⇒ `writeFileSettle` 置 true；否则本地卷上传的字节恒翻倍（处理器 + 内核各一次）。
	// 非 HTTP 写面（S3/DAV/版本恢复/跨卷复制/presign 直传登记）不置 ⇒ 由内核上报。
	NoUploadMetric bool
	// ContentPresent 非 nil 表示**内容已由外部直传落在目标卷上**（presign 直传登记，2026-10-14 P0）：
	// 内核不写内容（src 忽略），只做「存在性 + size 校验 → 双账本结算 → 元数据/台账」。
	// 用途：把「客户端直传对象存储」纳入与上传**同一套**记账原语与元数据，关闭 presign 的
	// 容量/配额旁路（此前 complete 只做 Stat 存在性确认 ⇒ 对象对账本与 sidecar 完全不可见）。
	ContentPresent *ContentPresentSpec
	// ClientSize 是客户端声明的大小（用于成功文案与路由预检）。
	ClientSize int64
	// Mtime 是写入后要设置的文件修改时间（UnixNano；0 = 不设置）。
	Mtime int64
	// MetaExtra 是随写入落 .meta sidecar 的自定义元数据（见 pkg/files/meta；
	// nil = 不写）。S3 put / 版本恢复等路径同样适用。
	MetaExtra map[string]any
}

// ContentPresentSpec 描述「内容已在位」的对象（presign 直传完成登记）。
type ContentPresentSpec struct {
	// Size 是直传对象的字节数（客户端声明；与实测不符 ⇒ 409 fail-closed——宁可拒绝也不记错账）。
	Size int64
	// SHA256 是客户端声明的整文件 SHA-256（64 位小写十六进制）：记入 checksum 台账，
	// 供列表/下载比对。**服务端不重算**（直传内容不经本进程，重算需完整下载对象——见文档残余）。
	SHA256 string
}

// WriteTargetResult 是统一写内核的结果。
type WriteTargetResult struct {
	// VolumeName 是落盘卷名（空 = 无卷语义）。
	VolumeName string
	// Checksum 是服务端计算的 SHA-256。
	Checksum string
	// Size 是实际写入字节。
	Size int64
	// ExclusiveCreated 为 true 表示 Exclusive 模式实际创建了新文件（false = 已存在 409 前序）。
	ExclusiveCreated bool
	// NoOp 为 true 表示幂等命中（Verify=true 且文件已存在、checksum 一致——不写盘直接成功）。
	NoOp bool
	// Message 是成功文案（对齐上传「文件上传成功, size: N」）。
	Message string
}

// WriteTarget 是统一写内核：锁（!NoLock）→ 目标解析（Volume 显式 ACL 校验 or 自动路由）→
// 双账本预留（!NoQuota）→ 原子写（本地 tmp+fsync+rename；Exclusive O_EXCL 直写；外部卷 Sink
// 直写）→ checksum 比对（Verify）→ sidecar 内置（!Exclusive）→ 台账 + mtime 副作用。
//
// 错误一律返回 *HTTPError（Status/Message/Reason 对齐 HTTP 上传语义），供各写面直接映射
// （S3 保持协议 XML 形态、状态码对齐；DAV 透传；版本/归档复用上传文案）。
func (s *Service) WriteTarget(ctx context.Context, input WriteTargetInput, src io.Reader) (WriteTargetResult, error) {
	owner := normalizeOwner(input.Owner)
	logger := s.rt.logger()
	remotePath, rel, err := s.resolveWritePath(owner, input.RemotePath)
	if err != nil {
		return WriteTargetResult{}, err
	}
	// 服务端写入阶段进度（二期 T4）：若调用方未装配进度回调，则注入注册表回调（key=rel）。
	// 已装配（如上层已有更细的装配）⇒ 不覆盖。未注入时一切上报是 no-op（零回归）。
	ctx = s.withUploadProgress(ctx, rel)
	if !input.NoLock {
		release, acquired := s.rt.fileLocks().TryMark(owner, rel, uploadingLockUpload)
		if !acquired {
			logger.WarnContext(ctx, "文件正在上传中，拒绝并发写入", "file_name", remotePath)
			return WriteTargetResult{}, &HTTPError{Status: http.StatusConflict, Message: "文件正在上传中"}
		}
		defer release()
	}
	// 目标解析 + 双账本预留：显式卷（S3/DAV/版本恢复）走 RouteTarget（ACL+双预留、**不查重**——
	// 覆盖写语义）；空卷 = 自动路由（HTTP 上传语义，含唯一性由上传层负责）。
	// NoQuota 时仍走 route（拿 Tenant/Sink 与 VolumeName），但跳过其预留并在写后不结算。
	var route UploadRoute
	var routeErr error
	if input.Volume != "" {
		route, routeErr = s.rt.routeTarget(ctx, owner, rel, input.Volume, input.ClientSize)
	} else {
		route, routeErr = s.routeWriteUpload(ctx, logger, owner, rel, WriteFileInput{
			Owner: owner, RemotePath: remotePath, ExplicitVol: "",
			ExpectedChecksum: input.ExpectedChecksum, ClientSize: input.ClientSize, Mtime: input.Mtime,
		}, "", remotePath)
	}
	if routeErr != nil {
		return WriteTargetResult{}, routeErr
	}
	if input.NoQuota {
		route.Release() // 释放探测预留（调用方已结算真实账目）
	}
	return s.writeTargetSettle(ctx, owner, rel, remotePath, input, route, src, logger)
}

// writeTargetSettle 是 WriteTarget 的写盘/校验/结算/副作用主体（对照 writeFileSettle：
// 去掉 HTTP 上传专属的幂等/版本/dedup 预处理，保留原子写 + checksum + 双账本 + sidecar + 台账）。
func (s *Service) writeTargetSettle(ctx context.Context, owner, rel, remotePath string, input WriteTargetInput, route UploadRoute, src io.Reader, logger *slog.Logger) (WriteTargetResult, error) {
	// 内容已在位（presign 直传登记）：不写内容，只登记（存在性/size 校验 + 双账本 + 元数据）。
	if input.ContentPresent != nil {
		return s.writeTargetPresentSettle(ctx, owner, rel, remotePath, input, route, logger)
	}
	// 外部卷（Sink）写入：无本地 inode 语义，直写 + 校验 + 记账。
	if route.Sink != nil {
		return s.writeTargetExternalSettle(ctx, logger, owner, rel, remotePath, input, route, src)
	}
	// 本地卷：原子写 + 校验 + 双账本 + sidecar + 台账（统一内核主体）。
	return s.writeTargetLocalSettle(ctx, owner, rel, remotePath, input, route, src, logger)
}

// recordUploadMetrics 记一次**成功写面**的计量双账本：全局 `RecordUpload` +
// per-owner `RecordUploadForOwner`（口径与 HTTP 上传尾部 `write.go`、分块 complete
// `recordCompleteUploadMetrics` 同源）。
//
// **统一写内核的成功写面（本地卷 / 外部卷 / 直传登记）都经此**，否则经内核写**本地卷**的字节
// （S3 put / DAV put / 版本恢复 / 跨卷复制 / presign 直传登记等非 HTTP 写面）在
// `GET /api/usage/report`（owner 维度）与全局 Snapshot 里系统性遗漏。
//
// `input.NoUploadMetric` 为 true 时跳过：HTTP `POST /upload` 的唯一计量落点在处理器尾部
// （write.go），`writeFileSettle` 置位以避免本地卷上传被内核与处理器双重计数。
func (s *Service) recordUploadMetrics(input WriteTargetInput, owner string, size int64) {
	if input.NoUploadMetric {
		return
	}
	mr := s.rt.metricsRecorder()
	if mr == nil {
		return
	}
	mr.RecordUpload(size)
	if owner != "" {
		mr.RecordUploadForOwner(owner, size)
	}
}

// writeTargetPresentSettle 是「内容已在位」的登记主体（presign 直传 complete）：
// ① 存在性 + size 校验（fail-closed）② 双账本结算 ③ 元数据/台账（本地卷写 sidecar + 索引 +
// checksum 台账；外部卷与常规外部写一致——由卷根扫描发现，另记 checksum 台账与指标）。
//
// **记账口径（明示边界）**：直传内容不经本进程，账本此前完全看不到它 ⇒ 按**新对象**记账
// （prev=0 ⇒ Commit(size)）。已知边界：若同路径此前已经内核写入并记账，本次会重复计一次
// （容量池由周期对账收敛；owner 配额侧偏高）——覆盖既有文件请走上传 API（同一套记账原语）。
func (s *Service) writeTargetPresentSettle(ctx context.Context, owner, rel, remotePath string, input WriteTargetInput, route UploadRoute, logger *slog.Logger) (WriteTargetResult, error) {
	spec := input.ContentPresent
	actual, exists := presentObjectSize(ctx, route, rel)
	if !exists {
		route.Release()
		return WriteTargetResult{}, &HTTPError{Status: http.StatusNotFound, Message: "直传对象不存在（直传未完成或路径错误）"}
	}
	if actual != spec.Size {
		route.Release()
		logger.WarnContext(ctx, "直传对象大小与声明不符，拒绝登记", "actual", actual, "declared", spec.Size, "file_name", remotePath)
		return WriteTargetResult{}, &HTTPError{
			Status:  http.StatusConflict,
			Message: fmt.Sprintf("直传对象大小与声明不符（实际 %d，声明 %d）", actual, spec.Size),
		}
	}
	if !input.NoQuota {
		route.Commit(0, s.settleSize(route, owner, remotePath, spec.Size))
	}
	checksum := strings.ToLower(spec.SHA256)
	if route.Sink == nil {
		root := route.Tenant.Root()
		// **必须先落 mtime 再写 sidecar**：sidecar 从文件当前时间取 mtime。
		if !input.NoRecord {
			s.recordUploadSuccess(root, owner, remotePath, rel, route.VolumeName, checksum, input.Mtime, logger)
		}
		if s.rt.fileMetaEnabled() {
			if mErr := s.rt.writeMetaSidecar(ctx, owner, root, rel, input.MetaExtra); mErr != nil {
				logger.Warn("可信卷 meta 落盘失败（读侧将不校验）", "file_name", remotePath, "error", mErr)
			}
		}
		// 计量双账本（与外部卷直传登记 settlePresentExternal 同口径）：本地卷登记也必须记一次。
		s.recordUploadMetrics(input, owner, spec.Size)
	} else {
		s.settlePresentExternal(ctx, owner, rel, remotePath, input, route, spec.Size, checksum, logger)
	}
	return WriteTargetResult{
		VolumeName: route.VolumeName, Checksum: checksum, Size: spec.Size,
		Message: fmt.Sprintf("直传对象登记成功, size: %d", spec.Size),
	}, nil
}

// settlePresentExternal 处理外部卷直传登记的成功副作用：checksum 台账、单块 meta
// 登记与指标。抽独立函数保持主流程认知复杂度可控。
func (s *Service) settlePresentExternal(ctx context.Context, owner, rel, remotePath string, input WriteTargetInput, route UploadRoute, size int64, checksum string, logger *slog.Logger) {
	if cs := s.rt.checksumStore(owner); cs != nil && checksum != "" {
		checksumSet(cs, route.VolumeName, rel, checksum)
	}
	// 外部卷直传没有服务端读取内容，无法算分块哈希；把客户端声明的 size+整文件
	// sha256 交给卷写面登记单块 FileMeta（trusted sidecar）。没有该能力（如
	// secretdata 直传密文）时仅告警，保持登记成功但不伪造 meta。
	if reg, ok := route.Sink.(syncpkg.MetaRegistrar); ok {
		if rerr := reg.RegisterMeta(ctx, rel, size, checksum, input.Mtime, input.MetaExtra); rerr != nil {
			logger.WarnContext(ctx, "外部卷直传 meta 登记失败（保留登记，读侧可能无校验）",
				"file_name", remotePath, "error", rerr)
		}
	} else {
		logger.DebugContext(ctx, "外部卷未装配 RegisterMeta（直传对象无 sidecar）", "file_name", remotePath)
	}
	// 计量双账本（与本地卷直传登记 writeTargetPresentSettle 同源唯一实现）。
	s.recordUploadMetrics(input, owner, size)
	logger.DebugContext(ctx, "直传对象登记成功（外部卷）", "file_name", remotePath, "size", size)
}

// presentObjectSize 取直传对象的物理大小（外部卷经 Sink.Stat，本地卷经租户根 Stat）。
func presentObjectSize(ctx context.Context, route UploadRoute, rel string) (int64, bool) {
	if route.Sink != nil {
		if sz, ok, err := route.Sink.Stat(ctx, rel); err == nil && ok {
			return sz, true
		}
		return 0, false
	}
	if route.Tenant == nil {
		return 0, false
	}
	root := route.Tenant.Root()
	// 客户端声明的是**逻辑**（明文）长度 ⇒ 必须用 LogicalSize 比较：加密卷上 Stat().Size() 是
	// **密文**长度，直接比较会让加密卷上的登记恒 409。
	sz, err := root.LogicalSize(rel)
	if err != nil {
		return 0, false
	}
	return sz, true
}

// writeTargetLocalSettle 本地卷统一写内核主体：MkdirAll → prev → 原子写（Exclusive O_EXCL）→
// 校验 → 双账本结算 → sidecar → 台账。
func (s *Service) writeTargetLocalSettle(ctx context.Context, owner, rel, remotePath string, input WriteTargetInput, route UploadRoute, src io.Reader, logger *slog.Logger) (WriteTargetResult, error) {
	root := route.Tenant.Root()
	if mkdirErr := root.MkdirAll(filepath.Dir(rel), 0o755); mkdirErr != nil {
		route.Release()
		logger.ErrorContext(ctx, errMsgCreateDirFailed, "error", mkdirErr.Error())
		return WriteTargetResult{}, dirCreateHTTPError(mkdirErr)
	}
	// 覆盖写差分 prev（Exclusive 时 prev 必 0——O_EXCL 创建；NoQuota 时仍预读供 size 语义）。
	// 旧值必须与结算**同源**（见 prevCharge 注释）：卷自报足迹卷（secretdata）测量到的是逻辑
	// 长度而结算是物理足迹 ⇒ 直接用测量值会让每次覆盖写泄漏 `(足迹 − 逻辑)` 字节的幽灵占用。
	measuredPrev := int64(0)
	if !input.Exclusive {
		if st, serr := root.Stat(rel); serr == nil && st != nil {
			measuredPrev = st.Size()
		}
	}
	prev := s.prevCharge(route, owner, remotePath, measuredPrev)

	var serverChecksum string
	var written int64
	var wErr error
	if input.Exclusive {
		// O_EXCL 新建（归档输出）：直写目标（无临时+rename——Exclusive 失败不留半截由调用方清理）。
		serverChecksum, written, wErr = writeTargetExclusive(ctx, root, rel, src)
	} else {
		serverChecksum, written, wErr = writeFileAtomicallyRoot(ctx, root, rel, src)
	}
	if wErr != nil {
		route.Release()
		return WriteTargetResult{}, writeTargetError(logger, ctx, remotePath, input.Exclusive, wErr)
	}
	if input.Exclusive {
		if !input.NoQuota {
			// 结算必须经 settleSize 折算：`written` 是 iocopy 返回的**逻辑**字节，而 Commit 的
			// 两参数契约要求**物理**字节（见 service.go 的 Commit 口径注释）——加密卷/实测足迹
			// 卷上直传逻辑字节会低估配额并与删除侧（releaseChargeFor 同源）产生账本漂移。
			// 与非 Exclusive 路径（writeTargetSettleCommon）同口径。
			route.Commit(0, s.settleSize(route, owner, remotePath, written))
		}
		// 计量双账本（与外部卷写面 writeTargetExternalSettle 同口径）：Exclusive 新建也记一次。
		s.recordUploadMetrics(input, owner, written)
		return WriteTargetResult{
			VolumeName: route.VolumeName, Checksum: serverChecksum, Size: written,
			ExclusiveCreated: true, Message: fmt.Sprintf("文件写入成功, size: %d", written),
		}, nil
	}
	// 校验 + 结算 + sidecar + 台账（非 Exclusive 常规路径）。
	if input.Verify && serverChecksum != input.ExpectedChecksum {
		return WriteTargetResult{}, verifyMismatchError(root, route, logger, ctx, rel, remotePath, serverChecksum, input.ExpectedChecksum)
	}
	return s.writeTargetSettleCommon(ctx, owner, rel, remotePath, input, route, root, prev, written, serverChecksum, logger)
}

// writeVerifyMaxCheapBytes 是「写后低成本校验」的尺寸上限（32 MiB）。
//
// 为什么有上限：`meta.Provider` 路径要**整文件读回**——secretdata 6 GiB 上传后再读一遍
// 是纯浪费（它的写路径本就逐块复验）。超限按「未校验」处理（非失败）。
const writeVerifyMaxCheapBytes = 32 << 20

// verifyWrittenTarget 在写入成功后校验**目标内容**（不只是源流哈希）。
//
// 判据复用 `syncpkg.VerifyAfterWrite`（唯一实现）：优先 BatchVerifier（baidupcs
// md5/block_list，元数据级）→ Provider（分块摘要，受 32 MiB 上限）→ 无能力 ⇒ ErrNotVerified。
//
// 返回 nil 表示「通过**或**无法低成本校验」（后者不算失败：写路径自身的 checksum 比对
// 已通过，且多数后端在上传内部已复验）；返回非 nil **仅**表示目标内容确实不符。
// digest 是写路径在**同一次流**里算出的摘要（sha256 + md5 + 逐块 md5）。
// nil = 调用方未提供（此时回落到 size/Provider 判据）。
type writeDigest struct {
	SHA256    string
	MD5       string
	BlockMD5s []string
	Size      int64
}

func (s *Service) verifyWrittenTarget(ctx context.Context, fsys syncpkg.FS, rel string,
	d writeDigest, logger *slog.Logger) error {
	if fsys == nil || d.SHA256 == "" {
		return nil
	}
	judge := ""
	err := syncpkg.VerifyAfterWrite(ctx, fsys, rel, syncpkg.VerifyWant{
		SHA256: d.SHA256, MD5: d.MD5, BlockMD5s: d.BlockMD5s,
		Size: d.Size, Mode: syncpkg.VerifyIfCheap,
		MaxCheapBytes: writeVerifyMaxCheapBytes,
		OnJudge:       func(s string) { judge = s },
	})
	if logger != nil && judge != "" {
		// **判据可观测**（2026-12-03）：成功也记录用的是哪一档（md5/block_list/未校验），
		// 否则线上无法区分「比了 md5」与「只比了大小」——这正是历史盲区。
		logger.DebugContext(ctx, "写后校验结果", "rel", rel, "judge", judge, "error", errtext.String(err))
	}
	if err != nil && !errors.Is(err, syncpkg.ErrNotVerified) {
		return err
	}
	return nil
}

// verifyWrittenTargetBySink 是**写入面**（外部卷）的写后校验入口：键必须经写入面自报的
// `VerifyKey` 映射（与 `WriteFile` 同源），否则会因「域侧 rel vs 卷内键」口径不一致而
// 把好文件判成不可见（真机实测：删目标 + 500）。
//
// 写入面未实现 `UploadSinkVerifier` ⇒ **跳过校验**（fail-open）：键口径未知时宁可少校验，
// 也绝不误删正确文件。
func (s *Service) verifyWrittenTargetBySink(ctx context.Context, sink UploadSink, rel string,
	d writeDigest, logger *slog.Logger) error {
	ver := AssertUploadSinkVerifier(sink)
	if ver == nil {
		if logger != nil {
			logger.DebugContext(ctx, "写后校验跳过：写入面未提供校验键映射", "rel", rel)
		}
		return nil
	}
	key, ok := ver.VerifyKey(rel)
	if !ok || key == "" {
		if logger != nil {
			logger.DebugContext(ctx, "写后校验跳过：校验键映射不可用", "rel", rel)
		}
		return nil
	}
	return s.verifyWrittenTarget(ctx, uploadSinkFS(sink), key, d, logger)
}

// uploadSinkFS 取写入面的底层 `sync.FS`（供写后校验用）；不支持 ⇒ nil（跳过校验）。
//
// 复用既有可选能力 `UploadSinkFS`（侧车 meta 原子写已用它），不新增接口。
func uploadSinkFS(sink UploadSink) syncpkg.FS {
	if fs, ok := AssertUploadSinkFS(sink); ok {
		return fs.MetaFS()
	}
	return nil
}

// writeVerifyOutcome 把 `VerifyAfterWrite` 的结果映射为「是否让写入失败」。
//
// 语义：`ErrNotVerified` **不是失败**（无法低成本校验 ≠ 内容错）；其余错误一律失败。
// 抽成函数以便单测直接锁定这条边界（它决定「坏数据是否会被交付」）。
func writeVerifyOutcome(err error) error {
	if err == nil || errors.Is(err, syncpkg.ErrNotVerified) {
		return nil
	}
	return err
}

// writeTargetSettleCommon 非 Exclusive 路径的结算 + sidecar + 台账（统一内核常规副作用）。
func (s *Service) writeTargetSettleCommon(ctx context.Context, owner, rel, remotePath string, input WriteTargetInput, route UploadRoute, root *storage.Root, prev, written int64, serverChecksum string, logger *slog.Logger) (WriteTargetResult, error) {
	// **本地卷不做写后读回校验**（2026-12-03 决策，数据支撑）：
	//   - 本地写已是 tmp + fsync + rename（原子，最终名不出现半成品）；
	//   - 写时静默损坏只能来自内存/磁盘，概率极低；而 `LocalFS` **无** BatchVerifier/Provider
	//     ⇒ 要校验只能整文件读回（写成本 ≈ ×2）。实测该能力探测本身 269ns/3allocs，
	//     但一旦接上 strict 读回，6 GiB 文件会多读 6 GiB。
	//   - 本地卷的**长期**一致性由全仓 checksum 巡检（`pkg/server/verify` 周期任务）覆盖，
	//     比「写时读一遍」更能发现 bit rot。
	// ⇒ 只对外部卷（baidupcs 等有元数据级校验能力者）回接，见 `writeTargetExternalSettle`。
	// 双账本结算（!NoQuota）：覆盖写 Adjust(prev,written) + Release；新文件 Commit(written)。
	// 口径：**实测物理足迹**优先（见 settleSize）⇒ 与释放侧同口径。
	if !input.NoQuota {
		route.Commit(prev, s.settleSize(route, owner, remotePath, written))
	}
	// 台账 + mtime（成功副作用；跳过 Exclusive 的 archive 语义——台账/统计对 user 桶文件）。
	// NoRecord：调用方自己发布语义事件（版本恢复 version 事件等），不重复 upload 事件/台账。
	// **必须在 sidecar 之前**：sidecar 的 mtime 取自落盘文件当前时间，晚于 Chtimes 才能
	// 记录客户端声明值（否则本地卷 meta mtime 变成上传时刻，跨存储不一致）。
	if !input.NoRecord {
		s.recordUploadSuccess(root, owner, remotePath, rel, route.VolumeName, serverChecksum, input.Mtime, logger)
	}
	// sidecar 内置（!Exclusive）：写成功后生成配套 FileMeta（meta 恒生成；失败只 Warn 兜底）。
	if s.rt.fileMetaEnabled() {
		if mErr := s.rt.writeMetaSidecar(ctx, owner, root, rel, input.MetaExtra); mErr != nil {
			logger.Warn("可信卷 meta 落盘失败（读侧将不校验）", "file_name", remotePath, "error", mErr)
		}
	}
	// 计量双账本（与外部卷写面 writeTargetExternalSettle 同口径）：本地卷写成功记一次。
	s.recordUploadMetrics(input, owner, written)
	return WriteTargetResult{
		VolumeName: route.VolumeName, Checksum: serverChecksum, Size: written,
		Message: fmt.Sprintf("文件写入成功, size: %d", written),
	}, nil
}

// writeTargetExclusive 以 O_EXCL 语义直写（Exclusive 模式）：同名已存在 → os.ErrExist。
func writeTargetExclusive(ctx context.Context, root *storage.Root, rel string, src io.Reader) (string, int64, error) {
	f, err := writeUserVisibleOpenExcl(ctx, root, rel)
	if err != nil {
		return "", 0, err
	}
	h := sha256.New()
	written, werr := iocopy.CopyWithContext(ctx, io.MultiWriter(f, h), src)
	cerr := f.Close()
	if werr != nil {
		return "", written, werr
	}
	if cerr != nil {
		return "", written, cerr
	}
	return hex.EncodeToString(h.Sum(nil)), written, nil
}

// writeUserVisibleOpenExcl 以 O_EXCL 语义打开目标（加密卷透明加密；同名已存在 → os.ErrExist）。
func writeUserVisibleOpenExcl(ctx context.Context, root *storage.Root, rel string) (io.WriteCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if root.IsEncrypted() {
		return root.OpenFileEncrypted(rel, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	}
	return root.OpenFile(rel, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
}

// verifyMismatchError 校验和与客户端声明不符：删已写内容 + 释放预留 + 400（对齐上传）。
func verifyMismatchError(root *storage.Root, route UploadRoute, logger *slog.Logger, ctx context.Context, rel, remotePath, serverChecksum, clientChecksum string) error {
	_ = root.Remove(rel)
	route.Release()
	logger.WarnContext(ctx, errMsgChecksumMismatch, "server", serverChecksum, "client", clientChecksum, "file_name", remotePath)
	return &HTTPError{Status: http.StatusBadRequest, Message: errMsgChecksumMismatch}
}

// writeTargetError 把写失败映射为统一 HTTPError：封印拒绝 → 409（封装卷语义）、Exclusive
// 已存在 → 409（归档）、其余 → 500（对齐上传 errMsgSaveFailed）。
func writeTargetError(logger *slog.Logger, ctx context.Context, remotePath string, exclusive bool, wErr error) error {
	if errors.Is(wErr, storage.ErrSealed) {
		logger.WarnContext(ctx, "写入被封印拒绝（路径由封装卷管理，禁止直连写入）", "file_name", remotePath)
		return &HTTPError{Status: http.StatusConflict, Message: "该路径由封装卷管理，禁止直接写入"}
	}
	if exclusive && errors.Is(wErr, os.ErrExist) {
		return errArchiveExistsHTTPError // 409：同名已存在
	}
	logger.ErrorContext(ctx, "保存文件失败", "error", wErr.Error(), "file_name", remotePath)
	// **卷能力限制 ≠ 服务器故障**（2026-12-11 真机）：secretdata/加密卷要求 size>0，
	// 0 字节上传被拒时此前映射为 500「保存文件失败」（用户与运维都无从判断）⇒ 400 + 明确原因。
	if he := unsupportedOnVolumeHTTPError(wErr); he != nil {
		return he
	}
	// **外部后端不可达**要单独成类（502）：部署实测（2026-12-03）上传到后端不可达的卷返回
	// `500 {"message":"保存文件失败"}` —— 用户与运维都无从判断是「磁盘写坏」还是「网盘/WebDAV
	// 连不上」；502 让界面能说「后端不可达，检查该卷地址/凭据」，也让监控区分这两类。
	if IsBackendUnreachable(wErr) {
		return &HTTPError{Status: http.StatusBadGateway, Message: "外部存储不可达（连接失败或超时）"}
	}
	// **目标不可写（权限拒绝 / 只读文件系统）单独成类**：部署实测（2026-12-04）把卷目录
	// 设为只读后上传返回 `500 保存文件失败` —— 运维无法判断是「盘满」「盘坏」还是「权限/只读」。
	// 仍是 500（这是**服务端**存储配置问题，不是客户端做错），但必须点明原因类别。
	if IsTargetUnwritable(wErr) {
		return &HTTPError{Status: http.StatusInternalServerError, Message: "目标不可写（权限拒绝或只读文件系统）"}
	}
	return &HTTPError{Status: http.StatusInternalServerError, Message: errMsgSaveFailed}
}

// IsTargetUnwritable 判断错误链是否属于「目标不可写」（权限拒绝 / 只读文件系统）。
//
// 判据用**错误链**（`fs.ErrPermission` / `EACCES` / `EPERM` / `EROFS`），不是文案。
// 与 `IsBackendUnreachable` 分开：一个是「连不上」（502，可重试），一个是「连上了但不让写」
// （500，服务端存储配置问题，重试同样失败）。
func IsTargetUnwritable(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, fs.ErrPermission) {
		return true
	}
	for _, target := range []error{syscall.EACCES, syscall.EPERM, syscall.EROFS} {
		if errors.Is(err, target) {
			return true
		}
	}
	return false
}

// IsBackendUnreachable 判断错误链是否属于「后端连不上/超时」（而非本地 IO 或校验失败）。
//
// 判据用**错误链**而非文案匹配：`net.OpError` / `net.DNSError` / 上下文超时。
// WebDAV/S3 等后端把 HTTP 传输错误原样 `%w` 包装，所以 `errors.As` 能命中。
func IsBackendUnreachable(err error) bool {
	if _, ok := errors.AsType[*net.OpError](err); ok {
		return true
	}
	if _, ok := errors.AsType[*net.DNSError](err); ok {
		return true
	}
	// 注意：`context.Canceled` **不算**不可达（用户主动取消），保留 500 语义。
	return errors.Is(err, context.DeadlineExceeded)
}

// writeTargetExternalSettle 是 WriteTarget 的外部卷写（对照 writeExternalSettle：保留整流写 +
// 流式哈希 + Verify 校验 + 双账本结算，去掉去重/版本/台账——统一内核只管写）。
func (s *Service) writeTargetExternalSettle(ctx context.Context, logger *slog.Logger, owner, rel, remotePath string, input WriteTargetInput, route UploadRoute, src io.Reader) (WriteTargetResult, error) {
	// 外部卷/secretdata 写面与本地卷对齐：随上传 meta_extra 经 ctx 透传，由卷装饰器
	// （trusted.Wrap / secretdata）合并进 FileMeta.Extra。此前只在分块上传路径设置，
	// 普通 multipart 上传到外部卷会静默丢失 meta_extra。
	ctx = syncpkg.WithUploadMetaExtra(ctx, input.MetaExtra)
	prev := int64(0)
	if sz, ok, serr := route.Sink.Stat(ctx, rel); serr == nil && ok {
		prev = sz
	}
	if derr := route.Sink.MakeDir(ctx, path.Dir(rel)); derr != nil {
		route.Release()
		logger.ErrorContext(ctx, errMsgCreateDirFailed, "error", derr.Error(), "file_name", remotePath)
		return WriteTargetResult{}, dirCreateHTTPError(derr)
	}
	// **三摘要一次流过**（2026-12-03）：sha256（本仓权威）+ md5（baidupcs ETag 判据）
	// + 逐 4 MiB 块 md5（大对象 block_list 对账）。只算 sha256 时写后校验在 baidupcs 上
	// 只能比大小 ⇒ 同大小内容错被放过。
	dg := syncpkg.NewWriteDigest()
	passSrc, ferr := feedChecksumRewindable(src, dg.Writer())
	if ferr != nil {
		route.Release()
		return WriteTargetResult{}, &HTTPError{Status: http.StatusInternalServerError, Message: errMsgSaveFailed}
	}
	limitedSrc := limitReader(s.rt.bandwidthLimiter(), owner, passSrc)
	start := time.Now()
	if werr := route.Sink.WriteFile(ctx, rel, limitedSrc, input.ClientSize, input.Mtime); werr != nil {
		route.Release()
		// 统一错误映射（writeTargetError 是**唯一收口**）：能力边界 → 400、后端不可达 → 502、
		// 目标不可写 → 500+原因、封印 → 409。此前本分支直返 500「保存文件失败」⇒ 经统一内核
		// 写外部卷（S3/DAV/版本恢复/跨卷复制）丢失全部归类（#2285 只覆盖了两条漏网中的另外两条）。
		return WriteTargetResult{}, writeTargetError(logger, ctx, remotePath, false, werr)
	}
	shaHex, md5Hex, blockMD5s, _ := dg.Result()
	serverChecksum := shaHex
	if input.Verify && serverChecksum != input.ExpectedChecksum {
		_ = route.Sink.Remove(ctx, rel)
		route.Release()
		logger.WarnContext(ctx, "外部卷文件 SHA-256 校验失败", "server", serverChecksum, "client", input.ExpectedChecksum, "file_name", remotePath)
		return WriteTargetResult{}, &HTTPError{Status: http.StatusBadRequest, Message: errMsgChecksumMismatch}
	}
	// **写后校验目标内容**（不只是源流哈希，2026-12-03 回接）：不一致 ⇒ 删目标 + 失败，
	// 绝不交付坏数据。「无法低成本校验」不算失败（见 verifyWrittenTarget）。
	wd := writeDigest{SHA256: serverChecksum, MD5: md5Hex, BlockMD5s: blockMD5s, Size: input.ClientSize}
	if verr := s.verifyWrittenTargetBySink(ctx, route.Sink, rel, wd, logger); verr != nil {
		_ = route.Sink.Remove(ctx, rel)
		route.Release()
		logger.ErrorContext(ctx, "外部卷写后校验失败（已删除目标）", "rel", rel, "error", verr.Error())
		return WriteTargetResult{}, &HTTPError{Status: http.StatusInternalServerError, Message: errMsgSaveFailed}
	}
	if !input.NoQuota {
		route.Commit(prev, s.settleSize(route, owner, remotePath, input.ClientSize))
	}
	// 计量双账本（与本地卷写面 writeTargetSettleCommon 同源唯一实现）。
	s.recordUploadMetrics(input, owner, input.ClientSize)
	// **meta 跟随数据**（2026-12 用户裁定）：见 writeExternalMetaSidecar 的说明。
	// 本路径覆盖分块完成 / DAV / S3 等经统一内核写外部卷的场景。
	s.writeExternalMetaSidecar(ctx, logger, route.Sink, rel, serverChecksum, input.ClientSize, input.Mtime)
	logger.DebugContext(ctx, "外部卷写入成功", "file_name", remotePath, "size", input.ClientSize, "elapsed", time.Since(start))
	return WriteTargetResult{VolumeName: route.VolumeName, Checksum: serverChecksum, Size: input.ClientSize,
		Message: fmt.Sprintf("文件写入成功, size: %d", input.ClientSize)}, nil
}

// errArchiveExistsHTTPError 是 O_EXCL 同名已存在 → 409（对齐归档既有语义）。
var errArchiveExistsHTTPError = &HTTPError{Status: http.StatusConflict, Message: "归档文件已存在", Reason: reasonConflict}

// unsupportedOnVolumeHTTPError 把「卷能力边界」错误映射为 400（**唯一实现**，供
// `writeTargetError`——所有写面失败的**唯一收口**——调用：本地卷写、统一内核外部卷写、
// HTTP 上传的 sink 直写三条路径都经它归类）。
//
// 2026-12-11 真机：secretdata 不支持 0 字节文件，但映射起初只覆盖了一条路径 ⇒ 其余仍是
// 500「保存文件失败」，用户与运维都无从判断。
func unsupportedOnVolumeHTTPError(err error) *HTTPError {
	if !errors.Is(err, syncpkg.ErrUnsupported) {
		return nil
	}
	return &HTTPError{Status: http.StatusBadRequest, Message: errMsgUnsupportedOnVolume}
}

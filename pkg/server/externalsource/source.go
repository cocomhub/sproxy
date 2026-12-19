// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package externalsource

import (
	"context"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/cocomhub/sproxy/pkg/clustercred"
	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/files/meta"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/trusted"
)

// ExternalDownloadSource 是外部卷的服务端读取源（files.DownloadSource 实现，
// 2026-10-05 通用文件获取）：secretdata 加密卷（解密转发）与私密明文外部卷共用。
//
// Open 返回 RangeSeeker（把底层 FS 的 OpenRangeRead 适配为 io.ReadSeeker 喂
// http.ServeContent）：播放器 Range 请求只拉含目标区间的数据段——secretdata 走
// 块定位→blocklet 段解密（视频关键帧随机访问顶点），baidupcs 走 dlink Range GET。
// 底层无 RangeReader → NewRangeSeeker 报错，调用方退整流 200（零回归）。
type ExternalDownloadSource struct {
	fs      syncpkg.FS // 外部卷后端（SecretdataFS / StorageFS 等）
	rel     string     // 卷内相对路径
	size    int64      // 逻辑文件大小（Stat 已知）
	modTime time.Time  // 元信息 ModTime
	// checksum 是列表/定位条目已携带的明文 SHA-256（有则免读整块 meta）。
	checksum string
	// fileMeta 是可选的 FileMeta 读取器（装配层注入：fsys 为可信卷——secretdata
	// Provider 或 trusted.Wrap 装饰器——时非 nil）。Open 后包装 VerifyReadSeeker
	// 逐分块校验（下载路径比对 meta，异常 fail-closed——与本地卷同级的信任保证）。
	fileMeta func(ctx context.Context, rel string) (*meta.FileMeta, error)
	// metaOnce 保证**同一次下载请求**内 FileMeta 只读一次（Stat 与 Open 各需一次，
	// 而 sidecar 读不走缓存 ⇒ 省一次远端往返）。随本值（每次请求新建）一起丢弃，
	// 因此缓存到本次请求结束；`fileMeta` 为 nil 时永不填充。
	metaOnce  sync.Once
	metaValue *meta.FileMeta
	metaErr   error
}

// cachedFileMeta 是**请求内**的 sidecar 读取（首个调用者读、其后复用）。语义与直接调
// `s.fileMeta` 完全一致（含错误），只省重复远端往返——sidecar 的 `.meta` 形态被缓存
// 策略内置排除，每次 FileMeta 都是一次远端读（实测一次 /download 原本读两遍）。
func (s *ExternalDownloadSource) cachedFileMeta(ctx context.Context) (*meta.FileMeta, error) {
	if s.fileMeta == nil {
		return nil, nil
	}
	s.metaOnce.Do(func() {
		s.metaValue, s.metaErr = s.fileMeta(ctx, s.rel)
	})
	return s.metaValue, s.metaErr
}

// externalFileInfo 是 fs.FileInfo 的最小实现（size/modtime；供「不能下载目录」判定）。
type externalFileInfo struct {
	name    string
	size    int64
	modTime time.Time
}

func (f externalFileInfo) Name() string       { return f.name }
func (f externalFileInfo) Size() int64        { return f.size }
func (f externalFileInfo) Mode() fs.FileMode  { return 0o600 }
func (f externalFileInfo) ModTime() time.Time { return f.modTime }
func (f externalFileInfo) IsDir() bool        { return false }
func (f externalFileInfo) Sys() any           { return nil }

// Stat 实现 files.DownloadSource：返回文件元信息（size/modtime）。
func (s *ExternalDownloadSource) Stat(ctx context.Context) (fs.FileInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// 与 GetFileMetaInfo/下载校验同源：外部卷文件系统 mtime 往往是上传时刻，
	// FileMeta.MTime 才是客户端上传时声明的逻辑 mtime。Stat 也必须返回后者，
	// 否则客户端 stat 与 meta 读出的时间不一致。meta 缺失/损坏时回落 FS 时间。
	modTime := s.modTime
	if s.fileMeta != nil {
		// 轻量路径：卷实现 ChecksumProvider（secretdata/trusted）且条目已有 mtime ⇒ 该 mtime
		// 即逻辑 mtime（这些卷的 Stat 来自热字段），无需为 stat 读整块 meta（真机 ~600ms）。
		_, light := s.fs.(meta.ChecksumProvider)
		if !light || s.modTime.IsZero() || s.modTime.UnixNano() == 0 {
			if fm, ferr := s.cachedFileMeta(ctx); ferr == nil && fm != nil && fm.MTime != "" {
				if t, terr := time.Parse(time.RFC3339Nano, fm.MTime); terr == nil {
					modTime = t
				}
			}
		}
	}
	return externalFileInfo{name: s.rel, size: s.size, modTime: modTime}, nil
}

// exactRangeIntentMaxLen 是请求级精确读的最大长度：≤4MiB 的孤立单区间 Range
// 只读目标区间（不预取整块、不新建窗口 Part）；顺序相邻请求提升后放行缓存回填。
const exactRangeIntentMaxLen = int64(4 << 20)

// normalizeRangeIntent 在已知文件大小时补全开放区间长度，并确定 ExactRead：
// 只有非顺序提升且长度已知 ≤ exactRangeIntentMaxLen 的单区间请求才进入精确读。
func normalizeRangeIntent(ctx context.Context, size int64) context.Context {
	return normalizeRangeIntentLimit(ctx, size, exactRangeIntentMaxLen)
}

// normalizeRangeIntentLimit 同 normalizeRangeIntent，但可指定精确读的长度上界：
// `/download/chunk` 用 <4MiB（默认整块 4MiB 仍走缓存，与整文件 chunked 下载兼容；
// 小于 4MiB 的小分块孤立请求不被窗口放大）。
func normalizeRangeIntentLimit(ctx context.Context, size, maxExact int64) context.Context {
	in, ok := syncpkg.RangeIntentFrom(ctx)
	if !ok {
		return ctx
	}
	if in.Offset >= 0 && in.Length <= 0 && size >= in.Offset {
		in.Length = size - in.Offset
	}
	in.ExactRead = !in.PromoteCache && in.Length > 0 && in.Length <= maxExact
	return syncpkg.WithRangeIntent(ctx, in)
}

// Open 实现 files.DownloadSource：返回 RangeSeeker（io.ReadSeeker 适配 OpenRangeRead）。
// 底层无 RangeReader → 报错（调用方退整流 200）。
// 信任保证演进：fsys 为可信卷（装配层注入 fileMeta 读取器）→ 包装 VerifyReadSeeker
// 逐分块校验（下载比对 meta，静默损坏 fail-closed 不发损坏内容）。
func (s *ExternalDownloadSource) Open(ctx context.Context) (files.SeekReadCloser, error) {
	ctx = normalizeRangeIntent(ctx, s.size)
	seeker := s.newDownloadSeeker(ctx)
	if s.fileMeta != nil {
		if fm, ferr := s.cachedFileMeta(ctx); ferr == nil && fm != nil {
			// meta 缺失/读取失败 → 直通（不误报）；meta 可用 → 逐分块校验。
			// **SkipChunkAhead（2026-10-25 性能修复）**：外部卷读路径自带逐段校验
			// （secretdata：窗口密文 sha256 + 逐 blocklet GCM；trusted 装饰器：meta
			// 逐分块流式校验）—— 的「从分块中间起始回读整块」纯属
			// 冗余（实测 2.1GB / 4MiB 请求 × 72MB 块 = 18 倍放大）。保留流式 consume
			// 逐块校验与 EOF 总哈希校验（本包装器仍提供），只跳过回读式先验。
			v := meta.VerifyReadSeekerWithOpts(seeker, fm, meta.VerifyOpts{SkipChunkAhead: true})
			if vc, ok := v.(files.SeekReadCloser); ok {
				return vc, nil
			}
		} else if ferr != nil {
			// 可观测性（第 5 轮对抗评审 P1）：sidecar 缺失是升级后的预期状态（Debug），
			// 而**读失败/畸形**必须 Warn——否则运维无法区分「无校验能力」与「已校验」。
			if os.IsNotExist(ferr) {
				slog.Default().Debug("外部卷下载不经服务端校验（sidecar 缺失）", "path", s.rel)
			} else {
				slog.Default().Warn("外部卷 sidecar 读取失败，降级为不经服务端校验", "path", s.rel, "error", ferr.Error())
			}
		}
	}
	return seeker, nil
}

// OpenChunk 实现 files.ChunkSource：底层已有逐块校验的卷（ChecksumProvider：secretdata/
// trusted）分块读取不再包整文件 VerifyReadSeeker（否则每个 chunk 请求读一次整块 meta）。
// 其它卷回落到 Open（保持既有校验语义）。
func (s *ExternalDownloadSource) OpenChunk(ctx context.Context) (files.SeekReadCloser, error) {
	if _, ok := s.fs.(meta.ChecksumProvider); !ok {
		return s.Open(ctx)
	}
	ctx = normalizeRangeIntentLimit(ctx, s.size, exactRangeIntentMaxLen-1)
	// 分块接口携带请求长度时按长度取窗口：小分块/小 Range 不放大成 4MiB 窗口；
	// 未携带（内部/既有调用）保持固定 4MiB 窗口（零回归）。
	if n, ok := files.ChunkReadLengthFrom(ctx); ok {
		win := max(min(n, int64(4<<20)), 1)
		if rs, err := syncpkg.NewRangeSeekerWithHint(ctx, s.fs, s.rel, s.size, win); err == nil {
			return rs, nil
		}
	}
	return s.newSeeker(ctx), nil
}

// newDownloadSeeker 构造**窗口自适应**的 RangeSeeker（单文件 /download / Range 路径）：
// 首次/跳转后只取 256KiB（≤ 外部卷默认 blocklet 上限，用于小 Range/seek 不放大），
// 连续顺序读逐窗翻倍至 4MiB（顺序下载保持吞吐）。无 RangeReader 时退整流。
func (s *ExternalDownloadSource) newDownloadSeeker(ctx context.Context) files.SeekReadCloser {
	const (
		initial = int64(256 << 10)
		maxWin  = int64(4 << 20)
	)
	if rs, err := syncpkg.NewRangeSeekerAdaptive(ctx, s.fs, s.rel, s.size, initial, maxWin); err == nil {
		return rs
	}
	return syncpkg.NewStreamSeeker(ctx, s.fs, s.rel, s.size)
}

// newSeeker 构造固定 4MiB 窗口的 RangeSeeker（OpenChunk 分块下载路径）。
//
// **窗口对齐 maxRangeSpan（2026-10-24 实测优化）**：外部卷默认窗口 256KiB ⇒ 8MiB
// 的 /download/chunk 要串行重开 32 次窗口（每次 OpenRangeRead + 段定位 + 解密），
// 实测 chunk 中位 20s。提升到 4MiB（= 百度 CDN 单次 Range 上限，也是 blocklet
// 段跨度的自然上界）：8MiB chunk 只需 2 次窗口，本地 staging 命中时几乎无额外开销。
func (s *ExternalDownloadSource) newSeeker(ctx context.Context) files.SeekReadCloser {
	win := int64(4 << 20)
	if rs, err := syncpkg.NewRangeSeekerWithHint(ctx, s.fs, s.rel, s.size, win); err == nil {
		return rs
	}
	return syncpkg.NewStreamSeeker(ctx, s.fs, s.rel, s.size)
}

// Checksum 实现 files.ChecksumSource：经 meta.Provider 取**明文**整文件 SHA-256。
// secretdata 的 meta 置 `Original.SHA256` = 明文哈希（与客户端收到的解密字节一致）；
// trusted.Wrap 的 sidecar 记录值同语义。无 meta 能力/读取失败/无记录值 → ok=false
// （调用方保持旧行为：checksum 空，不伪造）。
func (s *ExternalDownloadSource) Checksum(ctx context.Context) (string, bool) {
	if s.checksum != "" {
		return s.checksum, true
	}
	if s.fileMeta == nil {
		return "", false
	}
	fm, err := s.cachedFileMeta(ctx)
	if err != nil || fm == nil || fm.TotalSHA256 == "" {
		return "", false
	}
	return fm.TotalSHA256, true
}

// _ 编译期断言：外部读取源实现可选 checksum 能力（Stat 据此填 checksum）。
var _ files.ChecksumSource = (*ExternalDownloadSource)(nil)
var _ files.ChunkSource = (*ExternalDownloadSource)(nil)

// NewExternalSource 构造服务端读取源（从 sync.Entry 元信息填充）。skipVerify=true
// （trusted_volume.skip_verify）时**不注入** meta 读取器 —— 外部卷下载与本地卷下载、
// 云转存读回同口径地尊重该开关（P3 对抗评审：此前外部卷下载无效）。
func NewExternalSource(fsys syncpkg.FS, rel string, e *syncpkg.Entry, skipVerify bool) *ExternalDownloadSource {
	var fm func(ctx context.Context, rel string) (*meta.FileMeta, error)
	if !skipVerify {
		// 装配层注入 FileMeta 读取器（fsys 为可信卷——secretdata Provider / trusted
		// Wrap 装饰器——时经 meta.Provider 探测）；无 meta 能力 → nil（直通）。此时该读路径
		// **不提供校验**（sidecar 缺失=零校验，读路径不重算 meta）。
		fm = fileMetaReaderFor(fsys)
	}
	return &ExternalDownloadSource{
		fs:       fsys,
		rel:      rel,
		size:     e.Size,
		modTime:  time.Unix(0, e.MTime),
		checksum: entrySHA256(e),
		fileMeta: fm,
	}
}

// entrySHA256 取条目携带的明文 SHA-256（只认 sha256；md5/etag 不冒充 checksum）。
func entrySHA256(e *syncpkg.Entry) string {
	if e == nil {
		return ""
	}
	if v := e.Checksums["sha256"]; v != "" {
		return v
	}
	if e.ChecksumType == "" || strings.EqualFold(e.ChecksumType, "sha256") {
		return e.Checksum
	}
	return ""
}

// fileMetaReaderFor 探测 fsys 的 meta 能力并返回 FileMeta 读取闭包（无能力 → nil）。
func fileMetaReaderFor(fsys syncpkg.FS) func(ctx context.Context, rel string) (*meta.FileMeta, error) {
	if pv, ok := fsys.(meta.Provider); ok {
		return pv.FileMeta
	}
	// trusted.Wrap 装饰器也实现 meta.Provider（FileMeta 读 sidecar）——上面断言已覆盖。
	return nil
}

// ResolveExternalDownload 解析外部卷的下载路径（2026-10-05 通用文件获取）。
//
// 现状 `/download` 链路（resolveDownloadPathDefault → locateForRead → volumeTenant
// → Set.Tenant）对外部卷（secretdata/baidupcs）恒 nil——它们没有 *storage.Root。
// 本函数在本地定位未命中后，遍历 owner 可见的外部卷（External 非 nil），对命中文件
// 分 A/B/C 态：
//
//   - A 态（secretdata 加密卷恒走）：服务端解密转发（source，RangeSeeker 喂 ServeContent）
//   - B 态（明文外部卷 && direct_link:true）：302 直链（dlink，流量不经服务端）；
//     dlink 定位失败 → 回落 A（graceful，不 500）
//   - C 态（明文外部卷 && 默认私密）：服务端转发（source）
//
// 返回 nil = 未命中任何外部卷（调用方走既有 404/回落默认租户语义）。
func (s *Service) ResolveExternalDownload(r *http.Request, owner, rel, filename, explicitVol string) *files.DownloadPath {
	candidates := s.ExternalCandidates(r, owner, explicitVol)
	// **集群出口环打破（2026-10-05）**：B 态 302 到出口自身时带 `egress_forward=1`，
	// 二次进入强制 A 态（服务端转发）——否则 DirectURL 无条件命中 → 无限 302 环。
	// 只收紧（强制转发），无提权面。
	forceForward := r.URL.Query().Get("egress_forward") == "1"
	// 域侧 rel 形如 user/<name>；剥桶后经 v.ResolveUserLocation + FSPath 统一计算最终键
	// （共享卷自动加 <owner>/ 前缀隔离，独享卷无前缀——评审 M3 + 用户裁定统一入口）。
	stripped := strings.TrimPrefix(rel, "user/")
	for _, v := range candidates {
		fsys, ownerKey, e, ok := s.resolveCandidateVolume(r, v, owner, stripped)
		if !ok {
			continue // 该候选不可用（无后端 / 路径无权 / 无此文件）→ 下一候选
		}
		// 命中卷：分 A/B/C 态 + 直连下载阈值。
		if resolved := s.resolveHitVolume(v, forceForward, fsys, r, ownerKey, filename, e); resolved != nil {
			return resolved
		}
	}
	return nil
}

// resolveCandidateVolume 解析单个候选卷的读视图与命中的 owner 键/条目（gocognit 收敛，
// 2026-10-23）：后端存在性 → FS 包装（Guard+Wrap）→ owner 键映射（唯一入口）→ egress
// 跨 owner 校验（评审 I2）→ Stat 命中判定。任一步失败返回 ok=false（调用方继续下一候选）。
func (s *Service) resolveCandidateVolume(r *http.Request, v volume.Volume, owner, stripped string) (syncpkg.FS, string, *syncpkg.Entry, bool) {
	be := s.volSet().ExternalFor(owner, v.Name)
	if be == nil {
		return nil, "", nil, false
	}
	raw := be.FS()
	if raw == nil {
		// 后端已登记但 FS 视图未就绪（nf 安全：Guard 恒非 nil，必须在 Wrap 前判裸 FS）。
		return nil, "", nil, false
	}
	fsys := trusted.Guard(trusted.Wrap(raw, s.trustedWrap()))
	// 键 = 用户可见路径经**唯一映射入口**（externalVolumeKey：ResolveUserLocation +
	// FSPath，恒 `<owner>/user/<rel>`）——与上传/删除/列举/转存同口径。
	ownerKey, kOK := s.externalVolumeKey(v, owner, stripped)
	if !kOK {
		// 路径非法（域侧已校验应不可达）或无权（candidates 已 ACL 过滤）——fail-closed。
		return nil, "", nil, false
	}
	// **评审 I2 修复（跨 owner 隔离）**：egress 卷代表凭证授的持有侧 owner——本地请求
	// owner 必须与 holder_owner 一致（否则任一本地 owner 可经出口卷跨 owner 越权读）。
	if !EgressOwnerMatch(v, owner) {
		return nil, "", nil, false // 不命中（404，不泄卷存在性）
	}
	e, err := fsys.Stat(r.Context(), ownerKey)
	if err != nil || e == nil || e.IsDir {
		return nil, "", nil, false // 该卷无此文件/目录
	}
	return fsys, ownerKey, e, true
}

// resolveHitVolume 解析「命中卷」的下载路径：先按 A/B/C 态（302 直链 / 服务端转发），
// 再尝试直连下载（direct_download 阈值内）。返回 nil = 该候选不提供路径（调用方继续下一候选）。
func (s *Service) resolveHitVolume(v volume.Volume, forceForward bool, fsys syncpkg.FS, r *http.Request, ownerKey, filename string, e *syncpkg.Entry) *files.DownloadPath {
	src := NewExternalSource(fsys, ownerKey, e, s.verifySkipped())
	return s.externalStateFor(v, forceForward, fsys, r, ownerKey, filename, src)
}

// EgressOwnerMatch 判定本地请求 owner 是否匹配 egress 卷的 holder_owner（评审 I2）：
// egress 卷代表凭证授的持有侧 owner，装配期强制 holder_owner 必填；非 egress 卷恒 true。
func EgressOwnerMatch(v volume.Volume, owner string) bool {
	if v.Type != clustercred.TypeEgress {
		return true
	}
	ho, _ := v.Extra["holder_owner"].(string)
	return strings.TrimSpace(ho) == owner
}

// EgressVisibleView 过滤 owner 可见卷视图：egress 卷**仅对 holder_owner 可见**（评审/
// 用户裁定可见性）——非 holder_owner 的普通用户不可见（连卷名/存在性都不泄露；数据面
// 已由 EgressOwnerMatch 堵 404）。holder_owner（凭证授的已授权者）可见并可访问已授权
// 内容（管理员视角 = 凭证 scope 内）。
func EgressVisibleView(view []volume.Volume, owner string) []volume.Volume {
	filtered := view[:0]
	for _, v := range view {
		if EgressOwnerMatch(v, owner) {
			filtered = append(filtered, v)
		}
	}
	return filtered
}

// externalStateFor 分 A/B/C 态（gocognit 收敛）：私密/egress_forward → A 态服务端转发；
// 明文未私密 → B 态 302 直链（失败回落 A）；返回 nil = 未命中（调用方继续下一候选）。
func (s *Service) externalStateFor(v volume.Volume, forceForward bool, fsys syncpkg.FS, r *http.Request, ownerKey, filename string, src files.DownloadSource) *files.DownloadPath {
	// C4 修复（P0，完整性承诺）：302 直链让客户端直接从后端取字节、绕过本服务端的
	// `VerifyReadSeeker` ⇒ 仅当**本服务端不承诺完整性**时才允许：
	//   ① 显式 `trusted_volume.skip_verify`（可观测地放弃校验）；
	//   ② **出口卷**（`clustercred.TypeEgress`）：其 302 指向出口节点自身，二次进入由
	//      `egress_forward=1` 强制 A 态 → 校验仍在服务端（出口侧）完成，未绕过承诺。
	// 其余情形（默认校验开启的普通外部卷）强制 A 态服务端转发；被抑制的直链显式告警一次
	// （禁静默降级：安全开关生效状态必须可观测）。
	directAllowed := s.verifySkipped() || v.Type == clustercred.TypeEgress
	if s.isPrivateVolume(v) || forceForward || !directAllowed {
		if !s.isPrivateVolume(v) && !forceForward && !directAllowed {
			s.warnDirectLinkSuppressed(v.Name)
		}
		// A/C 态：服务端转发（解密/整流）。filename 用用户原始名（无 user/ 前缀）。
		return &files.DownloadPath{Filename: filename, VolumeName: v.Name, Rel: ownerKey, Source: src}
	}
	// B 态：明文外部卷未私密 → 尝试 302 直链；失败回落服务端转发。
	//
	// **能力断言必须先判 nil**（2026-12-13 修）：`AssertDirectURL` 在 FS 未实现
	// `DirectURLProvider` 时返回 nil（契约），直接调方法会 nil-pointer panic ⇒ 外部卷下载 500。
	if prov := syncpkg.AssertDirectURL(fsys); prov != nil {
		d, ok, derr := prov.DirectURL(r.Context(), ownerKey)
		if derr != nil || !ok || d == "" {
			// 直链不可得（adapter 不支持 / 定位失败）：回落服务端转发，绝不半截 302。
			return &files.DownloadPath{Filename: filename, VolumeName: v.Name, Rel: ownerKey, Source: src}
		}
		// 直链与 source 并存：Download 走 302；Stat 经 source 回元信息。
		return &files.DownloadPath{Filename: filename, VolumeName: v.Name, Rel: ownerKey, RedirectURL: d, Source: src}
	}
	// 无直链能力：回落服务端转发。
	return &files.DownloadPath{Filename: filename, VolumeName: v.Name, Rel: ownerKey, Source: src}
}

// warnDirectLinkSuppressed 对「配置了 direct_link 但因完整性承诺被强制服务端转发」的卷
// 告警一次（每卷一次，避免按请求刷屏）：运维必须能看到「直链未生效」而非静默降级。
func (s *Service) warnDirectLinkSuppressed(volName string) {
	if _, loaded := s.directLinkWarned.LoadOrStore(volName, struct{}{}); loaded {
		return
	}
	s.logger().Warn("外部卷 direct_link 被抑制：服务端完整性校验开启，改为服务端转发", "volume", volName,
		"hint", "如需 302 直链（放弃服务端校验）请显式设置 trusted_volume.skip_verify=true")
}

// ExternalCandidates 返回 owner 可见的外部卷候选（External 非 nil；显式卷只取指定卷）。
//
// **ACL（评审 I2 修复，2026-10-05）**：显式 ?volume= 分支同样校验 v.Authorize(owner)
// ——不在 owner 视图的卷不命中（404，fail-closed 不泄卷存在性），与本地卷 locateForRead
// 显式分支语义一致。此前仅查 ByName+External 会允许未授权 owner 经 ?volume= 读外部卷。
func (s *Service) ExternalCandidates(r *http.Request, owner, explicitVol string) []volume.Volume {
	if s.volSet() == nil {
		return nil
	}
	if explicitVol != "" {
		v, ok := s.volSet().ByNameFor(owner, explicitVol)
		if !ok || s.volSet().ExternalFor(owner, explicitVol) == nil {
			return nil
		}
		if !v.Authorize(owner) {
			return nil
		}
		return []volume.Volume{v}
	}
	var out []volume.Volume
	for _, v := range s.volSet().All() {
		if !v.Authorize(owner) {
			continue
		}
		if s.volSet().ExternalFor(owner, v.Name) == nil {
			continue
		}
		out = append(out, v)
	}
	return out
}

// NewForTest 按字段直接构造（**仅供测试**：装配层测试需要注入自定义 fileMeta 读取器
// 或构造非法 rel 以验证错误路径；生产代码一律走 NewExternalSource）。
//
// 为什么提供它（而不是导出私有字段）：字段 `fileMeta` / `metaOnce` 的语义是
// 「本请求内只读一次」，导出会让外部随意改写破坏该不变量。测试构造器把这个能力
// 限制在一个明确的入口上，且名字已声明用途。
func NewForTest(fsys syncpkg.FS, rel string, size int64, modTime time.Time,
	fileMeta func(ctx context.Context, rel string) (*meta.FileMeta, error)) *ExternalDownloadSource {
	return &ExternalDownloadSource{
		fs:       fsys,
		rel:      rel,
		size:     size,
		modTime:  modTime,
		fileMeta: fileMeta,
	}
}

// HasFileMeta 报告是否注入了 FileMeta 读取器（测试与诊断用）。
func (s *ExternalDownloadSource) HasFileMeta() bool { return s.fileMeta != nil }

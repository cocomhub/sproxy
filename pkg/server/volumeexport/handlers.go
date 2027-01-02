// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumeexport

// volume_export.go 实现卷备份/导出（roadmap 11.3-② / docs/archive/2026-09-24-volume-export.md）：
//
//   - GET /api/volumes/export?volume=<name> → `application/x-tar` 流式响应：逐文件写
//     `user/<rel>` 条目（流式边读边写，不整卷入内存），末尾 append `manifest.json`
//     （每条目相对路径 + SHA-256 + size + mtime + 台账 checksum 交叉校验）；
//   - POST /api/volumes/import?volume=<name>[&overwrite=true]（body = tar 流）→ 逐条目
//     解包 → 复用既有写路径（ValidateFilePath 校验 + 配额 Reserve + 写后 checksum 登记
//     ——不 bypass 台账），manifest 校验每条目 checksum 一致才落盘（不一致 → 该条目标记
//     失败并跳过，报告列出）。
//
// 权限：导出 = 读卷（fileRouteRead）；导入 = 写卷 + 配额（fileRoute）。导入覆盖需显式
// `overwrite=true`（同名已存在且未显式覆盖 → 跳过 + 报告，防误覆盖）。
//
// 错误处理（设计文档）：
//   - 导出中卷文件被修改/删除 → 该条目记 warning 继续（宽松快照语义；strict=true 才中止）；
//   - 导入 tar 损坏/条目路径穿越（ValidateFilePath 拒绝）→ 该条目跳过 + 报告（绝不写卷外）；
//   - 配额不足 → 该条目跳过 + 报告（不半卷提交）；
//   - 导入半途失败 → 已写入条目保留（可重跑，幂等：同名覆盖需显式 overwrite）。

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/cocomhub/sproxy/internal/httpx"
	"github.com/cocomhub/sproxy/internal/iocopy"
	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/checksum"
	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/pathguard"
	"github.com/cocomhub/sproxy/pkg/rootfs"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/volume"
)

// ManifestEntry 是导出 tar 尾部 manifest.json 的单个条目。
type ManifestEntry struct {
	Path     string `json:"path"`             // 租户根相对路径（user/<rel>）
	Size     int64  `json:"size"`             // 文件大小
	MTime    int64  `json:"mtime"`            // 修改时间（UnixNano）
	Checksum string `json:"checksum"`         // 实时重算的 SHA-256
	Ledger   string `json:"ledger,omitempty"` // 台账登记的 SHA-256（交叉校验；空 = 台账无）
}

// Manifest 是导出 tar 尾部的清单结构。
type Manifest struct {
	Volume string          `json:"volume"` // 源卷名（空 = 无卷语义）
	Files  []ManifestEntry `json:"files"`
	Warn   []string        `json:"warnings,omitempty"` // 导出中源文件被修改/删除的 warning
}

// ImportResult 是 POST /api/volumes/import 的响应体。
type ImportResult struct {
	Success  bool     `json:"success"`
	Message  string   `json:"message"`
	Imported int      `json:"imported"`
	Skipped  int      `json:"skipped"` // 已存在未覆盖 / 配额不足 / 路径非法 / checksum 不符
	Failed   int      `json:"failed"`  // 单条写盘失败
	Errors   []string `json:"errors,omitempty"`
}

// volumeExportSource 是导出枚举出的单文件（用户相对路径 → 卷内位置）。
type volumeExportSource struct {
	relName string // 用户相对路径（不含 user/ 前缀，tar 条目 = "user/"+relName）
	size    int64
	mtime   time.Time
	root    *storage.Root // 实际所在卷租户根
	volName string        // 卷名（卷维度台账读取用；空 = 未知，回落旧无卷键）
	rel     string        // 租户根相对路径（user/<relName>）
}

// volumeExportWritten 是已成功写入 tar 的条目及其摘要（manifest 只列实际写入项；
// checksum 在流式写入 tar 的同时计算，保证与 tar 字节一致）。
type volumeExportWritten struct {
	src   volumeExportSource
	entry ManifestEntry
}

// exportVolumeHandler 处理 GET /api/volumes/export?volume=<name>[&strict=true]。
//
// 流式语义：枚举 owner 卷视图内（或指定卷）user 桶全部文件（递归）→ 逐文件 tar 写入
// （边读边写，不整卷入内存）→ 写完 append manifest.json → 200 `application/x-tar`。
// 导出中单文件被并发修改/删除 → 该条目记 warning（宽松）或 400 中止（strict=true）。
func (s *Service) HandleExport(w http.ResponseWriter, r *http.Request) {
	if s == nil {
		sendJSON(w, resp{Success: false, Message: msgExportUnavailable}, http.StatusServiceUnavailable)
		return
	}
	owner := storage.NormalizeOwner(authn.ActorFrom(r.Context()))
	explicitVol := r.URL.Query().Get("volume")
	strict := r.URL.Query().Get("strict") == "true"

	sources, err := s.ListSources(owner, explicitVol)
	if err != nil {
		// 客户端错误与服务器故障必须分开：卷不存在/无权访问是同仓其它入口的 403
		// （backup_api / files_service 路由解析），不该报成 500（E2E 实测曾 500）。
		if errors.Is(err, errVolumeNotAllowed) {
			sendJSON(w, resp{Success: false, Message: msgVolumeNotAllowed}, http.StatusForbidden)
			return
		}
		s.logger.Error("导出卷：枚举失败", "volume", explicitVol, "error", err)
		sendJSON(w, resp{Success: false, Message: "读取卷文件失败"}, http.StatusInternalServerError)
		return
	}

	// 目标卷名（manifest 标注；显式卷 = 该卷名；自动视图 = 默认卷名）。
	volName := s.resolveVolName(explicitVol)

	w.Header().Set(httpx.HeaderContentType, "application/x-tar")
	// 走**唯一实现** `formatContentDisposition`（RFC 6266 + RFC 5987）：手写 `filename="…"`
	// 遇到名字里的 `"` 会提前截断参数（`safeManifestName` 已把不安全字符换成 `_`，这里是
	// 第二道防线）；非 ASCII 也能正确编码。
	w.Header().Set(httpx.HeaderContentDisposition,
		httpx.ContentDisposition(fmt.Sprintf("volume-%s-%d.tar", SafeManifestName(volName), time.Now().Unix())))
	w.WriteHeader(http.StatusOK)

	tw := tar.NewWriter(w)
	written, warnings, werr := s.writeEntries(r.Context(), tw, sources, strict)
	if werr != nil {
		_ = tw.Close()
		return
	}

	// 尾部 manifest.json（每一条目相对路径 + SHA-256 + size + mtime + 台账交叉校验）。
	mf := s.buildManifest(owner, written, volName)
	mf.Warn = warnings
	writeExportManifest(tw, mf)
	_ = tw.Close()

	s.audit(r.Context(), Record{
		Action: "volume_export", ObjectType: "volume", Object: volName,
		Result: ResultSuccess, Detail: fmt.Sprintf("files=%d strict=%v", len(mf.Files), strict),
	})
}

// resolveExportVolName 解析导出目标卷名（显式卷 = 该卷名；空 = 默认卷名）。
func (s *Service) resolveVolName(explicitVol string) string {
	volName := explicitVol
	if volName == "" && s.set() != nil {
		volName = s.set().Default().Name
	}
	return volName
}

// writeExportEntries 逐文件写入 tar 条目（strict=false 时失败记 warning 继续；
// strict=true 时首个条目失败即中止并返回错误）。
func (s *Service) writeEntries(ctx context.Context, tw *tar.Writer, sources []volumeExportSource, strict bool) ([]volumeExportWritten, []string, error) {
	var written []volumeExportWritten
	var warnings []string
	for _, sv := range sources {
		entry, err := s.writeEntry(ctx, tw, sv)
		if err != nil {
			// 只有「打开/stat 源失败」可在宽松模式跳过（尚未写 header，tar 流仍完好）；
			// 一旦写 header/内容失败，tar 流已不可恢复，必须中止（否则返回 200 + 残缺 tar）。
			if strict || errors.Is(err, errExportStreamBroken) {
				s.logger.Warn("导出卷：中止", "file", sv.relName, "error", err)
				return written, warnings, err
			}
			warnings = append(warnings, fmt.Sprintf("%s: %v", sv.relName, err))
			continue
		}
		written = append(written, volumeExportWritten{src: sv, entry: entry})
	}
	return written, warnings, nil
}

// buildExportManifest 构造导出 manifest（含台账交叉校验）。strict=true 且单文件读失败时
// 返回错误（调用方中止导出）。
func (s *Service) buildManifest(owner string, written []volumeExportWritten, volName string) Manifest {
	mf := Manifest{Volume: volName}
	ledger := s.checksums(owner)
	for _, w := range written {
		entry := w.entry
		if ledger != nil {
			if v, ok := ledgerGetVolume(ledger, w.src.volName, entry.Path); ok {
				entry.Ledger = v
			}
		}
		mf.Files = append(mf.Files, entry)
	}
	return mf
}

// writeExportManifest 把 manifest.json 条目写入 tar 末尾（序列化失败时静默跳过）。
func writeExportManifest(tw *tar.Writer, mf Manifest) {
	raw, merr := json.MarshalIndent(mf, "", "  ")
	if merr != nil {
		return
	}
	_ = tw.WriteHeader(&tar.Header{Name: "manifest.json", Mode: 0o644, Size: int64(len(raw))})
	_, _ = tw.Write(raw)
}

// safeManifestName 把卷名归一为 Content-Disposition 可安全使用的文件名（空 → "default"）。
func SafeManifestName(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return "default"
	}
	// 额外把 `"` 与控制字符换成 `_`：名字进入 `Content-Disposition` 的文件名部分，
	// 引号会提前截断参数值（`ValidSegmentName` 已拒绝这些字符，此处是纵深防御）。
	replacer := strings.NewReplacer("/", "_", "\\", "_", ":", "_", " ", "_", "\"", "_")
	name = replacer.Replace(name)
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return '_'
		}
		return r
	}, name)
}

// listVolumeExportSources 枚举 owner 卷视图内（或指定卷）user 桶全部文件（递归）。
// 返回按 relName 排序的源列表。仅本地卷（storage.Root 非 nil）可导出；外部卷无本地根 → 错误。
// errVolumeNotAllowed 是「指定卷不存在或无权限」的哨兵错误：调用方据此返回 403
// （客户端错误），而不是 500（服务端故障）。
var errVolumeNotAllowed = errors.New(msgVolumeNotAllowed)

// errExportStreamBroken 表示 tar 流已进入条目内容写入阶段后失败（短读/读错/ctx 取消）：
// tar.Writer 处于未写满状态，无法再追加后续条目或 manifest，调用方必须中止导出（严格模式与非严格模式同）。
var errExportStreamBroken = errors.New("volumeexport: tar 流已损坏")

func (s *Service) ListSources(owner, explicitVol string) ([]volumeExportSource, error) {
	// 注意：**不能**在此对 `s.set() == nil` 提前返回 —— 无卷语义的旧装配路径
	// （globalRoot + tenants，无 volSet）走下面的 default 分支，是合法装配。
	if s == nil {
		return nil, errNotWired
	}
	switch {
	case explicitVol != "":
		if s.set() == nil {
			return nil, errVolumeNotAllowed
		}
		v, ok := s.set().ByNameFor(owner, explicitVol)
		if !ok || !v.Authorize(owner) {
			return nil, errVolumeNotAllowed
		}
		return s.walkVolumes([]volume.Volume{v}, owner)
	case s.set() != nil:
		return s.walkVolumes(volume.AllowedVolumes(s.set().All(), owner), owner)
	default:
		// 无卷语义（旧装配路径）：唯一根 = 默认租户。
		tnt := s.ownerTenant(owner)
		if tnt == nil || tnt.Root() == nil {
			return nil, fmt.Errorf("租户不可用")
		}
		return s.walkUserFiles("", tnt.Root(), owner)
	}
}

// walkExportVolumes 逐个卷枚举 user 桶文件（外部卷无本地根则跳过），合并后按 relName 排序。
func (s *Service) walkVolumes(vols []volume.Volume, owner string) ([]volumeExportSource, error) {
	if len(vols) == 0 {
		return nil, nil
	}
	var out []volumeExportSource
	for _, v := range vols {
		tnt := s.tenant(v.Name, owner)
		if tnt == nil || tnt.Root() == nil {
			continue // 外部卷无本地根：跳过（不导）
		}
		srcs, err := s.walkUserFiles(v.Name, tnt.Root(), owner)
		if err != nil {
			return nil, err
		}
		out = append(out, srcs...)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].relName < out[j].relName })
	return out, nil
}

// volumeUserWalker 遍历单个卷租户 user 桶目录（递归），收集 volumeExportSource 列表。
// RelName / VolName / Size 是 volumeExportSource 的只读访问器（跨包测试用）。
func (v volumeExportSource) RelName() string { return v.relName }
func (v volumeExportSource) VolName() string { return v.volName }
func (v volumeExportSource) Size() int64     { return v.size }

type volumeUserWalker struct {
	root    *storage.Root
	volName string
	out     []volumeExportSource
}

// walkVolumeUserFiles 递归列出卷租户 user 桶下全部文件。
func (s *Service) walkUserFiles(volName string, root *storage.Root, owner string) ([]volumeExportSource, error) {
	w := &volumeUserWalker{root: root, volName: volName}
	if err := w.walk("user", 0); err != nil {
		return nil, err
	}
	return w.out, nil
}

// walk 递归遍历 user 桶目录（深度上界防符号链接环），把文件条目收集到 out。
func (w *volumeUserWalker) walk(rel string, depth int) error {
	if depth > 100 {
		return fmt.Errorf("目录深度超过限制: %s", rel)
	}
	entries, err := w.root.ReadDir(rel)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	for _, e := range entries {
		childRel := filepath.ToSlash(filepath.Join(rel, e.Name()))
		if e.IsDir() {
			if err := w.walk(childRel, depth+1); err != nil {
				return err
			}
			continue
		}
		w.addFile(childRel, e)
	}
	return nil
}

// addFile 把单个文件条目加入 out（stat 失败/非 user/ 前缀则忽略）。
func (w *volumeUserWalker) addFile(childRel string, e os.DirEntry) {
	info, ierr := e.Info()
	if ierr != nil {
		return // 单条目 stat 失败跳过（尽力而为）
	}
	relName, ok := strings.CutPrefix(childRel, "user/")
	if !ok {
		return
	}
	w.out = append(w.out, volumeExportSource{relName: relName, size: info.Size(), mtime: info.ModTime(), root: w.root, volName: w.volName, rel: childRel})
}

// writeVolumeExportEntry 把单个文件以 user/<relName> 条目写入 tar（流式边读边写）。
// 源在写前被并发删除/修改导致 Open 失败 → 返回错误（调用方按宽松/严格处置）。
func (s *Service) writeEntry(ctx context.Context, tw *tar.Writer, src volumeExportSource) (ManifestEntry, error) {
	f, err := rootfs.OpenUserVisibleRead(src.root, src.rel)
	if err != nil {
		return ManifestEntry{}, err
	}
	defer func() { _ = f.Close() }()
	stater, ok := f.(interface{ Stat() (os.FileInfo, error) })
	if !ok {
		return ManifestEntry{}, fmt.Errorf("导出句柄不支持 Stat: %T", f)
	}
	info, serr := stater.Stat()
	if serr != nil {
		return ManifestEntry{}, serr
	}
	if err := tw.WriteHeader(&tar.Header{
		Name:    "user/" + filepath.ToSlash(src.relName),
		Mode:    0o644,
		Size:    info.Size(),
		ModTime: info.ModTime(),
	}); err != nil {
		return ManifestEntry{}, fmt.Errorf("%w: 写 tar header 失败: %v", errExportStreamBroken, err)
	}
	// 单次流式写入：checksum/size 直接来自实际写入 tar 的字节（限长到 header size，
	// 防止读期间文件增长导致 tar 溢出；短读则报错不写 manifest）。不再在写完后二次重读
	// 源文件——那会与 tar 内容不一致（并发修改）且漏记实际未写入的条目。
	h := sha256.New()
	limited := io.LimitReader(f, info.Size())
	n, cerr := iocopy.CopyWithContext(ctx, tw, io.TeeReader(limited, h))
	if cerr != nil {
		return ManifestEntry{}, fmt.Errorf("%w: 写入内容失败: %v", errExportStreamBroken, cerr)
	}
	if n != info.Size() {
		return ManifestEntry{}, fmt.Errorf("%w: 文件在导出中被截断（期望 %d 字节，实际 %d）", errExportStreamBroken, info.Size(), n)
	}
	return ManifestEntry{
		Path:     filepath.ToSlash(src.rel),
		Size:     n,
		MTime:    info.ModTime().UnixNano(),
		Checksum: hex.EncodeToString(h.Sum(nil)),
	}, nil
}

// importVolumeHandler 处理 POST /api/volumes/import?volume=<name>[&overwrite=true]。
//
// 数据流：解 tar → 先读尾部 manifest.json（存在时先校验每条目 checksum）→ 逐文件条目
// 解包 → ValidateFilePath 校验（拒绝 .. / 绝对路径）→ 配额 Reserve（不足 → 跳过 + 报告）
// → 同名已存在且未显式 overwrite → 跳过 + 报告 → 写盘（复用既有写路径 WriteFile：
// 原子写 + checksum 门禁 + 台账登记，不 bypass 台账）→ 落盘后重算 checksum 与 manifest
// 比对，不符 → 该条目标记失败并跳过。
func (s *Service) HandleImport(w http.ResponseWriter, r *http.Request) {
	if s == nil {
		sendJSON(w, resp{Success: false, Message: msgExportUnavailable}, http.StatusServiceUnavailable)
		return
	}
	owner := storage.NormalizeOwner(authn.ActorFrom(r.Context()))
	explicitVol := r.URL.Query().Get("volume")
	overwrite := r.URL.Query().Get("overwrite") == "true"
	// 显式卷的 ACL/存在性预检（与导出 ListSources 同口径）：在读取/暂存请求体之前拒绝
	// 未知/无权卷，避免先把整份 tar spool 到临时目录再逐条 WriteFile 失败。
	if explicitVol != "" && !s.importVolumeAllowed(owner, explicitVol) {
		sendJSON(w, resp{Success: false, Message: msgVolumeNotAllowed}, http.StatusForbidden)
		return
	}

	res := ImportResult{Success: true, Message: "导入完成"}

	// 先扫一遍收集 manifest.json（tar 条目可能乱序；manifest 通常尾部）。
	// 普通文件条目落临时目录（spool），不整批驻留内存；结束统一清理。
	spoolDir, serr := os.MkdirTemp("", "sproxy-import-*")
	if serr != nil {
		sendJSON(w, ImportResult{Success: false, Message: "导入暂存目录创建失败"}, http.StatusInternalServerError)
		return
	}
	defer func() { _ = os.RemoveAll(spoolDir) }()
	manifestRaw, pending, scanErrs, manifestErr := collectImportEntries(tar.NewReader(r.Body), spoolDir)
	res.Failed += len(scanErrs)
	res.Errors = append(res.Errors, scanErrs...)

	// 解析 manifest（缺失 = 无清单，仍可恢复内容；有清单则校验）。
	// 清单**存在但读取/解析失败** ⇒ fail-closed 拒绝整批导入：不得降级成「无清单」跳过完整性校验。
	if manifestErr != nil {
		s.rejectMalformedManifest(w, r, explicitVol, overwrite, &res, pending, fmt.Errorf("manifest 读取失败: %w", manifestErr))
		return
	}
	manifest, haveManifest, merr := parseImportManifest(manifestRaw)
	if merr != nil {
		s.rejectMalformedManifest(w, r, explicitVol, overwrite, &res, pending, merr)
		return
	}
	manifestCS, manifestSize := manifestIndex(manifest)
	manifestMT := manifestMTimeIndex(manifest)

	for _, p := range pending {
		ic := &importEntryCtx{
			r: r, owner: owner, explicitVol: explicitVol, overwrite: overwrite,
			name: p.name, blob: p.blob, mtime: p.mtime,
			haveManifest: haveManifest, manifestCS: manifestCS, manifestSize: manifestSize, manifestMT: manifestMT,
			res: &res,
		}
		if err := s.importOneFile(ic); err != nil {
			res.Failed++
			res.Errors = append(res.Errors, fmt.Sprintf("%s: %v", p.name, err))
		}
	}

	// 审计 object 必须是可读的卷标识：未指定 `volume` 参数时导入落在**默认卷**，
	// 留空会让「导入到了哪个卷」无从判断 ✗ ⇒ 显式标注 (default)。
	importVol := explicitVol
	if importVol == "" {
		importVol = "(default)"
	}
	s.audit(r.Context(), Record{
		Action: "volume_import", ObjectType: "volume", Object: importVol,
		Result: ResultSuccess, Detail: fmt.Sprintf("imported=%d skipped=%d failed=%d overwrite=%v", res.Imported, res.Skipped, res.Failed, overwrite),
	})
	sendJSON(w, res, http.StatusOK)
}

// rejectMalformedManifest 在导入请求携带的 manifest.json 无法解析时 fail-closed：
// 不写任何文件，逐条记失败并审计（result=error），避免把「有清单」静默降级为「无清单」。
func (s *Service) rejectMalformedManifest(w http.ResponseWriter, r *http.Request, explicitVol string,
	overwrite bool, res *ImportResult, pending []importPendingEntry, merr error) {
	res.Success = false
	res.Message = "导入失败：manifest 解析失败"
	res.Failed += 1 + len(pending)
	res.Errors = append(res.Errors, merr.Error())
	for _, p := range pending {
		res.Errors = append(res.Errors, fmt.Sprintf("%s: 拒绝导入（manifest 无法解析）", p.name))
	}
	importVol := explicitVol
	if importVol == "" {
		importVol = "(default)"
	}
	s.audit(r.Context(), Record{
		Action: "volume_import", ObjectType: "volume", Object: importVol,
		Result: ResultError,
		Detail: fmt.Sprintf("imported=0 skipped=%d failed=%d overwrite=%v manifest=parse_failed",
			res.Skipped, res.Failed, overwrite),
	})
	sendJSON(w, res, http.StatusOK)
}

// importVolumeAllowed 判断显式目标卷是否存在于 owner 视图且 ACL 放行（导出同口径）。
func (s *Service) importVolumeAllowed(owner, name string) bool {
	if s == nil || s.set() == nil {
		return false
	}
	v, ok := s.set().ByNameFor(owner, name)
	return ok && v.Authorize(owner)
}

// maxImportEntryBytes 是导入单条目上限（超过拒绝，不截断；内容流式落 spool 磁盘）。
const maxImportEntryBytes int64 = 1 << 30

// maxImportManifestBytes 是 manifest.json 独立上限（解析前整段读入内存，不能沿用 1GiB
// 条目上限——恶意 tar 声明 1GiB manifest 可直接耗尽内存）。
const maxImportManifestBytes int64 = 64 << 20

// importBlob 是导入条目在临时目录中的落盘内容（流式校验/写盘时按需重开）。
type importBlob struct {
	path string
	size int64
}

func (b importBlob) open() (*os.File, error) { return os.Open(b.path) }

func (b importBlob) checksum() (string, error) {
	f, err := b.open()
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	return checksum.Reader(f)
}

// importPendingEntry 是导入扫描阶段暂存的单个 tar 文件条目。
type importPendingEntry struct {
	name  string
	blob  importBlob
	mtime int64
}

// collectImportEntries 先扫一遍 tar 流：收集 manifest.json 原始字节与全部普通文件条目到
// pending（条目内容流式落 spool 临时文件，不驻留内存）。返回 (manifestRaw, pending,
// 扫描阶段错误列表)；tar 损坏即中止扫描（返回已收集部分）。
func collectImportEntries(tr *tar.Reader, spoolDir string) (manifestRaw []byte, pending []importPendingEntry, scanErrs []string, manifestErr error) {
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			scanErrs = append(scanErrs, fmt.Sprintf("tar 损坏: %v", err))
			break
		}
		if hdr.Typeflag != tar.TypeReg {
			continue // 目录/符号链接等非普通文件条目忽略
		}
		raw, entry, serr := scanImportEntry(tr, hdr, spoolDir)
		if serr != nil {
			scanErrs = append(scanErrs, fmt.Sprintf("条目 %s 处理失败: %v", hdr.Name, serr))
			if hdr.Name == "manifest.json" {
				manifestErr = serr
			}
			continue
		}
		if entry != nil {
			pending = append(pending, *entry)
		} else {
			manifestRaw = raw
		}
	}
	return manifestRaw, pending, scanErrs, manifestErr
}

// scanImportEntry 处理单个普通条目：manifest.json 读入内存（尾部清单需先解析），
// 其余条目流式落 spool 文件。非 manifest 返回 raw=nil、entry!=nil；manifest 返回 raw、
// entry=nil。
func scanImportEntry(tr *tar.Reader, hdr *tar.Header, spoolDir string) ([]byte, *importPendingEntry, error) {
	if hdr.Name == "manifest.json" {
		raw, err := readImportManifest(tr, hdr.Size)
		return raw, nil, err
	}
	blob, err := spoolImportEntry(tr, hdr.Size, spoolDir)
	if err != nil {
		return nil, nil, err
	}
	mtime := int64(0)
	if !hdr.ModTime.IsZero() {
		mtime = hdr.ModTime.UnixNano()
	}
	return nil, &importPendingEntry{name: hdr.Name, blob: blob, mtime: mtime}, nil
}

// readImportManifest 读取 manifest.json 原始字节（独立 64MiB 内存上限，不静默截断）。
func readImportManifest(tr *tar.Reader, size int64) ([]byte, error) {
	if size < 0 || size > maxImportManifestBytes {
		return nil, fmt.Errorf("manifest.json 大小 %d 超过上限 %d 字节", size, maxImportManifestBytes)
	}
	data, err := io.ReadAll(io.LimitReader(tr, size))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) != size {
		return nil, fmt.Errorf("条目数据不完整: 期望 %d 字节，实际 %d", size, len(data))
	}
	return data, nil
}

// spoolImportEntry 把单个 tar 条目流式写入 spoolDir 临时文件；超限直接拒绝（不截断），
// 失败清理残文件。
func spoolImportEntry(src io.Reader, size int64, spoolDir string) (importBlob, error) {
	if size < 0 || size > maxImportEntryBytes {
		return importBlob{}, fmt.Errorf("条目大小 %d 超过单文件上限 %d 字节", size, maxImportEntryBytes)
	}
	f, err := os.CreateTemp(spoolDir, "entry-*")
	if err != nil {
		return importBlob{}, fmt.Errorf("创建临时文件失败: %w", err)
	}
	path := f.Name()
	n, copyErr := io.Copy(f, io.LimitReader(src, size))
	closeErr := f.Close()
	if copyErr != nil {
		_ = os.Remove(path)
		return importBlob{}, fmt.Errorf("读取条目失败: %w", copyErr)
	}
	if n != size {
		_ = os.Remove(path)
		return importBlob{}, fmt.Errorf("条目数据不完整: 期望 %d 字节，实际 %d", size, n)
	}
	if closeErr != nil {
		_ = os.Remove(path)
		return importBlob{}, fmt.Errorf("写临时文件失败: %w", closeErr)
	}
	return importBlob{path: path, size: size}, nil
}

// parseImportManifest 解析 manifest 字节流；无字节 = 无清单（返回 haveManifest=false）。
func parseImportManifest(raw []byte) (Manifest, bool, error) {
	var manifest Manifest
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return manifest, false, nil
	}
	// 顶层必须是 JSON 对象：json.Unmarshal("null", &struct) 返回零值且 err=nil，
	// 旧实现会把它当「有清单（空映射）」放行全部条目、跳过 checksum/size 校验。
	if trimmed[0] != '{' {
		return manifest, false, fmt.Errorf("manifest 解析失败: 顶层必须是 JSON 对象")
	}
	if err := json.Unmarshal(trimmed, &manifest); err != nil {
		return manifest, false, fmt.Errorf("manifest 解析失败: %v", err)
	}
	return manifest, true, nil
}

// manifestIndex 构建按路径索引的清单 checksum/size 映射（供条目复核）。
func manifestIndex(manifest Manifest) (map[string]string, map[string]int64) {
	manifestCS := map[string]string{}
	manifestSize := map[string]int64{}
	for _, f := range manifest.Files {
		manifestCS[f.Path] = f.Checksum
		manifestSize[f.Path] = f.Size
	}
	return manifestCS, manifestSize
}

// manifestMTimeIndex 构建清单路径 → MTime（UnixNano）映射（导入恢复 mtime 用）。
func manifestMTimeIndex(manifest Manifest) map[string]int64 {
	out := map[string]int64{}
	for _, f := range manifest.Files {
		if f.MTime > 0 {
			out[filepath.ToSlash(f.Path)] = f.MTime
		}
	}
	return out
}

// importEntryCtx 是导入单个 tar 条目的完整上下文（由 importVolumeHandler 每个 pending 构造，
// importOneFile 消费；写盘失败收尾经 importWriteCtx 交 resolveImportWriteError/retryImportOverwrite）。
type importEntryCtx struct {
	r            *http.Request
	owner        string
	explicitVol  string
	overwrite    bool
	name         string // tar 条目名（user/<rel>）
	blob         importBlob
	mtime        int64
	haveManifest bool
	manifestCS   map[string]string
	manifestSize map[string]int64
	manifestMT   map[string]int64
	res          *ImportResult
}

// importWriteCtx 承载导入条目写盘与覆盖收尾共享的上下文（resolveImportWriteError /
// retryImportOverwrite 复用；probeVol = 探测/删除卷名，显式卷；空 → 默认卷）。
type importWriteCtx struct {
	r           *http.Request
	name        string // tar 条目名（user/<rel>）
	owner       string
	probeVol    string
	explicitVol string
	userRel     string // 写盘用户相对路径（不含 user/ 前缀）
	blob        importBlob
	overwrite   bool
	exists      bool
	res         *ImportResult
}

// importOneFile 导入单个 tar 条目（校验 + 配额 + 写盘 + manifest 复核）。
// 失败返回错误；跳过（已存在/配额不足/路径非法/checksum 不符）记入 ic.res.Skipped 并返回 nil。
func (s *Service) importOneFile(ic *importEntryCtx) error {
	// 路径校验（ValidateFilePath 拒绝 .. / 绝对路径 / 空字节 / Windows 非法字符）。
	// ic.name 是 tar 条目名（"user/<rel>"，export 侧写入格式）；校验与 manifest 比对用完整
	// 条目名，**写盘路径**剥离 user/ 前缀传用户相对路径（files.WriteFile 的
	// resolveWritePath 会再做 UserRel 映射——传含 user/ 的路径会落到 user/user/ 子目录
	// 且覆盖探测恒 miss）。
	slashName := filepath.ToSlash(ic.name)
	if !strings.HasPrefix(slashName, "user/") {
		ic.res.Skipped++
		ic.res.Errors = append(ic.res.Errors, fmt.Sprintf("%s: 路径非法（导入条目必须位于 user/ 下）", ic.name))
		return nil
	}
	if _, err := pathguard.ValidateFilePath(ic.name); err != nil {
		ic.res.Skipped++
		ic.res.Errors = append(ic.res.Errors, fmt.Sprintf("%s: 路径非法（拒绝写入卷外）: %v", ic.name, err))
		return nil
	}
	// ValidateFilePath 先 Clean 会折叠 `a/../b`，这里按原文段检查父段（路径穿越拒绝）。
	if hasParentPathSegment(slashName) {
		ic.res.Skipped++
		ic.res.Errors = append(ic.res.Errors, fmt.Sprintf("%s: 路径非法（包含 .. 父段）", ic.name))
		return nil
	}
	userRel, _ := strings.CutPrefix(slashName, "user/")
	if userRel == "" {
		ic.res.Skipped++
		ic.res.Errors = append(ic.res.Errors, fmt.Sprintf("%s: 路径非法（user/ 下缺少文件名）", ic.name))
		return nil
	}

	// manifest 校验：条目 checksum 与清单不一致 → 该条目标记失败并跳过（设计文档）。
	contentCS, cerr := ic.blob.checksum()
	if cerr != nil {
		return cerr
	}
	if manifestChecksumMismatch(ic.name, contentCS, ic.haveManifest, ic.manifestCS) {
		ic.res.Skipped++
		ic.res.Errors = append(ic.res.Errors, fmt.Sprintf("%s: checksum 与 manifest 不符（跳过）", ic.name))
		return nil
	}
	if manifestSizeMismatch(ic.name, ic.blob.size, ic.haveManifest, ic.manifestSize) {
		ic.res.Skipped++
		ic.res.Errors = append(ic.res.Errors, fmt.Sprintf("%s: 大小与 manifest 不符（跳过）", ic.name))
		return nil
	}

	// 复用既有写路径（files.WriteFile：原子写 + checksum 门禁 + 台账登记，不 bypass 台账）。
	// 写前先探测同名已存在：未显式 overwrite → 跳过 + 报告（幂等防误覆盖）。
	// checksum 用 pkg/checksum.Reader（单一事实源）。
	// 探测卷名：显式卷用显式名；空（未指定）→ 使用默认卷名（卷根访问器对空名返回 nil 会
	// 导致 volumeFileExists 恒 miss → 覆盖保护失效，故必须先归一，语义与
	// exportVolumeHandler 的 volName 解析一致）。
	probeVol := ic.explicitVol
	if probeVol == "" && s.volSet != nil {
		probeVol = s.set().Default().Name
	}
	if s.localFileExists == nil {
		return errNotWired // 未注入（零值 Service）：显式报错而非 panic
	}
	exists, err := s.localFileExists(probeVol, ic.owner, "user/"+userRel)
	if err != nil {
		return err
	}
	if exists && !ic.overwrite {
		ic.res.Skipped++
		ic.res.Errors = append(ic.res.Errors, fmt.Sprintf("%s: 已存在（需 --overwrite 显式覆盖）", ic.name))
		return nil
	}

	wc := &importWriteCtx{
		r: ic.r, name: ic.name, owner: ic.owner, probeVol: probeVol,
		explicitVol: ic.explicitVol, userRel: userRel, blob: ic.blob,
		overwrite: ic.overwrite, exists: exists, res: ic.res,
	}
	input := files.WriteFileInput{
		Owner:            ic.owner,
		RemotePath:       userRel,
		ExplicitVol:      ic.explicitVol,
		ExpectedChecksum: contentCS,
		ClientSize:       ic.blob.size,
		Mtime:            importEntryMTime(ic),
	}
	if werr := s.writeImportBlob(ic.r.Context(), ic.blob, input); werr != nil {
		return s.resolveWriteError(wc, input, werr)
	}
	ic.res.Imported++
	return nil
}

// hasParentPathSegment 报告原始路径（已转 / 分隔）是否含 `..` 段（不依赖先 Clean）。
func hasParentPathSegment(p string) bool {
	return slices.Contains(strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == '\\' }), "..")
}

// importEntryMTime 返回导入条目要恢复的 mtime（manifest.MTime 优先，回落 tar header）。
func importEntryMTime(ic *importEntryCtx) int64 {
	mtime := ic.mtime
	if ic.haveManifest {
		if mt, ok := ic.manifestMT[filepath.ToSlash(ic.name)]; ok && mt > 0 {
			mtime = mt
		}
	}
	if mtime < 0 {
		return 0
	}
	return mtime
}

// manifestMismatch 校验条目 checksum 与清单是否一致（无清单/无该条目/空期望 = 通过）。
func manifestMismatch(name string, content []byte, haveManifest bool, manifestCS map[string]string) (bool, error) {
	gotCS, gerr := checksum.Reader(bytes.NewReader(content))
	if gerr != nil {
		return false, gerr
	}
	return manifestChecksumMismatch(name, gotCS, haveManifest, manifestCS), nil
}

// manifestChecksumMismatch 用已计算摘要判定 manifest 一致性（宽松语义：无清单/无条目/空期望通过）。
func manifestChecksumMismatch(name, gotCS string, haveManifest bool, manifestCS map[string]string) bool {
	if !haveManifest {
		return false
	}
	wantCS, ok := manifestCS[filepath.ToSlash(name)]
	if !ok || wantCS == "" {
		return false
	}
	return gotCS != wantCS
}

// manifestSizeMismatch 校验条目大小与 manifest 一致（无清单/无条目放行；size=0 为合法空文件）。
func manifestSizeMismatch(name string, size int64, haveManifest bool, manifestSize map[string]int64) bool {
	if !haveManifest {
		return false
	}
	want, ok := manifestSize[filepath.ToSlash(name)]
	return ok && want != size
}

// writeImportBlob 按需重开 spool 文件作为 WriteFile 请求体（流式，不整文件入内存）。
func (s *Service) writeImportBlob(ctx context.Context, blob importBlob, input files.WriteFileInput) error {
	f, err := blob.open()
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	fsvc := s.files()
	if fsvc == nil {
		return errNotWired
	}
	_, err = fsvc.WriteFile(ctx, input, f)
	return err
}

// resolveImportWriteError 处理 WriteFile 首次失败的收尾：overwrite 冲突 → 删旧重建；
// 配额不足 → 跳过；其余直返。
func (s *Service) resolveWriteError(wc *importWriteCtx, input files.WriteFileInput, werr error) error {
	if wc.overwrite && wc.exists {
		if handled, herr := s.retryOverwrite(wc, input, werr); handled {
			return herr
		}
	}
	if isQuotaError(werr) {
		return importQuotaSkip(wc.name, wc.res)
	}
	return werr
}

// retryImportOverwrite 处理 overwrite 语义的 409 冲突：先删旧再重建（覆盖语义 = 删除 +
// 重建，配额差分由 routeUpload 重新 Reserve）。返回 handled=true 表示本次导入已收尾。
func (s *Service) retryOverwrite(wc *importWriteCtx, input files.WriteFileInput, werr error) (bool, error) {
	if !isConflictError(werr) {
		return false, nil
	}
	// 覆盖写（overwrite=true）时同名旧文件 checksum 不同：WriteFile 的
	// handleDuplicateFile（自动路由）会以 409 冲突拒绝（versioning 关闭）——
	// 导入的 overwrite 语义是「允许覆盖」，此处将 409 冲突视为可覆盖条件。
	// 安全：删除只作用于卷内已探测存在的同 rel（绝不触碰其它路径）。
	// 经领域删除（而非裸 Root().Remove）：同步释放旧文件配额/校验和台账/清理 meta sidecar；
	// 否则旧占用未释放 + 新写入再计 ⇒ 配额泄漏（覆盖在限额下被误拒 507），且遗留陈旧 sidecar。
	fsvc := s.files()
	if fsvc == nil {
		return true, errNotWired
	}
	if _, derr := fsvc.DeleteFile(wc.r.Context(), files.DeleteFileInput{
		Owner: wc.owner, RemotePath: wc.userRel, ExplicitVol: wc.explicitVol,
		SkipChecksumVerify: true, AllowMissing: true,
	}); derr != nil {
		return true, derr
	}
	input.ExplicitVol = wc.explicitVol
	if werr2 := s.writeImportBlob(wc.r.Context(), wc.blob, input); werr2 != nil {
		if isQuotaError(werr2) {
			return true, importQuotaSkip(wc.name, wc.res)
		}
		return true, werr2
	}
	wc.res.Imported++
	return true, nil
}

// importQuotaSkip 记录一次配额不足跳过并返回 nil（表示已收尾，调用方直接返回）。
func importQuotaSkip(name string, res *ImportResult) error {
	res.Skipped++
	res.Errors = append(res.Errors, fmt.Sprintf("%s: 配额不足（跳过）", name))
	return nil
}

// isConflictError 判定 WriteFile 失败是否属同名冲突（409）。
func isConflictError(err error) bool {
	if he, ok := errors.AsType[*files.HTTPError](err); ok {
		return he.Status == http.StatusConflict
	}
	return false
}

// isQuotaError 判定 WriteFile 失败是否属配额不足（HTTP 507）。
func isQuotaError(err error) bool {
	if he, ok := errors.AsType[*files.HTTPError](err); ok {
		return he.Status == http.StatusInsufficientStorage
	}
	return false
}

// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// chunk_repair_url.go：从**远端直链**按区间取明文来补缺失分块（2026-12-05）。
//
// 用途：存量缺块文件的源在外部（原分享直链），本地没有原件。已有流程（备份 → 重算密文 →
// 写回 → 复核）与本地源完全相同，差别只在「怎么读区间」⇒ 复用 `repairFromSource`，
// 这里只提供一个 `io.ReaderAt` 的 HTTP Range 实现。
//
// 安全默认（fail-closed）：
//   - **只允许 https**；
//   - 必须命中调用方给定的**主机允许清单**（空清单 ⇒ 一律拒绝，即默认禁用远端源）；
//   - 响应必须支持 `Range`（单区间 206）；不支持 ⇒ 报错（**绝不静默整文件下载**）；
//   - 首次请求校验 `Content-Range` 总长度与 meta 记录一致（防错源/版本不符导致写出错数据）。

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/cocomhub/sproxy/pkg/httpc"
	"github.com/cocomhub/sproxy/pkg/netutil"
)

// httpDoer 是「执行一个请求」的最小抽象：`*http.Client`（测试）与 httpc 适配器（生产）都满足。
type httpDoer interface {
	Do(req *http.Request) (*http.Response, error)
}

// httpcDoer 把统一 HTTP 基座（`httpc.Client`，ctx 在调用时给出）适配成 httpDoer。
type httpcDoer struct{ c *httpc.Client }

func (d httpcDoer) Do(req *http.Request) (*http.Response, error) {
	return d.c.Do(req.Context(), req) //nolint:bodyclose // 响应体由调用方关闭
}

// httpRangeSource 用 HTTP Range 读取远端明文的任意区间（只读）。
type httpRangeSource struct {
	client httpDoer
	url    string
	size   int64
	// refresh 可选：链接失效/被配额掐断时**重新解析**出新直链（返回新 URL）。
	//
	// 真机实测（2026-12-06）：pikpak 匿名直链在**累计 140 MiB** 处稳定 `unexpected EOF`
	// （不是过期，同一偏移每次必现）⇒ 单链接无法覆盖 151 MB 的块。修复侧按窗重试时换成新链接即可续读。
	refresh func(ctx context.Context) (string, error)
	// refreshes 记录已刷新次数（bounded，防无限换链接）。
	refreshes int
}

// maxSourceRefreshes 是单次修复允许的**换链次数**上限（每个新链接可再读一段）。
const maxSourceRefreshes = 8

// Close 无连接需要释放（每次 Range 都是独立请求，响应体读完即关）。
func (h *httpRangeSource) Close() error { return nil }

// ReadAt 实现 io.ReaderAt（用单个 Range 请求）。支持并发调用（http.Client 安全）。
// repairReadWindow 是远端源单次 Range 请求的窗口大小（2026-12-06 真机修复）。
//
// 为什么必须分窗：修复按**整块**读明文（真机单块可达 151 MB）——一次请求 151 MB
// 会被单次请求超时打断（实测「要 151223564，得 34119669: context deadline exceeded」），
// 且要在内存里攒满整块。分窗后每个请求只 ~4 MiB（1–4 s 量级），既有超时语义成立，
// 失败也能快速定位到具体窗口。
const repairReadWindow = 4 << 20

// repairReadMinSpan 是**自适应拆分**的下限：窗口被截断时逐次减半，直到该尺寸；
// 仍被截断才认为是链接级问题（走换链/报错）。
//
// 真机依据（2026-12-07）：pikpak 直链对**单次 Range 响应**有上限（请求 4 MiB 只回
// 3,422,701 字节；1–3 MiB 则完整返回）⇒ 固定窗口必然在某些主机/时段失败。
const repairReadMinSpan = 1 << 20

// ReadAt 分窗读取 [off, off+len(p))：每窗一个 Range 请求，逐窗写入 p。
func (h *httpRangeSource) ReadAt(ctx context.Context, p []byte, off int64) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if off < 0 || off+int64(len(p)) > h.size {
		return 0, io.EOF
	}
	written := 0
	for written < len(p) {
		if err := ctx.Err(); err != nil {
			return written, fmt.Errorf("secretdata: 远端源读取被取消（已读 %d/%d）: %w", written, len(p), err)
		}
		n := min(len(p)-written, repairReadWindow)
		cur := off + int64(written)
		if rerr := h.readWindow(ctx, p[written:written+n], cur); rerr != nil {
			return written, rerr
		}
		written += n
	}
	return written, nil
}

// readWindow 读取单个窗口：被截断时**自适应减半**（服务端单响应有上限）；
// 仍失败且可换链时**换新链接重试同一窗口**。
func (h *httpRangeSource) readWindow(ctx context.Context, dst []byte, off int64) error {
	err := h.readSpan(ctx, dst, off)
	if err == nil {
		return nil
	}
	if h.refresh == nil || h.refreshes >= maxSourceRefreshes || !retryableSourceErr(err) {
		return err
	}
	h.refreshes++
	newURL, rerr := h.refresh(ctx)
	if rerr != nil {
		return fmt.Errorf("%w（换链失败: %v）", err, rerr)
	}
	slog.Info("secretdata: 远端源失效，换用新直链续读", "off", off, "refreshes", h.refreshes)
	h.url = newURL
	return h.readSpan(ctx, dst, off)
}

// readSpan 读取 [off, off+len(dst))：整段失败且可**减半**时拆成两半分别读（深度受
// repairReadMinSpan 限制）。这样无论服务端单响应上限多少都能推进，且不牺牲正常时的吞吐。
func (h *httpRangeSource) readSpan(ctx context.Context, dst []byte, off int64) error {
	err := h.readWindowOnce(ctx, dst, off)
	if err == nil {
		return nil
	}
	if !errors.Is(err, io.ErrUnexpectedEOF) || len(dst) <= repairReadMinSpan {
		return err
	}
	half := len(dst) / 2
	if rerr := h.readSpan(ctx, dst[:half], off); rerr != nil {
		return rerr
	}
	return h.readSpan(ctx, dst[half:], off+int64(half))
}

// retryableSourceErr 判定「可换链重试」的错误：截断/提前 EOF/状态异常（链接级问题），
// 而本地路径/参数错误不重试。
func retryableSourceErr(err error) bool {
	return errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) ||
		errors.Is(err, ErrRemoteSourceUnusable)
}

// readWindowOnce 是一次 Range 请求的实际收发。
func (h *httpRangeSource) readWindowOnce(ctx context.Context, dst []byte, off int64) error {
	req, rerr := http.NewRequestWithContext(ctx, http.MethodGet, h.url, nil)
	if rerr != nil {
		return rerr
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", off, off+int64(len(dst))-1))
	resp, derr := h.client.Do(req)
	if derr != nil {
		// **传输层失败也是「链接级」**（连接被重置/超时/被墙）：换链或换通道（账号区）有意义。
		// 真机 2026-12-07：直链对某些 offset 直接传输失败、但账号区通道可读 ⇒ 原来按「数据问题」
		// 处理，既不换链也不回落，只是反复重试同一个坏链接。
		return fmt.Errorf("%w: 远端源区间读取失败（off=%d len=%d）: %w",
			ErrRemoteSourceUnusable, off, len(dst), derr)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusPartialContent {
		// 非 206：可能是临时 403/过期 ⇒ 允许换链重试（仍是调用方需知的状态）。
		return fmt.Errorf("%w: 状态 %d（拒绝整文件下载）", ErrRemoteSourceUnusable, resp.StatusCode)
	}
	if _, cerr := io.ReadFull(resp.Body, dst); cerr != nil {
		return fmt.Errorf("secretdata: 远端源区间读取不完整（off=%d 要 %d）: %w", off, len(dst), cerr)
	}
	// 读尽余量（部分服务端会多给一点），避免连接无法复用。
	_, _ = io.Copy(io.Discard, resp.Body)
	return nil
}

// ErrSourceGone 表示「来源已不存在」（分享下架/删除）——永久条件，重试无用，只能换源。
var ErrSourceGone = errors.New("secretdata: 来源已失效（分享不存在/已删除）")

// ErrRemoteSourceTruncated 表示「源的数据被截断」：元数据长度完整，但 CDN 只开放了前面一段
// （真机：免费账号约 56.9%），越界请求恒 416。**换链无用**（同一对象同一配额），只能换源。
var ErrRemoteSourceTruncated = errors.New("secretdata: 源数据被截断（只开放部分字节）")

// probeTailAvailable 用 `Range: bytes=<size-1>-<size-1>` 探测**最后一个字节**可读性。
//
// 521? 不——只认 206（1 字节）；416 说明服务端认为对象比声明短 ⇒ 数据被截断。
func probeTailAvailable(ctx context.Context, client httpDoer, rawURL string, size int64) error {
	if size <= 0 {
		return nil
	}
	req, rerr := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if rerr != nil {
		return ErrRepairSourceInvalid
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", size-1, size-1))
	resp, derr := client.Do(req)
	if derr != nil {
		return fmt.Errorf("%w: 尾部探测失败: %w", ErrRemoteSourceUnusable, derr)
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)
	switch resp.StatusCode {
	case http.StatusPartialContent: // 206：尾部可读
		return nil
	case http.StatusRequestedRangeNotSatisfiable: // 416：对象实际比声明短
		return fmt.Errorf("%w: 尾部不可读（size=%d 请求 416）", ErrRemoteSourceTruncated, size)
	default:
		return fmt.Errorf("%w: 尾部探测状态 %d", ErrRemoteSourceUnusable, resp.StatusCode)
	}
}

// probeRemoteSize 用一次 `Range: bytes=0-0` 探测远端对象的**总长度**并确认支持区间读。
func probeRemoteSize(ctx context.Context, client httpDoer, rawURL string) (int64, error) {
	req, rerr := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if rerr != nil {
		return 0, rerr
	}
	req.Header.Set("Range", "bytes=0-0")
	resp, derr := client.Do(req)
	if derr != nil {
		return 0, fmt.Errorf("secretdata: 探测远端源失败: %w", derr)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusPartialContent {
		return 0, fmt.Errorf("secretdata: 远端源不支持区间读取（status=%d）", resp.StatusCode)
	}
	// Content-Range: bytes 0-0/12345
	cr := resp.Header.Get("Content-Range")
	idx := strings.LastIndex(cr, "/")
	if idx < 0 {
		return 0, fmt.Errorf("secretdata: 远端源 Content-Range 缺失或非法: %q", cr)
	}
	n, perr := strconv.ParseInt(strings.TrimSpace(cr[idx+1:]), 10, 64)
	if perr != nil || n <= 0 {
		return 0, fmt.Errorf("secretdata: 远端源长度不可解析: %q", cr)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return n, nil
}

// ErrRemoteSourceUnusable 表示「远端源本次不可用」（链接被掐断/状态异常），**可换链重试**。
var ErrRemoteSourceUnusable = errors.New("secretdata: 远端源本次不可用")

// ErrRepairSourceInvalid 表示「远端源参数不可用」（URL 非法 / 非 https / 主机未在白名单）。
//
// 这是**调用方错误**（不是服务端故障）⇒ API 映射 400，而不是 500。
var ErrRepairSourceInvalid = errors.New("secretdata: 远端源不可用")

// validateRemoteSource 校验 URL 形态与主机允许清单（安全默认：空清单 = 禁用）。
func validateRemoteSource(rawURL string, allowHosts []string) error {
	u, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("%w: URL 非法: %v", ErrRepairSourceInvalid, err)
	}
	if u.Scheme != "https" {
		return fmt.Errorf("%w: 必须是 https（当前 %q）", ErrRepairSourceInvalid, u.Scheme)
	}
	if len(allowHosts) == 0 {
		return fmt.Errorf("%w: 未配置允许主机（repair_source_allow_hosts 为空 ⇒ 禁用远端源）", ErrRepairSourceInvalid)
	}
	host := strings.ToLower(u.Hostname())
	for _, a := range allowHosts {
		if strings.EqualFold(strings.TrimSpace(a), host) {
			return nil
		}
	}
	return fmt.Errorf("%w: 主机不在允许清单: %q", ErrRepairSourceInvalid, host)
}

// RepairChunksFromURL 从远端直链补缺失分块（只读远端；写回流程与本地源完全一致）。
//
// allowHosts 来自配置（默认空 = 禁用）。来源只读取**缺失块**覆盖的区间，不整文件下载。
func (s *SecretdataFS) RepairChunksFromURL(ctx context.Context, rel, rawURL string, allowHosts []string,
	backupDir string, dryRun bool) (RepairReport, error) {
	rep := RepairReport{Rel: rel, SourcePath: rawURL, DryRun: dryRun}
	return s.repairFromURLWithHosts(ctx, rel, rawURL, allowHosts, backupDir, dryRun, rep)
}

// repairFromURLWithHosts 是 URL 修复的实现主体（`rep` 由调用方给定，便于标注来源）。
func (s *SecretdataFS) repairFromURLWithHosts(ctx context.Context, rel, rawURL string, allowHosts []string,
	backupDir string, dryRun bool, rep RepairReport) (RepairReport, error) {
	return s.repairFromURLWithHostsRefresh(ctx, rel, rawURL, allowHosts, backupDir, dryRun, rep, nil)
}

// repairFromURLWithHostsRefresh 同 repairFromURLWithHosts，但支持**中途换链**（refresh 非 nil）。
func (s *SecretdataFS) repairFromURLWithHostsRefresh(ctx context.Context, rel, rawURL string, allowHosts []string,
	backupDir string, dryRun bool, rep RepairReport, refresh func(context.Context) (string, error)) (RepairReport, error) {
	if verr := validateRemoteSource(rawURL, allowHosts); verr != nil {
		return rep, verr
	}
	client := s.repairHTTP
	if client == nil {
		// 统一 HTTP 基座（统一超时/取消/重试分类；禁用自动重试以外的裸 Transport 构造）。
		client = httpcDoer{c: httpc.New(httpc.Options{Transport: netutil.IsolatedTransport(), Retry: httpc.PolicyFor(httpc.PolicyFast)})}
	}
	return s.repairFromSource(ctx, rep, rel, backupDir, dryRun, func(size int64) (repairSource, error) {
		got, perr := probeRemoteSize(ctx, client, rawURL)
		if perr != nil {
			return nil, perr
		}
		if got != size {
			// 归入「源本次不可用」：直链可能被**截断**（匿名分享只放行部分数据），
			// 换账号区通道可拿到完整对象；参数/主机类错误仍走 ErrRepairSourceInvalid 不回落。
			return nil, fmt.Errorf("%w: 远端源长度与 meta 不一致（远端 %d，期望 %d）——拒绝用错源修复",
				ErrRemoteSourceUnusable, got, size)
		}
		// **尾部可用性探测**（1 字节）：元数据声明完整、但 CDN 只开放部分数据时（免费账号
		// 56.9% 截断），越界请求恒 416 —— 提前一次探测就能判定「源拿不到该区间」，
		// 不必等读到那一块才失败（真机 2026-12-07：每个 tick 都白读上百 MB 再 416）。
		if terr := probeTailAvailable(ctx, client, rawURL, size); terr != nil {
			return nil, terr
		}
		return &httpRangeSource{client: client, url: rawURL, size: size, refresh: refresh}, nil
	})
}

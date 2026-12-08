// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// hybrid_chunk.go 承载单块下载：分享/账号分块、多账号重试、Range 请求与写入、
// 以及恢复链接（restoreAndLink）。
package pikpak

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"sync/atomic"
	"time"

	"github.com/cocomhub/sproxy/internal/sleepctx"
	"github.com/cocomhub/sproxy/pkg/downloader"
	"github.com/cocomhub/sproxy/pkg/media"
)

func (d *HybridDownloader) downloadShareChunk(ctx context.Context, dc *downloadCtx, c chunk) error {
	link := dc.target.DirectLink
	for attempt := 1; attempt <= 2; attempt++ {
		err := d.downloadChunkRange(ctx, dc, c, link)
		if err == nil {
			d.metricsInc(func(m *HybridMetrics) { m.ShareBytesSaved.Add(c.length) })
			return nil
		}
		d.log.Warn("hybrid share chunk attempt failed", "offset", c.offset, "attempt", attempt, "err", err)
		if attempt == 2 {
			return err // 连续两次失败 → 转账号段
		}
		// 重新 resolve 拿新直链（expire 过期/网络错误）
		link = d.reResolveLink(ctx, dc)
		if link == "" {
			return err
		}
	}
	return nil
}

// downloadAccountChunk 账号区 chunk：转存（幂等一次）→ 定位 → FETCH 直链 → Range 下载。
// 转存经 RestoreLease 内部锁串行化（多账号 chunk 并行时只转存一次）+ FindInDrive 幂等检查。
//
// 多账号分片（round-12）：d.pool 非 nil 时，每 chunk 经 pool.Select（round-robin + 配额预检）
// 选一个账号；该账号首次选中时 Use 内转存一次（dc.accounted 去重），后续该账号的 chunk
// 复用已转存 fid 的 FETCH 直链（每 chunk 重取新直链防 TTL）。不同账号的 chunk 天然并行。
func (d *HybridDownloader) downloadAccountChunk(ctx context.Context, dc *downloadCtx, c chunk) error {
	// 多账号分片（round-12+）：d.pool 非 nil 且池内有账号时走多账号路由。
	// 空池回退单账号路径（round-14：与旧下载器语义一致——已装配池但未添加账号时
	// 用当前 CLI 登录态，不报「no account」硬错；池非空但配额不足才如实报错）。
	if d.pool != nil && len(d.pool.Accounts()) > 0 {
		return d.downloadAccountChunkMulti(ctx, dc, c)
	}
	// 🟡 账号区 chunk 韧性：**取链与下载都退避重试**（hybridChunkAttempts 次）——每次重试
	// 都重新取 FETCH 直链（新链接可绕过 TTL/限流/瞬断）。此前取链失败直接 return：
	// 单次 TLS 握手超时就终止整个任务（2026-10-11 实测 1.3GB/43 片任务因一片取链超时失败）。
	// 仅**永久错误**（未登录/空间不足/无账号/分享失效/不支持）不重试。
	var lastErr error
	for attempt := 1; attempt <= hybridChunkAttempts; attempt++ {
		if attempt > 1 && !sleepctx.Wait(ctx, d.chunkRetryDelay(attempt-1)) {
			return lastErr
		}
		link, err := d.restoreAndLink(ctx, dc)
		if err != nil {
			lastErr = err
			if isPermanentChunkErr(err) {
				return err
			}
			d.log.Warn("hybrid acct link attempt failed", "share", dc.shareID, "offset", c.offset, "attempt", attempt, "err", err)
			continue
		}
		lastErr = d.downloadChunkRange(ctx, dc, c, link)
		if lastErr == nil {
			return nil
		}
		if isPermanentChunkErr(lastErr) {
			return lastErr
		}
		d.log.Warn("hybrid acct chunk attempt failed", "share", dc.shareID, "offset", c.offset, "attempt", attempt, "err", lastErr)
	}
	return lastErr
}

// downloadAccountChunkMulti 多账号分片：Select 选账号 → Use 内转存（去重）+ FETCH 下载。
// 失败重试 1 次；账号级失败 MarkFailed 冷却 + 重 Select（换账号）。
func (d *HybridDownloader) downloadAccountChunkMulti(ctx context.Context, dc *downloadCtx, c chunk) error {
	for attempt := 1; ; attempt++ {
		// 配额预检按**chunk 长度**（round-13）：账号只下载其分到的 chunk——转存整文件占的是
		// 该账号**网盘空间**（不占每日下载配额），Select 的 neededBytes 语义是「本次要下的字节」。
		// 此前按整文件大小预检，文件大于单账号剩余配额时池能力充沛也 ErrNoAccountAvailable，
		// 多账号分摊大文件的核心场景被自己堵死；按 chunk 预检让 round-robin 按剩余配额自平衡，
		// 某账号配额耗尽后 Select 自动跳过换下一账号。
		acct, serr := d.pool.Select(ctx, c.length)
		if serr != nil {
			return fmt.Errorf("hybrid multi-account: no account available: %w", serr)
		}
		// **每账号单 worker**：同账号 chunk 串行（账号级限速，并发无叠加）；
		// 不同账号之间并发（各自限速独立）。
		acctSem := d.acctSem(acct.Name)
		acctSem <- struct{}{}
		err := d.tryMultiAccountChunk(ctx, dc, c, acct)
		<-acctSem
		if err == nil {
			return nil
		}
		if attempt == hybridChunkAttempts || isPermanentChunkErr(err) {
			return err
		}
	}
}

// chunkRetryDelay 返回第 retry 次分片重试前的退避（retry 从 1 起；指数 + 抖动，封顶）。
func (d *HybridDownloader) chunkRetryDelay(retry int) time.Duration {
	base := d.chunkBackoff
	if base <= 0 {
		base = defaultChunkRetryBackoff
	}
	return retryPolicy{Backoff: base}.delay(retry)
}

// isPermanentChunkErr 判断分片错误是否不可重试（重试也不会变好）：登录失效/空间不足/
// 无可用账号/分享失效/不支持。网络瞬断、HTTP 4xx/5xx、取链失败一律可重试
// （重试会重新取链：链接 TTL 过期/限流/握手超时都可恢复）。
func isPermanentChunkErr(err error) bool {
	return errors.Is(err, ErrNotLoggedIn) || errors.Is(err, ErrStorageFull) ||
		errors.Is(err, ErrNoAccountAvailable) || errors.Is(err, ErrShareNotFound) ||
		errors.Is(err, ErrUnsupported)
}

// isAccountFaultErr 判断取链失败是否属**账号级过错**（需冷却该账号）：
// 登录失效/空间不足。传输层瞬断（TLS 握手超时/连接重置）与 API 临时 5xx 不算——
// 否则一次网络抖动会冤枉健康账号，冷却期白扣一个可用账号。
func isAccountFaultErr(err error) bool {
	if _, ok := errors.AsType[net.Error](err); ok { // 传输层瞬断（*net.OpError / *url.Error 均实现 net.Error）
		return false
	}
	return errors.Is(err, ErrNotLoggedIn) || errors.Is(err, ErrStorageFull)
}

// tryMultiAccountChunk 单次尝试：取账号直链 + 下载 chunk + 记账。失败按过错分类：
// 取链失败（转存/直链——账号级过错）MarkFailed 冷却；下载失败不冷却（网络抖动可重试，
// 重试时 Select 按最新用量自动换账号——其他任务并发扣减使剩余不足时会跳过）。
func (d *HybridDownloader) tryMultiAccountChunk(ctx context.Context, dc *downloadCtx, c chunk, acct *Account) error {
	link, linkErr := d.multiAccountLink(ctx, dc, acct)
	if linkErr != nil {
		// 仅账号级过错才 MarkFailed 冷却（传输层瞬断不算——见 isAccountFaultErr）。
		if ctx.Err() == nil && isAccountFaultErr(linkErr) {
			_ = d.pool.MarkFailed(ctx, acct.Name)
		}
		d.log.Warn("hybrid multi-account use/link failed", "acct", acct.Name, "err", linkErr)
		return linkErr
	}
	if err := d.downloadChunkRange(ctx, dc, c, link); err != nil {
		d.log.Warn("hybrid multi-account chunk attempt failed", "acct", acct.Name, "offset", c.offset, "err", err)
		return err
	}
	// 成功记账（配额扣减；persist 失败仅配额缓存漂移，下次 Select 预检兜底）
	if rerr := d.pool.RecordUsage(ctx, acct.Name, c.length); rerr != nil {
		d.log.Warn("hybrid multi-account record usage", "acct", acct.Name, "err", rerr)
	}
	d.metricsInc(func(m *HybridMetrics) { m.AccountBytesUsed.Add(c.length) }) // 账号区字节可观测
	return nil
}

// acctSem 返回某账号的 per-account semaphore（容量 1：同账号 chunk 串行，不同账号并发）。
func (d *HybridDownloader) acctSem(name string) chan struct{} {
	d.acctSemMu.Lock()
	defer d.acctSemMu.Unlock()
	if sem, ok := d.acctSems[name]; ok {
		return sem
	}
	sem := make(chan struct{}, 1)
	d.acctSems[name] = sem
	return sem
}

// multiAccountLink 为 chunk 获取账号直链。round-13 Critical 修复：**全部会话相关 API 调用
// 都放在 Use（sessionMu）内**——此前 accounted 命中路径的 DownloadLink 在 Use 外执行，
// 并发 Use 切换会话后 API 缓存的是上一账号 token，以错账号 token 签名请求正确 fid → 403
// → MarkFailed 冤枉健康账号 + 重试链可能双双失败导致整任务失败。Use 串行化后每次重读
// 当前账号凭证，会话亲和。
//
// 该账号已转存（accounted 命中）→ 复用 fid 直链；否则 Use 内转存一次并拿直链
// （每次重取新直链防 TTL）。accounted 去重回答「每账号只转存一次」（避免 N×重复转存占空间）。
func (d *HybridDownloader) multiAccountLink(ctx context.Context, dc *downloadCtx, acct *Account) (string, error) {
	var link string
	useErr := d.pool.Use(ctx, acct.Name, func() error {
		// 会话已切到 acct：清 token 缓存，让后续 REST 从新账号凭据文件重读（C1；含 accounted
		// 命中路径——上一次 Use 缓存的可能是其他账号 token）。
		d.api.ResetToken()
		// 锁内二次确认：并发 chunk 同账号首转存时只转一次（Use 串行化保证第二份读到已写入值）。
		dc.acctMu.Lock()
		f, ok := dc.accounted[acct.Name]
		dc.acctMu.Unlock()
		if !ok {
			var rerr error
			f, rerr = d.restoreForAccount(ctx, dc, acct.Name)
			if rerr != nil {
				return rerr
			}
			dc.acctMu.Lock()
			dc.accounted[acct.Name] = f
			dc.acctMu.Unlock()
		}
		l, lerr := d.api.DownloadLink(ctx, f)
		if lerr != nil {
			return fmt.Errorf("hybrid multi-account link %s: %w", acct.Name, lerr)
		}
		link = l
		return nil
	})
	if useErr != nil {
		return "", useErr
	}
	return link, nil
}

// resolvedFileFromTarget 把分享目标文件转成幂等检查口径（与旧下载器 resolveFileMeta 对应）。
func resolvedFileFromTarget(t *ShareFile) *downloader.ResolvedFile {
	if t == nil {
		return nil
	}
	return &downloader.ResolvedFile{ID: t.ID, Name: t.Name, Size: t.Size, Hash: t.Hash}
}

// restoreForAccount 在 Use 会话内转存分享 + 定位转存文件，返回转存文件 ID（该账号网盘内）。
// 复用单账号 restoreAndLink 的幂等逻辑（FindInDrive 命中 + RestoreShare + locateRestored）。
// 转存副本的 AutoDelete 登记按账号 TrackIn（Release 逐账号会话删除，round-13 Critical）。
func (d *HybridDownloader) restoreForAccount(ctx context.Context, dc *downloadCtx, acctName string) (string, error) {
	// 幂等：先查同名同大小同 hash 已存在的转存文件（该账号网盘内）
	if _, id, ok := d.idempotentRestored(ctx, dc, acctName); ok {
		return id, nil
	}
	fid, owned, err := d.api.RestoreShare(ctx, dc.shareID, []string{dc.target.ID}, "")
	if err != nil {
		return "", fmt.Errorf("hybrid restore %s: %w", dc.shareID, err)
	}
	driveFile, err := d.locateRestored(ctx, fid)
	if err != nil {
		return "", err
	}
	if !owned {
		dc.lease.TrackIn(acctName, driveFile.ID) // AutoDelete 释放时按该账号会话永久删
	}
	return driveFile.ID, nil
}

// restoreAndLink 转存（幂等）+ 定位转存文件 + 拿 FETCH 直链。
// 幂等：restore 前先按**名字+大小**查网盘（FindInDrive 精确匹配）——已转存过则
// 跳过 RestoreShare 直接复用（避免多次 restore 累积同名副本占满 6GB 空间）；
// 未命中才 restore（restore 返回文件夹时进文件夹找文件）。
func (d *HybridDownloader) restoreAndLink(ctx context.Context, dc *downloadCtx) (string, error) {
	if dc.lease.HasTracked() {
		// 已转存：直接用记录的文件 id 拿直链（最近一个；每次 DownloadLink 重取新链接防 TTL 过期）
		last := dc.lease.LastID()
		link, err := d.api.DownloadLink(ctx, last)
		if err != nil {
			return "", fmt.Errorf("hybrid fetch link (cached): %w", err)
		}
		return link, nil
	}
	// round-7 性能：idempotent/owned **未登记**命中缓存文件 ID——避免每账号 chunk 重跑
	// FindInDrive 全盘 walk（不登记即不删，NH-P1 语义不变）。与 lease 缓存路径一致：每次经
	// DownloadLink 重取**新 FETCH 直链**（round-8 修正：缓存直链会在 TTL 过期后让长下载
	// 全部后续账号 chunk 失败——链接必须按 chunk 刷新）。
	dc.reusedMu.Lock()
	if dc.reusedID != "" {
		link, err := d.api.DownloadLink(ctx, dc.reusedID)
		dc.reusedMu.Unlock()
		if err != nil {
			return "", fmt.Errorf("hybrid fetch link (reused): %w", err)
		}
		return link, nil
	}
	dc.reusedMu.Unlock()
	// 幂等：先查同名同大小已存在的转存文件（避免重复 restore 累积副本），
	// 命中且 hash 一致则复用（抽取 helper 控制复杂度；"" = 当前会话/单账号）。
	if link, id, ok := d.idempotentRestored(ctx, dc, ""); ok {
		dc.reusedMu.Lock()
		dc.reusedID = id
		dc.reusedMu.Unlock()
		return link, nil
	}
	fid, owned, err := d.api.RestoreShare(ctx, dc.shareID, []string{dc.target.ID}, "")
	if err != nil {
		return "", fmt.Errorf("hybrid restore %s: %w", dc.shareID, err)
	}
	// 定位：fid 可能是文件夹（Pack From Shared）或文件
	driveFile, err := d.locateRestored(ctx, fid)
	if err != nil {
		return "", err
	}
	if owned {
		// file_restore_own（源文件已在个人网盘，NH-P1）：不记入 lease——
		// AutoDelete 永久删只清本次 restore 副本，**绝不得删除用户自己的源文件**。
		d.log.Info("hybrid restore owned (skip delete registration)", "id", driveFile.ID)
	} else {
		dc.lease.Track(driveFile.ID) // 本次 restore 副本（AutoDelete 时 Release 永久删）
	}
	link, err := d.api.DownloadLink(ctx, driveFile.ID)
	if err != nil {
		return "", fmt.Errorf("hybrid fetch link: %w", err)
	}
	if owned {
		dc.reusedMu.Lock()
		dc.reusedID = driveFile.ID // round-7 性能 + round-8 修正：缓存文件 ID（每 chunk 重取新直链）
		dc.reusedMu.Unlock()
	}
	return link, nil
}

// locateRestored 定位转存文件：fid 若是文件夹（Pack From Shared），列其内容找
// 目标 mp4（RestoreShare 对单文件可能包文件夹）；否则直接用 fid。
func (d *HybridDownloader) locateRestored(ctx context.Context, fid string) (*FileMeta, error) {
	// 收敛：与旧下载器共用 restore_idempotent.go 的 LocateRestoredFileIn（唯一实现）。
	// 空 wantName = 按「视频优先 → 第一个文件」挑选（hybrid 原语义）。
	return LocateRestoredFileIn(ctx, d.api, fid, "")
}

// hasVideoExt 判断视频扩展名（委托 pkg/media.IsVideoName 单一事实源，2026-10-21 收敛）。
func hasVideoExt(name string) bool {
	return media.IsVideoName(name)
}

// 注：转存副本释放已收归 RestoreLease（restore.go，round-10 用户裁决）——
// 单一删除语义 DeletePermanent，hybrid/旧下载器/未来扩展共用，不再各自实现。

// downloadChunkRange 单个 chunk Range 下载 → WriteAt(offset)。
// 校验：206/200 + 写入字节数 == chunk 长度（数据正确性保障）。
func (d *HybridDownloader) downloadChunkRange(ctx context.Context, dc *downloadCtx, c chunk, link string) error {
	resp, err := d.doChunkRequest(ctx, c, link)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return d.writeChunkBody(resp, c, dc)
}

// verifyContentRange 校验响应对齐请求 offset。
// 206：要求 Content-Range: bytes <start>-<end>/<total>，start 必须 == c.offset、长度一致；
//
//	缺失/解析失败/不对齐时**保守报错**（fail-closed：不信任无对齐信息的 Range 响应）。
//
// 200：服务器忽略 Range 返回全文件——仅当 chunk 覆盖整个文件（offset==0 且 length==total）
//
//	时内容才正确（writeChunkBody 的 written==length 校验兜底）；部分 chunk 收到 200
//	即明确拒绝（正文是全文件，长度校验也会拦，这里给更清晰的错误）。
func (d *HybridDownloader) verifyContentRange(resp *http.Response, c chunk, total int64) error {
	if resp.StatusCode == http.StatusOK {
		if c.offset == 0 && c.length == total {
			return nil
		}
		return fmt.Errorf("hybrid chunk %d: HTTP 200 (Range ignored) for partial chunk", c.offset)
	}
	cr := resp.Header.Get("Content-Range")
	if cr == "" {
		return fmt.Errorf("hybrid chunk %d: missing Content-Range", c.offset)
	}
	var start, end, crTotal int64
	if _, err := fmt.Sscanf(cr, "bytes %d-%d/%d", &start, &end, &crTotal); err != nil {
		return fmt.Errorf("hybrid chunk %d: bad Content-Range %q", c.offset, cr)
	}
	if start != c.offset {
		return fmt.Errorf("hybrid chunk %d: Content-Range start %d != requested offset %d", c.offset, start, c.offset)
	}
	if end < start || end-start+1 != c.length {
		return fmt.Errorf("hybrid chunk %d: Content-Range %q length mismatch (want %d)", c.offset, cr, c.length)
	}
	return nil
}

// doChunkRequest 发起 Range 请求并校验状态码。
func (d *HybridDownloader) doChunkRequest(ctx context.Context, c chunk, link string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, link, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0")
	req.Header.Set("Referer", "https://mypikpak.com/") // 分享直链 CDN 校验来源
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", c.offset, c.offset+c.length-1))
	resp, err := d.client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusPartialContent && resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("hybrid chunk %d: HTTP %d", c.offset, resp.StatusCode)
	}
	return resp, nil
}

// writeChunkBody 把响应体按偏移写入预分配文件（WriteAt），校验写入字节数。
// **先校验 Content-Range 起始与请求 offset 对齐**（C1）——若服务器返回 206 但
// 内容起始偏移非 c.offset（CDN 异变/多节点不一致/链接指向不同文件），字节会写错
// 位置而 written==length 照常通过 → 静默落盘损坏。必须在写入前拦截。
func (d *HybridDownloader) writeChunkBody(resp *http.Response, c chunk, dc *downloadCtx) error {
	if err := d.verifyContentRange(resp, c, dc.currentTotal); err != nil {
		return err
	}
	f, err := os.OpenFile(dc.working, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	// per-chunk 进度：下载中字节实时回调。**该 chunk 的 Done 必须是本地累计**（written），
	// 不能是全局 prog（否则每个 chunk 都显示全局累计 → 超出 64MB + 全部一起涨）。
	idx := dc.chunkIndex(c.offset)
	progWithChunk := func(downloaded, total int64) {
		if dc.onProgress != nil {
			dc.onProgress(downloaded, total)
		}
	}
	chunkLocal := func(chunkDone int64) {
		if dc.chunkProgress != nil {
			dc.chunkProgress(ChunkInfo{
				Index: idx, Offset: c.offset, Length: c.length,
				Source: d.chunkSource(dc, c), Phase: "downloading",
				Done: chunkDone, Total: c.length,
			})
		}
		// 流式子块打点（2026-11-30）：每写满一个 1MiB 子块立即记位图，崩溃只重下未写满的那一块。
		// 此前位图只在 run 结束时记 ⇒ 新 chunk 的 run 就是整块，崩溃粒度实际是 chunk（32–64MiB）。
		d.markStreamedSubBlocks(dc, c, chunkDone)
	}
	written, werr := copyRangeToFile(resp.Body, f, c.offset, c.length, &dc.prog, dc.currentTotal, progWithChunk, chunkLocal)
	if werr != nil {
		return werr
	}
	if written != c.length {
		return fmt.Errorf("hybrid chunk %d: wrote %d, want %d", c.offset, written, c.length)
	}
	d.log.Info("hybrid chunk done", "offset", c.offset, "bytes", written)
	return nil
}

// copyRangeToFile 把 Range 响应体按偏移写入文件（WriteAt），返回写入字节数。
func copyRangeToFile(r io.Reader, f *os.File, offset int64, want int64, prog *atomic.Int64, total int64, onProgress downloader.ProgressFunc, onChunkLocal func(chunkDone int64)) (int64, error) {
	buf := make([]byte, 1<<20)
	var written int64
	for {
		n, rerr := r.Read(buf)
		if n > 0 {
			// 写盘 + 进度（全局 prog + per-chunk 本地）；写错返回错误
			wn, werr := writeChunkBytes(f, buf[:n], offset, written, prog, total, onProgress, onChunkLocal)
			if werr != nil {
				return written, werr
			}
			written = wn
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return written, rerr
		}
	}
	return written, nil
}

// writeChunkBytes 写一个缓冲块并更新进度（全局 + per-chunk），返回新 written。
func writeChunkBytes(f *os.File, p []byte, offset, base int64, prog *atomic.Int64, total int64, onProgress downloader.ProgressFunc, onChunkLocal func(chunkDone int64)) (int64, error) {
	if _, werr := f.WriteAt(p, offset+base); werr != nil {
		return 0, werr
	}
	base += int64(len(p))
	prog.Add(int64(len(p)))
	if onProgress != nil {
		onProgress(prog.Load(), total)
	}
	if onChunkLocal != nil {
		onChunkLocal(base)
	}
	return base, nil
}

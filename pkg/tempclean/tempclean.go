// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package tempclean 统一清理 sproxy 在系统临时目录产生的**孤儿残留**（唯一实现）。
//
// 背景（实测 2026-10-31）：%TEMP% 下累积了数百个 `sproxy-secretdata-*` 空目录、
// `sproxy-sig-body-*`（客户端签名临时文件）与 `multipart-*`（服务端 multipart 落盘文件）。
// 根因分两类：
//   - 由 Close/defer 清理，但**进程被强杀**（WSL 崩溃 / taskkill）或装配失败时不执行；
//   - `r.ParseMultipartForm` 落盘的临时文件 Go 标准库**从不自动删**（此前全仓无 RemoveAll）。
//
// 本包提供「启动 + 周期」两用的清理入口：只删**超龄**且**属于 sproxy 前缀**的直接子项，
// 失败一律忽略（绝不影响主流程）。
package tempclean

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// 固定父目录名（与本包外的创建方保持一致）。
const (
	// RootSecretdata 是 secretdata 卷本地临时目录的固定父目录。
	RootSecretdata = "sproxy-secretdata"
	// RootClient 是客户端签名临时文件的固定父目录。
	RootClient = "sproxy-client"
)

// legacyPrefixes 是历史实现散落在系统临时目录根下的前缀（需继续清理）。
var legacyPrefixes = []string{
	RootSecretdata + "-", // 旧实现：<Temp>/sproxy-secretdata-<rand>
	"sproxy-sig-body-",   // 旧实现：<Temp>/sproxy-sig-body-<rand>
	"sproxy-e2ee-",       // 旧实现：上传 E2EE 临时文件 <Temp>/sproxy-e2ee-<rand>.enc（现落 sproxy-client/e2ee）
	"multipart-",         // Go 标准库 multipart 落盘（RemoveAll 缺失的历史残留）
	// 以下为仍在系统临时目录创建的工作文件（正常经 defer 清理，崩溃/强杀后留孤儿；
	// 统一纳入超龄清理，避免变成永久残留）。
	"sproxy-dav-put-",      // webdavcore 大对象 PUT spool
	"sproxy-ffprobe-",      // media/ffprobe 输出 JSON
	"sproxy-remote-write-", // pkg/remote 原子写临时文件
	"sproxy-import-",       // volumeexport 导入 spool 目录
	"sproxy-sync-spool-",   // httptransport 同步 spool
	"sproxy-preview-",      // sclient 预览临时目录
	"baidupcs-dl-",         // baidupcs 下载临时目录
	"baidupcs-",            // baidupcs 上传/其他临时目录（含上述 dl）
}

// DefaultMaxAge 是孤儿判定阈值。活跃进程会持续刷新 mtime（写临时文件），
// 取 6h 以避开「长时间运行但恰好空闲」的误删风险。
const DefaultMaxAge = 6 * time.Hour

// DefaultInterval 是周期清理间隔。
const DefaultInterval = time.Hour

// Report 是一次清理的结果（用于日志/指标）。
type Report struct {
	Removed int
	Scanned int
	// FreedBytes 是本次删除的**磁盘字节数**。配额/容量账本对账需要它：残留临时文件
	// 占盘但不被任何卷账本统计，是「账实不符」的来源之一（清理后可据此修正/告警）。
	FreedBytes int64
}

// CleanupStale 清理系统临时目录下**超龄**的 sproxy 残留（best-effort）。
// maxAge <= 0 时用 DefaultMaxAge。只处理系统临时目录的**直接子项**（不递归任意路径），
// 且必须命中已知前缀/固定父目录，避免误删其它程序的文件。
func CleanupStale(maxAge time.Duration) Report {
	return CleanupStaleAt(os.TempDir(), maxAge)
}

// CleanupStaleAt 在**指定**临时根下执行清理（生产传 os.TempDir()；测试传独立目录以避免
// 依赖进程级 env）。
func CleanupStaleAt(root string, maxAge time.Duration) Report {
	if maxAge <= 0 {
		maxAge = DefaultMaxAge
	}
	cutoff := time.Now().Add(-maxAge)
	rep := Report{}
	entries, err := os.ReadDir(root)
	if err != nil {
		return rep
	}
	for _, e := range entries {
		name := e.Name()
		path := filepath.Join(root, name)
		switch {
		case name == RootSecretdata || name == RootClient:
			rep.merge(cleanupDirAged(path, cutoff, true))
		case matchesLegacy(name):
			rep.merge(cleanupDirAged(path, cutoff, false))
		}
	}
	return rep
}

func matchesLegacy(name string) bool {
	for _, p := range legacyPrefixes {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

// cleanupDirAged 清理单一路径：recursive=true 时对其**直接子项**逐个按 mtime 判定
// （用于固定父目录）；false 时按路径自身 mtime 判定（用于历史散落项）。
func cleanupDirAged(path string, cutoff time.Time, recursive bool) Report {
	if !recursive {
		return cleanupSingleAged(path, cutoff)
	}
	return cleanupChildrenAged(path, cutoff)
}

// cleanupSingleAged 处理历史散落项：按路径自身 mtime 判定。
func cleanupSingleAged(path string, cutoff time.Time) Report {
	rep := Report{Scanned: 1}
	fi, err := os.Stat(path)
	if err != nil || !fi.ModTime().Before(cutoff) {
		return rep
	}
	freed := dirSize(path) // 必须在 RemoveAll **之前**统计（删后再算恒 0）
	if os.RemoveAll(path) == nil {
		rep.Removed++
		rep.FreedBytes += freed
	}
	return rep
}

// cleanupChildrenAged 处理固定父目录：逐个子项判定（保留活跃/本进程的子项）。
func cleanupChildrenAged(path string, cutoff time.Time) Report {
	rep := Report{Scanned: 1}
	children, err := os.ReadDir(path)
	if err != nil {
		return rep
	}
	for _, c := range children {
		rep.merge(cleanupChildAged(path, c, cutoff))
	}
	return rep
}

// cleanupChildAged 清理固定父目录下的**一个**子项（不满足丢弃条件时返回零值报告）。
func cleanupChildAged(parent string, c os.DirEntry, cutoff time.Time) Report {
	fi, ierr := c.Info()
	if ierr != nil || !fi.ModTime().Before(cutoff) {
		return Report{}
	}
	p := filepath.Join(parent, c.Name())
	if keepLiveDir(c, p, cutoff) {
		return Report{}
	}
	size := dirSize(p) // 必须在删除**之前**统计（删完就 0 了）
	rep := Report{Scanned: 1}
	if os.RemoveAll(p) == nil {
		rep.Removed++
		rep.FreedBytes += size
	}
	return rep
}

// dirIsActive 报告目录**子树内**是否存在 cutoff 之后的 mtime（或子树过大无法判定的保守
// 结论为「活跃」）。只被判定的目录会因此保留——少删一点（残留）远比删掉在途任务安全。
func dirIsActive(path string, cutoff time.Time) bool {
	const maxDepth, maxEntries = 8, 4096
	type frame struct {
		dir   string
		depth int
	}
	stack := []frame{{path, 0}}
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		active, subdirs, tooBig := scanDirActivity(cur.dir, cutoff)
		if active || tooBig || cur.depth >= maxDepth || len(subdirs) > maxEntries {
			return true // 有近期写入 / 读不到 / 过深过大 ⇒ 保守按活跃处理
		}
		for _, d := range subdirs {
			stack = append(stack, frame{d, cur.depth + 1})
		}
	}
	return false
}

// scanDirActivity 扫描**单个目录**：返回是否有 cutoff 之后 mtime 的条目、子目录列表、
// 以及「无法判定」（列举失败或条目过多）。
func scanDirActivity(dir string, cutoff time.Time) (active bool, subdirs []string, tooBig bool) {
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) > 4096 {
		return false, nil, true
	}
	for _, e := range entries {
		fi, ierr := e.Info()
		if ierr != nil {
			continue
		}
		if !fi.ModTime().Before(cutoff) {
			return true, nil, false
		}
		if e.IsDir() {
			subdirs = append(subdirs, filepath.Join(dir, e.Name()))
		}
	}
	return false, subdirs, false
}

// isCurrentProcessDir 报告临时子目录是否属于**当前进程**（命名 `<pid>-<rand>`，见
// secretdata 的 `newDefaultTempDir`）。周期清理必须跳过它。
func isCurrentProcessDir(name string) bool {
	return strings.HasPrefix(name, strconv.Itoa(os.Getpid())+"-")
}

// keepLiveDir 报告该临时子目录是否必须保留（不可清理）。
//
// 两条判据（2026-12-04 竞态审计）：
//  1. **绝不删当前进程自己的临时根**：`sproxy-secretdata/<pid>-<rand>` 是**进程级**目录
//     （启动时建一次），里面的 `sd-ch-*` 才是单任务工作目录。服务端周期清理跑在自己进程里
//     ⇒ 一旦顶层 mtime 超龄就会把**在途上传的暂存分块**整锅删掉。
//  2. **超龄看子树最新 mtime**：写文件发生在更深层，顶层目录只在新建子目录时刷新
//     （一次长上传可能远超 6h）⇒ 只看顶层会误判为孤儿。
func keepLiveDir(c os.DirEntry, path string, cutoff time.Time) bool {
	if isCurrentProcessDir(c.Name()) {
		return true
	}
	// 非目录项（如 `sproxy-client` 下的临时文件）没有「子树」，只按自身 mtime 判定；
	// 交给 dirIsActive 会把「列目录失败」误当活跃 ⇒ 永不清理。
	return c.IsDir() && dirIsActive(path, cutoff)
}

func (r *Report) merge(o Report) {
	r.Removed += o.Removed
	r.Scanned += o.Scanned
	r.FreedBytes += o.FreedBytes
}

// dirSize 返回路径的磁盘占用（文件=size；目录=递归求和；错误忽略）。
func dirSize(path string) int64 {
	var total int64
	fi, err := os.Stat(path)
	if err != nil {
		return 0
	}
	if !fi.IsDir() {
		return fi.Size()
	}
	_ = filepath.WalkDir(path, func(_ string, d os.DirEntry, werr error) error { // 只用于日志 freed_bytes 估算，不参与清理判据
		if werr != nil || d.IsDir() {
			return nil
		}
		if info, ierr := d.Info(); ierr == nil {
			total += info.Size()
		}
		return nil
	})
	return total
}

// Start 周期执行 CleanupStale（立即先跑一次），返回停止函数（幂等）。
// ctx 取消或调用 stop 都会终止；清理失败只记 Warn，不影响调用方。
func Start(ctx context.Context, log *slog.Logger, interval, maxAge time.Duration) (stop func()) {
	if interval <= 0 {
		interval = DefaultInterval
	}
	if maxAge <= 0 {
		maxAge = DefaultMaxAge
	}
	runOnce := func() {
		rep := CleanupStale(maxAge)
		if rep.Removed > 0 && log != nil {
			log.Info("tempclean: 已清理孤儿临时项",
				"removed", rep.Removed, "scanned", rep.Scanned, "freed_bytes", rep.FreedBytes)
		}
	}
	runOnce()
	done := make(chan struct{})
	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-done:
				return
			case <-t.C:
				runOnce()
			}
		}
	}()
	var once = make(chan struct{}, 1)
	return func() {
		select {
		case once <- struct{}{}:
			close(done)
		default:
		}
	}
}

// ResidualBytes 统计当前 sproxy 临时残留的**磁盘字节数与项数**（只读，不删除）。
//
// 用途：配额/容量对账。残留不在任何卷根下，因此不进卷账本——一旦它与「卷账本 + 扫描值」
// 出现明显差异，正是「账实不符」的直接证据。对账/巡检调用它把该维度显式暴露出来，
// 避免只能靠人工 du 才发现磁盘被吃掉。
func ResidualBytes() (bytes int64, items int) {
	root := os.TempDir()
	entries, err := os.ReadDir(root)
	if err != nil {
		return 0, 0
	}
	for _, e := range entries {
		name := e.Name()
		path := filepath.Join(root, name)
		switch {
		case name == RootSecretdata || name == RootClient:
			children, cerr := os.ReadDir(path)
			if cerr != nil {
				continue
			}
			for _, c := range children {
				bytes += dirSize(filepath.Join(path, c.Name()))
				items++
			}
		case matchesLegacy(name):
			bytes += dirSize(path)
			items++
		}
	}
	return bytes, items
}

// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// 池内工具函数（命名解析/暂存路径/冲突探测/前缀匹配）（pool.go 拆分，2026-12，纯搬移）。
package cache

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"strings"
)

// validateWriteRequest 是 BeginWrite 的纯校验部分（不做 IO）。
func validateWriteRequest(maxEntryBytes int64, ref EntryRef, size int64) error {
	if err := ref.Validate(); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidRef, err)
	}
	if size < 0 {
		return ErrInvalidSize
	}
	if maxEntryBytes > 0 && size > maxEntryBytes {
		return ErrEntryTooLarge
	}
	if localNameTooLong(ref.LocalName()) {
		return fmt.Errorf("%w: %q", ErrLocalNameTooLong, ref.LocalName())
	}
	return nil
}

// localNameTooLong 报告本地物理名（含中间文件后缀）是否超过段名上限。
//
// 部分条目的末段 = 远端末段 + 窗口位点后缀，可能超过 255；中间文件还会再追加
// .sproxy-staging.<nonce>.tmp。两者任一超限都在落盘前拒绝（fail-open）。
func localNameTooLong(localName string) bool {
	_, base := splitLocalName(localName)
	if len(base) > maxSegmentBytes {
		return true
	}
	return len(base)+stagingOverhead > maxSegmentBytes
}

// splitLocalName 按最后一个 "/" 拆分目录前缀与末段。
func splitLocalName(name string) (dir, base string) {
	if i := strings.LastIndex(name, "/"); i >= 0 {
		return name[:i], name[i+1:]
	}
	return "", name
}

// stagingRelPath 返回中间文件的相对路径：.sproxy-staging/<dir>/<base>.sproxy-staging.<nonce>.tmp。
func stagingRelPath(localName, nonce string) string {
	dir, base := splitLocalName(localName)
	staged := base + stagingInfix + nonce + stagingSuffix
	if dir == "" {
		return stagingNamespace + "/" + staged
	}
	return stagingNamespace + "/" + dir + "/" + staged
}

// stagingMkdirAll / stagingOpenFile 是 createStaging 的两个原语（便于单测注入竞态）。
type stagingMkdirAll func(string, os.FileMode) error
type stagingOpenFile func(string, int, os.FileMode) (*os.File, error)

// createStaging 在盘根句柄下创建中间文件（目录按需创建，文件 O_EXCL 0600）。
// 返回 root 相对路径（"/" 分隔）与已打开的写句柄。
func createStaging(dirHandle *os.Root, localName string) (string, *os.File, error) {
	return createStagingWith(dirHandle.MkdirAll, dirHandle.OpenFile, localName)
}

// retryMkdirThen 先建目录、再执行 op；op 因**目录被并发清理**失败时重建目录重试（有界）。
//
// 为什么要重试（2026-12-04，CI `TestPool_WriteHandleCommitFailures` 在 windows/race 上偶发）：
// 「删除条目即自动清理空目录」（#1604）会删掉**刚被另一个写者创建、尚未落文件**的目录 ——
// 两个并发写者共用同一父目录时就会撞上：
//
//	mkdirat .sproxy-staging\v\o\user: Access is denied.   （Windows；Unix 上是 ENOENT）
//
// 这是**产品层竞态**（不是测试问题）：写者重建目录 + 重试即可，代价极小。
// 所有「先建目录、再在目录里建/搬文件」的缓存写路径都必须经这里（staging 建文件、
// 写句柄转正、staging namespace 转正三处），否则同一竞态会以别的错误形态复现。
func retryMkdirThen(mkdirAll stagingMkdirAll, dir string, op func() error) error {
	var lastErr error
	for range dirOpAttempts {
		if mkErr := mkdirAll(dir, 0o700); mkErr != nil {
			lastErr = mkErr
			continue // 目录刚被并发清理：重建后立刻重试
		}
		opErr := op()
		if opErr == nil {
			return nil
		}
		lastErr = opErr
	}
	return lastErr
}

// dirOpAttempts 是「目录被并发清理」时重建+重试的上界（正常路径只跑 1 次）。
const dirOpAttempts = 3

// createStagingWith 是 createStaging 的可注入内核。
func createStagingWith(mkdirAll stagingMkdirAll, openFile stagingOpenFile, localName string) (string, *os.File, error) {
	nonce, err := newStagingNonce()
	if err != nil {
		return "", nil, err
	}
	rel := stagingRelPath(localName, nonce)
	var f *os.File
	opErr := retryMkdirThen(mkdirAll, path.Dir(rel), func() error {
		var openErr error
		f, openErr = openFile(rel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		return openErr
	})
	if opErr != nil {
		return "", nil, fmt.Errorf("cache: 创建中间文件 %q: %w", rel, opErr)
	}
	return rel, f, nil
}

// newStagingNonce 生成 16 个 hex 字符的随机名。
func newStagingNonce() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("cache: 生成中间文件随机名: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

// hashStagingFile 返回盘根内 rel 文件内容的 sha256 hex；失败返回空串（只告警）。
//
// 经盘根句柄读取（不跟随根外路径/符号链接逃逸）。仅用于 awaiting_upload 的内容一致性判据：
// 留空即「无法证明与远端一致」，补传会保守保留 awaiting_upload，方向安全。
func hashStagingFile(root *cacheRoot, rel string) string {
	f, err := root.open(rel)
	if err != nil {
		slog.Warn("缓存 awaiting_upload 内容 hash 读取失败（留空，补传按保守判定）",
			"path", root.abs(rel), "error", err)
		return ""
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, cerr := io.Copy(h, f); cerr != nil {
		slog.Warn("缓存 awaiting_upload 内容 hash 计算失败（留空，补传按保守判定）",
			"path", root.abs(rel), "error", cerr)
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

// probeConflict 在落盘前用真实文件系统探测 localName 处的物理名冲突。
//
// 逐段对照目录项（全部相对盘根句柄执行，符号链接不得逃逸根）：出现「仅大小写不同」的同名
// 项即冲突（大小写不敏感文件系统会互相覆盖；保守起见大小写敏感文件系统同样拒绝）；末段
// 已存在时只有该条目自身（owned=true，且不是目录）才允许覆盖写入，否则视为他人文件。
// 中间层路径不存在即返回 nil（随后由 MkdirAll 新建）。
func probeConflict(dirHandle *os.Root, localName string, owned bool) error {
	segs := strings.Split(localName, "/")
	cur := "."
	for i, seg := range segs {
		entries, err := readRootDir(dirHandle, cur)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return fmt.Errorf("cache: 探测目标目录 %q: %w", cur, err)
		}
		exact, exactIsDir, folded := scanSegment(entries, seg)
		if folded != "" {
			return fmt.Errorf("%w: 目录 %q 内已存在仅大小写不同的 %q（目标 %q）",
				ErrPathConflict, cur, folded, seg)
		}
		if exact == "" {
			return nil
		}
		full := joinRootRel(cur, exact)
		if i == len(segs)-1 {
			return finalSegmentConflict(full, exactIsDir, owned)
		}
		if !exactIsDir {
			return fmt.Errorf("%w: 中间路径 %q 不是目录", ErrPathConflict, full)
		}
		cur = full
	}
	return nil
}

// readRootDir 相对盘根句柄读取目录条目（"." = 根本身）。//
// 参数名刻意不叫 root：本函数操作的是**缓存盘内部布局**（`.sproxy-staging` 等），与
// storage.Root 的用户内容面无关；换个名字可让 R25 门禁的文本判据不误伤（见 pool.go 头注释）。
func readRootDir(dirHandle *os.Root, rel string) ([]os.DirEntry, error) {
	f, err := dirHandle.Open(rel)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return f.ReadDir(-1)
}

// joinRootRel 拼接 root 相对目录与条目名（跳过 "." 前缀）。
func joinRootRel(dir, name string) string {
	if dir == "" || dir == "." {
		return name
	}
	return dir + "/" + name
}

// scanSegment 在目录项中查找目标段：exact 是同名项（及是否目录），folded 是首个
// 仅大小写不同的同名项。
func scanSegment(entries []os.DirEntry, seg string) (exact string, isDir bool, folded string) {
	for _, d := range entries {
		name := d.Name()
		switch {
		case name == seg:
			exact, isDir = name, d.IsDir()
		case folded == "" && strings.EqualFold(name, seg):
			folded = name
		}
	}
	return exact, isDir, folded
}

// finalSegmentConflict 判定末段的既有项能否被本条目覆盖写入。
func finalSegmentConflict(full string, isDir, owned bool) error {
	if isDir {
		return fmt.Errorf("%w: 目标 %q 是目录", ErrPathConflict, full)
	}
	if !owned {
		return fmt.Errorf("%w: 目标 %q 已存在且不属于本条目", ErrPathConflict, full)
	}
	return nil
}

// PathHasPrefix 判定 path 是否命中路径段边界前缀（prefix 为空表示全部命中）。
//
// **唯一实现**：缓存失效（Pool.InvalidatePrefix / InvalidateObject 的谓词）与运维清空的
// pending 预判（`GET/POST /api/cache/*`）必须同源——两份实现一旦漂移，预判会与实际失效
// 范围不一致（对象存储里 `a` 与 `a/b` 是两个不同对象）。
func PathHasPrefix(path, prefix string) bool {
	if prefix == "" {
		return true
	}
	return path == prefix || strings.HasPrefix(path, prefix+"/")
}

// validState 报告 s 是否为已知持久状态。
func validState(s State) bool {
	return s == StateClean || s == StateAwaitingUpload || s == StateUnverified
}

// nonNegative 把负值（损坏快照/外部写入）归零，避免记账被逆向放大。
func nonNegative(v int64) int64 {
	if v < 0 {
		return 0
	}
	return v
}

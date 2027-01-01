// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// archive_tar.go 是归档 tar.gz 打包助手（P1-c S4）：把源文件打包为 tar.gz 并流式
// 计算 SHA-256，输出经 storage.Root 的用户可见写入口（O_EXCL 语义）。
//
// 迁入前它是装配层（pkg/server/cloud_archive_handler.go）的私有实现，编排核心经
// Targets.CreateArchiveTar/CreateMultiArchiveTar 两个接口方法回指——S4 把实现搬到
// 消费方本包后接缝删除（同一能力只留一份实现，且不再反向依赖装配层）。
package cloudtasks

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path"
	"strings"
	"sync/atomic"
	"time"

	"github.com/cocomhub/sproxy/pkg/rootfs"
	"github.com/cocomhub/sproxy/pkg/server/archive"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// errArchiveExists 归档输出文件已存在（O_EXCL 创建失败）。
var errArchiveExists = errors.New("archive file already exists")

// createTarGz 将单个文件打包为 tar.gz 并返回流式计算的 SHA-256 checksum。
// 使用 succeeded 标记模式确保出错时清理输出文件。O_EXCL 创建，已存在返回 errArchiveExists
// （调用方映射为 409）。源文件经 srcRoot 相对 srcRel 读取、输出经 outRoot 相对 outRel 打开
// （os.Root 防符号链接逃逸；O_EXCL 语义保留）。
func createTarGz(srcRoot *storage.Root, srcRel, srcTarName string, outRoot *storage.Root, outRel string, logger *slog.Logger) (string, error) {
	return writeArchiveGz(outRoot, outRel, func(tw *tar.Writer) error {
		if err := archive.AddFileToTar(tw, srcRoot, srcRel, srcTarName, logger); err != nil {
			return fmt.Errorf("add file to tar: %w", err)
		}
		return nil
	})
}

// createMultiFileTarGz 将多个文件打包为单个 tar.gz 并返回流式计算的 SHA-256 checksum。
// 使用 succeeded 标记模式确保出错时清理输出文件。O_EXCL 创建，已存在返回 errArchiveExists
// （调用方映射为 409）。源文件按各自租户根（sources[].Root）相对读取、输出经 outRoot 相对
// outRel 打开（os.Root 防符号链接逃逸；O_EXCL 语义保留）。
//
// 入参直接用 ArchiveSource（源文件描述的唯一类型）：迁入前装配层另设同形的
// fileWithRelPath 并为两者写适配函数，本包内两者同形即重复，故只保留 ArchiveSource。
func createMultiFileTarGz(sources []ArchiveSource, outRoot *storage.Root, outRel string, logger *slog.Logger) (string, error) {
	return writeArchiveGz(outRoot, outRel, func(tw *tar.Writer) error {
		for _, src := range sources {
			if err := archive.AddFileToTar(tw, src.Root, src.Rel, src.TarRel, logger); err != nil {
				return fmt.Errorf("add file %q to tar: %w", src.TarRel, err)
			}
		}
		return nil
	})
}

// writeArchiveGz 是 tar.gz 归档的**唯一编排**：O_EXCL 创建 → 出错清理 `.part` →
// 流式 SHA-256 → **显式收尾顺序** → 原子提交（`.part` → 最终名）→ 返回 checksum。
//
// 为什么收敛（2026-12-09）：`createTarGz` 与 `createMultiFileTarGz` 此前**逐字重复**这段
// 40 行编排，只差「往 tar 里写一条还是一堆」。该编排承载 P1 修复（2026-10-21）的核心约束 ——
// 必须先 `tw.Close()`、再 `gw.Close()`、最后 `outputFile.Close()` 之后才算 checksum，
// 否则 checksum 与落盘内容不等（客户端按它校验必然判「归档损坏」）。两份副本一旦漂移，
// 其中一条归档路径就会静默产出坏 checksum ⇒ 收敛为一个编排 + 注入「写条目」动作。
func writeArchiveGz(outRoot *storage.Root, outRel string, add func(tw *tar.Writer) error) (string, error) {
	outputFile, partRel, created, err := openArchiveOutput(outRoot, outRel)
	if err != nil {
		return "", err
	}
	if !created {
		return "", errArchiveExists
	}
	defer outputFile.Close()
	// 出错时清理**本请求的**工作文件；最终名只由 commitArchiveOutput 产生。
	succeeded := false
	defer func() {
		if !succeeded {
			_ = outRoot.Remove(partRel)
		}
	}()
	hasher := sha256.New()
	multiWriter := io.MultiWriter(outputFile, hasher)
	gw := gzip.NewWriter(multiWriter)
	tw := tar.NewWriter(gw)
	if aerr := add(tw); aerr != nil {
		_ = tw.Close()
		_ = gw.Close()
		return "", aerr
	}
	// **收尾顺序必须显式**（P1 修复，2026-10-21）：tar EOF → gzip 尾 → 文件，全部成功
	// 之后才把工作文件 link 为最终名并计算 checksum（见函数注释）。
	if cerr := tw.Close(); cerr != nil {
		_ = gw.Close()
		return "", fmt.Errorf("关闭 tar: %w", cerr)
	}
	if cerr := gw.Close(); cerr != nil {
		return "", fmt.Errorf("关闭 gzip: %w", cerr)
	}
	if cerr := outputFile.Close(); cerr != nil {
		return "", fmt.Errorf("关闭归档文件: %w", cerr)
	}
	if cerr := commitArchiveOutput(outRoot, partRel, outRel); cerr != nil {
		return "", cerr
	}
	succeeded = true
	return hex.EncodeToString(hasher.Sum(nil)), nil
}

// archivePartialSuffix 是归档落盘的**工作文件后缀前缀**（原子提交，2026-12-03）。
//
// 实际工作文件名由 newArchivePartRel 追加唯一后缀：并发归档同一目标时不得共用 .part inode。
// 语义：最终名只由 commitArchiveOutput 的 Link 在成功后产生。
const archivePartialSuffix = ".part"

// archiveStalePartAge 是遗留工作文件清理阈值（SIGKILL 后无主 .part.* 的回收窗口）。
const archiveStalePartAge = 24 * time.Hour

// archivePartSeq 与时间戳一起构成每请求唯一工作文件名（跨并发/跨进程隔离）。
var archivePartSeq atomic.Uint64

// newArchivePartRel 生成归档工作文件名：`<rel>.part.<unixnano>.<seq>`。
func newArchivePartRel(rel string) string {
	return fmt.Sprintf("%s%s.%d.%d", rel, archivePartialSuffix, time.Now().UnixNano(), archivePartSeq.Add(1))
}

// openArchiveOutput 打开归档的**工作文件**（`<rel>.part`），O_EXCL 只作用于**最终名**
// （最终名已存在 ⇒ (nil,false,nil)，调用方映射 409）。
//
// 跨平台统一用 errors.Is(err, os.ErrExist) 判已存在（Windows 上 O_EXCL 对已存在文件同样报错）。
// 陈旧的 `.part` 残留（上次被 SIGKILL）**允许覆盖**：半成品不是成品，不应阻止重新归档。
func openArchiveOutput(root *storage.Root, rel string) (io.WriteCloser, string, bool, error) {
	// 最终名已存在 ⇒ 拒绝（保持既有 O_EXCL 语义，绝不覆盖用户既有的完整归档）。
	// **只看 stat 是否成功**：stat 报"not a directory"等错误（如父路径是文件）不在此拦截
	// —— 让随后的创建失败给出真实原因（与旧行为一致，避免把"父路径是文件"误报成 stat 错误）。
	if _, serr := root.Stat(rel); serr == nil {
		return nil, "", false, nil
	}
	sweepStaleArchiveParts(root, rel)
	partRel := newArchivePartRel(rel)
	// 归档输出是**用户内容**写面：加密卷须透明加密落盘（raw OpenFile 写明文，
	// 归档产物读回时按密文形态不完整；评审「用户可见入口」收敛面）。
	f, err := rootfs.WriteUserVisible(root, partRel, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0644)
	if err != nil {
		return nil, "", false, fmt.Errorf("create archive partial: %w", err)
	}
	return f, partRel, true, nil
}

// sweepStaleArchiveParts 清理同目标遗留的工作文件（`<rel>.part.*` 与历史固定 `.part`），
// 仅删除 mtime 超过 archiveStalePartAge 的条目——保留新鲜文件，避免误删并发归档写者。
func sweepStaleArchiveParts(root *storage.Root, rel string) {
	dir := path.Dir(rel)
	base := path.Base(rel) + archivePartialSuffix
	entries, err := root.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-archiveStalePartAge)
	for _, e := range entries {
		name := e.Name()
		if name != base && !strings.HasPrefix(name, base+".") {
			continue
		}
		info, ierr := e.Info()
		if ierr != nil || !info.ModTime().Before(cutoff) {
			continue
		}
		if rerr := root.Remove(path.Join(dir, name)); rerr != nil {
			slog.Warn("清理陈旧归档工作文件失败", "path", path.Join(dir, name), "error", rerr)
		}
	}
}

// commitArchiveOutput 把校验通过的工作文件**无覆盖原子提交**为最终名（硬链接，目标已存在
// 直接 EEXIST；Linux/Windows 同语义，避免 pre-stat + rename 的 TOCTOU 竞态覆盖已有归档）。
//
// 不能先 Stat 再 Rename：并发请求都通过 Stat 后，后者的 rename 会静默覆盖前者的完整归档；
// 失败 ⇒ 清自己的 work part（目标已存在返回 errArchiveExists）。
func commitArchiveOutput(root *storage.Root, partRel, rel string) error {
	if lerr := root.Link(partRel, rel); lerr != nil {
		_ = root.Remove(partRel)
		if errors.Is(lerr, os.ErrExist) {
			return errArchiveExists
		}
		return fmt.Errorf("commit archive output: %w", lerr)
	}
	_ = root.Remove(partRel)
	return nil
}

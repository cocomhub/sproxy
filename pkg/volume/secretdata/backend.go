// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

import (
	"context" //nolint:gosec // 密文块 md5（baidupcs ETag 复核/秒传基准），非安全用途
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// backend 是 ExternalBackend 实现。
type backend struct {
	fs *SecretdataFS
	// erasureSingleWarn 统计本实例「erasure × single」告警次数（测试断言用；per-instance
	// 避免包级全局计数器在并行用例间交叉污染）。
	erasureSingleWarn int32
	// settingsStore 是卷设置分区的持久化后端（装配层在 StateStore 就绪后经
	// SetSettingsStore 注入；nil = 无持久化 ⇒ 分区只读）。接口值用 atomic.Pointer 包装，
	// 便于装配后替换且读侧无锁。
	settingsStore settingsStoreField
}

func (b *backend) FS() syncpkg.FS { return b.fs }

// Ping 实现 registry.HealthProbe：经底层源视图根目录列举做有界探测（超时由 Prober 注入 ctx）。
// 卷健康徽标应反映真实源存储可达性，而不是因加密/封装包装退化为 unknown。
func (b *backend) Ping(ctx context.Context) error {
	if b == nil || b.fs == nil || b.fs.inner == nil {
		return fmt.Errorf("secretdata backend: 未初始化")
	}
	_, err := b.fs.inner.ListDir(ctx, "")
	return err
}

var _ registry.HealthProbe = (*backend)(nil)

// BlobResolver 实现 registry.BlobResolverProvider：把物理（密文）blob 映射回原始文件与区间
// （缓存运维面「按原始文件聚合」的数据来源）。装配层经 backend 断言登记，不直接调 FS()。
func (b *backend) BlobResolver() syncpkg.BlobToLogicalResolver {
	if b == nil || b.fs == nil {
		return nil
	}
	return b.fs
}

// StartMetaPrewarm 实现 `registry.MetaPrewarmer`（可选能力）：**转发**给内部 FS。
// 装配层经**后端句柄**断言本能力即可，**无需 `FS()`**（避免 R27 直连点）。
func (b *backend) StartMetaPrewarm(ctx context.Context) { b.fs.StartMetaPrewarm(ctx) }

// RepairChunksFromLocalSource 实现 `registry.ChunkRepairer`（可选后端能力）：
// **转发**给内部 FS（装配/API 层经后端句柄断言即可，无需 `FS()`）。
func (b *backend) RepairChunksFromLocalSource(ctx context.Context, rel, sourcePath, backupDir string, dryRun bool) (registry.ChunkRepairReport, error) {
	rep, err := b.fs.RepairChunksFromLocalSource(ctx, rel, sourcePath, backupDir, dryRun)
	if err != nil {
		return registry.ChunkRepairReport{}, err
	}
	return toRegistryRepairReport(rep), nil
}

// toRegistryRepairReport 把领域修复报告转成注册表视图。
//
// 2026-12-09 收敛：`RepairReport` 已是 `registry.ChunkRepairReport` 的**别名**（同一类型），
// 故这里退化为一次类型转换 —— 不可能再出现「字段漏拷导致 API 少返回一项」。
func toRegistryRepairReport(rep RepairReport) registry.ChunkRepairReport {
	return registry.ChunkRepairReport(rep)
}

// RepairChunksFromMetaSource 实现 registry.ChunkMetaSourceRepairer（解析 meta.source_url 后修复）。
func (b *backend) RepairChunksFromMetaSource(ctx context.Context, rel, backupDir string, dryRun bool,
	resolve func(ctx context.Context, sourceURL string, size int64, name string) (string, error)) (registry.ChunkRepairReport, error) {
	rep, err := b.fs.RepairChunksFromMetaSourceWith(ctx, rel, backupDir, dryRun, resolve, b.fs.opts.RepairAccountLinkResolver)
	if err != nil {
		return registry.ChunkRepairReport{}, err
	}
	return toRegistryRepairReport(rep), nil
}

// RepairChunksFromParity 实现 registry.ChunkParityRepairer（无外部源自愈）。
func (b *backend) RepairChunksFromParity(ctx context.Context, rel, backupDir string, dryRun bool) (registry.ChunkRepairReport, error) {
	rep, err := b.fs.RepairChunksFromParity(ctx, rel, backupDir, dryRun)
	if err != nil {
		return registry.ChunkRepairReport{}, err
	}
	return toRegistryRepairReport(rep), nil
}

// RepairChunksFromVolumeCopy 实现 registry.ChunkVolumeCopyRepairer（卷内同内容副本作为源）。
func (b *backend) RepairChunksFromVolumeCopy(ctx context.Context, rel, backupDir string, dryRun bool) (registry.ChunkRepairReport, error) {
	rep, err := b.fs.RepairChunksFromVolumeCopy(ctx, rel, backupDir, dryRun)
	if err != nil {
		return registry.ChunkRepairReport{}, err
	}
	return toRegistryRepairReport(rep), nil
}

// ReclaimStrayMetas 实现 registry.StrayMetaReclaimer（回收索引外 meta + 无引用分块）。
func (b *backend) ReclaimStrayMetas(ctx context.Context, backupDir string, dryRun bool) (registry.StrayReclaimReport, error) {
	rep, err := b.fs.ReclaimStrayMetas(ctx, backupDir, dryRun)
	if err != nil {
		return registry.StrayReclaimReport{}, err
	}
	out := registry.StrayReclaimReport{
		DryRun: rep.DryRun, Candidates: rep.Candidates, Reclaimed: rep.Reclaimed,
		ChunksDeleted: rep.ChunksDeleted, BytesFreed: rep.BytesFreed, Skipped: rep.Skipped,
	}
	for _, it := range rep.Items {
		out.Items = append(out.Items, fmt.Sprintf("%s/%s size=%d chunk_refs=%d deleted_chunks=%d",
			it.Container, it.Meta, it.Size, it.ChunkRefs, it.Chunks))
	}
	return out, nil
}

// ReclaimOrphanChunks 实现 registry.OrphanChunkReclaimer（回收无任何 meta 引用的分块）。
func (b *backend) ReclaimOrphanChunks(ctx context.Context, backupDir string, dryRun bool) (registry.OrphanReclaimReport, error) {
	rep, err := b.fs.ReclaimOrphanChunks(ctx, backupDir, dryRun)
	if err != nil {
		return registry.OrphanReclaimReport{}, err
	}
	return registry.OrphanReclaimReport{
		DryRun: rep.DryRun, Candidates: rep.Candidates, Reclaimed: rep.Reclaimed,
		Items: rep.Items, Skipped: rep.Skipped, Manifest: rep.Manifest,
	}, nil
}

// RunGC 实现 registry.GarbageCollector（显式触发一次卷内 GC）。
func (b *backend) RunGC(ctx context.Context) (int, error) { return b.fs.GC(ctx) }

// RefreshPhase 实现 registry.RefreshPhaseReporter（重建阶段可观测）。
func (b *backend) RefreshPhase() string { return b.fs.RefreshPhase() }

// RepairChunksFromURL 实现 registry.ChunkURLRepairer（远端直链补缺失分块）。
func (b *backend) RepairChunksFromURL(ctx context.Context, rel, rawURL string, allowHosts []string,
	backupDir string, dryRun bool) (registry.ChunkRepairReport, error) {
	rep, err := b.fs.RepairChunksFromURL(ctx, rel, rawURL, allowHosts, backupDir, dryRun)
	if err != nil {
		return registry.ChunkRepairReport{}, err
	}
	return toRegistryRepairReport(rep), nil
}

// 编译期断言：secretdata 后端必须提供「只修缺失分块」能力。
var _ registry.ChunkRepairer = (*backend)(nil)

// 编译期断言：secretdata 后端提供「按 meta.source_url 自动解析修复」的可选能力。
var _ registry.ChunkMetaSourceRepairer = (*backend)(nil)

// 编译期断言：secretdata 后端提供「从 parity 自愈缺失分块」的可选能力。
var _ registry.ChunkParityRepairer = (*backend)(nil)

// 编译期断言：secretdata 后端提供「重建阶段可观测」的可选能力。
var _ registry.RefreshPhaseReporter = (*backend)(nil)

// 编译期断言：secretdata 后端提供「从远端直链补缺失分块」的可选能力。
var _ registry.ChunkURLRepairer = (*backend)(nil)

// 编译期断言：secretdata 后端必须提供该可选能力。
var _ registry.MetaPrewarmer = (*backend)(nil)

// RefreshIndex 实现 registry.IndexRefresher：显式重扫底层并原子重建内存索引（S5，2026-10-27）。
// 服务端 `sclient volume refresh <卷>` / Web UI 卷面板刷新按钮触发——收敛「卷被本进程外
// 修改（网盘 App / 另一实例）后的幽灵条目/旧哈希」。
func (b *backend) RefreshIndex(ctx context.Context) error {
	return b.fs.RefreshIndex(ctx)
}

// OpenURL 实现 registry.URLResolver：解析 `secretdata://<卷>/<路径>` → 解密返回内容。
// 客户端转存后经 ResolveURL(secretdata://<卷>/<rel>) 取用加密卷文件。
func (b *backend) OpenURL(ctx context.Context, urlStr string) (io.ReadCloser, error) {
	u, err := url.Parse(urlStr)
	if err != nil {
		return nil, fmt.Errorf("secretdata: OpenURL 解析 %q 失败: %w", urlStr, err)
	}
	if !strings.EqualFold(u.Scheme, "secretdata") {
		return nil, fmt.Errorf("secretdata: 不支持 scheme %q（需 secretdata://）", u.Scheme)
	}
	rel := strings.TrimPrefix(u.Path, "/")
	rel = strings.TrimSpace(rel)
	if rel == "" {
		return nil, fmt.Errorf("secretdata: OpenURL 缺路径（需 secretdata://<卷>/<路径>）")
	}
	return b.fs.OpenRead(ctx, rel)
}
func (b *backend) Close() error {
	if b.fs.gcCancel != nil {
		b.fs.gcCancel() // 停止后台 GC goroutine
	}
	b.fs.snapshotRebuildOnce.Do(func() {
		if b.fs.snapshotRebuildStop != nil {
			close(b.fs.snapshotRebuildStop) // 停止写后异步快照重建（避免关闭后仍写盘）
		}
	})
	if b.fs.stageDL != nil {
		_ = b.fs.stageDL.close() // 窗口级缓存下载器（池由装配层所有，本层不关闭）
	}
	// 仅清理 NewFS 自建的随机临时目录；显式配置的 TempDir 归调用方所有，不碰。
	if b.fs.ownedTemp {
		return os.RemoveAll(b.fs.temp)
	}
	return nil
}

var _ registry.ExternalBackend = (*backend)(nil)

// NewBackend 构造 secretdata 的 registry.ExternalBackend。底层 target FS 由装配层注入
// （NewFS 负责构造）；v.Extra 只消费 target 元数据用于错误文案与类型判定。
func NewBackend(ctx context.Context, v volume.Volume, inner syncpkg.FS, opts Options) (registry.ExternalBackend, error) {
	if v.Type == "" || v.Type == volume.TypeLocal {
		return nil, fmt.Errorf("secretdata backend: 卷 %q 类型 %q 不是外部 secretdata 卷", v.Name, v.Type)
	}
	if inner == nil {
		return nil, fmt.Errorf("secretdata backend: 卷 %q 底层 FS 未注入", v.Name)
	}
	fs, err := NewFS(inner, opts, ctx)
	if err != nil {
		return nil, fmt.Errorf("secretdata backend: 卷 %q FS 构造失败: %w", v.Name, err)
	}
	return &backend{fs: fs}, nil
}

// NewBackendMultiplicas 构造多副本 secretdata 的 registry.ExternalBackend（生产多 target
// 装配）。primary 是主底层 FS，replicas 是副本底层 FS（写入复制到全部 target、读主失败
// 回退副本、删除 Multi 删）。replicas 为空退化为单卷（等价 NewBackend）。底层 FS 由装配
// 层解析 extra.targets（多 local root）注入。
func NewBackendMultiplicas(ctx context.Context, v volume.Volume, primary syncpkg.FS, replicas []syncpkg.FS, opts Options) (registry.ExternalBackend, error) {
	if v.Type == "" || v.Type == volume.TypeLocal {
		return nil, fmt.Errorf("secretdata backend: 卷 %q 类型 %q 不是外部 secretdata 卷", v.Name, v.Type)
	}
	if primary == nil {
		return nil, fmt.Errorf("secretdata backend: 卷 %q 主底层 FS 未注入", v.Name)
	}
	fs, err := NewFSMultiplicas(primary, replicas, opts, ctx)
	if err != nil {
		return nil, fmt.Errorf("secretdata backend: 卷 %q 多 target FS 构造失败: %w", v.Name, err)
	}
	return &backend{fs: fs}, nil
}

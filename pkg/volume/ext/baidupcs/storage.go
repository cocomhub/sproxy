// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// storage.go 承载 BaiduPCS 卷存储的**类型、构造与文件系统级操作**：StorageConfig/Storage/
// ObjectMeta 类型、NewStorage 装配、以及 List/Delete/Move/Copy 等 sync.FS 级操作。
//
// 为什么 Delete/Move 与类型同文件：`dlinkCache` 字段声明与其失效调用
// （`invalidateDlink(`）必须同文件——R39 门禁用「字段 + 失效调用同文件」判定
// 「持有派生缓存的实现是否在删除路径失效」，拆开会让门禁假红（见 docs/architecture.md
// 「远端派生状态缓存与删除失效纪律」）。
//
// 文件分工（2026-12 拆分，纯搬移）：
//
//	storage.go             类型/构造 + List/Delete/Move/Copy
//	storage_put.go         Put 主链（stage/retry/attempt）
//	storage_put_verify.go  上传后校验（block_list / md5 对账 / rapid 刷新）
//	storage_stage.go       暂存与块 MD5 计算
//	storage_read.go        Get/Stat/Exists/DirectURL/List(ListNames)
//	storage_visible.go     可见性等待、批量校验与 RapidRefresh
package baidupcs

import (
	"context" //nolint:gosec // 百度网盘 API 需要 md5（秒传/ETag），非安全用途
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"

	"github.com/cocomhub/sproxy/pkg/audit"
	"github.com/cocomhub/sproxy/pkg/httpc"
	"github.com/cocomhub/sproxy/pkg/netutil"
	"github.com/cocomhub/sproxy/pkg/waitq"
)

// maxPutAttempts 限制上传后 ETag 复核不匹配时的重试次数，避免 Baidu PCS
// 分片上传 ETag 语义差异导致无界重传 DoS（cocom 沉淀的稳定性保障）。
const maxPutAttempts = 3

// StorageConfig 是百度网盘 Storage 配置。
type StorageConfig struct {
	// Root 是网盘根路径（如 /baidu）；空 = "/"。
	Root string
	// TempDir 是本地临时目录（下载/上传中转）；空 = os.TempDir()。
	TempDir string
	// BDUSS 是百度网盘登录凭据（库兜底需要）；空 = 仅二进制模式。
	BDUSS string
	// BinaryPath 是 BaiduPCS-Go 可执行路径；空 = PATH 查找。
	BinaryPath string
	// Adapter 是底层执行器（二进制优先或库）；空 = 默认装配 binary+library 双路径。
	Adapter Adapter
	// Reconcile 可选：待 md5 复查项的上报口（装配层提供，可闭包卷名）。
	// nil ⇒ 仅保留本地副本并告警，不登记事项（不会自动重试）。
	Reconcile ReconcileReporter
	// Logger 是日志。
	Logger *slog.Logger
	// AllowLibraryUpload 允许**上传**在二进制失败时回退到库实现（默认 false = 禁止）。
	// 见 `AdapterConfig.AllowLibraryUpload`：库上传实测小文件 ~90s 且不响应 ctx ⇒ 默认 fail-closed。
	AllowLibraryUpload bool
	// UploadCore 选择上传编排内核（见 uploadcore_wiring.go）：
	// 空/"" = auto（内核优先，失败一次降级既有路径 + WARN）；"nucleus" 只用内核；
	// "legacy" 只用既有路径。**默认空字符串**（硬规则 7c：string 配置默认空值）。
	UploadCore string
	// Audit 是可选审计服务：装配后内核用 `pkg/audit` 作用域 WAL（崩溃续传）；
	// nil ⇒ 内核用空 WAL（流程一致，但无跨进程续传）。
	Audit *audit.Service
	// UploadConcurrency 是**每卷同时进行的上传动作数上限**（见 upload_gate.go）：
	// **0 或负数 ⇒ 不启用闸门**（缺省，保持既有并发行为）；显式 1..32 才启用
	// （> MaxUploadConcurrency(32) ⇒ 钳到上限；建议值见 RecommendedUploadConcurrency）。
	// 用途：防「块级并发 × 分片并发 × 卷数」叠乘触发百度风控（31034）。
	UploadConcurrency int
}

// _ 编译期断言：Storage 满足 StorageAPI（sync.FS 适配层消费的最小接口）。
// P3 遗留缺口：此前 StorageAPI 含 Copy 但 *Storage 未实现（接口断言缺失未暴露）；
// P4 装配（NewVolumeBackend 收 StorageAPI）暴露后补 Copy（Get+Put 组合）。
var _ StorageAPI = (*Storage)(nil)

type ObjectMeta struct {
	Key     string
	Size    int64
	ETag    string
	ModTime time.Time
	IsDir   bool
	// MD5Unreliable 标记 ETag 并非权威整文件 md5（如 `meta` 输出 `md5 (可能不正确)`——
	// 服务端对分片上传的 md5 可能为片组合/标注不可信）。上传后 ETag 复核须据此跳过
	// 相等断言（否则 binary-only 模式 ≥4MiB 上传必然 3 轮全量重传后失败，EXT-2）。
	MD5Unreliable bool
	// BlockList 是远端对象的**分块 md5 列表**（按 4 MiB 分块；仅库 `FilesDirectoriesMeta`
	// 路径可取，父目录列举与 binary `ls -l` **均不含**该信息 ⇒ 通常为空）。
	// 用途：上传后用 `reconcileBlockList` 与本地 `stagedUpload.blockMD5s` **逐块对账**
	// （`docs/external-dependencies.md` §7.8.5 实测：与本地 4 MiB 分块同构、**T+0 可用**）。
	BlockList []string
	// SizeSlack 是 Size 的**显示舍入误差上界**（0 = Size 为精确字节值）。
	// binary `ls -l` 只给 2 位小数的**人类可读**大小（如 `1.37MB`）⇒ 解析值与真实值可差
	// 半个刻度（MB ⇒ ±5242B）⇒ 一切以 Size 做**字节精确**比较的判据必须计入本界，否则会
	// 把「显示四舍五入」误判为「内容不一致」（实测 2026-11-17：1 MB 写入恒 500 ✗）。
	// 精确来源（库 `FilesDirectoriesMeta` / binary `meta` 的「文件大小 4712617」）⇒ 0。
	SizeSlack int64
}

// Storage 是百度网盘存储后端。
type Storage struct {
	root    string
	temp    string
	adapter Adapter
	// sampleReader 是抽样读回的**注入 seam**（nil ⇒ 用 Storage.GetRange；测试注入替身）。
	// 按仓库纪律：测试注入一律走**结构体字段**（构造/装配期设定），不用包级变量替换。
	sampleReader func(ctx context.Context, key string, offset, size int64) (io.ReadCloser, error)
	// pendingQuota 是「待复查副本」的**专用配额作用域**（方案 A；装配后经 SetStagingQuota 注入）。
	// nil ⇒ 不记账（仅保留副本）。与 FS 层"用户上传在途"记账**分账**，避免双重计量。
	pendingQuota syncpkg.StagingQuotaTracker
	// reconcile 是可选上报口（装配层注入）：把「内容已确认在云端但 md5 未收敛」的
	// 待复查项登记到事项中心（`KindBlobMD5Unconverged`）。nil ⇒ 不登记（仅保留副本 + 告警）。
	reconcile ReconcileReporter
	log       *slog.Logger
	// httpc 是 Range GET 专用客户端（评审 I4 修复：禁 http.DefaultClient/共享
	// DefaultTransport——dlink 拉取无 per-host 超时/连接池上限会占住全局池拖累
	// 同进程其它外部请求）。per-instance 独立连接池 + ResponseHeaderTimeout 兜底。
	// 2026-11-08：由裸 `*http.Client` 改为 `httpc.Client`（Bundle 重试编排）——
	// dlink 来自 CDN，瞬时 5xx/抖动此前直接让分块读失败，现按 GET 幂等自动重试。
	httpc *httpc.Client

	// dlinkMu 串行化签发（同 key 并发段读只签一次）。
	dlinkMu sync.Mutex
	// dlinkCache 是有界 LRU 直链缓存（2026-10-25，见 dlink_cache.go）：TTL 1h
	// （8h 签名的 1/8，失效先于签名到期）+ 容量上限淘汰最久未用。
	// 同一文件的多次 Range GET（含大块持续下载 >1 分钟）复用同一张直链，避免使用中
	// 过期重签（每次 ~0.3s）；失效（CDN 非 206）⇒ 清除并重签一次（自愈）。
	dlinkCache *dlinkLRU
	// statVisibleWait 是「上传后等待目标可见」的总窗口（0 = DefaultStatVisibleMaxWait）。
	// 结构体内部字段（只经 NewStorage 注入），便于测试用短窗口覆盖 90s 常量。
	statVisibleWait time.Duration

	// auditSvc 是可选审计服务（内核 WAL/续传用，见 uploadcore_wiring.go）。
	auditSvc *audit.Service
	// coreMode 是归一化后的上传内核开关（"auto"/"nucleus"/"legacy"）。
	coreMode string
	// coreDisabledAt 是本进程的降级时刻（UnixNano；0 = 未降级）。**G3**：降级带**冷却窗口**，
	// 窗口过后允许再试内核——此前"一次失败即本进程永久降级"会让偶发抖动造成能力长期丢失。
	coreDisabledAt atomic.Int64
	// coreDegradeRetry 是"降级冷却结束后重新尝试内核"的次数（可观测：降级是否真有恢复机会）。
	coreDegradeRetry atomic.Int64
	// coreCooldown 是降级冷却窗口（结构体私有字段；NewStorage 注入默认值，测试可缩短）。
	coreCooldown time.Duration
	// coreNow 是时钟（默认 time.Now；测试注入假时钟，避免 sleep）。
	coreNow func() time.Time
	// coreUpload 是内核上传动作（默认 s.uploadViaCore；测试注入以确定性驱动成功/失败）。
	coreUpload coreUploadFunc
	// 上传内核路径统计（见 UploadCoreStats；原子计数，无锁）。
	coreStatUsed, coreStatDegraded, coreStatFailed, coreStatLegacyMode, coreStatNoDeps atomic.Int64
	// uploadGate 是每卷上传并发闸（G2，见 upload_gate.go）；uploadSlots 是其槽位资源适配器。
	uploadGate  *waitq.Queue
	uploadSlots *uploadSlotResource
	// uploadLimit 是归一化后的并发上限（测试/日志/指标可读）。
	uploadLimit int
}

// UploadCoreStats 是上传内核的**累计路径统计**（生产可观测：内核到底在不在跑、为何没跑）。
//
// 口径：Used = 走内核的次数（无论成败）；其余为"没走内核/内核失败"的分因计数。
// 集成点：装配层可将其桥接到 /metrics（当前外部后端尚无指标面，见 docs/external-dependencies.md §7.8.3）。
type UploadCoreStats struct {
	Used       int64 // 走内核（含成功/失败）
	Degraded   int64 // auto 模式下内核失败 ⇒ 本进程降级
	Failed     int64 // 内核失败次数（nucleus 直接报错 / auto 降级）
	LegacyMode int64 // upload_core=legacy（显式关闭内核）
	NoDeps     int64 // 缺少库 client（如 binary-only 卷）⇒ 无法运行内核
}

// UploadCoreStats 返回累计统计（并发安全；可随时调用，用于诊断与指标桥接）。
func (s *Storage) UploadCoreStats() UploadCoreStats {
	return UploadCoreStats{
		Used:       s.coreStatUsed.Load(),
		Degraded:   s.coreStatDegraded.Load(),
		Failed:     s.coreStatFailed.Load(),
		LegacyMode: s.coreStatLegacyMode.Load(),
		NoDeps:     s.coreStatNoDeps.Load(),
	}
}

// CoreDisabled 报告内核是否处于**降级冷却窗口内**（auto）。
// G3：窗口过后会自动重新尝试内核 ⇒ false（不再永久降级）。
func (s *Storage) CoreDisabled() bool { return s.coreDegraded(s.now()) }

// CoreDegradeRetry 返回"降级冷却结束后重新尝试内核"的累计次数（可观测降级是否真会恢复）。
func (s *Storage) CoreDegradeRetry() int64 { return s.coreDegradeRetry.Load() }

// NewStorage 创建百度网盘 Storage。
// Adapter 为空时默认装配 binaryAdapter（二进制优先）+ libraryAdapter（库兜底，
// BDUSS 非空时）。
func NewStorage(cfg StorageConfig) (*Storage, error) {
	if cfg.Root == "" {
		cfg.Root = "/"
	}
	root, err := sanitizeRemotePath(cfg.Root)
	if err != nil {
		return nil, fmt.Errorf("%w: root %q: %v", ErrInvalidParam, cfg.Root, err)
	}
	if cfg.TempDir == "" {
		cfg.TempDir = os.TempDir()
	}
	if mkErr := os.MkdirAll(cfg.TempDir, 0o755); mkErr != nil {
		return nil, mkErr
	}

	logger := cfg.Logger
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(discard{}, nil))
	}

	if cfg.Adapter == nil {
		var fb libraryFallback
		if cfg.BDUSS != "" {
			pcs, cErr := NewClient(cfg.BDUSS, "")
			if cErr != nil {
				return nil, fmt.Errorf("create baidupcs client: %w", cErr)
			}
			fb = newLibraryAdapter(pcs, logger)
		}
		cfg.Adapter = newBinaryAdapter(AdapterConfig{
			BinaryPath:         cfg.BinaryPath,
			Logger:             logger,
			Fallback:           fb,
			AllowLibraryUpload: cfg.AllowLibraryUpload,
		})
	}

	limit := normalizeUploadConcurrency(cfg.UploadConcurrency)
	gate, slots := newUploadGate(limit)
	st := &Storage{
		root: root, temp: cfg.TempDir, adapter: cfg.Adapter, log: logger,
		reconcile: cfg.Reconcile,
		httpc:     newRangeHTTPClient(), dlinkCache: newDlinkLRU(0),
		auditSvc: cfg.Audit, coreMode: normalizeUploadCoreMode(cfg.UploadCore),
		coreCooldown: defaultCoreDegradeCooldown, coreNow: time.Now,
		uploadGate: gate, uploadSlots: slots, uploadLimit: limit,
	}
	return st, nil
}

// normalizeUploadCoreMode 归一化上传内核开关（""/未知 ⇒ "auto"）。构造期调用并存入 Storage。
func normalizeUploadCoreMode(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "legacy":
		return "legacy"
	case "nucleus":
		return "nucleus"
	default:
		return "auto"
	}
}

// newRangeHTTPClient 构造 Range GET 专用客户端（评审 I4 + R19 门禁：per-instance 独立
// 连接池 + ResponseHeaderTimeout 兜底；禁共享 DefaultClient/DefaultTransport，也用
// netutil.IsolatedTransport() 基座 + 覆写定制字段而非裸 Transport 构造）。
func newRangeHTTPClient() *httpc.Client {
	tr := netutil.IsolatedTransport()
	tr.ResponseHeaderTimeout = 30 * time.Second
	tr.IdleConnTimeout = 90 * time.Second
	return httpc.New(httpc.Options{Transport: tr, Retry: rangeGetRetry})
}

// rangeGetRetry 是 dlink Range GET 的重试策略（外部 CDN 下行：快速退避、有限次数）。
// 4xx（签名错/直链失效）不被 httpc 视为可重试 ⇒ fail-fast，交由上层 invalidate + 重签。
var rangeGetRetry = httpc.PolicyFor(httpc.PolicyFast)

func (s *Storage) list(ctx context.Context, prefix string, exactSizes bool) ([]ObjectMeta, error) {
	if err := ctx.Err(); err != nil {
		return nil, mapPCSError(err)
	}
	remote, err := s.remotePath(prefix)
	if err != nil {
		return nil, err
	}
	if mp := s.metadata(); mp != nil {
		var metas []ObjectMeta
		var lErr error
		if nl, ok := mp.(interface {
			ListNames(context.Context, string) ([]ObjectMeta, error)
		}); ok && !exactSizes {
			metas, lErr = nl.ListNames(ctx, remote)
		} else {
			metas, lErr = mp.List(ctx, remote)
		}
		if lErr != nil {
			return nil, mapPCSError(lErr)
		}
		// 库返回的 Key 是网盘绝对路径 → 归一为相对 prefix 的存储层 key。
		out := make([]ObjectMeta, 0, len(metas))
		for i := range metas {
			m := metas[i]
			m.Key = strings.TrimPrefix(m.Key, s.root)
			m.Key = strings.TrimPrefix(m.Key, "/")
			if m.Key == "" {
				m.Key = prefix
			}
			out = append(out, m)
		}
		return out, nil
	}
	// 回退：单文件 Stat（旧语义，目录路径会 NotFound）。
	meta, err := s.Stat(ctx, prefix)
	if err != nil {
		return nil, mapPCSError(err)
	}
	return []ObjectMeta{*meta}, nil
}

// Delete 删除对象（幂等：不存在不报错）。经 Adapter 服务端删除（库 Remove /
// 二进制 CLI `rm`）；无会话明确 ErrUnsupported。
func (s *Storage) Delete(ctx context.Context, key string) error {
	remote, err := s.remotePath(key)
	if err != nil {
		return err
	}
	if d, ok := s.adapter.(deleter); ok {
		if derr := d.Delete(ctx, remote); derr != nil {
			return derr
		}
		// **删除后失效本地派生状态（S1，2026-10-27）**：直链缓存描述「远端对象当前可用性」。
		// 对象已删 ⇒ 缓存里的 URL 即使未过期也是死链——且若用户**同名重建**新文件，命中旧缓存
		// 会拿到指向旧文件（已删）的 URL ⇒ 404/取到错误内容。删除成功即清除，下次取用重新签发。
		s.invalidateDlink(key)
		return nil
	}
	return fmt.Errorf("%w: 当前 Adapter 无 Delete 能力", ErrUnsupported)
}

// Move 服务端移动对象（源移除；经 Adapter.Move）。
func (s *Storage) Move(ctx context.Context, srcKey, dstKey string) (*ObjectMeta, error) {
	src, err := s.remotePath(srcKey)
	if err != nil {
		return nil, err
	}
	dst, err := s.remotePath(dstKey)
	if err != nil {
		return nil, err
	}
	if err := s.adapter.Move(ctx, src, dst); err != nil {
		return nil, mapPCSError(err)
	}
	// **移动后失效源直链（S1，2026-10-27）**：源对象已不存在，缓存里的旧 URL 是死链。
	// 目标新路径首次访问会自行签发（不同 key），旧 key 不再复用 ⇒ 立即清除防幽灵。
	s.invalidateDlink(srcKey)
	// **目标 key 同样失效**：Move 到**已存在同名目标**（覆盖语义）时，目标旧直链指向被覆盖的
	// 旧对象 ⇒ 必须清除（2026-10-27 补；S1 原先只清源）。
	s.invalidateDlink(dstKey)
	// **不再在成功后用 `Stat` 复核**（2026-11-08 实测定论，详见
	// `storage_move_nostat_test.go:TestStorage_Move_DoesNotRequirePostStat`）：
	//   ① 移动 API 的返回值是**可靠的成功信号**（实测：链式改名 8/8、突发 50 次 50/50 全成功）；
	//   ② 而**移动后 `Meta` 的可见性是偶发延迟**（同一结构实测：一次 ≥60s 看不到、另一次 0.14s 可见）
	//      ⇒ 在此复核必然**偶发假失败**（线上表现为迁移报 `31066 file does not exist`，其实已改名成功）；
	//   ③ 移动**不是数据操作**（内容不变、无 md5 语义）⇒ 此处不需要摘要。
	//      **上传/下载等数据校验仍必须用 `Meta`/`Stat` 取 md5**（本改动不涉及那些路径）。
	// 需要 meta 的调用方请显式 `Stat`（并可先用父目录列举确认可见性——实测 `ls` 侧 0.33–0.38s
	// 稳定可用，而 `Meta` 偶发延迟）。
	return nil, nil
}

// Copy 复制对象（srcKey → dstKey）。服务端优先（Adapter.Copy 零流量）；
// 服务端不可用（无会话）回退 Get+Put 组合（通用语义、二进制/库双路径都可用）。
func (s *Storage) Copy(ctx context.Context, srcKey, dstKey string) (*ObjectMeta, error) {
	src, err := s.remotePath(srcKey)
	if err != nil {
		return nil, err
	}
	dst, err := s.remotePath(dstKey)
	if err != nil {
		return nil, err
	}
	if err := s.adapter.Copy(ctx, src, dst); err == nil {
		// 服务端复制成功：目标可能是**已存在同名对象**的覆盖 ⇒ 失效目标旧直链（同上口径）。
		s.invalidateDlink(dstKey)
		return s.Stat(ctx, dstKey)
	} else if !errors.Is(err, ErrUnsupported) {
		return nil, mapPCSError(err)
	}
	// 服务端不可用：回退 Get+Put（下载到本地临时文件 → 上传到目标）。
	rc, _, gerr := s.Get(ctx, srcKey)
	if gerr != nil {
		return nil, mapPCSError(gerr)
	}
	defer rc.Close()
	return s.Put(ctx, dstKey, rc)
}

// remotePath 把用户 key 映射为网盘绝对路径（root 拼接 + 校验）。
func (s *Storage) remotePath(key string) (string, error) {
	p, err := sanitizeRemotePath(key)
	if err != nil {
		return "", fmt.Errorf("%w: key %q: %v", ErrInvalidParam, key, err)
	}
	if p == "/" {
		return s.root, nil
	}
	if s.root == "/" {
		return p, nil
	}
	return strings.TrimSuffix(s.root, "/") + p, nil
}

// tempReadCloser 是自动清理临时文件的 ReadCloser。
type tempReadCloser struct {
	io.ReadCloser
	path string
}

func (r *tempReadCloser) Close() error {
	err := r.ReadCloser.Close()
	removeErr := os.Remove(r.path)
	if err != nil {
		return err
	}
	if removeErr != nil && !os.IsNotExist(removeErr) {
		return removeErr
	}
	return nil
}

// statVisibleMaxWait 是「上传后等待目标可见」的总窗口（大文件元数据最终一致性）。
// 4.6GB 单文件实测可达 30s+；取 90s 上限，配合指数退避（0.5s → 8s 封顶）。
const DefaultStatVisibleMaxWait = 90 * time.Second

// DefaultVerifyConcurrency 是批量校验（VerifyMany）的并发度。
const DefaultVerifyConcurrency = 4

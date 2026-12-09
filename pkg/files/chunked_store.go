// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// chunked_store.go 承载分块上传**存储层**的类型与构造：ChunkedUploadSession、UploadStoreIface、
// ChunkFileLocker、UploadStore 装配（NewUploadStore/Set*/tenantRootFor*）、健康与停止。
//
// 文件分工（2026-12 拆分，纯搬移）：
//
//	chunked_store.go         类型与构造
//	chunked_store_session.go 会话 CRUD（Create/Get/List/Mark/Complete/Delete）
//	chunked_store_cleanup.go 配额释放与产物清理
//	chunked_store_persist.go 会话持久化（JSON/校验和 sidecar/快照）
//	chunked_store_recover.go 过期清理、恢复与临时分块校验
//	chunked_store_publish.go GetOrCreate、发布与字段 setter
package files

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/cocomhub/sproxy/pkg/quota"
)

// ChunkedUploadSession 表示一个分块上传会话。
type ChunkedUploadSession struct {
	UploadID       string         `json:"upload_id"`
	Filename       string         `json:"filename"`
	TotalSize      int64          `json:"total_size"`
	ChunkSize      int64          `json:"chunk_size"`
	TotalChunks    int            `json:"total_chunks"`
	ReceivedChunks []bool         `json:"received_chunks"`
	ChunkChecksums []string       `json:"chunk_checksums"`
	FileChecksum   string         `json:"file_checksum"`
	FileModTime    int64          `json:"file_mod_time"`        // UnixNano, 0 = unknown
	MetaExtra      map[string]any `json:"meta_extra,omitempty"` // 首次初始化携带（complete 落 sidecar）
	CreatedAt      time.Time      `json:"created_at"`
	ExpiresAt      time.Time      `json:"expires_at"`
	Completed      bool           `json:"completed"`

	// gen 是**注册世代**（store 内单调递增，注册进 us.sessions 时赋值；此后只读，未导出故不持久化）。
	// 用途：「发布」时的**身份门控** —— 同 id 被新会话接管后世代不同，持有旧对象（或其副本）的
	// 调用方据此判定「表内该 id 已不是本次注册的会话」。
	// 为何不用指针身份：GetSession / GetOrCreateSession（续传路径）都返回 copySession 深拷贝，
	// 指针比较会把这些合法调用方全部拒掉；为何不能只看 id：同 id 可被接管（cancel/过期 + 同 id
	// 重新 init，SDK 的 upload_id 由文件名|大小|mtime|checksum 确定性派生 ⇒ 同文件重试即同 id）。
	gen uint64

	// persistMu 是**会话内持久化串行锁**（指针形式：不随 copySession 复制值、vet copylocks 安全；
	// 随会话对象 GC 自动回收 ⇒ 无 map 泄漏）。供持久化入口（persistSession / PersistNow /
	// PersistNowIfCurrent）串行化「RLock 拍快照 → 落盘」两阶段（见 persistSnapshot 注释）。
	// 不持久化（json:"-"）；newSession 初始化；恢复路径（restoreSession 的局部变量）重建。
	persistMu *sync.Mutex

	// Completing 是「complete 正在进行」的独占标记（不持久化）：置位后拒绝新分块，
	// 使「全文件校验 → rename」期间临时文件不再被改写（否则落在 rename 之后到达的分块会把
	// 落盘内容改成 ≠ 刚校验通过的内容）。重启后不恢复：进程中断的结束不成立，会话应可重试 complete。
	Completing bool `json:"-"`

	// TempPath 是任务 4 分块在途整文件的存储根相对路径（user 桶下，如
	// user/.inflight-<hash16>-<upload_id>.part）。init 创建并截断（Truncate(TotalSize)），
	// chunk 经 seek+BoundWriter 直写，complete 校验后 rename 为正式名，会话删除/过期删除。
	// 持久化（重启后可恢复续传；恢复时按内容重新校验分片）。TempPath 相对**目标卷**租户根
	// （Volume 决定在哪个卷上解析）。
	TempPath string `json:"temp_path,omitempty"`

	// Volume 是 init 经 routeUpload 定卷的目标卷名（空 = 默认卷 / 单卷旧会话，多卷装配前
	// 全部为空 → 解析为默认租户，零回归）。version/chunk 桶与目标 user 文件同卷（AD-5）。
	// 持久化：重启恢复时按 Volume 在对应卷租户根解析 TempPath。
	Volume string `json:"volume,omitempty"`

	// ExternalTarget 标记会话目标卷是**外部卷**（无本地 *storage.Root，写入经 UploadRoute.Sink）：
	// complete 时不做本地 rename，而是把已校验的 staging 整文件**转存**到目标外部卷。
	// 持久化（重启后续传的 complete 必须知道走哪条落位路径）。
	ExternalTarget bool `json:"external_target,omitempty"`

	// StagingVolume 是分块**内容**（在途临时文件）实际落盘的卷名。
	//
	// 为什么与 Volume 分离（2026-10-22 缺陷修复）：**外部卷目标**（baidupcs/secretdata 等
	// 无本地 *storage.Root）无法承载分块链路（init 建在途文件 / chunk seek 直写 / complete
	// 原子 rename 全部依赖本地租户根）⇒ 此前 `route.Tenant == nil` 直接 400「无效的文件路径」，
	// 外部卷 + 大文件（>100MiB 自动分块 / >1GiB 普通上传上限）完全不可用。修复后：分块内容落
	// **默认卷**（本地 staging 区，逐块 SHA-256 校验 + complete 全文件校验），complete 通过后经
	// UploadRoute.Sink 转存到 Volume（目标外部卷）。
	// 空 = 与 Volume 同卷（本地卷目标，零回归；存量 session.json 无该字段亦走此分支）。
	StagingVolume string `json:"staging_volume,omitempty"`

	// Reservation 是分块上传的租户配额预留句柄（P4）。init 预留、complete Commit、
	// 会话删除/过期 Release。不持久化（json:"-"），重启后内存预留丢失，由上游对账补齐。
	Reservation *quota.Reservation `json:"-"`

	// Pool/PoolRes 是 routeUpload 双账本的卷容量池预留句柄（T4/AD-7，volSet 装配时启用）。
	// init 预留、complete Commit/Adjust、会话删除/过期 Release。不持久化（json:"-"）。
	Pool    *quota.Pool        `json:"-"`
	PoolRes *quota.Reservation `json:"-"`
	// StorageMgrReserved 是 storageMgr 回退预留的字节数（P5，quota 未装配时启用）。
	// 与 Reservation 二选一：scope 预留走 Reservation，storageMgr 回退走本字段。
	// **未完成**会话删除/过期时按此释放；已完成会话**不释放**（字节已成正式文件，释放会让
	// 容量账少算 TotalSize，见 DeleteSession）。不持久化（json:"-"），重启后由对账补齐。
	StorageMgrReserved int64 `json:"-"`
}

// UploadStoreIface 定义 UploadStore 的业务接口，方便测试替身。
type UploadStoreIface interface {
	Health() error
	Stop()
	CreateSession(uploadID, filename string, totalSize, chunkSize int64, totalChunks int, fileChecksum string, fileModTime int64) (*ChunkedUploadSession, error)
	GetSession(uploadID string) *ChunkedUploadSession
	GetSessionByFilename(filename string) *ChunkedUploadSession
	MarkChunkReceived(uploadID string, chunkIndex int, checksum string) error
	AllChunksReceived(uploadID string) bool
	CompleteSession(uploadID string) error
	ChunkFilePath(uploadID string, chunkIndex int) string
	SessionDir(uploadID string) string
	DeleteSession(uploadID string)
	CleanupSessionAfter(uploadID string, delay time.Duration)
	GetOrCreateSession(uploadID, filename string, totalSize, chunkSize int64, totalChunks int, fileChecksum string, fileModTime int64) (*ChunkedUploadSession, bool, error)
	ListSessions() []ChunkedUploadSessionMeta
	LockChunkIO(uploadID string) func()
	LockChunkMerge(uploadID string) func()
	// 幂等/持久化现状（审计结论（原待办）——已定，2026-09-14）：会话元数据由 writeSessionJSON 原子写入
	// （CreateTemp + Rename）且由 writeMu 串行化（防 Windows rename 竞争，见本文件 writeMu 注释）；
	// 分块重传以同 index 覆盖写实现幂等。不扩 SyncPersistSession/RollbackChunkReceived：
	// 它们会要求调用方持有跨请求事务语义，收益不抵复杂度。
}

// ChunkFileLocker 管理分块文件的并发读写锁。
// 提取为独立导出类型，使 UploadStore 和 MockUploadStore 共享同一份真实锁定逻辑。
type ChunkFileLocker struct {
	fileLocks   map[string]*sync.RWMutex
	fileLocksMu sync.Mutex
}

// NewChunkFileLocker 创建一个新的 ChunkFileLocker。
func NewChunkFileLocker() *ChunkFileLocker {
	return &ChunkFileLocker{fileLocks: make(map[string]*sync.RWMutex)}
}

// LockChunkIO 获取 chunk 文件写入锁（读锁）。
// uploadChunk 在写入 chunk 文件前调用，允许多个 uploadChunk 并发写入不同 chunk。
func (l *ChunkFileLocker) LockChunkIO(uploadID string) func() {
	l.fileLocksMu.Lock()
	f, ok := l.fileLocks[uploadID]
	if !ok {
		f = new(sync.RWMutex)
		l.fileLocks[uploadID] = f
	}
	l.fileLocksMu.Unlock()
	f.RLock()
	return f.RUnlock
}

// LockChunkMerge 获取 chunk 文件合并锁（写锁）。
// mergeOneChunk 在读取 chunk 文件前调用，排他地等待所有正在写入的 chunk 完成后才允许读取，
// 同时阻塞新的 chunk 写入，避免读到不完整的 chunk。
func (l *ChunkFileLocker) LockChunkMerge(uploadID string) func() {
	l.fileLocksMu.Lock()
	f, ok := l.fileLocks[uploadID]
	if !ok {
		f = new(sync.RWMutex)
		l.fileLocks[uploadID] = f
	}
	l.fileLocksMu.Unlock()
	f.Lock()
	return f.Unlock
}

// DeleteLock 删除指定 uploadID 的锁条目，防止内存泄漏。
func (l *ChunkFileLocker) DeleteLock(uploadID string) {
	l.fileLocksMu.Lock()
	delete(l.fileLocks, uploadID)
	l.fileLocksMu.Unlock()
}

// UploadStore 管理分块上传会话的持久化与并发安全。
type UploadStore struct {
	mu         sync.RWMutex
	writeMu    sync.Mutex // 串行化 writeSessionJSON 与产物删除（防 Windows rename/删除竞争）
	baseDir    string     // 默认卷租户 chunk 桶绝对路径（<默认卷根>/<owner>/chunk/），会话目录直接位于其下
	sessions   map[string]*ChunkedUploadSession
	locker     *ChunkFileLocker // chunk 文件并发锁
	persistCh  chan string      // uploadID → 异步持久化
	stopCh     chan struct{}    // 关闭后台 goroutine
	stopOnce   sync.Once        // 保证 Stop 幂等
	wg         sync.WaitGroup
	sessionTTL time.Duration // 未完成上传会话的保留时间
	logger     *slog.Logger
	// storageMgr 是 storageMgr 回退预留的释放目标（P5，quota 未装配时由 uploadStoreFor
	// 经 SetStorageMgr 注入；nil = 无回退预留需释放）。
	storageMgr StorageManager
	// volTenantRoots 是卷名 → 该卷 owner 租户根绝对路径的映射（非默认卷；默认卷 = Dir(baseDir)）。
	// 会话可跨卷定卷（session.Volume），TempPath 需按目标卷租户根解析（DeleteSession/
	// cleanupExpired/verifyTempChunks/findMismatchChunks 共用）。mu 保护。
	volTenantRoots map[string]string
	// artifactsProbe 仅供测试注入（生产恒 nil）：在**开始删除会话产物**时调用，用于确定性
	// 钉住「身份闸门路径（cleanupSessionIfCurrent / cleanupExpiredArtifacts）的产物删除发生在
	// us.mu 临界区内」（RV9-CHUNK-FINAL F-1 回归门禁用 us.mu.TryLock 判定）。
	// 注入函数**不得**再取 us.mu（该路径持写锁时调用，会自死锁）。按实例设置，故并行用例互不干扰。
	artifactsProbe func(uploadID string)
	// nextGen 是会话注册世代计数器（us.mu 保护；单调递增，从 1 起）。见 ChunkedUploadSession.gen。
	// 会话对象一经注册即拥有唯一世代；同一 id 被接管后新会话必得不同世代。
	nextGen uint64
}

// SetStorageMgr 注入 storageMgr 回退预留的释放目标（P5）。
// quota 未装配（globalPool nil）时 uploadStoreFor 调用；已装配 quota 时无需注入。
func (us *UploadStore) SetStorageMgr(sm StorageManager) {
	us.mu.Lock()
	us.storageMgr = sm
	us.mu.Unlock()
}

// SetVolumeTenantRoot 注册非默认卷 → owner 租户根绝对路径（供会话 TempPath 按目标卷解析）。
// 默认卷（""）始终回落 Dir(baseDir)，无需注册。幂等：重复注册同卷覆盖（路径不变）。
func (us *UploadStore) SetVolumeTenantRoot(volume, tenantRootAbs string) {
	if volume == "" || tenantRootAbs == "" {
		return
	}
	us.mu.Lock()
	if us.volTenantRoots == nil {
		us.volTenantRoots = make(map[string]string)
	}
	us.volTenantRoots[volume] = tenantRootAbs
	us.mu.Unlock()
}

// tenantRootFor 返回 session.Volume 对应的租户根绝对路径。默认卷（Volume 空/未注册）=
// 本 store 归属租户根（baseDir 的父目录，即 <默认卷根>/<owner>）。
func (us *UploadStore) tenantRootFor(volume string) string {
	if volume != "" {
		us.mu.RLock()
		r := us.volTenantRoots[volume]
		us.mu.RUnlock()
		if r != "" {
			return r
		}
	}
	return filepath.Dir(us.baseDir)
}

// tenantRootForStaging 返回分块**内容**（在途临时文件）所在卷的租户根：优先
// session.StagingVolume（外部卷目标时为**默认卷**），否则回落 session.Volume（本地卷目标，
// 与既有语义完全一致——存量会话无 StagingVolume 字段即走此分支，零回归）。
func (us *UploadStore) tenantRootForStaging(session *ChunkedUploadSession) string {
	if session != nil && session.StagingVolume != "" {
		return us.tenantRootFor(session.StagingVolume)
	}
	if session != nil {
		return us.tenantRootFor(session.Volume)
	}
	return us.tenantRootFor("")
}

// InflightPrefix 是任务 4 分块在途整文件临时名前缀（user 桶目标同目录）：
// `.inflight-<sha256(正式名)前16hex>-<upload_id>.part`。不以 .__ 开头（避免被
// ValidSegmentName 拒绝），扫描层对不以 .inflight 开头的普通文件按 user 桶配额计入，
// 本前缀命中的在途文件随会话清理/过期删除。
const InflightPrefix = ".inflight-"

// InflightTempName 生成分块在途整文件临时名。name 为存储根相对正式路径（user/...），
// uploadID 为会话 ID；hash 取 sha256(name) 前 8 字节（16 hex）缩短，uploadID 保证
// 同目标多会话唯一。返回的临时名可作为单个路径段（inflightToken + uploadID 均为
// 安全段），散列相同目标不同会话的文件名可区分。
func InflightTempName(name, uploadID string) string {
	h := sha256.Sum256([]byte(name))
	return fmt.Sprintf("%s%s-%s.part", InflightPrefix, hex.EncodeToString(h[:8]), uploadID)
}

// inflightTempID 解析分块在途临时名，返回内嵌的 upload_id 段（不含 .part 后缀）；ok=false 表示
// 形态不合规。形态定义只出现在 InflightTempName（生成）与本函数（解析）两处，形态判据与归属判据
// 都经本函数派生，避免解析口径分叉。
func inflightTempID(name string) (string, bool) {
	rest, ok := strings.CutPrefix(name, InflightPrefix)
	if !ok {
		return "", false
	}
	// 形态：<16hex>-<uploadID>.part（uploadID 为合法段名，可为多段拼接前的裸名）。
	// Cut 取**第一个** '-'，故 uploadID 自身含 '-' 时仍整体保留在 idPart 内。
	token, idPart, hasPart := strings.Cut(rest, "-")
	if !hasPart || len(token) != 16 || !strings.HasSuffix(idPart, ".part") {
		return "", false
	}
	for _, c := range token {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return "", false
		}
	}
	return strings.TrimSuffix(idPart, ".part"), true
}

// IsInflightTempName 判断 name 是否为分块在途临时文件
// （.inflight-<hash16>-<upload_id>.part，InflightTempName 命中的完整形态）。
// 列表/搜索按整临时名过滤（服务端内部在途文件，对外不可见），避免与用户可创建的同名前缀
// 普通文件（如 <id>.part 形式的用户文件）误拦——严格校验整个临时名形态而非仅前缀。
func IsInflightTempName(name string) bool {
	_, ok := inflightTempID(name)
	return ok
}

// IsInflightTempNameFor 判断 name 是否为**属于 uploadID** 的分块在途临时文件名：形态合法
// （IsInflightTempName）且内嵌的 upload_id 段与本会话 id **完整相等**。
//
// 删除路径用它而**不是**只校验形态的 IsInflightTempName：临时名只依赖 (rel, uploadID)，一份陈旧
// 或被篡改的会话记录把 TempPath 指向**另一个会话**的在途临时名时，仅校验形态会删掉别人的在途
// 文件（RV9-CHUNK-FINAL F-3；同样把该上传拖入审计 C-2 的「temp 丢失不可修复」）。
// 列表/搜索等按形态过滤的场景继续用 IsInflightTempName（它们不看归属）。
//
// 归属判据必须比较**整段 id**（RV9-CHUNK-FINAL 建议②）：uploadID 允许含 '-'，若用
// HasSuffix("-"+uploadID+".part") 判断，本会话 id="bar" 会误认 id="foo-bar" 的在途名（后缀相同）
// ⇒ 同样会删掉别的会话的在途文件。
func IsInflightTempNameFor(name, uploadID string) bool {
	if uploadID == "" {
		return false
	}
	id, ok := inflightTempID(name)
	return ok && id == uploadID
}

// NewUploadStore 创建并启动 UploadStore，同时从磁盘恢复已有 session。
// baseDir 是租户 chunk 桶的绝对路径（<root>/<owner>/chunk/，经 Tenant.Root().Abs("chunk")
// 派生）；会话目录直接位于 baseDir 下（<baseDir>/<uploadID>/）。不再拼接魔法目录。
// sessionTTL 指定未完成上传会话的过期时间，默认 24h。
// volumeRoots（可选，变参）是卷名 → 该卷 owner 租户根绝对路径映射，**必须在 recoverSessions
// 之前装配**——recover 按 session.Volume 经 tempAbsPath 解析在途 temp 文件所在卷（AD-5 换卷
// 路径核心）；非默认卷会话若未预注册会把 temp 解析到默认卷 → 打开失败清空 bitmap → 续传
// 退化为整文件重传（T6a 修复轮发现-1）。
func NewUploadStore(baseDir string, sessionTTL time.Duration, logger *slog.Logger, volumeRoots ...map[string]string) (*UploadStore, error) {
	if logger == nil {
		logger = slog.Default()
	}
	log := logger
	if err := os.MkdirAll(baseDir, 0755); err != nil {
		return nil, fmt.Errorf("创建分块上传目录失败: %w", err)
	}

	if sessionTTL < 0 {
		// 负 TTL：保留原值，用于测试"已过期"场景。
		// ExpiresAt = now.Add(negative) 保证为过去时间，cleanupExpired 可立即清理。
	} else if sessionTTL == 0 {
		sessionTTL = 24 * time.Hour
	}

	us := &UploadStore{
		baseDir:        baseDir,
		sessions:       make(map[string]*ChunkedUploadSession),
		locker:         NewChunkFileLocker(),
		persistCh:      make(chan string, 64),
		stopCh:         make(chan struct{}),
		sessionTTL:     sessionTTL,
		logger:         log,
		volTenantRoots: make(map[string]string),
	}
	if len(volumeRoots) > 0 && volumeRoots[0] != nil {
		for v, root := range volumeRoots[0] {
			us.SetVolumeTenantRoot(v, root)
		}
	}
	us.cleanupOrphanPersistTemps()
	us.recoverSessions()

	// 启动持久化 goroutine
	us.wg.Add(1)
	go us.persistLoop()

	// 启动过期清理 goroutine（每 5 分钟）
	us.wg.Add(1)
	go us.cleanupLoop()

	return us, nil
}

// Health 返回 UploadStore 的健康状态。
// 检查后台 goroutine 是否仍在运行。
func (us *UploadStore) Health() error {
	select {
	case <-us.stopCh:
		return fmt.Errorf("UploadStore 已停止")
	default:
	}
	return nil
}

// Stop 停止后台 goroutine 并等待结束。
//
// 优雅停止流程（draining）：
//  1. 关闭 stopCh 通知 cleanupLoop 和 fallback goroutine 退出，同时阻止新的持久化请求
//  2. 关闭 persistCh（不再接受新请求）
//  3. 排空 persistCh：处理所有已入列的持久化请求
//  4. 等待 wg 完成
//
// 多次调用是安全的（幂等）。
func (us *UploadStore) Stop() {
	us.stopOnce.Do(func() {
		// 1. 先关闭 stopCh，通知所有后台 goroutine 退出
		//    同时确保 MarkChunkReceived / CompleteSession 不会再向 persistCh 发送新请求
		close(us.stopCh)

		// 2. 关闭 persistCh，persistLoop 将在消费完当前请求后退出
		close(us.persistCh)

		// 3. 排空 persistCh：处理所有已入列的持久化请求（受 wg 追踪）
		us.wg.Go(func() {
			for uploadID := range us.persistCh {
				us.persistSession(uploadID)
			}
		})

		// 4. 等待所有 goroutine 完成
		us.wg.Wait()
	})
}

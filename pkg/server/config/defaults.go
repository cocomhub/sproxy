// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// config_defaults.go 是**默认值**：Default()（内存中的基线配置）、SetDefaults()（对已解码配置补齐
// 省略项，含从环境变量推导的项），以及联邦 Mesh 远程判定助手 hasKindMeshRemote。
//
// 拆分说明见 config.go 顶部。

package config

import (
	"time"

	"github.com/cocomhub/sproxy/internal/size"
	"github.com/cocomhub/sproxy/pkg/files/meta"
	"github.com/cocomhub/sproxy/pkg/syncmgr"
	"github.com/cocomhub/sproxy/pkg/tunnel"
	"github.com/cocomhub/sproxy/pkg/tunnel/hub"
	"github.com/cocomhub/sproxy/pkg/volume"
)

// OrDefault 是「nil 安全的配置取值器」的唯一实现：fn 未注入（nil）或返回 nil ⇒ Default()。
//
// 为什么需要（2026-12-08 收敛）：各领域 Service 都有形如
//
//	func (s *Service) cfg() *Config { if s.cfgFn == nil { return Default() }; if c := s.cfgFn(); c != nil { return c }; return Default() }
//
// 的私有访问器（credentials / notify 逐字相同）。副本的风险是「漏一层 nil 判断 ⇒ 未装配时 panic」，
// 而这类缺陷只在「未注入配置」的边界场景显形（测试若都注入了配置就永远看不到）。
func OrDefault(fn func() *Config) *Config {
	if fn == nil {
		return Default()
	}
	if c := fn(); c != nil {
		return c
	}
	return Default()
}

func Default() *Config {
	return &Config{
		ConfigVersion: ConfigVersionCurrent,
		Addr:          ":18083",
		StorageRoot:   DefaultStorageRoot,
		// StateStore：type 空 = local 单节点零回归（dir 装配期回退 <storage_root>/state）。
		StateStore: StateStoreConfig{Type: "local"},
		// OwnerQuotas/BucketLimits 默认空 map（非 nil，便于 map 判断/访问复用）。
		OwnerQuotas:  map[string]ByteSize{},
		BucketLimits: map[string]ByteSize{},
		// Placement/Volumes：缺省 prefer-default + 合成单默认卷（root=StorageRoot）。
		// Default() 即产出归一后的单卷形态（SetDefaults 对 len==0/占位单卷再次兜底），
		// 保证直接消费 Default() 的路径总能看到非空 Volumes。
		Placement: "prefer-default",
		Volumes:   []VolumeConfig{{Name: "default", Root: DefaultStorageRoot}},
		ServerTimeouts: ServerTimeouts{
			Shutdown: 30 * time.Second,
		},
		IndexSaveInterval: 5 * time.Minute,        // 搜索索引快照周期保存（默认 5m；0 = 关闭零回归）
		ApdexThreshold:    500 * time.Millisecond, // Apdex 满意阈值 T（SLO，roadmap 11.10-H3）
		RateLimit: RateLimitConfig{
			Requests: 10,
			Window:   time.Second,
		},
		Telemetry: OTELConfig{
			Enabled:      false,
			SampleRatio:  1.0,
			OTLPEndpoint: "",
		},
		// TLS 默认开启（**安全默认**，非「能力默认」）：明文 HTTP 会让凭据/内容裸奔，
		// 故这里违反 AGENTS 7c「bool 默认 false」的一般规则是**经人工确认的例外**。
		// 需要明文时显式 `tls.enabled: false`（README 的 `--no-tls`）。
		TLS: TLSConfig{
			Enabled: true,
			AutoTLS: true,
		},
		CORS: CORSConfig{
			MaxAge: DefaultMaxAge,
		},
		Registration: RegistrationConfig{
			Disable:         false,
			ForceTOTP:       false,
			SessionTTL:      7 * 24 * time.Hour, // TOTP 登录 web session 默认 7 天（用户裁定 2026-11-01：此前 24h 每天过期，体验差）
			CliTTL:          7 * 24 * time.Hour, // CLI 回填 session 默认 7d（D3）
			LoginFailLimit:  5,                  // per-AK 失败锁定阈值（U4）
			LoginFailWindow: 15 * time.Minute,   // 锁定窗口 15m（U4）
		},
		CredentialTTL:         30 * 24 * time.Hour, // 新建 SK 条目有效期（renew 新 SK 用，服务端控 TTL；默认 30d）
		AllowInsecureLoopback: false,
		Credentials: CredentialsConfig{
			Rotation: RotationConfig{
				Interval:     0,                  // 默认关闭自动轮换（零回归）
				NotifyBefore: 7 * 24 * time.Hour, // 到期前 7 天开始轮换
				KeepOld:      2,                  // 保留旧 SK 数（宽限期）
			},
		},
		CredentialStore: CredentialStoreConfig{
			Backend: "aesgcm", // 缺省本地 AES-256-GCM；vault = Vault Transit
			Vault: VaultConfig{
				Mount:    "transit",     // transit engine 缺省挂载路径
				TokenEnv: "VAULT_TOKEN", // token 环境变量名
				Timeout:  10 * time.Second,
				CacheTTL: 30 * time.Second, // decrypt 缓存默认 30s（viper 零值歧义：<=0 回落 30s，config 不可关缓存）
			},
		},
		// Web.Tunnel 默认开（浏览器经隧道调用核心 API）；关闭会让 Web UI 失去后端通道，
		// 属「默认开启的基础通道」⇒ 同 TLS，视为经确认的 7c 例外。
		Web: WebConfig{
			Tunnel: true,
		},
		Sync: SyncConfig{
			MaxConcurrent: 3,
			TaskTTL:       24 * time.Hour,
			MaxRetries:    10,
			RetryDelay:    10 * time.Second,
			RetryBackoff:  2,
		},
		Audit: AuditConfig{
			BufferSize:  2048,
			MaxArchives: 3, // 保留 audit.log.1 … audit.log.N 共 3 份归档（MaxSize=0 不轮转，无归档产生）
			// **非零安全默认**（评审 R13 P1）：文档与 config.go 注释都承诺 1 GiB，此前
			// `Default()` 未赋值 ⇒ 实际为 0（不限）⇒ 审计目录可被写满且无有界丢弃 ✗。
			MaxTotalBytes: 1 << 30,
		},
		// Notify 子段默认（ai_insight/ai_search/ai_quota/ai_privacy/ai_events 默认关零回归）。
		Notify: NotifyConfig{
			AIEvents: aiEventsDefaults(),
		},
		// Notify.AIEvents 默认值由 Default() 直接给（enabled=false 零回归；queue_size 256 / dedup_window 5m）。
		Hub: HubConfig{
			VirtualSubnet: hub.DefaultVirtualSubnet,
		},
		// 跨节点只读面（Y 一期）：默认关闭；listen 默认 loopback 高位端口供显式启用。
		RemoteRead: RemoteReadConfig{
			Enabled:          false,
			Listen:           "127.0.0.1:19000",
			HandshakeTimeout: 10 * time.Second,
		},
		RemoteWrite: RemoteWriteConfig{
			Enabled:          false,
			Listen:           "127.0.0.1:19001",
			HandshakeTimeout: 10 * time.Second,
		},
		ChunkSize:          size.DefaultChunkSize,
		UploadSessionTTL:   24 * time.Hour,
		CloudSyncThreshold: 20 * 1024 * 1024, // 20 MiB
		CloudDownloader:    "http",
		CloudTaskTTL:       24 * time.Hour,
		CloudFailedTaskTTL: 7 * 24 * time.Hour, // 与 pkg/cloud 的零值回落同口径：失败任务需可长期复查/重试
		CloudMaxConcurrent: 3,
		CloudMaxBatchURLs:  100,
		// CloudCheckMemBytes 完整性校验内存配额：**缺省 512 MiB（Default 显式填——配额
		// 治理默认生效，防并发校验 OOM）；显式 0 = 禁用（不排队不限制）；负值按 512MiB
		// fail-safe**。与 config.go/manager.go/example.yaml 注释统一口径。
		CloudCheckMemBytes:        ByteSize(512) * (1 << 20),
		CloudDownloadAllowPrivate: false,
		// 卷状态缓存：默认**关闭**（零回归）；显式开启后默认 256 MiB 落盘上限
		// （有界安全值；用户可设 0 = 仅内存）。
		VolumeState:              VolumeStateConfig{MaxBytes: ByteSize(256) << 20},
		CloudDownloadTimeout:     30 * time.Minute,
		CloudDownloadIdleTimeout: 1 * time.Minute,
		CloudMaxRetries:          10,
		CloudRetryDelay:          10 * time.Second,
		Pikpak: PikpakConfig{
			// Hybrid.AutoDelete 默认 true（2026-10-05 修正：与 config.go 注释一致）——
			// 免费账号仅 6GB，下载后必须永久删转存释放空间；idempotent 复用只删
			// 「Pack From Shared」restore 副本（NH-P1 加固），不会误删用户自有文件。
			// AutoDelete 默认 true（**外部额度约束**）：免费 PikPak 账号仅 6GB，下载后必须
			// 永久删转存以释放空间；idempotent 复用只删「Pack From Shared」restore 副本，
			// 不误删用户自有文件。属经确认的 7c 例外（若改 false 会导致免费账号空间耗尽）。
			Hybrid: PikpakHybridConfig{
				AutoDelete: true,
				// ChunkSize 0 = **自适应**：按总大小取满足「chunk 数 ≤ 20 行」的最小 2^k MiB
				// （2–64MiB，见 pikpak.adaptiveChunkSize），与 pikget 同一规则。
				// 续传粒度由 1MiB 子块位图承担（chunk 大小不再决定浪费量）。
				ChunkSize: 0,
			},
		},
	}
}

// aiEventsDefaults 是 ai.events 配置段默认值（Default() 与 SetDefaults 共用）。
func aiEventsDefaults() AIEventsConfig {
	return AIEventsConfig{
		Enabled:     false,
		QueueSize:   256,
		DedupWindow: 5 * time.Minute,
	}
}

// hasKindMeshRemote 报告是否配置了 `kind=mesh` 的同步远端（决定 mesh 段是否参与校验）。
func hasKindMeshRemote(c *Config) bool {
	for _, r := range c.SyncRemotes {
		if syncmgr.RemoteKind(r.Kind) == syncmgr.RemoteKindMesh {
			return true
		}
	}
	return false
}

// SetDefaults 设置零值字段为默认值。按逻辑段落拆分为若干 applyDefault* 辅助，
// 每个辅助只兜底一组关联字段（基线/卷/远端面/云端/通知与集群/凭据/同步/hub）。
func (c *Config) SetDefaults() {
	c.applyDefaultBasics()
	c.applyDefaultRemote()
	c.applyDefaultCloud()
	c.applyDefaultNotifyStateCluster()
	c.applyDefaultCredentials()
	c.applyDefaultSync()
	c.applyDefaultHub()
	// cache_pools 池级缺省值（watermark 0.9 / default_action cache / ttl_verify 24h）。
	// 无池时为空操作（缺省不启用缓存，零回归）。
	c.normalizeCacheDefaults()
}

// applyDefaultBasics 兜底基础字段：监听地址 / Apdex 阈值 / 存储根 / 上传上限 /
// 卷 placement 与合成单卷 / 分块大小。
func (c *Config) applyDefaultBasics() {
	if c.Addr == "" {
		c.Addr = ":18083"
	}
	if c.ApdexThreshold <= 0 {
		c.ApdexThreshold = 500 * time.Millisecond // SLO Apdex 阈值默认（0 = 未设 → 500ms）
	}
	if c.StorageRoot == "" {
		c.StorageRoot = DefaultStorageRoot
	}
	// max_upload_bytes 可配置（roadmap P0）：<=0 回落 1 GiB 默认（零回归）。
	// 取值上限：普通上传上限受分块单文件上界约束（65536 块 × 最大块），此处不重复设上限
	// （超大配置由运行时行为兜底：请求体超 MaxBytesReader 直接 413）。
	if c.MaxUploadBytes <= 0 {
		c.MaxUploadBytes = ByteSize(size.UploadBodyLimit)
	}
	if c.MaxFileMetaBytes <= 0 {
		c.MaxFileMetaBytes = ByteSize(meta.DefaultMaxExtraBytes)
	}
	// 卷配置归一（多卷）：placement 缺省 prefer-default；volumes 未配（nil/空）合成
	// 单默认卷（name=default, root=StorageRoot）。已配卷时逐卷补**空** root（仅首卷，
	// 跟随 storage_root；非首卷空 root 保留 → Validate 拒绝）与缺省 ACL（mode 缺省
	// deny = 默认开放，单卷零回归）。绝不覆写非空显式 root——用户显式写的
	// volumes[].root（含首卷）恒保留。
	if c.Placement == "" {
		c.Placement = "prefer-default"
	}
	if len(c.Volumes) == 0 {
		c.Volumes = []VolumeConfig{{Name: "default", Root: c.StorageRoot}}
	}
	c.normalizeVolumes()
	if c.ChunkSize <= 0 {
		c.ChunkSize = size.DefaultChunkSize
	}
}

// normalizeVolumes 逐卷补齐缺省 root（仅首卷跟随 storage_root）与缺省 ACL
// （mode 缺省 deny = 默认开放，单卷零回归），并归一 mesh_readers 指纹/scope。
func (c *Config) normalizeVolumes() {
	for i := range c.Volumes {
		if c.Volumes[i].Root == "" && i == 0 {
			c.Volumes[i].Root = c.StorageRoot
		}
		// 非首卷空 root 保留 → Validate 拒绝（非首卷需显式指定挂载根）
		if c.Volumes[i].ACL == nil {
			c.Volumes[i].ACL = &VolumeACLConfig{Mode: VolumeACLDeny} // 缺省开放
		}
		if c.Volumes[i].ACL.Mode == "" {
			c.Volumes[i].ACL.Mode = VolumeACLDeny
		}
		// Y 一期/二期：mesh_readers 指纹与 scope 归一为规范形。非法指纹在此保持原样，
		// 交由 Validate 响亮拒绝（fail-closed）。ac 恒非 nil（上面缺省填充已建立该不变式，
		// 故不做 nil 比较——做了也是死分支，反而让人误以为 ACL 可为 nil）。
		normalizeVolumeACL(c.Volumes[i].ACL)
	}
}

// normalizeVolumeACL 归一 mesh_readers 条目的指纹（去空白/大小写/可省前缀）与 scope
// （规范小写形）；未知值保持原样，交由 Validate 响亮拒绝（fail-closed）。
func normalizeVolumeACL(ac *VolumeACLConfig) {
	for j := range ac.MeshReaders {
		if norm, err := tunnel.ParseFingerprint(ac.MeshReaders[j].Fingerprint); err == nil {
			ac.MeshReaders[j].Fingerprint = norm
		}
		// Y 二期：scope 归一为规范小写形（未知值保持原样，交由 Validate 响亮拒绝）。
		if scope, ok := volume.NormalizeMeshScope(ac.MeshReaders[j].Scope); ok {
			ac.MeshReaders[j].Scope = scope
		}
	}
}

// applyDefaultRemote 兜底跨节点只读/写面（Y 一期/二期）零值字段。
func (c *Config) applyDefaultRemote() {
	// 跨节点只读面（Y 一期）：零值兜底（viper 未配时不留 0 值，避免 HandshakeTimeout=0
	// 被 tunnel 当成「用默认 30s」以外的歧义语义）。
	if c.RemoteRead.Listen == "" {
		c.RemoteRead.Listen = "127.0.0.1:19000"
	}
	if c.RemoteRead.HandshakeTimeout <= 0 {
		c.RemoteRead.HandshakeTimeout = 10 * time.Second
	}
	// 跨节点写面（Y 二期）：零值兜底（与只读面同构；端口取 19001 避免与只读面冲突）。
	if c.RemoteWrite.Listen == "" {
		c.RemoteWrite.Listen = "127.0.0.1:19001"
	}
	if c.RemoteWrite.HandshakeTimeout <= 0 {
		c.RemoteWrite.HandshakeTimeout = 10 * time.Second
	}
}

// applyDefaultCloud 兜底云端下载与上传会话字段零值。
func (c *Config) applyDefaultCloud() {
	if c.UploadSessionTTL <= 0 {
		c.UploadSessionTTL = 24 * time.Hour
	}
	if c.ServerTimeouts.Shutdown <= 0 {
		c.ServerTimeouts.Shutdown = 30 * time.Second
	}
	if c.CloudSyncThreshold <= 0 {
		c.CloudSyncThreshold = 20 * 1024 * 1024
	}
	if c.CloudDownloader == "" {
		c.CloudDownloader = "http"
	}
	if c.CloudDownloadTimeout <= 0 {
		c.CloudDownloadTimeout = 30 * time.Minute
	}
	if c.CloudDownloadIdleTimeout <= 0 {
		c.CloudDownloadIdleTimeout = 1 * time.Minute
	}
	if c.CloudMaxRetries < 1 {
		c.CloudMaxRetries = 10
	}
	if c.CloudRetryDelay <= 0 {
		c.CloudRetryDelay = 10 * time.Second
	}
	if c.CloudMaxConcurrent <= 0 {
		c.CloudMaxConcurrent = 3
	}
	if c.CloudMaxBatchURLs == 0 {
		c.CloudMaxBatchURLs = 100
	}
	if c.CloudTaskTTL <= 0 {
		c.CloudTaskTTL = 24 * time.Hour
	}
	if c.CloudFailedTaskTTL <= 0 {
		// 与 pkg/cloud（FailedTaskTTL<=0 ⇒ 7d）保持同口径：1h 太短，失败任务无从重试。
		c.CloudFailedTaskTTL = 7 * 24 * time.Hour
	}
	if c.CredentialTTL == 0 {
		c.CredentialTTL = 30 * 24 * time.Hour
	}
}

// applyDefaultNotifyStateCluster 兜底通知子段 / state_store / cluster / 凭据轮换字段零值。
func (c *Config) applyDefaultNotifyStateCluster() {
	// Notify 子段零值兜底（从 viper/YAML 载入的配置可能缺整段）：ai_events 段
	// queue_size <= 0 → 256；dedup_window <= 0 → 5m（Enabled 保持用户显式值，默认关）。
	if c.Notify.AIEvents.QueueSize <= 0 {
		c.Notify.AIEvents.QueueSize = 256
	}
	if c.Notify.AIEvents.DedupWindow <= 0 {
		c.Notify.AIEvents.DedupWindow = 5 * time.Minute
	}
	// state_store 段默认（statestore.md §5.3）：type 空 → local（零回归）；
	// dir 空由装配层回退 <storage_root>/state（本地实现需要 Dir，见 pkg/state registry）。
	if c.StateStore.Type == "" {
		c.StateStore.Type = "local"
	}
	// cluster 段默认（cluster-scaling.md §2.1）：role 空 → master；resync 空 → 5m。
	if c.Cluster.Role == "" {
		c.Cluster.Role = ClusterRoleMaster
	}
	if c.Cluster.ResyncInterval == 0 {
		c.Cluster.ResyncInterval = 5 * time.Minute
	}
	// credentials.rotation 默认（2026-09-17）：interval 0=关闭；notify_before 7d；keep_old 2。
	// 与 Default() 一致（SetDefaults 对从 viper/YAML 载入的配置兜底）。
	if c.Credentials.Rotation.Interval == 0 {
		c.Credentials.Rotation.Interval = 0 // 显式 0 = 关闭（保持零回归）
	}
	if c.Credentials.Rotation.NotifyBefore == 0 {
		c.Credentials.Rotation.NotifyBefore = 7 * 24 * time.Hour
	}
	if c.Credentials.Rotation.KeepOld == 0 {
		c.Credentials.Rotation.KeepOld = 2
	}
}

// applyDefaultCredentials 兜底 credential_store 子配置与 Registration 子配置零值。
func (c *Config) applyDefaultCredentials() {
	// credential_store 子配置默认（4C-2 / Vault Transit）：backend 空 → aesgcm；vault 子段
	// mount/token_env/timeout/cache_ttl 零值回落。CacheTTL 用 <=0 → 30s（viper 零值歧义，
	// config 层缓存恒默认开、不可显式关，见 VaultConfig.CacheTTL 注释）。
	if c.CredentialStore.Backend == "" {
		c.CredentialStore.Backend = "aesgcm"
	}
	if c.CredentialStore.Vault.Mount == "" {
		c.CredentialStore.Vault.Mount = "transit"
	}
	if c.CredentialStore.Vault.TokenEnv == "" {
		c.CredentialStore.Vault.TokenEnv = "VAULT_TOKEN"
	}
	if c.CredentialStore.Vault.Timeout <= 0 {
		c.CredentialStore.Vault.Timeout = 10 * time.Second
	}
	if c.CredentialStore.Vault.CacheTTL <= 0 {
		c.CredentialStore.Vault.CacheTTL = 30 * time.Second
	}
	// Registration 子配置默认（Web/CLI session TTL、per-AK 失败锁定阈值/窗口）。
	if c.Registration.SessionTTL <= 0 {
		c.Registration.SessionTTL = 7 * 24 * time.Hour
	}
	if c.Registration.CliTTL <= 0 {
		c.Registration.CliTTL = 7 * 24 * time.Hour
	}
	if c.Registration.LoginFailLimit <= 0 {
		c.Registration.LoginFailLimit = 5
	}
	if c.Registration.LoginFailWindow <= 0 {
		c.Registration.LoginFailWindow = 15 * time.Minute
	}
}

// applyDefaultSync 兜底同步（sync）子配置零值。
func (c *Config) applyDefaultSync() {
	if c.Sync.MaxConcurrent <= 0 {
		c.Sync.MaxConcurrent = 3
	}
	if c.Sync.TaskTTL <= 0 {
		c.Sync.TaskTTL = 24 * time.Hour
	}
	if c.Sync.MaxRetries < 1 {
		c.Sync.MaxRetries = 10
	}
	if c.Sync.RetryDelay <= 0 {
		c.Sync.RetryDelay = 10 * time.Second
	}
	if c.Sync.RetryBackoff <= 0 {
		c.Sync.RetryBackoff = 2
	}
}

// applyDefaultHub 兜底 hub 段零值：连接上限 / 虚拟子网 / 各传输监听地址 / 联邦间隔。
func (c *Config) applyDefaultHub() {
	if c.Hub.MaxConnections <= 0 {
		c.Hub.MaxConnections = 256
	}
	if c.Hub.MaxStreams <= 0 {
		c.Hub.MaxStreams = 256
	}
	if c.Hub.VirtualSubnet == "" {
		c.Hub.VirtualSubnet = hub.DefaultVirtualSubnet
	}
	if c.Hub.Transports.TCP.Enabled && c.Hub.Transports.TCP.Listen == "" {
		c.Hub.Transports.TCP.Listen = DefaultHubTCPListen
	}
	if c.Hub.Transports.QUIC.Enabled && c.Hub.Transports.QUIC.Listen == "" {
		c.Hub.Transports.QUIC.Listen = DefaultHubQUICListen
	}
	if c.Hub.Transports.XferTLS.Enabled && c.Hub.Transports.XferTLS.Listen == "" {
		c.Hub.Transports.XferTLS.Listen = DefaultXferTLSListen
	}
	if c.Hub.Transports.XferTCP.Enabled && c.Hub.Transports.XferTCP.Listen == "" {
		c.Hub.Transports.XferTCP.Listen = DefaultXferTCPListen
	}
	if c.Hub.Federation.Interval <= 0 {
		c.Hub.Federation.Interval = 30 * time.Second
	}
	if c.Hub.Federation.Timeout <= 0 {
		c.Hub.Federation.Timeout = 10 * time.Second
	}
	// audit.buffer_size 默认由 Default() 提供（2048）。此处**不**用 ==0 复活默认——
	// 加载链是 Default()（含 2048）→ Unmarshal → SetDefaults()，若这里有 ==0→2048，
	// 用户显式写的 audit.buffer_size: 0（=关闭）会被改回 2048，「0=关闭」不可达。
	// 装配侧（RegisterRoutes）按 >0 判断天然把 0 视为关闭，SetDefaults 无需兜底。
}

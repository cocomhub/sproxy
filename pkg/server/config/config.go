// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// config.go 是服务端**配置的数据模型**：全部配置段结构体（TLS/ACME/限流/审计/OTEL/超时/版本/
// Hub/联邦/传输/Web/同步/注册/Vault/凭据库/卷 ACL/远程读写/Mesh/卷）、默认常量、以及顶层 Config
// 结构体与 OwnerQuotaFor。
//
// D3 拆分（2026-09-14）：本文件原为 1492 行单文件，按职责切为 4 个同包文件（**零 API 变更**，
// 纯代码搬迁，逐行比对已证）：config.go（本文件：数据模型与常量）、config_defaults.go（默认值）、
// config_validate.go（校验）、config_load.go（加载与保存）。
//
// 读源码的顺序建议：先本文件的 Config 结构体（这决定一份配置能写什么），再看
// config_defaults.go（没写时是什么）与 config_validate.go（写了什么会被拒绝）。

package config

import (
	"fmt"
	"time"

	"github.com/cocomhub/sproxy/pkg/units/sizex"
)

// ByteSize 是配置中人类可读字节大小的解码类型（int64 底层，alias 到
// pkg/units/sizex.ByteSize——2026-10-03 用户裁决：字节大小单位统一抽象到
// pkg/units/sizex，便于跨子 module 复用与后续 internal/size 统一迁移）。
// YAML 与 viper 双路径均可解析：纯数字=字节（"5368709120"）、SI 单位
// （"5GB"=5×10⁹）、IEC 单位（"5GiB"=5×2³⁰）；大小写不敏感、可带小数。
//
// 消费点：owner_quotas / bucket_limits / vol_capacity（配额与卷容量域）。
// 解析语义与格式全集见 sizex.ParseSize（sizex 自包含，不依赖 internal/size）。
//
// 实现说明：alias 指向 sizex.ByteSize（自包含 UnmarshalText/MarshalText + ParseSize，
// 实现逻辑已从 internal/size + 本文件原定义迁入 pkg/units/sizex），保持既有全部引用
// 与行为零回归——yaml.v3 对实现了 encoding.TextUnmarshaler 的命名 int 类型会优先调用
// UnmarshalText（数字与字符串原文都会传入）；viper 侧由
// cmd/sproxy/internal/sproxycfg 注册的 decode hook（t==ByteSize 时委托
// UnmarshalText）完成等价转换。直接赋值（如测试/代码构造）仍可用整数。
type ByteSize = sizex.ByteSize

// TLSConfig 是 TLS 相关配置，支持三种证书模式：
//   - CertFile + KeyFile：静态文件证书（最高优先级）
//   - ACME.Enabled：ACME 自动证书
//   - AutoTLS：自签证书（默认 fallback）
type TLSConfig struct {
	Enabled  bool       `yaml:"enabled" mapstructure:"enabled"`
	CertFile string     `yaml:"cert_file" mapstructure:"cert_file"`
	KeyFile  string     `yaml:"key_file" mapstructure:"key_file"`
	AutoTLS  bool       `yaml:"auto_tls" mapstructure:"auto_tls"`
	ClientCA string     `yaml:"client_ca" mapstructure:"client_ca"` // mTLS: CA 证书路径，非空时启用客户端证书验证
	ACME     ACMEConfig `yaml:"acme" mapstructure:"acme"`           // ACME 自动证书配置（可选）
	// 被动伪装层（roadmap §5.3 P1，形态对齐）：TLS 握手参数贴近主流 HTTP 栈。
	// 空 = 不覆盖（Go 默认，零回归）；非空 = 应用该顺序/ALPN 列表（显式启用，
	// 生效状态启动日志可观测——禁静默降级铁律）。
	CipherOrder []string `yaml:"cipher_order" mapstructure:"cipher_order"` // 如 [TLS_AES_128_GCM_SHA256 TLS_AES_256_GCM_SHA384]
	ALPN        []string `yaml:"alpn" mapstructure:"alpn"`                 // 如 [http/1.1 h2]
}

// ACMEConfig 是 ACME 自动证书的配置。
type ACMEConfig struct {
	Enabled    bool     `yaml:"enabled" mapstructure:"enabled"`
	Domains    []string `yaml:"domains" mapstructure:"domains"`
	Email      string   `yaml:"email" mapstructure:"email"`
	CacheDir   string   `yaml:"cache_dir" mapstructure:"cache_dir"`
	HTTP01     bool     `yaml:"http01" mapstructure:"http01"`
	HTTP01Port string   `yaml:"http01_port" mapstructure:"http01_port"`
}

// AuthConfig 是认证前 IP 门配置（auth 段，roadmap 11.5-②）：
//   - AllowIPs 是来源 IP 白名单（CIDR 列表；纯 IP 按 /32、/128 归一）。非空时所有认证
//     保护路由（含公开凭据端点 register/nonce/login）在**认证前**按解析后的客户端 IP
//     判定——不在任何网段 → 403（不泄露认证面）。空 = 特性不启用（零回归）。
//   - TrustedProxies 是信任的反向代理来源 IP/CIDR 列表。命中才解析 X-Forwarded-For
//     （从链右向左取第一个非信任项，标准语义）；未配置时一律忽略 XFF（防伪造）。
//     反向代理部署必须同时配置 trusted_proxies，否则白名单按直连 IP 判定
//     （对代理来源恒 403）。
type AuthConfig struct {
	AllowIPs       []string `yaml:"allow_ips" mapstructure:"allow_ips"`             // CIDR 列表；空 = 不启用（零回归）
	TrustedProxies []string `yaml:"trusted_proxies" mapstructure:"trusted_proxies"` // 信任的代理 IP/CIDR；空 = 不解析 XFF
}

// UsageConfig 是计量报告配置段（roadmap 11.10-⑩）：
//   - Enabled=false（缺省）零回归：不装配 usageStore、不落盘、不计数；
//   - Interval 是周期落盘间隔（>0 启用统一调度器周期 Flush；0 = 关闭周期落盘，
//     仅优雅停服时 Flush 一次）。
//
// 默认不启用（design docs/archive/2026-09-24-usage-report.md 风险与零回归：启用才产生落盘
// 与计数开销）；启动装配读一次，SIGHUP 后不重建（与 bucket_limits 同语义）。
type UsageConfig struct {
	Enabled  bool          `yaml:"enabled" mapstructure:"enabled"`
	Interval time.Duration `yaml:"interval" mapstructure:"interval"`
}

// OIDCConfig 是 OIDC 外部认证配置（external_auth.oidc 段，roadmap 11.7-⑥）。
// Enabled=false（缺省）→ 不装配（零回归：无 /auth/oidc/* 端点、认证链无 OIDC 成员）。
type OIDCConfig struct {
	Enabled bool `yaml:"enabled" mapstructure:"enabled"` // false = 不启用（零回归）
	// Issuer 是 OIDC discovery 基址（http(s)://…，追加 /.well-known/openid-configuration）。
	Issuer string `yaml:"issuer" mapstructure:"issuer"`
	// ClientID / ClientSecret 是 OIDC 客户端凭据（Authorization Code + PKCE）。
	ClientID     string `yaml:"client_id" mapstructure:"client_id"`
	ClientSecret string `yaml:"client_secret" mapstructure:"client_secret"`
	// RedirectURL 是授权码回调地址（必须是本服务可达的 /auth/oidc/callback）。
	RedirectURL string `yaml:"redirect_url" mapstructure:"redirect_url"`
	// ClaimOwner 是映射 owner 的 claim（默认 email，回退 sub）。
	ClaimOwner string `yaml:"claim_owner" mapstructure:"claim_owner"`
	// AutoProvision 声明「首次登录自动建本地凭据」的**意图**——**预留（未接线，2026-12 核对）**：
	// 值会传进 `oidcldap.OIDCAuthenticator.autoProvision`，但 OIDC 回调**从不读取**它，
	// 也不存在建凭据的实现（该认证器没有 credential store 依赖）⇒ 当前行为恒为
	// 「仅映射既有 owner」，与字段值无关。真实默认值 = 零值 false。
	//
	// 启用该能力需单独 PR：为认证器注入凭据存储 + 首次登录建条目 + 安全评审
	// （自动建凭据意味着任何能通过 OIDC 认证者即获得文件系统访问权）。
	AutoProvision bool `yaml:"auto_provision" mapstructure:"auto_provision"`
}

// LDAPConfig 是 LDAP 绑定认证配置（external_auth.ldap 段，roadmap 11.7-⑥）。
// Enabled=false（缺省）→ 不装配（零回归：无 /auth/ldap/* 端点、认证链无 LDAP 成员）。
type LDAPConfig struct {
	Enabled bool `yaml:"enabled" mapstructure:"enabled"`
	// URL 是 ldap:// 或 ldaps:// 服务地址（ldaps 严格校验证书，不提供 InsecureSkipVerify）。
	URL string `yaml:"url" mapstructure:"url"`
	// BindDN / BindPassword 是服务账号绑定（可空 = 匿名 search）。
	BindDN       string `yaml:"bind_dn" mapstructure:"bind_dn"`
	BindPassword string `yaml:"bind_password" mapstructure:"bind_password"`
	// BaseDN 是用户搜索基 DN。
	BaseDN string `yaml:"base_dn" mapstructure:"base_dn"`
	// UserFilter 是用户搜索过滤器（默认 (&(objectClass=inetOrgPerson)(uid={{username}}))；
	// {{username}} 占位符替换为登录用户名）。
	UserFilter string `yaml:"user_filter" mapstructure:"user_filter"`
	// UsernameAttr 是用户名属性（默认 uid）。
	UsernameAttr string `yaml:"username_attr" mapstructure:"username_attr"`
}

// AuthExternalConfig 是外部认证（OIDC/LDAP）配置段（external_auth，roadmap 11.7-⑥）。
// 双子段均 disabled（缺省）→ 特性不启用（零回归：无外部端点、认证链默认链不变）。
type AuthExternalConfig struct {
	OIDC OIDCConfig `yaml:"oidc" mapstructure:"oidc"`
	LDAP LDAPConfig `yaml:"ldap" mapstructure:"ldap"`
	// SessionSecret 是会话 cookie HMAC 密钥（32B，base64 或 raw）。为空时回落进程内
	// 随机密钥——**重启即全员下线**（文档明示：生产请持久化本值保持跨重启会话）。
	SessionSecret string `yaml:"session_secret" mapstructure:"session_secret"`
}

type RateLimitConfig struct {
	Enabled     bool          `yaml:"enabled" mapstructure:"enabled"`
	Requests    int           `yaml:"requests" mapstructure:"requests"`
	Window      time.Duration `yaml:"window" mapstructure:"window"`
	Coordinated bool          `yaml:"coordinated" mapstructure:"coordinated"` // 多实例协调（共享配额）；默认 false 零回归
	Backend     string        `yaml:"backend" mapstructure:"backend"`         // 协调后端：local（默认）/ file
	// Endpoints 是 per-endpoint 限流规则表（path → {limit, window}；空 = 不启用，零回归）。
	// 精确匹配优先 + "/" 段边界前缀最长匹配；无匹配规则透传（只限显式配置的端点，
	// 不误伤 hub/mux 长连）。规则非法值（limit<=0 / window<=0）沿用 NewRateLimiter
	// 默认化（归 5 / 1s）。装配点经 UpdateDimensions 接线（roadmap 12.1-6 片 2）。
	Endpoints map[string]EndpointLimit `yaml:"endpoints" mapstructure:"endpoints"`
	// EndpointDefault 是未匹配任何端点规则时的兜底规则；零值（limit<=0 且 window<=0）= 无兜底（透传）。
	EndpointDefault EndpointLimit `yaml:"endpoint_default" mapstructure:"endpoint_default"`
	// MaxConcurrent 是全局并发上限（同时处理中请求数）；0 = 不启用（零回归）。
	// 并发闸满立即 429，不消耗 per-IP/全局/endpoint 配额。
	MaxConcurrent int `yaml:"max_concurrent" mapstructure:"max_concurrent"`
	// Bandwidth 是文件级带宽限速（roadmap §6 P1）：upload/download 可选带宽上限，
	// per-owner 独立令牌桶。默认关（零回归）。限速生效可观测：首次触发 WaitN 阻塞
	// 记 Warn 日志 + PUT /api/config 可查。
	Bandwidth BandwidthConfig `yaml:"bandwidth" mapstructure:"bandwidth"`
}

// BandwidthConfig 是文件级带宽限速配置（rate_limit.bandwidth）。
type BandwidthConfig struct {
	Enabled      bool   `yaml:"enabled" mapstructure:"enabled"`             // 启用带宽限速；默认 false 零回归
	PerOwnerBPS  int64  `yaml:"per_owner_bps" mapstructure:"per_owner_bps"` // 每 owner 限速（bytes/sec）；<=0 = 不限速
	Burst        int64  `yaml:"burst" mapstructure:"burst"`                 // 桶容量（单次突发字节）；<=0 回落 = per_owner_bps（1 秒配额）
	CoordBackend string `yaml:"coord_backend" mapstructure:"coord_backend"` // 跨实例协调后端：local（进程内 token 桶，默认）/ file（文件原子计数共享配额）
}

// LoggingConfig 是进程级日志管线配置（`logging` 段，2026-12 新增，**取代**旧的
// 顶层 `log_level`/`log_format`——旧键已删除，属破坏性配置变更）。
//
// 背景：服务端日志此前只能写 stdout，以 `nohup ./sproxy &` 启动后日志随终端丢失，
// 运维无法回看。本段提供「落盘 + 轮转」，让日志与启动方式解耦。
//
// 默认值纪律（AGENTS.md 7c）：全部零值即**安全默认**——Level/Format 空、File 空
// （仅 stdout）、MaxSize 0（不轮转）、MaxArchives 0、KeepStdout false、Compress false。
// 归一（空 ⇒ info/text）在消费侧做（internal/logging.Normalize*），不在默认值里塞特化值。
type LoggingConfig struct {
	// Level 是日志级别：debug / info / warn / error；空 = info。
	Level string `yaml:"level" mapstructure:"level"`
	// Format 是日志格式：text / json；空 = text。
	Format string `yaml:"format" mapstructure:"format"`
	// File 是落盘路径（相对路径按进程工作目录解析）；空 = 仅标准输出（默认，零回归）。
	// 目录不存在时自动创建（0750），文件权限 0640。打开失败是**致命启动错误**
	// （fail-closed：绝不静默降级为只写 stdout，否则运维以为日志已落盘）。
	File string `yaml:"file" mapstructure:"file"`
	// MaxSize 是轮转阈值（ByteSize，如 "100MiB"）；0 = **不轮转**（默认）。
	// >0 时按**大小**轮转，粒度受 lumberjack 限制为 MiB（不足 1MiB 按 1MiB）。
	// 不轮转时仍可用外部 logrotate——但**重命名后本进程会继续写旧 inode**，
	// 请用 `copytruncate` 或改用本配置轮转。
	MaxSize ByteSize `yaml:"max_size" mapstructure:"max_size"`
	// MaxArchives 是保留归档份数（MaxSize>0 时必填 >=1：0 会让归档无界增长故被拒绝）。
	MaxArchives int `yaml:"max_archives" mapstructure:"max_archives"`
	// KeepStdout 为 true 时**同时**写标准输出（文件 + stdout 双写）；默认 false
	// （配了 file 就只写文件，避免同一行落两处）。
	KeepStdout bool `yaml:"keep_stdout" mapstructure:"keep_stdout"`
	// Compress 为 true 时归档 gzip 压缩（仅 MaxSize>0 有意义）；默认 false。
	Compress bool `yaml:"compress" mapstructure:"compress"`
	// SlowRequestThreshold 是「慢请求」告警阈值：请求耗时超过它时**无条件**打一条
	// Info 级「请求完成」（2xx 快请求只打 Debug，避免高 QPS 把落盘日志的轮转窗口冲掉）。
	// 0（默认）= 关闭该特性，行为与旧版一致（零回归）。
	SlowRequestThreshold time.Duration `yaml:"slow_request_threshold" mapstructure:"slow_request_threshold"`
}

// AuditConfig 是有界内存环形审计缓冲配置（audit.buffer_size）。
// BufferSize 为保留的审计事件条数上限（环形覆盖）。默认 2048（SetDefaults 填充，
// 意味着默认启用 ring）；0 = 显式关闭 ring（GET /api/audit 返回空表）；负值非法。
// 审计**默认落盘**（roadmap §2 P1）：RecordAudit append JSON lines 到
// <默认卷根>/audit/audit.log（合适位置自动选择，无需配置目录），启动时载入历史
// （重启可查）；打开失败降级为仅内存（审计绝不阻断启动）。
//
// 轮转（roadmap 11.5-⑥）：MaxSize > 0 时按文件大小轮转（audit.log → audit.log.1 …
// audit.log.N，保留 MaxArchives 份归档）；MaxSize = 0（默认）关闭轮转，行为与现状
// 逐字节一致（零回归）。
type AuditConfig struct {
	BufferSize int `yaml:"buffer_size" mapstructure:"buffer_size"`
	// MaxSize 是审计日志轮转阈值（字节，ByteSize 可配 "10MiB"）；0 = 关闭轮转。
	MaxSize ByteSize `yaml:"max_size" mapstructure:"max_size"`
	// MaxArchives 是保留归档份数（audit.log.1 … audit.log.N）；默认 3；0 = 轮转即删不留档。
	MaxArchives int `yaml:"max_archives" mapstructure:"max_archives"`
	// MaxTotalBytes 是审计**全部段（热 + 归档）总字节硬上限**（设计 M1-8 / T8）：
	// 达上限先删最旧归档；删尽仍放不下则有界丢弃新条目（计入 audit_dropped，绝不阻塞业务）。
	// 默认 1 GiB（**非零安全默认**，防磁盘打满 —— 用户要求 ⑩）；0 = 不限（不推荐）。
	MaxTotalBytes ByteSize `yaml:"max_total_bytes" mapstructure:"max_total_bytes"`
	// ArchiveDir 是**冷段归档目录**（M4）：非空时**启动期 + 每次轮转后**把封段归档到该目录并回收本地封段。
	// 指向一个挂载的冷存储卷目录（加密卷由卷自身提供 at-rest 加密）；空 ⇒ 不归档（默认）。
	ArchiveDir string `yaml:"archive_dir" mapstructure:"archive_dir"`
	// ArchiveVolume 是**冷段归档卷**（优选于 archive_dir）：非空时封段写入该卷的
	// 归档卷根的保留前缀下（**必须专用**：ACL 白名单为空且非默认卷，见 validateAuditArchiveVolume）。
	// at-rest 加密只在 `secretdata`/封装（enclosure）类卷成立（FS 层加密）；`extra.encrypt` 是
	// **本地卷**特性、不能选作归档卷 ⇒ 普通外部卷上的冷段是明文（与用户文件同口径，依赖后端自身加密）。
	// 与 archive_dir 同时配置时**以卷为准**（卷是受管存储，语义强于裸目录）。
	ArchiveVolume string `yaml:"archive_volume" mapstructure:"archive_volume"`
	// ArchiveKeep 是本地**保留**的最新封段数（0 = 全部归档；默认 0，建议按查询窗口显式配置）。
	ArchiveKeep int `yaml:"archive_keep" mapstructure:"archive_keep"`
	// Disabled 显式关闭审计（默认 false = 启用）：读面返回空表、写入 no-op，且**不创建**
	// 任何审计目录/文件（与 buffer_size=0 的区别：后者只关内存环形缓冲，落盘仍在）。
	Disabled bool `yaml:"disabled" mapstructure:"disabled"`
	// Startup 是审计的**启动期行为**（设计 docs/archive/2026-10-19-audit-service.md
	// §5.6 点 6 / M1-14）。
	Startup AuditStartupConfig `yaml:"startup" mapstructure:"startup"`
}

// AuditStartupConfig 是审计启动期行为配置（audit.startup.*）。
type AuditStartupConfig struct {
	// FailFast = true 时，审计落盘/服务装配失败即**中止启动**（panic ⇒ 进程退出），
	// 用于「合规要求审计必须可用」的部署；**默认 false** ⇒ 降级为仅内存 + Error 告警
	// （与既有行为逐字节一致：审计绝不阻断启动）。
	FailFast bool `yaml:"fail_fast" mapstructure:"fail_fast"`
}

// ArchiveConfig 是归档配置。
type ArchiveConfig struct {
	// KeyFile 是归档加密密钥文件（base64 32B 或 raw 32B；同 credential master key 语义）。
	KeyFile string `yaml:"key_file" mapstructure:"key_file"`
}

// OTELConfig 是 OpenTelemetry SDK 装配配置（观测面，非文件功能）。
// 默认关闭（telemetry.enabled=false）时 server 保持纯 slog 日志，零额外开销；
// 开启时由 autoexport 按标准环境变量（OTEL_TRACES_EXPORTER /
// OTEL_EXPORTER_OTLP_ENDPOINT 等）创建真实 exporter。OTLPEndpoint 提供
// 配置层面的显式覆写（优先于环境变量，见 provider.NewProvider）。
// SampleRatio 是 ParentBased(TraceIDRatioBased) 采样率，∈ (0,1]。
type OTELConfig struct {
	Enabled      bool    `yaml:"enabled" mapstructure:"enabled"`
	SampleRatio  float64 `yaml:"sample_ratio" mapstructure:"sample_ratio"`
	OTLPEndpoint string  `yaml:"otlp_endpoint" mapstructure:"otlp_endpoint"`
}

type ServerTimeouts struct {
	ReadHeader time.Duration `yaml:"read_header" mapstructure:"read_header"`
	Read       time.Duration `yaml:"read" mapstructure:"read"`
	Write      time.Duration `yaml:"write" mapstructure:"write"`
	Idle       time.Duration `yaml:"idle" mapstructure:"idle"`
	Shutdown   time.Duration `yaml:"shutdown" mapstructure:"shutdown"`
}

type VersionConfig struct {
	Enabled     bool          `yaml:"enabled" mapstructure:"enabled"`
	MaxVersions int           `yaml:"max_versions" mapstructure:"max_versions"`
	Retention   time.Duration `yaml:"retention" mapstructure:"retention"`     // 保留期，0=不启用保留期清理
	GCInterval  time.Duration `yaml:"gc_interval" mapstructure:"gc_interval"` // 周期 GC 间隔，0=关闭周期 GC
}

// WebDAVConfig 是本地卷 WebDAV 服务端配置。
type WebDAVConfig struct {
	// Enabled 控制 /dav/ 是否装配（默认 false 零回归）。
	Enabled bool `yaml:"enabled" mapstructure:"enabled"`
}

// DefaultTrashRetention 是回收站保留期的默认值（7 天）。单源：GC 任务与
// 「实际生效值」上报（GET /api/config 的 trash_retention）都读它，避免两处各写一份。
const DefaultTrashRetention = 7 * 24 * time.Hour

// EffectiveTrashRetention 返回**实际生效**的回收站保留期（ttl <= 0 ⇒ 默认 7 天）。
//
// 注意 ttl == 0 的语义在 GC 任务里是「立即过期」（cleanupTrashWalk 按 mtime+ttl 判定），
// 但配置零值同时表示「未配置」⇒ 任务侧用 ttl<=0 回落默认值（见 routes_setup.trashGCTask）。
// 本函数必须与任务侧同口径，否则 UI 显示保留期与真实 GC 行为不一致。
func EffectiveTrashRetention(ttl time.Duration) time.Duration {
	if ttl <= 0 {
		return DefaultTrashRetention
	}
	return ttl
}

// TrashConfig 是回收站配置（roadmap P2 回收站）。
type TrashConfig struct {
	// TTL 是保留期（默认 7d；0 = 立即过期）。
	TTL time.Duration `yaml:"ttl" mapstructure:"ttl"`
	// GCInterval 是周期清理间隔（默认 1h；0 = 关闭周期 GC，仅手动 CleanupTrash）。
	GCInterval time.Duration `yaml:"gc_interval" mapstructure:"gc_interval"`
}

// MaintenanceWindowConfig 是调度器维护窗口配置（roadmap 11.10-H2）。
// 窗口外 MaintenanceOnly 任务（version-gc / trash-gc）跳过执行；
// 未启用（默认）或未配窗口 = 恒执行（零回归）。
type MaintenanceWindowConfig struct {
	// Enabled 是否启用维护窗口（默认 false = 零回归）。
	Enabled bool `yaml:"enabled" mapstructure:"enabled"`
	// Start 窗口开始（"HH:MM" 24h；End<=Start 视为跨午夜）。
	Start string `yaml:"start" mapstructure:"start"`
	// End 窗口结束（"HH:MM" 24h；End<=Start 视为跨午夜）。
	End string `yaml:"end" mapstructure:"end"`
}

// SchedulerConfig 是统一任务调度器配置段。
type SchedulerConfig struct {
	// MaintenanceWindow 是维护窗口（默认关闭 = 恒执行，零回归）。
	MaintenanceWindow MaintenanceWindowConfig `yaml:"maintenance_window" mapstructure:"maintenance_window"`
}

// DedupConfig 是内容寻址去重配置（dedup 段）。
// Enabled=true 时上传按 SHA-256 查重：同 owner 同卷已有同内容 → 硬链接零拷贝 + 引用
// 计数台账（meta/dedup.json），配额只计首份物理占用；删除时引用计数归零才真正释放。
// 默认关闭（零回归）；只同卷硬链（跨卷不合并），台账 per-tenant（owner 隔离）。
type DedupConfig struct {
	Enabled bool `yaml:"enabled" mapstructure:"enabled"`
}

// DefaultHubTCPListen 是 hub 裸 TCP 中继的默认监听地址（transports.tcp.listen 为空时）。
// 与 sclient relay --transport tcp 无 --hub 的默认回落（127.0.0.1:18084）对齐。
//
// 安全边界：默认绑定 **loopback**（127.0.0.1）——裸 TCP 中继是网络面服务，全接口
// 绑定意味着任意网卡可达（属 SSRF/暴露面攻击目标）；远程节点可达需显式配置
// `listen: ":18084"` 或具体网卡 IP。注册准入由 SproxySig AccessKey + HMAC proof
// 保证（fail-closed：凭据 Ring 空时 hub 拒绝所有注册）。
const DefaultHubTCPListen = "127.0.0.1:18084"

// DefaultXferTCPListen 是 xfer_tcp 明文 listener 的默认监听地址
// （transports.xfer_tcp.listen 为空时）。
//
// 安全边界：默认绑定 **loopback**（127.0.0.1）——xfer listener 承载文件内容
// （文件 API 隧道面），全接口绑定意味着任意网卡可达（数据泄露面）；远程节点可达需
// 显式配置 `listen: ":<port>"`。明文 tcp 仅显式 option，TLS 机密性 + Ed25519 指纹
// pinning 由 xfer_tls / tls_enabled 保证。
const DefaultXferTCPListen = "127.0.0.1:18086"

// DefaultXferTLSListen 是 xfer_tls listener 的默认监听地址
// （transports.xfer_tls.listen 为空时）。同样默认绑 loopback。
const DefaultXferTLSListen = "127.0.0.1:18087"

// DefaultHubQUICListen 是 hub QUIC 中继的默认监听地址（transports.quic.listen 为空时）。
// 与 sclient relay --transport quic 无 --hub 的默认回落（127.0.0.1:18088）对齐。
//
// 安全边界：默认绑定 **loopback**（127.0.0.1）——QUIC 中继是网络面服务（UDP），
// 全接口绑定意味着任意网卡可达（属 SSRF/暴露面攻击目标）；远程节点可达需显式配置
// `listen: ":18088"` 或具体网卡 IP。注册准入由 SproxySig AccessKey + HMAC proof
// 保证（fail-closed：凭据 Ring 空时 hub 拒绝所有注册）。
const DefaultHubQUICListen = "127.0.0.1:18088"

// DefaultHubGRPCListen 是 hub gRPC 中继的默认监听地址（transports.grpc.listen 为空时）。
const DefaultHubGRPCListen = "127.0.0.1:18090"

// HubConfig 配置 Hub 中继系统。
// 节点注册准入由凭据 Ring 提供（SproxySig AccessKey + HMAC proof），
// hub 级不再需要任何 token 配置。
type HubConfig struct {
	Enabled bool   `yaml:"enabled" mapstructure:"enabled"`
	NodeID  string `yaml:"node_id" mapstructure:"node_id"`
	// PersistFile 是 hub 状态持久化文件路径。非空时启用状态持久化
	// （节点注册/信令收件箱在重启间保留）；为空则持久化关闭（现有行为）。
	PersistFile string `yaml:"persist_file" mapstructure:"persist_file"`
	// MaxConnections 是 Hub 同时处理的中继节点连接数上限（I30），0 或不填使用默认 256。
	MaxConnections int `yaml:"max_connections" mapstructure:"max_connections"`
	// MaxStreams 是每条 xfer 隧道连接同时处理的流上限（0 或不填使用默认 256）。
	// 达上限暂停 Accept（背压）；每流 = goroutine + 窗口缓冲，防单连接无限开流。
	MaxStreams int              `yaml:"max_streams" mapstructure:"max_streams"`
	Transports TransportConfigs `yaml:"transports" mapstructure:"transports"`
	// VirtualSubnet 是虚拟 IP 分配的 IPv4 子网（CIDR）。默认 CGNAT 100.64.0.0/10
	// （RFC 6598，Tailscale 同款）；空值由 SetDefaults 填默认。Validate 限定 IPv4。
	// 子网首地址（.1）保留为网关/默认，实际分配从 .2 起。
	VirtualSubnet string `yaml:"virtual_subnet" mapstructure:"virtual_subnet"`
	// DHT 是节点发现表实现选择：""（默认）= 内置内存 DHT（不合并候选）；
	// "kad" = Kademlia（ext/kad，XOR 距离路由表）。启用 kad 后，注册节点喂入
	// DHT，/api/hub/nodes 合并 DHT 候选（路由表仍权威，DHT 只提供候选/发现）。
	DHT string `yaml:"dht" mapstructure:"dht"`
	// DHTSeeds 是 DHT 引导种子节点地址（仅 DHT=kad 时消费；空 = 不引导）。
	// 当前无 hub 联邦，种子用于未来多 hub DHT 组网；填入即调 Bootstrap 插入路由表。
	DHTSeeds []string `yaml:"dht_seeds" mapstructure:"dht_seeds"`
	// DHTPersistFile 是 kad DHT 路由表（k-bucket）持久化文件路径。非空且
	// hub.dht=kad 时启用 k-bucket 落盘（重启后恢复上次发现缓存，不冷启动）；
	// 为空则持久化关闭（现有行为）。快照只存 id/route_id/addr（发现缓存无
	// secret），损坏/缺失/超限文件按空桶启动。路由表仍 hub 权威，DHT 持久化
	// 是缓存语义。
	DHTPersistFile string `yaml:"dht_persist_file" mapstructure:"dht_persist_file"`
	// Federation 是 hub 联邦（hub-to-hub peering）配置。启用后本 hub 向配置的
	// 对端 hub 周期拉取节点表（联邦候选），并把本 hub 路由表节点表暴露给对端
	// （入站端点 /api/hub/federation/nodes，受 SproxySig 认证保护）。
	// 路由表仍本 hub 权威，联邦只提供发现/可达性，不改路由表状态。
	Federation FederationConfig `yaml:"federation" mapstructure:"federation"`
	// XferIdentityFile 是服务端 xfer listener 的 Ed25519 身份文件路径（AD-4：
	// 用于握手指纹 pinning）。为空时回落到 XDG 用户配置目录
	// （os.UserConfigDir()/sproxy/server-identity.json），**绝不放 storage_root 下**
	// （与文件 API 命名空间重叠，已认证 peer 可经 /download 读取私钥——审查 C-1）。
	XferIdentityFile string `yaml:"xfer_identity_file" mapstructure:"xfer_identity_file"`
}

// FederationConfig 是 hub 联邦节点表同步的配置。
// Enabled 时注册入站联邦节点表端点（/api/hub/federation/nodes，按调用方 mesh
// 过滤返回本 hub 路由表节点）；Peers 非空时启动出站周期拉取。
type FederationConfig struct {
	Enabled bool `yaml:"enabled" mapstructure:"enabled"`
	// Peers 是联邦对端 hub 列表（出站拉取）。空 = 本 hub 仅作为被 peer（不主动拉取）。
	Peers []FederationPeerConfig `yaml:"peers" mapstructure:"peers"`
	// Interval 是出站拉取周期，默认 30s。
	Interval time.Duration `yaml:"interval" mapstructure:"interval"`
	// Timeout 是单次拉取超时，默认 10s。
	Timeout time.Duration `yaml:"timeout" mapstructure:"timeout"`
	// PersistFile 是联邦候选节点表持久化文件路径。非空时启用候选持久化（重启后恢复
	// 上次同步的候选节点，不冷启动）；为空则持久化关闭（现有行为）。快照只存
	// id/addr/mesh（发现缓存无 secret），损坏/缺失文件按空候选启动。
	PersistFile string `yaml:"persist_file" mapstructure:"persist_file"`
}

// FederationPeerConfig 是联邦对端 hub 的配置（出站拉取）。
// 认证复用 SproxySig AccessKey/AccessKeySecret（与 hub 节点注册准入同一模式）。
type FederationPeerConfig struct {
	// ID 是对端 hub 唯一标识（日志/去重用；为空回落 URL）。
	ID string `yaml:"id" mapstructure:"id"`
	// URL 是对端节点表端点基址（如 http://127.0.0.1:18083）。为空回落默认
	// loopback（http://127.0.0.1:18083）——远程 peering 必须显式配置 URL。
	URL string `yaml:"url" mapstructure:"url"`
	// AccessKey / AccessKeySecret / AccessKeyID 是对端 hub 认可的 SproxySig 凭据
	// （AccessKeyID 是 SK 条目 skeyID，v2 协议必传）。目标 hub 凭据 Ring 非空时
	// 必填；远程 peering（URL host 非 loopback）由 Validate 强制要求（fail-closed）。
	AccessKey       string `yaml:"access_key" mapstructure:"access_key"`
	AccessKeySecret string `yaml:"access_key_secret" mapstructure:"access_key_secret"`
	AccessKeyID     string `yaml:"access_key_id" mapstructure:"access_key_id"`
	// CAFile 是对端 hub 的 TLS 受信 CA 证书文件路径（PEM）。非空时用该 CA 构建
	// 专属证书池严格校验对端证书（InsecureSkipVerify=false，ServerName 由 URL host
	// 自动校验）——自签 hub 的远程 peering 应配置 ca_file（受信 CA）而非跳过校验。
	// 为空时使用系统根证书池（默认，fail-closed：证书非法即拒绝）。与
	// InsecureSkipVerify 互斥。
	CAFile string `yaml:"ca_file" mapstructure:"ca_file"`
	// InsecureSkipVerify 为 true 时跳过 TLS 证书校验。**仅允许 loopback peer**
	// （本机自签开发/测试）；远程 peer 配置该选项由 Validate 拒绝（MITM 风险），
	// 远程自签场景应改用 ca_file。默认 false。
	InsecureSkipVerify bool `yaml:"insecure_skip_verify" mapstructure:"insecure_skip_verify"`
}

// TransportConfigs 聚合所有可用的传输层配置。
type TransportConfigs struct {
	WS  WSTransportConfig  `yaml:"ws" mapstructure:"ws"`   // WebSocket 传输（挂载到主 HTTP server，固定 /ws）
	TCP TCPTransportConfig `yaml:"tcp" mapstructure:"tcp"` // 裸 TCP 中继传输（独立端口监听，默认关闭）
	// QUIC 是 UDP 形态的中继传输（独立端口监听，默认关闭）。复用 ext/quic
	// （quic-go），UDP 形态对抗 DPI 干扰；连接接入后走与 TCP 完全相同的
	// HandleConn 注册/鉴权/中继路径（xfer.Listener 抽象传输无关）。
	QUIC QUICTransportConfig `yaml:"quic" mapstructure:"quic"`
	// GRPC 是 gRPC 传输（HTTP/2 形态，roadmap P2 gRPC 传输装配）：独立端口监听。
	GRPC GRPCTransportConfig `yaml:"grpc" mapstructure:"grpc"`
	// XferTCP/XferTLS 是服务端 xfer listener（阶段 5 工作项 1）：接收
	// `sclient tunnel --xfer tcp/tcp+tls --hub <addr>` 的会话，经 mux → tunnel 解密 →
	// 路由到本地文件 API。与 hub 中继不同，xfer listener 不参与节点注册/VIP/DHT。
	XferTCP XferTransportConfig `yaml:"xfer_tcp" mapstructure:"xfer_tcp"` // 明文 xfer listener（显式 option；tls_enabled 可升级）
	XferTLS XferTransportConfig `yaml:"xfer_tls" mapstructure:"xfer_tls"` // TLS xfer listener（默认，段名即约定恒 TLS）
}

// WSTransportConfig 配置 WebSocket 传输监听。
// 当前 WS 升级端点挂载到主 HTTP server（与文件服务同端口，路径由 Path 指定），
// 因此 Listen 字段仅作预留（独立端口模式未来扩展），实际监听端口由 addr 决定。
type WSTransportConfig struct {
	Enabled bool   `yaml:"enabled" mapstructure:"enabled"`
	Listen  string `yaml:"listen" mapstructure:"listen"`
	// Path 是 WS 升级路径（roadmap §5.3 P1 被动伪装层：形态对齐，贴近业务路径）。
	// 默认 "/ws"（S36 曾废弃固定，现恢复可配——显式配置才生效，默认零回归）；
	// 客户端须用同一路径（sclient relay --ws-path 同步）。
	Path string `yaml:"path" mapstructure:"path"`
	// UpgradeHeader 是 WS 升级**附加校验头**值（形态对齐 §5.3；默认空 = 不校验零回归）：
	// 非空时服务端校验客户端 X-WebSocket-Profile == 值（不匹配 400），客户端须
	// 以相同值连接——两端一致才连通。标准 Upgrade: websocket 由库校验，不替换。
	UpgradeHeader string `yaml:"upgrade_header" mapstructure:"upgrade_header"`
}

// TCPTransportConfig 配置裸 TCP 中继传输监听。
// 与 WS 不同，TCP 是独立 raw TCP listener（不走 HTTP server），端口由 Listen 指定。
// 默认关闭（Enabled=false），显式开启才生效。Listen 为空时回落默认
// 127.0.0.1:18084（loopback，与 sclient relay --transport tcp 无 --hub 的默认回落
// 一致）。远程节点可达需显式配置 `listen: ":18084"` 或具体网卡 IP（安全边界：默认
// 不绑定全部接口，见 DefaultHubTCPListen 注释）。
type TCPTransportConfig struct {
	Enabled bool   `yaml:"enabled" mapstructure:"enabled"`
	Listen  string `yaml:"listen" mapstructure:"listen"`
}

// QUICTransportConfig 配置 QUIC 中继传输监听（UDP 形态，独立端口）。
// 与 TCP 同级：独立 raw QUIC listener（不走 HTTP server），默认关闭。Listen 为空时
// 回落默认 127.0.0.1:18088（loopback，与 sclient relay --transport quic 无 --hub
// 的默认回落一致）。远程节点可达需显式配置 `listen: ":18088"` 或具体网卡 IP
// （安全边界：默认不绑定全部接口，见 DefaultHubQUICListen 注释）。
// QUIC 传输自带 TLS（ALPN sproxy-quic）：未配置证书时 ext/quic 回落开发用自签证书
// （生产应显式配置 SPROXY_QUIC_CERT_FILE/KEY_FILE，客户端经 CA 池校验）。
type QUICTransportConfig struct {
	Enabled bool   `yaml:"enabled" mapstructure:"enabled"`
	Listen  string `yaml:"listen" mapstructure:"listen"`
}

// GRPCTransportConfig 配置 gRPC 中继传输（HTTP/2 形态，roadmap P2 gRPC 传输装配）。
// 独立端口监听（默认 127.0.0.1:18090，loopback）。
type GRPCTransportConfig struct {
	Enabled bool   `yaml:"enabled" mapstructure:"enabled"`
	Listen  string `yaml:"listen" mapstructure:"listen"`
}

// XferTransportConfig 配置服务端 xfer listener（阶段 5 工作项 1）。
//
// 两段（xfer_tcp / xfer_tls）共用本结构：
//   - xfer_tls 段恒为 TLS（段名即约定），TLSEnabled 不消费；
//   - xfer_tcp 段默认为明文（裸 tcp，显式 option），TLSEnabled=true 时升级为 TLS
//     （复用 tcp+tls 传输，与 xfer_tls 同一证书源 cfg.TLS.*）。
//
// Listen 为空时回落 loopback 默认地址（DefaultXferTCPListen / DefaultXferTLSListen）——
// xfer listener 承载文件内容，默认不绑全部接口，远程可达须显式 listen。
type XferTransportConfig struct {
	Enabled bool   `yaml:"enabled" mapstructure:"enabled"`
	Listen  string `yaml:"listen" mapstructure:"listen"`
	// TLSEnabled 仅 xfer_tcp 段有意义：true 把明文 xfer listener 升级为 TLS。
	TLSEnabled bool `yaml:"tls_enabled" mapstructure:"tls_enabled"`
}

// WebConfig 控制 Web UI 的传输行为。
// Tunnel=true 时 Web 领域方法默认走加密隧道（由 SK 派生密钥）；false 走直连 SproxySig。
// 页面另有 localStorage 调试开关，可临时覆盖（仅调试用，非敏感开关可持久化）。
type WebConfig struct {
	Tunnel bool `yaml:"tunnel" mapstructure:"tunnel"`
}

// IssuesExecutionConfig 是「待处理事项」自动重试的执行节奏。
//
// 全部字段零值 ⇒ 使用内建默认（tick_budget=20 / item_timeout=3m / max_attempts=5），
// 保证既有部署零回归。
type IssuesExecutionConfig struct {
	// TickBudget 是单轮最多执行多少条（0 ⇒ 20）。与按 kind 轮转共同保证跨类型公平。
	TickBudget int `yaml:"tick_budget" mapstructure:"tick_budget"`
	// ItemTimeout 是**单条**执行超时（0 ⇒ 3m）：一条卡住不得吃掉整轮。
	ItemTimeout time.Duration `yaml:"item_timeout" mapstructure:"item_timeout"`
	// MaxAttempts 是单条重试上限（0 ⇒ 5），达上限转人工。
	MaxAttempts int `yaml:"max_attempts" mapstructure:"max_attempts"`
}

// SyncConfig 是文件同步任务（SyncManager）配置。
type SyncConfig struct {
	// MaxConcurrent 最大并发同步任务数，默认 3。
	MaxConcurrent int `yaml:"max_concurrent" mapstructure:"max_concurrent"`
	// TaskTTL 完成任务保留时间，默认 24h。
	TaskTTL time.Duration `yaml:"task_ttl" mapstructure:"task_ttl"`
	// MaxRetries 瞬时网络错误（可重试）最大重试次数，默认 10（对齐 cloud retry）。
	MaxRetries int `yaml:"max_retries" mapstructure:"max_retries"`
	// RetryDelay 指数退避基准延迟（第 1 次重试的等待时长），默认 10s。
	RetryDelay time.Duration `yaml:"retry_delay" mapstructure:"retry_delay"`
	// RetryBackoff 指数退避倍率（每次重试延迟乘以此值，如 2 = 2x），默认 2。
	// 退避上限封顶 RetryDelay*10（对齐 cloud 重试预算，避免长尾任务卡死）。
	RetryBackoff float64 `yaml:"retry_backoff" mapstructure:"retry_backoff"`
}

// SyncRemoteConfig 是同步远程节点配置（sync_remotes 数组元素）。
// URL 必须为 http(s)://host:port；AccessKey/AccessKeySecret 是远程 sproxy 认可的
// SproxySig 凭据（未配置时创建远程任务在 SyncManager 层 fail-closed 拒绝，Validate 只校验 URL/name）。
// SyncRemoteConfig 是 `sync_remotes[]` 元素：一个同步远程节点。
//
// **载体分组**（kind 决定用哪组；缺省 direct = 旧配置零迁移）：
//   - direct：url + SproxySig 凭据（现状）；
//   - mesh：node + volume + peer_pins（零信任，无需对端可达；写批次装配）；
//   - baidupcs：volume（本机网盘卷名，P4；装配层按名查 StorageFS，无需对端）。
//
// 两组字段同时存在于本结构是刻意的：载体是「怎么到对端」的正交维度，模型一次定清，
// 将来加载体只加 kind 取值与参数，不改任务模型与持久化。
type SyncRemoteConfig struct {
	Name string `yaml:"name" mapstructure:"name"`
	// Kind 为载体类型："" / "direct"（默认）| "mesh"。
	Kind string `yaml:"kind" mapstructure:"kind"`

	// ---- direct 组 ----
	URL             string `yaml:"url" mapstructure:"url"`
	AccessKey       string `yaml:"access_key" mapstructure:"access_key"`
	AccessKeySecret string `yaml:"access_key_secret" mapstructure:"access_key_secret"`
	AccessKeyID     string `yaml:"access_key_id" mapstructure:"access_key_id"`

	// ---- mesh 组 ----
	Node      string   `yaml:"node" mapstructure:"node"`
	Volume    string   `yaml:"volume" mapstructure:"volume"`
	PeerPins  []string `yaml:"peer_pins" mapstructure:"peer_pins"`
	Transport string   `yaml:"transport" mapstructure:"transport"`
}

// RegistrationConfig 是注册（凭据登记）相关配置。
// Disable 缺省 false = 允许注册（默认，首启 anonymous 凭据生成）；true = 禁止注册
// （仅存量用户，无法新增用户）。字段命名避免"allow=false 表示允许"的反直觉语义。
// ForceTOTP（yaml force_totp，默认 false）：true 时 register 走 TOTP 分支——注册
// 只下发 AK + otpauth_uri/base32_secret（用户须经 TOTP 登录拿 session SK，DEC-B），
// 不直接下发明文 SK。false（默认）= 简单 AK/SK 模式（register 直接下发 SK）。
type RegistrationConfig struct {
	Disable bool `yaml:"disable" mapstructure:"disable"`
	// ForceTOTP 强制 TOTP 注册（DEC-B）：默认 false = 简单 AK/SK 注册（4A 语义
	// 回归）；true = 仅按 TOTP 注册（不建 SK 条目，见 register_handler.go）。
	ForceTOTP bool `yaml:"force_totp" mapstructure:"force_totp"`
	// SessionTTL 是 TOTP 登录（login_type=web，缺省）签发的 session SK 有效期
	// （D3 服务端控 TTL；默认 24h）。
	SessionTTL time.Duration `yaml:"session_ttl" mapstructure:"session_ttl"`
	// CliTTL 是 login_type=cli（sclient trust login 回填）的 session SK 有效期
	// （默认 7d——CLI 长期运行 daemon 需要更长会话磨损窗口）。
	CliTTL time.Duration `yaml:"cli_ttl" mapstructure:"cli_ttl"`
	// LoginFailLimit 是 per-AK 失败锁定阈值（U4）：该 AK 连续失败达此次数即进入
	// 锁定窗口（默认 5）。锁定窗口内该 AK 的登录一律 401（含正确动态码，不随 IP
	// 变化失效——防分布式 botnet 爆破）。
	LoginFailLimit int `yaml:"login_fail_limit" mapstructure:"login_fail_limit"`
	// LoginFailWindow 是 per-AK 失败锁定期（默认 15m，U4）：达 LoginFailLimit 后
	// 锁定 LoginFailWindow 时长，到期自动解锁（无需管理员介入）。
	LoginFailWindow time.Duration `yaml:"login_fail_window" mapstructure:"login_fail_window"`
	// DownloadTokenTTL 是「URL 票」形态的 SproxySig 有效期（`?spx_sig=`，浏览器原生标签
	// `<video>/<img>` 无法自定义请求头只能用 URL 承载授权）。默认 1h（用户裁定 2026-10-21）；
	// 0/缺省 = 1h；短 TTL 降低 URL 泄露窗口，长 TTL 适配长视频连续播放。
	DownloadTokenTTL time.Duration `yaml:"download_token_ttl" mapstructure:"download_token_ttl"`
}

// DefaultDownloadTokenTTL 是 URL 票 TTL 的默认值（1h）。
//
// **单源**：`pkg/authn/sproxyauth` 的 defaultURLSigTTL、`GET /api/config` 的
// download_token_ttl_ms、以及前端「未取到服务端值时的兜底 TTL」都必须与它同口径，
// 否则会出现「服务端默认 1h，前端却签 3h ⇒ `<video>` 全程 401」（2026-12-11 实测）。
const DefaultDownloadTokenTTL = time.Hour

// EffectiveDownloadTokenTTL 返回**实际生效**的 URL 票 TTL（<=0 ⇒ 默认 1h）。
// 认证器与配置上报共用，避免两处各写一份默认值。
func EffectiveDownloadTokenTTL(ttl time.Duration) time.Duration {
	if ttl <= 0 {
		return DefaultDownloadTokenTTL
	}
	return ttl
}

// VaultConfig 是 Vault Transit 后端子配置（credential_store.vault 段，
// backend=vault + encrypt=true 时必需）。
type VaultConfig struct {
	Addr    string `yaml:"addr" mapstructure:"addr"`
	Mount   string `yaml:"mount" mapstructure:"mount"` // transit engine 挂载（默认 "transit"）
	KeyName string `yaml:"key_name" mapstructure:"key_name"`
	// TokenFile 是 Vault token 文件路径（读取后 trim）；为空时回落 TokenEnv 环境变量。
	TokenFile string        `yaml:"token_file" mapstructure:"token_file"`
	TokenEnv  string        `yaml:"token_env" mapstructure:"token_env"` // 默认 "VAULT_TOKEN"
	CAFile    string        `yaml:"ca_file" mapstructure:"ca_file"`     // 自签 CA PEM 路径（可选，默认系统池）
	Timeout   time.Duration `yaml:"timeout" mapstructure:"timeout"`     // 默认 10s
	// CacheTTL 是 VaultTransitStorer decrypt 结果缓存 TTL（默认 30s）。viper 零值歧义
	// 无法区分「未设」与「显式 0」——SetDefaults 对 <=0 一律回落 30s（负值同视为未设），
	// 故 config 层缓存恒默认开、不可显式关（文档注明）；VaultOptions.CacheTTL 内部 API
	// 可传 0 关闭（测试用）。
	CacheTTL time.Duration `yaml:"cache_ttl" mapstructure:"cache_ttl"`
}

// CredentialStoreConfig 是凭据静态存储加密配置（credential_store 段，4C-2）。
// Encrypt 缺省 false = 明文（现状 accesskey.CredentialStore，零回归）；true = 装配
// accesskey.EncryptingStorer 对 <tenant>/meta/credentials.json 做字节级加密静态存储，
// backend 选择加密后端：
//
//   - backend=aesgcm（缺省/空）：本地 AES-256-GCM 加密（master_key_file 或环境变量
//     CredentialMasterKeyEnv 作 master key，见下）；
//   - backend=vault：HashiCorp Vault Transit 引擎加解密（密钥永不出 Vault，见 VaultConfig），
//     忽略 master_key_file，要求 vault 子段 addr/key_name/token 源齐全。
//
// master key 说明（aesgcm）：Encrypt=true + backend=aesgcm 必须能解析出 32B master key
// （base64 32B 或 raw 32B）——优先 master_key_file（文件可读性在装配层校验）；为空时回落
// 环境变量 CredentialMasterKeyEnv（base64 32B）。本任务不做口令派生路径（无独立盐配置），
// 该 32B 直接作 AES-256 key（EncryptWithKey 内部随机 nonce 已提供语义安全）。
type CredentialStoreConfig struct {
	Encrypt bool `yaml:"encrypt" mapstructure:"encrypt"`
	// Backend 是加密后端枚举：aesgcm（缺省）| vault；空 → SetDefaults 归一 aesgcm。
	Backend string `yaml:"backend" mapstructure:"backend"`
	// MasterKeyFile 是 master key 文件路径（base64 32B 或 raw 32B，见
	// accesskey.LoadMasterKeyFromFile）。backend=aesgcm 时为空回落 CredentialMasterKeyEnv。
	MasterKeyFile string `yaml:"master_key_file" mapstructure:"master_key_file"`
	// Vault 是 backend=vault 时的子配置（见 VaultConfig）。
	Vault VaultConfig `yaml:"vault" mapstructure:"vault"`
}

// CredentialsConfig 是凭据域配置（credentials 段）：当前含定期自动轮换调度
// （Rotation 子段）。
//
// rotation 语义（2026-09-17 用户决策）：
//   - interval=0（默认）= 关闭自动轮换（零回归，行为与无本功能完全一致）；
//   - notify_before 默认 168h（7 天）：SK 到期前 7 天开始轮换，避免到期当天才换
//     （客户端有感知的断链窗口）；
//   - keep_old 默认 2：轮换后保留旧 SK 数。>1 时新 SK 生效后旧 SK 在宽限期内仍可用
//     （客户端配置回填前不断签）；超出部分由调度器裁剪（真删，非仅过期）。
type CredentialsConfig struct {
	Rotation RotationConfig `yaml:"rotation" mapstructure:"rotation"`
}

// RotationConfig 是凭据定期自动轮换调度配置（credentials.rotation 段）。
type RotationConfig struct {
	// Interval 是轮换调度周期；0 = 关闭（默认，零回归）。
	Interval time.Duration `yaml:"interval" mapstructure:"interval"`
	// NotifyBefore 是到期前提前轮换的提前量（默认 168h = 7 天）；SK 到期时间
	// ≤ now+NotifyBefore 即触发轮换。0 = 到期当天才轮换（不建议）。
	NotifyBefore time.Duration `yaml:"notify_before" mapstructure:"notify_before"`
	// KeepOld 是轮换后保留的旧 SK 数（默认 2）；超过部分由调度器裁剪删除。
	KeepOld int `yaml:"keep_old" mapstructure:"keep_old"`
}

// CredentialMasterKeyEnv 是 credential_store 加密装配的 master key 环境变量名
// （base64 编码 32B）。master_key_file 非空时优先读文件；仅文件未配置时读本变量。
const CredentialMasterKeyEnv = "SPROXY_CREDENTIAL_MASTER_KEY"

// DefaultStorageRoot 是 storage_root 与合成默认卷的缺省挂载根。Default()/SetDefaults()
// 共用同一常量（单一事实源），避免魔数在多处漂移。
const DefaultStorageRoot = "./storage"

// VolumeACLMode 是卷 ACL 模式。allow=默认拒绝+白名单；deny=默认开放+黑名单。
type VolumeACLMode string

const (
	VolumeACLAllow VolumeACLMode = "allow"
	VolumeACLDeny  VolumeACLMode = "deny"
)

// VolumeACLConfig 是卷 ACL 配置（volumes[].acl）。
// Mode 缺省 deny（默认开放，单卷零回归）；显式 allow 时仅列出的 owner 可写入该卷。
// Owners 是 owner 白/黑名单（按 owner 名段名校验，语义由装配层按 Mode 解释）。
//
// 安全边界（security MEDIUM 文档化落点，行为有意维持）：未配置/空 ACL（Mode=deny +
// 空 owners）= **默认开放**——这是为兼容默认卷/旧单根布局的有意语义（规格 AD-6，
// 2026-09-08 裁定维持全开放）；生产环境对敏感卷请显式 `mode: allow` 白名单收紧。
type VolumeACLConfig struct {
	Mode   VolumeACLMode `yaml:"mode" mapstructure:"mode"`
	Owners []string      `yaml:"owners" mapstructure:"owners"`
	// MeshReaders 是跨节点授权条目（Y 一期只读 + Y 二期 scope 轴）；省略 = 无任何节点被授权。
	MeshReaders []VolumeMeshReaderConfig `yaml:"mesh_readers,omitempty" mapstructure:"mesh_readers"`
}

// VolumeMeshReaderConfig 是卷 ACL 的跨节点授权条目：把 mesh 节点身份（node + Ed25519 指纹）
// 绑定到一个 owner 命名空间与**权限范围 scope**（Y 二期 P3；规格 §5.7）。
//
// 安全边界：pkg/volume 侧的比较归一化**不做**规范形校验（不校验 sha256: 前缀与 64 位 hex），
// 畸形指纹在授权判定里只会「静默永不命中」；因此解析期（Validate）的校验是唯一防线，
// 非法指纹必须在此被响亮拒绝（fail-closed）。scope 同理（未知值必须响亮拒绝，而不是留到
// 运行期 fail-closed 静默拒绝——那会让「我明明配了写权限」无从排查）。
type VolumeMeshReaderConfig struct {
	Node        string `yaml:"node" mapstructure:"node"`
	Fingerprint string `yaml:"fingerprint" mapstructure:"fingerprint"`
	Owner       string `yaml:"owner" mapstructure:"owner"`
	// Scope 是授权范围：read（只读，**缺省**，零回归）| write（只写）| rw（读写）。
	// **读不隐含写、写不隐含读**；未知值在 Validate 期被拒绝。取值集合与判定实现单一事实源在
	// pkg/volume（volume.NormalizeMeshScope）。
	Scope string `yaml:"scope,omitempty" mapstructure:"scope"`
}

// RemoteReadConfig 是跨节点只读访问（Y 一期）的服务端配置（remote_read 段）。
//
// 只读面是 B 侧把「本节点被授权读的 owner 命名空间」经 mesh 暴露给对端节点的入口，
// 默认关闭（零回归：不配置则完全不起监听）。
type RemoteReadConfig struct {
	Enabled bool `yaml:"enabled" mapstructure:"enabled"`
	// Listen 是只读面监听地址；**强制 loopback**（配非 loopback 启动即失败，防被
	// 用作开放 mesh 中继——与既有网关安全边界同构：远程访问应经 mesh 而非直连）。
	Listen string `yaml:"listen" mapstructure:"listen"`
	// HandshakeTimeout 是隧道握手超时（透传 tunnel.WithHandshakeTimeout）。远程只读面
	// 的对端一建连即握手，无久等场景，故远小于 Tunnel 默认的 30s。
	HandshakeTimeout time.Duration `yaml:"handshake_timeout" mapstructure:"handshake_timeout"`
}

// RemoteWriteConfig 是跨节点写面（Y 二期 P3-b）的服务端配置（remote_write 段）。
//
// 与只读面**分开开关与监听**：写面是更高风险的暴露面（可改对端数据），运维必须能单独关闭它
// 而不影响只读同步，也必须能在与只读不同的地址上暴露（例如只把写面绑到另一张网卡）。
type RemoteWriteConfig struct {
	Enabled bool `yaml:"enabled" mapstructure:"enabled"`
	// Listen 是写面监听地址；**强制 loopback**（同只读面：远程访问应经 mesh 而非直连）。
	Listen string `yaml:"listen" mapstructure:"listen"`
	// HandshakeTimeout 是隧道握手超时（透传 tunnel.WithHandshakeTimeout）。
	HandshakeTimeout time.Duration `yaml:"handshake_timeout" mapstructure:"handshake_timeout"`
}

// MeshConfig 是**A 侧 mesh 客户端**配置（`kind=mesh` 的同步远端消费；Y 二期）。
//
// 与前几片的呼应：`sync_remotes[].kind=mesh` 决定「有哪些 mesh 远端」；本段决定「A 侧怎么接触
// hub 与信令」。**hub 可以是远端**（不必是本机）——这是本期明确支持的能力：
//
//   - `hub_url` 留空 ⇒ 用**本机 hub**（自连：服务发现/中继/信令都打本机 HTTP 面），凭据取本机
//     自用凭据（`Handlers.SelfCredential`），无需在此配置；
//   - `hub_url` 非空 ⇒ 视为**远端 hub**，必须配 `access_key`/`access_key_secret`/`skey_id`
//     （缺失会在 Validate 期响亮拒绝：空凭据只会得到 401，且要到任务运行期才暴露，无从排障）。
//
// `node_id` 是信令对端识别用的本节点 ID：**WebRTC 打洞（`transport: webrtc`）必需**；
// 留空 ⇒ 无信令 ⇒ `transport: auto` 退化为「纯中继」（可用但无打洞）。
type MeshConfig struct {
	// HubURL 是 hub 的 HTTP(S) base URL（如 https://hub.example.com:18083）；空 = 本机 hub。
	HubURL string `yaml:"hub_url,omitempty" mapstructure:"hub_url"`
	// NodeID 是本节点在 mesh 中的 ID（信令用；空 = 不启用信令 ⇒ 只能中继）。
	NodeID string `yaml:"node_id,omitempty" mapstructure:"node_id"`
	// AccessKey / AccessKeySecret / SkeyID 是访问（远端）hub 的 SproxySig 凭据。
	AccessKey       string `yaml:"access_key,omitempty" mapstructure:"access_key"`
	AccessKeySecret string `yaml:"access_key_secret,omitempty" mapstructure:"access_key_secret"`
	SkeyID          string `yaml:"skey_id,omitempty" mapstructure:"skey_id"`
	// InsecureTLS 允许对自签证书的远端 hub 跳过证书校验（**仅**开发/内网自签场景）。
	InsecureTLS bool `yaml:"insecure_tls,omitempty" mapstructure:"insecure_tls"`
	// STUN / TURN / TURNUser / TURNPassword 是**实例级** ICE 配置（走 webrtc.ICEOptions，
	// **不污染** CLI 侧的包级全局）：本进程内所有 mesh 载体的打洞都用这一份。
	STUN         []string `yaml:"stun,omitempty" mapstructure:"stun"`
	TURN         []string `yaml:"turn,omitempty" mapstructure:"turn"`
	TURNUser     string   `yaml:"turn_user,omitempty" mapstructure:"turn_user"`
	TURNPassword string   `yaml:"turn_password,omitempty" mapstructure:"turn_password"`
	// Node 是 B 侧 mesh node 角色（可选；启用后无需外部 sidecar）。
	Node MeshNodeConfig `yaml:"node,omitempty" mapstructure:"node"`
}

// MeshNodeID 返回 mesh node 角色使用的节点 ID（node_id 优先，回落 hub.node_id）。
func (c *Config) MeshNodeID() string {
	if c.Mesh.Node.NodeID != "" {
		return c.Mesh.Node.NodeID
	}
	if c.Mesh.NodeID != "" {
		return c.Mesh.NodeID
	}
	return c.Hub.NodeID
}

// MeshNodeHubURL 返回 mesh node 角色注册用的 hub 地址（node.hub_url → mesh.hub_url → 空 = 本机）。
func (c *Config) MeshNodeHubURL() string {
	if c.Mesh.Node.HubURL != "" {
		return c.Mesh.Node.HubURL
	}
	return c.Mesh.HubURL
}

// MeshNodeConfig 是 **B 侧 mesh node 角色**配置（`mesh.node` 段；S5）。
//
// 背景：B 侧要把本机 `remote_read`/`remote_write` 面宣告到 mesh（供对端 A 经服务发现 + 出口拨号
// 到达），此前依赖**外部 sidecar**（`sclient mesh node --service volread:… --dial-allow`）。
// 启用本段后由 sproxy 进程自身承担该角色（`mesh.RunNode`），部署形态从「sproxy + sidecar」收敛为
// 「sproxy」；不启用则与今天完全一致（零回归）。
type MeshNodeConfig struct {
	// Enabled 是否在服务端进程内运行 mesh node 角色（默认 false = 走外部 sidecar）。
	Enabled bool `yaml:"enabled" mapstructure:"enabled"`
	// HubURL 是注册用的 hub 地址（http(s)/ws(s)）；空 = 回落 `mesh.hub_url`，再空 = 本机 hub
	// （由 `cfg.Addr`+TLS 派生）。
	HubURL string `yaml:"hub_url,omitempty" mapstructure:"hub_url"`
	// NodeID 是本节点在 mesh 中的稳定 ID；空 = 回落 `mesh.node_id`，再空 = `hub.node_id`。
	NodeID string `yaml:"node_id,omitempty" mapstructure:"node_id"`
	// WebRTC 是否接受 WebRTC 直连（信令 poll + listen）；默认 false = 只提供 hub 中继
	// （保守默认：直连需要在 hub 上做信令交换）。
	WebRTC bool `yaml:"webrtc,omitempty" mapstructure:"webrtc"`
	// Insecure 对自签证书的（WSS）hub 跳过证书校验（仅开发/内网）。
	Insecure bool `yaml:"insecure,omitempty" mapstructure:"insecure"`
	// DialAllowCIDRs 是出口拨号额外放行的网段；`remote_read`/`remote_write` 的 loopback 地址
	// 已由服务宣告**自动精确放行**，无需在此重复。
	DialAllowCIDRs []string `yaml:"dial_allow_cidrs,omitempty" mapstructure:"dial_allow_cidrs"`
	// ExtraServices 是额外宣告的服务（`name:host:port`，可多次）；缺省自动宣告
	// `volread`/`volwrite`（按 `remote_read`/`remote_write` 的监听地址）。
	ExtraServices []string `yaml:"extra_services,omitempty" mapstructure:"extra_services"`
}

// VolumeConfig 是单卷配置（volumes[] 元素）：独立挂载根 + 卷容量上限 + ACL。
// Type/Extra 为 V3 通用卷模型扩展（本地卷零迁移：Type 缺省 local）。
// Name 为卷唯一标识（复用 storage.ValidSegmentName 段名规则，见 Validate）；
// Root 为该卷独立存储根（含 <tenant>/ 六桶布局）；VolCapacity 为该卷字节上限
// （0 = 不限制，仍受租户 owner_quotas 与 max_storage_bytes 兜底）；支持人类可读
// 大小（"100GiB"）或纯数字字节（ByteSize.UnmarshalText）。
type VolumeConfig struct {
	Name string `yaml:"name" mapstructure:"name"`
	// Type 是卷后端类型（V3 通用卷模型）：空串/"local" = 本地卷（缺省，零迁移）；
	// 其它取值（如 "baidupcs"）由装配层经 registry 后端注册表分派到对应构造器。
	Type string `yaml:"type" mapstructure:"type"`
	Root string `yaml:"root" mapstructure:"root"`
	// Extra 是类型特有配置（map[string]any，JSON 友好）：本地卷恒 nil；外部卷后端
	// 构造器从其中读取（如 baidupcs 的 BDUSS/root/binary_path）。
	Extra       map[string]any   `yaml:"extra" mapstructure:"extra"`
	VolCapacity ByteSize         `yaml:"vol_capacity" mapstructure:"vol_capacity"`
	ACL         *VolumeACLConfig `yaml:"acl,omitempty" mapstructure:"acl"`
	// MirrorTo 是镜像目标卷名（可选，单目标兼容）：非空时本卷 user 桶内容按
	// mirror_interval 周期复制到该目标卷（源保留，幂等覆盖一致副本）。指向自身/
	// 不存在卷/成环 → Validate 拒绝；外部卷不镜像（装配层忽略）。0 = 关闭（默认）。
	MirrorTo string `yaml:"mirror_to,omitempty" mapstructure:"mirror_to"`
	// MirrorTargets 是多副本镜像目标卷列表（roadmap 3.3 P2 多副本演进）：一个源卷
	// 周期复制到 N 个目标卷（多副本冗余）。与 MirrorTo 互斥（同时设置 → Validate
	// 拒绝）；每个目标同样要求存在/非自身/无环。空 = 关闭（零回归）。
	MirrorTargets []string `yaml:"mirror_targets,omitempty" mapstructure:"mirror_targets"`
	// Tier 是卷热冷分层（roadmap 3.3 P1）：hot|warm|cold，缺省空串 = hot（零回归）。
	// 自动降级任务（tier_policy）把 hot 卷超龄/超大的文件迁到 cold 卷；读 cold 卷
	// 文件时按需回迁到 hot。warm 为中间档（当前不参与自动降级/回迁的默认目标，
	// 保留取值空间供后续扩展）。
	Tier string `yaml:"tier,omitempty" mapstructure:"tier"`
	// DirectLink 是「允许明文外部卷 302 直链」开关（2026-10-05 用户裁定反义命名：
	// 默认 false = 私密——外部卷经服务端转发，不暴露原始存储 URL；显式 true 才允许
	// 下载时 302 跳到后端直链，流量不经服务端）。零值即安全默认，无需 *bool。
	// 仅明文外部卷（baidupcs 等）消费；secretdata 密文卷恒服务端解密，本字段忽略。
	DirectLink bool `yaml:"direct_link,omitempty" mapstructure:"direct_link"`
	// Retention 是卷级数据保留策略（roadmap 11.7-⑨，docs/archive/2026-09-24-volume-retention.md）：
	// 对绑定本卷的过期数据（版本桶、分享 token、审计日志）做周期清理。0/缺省 = 关闭（零回归）。
	// 卷级 TTL > 0 时优先于全局配置（versioning.retention 等）；审计为默认卷单点权威——
	// 非默认卷配置 audit_ttl 在装配期 Warn + 忽略（禁静默忽略）。
	Retention VolumeRetentionConfig `yaml:"retention,omitempty" mapstructure:"retention"`
}

// VolumeRetentionConfig 是卷级数据保留策略（volumes[].retention，roadmap 11.7-⑨）。
// 对齐 audit TTL / 分享 TTL / 版本 retention 的统一策略：对绑定本卷的过期数据做周期清理。
// 所有 TTL 0/缺省 = 不启用对应清理；GCInterval 0 = 关闭周期 GC（仅手动 pass）。
type VolumeRetentionConfig struct {
	// VersionTTL 是版本桶过期保留期（0 = 不启用版本龄清理；>0 覆盖全局 versioning.retention 于该卷）。
	VersionTTL time.Duration `yaml:"version_ttl" mapstructure:"version_ttl"`
	// ShareTTL 是分享过期兜底保留期（0 = 不启用；>0 按分享创建时间清理——
	// 即使 expire_at 未到，创建超过 ShareTTL 的分享也删除）。
	ShareTTL time.Duration `yaml:"share_ttl" mapstructure:"share_ttl"`
	// AuditTTL 是审计日志保留期（仅默认卷生效；0 = 不启用；>0 按龄清理内存 + 落盘窗口）。
	AuditTTL time.Duration `yaml:"audit_ttl" mapstructure:"audit_ttl"`
	// GCInterval 是卷级清理周期（0 = 关闭周期 GC；>0 且至少一个 TTL 非零才启动周期任务）。
	GCInterval time.Duration `yaml:"gc_interval" mapstructure:"gc_interval"`
}

// Enabled 报告该卷是否启用了任一 retention 维度（至少一个 TTL > 0）。
// 装配层用它决定是否把周期清理任务注册进统一调度器（#574）。
func (r VolumeRetentionConfig) Enabled() bool {
	return r.VersionTTL > 0 || r.ShareTTL > 0 || r.AuditTTL > 0
}

// validate 校验卷级 retention：负值拒绝；GCInterval>0 且全 TTL 为 0 → 拒绝（无意义的空转任务）。
func (r VolumeRetentionConfig) validate(vol string) error {
	if r.VersionTTL < 0 {
		return fmt.Errorf("卷 %q retention.version_ttl 非法 %v：不能为负（0 = 关闭）", vol, r.VersionTTL)
	}
	if r.ShareTTL < 0 {
		return fmt.Errorf("卷 %q retention.share_ttl 非法 %v：不能为负（0 = 关闭）", vol, r.ShareTTL)
	}
	if r.AuditTTL < 0 {
		return fmt.Errorf("卷 %q retention.audit_ttl 非法 %v：不能为负（0 = 关闭；审计仅默认卷生效）", vol, r.AuditTTL)
	}
	if r.GCInterval < 0 {
		return fmt.Errorf("卷 %q retention.gc_interval 非法 %v：不能为负（0 = 关闭周期 GC）", vol, r.GCInterval)
	}
	if r.GCInterval > 0 && !r.Enabled() {
		return fmt.Errorf("卷 %q retention.gc_interval > 0 但 version_ttl/share_ttl/audit_ttl 全为 0——空转任务（配置无意义），拒绝启动（fail-closed）", vol)
	}
	return nil
}

// TierPolicyConfig 是冷热分层自动降级策略（Config.TierPolicy）。
// Interval=0 = 关闭（默认零回归）；启用后周期扫描 hot 卷 user 桶，
// 把 mtime 超过 MaxAgeHot 且 size 超过 MinSizeHot 的文件迁移到 cold 卷。
type TierPolicyConfig struct {
	// Interval 是自动降级扫描间隔；0 = 关闭（默认，零回归）。
	Interval time.Duration `yaml:"interval" mapstructure:"interval"`
	// MaxAgeHot 是 hot 卷文件最大存活时间：mtime 超过此值且 size≥MinSizeHot 才降级。
	// 0 = 不限龄（仅按大小降级）。
	MaxAgeHot time.Duration `yaml:"max_age_hot" mapstructure:"max_age_hot"`
	// MinSizeHot 是 hot 卷文件最小大小阈值：size 超过此值且 age≥MaxAgeHot 才降级。
	// 0 = 不限大小（仅按龄降级）。
	MinSizeHot ByteSize `yaml:"min_size_hot" mapstructure:"min_size_hot"`
	// MaxAgeWarm 是 warm 卷文件最大存活时间（warm 档独立阈值）：mtime 超过此值且
	// size≥MinSizeWarm 才从 warm 降级到 cold。0 = 不限龄（仅按大小降级）。
	MaxAgeWarm time.Duration `yaml:"max_age_warm" mapstructure:"max_age_warm"`
	// MinSizeWarm 是 warm 卷文件最小大小阈值：size 超过此值且 age≥MaxAgeWarm 才降级。
	// 0 = 不限大小（仅按龄降级）。
	MinSizeWarm ByteSize `yaml:"min_size_warm" mapstructure:"min_size_warm"`
}

type Config struct {
	Addr string `yaml:"addr" mapstructure:"addr"`
	// ProtocolSaltKey 是协议域分离盐自定义密钥（64 hex；派生替换默认 sproxy 盐
	// 防协议指纹识别）。⚠️ 必须与握手对端（sclient/stealth 二进制）使用相同 key，
	// 否则 ECDH 会话密钥派生不一致 → 握手失败。空 = 默认 sproxy 盐（零回归）。
	ProtocolSaltKey string `yaml:"protocol_salt_key" mapstructure:"protocol_salt_key"`
	// StorageRoot 是存储根目录（新布局 <root>/<tenant>/{user,cloud,...}/）。
	// YAML 键为 storage_root（字段与 YAML 键一致，直接字段访问）。
	StorageRoot string `yaml:"storage_root" mapstructure:"storage_root"`
	// OwnerQuotas 是 per-tenant 配额上限（字节），key 为 owner 名（含 "anonymous"），
	// "*" 为默认值（未显式列出的 owner 用此值）；0 = 不限制。值支持人类可读
	// 大小（"5GiB"/"2GB"）或纯数字字节（ByteSize.UnmarshalText，见内联定义）。
	// 启动装配时按此创建各租户的配额 Scope（quotaFor 懒创建）。
	OwnerQuotas map[string]ByteSize `yaml:"owner_quotas" mapstructure:"owner_quotas"`
	// BucketLimits 是功能桶/子目录配额上限（字节），key 为相对租户根路径
	// （如 "user/videos/hd" → <tenant>/user/videos/hd 下字节上限；也支持功能桶根
	// "cloud"）。0 = 该路径不单独限制（仍受租户总 owner_quotas 与全局
	// max_storage_bytes 兜底）。值支持人类可读大小或纯数字字节（同 OwnerQuotas）。
	// 启动装配时按此创建路径子 Scope（quotaBucketFor 懒建）；
	// 仅装配期消费，SIGHUP 后不重建 → bucket_limits 修改需重启进程。
	BucketLimits map[string]ByteSize `yaml:"bucket_limits" mapstructure:"bucket_limits"`
	// Placement 卷路由策略 prefer-default|spread（缺省 prefer-default）。
	Placement string `yaml:"placement" mapstructure:"placement"`
	// Volumes 卷列表；缺省（nil/空）由 Normalize/Default 合成单默认卷
	// （name=default, root=StorageRoot），YAML 未配 volumes 时行为与单根布局一致。
	Volumes []VolumeConfig `yaml:"volumes" mapstructure:"volumes"`
	// CachePools 是**远程卷本地缓存池**（cache_pools 段，2026-11-27 缓存卷）：
	// 每个池 = 一组本地存储目录 + 统一水位/淘汰/策略；远程卷经 `extra.cache.pool`
	// 引用池并开启缓存。缺省空 = 不启用缓存（零回归）。池是静态配置——增删改需重启
	// 进程（装配期构造 cache.Pool，运行期只读）。字段语义见 pkg/server/config/cache.go。
	CachePools []CachePoolConfig `yaml:"cache_pools" mapstructure:"cache_pools"`
	// uiCachePools 记录「由 Web UI 创建」的池名（只允许经 API 删除；YAML 声明的池删除
	// 必须改配置文件）。不持久化、不进 YAML：覆盖文件本身就是归属事实源。
	uiCachePools map[string]struct{}
	// MirrorInterval 是卷镜像周期任务间隔（volumes[].mirror_to 非空时启用；0 = 关闭，
	// 零回归）。与 versioning.gc_interval 同构（ticker + stop channel + WaitGroup）。
	MirrorInterval time.Duration `yaml:"mirror_interval" mapstructure:"mirror_interval"`
	// MetaAuditInterval 是**周期元数据审计**间隔（0 = 关闭，默认；零回归）。
	//
	// 开启后调度器按该周期对每个支持 `MetaAuditor` 的卷跑一次审计，把
	// `missing_chunks`（数据分块在远端丢失）等结论登记为事项（`blob_chunk_missing`，
	// needs_human）——否则这类问题只能靠**手动** CLI 发现，直到用户读取失败。
	//
	// 代价：全卷审计要遍历所有容器 meta（外部网盘上有分钟级成本）⇒ 默认关闭，
	// 由运维显式设置（如 `meta_audit_interval: "24h"`）。
	MetaAuditInterval time.Duration `yaml:"meta_audit_interval" mapstructure:"meta_audit_interval"`

	// ---- 待处理事项的执行节奏（运维调参；全零 ⇒ 内建默认，零回归）----
	//
	// 教训（2026-12-08 真机）：一条执行器卡住（网盘 API 连续超时）会吃光整轮预算，
	// tick 间隔从 5 分钟涨到 45 分钟 ⇒ 25 条事项要跑十几小时。因此**单条超时**与**单轮预算**
	// 都必须可调，且默认值要保证「一条慢不拖累整体」。
	Issues IssuesExecutionConfig `yaml:"issues" mapstructure:"issues"`
	// TierPolicy 是冷热分层自动降级策略（roadmap 3.3 P1）。Interval=0 = 关闭
	// （默认，零回归）：不启动自动降级任务。启用后周期扫描 hot 卷 user 桶，
	// 把 mtime 超过 MaxAgeHot 且 size 超过 MinSizeHot 的文件迁移到同 owner 视图内
	// 的 cold 卷（复用 rebalance 迁移核心）。MaxAgeHot=0 = 不限龄（仅按大小降级），
	// MinSizeHot=0 = 不限大小（仅按龄降级）——至少一个非零才有效。
	TierPolicy TierPolicyConfig `yaml:"tier_policy" mapstructure:"tier_policy"`
	// MaxUploadBytes 是普通（非分块）上传请求体上限（可配置，默认 1 GiB）。
	// 旧实现把上限硬编码在 internal/size.UploadBodyLimit 并删除配置键；roadmap P0 恢复
	// 可配：<=0 时回落 internal/size.UploadBodyLimit（1 GiB 默认零回归）。
	MaxUploadBytes ByteSize `yaml:"max_upload_bytes" mapstructure:"max_upload_bytes"`
	// ResolveFFProbePath 是 /api/resolve 媒体探测所用的 ffprobe 可执行文件路径。
	// 空 = 走 PATH 查找 "ffprobe"。探测失败只会让 width/height/resolution 留空，**不影响**解析。
	ResolveFFProbePath string `yaml:"resolve_ffprobe_path" mapstructure:"resolve_ffprobe_path"`
	// DisableResolveProbe 显式关闭解析时的媒体探测（默认 false = 启用）。
	// 用「disable_」反向语义而非 enable：保证**零值（false）即默认开启**，
	// 且能区分「用户显式关闭」与「未配置」（见仓库配置默认值纪律）。
	DisableResolveProbe bool `yaml:"disable_resolve_probe" mapstructure:"disable_resolve_probe"`
	// MaxFileMetaBytes 是文件自定义元数据（FileMeta.Extra）完整 JSON 序列化后的上限。
	// 用户裁定（2026-11-10）：自定义扩展支持嵌套结构，只限制大小；默认 10 MiB。
	// <=0 时由 SetDefaults 回落默认值。
	MaxFileMetaBytes ByteSize `yaml:"max_file_meta_bytes" mapstructure:"max_file_meta_bytes"`
	// RepairResolveSource 允许自动修复时**把 meta.source_url 解析成直链**（默认 false = 只允许
	// parity 自愈）。开启前提：本卷写入路径已记录可靠来源、且解析器已注册（如 pikpak）。
	// 安全：解析由服务端进行、直链主机免白名单（来源是 meta 而非用户参数），但仍强制 https +
	// Range + 长度一致。
	RepairResolveSource bool `yaml:"repair_resolve_source" mapstructure:"repair_resolve_source"`

	// RepairAccountArea 允许修复时走 **pikpak 账号区**（把分享转存到自有网盘再取直链）。
	// **默认 false**：匿名分享直链只开放部分数据（实测 56.9%，越界 416）⇒ 大于该比例的文件
	// 必须用账号区；但账号区会**临时转存副本**（修复后自动删除），故需显式开启。
	RepairAccountArea bool `yaml:"repair_account_area" mapstructure:"repair_account_area"`

	// RepairAutoBackupDir 是「缺失分块自动修复」的备份根目录（**空 = 关闭自动修复**）。
	// 开启条件（全部满足才自动重试）：本项非空 + 卷后端实现 parity 自愈能力（erasure 卷）。
	// 修复前会把该文件的 meta blob + 分块计划 + 容器清单备份到 `<本目录>/<rel>-<时间戳>/`。
	RepairAutoBackupDir string `yaml:"repair_auto_backup_dir" mapstructure:"repair_auto_backup_dir"`

	// RepairSourceAllowHosts 是「从远端直链补缺失分块」允许的主机白名单。
	// **默认空 = 禁用远端源**（fail-closed：服务端不替用户向任意主机发起请求）；
	// 只允许 https，且远端必须支持 Range（绝不整文件下载），长度必须与 meta 一致。
	RepairSourceAllowHosts []string `yaml:"repair_source_allow_hosts" mapstructure:"repair_source_allow_hosts"`

	// MaxChunkUploadBytes 已移至 internal/size.DefaultChunkBodyLimit（64 MiB 硬限制），不可配置。
	ServerTimeouts ServerTimeouts `yaml:"server_timeouts" mapstructure:"server_timeouts"`
	// Logging 是进程级日志管线配置（`logging` 段，2026-12 新增）：级别 / 格式 / 落盘文件 /
	// 按大小轮转。**取代**旧的顶层 `log_level` / `log_format`（不兼容，旧键已删除：
	// 服务端日志不只服务进程控制台——以 `nohup ./sproxy &` 等方式启动时 stdout 随终端
	// 丢失，运维无法回看，故必须可落盘并轮转）。默认全零值 = 仅 stdout（行为与旧版等价）。
	Logging        LoggingConfig   `yaml:"logging" mapstructure:"logging"`
	MaxHeaderBytes int             `yaml:"max_header_bytes" mapstructure:"max_header_bytes"`
	TLS            TLSConfig       `yaml:"tls" mapstructure:"tls"`
	RateLimit      RateLimitConfig `yaml:"rate_limit" mapstructure:"rate_limit"`
	// Auth 是认证前 IP 门配置（auth.allow_ips + auth.trusted_proxies）。双配置空 =
	// 特性不启用（零回归）；非空时按设计文档 docs/archive/2026-09-24-ip-whitelist.md 装配。
	Auth AuthConfig `yaml:"auth" mapstructure:"auth"`
	// ExternalAuth 是外部认证（OIDC/LDAP）配置（external_auth 段，roadmap 11.7-⑥）：
	// 双子段均 disabled（缺省）→ 不启用（零回归：无外部端点、认证链默认链不变）。
	ExternalAuth AuthExternalConfig `yaml:"external_auth" mapstructure:"external_auth"`
	// Telemetry 是 OpenTelemetry 观测装配配置（telemetry.enabled）。
	// telemetry 是比 tracing 更广的 umbrella：当前仅 OTELConfig（trace），
	// 命名空间为未来扩展 metric/log 观测类型预留。默认关闭。
	Telemetry OTELConfig `yaml:"telemetry" mapstructure:"telemetry"`
	CORS      CORSConfig `yaml:"cors" mapstructure:"cors"`

	// 注册/无认证兜底配置（凭据 store 化后取代 yaml access_keys）：
	//   - Registration.Disable 为 false（缺省）= 允许注册；true = 禁止注册（仅存量用户）。
	//     anonymous 首启生成由 credentialRing.Len()==0 触发（见 RegisterRoutes），
	//     Disable 不阻止 anonymous 生成——它是新部署可访问凭据的保证。
	//   - AllowInsecureLoopback 仅用于无任何凭据（ring 空）时的本地调试：放行
	//     loopback 来源的 GET/HEAD，其余 401。生产勿开。
	//   - CredentialTTL 是新建 SK 条目有效期（renew 新 SK 用，服务端控 TTL；默认 30d）。
	Registration          RegistrationConfig `yaml:"registration" mapstructure:"registration"`
	AllowInsecureLoopback bool               `yaml:"allow_insecure_loopback" mapstructure:"allow_insecure_loopback"`
	CredentialTTL         time.Duration      `yaml:"credential_ttl" mapstructure:"credential_ttl"`
	// Credentials 是凭据域配置（credential_rotation 段，2026-09-17 新增）：
	//   - Rotation.Interval > 0 时启用凭据定期自动轮换调度器（0 = 关闭，零回归）；
	//   - Rotation.NotifyBefore 是到期前提前轮换的提前量（默认 168h = 7 天）；
	//   - Rotation.KeepOld 是轮换后保留的旧 SK 数（>1 时新 SK 生效后旧 SK 宽限期可用，
	//     超出部分由调度器裁剪）。rotation 变更需重启进程生效（与 SIGHUP 硬配置同语义）。
	Credentials CredentialsConfig `yaml:"credentials" mapstructure:"credentials"`

	// CredentialStore 是凭据静态存储加密配置（credential_store 段，4C-2）。
	// Encrypt=true 时凭据文件以加密字节落盘（BootstrapServerCredentials 装配
	// EncryptingStorer）；backend 选择 aesgcm（本地 AES-256-GCM，缺省）或 vault（Vault
	// Transit），默认明文零回归。
	CredentialStore CredentialStoreConfig `yaml:"credential_store" mapstructure:"credential_store"`

	// 分块上传配置
	ChunkSize        int64         `yaml:"chunk_size" mapstructure:"chunk_size"`
	UploadSessionTTL time.Duration `yaml:"upload_session_ttl" mapstructure:"upload_session_ttl"`

	// 文件版本管理（默认关闭）
	Versioning VersionConfig `yaml:"versioning" mapstructure:"versioning"`

	// WebDAV 是本地卷 WebDAV 服务端配置（roadmap P1 服务端 WebDAV 残余）：
	// Enabled 缺省 false（零回归，/dav/ 404）；true 时经 authMiddleware 认证。
	WebDAV WebDAVConfig `yaml:"webdav" mapstructure:"webdav"`

	// Trash 是回收站配置（roadmap P2 回收站；TTL/GC 默认值由 SetDefaults 填）。
	Trash TrashConfig `yaml:"trash" mapstructure:"trash"`

	// Scheduler 是统一任务调度器配置（roadmap 11.10-H2；maintenance_window 默认关 =
	// 恒执行，零回归）。非法 HH:MM 由 Validate 拒绝（fail-closed）。
	Scheduler SchedulerConfig `yaml:"scheduler" mapstructure:"scheduler"`

	// Dedup 是内容寻址去重配置（dedup 段，默认关闭零回归）：上传按 checksum 查重，
	// 同 owner 同卷同内容 → 硬链接零拷贝 + 引用计数台账（meta/dedup.json）。
	Dedup DedupConfig `yaml:"dedup" mapstructure:"dedup"`

	// Audit 是有界内存环形审计缓冲配置（audit.buffer_size，默认 2048）。
	Audit AuditConfig `yaml:"audit" mapstructure:"audit"`

	// Archive 是归档配置（roadmap P2 加密归档插件化）。
	Archive ArchiveConfig `yaml:"archive" mapstructure:"archive"`

	// Notify 是通知中心配置（roadmap P0 通知中心；默认关零回归）。
	// notify.enabled=true 且至少一条 rules 时装配 NotifyCenter：事件（审计
	// 统一入口 RecordAudit）按规则路由到渠道（wecom/serverchan），去抖 +
	// 指数退避重试 + 有界历史（/api/notify/history）。
	Notify NotifyConfig `yaml:"notify" mapstructure:"notify"`
	// Cluster 是集群节点配置（roadmap 11.11 方案 A-⑤；空 = 单节点零回归）。
	Cluster ClusterConfig `yaml:"cluster" mapstructure:"cluster"`
	// StateStore 是状态存储后端配置（statestore.md §5.3；type 空 = local 单节点零回归）。
	// type: local | mongo | raft（raft 未实现，装配报错）。集群模式（cluster.enabled 或
	// type != local）下凭据等状态切 StateStore（主写副本读，见 cluster-state-migration.md）。
	StateStore StateStoreConfig `yaml:"state_store" mapstructure:"state_store"`

	// Alerts 是阈值告警引擎配置（roadmap P1 阈值告警；默认关零回归）。
	// alerts.enabled=true 且至少一条 rules 时装配 AlertEngine：磁盘水位轮询 /
	// 卷 degraded / 同步失败 / 登录锁定 / checksum 巡检不一致 → 状态机去抖 + 恢复通知
	// （复用 NotifyCenter 渠道）。
	Alerts AlertConfig `yaml:"alerts" mapstructure:"alerts"`
	// SLO 是错误预算配置（滚动窗口内的目标成功率；预算耗尽 ⇒ 停止发布的判据）。
	// 空 objectives ⇒ 不装配（请求热路径零成本）。与 alerts 互补：alerts 看「现在好不好」，
	// SLO 看「还剩多少失败额度」。任一 objective 非法会在启动期 fail-closed 拒绝。
	SLO SLOConfig `yaml:"slo" mapstructure:"slo"`
	// VerifyInterval 是全仓 checksum 巡检周期任务间隔（roadmap 11.3-⑩）：>0 时经统一
	// 调度器周期执行（单飞防重入）；0 = 关闭周期任务（默认，零回归——手动 POST /api/verify
	// 端点恒可用）。
	VerifyInterval time.Duration `yaml:"verify_interval" mapstructure:"verify_interval"`
	// IndexSaveInterval 是搜索索引快照周期保存间隔（roadmap 2.3 P0 持久化增强；
	// 默认 5m，重启载入免全量 WalkDir）。0 = 关闭（快照不落盘，零回归）。
	IndexSaveInterval time.Duration `yaml:"index_save_interval" mapstructure:"index_save_interval"`

	// IdlePadding 是连接空闲填充开关（roadmap §5.3 P1 被动伪装层：
	// tunnel.idle_padding，默认 false 零回归）。开启后 mux 空闲连接周期发送
	// 填充帧（与 30s 心跳 Ping 独立共存），DPI 难判断连接空闲。生效状态启动日志可观测。
	IdlePadding bool `yaml:"idle_padding" mapstructure:"idle_padding"`

	// TunnelEgressAllowCIDRs 是**隧道外部转发**（POST /tunnel 的绝对 URL 分支）允许
	// 访问的额外 CIDR/IP 白名单。默认空 = 仅公网单播目标（回环/私网/链路本地/
	// CGNAT/TEST-NET/保留段一律拒绝），防止任何持有有效凭据的调用方把 sproxy 当作
	// 内网 SSRF 跳板。需要「转发到本机/内网调试服务」时显式加入对应网段
	// （如 127.0.0.1/32、192.168.0.0/16）。非法条目启动期 fail-closed。
	TunnelEgressAllowCIDRs []string `yaml:"tunnel_egress_allow_cidrs" mapstructure:"tunnel_egress_allow_cidrs"`

	// DebugPprofEnabled 是受认证保护的 /debug/pprof 端点开关（roadmap 6.3 P2
	// 内存观测；默认 false 零回归）。显式开启才暴露 pprof 索引/profile（heap/
	// goroutine/allocs/block/mutex + cmdline/symbol/trace），且必须经
	// authMiddleware（SproxySig/APIKey）认证——未认证 401（安全开关可观测铁律）。
	DebugPprofEnabled bool `yaml:"debug_pprof_enabled" mapstructure:"debug_pprof_enabled"`

	// MetricsToken 是 /metrics 端点的可选访问令牌（roadmap 6.x P1）。
	// 空 = /metrics 匿名可读（默认零回归）；非空 = GET /metrics 必须带
	// `?token=<t>` 或 `Authorization: Bearer <t>`（常量时间比较），否则 401。
	// 仅门 /metrics（其它端点不受影响）；token 不随 SIGHUP 重载（重启生效）。
	MetricsToken string `yaml:"metrics_token" mapstructure:"metrics_token"`

	// 计量报告配置（roadmap 11.10-⑩；默认关零回归）：
	//   - Enabled=false（缺省）不装配 usageStore/不落盘/不计数；
	//   - Interval 是周期落盘间隔（>0 启用统一调度器周期 Flush；0 = 关闭周期落盘，
	//     仅优雅停服时 Flush 一次）。启动装配读一次，SIGHUP 后不重建。
	Usage UsageConfig `yaml:"usage" mapstructure:"usage"`

	// MetricsPort 是独立指标端口（roadmap 6.x P1 残余）：>0 = 额外监听该端口
	// 仅暴露 /metrics（MetricsHandler + metricsAuth 令牌门；不挂业务路由）。
	// 0 = 关闭（默认零回归，/metrics 仍走主端口）。
	MetricsPort int `yaml:"metrics_port" mapstructure:"metrics_port"`

	// ApdexThreshold 是 Apdex 满意阈值 T（roadmap 11.10-H3 SLO）：0 = 默认 500ms。
	ApdexThreshold time.Duration `yaml:"apdex_threshold" mapstructure:"apdex_threshold"`

	// API 密钥配置
	APIKeys APIKeyConfig `yaml:"api_keys" mapstructure:"api_keys"`

	// Hub 中继系统（默认关闭）
	Hub HubConfig `yaml:"hub" mapstructure:"hub"`

	// RemoteRead 是跨节点只读访问（Y 一期）的服务端配置（默认关闭）。
	RemoteRead RemoteReadConfig `yaml:"remote_read" mapstructure:"remote_read"`

	// RemoteWrite 是跨节点写访问（Y 二期 P3-b）的服务端配置（默认关闭；与只读面独立开关/监听）。
	RemoteWrite RemoteWriteConfig `yaml:"remote_write" mapstructure:"remote_write"`

	// Mesh 是 A 侧 mesh 客户端配置（`kind=mesh` 的同步远端消费；hub 可为远端）。
	Mesh MeshConfig `yaml:"mesh" mapstructure:"mesh"`

	// Web UI 行为配置
	Web WebConfig `yaml:"web" mapstructure:"web"`

	// 文件同步任务配置（SyncManager）
	Sync        SyncConfig         `yaml:"sync" mapstructure:"sync"`
	SyncRemotes []SyncRemoteConfig `yaml:"sync_remotes" mapstructure:"sync_remotes"`

	// 存储空间控制
	MaxStorageBytes int64 `yaml:"max_storage_bytes" mapstructure:"max_storage_bytes"` // 存储上限（字节），0 = 不限制
	// OperationalReserveBytes 是**运维余量**（非配额物理字节保留）：全局池可用上限 =
	// max_storage_bytes − 本值 ⇒ 「**绝不磁盘打满**」由它保证（用户裁定 2026-10-14）。
	// 0 = 不保留（默认，向后兼容）。经 Pool.SetOperationalReserve 接线，usableLocked 会扣除。
	OperationalReserveBytes int64 `yaml:"operational_reserve_bytes" mapstructure:"operational_reserve_bytes"`

	// 云端下载配置
	CloudSyncThreshold int64         `yaml:"cloud_sync_threshold" mapstructure:"cloud_sync_threshold"`
	CloudDownloader    string        `yaml:"cloud_downloader" mapstructure:"cloud_downloader"`
	CloudTaskTTL       time.Duration `yaml:"cloud_task_ttl" mapstructure:"cloud_task_ttl"`
	CloudFailedTaskTTL time.Duration `yaml:"cloud_failed_task_ttl" mapstructure:"cloud_failed_task_ttl"`
	// CloudTaskRecordTTL 是**任务记录**保留期（0 = 永不删除，默认）：产物按上两项过期清理后，
	// 记录仍可列表/查询（大小/校验和/来源/结果）。
	CloudTaskRecordTTL time.Duration `yaml:"cloud_task_record_ttl" mapstructure:"cloud_task_record_ttl"`
	// CloudDiscardPartialOnTransientFailure 关闭「瞬态失败保留断点」（默认 false = 保留）：
	// 源不可达/限流/认证失败时保留已下字节，使「退回下载阶段续传」真正有效；显式 true 恢复
	// "失败即删"（空间优先）。语义反转（bool 默认 false 规则）。
	CloudDiscardPartialOnTransientFailure bool `yaml:"cloud_discard_partial_on_transient_failure" mapstructure:"cloud_discard_partial_on_transient_failure"`
	CloudMaxConcurrent                    int  `yaml:"cloud_max_concurrent" mapstructure:"cloud_max_concurrent"`
	// CloudTransferConcurrency 转存并发上限（NM5 独立限流；0/缺省 = 与 cloud_max_concurrent 相同）。
	CloudTransferConcurrency  int           `yaml:"cloud_transfer_concurrency" mapstructure:"cloud_transfer_concurrency"`
	CloudMaxBatchURLs         int           `yaml:"cloud_max_batch_urls" mapstructure:"cloud_max_batch_urls"`
	CloudDownloadAllowPrivate bool          `yaml:"cloud_download_allow_private" mapstructure:"cloud_download_allow_private"`
	CloudDownloadTimeout      time.Duration `yaml:"cloud_download_timeout" mapstructure:"cloud_download_timeout"`
	CloudDownloadIdleTimeout  time.Duration `yaml:"cloud_download_idle_timeout" mapstructure:"cloud_download_idle_timeout"`
	CloudMaxRetries           int           `yaml:"cloud_max_retries" mapstructure:"cloud_max_retries"`
	CloudRetryDelay           time.Duration `yaml:"cloud_retry_delay" mapstructure:"cloud_retry_delay"`
	// CloudCheckMemBytes 完整性校验内存配额（ByteSize 语义；**<=0（含 0/负值/缺省）一律
	// 按默认 512 MiB**——用户裁定 2026-10-07：0 处理成默认大小，保证服务默认行为安全
	// 可用，配额治理默认生效防并发校验 OOM）。
	// 校验器按 Check 前估算内存占用排队（并发校验总估算 ≤ 配額）；单文件估算超配额
	// → 跳过校验标记 unverified（无校验能力 ≠ 损坏，不误判 damaged）。
	CloudCheckMemBytes sizex.ByteSize `yaml:"cloud_check_mem_bytes" mapstructure:"cloud_check_mem_bytes"`
	// CloudDownloadExitNode 是云端下载经 mesh 出口的节点 ID（空 = 服务端本地直连下载）。
	// 非空时下载器 Transport.DialContext 指向「本地直连优先 → 失败回退经该出口节点
	// （hub 中继 RelayStream）」的拨号函数——服务端本地被墙（无法直连外网 URL）时
	// 经 mesh 出口节点出站下载。需同时配置 mesh.hub_url / access_key（凭据 Ring 或显式）。
	CloudDownloadExitNode string `yaml:"cloud_download_exit_node" mapstructure:"cloud_download_exit_node"`
	// CloudArchiveMaxBytes 单次云归档允许的最大字节数（原始文件大小总和），0 = 不限制（仍受 max_storage_bytes 与 TryReserve 兜底）。
	CloudArchiveMaxBytes int64 `yaml:"cloud_archive_max_bytes" mapstructure:"cloud_archive_max_bytes"`

	// TrustedVolume 是可信卷配置（trusted_volume 段，2026-10-07 新增）：
	//   - SkipVerify 缺省 false = 外部卷上传/转存默认包 TrustedVolumeFS 装饰器（写后
	//     生成隐藏 .meta 文件、按 FileMeta 总哈希+分块哈希逐分片校验）——**默认即可信
	//     行为（安全可靠）**；true = 跳过下载数据校验（显式放宽，仅极端性能场景）。
	//     meta 生成恒在（只关校验，不关 meta——桶隔离/凭据保护不随本字段变化）。
	TrustedVolume TrustedVolumeConfig `yaml:"trusted_volume" mapstructure:"trusted_volume"`
	// VolumeState 是**卷状态缓存**配置（卷状态维护设计 docs/archive/2026-10-28-volume-state-maintenance.md）：
	// list 目录视图与 checksum 派生值的统一缓存层（外部卷优先）。默认关闭 = 旧行为零回归。
	VolumeState VolumeStateConfig `yaml:"volume_state" mapstructure:"volume_state"`

	// Pikpak 是 PikPak 网盘中转后端配置（分享转存 + 官方 CLI 完整下载）。
	Pikpak PikpakConfig `yaml:"pikpak" mapstructure:"pikpak"`
}

// TrustedVolumeConfig 是可信卷配置（SkipVerify 语义为「显式跳过下载校验」——默认
// false = 校验开启，可信行为默认安全可靠；true = 显式放宽）。
type TrustedVolumeConfig struct {
	// SkipVerify 缺省 false = 下载数据校验开启（默认可信行为：读侧按 FileMeta 逐分块
	// 校验，静默损坏 fail-closed）；true = 跳过下载数据校验（显式放宽——仅极端性能/无
	// 校验需求场景）。**meta 生成恒在**：本字段只关校验不关 meta 生成/桶隔离。
	SkipVerify bool `yaml:"skip_verify" mapstructure:"skip_verify"`
	// ChunkSize 分块校验大小（缺省 0 = 按文件大小自适应 ChunkSizeForSize；显式设置固定
	// 分块粒度，sizex.ByteSize 字节配置——C-MAJOR-4：Options.ChunkSize 接线到配置）。
	ChunkSize ByteSize `yaml:"chunk_size" mapstructure:"chunk_size"`
	// StagingQuotaBytes 是**本地 staging 配额上限**（用户裁定 2026-10-10：独立 staging
	// Scope——所有外部卷 WriteFile 先预留本地暂存字节、写后释放；0/缺省 = 不限制但
	// 记账。防本地磁盘被上传暂存打满：per-owner 独立 Scope，不与网盘 owner_quotas 混用）。
	StagingQuotaBytes ByteSize `yaml:"staging_quota_bytes" mapstructure:"staging_quota_bytes"`
}

// PikpakConfig 是 PikPak 网盘中转后端配置。
// 链路：分享 URL → 转存个人网盘 → 官方 CLI 下载（绕过分享链接 40-50% 限制）。
type PikpakConfig struct {
	// BinaryPath 是 pikpak 可执行路径；空 = PATH 查找。
	BinaryPath string `yaml:"binary_path" mapstructure:"binary_path"`
	// GatewayProxy 是「URL 拼接式」前置转发器（gateway 模式），用于加速 keepshare/pikpak 出网。
	// 形如 "http://sr.suixi.space:18081/"：目标 https://host/path → <forwarder>/host/path。
	// **默认空 = 直连**（2026-11-25 实测：本机直连 ~4.2s/请求，经转发器 ~0.5s；但转发器可能不可用）。
	GatewayProxy string `yaml:"gateway_proxy" mapstructure:"gateway_proxy"`

	// InstallDir 是自动安装目录；空 = 默认（~/.local/bin 或 %LOCALAPPDATA%\pikpak-cli）。
	InstallDir string `yaml:"install_dir" mapstructure:"install_dir"`
	// AutoInstall 是否允许自动下载官方 CLI（默认 false：先手动 install/login）。
	AutoInstall bool `yaml:"auto_install" mapstructure:"auto_install"`
	// DownloadDir 是下载落盘目录；空 = 系统临时目录。
	DownloadDir string `yaml:"download_dir" mapstructure:"download_dir"`
	// Timeout 是单文件下载总超时（默认 3h；免费账号限速 ~1.15MB/s）。
	Timeout time.Duration `yaml:"timeout" mapstructure:"timeout"`
	// AutoDelete 下载完成后是否删除网盘转存文件（节省网盘空间）。
	AutoDelete bool `yaml:"auto_delete" mapstructure:"auto_delete"`
	// SecretsDir 是多账号会话凭据的**加密卷**本地根（secretdata/shardseal 加密落盘；
	// 空 = <storage_root>/pikpak-secrets；主密钥放默认 secrets 卷，见 pikpakEncryptedSecretStore）。
	SecretsDir string `yaml:"secrets_dir" mapstructure:"secrets_dir"`
	// AccountConfigs 是多账号池的账号配置（name → 每日配额）。账号会话凭据由
	// `sproxy pikpak account add` 写入 secrets 卷；此处仅登记配额（>0 覆盖默认）。
	AccountConfigs []PikpakAccountConfig `yaml:"accounts" mapstructure:"accounts"`
	// InsecureTLS 是否跳过自签证书校验（本地联调/测试用；生产必须 false，禁暴露）。
	// 默认 false（安全默认）：只对 pikpak 解析器的出站 TLS 生效，不影响服务监听。
	InsecureTLS bool `yaml:"insecure_tls" mapstructure:"insecure_tls"`
	// Hybrid 是混合下载器配置（分享直链前段 + 账号流量后段，分片并行）。
	Hybrid PikpakHybridConfig `yaml:"hybrid" mapstructure:"hybrid"`
}

// PikpakHybridConfig 是混合下载器配置（分享直链前段 + 账号流量后段）。
type PikpakHybridConfig struct {
	// Disable 是否禁用 hybrid（默认 false = 功能**默认打开**；true 才显式禁用）。
	// 语义与仓库其它模块的 Enabled 相反：hybrid 是增强能力，默认启用不破坏旧 pikpak。
	Disable bool `yaml:"disable" mapstructure:"disable"`
	// ChunkSize 是分片大小（字节）；**0 = 自适应**（按总大小取满足「chunk 数 ≤ 20 行」的
	// 最小 2^k MiB，2–64MiB）。续传粒度由 1MiB 子块位图承担，与 pikget 同一规则。
	ChunkSize int64 `yaml:"chunk_size" mapstructure:"chunk_size"`
	// ShareRatio 是匿名分享区比例上限：0（默认）= **auto**（以 416 边界探测结果为准，
	// 探测失败回落 50%）；>0 = 显式上限（与探测取小，clamp 到 (0,1]）。
	// 用户裁定 2026-10-28：匿名区上限由探测决定，不再固定 50% 截断。
	ShareRatio float64 `yaml:"share_ratio" mapstructure:"share_ratio"`
	// DisableProgressJournal 关闭**下载进度 WAL**（默认 false = 启用）。
	// 启用时分片完成即写 audit WAL（节点本地 `<storage_root>/meta/state/pikpak-journal`），
	// 进程重启后可恢复已完成分片（manifest 丢失/被改名也能续传）；成功后写提交记录。
	DisableProgressJournal bool `yaml:"disable_progress_journal" mapstructure:"disable_progress_journal"`
	// DisableResetOnGCIDMismatch 关闭「GCID 失配 ⇒ 清续传状态从零重下一次」（默认 false = 启用）。
	// 语义反转（bool 默认 false 规则）：默认开启自愈，显式 true 才关闭。
	DisableResetOnGCIDMismatch bool `yaml:"disable_reset_on_gcid_mismatch" mapstructure:"disable_reset_on_gcid_mismatch"`
	// Concurrency 是并行 chunk 数（默认 4）。
	Concurrency int `yaml:"concurrency" mapstructure:"concurrency"`
	// AutoDelete 下载完成后永久删转存（默认 true，释放 6GB 空间）。
	AutoDelete bool `yaml:"auto_delete" mapstructure:"auto_delete"`
}

// PikpakAccountConfig 是 PikPak 多账号池里的单个账号配置（配额）。
type PikpakAccountConfig struct {
	// Name 是账号名（须与 secrets 卷里 pikpak-<name>.json 对应）。
	Name string `yaml:"name" mapstructure:"name"`
	// DailyQuota 是每日下载配额（字节），>0 时覆盖默认（20GiB）。
	DailyQuota int64 `yaml:"daily_quota" mapstructure:"daily_quota"`
}

// OwnerQuotaFor 返回指定 owner 的配额上限（字节）：显式 owner 配置 > "*" 默认值 > 0。
// 未配置任何 owner_quotas 时返回 0（不限制）。
func (c *Config) OwnerQuotaFor(owner string) int64 {
	if c.OwnerQuotas == nil {
		return 0
	}
	if v, ok := c.OwnerQuotas[owner]; ok {
		return int64(v)
	}
	return int64(c.OwnerQuotas["*"])
}

// TransferConcurrencyEffective 返回转存并发的**实际生效值**：配置 0/缺省 → 与
// cloud_max_concurrent 相同（与 manager applyCloudConfigDefaults 归一一致）。供
// GET /api/config 可观测暴露实际值（B1——默认配置下原始零值 0 会误导运维）。
func TransferConcurrencyEffective(c *Config) int {
	if c.CloudTransferConcurrency < 1 {
		mx := c.CloudMaxConcurrent
		if mx < 1 {
			mx = 3
		}
		return mx
	}
	return c.CloudTransferConcurrency
}

// VolumeStateConfig 是卷状态缓存的配置（`volume_state` 段）。
//
// 设计：docs/archive/2026-10-28-volume-state-maintenance.md。
// **默认值纪律**（AGENTS.md 7c）：bool 默认 false；需要「默认开启」的能力把语义反转为
// `disable_*`（本段即如此——**缓存默认开启**，`disable: true` 才关闭）。字节/时长取
// 「安全且有界」的默认（上限 256 MiB、TTL 5 分钟）。
type VolumeStateConfig struct {
	// Disable 显式**关闭**卷状态缓存（默认 false = 启用）。
	//
	// 语义契约（用户裁定 2026-10-28/2026-10-29）：缓存是**正常路径**；本进程写由 Root/FS
	// 事件写穿（下一次读立即可见）。**进程外**改动（运维直写盘、同根多实例、备份恢复）
	// 不自动收敛——需要可见时显式 `POST /api/volumes/refresh?volume=<卷>`。
	Disable bool `yaml:"disable" mapstructure:"disable"`
	// TTL 是缓存有效期（**0 = 永不过期（默认）**；>0 = 时间兜底；负值 = 每次回源，调试/强一致场景）。
	TTL time.Duration `yaml:"ttl" mapstructure:"ttl"`
	// DisableRemoteSearch 关闭「对远端卷做递归搜索」（默认 false = **开启**）。
	//
	// 语义反转（AGENTS 7c）：远端卷搜索是**功能完整性**的一部分——用户搜索文件名时，
	// 位于远端卷的同名文件必须能命中，否则会误判"文件不存在"。因此默认开启，
	// 用 `disable_` 表达"关闭某能力"，零值即默认行为。
	//
	// 成本已由实现方控制（`pkg/files/search_external.go`）：目录列举走
	// `volumestate.CacheFS`（TTL=0 永不过期 + 写穿）⇒ 首次遍历付远端成本、之后命中内存；
	// 另有深度 16 / 条目预算 50000 / 超时 10s 三重上限与单目录失败隔离。
	// 仅在"远端桶极大且明确不需要跨卷搜索"的场景才需要显式关闭。
	DisableRemoteSearch bool `yaml:"disable_remote_search" mapstructure:"disable_remote_search"`
	// MaxBytes 是落盘 staging 上限（**0 = 仅内存、不落盘**）。默认 256 MiB（有界安全值）。
	MaxBytes ByteSize `yaml:"max_bytes" mapstructure:"max_bytes"`
	// PersistPrivate 允许**保密卷**（加密/私密外部卷）的元数据快照落节点本地磁盘。
	// 默认 false：只落内存，避免卷内文件名/校验和以明文落在节点磁盘。
	PersistPrivate bool `yaml:"persist_private" mapstructure:"persist_private"`
}

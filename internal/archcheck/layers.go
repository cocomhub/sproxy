// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package archcheck 是分层与包可见性的可执行门禁：把「文件服务抽取」设计
// 中约定的层级关系变成断言，而不是文档里的一句话。
//
// 新增包必须登记进 Levels，否则校验失败——这是刻意的：门禁的价值就在于
// 强迫作者显式声明新包在依赖图中的位置。
package archcheck

// Managed 是本工作新增（抽取）的包。R3 只作用于它们——若把仓库存量包也纳入
// 「必须登记依赖」的范围，登记一个包就会拖出它整条子图（pkg/tunnel →
// xfer / mux / hub / …），门禁根本落不了地。
var Managed = map[string]bool{
	// 本工作新增（通用 HTTP 编排基座，2026-11-08）：pkg/httpc（HTTP 交互基座）+
	// pkg/pipe（纯编排原语）。httpc 只依赖 netutil(L0)+pipe(L0) ⇒ L1。
	"github.com/cocomhub/sproxy/pkg/httpc":     true,
	"github.com/cocomhub/sproxy/pkg/authn":     true,
	"github.com/cocomhub/sproxy/pkg/pipe":      true,
	"github.com/cocomhub/sproxy/pkg/audit":     true, // 本工作新增（audit 域）：通用审计日志包
	"github.com/cocomhub/sproxy/pkg/pathguard": true,
	"github.com/cocomhub/sproxy/pkg/checksum":  true,
	// 分块 AES-GCM 流加密帧格式的唯一实现（pkg/files 归档 cipher、pkg/sync 加密卷、
	// cmd/sclient E2EE 共用；零 pkg/* 内部依赖 ⇒ G0）。
	"github.com/cocomhub/sproxy/pkg/cipherstream":     true,
	"github.com/cocomhub/sproxy/pkg/storage/capacity": true, // NOSONAR: S1192 — 层规则以 import path 为键，多表天然重复
	"github.com/cocomhub/sproxy/pkg/volume/registry":  true, // NOSONAR: S1192 — 层规则以 import path 为键，多表天然重复
	"github.com/cocomhub/sproxy/pkg/volume/trusted":   true, // U2：registry 内置默认卷视图装饰器导入（无环：trusted 不依赖 registry）
	"github.com/cocomhub/sproxy/pkg/files":            true,
	// 可信卷 FileMeta 模型/计算/校验子包（master 新增）：被 pkg/files、pkg/cloud、
	// pkg/sync 消费；零 pkg/* 内部依赖除 storage/volume（G0）⇒ G0。
	// 同时承载 FileMeta.Extra 的字段 schema/校验（extra.go：白名单+类型+长度）。
	"github.com/cocomhub/sproxy/pkg/files/meta": true,
	// **线上契约（wire DTO）唯一归属地**：HTTP 请求/响应体里服务端产出、SDK 解析、JS 消费
	// 三方共用的结构。零依赖 ⇒ G0。集中成一个包是刻意的（可见域收敛：不再铺开
	// `pkg/xxxapi` 子包）；SDK 必须能 import，故不能放 `pkg/server/api`（R6）。
	"github.com/cocomhub/sproxy/pkg/api":       true,
	"github.com/cocomhub/sproxy/pkg/matchrule": true,
	// 远程卷本地缓存池（2026-11-27 缓存卷）：条目身份/物理名/路径安全校验起步于本包。
	// 只依赖 G0 能力包（pkg/storage/units/sizex/sync/waitq）⇒ G0。
	"github.com/cocomhub/sproxy/pkg/volume/cache":     true,
	"github.com/cocomhub/sproxy/pkg/volume/metastore": true,
	// secretdata 分块规则引擎（2026-11-26）：Rule/Policy 用户面形状 + Compiled 预编译快照。
	// 只依赖 shardseal(L0) + units/sizex(L0) + matchrule(L0) ⇒ L1。
	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal/policy": true,
	"github.com/cocomhub/sproxy/pkg/syncmgr":                  true,
	"github.com/cocomhub/sproxy/pkg/downloader":               true,
	"github.com/cocomhub/sproxy/pkg/cloud":                    true,
	"github.com/cocomhub/sproxy/pkg/compressx":                true, // 转存内核的预处理依赖（历史未登记，随 pkg/transfer 一并纳入）
	"github.com/cocomhub/sproxy/pkg/transfer":                 true, // 统一转存内核（pkg/cloud 转存路径复用其读回校验）
	"github.com/cocomhub/sproxy/pkg/remote":                   true,
	// 本工作新增（server 治理 S1）：服务端配置 schema/校验/默认值/加载。
	// **server 作用域**（只在 sproxy 服务端进程有意义），故路径在 pkg/server/ 子树下，
	// 由 R4（pkg/** 非子树不得导入）与 R5（子包不得导入装配根）共同约束。
	"github.com/cocomhub/sproxy/pkg/server/config": true,
	// P1-c S1：云下载/云归档编排核心的 Deps 与 7 个窄接口（无编排逻辑、不依赖装配根）。
	// 依赖 pkg/cloud(L1)/quota(0)/storage(0)/sync(0)/volume(0) ⇒ G2，与 pkg/server 同层。
	"github.com/cocomhub/sproxy/pkg/server/cloudtasks":     true,
	"github.com/cocomhub/sproxy/pkg/jobreg":                true,
	"github.com/cocomhub/sproxy/pkg/server/issues":         true,
	"github.com/cocomhub/sproxy/pkg/server/ops":            true,
	"github.com/cocomhub/sproxy/pkg/server/clustercoord":   true,
	"github.com/cocomhub/sproxy/pkg/server/meshview":       true,
	"github.com/cocomhub/sproxy/pkg/server/trash":          true,
	"github.com/cocomhub/sproxy/pkg/server/fileops":        true,
	"github.com/cocomhub/sproxy/pkg/server/dedupview":      true,
	"github.com/cocomhub/sproxy/pkg/server/auditview":      true,
	"github.com/cocomhub/sproxy/pkg/server/metaaudit":      true,
	"github.com/cocomhub/sproxy/pkg/server/volumecache":    true,
	"github.com/cocomhub/sproxy/pkg/server/signaling":      true,
	"github.com/cocomhub/sproxy/pkg/server/uiprefs":        true,
	"github.com/cocomhub/sproxy/pkg/server/volumeinspect":  true,
	"github.com/cocomhub/sproxy/pkg/server/secretsview":    true,
	"github.com/cocomhub/sproxy/pkg/server/totp":           true,
	"github.com/cocomhub/sproxy/pkg/server/filesphys":      true,
	"github.com/cocomhub/sproxy/pkg/server/searchview":     true,
	"github.com/cocomhub/sproxy/pkg/server/eventbus":       true,
	"github.com/cocomhub/sproxy/pkg/server/credentials":    true,
	"github.com/cocomhub/sproxy/pkg/server/backupview":     true,
	"github.com/cocomhub/sproxy/pkg/backup":                true,
	"github.com/cocomhub/sproxy/pkg/server/hubview":        true,
	"github.com/cocomhub/sproxy/pkg/server/tiermanager":    true,
	"github.com/cocomhub/sproxy/pkg/server/syncview":       true,
	"github.com/cocomhub/sproxy/pkg/server/sourceview":     true,
	"github.com/cocomhub/sproxy/pkg/server/volumesettings": true,
	"github.com/cocomhub/sproxy/pkg/server/versioning":     true,
	"github.com/cocomhub/sproxy/pkg/server/volumeexport":   true,
	"github.com/cocomhub/sproxy/pkg/server/filesmeta":      true,
	"github.com/cocomhub/sproxy/pkg/server/externalops":    true,
	"github.com/cocomhub/sproxy/pkg/server/authstate":      true,
	"github.com/cocomhub/sproxy/pkg/server/relaystream":    true,
	"github.com/cocomhub/sproxy/pkg/server/backends":       true,
	"github.com/cocomhub/sproxy/pkg/server/externalsource": true,
	"github.com/cocomhub/sproxy/pkg/server/uservolume":     true,
	"github.com/cocomhub/sproxy/pkg/sync/httptransport":    true,
	"github.com/cocomhub/sproxy/pkg/sync/internal/fsutil":  true,
	// S14：跨 hub 中继转发（向联邦对端逐条拨号 + 防环）。装配面（HTTP 解析/故障转移）
	// 留在 pkg/server，本包只依赖 hub/sproxysig ⇒ 零反向依赖。
	"github.com/cocomhub/sproxy/pkg/server/federation": true,
	// S15 前置：跨进程文件锁原语（Lock/Unlock，非选主语义）。只依赖标准库（os/syscall）⇒ 零 pkg/*
	// 内部依赖；消费方是装配根的文件协调后端（限流计数 / 带宽字节预算）。
	"github.com/cocomhub/sproxy/pkg/server/filelock": true,
	// T4：路由表数据化 + 双 mux 注册内核（仅依赖标准库）⇒ L0；子包声明路径、装配层提供分类包装器。
	"github.com/cocomhub/sproxy/pkg/server/asyncjob":    true,
	"github.com/cocomhub/sproxy/pkg/server/chunkrepair": true,
	"github.com/cocomhub/sproxy/pkg/server/router":      true,
	// S15：限流能力（滑动窗口 + per-IP 令牌桶 + 端点维度 + 并发信号量 + 协调后端）。
	// 只依赖 config/metrics（同为 server 作用域）、netutil 与 internal/coordkey/slogutil ⇒
	// 零反向依赖；装配根持有 *RateLimiter 并注入 metrics/clientIPFn/coordinator。
	"github.com/cocomhub/sproxy/pkg/server/ratelimit": true,
	// T1：跨节点读写面（只读面 + 写面 + 各自 loopback listener）。依赖 files/config/tunnel
	// 与 clustercred（均为下层/同层能力），装配态经 Narrow Deps（≤8）注入 ⇒ 零反向依赖。
	"github.com/cocomhub/sproxy/pkg/server/remotefs": true,
	// T3-b：封装卷（nested enclosure）的用户面 target 语法翻译 + 运行期装配（校验/封印/
	// 配额/后端构造）。依赖 volume/enclosure、volume/registry、storage、sync、quota（下层/同层）
	// ⇒ 零反向依赖；装配态（卷集）经显式参数传入，不持有 *Handlers。
	"github.com/cocomhub/sproxy/pkg/server/enclosure": true,
	// 离线备份计划/归档/校验核心（server 作用域）：依赖 config(L2)/volume/storage ⇒ G2。
	"github.com/cocomhub/sproxy/pkg/server/databackup": true,
	// T3-a：凭据的存储后端与主密钥解析（StateStore 快照 store / 加密包装 / master key 与
	// Vault token 来源解析 / Ring 凭据选取）。依赖 accesskey(G0)/state(G0)/storage(G0)/
	// config(L2) ⇒ 零反向依赖；启动编排与凭据轮换仍留装配层。
}

// Levels 是包 → 层级（数字越小越底层）。L(n) 不得导入 L(>n)。
//
// **全表化**（2026-09，server 域抽取 S1）：原表只登记 5 个 Managed 包 + 4 个基础包，
// 于是 R1 只在它们之间生效——像「pkg/syncexec 反向依赖 pkg/server」这类倒置，
// 只要两端都没登记就对 R1 隐形。现在**全部顶层 pkg/* 包**都登记，分组按当前依赖图的
// **深度**导出（G(n) = 最深依赖链长度），已逐条验证零违规。
//
// 分组的语义（读表时的心智模型）：
//
//	G0 基础库      零 pkg/* 内部依赖（叶子）
//	G1 领域包      只依赖 G0
//	G2 装配层      client / server（可导入 G0/G1 与子包）
//	G3 装配之上的消费者（pkg/sync 迁移前曾依赖 pkg/client；2026-09 迁出 HTTPTransport 后
//	   已零仓内依赖，见 Levels 内注释——分组名保留是为了不破坏读者对历史的对照）
//	G4 更上层消费者（pkg/syncexec 依赖 pkg/sync 与 pkg/remote）
//
// 表是**顶层包的冻结契约**：新增顶层包必须登记（R3 也会强制 Managed 包这么做）；
// 确有正当理由的跨组新边，改表并在提交说明里写明理由即可。
var Levels = map[string]int{
	// ---- G0 基础库（零 pkg/* 内部依赖，实测）----
	"github.com/cocomhub/sproxy/pkg/accesskey": 0,
	// error → 文案的唯一实现（nil 兜底两种语义显式命名）：只依赖标准库 ⇒ G0。
	"github.com/cocomhub/sproxy/pkg/errtext": 0,
	// 认证契约 + 请求身份上下文（Principal/Authenticator/WithActor...）：只依赖标准库 ⇒ G0。
	"github.com/cocomhub/sproxy/pkg/authn": 0,
	// 纯编排原语（零 pkg/* 内部依赖）：Retry/RunParts/可注入 Sleep ⇒ G0。
	"github.com/cocomhub/sproxy/pkg/pipe": 0,
	// HTTP 交互基座（统一构造出口 + 重试/取消编排）：依赖 netutil(G0) + pipe(G0)
	// ⇒ **同为 G0**（各层都要用它构造规范客户端，若抬高为 L1 会让所有 L0 包违规）。
	"github.com/cocomhub/sproxy/pkg/httpc": 0,
	// 本工作新增（audit 域）：通用审计日志包，零 pkg/* 依赖（仅标准库），故 G0。
	"github.com/cocomhub/sproxy/pkg/audit": 0,
	// 选主与跨进程排他文件锁原语（零 pkg/* 内部依赖）⇒ G0。
	"github.com/cocomhub/sproxy/pkg/leader":  0,
	"github.com/cocomhub/sproxy/pkg/certmgr": 0,
	// 压缩/解压基础库（G0：零 pkg/* 内部依赖）——转存内核预处理使用。
	"github.com/cocomhub/sproxy/pkg/compressx": 0,
	"github.com/cocomhub/sproxy/pkg/checksum":  0,
	// 帧格式唯一实现：零 pkg/* 依赖（crypto/aes + cipher + rand），故 G0。
	"github.com/cocomhub/sproxy/pkg/cipherstream": 0,
	// 可信卷 FileMeta 模型/计算/校验（master 新增）：只导入 storage/volume（G0）。
	// **必须 G0**：pkg/sync（G0，staging gate 引用 meta）导入它——若登 G1 则 R1 报
	// 「L0 导入 L1」。
	"github.com/cocomhub/sproxy/pkg/files/meta":    0,
	"github.com/cocomhub/sproxy/pkg/cli":           0,
	"github.com/cocomhub/sproxy/pkg/cloudfilename": 0,
	// 本工作新增（cloud 完整性域）：语义校验器注册表 + 字节级校验器（image/tar）+ GCID
	// 复算（PikPak 官方 hash）。零 pkg/* 内部依赖（crypto/sha1 标准库）⇒ G0；带外部依赖的
	// 校验器（ext/video ffprobe）走独立 module，不在本表。
	"github.com/cocomhub/sproxy/pkg/integrity": 0,
	// 本工作新增（cloud 域抽取 S4-A）：可插拔下载器机制（P6① 可复用工具集合），从
	// pkg/server 的子包提升为顶层。只依赖 pkg/plugin，故 G0。
	// 注：S4-A 曾漏登本行——R3 只在**依赖**未登记时报红，Managed 包自身缺 Levels 不会被
	// 现有规则发现（其后果是 R1 对它不生效）；S4-B 引入依赖它的 pkg/cloud 时才暴露。
	"github.com/cocomhub/sproxy/pkg/downloader": 0,
	"github.com/cocomhub/sproxy/pkg/iostream":   0,
	"github.com/cocomhub/sproxy/pkg/netutil":    0,
	"github.com/cocomhub/sproxy/pkg/otp":        0,
	"github.com/cocomhub/sproxy/pkg/pathguard":  0,
	"github.com/cocomhub/sproxy/pkg/plugin":     0,
	"github.com/cocomhub/sproxy/pkg/provider":   0,
	"github.com/cocomhub/sproxy/pkg/quota":      0,
	"github.com/cocomhub/sproxy/pkg/waitq":      0,
	"github.com/cocomhub/sproxy/pkg/selfupdate": 0,
	"github.com/cocomhub/sproxy/pkg/sproxysig":  0,
	"github.com/cocomhub/sproxy/pkg/state":      0,
	"github.com/cocomhub/sproxy/pkg/storage":    0,
	// 用户可见文件读写（加密卷透明加解密；R25 唯一读入口）：只依赖 storage/sync ⇒ G0。
	"github.com/cocomhub/sproxy/pkg/rootfs":    0,
	"github.com/cocomhub/sproxy/pkg/telemetry": 0,
	"github.com/cocomhub/sproxy/pkg/testutil":  0,
	// 字节大小单位抽象（用户裁决 2026-10-03）：配置中人类可读字节大小统一走
	// pkg/units/sizex.ByteSize（"512MiB"）；零 pkg/* 内部依赖 ⇒ G0。
	// 注：sizex 曾被 server 直接引用却未登记——R3 只在**依赖**未登记时报红，Managed 包
	// 自身缺 Levels 不会被现有规则发现（与 downloader 同教训）；本工作 pkg/cloud 改用
	// sizex 后 R3 才暴露（2026-10-07 登记）。
	"github.com/cocomhub/sproxy/pkg/units/sizex": 0,
	"github.com/cocomhub/sproxy/pkg/volume":      0,
	"github.com/cocomhub/sproxy/pkg/api":         0,
	"github.com/cocomhub/sproxy/pkg/matchrule":   0,
	// 远程卷本地缓存池（2026-11-27 缓存卷）：pkg/* 依赖为 pkg/storage、pkg/volume、
	// pkg/matchrule（均 G0）⇒ G0；设计规定仅消费 pkg/sync/units/sizex/waitq 等高/低层 G0 能力。
	"github.com/cocomhub/sproxy/pkg/volume/cache": 0,
	// 卷 meta 原子读写（2026-12，S1）：只依赖 pkg/sync（G0）⇒ G0。
	// 是 volume 层业务逻辑（不是 fs 原语），供 files 域与装配层写侧车 meta。
	"github.com/cocomhub/sproxy/pkg/volume/metastore": 0,
	// 分块加密算法包（实测只依赖 pkg/plugin ⇒ G0）；分块规则引擎在其上 ⇒ L1。
	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal":        0,
	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal/policy": 1,
	"github.com/cocomhub/sproxy/pkg/clustercred":              0,
	// 本工作新增（server 域抽取 S1）：同步任务管理器，从 pkg/server 的子包提升为顶层。
	// 零 pkg/* 内部依赖（实测），故 G0。
	"github.com/cocomhub/sproxy/pkg/syncmgr": 0,

	// ---- G1 领域包 ----
	// 本工作新增（文件服务**领域包**，非子包——故不写 ParentDomain）：只 import 下层
	// **顶层包**（pathguard/checksum/storage/quota/volume）⇒ G1。
	// **不含** volume/registry、storage/capacity 等子包——R2（子包可见性）禁止跨域直连子包，
	// 卷集合与容量核算经领域自定义窄接口（files.VolumeSet / files.StorageManager）由装配层
	// 注入（见 pkg/files/service.go）。此处若被"补回"子包依赖，门禁 R2 会报红。
	// 本工作新增（cloud 域抽取 S4-B）：云下载**领域包**（任务/分组生命周期 + 持久化 +
	// 容量/配额结算）。只导入 G0 顶层包（checksum/cloudfilename/quota/storage/downloader），
	// 容量核算经消费方窄接口（cloud.StorageManager）由装配层注入 ⇒ G1。
	"github.com/cocomhub/sproxy/pkg/cloud": 1,
	"github.com/cocomhub/sproxy/pkg/files": 1,
	// 统一转存内核（Execute/writeUnique/读回校验唯一实现）：import pkg/sync(0)、pkg/files/meta(0)、
	// pkg/compressx(0)、pkg/files(1) ⇒ 取 max+1 = 1（L1）；被 pkg/cloud(1) 同层复用（同层 import
	// 合法，见 pkg/files）。独立复审 D-P2-7：此前注释只列了前两项，与真实 import 图不符。
	"github.com/cocomhub/sproxy/pkg/transfer": 1,
	"github.com/cocomhub/sproxy/pkg/socks5":   1,
	"github.com/cocomhub/sproxy/pkg/tunnel":   1,
	// 中继 Hub：只依赖 G0/G1（accesskey/netutil/plugin/sproxysig/mux/xfer）⇒ G1。
	"github.com/cocomhub/sproxy/pkg/tunnel/hub": 1,
	// 卷级容量记账：依赖 volume/registry(L2)（账本持久化走卷注册表）⇒ G2。
	"github.com/cocomhub/sproxy/pkg/volume/capacity": 2,

	// ---- G2 装配层 ----
	"github.com/cocomhub/sproxy/pkg/client": 2,
	"github.com/cocomhub/sproxy/pkg/server": 2,
	// 服务端配置 schema（server 作用域）：只依赖 G0/G1 与装配层同级能力 ⇒ G2
	// （与 pkg/server 同层：装配根 import 它，同层合法）。
	"github.com/cocomhub/sproxy/pkg/server/config": 2,
	// 云下载/云归档编排核心的依赖契约（server 作用域）：依赖 pkg/cloud(L1) 等 ⇒ G2；
	// 装配根 import 它，同层合法。S1 只声明接口/适配器断言，未接调用点。
	"github.com/cocomhub/sproxy/pkg/server/cloudtasks": 2,
	// 通知域（注册表/规则路由/去抖/重试/渠道/feed 渲染）：依赖 config(L2) 与 G0 ⇒ G2。
	"github.com/cocomhub/sproxy/pkg/server/notify": 2,
	// 通用周期任务调度器（零 pkg/* 依赖）⇒ G0。
	"github.com/cocomhub/sproxy/pkg/server/scheduler": 0,
	// S3 兼容网关（server 作用域）：依赖 config(L2)/files(L1)/registry(L2) ⇒ G2。
	"github.com/cocomhub/sproxy/pkg/server/s3": 2,
	// WebDAV 挂载面（server 作用域）：依赖 registry(L2)/files(L1) ⇒ G2。
	"github.com/cocomhub/sproxy/pkg/server/dav": 2,
	// AI 域（server 作用域）：依赖 config(L2)/llmgate(0)/storage(0) ⇒ G2。
	"github.com/cocomhub/sproxy/pkg/server/ai": 2,
	// 分享存储（server 作用域）：依赖 state/storage/rootfs ⇒ G2。
	"github.com/cocomhub/sproxy/pkg/server/share": 2,
	// 运行时指标注册表与渲染（server 作用域）：依赖 tunnel/hub/mux、volume ⇒ G2。
	"github.com/cocomhub/sproxy/pkg/server/metrics": 2,
	// SLO 错误预算（server 作用域）：**只依赖标准库** ⇒ G0（与 scheduler 同层，
	// 便于将来被 cmd/sclient 等消费；当前仅服务端装配使用）。
	"github.com/cocomhub/sproxy/pkg/server/slo": 0,
	// checksum 巡检（server 作用域）：依赖 checksum/storage ⇒ G2。
	"github.com/cocomhub/sproxy/pkg/server/verify": 2,
	// 待处理事项（用户裁定 2026-11-10）：只依赖标准库 ⇒ 与 verify 同层（G2）。
	// 下放后含 Manager/Store/Kind + HTTP 面（api/center/executors/scan）。
	"github.com/cocomhub/sproxy/pkg/jobreg":        0,
	"github.com/cocomhub/sproxy/pkg/server/issues": 2,
	// 用量统计（server 作用域）：依赖 quota/storage/capacity ⇒ G2。
	// 下放后含 walks/统计纯函数 + 用量存储 + 带宽协调 + 磁盘容量探测。
	"github.com/cocomhub/sproxy/pkg/server/ops": 2,
	// 集群协调（凭证下发 + 索引同步）：与 pkg/volume/ext/cluster（存储后端）**包名区分**。
	"github.com/cocomhub/sproxy/pkg/server/clustercoord": 2,
	// mesh 只读视图（status/acl）：与 pkg/tunnel/mesh（隧道多路复用）**包名区分**。
	"github.com/cocomhub/sproxy/pkg/server/meshview": 2,
	"github.com/cocomhub/sproxy/pkg/server/trash":    2,
	// 文件操作 HTTP 面（Phase 6 归域）：依赖 pkg/files + pkg/server/router ⇒ G2。
	"github.com/cocomhub/sproxy/pkg/server/fileops": 2,
	// 重复文件报告 HTTP 面（Phase 6 归域）：依赖 pkg/files + router ⇒ G2。
	"github.com/cocomhub/sproxy/pkg/server/dedupview": 2,
	// 审计读面 HTTP 面（Phase 6 归域）：依赖 pkg/audit + router ⇒ G2。
	"github.com/cocomhub/sproxy/pkg/server/auditview":   2,
	"github.com/cocomhub/sproxy/pkg/server/volumecache": 2,
	// 服务端测试夹具（凭据 Ring / 加密卷根）：只依赖 accesskey(G0) + storage(G0)
	// ⇒ G0（2026-12-09 收敛：此前这些夹具在 pkg/server 与其服务子包各写一份）。
	"github.com/cocomhub/sproxy/pkg/server/servertest": 0,
	// hub 信令面（SignalBroker）：依赖 tunnel/hub(L1) + relaystream(L2) ⇒ G2。
	"github.com/cocomhub/sproxy/pkg/server/signaling": 2,
	// 分层迁移管理（hot/warm→cold，复用 move 原子核心）：依赖 registry/config ⇒ G2。
	"github.com/cocomhub/sproxy/pkg/server/tiermanager": 2,
	// 同步任务/冲突 HTTP 面：依赖 pkg/syncmgr/storage ⇒ G2。
	"github.com/cocomhub/sproxy/pkg/server/syncview": 2,
	// 用户可见文件源定位（跨域共享类型）：依赖 rootfs/storage/sync ⇒ G2。
	"github.com/cocomhub/sproxy/pkg/server/sourceview": 2,
	// 卷设置 HTTP 面（详情/设置读写/持久化装配）：依赖 registry/state/uservolume ⇒ G2。
	"github.com/cocomhub/sproxy/pkg/server/volumesettings": 2,
	// 文件版本管理 HTTP 面（列表/恢复/删除/GC）：依赖 files/quota/storage ⇒ G2。
	"github.com/cocomhub/sproxy/pkg/server/versioning": 2,
	// 卷导出/导入 HTTP 面（tar 流 + manifest 交叉校验）：依赖 files/storage/registry ⇒ G2。
	"github.com/cocomhub/sproxy/pkg/server/volumeexport": 2,
	// meta sidecar 写入/校验策略（实现 files.FileMetaPolicy）：依赖 files/meta/quota ⇒ G2。
	"github.com/cocomhub/sproxy/pkg/server/filesmeta": 2,
	// 外部卷对象操作（Delete/Stat/Copy/Mkdir/Rename/Meta\*）：依赖 files/volume/registry ⇒ G2。
	"github.com/cocomhub/sproxy/pkg/server/externalops": 2,
	// 认证运行期状态（nonce 池 + 登录失败锁定表）：纯内存、零装配依赖 ⇒ G2。
	"github.com/cocomhub/sproxy/pkg/server/authstate": 2,
	// 用户维度页面配置（<meta>/ui/prefs.json）：依赖 storage ⇒ G2。
	"github.com/cocomhub/sproxy/pkg/server/uiprefs": 2,
	// 存储审查面（trace/explain/tree；只读，不含用户内容读写）：依赖 volume/registry ⇒ G2。
	"github.com/cocomhub/sproxy/pkg/server/volumeinspect": 2,
	// owner 默认 secrets 卷管理面（HTTP + 卷内 secrets/ 的 Root 适配器）：依赖 volume/secrets(L2) ⇒ G2。
	"github.com/cocomhub/sproxy/pkg/server/secretsview": 2,
	// TOTP 注册 pending 表（两段式提交；纯内存态，只依赖标准库）⇒ 与 issues 同层 G2。
	"github.com/cocomhub/sproxy/pkg/server/totp": 2,
	// 物理足迹适配器（files.VolumePhysFootprinter）：依赖 volume/registry + sync ⇒ G2。
	"github.com/cocomhub/sproxy/pkg/server/filesphys":  2,
	"github.com/cocomhub/sproxy/pkg/server/searchview": 2,
	// 文件变更事件总线 + SSE 面：依赖 files(EventListener) 与标准库 ⇒ G2。
	"github.com/cocomhub/sproxy/pkg/server/eventbus": 2,
	// 凭据存储与运维面（Store/Bootstrap/MasterKey + AK/SK HTTP 面）：依赖 accesskey/state ⇒ G2。
	"github.com/cocomhub/sproxy/pkg/server/credentials": 2,
	// 备份 HTTP 面 + 配额记账装饰器（QuotaFS）：依赖 pkg/backup/registry/capacity ⇒ G2。
	"github.com/cocomhub/sproxy/pkg/server/backupview": 2,
	"github.com/cocomhub/sproxy/pkg/backup":            1,
	// 缓存域依赖的存量能力包（此前由装配根直接导入，未纳入 Levels 校验）。
	"github.com/cocomhub/sproxy/pkg/progressgrid":          1,
	"github.com/cocomhub/sproxy/pkg/recovery":              1,
	"github.com/cocomhub/sproxy/pkg/volume/secrets":        2,
	"github.com/cocomhub/sproxy/pkg/volume/secretdata":     2,
	"github.com/cocomhub/sproxy/pkg/server/metaaudit":      2,
	"github.com/cocomhub/sproxy/pkg/server/hubview":        2,
	"github.com/cocomhub/sproxy/pkg/server/relaystream":    2,
	"github.com/cocomhub/sproxy/pkg/server/backends":       2,
	"github.com/cocomhub/sproxy/pkg/server/externalsource": 2,
	"github.com/cocomhub/sproxy/pkg/server/uservolume":     2,
	// 阈值告警引擎（server 作用域）：依赖 config/notify/ai ⇒ G2。
	"github.com/cocomhub/sproxy/pkg/server/alerts": 2,
	// 归档打包纯助手（server 作用域）：依赖 rootfs/storage ⇒ G2。
	"github.com/cocomhub/sproxy/pkg/server/archive": 2,
	// 公开探针与基础端点（Phase 6 归域）：依赖 router ⇒ G2（与 trash/share 同层）。
	"github.com/cocomhub/sproxy/pkg/server/health": 2,
	// 运行时配置 HTTP 面（Phase 6 归域）：依赖 config + router ⇒ G2。
	"github.com/cocomhub/sproxy/pkg/server/configview": 2,
	// 跨 hub 中继转发（server 作用域）：依赖 tunnel/hub(L1)/sproxysig(0) ⇒ G2；
	// 装配根（RelayStreamHandler）持有 *FederationForwarder，同层 import 合法。
	"github.com/cocomhub/sproxy/pkg/server/federation": 2,
	// 跨进程文件锁原语（server 作用域）：只导入标准库 ⇒ 零 pkg/* 内部依赖 ⇒ G0。
	// 与 scheduler 同形：装配根（L2）与同子树切片（≥G0）均可导入。
	"github.com/cocomhub/sproxy/pkg/server/filelock":    0,
	"github.com/cocomhub/sproxy/pkg/server/asyncjob":    0,
	"github.com/cocomhub/sproxy/pkg/server/chunkrepair": 2,
	// 外部卷健康探测缓存（server 作用域，R78 下放）：只依赖标准库与 pkg/sync(G0) ⇒ G0。
	"github.com/cocomhub/sproxy/pkg/server/volumehealth": 0,
	"github.com/cocomhub/sproxy/pkg/server/router":       0,
	// 限流能力（server 作用域）：依赖 config(L2)/metrics(L2)/netutil(G0)/filelock(G0) ⇒ 取
	// max+0 = G2（同层 import 合法）；装配根 import 它，同层合法。
	"github.com/cocomhub/sproxy/pkg/server/ratelimit": 2,
	// 跨节点读写面（server 作用域 T1）：依赖 files(L1)/config(L2)/tunnel(L1)/clustercred(G0) ⇒ 取
	// max+0 = G2（与装配根同层，装配根 import 它合法）。
	"github.com/cocomhub/sproxy/pkg/server/remotefs": 2,
	// 封装卷翻译与装配（server 作用域 T3-b）：依赖 volume/enclosure(L2)/volume/registry(L2)/
	// storage(0)/sync(0)/quota(0) ⇒ 取 max+0 = G2（与装配根同层，装配根 import 它合法）。
	"github.com/cocomhub/sproxy/pkg/server/enclosure": 2,
	// 离线备份计划/归档/校验核心（server 作用域）：依赖 config(L2)/volume/storage ⇒ G2。
	"github.com/cocomhub/sproxy/pkg/server/databackup": 2,
	// 凭据存储与主密钥解析（server 作用域 T3-a）：依赖 config(L2)/accesskey(0)/state(0)/
	// storage(0) ⇒ 取 max+0 = G2（与装配根同层，装配根与 cmd/sproxy 均可 import）。

	// ---- 子包（L 取父域之上，由依赖实测确定）----
	// storage 域子包：构造形参接收 checksum.ChecksumStoreIface ⇒ 在 checksum 之上
	"github.com/cocomhub/sproxy/pkg/storage/capacity": 2,
	// volume 域子包：构造形参接收 pkg/volume 域类型、持有 storage/quota 句柄
	"github.com/cocomhub/sproxy/pkg/volume/registry": 2,
	// volume 域子包：可信卷装饰器（meta sidecar + 校验）。被 registry（U2 内置默认装饰器）
	// 与装配层消费；只依赖 storage/volume/meta/sync ⇒ ≤G2。registry 依赖它（子包间合法）。
	"github.com/cocomhub/sproxy/pkg/volume/trusted": 2,
	// 封装卷装饰器：依赖 volume/registry(L2) 与 volume/capacity(L1) ⇒ G2。
	"github.com/cocomhub/sproxy/pkg/volume/enclosure": 2,
	// tunnel 域的**传输原语**子包（由 R3 强制登记：新包 pkg/remote 直接导入 mux/builtin）。
	// 它们**刻意不进 ParentDomain**——不是「真子领域」，而是跨域复用的传输原语
	// （mux=虚拟流多路复用、xfer=Conn 抽象、builtin=net.Conn 桥），
	// 消费者包括 pkg/client、pkg/remote、cmd/*；用 R2 限制其可见性只会逼出无谓的窄接口。
	// 层级**按依赖实测**（首版按「子包在父域之上」的直觉给 G2/G3，被 R1 当场纠正）：
	//   - xfer ← plugin(G0) ⇒ G0；且它被 pkg/tunnel(G1) 导入，故必须 ≤G1；
	//   - mux / builtin / xfer/internal-tcp ← xfer(G0) ⇒ G1；同样被 tunnel(G1)/server(G2)/
	//     client(G2) 导入，故必须 ≤G1。
	// 结论：**tunnel 域的传输原语在父域之下**（父域把它们组装成更高层能力），
	// 这与 storage/capacity、volume/registry「子包在父域之上」的方向相反——层级由实测
	// 依赖决定，不由路径形状决定。
	"github.com/cocomhub/sproxy/pkg/tunnel/xfer":              0,
	"github.com/cocomhub/sproxy/pkg/tunnel/mux":               1,
	"github.com/cocomhub/sproxy/pkg/tunnel/xfer/internal/tcp": 1,
	"github.com/cocomhub/sproxy/pkg/tunnel/xfer/builtin":      1,

	// ---- G3 / G4：装配层之上的消费者 ----
	// 本工作新增（远程访问面）：跨节点卷访问的 A 侧客户端（mesh 传输 + remote:// 句柄 +
	// sync.FS 实现）。导入 client(G2)/files(G1)/sync(G3)/tunnel(G1) ⇒ 必须 ≥G3；
	// 取 G3 与 sync 同层（它是 sync 的 FS 实现之一，不是上层编排者）。
	"github.com/cocomhub/sproxy/pkg/remote": 3,
	// pkg/migrate：迁移向导纯逻辑层（roadmap 11.7-⑩）。导入 client(G2) ⇒ ≥G3；
	// 取 G3 与 remote 同层（它也是 client 的消费者，不是编排者）。
	"github.com/cocomhub/sproxy/pkg/migrate": 3,
	// pkg/sync 迁出 HTTPTransport（网络实现）后**除自有 internal/fsutil 外零仓内依赖** ⇒ G0
	// （纯逻辑：枚举/差异/冲突/编排 + FS 接口 + LocalFS）。它此前记 G3 只因 HTTPTransport
	// 依赖 pkg/client。
	"github.com/cocomhub/sproxy/pkg/sync": 0,
	// sync 域的 FS 实现与实现细节：httptransport 实现 sync.FS（导入 sync(G0)+client(G2)）⇒ G2；
	// internal/fsutil 是 sync/** 内部共享的实现细节工具箱（零仓内依赖）⇒ G0。
	// 二者**刻意不进 ParentDomain**：httptransport 的消费者是 pkg/syncexec（非 pkg/sync 子树、
	// 非装配层），注册 ParentDomain 会把它自己锁死（与 tunnel 传输原语同理）。
	"github.com/cocomhub/sproxy/pkg/sync/httptransport":   2,
	"github.com/cocomhub/sproxy/pkg/sync/internal/fsutil": 0,
	"github.com/cocomhub/sproxy/pkg/syncexec":             4,
}

// ParentDomain 声明子包 → 父域包。子包只允许父域子树与装配层导入。
// 装配层是必要例外：路由注册在 pkg/server，它必须引用子包的处理器。
// 随各片 PR 增量登记（当前两项均为 P6 判据下的「真子领域」：可复用的卷集合/容量核算，
// 消费者均为装配层与各自父域）。
var ParentDomain = map[string]string{
	"github.com/cocomhub/sproxy/pkg/storage/capacity": "github.com/cocomhub/sproxy/pkg/storage",
	"github.com/cocomhub/sproxy/pkg/volume/registry":  "github.com/cocomhub/sproxy/pkg/volume",
	// 服务端配置是 pkg/server 的子包：只允许 pkg/server 子树与装配层导入
	// （Global 包反向导入它会被 R2 拦下——这是「server 作用域」的可执行边界）。
	"github.com/cocomhub/sproxy/pkg/server/config":       "github.com/cocomhub/sproxy/pkg/server",
	"github.com/cocomhub/sproxy/pkg/server/cloudtasks":   "github.com/cocomhub/sproxy/pkg/server",
	"github.com/cocomhub/sproxy/pkg/server/notify":       "github.com/cocomhub/sproxy/pkg/server",
	"github.com/cocomhub/sproxy/pkg/server/scheduler":    "github.com/cocomhub/sproxy/pkg/server",
	"github.com/cocomhub/sproxy/pkg/server/s3":           "github.com/cocomhub/sproxy/pkg/server",
	"github.com/cocomhub/sproxy/pkg/server/dav":          "github.com/cocomhub/sproxy/pkg/server",
	"github.com/cocomhub/sproxy/pkg/server/ai":           "github.com/cocomhub/sproxy/pkg/server",
	"github.com/cocomhub/sproxy/pkg/server/share":        "github.com/cocomhub/sproxy/pkg/server",
	"github.com/cocomhub/sproxy/pkg/server/metrics":      "github.com/cocomhub/sproxy/pkg/server",
	"github.com/cocomhub/sproxy/pkg/server/slo":          "github.com/cocomhub/sproxy/pkg/server",
	"github.com/cocomhub/sproxy/pkg/server/verify":       "github.com/cocomhub/sproxy/pkg/server",
	"github.com/cocomhub/sproxy/pkg/server/alerts":       "github.com/cocomhub/sproxy/pkg/server",
	"github.com/cocomhub/sproxy/pkg/server/archive":      "github.com/cocomhub/sproxy/pkg/server",
	"github.com/cocomhub/sproxy/pkg/server/federation":   "github.com/cocomhub/sproxy/pkg/server",
	"github.com/cocomhub/sproxy/pkg/server/filelock":     "github.com/cocomhub/sproxy/pkg/server",
	"github.com/cocomhub/sproxy/pkg/server/volumehealth": "github.com/cocomhub/sproxy/pkg/server",
	"github.com/cocomhub/sproxy/pkg/server/ratelimit":    "github.com/cocomhub/sproxy/pkg/server",
	"github.com/cocomhub/sproxy/pkg/server/remotefs":     "github.com/cocomhub/sproxy/pkg/server",
	"github.com/cocomhub/sproxy/pkg/server/enclosure":    "github.com/cocomhub/sproxy/pkg/server",
	"github.com/cocomhub/sproxy/pkg/server/credentials":  "github.com/cocomhub/sproxy/pkg/server",
}

// AssemblyPackages 是允许导入任意子包的装配层（前缀匹配）。
//
// **作用域边界**：导入图由 `go list ./...` 在**根 module** 目录下解析得到，
// 只含根 module 的包——`cmd/sproxy`、`cmd/sclient`、`pkg/tunnel/xfer/ext/*`、
// `pkg/tunnel/hub/ext/kad` 等**子 module 的包不在图中**（实测图中
// `cocomhub/sproxy/cmd/` 的包数为 0）。因此下面的 `".../cmd/"` 条目对本文件的规则
// （R1–R5，基于导入图）**当前不可达**；但 `internal/archcheck/submodule_test.go` 的
// TestSubModuleDomainBoundaries 会在**源码扫描**路径上用它（按目录口径 `isAssemblyDir`），
// 把 R2/R4 扩展到子 module。两条路径共用同一份装配层定义，故**不得删除本条目**。
var AssemblyPackages = []string{
	"github.com/cocomhub/sproxy/pkg/server",
	"github.com/cocomhub/sproxy/pkg/client",
	"github.com/cocomhub/sproxy/cmd/",
}

// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package mesh

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/netip"
	"sync"
	"time"

	"github.com/cocomhub/sproxy/pkg/httpc"
	"github.com/cocomhub/sproxy/pkg/netutil"
	"github.com/cocomhub/sproxy/pkg/tunnel"
	"github.com/cocomhub/sproxy/pkg/tunnel/hub"
	"github.com/cocomhub/sproxy/pkg/tunnel/mux"
	"github.com/cocomhub/sproxy/pkg/tunnel/relay"
	webrtc "github.com/cocomhub/sproxy/pkg/tunnel/xfer/ext/webrtc"
)

// parseVirtualSubnet 解析虚拟 IP 子网：空/非法/非 IPv4 回落默认 CGNAT 100.64.0.0/10
// （非法配置经 config.Validate 拦截，此处仅防御性兜底）。
func parseVirtualSubnet(cidr string) netip.Prefix {
	if cidr != "" {
		if p, err := netip.ParsePrefix(cidr); err == nil && p.Addr().Is4() {
			return p.Masked()
		}
	}
	return netip.MustParsePrefix(hub.DefaultVirtualSubnet)
}

const (
	// nodeReconnectBaseDelay 是 mesh node 断线重连的初始退避。
	nodeReconnectBaseDelay = 1 * time.Second
	// nodeReconnectMaxDelay 是重连退避上限。
	nodeReconnectMaxDelay = 30 * time.Second
	// defaultDiscoveryInterval 是自动对等发现的默认周期。
	defaultDiscoveryInterval = 10 * time.Second
	// discoveryFailedPeerCooldown 是对等拨号失败后的冷却时长（避免每周期重复探测）。
	discoveryFailedPeerCooldown = 60 * time.Second
	// defaultDiscoveryMaxParallel 是并行拨号的默认并发数。
	defaultDiscoveryMaxParallel = 3
)

// NodeConfig 是 mesh node 常驻节点的配置。
type NodeConfig struct {
	// HubURL 是 hub 地址（http(s)/ws(s)，空时回落 ServerURL）。
	HubURL string
	// ServerURL 是 HubURL 为空的回退基址。
	ServerURL string
	// NodeID 是本节点稳定 ID（为空回落主机名；mesh connect 用它寻址，需唯一）。
	NodeID string
	// AccessKey 是 SproxySig 请求签名认证的 AccessKey（信令/节点列表/网关/hub 注册准入）。
	AccessKey string
	// AccessKeySecret 是 SproxySig AccessKeySecret（本地密钥，仅计算签名，永不上线）。
	AccessKeySecret string
	// AccessKeyID 是 SproxySig SK 条目 ID（skey-id，v2 协议必传——信令/节点列表/网关签名用）。
	AccessKeyID string
	// Credentials 是**动态凭据 provider**（运行中自动轮换支持）：非 nil 时每次重连
	// AutoRegister 调它取最新 AK/SK/ID（credrotate 轮换后新 SK 立即用于下次注册）；
	// nil = 回落静态 AccessKey/AccessKeySecret/AccessKeyID 字段（向后兼容）。
	Credentials func() (ak, sk, id string)
	// Services 是宣告到 hub 的服务（mesh connect 服务发现）。
	Services []hub.Service
	// ServiceAddrs 是出口拨号精确放行地址（含 loopback/私网，供 NewServiceDialPolicy）。
	ServiceAddrs []string
	// Tags 是节点标签（如 ["exit"] 表示出口节点，mesh node --dial-allow 时打）。
	Tags []string
	// DialAllow 允许出口拨号（mesh connect 恒发 dial 帧，依赖此开关）。
	DialAllow bool
	// DialAllowCIDRs 是出口拨号额外放行的网段。
	DialAllowCIDRs []string
	// VirtualSubnet 是虚拟 IP 子网（CIDR，空回落默认 CGNAT 100.64.0.0/10）。
	// 有 hub 时虚拟 IP 由 hub 分配（REG_OK 下发）；mDNS 无 hub 模式用本地确定性分配。
	VirtualSubnet string
	// VIPAllowPorts 是虚拟 IP 开放的额外端口白名单（--vip-allow-port，可多次）。
	// 缺省 = --service 宣告端口自动开放；此处可额外开放未宣告的本机服务端口。
	VIPAllowPorts []int
	// MaxStreams 是每条 Serve mux（中继 + 直连）的并发流上限（0 = relay.Serve 默认 256）。
	// 达上限暂停 Accept（背压），防单连接无限开流。
	MaxStreams int
	// LocalAddr 是 HTTP 中继转发目标（空回落 http://127.0.0.1:8080）。
	LocalAddr string
	// Insecure 注册 WS + 信令 HTTP 跳过证书校验（自签 wss hub）。
	Insecure bool
	// CAFile 是 hub 的 TLS 受信 CA 文件路径（PEM）。非空时注册 WS + 信令 HTTP 用该
	// CA 严格校验（自签/私有 CA 的安全做法，替代 Insecure）；与 Insecure 互斥由调用方保证。
	CAFile string
	// EnableWebRTC 是否接受 WebRTC 直连（信令 poll + listen）。
	EnableWebRTC bool
	// Discover 启用自动对等发现：周期经 hub 节点列表发现其他 mesh node，
	// 并行 webrtc 自动直连并保持，形成 full-mesh 拓扑（只验证可达 + 拓扑，不承载业务）。
	Discover bool
	// DiscoveryInterval 是发现周期（0 回落 defaultDiscoveryInterval）。
	DiscoveryInterval time.Duration
	// DiscoveryProbeTimeout 是单次对等拨号探测超时（0 回落 WebRTCProbeTimeout）。
	DiscoveryProbeTimeout time.Duration
	// DiscoveryMaxParallel 是并行拨号并发数（0 回落 defaultDiscoveryMaxParallel）。
	// 每个拨号用独立临时信令身份（per-dial AutoRegister），规避共享 signaler 的
	// WaitAnswer 竞态；限并发控制瞬时注册开销与对端 accept 环卡窗叠加。
	DiscoveryMaxParallel int
	// DiscoveryPeers 是可选的观测通道：每次建立新的对等直连时非阻塞发送 peer nodeID。
	DiscoveryPeers chan<- string
	// GatewayAddr 是本地网关监听地址（mesh connect --gateway 复用已建直连链路的
	// 入口；空回落 GatewayDefaultAddr；同机多 mesh node 时用 127.0.0.1:0 随机端口）。
	// 仅监听 loopback，安全默认。
	GatewayAddr string
	// GatewayNotify 是可选的观测通道：网关实际监听地址（含回落随机端口）就绪时
	// 非阻塞发送（供测试/上层启动流程感知）。
	GatewayNotify chan<- string
	// EnableMDNS 启用 mDNS 局域网发现：广播本节点（node-id + 服务 + 直连信令端点）、
	// 浏览并自动直连同网段其他 mesh node。MDNSOnly=true 时进入纯 mDNS 无 hub 模式
	// （本节点不注册 hub，直连信令替代 HubSignaler，供局域网内互发现与直连）。
	EnableMDNS bool
	// MDNSOnly 强制纯 mDNS 无 hub 模式（mesh node --mdns）：忽略 HubURL/ServerURL，
	// 不注册 hub。与 EnableMDNS 一起由 CLI 设置。
	MDNSOnly bool
	// MDNSPort 是 mDNS 组播端口（0 回落 5353；测试可覆盖）。
	MDNSPort int
	// SignalAddr 是直连 webrtc 信令的监听地址（空回落 ":0" 全接口随机端口）。
	// 测试可指定 "127.0.0.1:0" 收敛到 loopback（避免防火墙弹窗）。实际广播的
	// saddr 按监听 host 派生：通配 host 用主局域网 IP，显式 host 原样保留。
	SignalAddr string
	// SocksAddr 是本地 SOCKS5 出口监听地址（mesh node --socks；空 = 不启用）。
	// 本节点作为出口：CONNECT 目标由节点本机拨号（本地网络出口）。远程 peer 可
	// `mesh connect socks -l :port` 隧道到它使用。监听默认 loopback 安全；
	// 可配 --socks-user/--socks-pass 要求 RFC 1929 认证。
	SocksAddr string
	// SocksUser / SocksPass 是 SOCKS5 RFC 1929 认证凭据（仅 SocksAddr 非空时生效；
	// 配置了才要求认证，防未授权使用本节点作代理）。
	SocksUser string
	SocksPass string
	// MDNSPeerSecret 是 mDNS 模式的共享密钥（--mdns-secret）。非空时：
	//   - 直连信令 offer 携带 HMAC 签名，listener 校验（防未授权 peer 借本节点作
	//     中继/出口）；
	//   - mDNS TXT 宣告携带 HMAC 签名，浏览方校验（防伪造/MITM）。
	// 同 mesh 所有节点须配置相同密钥；空 = 无认证（LAN 信任模型，出口由
	// dial-allow 策略约束）。
	MDNSPeerSecret string
	// Identity 是本节点长时身份（Ed25519 密钥对，tunnel.GenerateIdentity）。
	// 非空时 mDNS 广播 TXT 携带身份指纹 fp=（签名保护），直连信令 offer 也携带
	// fp= 供对端校验——从「仅共享密钥（LAN 信任）」升级为「共享密钥 + 身份指纹
	// 双层」。空 = 不广播指纹（保持现状，向后兼容）。
	Identity *tunnel.Identity
	// AllowedPeerFingerprints 是接受侧指纹白名单（允许拨入的节点身份指纹，
	// "sha256:<64hex>"）。非空时直连信令拒绝指纹不在白名单的拨号者（fail-closed）
	// ——拒绝无密钥局外人 + 拒 legacy 对端；真实身份 proof（Ed25519 签名）待
	// T1 端到端接入 mDNS。空 = 不校验指纹（向后兼容）。
	AllowedPeerFingerprints []string
	// Logger 是会话日志（nil 用 slog.Default()）。
	Logger *slog.Logger
}

// RunNode 运行 mesh 常驻节点：单进程单注册（稳定 node-id + 服务宣告 + per-node
// secret），并行提供中继服务（经 hub 的中继流）与 WebRTC 直连（信令 poll + listen），
// 断线指数退避重连（per-node secret 随重连轮换）。阻塞直到 ctx 取消或终态错误
// （hub 注册被拒，errors.Is(err, hub.ErrRegisterRejected)）。
func RunNode(ctx context.Context, cfg NodeConfig) error {
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	// 纯 mDNS 无 hub 模式：不注册 hub，直连信令 + mDNS 发现/广播。无重连语义
	// （无 hub 会话可断）；ctx 取消即优雅退出。触发条件：显式 MDNSOnly（mesh node
	// --mdns），或 EnableMDNS 且无 hub 可连（HubURL/ServerURL 均为空）。
	if cfg.MDNSOnly || (cfg.EnableMDNS && cfg.HubURL == "" && cfg.ServerURL == "") {
		return runNodeMDNSOnly(ctx, cfg, logger)
	}
	delay := nodeReconnectBaseDelay
	for {
		err := runNodeOnce(ctx, cfg, logger)
		if err == nil || ctx.Err() != nil {
			return err
		}
		if errors.Is(err, hub.ErrRegisterRejected) {
			return err
		}
		logger.Warn("mesh node 会话断开，退避重连", "delay", delay, "error", err)
		next, werr := nodeReconnectBackoff(ctx, delay)
		if werr != nil {
			return werr
		}
		delay = next
	}
}

// nodeReconnectBackoff 在退避延迟内等待重连时机：可被 ctx 取消（返回 ctx.Err()）；
// 到点返回翻倍后的延迟（上限 nodeReconnectMaxDelay）。
func nodeReconnectBackoff(ctx context.Context, delay time.Duration) (time.Duration, error) {
	select {
	case <-time.After(delay):
		delay *= 2
		if delay > nodeReconnectMaxDelay {
			delay = nodeReconnectMaxDelay
		}
		return delay, nil
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

// runNodeOnce 一次完整注册 + 中继/直连双循环。
// 返回 nil（ctx 取消/优雅退出）或真实错误（触发 RunNode 退避重连）。
//
// 生命周期：cycleCtx 内 AutoRegister（拿注册 mux + per-node secret + HubSignaler），
// 两个 goroutine 并行——中继 relay.Serve（注册 mux 上）与 webrtc 直连环；
// 首个真实失败 → cycleCancel 终止双 serve → 幂等 closeReg 关注册连接（hub
// RemoveIfOwned 摘节点）→ wg.Wait 有界回收。
func runNodeOnce(ctx context.Context, cfg NodeConfig, logger *slog.Logger) error {
	cycleCtx, cycleCancel := context.WithCancel(ctx)
	defer cycleCancel()

	// 动态凭据：Credentials provider 非 nil 时每次重连取最新（自动轮换热替换）；
	// 无则回落静态字段。
	credsAK, credsSK, credsID := resolveRunNodeCredentials(cfg)
	reg, err := AutoRegister(cycleCtx, AutoRegisterParams{
		HubURL:          cfg.HubURL,
		ServerURL:       cfg.ServerURL,
		AccessKey:       credsAK,
		AccessKeySecret: credsSK,
		AccessKeyID:     credsID,
		NodeID:          cfg.NodeID,
		Prefix:          "mesh",
		ExactNode:       true, // mesh node 是稳定 node-id，供 mesh connect 寻址
		Insecure:        cfg.Insecure,
		CAFile:          cfg.CAFile,
		Services:        cfg.Services,
		Tags:            cfg.Tags,
	})
	if err != nil {
		return err
	}
	var closeOnce sync.Once
	closeReg := func() { closeOnce.Do(func() { _ = reg.Closer() }) }
	defer closeReg()

	httpClient := httpc.NewHTTPClient(httpc.Options{Transport: netutil.DefaultTransport(), ClientTimeout: 30 * time.Second})
	localAddr := cfg.LocalAddr
	if localAddr == "" {
		localAddr = "http://127.0.0.1:8080"
	}
	// 出口拨号策略与两路 ServeOptions：见 newRunNodeServeOptions 注释。
	relayOpts, directOpts := newRunNodeServeOptions(cfg, reg, logger)

	// 自动对等发现隐含需接受回拨（Discover=true 时即使 EnableWebRTC=false 也跑直连环）。
	enableAccept := cfg.EnableWebRTC || cfg.Discover
	errCh := make(chan error, 3)
	// 共享链路池：自动对等发现写入，本地网关复用（mesh connect --gateway 路由）。
	links := newLinkPool()
	// 虚拟 IP 表：由 hub 节点列表填充（认证数据源），供网关虚拟 IP 路由与本地拓扑。
	// subnet 与出口拨号策略一致（默认 CGNAT，可 --virtual-subnet 覆盖）。
	vipTable := NewVipTable(parseVirtualSubnet(cfg.VirtualSubnet))
	gw := newGateway(links, cfg, logger, vipTable)
	var wg sync.WaitGroup
	ns := nodeServe{localAddr: localAddr, dialAllow: cfg.DialAllow, httpClient: httpClient, logger: logger, links: links}
	startNodeRelayServe(errCh, &wg, cycleCtx, reg, ns, relayOpts)
	startNodeAcceptLoop(errCh, &wg, enableAccept, cycleCtx, reg, ns, directOpts)
	startNodeGatewayServe(&wg, cycleCtx, gw, cfg, logger)
	startNodeSocks(&wg, cycleCtx, cfg, logger)
	dp := discoveryParams{cfg: cfg, nodeID: reg.TempNode, mainSecret: reg.Secret, localAddr: localAddr, httpClient: httpClient, serveOpts: directOpts, vipTable: vipTable, logger: logger}
	if herr := startNodeDiscovery(errCh, &wg, cycleCtx, links, dp); herr != nil {
		return herr
	}

	var loopErr error
	select {
	case err := <-errCh:
		loopErr = err
	case <-ctx.Done():
		loopErr = nil // 优雅退出
	}
	cycleCancel() // 终止中继/直连 serve（Accept/轮询返回）
	closeReg()    // 关闭注册 mux → WS → hub RemoveIfOwned
	wg.Wait()     // 有界：cycleCtx 取消保证 goroutine 在 ≤一次 poll/Accept 周期内返回
	if ctx.Err() != nil {
		return nil
	}
	return loopErr
}

// nodeServe 是 mesh node 直连/中继 serve 的共享上下文（本地服务地址 + 出口策略 +
// HTTP 客户端 + 日志 + 共享链路池），收敛 runWebRTCAcceptLoop/serveDirectConn/
// startNode* 间的重复传递（避免 go:S107 参数爆炸）。
type nodeServe struct {
	localAddr  string
	dialAllow  bool
	httpClient *http.Client
	logger     *slog.Logger
	links      *linkPool
}

// runWebRTCAcceptLoop 循环接受 webrtc 直连：每条直连用 relay.Serve 分发
// （dial 帧→出口拨号 / HTTP 中继到 localAddr）。
//
// signaler 抽象信令通道：hub 模式传 *hub.HubSignaler（HTTP 存转桥），mDNS 无 hub
// 模式传 directSignalerServer（TCP 直连信令）。两者均实现 webrtc.Signaler。
//
// 自动对等发现的拨号（临时身份 disc-<base>-<unixnano>）接受后，把该链路注册进共享
// linkPool（键=拨号者真实 node ID），使本节点网关也能回拨对端（同一条已建链路双向
// 服务互访）；serve 结束（链路断开）removeIf 摘除（重连竞态安全）。mesh connect /
// p2p 的临时拨号（mesh-/p2p- 前缀）不注册。
//
// 空闲（ErrNoIncomingConnection，signalingTimeout 内无对端发起连接）不是失败，
// 不重注册继续监听（P1-11）；ctx 取消返回 nil；真实信令失败返回错误触发整 cycle
// 重连（节点被 hub 移除时 secret 已轮换，重连即拿新 secret 自愈）。
func runWebRTCAcceptLoop(ctx context.Context, signaler webrtc.Signaler, nodeID string, ns nodeServe, opts []relay.ServeOptions) error {
	for {
		conn, err := webrtc.ListenWithSignalerCtx(ctx, nodeID, signaler)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if errors.Is(err, webrtc.ErrNoIncomingConnection) || errors.Is(err, errDirectSignalConn) {
				// ErrNoIncomingConnection：超时窗口内无 offer → 空闲，继续监听（P1-11）。
				// errDirectSignalConn：直连信令一条连接异常（端口扫描/畸形帧）→ 已关闭该
				// 连接，属 per-connection 瞬时失败，继续监听而非把整节点判死（F1）。
				continue
			}
			return err
		}
		m := mux.New(webrtc.ConnAsXfer(conn), mux.RoleListener)
		// discovery 拨号（disc- 前缀）→ 恢复真实 node ID 并注册链路（网关双向复用）。
		// base 已由 hub 注册时强制校验（base==real_node_id + HMAC 证明），不可伪造；
		// 再加半拨号序校验 peerID<nodeID 作纵深（真实 discovery 恒低 ID 拨高 ID，
		// 绝不误伤正常注册），根除"冒充高 ID"类投毒与 discovery 侧 set 竞态。
		peerID, isDiscovery := parseDiscoveryPeerID(conn.RemotePeerID())
		registered := isDiscovery && peerID < nodeID
		if registered {
			ns.links.set(peerID, m)
			ns.logger.Info("mesh 自动对等链路 accept 注册", "peer", peerID)
		}
		go serveDirectConn(ctx, m, peerID, registered, ns, opts)
	}
}

// resolveRunNodeCredentials 取本 cycle 的 AK/SK：Credentials provider 非 nil 时
// 每次重连取最新（自动轮换热替换）；无则回落静态字段。
func resolveRunNodeCredentials(cfg NodeConfig) (ak, sk, id string) {
	ak, sk, id = cfg.AccessKey, cfg.AccessKeySecret, cfg.AccessKeyID
	if cfg.Credentials != nil {
		ak, sk, id = cfg.Credentials()
	}
	return ak, sk, id
}

// newRunNodeServeOptions 装配中继/直连两路 ServeOptions 并返回。
//
// 出口拨号策略：虚拟 IP NAT（selfVIP 由 REG_OK 下发；子网默认 CGNAT，可配
// --virtual-subnet 覆盖）优先，内部已含宣告地址精确匹配（逃生口）与公网/CIDR
// 回落。selfVIP 无效（临时身份/旧 hub）时虚拟子网内 fail-closed 拒绝，其余不变。
//
// S-4：自定义 hub.virtual_subnet 时，本节点 selfVIP（REG_OK 下发）若不在配置的
// 虚拟子网内，虚拟 IP 拨号将 fail-closed 拒绝——此处显式告警（而非仅出口策略
// Warn）引导核对 hub.virtual_subnet 与 --virtual-subnet 一致性。
//
// 两路均 DialResultFrames=true：中继路径 hub 写 200 前读拨号结果帧确认数据面就绪
// （I27）；直连路径按「sOpts.DialResultFrames && d.AwaitResult」条件回帧（方案 B），
// 供 viaDirectXDial 读帧确认出口就绪（Latency 含出口段），普通直连帧不污染数据流。
// 一并注入 E2EServe 端到端解密（本端身份 + 对端指纹白名单，未配置仍注入纯 ECDH）。
func newRunNodeServeOptions(cfg NodeConfig, reg *TempRegistration, logger *slog.Logger) (relayOpts, directOpts []relay.ServeOptions) {
	subnet := parseVirtualSubnet(cfg.VirtualSubnet)
	// E2E 接受端可观测（安全开关生效状态必须可见）：本节点恒接受 E2E 帧，
	// 这里报告 pinning 强度（无 pin = 纯 ECDH，防窃听但无 MITM 防护）。
	e2eMode := "纯 ECDH（防窃听，无 MITM——建议配置 --e2e-peer-fp）"
	if len(cfg.AllowedPeerFingerprints) > 0 {
		e2eMode = "指纹 pinning（防中间人）"
	}
	logger.Info("端到端加密接受模式", "mode", e2eMode, "identity", cfg.Identity != nil)
	if reg.VirtualIP.IsValid() && !subnet.Contains(reg.VirtualIP) {
		logger.Warn("本节点虚拟 IP 不在配置的虚拟子网内（请检查 hub.virtual_subnet 与 --virtual-subnet 是否一致；不一致时虚拟 IP 拨号 fail-closed 拒绝）", "self_vip", reg.VirtualIP, "subnet", subnet)
	}
	vipPolicy := relay.NewVirtualIPDialPolicy(subnet, reg.VirtualIP, cfg.VIPAllowPorts, cfg.DialAllowCIDRs, cfg.ServiceAddrs)
	relayOpts = []relay.ServeOptions{
		{DialPolicy: vipPolicy, DialResultFrames: true, E2EServe: E2EServeClosure(cfg.Identity, cfg.AllowedPeerFingerprints), MaxConcurrentStreams: cfg.MaxStreams},
	}
	directOpts = []relay.ServeOptions{
		{DialPolicy: vipPolicy, DialResultFrames: true, E2EServe: E2EServeClosure(cfg.Identity, cfg.AllowedPeerFingerprints), MaxConcurrentStreams: cfg.MaxStreams},
	}
	return relayOpts, directOpts
}

// serveDirectConn relay.Serve 分发一条已接受的 webrtc 直连（serve 结束即关 mux →
// 关底层 webrtc conn → 解除 pump）。serve 结束若链路池仍指向本条 mux 则 removeIf
// 摘除（防重连竞态：新链路已 set 时不误删），否则普通收尾。
func serveDirectConn(ctx context.Context, m *mux.Mux, peerID string, registered bool, ns nodeServe, opts []relay.ServeOptions) {
	defer m.Close()
	// relay.Serve 契约：ctx 取消 → nil（链路随 cycle 收尾关闭），真错误 → 非 nil。
	// 此处仅记录退出原因，正常关闭时打印 error=<nil> 语义正确，故不判空。
	err := relay.Serve(ctx, m, ns.localAddr, ns.dialAllow, ns.httpClient, ns.logger, opts...)
	ns.logger.Debug("mesh node 直连会话结束", "error", err)
	if registered {
		// 仅当链路池中仍指向本条 mux 才移除（防重连竞态：新链路已 set 时不误删）。
		ns.links.removeIf(peerID, m)
	}
}

// startNodeRelayServe 启动注册 mux 上的中继 Serve goroutine：ctx 取消 → nil（正常
// 关闭，cycle 收尾），真错误 → 非 nil 才上报 errCh 触发整 cycle 重连；优雅退出交给
// runNodeOnce 下方 select 的 ctx.Done() 分支。判空守卫有意义（SA4023 不再报警）。
func startNodeRelayServe(errCh chan error, wg *sync.WaitGroup, cycleCtx context.Context, reg *TempRegistration, ns nodeServe, relayOpts []relay.ServeOptions) {
	wg.Go(func() {
		if err := relay.Serve(cycleCtx, reg.Mux, ns.localAddr, ns.dialAllow, ns.httpClient, ns.logger, relayOpts...); err != nil {
			errCh <- err
		}
	})
}

// startNodeAcceptLoop 启动（或占位等待）webrtc 直连接受环：enableAccept 时并行跑
// runWebRTCAcceptLoop（真实错误上报 errCh），否则仅等待 cycleCtx 取消以对齐 wg 收尾。
func startNodeAcceptLoop(errCh chan error, wg *sync.WaitGroup, enableAccept bool, cycleCtx context.Context, reg *TempRegistration, ns nodeServe, directOpts []relay.ServeOptions) {
	wg.Add(1)
	if enableAccept {
		go func() {
			defer wg.Done()
			if err := runWebRTCAcceptLoop(cycleCtx, reg.Signaler, reg.TempNode, ns, directOpts); err != nil {
				errCh <- err
			}
		}()
		return
	}
	go func() {
		defer wg.Done()
		<-cycleCtx.Done()
	}()
}

// startNodeGatewayServe 启动本地网关（恒启用，loopback）：mesh connect --gateway
// 复用已建链路的入口。绑定失败（默认端口被占 + 随机端口也失败）不致命——节点仍经 hub
// 中继/webrtc 直连服务，只是复用已建链路的快捷路径不可用。
func startNodeGatewayServe(wg *sync.WaitGroup, cycleCtx context.Context, gw *Gateway, cfg NodeConfig, logger *slog.Logger) {
	wg.Go(func() {
		actual, gerr := gw.Serve(cycleCtx, cfg.GatewayAddr)
		if gerr != nil {
			logger.Warn("mesh 本地网关不可用（mesh connect --gateway 将回落常规拨号）", "error", gerr)
		} else {
			logger.Info("mesh 本地网关就绪（mesh connect --gateway 复用已建直连链路）", "addr", actual)
			if cfg.GatewayNotify != nil {
				select {
				case cfg.GatewayNotify <- actual:
				default:
				}
			}
		}
		<-cycleCtx.Done()
	})
}

// startNodeSocks 启动本地 SOCKS5 出口（本节点为出口，CONNECT 目标本机拨号）——仅当
// cfg.SocksAddr 非空。绑定失败不致命：Warn 后节点仍正常运行（对齐网关降级）。
func startNodeSocks(wg *sync.WaitGroup, cycleCtx context.Context, cfg NodeConfig, logger *slog.Logger) {
	if cfg.SocksAddr == "" {
		return
	}
	wg.Go(func() {
		if err := serveLocalSocks(cycleCtx, cfg.SocksAddr, cfg.SocksUser, cfg.SocksPass, logger); err != nil {
			logger.Warn("mesh SOCKS5 出口不可用（节点仍正常运行）", "error", err)
		}
	})
}

// startNodeDiscovery 若启用自动对等发现，解析 hub 端点并启动发现循环；解析失败
// （auth/配置级）返回错误，由调用方直接返回触发整 cycle 重连。发现循环自身错误非阻塞
// 写 errCh——只有 /api/hub/nodes 4xx（auth/配置级）才致命触发重连；拨号/瞬时失败在
// runDiscoveryLoop 内部冷却处理。
func startNodeDiscovery(errCh chan error, wg *sync.WaitGroup, cycleCtx context.Context, links *linkPool, dp discoveryParams) error {
	if !dp.cfg.Discover {
		return nil
	}
	httpBase, _, herr := hub.NormalizeEndpoints(dp.cfg.HubURL, dp.cfg.ServerURL)
	if herr != nil {
		return herr
	}
	dp.httpBase = httpBase
	wg.Go(func() {
		if err := runDiscoveryLoop(cycleCtx, links, dp); err != nil {
			select {
			case errCh <- err:
			default:
			}
		}
	})
	return nil
}

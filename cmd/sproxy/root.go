// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"reflect"
	"runtime/pprof"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/cocomhub/sproxy/pkg/server/uservolume"

	"github.com/cocomhub/sproxy/pkg/server/clustercoord"
	clusvol "github.com/cocomhub/sproxy/pkg/volume/ext/cluster"

	"github.com/cocomhub/sproxy/pkg/server/issues"
	"github.com/cocomhub/sproxy/pkg/server/metaaudit"

	"github.com/cocomhub/sproxy/cmd/sproxy/internal/sproxycfg"
	"github.com/cocomhub/sproxy/internal/logging"
	"github.com/cocomhub/sproxy/pkg/accesskey"
	"github.com/cocomhub/sproxy/pkg/certmgr"
	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/cocomhub/sproxy/pkg/downloader"
	"github.com/cocomhub/sproxy/pkg/files"
	_ "github.com/cocomhub/sproxy/pkg/integrity/ext/video" // 注册视频语义校验器（ffprobe）
	"github.com/cocomhub/sproxy/pkg/leader"
	"github.com/cocomhub/sproxy/pkg/media"
	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/remote"
	"github.com/cocomhub/sproxy/pkg/server"
	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/server/credentials"
	"github.com/cocomhub/sproxy/pkg/server/metrics"
	"github.com/cocomhub/sproxy/pkg/state"
	"github.com/cocomhub/sproxy/pkg/storage/capacity"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/syncexec"
	"github.com/cocomhub/sproxy/pkg/syncmgr"
	"github.com/cocomhub/sproxy/pkg/telemetry"
	oteltracing "github.com/cocomhub/sproxy/pkg/telemetry/ext/otel"
	"github.com/cocomhub/sproxy/pkg/tunnel"
	"github.com/cocomhub/sproxy/pkg/tunnel/hub"
	kad "github.com/cocomhub/sproxy/pkg/tunnel/hub/ext/kad"
	"github.com/cocomhub/sproxy/pkg/tunnel/mux"
	"github.com/cocomhub/sproxy/pkg/tunnel/xfer"
	"github.com/cocomhub/sproxy/pkg/tunnel/xfer/builtin"
	_ "github.com/cocomhub/sproxy/pkg/tunnel/xfer/ext/grpc" // 注册 gRPC 传输层（hub.transports.grpc）
	_ "github.com/cocomhub/sproxy/pkg/tunnel/xfer/ext/quic" // 注册 QUIC 传输层（hub.transports.quic）
	quic "github.com/cocomhub/sproxy/pkg/tunnel/xfer/ext/quic"
	wsxfer "github.com/cocomhub/sproxy/pkg/tunnel/xfer/ext/ws"
	"github.com/cocomhub/sproxy/pkg/volume/enclosure"
	s3ext "github.com/cocomhub/sproxy/pkg/volume/ext/s3"
	"github.com/cocomhub/sproxy/pkg/volume/federated"
	"github.com/cocomhub/sproxy/pkg/volume/ftp"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
	"github.com/cocomhub/sproxy/pkg/volume/sftp"
	"github.com/cocomhub/sproxy/pkg/volume/webdav"
	"github.com/spf13/cobra"
)

const (
	flagConfig          = "config"
	flagAddr            = "addr"
	flagStorageRoot     = "storage-root"
	flagVersion         = "version"
	flagNoTLS           = "no-tls"
	flagAllowNoAuth     = "allow-no-auth"
	defaultConfig       = "sproxy.yaml"
	cfgAddr             = "addr"
	cfgStorageRoot      = "storage_root"
	logListenClosed     = "listen and serve closed"
	logHandlersCloseErr = "handlers close error"
	errFmtListenServe   = "listen and serve error: %w"
	// errFmtSecretAssembly 是配置声明的加密卷补装失败的统一 boot-fail 文案（四步装配序中三步共用，
	// 收敛字面量；封装卷补装另有更具体的文案）。
	errFmtSecretAssembly = "secret 卷装配失败（配置声明的加密卷补装 boot fail）：%w"
)

var (
	cfgFile     string
	cfgPtr      atomic.Pointer[server.Config]
	cfgProvider *sproxycfg.ViperProvider

	// testSignalCh 用于测试注入 signal channel；为 nil 时 runServer 创建自己的 channel。
	testSignalCh chan os.Signal

	// restartListener 是启动路径绑定成功的 HTTP listener（供 USR2 优雅重启经
	// ExtraFiles 继承给子进程；启动未完成/非启动路径为 nil）。
	restartListener atomic.Pointer[net.Listener]
)

var rootCmd = &cobra.Command{
	Use:   "sproxy",
	Short: "轻量文件上传/下载/删除服务 + 加密隧道",
	PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
		cfgProvider = sproxycfg.New(cfgFile)
		cfgProvider.BindPFlag(cfgAddr, cmd.Flags().Lookup(flagAddr))
		cfgProvider.BindPFlag(cfgStorageRoot, cmd.Flags().Lookup(flagStorageRoot))
		// --no-tls 不绑定到 viper，在 buildServerConfig 中直接处理
		return nil
	},
	RunE: runServer,
}

func Execute() {
	if err := rootCmd.Execute(); err != nil {
		os.Exit(1)
	}
}

func init() {
	cobra.OnInitialize()

	rootCmd.PersistentFlags().StringVar(&cfgFile, flagConfig, defaultConfig, "配置文件路径")

	rootCmd.Flags().String(flagAddr, ":18083", "监听地址")
	rootCmd.Flags().String(flagStorageRoot, "./storage", "存储根目录")
	rootCmd.Flags().Bool(flagVersion, false, "打印版本与构建信息后退出")
	rootCmd.Flags().Bool(flagNoTLS, false, "禁用 TLS（覆盖 tls.enabled 配置）")
	rootCmd.Flags().Bool(flagAllowNoAuth, false, "允许无认证启动（无任何凭据 api_keys/store 时回环调试放行；仅限本地调试，生产勿用）")

	rootCmd.AddCommand(NewVersionSubcommand())
	rootCmd.AddCommand(newCmdDav())
	rootCmd.AddCommand(newCmdConfig())
	rootCmd.AddCommand(newCmdBackup())
	rootCmd.AddCommand(newCmdRestore())
	rootCmd.AddCommand(newCmdBaidupcs())
	rootCmd.AddCommand(newCmdPikpak(cli.SystemIOStreams()))
}

func runServer(cmd *cobra.Command, args []string) error {
	if showVer, _ := cmd.Flags().GetBool(flagVersion); showVer {
		fmt.Printf("Version: %s\n", Version)
		fmt.Printf("BuildAt: %s\n", BuildAt)
		return nil
	}
	return runServerMain(cmd, args)
}

// xferListenerInfo 记录已启动的 xfer listener 信息（供测试与观测）。
type xferListenerInfo struct {
	// Name 是配置段名（xfer_tcp / xfer_tls）。
	Name string
	// Addr 是实际监听地址（listen 配置 :0 随机端口时为真实端口）。
	Addr string
	// TLS 表示该 listener 是否承载 TLS（xfer_tls 恒 true；xfer_tcp + tls_enabled 也为 true）。
	TLS bool
	// Fingerprint 是服务端 Ed25519 身份指纹（供客户端 `sclient config set
	// peer_fingerprints` 固化，AD-4）。
	Fingerprint string
}

// startXferListener 装配服务端 xfer listener（阶段 5 工作项 1 PR-3）。
//
// 接收 `sclient tunnel --xfer tcp/tcp+tls --hub <addr>` 的会话：accept 循环 →
// mux(RoleListener) → tunnel.NewTunnel(key, WithIdentity) → tun.Serve(ctx, tunnelHandler)。
// tunnelHandler 是 server.RegisterRoutes 构造的 localApiHandler（本地文件 API）。
//
// 关键正确性点：
//   - 握手密钥 = server.HubXferKey(cfg, ring)（AD-3：凭据 Ring 首个存活条目 SK + mesh
//     派生，与客户端一致）；
//   - 服务端身份 = server.LoadXferIdentity(cfg)（AD-4：Ed25519，指纹供客户端 pin）；
//   - fail-closed：xfer 段启用但 Ring 无有效凭据 / 无证书 → 返回 error（拒绝启动）；
//   - 默认绑 loopback（127.0.0.1:<port>），远程可达须显式 listen；
//   - 连接并入数量上限（cfg.Hub.MaxConnections 信号量）；**不注册路由表**（xfer 是
//     文件 API 隧道面，非中继节点面，不参与节点注册/VIP/DHT——hub 的 TryHandleConn
//     走注册帧语义，与 xfer 隧道帧不兼容，故独立信号量控制并发）。
func startXferListener(ctx context.Context, cfg *server.Config, ring *accesskey.Ring, tunnelHandler http.Handler, logger *slog.Logger) ([]xferListenerInfo, error) {
	var infos []xferListenerInfo
	if cfg == nil {
		return nil, fmt.Errorf("start xfer listener: 配置为 nil")
	}
	if tunnelHandler == nil {
		return nil, fmt.Errorf("start xfer listener: 隧道 handler 为 nil（需在 RegisterRoutes 之后调用）")
	}
	xferTLS := cfg.Hub.Transports.XferTLS
	xferTCP := cfg.Hub.Transports.XferTCP
	if !xferTLS.Enabled && !xferTCP.Enabled {
		return infos, nil // 未启用 xfer listener：无操作
	}
	// fail-closed：xfer listener 需要凭据 Ring 首个有效条目派生隧道密钥（AD-3）。
	key, err := server.HubXferKey(cfg, ring)
	if err != nil {
		return nil, fmt.Errorf("start xfer listener: %w", err)
	}
	// 服务端 Ed25519 身份（AD-4），打印指纹供 `sclient config set peer_fingerprints` 固化。
	identity, err := server.LoadXferIdentity(cfg)
	if err != nil {
		return nil, fmt.Errorf("start xfer listener: 加载服务端身份失败: %w", err)
	}
	logger.Info("xfer 服务端身份已就绪", "fingerprint", identity.Fingerprint(), "file", server.XferIdentityPath(cfg))

	// TLS 传输（xfer_tls 恒 TLS；xfer_tcp 段 tls_enabled=true 升级）需要默认 *tls.Config。
	// 走 registry：builtin.SetDefaultTLSConfig 后经 xfer.Get("tcp+tls").Listen。
	// defaultTLSConfig 是 internal/tcp 包级全局，服务端进程内证书单一（同一 cfg），
	// 多段共享同一 TLS 配置无冲突。
	if err := prepareXferTLS(cfg); err != nil {
		return nil, err
	}

	return startXferListeners(ctx, xferListenerCtx{cfg: cfg, key: key, identity: identity, tunnelHandler: tunnelHandler, logger: logger}, xferTLS, xferTCP)
}

// prepareXferTLS 装配 xfer TLS 默认配置（任一启用段需要 TLS 时）。
func prepareXferTLS(cfg *server.Config) error {
	if cfg.Hub.Transports.XferTLS.Enabled || cfg.Hub.Transports.XferTCP.TLSEnabled {
		tlsCfg, tErr := server.BuildXferTLSConfig(cfg)
		if tErr != nil {
			return fmt.Errorf("start xfer listener: %w", tErr)
		}
		builtin.SetDefaultTLSConfig(tlsCfg)
	}
	return nil
}

// xferListenerCtx 是 xfer listener 装配与服务循环共享的会话上下文
// （config/隧道密钥/服务端身份/隧道 handler/日志），收敛各段间的重复传递
// （避免 go:S107 参数爆炸）。
type xferListenerCtx struct {
	cfg           *server.Config
	key           []byte
	identity      *tunnel.Identity
	tunnelHandler http.Handler
	logger        *slog.Logger
}

// startXferListeners 逐个启动已启用的 xfer 段（xfer_tls 恒 TLS；xfer_tcp 段
// tls_enabled=true 升级为 TLS）。
func startXferListeners(ctx context.Context, xc xferListenerCtx, xferTLS, xferTCP server.XferTransportConfig) ([]xferListenerInfo, error) {
	var infos []xferListenerInfo
	if xferTLS.Enabled {
		// xfer_tls 段恒 TLS（段名即约定），不消费 TLSEnabled 字段。
		info, sErr := startOneXferListener(ctx, xc, "xfer_tls", xferTLS, true)
		if sErr != nil {
			return nil, sErr
		}
		infos = append(infos, info)
	}
	if xferTCP.Enabled {
		// xfer_tcp 段默认明文（显式 option），tls_enabled=true 升级为 TLS。
		info, sErr := startOneXferListener(ctx, xc, "xfer_tcp", xferTCP, xferTCP.TLSEnabled)
		if sErr != nil {
			return nil, sErr
		}
		infos = append(infos, info)
	}
	return infos, nil
}

// startOneXferListener 启动单个 xfer accept 循环（同步绑定，绑定失败 fail-fast）。
// tlsEnabled 显式指定传输方式：xfer_tls 段恒传 true；xfer_tcp 段传 tc.TLSEnabled。
func startOneXferListener(ctx context.Context, xc xferListenerCtx, name string, tc server.XferTransportConfig, tlsEnabled bool) (xferListenerInfo, error) {
	transportName := "tcp"
	if tlsEnabled {
		transportName = "tcp+tls"
	}
	listenAddr := tc.Listen
	if listenAddr == "" {
		if tlsEnabled {
			listenAddr = server.DefaultXferTLSListen
		} else {
			listenAddr = server.DefaultXferTCPListen
		}
	}
	tp := xfer.Get(transportName)
	if tp == nil {
		return xferListenerInfo{}, fmt.Errorf("start xfer listener %s: 传输层 %q 未注册", name, transportName)
	}
	ln, err := tp.Listen(ctx, listenAddr)
	if err != nil {
		return xferListenerInfo{}, fmt.Errorf("start xfer listener %s: 监听失败（%s %s）: %w", name, transportName, listenAddr, err)
	}
	addr := xferListenerAddr(ln)

	serveXferAcceptLoop(ctx, ln, xc, name)

	xc.logger.Info("xfer listener 已启用", "name", name, "transport", transportName, "addr", addr)
	return xferListenerInfo{Name: name, Addr: addr, TLS: tlsEnabled, Fingerprint: xc.identity.Fingerprint()}, nil
}

// serveXferAcceptLoop 启动单个 xfer listener 的 accept 循环（goroutine 内运行）。
// 连接数上限走独立信号量（复用 hub.max_connections 语义）：xfer 是隧道帧，不走 hub
// 注册帧语义的 TryHandleConn（那会误读注册帧破坏隧道握手），超限立即关闭新连接
// （防未认证/慢连接拖垮进程，C-1 DoS 收敛）。
func serveXferAcceptLoop(ctx context.Context, ln xfer.Listener, xc xferListenerCtx, name string) {
	maxConns := xc.cfg.Hub.MaxConnections
	if maxConns <= 0 {
		maxConns = 256
	}
	sem := make(chan struct{}, maxConns)

	go func() {
		defer func() { _ = ln.Close() }()
		for {
			conn, aErr := ln.Accept(ctx)
			if aErr != nil {
				if ctx.Err() != nil {
					return
				}
				xc.logger.Error("xfer listener accept 退出", "name", name, "error", aErr)
				return
			}
			select {
			case sem <- struct{}{}:
			default:
				xc.logger.Warn("xfer 连接数达到上限，拒绝新连接", "name", name, "max", maxConns)
				_ = conn.Close()
				continue
			}
			go serveXferConn(ctx, conn, xc, name, sem)
		}
	}()
}

// serveXferConn 处理一条已接受的 xfer 隧道连接：mux + Tunnel.Serve（ECDH 握手 +
// accept 循环）。ctx 取消时返回（优雅停机）；连接数信号量由调用方释放。
// 契约：Tunnel.Serve「ctx 取消 → nil，真错误 → 非 nil」——只在**真错误**且进程尚未
// 进入关闭流程（ctx 仍存活）时告警，避免把优雅停机的握手中断/accept 退出误报为异常。
func serveXferConn(ctx context.Context, conn xfer.Conn, xc xferListenerCtx, name string, sem chan struct{}) {
	defer func() { <-sem }()
	m := mux.NewWithOpts(conn, mux.RoleListener, server.MuxIdlePaddingOptions(xc.cfg)...)
	tun := tunnel.NewTunnel(m, xc.key, tunnel.WithIdentity(xc.identity), tunnel.WithMaxConcurrentStreams(xc.cfg.Hub.MaxStreams))
	if sErr := tun.Serve(ctx, xc.tunnelHandler); sErr != nil && ctx.Err() == nil {
		xc.logger.Warn("xfer 隧道 Serve 退出", "name", name, "error", sErr)
	}
	_ = m.Close()
}

// xferListenerAddr 从 xfer.Listener 提取实际监听地址（支持实现暴露 Addr() 的
// listener，如内置 TcpListener/TlsListener）；否则返回空串。
func xferListenerAddr(ln xfer.Listener) string {
	if a, ok := ln.(interface{ Addr() net.Addr }); ok {
		return a.Addr().String()
	}
	return ""
}

// buildServerConfig 从 CLI 标志和配置文件构建服务器配置。
func buildServerConfig(cmd *cobra.Command) (*server.Config, error) {
	if cfgProvider == nil {
		configPath := cfgFile
		if configPath == "" {
			configPath = defaultConfig
		}
		cfgProvider = sproxycfg.New(configPath)
		cfgProvider.BindPFlag(cfgAddr, cmd.Flags().Lookup(flagAddr))
		cfgProvider.BindPFlag(cfgStorageRoot, cmd.Flags().Lookup(flagStorageRoot))
		if cfgFile == "" {
			cfgFile = configPath
		}
	}
	cfg, err := server.LoadFromProvider(cfgProvider)
	if err != nil {
		return nil, fmt.Errorf("配置解析失败: %w", err)
	}
	// secretdata 旧磁盘缓存键（span_cache_dir/span_cache_bytes）→ 缓存池 + 目标卷 extra.cache
	// 的**内存翻译**（须在 server 侧池构造/卷装配之前；不写回持久化配置）。翻译可能新增
	// cache_pools/extra.cache ⇒ 重新跑一次配置校验（fail-closed，悬空池/非法路径照旧拒绝）。
	if migrateLegacySpanCache(cfg, nil) {
		if verr := cfg.Validate(); verr != nil {
			return nil, fmt.Errorf("secretdata 旧缓存配置映射后校验失败: %w", verr)
		}
	}
	// 并入 Web UI 创建/删除的缓存池（`<storage_root>/meta/cache-pools.ui.yaml`）。
	//
	// 为什么必须在这里做：`POST /api/cache/pools` 只改内存 + 写覆盖文件，重启后**只有**重新加载
	// 覆盖文件才能恢复 ⇒ 少了这一步，UI 创建的池「重启即消失」（覆盖文件还在，没人读）。
	// 规则：YAML 同名池优先（覆盖文件只补新增）；非法池**跳过并告警**而不是让启动 fail-closed
	// 失败——UI 产物可能因为盘被卸载/路径被占而不可用，缓存是加速层，不该阻断启动。
	applyUICachePoolsOverlay(cfg)

	// --no-tls flag 覆盖 tls.enabled 配置
	if noTLS, _ := cmd.Flags().GetBool(flagNoTLS); noTLS {
		cfg.TLS.Enabled = false
	}

	return cfg, nil
}

// uiPoolsRestored 暂存启动期恢复的 UI 缓存池名（含被 YAML 同名跳过的）。
//
// 为什么需要暂存：`buildServerConfig` 在**日志管线初始化之前**执行（`initLoggerStrict` 在它之后），
// 那一刻的 slog.Info 只会落到 stdout —— 运维通常只看 `logging.file`，从而以为「池没恢复」
// （2026-12-04 生产实测：`cache-pools.ui.yaml` 里的池确实恢复了，但日志文件里查不到任何记录）。
// 因此把结论暂存到这里，由 `runServerMain` 在 logger 就绪后正式记录一次。
// 只在启动期单 goroutine 写读，runServerMain 读完即清空。
var uiPoolsRestored struct{ added, skipped, rejected, err string }

// applyUICachePoolsOverlay 把 Web UI 创建的缓存池并入配置（启动期唯一入口）。
//
// 读取失败（文件损坏/版本不支持/权限）⇒ WARN 后忽略：UI 产物绝不阻断启动。
// 逐个池用 ValidateNewCachePool 校验（与运行期创建同一条 fail-closed 路径）：非法池移出配置
// 并告警，但不改写覆盖文件（保留现场供人工修，避免把「盘暂时不在」的池永久删掉）。
func applyUICachePoolsOverlay(cfg *server.Config) {
	if cfg == nil {
		return
	}
	pools, err := config.LoadCachePoolsOverlay(config.CachePoolsOverlayPath(cfg.StorageRoot))
	if err != nil {
		uiPoolsRestored.err = err.Error()
		return
	}
	if len(pools) == 0 {
		return
	}
	// 先过滤再并入：`ValidateNewCachePool` 内含「池名唯一」检查，若先把池 append 进
	// cfg.CachePools 再校验，就会「自己与自己重复」而被误拒 ⇒ 校验必须在并入之前做。
	valid := make([]config.CachePoolConfig, 0, len(pools))
	var skipped []string
	for _, p := range pools {
		name := strings.TrimSpace(p.Name)
		if name == "" {
			continue
		}
		if _, exists := cfg.CachePoolByName(name); exists {
			skipped = append(skipped, name)
			continue
		}
		p.Name = name
		if verr := cfg.ValidateNewCachePool(p); verr != nil {
			if uiPoolsRestored.rejected != "" {
				uiPoolsRestored.rejected += "; "
			}
			uiPoolsRestored.rejected += name + ": " + verr.Error()
			continue
		}
		valid = append(valid, p)
	}
	added, _ := cfg.ApplyCachePoolsOverlay(valid)
	uiPoolsRestored.added = strings.Join(added, ",")
	uiPoolsRestored.skipped = strings.Join(skipped, ",")
}

// reportUICachePoolsOverlay 在日志管线就绪后记录一次启动恢复结论（含失败原因）。
func reportUICachePoolsOverlay(logger *slog.Logger) {
	r := uiPoolsRestored
	uiPoolsRestored = struct{ added, skipped, rejected, err string }{}
	if r.err != "" {
		logger.Warn("读取 Web UI 缓存池覆盖文件失败，已忽略（缓存池仍以配置文件为准）",
			"path", config.CachePoolsOverlayPath(cfgPtr.Load().StorageRoot), "error", r.err)
	}
	if r.rejected != "" {
		logger.Warn("Web UI 创建的缓存池在启动校验中不合法，已跳过（覆盖文件保留供修正）", "rejected", r.rejected)
	}
	if r.added != "" || r.skipped != "" {
		logger.Info("已恢复 Web UI 创建的缓存池（这些池重启后依然存在）",
			"restored", r.added, "skipped_same_as_config", r.skipped)
	}
}

// createHTTPServer 根据配置创建 *http.Server。
//
// WriteTimeout 是**整响应挂钟**上限，直接用作 http.Server.WriteTimeout 会掐断长时流式
// 响应（大文件下载、/tunnel 隧道会话、SSE、S3/WebDAV GET）——弱网下必然触发，客户端
// 表现为 `decrypt stream: read chunk: unexpected EOF`。故经 WithSlidingWriteDeadline
// 把语义变为「单次写入的停滞窗口」（grace = 配置值）：持续有写进展即可超过该时长，
// grace 内无进展仍被切断（保留停滞保护）。cfg.ServerTimeouts.Write<=0（默认，无超时）
// 时该包装为空操作。
func createHTTPServer(cfg *server.Config, handler http.Handler) *http.Server {
	maxHeaderBytes := cfg.MaxHeaderBytes
	if maxHeaderBytes <= 0 {
		maxHeaderBytes = 1 << 20 // 1 MiB
	}
	return &http.Server{
		Addr: cfg.Addr,
		// ErrorLog 走 slog：net/http 内部的连接级告警（accept 失败、TLS 握手错误、
		// panic 未恢复时的堆栈）此前全进 std log → stderr，配了 logging.file 后不可见。
		ErrorLog:          slog.NewLogLogger(slog.Default().Handler(), slog.LevelWarn),
		Handler:           server.WithSlidingWriteDeadline(handler, cfg.ServerTimeouts.Write),
		ReadTimeout:       cfg.ServerTimeouts.Read,
		WriteTimeout:      cfg.ServerTimeouts.Write,
		IdleTimeout:       cfg.ServerTimeouts.Idle,
		ReadHeaderTimeout: cfg.ServerTimeouts.ReadHeader,
		MaxHeaderBytes:    maxHeaderBytes,
	}
}

// startTLSListener 启动 TLS/HTTPS 监听，使用 certmgr 管理证书生命周期。
// 支持自签证书、文件证书和 mTLS 配置。
func startTLSListener(cfg *server.Config, s *http.Server) error {
	cmCfg := &certmgr.Config{
		CertFile: cfg.TLS.CertFile,
		KeyFile:  cfg.TLS.KeyFile,
		AutoTLS:  cfg.TLS.AutoTLS,
		ClientCA: cfg.TLS.ClientCA,
		// 配置与 certmgr 是**同一类型**（别名），无需逐字段转换 —— 加字段不会再漏。
		ACME: cfg.TLS.ACME,
	}
	mgr, err := certmgr.New(cmCfg)
	if err != nil {
		return fmt.Errorf("创建证书管理器失败: %w", err)
	}
	defer func() {
		if closeErr := mgr.Close(); closeErr != nil {
			slog.Warn("证书管理器关闭失败", "error", closeErr)
		}
	}()
	tlsCfg, err := mgr.TLSConfig()
	if err != nil {
		return fmt.Errorf("获取 TLS 配置失败: %w", err)
	}
	// 被动伪装层（roadmap §5.3 P1）：TLS 参数对齐注入主 HTTP listener。
	// 生效状态启动日志输出（可观测铁律：禁静默降级——配了没生效必须能发现）。
	if maskingChanged, maskErr := server.ApplyTLSMasking(tlsCfg, &cfg.TLS); maskErr != nil {
		return fmt.Errorf("应用伪装层 TLS 参数失败: %w", maskErr)
	} else if maskingChanged {
		slog.Info("TLS 伪装层已启用（形态对齐）", "cipher_order", cfg.TLS.CipherOrder, "alpn", cfg.TLS.ALPN)
	}
	s.TLSConfig = tlsCfg
	slog.Info("TLS enabled", "cert_file", cfg.TLS.CertFile, "auto_tls", cfg.TLS.AutoTLS, "client_ca", cfg.TLS.ClientCA, "acme", cfg.TLS.ACME.Enabled)

	// 优雅重启继承（Unix）：SPROXY_INHERIT_FD 存在时从 fd 重建，跳过 net.Listen
	// （避免 EADDRINUSE）；否则普通 net.Listen（零回归）。
	ln, err := inheritListener(cfg.Addr)
	if err != nil {
		return fmt.Errorf(errFmtListenServe, err)
	}
	storeRestartListener(ln)
	writeBackActualAddr(ln.Addr().String())
	if err := s.ServeTLS(ln, "", ""); err != nil {
		if err == http.ErrServerClosed {
			slog.Info(logListenClosed, "error", err.Error())
		} else {
			return fmt.Errorf(errFmtListenServe, err)
		}
	}
	return nil
}

// startPlainListener 启动非 TLS HTTP 监听。
func startPlainListener(s *http.Server) error {
	// 优雅重启继承（Unix）：SPROXY_INHERIT_FD 存在时从 fd 重建，跳过 net.Listen
	// （避免 EADDRINUSE）；否则普通 net.Listen（零回归）。
	ln, err := inheritListener(s.Addr)
	if err != nil {
		return fmt.Errorf(errFmtListenServe, err)
	}
	storeRestartListener(ln)
	writeBackActualAddr(ln.Addr().String())
	if err := s.Serve(ln); err != nil {
		if err == http.ErrServerClosed {
			slog.Info(logListenClosed, "error", err.Error())
		} else {
			return fmt.Errorf(errFmtListenServe, err)
		}
	}
	return nil
}

// storeRestartListener 记录启动路径绑定的 HTTP listener（USR2 优雅重启继承用）。
// 在 net.Listen 成功、Serve 前调用；旁路监听（hub TCP/QUIC/gRPC/xfer）不参与继承。
func storeRestartListener(ln net.Listener) {
	restartListener.Store(&ln)
}

// writeBackActualAddr 把实际监听地址写回 cfgPtr（配置 :0 随机端口时反映真实端口，
// 供测试与观测获取实际监听地址；固定端口时值不变）。
func writeBackActualAddr(addr string) {
	if old := cfgPtr.Load(); old != nil {
		updated := *old
		updated.Addr = addr
		cfgPtr.Store(&updated)
	}
}

// signalCtx 是信号处理循环的会话上下文（取消函数 + HTTP server + handlers + 日志
// + 配置），收敛 runSignalLoop 的入参（避免 go:S107 参数爆炸）。
type signalCtx struct {
	cancel context.CancelFunc
	s      *http.Server
	h      *server.Handlers
	logger *slog.Logger
	cfg    *server.Config
}

// runSignalHandler 启动信号处理 goroutine，返回 stopSigCh（关闭后通知 goroutine 退出）和 shutdownDone（清理完成后关闭）。
func runSignalHandler(cancel context.CancelFunc, s *http.Server, h *server.Handlers, logger *slog.Logger, cfg *server.Config) (chan struct{}, chan struct{}) {
	signalChan := make(chan os.Signal, 1)
	if testSignalCh != nil {
		signalChan = testSignalCh
	}
	signal.Notify(signalChan, os.Interrupt, syscall.SIGTERM, syscall.SIGINT, syscall.SIGQUIT, syscall.SIGHUP)
	registerRestartSignal(signalChan)

	stopSigCh := make(chan struct{})
	shutdownDone := make(chan struct{})
	go runSignalLoop(signalChan, stopSigCh, shutdownDone, signalCtx{cancel: cancel, s: s, h: h, logger: logger, cfg: cfg})
	return stopSigCh, shutdownDone
}

// runSignalLoop 处理信号扇循环：SIGHUP 热加载；USR2/重启信号走重启；其余走优雅关闭。
func runSignalLoop(signalChan chan os.Signal, stopSigCh, shutdownDone chan struct{}, sc signalCtx) {
	defer close(shutdownDone)
	defer signal.Stop(signalChan)
	for {
		select {
		case <-stopSigCh:
			return
		case sig, ok := <-signalChan:
			if !ok {
				return
			}
			if sig == syscall.SIGHUP {
				handleSighup(sc.cfg, sc.h)
				continue
			}
			if sig == syscall.SIGQUIT {
				// SIGQUIT 语义：**先打 goroutine 快照再关停**（此前被当普通关停，真机关停卡死时
				// 完全拿不到栈信息，只能 kill -9）。快照写 stderr，成本可忽略。
				dumpGoroutines(os.Stderr)
			}
			if isRestartSignal(sig) {
				handleSignalRestart(sc.cancel, sc.s, sc.h, sc.logger, sc.cfg)
				return
			}
			handleSignalShutdown(sc.cancel, sc.s, sc.h)
			return
		}
	}
}

// handleSignalShutdown 执行优雅关闭：取消 context、关闭 HTTP 服务器和 handlers。
func handleSignalShutdown(cancel context.CancelFunc, s *http.Server, h *server.Handlers) {
	cancel()
	// 集群：先标 draining（告知其它节点本节点不再接新活、正在等在途完成）。
	// 集群未启用/注册表未装配时是 no-op；失败只 Warn，不阻塞关闭。
	h.MarkNodeDraining(context.Background())
	currentCfg := cfgPtr.Load()
	shutdownTimeout := 30 * time.Second
	if currentCfg != nil && currentCfg.ServerTimeouts.Shutdown > 0 {
		shutdownTimeout = currentCfg.ServerTimeouts.Shutdown
	}
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), shutdownTimeout)
	if err := s.Shutdown(shutdownCtx); err != nil {
		slog.Error("shutdown error", "error", err.Error(), "timeout", shutdownTimeout)
	}
	shutdownCancel()
	// 集群：标 leaving（真正离开）。必须在 h.Close() 释放 StateStore **之前**。
	h.MarkNodeLeaving(context.Background())
	// **有界关闭**（2026-12-05 真机修复）：h.Close() 内部有多个 wg.Wait（周期任务、镜像、
	// 分层、保留清理、索引落盘…），任一任务卡在外部 IO 就会让**进程关停挂死**——实测两次
	// 部署均 >120s 不退出，只能 kill -9（连带索引快照失效 ⇒ 下次启动 20–40 分钟）。
	// 现在：关闭在预算内完成则正常返回；超时则打印 goroutine 快照并强制退出（fail-fast），
	// 让「关停卡住」变成**可见且可诊断**，而不是无界等待。
	closed := make(chan error, 1)
	go func() { closed <- h.Close() }()
	select {
	case err := <-closed:
		if err != nil {
			slog.Warn(logHandlersCloseErr, "error", err.Error())
		}
	case <-time.After(shutdownTimeout):
		slog.Error("优雅关闭超时：Handlers.Close 未在预算内完成，强制退出（goroutine 快照见下）",
			"timeout", shutdownTimeout.String())
		dumpGoroutines(os.Stderr)
	}
}

// dumpGoroutines 把全部 goroutine 栈写到 w（诊断关停卡死用；只在超时/QUIT 路径调用）。
func dumpGoroutines(w io.Writer) {
	if p := pprof.Lookup("goroutine"); p != nil {
		_ = p.WriteTo(w, 2) // 2 = 带栈帧的完整快照
	}
}

// handleSighup 处理 SIGHUP 信号：使用 Provider 重新读取配置文件，
// 软配置生效：log_level/log_format 与 notify.alerts 规则（AlertEngine.ReloadRules
// 原子换规则，保留既有 firing 状态；阈值类规则下个轮询 tick 生效，事件类
// 下个事件即生效）；tunnel_key 已废除。渠道实例（notify 段）不重建，
// alerts.enabled 翻转需重启进程（装配期决策）。
func handleSighup(oldCfg *server.Config, h *server.Handlers) {
	if err := cfgProvider.Refresh(); err != nil {
		slog.Error("SIGHUP config reload failed", "error", err)
		return
	}
	newCfg, err := server.LoadFromProvider(cfgProvider)
	if err != nil {
		slog.Error("SIGHUP config parse failed", "error", err)
		return
	}

	if oldCfg.Addr != newCfg.Addr {
		slog.Warn("addr 修改在 SIGHUP 后不会生效，需要重启进程", "old", oldCfg.Addr, "new", newCfg.Addr)
	}
	// storage_root / owner_quotas 是多租户布局装配期消费的硬配置（OpenRoot + 配额 Scope 在建时
	// 固定），SIGHUP 后不重建 → 需重启进程。viper 键 storage_root/owner_quotas 由
	// LoadFromProvider 的 yaml/mapstructure 标签自动解码；环境变量 SPROXY_STORAGE_ROOT /
	// SPROXY_OWNER_QUOTAS 由 sproxycfg.New 的 AutomaticEnv 自动绑定。
	if oldCfg.StorageRoot != newCfg.StorageRoot {
		slog.Warn("storage_root 修改在 SIGHUP 后不会生效（存储根不重建），需要重启进程", "old", oldCfg.StorageRoot, "new", newCfg.StorageRoot)
	}
	if !maps.Equal(oldCfg.OwnerQuotas, newCfg.OwnerQuotas) {
		slog.Warn("owner_quotas 修改在 SIGHUP 后不会生效（配额 Scope 不重建），需要重启进程")
	}
	if !maps.Equal(oldCfg.BucketLimits, newCfg.BucketLimits) {
		slog.Warn("bucket_limits 修改在 SIGHUP 后不会生效（配额 Scope 不重建），需要重启进程")
	}
	if !reflect.DeepEqual(oldCfg.RateLimit, newCfg.RateLimit) {
		slog.Warn("rate_limit 修改在 SIGHUP 后不会生效，需要重启进程")
	}
	if oldCfg.ServerTimeouts != newCfg.ServerTimeouts {
		slog.Warn("server_timeouts 修改在 SIGHUP 后不会生效（http.Server 未重建），需要重启进程")
	}
	if oldCfg.MaxHeaderBytes != newCfg.MaxHeaderBytes {
		slog.Warn("max_header_bytes 修改在 SIGHUP 后不会生效（http.Server 未重建），需要重启进程")
	}
	if oldCfg.TLS.Enabled != newCfg.TLS.Enabled {
		slog.Warn("tls.enabled 修改在 SIGHUP 后不会生效（http.Server 未重建），需要重启进程",
			"old", oldCfg.TLS.Enabled, "new", newCfg.TLS.Enabled)
	}

	// alerts.enabled 翻转（true↔false）是装配期决策（渠道 AdoptNotifyChannels 在
	// 装配时完成，SIGHUP 不重建装配）→ 仅警告；规则集仍按新 Rules 加载（规则集
	// 独立于 enabled 位，行为一致）。
	if oldCfg.Alerts.Enabled != newCfg.Alerts.Enabled {
		slog.Warn("alerts.enabled 修改在 SIGHUP 后不会生效（渠道装配期决策），需要重启进程",
			"old", oldCfg.Alerts.Enabled, "new", newCfg.Alerts.Enabled)
	}
	// 告警规则热加载（roadmap 11.1-②）：AlertEngine 存在（alerts 已装配）时
	// 原子换规则；nil（alerts 未启用）跳过，零影响。
	if h != nil {
		if eng := h.AlertEngine(); eng != nil {
			eng.ReloadRules(newCfg.Alerts.Rules)
			slog.Info("alerts 规则已热加载", "rules", len(newCfg.Alerts.Rules))
		}
	}

	reloadLogger(newCfg, h)
	slog.Info("config reloaded via SIGHUP", "path", cfgFile,
		"log_level", levelString(newCfg.Logging.Level), "log_file", newCfg.Logging.File)
	cfgPtr.Store(newCfg)
}

// reloadLogger 热应用 `logging` 段。
//
// 优先级：有 Handlers（正常运行期）⇒ 委托 `Handlers.ReloadLogging`（它在 configMu 内
// 完成「管线 Apply + 全局/响应/Handlers logger 刷新」，与 PUT /api/config 同一实现路径）；
// 无 Handlers 但已有管线 ⇒ 直接 Apply；两者都没有（极端兜底路径）⇒ 新建管线。
//
// 失败一律保留原管线并告警：一次坏的日志配置不能把在跑的进程日志打回终端。
func reloadLogger(cfg *server.Config, h *server.Handlers) {
	if h != nil {
		if err := h.ReloadLogging(cfg); err != nil {
			slog.Error("日志配置热重载失败，保留原管线", "error", err, "log_file", cfg.Logging.File)
		}
		return
	}
	cur := currentLoggerManager()
	if cur == nil {
		initLogger(cfg)
		return
	}
	adapter := logManagerAdapter{m: cur}
	if err := adapter.Apply(cfg.Logging); err != nil {
		slog.Error("日志配置热重载失败，保留原管线", "error", err, "log_file", cfg.Logging.File)
		return
	}
	slog.SetDefault(adapter.Logger())
}

// warnStaleLoggingKeys 在配置里仍有**已失效**的旧日志键时打印迁移告警。
//
// 2026-12 起日志配置迁到 `logging` 段（旧顶层 `log_level`/`log_format` 不再被读取）。
// 静默忽略会让运维以为旧键还生效——排查时白白浪费一轮，故启动即响亮告警；只告警不中断
// （旧键不会造成错误行为，且中断启动会让"升级后配置未改"变成硬故障）。
func warnStaleLoggingKeys() {
	if cfgProvider == nil {
		return
	}
	stale := cfgProvider.StaleLoggingKeys()
	if len(stale) == 0 {
		return
	}
	slog.Warn("配置中存在已失效的旧日志键，请迁移到 logging 段（这些键当前被忽略）",
		"stale_keys", strings.Join(stale, ","),
		"migrate_to", "logging.level / logging.format")
}

// reportPlaintextExposure 在启动日志中显式暴露「非回环明文」配置（不阻断启动）。
//
// 判据集中在 config.PlaintextExposures（可单测）；这里只负责把每条结论打成 Warn，
// 让「tls.enabled=false / hub raw TCP / xfer_tcp 明文」这类静默降级在启动日志可见。
// logger 作参数注入（而非直接 slog.Default），便于用例捕获输出、避免全局日志变量 seam。
func reportPlaintextExposure(logger *slog.Logger, cfg *server.Config) {
	if logger == nil || cfg == nil {
		return
	}
	for _, detail := range cfg.PlaintextExposures() {
		logger.Warn("明文暴露：非回环监听且未启用 TLS（建议 tls.enabled=true，或仅在 loopback 监听/前置 TLS 终结）",
			"detail", detail)
	}
}

// initLoggerStrict 构建进程日志管线（`logging` 段：级别/格式/落盘/轮转）并设为默认
// logger。**启动期调用**：管线构建失败（如日志目录不可创建 / 文件不可打开）直接返回
// 错误由调用方拒绝启动 —— fail-closed，绝不静默降级为只写 stdout（否则运维以为日志
// 已落盘，出问题时什么都查不到）。
//
// 管线句柄写入全局 loggerMgr，供 SIGHUP 与 `PUT /api/config` 热更新复用：
// 级别用 slog.LevelVar（对已派生 logger 立即生效），格式/落点变化时重建 handler。
func initLoggerStrict(cfg *server.Config) (*slog.Logger, error) {
	mgr, err := logging.New(logging.Options{
		Level:       cfg.Logging.Level,
		Format:      cfg.Logging.Format,
		File:        cfg.Logging.File,
		MaxSize:     int64(cfg.Logging.MaxSize),
		MaxArchives: cfg.Logging.MaxArchives,
		KeepStdout:  cfg.Logging.KeepStdout,
		Compress:    cfg.Logging.Compress,
	})
	if err != nil {
		return nil, fmt.Errorf("日志管线初始化失败（logging 段）: %w", err)
	}
	logger := mgr.Logger()
	slog.SetDefault(logger)
	// std log 接管（进程级唯一入口）：net/http 的 panic 堆栈与第三方库日志必须落到
	// 同一 sink，否则配了 logging.file 之后崩溃现场仍只在 stderr（实测）。
	mgr.BridgeStdLog()
	setLoggerManager(mgr)
	return logger, nil
}

// initLogger 是**热重载路径**（SIGHUP / 既有两个调用点）的包装：构建失败时
// **保留现有管线**并响亮告警，不让一次坏的日志配置把正在跑的进程的日志打回终端。
func initLogger(cfg *server.Config) *slog.Logger {
	logger, err := initLoggerStrict(cfg)
	if err != nil {
		slog.Error("日志配置热重载失败，保留原管线", "error", err, "log_file", cfg.Logging.File)
		if cur := currentLoggerManager(); cur != nil {
			return cur.Logger()
		}
		// 极端情形（启动期管线从未建立）：退回纯 stdout，至少不让日志消失。
		return initLoggerStdoutOnly(cfg)
	}
	return logger
}

// initLoggerStdoutOnly 是**兜底**纯 stdout logger（不接管全局管线）：仅在启动期
// 管线构建失败且无既有管线可保留时使用（生产路径见 initLogger 的失败分支），
// 以及日志相关用例需要「不写文件」的独立 logger 时使用。
func initLoggerStdoutOnly(cfg *server.Config) *slog.Logger {
	opts := &slog.HandlerOptions{Level: logging.ParseLevel(cfg.Logging.Level)}
	var h slog.Handler
	if logging.NormalizeFormat(cfg.Logging.Format) == logging.FormatJSON {
		h = slog.NewJSONHandler(os.Stdout, opts)
	} else {
		h = slog.NewTextHandler(os.Stdout, opts)
	}
	logger := slog.New(h)
	slog.SetDefault(logger)
	return logger
}

func levelString(s string) string { return logging.NormalizeLevel(s) }

func formatString(s string) string { return logging.NormalizeFormat(s) }

// xferMetricsProvider 是传输层扩展指标提供者（go.work 联动 ext/ws + ext/quic）。
type xferMetricsProvider struct{}

// XferMetrics 返回 WS/QUIC 连接级统计快照（/metrics 聚合）。
func (xferMetricsProvider) XferMetrics() metrics.XferMetrics {
	return metrics.XferMetrics{
		WS:   wsMetricsOf(wsxfer.Metrics()),
		QUIC: quicMetricsOf(quic.Metrics()),
	}
}

// wsMetricsOf / quicMetricsOf 把传输侧统计转成 `/metrics` 用的镜像类型。
//
// 2026-12-09 收敛：三者在 xfer 层已是**同一个类型**（`xfer.ConnMetrics`）的别名，
// 手工逐字段拷贝不再需要 —— 直接一次类型转换（字段不可能漏拷）。
func wsMetricsOf(m wsxfer.WSMetrics) metrics.XferConnMetrics { return metrics.XferConnMetrics(m) }

func quicMetricsOf(m quic.QUICMetrics) metrics.XferConnMetrics { return metrics.XferConnMetrics(m) }

// runServerRuntime 汇总服务端装配期的运行时状态。cleanups 按「注册顺序」收集，
// runTeardown 逆序执行（对应原 runServer 内按出现顺序注册、LIFO 执行的 defer 链，
// 保证析构顺序与重构前一致）。
type runServerRuntime struct {
	//nolint:containedctx // S8242 已评估：长期驻留装配/测试底座生命周期 ctx，非请求作用域——与下行 NOSONAR 双抑制
	ctx          context.Context // NOSONAR: S8242 — 长期驻留结构体持有 ctx（装配/测试底座生命周期），非请求作用域
	cfg          *server.Config
	logger       *slog.Logger
	mux          *http.ServeMux
	credRing     *accesskey.Ring
	credStore    accesskey.CredentialStorer
	tracer       telemetry.Tracer
	routeTable   *hub.MeshRouteTable
	persist      *hub.Persister
	restoredMsgs []hub.MessageSnap
	restoredSnap *hub.Snapshot
	hubDHT       hub.DHT
	fedClient    *hub.FederationClient
	cloudDial    func(ctx context.Context, addr string) (net.Conn, error)
	writeGuard   *leader.WriteGuard
	h            *server.Handlers
	// issueCenter 是**待处理事项中枢**（用户裁定 2026-11-10）：登记「引擎无法自主决策 / 需重试」
	// 的存储问题（如改名后旧目录 meta 删除失败、dir_id 不在索引）。持有于 runtime ⇒
	// 启动扫描、定期重试与 API/Web UI 共享**同一份**账本。
	issueCenter *issues.Center
	cleanups    []func()
}

// addCleanup 按注册顺序追加一条析构闭包（nil 跳过）。
func (rt *runServerRuntime) addCleanup(fn func()) {
	if fn != nil {
		rt.cleanups = append(rt.cleanups, fn)
	}
}

// runTeardown 逆序执行全部已注册的析构闭包（模拟 defer LIFO）。
func (rt *runServerRuntime) runTeardown() {
	for _, v := range slices.Backward(rt.cleanups) {
		v()
	}
}

// runServerMain 完成服务端装配并启动 HTTP 服务的调度入口（runServer 的委托目标）。
func runServerMain(cmd *cobra.Command, args []string) error {
	cfg, err := buildServerConfig(cmd)
	if err != nil {
		return err
	}
	cfgPtr.Store(cfg)
	// 存储根进程排他锁：防止同一存储根被两个服务实例并发写（离线备份/迁移依赖此锁判定服务已停止）。
	// 优雅重启时子进程接管父进程继承的锁 fd；正常退出时 release 关闭本端 fd 即释放锁。
	procLock, lerr := acquireServerProcessLock(cfg.StorageRoot)
	if lerr != nil {
		return fmt.Errorf("获取存储根进程锁失败: %w", lerr)
	}
	setActiveProcessLock(procLock)
	defer func() {
		setActiveProcessLock(nil)
		if rerr := procLock.Release(); rerr != nil {
			slog.Warn("释放存储根进程锁失败", "error", rerr)
		}
	}()
	// 启动期日志管线：失败 ⇒ 拒绝启动（fail-closed；见 initLoggerStrict）。
	logger, logErr := initLoggerStrict(cfg)
	if logErr != nil {
		return logErr
	}
	reportUICachePoolsOverlay(logger)
	slog.Info("config loaded", "path", cfgFile,
		"log_level", levelString(cfg.Logging.Level), "log_format", formatString(cfg.Logging.Format),
		"log_file", cfg.Logging.File, "log_max_size", int64(cfg.Logging.MaxSize), "log_max_archives", cfg.Logging.MaxArchives)
	warnStaleLoggingKeys()
	reportPlaintextExposure(logger, cfg)

	ctx, cancel := context.WithCancel(context.Background())
	// 日志文件 sink 在进程退出前关闭（幂等；与装配失败的提前返回共用同一 Once）。
	defer closeLoggerManager()
	rt := &runServerRuntime{ctx: ctx, cfg: cfg, logger: logger, mux: http.NewServeMux()}
	// 注意 defer 顺序（LIFO）：日志 sink 注册最早（最后关闭）；先 teardown 后 cancel 注册
	// ⇒ 退出/装配失败时**先 cancel** 根 ctx（通知后台恢复/周期任务退出），再执行
	// runTeardown（等待后台恢复收敛并关闭 Set/Handlers），最后关闭日志文件。
	defer rt.runTeardown()
	defer cancel()
	if err := rt.assemble(); err != nil {
		return err
	}
	return rt.boot(cancel)
}

// assemble 依次完成装配段：协议盐 → 凭据 Ring → telemetry → hub → 云端出口 →
// 集群写面 → handlers/mux。各段把析构闭包按「注册顺序」收集进 rt.cleanups。
func (rt *runServerRuntime) assemble() error {
	if err := rt.setupProtocolSalt(); err != nil {
		return err
	}
	if err := rt.setupCredentials(); err != nil {
		return err
	}
	if err := rt.setupTelemetry(); err != nil {
		return err
	}
	if err := rt.setupHub(); err != nil {
		return err
	}
	if err := rt.setupCloudExit(); err != nil {
		return err
	}
	if err := rt.setupClusterWriteGuard(); err != nil {
		return err
	}
	return rt.setupServerCore()
}

// setupProtocolSalt 装配协议盐（防协议指纹识别）：配置 protocol_salt_key → 派生替换域分离盐。
func (rt *runServerRuntime) setupProtocolSalt() error {
	cfg := rt.cfg
	// 协议盐自定义（防协议指纹识别）：配置 protocol_salt_key → 派生替换域分离盐。
	// ⚠️ 与客户端/stealth 使用相同 key 才能握手（ECDH 会话密钥派生一致）。
	if cfg.ProtocolSaltKey != "" {
		if sk, derr := hex.DecodeString(cfg.ProtocolSaltKey); derr == nil && len(sk) == 32 {
			tunnel.SetProtocolSalts(tunnel.DeriveProtocolSalts(sk))
		} else {
			return fmt.Errorf("protocol_salt_key 应为 64 hex（32B 密钥）")
		}
	}
	return nil
}

// setupCredentials 装配 SproxySig 凭据 Ring（store 化）。U3 零凭据启动——
// store 为空不生成 anonymous 凭据，系统以零凭据等 register 公开端点接入首个 admin。
func (rt *runServerRuntime) setupCredentials() error {
	credRing, credStore, err := credentials.BootstrapServerCredentials(rt.cfg, slog.Default())
	if err != nil {
		return fmt.Errorf("装配凭据 Ring 失败: %w", err)
	}
	rt.credRing = credRing
	rt.credStore = credStore
	return nil
}

// setupTelemetry 装配 OTel tracer provider（enabled=false 时返回 nil tracer，零回归）。
func (rt *runServerRuntime) setupTelemetry() error {
	cfg, logger := rt.cfg, rt.logger
	var tracer telemetry.Tracer // nil = 关闭（默认）
	if cfg.Telemetry.Enabled {
		tp, terr := oteltracing.NewProvider(
			oteltracing.WithSampleRatio(cfg.Telemetry.SampleRatio),
			oteltracing.WithOTLPEndpoint(cfg.Telemetry.OTLPEndpoint),
		)
		if terr != nil {
			return fmt.Errorf("初始化 telemetry provider 失败: %w", terr)
		}
		// 停服时冲刷并关闭 TracerProvider（幂等）。
		rt.addCleanup(func() {
			if cerr := tp.Shutdown(context.Background()); cerr != nil {
				logger.Warn("telemetry provider 关停失败", "error", cerr)
			}
		})
		tracer = tp.Tracer("sproxy")
		logger.Info("telemetry 已启用", "sample_ratio", cfg.Telemetry.SampleRatio, "otlp_endpoint", cfg.Telemetry.OTLPEndpoint)
	}
	rt.tracer = tracer
	return nil
}

// setupHub 装配 Hub 中继：MeshRouteTable + HubServer + 各传输（ws/tcp/quic/grpc），
// 并把对应析构闭包按「注册顺序」收进 rt.cleanups。
func (rt *runServerRuntime) setupHub() error {
	cfg, logger := rt.cfg, rt.logger
	if !cfg.Hub.Enabled {
		return nil
	}
	rt.routeTable = hub.NewMeshRouteTable()
	logger.Info("Hub 中继模式已启用", "node_id", cfg.Hub.NodeID)

	if err := rt.setupHubPersistence(); err != nil {
		return err
	}
	// 节点注册准入：SproxySig AccessKey + HMAC proof（共享 token 已废除）。
	// hub 与 HTTP 面共用同一个凭据 Ring（credRing，单一事实源）。
	hubSrv := hub.NewHubServer(rt.routeTable, hub.NewAuthenticator(rt.credRing), logger.With("component", "hub"), cfg.Hub.MaxConnections)
	rt.setupHubAllocator(hubSrv)

	hubDHT, dhtCleanup, err := rt.setupHubDHT(hubSrv)
	if err != nil {
		return err
	}
	rt.hubDHT = hubDHT
	rt.addCleanup(dhtCleanup)

	fedClient, fedCleanup, err := rt.setupHubFederation()
	if err != nil {
		return err
	}
	rt.fedClient = fedClient
	rt.addCleanup(fedCleanup)

	if err = rt.setupHubWSTransport(hubSrv); err != nil {
		return err
	}
	tcpCleanup, err := rt.setupHubTCPTransport(hubSrv)
	if err != nil {
		return err
	}
	rt.addCleanup(tcpCleanup)
	quicCleanup, err := rt.setupHubQUICTransport(hubSrv)
	if err != nil {
		return err
	}
	rt.addCleanup(quicCleanup)
	grpcCleanup, err := rt.setupHubGRPCTransport(hubSrv)
	if err != nil {
		return err
	}
	rt.addCleanup(grpcCleanup)
	return nil
}

// setupHubPersistence 加载 hub 状态持久化快照（缺失/损坏按空状态启动）。
func (rt *runServerRuntime) setupHubPersistence() error {
	cfg, logger := rt.cfg, rt.logger
	if cfg.Hub.PersistFile == "" {
		return nil
	}
	persist := hub.NewPersister(cfg.Hub.PersistFile)
	if snap, err := persist.Load(); err != nil {
		return fmt.Errorf("读取 hub 持久化文件失败: %w", err)
	} else if snap != nil {
		hub.RestoreFromSnapshot(rt.routeTable, snap)
		rt.restoredMsgs = snap.Messages
		rt.restoredSnap = snap
		if len(snap.Nodes) > 0 || len(snap.Messages) > 0 {
			logger.Info("hub 状态已从持久化恢复", "file", cfg.Hub.PersistFile, "nodes", len(snap.Nodes), "messages", len(snap.Messages))
		}
	}
	rt.persist = persist
	return nil
}

// setupHubAllocator 装配虚拟 IP 分配器并按持久化快照重建分配表。
func (rt *runServerRuntime) setupHubAllocator(hubSrv *hub.HubServer) {
	cfg, logger, restoredSnap := rt.cfg, rt.logger, rt.restoredSnap
	// 虚拟 IP 分配：按 hub.virtual_subnet 配置的子网构建分配器（默认 CGNAT
	// 100.64.0.0/10，config.Validate 已保证 IPv4）。
	if prefix, perr := netip.ParsePrefix(cfg.Hub.VirtualSubnet); perr == nil {
		if prefix.Addr().Is4() {
			hubSrv.SetAllocator(hub.NewHubAllocator(prefix))
		} else {
			logger.Warn("hub.virtual_subnet 非 IPv4，使用默认子网", "virtual_subnet", cfg.Hub.VirtualSubnet)
		}
	} else {
		logger.Warn("hub.virtual_subnet 非法，使用默认子网", "virtual_subnet", cfg.Hub.VirtualSubnet, "error", perr)
	}
	if restoredSnap != nil {
		if perr := hub.PreloadAllocator(hubSrv.Allocator(), restoredSnap); perr != nil {
			logger.Error("虚拟 IP 分配表快照重建冲突（冲突条目不保留；对应节点重启后可能拿到新虚拟 IP）", "error", perr)
		}
	}
}

// setupHubDHT 装配 Kademlia DHT 发现表（hub.dht: kad）。未启用时返回 (nil,nil,nil)。
func (rt *runServerRuntime) setupHubDHT(hubSrv *hub.HubServer) (hub.DHT, func(), error) {
	cfg, logger := rt.cfg, rt.logger
	if cfg.Hub.DHT != "kad" {
		return nil, nil, nil
	}
	dhtNodeID := cfg.Hub.NodeID
	if dhtNodeID == "" {
		dhtNodeID = "hub-dht"
	}
	kadDHT := kad.NewDHT(dhtNodeID, nil, logger.With("component", "dht"))
	if cfg.Hub.DHTPersistFile != "" {
		if perr := kadDHT.EnablePersistence(cfg.Hub.DHTPersistFile); perr != nil {
			return nil, nil, fmt.Errorf("初始化 kad DHT 持久化失败: %w", perr)
		}
		logger.Info("kad DHT k-bucket 持久化已启用", "file", cfg.Hub.DHTPersistFile)
	}
	hub.RegisterDHT("kad", kadDHT, 10)
	hubDHT := hub.DHTRegistry.Active()
	if len(cfg.Hub.DHTSeeds) > 0 {
		logger.Warn("hub.dht_seeds 预留（多 hub DHT 组网未实现），暂不引导", "seeds", cfg.Hub.DHTSeeds)
	}
	hubSrv.SetDHT(hubDHT)
	logger.Info("Hub DHT 已启用", "impl", "kad", "node_id", dhtNodeID)
	return hubDHT, func() {
		if cerr := hubDHT.Close(); cerr != nil {
			logger.Error("kad DHT 关停 flush 失败", "err", cerr)
		}
	}, nil
}

// setupHubFederation 装配 hub 联邦（hub-to-hub peering）。未启用时返回 (nil,nil,nil)。
func (rt *runServerRuntime) setupHubFederation() (*hub.FederationClient, func(), error) {
	ctx, cfg, logger := rt.ctx, rt.cfg, rt.logger
	if !cfg.Hub.Federation.Enabled {
		return nil, nil, nil
	}
	peers := make([]hub.FederationPeer, 0, len(cfg.Hub.Federation.Peers))
	for _, p := range cfg.Hub.Federation.Peers {
		// **类型转换而不是逐字段拷贝**：两侧字段名/顺序/类型必须完全一致，任何一侧漂移
		// 都会变成编译错误（此前 7 个字段手工抄写，加字段时另一侧静默丢配置）。
		peers = append(peers, hub.FederationPeer(p))
	}
	fedClient, ferr := hub.NewFederationClientWithPersist(peers, cfg.Hub.Federation.Interval, cfg.Hub.Federation.Timeout, logger.With("component", "hub_federation"), cfg.Hub.Federation.PersistFile)
	if ferr != nil {
		return nil, nil, fmt.Errorf("初始化 hub 联邦客户端: %w", ferr)
	}
	fedClient.Start(ctx)
	logger.Info("Hub 联邦已启用", "peers", len(cfg.Hub.Federation.Peers), "interval", cfg.Hub.Federation.Interval, "persist_file", cfg.Hub.Federation.PersistFile)
	return fedClient, func() { fedClient.Close() }, nil
}

// setupHubWSTransport 挂载 WebSocket 升级端点并启动 accept 循环。未启用时 no-op。
func (rt *runServerRuntime) setupHubWSTransport(hubSrv *hub.HubServer) error {
	ctx, cfg, logger, mux := rt.ctx, rt.cfg, rt.logger, rt.mux
	if !cfg.Hub.Transports.WS.Enabled {
		return nil
	}
	wsPath := cfg.Hub.Transports.WS.Path
	if wsPath == "" {
		wsPath = "/ws"
	}
	if !strings.HasPrefix(wsPath, "/") {
		wsPath = "/" + wsPath
	}
	if wsPath != "/ws" {
		logger.Info("WS 升级路径已自定义（形态对齐）", "path", wsPath)
	}
	hubNode := wsxfer.NewHandlerNode(wsxfer.WithUpgradeHeader(cfg.Hub.Transports.WS.UpgradeHeader))
	hubNode.AddToMux(mux, wsPath)
	go func() {
		for {
			conn, aerr := hubNode.Accept(ctx)
			if aerr != nil {
				return
			}
			if !hubSrv.TryHandleConn(ctx, conn) {
				logger.Warn("Hub 连接数达到上限，拒绝新连接", "max", cfg.Hub.MaxConnections)
				_ = conn.Close()
				continue
			}
		}
	}()
	return nil
}

// setupHubTCPTransport 启动裸 TCP 中继（同步绑定，绑定失败 fail-fast）。未启用时 no-op。
func (rt *runServerRuntime) setupHubTCPTransport(hubSrv *hub.HubServer) (func(), error) {
	ctx, cfg, logger := rt.ctx, rt.cfg, rt.logger
	if !cfg.Hub.Transports.TCP.Enabled {
		return nil, nil
	}
	tcpListen := cfg.Hub.Transports.TCP.Listen
	if tcpListen == "" {
		tcpListen = server.DefaultHubTCPListen
	}
	tcpLn, lerr := hubSrv.ListenTCP(ctx, tcpListen)
	if lerr != nil {
		return nil, fmt.Errorf("hub TCP 中继监听失败: %w", lerr)
	}
	go func() {
		if aerr := hubSrv.AcceptTCP(ctx, tcpLn); aerr != nil && ctx.Err() == nil {
			logger.Error("Hub TCP 中继 accept 退出", "addr", tcpListen, "error", aerr)
		}
	}()
	logger.Info("Hub TCP 中继已启用", "addr", tcpListen)
	return func() { _ = tcpLn.Close() }, nil
}

// setupHubQUICTransport 启动 QUIC 中继（裸 UDP listener）。未启用时 no-op。
func (rt *runServerRuntime) setupHubQUICTransport(hubSrv *hub.HubServer) (func(), error) {
	ctx, cfg, logger := rt.ctx, rt.cfg, rt.logger
	if !cfg.Hub.Transports.QUIC.Enabled {
		return nil, nil
	}
	quicListen := cfg.Hub.Transports.QUIC.Listen
	if quicListen == "" {
		quicListen = server.DefaultHubQUICListen
	}
	quicTP := xfer.Get("quic")
	if quicTP == nil {
		return nil, fmt.Errorf("quic 传输层未注册（装配引入 ext/quic 触发 init 注册）")
	}
	qln, qerr := quicTP.Listen(ctx, quicListen)
	if qerr != nil {
		return nil, fmt.Errorf("hub QUIC 中继监听失败: %w", qerr)
	}
	go func() {
		if aerr := hubSrv.AcceptTCP(ctx, qln); aerr != nil && ctx.Err() == nil {
			logger.Error("Hub QUIC 中继 accept 退出", "addr", quicListen, "error", aerr)
		}
	}()
	logger.Info("Hub QUIC 中继已启用", "addr", quicListen)
	return func() { _ = qln.Close() }, nil
}

// setupHubGRPCTransport 启动 gRPC 传输（HTTP/2 形态）。未启用时 no-op。
func (rt *runServerRuntime) setupHubGRPCTransport(hubSrv *hub.HubServer) (func(), error) {
	ctx, cfg, logger := rt.ctx, rt.cfg, rt.logger
	if !cfg.Hub.Transports.GRPC.Enabled {
		return nil, nil
	}
	grpcListen := cfg.Hub.Transports.GRPC.Listen
	if grpcListen == "" {
		grpcListen = server.DefaultHubGRPCListen
	}
	grpcTP := xfer.Get("grpc")
	if grpcTP == nil {
		return nil, fmt.Errorf("grpc 传输层未注册（装配引入 ext/grpc 触发 init 注册）")
	}
	gln, gerr := grpcTP.Listen(ctx, grpcListen)
	if gerr != nil {
		return nil, fmt.Errorf("hub gRPC 中继监听失败: %w", gerr)
	}
	go func() {
		if aerr := hubSrv.AcceptTCP(ctx, gln); aerr != nil && ctx.Err() == nil {
			logger.Error("Hub gRPC 中继 accept 退出", "addr", grpcListen, "error", aerr)
		}
	}()
	logger.Info("Hub gRPC 中继已启用", "addr", grpcListen)
	return func() { _ = gln.Close() }, nil
}

// setupCloudExit 装配云端下载经 mesh 出口的拨号函数（失败回落本地直连下载）。
func (rt *runServerRuntime) setupCloudExit() error {
	cfg, logger := rt.cfg, rt.logger
	if cfg.CloudDownloadExitNode != "" {
		dial, derr := buildCloudExitDial(cfg)
		if derr != nil {
			logger.Warn("cloud_download_exit_node 装配失败，回落本地直连下载", "error", derr)
		} else {
			rt.cloudDial = dial
		}
	}
	return nil
}

// setupClusterWriteGuard 装配集群写面门（LocalLeaderElector + WriteGuard）。
// 未启用（cluster.enabled=false）= nil 零回归（写面全放行）。
func (rt *runServerRuntime) setupClusterWriteGuard() error {
	ctx, cfg, logger := rt.ctx, rt.cfg, rt.logger
	if !cfg.Cluster.Enabled {
		return nil
	}
	stateDir := filepath.Join(filepath.Dir(cfg.StorageRoot), "cluster-state")
	elector := leader.NewLocalLeaderElector(stateDir)
	rt.writeGuard = leader.NewWriteGuard(elector, cfg.Cluster.NodeID, logger)
	if cfg.Cluster.Role == server.ClusterRoleReplica {
		// 只读副本：不竞争主，恒 follower（写面 503）。
		rt.writeGuard.SetLeader(false)
	} else {
		// master：TryAcquire 竞争主（本地 flock 单机恒成功）；失败（锁被占）
		// 启动警告但继续（装配期 fail-open——运行期 Authorize 按 isLeader 拒）。
		ctx2, cancel2 := context.WithTimeout(ctx, 5*time.Second)
		ok, err := elector.TryAcquire(ctx2, cfg.Cluster.NodeID, 30*time.Second)
		cancel2()
		switch {
		case err != nil:
			logger.Warn("leader 获取失败，回落 follower（写面 503）", "error", err)
		case !ok:
			logger.Warn("leader 已被其他节点持有，本节点为 follower（写面 503）")
		default:
			rt.writeGuard.SetLeader(true)
		}
	}
	return nil
}

// setupServerCore 完成 RegisterRoutes 与全部 handler 级装配（StateStore/AI/集群注册表/
// xfer/远端读写面/mesh node 角色/文件同步），并把对应析构闭包按「注册顺序」收进 rt.cleanups。
// registerMetaAuditTask 注册周期元数据审计（interval<=0 ⇒ 不注册）。
//
// 把「分块在远端丢失」这类只能手动发现的问题变成周期自动检测 + 事项；
// 失败只告警，不影响启动（审计是运维能力，不该阻断服务）。
func (rt *runServerRuntime) registerMetaAuditTask(h *server.Handlers, interval time.Duration, logger *slog.Logger) {
	if err := h.RegisterMetaAuditTask(interval); err != nil {
		logger.Warn("注册周期元数据审计任务失败（不影响启动）", "error", err.Error())
		return
	}
	if interval > 0 {
		logger.Info("周期元数据审计已启用", "interval", interval.String())
	}
}

func (rt *runServerRuntime) setupServerCore() error {
	ctx, cfg, logger := rt.ctx, rt.cfg, rt.logger
	// secret 加密卷后端类型注册：必须早于 RegisterRoutes → assembleVolumes（config 声明
	// `type: secretdata/secrets` 卷时 assembleVolumes 会对它们调用 registry.NewBackend，
	// 未注册即「未注册后端」启动 panic）。与 sync 开关解耦（Imp-1 装配门控修复：默认配置
	// sync 关闭时 secret 后端不再不可达）。
	// **待处理事项中枢**（用户裁定 2026-11-10）：登记「引擎无法自主决策 / 需重试」的存储问题
	// （典型：改名后旧目录 meta 删除失败 ⇒ 容器内两个 dir-meta、dir_id 不在索引），供人工在
	// Web UI 查看与处理，并由调度器定期重试。账本落 <storage_root>/meta/state/issues.json。
	//
	// 注意：IssueCenter 必须在 secret 后端**注册之前**创建，因为注册即注入（否则上报是 no-op）。
	issueCenter := issues.NewIssueCenterWith(issues.DefaultIssuesStorePath(cfg.StorageRoot), issues.Tuning{
		TickBudget:  cfg.Issues.TickBudget,
		ItemTimeout: cfg.Issues.ItemTimeout,
		MaxAttempts: cfg.Issues.MaxAttempts,
	})
	rt.issueCenter = issueCenter
	// 「blob md5 未收敛」待复查接线：**必须在卷后端类型注册/卷装配之前**建立，
	// 否则 baidupcs 后端构造时读到的接线器仍为 nil（能力静默关闭）。
	setupBaidupcsReconcileWiring(issueCenter)
	registerSecretVolumeBackendsWith(issueCenter)
	// **卷后端类型必须早于 assembleVolumes 注册**（缺陷修复，2026-10-21）：
	// baidupcs/webdav/sftp/ftp/s3 的类型与建卷 schema 此前在 `setupSyncVolumeBackends`
	// （RegisterRoutes **之后**）才注册 ⇒ config 里静态声明 `type: baidupcs` 等外部卷时，
	// `assembleVolumes → registry.NewBackend` 报「未注册后端」并 startup fail（用户实测：
	// 只能运行期建卷绕过）。类型注册不依赖 sync 装配（baidupcs 默认工厂是
	// `baidupcs.DefaultFactory()`），故全部前移；sync 侧 FS 工厂接线仍在 setupSync。
	registerVolumeBackendTypes()
	// 封装处理层（wrapper）注册：必须在 enclosure.Parse 之前（RegisterRoutes →
	// assembleVolumes 内解析声明；未注册的 wrapper 判 ErrUnknownWrapper = boot fail）。
	registerEnclosureWrappersWith(issueCenter)
	// 封装卷的推迟装配不需要「按类型标记」：装配层按**声明**判据（enclosure.IsDeclared：
	// 显式 type: enclosure 或 wrapper 类型 + extra.source）跳过 registry.NewBackend，
	// 卷集就绪后由 enclosure.AttachAll 补装。
	h := server.RegisterRoutes(ctx, server.RegisterRoutesOpts{
		Mux:    rt.mux,
		CfgPtr: &cfgPtr,
		// QuotaWaitTimeout：**仅供 e2e 测试**注入短值（生产恒 0 = 30s 语义不变）。
		// 动机（2026-12-02 实测）：`test/` 里断言 507 的用例走 WaitReserve 的「能放下但
		// 当前不够」分支，会**实等满 30s** 才 507（`TestE2E_UploadSubdir507` 单例 39s，其中
		// 30.001s 是这段等待）。e2e 无法传 RegisterRoutesOpts，故开一个显式 env 口子。
		// 语义安全：只接受**小于默认值**（>= DefaultWaitTimeout 时忽略并沿用生产语义），
		// 且必须显式设为 "1" 之外的时长字符串 —— 生产部署不会设置。
		QuotaWaitTimeout:    e2eQuotaWaitOverride(),
		CloudExitDial:       rt.cloudDial,
		WriteGuard:          rt.writeGuard,
		Version:             Version,
		BuildAt:             BuildAt,
		Logger:              logger,
		LogManager:          currentLogManager(),
		RouteTable:          rt.routeTable,
		HubPersist:          rt.persist,
		HubRestoredMessages: rt.restoredMsgs,
		Tracer:              rt.tracer,
		CredentialRing:      rt.credRing,
		CredentialStore:     rt.credStore,
		XferMetrics:         xferMetricsProvider{},
		// 通用 URL 解析接口（/api/resolve）：注入下载器注册表（含 pikpak 分享解析
		// 扩展——registerPikpakDownloader 在其内注册；未注册 pikpak 时回落通用结果）。
		URLResolver: downloader.DefaultRegistry,
	})
	rt.h = h
	// secretdata 窗口缓存池解析器：池已由 RegisterRoutes 装配完毕（Open → Rebuild →
	// 淘汰 worker）；后端工厂/封装 wrapper 在**卷补装**期（本行之后）按名取池。
	// 决策在装配层（legacyWindowPoolName）：密文目标卷已开缓存 ⇒ 不单独缓存（避免双份落盘）。
	setSecretdataCachePoolResolver(secretdataPoolResolverFor(cfg, h))
	// secret 加密卷装配（无条件，与 sync 开关解耦——Imp-1）。**四步装配序**（2026-10-15 修复
	// 声明顺序限制，详见 cmd/sproxy/secret_register.go 文件内「装配序」注释）：
	//   ① Store 已装配卷集（供 secretdata 工厂与封装 wrapper 懒解析密钥）；
	//   ② 先行补装「不依赖封装声明卷」的 config 声明 secretdata 卷（封装卷的源可能是它们）；
	//   ③ 封装声明卷补装（enclosure/secrets 嵌套链由此装配）；
	//   ④ 后置补装「secret_url 指向封装声明卷」的 config 声明 secretdata 卷。
	// 旧序（②④合一且整体早于 ③）令「config 同时声明嵌套 secrets 卷 + 引用它的 secretdata 卷」
	// 必然 boot fail（密钥解析时源卷后端尚未装配）。
	// 任一步失败即 boot fail（fail-closed，I1）：错误**仅**来自配置声明的加密/封装卷补装失败
	// （operator 显式声明的加密封装不得静默消失——与本地卷 load failure 同层）。
	if err := storeSecretDataSet(h.Volumes()); err != nil {
		return fmt.Errorf(errFmtSecretAssembly, err)
	}
	if err := attachSecretdataVolumes(ctx, h.Volumes(), cfg.StorageRoot, logger, secretdataRefsIndependent); err != nil {
		return fmt.Errorf(errFmtSecretAssembly, err)
	}
	// 封装卷后端补装（推迟装配，master 底座）：set 已就绪 → 按声明拓扑序构造 wrapper 后端
	// 并挂回，源视图直接持有源 FS（封印注入在 assembleVolumes 阶段已完成，这里只做特权
	// 读写视图）。失败即 boot fail（fail-closed）：operator 显式声明的封装卷不得静默消失。
	if err := enclosure.AttachAll(ctx, h.Volumes(), logger, enclosure.AttachOptions{}); err != nil {
		return fmt.Errorf("封装卷装配失败（配置声明的封装卷补装 boot fail）：%w", err)
	}
	if err := attachSecretdataVolumes(ctx, h.Volumes(), cfg.StorageRoot, logger, secretdataRefsEnclosure); err != nil {
		return fmt.Errorf(errFmtSecretAssembly, err)
	}

	// **启动存储审查**（用户裁定 2026-11-10）：异步、只读、浅层（depth=1）——
	// 「特别是启动时发现残留数据无法自主决策的情况必须能人工感知到问题并接入处理」。
	// 设计约束：绝不用 start-up 阻塞（审查要访问远端后端）⇒ goroutine + 超时；失败只记日志。
	// 同一实现也提供**手动触发**入口（POST /api/issues/scan）⇒ 与启动扫描共用一份逻辑。
	scan := func(sctx context.Context) issues.ScanStats {
		return issueCenter.ScanVolumesOnce(sctx, issues.ScanTargetsFromSet(h.Volumes()), 1)
	}
	go func() {
		sctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		st := scan(sctx)
		logger.Info("启动存储审查完成（差异已登记为待处理事项）",
			"volumes", st.Volumes, "skipped", st.Skipped, "nodes", st.Nodes, "reported", st.Reported)
	}()
	// 把中枢与扫描实现交给 HTTP 面（/api/issues 列表/详情/人工解决/手动扫描）。
	h.SetIssueCenter(issueCenter, scan)
	// 云端下载失败 → 事项中心（2026-11-21）：失败任务此前只留日志且很快被清理，
	// 用户既看不到也无从重试。注入后：失败按类别自动退避重试，达上限转人工。
	h.SetCloudTaskFailureObserver()

	// **定期重试**（用户裁定 2026-11-10：「后续定期重试处理，最终必须成功」）：
	// 执行器把领域侧修复能力（当前：清理非权威目录 meta）按事项类型分流；未覆盖的类型由
	// Manager 转 needs_human（绝不静默跳过）。调度器未装配时注册为 no-op（零回归）。
	issuesExecs := issues.NewIssuesExecutors(issues.ExecutorDeps{
		// 取修复目标经统一卷视图直接断言装饰后的 FS（不再直连后端 FS 视图，也不再解包，见 R27）。
		Resolve: issues.CleanupTargetResolver(h.Volumes()),
		Log:     logger,
		// 「blob md5 未收敛」重试：**迟绑定**读接线器（此时已建立）——
		// 副本由接线器按 (volume, rel) 反查，避免事项携带随机路径导致 ID 不稳定。
		ReconcileBlobMD5: func(ctx context.Context, volume, rel string) error {
			return reconcileWiring.retry(ctx, volume, rel)
		},
		// 「删除残留 blob」（KindBlobCleanupFailed）：按卷原生 FS 删指定物理 blob 路径
		// （secretdata 上报的是容器内 blob，不是逻辑 rel ⇒ 必须 Innermost）。
		DeleteBlob: issues.BlobCleanupDeleter(h.Volumes()),
		// 「写入时远端不可见」待复核（KindBlobPendingVerify）重试（见 reverifyPendingBlob）。
		ReverifyPendingBlob: reverifyPendingBlob(h.Volumes()),
		// 「缺失数据分块」（KindBlobChunkMissing）：配置了 `repair_auto_backup_dir` 且卷支持
		// parity 自愈时自动修复（否则事项保持 needs_human，见 metaaudit 的 retryable 判定）。
		RepairChunkMissing: chunkRepairExecutor(h, cfgPtr.Load),
		// 「索引外 meta」（KindBlobStrayMeta）：**只做 dry-run 预检**，把候选数与执行命令写进事项原因。
		// 真删是不可逆的数据动作 ⇒ 必须运维显式执行 `sclient volume reclaim-stray`。
		PreviewStrayMetaReclaim: func(ctx context.Context, volume string) (string, error) {
			return metaaudit.PreviewStrayMetaReclaim(ctx, h.Volumes(), volume)
		},
		// 「云端下载失败」（KindCloudDownloadFailed）：按转存目标 (卷, rel) 定位任务并重试，
		// 与人工 `cloud-download retry --transfer-path` 同一内核（2026-11-21）。
		RetryCloudDownload: h.RetryCloudDownload,
	})
	if rerr := h.RegisterIssuesRetryTask(issuesExecs); rerr != nil {
		logger.Warn("注册待处理事项重试任务失败（不影响启动）", "error", rerr.Error())
	}
	// 周期元数据审计（默认关闭；`meta_audit_interval` > 0 才注册）。
	// 抽成独立方法：`setupServerCore` 的认知复杂度已在门禁红线（gocognit 15）附近。
	rt.registerMetaAuditTask(h, cfg.MetaAuditInterval, logger)
	// 「待复查副本」专用配额作用域（方案 A）：h 就绪后注入（见 blob_reconcile_wiring.go
	// 的 pendingReconcileQuotaOwner 说明）。与"用户上传在途"分账 ⇒ 保留期占用受配额约束，
	// 磁盘将满时**不保留**（上传仍成功）。
	reconcileWiring.setStagingQuota(h.StagingQuotaTrackerFor(pendingReconcileQuotaOwner))
	// **启动兜底扫描**：把「本地副本仍在、但事项登记丢失」（进程被强杀 / 持久化写入失败）
	// 的孤儿重新登记为待复查事项 —— 不依赖 issues 持久化是否成功（用户口径：内存为主，
	// WAL/持久化只用于重启恢复，目的是降低"丢问题处理"的风险）。
	if reported, skipped := reconcileWiring.scanAndReport(); reported > 0 || skipped > 0 {
		logger.Info("blob md5 待复查：启动兜底扫描完成",
			"reported", reported, "skipped", skipped)
	}
	// **存量扫描**（2026-12-02，用户要求「用 sproxy 自动修复」）：把**线上早已存在**的
	// md5 不可靠对象登记为事项（它们没有本地副本，无法走上面的 PendingReconcile 链路）。
	// 执行器对这些 key 走 RepairOne（自带读回 → 同名覆盖 → 复验）⇒ 自动收敛。
	// 异步执行：全卷扫描实测 8.5-15 分钟（3 万 blob），**不得阻塞启动**。
	startReconcileUnreliableScan(cfg, h.Volumes(), reconcileWiring, logger)
	// 云端下载下载器注册（cloud 独立于 sync：注册不依赖 SyncManager 装配）。
	// registerPikpakDownloader 内部用 sync.Once 保证只注册一次。
	registerPikpakDownloader(cfg, h.Volumes())
	// 视频关键帧分块注册（video-keyframe 提供者，解析器按环境二选一：ffprobe 优先、
	// go-mp4 兜底；sync.Once 幂等）。注入 fMP4 统计 hook → /metrics 的
	// sproxy_keyframe_fmp4_total（供「是否切 mp4ff」真实场景决策）。
	media.RegisterKeyframeBackends()
	if m := h.Metrics(); m != nil {
		media.SetKeyframeMetricHooks(m.RecordKeyframeFragmented)
	}
	if err := rt.setupStateStore(h); err != nil {
		return err
	}
	// 集群索引同步（设计 §3 / docs/archive/2026-09-24-cluster-index-consistency.md 方案 A-④）：
	// 三个 loop 入口（Watch / resync / AttachIndexSync）此前**完全未接线** ⇒ 集群模式下
	// 各节点索引各自增量、副本 built 后永不重读（索引过期）。未装配 StateStore ⇒ no-op。
	rt.startClusterIndexSync(h)
	rt.setupHubInject(h)
	rt.setupAIIntegrations(h)
	if err := rt.setupClusterNodeRegistry(h); err != nil {
		return err
	}
	// 先停 SyncManager（drain 同步任务）再关 Handlers：析构顺序见 runTeardown（LIFO）。
	rt.addCleanup(func() {
		if err := h.Close(); err != nil {
			slog.Warn(logHandlersCloseErr, "error", err.Error())
		}
	})
	if _, err := startXferListener(ctx, cfg, rt.credRing, h.LocalHandler(), logger); err != nil {
		return err
	}
	if err := rt.setupRemoteListeners(h); err != nil {
		return err
	}
	if err := rt.setupSync(h); err != nil {
		return err
	}
	return nil
}

// startClusterIndexSync 装配集群索引同步（StateStore 未装配 ⇒ no-op，单节点零回归）。
//
// `cluster.index_resync_interval` 语义：0/缺省 = 用默认 5m；**负值 = 显式关闭** resync
// 兜底（与配置校验保持一致：校验只拒绝「负值被当成默认」的歧义，语义见下）。
func (rt *runServerRuntime) startClusterIndexSync(h *server.Handlers) {
	cfg, logger := rt.cfg, rt.logger
	st := h.StateStore()
	if st == nil {
		return // 单节点（未装配 StateStore）⇒ 零回归
	}
	interval := cfg.Cluster.ResyncInterval
	if interval < 0 {
		interval = -1 // 显式关闭：clustercoord.StartClusterIndexSync 内部按 <0 跳过 resync
	} else if interval == 0 {
		interval = 5 * time.Minute
	}
	stop := clustercoord.StartClusterIndexSync(rt.ctx, st, h.FilesService(), interval, logger)
	rt.addCleanup(stop)
	logger.Info("集群索引同步已装配", "resync_interval", interval.String())
}

// setupStateStore 装配 StateStore（cluster.enabled 或 state_store.type != local 时）。
func (rt *runServerRuntime) setupStateStore(h *server.Handlers) error {
	cfg, logger := rt.cfg, rt.logger
	if cfg.Cluster.Enabled || cfg.StateStore.Type != "" && cfg.StateStore.Type != "local" {
		stateDir := cfg.StateStore.Dir
		if stateDir == "" {
			stateDir = filepath.Join(cfg.StorageRoot, "state")
		}
		st, serr := state.NewStateStore(cfg.StateStore.Type, state.StateStoreConfig{
			Type:  cfg.StateStore.Type,
			Dir:   stateDir,
			Mongo: state.MongoConfig{URI: cfg.StateStore.Mongo.URI, Database: cfg.StateStore.Mongo.Database, Collection: cfg.StateStore.Mongo.Collection},
		}, logger)
		if serr != nil {
			return fmt.Errorf("装配 StateStore 失败（集群模式分享/索引必选 StateStore）: %w", serr)
		}
		h.SetStateStore(st)
		logger.Info("分享/索引后端切换 StateStore", "type", cfg.StateStore.Type, "dir", stateDir)
	}
	// 卷设置分区的持久化后端注入（**必须在 SetStateStore 之后**：StateStore 晚于卷装配才可用）。
	// 未装配 StateStore 时传 nil ⇒ 后端把设置分区标记为只读（不静默只改内存）。
	server.AttachVolumeSettingsStores(h)
	return nil
}

// setupHubInject 把 DHT/联邦候选注入 Handlers（/api/hub/nodes 合并候选节点）。
func (rt *runServerRuntime) setupHubInject(h *server.Handlers) {
	if rt.hubDHT != nil {
		h.SetDHT(rt.hubDHT) // /api/hub/nodes 合并 DHT 候选节点（发现源：路由表权威 + DHT 候选）
	}
	if rt.fedClient != nil {
		h.SetFederationClient(rt.fedClient) // /api/hub/nodes 合并联邦候选节点（发现源：+ 联邦候选）
	}
}

// setupAIIntegrations 装配 AI 向量索引 / 洞察 / 隐私 / 事件流水线（各自 enabled=false → 零回归）。
func (rt *runServerRuntime) setupAIIntegrations(h *server.Handlers) {
	cfg, logger := rt.cfg, rt.logger
	if cfg.Notify.AISearch.Enabled {
		vs := files.NewVectorStore(h.InsightCacheDir())
		h.SetVectorStore(vs)
		// `notify.ai_search.topk` 此前只声明、**从未被读取**（2026-12 实测）⇒ 恒走硬编码 10。
		// 这里在装配期注入默认返回条数；请求参数 topk 仍优先覆盖。
		h.SetVectorTopKDefault(cfg.Notify.AISearch.TopK)
	}
	if ai := server.NewAIInsightFromConfig(cfg.Notify.AIInsight, h.InsightCacheDir(), logger); ai != nil {
		// AI 配额（roadmap 11.9-⑦；ai.quota.enabled=false → nil 零回归）。
		ai.SetQuota(server.NewAIQuota(cfg.Notify.AIQuota, logger))
		h.SetAIInsight(ai)
	}
	if cfg.Notify.AIPrivacy.Enabled {
		if pr := server.NewAIPrivacy(true, h.PrivacyRoot(), logger); pr != nil {
			h.SetAIPrivacy(pr)
		}
	}
	if cfg.Notify.AIEvents.Enabled {
		consumer := server.NewAIEventConsumer(h.EventsBus(),
			func(owner, rel, op string) {
				h.RecordAudit(server.BackgroundContext(), server.AuditEvent{
					Action: "ai.events", ObjectType: "file", Object: owner + "/" + rel,
					Result: "enqueued", Detail: op,
				})
			},
			cfg.Notify.AIEvents, logger)
		consumer.Start()
		h.SetAIEventConsumer(consumer)
	}
}

// setupClusterNodeRegistry 装配集群节点注册表（cluster.enabled=false → nil 零回归）。
func (rt *runServerRuntime) setupClusterNodeRegistry(h *server.Handlers) error {
	cfg, logger := rt.cfg, rt.logger
	if !cfg.Cluster.Enabled {
		return nil
	}
	stateDir := filepath.Join(filepath.Dir(cfg.StorageRoot), "cluster-state")
	st := state.NewLocalStateStore(stateDir, logger)
	h.SetNodeRegistry(clustercoord.NewNodeRegistry(st, logger))
	server.NewEventIndexBridge(h.EventsBus(), h.FileService(), logger).Start()
	return nil
}

// setupRemoteListeners 启动跨节点只读/写面 listener，并把关闭闭包收进 rt.cleanups。
func (rt *runServerRuntime) setupRemoteListeners(h *server.Handlers) error {
	ctx, cfg, logger := rt.ctx, rt.cfg, rt.logger
	rrLn, rrErr := server.StartRemoteReadListener(ctx, cfg, h, logger)
	if rrErr != nil {
		return fmt.Errorf("remote_read 启动失败: %w", rrErr)
	}
	if rrLn != nil {
		rt.addCleanup(func() { _ = rrLn.Close() })
	}
	rwLn, rwErr := server.StartRemoteWriteListener(ctx, cfg, h, logger)
	if rwErr != nil {
		return fmt.Errorf("remote_write 启动失败: %w", rwErr)
	}
	if rwLn != nil {
		rt.addCleanup(func() { _ = rwLn.Close() })
	}
	rt.setupMeshRuntimeAndRole(rrLn, rwLn, h)
	return nil
}

// setupMeshRuntimeAndRole 填充跨节点面运行态（listener 实际地址 + node 角色）并装配 B 侧 mesh node 角色。
func (rt *runServerRuntime) setupMeshRuntimeAndRole(rrLn *server.RemoteReadListener, rwLn *server.RemoteWriteListener, h *server.Handlers) {
	ctx, cfg, logger := rt.ctx, rt.cfg, rt.logger
	nodeRoleRunning := &atomic.Bool{}
	readFaceAddr, writeFaceAddr := "", ""
	if rrLn != nil {
		readFaceAddr = rrLn.Addr()
	}
	if rwLn != nil {
		writeFaceAddr = rwLn.Addr()
	}
	h.SetMeshRuntimeInfo(newMeshRuntimeInfoProvider(readFaceAddr, writeFaceAddr, nodeRoleRunning.Load))

	if cfg.Mesh.Node.Enabled {
		readAddr, writeAddr := "", ""
		if rrLn != nil {
			readAddr = rrLn.Addr()
		}
		if rwLn != nil {
			writeAddr = rwLn.Addr()
		}
		var creds *meshHubCreds
		if ak, sk, skeyID, ok := h.SelfCredential(); ok {
			creds = &meshHubCreds{AK: ak, SK: sk, SkeyID: skeyID}
		}
		if startMeshNodeRoleWithCreds(ctx, cfg, readAddr, writeAddr, creds, h.AlertEngine(), logger) {
			nodeRoleRunning.Store(true)
		}
	}
}

// setupSync 装配文件同步 SyncManager（sync.max_concurrent > 0 或 sync_remotes 非空时）。
func (rt *runServerRuntime) setupSync(h *server.Handlers) error {
	cfg, logger := rt.cfg, rt.logger
	if cfg.Sync.MaxConcurrent <= 0 && len(cfg.SyncRemotes) == 0 {
		return nil
	}
	remotes := buildSyncRemotes(cfg)
	exec := syncexec.NewExecutor(h.SyncTenantResolver(), logger.With("component", "sync_exec"))
	// 本地侧 Root 感知（评审 P0）：sync push/pull 的本地 FS 经 storage.Root ⇒ at-rest
	// 透明加解密 + 封印语义（此前裸 LocalFS 会在加密卷上落明文/传密文）。
	exec.TenantRootFS = h.SyncTenantRootFS
	// 记账口径与 TenantRootFS **同源**：本地目标经 NewRootFS 透明加密落盘 ⇒ 逐文件配额
	// 必须按物理字节记（2026-10-16 高风险区审核修复：此前按逻辑 ⇒ owner Scope 少记）。
	exec.TenantPhysSize = h.SyncTenantPhysSize
	exec.SetTenantScopeResolver(h.SyncQuotaScope())
	exec.SetScopeResolver(h.SyncScopeFor())
	// 写保护（用户语义 #6，旁路闭环 2026-10-06）：同步本地写侧（pull/双向）直写默认卷 user
	// 桶，不经 files 域 guard——注入默认卷占用写保护（命中被封装卷占用子目录 → 该文件失败）。
	rt.setupSyncConflictIndex(exec, h, logger)
	setupMeshFSFactory(exec, cfg, h, logger)
	rt.setupSyncVolumeBackends(exec, h, logger)
	uvStore, restore := rt.setupSyncUserStore(h, logger)
	return rt.buildSyncManager(h, remotes, exec, uvStore, restore, logger)
}

// buildSyncRemotes 把 cfg.SyncRemotes 转换为 syncmgr.RemoteConfig 列表。
func buildSyncRemotes(cfg *server.Config) []syncmgr.RemoteConfig {
	remotes := make([]syncmgr.RemoteConfig, 0, len(cfg.SyncRemotes))
	for _, r := range cfg.SyncRemotes {
		remotes = append(remotes, syncmgr.RemoteConfig{
			Name: r.Name, Kind: syncmgr.RemoteKind(r.Kind),
			// direct 组
			URL: r.URL, AccessKey: r.AccessKey, AccessKeySecret: r.AccessKeySecret,
			AccessKeyID: r.AccessKeyID,
			// mesh 组（写批次装配）
			Node: r.Node, Volume: r.Volume, PeerPins: r.PeerPins, Transport: r.Transport,
		})
	}
	return remotes
}

// setupSyncConflictIndex 装配 merge3 冲突索引（失败降级为仅内存标记文件）。
func (rt *runServerRuntime) setupSyncConflictIndex(exec *syncexec.Executor, h *server.Handlers, logger *slog.Logger) {
	cfg := rt.cfg
	conflictIdx, idxErr := syncmgr.NewConflictIndex(filepath.Join(cfg.StorageRoot, "anonymous", "meta", "sync"))
	if idxErr != nil {
		logger.Warn("冲突索引初始化失败（冲突登记降级为仅内存标记文件）", "error", idxErr)
	} else {
		exec.ConflictIndex = conflictIdx
		h.SetConflictIndex(conflictIdx)
	}
}

// registerVolumeBackendTypes 注册**外部卷后端类型**与建卷 schema（幂等；各 Register* 用
// sync.Once 保护）。必须在 `RegisterRoutes → assembleVolumes` **之前**调用：config 静态声明
// 的 `type: baidupcs/webdav/sftp/ftp/s3` 卷在装配期就要经 `registry.NewBackend` 构造
// （缺陷修复，2026-10-21：此前这些注册在 RegisterRoutes 之后 ⇒ 静态声明外部卷启动失败）。
func registerVolumeBackendTypes() {
	registerBaidupcsBackend()
	// **本地卷注册为普通后端**（统一存储卷模型 M1b）：`registry.NewBackend` 从此可统一分派
	// 本地卷（`Type == ""` 归一为 `local`），装配层特例分支（M5）随后删除。
	// 注册 ≠ 用户可创建：建卷 API/表单/预签名面由 `IsUserCreatableBackendType` 排除本地 ✓。
	server.RegisterLocalBackend()
	webdav.RegisterWebDAVBackend()
	sftp.RegisterSFTPBackend()
	ftp.RegisterFTPBackend()
	s3ext.RegisterS3Backend()
	// linked（外部）类型基础建卷 schema（D2）：这些后端未实现 SchemaProvider，登记静态
	// **建卷表单** schema（url/凭据字段）使 Web UI「卷管理」建卷表单可提交（后端自带
	// fail-fast 校验 extra）。与类型注册同步，/api/backends 恒先见类型后有正常表单。
	registerLinkedBackendSchemas()
}

// setupSyncVolumeBackends 装配 V3 插件后端（baidupcs/webdav/sftp/ftp/s3/federated）。
func (rt *runServerRuntime) setupSyncVolumeBackends(exec *syncexec.Executor, h *server.Handlers, logger *slog.Logger) {
	cfg := rt.cfg
	// 注：卷后端**类型**注册已前移到 setupServerCore（`registerVolumeBackendTypes`）——
	// 否则 config 静态声明的外部卷在 assembleVolumes 时「后端未注册」而启动失败。
	// 这里只做 sync 侧接线（需要 syncexec.Executor）。
	setupBaidupcsFSFactory(exec, h.Volumes(), logger.With("component", "baidupcs_sync"), h.StagingQuotaTrackerFor, h.TrustedWrapOptions())
	// 注：secret 加密卷装配已从本函数移出——见 setupServerCore（registerSecretVolumeBackends
	// 早于 RegisterRoutes 注册后端类型 + RegisterRoutes 后无条件按四步装配序补装 config 声明的
	// 加密/封装卷），不再被 setupSync 早退门控（Imp-1 装配门控修复）。
	if hubC, err := newMeshHubClient(cfg, cfg.Mesh.AccessKey, cfg.Mesh.AccessKeySecret, cfg.Mesh.SkeyID); err == nil && hubC != nil {
		// 联邦卷回写（roadmap P2）：写面走独立服务名 volwrite（#494 写面会话）。
		federated.RegisterBackend(remote.NewRelayDialer(hubC, remote.ServiceName),
			remote.WithWriteDialer(remote.NewRelayDialer(hubC, remote.ServiceNameWrite)))
		// **集群出口（2026-10-05 用户裁定凭证下发）**：出口节点装配 type: egress 卷——
		// 访问持有节点真实卷（本端 Ed25519 身份 + 持有指纹 pin）。凭证签发/验签仅
		// 在持有节点本地（cluster.credentials + cluster.credential_sign_key），出口侧
		// 不持有签发 SK（评审 I1：此前传 64-hex 串致装配恒失败，且扩大 SK 泄露面）。
		if id, idErr := server.LoadXferIdentity(cfg); idErr == nil {
			clusvol.RegisterBackend(remote.NewRelayDialer(hubC, remote.ServiceName), id)
		} else {
			// **评审 I8（静默不注册）**：身份加载失败时 egress 后端不注册，随后任何
			// `type: egress` 卷会在装配层以混乱错误失败——显式告警，避免运维把
			// 「无出口能力」当成「未配置出口卷」。
			slog.Error("集群出口装配失败：加载本端 xfer 身份失败（egress 卷后端未注册）",
				"error", idErr)
		}
	}
}

// setupSyncUserStore 装配用户卷 store 并**后台**恢复重启前的用户卷（单卷失败跳过 + 告警）。
//
// 远程加密卷首次/中断恢复扫描可达数分钟，不得阻塞服务启动：同步阶段仅读 store + 标记
// scanning，扫描在后台进行（失败标 disabled）；返回的 done 通道供同步任务恢复等待依赖。
func (rt *runServerRuntime) setupSyncUserStore(h *server.Handlers, logger *slog.Logger) (*uservolume.Store, *userVolumeRestore) {
	cfg := rt.cfg
	var uvMasterKey []byte
	if cfg.CredentialStore.Encrypt {
		if mk, mkErr := credentials.ResolveCredentialMasterKey(cfg); mkErr == nil {
			uvMasterKey = mk
		} else {
			logger.Warn("credential_store.encrypt=true 但解析 master key 失败，用户卷 Extra 保持明文（建议修复配置后重启）", "error", mkErr)
		}
	}
	uvStore := uservolume.New(cfg.StorageRoot, uvMasterKey)
	// store 必须在**恢复之前**注入 Handlers：缓存装饰器在 WrapStorageVolume 内部按卷名
	// 解析用户卷 extra.cache，其卷事实来源就是本 store 的按名索引（见
	// pkg/server/volume_cache_wiring.go 的 volumeInfo）。
	h.SetUserVolumeStore(uvStore)
	restore, rErr := restoreUserVolumesAsync(rt.ctx, h.AuditService, h.Volumes(), uvStore,
		logger.With("component", "user_volumes"), restoreObserver{
			scanning: h.UserVolumeRuntime.MarkScanning,
			failed:   h.UserVolumeRuntime.MarkDisabled,
			ok: func(owner, name string) {
				h.UserVolumeRuntime.Clear(owner, name)
			},
		})
	if rErr != nil {
		logger.Warn("用户卷恢复扫描失败（用户卷功能降级为不可用）", "error", rErr)
	}
	if restore != nil {
		// 退出/装配失败时先 cancel 根 ctx（defer 顺序），teardown 再等后台恢复/重试收敛（上限 30s），
		// 避免关闭 Set/Handlers 与在途扫描竞态。
		rt.addCleanup(func() { restore.waitShutdown(logger) })
	}
	return uvStore, restore
}

// buildSyncManager 构造 SyncManager 并装配配额/告警/用户卷归属校验（析构闭包收进 rt.cleanups）。
//
// restoreGate 是用户卷后台恢复完成信号：已持久化的同步任务（中断重启的 syncing/retrying）
// 等它关闭后再恢复执行，避免用户卷仍在扫描时任务拿不到卷而误判失败。
func (rt *runServerRuntime) buildSyncManager(h *server.Handlers, remotes []syncmgr.RemoteConfig, exec *syncexec.Executor, uvStore *uservolume.Store, restore *userVolumeRestore, logger *slog.Logger) error {
	cfg := rt.cfg
	var recoverGate func(owner, volume string) <-chan struct{}
	if restore != nil {
		recoverGate = restore.wait
	}
	syncMgr := syncmgr.NewManager(syncmgr.ManagerOptions{TenantRoot: h.SyncTenantResolver(), ListTenants: h.SyncTenantList(), Quota: nil, QuotaCat: int(capacity.CategoryUserFiles), Remotes: remotes, Executor: exec, Logger: logger.With("component", "sync"), RecoverGate: recoverGate, Config: &syncmgr.Config{
		MaxConcurrent:  cfg.Sync.MaxConcurrent,
		TaskTTL:        cfg.Sync.TaskTTL,
		MaxRetries:     cfg.Sync.MaxRetries,
		RetryDelay:     cfg.Sync.RetryDelay,
		RetryBackoff:   cfg.Sync.RetryBackoff,
		PerFileReserve: true,
	}})
	syncMgr.SetQuotaResolver(h.SyncQuotaStore())
	// 同步失败告警挂点（roadmap P1 阈值告警）：任务转 failed → 告警引擎（nil = 未启用）。
	if h.AlertEngine() != nil {
		syncMgr.OnTaskFailed = func(taskID, detail string) {
			h.AlertEngine().OnSyncFailed(context.Background(), taskID, detail)
		}
	}
	// 用户卷 owner 归属校验（U4）：remote.volume 是用户卷名时，task.Owner 必须匹配卷.Owner。
	syncMgr.SetUserVolumeOwner(syncUserVolumeOwnerFunc(h.Volumes(), uvStore))
	h.SetSyncMgr(syncMgr)
	rt.addCleanup(syncMgr.Stop)
	return nil
}

// syncUserVolumeOwnerFunc 构造 SyncManager 的用户卷 owner 归属校验闭包。
func syncUserVolumeOwnerFunc(volSet *registry.Set, uvStore *uservolume.Store) func(owner, volumeName string) bool {
	return func(owner, volumeName string) bool {
		// 1. 用户卷：store 有且 Owner == owner → 归属。
		v, gErr := uvStore.Get(owner, volumeName)
		if gErr == nil && v != nil && v.Owner == owner {
			return true
		}
		// 2. 系统盘：Set.External 有，且该卷名**不属于任何用户卷**。
		isUserVol := false
		if allUVs, sErr := uvStore.ScanRestore(); sErr == nil {
			for _, uv := range allUVs {
				if uv.Name == volumeName {
					isUserVol = true
					break
				}
			}
		}
		if !isUserVol && volSet != nil && volSet.ExternalFor("", volumeName) != nil {
			return true
		}
		// 3. 其它（未知卷/跨 owner 用户卷）→ 拒绝（404 防枚举语义）。
		return false
	}
}

// displayBanner 打印启动横幅。
func displayBanner(cfg *server.Config) {
	protocol := "http"
	if cfg.TLS.Enabled {
		protocol = "https"
	}
	displayHost, displayPort, _ := net.SplitHostPort(cfg.Addr)
	if displayHost == "" {
		displayHost = "127.0.0.1"
	}
	fmt.Printf("downserver start at: %s://%s:%s\n", protocol, displayHost, displayPort)
	fmt.Printf("storage root: %s\n", cfg.StorageRoot)
}

// setupMetricsServer 装配独立指标端口（cfg.MetricsPort > 0 时；否则返回 (nil, nil)）。
func (rt *runServerRuntime) setupMetricsServer() (*http.Server, func()) {
	h := rt.h
	if rt.cfg.MetricsPort <= 0 {
		return nil, nil
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, r *http.Request) {
		h.MetricsHandler(w, r)
	})
	ms := &http.Server{
		Addr:              fmt.Sprintf(":%d", rt.cfg.MetricsPort),
		Handler:           h.MetricsAuth(http.Handler(mux)),
		ReadHeaderTimeout: rt.cfg.ServerTimeouts.ReadHeader,
		IdleTimeout:       rt.cfg.ServerTimeouts.Idle,
	}
	go func() {
		slog.Info("独立指标端口启动", "addr", ms.Addr)
		if err := ms.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("独立指标端口退出", "error", err)
		}
	}()
	return ms, func() { ms.Close() }
}

// boot 打印横幅、启动 HTTP 服务与信号处理，并阻塞至优雅停机完成。
func (rt *runServerRuntime) boot(cancel context.CancelFunc) error {
	cfg, logger, h := rt.cfg, rt.logger, rt.h
	displayBanner(cfg)
	srv := createHTTPServer(cfg, h.Handler())
	_, mCleanup := rt.setupMetricsServer()
	rt.addCleanup(mCleanup)
	stopSigCh, shutdownDone := runSignalHandler(cancel, srv, h, logger, cfg)
	rt.addCleanup(func() { close(stopSigCh) })

	if cfg.TLS.Enabled {
		if err := startTLSListener(cfg, srv); err != nil {
			return err
		}
	} else {
		if err := startPlainListener(srv); err != nil {
			return err
		}
	}

	<-shutdownDone
	slog.Info("downserver exit")
	return nil
}

// reverifyInto 在（可能被装饰的）卷视图上执行一次重校验。
//
// ★ 必须沿 `Inner()` **逐层下探**（2026-12-01 实测缺口）：`VolumeView()` 返回的是
// `trusted.Guard/Wrap` → `capacity` → `cache` 等装饰链的**最外层**，而这些装饰器**不实现**
// `ReverifyEntry`（能力只在最内层的 secretdata FS 上）。
// 旧实现直接对最外层做类型断言 ⇒ 断言恒失败 ⇒ 291 条 `blob_pending_verify` 全部报
// 「卷不支持重校验能力（需人工处理）」，attempts 涨到上限（4）却**永远无法收敛**。
//
// 语义：找不到能力 ⇒ **返回错误**（退避重试、达上限转人工，绝不静默成功）；
// 下层错误**原样上抛**（供 `recordFailure` 记入 `last_error`，人工可查）。
func reverifyInto(fsys syncpkg.FS, ctx context.Context, rel string) error {
	leaf := syncpkg.Innermost(fsys)
	rv, ok := leaf.(interface {
		ReverifyEntry(ctx context.Context, rel string) error
	})
	if !ok {
		return fmt.Errorf("卷视图（含装饰链）不支持重校验能力（需人工处理）")
	}
	return rv.ReverifyEntry(ctx, rel)
}

// startReconcileUnreliableScan 异步触发「存量 md5 不可靠」扫描（2026-12-02）。
//
// 抽成独立函数：一是避免 `setupServerCore` 的认知复杂度继续上涨（gocognit 门禁），
// 二是让「扫描是否触发」这件事在日志里**明确可见**（用户要求「确保收敛而非卡死」）。
func startReconcileUnreliableScan(cfg *config.Config, vols *registry.Set,
	wiring *blobReconcileWiring, logger *slog.Logger) {
	prefixes, probs := reconcileScanPresetsWithProblems(cfg, "")
	for _, p := range probs {
		// 配置问题必须可见（2026-12-02 实测坑：配错卷 ⇒ 静默不扫描，用户以为在修）
		logger.Warn("存量 md5 扫描配置无效（该卷不会扫描）", "error", p.Error())
	}
	if len(prefixes) == 0 {
		return // 未配置任何卷的扫描前缀 ⇒ 不扫（不猜卷根）
	}
	go func() {
		sctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
		defer cancel()
		if n := wiring.scanUnreliablePlans(sctx, prefixes); n > 0 {
			logger.Info("存量 blob md5 不可靠：已登记为待复查事项（后台自动修复）", "count", n)
		} else {
			logger.Info("存量 blob md5 扫描完成：未发现不可靠对象")
		}
	}()
}

// reverifyPendingBlob 返回「写入时远端不可见」待复核事项的重试实现
// （`pkg/server/issues` 的 `KindBlobPendingVerify` 执行器，2026-11-17）。
//
// 语义：按卷名取**已装饰**的卷视图（与读/写同一装饰链，R27），断言 `ReverifyEntry` 能力后重校验。
// 未装配卷 / 视图不可用 / 卷不支持该能力 ⇒ **返回错误**（事项退避重试、达上限**转人工** ✗ 绝不静默）。
func reverifyPendingBlob(vols *registry.Set) func(ctx context.Context, volume, rel string) error {
	return func(ctx context.Context, volume, rel string) error {
		fsys, ok := vols.VolumeView(volume, registry.ViewUser)
		if !ok || fsys == nil {
			return fmt.Errorf("卷 %q 的视图不可用（需人工处理）", volume)
		}
		return reverifyInto(fsys, ctx, rel)
	}
}

// e2eQuotaWaitEnv 是「e2e 测试注入配额等待上限」的环境变量名（生产不得设置）。
const e2eQuotaWaitEnv = "SPROXY_E2E_QUOTA_WAIT"

// e2eQuotaWaitOverride 读取 SPROXY_E2E_QUOTA_WAIT（如 "200ms"）。
//
// 仅当解析成功且**严格小于** quota.DefaultWaitTimeout 时生效；其余情况返回 0
// （= 生产语义 30s）。这样即使生产环境误设了该变量，也只能让等待**变短**
// （更早返回 507），不会放松配额语义。
func e2eQuotaWaitOverride() time.Duration {
	raw := strings.TrimSpace(os.Getenv(e2eQuotaWaitEnv))
	if raw == "" {
		return 0
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 || d >= quota.DefaultWaitTimeout {
		return 0
	}
	return d
}

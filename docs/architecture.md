<!--
Copyright 2026 The Cocomhub Authors. All rights reserved.
SPDX-License-Identifier: Apache-2.0
-->

# sproxy 传输层架构

sproxy v2 引入了全新的分层传输架构，在原有的文件服务与加密隧道之上，增加了可插拔传输层
抽象、多路复用能力和中继网络支持。


## HTTP 交互与编排基座（`pkg/pipe` + `pkg/httpc`，2026-11-08）

**问题**：超时、重试退避、受限并发、取消传播这四件事在本仓曾被重复实现数十次
（裸 HTTP 客户端构造 53 处、各写一遍超时字段 90 处、指数退避 ≥5 处、裸 worker 池 10 处），
没有任何一处能统一回答「这个请求会不会卡、能不能取消」。baidupcs 上传「卡 ~90s 且不可取消」
正是把该问题留给第三方库的结果（见 `docs/external-dependencies.md §7.8.1`）。

**分层**：

| 层 | 包 | 职责 | 用法 |
|---|---|---|---|
| L0 | `pkg/pipe` | **纯编排原语**：`Retry`（退避可被 ctx 打断、不可重试错误立即返回）、`RunParts`（受限并发 + 首错取消）、`Env{Sleep}` 注入 | 任何"重试 + 并发 + 取消"场景（HTTP、本地 FS、迁移逐项） |
| L0 | `pkg/httpc` | **HTTP 交互基座**：`New(Options)` → `*Client`（统一超时/重试分类/取消/打点）；`NewHTTPClient(Options)` → 规范 `*http.Client`（**唯一集中构造出口**，满足 R19） | 新代码用 `httpc.New` + `Do`/`DoOpts`/`DoJSON`；只需 client 时用 `NewHTTPClient` |

**语义要点（易踩坑）**：
- `httpc.Options.Timeout` 是**单次尝试**超时（经 ctx 施加，可取消）；`ClientTimeout` 是**底层
  `http.Client.Timeout`**（整体上限，含 body 读取）—— 两者不可混用，迁移存量时用后者保持等价。
- **仅幂等方法（GET/HEAD/OPTIONS）默认可重试**；PUT/DELETE/POST/PATCH 需 `DoOptions{Idempotent:true}`
  显式声明；4xx（非 429）致命；**请求体不可重放 ⇒ fail-fast**（绝不静默发空 body）。
- 单次尝试超时（可重试）与整体取消（不重试）**分开归类**。

**门禁 R57**（`internal/archcheck/http_client_ratchet_test.go`）：裸 `http.Client`/`http.Transport`/
`DefaultTransport` 构造点**只减不增**（基线文件 `http_client_budgets.tsv`）。存量迁移完成后基线已降至
1 行（仅一个"取 `http.DefaultTransport` 的 Clone 基座"类型断言的文本误报）。**新代码请用 `pkg/httpc`**。

**已收敛的重复实现**：`pkg/backup` 的退避重试循环（原自写 100ms×2ⁿ）→ `pipe.Retry`；
`pkg/llmgate`、`pkg/aiembed` 的外部调用 → `httpc.Client`（获 429/5xx 重试 + 取消 + 打点）。

## 上传内核（`pkg/volume/ext/baidupcs/uploadcore`，2026-11-09）

**问题**：嵌入式调用 fork 库的 `uploader.MultiUploader` 时上传**不可取消、耗时可到 ~90s**
（库自建 client 超时不可注入、退避用 `time.Sleep` 不听 ctx；实测见
`docs/external-dependencies.md §7.8.1`）。⇒ 自研上传编排（**不是**重造 PCS 协议）。

**形态**：5 阶段状态机 + **依赖倒置接口**（内核不认识库，全部经窄接口注入）：

```
uploadcore.Uploader（唯一编排者，全程 ctx 可控）
  probe  精确列举父目录 ⇒ 目标已存在且同 md5 ⇒ 幂等完成（短路）
  rapid  pcs.RapidUpload ⇒ {uploadid | 秒传命中即完成}
  slices 受限并发（pipe.RunParts）逐片 UploadTmpFile，**每片成功即写 WAL**
  merge  pcs.UploadCreateSuperFile(uploadid, policy, size, checksumMap)
  verify meta md5 比对 + **秒传刷新自愈**（有界重试退避）
```

接口（`Prober`/`RapidProvider`/`Slicer`/`PartUploader`/`Merger`/`Verifier`/`Repairer`/`Recorder`）
由 `uploadcore_adapter.go` 的 `ucAdapter` 实现；生产经窄接口 `ucPCS` 转发 fork 库。
**为什么窄接口而非直接依赖库**：既便于测试注入（无网络锁定协议形状），也避免内核被库的
超时/退避语义绑架。

**关键语义（都有测试锁定）**：

| 语义 | 说明 | 锁定 |
|---|---|---|
| **缺什么补什么** | 上传是「暂存 → 逐片 → 合并 → 校验」四步一体；**漏 merge ⇒ 远端永远不出现该文件** | `TestUpload_SmallFile_OnePartPlusMerge` |
| **会话失效重建** | 分片接口返回 **31066** ⇒ 会话临时区失效 ⇒ 重走 rapid 拿新 `uploadid` 并 **全量重传**（旧分片属旧会话），重建**有界**（2 次） | `TestUpload_SessionExpiredRebuildsSession` + L2 `TestL2_UploadPart_SessionExpiredMapsToSentinel` |
| **可取消** | 每阶段/每分片带 ctx；退避经 `pipe.Env` 注入（可中断）；最坏退出 = 单请求超时 | `TestUpload_CancelStopsPromptly` |
| **可恢复** | 每文件一个 `pkg/audit` 作用域 + 逐片 state record；`pkg/recovery` 扫描未完成作用域交给 sink（**只登记、不发请求**），真正续传在下次上传同文件时由 `ResumeScope` 完成 | `TestUpload_ResumeSkipsCompletedParts`、`TestUploadLegacies_EndToEndRegistersUnfinishedUpload` |
| **降级可恢复** | `auto`：内核失败 ⇒ 本进程降级既有路径 + **冷却窗口**（5min，过后自动重试内核并计数），**不再永久降级** | `TestStorage_CoreDegrade_CooldownAllowsRetry` |
| **统一入口** | `Put` 与 `PutDeferred` 走同一 `uploadStaged`（否则绕过内核、绕过闸门） | `TestStorage_PutDeferred_GoesThroughUploadGate` |
| **并发闸（缺省不启用）** | `extra.upload_concurrency` 显式配置才限制「每卷同时进行的上传动作数」；缺省保持既有并发（零副作用） | `TestStorage_UploadGate_{DisabledByDefault,LimitsConcurrency,WaitCancellation}` |

**配置**（`volumes[].extra`）：`upload_core` = 空/auto（内核优先 + 失败降级）/ `legacy`（只用既有路径）/
`nucleus`（只用内核，失败即报错）；`upload_concurrency` = 缺省/0 不启用，显式 1..32 启用。

**可观测**：阶段打点 `logPhase`（`stage|precheck|list|upload|postcheck` + `elapsed_ms`/`ctx_err`）；
内核路径分因计数 → `/metrics` 的 `sproxy_volume_upload_core_total{volume,mode}`。

**测试三层**：L1 内核单测（fake 注入：状态机/取消/重试/续传）+ **L2 契约**（fake `ucPCS` 锁
「adapter ↔ 百度协议」形状，无网络）+ L3 真实网盘 e2e（`-tags e2e`，`BAIDUPCS_E2E_ROOT` 门控）。

> 设计过程与决策记录见 `docs/archive/baidupcs-upload-core.md`（已收敛，保留背景）。

## 分层架构

```
┌──────────────────────────────────────────┐
│           应用层 (Application)             │
│  sproxy HTTP 路由 + sclient CLI           │
│  FileClient Go SDK                        │
├──────────────────────────────────────────┤
│  hub 层 — 节点注册 / 路由表 / 中继转发      │
│  RouteTable / RelayStreamHandler         │
├──────────────────────────────────────────┤
│  tunnel 层 — HTTP 请求-响应交换             │
│  Tunnel.Do(req) → *http.Response           │
│  Tunnel.Serve(ctx, handler)               │
│  复用现有 Request/Response + AES-256-GCM   │
├──────────────────────────────────────────┤
│  mux 层 — 虚拟流多路复用                    │
│  Mux{Open/Accept/Close}                  │
│  Stream{io.ReadWriteCloser}              │
│  控制流: Ping/Pong + 节点注册              │
├──────────────────────────────────────────┤
│  xfer 层 — 传输层抽象 (Transport Abstr.)    │
│  Conn{Send/Receive/Close}                │
│  Transport 注册表 — 按名字查找传输实现      │
├──────────┬──────────┬──────────┬──────────┤
│  tcp     │ xfer/ws  │ xfer/grpc│ xfer/quic│
│ (内置)    │ (子模块)  │ (子模块)  │ (子模块)  │
└──────────┴──────────┴──────────┴──────────┘
```

### xfer 层（`pkg/tunnel/xfer`）

传输层抽象，定义最小消息式连接接口。任何传输协议（TCP、WebSocket、gRPC 双向流、QUIC 流、
WebRTC DataChannel）只需实现 3 个方法即可接入上层多路复用系统。

**核心接口：**

```go
// Conn 是双向保序消息连接
type Conn interface {
    Send(ctx context.Context, msg []byte) error
    Receive(ctx context.Context) ([]byte, error)
    io.Closer
}

// Transport 是注册单元
type Transport struct {
    Name   string
    Dial   func(ctx context.Context, addr string) (Conn, error)
    Listen func(ctx context.Context, addr string) (Listener, error)
}
```

**缓冲所有权（两个方向，均有 conformance 测试锁定）：**
- `Send` 返回 nil 后实现**不得**再引用 `msg`（mux 会立即归还 framePool；WebSocket 等异步实现在返回前拷贝）；
- `Receive` 返回的 `[]byte` 归调用方，实现**不得**跨 `Receive` 复用（mux 零拷贝解码持有其子切片）；
- 对应门禁：`xfertest` 的 `SendDoesNotRetain` / `ReceiveOwnsBuffer`。

**内置实现：** TCP（`pkg/tunnel/xfer/internal/tcp`，含 `tcp+tls` 变体）——长度前缀帧协议。

**扩展方式：** 第三方传输层通过 `init()` 注册到全局注册表：

```go
func init() {
    xfer.Register(&xfer.Transport{
        Name: "ws",
        Dial: wsDial,
        Listen: wsListen,
    })
}
```

**已装配传输**（`cmd/sclient`/`cmd/sproxy` 经 import 注册）：`ws`（WebSocket，挂主 HTTP
端口）/ `tcp`（裸 TCP，独立端口）/ `quic`（QUIC UDP，独立端口，`relay --transport quic`
与 `hub.transports.quic` 装配；自带 TLS/ALPN `sproxy-quic`）。

### mux 层（`pkg/tunnel/mux`）

在单条 `xfer.Conn` 上多路复用多条虚拟流。

**流（Stream）：** 实现 `io.ReadWriteCloser`，可与 `http.Request.Body` 和
`http.ResponseWriter` 直接桥接。每条流的读写都是独立的，不会相互阻塞。

**帧协议：**

```
[4B StreamID][1B FrameType][1B Flags][2B PayloadLength][Payload...]
```

**帧类型：**

| 帧类型 | 用途 |
|--------|------|
| `FrameData` | 用户流数据 |
| `FrameOpen` | 通知远端打开新流 |
| `FrameClose` | 关闭指定流 |
| `FrameCloseWrite` | 写半关闭（不再有更多数据发送，但仍可读取） |
| `FramePing` | 心跳探测（30s 间隔） |
| `FramePong` | 心跳回复 |

**心跳机制：** 30s 发送 Ping，90s 内未收到 Pong 则判定断开，自动清理。

**接收零拷贝：** `readLoop` 用 `frame.DecodeFrameView` 直接把帧负载（`raw` 子切片）推给流，
省掉每帧一次 ~64 KiB 拷贝（与发送侧 `framePool` 对称）。**收帧零分配（2026-12）**：连接实现
`xfer.ReceiveIntoer`（tcp/ws/quic/webrtc；grpc 的 `Recv` 返回已分配消息，不适用）时，mux 读循环复用一条固定 `recvBuf`，Data 帧负载拷入
`payloadPool` 后交给流（`stream.Read` 消费完归还）；Datagram 帧单独拷贝隔离。未实现该能力的
传输仍走 `Receive`（fail-open）。64 KiB 往返分配 95,769 → ~350 B/op。quic `Send` 同步改为两次
`WriteFull`（不再拼接 4+len 帧），每帧省一次 64 KiB 分配。

**tcp Send 帧写策略（2026-12）**：≤4 KiB 帧（metadata / 小 body 块 / close 帧）把 4B 前缀与
payload 合并进**池化缓冲**，一次 `WriteFull`（syscall 数减半；trace 显示 syscall 时间 83% 在
`WriteFull`）——1 KiB 隧道请求 ~2× 吞吐、空请求延迟 ~2×；>4 KiB 帧仍两次 `WriteFull`，避免
每帧 64 KiB 拷贝（池化缓冲只用于小帧，B/op 不增）。依赖 `xfer.Conn.Receive` 的
**缓冲所有权契约**：返回的 `[]byte` 归调用方，传输实现不得跨 `Receive` 复用缓冲；
`xfertest` 的 `ReceiveOwnsBuffer` 对每个传输（tcp/ws/quic/grpc/webRTC）锁定该契约。

**接收侧：不阻塞的帧分发 + 以窗口为上界的溢出缓冲。** `readLoop` 是**单 goroutine 串行**
处理所有帧（包内常驻 goroutine 只有 readLoop / writeLoop / pingLoop），因此任何帧处理器里的
同步阻塞都会停摆**整条连接**（含其它健康流），并因收不到对端 Pong 而在 90–120s 后被心跳
超时拆掉整条连接。据此：

- 数据帧投递**绝不阻塞 readLoop**：每流有一个 64 帧的接收通道，通道满时帧落入**溢出缓冲**
  （FIFO，保序；一旦有溢出项，后续帧一律继续追加，免得后到帧先于更早到达的帧交付）；
- 溢出缓冲以**流控窗口为上界**：本侧只为被应用取走的帧补发等长信用（窗口 65536 字节），
  守协议对端在本侧的未确认字节 ≤ 窗口，而信用在“取帧”时即发放 ⇒ 持有量上界 = 窗口 + 一帧
  （131071 字节；判据为**严格大于**才违约 ⇒ 等界不误判）；
  越过该上界即只可能是对端**超窗口灌数据** ⇒ 只 `Abort` 该流（fail-closed，连接与其它流存活），
  计入 `sproxy_mux_stream_window_violations`；
- 溢出缓冲的**内存**有三重上界：未消费字节（窗口 + 一帧）、**数据帧条目数**（窗口字节数 + 2，
  兜住“零长度帧不增字节只增条目”的远程灌填）、**底层数组**（已消费前缀在累计 4096 条后被压缩
  搬运，故数组峰值与传输总量无关，排空时整体释放）；
- **interop 前提**：上述上界假定对端**按字节**计流控窗口（本仓实现如此）。若对端**按帧**计窗口，
  它可能在字节上仍守协议却因字节/条目上界被判违约 ⇒ 属行为差异，需协议文档与对端实现确认
  （本仓 `stream.Write` 对 `len(p)==0` 不发帧，故仓内对端不受影响）；
- 心跳回复与 UDP 数据报同样不在 readLoop 内做同步发送（见 `frame_handler.go`）。

**指标收集：** mux 内置 `Metrics` 结构体，记录流数、帧数、字节数、Ping/Pong 和错误
计数，可通过 `GET /metrics` 查看。readLoop 相关观测：`sproxy_mux_readloop_{push,datagram,pong}_*`
（进入次数/耗时；修复后 datagram/pong 应≈ 0，push 的**耗时**也应≈ 0，其
`sproxy_mux_readloop_push_waits` 仍记录“险些阻塞/溢出”的真实背压次数）、
`sproxy_mux_stream_datach_max_frames`（帧数量纲，恒 ≤ 64）、
`sproxy_mux_stream_buffered_max_bytes`（字节量纲的“已收未消费”峰值）、
`sproxy_mux_stream_overflow_spills`、`sproxy_mux_stream_window_violations`。

### tunnel 层（`pkg/tunnel`）

在 mux 之上构建 HTTP 请求-响应语义。提供两种隧道模式：

**传统模式：**
- `NewLocalHandler(key, localMux, opts...)` → 标准 `http.Handler`（`key` 参数占位，真实密钥由认证层放入请求 ctx）
- `Client.Do(req)` → 每个请求创建一个 HTTP POST，适合短连接场景
- 绝对 URL 走外部转发，默认**仅公网单播**（`tunnel.EgressAllowedIP`，连接建立时校验 +
  重定向逐跳生效）；本机/内网目标需 `WithEgressAllowCIDRs` / `tunnel_egress_allow_cidrs` 显式放行
- **响应体 `Close` 同时关闭外层 HTTP 响应体**（`clientResponseBody`）：仅关本地解密管道
  无法解除解密 goroutine 阻塞在 `httpResp.Body.Read`（对端停发），会挂到外层请求超时。

**多路复用模式（推荐）：**
- `NewTunnel(mux, key)` → 在已有 mux 连接上创建隧道
- `Tunnel.Do(req)` → 在 mux 上分配一条新流，通过流完成 HTTP 请求-响应交换
- `Tunnel.Serve(ctx, handler)` → 接受流并路由到本地 handler

流帧版本由 metadata 协商（`Request.v` / `Response.v`，零额外 RTT）：新客户端首请求 v1
兼容旧服务端，看到 `Response.v>=2` 后升级 v2（方向子密钥 + 单调序号进 AAD，防重放/乱序/反射）。
详见 `docs/tunnel.md`「流帧版本 v2」。

**AEAD 缓存（2026-12）**：mux `Tunnel` 与经典 `Handler`/`Client` 共用 `tunnelCrypto`：按当前 key
缓存 v1 base AEAD 与 v2 方向子密钥（HKDF 每方向一次）；**每个流的序号仍从 0 独立计**，key 轮换时整组重建。
短请求（API/小文件）每请求的 AES key schedule + GCM 初始化由 ~8 次降到 ~2 次
（基准：1 KiB 回声请求 43–48 KB/op → 27.5–28.5 KB/op）。

**响应体读取（`streamBody`）**：经 `io.Pipe` + 后台 goroutine 预解密（实测改为 Read 内同步
解密吞吐不升反降，故保留流水线重叠）；`Close` **同时关闭管道与底层流**（旧实现只关管道，
对端继续写时解密 goroutine 会卡在 `stream.Read` 直到 mux 关闭 ⇒ 流/goroutine 泄漏）；
`pr` 用原子指针，使 `Close` 与在途 `Read` 可并发（HTTP 取消/放弃响应体）。64 KiB 预读缓冲
**池化复用**：`Read` 全程持锁、`Close` 先关管道/流解除阻塞再持锁归还（顺序不可反），
小响应体不再每请求分配 64 KiB（1 KiB body：73.7 KB → 3.8 KB B/op，~3× 更快）。

**流式低延迟（SSE / Flush）**：`streamRecorder` 实现 `http.Flusher`，流加密按**每次 Read**
成块（不再用 `io.ReadFull` 聚合到 64 KiB）——handler 的小段输出（SSE event）在 Flush 后
立即成为独立密文块送达客户端；大流量源一次仍读满 `chunkSize`（默认 64 KiB），吞吐路径不变。
无显式 Flush 时也按每次 `Write` 分块（pipe 无缓冲）。传统 `/tunnel` 的响应外层是 net/http
（bufio）⇒ `dispatchLocal`/`forwardExternal` 用 `flushAwareWriter` 对 meta 与每个密文块
逐写 Flush；mux 路径直接写 `mux.Stream`，无此层。

**早拒绝不死锁**：mux 服务端在 handler 返回后**有界 drain 未消费请求体**（8 MiB；
超限则关流）。`Tunnel.Do` 先写完 body 再读响应；若服务端不读，mux 流控窗口耗尽后
客户端永久阻塞在 Write、双方互等（xfer 隧道没有 net/http 的 256 KiB drain 兜底）。

**并发流上限**：`Tunnel.Serve` 同时处理的流默认上限 **256**（`WithMaxConcurrentStreams`
可覆写）；达上限暂停 `Accept`（mux acceptCh 继续缓冲，超出由 mux 拒绝），防单连接无限
开流放大 goroutine/窗口缓冲——是**背压**而非直接报错（xfer listener 的 `max_connections`
只限连接数，不限单连接流数）。

### hub 层（`pkg/tunnel/hub`）

星型中继网络的 Hub 端实现。

- **RouteTable：** 线程安全的节点路由表（`NodeID → *mux.Mux`）
- **节点注册：** 节点通过控制流发送 `Register` 帧向 Hub 注册
- **流中继转发：** `POST /api/relay/stream` 升级为到目标叶子的双向字节流（RelayStreamHandler）
- **跨 hub 联邦（多跳链式中继）：** 本 hub 路由表未命中目标节点时，把 relay 拨号请求
  转发到「上报该节点的联邦对端 hub」，实现 `A→hub1→hub2→B` 链式中继（见
  `pkg/server/federation/forward.go`；HTTP 装配面与故障转移在
  `pkg/server/relaystream/handler.go`）。

**叶子并发流上限：** `relay.Serve` 同时处理的中继流默认上限 **256**
（`ServeOptions.MaxConcurrentStreams` 可覆写）；达上限暂停 `Accept`（mux acceptCh
继续缓冲，超出由 mux 拒绝）——**背压**，防单连接无限开流（每流 = goroutine + 出口
连接/窗口缓冲）。

#### 多路径自动选路（SmartDial，2026-09-19，`pkg/tunnel/mesh`）

`sclient mesh connect --smart` 并行竞速「直连 / hub 中继 / 经中间节点多跳」三类候选，
按端到端建连耗时（RTT 近似）择优；胜者缓存 TTL 内单路复用（链路变化自动重竞速）。

**候选展开模型**（`PathProvider.Expand() []Candidate`，v0.15.0 后为外部 API）：

- 每个路径类型负责展开候选——direct=1、relay=1、via-node=N 个中间节点 X（每个 X 生成
  `via-relay:X` + `via-direct:X` 双候选，见下）；竞速核心只理解「候选」这一最小单位。
- 候选 ID 即缓存 key（`via-relay:X1` / `via-direct:X1` 可区分）；注册表 `Register/Delete`
  递增代次（gen），缓存快照在 gen 未变时直接复用（零 Expand、零 ListHubNodes 网络往返）。
- 优先度：direct(100) > via-node(80) > relay(50)；`MaxCandidates` 默认 8。

**经中间节点多跳（via-node）**：

- `via-relay:X`：数据面经 hub 中继（`RelayStream(X, T)`），X 出站拨 T。
- `via-direct:X`：数据面 webrtc 直连 X（`DialWebRTC(HubSignaler(X))` 打洞，hub 只承载信令
  控制面），X 的 `relay.Serve` 出口拨 T——零新协议；无 hub 信令桥时 fail-closed 报错。
- 安全边界：X 出口拨号由 `DialPolicy`（`--dial-allow` 精确放行）把守，webrtc 直连 mux 流
  与 hub 中继流走同一 relay.Serve 分支，无新暴露面。

#### 多跳发现（方案 B，2026-09-19）

联邦节点表端点（`GET /api/hub/federation/nodes`）除返回本 hub 路由表外，**合并本 hub
的联邦候选**（`FederationClient.Candidates()`），使对端能看到 2 级节点
（`A→hub-B→hub-C→B` 链式发现）：A 从 hub-B 拉节点表即可发现注册在 hub-C 的节点，
转发时逐级递归（A→hub-B→hub-C）。

防环设计：
- **同步是单次拉取、不递归**——hub-B 只返回「路由表 + 自己的直接候选」，不再次拉取
  hub-C 的候选合并，因此 A 最多看到 2 级节点，无无限回声；
- **候选的转发链路**由 `X-Relay-Hop`（上限 4）+ `X-Relay-Path`（回源拒绝）防环；
- A↔B 互配时可能互相看到对方节点，但仅作发现/可达性候选，不进入路由表，且转发时
  本 hub 路由表命中优先，无实际危害。

## 数据流示例：中继请求

```
sclient                    sproxy (Hub)                   Node B
  │                           │                            │
  │ WebSocket Connect          │                            │
  ├──── Register{ID:"node-a"}→│                            │
  │                           │ 注册到 RouteTable           │
  │                           │                            │
  │ POST /api/relay/stream     │                            │
  │ {target:"node-b",          │                            │
  │  addr:"127.0.0.1:22"}      │                            │
  ├───────────────────────────→│                            │
  │                           │ RouteTable.Lookup("node-b") │
  │                           │ targetMux.Open() → stream   │
  │                           ├───── 拨号帧(addr) ─────────→│
  │                           │                            │ 叶子 DialAllowed 校验后拨号
  │                           │←── DialResultFrames ok ─────┤
  │←──────── HTTP 200 ────────┤                            │
  │  (此后为双向字节流)          │  ←───── TCP 数据 ────────── │
```

> 说明：`POST /api/relay/stream`（RelayStreamHandler）升级为到目标叶子的双向字节流。
> 拨号结果由叶子经 `DialResultFrames` 门控回报，hub 写 200 前先读结果帧（ok→200 /
> 拨号失败→502 / 超时→504），客户端据此可感知拨号失败并回退候选。

## 数据流示例：正向 HTTP 代理（http-proxy）

`sclient http-proxy` 是标准正向 HTTP 代理（绝对 URI + CONNECT），支持**本地直连优先**：

```
本机客户端（curl/浏览器/Go 应用，http_proxy 环境变量）
  │  HTTP 绝对 URI（GET http://host/）或 CONNECT host:443
  ▼
pkg/httpproxy.Server（协议：转发 / 隧道 / Basic 认证 / hop-by-hop 剥离）
  │  Dial 注入（本地直连优先，失败回退出口）
  ├─ 路径 1：net.Dialer 直连目标（网络好，零 mesh 开销）
  └─ 路径 2：mesh.Dial → 出口节点（webrtc 直连 / hub 中继）→ 出口拨号策略 → 目标
```

- 本地直连是「本机作为出口」的显式选择（不经出口拨号策略）；出口路径的目标由出口节点
  `NewServiceDialPolicy` 把关（SSRF 边界不变，信任面不扩大）；
- `--exit-auto` 为出口节点自动选择（hub 节点列表的 `Tags: ["exit"]` 优先，候选 failover）；
- 防环回：`pkg/httpproxy` 转发用 `http.Client` 恒设 `Transport.Proxy = nil`（不读系统代理环境变量）。

## 客户端追踪（`pkg/client` + `pkg/telemetry`）

`pkg/telemetry` 是零依赖的 OpenTelemetry 式骨架（`Tracer` / `SpanContext` / `Carrier`），
默认实现基于标准库 `log/slog`。`pkg/client` 的每个请求都会开一个 span（名 `METHOD /path`），
并把 W3C `traceparent` 注入请求头，服务端 `requestLogMiddleware` 据此把两侧日志串到同一个
`trace_id` 上。

默认行为：

| 关注点 | 默认 | 说明 |
|--------|------|------|
| 日志量 | **静默** | span 结束行以 `DEBUG` 落地；默认 Info 级 handler 下不产生任何输出（此前每请求一行 `INFO`） |
| `traceparent` | **照旧注入** | 静默只针对日志，链路关联能力不变 |
| 落地点 | 客户端 logger | 默认 tracer 的 logger 即 `FileClient` 的 logger ⇒ `client.WithLogger(lg)` 同时改道追踪输出 |

打开 span 日志（三选一）：

- CLI：`sclient -v`（等价于把 handler 级别设为 `debug`）；服务端进程内同理由 `logging.level: debug` 打开。
- SDK：`client.WithLogger` 注入 Debug 级 logger——
  `client.NewFileClient(url, client.WithLogger(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug}))))`。
- 换实现：`client.WithTracer(myTracer)`（如 `pkg/telemetry/ext/otel` 的 OTel 适配）。

`trace_id`/`span_id` 由 `telemetry.WithContextHandler` 从 ctx（`SpanContextKey`）自动附加，
无需在业务日志里手工传参；该包装是幂等的（`sclient` 的 `initLogger` 与客户端的默认 logger
会各包一层，幂等保证每行只有一份 ID）。

**完全关闭追踪**：`client.WithTracer(nil)`（等价 `telemetry.Nop()`）——不建 span、不打日志，
**也不再注入 `traceparent`**。只想「静默但仍透传 traceparent」时保持默认即可，不要用 `Nop()`。

## 相关包路径

| 层 | 包路径 | 说明 |
|----|--------|------|
| xfer | `pkg/tunnel/xfer/` | 传输层抽象接口 + 注册表 |
| tcp | `pkg/tunnel/xfer/internal/tcp/` | TCP 内置传输实现（含 tls 变体） |
| xferws | `xfer/ws/` | WebSocket 传输子模块（独立 go.mod） |
| xferquic | `xfer/quic/` | QUIC 传输子模块（独立 go.mod；relay/hub 装配，UDP 形态） |
| mux | `pkg/tunnel/mux/` | 虚拟流多路复用器 |
| tunnel | `pkg/tunnel/tunnel_mux.go` | 多路复用隧道（Tunnel 类型） |
| hub | `pkg/tunnel/hub/` | 中继路由表 + 注册框架 |
| relay | `cmd/sclient/relay.go` | sclient 中继节点命令 |
| telemetry | `pkg/telemetry/` | 追踪骨架（slog tracer / `traceparent` 传播，见上节） |

## 线上契约与测试辅助包的归属（2026-12-09 收敛）

这两类包容易被随手开成「一堆平级小包」，把 `pkg/` 的可见域稀释掉。规则如下。

### 一、线上契约（wire DTO）统一放 `pkg/api`

**归属优先级（2026-12-09 用户口径：基础能力收敛到对应 pkg；只有 server/client 共用的纯 wire 才放 api）**：

1. **类型属于某能力模型** ⇒ 放**该能力包**。例：AK/SK 摘要（`AKSummary` / `SKEntrySummary` /
   `RenewCredentialResponse` / `TOTPRegisterResponse`）直接读写 `accesskey.Status/Kind/WrappedSecret`
   ⇒ 放 `pkg/accesskey`（#2278），而不是 `pkg/api`。
2. **能力包对 SDK 太重**（`go list -deps <pkg> | grep -c cocomhub` > ~13 个仓内依赖，如 `pkg/files` 26、
   `pkg/cloud` 40）**或类型不属于单一能力** ⇒ 放 `pkg/api`，按域分文件
   （`mesh.go` / `version.go` / `secrets.go` / `events.go` / `chunked.go` / `cloud.go` / `usage.go`）。

**不要因为「反正是 wire」就一律塞进 `pkg/api`** —— 那会让 api 变成新的杂物间。

**审计方法**（无门禁，靠这条命令自查）：
```bash
go build ./... && grep -rn "<类型名>" --include=*.go pkg cmd | grep -v _test.go
# 引用方必须同时出现「server 侧某包」与 pkg/client —— 只被一侧用的类型不该在 pkg/api
```

| 约束 | 理由 |
| --- | --- |
| **不要再开 `pkg/xxxapi`** | `pkg/` 是通用能力命名空间；五个平级 `*api` 子包会让「这里有什么能力」难读 |
| 只能放**数据形状**（struct + json tag） | 不放方法/校验：这是契约，不是实现 |
| 服务端与 SDK **两侧只保留 `type X = api.X` 别名**（公开名不变） | 改名/改字段在两侧**编译期**暴露，不需要「漂移守卫」文本比对 |
| **不能放 `pkg/server/api/*`** | SDK（`pkg/client`）必须能 import；`pkg/server/**` 属服务端作用域 ⇒ 违反 R6，R 层门禁会拦 |
| 每个域必须有**逐字节形状断言**（零值 / `omitempty` 语义） | 最容易坏的常是 `omitempty` 吞字段（密钥值）、缺 tag 吞字段（事件游标），只比字段名拦不住 |

历史：本会话曾按域开过 `pkg/meshapi` / `pkg/versionapi` / `pkg/secretsapi` / `pkg/eventsapi` /
`pkg/chunkapi`，随后合并为 `pkg/api`（#2269）—— 契约包的数量本身就是设计信号，**一个入口**足够。

### 二、测试辅助包命名 `<pkg>/<x>test`

跨包共享测试夹具放**非 test 文件**（Go 的 test 符号不可跨包导入），命名沿用标准库惯例
（对标 `net/http/httptest`）：`pkg/sync/fstest`、`pkg/server/servertest`、`pkg/client/clienttest`、
`pkg/gateway/webdav/webdavtest`；通用测试工具仍集中在 `pkg/testutil`。

纪律：
1. **夹具本身要有契约测试**（夹具也是被测对象：`expire=true` 这类没人走的分支曾藏着 nil deref）；
2. 共享夹具必须把「隐含约定」写进文档注释（`filepath.FromSlash`、权限位、只绑 `127.0.0.1`、
   `:0` 端口、accept 失败即 return…）—— 这些正是复制粘贴时最容易漏、且只在 Windows/高并发下炸的东西；
3. 跨包夹具一旦**非 test 文件**化，会被 `openread_notexist` / `fs_derived_state` / R6 分层等门禁扫到
   ⇒ 按实登记（不是放宽门禁）。

## 多租户存储布局（文件服务侧）

sproxy 文件服务采用**租户自包含存储布局**（`pkg/storage` 布局 + `pkg/quota` 配额；持久化状态走 `pkg/state`）：

```
<storage_root>/
  LAYOUT_VERSION          # 布局版本标记（storage.OpenRoot 写入/校验）
  <tenant>/               # 每租户一个子根（匿名租户名 "anonymous"）
    user/                 # 用户文件桶（upload/download/delete/rename/list/search）
    cloud/                # 云下载任务文件（<taskID>/<file>）
    archive/              # 云归档文件（<name>.tar.gz）
    chunk/                # 分块上传会话目录（<uploadID>/）
    version/              # 文件版本（<userRel>/<versionID>）
    meta/                 # 服务端内部账本（checksums.json / cloud 任务状态 / sync 状态）
```

- 旧的 `.__xx__` 魔法目录（`.__cloud__`/`.__versions__`/`.__chunked__`/`.__downloads__`/
  `.__cloud_archives__`/`.__sync__`）已废弃（P5 删除），用户文件统一映射到 `user/` 桶。
- **隔离**：每租户一个 `*os.Root`（`pkg/storage.Root`，os.Root 防穿越由标准库保证）+
  一个 `quota.Scope`（父子链聚合到全局池）。`storage.Tenant.UserRel/FeatureRel` 是路径
  判定单一入口（逐段 `ValidSegmentName`，拒绝 `.__` 前缀、Windows 保留设备名等）。
- **配额**：`pkg/quota` Pool/Scope/Reservation；写路径 TryReserve→Commit，覆盖 Adjust，
  删除 ReleaseUsage；周期扫描 `reconcileQuotaScopes` 校准 Scope 到磁盘实际（重启不回溯）。
- **历史路径**：`ValidateFilePath`（`pkg/pathguard/validate.go`）保留做基础清洗，指向
  `pkg/storage.NormalizeRemote`；租户映射与段名校验以 `pkg/storage` 为准。

### 多卷布局（可选）

多卷（配置 `volumes`，`pkg/volume` 纯域 + `pkg/server/volumes.go` 装配）在不破坏单卷布局的
前提下把「存储根」从单个扩展为多个物理根。每卷是独立物理根，装配时各自
`storage.OpenRoot`（独立 `LAYOUT_VERSION` 校验）并建立卷容量池（`pkg/quota.Pool`）：

```
volumes[0] (默认卷，root=storage_root 或显式)     volumes[1] (追加盘，如 disk2)
  LAYOUT_VERSION                                  LAYOUT_VERSION
  <tenant>/                                       <tenant>/
    user/  cloud/  archive/  chunk/  version/       user/  cloud/  archive/  chunk/  version/
    meta/   # meta 单点权威：默认卷（volumes[0]）持有 checksums/凭据/任务状态
```

- **寻址**：文件 = `(卷, owner, 相对路径)`。`storage.Tenant.UserRel/FeatureRel` 映射不变；
  每卷的 user 桶都遵循同构六桶布局（AD-5：非默认卷 `version/`/`chunk/` 等特征桶跟随 user 卷）。
- **默认卷权威（meta 单点）**：`<default>/<owner>/meta/` 仍是 checksum、凭据与云任务状态的
  权威归属；默认卷被 ACL 排除的 owner 不得经回退读默认卷遗留（AD-6 收口）。
- **写路由**：`routeUpload`（`pkg/server/volumes.go`）按 owner 卷视图（ACL）选卷——显式
  `volume` 单候选、自动 `placement`（`prefer-default`/`spread`）+ 换卷。owner 全局配额跨卷合计，
  卷容量独立封顶；双账本（Scope + 卷 Pool）reserve→Commit/Adjust/Release。
- **读定位**：`locateOwnerFile`/`locateForRead` 默认卷快路径 + 视图其余卷只读探测；唯一性
  （AD-4）保证同 rel 至多一卷命中。带 `?volume=` 时只在指定卷定位（fail-closed 404）。
- **卷 ACL**：`volumes[].acl.mode`（deny 黑名单/allow 白名单）由 `parseVolumeACL` 解析为
  `pkg/volume.ACL`；owner 卷视图 = `volume.AllowedVolumes`。默认缺省（deny + 空名单）= 默认开放。
- **跨卷移动**：`POST /api/volumes/move?from_volume&to_volume&filename`——to 侧双 reserve →
  流式复制（O_EXCL 临时 + fsync + 原子 rename）→ 删源 → 双 commit + from 侧释放；目标唯一性查重 409。
- **跨卷复制**：`POST /api/volumes/copy?from_volume&to_volume&filename`——与 move 同原子语义，
  但**不删源**（from 侧账本不动）；目标同 rel 已存在且 checksum 一致 → 200 幂等（不重复占配额），
  不一致 → 409（copy API 不覆盖用户内容）。
- **卷镜像（mirror_to / mirror_interval）**：`volumes[].mirror_to` 声明镜像目标，`mirror_interval`
  周期 goroutine（与 versionGCLoop 同构）逐 owner（默认卷根扫描）逐文件复制源卷 user 桶到目标卷
  （ACL 过滤 owner 视图；目标一致跳过、不一致覆盖收敛；配额不足跳过尽力而为；每文件 uploadingFiles 锁）；
  审计 `volume_mirror`/`volume_copy`；配置校验拒绝自指/不存在/成环镜像链。
- **卷再平衡**：`POST /api/volumes/rebalance?from_volume&to_volume&max_bytes`——把 from 卷 user 桶文件
  按大小降序逐文件复用 move 原子语义迁到 to 卷，max_bytes 用尽或无可迁文件即停（单文件失败跳过，
  尽力而为）；remaining 为迁移后 from 卷池 Usage。
- **API/客户端**：`GET /api/volumes`（per-owner）、list 文件条目 `volume` 字段、upload 成功
  `X-Volume` 头、可选 `volume` 参数（upload 表单 / 其余 query）。FileClient 卷上下文
  （`WithVolume`/`SetVolume`，零值=auto）、`Volumes()`/`MoveVolume()`；sclient `volumes` /
  `--volume` / `mv --to-volume`；WebUI 卷 badge + 仪表 + 上传下拉。

### 配额模型（物理占用 · 每卷独立 · 跨进程账本）

设计规格见 `docs/designs/2026-10-14-quota-model-v3.md`（**保留**，含未接线项）；卷层形态见
`docs/archive/2026-10-16-quota-volume-layer.md`。要点（**已落地**）：

- **只按物理占用记账**（账本 = 卷内实际落盘字节）：逻辑尺寸不入账。六类卷的物理公式由**卷自报**
  （`Footprinter`/`PhysBound`；加密卷 = 密文长度、secretdata = 分块计划 + meta pad + parity、外部卷 = `Stat` 实测；
  无能力卷回落逻辑字节）。**预占 ≥ 实际物理占用**（严格上界，e2e 硬断言）。
- **每卷独立配额**：配额层（`registry.QuotaVolume`）**只包存储卷**（不在其下再叠变换层）⇒ 它看到的尺寸
  天生是物理、**无需知道卷是否加密**。`WrapStorageVolume` 是整卷计数的**唯一构造入口**（R29 门禁）；
  5 个旧装配点已收敛（避免「漏一处 = 静默无限额」）。
- **用户配额 = 跨卷联邦视图**：`GET /api/quota`（`Handlers.federatedUserQuota` 唯一汇总入口，只遍历
  `AllowedVolumes`）；无权威卷 ⇒ `HasQuota=false` + `Partial=true`（**未知 ≠ 0**）；上限 0 = 不限。见 `docs/api.md`。
- **跨进程持久账本（分片日志 ledger）**：**只对共享卷启用**（本地卷 = 节点自有磁盘 ⇒ 内存账本本就正确、零 I/O）；
  每进程 append-only 写**自己的 shard**（无锁）⇒ `used = Σ_shards`；**对账是最终权威**（账本是加速器），
  崩溃/损坏 shard **跳过 + 计数**（fail-safe）。设计见 `docs/archive/2026-10-17-quota-ledger-persistence.md`。
  **实例身份**使用本地槽位锁（`host-slot-N`，同主机多进程不同槽）而非 hostname-PID ⇒ 重启复用同一
  shard；历史 hostname-PID 旧 shard 在 Linux 上按 PID 存活判定回收：先原子写 `merge.<node>.json`
  （记录 names/total），`Total` 加 total 并跳过旧名，随后删旧 shard/snap；崩溃窗口不双计。
- **排队重试**：不足时排队（释放广播唤醒 / ctx 取消 / 超时默认 30s）；区分「卷物理上限不足」（等他人释放）
  与「用户配额不足」（等自己释放/提额）；统一经 `pkg/waitq`（见 `AGENTS.md` 能力矩阵）。
- **写路径**：`routeWriteUpload` 双账本预留 → 成功 `Commit`/失败 `Release`；**释放金额取卷自报实测足迹**（同源捕获，
  避免「释放 ≠ 结算」漂移）；门禁 R29（整卷包装唯一入口）/ R34（丢唤醒根等待锁）等机械保证。

> **未接线（记档，见 quota-model-v3 §已知残余）**：目录级配额（carve-out `EnsureChild`）的生产装配
> 仍未接线 —— 生产配额树由 `Pool.Scope`/`Scope.Mount`/`EnsureScope` 构建（不记分配账，`Allocated()`/`Unallocated()`
> 尚未生效）；`owner_quotas`（旧全局/逻辑口径）已由每卷独立配额取代。

### 统一存储卷模型（StorageVolume 唯一身份 + VolumeView 唯一取卷入口）

设计：`docs/archive/2026-10-28-unified-volume-model.md`（U1-U5 已落地）。

本地卷与外部卷统一为 **`registry.StorageVolume`** 契约（`Name/Kind/FS/Close` + 可选能力
`Footprinter`/`PhysBound`/`StatsProvider`），`registry.Set` 持有 `storageVolumes` 表，
`Set.StorageVolume(name)` 是唯一取卷入口；`assembleLocalVolume` 改走 `NewLocalBackend`
（`*storage.Root` 成为本地卷内部细节，仅默认卷 tenant/globalRoot 存量路径保留）。

**按用途统一访问器 `Set.VolumeView(name, use)`**：同一卷按用途返回不同装饰链视图——
`user`（用户文件：Guard → trusted.Wrap → capacity → staging 消费方套）、`meta`（控制面：
Guard，不经容量）。装饰链在**装配期**经 `SetVolumeViewDecorator` 注入（registry 内置默认
trusted 装饰，测试/生产行为一致）；消费方永远拿不到裸 FS（R27 直连点收缩）。

**转存支持本地卷**：`checkTransferVolumePreflight` 只要求目标卷可解析（FS 非 nil），不再
要求协议非空；本地卷 target 产物落 `<owner>/user/<rel>`（`ResolveUserLocation` 统一键空间，
可经 `/download` 命中）。**本地卷转存的容量记账（R16 P1）**：`rootfs` 适配器自述
`syncpkg.LocalVolume`（本地根恒本地）⇒ 转存判定非远程 ⇒ owner 配额探测生效；卷级容量池经
装配注入 `VolumePoolChargeFor` 做**写前探测 + 写后差分结算**（`pool.ProbeReserve`/`Adjust`），
删除侧 `ReleaseCommitted` 对称（外部卷容量权威仍在 FS 层 `CapacityFS`，不双记）。转存 URL 形态 `local://<卷>/<rel>`（U4：`RegisterLocalBackend`
声明 `local` 协议，`Set.ResolveURL` 经 `VolumeView` 读本地卷）。`volume://`（`Location.String()`
卷内定位序列化）与 `local://`（协议寻址）并存分工。

### 卷状态维护（list / checksum / 索引的统一缓存层）

设计：[docs/archive/2026-10-28-volume-state-maintenance.md](./archive/2026-10-28-volume-state-maintenance.md)。

**问题**：list 的目录视图与 checksum 派生值此前有**三套实现**（本地卷 `searchIndex` +
`checksums.json`、外部卷每次远端 `ListDir`、secretdata 自管索引）⇒ 三个真相源、三条失效路径
（#874：旁路写漏一处即「list 缺条目 + checksum 空」）。

**现状（2026-10-29）**：list 的数据源已收敛为**卷状态视图**（`VolumeView.ListDir` + 缓存），
视图不可用时**实时扫描**；`searchIndex` 只服务搜索（`index.list` 已删除并硬禁，R41）。
**唯一列举入口**是装配层的 `VolumeViewLister.ListDirView`——本地卷与外部卷共用（键空间由
`ResolveUserLocation` 统一），`ExternalList`/`ExternalVolumeSource` 已删除并硬禁。

**外部卷搜索加速（2026-12-08）**：search 先尝试可选能力 `ListAllView`（装配层
`filesVolumeSet`）——当前由 secretdata **内存索引**实现（`ListAllEntries`），该索引本身由
加密索引快照恢复/写穿维护 ⇒ 搜索不再逐目录远端列举，且**不新增明文目录快照**。其它外部卷/
未实现能力的装饰链回落既有 `ListDirView` 遍历；预算（50000 条/10s/深度 16）与截断语义不变；**单卷 3s 上限**防止慢卷独占全局 10s
（慢卷标 `truncated`，可用 `?volume=` 只搜目标卷）。

**大范围缓存失效（2026-12-09）**：`PurgePrefix` / `InvalidatePrefix` / `InvalidateCleanPrefix`
改为「锁内标 `deleting` 栅栏 → 锁外删物理文件 → 回锁内仅摘仍与快照一致的记录」。删除期间
`openPinnedEntry` 遇 deleting 直接 miss 回源，避免读正在删除的旧文件；并发写回的新记录
（`sameEntryRecord` 不同）保留；不再长期持池锁。

**内存上界（2026-10-30）**：卷状态缓存有**双上限**——目录快照数（`DefaultMaxEntries` 4096）
与**总条目预算**（`DefaultMaxTotalEntries` 200_000，即所有目录 `entries` 之和）。超预算按 LRU
淘汰；**单目录快照超过总预算 ⇒ 不缓存**（回源），避免一个十万文件目录挤占全部内存。

**校验巡检的台账读取（2026-10-30）**：`/api/verify` 用可选扩展 `checksum.Iterator` **分批遍历**
（锁外回调，峰值内存 O(键列表 + 单批)），不再 `GetAll()` 全量拷贝；判空用 `LenCounter`（O(1)）。
store 未实现这些能力时回落 `GetAll`（零回归）。

**读路径口径（2026-11-11 裁定，D4）**：list 的 `checksum` **优先取视图条目自报**
（`sync.Entry.Checksum`，未自报时回落台账）；本地卷的自报由 `volumestate.CacheFS` 在 cache-miss
回源后按内层 `meta.Provider` 读 sidecar `TotalSHA256` 补齐（**不**把 meta 读取下沉到 `rootfs`——
那是架构倒置），随目录快照缓存并落盘。远端卷不自报 ⇒ **不主动补**（每文件一次网络往返），
消费方按需 `stat` 兜底。口径与分期见 `docs/archive/2026-11-11-checksum-ledger-read-path.md`。

**读取与写入口径（2026-10-30）**：目录列举与搜索的 `checksum` 一律**逐条 O(1) 查台账**
（`checksumGetter` / `checksumLookupFor`），不再每请求拷贝全量快照；台账写入经 **debounce
合并**（`ChecksumStore.Set` 只更新内存 + 累计代际，1s 定时器合并为一次全量落盘，`Flush`/`Close`
可强制落盘）——此前每条 `Set` 都全量重写 `checksums.json`，批量 N 文件退化为 O(N²) I/O。
崩溃窗口 ≤ debounce，台账可由对象 meta 侧车重建（`RebuildChecksums`），故窗口内丢失可自愈。
两个后端都实现**卷维度键**（`VolumeKeyedStore`，§15.1.1：卷键优先 + 旧键兜底）——
集群后端缺失该能力时 `checksumSet/Get` 会静默退化为无卷键，导致多卷同名文件 checksum 串值。
领域侧一律经 `checksum.ChecksumStoreIface` 使用台账（**不得**断言具体类型 `*ChecksumStore`：
那会让集群后端被判为「未装配」，导致 list/search 的 checksum 恒空、`RebuildChecksums` 失败）；
批量回填用可选扩展 `BatchWriter`/`VolumeBatchWriter`，判空用 `LenCounter`。
合并逻辑由**唯一实现** `internal/savemerger` 承担（通用「全量落盘合并器」）：checksum 的两个后端
（`ChecksumStore` 卷内文件 / `StateBackedChecksumStore` 集群 StateStore）与 dedup 台账
（`files.DedupStore`，本地 JSON / 集群 StateStore）共用同一语义。集群后端的台账实例**按 owner
缓存**（`Handlers.checksumStores` / `Handlers.dedupStores`，两者同构）——未缓存时每次首读都会从
StateStore 全量拉回 + 反序列化；`SetStateStore` 切换后端时两者都清空（旧实例先落盘/丢弃）。

**机制（四条不变量）**：

1. **卷维度**：缓存键恒为 `(卷名, 卷内相对路径)`；跨卷聚合是「对卷集合的派生遍历」，
   不是独立全局索引。
2. **横切关注点 = 装配期装饰器**：唯一入口 `volumestate.Wrap`（与 `capacity.WrapStorageVolume`
   同形），业务代码零感知；门禁 **R44** 保证没有第二个包装点。
3. **失效由变更事件驱动**：装饰器在 `WriteFile/Delete/Rename/MakeDir/WriteIfAbsent/Move/Copy/Link`
   成功后**自动失效**（含祖先目录），调用方不需要登记 —— 这是 #874 缺陷族的结构解。
4. **卷自管只报告事实**：卷经 `sync.Entry.Checksum*` 与可选 `volume.StateGeneration`
   （廉价代际：目录 mtime / 容器 meta 版本 / LastModified）如实上报，**不得自建 list 缓存**。

**权威口径**：卷是真相源、缓存只加速 —— `Stat` 恒回源；需要 checksum 的安全操作走
「调用方给 → 现取 → fail-closed」三段式，缓存值不作删除门禁唯一依据。
**写面纪律（E2E 锁定）**：外部卷的读/写入口必须经 `VolumeView`（不得直取 `External().FS()`），
否则写后不失效缓存（`test/e2e_volume_state_test.go` 有对照组断言）。
**派生状态唯一提供方（R40）**：list/index 级缓存类型必须登记（`internal/archcheck/list_cache_types.tsv`）——
新增复用 `pkg/volumestate`，只有「卷自身是唯一能算出真值的地方」（secretdata 的密文分块索引）才允许自管。
**配置默认值安全（R43）**：`Default()` 里的特化默认值（bool `true` / 非空 string）必须登记
（`config_defaults.tsv`）——新增字段须用安全默认，需要「默认开启」时把语义反转成 `disable_xxx`。

**本地卷写面纪律（R45）**：`storage.Root` 的结构性变异方法（mkdir/remove/rename/link/chtimes）在
成功后发 `Mutation` 事件（租户子根自动归一 `<owner>/<rel>` 前缀）；装配层把它接到
`files.Service.ApplyRootMutation`，搜索索引因此**自动**跟随旁路写（转存/归档/跨卷搬移），
不需要写路径逐点登记。新增 Root 变异方法必须调用 `notifyMutation`（R45 门禁拦截）。
**内容写**（`OpenFile` 裸句柄无法观察）由卷的 FS 写面在成功后调用 `Root.MarkWritten(rel)` 声明
（本地卷唯一调用点 = `pkg/rootfs.WriteFile`）⇒ 转存/归档/镜像/备份落盘同样自动进索引。
**R42**：带 `ListDir` 的 FS 实现必须实现 `StateGen` 或登记理由（`fs_derived_state.tsv`），
保证「有派生状态的实现能被缓存层探测到变化」。
**范围**：本期仅非本地卷（外部/封装）；本地卷沿用既有实现（门禁 R46 登记为只减不增）。

## 上传阶段耗时与 MD5 统计（`upload_trace`，2026-12-19）

- **收集器**：`pkg/sync/upload_trace.go`（ctx 注入，无全局状态；未注入时所有上报 no-op）。字段含
  `version/mode/status/started_at/total_ms/bytes/bw_bps/phases[]/md5`；`phases` 为受控枚举
  （`ingest`/`merge`/`route`/`encrypt`/`remote_upload`/`verify`/`write`/`commit`），可重叠，总耗时单独用
  `total_ms`（不能累加阶段）。
- **入口**：简单上传在 `pkg/files/write.go` 创建 trace（`ingest`=multipart 接收）；分块上传在
  `UploadComplete` 以会话 `CreatedAt` 为起点（`ingest`=分块墙钟、`merge`=合并/全文件校验）；
  `WriteFile` 记录 `route`/`write`，`secretdata` 上报 `encrypt` 并记录 `verify` 阶段，
  `baidupcs` 上报 `remote_upload`；`files.attachProgressPhases` 把上传进度的首末时刻写入 trace。
- **MD5 文件级统计**：`UploadMD5Summary{status,total_files,converged_files,first_pass_converged,
  total_blobs,converged_blobs,pending_blobs}`。默认（本地卷/无需远端 md5）按「首次即收敛」初始化；
  `secretdata.verifyBatchAndRepair` 根据 `sync.VerifyResult.MD5Converged`（`baidupcs` 仅在远端 md5 权威且
  等于期望时置真）覆盖：全部权威 ⇒ `status=converged/converged_files=1/first_pass_converged=true`，
  否则 `pending/converged_files=0` 并给出 `pending_blobs`。**首次上传即收敛必须计入 `converged_files/first_pass_converged`，
  不可只记录后台待复查项；后台 `blob_md5_unconverged` 修复不修改历史上传记录（以 issues 为准）。**
- **持久化与读面**：简单上传与分块上传成功都写 `action=upload` 审计事件（补上了此前分块路径缺失的上传审计），
  事件携带 `step/start_ms/dur_ms/bytes/bw_bps/meta.upload_trace`；`GET /api/audit?action=upload` 额外返回
  `upload_summary`（按 owner/volume/object 去重取最新，聚合总文件数/收敛数/首次即收敛数/待收敛数/blob 数）。
  现有 `audit.Entry` 已具备 `Step/StartMS/DurMS/Bytes/BwBps/Meta`，无需新存储。上传成功审计还通过 `files.WithAuditVolume` 把卷归属写入结构化 `Volume`（不只是 detail）；旧条目无 `Volume` 时读面 / 筛选 / 上传聚合回退解析 detail 的 `volume=`。
- **Web UI 可观测视图**：`web/static/v2/audit-upload.js`（纯函数 + 视图渲染）+ `audit-console.js` 的「上传记录 / 审计事件」页签：汇总卡（可观测文件 / 已收敛含首次即收敛 / 待收敛 / Blob 收敛）、状态 chip、旧记录折叠与展开、行内分层阶段瀑布（`write` 宽阶段 + `encrypt`/`remote_upload`/`verify` 子阶段，总耗时单算）、MD5 收敛卡与问题中心深链；阶段数据缺失的旧记录默认不展示且不计入汇总。门禁见 `docs/webui-capabilities.md`。

## 远程卷本地缓存（Cache Volume / Cache Pool，2026-11-27）

远程卷（webdav/sftp/ftp/s3/baidupcs/federated 等）的**内容**本地缓存：以一组本地目录组成缓存池，
按远端相对路径 1:1 落盘；读命中直接读本地，未命中回源并回填；写为**同步写穿**（远端成功 ⇒
本地副本随即成为普通缓存条目）。设计：[docs/designs/2026-11-27-remote-cache-volume.md](./designs/2026-11-27-remote-cache-volume.md)
（历史设计；现行配置/行为以 [config.md](./config.md) 与 [api.md](./api.md) 为准）。

**与既有「缓存」的边界**：本层只缓存**文件内容**；`pkg/volumestate` 仍是 list/目录视图与
checksum 派生值的**唯一**缓存提供方（R40），secretdata 的 blocklet 明文/窗口密文/元数据
L0-L2 分层仍归该卷（见 [secret-volume.md](./secret-volume.md) §3.11）。指标前缀
`sproxy_remote_cache_*` 与卷状态缓存的 `sproxy_volume_cache_*` 刻意区分（[api.md](./api.md)）。

### 装饰位置与装配

缓存是 `capacity.WrapStorageVolume` **内部**（取到 `raw := be.FS()` 之后、构造 `CapacityFS`
之前）应用的一个 FS 装饰器，经进程级 `capacity.SetFSDecorator` 一次性设置：

```
VolumeView(name, ViewUser)
  → volumestate.Wrap( trusted.Guard( trusted.Wrap( CapacityFS( CachedFS(raw) ) ) ) )
                                                          ↑ 缓存装饰（本层）
```

（`CachedFS` 由 `capacity.SetFSDecorator` 在 `WrapStorageVolume` 内套在 `be.FS()` 之上；
`CapacityFS`/`trusted`/`volumestate` 三段在外层，由既有装配分别提供，缓存不改变它们的语义。）

- **4 个卷装配入口零改动自动继承**（配置卷 / 用户卷 / secretdata / 恢复卷）：装饰发生在唯一
  构造入口内部，与「节点标识内部自算 ⇒ 不可能漏接」同一先例。
- **`be.FS()` 次数不变** ⇒ R27 预算不变；不新增第二个 `ExternalBackend` 包装器（不触发
  R29/R61 的成倍维护）。账本底座始终用**未装饰的 `raw`** ⇒ 容量记账不受缓存影响。
- **封印在 capacity 之外**：源卷被封装后，`be.FS()` 的全部调用者继承封印装饰器；缓存位于
  capacity 之内 ⇒ 不会泄露被封数据，也不改变封印语义。
- 缓存层实现 `sync.FS` 全量 + `Inner()` + `sync.DecoratorCapabilities`（R21/R24），
  `ListDir`/`Stat`/`MakeDir` 透传（不制造第二套目录视图；`Stat` 唯一例外是 `awaiting_upload`
  与 `unverified && Rebuilt` 合成本地元信息——两者远端证据未确认；**非 `Rebuilt` 的
  `unverified`（代数回滚降级）Stat 仍透传远端**，与 OpenRead 可读本地的差异依赖后台核对
  收敛，这是安全优先的已知边界：Stat 被存在性门消费，合成本地存在性会误判远端有文件），
  `OpenRangeRead` 自行实现
  （4 MiB 对齐窗口，避免窗口读绕过缓存）。
- **区间读的已知边界**（本波登记，暂不修改）：
  - **远端大小短 TTL 缓存**（`FSOptions.SizeCacheTTL`，默认 2s，可设为负值关闭）：满窗部分
    条目命中需要一次远端大小确认，缓存避免 1 GB 顺序读（256 个 4 MiB 窗口）打 256 次 Stat；
    写/删/改名/显式失效按路径精确清掉。带外变更最坏在 TTL 内不可见（与 `ttl_verify` 同域）。
  - **条目窗口的外截短**：文件在缓存后被**带外截短**时，尾部窗口的部分条目仍会按旧长度
    被 `serveRange` 读到（大小确认只拦「请求终点越出远端大小」，不逐窗口复核内容长度）；
    收敛依赖 `ttl_verify`。整文件条目同理（其 Size 是填充时观测值）。
  - **读路径符号链接**（P2-2，安全根治）：条目打开一律**拒绝**路径上的符号链接，与旧
    `Pool.Lookup` 的 `Lstat` 同口径——缓存根内被放入的链接不得让读路径读到另一份缓存文件
    的字节。**不能依赖 `Root.OpenFile(..., O_NOFOLLOW)`**：Go 的 `os.Root` 在两平台都会把
    末段 `ELOOP` 交给 `checkSymlink` ⇒ 沿**根内**目标重新解析并跟随，只拒绝越根链接
    （WSL 实测：`link.bin -> target.bin` 相对链接能读到 target 字节）。实现按平台：
    - **Linux**：`openat2(RESOLVE_BENEATH|RESOLVE_NO_MAGICLINKS|RESOLVE_NO_SYMLINKS)`
      （内核 <5.6 回落逐段 `openat`）；**其他 Unix**：逐段 `openat(O_NOFOLLOW|O_DIRECTORY)`。
      判定与打开是同一次系统调用 ⇒ **无 TOCTOU 窗口**；路径上任一链接（含中间段）即未命中。
    - **Windows / js**：无 openat 等价物 ⇒ `Lstat` 判非链接 + `Open`（两次解析），
      存在「检查后换成链接」的窗口（最坏读到根内另一份缓存文件，`os.Root` 保证不越根）。
      该窗口由**启动期独占校验**兜底：盘根必须仅服务账号可写（Unix 校验 mode 无
      group/other 写；Windows 校验 DACL 未向宽派主体——World/Users/Authenticated Users/
      INTERACTIVE/LOCAL/任意域 Domain Users·Domain Computers——授予写类访问；sproxy
      **自建**目录时写入 protected DACL 阻断父目录继承，避免被继承的可写 ACE 误伤），
      校验失败 ⇒ 该盘不可用（缓存是加速层，不阻断启动）。Windows junction/重解析点不表现为
      `ModeSymlink`，但打开后 `IsRegular` 判定兜住（非普通文件 ⇒ 按未命中回源）。
      部署前提（见 `docs/config.md`）：盘根**及其父目录**均由服务账号独占（父目录可写可整体
      替换根，绕过本校验）；本校验只覆盖盘根自身 ACL。
  - **亲和与并发 `BeginWrite`**：文件亲和随「该文件全部条目已摘除」回收（淘汰/失效/自愈）；
    并发 `BeginWrite` 在回收后的同一瞬间可能重新 `Bind`，两者并发安全（`Bind` 首次绑定优先），
    无数据面影响。
- 状态：`clean`（可淘汰）/ `unverified`（重建后未核对，不可淘汰）/ `awaiting_upload`（已落本地、
  远端未成功，**不可淘汰、必须补传**）；状态库 `<storage_root>/meta/cache/<pool>.json`
  （清单：代数/`locals_complete`/分片名单）+ `<pool>.d/<N>.json`（按盘索引分片，独立子目录）
  + `<pool>.awaiting_upload.json`（该代完整 `awaiting_upload` 键集）+ `<pool>.access.json`（`accessAt`
  侧文件）的多文件快照（非 WAL；纯读不重写主快照；写序 awaiting_upload→分片→清单，代数不匹配时
  保守合并，绝不丢唯一副本）。池生命周期与文件锁在装配层（Unix 非阻塞 flock，被占用即禁用该池；
  Windows 降级为仅进程内互斥）；缓存故障一律 fail-open，不阻断启动与业务。
- **写面失效的两套语义（不可混用）**：
  - **前置失效**（`invalidateClean`，只清 `clean`/`unverified`）：用于「底层操作可能失败」的
    写面（覆盖写穿、Rename/Move/Copy/Link 的目标、RegisterMeta 前）——失败时目标路径上的
    `awaiting_upload` 是待补传的**唯一本地副本**，不能销毁。
  - **直传成功后失效**（`invalidateAfterPassthrough`，**对象精确**清该对象的整份条目
    **含 `awaiting_upload`**，不碰 `p/xxx` 这类同前缀的其它对象）：用于本层**放弃缓存写穿、把内容
    完全交给 inner 直传**且远端已成功的分支
    （`WriteFile`/`WriteIfAbsent`/`WriteFromStagedPath` 的 fail-open）。此时远端内容已由本次
    字节决定，旧 `awaiting_upload` 描述的是被覆盖的字节——留着会让 ① 读侧命中旧内容、② 补传回滚
    远端最新成功写入、③ `Stat` 继续合成旧大小使外层 `trusted` 的写后交叉校验删掉刚落的
    sidecar（读路径从此无校验）。该路径先用 `Store.KeyCountForFile`（O(1)）判空跳过全表扫描
    （20 万条目实测 135 ns/op vs 52 ms/op）。
  - 事务内「远端失败 + 本地完整」仍转 `awaiting_upload`（远端未变，副本是唯一真相）：与上面的差别
    不是状态本身，而是**远端是否已被本次写入替换**。
  - **sidecar 与主文件的写序**：`trusted.Wrap` 恒在**主文件写入成功之后**才写 sidecar；主文件
    失败则不落 sidecar，且**主动失效旧 sidecar**（旧 sidecar 描述的是被替换掉的内容：下层若
    保留了本次的新字节——如缓存 `awaiting_upload`——读路径会按旧 sidecar 校验而恒失配，下载永久
    失败；删 sidecar 退化为「无校验」，与 C1「宁可无校验、不可恒失配」同口径）。
  - **内容校验取「非合成 Stat」**：`trusted` 的写后交叉校验与 `UpdateMetaExtra` 前置校验要
    回答「**远端内容**是否仍与 sidecar 一致」，经 `sync.SourceStatter`（`SourceStat`，非合成）
    取事实；不可用时回落普通 `Stat`。**不能**用 `sync.Innermost` 下探——那会剥掉封印
    （`enclosure.SealFS` 读判定）与键映射（`PrefixFS`/`ownerFS`），让校验读到本不该可见的路径。
    `SourceStatter` 在 `DecoratorCapabilities` 聚合接口内 ⇒ 新增装饰器漏转发会在编译期失败。

### staging provider

`pkg/sync.StagingProvider`（能力接口，与 `StagedPathReuse` 同域）的唯一实现在
`pkg/volume/cache`：中间文件落 `<缓存盘>/.sproxy-staging/<rel>.<nonce>.tmp`，`CommitStaging`
把中间文件转正为 `clean` 条目——语义前提是**调用方已成功写入远端**（与写穿一致）。
装配层经 `sync.Innermost` 注入到外部上传后端（当前为 `baidupcs` 且其 `extra.local_root`
**未配置**时）；分配失败 fail-open 回退既有临时目录。已知边界：cloud 转存 / 备份 / 归档转存 /
分块上传在途文件**未接入**；外部上传同时经写穿 tee 回填 ⇒ 存在**瞬时 2× 池占用与写放大**
（已知取舍，消除需后续让 provider 与 CachedFS 共用同一 staging，未排期）。

### 密文子树缓存放行（`extra.cache.cipher_prefixes`）

`secretdata` 的密文内容路径形如 `<源卷>/s/<容器>/...`：首段是业务/容器名，**不属于 user 桶**，
因此自动推导的密文放行判据（前缀自身必须是 user 桶）对它恒不命中 ⇒ 该卷缓存**永不生效**
（2026-11-30 生产实测）。`persist_private: true` 也无效——内置排除在放行私密卷后**仍要求** user 桶。

逃生口是**操作者显式声明**：`extra.cache.cipher_prefixes: ["s"]`。安全前提由装配期**证明**而非假设：

- 前缀必须落在某个 `secretdata` 卷的**封印子树**内（enclosure 封印后只有 wrapper 能写 ⇒ 内容只能是
  密文）；卷不是任何 wrapper 的内容目标、或前缀越出封印子树 ⇒ **拒绝启动**（fail-closed）；
- 结构约束：非空、相对路径（无 `.`/`..`）、不以 `.meta` 结尾、不命中 `.sproxy-` 预留段；
  空前缀（整卷）不放行（整卷请用 `persist_private`）；
- 策略侧走**独立通道**（`BuiltinContext.ExplicitCipherPrefixesProvider`）：不查 user 桶形态，
  **也不要求 `Private`**（直链外部卷如 baidupcs 的 `volumeTypePrivate=false` 时同样生效），
  但保留 sidecar / 预留段拒绝；自动推导通道仍要求 `Private`（语义不变）。前缀经 provider
  实时查询（运行期新建 wrapper 立即生效）。

**推荐策略收紧**：`default_action: nocache` + 一条 `match: "^s/"` 的 `cache` 规则 ⇒ 只有密文子树
被缓存，明文路径零缓存。

### 核对与恢复 worker

- **缺失判定保守**（2026-11-30 生产实测修正）：外部后端的元信息查询可能瞬时不可靠，对**存在**的
  对象报「不存在」（启动期索引未就绪尤甚）。因此：① `Stat` 返回**空条目**按「不可判定」处理
  （条目保留，只有显式 `fs.ErrNotExist` 才算缺失）；② 判定远端不存在需要**连续两轮**核对佐证
  （`Entry.MissingRounds`，成功核对即清零；组内任一成员未达阈值则整组本轮不动）。
  旧实现「一条 ErrNotExist 即删」在实测中把池里 5 个有效条目删掉 4 个。
- 后台新鲜度核对：装配层按池 `ttl_verify`/`verify_budget` 调 `Pool.StartVerify`（`bindVolumeSet`
  之后、对外服务之前），`close` 时先清装饰器 → 取消 ctx → `recoverWG.Wait()`（等按卷补传退出）
  → `StopVerify` → 停淘汰 worker → 关池 → 释放盘锁。核对 `Stat` 经 `sync.Innermost(view)`
  直取**原始远端**（与补传同口径；`CachedFS.Stat` 对 `awaiting_upload` 与 `unverified && Rebuilt`
  会合成元信息，不能当远端事实），
  并合成「无稳定 mtime ⇒ 恒 0」，避免抖动误删。
  **同池多卷**：**受支持**（布局 v1 起）——缓存物理路径含卷名段（`<卷名>/<路径>`、
  `.sproxy-parts/<卷名>/...`、`.sproxy-staging/<卷名>/...`），同池多卷写同一相对路径互不覆盖。
  历史的一池一卷静态校验与运行期装饰守卫、开启路径 409 互斥均已移除。核对 `StatFunc` 以
  `EntryRef`（含 Volume）为参数、按 `ref.Volume` 路由到正确卷视图。旧布局（物理名不含卷名）
  由启动重建一次性迁移（`layout` 清单字段 + `awaiting_upload` 的 `LegacyPath` 双路径兜底），
  详见 `docs/config.md`。
- `awaiting_upload` 补传：注册为统一恢复协调器的 `Legacy{Kind:"cache"}`（R37 唯一编排），启动期全池
  扫描、运行期晚装配卷按卷触发；经完整装饰链的卷视图反向上传 ⇒ 容量账本 / 可信 sidecar /
  volumestate 失效齐全，但**不产生 files 域 checksum 台账 / 审计事件**。幽灵保护：重建来源
  （`rebuilt`）或写穿时远端已存在（`RemoteExisted` 保守记 true）的条目在远端缺失时**不复活**；
  远端后端普遍无 checksum 能力 ⇒ 这类 `awaiting_upload` 可能永久滞留且不可淘汰，运维出口是
  `POST /api/cache/purge`（body `{"volume": "<卷名>", "force": true}`；`force` 只从 JSON body 读，
  query 参数不被解析）确认远端内容后显式放弃本地副本。
- 库内不拉起裸 goroutine+ticker：worker 全部由装配层显式 `Start/Stop`（与 `pkg/recovery`、
  `pkg/server/scheduler` 同一纪律）。**唯一例外：缓存池状态库的合并落盘 flusher 与池同生命周期**
  （`Pool.Open` 自动启动 30s ticker，`Pool.Close` 先停 flusher 再同步收尾并 join）——因为
  `--ui-only` / 晚启动路径未必跑到装配层的 worker 接线，而状态库（尤其 `awaiting_upload` 记录）落盘
  不能依赖装配层是否执行到某一行；`StartFlusher`/`StopFlusher` 仅留给测试与特殊生命周期。
  `awaiting_upload` 提交另在 `commitEntry` 内**同步落盘**（唯一本地副本，不等 30s 合并窗口）。

## 可信卷（Trusted Volume：完整性 sidecar + 元信息隔离 + 卷级容量）

「可信卷」把「读回内容 == 写入内容」从**约定**升级为**结构性不变量**：服务端为每个文件维护一份
用户不可访问的整文件完整性证据（`FileMeta` sidecar），读路径逐分块校验，损坏**fail-closed**。
设计细节与已记档边界见 [docs/archive/2026-10-10-trusted-volume.md](./archive/2026-10-10-trusted-volume.md)。

### 数据模型与布局

- `FileMeta`（`pkg/files/meta`）：`Size`/`TotalSHA256`/`ChunkSize` + 逐分块 `{index,offset,size,sha256,md5}`，
  外加 `CTime`/`MTime`/`MediaType`/`Extra`。分块数上限与 sidecar 读取上限（64MiB）**自洽**——
  `ResolveChunkSize` 会为保证「写出即可读」上抬档位（1MiB…32MiB）。
- **sidecar 独立桶**：`<owner>/meta/<rel>.meta`（不是用户目录内的 `.meta`）——
  与用户真实 `*.meta` 文件不再冲突，且业务层经 `MetaBucketGuard` **结构性不可达** meta 桶。
- **键空间单一来源**：`volume.Location.FSPath()` 恒为 `<归一 owner>/<bucket>/<path>`；
  备份目标等「相对键空间」经 `prefixFS` 前缀化后才进可信链（防跨 owner 互覆与 Guard 误判）。

### 装饰器链与能力透传

按「最内层原始卷 → 容量 → 可信 → 守卫 → 业务」装配：

```
业务层 → MetaBucketGuard(TrustedVolumeFS(CapacityFS(原始 FS)))
                     ↑ staging 门卫按卷另行叠加（StagingQuotaGateFS）
```

- 每个装饰器**透明转发全部可选能力**（`meta.Provider`/`MetaExtraUpdater`/`RangeReader`/
  `DirectURLProvider`/`WriteIfAbsent`/`ReserveSpace`/`LocalVolume`/`Mover`/`Copier`/`Linker`/
  `StagingQuota*`），并由编译期断言 + 门禁 R21（`internal/archcheck/capability_parity_gate_test.go`）
  机械保证：新增能力接口若漏转发即报红（`BlockAccessor` 为一致豁免，理由见设计 §8）。
- **能力探测必须下探 `syncpkg.Innermost`**：装饰器无条件回显能力（透传契约）⇒ 直接对装饰层做
  类型断言恒真。这条纪律已修过三类失效：staging 门卫恒跳过、`RangeReader` 回落成死代码、
  `Provider` 探测失败。
- **卷内容一律经 `storage.Root`（或经 Root 的 FS 适配器 `server.NewRootFS`）**：`sync.NewLocalFS`
  是「任意目录 → 纯 os I/O」的适配器，用在**卷根**上会绕过 at-rest 加解密、封印、用户可见长度与
  容量接线——历史三个 P0 全出自这一类（DAV 面、备份源、同步本地侧）。该纪律由门禁 R26
  （`internal/archcheck/volume_root_bypass_gate_test.go`）机械保证：非测试源码中
  `NewLocalFS(...)` 的调用点必须登记并写明「为什么可以不经 Root」（与 R25
  `user_io_gate_test.go` 互补：R25 管「经 Root 但绕过用户可见入口」，R26 管「根本不经 Root」）。

### 读写路径保证

- **写**：上传（simple/multipart）、S3 网关 PUT/multipart、DAV PUT、块写、跨卷 copy/move、
  云转存、备份/恢复、回收站、sync push/pull 均在**同一写窗口**生成 sidecar；覆盖写场景
  必然**失效旧 sidecar**（否则旧 meta 描述旧内容 → 新内容永久校验失败、文件不可读）。
  写失败/序列化失败同样删旧 sidecar 退化为「无 meta」（可自愈）。
- **读**：`/download`、`/download/chunk`、S3 兼容网关 GET、DAV GET、外部卷服务端转发统一经
  `meta.VerifyReadSeeker` 逐分块比对；失败**主动中断连接**（`panic(http.ErrAbortHandler)`）+
  指标 `success=false`，绝不「200 + 截断内容」。
- **无 RangeReader 的回退定位**：`sync.StreamSeeker`（整流）与缓存回源 `CachedFS.fetchSegment`
  跳过前缀统一走 `sync.SkipPrefix`——底层句柄可 Seek（本地文件/解密流等）时 **O(1)** 定位；
  只有不可 Seek 的流才 `CopyN` 丢弃（否则大 offset 的随机读会先读完整前缀）。
- **加密卷（at-rest）**：默认下发**明文**（加密只在存储层，与 DAV/S3/分享/预览语义一致），
  `?ciphertext=1` 显式导出存储原样密文；尺寸/`Content-Range`/Range 一律按**明文坐标**
  （`storage.Root.LogicalSize`），密文坐标仅在 `ciphertext=1` 分支。
  **分块下载定位必须用 `Seek`（`SeekPlain` 跳块）**，不得 `CopyN` 丢弃前缀——后者会解密
  offset 之前的全部块（大文件末尾 4 MiB 分块 = O(offset) 解密）；`Seek` 失败按 416 处理。
  解密流定位本身也避免冗余重开：已在目标位置直接返回，未读时直接 `SeekPlain`，只有
  “已读后回退”才 close+open。
- **分块加密帧格式的唯一实现 = `pkg/cipherstream`**（`[magic][4B chunk]` + 逐块
  `[4B len][nonce|ct|tag]`）：服务端 at-rest 加密卷（`pkg/sync.EncryptedFS`、
  `pkg/storage.EncryptedRoot`）、归档 cipher、客户端 E2EE 共用**一份**实现，**仅魔数不同**
  （域分隔：不同密钥域互不可解）。随机访问（`SeekPlain` 明文偏移定位，跳块只读长度头
  + Seek、不解密）与尺寸探测（`PlaintextSize`）同属该包（`random_access.go`）。
  跨实现密文互通由 **R59** 行为锁守住（旧「源码逐字一致」门禁已废弃：那是重复的症状）。
- **降级可观测**：sidecar 缺失（升级后存量文件）记 Debug、读失败/畸形记 Warn；`skip_verify`
  只关读侧校验、不关 meta 生成与桶隔离。

### 卷级容量

- 配置卷/用户卷容量在 **FS 层**（`capacity.CapacityFS`）统一强制：写入累计、删除/覆盖/改名/
  服务端 Copy 释放、未知长度按实测结算；计数快照持久化（`rename` + fsync 父目录）+
  损坏/版本不识标记（Warn，避免静默归零后可超额）。
- 外部卷覆盖写按**净增**探测（`externalReserveNeed`），避免「写满即永久 507」。
- S3 网关单对象 PUT 与 multipart complete / 版本恢复一致走 **owner Scope + 卷池双账本**。

### 本地 staging 配额

外部卷上传/同步先落本地暂存 → 必须防本地盘打满：`ApplyStagingQuota` 按**最内层原始卷**三分支——
显式豁免（`StagingQuotaExempt`，如 s3 流式直传）、自管（`StagingQuotaCapable`，如 baidupcs，
per-request/per-owner 门卫包装）、否则强制 `StagingQuotaGateFS`（fail-safe 宁多勿漏）。
staging 独立 Scope 但**挂在全局池之下**（受 `max_storage_bytes` 约束）。

## 真实存储审查（逻辑 ↔ 物理落点，2026-11-04）

secretdata 卷的物理布局刻意不可读（随机容器名、`q`/`z` 标记、meta pad、嵌套容器），
运维/审计无法直接回答「这块盘上的文件是干什么的」。新增**可选能力**统一表达该问题：

```go
// pkg/volume/inspect.go
type StorageInspector interface {
    Trace(ctx, rel string, mode InspectMode) (*PathTrace, error)      // 逻辑 → 容器/meta/分块/parity
    Explain(ctx, realRel string, mode InspectMode) (*RealExplanation, error) // 真实路径 → 用途 + 归属
}
```

- **落位**：`pkg/volume` 定义契约，`pkg/volume/secretdata` 是唯一布局实现；
  `pkg/server`（两条只读路由）+ `pkg/client` + `cmd/sclient volume trace|explain` 只做薄编排。
  布局知识**不得**在装配层/CLI 复制（否则必然与写路径漂移）。
- **模式**：默认 `InspectIndex`（只读索引）；`InspectDisk` 对比磁盘并输出差异码
  （`blob_missing` / `blob_orphan` / `size_mismatch` / `meta_unreadable` / …）。
- **安全**：只解 meta 不读内容；真实路径越界显式拒绝（`ErrOutsideVolume` → 403）；
  只读（无删除/修复）；差异码不是删除建议（回收走 GC）。
- **未实现能力的卷** ⇒ `501 not_inspectable`，绝不返回空结果（空结果会被误读为「没有落点」）。
- 设计：`docs/archive/2026-11-04-secretdata-storage-inspection.md`。

## 云下载内核（PikPak hybrid）与任务处理

**同一内核、两个入口**：sproxy 云端下载与 CLI `pikget` 共用 `pkg/volume/ext/pikpak` 的
`HybridDownloader`（分片规划 / manifest / GCID 校验 / 416 边界探测 / 账号回落 / 进度 WAL 均为一份实现）。
默认参数由 `TestPikpakHybridDefaults_MatchPikget` 锁定一致，任一侧改默认值未同步即红灯。

- **分享优先**：`[0, shareEnd)` 走匿名分享直链（免账号配额、更快），其余走账号区；分享段失败才降级账号。
  `shareEnd` 由 416 边界探测决定（`share_ratio=0` = auto），**边界可落在 1 MiB 子块内部**——
  一个 chunk 跨越边界时拆成「分享段 + 账号段」两段下载。
- **1 MiB 子块续传**：manifest 记 `blocks` 位图（每 chunk ≤64 位），中断后只补缺失子块，
  连续缺失合并成一次 Range；旧 manifest（无位图）按整块未完成处理（零回归）。
- **chunk 自适应**：`chunk_size=0`（默认）⇒ 取满足 `ceil(total/chunk) ≤ 20` 的最小 2^k MiB
  （2–64 MiB），页面「一行一个 chunk」恒 ≤20 行；续传沿用 manifest 记录的几何（防 offset 错位）。
- **完整性**：整文件完成后按候选块大小复算 GCID 与权威 hash 比对；失配默认**清续传状态从零重下一次**
  （`disable_reset_on_gcid_mismatch` 可关），仍失配则按 `content_mismatch` 保留产物转人工。
- **损坏定点修复**：`downloader.Rebuilder` 能力（`RebuildTo`）——`completed+damaged` 任务先做
  零尾扫描 + 定点补片，修好跳过整份下载，失败回落整份下载。

**任务生命周期与人工处理**：`pending → downloading → completed | failed | cancelled`（失败保留 7d）。
**取消 = 中断**（保留断点与账本，可续传）；**删除 = 清理**（删文件并归还配额）——一个操作只控制一个行为。
同一 URL 重提：进行中任务复用；7d 内 failed/cancelled **复活并保留进度**；completed 且转存目标存在 ⇒
幂等短路。失败任务支持四种人工动作（`POST /api/cloud/tasks/{id}/actions`，见 `docs/api.md`）：
`retry_download`（退回下载阶段续传）/ `retry_transfer`（仅重做转存，产物须在盘）/ `rotate_source`（换源）/
`discard_partial`（清残留重下）。**断点策略**：瞬态失败（源不可达/限流/认证）默认**保留**已下字节
（`cloud_discard_partial_on_transient_failure: true` 可改回"失败即删"），因此 `retry_download` 真能续传；
完整性不符/磁盘满/取消会清理残留，此时动作提示会明确写「从零重新下载（无可续断点）」。

**进度观测**：任务内环形采样（10s 节流、阶段变化立即采样、上限 240 点，随任务持久化）+
`GET /api/cloud/tasks/{id}/progress?since=` 增量拉取；分块状态经 `pkg/downloader.WithChunkProgress`
（ctx 通道，按任务隔离）上报，驱动 v2 速率曲线与 1 MiB 块矩阵。指标：
`sproxy_cloud_task_actions_total{action,result}`、`sproxy_cloud_task_failed_total{reason}`。

## 统一转存（归档 = 转存 + 预处理）

**单一管道**：`源(source) → [可选预处理] → 目标卷(destination)`。无预处理 = 纯转存（individual）；
有预处理 = 打包后转存（旧「归档」概念升级）。预处理经 `pkg/transfer` registry 选型——内置
`tar`（压缩 gzip/zstd/brotli + 可选加密 aes-256-gcm）。

三个云端归档端点共用同一执行核心 `Handlers.cloudArchiveToVolume`：
`POST /api/cloud/tasks/{id}/archive`、`POST /api/cloud/archive`、`POST /api/cloud/groups/{id}/archive`；
请求体 `target_volume` + `target_path` 指定转存目标（空 = 落租户 archive 桶，既有行为零回归）。

**目标卷写视图**——单一出口 `Handlers.externalVolumeTransferFS`（与 cloud 下载转存共用，防解析漂移）：
- `trusted.Guard(trusted.Wrap(be.FS()))`：meta 恒生成 + meta 桶隔离；外部源卷封印经装配处
  `enclosure.SealBackend` 注入 ⇒ `be.FS()` 自动继承封印。
- 目标键经 `volume.ResolveUserLocation`（恒 `<owner>/user/<rel>` 前缀 + 路径安全），与读路径
  `resolveExternalDownload` 同键空间 ⇒ 产物可经 `/download` 命中（外部卷不进本地文件索引，
  故不出现在 `/api/files` 列表）；`target_path` 可含子目录，空 = `archive/<归档名>`。
- 本地 staging 配额（`ApplyStagingQuota`；长度未知的打包流由 gate 的 `reservingReader` 按实测
  增量预留 + 背压）+ `transferWriteLock`（per-(owner,rel)，与 HTTP/DAV/S3 同键空间）+ 目标卷
  `ReserveSpace` 预检（装饰器链未实现 → `ErrUnsupported` 跳过）。
- 拒绝静默覆盖：`WriteIfAbsent` 优先（同名 → 409）；`secrets` 密钥卷、未声明协议、空 scheme
  fail-closed。转存不占租户 archive 桶（仅 `cloud_archive_max_bytes` 上限校验）。
- 加密密钥来自 `archive.key_file`（与 `/api/archive` 同约定）；`encrypt`/`cipher`/`compression`/
  `target_path` 仅与 `target_volume` 同用（否则 400，防静默忽略），且 `cipher` 须与 `encrypt`
  同用（单独指定不加密 → 400）；加密产物命名追加 `.aes`（`<名>.tar.gz.aes`，不再伪装成可直接
  gunzip 的 `.tar.gz`）。CLI 用**卷 URI 路径**（`--target <卷名>:/<路径>`，
  cd/mv 同规约）指定，客户端归一为 `target_volume`/`target_path`（协议层不解析 URI）。

**未落地**：图片组「每文件一分块」封装（设计方向 A/B 待 #34 详设）；Web UI 未暴露转存目标。

## 远端派生状态缓存与删除失效纪律（2026-10-27）

仓库持有若干「从远端/对象内容派生出来的本地状态」。按**陈旧后果**分四类，决定各自的失效强度：

| 类别 | 定义 | 陈旧后果 | 允许的过期强度 |
|---|---|---|---|
| **A 内容派生值** | checksum / size / mtime / 明文块 | **安全**：错误「一致」放过被篡改文件；错误「不一致」误拒合法操作 | **强一致或 fail-closed**，禁止乐观复用 |
| **B 句柄/凭据** | dlink URL、access token | 可用性失败，失败可观测可自愈 | TTL + 失败自愈 |
| **C 结构视图** | 目录树 / 文件索引 / 聚合列表 | 幽灵条目、看不到新文件 | 中（必须有收敛路径） |
| **D 聚合账本** | 配额用量、容量计数 | 假 507 / 过度准入 | 强，但有界漂移 + 对账 |

判定口诀：*能导致「把坏数据当好数据」的是 A 类，必须强一致；只影响「这次失败下次再试」的是
B 类，TTL 就够。*

### 产出契约（谁能零成本给就必须给）

- `sync.Entry.Checksum` **允许为空**（= 未知，调用方按需 stat）；但底层能在**列举时零额外
  I/O** 给出整文件 SHA-256（内存态）的卷**必须填**（secretdata 的 `Original.SHA256`）。
- `ChecksumType` 必须自述算法：`baidupcs` 的 `etag` **不得**填入 `FileInfo.Checksum`
  （非整文件 SHA-256，会造成错误校验语义）；无法零成本取 SHA-256 的卷保持 unknown，
  由消费方 stat 兜底（三段式：给了用 / 没给现取 / 仍拿不到明确拒绝）。

### 消费侧三段式（任何需要 checksum 才安全的写操作）

```
① 调用方给了 → 用；
② 没给 → Stat / FileMeta 现取（A 类禁止用缓存猜）；
③ 仍拿不到 → 明确拒绝（fail-closed，不静默跳过校验）。
```

前端 `resolveOpChecksum` / CLI `FileClient.resolveDeleteChecksum` 即此形状。

### 删除三段式（顺序不可颠倒）

```
① 前：校验（删除前现取的 checksum；crossCheckExternalChecksum 用 sidecar 记录值比对 =
      「防误删」而非「防篡改」——API 文档须显式声明）
② 中：删远端。失败 ⇒ 本地一律不动（不释放配额、不清缓存），保持可重试
③ 后：失效本地派生状态（确认成功后才执行；单项失败只 Warn + 记指标，绝不回滚 ②）
     a 内容缓存（块/窗口/明文）→ 即时清
     b 结构视图（索引/列表缓存）→ 即时清
     c 句柄（dlink/token）→ 即时 clear key
     d 账本（配额/容量）→ 用删除前实测字节释放（与写侧同源口径）
     e 审计/事件 → 发布
```

**最重要结论**：*凡是**本进程之外**可能被删除的东西（外部卷、多实例共享卷、用户直接用网盘
App 改的卷），其派生值要么不缓存、要么有 TTL/重扫——不能靠「我删的时候记得清」。* A 类不缓存
（每次现取）；B 类 TTL+自愈；C 类需重扫（secretdata 索引 `loadIndex` 只在挂载时跑一次；
多进程/外部改动收敛由设计文档 §6 的裁定覆盖）；D 类靠对账。

## 作用域分层（Global / Server / Assembly）

> 2026-10-30 起生效（server 治理 S1）。解决的是「**命名声称的作用域**与**实际消费者**不一致」：
> `pkg/` 下曾有约 40% 的代码只有 `cmd/sproxy` 可达，却与真正的通用能力混在同一命名空间。

### 三层定义

| 作用域 | 判据 | 命名空间 | 允许导入 |
|---|---|---|---|
| **Global** | 与进程无关的能力；`sproxy` / `sclient` / `sproxy-mcp` / tools 任一可消费 | `pkg/<capability>` | 只能导 Global |
| **Server** | 只在 sproxy 服务端进程内有意义 | `pkg/server/<capability>` | Global + Server（**不得**导装配根） |
| **Assembly** | 只做装配、路由注册与生命周期 | `pkg/server`（根包，精确匹配） | 全部 |
| **Private** | 单个二进制私有 | `cmd/<bin>/internal/...` | 该二进制子树 |

### `pkg/server/<domain>` 命名规范（R79 门禁）

装配根瘦身会持续新增子包，**命名必须一次定准**，否则每次都要返工改名。实测踩过的坑：
`clusterapi` 与 `pkg/volume/ext/cluster` 撞名、`meshapi` 与 `pkg/tunnel/mesh` 撞名、
`issuesapi` 与既有 `pkg/server/issues` 语义重叠。

**三条规则（`internal/archcheck/server_pkg_shape_test.go` 强制）**：

| # | 规则 | 理由 |
|---|---|---|
| 1 | **包名全仓唯一** | Go 在同一文件引用两个同名包必须起别名，是长期摩擦源 |
| 2 | **禁止 `api` 后缀** | HTTP 面是**域的一部分**（先例 `ai`/`share`/`verify`/`cloudtasks`），不是独立层；`xapi` 会诱使「领域包 + api 包」双份状态 |
| 3 | **有既有领域包时必须并入** | `pkg/server/<x>` 已存在 ⇒ HTTP 面放同包，不得新建 `pkg/server/<x>api` |

**撞名时的正确做法 = 职责后缀**（不是 `api`）：

| 场景 | 命名 |
|---|---|
| 集群**协调**（凭证下发/索引同步） vs 集群**存储后端** | `clustercoord` vs `cluster` |
| mesh **只读视图** vs 隧道 **多路复用** | `meshview` vs `mesh` |

白名单 `pkgNameCollisionBaseline` 冻结两处**既有**冲突（`enclosure`、`s3`），棘轮只减不增。

### 运行时依赖治理（是否建中央 `runtime` 包）

**结论：不建。** 实测装配根的 116 个聚合字段里，被 ≥5 个文件使用的只有 15 个，且其中 14 个
的类型**已定义在合适的层**（`volSet`→`pkg/volume/registry`、`credentialRing`→`pkg/accesskey`、
`cloudMgr`→`pkg/cloud` …）。真正未解的是**共享容器的实例归属与生命周期**，不是类型放在哪。

推荐形态（三层，各司其职）：

| 层 | 职责 |
|---|---|
| 容器层 | 持有**有生命周期**的共享实例（卷集合 / 存储管理 / 凭据环 / 缓存池 / 作业注册表 / 调度器） |
| 域层 | 每域私有 `Deps`（**函数类型**窄接口，3~10 项）+ 实现 + `Routes()` |
| 装配层 | 构造容器 → 按序 Start/Close → 把容器**折叠成每域 Deps 的函数** |

**反模式**：`pkg/server/runtime` 中央结构体会成为 god object —— 把「装配根单点耦合」扩散成
「每个域包 → runtime → 所有兄弟域包」的**全图耦合**；且 `cacheWiring`（有 Close）、
`scheduler`（有 Start/Stop）、`cloudMgr`（有 Shutdown）生命周期不同，塞在一起必然退化为
「装配根仍要管」。落地形态即 `pkg/server/deps.go` 的 12 个值嵌入分组（见下节）。

### 装配根瘦身（阶段收尾）

`pkg/server` 根包是**装配层**，只应承担：Deps 聚合、路由注册、中间件、生命周期。

| 里程碑 | 文件 | 行数 | `func (h *Handlers)` |
|---|---|---|---|
| 起点（2026-12-05） | 153 | 38,746 | 630 |
| **当前** | **125** | **27,990** | **562** |

累计 **-28 文件 / -10,756 行（-27.8%）/ -68 方法**，下放 **19 个域 + 1 容器**：

| 包 | 说明 |
|---|---|
| `issues` / `ops` / `clustercoord` / `meshview` / `trash` / `metaaudit` / `hubview` / `relaystream` / `backends` / `externalsource` / `uservolume` | 前 11 域（P1–P3） |
| **`volumecache`** | 缓存域整体（5,563 源 + 5,000 测试行，装配根 -5,726 行）|
| **`signaling`** | hub 信令面（零 `h.` 引用的独立类型）|
| **`chunkrepair`** / **`notify`** | HTTP 面并入已有领域包（R79）|
| **`uiprefs`** | 用户页面配置（完全自包含）|
| 容器 `jobreg` + 类型收敛 `downloadPath`→`files.DownloadPath` + 懒建锁 1→5 把 | 横切 |

**反回退门禁 R78**：`internal/archcheck/assembly_ratchet_test.go` + `assembly_budget.tsv`
—— 文件数 / 行数 / `Handlers` 方法数**只减不增**；拆完一个域须下调对应上限。

#### 可拆判据（实测沉淀，会话内 20 条精华）

| # | 判据 |
|---|---|
| 1 | 可拆性看 **`h.xxx` 引用数 ≤ 8**（不是 deps 分组数 —— `backupview` 域只 2 组却 16 字段）|
| 2 | 必须同时 grep 三类：`h.` 引用 · **包内自由函数/类型** · **接收者类型混用**（零 `h` 引用 ≠ 零外部符号）|
| 3 | 同文件混用两种接收者（`*Handlers` / `*Wiring`）⇒ **先按接收者拆文件再搬** |
| 4 | >2,000 行且 API 层依赖其内部 ⇒ 先做「公开 API 表面」接口收敛 PR，再整包搬 |
| 5 | 同包内源码与测试**不可分割**（Go `package` 决定搬走源码⇒同包测试立即失效）|
| 6 | 纯拆文件会触发按文件数/行数的棘轮 ⇒ 棘轮无法区分「新增逻辑」与「拆分文件」时不做纯拆 |
| 7 | 搬域后必须补「本包语义」单测（根包测试通过 ≠ 新包有覆盖）|
| 8 | **写了访问器 ≠ 用了访问器**：零值 `&Service{}` 的 nil 安全必须逐个调用点替换 + `TestDeps_NilSafe` |
| 9 | 域内含 HTTP 面的包，可搬迁性取决于 HTTP 方法是否已 Service 化（挂 `*Handlers` ⇒ 测试必留根）|
| 10 | 搬 API 层若牵出的是**另一个域的核心类型** ⇒ 停手，先下放那个域 |
| 11 | **搬迁后必须按「测试函数名」与 master 逐一 diff**（只看文件 rename 成功会丢测试）|
| 12 | **`cmd/sproxy` 是独立 module** ⇒ 根目录 `go vet ./...` 不覆盖；改导出符号后必须 `make check-format` |

#### 下放必查门禁清单（7 项）

1. **R78** `assembly_budget.tsv`（files / lines / handler_methods）
2. **R6/Layering** `Layers` + `Managed`（新包必须**同时**登记，否则 R1/R3 对该包失效）
3. **R35-a** `audit_calls.tsv`（装配层新增 `RecordAudit` 映射点要计数；包内文件路径迁移也要改）
4. **R35-c** 审计类型/常量唯一实现在 `pkg/audit` ⇒ 包内别定义 `auditResult*`（写字面量）
5. **state_write_gate** 豁免清单（路径迁走会变悬空条目）
6. **user_io_gate** 白名单
7. **`make notest`** 新包必须有测试文件

#### 每域统一形态（避免各写一套）

| 项 | 形态 |
|---|---|
| 路由适配 | `xxxRoute((*pkg.Service).Method)` 单向泛型适配器，**避免 N 个只做转发的薄方法** |
| 装配态 | 少（≤6 项）且装配期一次写入 ⇒ **字段 + `Set*` 注入**，不用 Deps 闭包（字段让包内测试可 `&Service{}` 零值构造）|
| nil 安全 | 全部访问器 nil 安全 + 既有调用点保留 `Handlers` 方法做转发（关闭流程/事项执行器零改动）|
| 审计事件 | 包内 `Record`/`Event` 结构 + 装配层字段映射（不占 `pkg/audit` 命名空间）|

#### R80 装配层域服务初始化门禁

`pkg/server/assembly_service_fields_test.go`：扫描路由适配器体内的 `fn(h.<field>, ...)`
—— 这些字段就是「nil 立刻 panic 成 500」的域服务；断言它们都出现在 `Handlers{...}` 字面量里。

**为什么需要**（2026-12-07 实测事故）：`chunkRepair` 字段声明后忘记初始化 ⇒ 适配器把 nil
传给 handler ⇒ `s.volSet` 解引用 panic ⇒ 被 recoverMiddleware 变成 500。
**包内单测抓不到**（测试直接 `&Service{}`），只有 E2E 真实装配能暴露。

**判据选择（两次试错）**：不能用「deps.go 里类型名以 `Service` 结尾」（会把后置 `Set*`
注入的 `filesSvc`/`backendsSvc`/`trashSvc` 也算成必须构造期初始化 ⇒ 大面积误报）；
正确判据是「路由适配器把它当接收者」。

#### 剩余结论

**易拆域已全部完成。** 剩余大文件（`tier_manager` 355 / `credentials_handler` 806 /
`backup_api` 626 / `auth` 731 / `volume_settings_api` 545 …）的 `h.` 引用都 ≥ 7，
且都耦合**卷移动 / 认证 / 配额**等核心域 —— 属「横切能力上移到 `pkg/`」的架构动作，
与本方案的「搬文件」性质不同，不再按域下放。

### 命名规则（新增包必须遵守）

1. 被 `cmd/sclient` 或 `cmd/sproxy-mcp` 可达 ⇒ 才可放 `pkg/<capability>`（Global）；
2. 只被 `cmd/sproxy` 可达 ⇒ 放 `pkg/server/<capability>`；
3. 两个二进制都可达 ⇒ Global，且**不得**反向依赖任何 Server 包；
4. 只服务单个二进制的 ⇒ `cmd/<bin>/internal/<capability>`。

反例（曾出现/差点出现）：`pkg/config`（实际是 server 配置 schema）、`pkg/httpapi`
（HTTP 面只有服务端有）、`pkg/service/*`（`service` 是层名不是能力名）。

### 可执行边界（门禁）

| 门禁 | 断言 |
|---|---|
| **R1**（`arch_test.go`） | 已登记包不得导入层级更高的已登记包 |
| **R2** | 子包只允许父域子树与装配层导入（`pkg/server/config` 登记为 `pkg/server` 子包） |
| **R4** | `pkg/**` 中不在 `pkg/server/**` 的包不得导入 `pkg/server/**`（Global 不依赖 Server） |
| **R6**（`server_scope_gate_test.go`） | `pkg/server/**` 子包不得导入装配根 `pkg/server`；且每个子包必须在 `Levels` 登记 |

依赖方向固定为单向：

```
pkg/server（装配根） ──▶ pkg/server/<cap> ──▶ pkg/<Global>
```

### 横切能力：`internal/httpjson`（JSON 响应写出唯一实现）

JSON 响应写出曾有 **5 份**等价实现：装配根 `sendJSONResponse`（328 处调用）、
`pkg/files.Service.sendJSON`（146 处）、`pkg/server/ratelimit` 的 429 回包（因无法反向
import 装配根而字节级复制，见 #988）、`pkg/server/cloudtasks.writeJSON`、
`pkg/server/remotefs` 的两个本地 helper；另有 41 处「先设 Content-Type 再
`json.NewEncoder(w).Encode`」的裸写（无 500 兜底、各自复制日志/状态码逻辑）。

现全部收敛到 `internal/httpjson`（L0，零 `pkg/*` 依赖）：

| API | 用途 |
|---|---|
| `Send(w, status, v)` | 写 JSON 响应，告警日志用包级实例（装配根经 `SetLogger` 注入） |
| `SendOpt(w, status, v, Opt)` | 同上，可指定 `Logger` / `Handler`（失败日志属性）/ `Msg`（日志文案）/ `Attrs` |
| `SendErr(w, status, v, Opt) error` | 同上，但返回序列化/写出错误（「写失败必须被调用方感知」场景，如信令不得消费未送达消息） |
| `SendError(w, status, msg)` | 写 `{"error": msg}`（429/错误回包） |
| `WriteBody(w, status, body)` | 写出**已序列化**字节（缓存命中的预序列化体，避免二次序列化） |

契约（按字节断言，不得改）：成功路径无尾随换行；序列化失败 → 500 + 固定错误体
（**带**尾随换行，沿用 `json.Encoder` 形态）+ Warn 日志（文案/handler 属性可经 `Opt` 保留）。

门禁 **R54**（`json_response_gate_test.go`）从棘轮升级为**硬禁止**：非测试源码出现裸
JSON 响应写即红（基线表已删除）；豁免 `internal/httpjson/`（实现本体）、`pkg/testutil/`
（外部服务替身）、`cmd/`（CLI stdout，`w` 是 `io.Writer`）。

### 当前落地状态（S1 配置 / S2 通知 / S3 调度器 / S4 Handlers 分域 / S5 S3 / S6 WebDAV / S7 AI / S8 分享 / S9 指标 / S10 巡检 / S11 用量统计 / S12 告警引擎 / S13 归档助手 / S14 跨 hub 转发 / S15 前置 文件锁原语 / S15 限流 / T1 跨节点读写面 / T3-a 凭据存储与主密钥解析 / T3-b 封装卷翻译与装配）

- `pkg/server/config`：配置**数据模型**（55+ 类型）、`Default`/`SetDefaults`、`Validate`
  及其校验/派生辅助（`ParseVolumeACL`、`ReadListenerPins`、`ParseMaintenanceWindow`、
  `IsLoopbackHost`、`ValidateIPList`）、`Load*`/`SaveConfig`。
- `pkg/server/config_alias.go`：**迁移期兼容层**（类型/常量别名 + 4 个转发函数），
  让 `pkg/server` 存量 100+ 文件与 `cmd/sproxy` 零改动。
  **移除条件**：后续切片逐个搬入 `pkg/server/<cap>` 后删除本文件，新代码直接 import
  `pkg/server/config`。
- 共享 IP 工具下沉 `pkg/netutil`（`ParseIPNets` / `AllowIPsCoverLoopback`）；
  配额桶名单下沉 `pkg/storage`（`QuotaBucketNames`）——两者都是 Global 能力，
  不应留在 server 作用域。

**S2：通知域（`pkg/server/notify`）**

- 迁入：`NotifyCenter`（注册表/规则路由/去抖/重试/有界历史）、全部渠道实现
  （wecom/serverchan/email/webhook/alertmanager/grafana）、webhook 签名、RSS/Atom feed 渲染。
- **依赖倒置**：通知域只接受自己的 `notify.Event`（Action/Object/Result/Detail/TS），
  装配层在 `RecordAudit` 里做一次字段映射——通知域不反向依赖 `AuditEvent`/装配层（R6）。
- HTTP 面随 notify 包下放（`pkg/server/notify/handlers.go`：history/test/feed 三个端点 + feed token
  门禁；路由由 `routes.go` 经 R38 分类注册），装配层只做依赖注入。
- 装配层直接 import `pkg/server/notify`（`NotifyCenter`/`Notifier`/`NotifyMessage`/`Event`）；
  迁移期别名 `notify_alias.go` 已删除。
- HMAC-SHA256 下沉 `pkg/cryptox.HMACSHA256`（S3 SigV4 与 webhook 签名共用单一实现）。

**S3：统一周期任务调度器（`pkg/server/scheduler`）**

- 迁入：`Scheduler`/`Task`/`TaskFunc`（周期任务注册、单飞防重入、panic 恢复、维护窗口、
  优雅停止 + `FinalRunOnStop`），零 `pkg/*` 依赖（L0）。
- 装配层保留周期任务的**注册内容**（uploading 清理 / version-gc / trash-gc / share-cleanup /
  usage-flush），任务描述直接使用 `scheduler.Task`；迁移期别名 `scheduler_alias.go` 已删除。

**S4：`Handlers` 分域依赖（`pkg/server/deps.go`）**

- 100+ 扁平字段收敛为 **12 个值嵌入分组**：`coreDeps` / `httpDeps` / `authDeps` /
  `filesDeps` / `volumeDeps` / `cloudDeps` / `shareDeps` / `hubDeps` / `clusterDeps` /
  `auditDeps` / `aiDeps` / `opsDeps`。
- **值嵌入 + Go 字段提升**：`h.volSet` 等 580 个方法调用点与全部 `Handlers{...}`
  字面量零改动（Go 1.27 支持在复合字面量中初始化提升字段）。
- 每个分组就是**未来切片的 Deps**：搬 `volume` 切片时把 `volumeDeps` 变成
  `volume.Deps`，字段名即注入点，无需再拆结构体。
- 门禁 **R7**（`handlers_deps_gate_test.go`）：Handlers 直接字段数 ≤ 12、每个字段必须是
  嵌入的 `*Deps` 类型——新依赖必须加到 `deps.go` 的分组，禁止 god object 回归。

**S5：S3 兼容网关（`pkg/server/s3`）**

- 迁入：SigV4 验签、对象/桶读写、multipart（在途 part 双账本 + complete 结算）、列表与 Abort。
- **依赖倒置**：`s3.Deps` 注入 `Volumes/Credentials/TenantFor/VolumePoolForTenant/QuotaScopeFor/
  FileService/Meta/WithAuditVolume`；`MetaPolicy` 是 sidecar 策略的窄接口（装配层用
  `filesMetaPolicy` 适配），网关不反向依赖 `pkg/server`（R6）。
- 共享词汇上移：`ChunkPrefix`/`PartSuffix` → `pkg/storage`；用户可见读写直接调 `pkg/rootfs`
  （原 `pkg/server` 薄包装不再需要）；HMAC 走 `pkg/cryptox`。
- 装配：`pkg/server/s3_wiring.go` 的 `h.s3Service()` 构造 Deps；路由注册 `s3Service().Handler`。
- 白盒单测（part 账本）随迁 `pkg/server/s3`；HTTP 集成测试保留在装配层（经公开入口）。

**S6：服务端 WebDAV 挂载面（`pkg/server/dav`）**

- 迁入：`/dav/` 挂载（多卷 `?volume=` + 默认卷 ACL 同口径）、`davMetaFS` 装饰器
  （写/删/改名后 sidecar 联动、目录 MOVE 整棵 meta 子树迁移）。
- **依赖倒置**：`dav.Deps` 注入 `Volumes/TenantFor/DefaultVolumeAllows/FileService/
  Meta/QuotaScopeFor/WithAuditVolume/OwnerFromRequest`；`MetaPolicy`（`WriteMeta` +
  `SweepMetaTmp`）由装配层 `filesMetaPolicy` 适配，装饰器不反向依赖装配层（R6）。
- 装配：`pkg/server/dav_wiring.go` 的 `h.davService()`；路由 `authMiddleware(davService().Handler)`。
- 白盒装饰器测试随迁 `pkg/server/dav`（`MetaPolicy` 用测试替身）；HTTP e2e 保留装配层。

**S7：AI 域（`pkg/server/ai`）**

- 迁入：文件洞察（`AIInsight` + 缓存）、告警建议器（`AIAdvisor`）、AI 配额（`AIQuota`）、
  AI 派生数据隐私（`AIPrivacy`）、事件消费端（`AIEventConsumer`）。
- **依赖倒置**：事件源用 `ai.EventSource`（装配层把 `EventBus` 快照转成 `ai.FileEvent`），
  AI 域不反向依赖装配层（R6）。
- HTTP 面（summarize/tag/privacy/quota）保留装配层，经 `ai_alias.go` 别名与
  `AIInsight` 的 `Enabled/Cache/Quota/Advise` 访问器调用。
- 白盒缓存测试随迁 `pkg/server/ai`；handler/事件测试保留装配层（迁移期别名）。

**S8：分享存储（`pkg/server/share`）**

- 迁入：\`Store\`（进程内 + 落盘）、\`StateBackedStore\`（集群 StateStore 后端）、\`Link\`/\`Spec\`/
  \`StoreIface\`、持久化格式与过期/容量淘汰。
- 装配层保留 **HTTP 面**（create/access/list/revoke），直接使用 `share.Store`/`share.StoreIface`/
  `share.StateBackedStore`（含 `NewStateBackedStore`）；分享域常量
  （`share.MaxShareTTL`/`share.MaxShareEntries`/`share.MaxShareBodySize`）与存储同源。
  迁移期别名 `share_alias.go` 已删除。
- 白盒持久化测试随迁 \`pkg/server/share\`；HTTP/e2e 测试保留装配层。

**S9：运行时指标注册表（`pkg/server/metrics`）**

- 迁入：`Metrics` 注册表（计数器/直方图/标签组）、`XferMetrics`/`XferConnMetrics`、
  `RebalanceProgress`、渲染辅助（`WriteMetric`/`WriteLabeledCounter`/`WriteHistogram`/
  `WriteGaugeSamples`/`WriteReadLoopBlock`/`WriteHybridMetrics`/`WriteGCIDMetrics`）、`RenderSLOMetrics`。
- `/metrics` HTTP 面、中间件与需要装配态的渲染段（卷水位/索引缓存/hub 节点）留在装配层，
  直接使用 `metrics.Metrics` 与导出的渲染辅助（`metrics.WriteMetric` 等）；迁移期别名
  `metrics_alias.go` 已删除。
- **账本分片求和缓存**（`pkg/volume/capacity/ledger.go` 的 `shardSums`）：`Total()` 对每个分片
  只做 `Stat`（size+mtime），未变化即复用行和；分片只追加 ⇒ size 单调增，跨进程追加也能检出。
  真机 285 个小分片全读 3.9 s，而配额 `TryAdd` 每次都要读全量 ⇒ 写入路径同被拖慢；
  缓存后只有变化的分片需要重读。
- **卷用量报告缓存**（`pkg/server/metrics/UsageCache`）：`/metrics` 水位用 **60 s**、普通 API 用 **2 s**；
  过期但未超 `maxStale`（ttl×4）时走 **stale-while-revalidate**：立即返回旧值 + 单飞后台刷新，
  避免「TTL 2 s + 轮询 5 s」每次都重新等账本扫描。只缓存**报告值**，配额强制仍走实时
  `Counter.Used()`/`Ledger.Total()`。真机 `vaultlocal` 账本一次扫描 3.9 s ⇒ `/metrics`
  3.87 s → **2.9 ms**，`/api/volumes` 首次后同为毫秒级（2026-12-06）。

**S10：checksum 巡检（`pkg/server/verify`）**

- 迁入：`VerifyOnce`/`VerifyPass`（全租户/单卷、单飞防重入）、台账分批遍历、坏文件隔离、`Report`/`Mismatch`。
- **依赖倒置**：`verify.Deps` 注入 `TenantFor`/`ListTenantIDs`/`LocateOwnerFile`/`ChecksumStoreFor`/
  `Alert`/`Audit`/`Busy`/`Hook`；装配层保留 `POST /api/verify` HTTP 面与调度注册。
- **单一事实源**：新增 `checksum.File(root, rel)`（用户可见摘要），`pkg/files` 与 `pkg/server` 的
  `*ChecksumRoot` 包装均委托它；漂移门禁改为「委托契约」断言。

**S11：用量统计（`pkg/server/ops`）**

- 迁入：`du` 递归统计（`WalkRoot`/`WalkFS`）、存储分类遍历（`WalkUploadStats`/
  `WalkUploadStatsByCategory`）、`CategoriesFromBuckets`/`BucketOf`/`IsStorageBucket`/`QuotaStatusOf`、
  stats 响应类型。
- **纯遍历**：logger 经参数注入，不持有装配状态；`GET /api/du`、`GET /api/stats` 的 HTTP 面与
  `statsRootFor`（租户/卷根解析）留在装配层。

**S12：阈值告警引擎（`pkg/server/alerts`）**

- 迁入：`Engine`（规则匹配 + FIRING/OK 状态机去抖 + 磁盘/配额水位轮询 + 事件驱动
  `OnVolumeDegraded`/`OnSyncFailed`/`OnLoginLocked`/`OnNATFailure`/`OnChecksumMismatch`）、
  `NewFromConfig`、`AdoptNotifyChannels`、AI 建议器挂点。
- **依赖已收敛**：只依赖已下沉的 `pkg/server/config`、`pkg/server/notify`、`pkg/server/ai`，无反向依赖。
- 装配层与 `cmd/sproxy` 直接使用 `alerts.Engine`/`alerts.NewEngine`/`alerts.SourceNATFailure`；
  迁移期别名 `alerts_alias.go` 已删除。

**S13：归档打包助手（`pkg/server/archive`）**

- 迁入：`AddFileToTar`（递归打包、符号链接拒绝、Lstat↔open TOCTOU 交叉验证）、`DefaultMaxArchiveSize`。
- **已删除**（历史记录，非现存文件 `server/user_visible_io.go`）：它只是 `pkg/rootfs` 的 6 个纯委托（收敛原则 #11 禁止薄封装），
  39 处调用点直接改为 `rootfs.*`。

**S14：跨 hub 中继转发（`pkg/server/federation`）**

- 迁入：`FederationForwarder`（`Forward`/`PeersForNode`/`MaxHops`/`Close`）、`NewFederationForwarder`、
  与对端 hub 的 CONNECT 拨号实现（`relayForwardDialer`，含握手 deadline/ctx watchdog/TLS 配置）、
  防环元数据（`RelayForwardHopHeader`/`RelayForwardPathHeader`/`DefaultRelayMaxHops`）、
  错误映射类型 `StatusError`（`Status`/`Message`）。
- **装配面留在 `pkg/server`**：`RelayStreamHandler`（HTTP 解析、mesh 隔离、故障转移、
  `forwardWithFailover`、把头写回客户端）与 `hubview/federation.go` 的服务发现端点
  （`/api/hub/federation/{nodes,services}` 在 `routes_setup.go` 注册）。
- 切片自包依赖：只 import `pkg/tunnel/hub` 与 `pkg/sproxysig`（L2），`h.*` 引用 0 个；
  转发请求体在本包内以三字段结构体序列化（不反向依赖装配根，R6）。

**S15 前置：跨进程文件锁原语（`pkg/server/filelock`）**

- 迁入：`Lock`/`Unlock`（Unix `flock` 独占锁，阻塞直到获得；Windows 无 flock 等价实现，
  退化为空操作）。两个文件按 `//go:build` 拆分（`lock_unix.go` / `lock_windows.go`）。
- **不是选主语义**：多节点写面唯一化仍走 `pkg/leader` 的 `LeaderElector`（含租约/续租/
  `ErrLeaseLost`/`WriteGuard`）；本包只服务「多进程对同一共享文件 read-modify-write」的两处
  协调后端（限流计数 `pkg/server/ratelimit` 的 file 后端、带宽字节预算 `bandwidth_coord.go`），
  为 S15 限流切片解除耦合（已随 S15 落地）。
- **进程内互斥不在此包**：Unix flock 对同进程内同一文件可重入（不互斥），由调用方的
  `sync.Mutex` 串行化。零 `pkg/*` 依赖 ⇒ L0。
- 门禁 R23 的存量豁免路径同步为 `pkg/server/filelock/lock_unix.go`。

**S15：限流能力（`pkg/server/ratelimit`）**

- 迁入：`RateLimiter`（滑动窗口 + per-IP 令牌桶 + per-endpoint 规则 + 全局并发信号量 +
  `Middleware` 放行链 + `UpdateConfig`/`UpdateDimensions` 热更新）、`Coordinator` 抽象与
  `NewCoordinator` 装配入口、`localCoordinator`（内存）、`fileCoordinator`（文件锁共享计数）、
  `NormalizeRemoteIP`（per-IP 桶键归一）。
- **装配面留在 `pkg/server`**：`client_ip.go`（`resolveClientIP` 信任代理语义 + `ipGate` +
  `clientIPFromRequest`，依赖 `Handlers` 配置快照/logger）、HTTP 面 429 响应契约由装配层用例
  （`ratelimit_config_test.go`）锁定；切片经 `SetMetrics`/`SetClientIPFn`/`SetCoordinator`
  接收装配注入，`h.*` 引用 0 个（R6）。
- 共享辅助上移 `internal/coordkey`：`Sanitize`（协调计数文件 key → 安全文件名）由限流计数
  与带宽字节预算两个 file 后端共用，避免两份归一规则分叉。
- 切片自包依赖：`pkg/server/config`(L2)、`pkg/server/metrics`(L2)、`pkg/netutil`(G0)、
  `pkg/server/filelock`(G0) ⇒ L2；白盒测试随迁，装配/配置接线用例保留装配层。

**T1：跨节点读写面（`pkg/server/remotefs`，2026-11-01）**

- 迁入：只读面（`/remote/list|stat|download|meta|stats` 的 GET/HEAD 白名单 + 授权 + 委派）、
  写面（`/remote/write|rename|delete|mkdir` + 块级 `block/open|write|close`）、两个 loopback
  listener（身份/双向 pin/凭证池/accept 退避）、以及仅被 listener 消费的 accept 退避原语。
- **两面同址**：读写面刻意**反向同构**（同一套授权三重约束、同一套错误映射 401/403/404/409/500、
  同一套审计落点），放在一起才能守住这个不变量——分开即允许各自漂移。
- **依赖倒置**：`remotefs.Deps` 恒 8 字段（`Files`/`Volumes`/`Quota`/`Audit`/`Meta`/`Config`/
  `Logger`/`Runtime`）。`Meta`（持有侧 sidecar 键空间）、`Runtime`（身份/静态密钥/mux 选项/
  凭证池）都是装配层知识，以窄接口注入，切片不反向依赖 `pkg/server`（R6）。
- **域语义不复制**：写面只做授权 + 调 `pkg/files` 域方法；checksum 门禁、原子改名、版本、
  配额、文件锁、卷路由全部留在领域层（远程写与本地写共享同一锁池）。
- 装配：`pkg/server/remotefs_wiring.go`（`remoteDeps` + 四个适配器）构造 Deps；
  `StartRemoteReadListener`/`StartRemoteWriteListener` 保留在装配层（`cmd/sproxy` 是独立
  module），listener 类型以别名暴露（`RemoteReadListener`/`RemoteWriteListener`）。
- 测试：协议面白盒用例随迁 `pkg/server/remotefs`（真实 `files.Service` + `registry.Set` 夹具）；
  **凭证池验签、写面拒绝指标渲染、与本地写共享锁池** 三类用例依赖装配态，保留在装配层
  （`remote_read_credential_test.go`/`remote_write_metrics_test.go`/`remote_write_lock_test.go`）。
- 度量：`pkg/server` 非测试行 29,960 → **28,889**；子包 16 → 17。

**T3-b：封装卷翻译与运行期装配（`pkg/server/enclosure`，2026-11-02）**

- 迁入：用户面 `target` 语法翻译（`TranslateNestedVolume`/`TranslateNestedDecl`/`ParseNestedTarget`）、
  运行期装配/拆除（`AttachEnclosureVolume`/`DetachEnclosureVolume`）、声明校验、封印注入、
  容量池继承、占用区间擦除、封印区间判定（`SealedAt`）。
- **翻译语义是兼容面，切片不改**：`type: <wrapper>` + `extra.target: "<卷>/<子路径>"` →
  `extra.source`（装配词汇）；持久化/回显仍是用户面原形态（store 字节零变化，翻译只在内存）。
- **依赖倒置**：切片只接收显式参数（`*registry.Set` / `*slog.Logger` / storage root），不持有
  `*Handlers`；唯一装配态依赖（卷集）经 `pkg/server/enclosure_wiring.go` 的
  `h.enclosureSealedAt` 薄适配传入，不反向 import `pkg/server`（R6）。
- 测试：纯翻译用例随迁 `pkg/server/enclosure/nested_test.go`；装配级用例（config/API/重启/
  封印联动）依赖装配态，保留在 `pkg/server`（`nested_enclosure_type_test.go` 等）。

**T3-a：凭据存储与主密钥解析（`pkg/server/credentials`，2026-11-02）**

- 迁入：StateStore 后端凭据 store（StateStore 优先 + 旧 `<meta>/credentials.json` 回退的
  双读单写、可选静态加密内嵌）、生产装配入口 `BootstrapServerCredentials`（store 选型 /
  加密包装 / 载入 Ring）、主密钥与 Vault token 来源解析
  （`ResolveCredentialMasterKey` / `resolveVaultToken`）、Ring 首个存活凭据选取
  （`BestCredential` / `BestFirstCredential`）。
- **边界**：本包只做「存储 + 主密钥解析」。启动编排（`(h *Handlers) bootstrapCredentials`
  的 fail-closed panic 与零凭据启动日志语义）、自用凭据自省（`SelfCredential`）、凭据轮换
  循环（renew/prune/持久化接线）依赖装配态或装配 opts，保留在装配层
  （`credentials.go` / `credential_rotation.go`）。
- **零行为变化**：master key 来源顺序（`master_key_file` → 环境变量
  `SPROXY_CREDENTIAL_MASTER_KEY`）、Vault token 来源顺序（`token_file` → `TokenEnv`）、
  AAD 推导（owner 唯一相对 `storage_root` 路径的 `ToSlash` 形态）、加密开关语义与错误文案
  逐字不变。原有 `resolveCredentialMasterKey` + 导出薄封装收敛为单一导出实现
  `ResolveCredentialMasterKey`（AGENTS 硬规则 11）。
- **依赖方向**：依赖 `pkg/accesskey`/`pkg/state`/`pkg/storage`（L0）与 `pkg/server/config`（L2）
  ⇒ L2；不反向依赖 `pkg/server`（R6）。`cmd/sproxy` 是独立 module，直接 import 本包，
  装配层不留同名薄封装。
- **F1 默认卷根**：本包内 `defaultVolumeRoot` 复刻装配层 `resolveDefaultVolumeRoot` 的裁决
  （首卷 root 占位 ⇒ `storage_root`）；两处取值一致由行为测试锁定——
  `pkg/server/feature_bucket_volume_test.go` 的分叉配置用例断言凭据落默认卷根而非
  `cfg.StorageRoot`。
- 测试：纯存储/主密钥/装配入口用例随迁 `pkg/server/credentials`（断言零改动）；
  装配级用例（`bootstrapCredentials` / `SelfCredential`）与 `state_store` 配置面用例保留在
  `pkg/server`（`self_credential_test.go` / `state_store_config_test.go`）。
- 度量：`pkg/server` 非测试行 28,489 → **28,125**；子包 18 → 19。

**P2 总体度量（2026-11-01，设计见 `docs/archive/2026-11-01-residual-assembly-optimization.md`）**

- `pkg/server` 非测试行 **42,568 → 28,125（−33.9%）**；服务端子包 **1 → 19**；
- 本系列四片：T1 `remotefs`（#994，1,074 行）、T2 `internal/httpjson`（#995 一期 + 二期，收敛 5 份实现 + 41 处裸写，R54 升级为硬禁止）、T3-b `enclosure`（#996，419 行）、T3-a `credentials`（#997，458 行进包、装配层 433 → 68）；
- 剩余 28,125 行按切片判据（去重 `h.` 字段 ≤8 且密度 ≤80/千行）已到自然边界；未做的 T2 二期（41 处裸 JSON 写迁移）由 R54 棘轮锁住只减不增。

**P1：装配层策略对象（2026-10-31）**

- `volume.Router`（#960 内核 + #962 接线）：卷路由与 ACL 单一实现，删除 `locateOwnerFileLegacy`/
  `locateDefaultVolumeFile`/`locateOwnerFileScan` 三份重复；不变量 4/4 变异命中。
- `quota.Settlement`（#961 内核 + #964 `ReserveWait` + #965 云归档迁移）：`Reserve→Reconcile→Commit/Release`
  状态机，幂等、未提交自动回滚、排队等待复用既有 `waitq`；云归档硬编码 30s 超时缺陷一并修正。
- `cloudtasks.Orchestrator`（#968/#970/#971/#972/#973/#974/#975）：云下载/归档迁入
  `pkg/server/cloudtasks`，`Deps` 恒 8 字段（7 窄接口 + Logger）、接口方法 40 个；
  `pkg/server` 42,568 → **31,221 行（−26.6%）**。设计见 `docs/archive/2026-10-31-cloudtasks-deps-mapping.md`。

**路由表数据化与下放（`pkg/server/router`，2026-11-02）**

- `router.Route[H]` + `router.Register`：子包用 `RoutePrefix` 常量 + `Routes()` 字面量表声明自己的
  URL 子路径与**两端分类**，装配层一次注册到 srvMux/localMux（双 mux 不再各写一遍）；
  「分类 → 包装器」映射留在 `h.routeWrapper`（装配层唯一决定处，未登记分类 panic）。
- 已下放：`cloudtasks`（16 条）、`share`（3 条）、`notify`（3 条）、`ai`（5 条）、`verify`（1 条）；
  装配层自持表：文件域（45）、同步（9）、回收站（3）、运维管理面（15）、凭据（10）。
- `Guard` 维度（2026-11-03）：分类表达基础鉴权，Guard 表达同一分类内的额外入口控制
  （公开凭据入口各自的限流器 + 主 mux IP 门）；未知 Guard / 未初始化限流器在注册期 panic。`GET /s/{token}` 是独立前缀的公网分发面，不属分享管理组，留在装配层注册。
- 门禁 **R38** 扩展解析 `pkg/server/*/routes.go` 与装配层 `pkg/server/routes_{files,sync,trash,ops}.go`
  的 `RoutePrefix` + 字面量表（`routeTableFiles`），迁移后仍与 `route_classes.tsv` 双向比对，
  deny-by-default 不变；**表声明分类与 TSV 分类逐条相等**（改分类必须同时改两处）。
- **分类查表（2026-11-03，本轮）**：文件域分类不再在请求时用字符串白名单推导，改为
  `route_class_index.go` 的 `模式串 → Class` 索引；键来自 `mux.Handler(r)`（中间件层
  `r.Pattern` 尚为空）。`isFileGroupedRoute` / `isReadOnlyFileRoute` 已删除——这两个白名单
  曾把「模式串 vs 具体路径」的歧义变成 **每次 500**（semantic search、backend presign）与
  **隧道内层静默越权**。写面（`isWriteFaceRoute`）同样声明化：`Route.Mutating` +
  文件域/分享由 `ClassUser` 派生，S3 子树挂载特判；新增路由漏声明由
  `TestWriteFace_EveryRegisteredRouteIsDeclared` 拦住。
- 设计见 `docs/archive/2026-11-02-route-group-registration.md` 与
  `docs/archive/2026-11-03-route-class-single-source.md`。

### 剩余三块为何不再按切片下沉（2026-10-30 实测）

`cloud`（2.2k）、`volume`（6.5k）、`files`（3.9k）与已下沉的 15 片**形态不同**，实测判据：

| 维度 | 已下沉叶子包 | cloud / volume / files |
|---|---|---|
| 装配依赖（`h.*`） | 0–8 个 | cloud ≈ 30 个；volume/files 更高 |
| 依赖性质 | 纯数据/纯遍历/单一策略 | 配额预留与结算、卷路由、写策略、审计编排 |
| 抽出后 | 依赖经窄接口注入，耦合下降 | 需在 `Deps` 里复刻 `Handlers` 能力面 ⇒ **耦合不降反升** |

结论：这三块**就是装配核心本身**（HTTP 编排 + 跨域结算）。真正要降低其维护成本，前置是先把
「用户可见写策略（`pkg/files`）」「卷容量/配额记账（`pkg/volume/capacity`）」的边界定清，再谈搬运；
在那之前按切片外移只会新增一层 `Deps` 翻译层，与收敛原则相悖。**已完成的 15 片（装配包
42,568 → 29,960 行，−29.6%）到此为自然边界。**

### 新增 Server 切片的步骤

1. 建 `pkg/server/<cap>`，包内只依赖 Global 与同层 Server 包；
2. 在 `internal/archcheck/layers.go` 登记 `Levels`（层级按**实测依赖**取 max+1）与
   `ParentDomain`（父域 `pkg/server`）；依赖了此前未登记的 Global 包时一并登记；
3. 装配根通过构造参数注入依赖，**不**让切片反向 import `pkg/server`；
4. 搬移对应测试；跨域测试改为经 `Register`/构造入口做黑盒；
5. 更新按路径扫描的门禁清单（R38 路由文件、R25/R26 白名单、R43 目录等）。

### 实施判据（53 条，实测沉淀；写完代码前先查）

> 来源：2026-12 装配根瘦身 + 覆盖率补洼 + 逻辑收敛的实测事故。每一条都对应一次
> 真实的回归/缺陷，不是风格建议。

#### A. 搬域 / 拆包

1. **可拆性看 `h.xxx` 引用数 ≤8**（不是 deps 分组数 —— 有用例只 2 组却 16 字段）。
2. **必须同时 grep 三类**：`h.` 引用 · **包内自由函数/类型** · **接收者类型混用**
   （零 `h` 引用 ≠ 零外部符号）。
3. **同文件混用两种接收者 ⇒ 先按接收者拆文件再搬**。
4. **>2,000 行且 API 层依赖其内部 ⇒ 先做「公开 API 表面」收敛 PR，再整包搬**。
5. **同包内源码与测试不可分割**（Go `package` 决定搬走源码 ⇒ 同包测试立即失效）。
6. **纯拆文件会触发按文件数的棘轮** ⇒ 棘轮无法区分「新增逻辑」与「拆分文件」时不做纯拆。
7. **搬域后必须补「本包语义」单测**（根包测试通过 ≠ 新包有覆盖）：
   下放后新包覆盖率常掉到 10~40%，而根包红灯掩盖了它。
8. **搬 API 层若牵出的是「另一个域的核心类型」⇒ 停手，先下放那个域**。
9. **搬迁后必须按「测试函数名」与 master 逐一 diff**（只看文件 rename 成功会丢测试：
   实测一次丢了 20 个用例）。

#### B. nil 安全（三层，缺一即 panic）

10. **「nil 安全」必须覆盖两层 —— 接收者本身 与 Deps 字段**。
    `if s.d.X == nil` 挡不住 `s == nil`（实测 meshview 三个访问器全踩）。
11. **闭包里调 `X.Load()` / 调用 Deps 函数字段时，必须在闭包内判 nil** ——
    外层守卫挡不住闭包被别处调用的路径（实测 `chunkrepair.buildDeps` 的 Cfg 闭包）。
12. **`Deps` 用函数类型时，未注入 = 字段本身为 nil ⇒ 直调即 panic**；
    一律经 nil 安全访问器（`hubview` / `meshview` / `externalsource` 均踩过）。

#### C. 装配与接线

13. **新增 `Handlers` 域服务字段必须在字面量里初始化**（R80 门禁）——
    nil 传给路由适配器 ⇒ panic ⇒ 500，而**包内单测抓不到**（测试直接 `&Service{}`）。
14. **`Set*` 注入生效必须做行为面验证**：注入后触发一次真实行为并断言结果；
    只断言「字段被赋值」会漏掉「注入成功但使用点仍读旧字段」。
15. **`cmd/*` 是独立 Go module** ⇒ 根目录 `go vet ./...` 不覆盖；
    改导出符号后必须 `make check-format`（gofix-all 扫子 module）。

#### D. 测试与断言

16. **写断言前先读被调函数的判据语义**（实测两次：`jobreg` 是值类型零值可用、
    `presignVolumeFor` 的 nil volSet 返回 `(zero,false,nil)` 而非 error）。
17. **边界判据两侧都要锁**：若判据是「超过」上限，测试必须同时断言 `=上限`接受 /
    `+1`拒绝（防将来把 `>` 写成 `>=`）。
18. **安全默认必测**：bool 配置的 6 种形态（nil / 缺失 / true / false / 字符串"true" /
    数字 1）—— 任何非 true 必须返回 false（AGENTS 7c）。
19. **空集合契约**：空表必须 `[]` 而非 `null`（前端 `length` 会抛错）。
20. **注入替身全绿 ≠ 真实路径被验证过**：薄包装（如 `collectTrash` 真实 `filepath.WalkDir`）
    可能 0 覆盖 —— 必须补一条「真实路径」用例。
21. **cleanup 报「文件被占用」先查谁没关句柄，不要改测试架构绕**：
    `*storage.Root` 持 `os.Root` 句柄且无 finalizer ⇒ 漏关即 Windows 清理失败；
    绕过去（改 `os.MkdirTemp`）会连踩 R60 + TempDirGate 两个门禁。

#### E. 删代码

22. **删「看起来无调用」的方法前，必须查它是否是某个接口的隐式实现**
    （`interface{}` 断言 / 类型集合 / 泛型约束）。按方法名 grep 看不到这类断言。
    实测：删 `trusted.MetaBucketGuard.Inner()`（注释自承「当前无调用」）⇒
    `innermost()` 不再剥该装饰器 ⇒ 可信卷拿不到底层 FS ⇒ E2E 红 6 个用例。
    **最可靠防再犯**：加 `var _ SomeIface = (*T)(nil)` 编译期断言。

#### F. 失败语义

23. **fail-safe 与 fail-closed 必须分清**：跳数头等「可自愈的计数」非法值按 0（fail-safe，
    后续仍受上限约束）；而**写路径/配额/权限**一律 fail-closed。
24. **能力不支持 ≠ 无异常**：`501 Not Implemented` 必须显式回，**不得**返回空结果
    （「该卷不支持孤儿审计」与「该卷没有孤儿」是两回事）。
25. **需人工介入的项用 `issues.ErrNotApplicable`**（引擎据此立即转人工、不消耗重试额度）；
    返回普通 error 会让它被反复重试。

#### G. 拆分粒度与「伪领域」（2026-12 装配根瘦身收尾沉淀）

26. **依赖数是最可靠的领域边界信号**。拆前先按行区间切块，统计**每块的真外部依赖**（去重）：
    ≤5 且语义自洽 ⇒ 真领域，可拆；>10 ⇒ 基本是**装配 adapter**，拆出去只是把装配复杂度搬走。
    实测 `files_service.go`（1695 行）四块：`filesMetaPolicy` 4 个依赖（✅ 已拆）、
    `externalVolumeOps` 5 个（✅ 已拆）、`filesRuntime` 适配器「大量」（❌ 留）、chunk 转发（❌ 太薄）。
27. **不要因为「一个类型引用会成环」就把同一领域拆成两个包**。先用**不透明句柄 / 窄接口 /
    类型别名**打断类型级依赖（实测：`CacheService` 用 `CacheSnapshot = any` + 实现侧 3 行适配，
    就让 `uservolume` 不必 import `volumecache`，HTTP 面得以回到自己的领域包）。
    拆包理由若是「import 冲突」，先问「能否用 3–5 行适配消掉」；能则**不要拆**
    （否则得到 `X` + `Xview` 这种只差一层皮的**伪领域**）。
28. **R79「并入既有域」的前提是不产生环**：若 `pkg/server/X` 已存在且并入必成环，
    才允许用职责后缀（`Xview`）独立成包，且**包注释必须写明理由**。
    判据细化：`Xview` 合法 ⇔ 存在**全局层**的 `pkg/X`；若同层 `pkg/server/X` 已存在，
    则 `pkg/server/Xview` 就是伪领域。
29. **薄转发类型必须 nil 安全**：留 `xxx{h *Handlers}` 让既有调用点零改动时，
    必须处理 `h == nil`（实测 `dav_wiring.go` 的 `filesMetaPolicy(p)` **类型转换** +
    `davMetaChecksum` 用**零值** policy 纯读 ⇒ panic ⇒ 4 个 WebDAV/S3 用例 500）。
30. **别名不是薄封装**：`type A = pkg.B` / `const x = pkg.Y` 可以放心留在装配根让调用点零改动；
    但只保留**真正被引用**的别名（否则 `unused` 报错）。

#### H. 搬域时的行为契约（最容易悄悄改坏的四处）

31. **不得改变对外可见的错误文案与响应形态**。Web UI 会把服务端错误串**直接展示**，
    且 UI E2E 有「英文模式零中文」硬检查（实测把 `{"error":"sync not configured"}`
    译成中文 ⇒ 3 个 UI E2E 红）。搬前 `git show <base>:<file>` 对照原字面量。
32. **nil 接收者 ≠ 「未启用」**：`503 服务未装配` 与 `501 未启用（配置语义）` 是两回事。
    搬 handler 要**逐个核对原实现的每个分支** —— 尤其「某检查只存在于部分 handler」
    （实测 `deleteVersionHandler` 从不检查 `Versioning.Enabled`，只有 list 检查）。
33. **字段抽成函数字段后，所有 nil 判定都要改判返回值**：`s.volSet != nil`（判**函数**）
    在「函数非 nil 但返回 nil」的合法装配下误判 ⇒ nil deref（实测旧装配路径）。
34. **值注入的 Deps 在后赋值后必须显式重接线**：`h.storageMgr = sm` / `h.shareStore = ...`
    / `h.cacheWiring = w` 对 `SetDeps(...)` 的**值拷贝**无效。
    做法：Setter 内调 `wire*()`，或抽 `h.wireXxx()` 单一接线点供测试复用。
    **顺序敏感**：同一函数内「先赋值再立刻重接线」才能让后续循环读到新值。

#### I. 工程操作坑（工具/门禁）

35. **禁止用非贪婪正则跨多行匹配 `&Struct{...}` 做批量改写**：Go 结构体字面量的 `}` 与
    嵌套字面量/字符串里的 `}` 无法用 `[^}]*` 界定；一次误配就破坏多行花括号配对，
    错误还会出现在很远的地方。正确做法：`gofmt -r`（AST 保证）/ **逐行**处理 /
    先确认目标字面量是单行。
36. **批量替换 `h2?` 类正则会吞掉编号**：用 `\bh2?\.` 匹配时，`h2.` 会被替换成 `h.`（漏掉 `2`）⇒ 语义错。必须用捕获组：`\b(h2?)\.` → `\1.`。
37. **`gh pr checks` 报「no checks reported」且 `gh run list --branch` 为空 ⇒ 先查
    `gh pr view --json mergeable`**：`CONFLICTING` 时 **merge 树构不出来 ⇒ 所有 workflow
    静默不启动**（不是 paths-ignore，空提交也救不了）。rebase 后立即全绿。
38. **R60 的「关闭归属」是 10 行窗口**：往 `&Handlers{...}` 字面量加 3–4 行字段，
    会把 `t.Cleanup(func(){ _ = h.Close() })` 推出窗口 ⇒ 报的是 `NewTenantCache` 那行，
    根因却是**窗口位移**。修法：新增字段**合并到一行**。
39. **删掉常量的「最后一个使用点」会让它变死代码**（R39 拦）：把审计动作等常量随实现
    迁到子包时，记得删根包那份。

#### J. 补测试时暴露的缺陷族（本会话高发）

40. **自建 FS 适配器必须校验键空间**：把「调用方给的 name」直接拼成路径的实现
    （如 `secretsview.rootSecretsFS` 的 `dirRel + "/" + name`）**必须在入口拒绝 `/`、`\`、`..`**。
    **不能依赖底层 `storage.Root` 的约束** —— `os.Root` 只保证「不出 root」，
    **不保证「不出子目录」**：实测 `name = "../x"` 会写到 `<卷根>/meta/x`（可覆盖 meta sidecar）。
    六个入口（OpenRead/WriteFile/ListDir/Stat/Delete/MakeDir）都要堵，只堵写会留下「读/删穿越」。
41. **调试输出必须可被门禁捕获**：`println("DEBUG ...")` **不在任何 lint 规则内**，
    会被原样合入 master（本会话 4 处，还藏在恒假分支里）。提交前自查
    `git grep -n 'println(' -- '*.go' | grep -v _test`；能用临时日志就别用 print。
42. **补测试是发现 nil 缺口最有效的手段**：本会话补 9 个包覆盖率时，顺带抓到
    **7 个真实 nil 缺口**（`ReportToAPI(nil)`、`RelinkConflictMeta` 直调 `tenantFor`、
    `localFileExists` 未注入、`secretsManagerFromTenant(nil)` …）。凡是「导出的方法」与
    「内部工具函数」都要能被**零值/nil 依赖**调用而不 panic —— 在补测试时顺手断言
    「nil 接收者 / nil 依赖不 panic」，成本极低、命中率高。

43. **同一语义的 per-domain 变体 = 下一轮拆包的卡点信号**：`locateOwnerFile` 在装配根被复制成
    4 份（`ForFiles` / `ForVerify` / `ForVersioning` 逐字委托），`tenantFor` / `normalizeOwner` 同理。
    一旦出现「`func (h *Handlers) XxxFor<Domain>(` 且函数体 ≤3 行只做转发／类型转换」，说明**能力入口
    只有一个且挂在 God object 上** ⇒ 每个域只能拿为它定制的签名。先去 `pkg/` 里建**同族策略的
    唯一实现**（先例：`pkg/volume/locate.go`），再让域包注入**一个**能力 —— 否则拆包成本线性叠加。
44. **拆包成本由「注入样板」计量，不由行数计量**：45 个域包已积累 137 个能力名、
    **81 个解析类注入点**（32 个包）。评估「下一片值不值得拆」时看的是
    「这一片要新写几个只差签名的适配器」，不是「这个文件有多少行」——
    `volumes_api.go`(1291 行/51 refs) 与 `routes_setup.go`(1016 行/86 refs) 就该停手（判据 26）。
45. **导出纯函数不得再经 Deps 注入**：`NormalizeOwner` 已是 `storage.NormalizeOwner`，
    10+ 个域包却各注入一份函数字段（本会话已确认属「薄封装冒充领域函数」第 4 形态）。
    判据：域包需要的能力如果只是 `pkg/` 里**已有的导出纯函数**，直接 import 调用；
    只有当它携带**装配态**（cfg / volSet / 缓存 / 锁）时才值得注入。
46. **门禁代替收敛是反模式**：两份同构实现靠「源码级等价门禁」维持同步，只能**发现不一致**、
    不能**阻止分叉** —— 任一侧新增一条边界（如「显式卷为空但 owner 非法时短路」），两侧 404
    语义就分叉。正确做法：抽 `pkg/` 单一实现，把等价门禁换成**委托契约守卫**（断言只委托 +
    函数体内不得出现本地分支）。实例：`locateForRead`（2026-12-12 收敛到 `volume.LocateForRead`）。
47. **门禁必须能区分「问题形态」与「正确形态」**：R81 首版按「名字形如 `XxxFor<Domain>` +
    函数体 ≤3 行」判定「同族变体」，结果把 `locateForRead`（`For`+`Read`）**误伤** —— 而它正是
    门禁要促成的形态（委托到 `pkg/` 唯一实现）。收紧为「**且** 调用了与方法接收者同名标识符上的
    方法」（`h.foo(` 调用；字段选择器与方法值实参不算）后，双侧变异才正确（真适配器红、正确答案绿）。
48. **配额断言 `Usage` / `Reserved` 必须分开查**：预留记在 `Pool.Reserved()`，`Commit` 才进
    `Usage()`。只查 `Usage()` 会让「staging 池挂错到 globalPool」这类变异漏检（2026-12-13 实证）。
49. **重构收益要大于「调用点数量 × 评审风险」**：把 `globalRoot`/`globalPool`/`tenants` 并入
    `storageState` 需改 47 处调用点 + 8 个测试文件，收益仅 3 个字段 ⇒ 评估后不做（P5-B 第二步）。
50. **「行数」不是卡点，「归属」是**：装配根每一行都要能回答「为什么不能属于某个域包」。
    2026-12-14 实测：`pkg/server` 20,518 行里 **8,126 行（219 handler）属于已存在的域包** —— 拖住它们的
    不是耦合，而是**没有写下来的契约**（域 HTTP 面四件套 / 能力注入白名单 / 完成态判定）。
51. **迁移成本 = 横切能力数，不是 handler 数**：`files` 批次 22 handler 只碰 17 个能力（可直接迁）；
    `volumes` 批次 61 handler 碰 80 个 ⇒ 必须先建窄能力（`volume.Catalog` / `metrics.Sink` /
    `audit.Recorder`），不要带着依赖链搬。
52. **域 HTTP 面的完成态必须可静态判定**：① 域声明 `Routes()`；② `pkg/server` 顶层**不存在**该域
    的 handler 文件；③ 该域 HTTP 测试在域包内（判据 27）。三条缺一即为「半迁残留」。
53. **进度计量优先复用既有棘轮**：R78 已同时约束文件/行/handler 方法数，正好当 Phase 6 的进度表 ⇒
    **不**为「看得见进度」新增门禁（门禁铁律）；每批迁移后同步下调 R78 预算。

#### 拆包检查清单（每片必跑，按表核对）

搬完代码后**逐项确认**（漏一项就是一次 CI 红）：

| 项 | 何时需要 | 文件 |
| --- | --- | --- |
| R27 | 新包有 `FS()` 取用点 | `internal/archcheck/external_fs_calls.tsv` |
| R23 | 新包有 `sync.FS` 装饰器 | `capability_parity_gate_test.go` 的 `wrapperFSExempt` |
| R42 | 同上（FS 实现需自述代际）| `fs_derived_state.tsv` |
| R76 | 有远端删除 | `silent_delete_scope.tsv` |
| R36-a | 有配额获取 | `quota_acquire_sites.tsv` |
| R25 | 有 `root.Open*` | `user_io_gate_test.go` 白名单 |
| R21 | 实现 `OpenRead` | `openread_notexist.tsv` |
| R35-a | 有审计调用点 | `audit_calls.tsv` |
| R6 | 新包层级 | `layers.go`（Managed + Levels 两处）|
| R78 | 装配根规模 | `assembly_budget.tsv`（只减不增）|
| R39 | 审计动作常量 | 有非测试使用点 |
| 判据 40 | 自建 FS 适配器的键空间 | 实现把 name 拼成路径（6 个入口都要堵）|

#### 重复实现扫描（可复用方法，2026-12 两轮收敛 61 → 50 组）

**方法**：脚本对每个 Go 函数做「函数体归一化（去注释、去空白）→ sha1」分组，
同 hash 且长度 ≥4 行即为一组候选，再**人工判断语义是否真的相同**。
两轮共收敛 11 组（详见 `docs/archive/` 各期 PR 说明）。

**收敛判据（三条，缺一不可）**：
1. **语义完全相同**（不是「形状相似」：`cleanupExpired` 在 cloud/syncmgr 类型不同 ⇒ 保留）；
2. **落点是「被复用的一侧」**：`Extra` 读取放 `pkg/volume`（类型自己的字段）、
   owner 可见性放 `pkg/authn`（身份 ACL）、前缀判定放 `pkg/files`；
3. **跨 module 可达**：`pkg/volume/ext/baidupcs` 是独立 module（`replace` 根 module）⇒
   目标包必须在 `pkg/` 而不是 `internal/`（`internal/` 不可跨 module 导入）。

**★ 合并时必须先问「是不是两种语义」**：`errString` 家族 4 份副本看似相同，
实际 nil 时**一半返回空串、一半返回 `unknown`** —— 盲合并会让日志出现「空白错误」
或把「无错误」写成 `unknown`。最终拆成 `errtext.String` / `errtext.StringOrUnknown` 两个显式命名。

**三条互补的扫描轴**（2026-12 第三轮实测，各自能发现前一条看不见的重复）：

| 轴 | 脚本口径 | 能发现什么 | 实测产出 |
| --- | --- | --- | --- |
| ① 函数体近重复 | 函数体归一化 → token 6-gram shingle，跨包相似度 ≥0.55 | 「同一算法写了两遍」（如 `ReserveSpace`/`Link` 转发、桶直方图） | 会话内收敛 20+ 组 |
| ② 结构体形状重复 | `type X struct` 的字段名/类型/json tag 归一化后跨包比对 | 「同一线上契约定义了两份」（wire DTO / 领域契约） | 会话内收敛 35+ 组，最终清零 |
| ③ 逐字段拷贝 | 同一函数内 ≥4 处 `Field: src.Field`（字段同名） | 「两个类型本该是同一个」或「转换该上移」（含**测试替身复制生产逻辑**） | 53 个候选，逐个评估 |

**归属决策优先级**（与上文「线上契约与测试辅助包」一致，2026-12-09 用户口径补充）：
1. 类型属于**某能力模型** ⇒ 放该**能力包**（`accesskey` / `volume/cache` / `xfer` / `audit` …）；
2. 能力包对 SDK 太重（`go list -deps` > ~13）**或**类型不属于单一能力 ⇒ 放 **`pkg/api`**（一个包多个域文件，
   **不得**再开 `pkg/xxxapi`）；
3. 带方法的类型用**嵌入**（`type X struct{ pkg.X }`），纯数据用**别名**（`type X = pkg.X`）；
4. 合并被语言/协议挡住时（如 json tag 只能属于字段定义 ⇒ 公开隐藏字段 vs 落盘携带）⇒
   **保留两份 + 三条守卫**（字段等价 / 往返无损 / 暴露面差异），见 `pkg/server/share/store_shape_test.go`。

**★ 把「具体指针判 nil」参数化为接口时必须把 nil 检查留在调用方**：nil 指针进接口变 typed-nil，
下层在 nil 接收者上 panic（2026-12-09 `volumePoolForTenant` 下沉时实测踩到，靠单测炸出来）。

**未收敛也要留理由**（避免下一轮重复判断）：testutil mock 不宜依赖业务包、build-tag 双实现（故意）、
跨 module 的同名小工具、各自 Service 的 `Set*` 方法。

#### 装配根瘦身终态（2026-12，本系列收尾）

| 里程碑 | 非测试文件 | 行数 | `func (h *Handlers)` |
| --- | --- | --- | --- |
| 起点 | 153 | 38,746 | 630 |
| 终态 | **126** | **20,613** | **454** |

**下放 32 个领域包**（`issues`/`ops`/`clustercoord`/`meshview`/`trash`/`metaaudit`/`hubview`/
`relaystream`/`backends`/`externalsource`/`uservolume`/`volumecache`/`signaling`/`chunkrepair`/
`notify`/`uiprefs`/`volumeinspect`/`secretsview`/`totp`/`filesphys`/`eventbus`/`credentials`/
`backupview`/`tiermanager`/`syncview`/`share`/`volumesettings`/`versioning`/`volumeexport`/
`sourceview`/`filesmeta`/`externalops`/`authstate`）+ 2 个横切上移（`pkg/authn` 身份与验签、
`pkg/jobreg` 容器）。

**剩余大文件都是装配本质**（继续切只会把复杂度搬走，判据 26）：

| 文件 | 行数 | 判断 |
| --- | --- | --- |
| `volumes_api.go` | ~1290 | move 编排单块依赖 20+ ⇒ 装配 adapter |
| `volumes.go` | ~1070 | 卷装配 / ACL |
| `auth.go` | ~455 | 中间件链（依赖 cfg + mux）|

##### Phase 4（P1/P2 已落地 2026-12-11）：把「存储上下文解析」抽出装配根

Phase 1–3 之后，**继续拆包的边际成本不再下降** —— 实证：45 个域包累计 **137 个能力名**，而
`owner+rel → 租户/卷名` 这条解析在装配根被复制成 **4 个变体**（`ForFiles` / `ForVerify` /
`ForVersioning` 逐字委托）。

> **指标口径修正**：设计初期报的「81 个解析类注入点」是**词出现次数**口径（含注释与字段使用）。
> 改为**精确口径**（`Deps` 结构体字段 + 构造参数 + Service 函数字段）后，真实基线是
> **37 个注入点 / 23 个域包**。

**已落地**（详见 `docs/designs/2026-12-11-assembly-slimming-phase4.md`）：

| 阶段 | 内容 | 结果 |
| --- | --- | --- |
| **P1** | `NormalizeOwner` 改直调 `storage.NormalizeOwner`（7 处注入清零）| 注入点 37 → 30 |
| **P2-1** | 抽 `pkg/volume.Resolver`（`Locate` / `TenantFor`）+ 新旧对照测试 | 零行为变更已验证（变异 2/2 命中）|
| **P2-2** | 装配根改**值转发**；`ForVerify`+`ForVersioning` 合 1；`ForFiles` 删（`files.FileLocation` 改别名）；删私有 `fileLocation` | 变体 **4 → 2** |
| **P2-3** | `verify` / `versioning` 的 `Deps` 收成 `Locate(owner, rel) (volume.Resolution, bool)` | 变体 **2 → 1** |

**验收指标（已达）**：

| 指标 | 基线 | 现在 |
| --- | --- | --- |
| `locateOwnerFile*` 变体 | 4 | **1**（`volumes.go`，值转发 `volumeResolver().Locate`）|
| 解析类注入点（精确口径）| 37 | **30** |
| 装配根私有定位类型 | `fileLocation` | **0**（统一 `volume.Resolution`）|

**剩余 30 个注入多为真实装配态**（`VolSet` 卷注册表指针、`Owner` 请求派生、`Volumes` 卷列表），
按判据 45 它们**携带装配态** ⇒ 应当保留。下一轮若要再降，正确方向是把「卷集合 + 解析」打包成
一个 `Resolver` 句柄注入（一个能力替代 `VolSet`+`TenantFor` 两个）。

**P3（R81）已落地**（2026-12-12）：`sibling_variant_gate_test.go` + `sibling_variants.tsv`
（基线 0；判据已收紧为「函数体 ≤3 行 **且** 调用同接收者的另一个方法」，避免误伤
「委托到 `pkg/` 唯一实现」的正确答案）。

##### Phase 5（已设计，待实施）：收敛「生命周期」与「配额状态」两个 God-group

Phase 4 之后 R78 已达标（126 文件 / 20,570 行 / ≤454 handler），但**新功能的状态字段仍在堆**：
`Handlers` = 12 分组 / **135 字段**，其中 `volumeDeps` **43 个**混了 4 类关注点
（后台循环 10、配额/存储 14、域服务 11、杂项 7）。

两个真正的结构性重复：

1. **后台循环逐处手写**：6 组 `xxxStop + xxxWg` + `closeBackgroundOnce` 里 6 段
   `if x != nil { close(x) }` + `Close()` 里 5 个 `Wg.Wait()`。新增循环 = 2 字段 + 2 处接线，
   **漏一处就是停机竞态**（关机期间仍在写盘，测试几乎抓不到）。
   ⇒ 抽 `internal/lifecycle.Group`（`Go(name, fn)` / `StopAndWait()`），10 字段 → 1。
2. **配额状态 + 4 个互斥锁散在 God-group**：`quotaScopes`/`quotaBuckets`/`staging*`/`quotaMu`
   … 共 14 字段；「哪把锁保护哪些 map」只能读代码。
   ⇒ 抽 `pkg/server/quotastate`（状态与锁同源，`Scope`/`Bucket`/`StagingScope` 等方法），
   43 → ≤16，`quotaScopeFor` 保持一行转发。

**进展**（2026-12-13）：

| 片 | 状态 | 结果 |
| --- | --- | --- |
| **P5-A** `internal/lifecycle` | ✅ 已落地（#2392）| 5 个循环收敛；`volumeDeps` 43 → **34**；`closeBackgroundOnce` 分支 6 → **1**；`Close()` 的 `Wg.Wait()` 5 → **0** |
| **P5-B（第一步）** `quotaState` | ✅ 已落地 | 配额/staging 的 7 个字段（2 把锁 + 5 个 map/池）收敛为 `quotaState`；`volumeDeps` 34 → **28**；staging 懒建逻辑内聚（M5「独立根池」不变式有用例 + 变异锁定）|
| P5-B（第二步）| **评估后不做** | 把 `globalRoot`/`globalPool`/`tenants`/`quotaWaitTimeout` 并入 `storageState`：实测需改 **47 处调用点 + 8 个测试文件**，收益仅 **3 个字段**（28 → 25）⇒ 收益/风险不划算，已回退。判据：**重构收益要大于「调用点数量 × 评审风险」**；这 4 个字段语义已清晰（存储底座），不再有「锁与状态分离」问题，故无需强并为一句柄。|
| P5-C | 按需 | `volume.Access` |

详见 `docs/designs/2026-12-13-assembly-slimming-phase5.md`。**不做**：继续按行切
`volumes_api.go`/`routes_setup.go`（判据 26）；把 `volumeDeps` 拆成更多只是改名的分组。

**不做的**：继续按行切 `volumes_api.go` / `routes_setup.go`（判据 26：51 / 86 个 `h.` 依赖）；
把 `quotaScopeFor` 搬出（依赖配额桶装配态）；把 `Logger` 收敛成全局单例（AGENTS 7b）。

##### Phase 6（已设计，待实施）：HTTP 面归域（`Routes()` 全量收口）

Phase 4/5 之后 `pkg/server` 的结构已经稳定（126 文件 / 20,518 行 / 452 handler），但**装配根仍是每个
新特性的落点**。2026-12-14 实测把 2 万行拆成三类：

| 类 | 规模 | 处置 |
| --- | --- | --- |
| **HTTP 面** | 84 文件 / 452 handler / 16,414 行，其中 **8,126 行（219 handler）属于已存在的域包** | **迁出**（P6-1..P6-6）|
| 装配 / 横切 | ~8,742 行（`routes*` 1,741、`handlers*` 1,214、`*_wiring.go` ~2,300、`config_api`、`volumes.go`、`files_service`）| 判据 26 不切 |
| 非方法函数 | 5,188 行（wiring helper）| 判据 26 不切 |

**核心卡点（K4）**：域已拆出 54 个包，但 HTTP 面仍在装配根 ⇒ ① 新特性仍长在根（R78 每加一个特性
要重新谈）；② 测试跟着堆回根（实测根侧 `*_test.go` **346 个 / 76,913 行**，测试:实现 ≈ 3.7:1）；
③ 拆包没有**可静态判定的完成态**。
机制已具备（`router.Route` + `router.Register` + R38 分类由装配层映射），但只 8/54 域声明了 `Routes()`，
且**契约没写下来** ⇒ 每个域迁法不同。

**目标架构**：域包固定四类文件（`service.go` / `deps.go` / `routes.go` / `handlers.go`）；
`Deps` 只允许 **惰性访问器 `func() *T`** 与 **≤6 方法的窄接口**（禁 `*Handlers`、禁 `*registry.Set`
可变全集、禁 `*config.Config` 全量、禁整包 `*metrics.Metrics`）；装配层只剩**构造 / 注册 /
分类→wrapper 映射**三件；中间件链不进域包。**完成态**可静态判定：域有 `Routes()` + 根无该域
handler 文件 + 该域测试在域包内。

**分批（按触达能力数排序，越小越先做）**：

| 批 | 目标域 | handler | 行数 | 能力数 |
| --- | --- | --- | --- | --- |
| P6-1 | `files` | 22 | 523 | 17 |
| P6-2 | `filesmeta`/`externalops`/`sourceview`/`syncview`/`verify` | 21 | 651 | 24 |
| P6-3 | `archive`/`ai`/`audit` | 26 | 1,234 | 32 |
| P6-4 | `authstate`/`credentials`/`totp` | 38 | 1,636 | 46 |
| P6-5 | `ops`/`metrics`/`slo` | 51 | 1,790 | 70 |
| P6-6 | `volumesettings`/`volumeinspect`/`volumeexport`/`uservolume`/`versioning` | 61 | 2,292 | 80 |

**不新增门禁**：进度由既有 **R78**（文件/行/handler 三棘轮）表达，每批迁移后同步下调；
半迁残留由「同批删旧文件 + `routes_golden_test.go` + R38 分类门禁 + `make notest`」守。

**进展**（2026-12-14）：

| 片 | 状态 | 结果 |
| --- | --- | --- |
| **P6-1** 文件操作 HTTP 面 → `pkg/server/fileops` | ✅ 已落地 | 12 个 handler（上传/删除/重命名/建删目录/列表/搜索/语义搜索/标签/批量删改）迁入域包；根删 5 个 handler 文件；R78 **126→122 文件 / 20,518→20,398 行 / 452→441 handler**（预算同步下调）。域 `Deps` 只有 `Files func() *files.Service` + `Logger`（§5.2 白名单）；未装配 ⇒ 503。R38 路由表来源登记 `fileops/routes.go`，分类逐字不变 |
| **P6-2（部分）** verify 巡检 + 文件 meta 读写 | ✅ 已落地 | `verify.HandleVerify`（`Deps.Alert` 窄回调取代 `alertEngine` 直连）、`filesmeta.HandleUpdateMeta/HandleGetMeta`（`Deps.Files` 窄接口 `MetaService`，测试替身改构造注入）；根侧删 `verify_handler.go`/`files_meta_handler.go` 与 `metaSvcForTest` 缝；R78 **122→120 文件 / 20,398→20,162 行 / 441→437 handler** |
| **P6-2（补）** checksum 台账重建 | ✅ 已落地 | `HandleChecksumRebuild` 迁入 `fileops`（`Deps.Audit` 窄回调 + 域内 `isAdmin` 判定，与装配根 `requireRole` 同口径）；R78 **120→119 文件 / 20,162→20,105 行 / 437→436 handler** |
| **P6-3（起）** 通用 URL 解析 | ✅ 已落地 | `/api/resolve` 迁入 `externalsource`（`Deps.URLResolver` 窄接口）；R78 **119→118 文件 / 20,105→20,076 行 / 436→435 handler** |
| **P6-3（AI 域）** 5 个 AI 端点 | ✅ 已落地 | `pkg/server/ai/handlers.go`（`HTTPDeps{Insight,Privacy,Sample,Audit,Logger}`，`Endpoints()` 直接供 `Routes`）；根删 `ai_insight_handler.go`/`ai_privacy.go`/`ai_quota.go`，`aiSample` 留装配（卷解析是装配态）；`ai_alias.go` 删 6 项转发（R51 基线 206→194）；R78 **118→117 文件 / 20,076→19,832 行 / 435→431 handler** |
| **P6-3（配额视图）** `GET /api/quota` | ✅ 已落地 | 配额联邦化整体迁入 `ops`（`QuotaViewDeps{Volumes,QuotaLayer}` + `FederatedUserQuota` + `HandleQuota` + `Routes()`）；用例随实现迁入 `ops/quota_view_test.go`（自带最小 `bareBE` 夹具）；`buildMutatingIndex` 抽泛型 `addDeclaredRoutes`（gocognit 16→≤15）；R78 **117→116 文件 / 19,832→19,696 行 / 431→430 handler** |
| **P6-3（目录用量）** `GET /api/du` | ✅ 已落地 | `ops.Du{HandleDu}` + `DuDeps{TenantFor,LocateForRead,DefaultVolumeAllows,ExternalVolumeByName,HasLocalRoot,ExternalFS,Logger}`；`ops/routes.go` 增 `Du.Routes()`；R46 登记改 `ops/du.go`；R78 **116→115 文件 / 19,696→19,603 行 / 430→429 handler** |
| **P6-3（计量报告）** `GET /api/usage/report` | ✅ 已落地 | `ops.UsageReport{HandleReport, Reports, RenderUsageCSV}` + `UsageReportDeps{Store,IsAdmin,ListTenantIDs,Now}`；装配留 `usage_wiring.go`（`setupUsageReport` + `isUsageAdmin`）；R78 行数 19,603→19,447、handler 429→427 |
| **P6-3（重复文件报告）** `GET /api/dedup/report` | ✅ 已落地 | 新建 `pkg/server/dedupview`（`Deps{Store,Metrics,Logger,TenantFor,ExternalFS,VolumeByName}` + `Service.HandleReport` + `Routes()`）；根删 `dup_report_api.go`，构造点 `h.dedupView()` 并入 `handlers.go`；R6/R38 登记；R78 **115→114 文件 / 19,447→19,239 行 / 427→422 handler** |
| **P6-3（审计读面）** `/api/audit` + `/export` + `/cold/seg` | ✅ 已落地 | 新建 `pkg/server/auditview`（`Deps{Journal,Service,ColdFS,ReadAllowed,Warn,Logger}` + `ReadEvents` + `HandleList/HandleExport/HandleColdSegment` + `Routes()`）；根删 `audit_handler.go`（`auditColdFS`/`auditWarn` 迁入 `audit.go`）；R35-e 门禁同步（读面 handler 名 + 目录）；R78 **114→113 文件 / 19,239→18,902 行 / 422→416 handler** |
| **P6-3（存储统计）** `GET /api/stats` | ✅ 已落地 | `ops.StatsView{HandleStats}` + `StatsDeps{Config,Metrics,TenantFor,GlobalRoot,GlobalPool,StorageMgr,QuotaFor,DefaultVolumeRoot,Logger}` + `ApplyStatsPartial`（导出）；根删 `stats.go`，`h.statsView()` 并入 `handlers.go`；**修一处历史漂移**：`fileDomainClassIndex` 只收文件域表（auditview/stats/usage-report/dedupview/externalsource 都非文件域）；R78 **113→112 文件 / 18,902→18,697 行 / 416→411 handler** |
| **P6-3（归档打包）** `/api/archive` + `/api/archive-dir` | ✅ 已落地 | `pkg/server/archive/handler.go`（`Deps{TenantFor,AllVolumes,LocateOwnerFile,IsExternalOnly,DefaultVolumeAllows,LocalVolumeFileExists,VolumeTenant,ArchiveKey,Audit,Logger}` + `HandleArchive/HandleArchiveDir` + `Routes()`）；根删 `archive.go`，装配点 `archive_wiring.go`（`archiveKey`/`isExternalOnlySource`）；R35-a 登记改 `archive_wiring.go`；R78 **112 文件（净 0）/ 18,697→18,217 行 / 411→403 handler** |
| **P6-3（下载族薄适配）** `/download` + `/api/files/stat` + `/api/files/locate` | ✅ 已落地 | 三个一行薄适配（实体本在 `pkg/files`）迁入 `fileops`（`Download`/`Stat`/`LocateByChecksum`）；根 `download_handler.go` 只剩**装配独有的路径解析**（`resolveDownloadPath*`，经接缝注入 pkg/files）；R78 **行数 18,217→18,198 / handler 403→400** |
| **P6-3（公开探针/基础端点）** `/livez`·`/readyz`·`/healthz`·`/version`·`/` | ✅ 已落地 | 新建 `pkg/server/health`（`Deps{Ready,Version,BuildAt}` + 5 端点 + `Routes()`，**仅 srvMux**（Local=ClassNone））；根删 5 个 handler 方法，`routes_public.go` 改表驱动一次注册；写面索引补（分类索引**不加**：非文件域）；R78 **行数 18,198→18,175 / handler 400→396**；health 覆盖 100% |
| **P6-3（运行时配置）** `GET/PUT /api/config` | ✅ 已落地 | 新建 `pkg/server/configview`（`Deps{Config,AccessKeysSet,DefaultVolumeRoot,Commit,Audit}` + `HandleGet/HandleUpdate` + `Routes()`）；根删 `config_api.go`，装配点 `config_wiring.go`（`configView()` + `commitConfigUpdate` + 日志重建 `rebuildLogger`/`ReloadLogging`）；R35-a 登记 `config_api.go`(2)→`config_wiring.go`(1)；R78 **行数 18,175→17,910 / handler 396→390**（文件数仍 112）|
| P6-3（其余）..P6-6 | 待实施 | 见上表；注：`meta_remote.go`/`source_volume.go`/`sync_handler.go` 经核实是**装配 adapter**（无 HTTP handler），不在归域范围 |

详见 `docs/designs/2026-12-14-assembly-slimming-phase6.md`。


#### 遗留测试归属清单（装配根 → 领域包，2026-12-11 审计）

**判据 27 的存量债**：域包下放时把**源码**搬走了，但部分测试留在 `pkg/server`（因为当时用
`newTestServer`/`h.` 断言）。审计口径（可复跑）：装配根 `*_test.go` 中 import 了某个
`pkg/server/<域>`，且**不出现** `Handlers` / `h.<field>` / `&Handlers{` / `newTestServer` /
`ensureXxxService()`。

当前 A 类（严格纯域断言）= **20 文件 / 2,350 行**；B 类（真装配断言，**留在装配根**）= 92 文件。

**已迁移**（2026-12-11）：

| 装配根原文件 | 迁入 | 说明 |
| --- | --- | --- |
| `backends_presign_test.go` | `pkg/server/backends/presign_test.go` | 合并原领域包 3 例 → **8 例**（补空 owner/越桶/桶根）|
| `backends_presign_volumewrite_test.go` | `pkg/server/backends/presign_volumewrite_test.go` | 卷上 PUT 直传默认禁 3 例 |
| `user_volume_snapshot_default_test.go` | `pkg/server/uservolume/snapshot_default_test.go` | |
| `files_phys_test.go` | `pkg/server/filesphys/footprinter_volume_test.go` | 迁移后需**自注册** `mockkdf.RegisterMockAlgorithm()`（不能依赖装配根测试的隐式初始化顺序）|

**待迁移（18 文件）**——按批次推进，每批 3–5 个，**不得遗漏**：

| 文件 | 行 | 目标包 | 备注 |
| --- | --- | --- | --- |
| `rbac_roles_test.go` | 511 | `router`（或留根）| 含路由注册，先判定 |
| `hub_tcp_relay_test.go` | 264 | `relaystream` | |
| `cluster_credential_test.go` | 204 | `clustercoord` | |
| `ai_events_test.go` | 199 | `ai` / `eventbus` | 拆分归属 |
| `volume_cache_staging_test.go` | 146 | `volumecache` | 另引 `config` |
| `files_meta_tmp_test.go` | 136 | `filesmeta` | |
| `meta_ledger_root_test.go` | 118 | `ops` / `share` | 拆分归属 |
| `audit_credential_scenarios_test.go` | 100 | `credentials` | |
| `secrets_fs_test.go` | 93 | `secretsview` | |
| `cloud_url_validation_test.go` | 90 | `cloudtasks` | |
| `backup_quota_phys_test.go` | 85 | `backupview` | 依赖装配根 fake（`backupMemFS`），需一并搬 |
| `backup_prefix_test.go` | 70 | `externalsource` | |
| `event_index_bridge_test.go` | 57 | `eventbus` | |
| `routes_credentials_test.go` | 53 | `router`（或留根）| 先判定 |
| `files_meta_route_fix_test.go` | 39 | `router`（或留根）| 先判定 |
| `s3_test_alias_test.go` | 32 | — | **别名 shim**：消费者（12 个 S3 测试文件）均经 `Handlers` 走真实装配 ⇒ 留根；shim 保留 |
| ~~`ai_test_alias_test.go`~~ | ~~20~~ | — | **已删除（2026-12-11）**：唯一真消费者是 2 个弱冗余用例（`ai` 包有更强同族测试）⇒ 删用例 + 删别名；`aiTask` 别名随 `ai_events_test.go` 落地 |
| ~~`verify_alias_test.go`~~ | ~~11~~ | — | **已删除（2026-12-11）**：3 个消费者只是把响应体解码成 `verify.Report` ⇒ 直接引用 `verify.Report`，shim 无必要 |

**迁移纪律**：

1. 先看目标包是否已有同用例 —— 有则**合并更完整的那份**（本次 `PresignOwnerKey` 就是装配根那份
   场景更全：8 例 vs 3 例），**不得简单丢弃**。
2. 迁移后若依赖包级初始化（如 mock 算法注册），在用例内**显式初始化**，不依赖隐式顺序。
3. 别名 shim（`*_alias_test.go`）的删除条件是**其消费者全部迁完**；只删 shim 不迁消费者 = 编译失败。
4. 迁完后在装配根 `grep` 该域符号应无命中（否则说明还有白盒依赖）。

#### 服务端域包索引（`pkg/server/*`，54 个）

**维护纪律**：新增/删除 `pkg/server/<x>` 包时**同步本表**（一行）；每包的**权威职责说明**
在它自己的包注释（本表只是一行摘要，不重复维护细节）。

| 包 | 文件 | 行数 | 职责（一行）|
| --- | --- | --- | --- |
| `ai` | 8 | 951 | 告警建议器（roadmap 11.9-⑥ 智能运维 LLM） |
| `alerts` | 2 | 532 | 阈值告警引擎（roadmap P1 阈值告警） |
| `archive` | 1 | 132 | 归档打包的纯助手（server 作用域） |
| `asyncjob` | 1 | 106 | 后台维护任务的总时限（超时即失败，不无限挂起） |
| `authstate` | 1 | 307 | 认证运行期状态（有界内存 + 时间窗口 + 惰性清理） |
| `backends` | 2 | 554 | 卷后端类型注册表的 HTTP 列表面（GET /api/backends） |
| `backupview` | 3 | 818 | 备份 HTTP 面（POST /api/backup）+ 目标写面装配 + 配额装饰器 QuotaFS |
| `chunkrepair` | 4 | 740 | 「缺失数据分块」事项的自动修复决策与执行（server 作用域） |
| `cloudtasks` | 10 | 3,050 | 云下载/云归档编排核心（P1-c）的依赖契约包 |
| `clustercoord` | 4 | 668 | 集群协调面（节点注册表 + 配置 + 日志） |
| `config` | 17 | 5,094 | 服务端配置的数据模型 |
| `credentials` | 6 | 1,446 | 凭据运维面（AK/SK 管理 + renew；Store/Bootstrap/MasterKey 同包） |
| `dav` | 3 | 666 | 本地卷 WebDAV 服务端挂载面（roadmap P1 服务端 WebDAV） |
| `enclosure` | 1 | 420 | 承载封装卷（nested enclosure）的用户面语法翻译与运行期装配 |
| `eventbus` | 2 | 273 | 文件变更事件面（每 owner 环形缓冲 + SSE 回放） |
| `externalops` | 2 | 652 | 外部卷对象操作（Delete/Stat/Copy/Mkdir/Rename/Meta*，统一封印视图） |
| `externalsource` | 2 | 503 | 解析外部卷下载路径（服务端读取源 / 302 直链 / 私密态判定） |
| `federation` | 1 | 495 | 承载跨 hub 中继转发（hub 联邦数据面 B） |
| `filelock` | 4 | 110 | 提供跨进程互斥的文件锁原语（Lock/Unlock；可选资源的启动互斥用 |
| `filesmeta` | 3 | 704 | meta sidecar 写入/校验策略（实现 files.FileMetaPolicy 一族） |
| `filesphys` | 1 | 173 | footprinter.go 把卷自报的物理足迹能力暴露给写内核（`files.Volu… |
| `hubview` | 3 | 436 | 承载 hub 的查询/管理视图面（节点列表 / 统计 / 服务发现 / |
| `issues` | 6 | 1,909 | 「待处理事项」的登记、重试与人工接入机制（server 作用域） |
| `meshview` | 3 | 328 | 承载 mesh 视图的只读 HTTP 面（`/api/mesh/status`、`/ap… |
| `metaaudit` | 9 | 917 | 承载卷元数据审计与孤儿审计的异步作业面（手动触发 + 周期任务） |
| `metrics` | 4 | 1,495 | Metrics 使用 atomic 计数器收集请求统计数据 |
| `notify` | 6 | 1,305 | 通知中心 HTTP 面（中心 + 配置 + 审计 + 日志） |
| `ops` | 6 | 987 | 带宽限速的跨实例协调后端（rate_limit.bandwidth.coord_back… |
| `ratelimit` | 3 | 790 | RateLimiter implements a sliding-window rate… |
| `relaystream` | 1 | 721 |  |
| `remotefs` | 10 | 1,386 | B 侧跨节点读写面（只读面 + 写面 + 各自的 loopback listener） |
| `router` | 1 | 135 | 路由声明的数据化 + 双 mux 注册内核 |
| `s3` | 10 | 2,652 | S3 兼容网关（server 作用域） |
| `scheduler` | 1 | 285 | 统一任务调度器（roadmap 11.10-H2，设计文档 |
| `searchview` | 2 | 81 | ExternalFS 取外部卷后端的 FS（本地卷/未就绪 ⇒ nil） |
| `secretsview` | 3 | 688 | 「owner 默认 secrets 卷」管理面（secrets 键空间的 Root 适配 + HTTP） |
| `servertest` | 1 | 65 | 提供服务端测试夹具（凭据 Ring / 加密存储根） |
| `share` | 7 | 1,914 | 分享 HTTP 面（管理端点 + 公网 /s/{token} 分发）+ 分享存储 |
| `signaling` | 2 | 404 | SignalBroker 封装 hub 端的信令队列（hub 信令面唯一实现） |
| `slo` | 2 | 371 | 错误预算（error budget）计算核心 |
| `sourceview` | 1 | 51 | 定义用户可见文件的源定位（owner 视图内的本地卷根或外部卷 FS） |
| `syncview` | 2 | 440 | 同步任务/冲突 HTTP 面（9 个端点） |
| `tiermanager` | 1 | 390 | tierManager 是冷热分层自动降级任务（roadmap 3.3 P1 + war… |
| `totp` | 1 | 169 | PendingTTL 是 TOTP 注册 pending 的有效期（10 分钟） |
| `trash` | 2 | 310 | 回收站 HTTP 端点（roadmap P2 回收站） |
| `uiprefs` | 2 | 344 | 用户维度的页面配置（按功能类别分组） |
| `uservolume` | 4 | 1,401 | 用户自有卷的 HTTP 面（创建/列出/删除 + 缓存联动失效） |
| `verify` | 3 | 318 | 全仓 checksum 巡检（roadmap 11.3-⑩，设计文档 |
| `versioning` | 2 | 959 | 文件版本管理的 HTTP 面（列表 / 恢复 / 删除 / 周期 GC） |
| `volumecache` | 12 | 5,886 | 远程卷本地内容缓存（缓存池 + 写穿 + local_only 补传 + staging provider） |
| `volumeexport` | 2 | 826 | 卷备份/导出/导入的 HTTP 面（tar 流） |
| `volumehealth` | 1 | 132 | 外部卷健康探测结果的短时缓存（stale-while-revalidate + 单飞） |
| `volumeinspect` | 2 | 355 | 存储审查面（Trace/Explain/TraceTree，只读不修复） |
| `volumesettings` | 2 | 663 | 卷详情与设置分区的 HTTP 面（ACL 门 + 持久化装配） |

## Web UI 双轨与前端分层（2026-11-25；2026-12-17 收敛为单轨）

**单轨（2026-12-17）**：旧页 `/ui/`（`web/static/*.js`）已删除，旧页 e2e 同步移除；
`GET /` 与 `GET /ui/{$}` 均 301 到 `/ui/v2/`，`/ui/v2/`（`web/static/v2/`）为唯一页面。
v2 与 sclient/`sig.js` 共用同一凭据契约（`sessionStorage` 三键 `sproxy_access_key[_secret|_id]`）。

**分层（依赖方向单向）**：

```
web/static/shared/           纯逻辑单一来源（format / creds / cloud-tasks / cache-pools …）
web/static/sclient/*.js      协议与签名原语（crypto / sig / sha256 / util）
        ↑
web/static/v2/               视图与壳层（唯一页面）
```

- **禁止复制 JS**：v2 需要的能力先查 `shared/`、`sclient/` 能否直接复用；只有视图层代码才落在 `v2/`。
- **门禁**：新增 v2 JS 必须登记 `make web-test`（R10，`internal/archcheck/web_assets_test.go`）；
  纯函数配 `node --test`，交互配 Playwright e2e（`web/e2e/v2_shell_e2e_test.go`）。
- **旧页下线（已完成）**：v2 于 2026-12-17 完成对旧页的替代；证据见
  `docs/designs/webui-parity-matrix.md`（功能对照）与 `docs/designs/webui-e2e-migration-map.md`（e2e 等价映射）。

**设计系统**：`v2/tokens.css`（颜色/间距/圆角/阴影 token，亮暗两套）+ `v2/components.css`
（表格/卡片/抽屉/弹窗/toast/命令面板/帮助面板）；`data-density` 控制表格密度，
`data-theme` 控制亮暗，均持久化到 `localStorage`。

### v2 路由与信息架构（2026-12-09，两域拆分）

| 顶层路由 | 左栏子分区（`data-cs`） | 说明 |
|---|---|---|
| `#/files[/<subdir>]` | — | 文件列表（卷过滤/搜索/排序在 URL 之外，按视图状态保存） |
| `#/transfer[?q=&status=&vol=&size=&sort=&order=&page=]` | — | **云端任务表唯一入口**（引擎在 `console.js`，见下） |
| `#/trash` | — | 回收站 |
| `#/console[/<sec>]` | 概览 `overview`、分享链接 `shares`、待处理事项 `issues` | 运营看板（缺省 `overview`） |
| `#/system[/<sec>]` | 卷 `volumes`、缓存池 `cache`、Mesh `mesh`、Hub `hub`、巡检 `verify`、审计 `audit`、接入 `access`、配置 `config`、通知 `notify` | 基础设施（缺省 `volumes`） |

- **旧链接不兼容**：`#/console/tasks`、`#/console/volumes` 等历史 hash 不是合法路由 ⇒ 落到该域缺省分区
  （任务/卷/缓存等已分别迁到 `#/transfer` 与 `#/system/…`）。
- **左栏唯一实现** `v2/console-nav.js`（`v2sectionRail`）：展开 216px / 折叠 56px 图标栏（`localStorage` 记忆），
  窄屏 `<900px` 变**抽屉**（遮罩 + 焦点陷阱 + Esc 归还焦点）；结构由 `console-nav.test.js` 门禁。
- **任务表单一引擎**：DOM 在传输页（`#v2-cs-tasks`），筛选/分页/跨页选择/批量动作/换链接重试对话都在
  `console.js`；传输页的 chips 与自动刷新只**触发**引擎（`window.v2console.loadTasks/setTaskStatus`）。
- **带 query 的 hash**：`shell.parseRoute` 先剥 `?…` 再匹配路由（否则 `#/transfer?q=x` 会被判非法而回落 `#/files`）。

## 进程日志管线（`internal/logging`，2026-12）

服务端日志此前**只能写 stdout**（`initLogger` 与 `rebuildLogger` 各有一份几乎相同的构造
逻辑），以 `nohup ./sproxy &` / `systemd` / 容器启动后终端日志随终端消失，运维无法回看。
`internal/logging` 是进程级日志管线的**唯一实现**：

- **级别**用 `slog.LevelVar`：热更新对**已派生 logger 立即生效**（handler 持有的是
  LevelVar 引用，不是拷贝值）。
- **落点**用稳定代理 `sinkRef`（`atomic.Value` 存固定类型载体 `sinkTarget`）：文件热切换
  只换代理内部目标，已构造的 handler / 审计 logger 不会写到已关闭的文件；审计 logger
  默认复用 `Manager.Output()`，因此 `logging.file` 一开，审计行同时落盘。
- **格式**编译进 handler，text↔json 变更会重建 handler（`slog.SetDefault` 后新派生
  logger 生效；既有 `With(...)` 派生 logger 继续用旧 handler，与既有热重载语义一致）。
- **轮转**交给 `gopkg.in/natefinch/lumberjack.v2`（`max_size` 粒度 MiB）；`max_size=0`
  退化为普通追加文件（外部 logrotate 需 `copytruncate`，否则进程会继续写旧 inode）。
- **fail-closed**：启动期文件/目录打不开 ⇒ `initLoggerStrict` 返回错误并**拒绝启动**
  （绝不静默退回只写 stdout）；热重载失败 ⇒ 保留原管线 + Error 告警。
- **接线**：`cmd/sproxy/logging_wiring.go` 把 `*logging.Manager` 适配成
  `pkg/server.LogManager` 窄接口注入 `RegisterRoutesOpts.LogManager`，运行期
  `PUT /api/config` 与 SIGHUP 都经 `Handlers.ReloadLogging`（同一实现路径）落地；
  业务 logger 在管线 handler 上再套 `telemetry.WithContextHandler`，热更新后重新套一次，
  保证 `trace_id/span_id` 不丢。

配置面见 `docs/config.md` 的 `logging` 段（**取代**旧顶层 `log_level`/`log_format`，
旧键已删除，属破坏性配置变更）；运行期 API 仍用 `log_level`/`log_format` 字段名并新增
`log_file`（见 `docs/api.md` PUT /api/config）。

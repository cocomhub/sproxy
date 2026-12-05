<!--
Copyright 2026 The Cocomhub Authors. All rights reserved.
SPDX-License-Identifier: Apache-2.0
-->

# sproxy 加密隧道协议

`pkg/tunnel` 提供基于 AES-256-GCM 的端到端加密信道，使 sclient 可以穿越不可信
网络（公网、HTTP 代理、CDN）访问 sproxy 的所有文件 API。

## 密钥

- 32 字节（256 位）AES 密钥
- 配置文件中使用 64 位十六进制字符表示（`a-f` / `0-9`）
- 生成：`sclient genkey` 或 `tunnel.GenerateKey()`
- 服务端：隧道密钥由凭据 Ring 中条目的 SK 经 `tunnel.DeriveTunnelKey`（HKDF）自动派生（凭据 store 化后已移除 `tunnel_key` 配置，见 [config.md](./config.md)「tunnel_key 已废除」）
- 客户端：`tunnel_key` 配置项**已废除**（被忽略，仅历史兼容）；隧道/文件访问由 `access_key`/`access_key_secret` 驱动（access-key 驱动隧道），密钥来自服务端凭据 Ring 的首启 anonymous 凭据或 `sclient trust ak add` 登记
- 长度与 hex 格式校验由 `tunnel.ParseKey` 统一负责，启动失败说明密钥格式不对

> 密钥泄漏即视同失去保密性；切勿提交到 git、不要写进截图、不要走非可信信道。

## 帧协议

所有 `POST /tunnel` 请求 / 响应共享同一帧格式：

```
[4B big-endian metaLen][encrypted metadata][stream chunks ...]
```

其中：

- `metaLen`：metadata 帧（包含 nonce + ciphertext + tag）的总长度。
  **上限 `MaxMetadataBytes = 1 MiB`**；超过直接 400 退回，防止远程 OOM 攻击。
- `encrypted metadata`：`Encrypt(key, metadataJSON)`，明文是 JSON：
  - 请求：`{"method": "...", "url": "...", "headers": {...}}`
  - 响应：`{"proto": "HTTP/1.1", "status": 200, "headers": {...}, "content_length": -1}`
- `stream chunks`：body 的流式加密，逐块 `[4B chunkLen][nonce|ciphertext|tag]`。
  每块 = 一次 `Read` 的返回（**≤ `chunkSize` 默认 64 KiB**），**不做 64 KiB 聚合**：
  上游小写入（SSE event / handler `Flush`）立即形成独立块送达对端，大流量源仍一次读满
  64 KiB。每块独立加密，可以边接收边解密、边发送边加密，内存占用恒定。
- **Flush / SSE**：本地 handler 的 `http.ResponseWriter` 实现 `http.Flusher`
  （`streamRecorder.Flush`），SSE / 长轮询 / 逐条推送可增量下发；无显式 Flush 时
  也按每次 `Write` 分块（pipe 无缓冲，写端返回即已交给加密循环）。
  传统 `/tunnel` 外层是 net/http（bufio）⇒ `dispatchLocal` / `forwardExternal`
  对 meta 帧与每个密文块**逐写 Flush**（否则小块被缓冲到 handler 返回才发出）；
  mux 路径直接写 `mux.Stream`，无此层。

### 加密参数

- 算法：AES-256-GCM
- nonce：每次加密随机生成 12 字节
- nonce 排列：拼接在密文前（`nonce || ciphertext || tag`），由 `Decrypt` 自动提取
- 同一明文每次加密的密文不同（nonce 随机），且 GCM 提供完整性验证（tag 校验失败 → `Decrypt` 报错）
- **AEAD 实例缓存**：mux `Tunnel` 与经典 `Handler`/`Client` 按当前 key 缓存 base AEAD
  （meta/v1 流）与 v2 方向子密钥（`tunnelCrypto`）；每个流的序号仍独立从 0 开始，
  key 变化（轮换）时整组重建。

### 流帧版本 v2（绑定式）

v1 每块独立随机 nonce + 固定 AAD，块与块之间**无序号绑定**：单个块被重放或与相邻块
交换时，每块的 GCM 校验仍然通过（无法发现）；上下行共用同一密钥也允许密文反射。

v2 保持帧格式不变（仍是 `[4B len][nonce|ct|tag]`），只改密码学语义：

- **方向子密钥**：`HKDF(baseKey, "sproxy-tunnel-dir-v2-{c2s|s2c}")`——上下行密钥不同；
- **单调块序号**：`AAD = baseAAD || direction || seq(8B BE)`——重放/乱序使序号不匹配，
  GCM 认证失败；方向不同也解不开（防反射）。

协商（零额外 RTT）：

| 字段 | 语义 |
|---|---|
| `Request.v` | 客户端请求体帧版本（缺省/1 = v1，`2` = v2） |
| `Response.v` | 服务端支持的最大版本（新服务端恒为 `2`，能力广告） |

- 新客户端**首请求走 v1**（旧服务端可互通），看到 `Response.v >= 2` 后对后续请求升级；
- 响应体版本与**请求体版本**一致（服务端按客户端请求的版本回应）；
- 请求 `v` 高于服务端支持 → 400（不静默降级）；
- 旧客户端（不带 `v`）访问新服务端：请求/响应均走 v1，忽略 `Response.v`（零回归）。

> raw E2E 字节流形态（`DialE2EStream` / `ServeE2EStream`）没有 metadata 协商通道，
> 本版固定 v2 ⇒ **两端需同版本**；mux 形态 E2E（`DialE2E` / `ServeE2EListener`）走
> `Tunnel` 的 metadata 协商，与旧对端兼容。

## 两种路由模式

`pkg/tunnel.NewLocalHandler` 是 `POST /tunnel` 的唯一构造入口，按**请求 URL** 决定
如何处理（与是否传 `local` handler 无关；密钥由认证层按 AK→SK 派生后放入请求 ctx，
构造参数 `key` 仅占位）：

| 条件 | 行为 |
|---|---|
| URL 是相对路径（以 `/` 开头且不含 `://`），且构造时传了 `local` handler | **本地路由**：不走外部网络，直接在本进程内路由到 sproxy 自己的文件 handler |
| 其它（绝对 URL，或构造时未传 `local` handler） | **外部转发**：解密后通过 `http.Client` 转发到目标（默认仅公网，见下节） |

sproxy 默认使用 `NewLocalHandler(nil, localMux, ...)`：`key` 参数被忽略，
真实密钥来自认证层写入请求 ctx 的派生密钥；让 sclient 通过隧道
直接调用 sproxy 自身的 `/upload` / `/download` / `/api/files` 等路由。

> 注意：本地路由模式下 handler 的 panic 不会让整个隧道 goroutine 阻塞——
> dispatchLocal 用 `defer + recover()` 兜底，保证响应 metadata channel 一定被关闭。

### 外部转发的出站目标策略（SSRF 防护）

绝对 URL 分支会把服务端当作 HTTP 客户端使用，因此默认**只允许公网单播目标**：
回环、RFC1918/IPv6 ULA 私网、链路本地（含云元数据 `169.254.169.254`）、CGNAT（`100.64/10`，
也是 mesh 虚拟 IP 段）、组播、TEST-NET 与保留段一律拒绝（`tunnel.EgressAllowedIP`）。

策略在**连接建立时**按解析后的 IP 判定（`http.Transport.DialContext`），因此重定向、
DNS rebinding、多 A 记录（任一私网即整体拒绝）都被同一道闸覆盖；外部转发 client 的
`Transport.Proxy` 显式置 `nil`，防止环境 `HTTP(S)_PROXY` 让校验只看到代理地址而绕过。

需要「转发到本机/内网调试服务」时**显式**配置白名单（默认空 = 仅公网；非法条目启动期 fail-closed）：

```yaml
tunnel_egress_allow_cidrs:
  - 127.0.0.1/32
  - 192.168.0.0/16
```

该白名单只作用于外部转发，不影响本地路由分支与 relay 出口策略（后者用 `--dial-allow`）。

## 客户端使用

Go SDK 调用：

```go
client, _ := tunnel.NewClient(
    "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
    "http://proxy:18083/tunnel",
    30 * time.Second,
    nil,
)
req, _ := http.NewRequest("GET", "/api/files", nil)
resp, _ := client.Do(req)
defer resp.Body.Close()
io.Copy(os.Stdout, resp.Body)
```

`tunnel.Client.Do` 是标准库风格客户端：

- 接受标准 `*http.Request`
- 内部组装帧、流式加密上传、流式解密下载
- 返回标准 `*http.Response`，`Body` 是流式 Reader
- 内存占用与 body 大小无关（仅 1 块加密缓冲）

`pkg/client.FileClient` 在 `WithTunnel(...)` 选项下会自动用 `tunnel.Client` 代替
普通 HTTP 调用，使 `Upload` / `Download` / `Rename` / `Stat` 等方法都走加密信道。

## 错误处理

| 现象 | 含义 |
|---|---|
| HTTP 401 | 外层 `POST /tunnel` SproxySig 验签失败（凭据缺失/非法/过期/重放），未派生出隧道密钥 |
| HTTP 400 | metadata 帧损坏（长度过大 / 解密失败 / JSON 错误） |
| HTTP 500 | metadata 编码出错（极少见） |
| `Decrypt` 报 error | 密钥不匹配 / 密文被篡改 / 帧截断 |

## 端到端加密与 SK 解耦（mesh 多跳，T1）

mesh 多跳（`via-node` / `via-direct`）的数据面端到端加密**与 SproxySig SK 解耦**——
区别于上文的传统隧道（密钥由 SK 经 `DeriveTunnelKey` 派生）。多跳场景的中间节点 X
持有 SK（必须持 SK 才能注册为候选节点），若沿用 SK 派生密钥则 X 可自行算出同款
密钥解密 L⇄T 密文，端到端加密形同虚设。

**会话密钥构成**（`pkg/tunnel` 的 `Tunnel` 握手）：

- **ECDH（X25519）**：L 与 T 各自生成临时 ECDH 密钥对，交换公钥派生会话密钥（前向保密）；
- **静态密钥参与派生**（C-1 修复）：由**公开的**本端 Ed25519 身份指纹派生
  （`tunnel.DeriveRemoteStaticKey`，非 SK），绑定静态密钥使握手不可降级为匿名 ECDH；
- **Ed25519 身份 + 双向指纹 pinning**：L/T 各自提供长时身份公钥，握手时用私钥对
  「双方临时 ECDH 公钥」签名（proof of possession），对端按 `AllowedPeerFingerprints`
  白名单校验指纹；无 pin 或指纹不匹配 → 握手 fail-closed 拒绝。

**X 中间节点的角色**：只做 mux 流字节泵（`ServeE2ERelay`）——把 L⇄X 数据面密文原样
透传到 X→T 出口连接，**不建隧道、不解密、无 L/T 私钥**。即使 X 持有 SK（群准入凭证）
也无法派生会话密钥，只能看到 AES-256-GCM 密文。

**安全论证一句话**：SK 是「群准入凭证」不是「端到端数据面密钥」——两件事拆开
（ECDH 会话密钥 + 指纹 pinning），X 有 SK 也只能中转密文，读不到 L⇄T 明文。

**默认策略（2026-12）**：mesh 多跳数据面**默认启用 E2E**（`--no-e2e` 关闭；旧脚本
`--e2e=false` 仍生效）。未配置 `--e2e-peer-fp` 时为纯 ECDH——防窃听但**无 MITM 防护**，
启动时输出告警。升级顺序：**先升级所有 T/叶子节点，再升级发起端 L**（新叶子兼容旧客户端的
明文；反向不成立，新 L → 旧 T 会因 E2E 帧不被识别而失败）。

> raw E2E 字节流（`DialE2EStream/ServeE2EStream`）自流帧 v2 起固定绑定式加密（方向子密钥 +
> 单调序号），新旧版本混跑需两端同版本；mux 形态 E2E（`DialE2E/ServeE2EListener`）走 metadata
> 协商，与旧对端兼容。

**半关闭（`CloseWrite`）**：E2E 字节流 conn 实现 `CloseWrite` 并把写半关闭**转发到外层**
（mux 流 / TCP）。`relay`/`iostream.Pump` 在一个方向结束后调用 `CloseWrite` 传播 EOF；若
不转发，会退化为整连接 `Close`——反向在途数据（上传未完成时的响应、SSH 双向流）被截断。
外层无半关闭能力时保持写侧打开（不整关），由 `Close` 最终收尾。

## 安全性要点

- **完整性**：GCM tag 保证密文不被篡改，单字节翻转即触发 `Decrypt` 失败；伪造的 metadata
  长度超过 `MaxMetadataBytes` 直接 400（防远程 OOM）。v2 额外把**方向 + 单调块序号**
  绑定进 AAD：重放/乱序/反射密文块都会认证失败（v1 无此保证，仅用于兼容旧对端）。
- **抗重放（请求级）**：`Request` metadata 携带 `iat`（Unix 秒）与 `jti`（16 字节随机 hex），
  服务端 `ReplayProtector` 校验 ±5 分钟窗口 + jti 去重（上限 10 万条，按窗口清理），
  重复/过期请求返回 425 Too Early；因此重放整条 `POST /tunnel` 请求会被拒绝。
  外层 HTTP 另有 SproxySig v2 的 body hash + nonce 池（见 `docs/architecture.md` 认证段）。
- **单跳无前向保密**：单跳隧道密钥由 SK 经 HKDF 派生（`DeriveTunnelKey`），属**长期密钥**；
  SK 或服务端被攻破可解密历史录制的流量。需要前向保密时依赖外层 TLS 1.3
  （`tls.enabled: true`，默认开启）或使用 mux/多跳的 ECDH 会话密钥。
  AES-GCM 随机 96-bit nonce 的预算约 2³² 条消息/密钥（64 KiB/块 ≈ 256 TiB），
  超大规模部署应通过 SK 轮换换密钥（`sclient trust` / 凭据 Ring 轮换）。
- **外层传输**：`POST /tunnel` 的机密性只覆盖隧道内层；外层仍是普通 HTTP。生产应开启
  TLS（默认开启）或经 CDN/反代终结 TLS；明文监听的非 loopback 部署会在启动日志告警。
- **外部转发目标**：默认仅公网单播（含重定向逐跳校验），见上节「出站目标策略」。

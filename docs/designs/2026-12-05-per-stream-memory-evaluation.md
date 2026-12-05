# 每流内存与短命流池化：评估（2026-12-05，**结论：不采用**）

> 背景：AEAD 缓存落地后（#1788/#1793），1 KiB 隧道请求的 `alloc_space` 中
> `mux.newStream` 升到 **21.5%**（25.5 KB/op、169 allocs）。每请求创建 **2 条流**
> （客户端 + 服务端各一条），单流约 2.4 KiB，其中 `dataCh`（cap 64 × `streamChunk`
> 32B）≈ 2 KiB。本评估验证三个候选：缩减 `dataCh`、池化 `stream`、池化 `io.Pipe`。

## 1. 候选 A：`dataCh` 容量 64 → 32/16

### 测量方法

- `BenchmarkMuxSmallFramesBurst`（新增）：1 KiB 帧持续写、对端持续读，
  用 `Mux.Metrics().StreamOverflowSpills` 记溢出次数（窗口 64 KiB）。
- `BenchmarkTunnelMuxRequest/body_1024`：短请求每请求分配。

### 结果（同机，`-benchtime=2s`）

| `dataCh` cap | 1 KiB 持续流吞吐 | 溢出次数（单次 run） | 1 KiB 请求 B/op |
|---|---|---|---|
| 64（现状） | 773–811 MB/s | 0 | 26.3–27.0 KB |
| 32 | 714–769 MB/s | 15,054–18,159 | 23.2–23.6 KB（−13%） |
| 16 | 678–780 MB/s | 190,341–207,130 | ~22.5 KB |

### 结论：**不采用**

- 缩减容量对「短请求」确实省 B/op（cap32 −13%），但触发条件是小帧积压 > cap：
  持续 1 KiB 流下溢出 1.5–1.8 万次（cap16 达 20 万次），吞吐下降 5–8%；
- 溢出不是免费的：每帧走 `pending` 追加（锁 + 切片增长），**突发时反而增加分配**，
  与「省内存」目标冲突；
- 隧道请求体本身是 64 KiB 加密块（帧大、数量少），cap32 不会溢出——收益只来自
  「每流固定数组」，而 relay 小帧流（HTTP 响应/SSE）承担溢出代价。
- 结论：**保留 cap 64**；若未来要做自适应，需要把 `dataCh` 换成可增长环形缓冲
  （Redis 式），属独立设计。

## 1.1 采用项：`streamChunk` 32B → 24B（cap 哨兵，无溢出副作用）

- 原 `dataCh` 元素 `streamChunk{b []byte; pooled bool}` 因对齐占 **32B**（slice 24B + bool 补齐）；
  改为 `chan []byte`（24B/元素），池化块用 **cap 哨兵**识别：池化缓冲恒 `cap == MaxFramePayload+1`
  （65536），收帧缓冲子切片的 cap ≤ MaxFramePayload（65535），不可能混淆；
- 省 8B × 64 slots × 2 流 ≈ **1 KB/请求**；`StreamOverflowSpills` 不变（容量仍 64）；
- 实测（真实 TCP 加密隧道，1 KiB 请求）：**24.5–25.2 KB/op → 22.5–24.2 KB/op（−5%）**；
  xfertest 基线 −2.5%；allocs 不变。
- 不变量由 `TestPayloadPoolSentinel` 锁定（池化块 cap=65536；最大帧解出的 payload cap≤65535；
  普通切片不误判）。

## 2. 候选 B：池化 `stream`（含通道）

### 阻塞点（代码事实）

- `stream.done` 在关闭时 **close**（`closeChannels`）——关闭的 channel 不能复用；
- `dataCh` **从不关闭**，但 `Read` 的语义是「done 后仍先排空队列再报关闭」
  （I27：对端发数据后立即 Close 时不能丢已缓冲数据）⇒ 池化必须在「应用不再读」
  之后才能回收，而 `Close` 并不等待在途 `Read`；
- `handleDataFrame` 在 map 锁外 `pushData`，流可能同时被移除/回收。

⇒ 安全池化需要：**引用计数（Read/Write/push 各持一份）+ 关闭后回收时机 + 队列排空与
池化块归还**，并重做 `done` 的通知方式（不可复用已关闭 channel）。这是流生命周期
级别的重构，不是池化几行代码；在缺少真实 relay 峰值内存证据前**不投入**。

## 3. 候选 C：池化 `io.Pipe`（请求/响应体管道）

- `io.Pipe` 无 reset API；关闭后不能安全复用（`PipeReader`/`PipeWriter` 内部 channel
  已终止）；
- 每请求 2 个管道（约 5% 分配），收益小；自研可复用管道要重新实现 Close/并发语义，
  风险与收益不成比例。⇒ **不采用**。

## 4. 结论与后续

- 本轮三个候选**均不采用**，保留现有实现（正确性/吞吐优先）；
- 若真实 relay 压测显示「每流 2.4 KiB」在数千并发流下成为内存瓶颈，再按 §2 做
  **引用计数流生命周期**设计（独立 PR，含并发损坏与 -race 测试），并以本文件的
  数据作为基线；
- 短命流池化的收益上限约 2×2.4 KiB/请求（1 KiB 请求的 ~19% B/op），与 §2 的风险
  相比暂不值得。

# 传输层 Receive 缓冲池（设计，未实施）

> 状态：**已实施（2026-12-05，门禁 1–4 全过）**。目标是消除 mux 读路径每帧一次的 `make([]byte, n)`；
> 但缓冲生命周期穿越 mux 流数据面，属**协议级**改动，须先过「分配剖析门禁」再实施。
> 相关：#1709（`DecodeFrameView` 零拷贝，已消除 decode 侧拷贝）、#1706（framePool）、#1719（tcp Send 零分配）。

## 1. 现状与成本

`xfer.Conn.Receive(ctx) ([]byte, error)` 的每个实现（tcp / ws / quic / grpc / webrtc）都为单条消息
`make([]byte, n)`。mux 读循环拿到 `raw` 后：

1. `DecodeFrameView(raw)`（#1709）**零拷贝**：payload 是 `raw` 的子切片；
2. data 帧 `stream.pushData(payload)` 把 payload 放进 `dataCh`（容量 64）或溢出缓冲；
3. 应用 `stream.Read` 把 payload 拷进调用方缓冲。

因此 `raw` 的**生命周期到应用消费为止**（所有权已转移给 stream），不能在 `Receive` 返回后立即归还。
64 KiB 帧在满速中继下 = 每帧一次 64 KiB 分配，GC 压力显著（`sproxy_mux_bytes_read` 可直接换算帧数）。

## 2. 约束（先决条件）

1. **不得引入缓冲复用后的数据损坏**：任何「归还太早」都会让应用读到被后续帧覆盖的字节（最坏类缺陷）。
2. 所有透明装饰器/传输实现必须一致（`xfertest` 契约），且 mocks 不被迫实现新方法（可选能力接口）。
3. 不能牺牲 #1709 的零拷贝收益（除非 copy 成本 < 分配+GC 成本，用 benchmark 证明）。
4. 必须能按传输回退：某个传输不适合池化（如 datagram 语义，发送方要求独立缓冲）时 fail-open 走原路径。

## 3. 方案

### 方案 A（推荐）：`ReceiveInto` + 流级池化

- 新可选能力：
  ```go
  type ReceiveIntoer interface {
      ReceiveInto(ctx context.Context, dst []byte) (n int, err error)
  }
  ```
  mux 读循环持有一个（或 2–4 个）`chunkSize` 缓冲；`ReceiveInto` 返回后立刻 `DecodeFrameView`。
- 对 **data 帧**：把 payload **拷进 stream 自己的池化块**（`sync.Pool`，按 chunkSize 分档），
  把池化块放进 `dataCh`；`raw` 立即复用。应用 `Read` 从池化块拷出后**归还**。
- 对 **控制帧**：payload 很小（≤ 几十字节），直接 `make`（不池化）。
- 拷贝成本：64 KiB `memcpy`（~几 µs）vs `make`+GC（更大且抖动）；需 benchmark 证明净收益。

### 方案 B：`Receive` 返回池化缓冲 + `Release`

扩展契约：`Receive` 返回的 `[]byte` 必须在消费后调用 `Conn.Release(buf)`；mux 需要把 release
回调随 payload 一起传到 stream 消费点（dataCh 元素变成 `{buf, off, len, release}`）。
收益是零拷贝，但**每个释放点**（Read 消费、溢出淘汰、丢帧、流关闭、重传队列）都要正确归还，
错一次即 pool poisoning；实现/审查成本最高。

### 方案 C：不做

依赖 Go GC；若剖析显示 Receive 分配 < 总分配 10%，维持现状。

## 4. 决策门禁（实施前必须满足）

1. `pprof -alloc_space` 在 64 KiB 满速中继下：Receive `make` ≥ **30%** 总分配字节；
2. 方案 A 原型 benchmark：mux 64 KiB round-trip 分配下降 ≥ 50%，吞吐不回退（±3%）；
3. 竞态/损坏测试：并发 256 流 × 随机帧大小 + payload 校验（每帧内容哈希），`-race -count=100`；
4. 失败回退：无 `ReceiveInto` 的传输走原 `Receive`，行为不变（契约测试两路都跑）。

### 4.1 初步剖析（2026-12-05，**证据不足，门禁未过**）

复现：

```bash
go test ./pkg/tunnel/mux/ -run '^$' -bench 'BenchmarkMuxThroughput'   -benchtime=300ms -benchmem -memprofile=/tmp/mux.mem
go tool pprof -top -alloc_space /tmp/mux.mem
```

结果（本机，64 KiB payload）：`226 µs/op`、`392,711 B/op`、`36 allocs/op`；1 MiB payload：
`2,849 MB/s`、`1,437,018 B/op`、`39 allocs/op`。

`alloc_space` top（flat）：**测试 harness** `mux_test.echoAcceptedStream` 65.5%、
`mux_test.benchStreamRoundTrip` 13.9%、`xfertest.(*pipeConn).Send` 8.4%、`mux.newStream` 4.7%、
`getFrameBuf` 3.4%、`getWriteBuf` 2.3%。

**结论：该 benchmark 不能用于门禁判定**——它跑在 `xfertest.Pipe` 上（测试替身的 `Send`
自身分配，回显侧 `echoAcceptedStream` 每轮 `make`），生产 `Receive` 的 `make` 根本不在
top 中。需要**真实传输**的端到端 profile 才能回答「Receive 占比是否 ≥30%」：

1. 用 `tcp.FromNetConn`（或真实 xfer listener）+ 回显端构造 benchmark；
2. 或在服务端进程开 pprof（`debug_pprof_enabled`）跑真实 relay 压测，取 `alloc_space`；
3. 采样 ≥30s、64 KiB 帧、满速，过滤测试/装配噪声后再算占比。

### 4.2 真实 TCP 传输剖析（2026-12-05，**门禁 1 已过**）

新增 benchmark `BenchmarkTCPMuxRoundTrip64K`（`pkg/tunnel/bench_real_transport_test.go`）：
真实 `builtin.FromNetConn`（`tcpConn`）+ mux 回显，每轮 64 KiB 写 + 回读。

```bash
go test ./pkg/tunnel/ -run '^$' -bench BenchmarkTCPMuxRoundTrip64K   -benchtime=2s -benchmem -memprofile=/tmp/mux-real.mem
go tool pprof -top -alloc_space /tmp/mux-real.mem
```

结果：`157 MB/s`、`208 µs/op`、`95,821 B/op`、`19 allocs/op`；`alloc_space` top：

| 位置 | flat % |
|---|---|
| `xfer/internal/tcp.(*tcpConn).Receive`（`make([]byte, n)`） | **85.8%** |
| `mux.(*Mux).getFrameBuf` | 8.9% |
| `mux.(*Mux).getWriteBuf` | 4.3% |
| 其它（测试/pool） | <1% |

**结论：门禁 1 通过**（Receive 的 `make` 在真实传输 + mux 热路径占 85.8% ≥ 30%）。
注意这是**合成** benchmark（无加密/HTTP 层）；生产 relay 还叠加 TLS/加密/HTTP，占比会稀释。

### 4.3 门禁状态（2026-12-05，全部通过）

| 门禁 | 状态 |
|---|---|
| 1. Receive `make` ≥30% 总分配 | ✅ 85.8%（真实 TCP，见 §4.2） |
| 2. 方案 A：分配降 ≥50% 且吞吐不回退 ±3% | ✅ `95,232 → ~350 B/op`（−99.6%）；吞吐与基线同量级（同步 RTT benchmark，见 §4.4） |
| 3. 并发 256 流 + 内容校验 + `-race` | ✅ `TestReceiveIntoPooledDataIntegrity`：256 流 × 6 帧随机长度、逐字节比对，`-race` 通过 |
| 4. 无能力传输 fail-open 回退 | ✅ `m.recvInto == nil` 时仍走 `Receive`；xfertest/ws 等既有全包回归全绿 |

### 4.4 实施结果（方案 A）

- `xfer.ReceiveIntoer`（可选能力）+ `AssertReceiveInto`；tcp 实现 `ReceiveInto`（缓冲不足 ⇒
  `ErrReceiveBufferTooSmall` 并 fail-close，绝不截断）。
- mux 读循环：有该能力时复用一条 `recvBuf`（`FrameHeaderSize+MaxFramePayload`）；**Data** 帧负载
  拷进 `payloadPool` 块后交给流（收帧缓冲可立即复用），**Datagram** 帧拷贝隔离，其余帧在
  readLoop 内同步处理完即止。
- `stream.Read` 在换块时归还池化块（`releaseRBufLocked`）；**丢弃/关闭不强制归还**——宁可池
  命中率下降，也绝不出现「归还后仍被读」的数据损坏。

基准（`-benchtime=2s`，本机；同机基线 3 次 294–342 µs/op、95,232–95,769 B/op）：

| 版本 | ns/op | MB/s | B/op | allocs/op |
|---|---|---|---|---|
| 基线（`Receive` 每帧 make） | 294,556–341,849 | 95.9–111.3 | 95,232–95,769 | 19 |
| ReceiveInto + 池化 | 229,353–253,005 | 129.5–142.9 | **335–382** | **16** |

> 该 benchmark 是同步 RTT 型（每轮写完再读），copy 成本被 RTT 掩盖；收益主要来自分配/GC
> 下降（−99.6%）。高并发多流下的吞吐需在真实 relay 压测复核（非本设计门禁）。

## 5. 测试与迁移

- `xfertest` 新增契约：`ReceiveIntoRespectsCallerBuffer`（short dst ⇒ 明确错误，不得截断）、
  `ReceiveIntoDoesNotRetain`（返回后调用方可复用 dst）。
- mux：池化块在 `Read` 拷贝后归还；`Close`/溢出淘汰/窗口违规路径全部归还（用 `sync.Pool` 的
  `New` 计数或测试专用计数断言「借出=归还」）。
- 迁移顺序：tcp（最简单）→ ws → quic/grpc/webrtc；每步独立 PR + 契约测试。

**执行状态（2026-12）**：

| 传输 | 状态 | 说明 |
|---|---|---|
| tcp | ✅ #1783 | 前缀 + body 直读 dst；`Send` 已是两次 `WriteFull` |
| ws | ✅ | `conn.Reader` 直读 dst（不再整条 `Read` 分配）；dst 不足 ⇒ Close + `ErrReceiveBufferTooSmall` |
| quic | ✅ | 前缀 + body 直读 dst；`Send` 同步改为两次 `WriteFull`（去掉 4+len 拼接分配） |
| webrtc | ✅ | DataChannel `Read(dst)` 直读（省掉每帧 1 MiB 缓冲）+ 就地去除 4B 前缀；`ErrShortBuffer` ⇒ `ErrReceiveBufferTooSmall` |
| grpc | ⛔ 不适用 | `stream.Recv()` 返回已分配消息；`ReceiveInto` 只能额外拷贝、不会减少分配 |

## 6. 决策回顾与维护约束

- 原「暂不做」理由（归还时机错误 = 静默数据损坏）**仍是维护约束**：任何归还点改动必须保持
  「只在确认消费完后归还」；丢弃/关闭路径宁可漏归（池命中率下降）也不得提前归还。
- 收益主要在分配/GC；同步 RTT 型 benchmark 无法体现高并发吞吐，真实 relay 压测另测。

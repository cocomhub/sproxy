# 传输层 Receive 缓冲池（设计，未实施）

> 状态：**设计（2026-12-05）**，未排期。目标是消除 mux 读路径每帧一次的 `make([]byte, n)`；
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

## 5. 测试与迁移

- `xfertest` 新增契约：`ReceiveIntoRespectsCallerBuffer`（short dst ⇒ 明确错误，不得截断）、
  `ReceiveIntoDoesNotRetain`（返回后调用方可复用 dst）。
- mux：池化块在 `Read` 拷贝后归还；`Close`/溢出淘汰/窗口违规路径全部归还（用 `sync.Pool` 的
  `New` 计数或测试专用计数断言「借出=归还」）。
- 迁移顺序：tcp（最简单）→ ws → quic/grpc/webrtc；每步独立 PR + 契约测试。

## 6. 为什么现在不做

- 现有 #1709 已消除 decode 拷贝；剩余成本是**帧数据本身**，池化必然引入流级缓冲所有权；
- 一旦归还时机错误，表现为**静默数据损坏**（比崩溃更难定位），需要独立设计与充分测试预算；
- 先完成本轮已交付的 DoS/观测/SSE 低延迟收口，等真实吞吐剖析数据再决定是否投入。

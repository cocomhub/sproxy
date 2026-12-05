# 隧道请求延迟优化（wave 2）：分析与计划（2026-12-06）

> 背景：AEAD 缓存 / 零分配收帧 / 24B dataCh 已把**分配**压到较低水平（真实 TCP 1 KiB
> 请求 22.5–24.2 KB/op）。本轮转向**固定延迟**：空 body 请求仍需 ~410 µs，远高于
> 裸 mux 流生命周期（~50 µs），说明成本主要在多帧、多唤醒与多 goroutine 跳转。
>
> 基线：真实 TCP + 加密 `Tunnel`（`builtin.FromNetConn`，loopback，Windows i7-12700F），
> benchmark 见 `pkg/tunnel/tunnel_tcp_bench_test.go`。

## 1. 基线数据（`-benchtime=2s`，多次取样区间）

| 场景 | 延迟 / 吞吐 | 分配 |
|---|---|---|
| 空 body 请求（GET 语义） | **407–418 µs** | 18.0–18.3 KB，147 allocs |
| 1 KiB 请求（conc=1） | 573–712 µs（1.4–1.8 MB/s） | 23.2–23.8 KB，199 allocs |
| 1 KiB 请求（conc=8） | 3.1–3.2 MB/s（≈3200 req/s） | — |
| 1 KiB 请求（conc=32） | 2.7–2.9 MB/s（不再增长） | — |
| 64 KiB 请求 | —（body 主导） | ~575 KB/op，~330 allocs |
| 1 MiB 请求 | 25.4–32.9 ms（31.9–41.2 MB/s） | ~6.6 MB/op，~2.6k allocs |
| 裸 mux 流 Open+Close | **48–52 µs** | 4.87 KB，24 allocs |

### 已落地的第一项（P0）：meta 帧合并

`[4B len][meta]` 原本分两次 `Stream.Write`（两个 mux 帧、两次 writeLoop 唤醒 + 两次
`conn.Send`）。合并为一次写后（`writeMetaFrame`，请求与响应各一处）：

- 空 body 请求：**407–418 µs → 243–311 µs（约 −30%）**，allocs 147 → 131；
- 1 KiB 请求：延迟在噪声内（body 帧占主导），allocs 199 → 183；
- 协议字节流不变（仍是 `[len][meta]`，只是合并进同一帧）。

## 2. 诊断

1. 空请求固定成本 ~410 µs，而裸流 Open+Close 仅 ~50 µs ⇒ **帧数/唤醒次数/goroutine
   跳转**是主项，不是对象分配；
2. 每请求至少 6 次调度跳转：客户端 `Do`（同步写 meta/body + 读响应）→ TCP readLoop →
   accept → handler goroutine → 请求体解密 goroutine + `io.Pipe` → 响应体加密 goroutine +
   `io.Pipe` → writeLoop → TCP。每个 mux 帧还各自触发一次 writeLoop 唤醒 + `conn.Send`；
3. conc 1→8 吞吐约 ×2，8→32 不再增长（饱和 ~3 MB/s）：疑似服务端「readLoop → accept →
   handler」或 writeLoop 串行化瓶颈；需 `runtime/trace` 取证，**不做无证据优化**；
4. 每请求 2 个 `io.Pipe` + 2 个后台 goroutine（服务端体解密/加密）是固定成本的一部分，
   但去掉可能牺牲大 body 的流水线吞吐（历史 #1714 实测同步解密吞吐下降）——需按 body
   大小自适应。

## 3. 计划（按收益/风险排序）

### P0（已落地）meta 帧合并
- 收益：空请求 −30% 延迟、−16 allocs；风险低；无协议变化。

### P1 帧/唤醒继续收敛（**部分已落地**）
- ✅ **meta 与首块 body 合并写**（2026-12-06）：请求（`sendEncryptedRequest`）与响应
  （`writeEncryptedStream`）把 `[len][meta]` 与第一个加密块合并为一次 `writeFull`，其余
  body 用同一加密器续写（v2 序号连续）。协议字节流不变。
  - 实测（真实 TCP 加密隧道，1 KiB 请求，同机 A/B）：**565–707 µs（1.45–1.81 MB/s）
    → 238–303 µs（3.4–4.2 MB/s）**，allocs 183 → 157；空 body 请求无合并对象，延迟持平；
    1 MiB 请求在噪声内（未回退）。
- ⬜ `CloseWrite` 与末帧合并（mux Flags + 版本门控）：**暂缓**——原型去掉重复
  `CloseWrite` 后 nil-key 路径出现阻塞（双重 close 帧虽然冗余但幂等），需协议级
  flag + 版本协商与完整双端测试，风险高于收益，留待 P4 之后评估。
- 判据：帧计数下降、空/小 body 延迟改善、大 body 吞吐 ±3%。

### P2 服务端请求体解密去 pipe（**已评估，不采用**）
- 原型：lazy `decryptReader`（`Read` 时解密一块，池化明文块）替代 `io.Pipe` + goroutine；
- 结果（真实 TCP，同机 A/B）：
  - 小 body（空/1 KiB）：延迟在噪声内，B/op 仅小幅下降（~7%），无收益；
  - **1 MiB 请求：31.9–41.2 MB/s → 26.5–31.3 MB/s（−20–25%）**——解密与 handler
    读取失去重叠，大 body 吞吐明显回退；
- 结论：**回退**，保留 pipe（解密 goroutine 与读取重叠）。P3（响应体加密）同理，
  只能做「按 body 大小自适应」，不能对大 body 去掉流水线。

### P3 响应体加密去 pipe / 自适应（**已评估，不采用**）
- 原型：`streamRecorder` 先缓冲响应体（32 KiB 阈值），handler 在阈值内结束且未 Flush 时
  同步发送（无 per-request pipe/goroutine）；溢出/Flush 切回流式并回放缓冲。
- 实测（真实 TCP 加密隧道，同机 A/B）：
  | 场景 | 前 | 后 |
  |---|---|---|
  | 空请求 | 198–213 µs，17.5–17.9 KB | **672–804 µs，69.8–71.2 KB** |
  | 1 KiB 请求 | 243–277 µs，23.8–24.3 KB | 247–405 µs，74.6–79.8 KB |
  | 64 KiB | 3.39–3.63 ms | 4.19–4.33 ms |
  | 1 MiB | 43.2–44.2 ms | 50.0–51.2 ms |
  | conc=32 B/op | ~0.86 MB | 2.5–2.7 MB |
- 结论：**回退**。32 KiB 预缓冲的分配/拷贝 + 同步路径的 chunk 缓冲开销，抵消了省下的
  pipe/goroutine；对流式/大响应还要额外回放与切换复杂度。保留 pipe（流式加密流水线）。
- 后续若要再试，必须用**惰性小缓冲**（无预分配）并以 B/op 不增为前提。

### P4 帧写/唤醒收敛（**小帧 syscall 合并已落地**）
- ✅ **tcp Send 小帧单次写**（2026-12-06）：≤4 KiB 帧把 4B 前缀 + payload 合并进池化缓冲，
  一次 `WriteFull`（syscall 减半；>4 KiB 帧保持两次写避免大拷贝）。实测（真实 TCP 加密隧道）：
  - 1 KiB 请求 conc=1：358–469 µs（2.2–2.9 MB/s）→ **219–243 µs（4.2–4.7 MB/s）**；
  - conc=32：4.0–4.7 MB/s → **8.1–9.1 MB/s**；空请求 325–468 µs → **200–220 µs**；
  - B/op 不增（池化缓冲命中；1 MiB 大帧路径不变）。
- ⬜ writeLoop 直写/批量（高风险，需独立设计）：剩余并发/唤醒瓶颈。
- 空闲时直接 `conn.Send`（锁串行化）或 readLoop/writeLoop 批量提交，减少每帧一次唤醒；
- 风险：与重传队列、窗口信用、并发 Send 契约交互；需独立设计与 -race 压测；
- 判据：conc=8/32 吞吐 ≥2× 提升，帧语义/重传测试全绿。

### P5 stream 生命周期池化（引用计数，高风险，门禁）
- 收益上限：~4.87 KB / 24 allocs per request（空请求的 ~27%）；
- 门禁：真实 relay 多流压测证明「每流 2.4 KiB」成为内存瓶颈，再按
  `2026-12-05-per-stream-memory-evaluation.md` §2 的引用计数方案实施。

### P6 真机 relay / file API 压测（环境依赖）
- TLS + 加密 + 多节点 + 长稳，验证本轮 P0–P3 在真实链路的收益与尾部延迟。

## 4. 暂不做（已有数据）

- `dataCh` 容量缩减：小帧突发溢出 1.5–20 万次、吞吐 −5–8%（评估文档已归档）；
- `io.Pipe` 池化：stdlib 无 reset，收益/风险不成比例；
- `streamChunk` 再压缩：已用 cap 哨兵做到 24B（#1799）。

## 5. 复现

```bash
go test ./pkg/tunnel/ -run '^$' -bench 'BenchmarkTunnelTCPEmptyRequest|BenchmarkTunnelTCPRequestScaling|BenchmarkMuxStreamOpenClose' \
  -benchtime=2s -benchmem
```

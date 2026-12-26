# Secret 加密卷（Encrypted Volume）功能文档

> 本文档面向使用者：如何配置、寻址、使用加密卷（`type=secrets` + `type=secretdata`），以及安全模型与未来方向。
> 设计规格详述见 `docs/archive/2026-10-01-secret-volume.md`；历史决策与方案反复的 WHY 见
> `docs/archive/2026-10-01-secret-volume-decisions.md`；算法包文档 `pkg/cryptox/shardseal/README.md`、
> 卷包文档 `pkg/volume/secretdata/README.md`。

## 1. 能力总览

Secret 加密卷把「写入自动分块加密、读取自动解密」沉淀为通用能力，对上层文件读写透明。核心能力：

- **加密算法（shardseal）**：纯 Go 随机分块 + AES-256-GCM + scrypt 派生（仅依赖 `golang.org/x/crypto`）。
  每文件随机盐（32B）→ scrypt 派生文件密钥；每段随机 nonce（12B）。
- **流式分块加密（可 seek 源）**：可 seek 输入（multipart.File / `*os.File` / SectionReader 等）**逐块
  ReadAt + 流式哈希**，内存峰值 O(单块上限)（默认 ≤ block_policy.max，2^14 默认档下 ≤200MiB）；
  纯流不可 seek 回退读全文（功能不变，峰值 1× 文件，见 §3 `max_file_bytes`）。磁盘格式/meta/块布局
  与旧写路径逐字节同构（向后兼容）。
- **两类封装卷**：
  - `secrets` 卷（wrapper）：存加密密钥文件（secret 文件本身不加密），底层任意卷的 `secrets/` 目录。
  - `secretdata` 卷（wrapper）：写入自动分块加密、读取自动解密，底层任意卷，对上层透明。
- **匿名性（对底层存储隐藏结构）**：底层卷上所有可见名称（目录/分块/meta）都是加密随机的，
  不暴露原始文件名、路径层级、文件大小、内容指纹之外的元数据（详见 §7）。
- **冗余（实验性）**：可选 XOR parity（k-of-k+1）纠删，任一分块丢失/损坏可恢复（§3.6）。

## 2. 快速开始

在 `volumes[]` 下声明 **secrets 卷** + **secretdata 卷**。secretdata 卷通过
`extra.secret_url` 引用 secrets 卷读取密钥。**声明顺序无关**（2026-10-15）：装配按**服务级四步序**
进行——① Store 已装配卷集 → ② 先行补装「不依赖封装声明卷」的 secretdata 卷 → ③ 封装声明卷补装
（`enclosure.AttachAll`，嵌套 secrets/secretdata 链由此装配）→ ④ 后置补装「`secret_url` 指向封装声明卷」
的 secretdata 卷；故 secretdata 卷既可与被引用的 secrets 卷同处 config 且顺序任意，也可引用**嵌套**
（`extra.target: "<卷>/<子目录>"`）的 secrets 卷。

```yaml
volumes:
  - name: "default"            # 默认卷（首卷；本地），其余卷排后
    type: "local"
    root: "./storage"

  - name: "mykeys"             # type=secrets：密钥管理卷（底层卷 secrets/ 目录视图）
    type: "secrets"
    extra:
      target: "local"          # local（缺省）= 本地 `<root>/secrets/` 目录下存密钥
      root: "./storage/keys"   # 注意：**必须写在 extra 里**（顶层 root 只服务本地卷，外部卷忽略）

  - name: "vault"              # type=secretdata：透明加密封装卷（卷内文件加密落盘）
    type: "secretdata"
    extra:
      target: "local"          # 底层卷本地根（secretdata 卷自身物理落盘处）
      root: "./storage/vault"
      secret_url: "secrets://mykeys/datakey"  # 从 mykeys secrets 卷读密钥（必填）
      # algorithm: "shardseal/aes-256-gcm"    # KDF 档位（缺省 = 默认档 standard）
      # erasure: false                         # XOR parity（实验性，可选）
      # max_file_bytes: 0                     # 单文件上限（0 = 不限）

# 不声明 secrets 卷时：**per-owner 默认桶**（每个 owner 各自的
#   <storage_root>/<owner>/meta/secrets/，owner 首次使用时自动派生；在 meta 桶内 ⇒
#   密钥字节不计入该 owner 的用户用量/文件数）。
#   - 服务级声明（本示例这种 config volumes[] 写法）**没有 owner 上下文** ⇒
#     `secret_url` 必须指向**显式命名**的 secrets 卷（如 secrets://mykeys/datakey）；
#   - 经建卷 API（`POST /api/volumes/user`，SproxySig 身份）创建带 secret_url 的卷时，
#     可写 `secrets://default-secrets/<name>` → 解析到**该 owner 自己的**默认桶
#     （谁创建 = 谁的桶；与 `sclient secret create` / `/api/secrets` 同一份密钥）。
```

密钥文件（`secrets://mykeys/datakey`）需**手动放置**：在 secrets 卷底层 `<root>/secrets/` 目录放一个
64-hex 文本文件（如 `datakey`）。sclient 加密卷文件面已接线（上传/下载/改名/删文件/删目录，见 §8），
密钥文件由运维放置（`sclient trust login` 不会创建卷内密钥文件；本地工具 `sealfile` 只读该文件做
本地加密，不创建 secrets 卷密钥）。

配置完后重启 sproxy，`volumes[]` 即含 `vault`（加密卷），可经 `secretdata://vault/<path>` 读写（见 §4）。

### 2.1 本地加解密工具（`sclient sealfile`）

`sclient sealfile`（本地命令，不连服务端）用与 secretdata 卷**同一写内核**（`secretdata.NewFS`）
在本地加密文件，加密产物可直接作为 `type: secretdata` 卷根加载播放（详见 `docs/cli.md`「sealfile」）：

```bash
# 本地加密（视频自动关键帧分块，与 sproxy 同款）
sclient sealfile encrypt movie.mp4 --key ./datakey --output-dir ./sealed
# 产物目录作为 secretdata 卷根装配：extra.root=./sealed + secret_url 指向同一密钥文件
# 解密还原 / 查看产物信息
sclient sealfile decrypt ./sealed --key ./datakey -o movie.mp4.restored
sclient sealfile info ./sealed --key ./datakey
```

- 产物逻辑布局 `<owner>/user/<名>` 对齐服务器键空间（`Location.FSPath` 恒 owner 前缀）：
  `--owner` 默认 `anonymous`；**签名请求的 owner 即 AK 字符串**，产物要命中须用对应 AK。
- 密钥文件内容**原样字节**作 secret（与 `secret_url` 读取同一语义，不要求 hex）。
- 命令/配置段（`sealfile.key` / `sealfile.out_dir` / `sealfile.owner` 等）见 `docs/cli.md`。

## 3. 配置参考

### 3.1 secrets 卷（`type: "secrets"`）

| extra 键 | 默认 | 说明 |
|----------|------|------|
| `target` | `local` | 底层卷名；`local` = 本地 `<root>/secrets/` 目录。**嵌套封装（2026-10-06）**：`<卷名>/<新子目录>`（如 `main/videos`）引用已创建卷的**新空子目录**作封装根——子目录须当前不存在，同卷路径重叠互斥占用（见 §3.4）。**外部源底座（2026-10-19 更正）**：嵌套形态 `<外部卷>/<子目录>` 已支持（s3/baidupcs/pikpak/cluster 等外部源作封装底层，装配层接线 + 外部后端替身单测覆盖，暂无真实网盘 e2e，见 §9.1）；仅「外部卷**整卷**」（`target: <外部卷名>` 无 `/`）仍为预留片 |
| `root` | 无（必填） | `target=local` 时的本地根目录——**写在 `extra` 内**；它是**父目录**，`secrets/` 段由装配层拼接（密钥落 `<root>/secrets/<名>`） |

### 3.2 secretdata 卷（`type: "secretdata"`）

| extra 键 | 默认 | 说明 |
|----------|------|------|
| `target` | `local` | 底层卷根（secretdata 物理落盘处）。**嵌套封装（2026-10-06）**：`<卷名>/<新子目录>`（如 `main/videos`）引用已创建卷的新空子目录作封装根——MakeDir 创建空目录 + 可写封装子视图，密文落 `<卷>/<子目录>/`；子目录须不存在，互斥占用防重复选底层（§3.4）。**外部源底座（2026-10-19 更正）**：嵌套形态 `<外部卷>/<子目录>` 已支持（s3/baidupcs/pikpak/cluster 等外部源作封装底层，装配层接线 + 外部后端替身单测覆盖，暂无真实网盘 e2e，见 §9.1）；仅「外部卷**整卷**」（`target: <外部卷名>` 无 `/`）仍为预留片 |
| `root` | 卷根 | `target=local` 时的本地根 |
| `secret_url` | 必填 | `secrets://<卷>/<name>`，从 secrets 卷读密钥；引用的 secrets 卷须先装配 |
| `algorithm` | `shardseal/aes-256-gcm` | **KDF 阶段档位**，见 §3.3 |
| `block_policy` | `{mode: random, min: 1MiB, max: 200MiB}` | 分块策略（§3.4） |
| `block_rules` | 空 | **分块规则基线**（§3.4.1）：按「路径正则 + 体积区间」命中 `mode: single`（整文件单块）。运行期规则（Web UI / API）优先于它 |
| `meta_pad_bytes` | `min_block_size` | meta 加密落盘的 pad 目标基准（§3.4） |
| `temp_dir` | 系统临时随机目录 | **写路径**临时空间（0700）。读路径自 2026-10-18 起**不落任何临时文件**（按需解密）；启动时会清理该目录内 `decrypt-*` 明文残留（升级前崩溃遗留） |
| `preserve_mtime` | `false` | 默认 blob mtime 打散；`true` 才透传原始 mtime（§3.5） |
| `gc_interval` | `0`（禁用） | 后台孤儿/墓碑 GC 周期（§6；可选维护工具，默认关） |
| `max_file_bytes` | `0`（不限） | 单文件上限（文件级总闸；流式路径按声明 size 预检，§9） |
| `meta_cache_bytes` | `256 MiB`（零值即默认） | **L1b 元数据内存缓存**字节上限（负值 ⇒ 关闭缓存）。依据实测：单条大 meta 常驻 ~82 MB、加载瞬时峰值 ~350 MB，且加载吞吐在并发 4 后饱和 ⇒ 默认约容纳 3 条，**再大无益**；同时有**加载并发闸**（`min(4, 预算/单条)`）兜住瞬时峰值 |
| `meta_cache_quota_bytes` | `2 GiB`（零值即默认） | **L1a 精简 meta 磁盘缓存**配额（负值 ⇒ 不限制）。超配额时按 **mtime 最旧优先**淘汰（缓存可重建 ⇒ 无需维护访问序）；实测该目录曾无上限涨到 **5.29 GB / 9,489 文件** |
| `disable_meta_prewarm` | `false`（= **默认开启**） | 关闭「启动后**后台限速预热** L1a（磁盘）」。预热**只写磁盘、不常驻内存**，复用 `readFileMetaFast`（自动复用并发闸）并**限速**（每文件 1s，对远端卷是必需的节流）；跳过已缓存项。价值边界：**L1a 只省带宽不省 CPU**（命中后仍要解密+解析 ≈584 ms）⇒ 对**外部卷**（读 meta 起 CLI，秒级）有意义，本地卷收益小 |
| `targets` | 空 | 多 local root 副本列表（write 复制全部 target、读主失败回退；§3.6） |
| `erasure` | `false` | XOR parity 基于（**实验性**，§3.7） |
| `dedup` | — | **预留、装配层不接线**（不解析 `extra.dedup`），内容去重为独立内容寻址子系统的未来能力 |

### 3.3 Algorithm 档位

`algorithm` 选 KDF 强度档位（scrypt 参数随 Algorithm 版本化；各档为**不同 AlgoVersion + 不同的
KDF 派生域**，同 secret+salt 不同档派生 key 不同，**跨档 fail-closed**）：

| 档位 | 算法名 | N | 单次派生 | 真实 scrypt 内存（RFC 7914） | 用途 |
|------|--------|-----|----------|------------------------------|------|
| standard（默认） | `shardseal/aes-256-gcm` | 2^14 | ~25ms | 16MiB | 生产默认（面对高熵密钥的性价比档） |
| high（保守） | `shardseal/aes-256-gcm-high` | 2^17 | ~202ms | 128MiB | 兼容对低熵/口令类 secret 的保守档 |
| low（测试/低配） | `shardseal/aes-256-gcm-low` | 2^12 | ~6ms | 4MiB | 测试/低配服务器 |

> 内存口径 = 真实 scrypt 内存，按 RFC 7914 = `128 × r × N` 字节，r=8/p=1 各档统一。
> **论证（为什么不担心档位）**：secretdata 的 secret 是 **256-bit 高熵随机**，暴力破解成本本就
> 不可枚举，KDF 档位（scrypt 参数）不影响高熵密钥的暴力破解——它只承担**域分离**与抗离线字典。
> 因而默认档 2^14 即「性能/防御均衡」；`high` 档仅供对低熵/口令类 secret 的保守兼容。

**mockkdf（测试档位，生产禁配）**：子包 `pkg/cryptox/shardseal/mockkdf` 提供测试/开发用的**轻量派生**
（HKDF-SHA256 ~µs，算法名 `shardseal/aes-256-gcm-mock`），供 secretdata 等组装层测试——算法可靠性
仍由 shardseal 真实档维护，mock 只轻量化派生、加密仍真实。**仅供测试/开发，生产配置不得使用。**

### 3.4 block_policy & meta_pad_bytes

`block_policy`：`{mode, min, max}` — `mode: random`（默认，1MiB-200MiB 随机分块）或 blocklet
细分 `blocklet_mode: fixed`（块内定长 blocklet，默认 64KB-4MB，支持随机访问只解目标段）；
`min`/`max` 覆盖块大小区间。零字节文件（0 字节）支持**仅 meta 落盘**（合法 Meta：
`Original.Size=0`、无分块/blocklet，只上传加密 meta blob；不产生数据分块）。

`meta_pad_bytes`：文件/目录 meta 明文加密前的 pad 目标基准（默认 = `min_block_size`）。目标 =
`meta_pad_bytes + rand(meta_pad_bytes)`，受统一格式 R 地板（8B 长度头，196B）约束，使 meta
blob 与底层分块大小分布**重叠**，底层难以凭文件大小区分 meta 与数据。

#### 3.4.1 block_rules（分块规则，2026-11-26）

按「用户可见相对路径 + 体积区间」把文件路由到 `mode: single`（**整文件 = 1 个块 / 1 个底层 blob**，
1 次上传），适用于图片/文本/日志/已压缩包这类随机分块无收益的小文件。

```yaml
volumes:
  - name: "vault"
    type: "secretdata"
    extra:
      block_policy: {mode: random, min: 1MiB, max: 200MiB}
      block_rules:                        # 静态基线（可选；运行期规则优先）
        - path_regex: '^archive/.*\.zip$'
          max_size: "20MiB"
          mode: single
          priority: 100
        - path_regex: '\.jpg$'            # random 用于压制更宽的 single 规则
          max_size: "20MiB"
          mode: random
          priority: 10
```

| 字段 | 说明 |
|---|---|
| `path_regex` | 对**用户可见相对路径**（`<owner>/user/` 之后）做**子串匹配**（RE2）。要整串语义自行写 `^...$` |
| `min_size` / `max_size` | 体积**闭区间**；0/缺省 = 该侧不限 |
| `mode` | `single`（整文件单块）或 `random`（卷默认变长分块） |
| `priority` | 降序；同值按声明序；**首命中即停** |

约束（fail-closed）：`single` 必须给 `max_size` 且 `max_size ≤ min(64 MiB, block_policy.max)`；
单卷 ≤ 64 条；正则须可编译。**只影响新写入**：改规则不重写已落盘文件。

**卷级 `block_policy.mode: single` 会被装配期拒绝**（2026-11-27）：卷级形态无法表达「超过 64 MiB
的文件怎么办」，会让大文件整卷写失败；请一律用上面的 `block_rules` 规则形态（超限文件自动回落
`random`）。

**回显与排障**：`GET /api/volumes/{name}/detail` 的 `block_policy` 分区除 `rules`/`version` 外还回显
`baseline_rules`（静态基线）、`effective_source`（`runtime`/`baseline`/`volume_default`）与
`limits{hard_max, volume_block_max, effective_max}`——「规则为什么没生效」先看 `effective_source`。

**多实例边界**：规则持久化在 `state_store`。默认单机使用**本地兜底 StateStore**（`<存储根>/state/
volume-settings`），其 CAS 只保证**进程内**互斥 ⇒ 多实例部署必须配 `state_store: mongo`（或集群
模式）。多实例保存规则后，其它实例用 `POST /api/volumes/refresh?volume=<卷>`（或 `sclient volume
refresh <卷>`）即可重载规则——refresh 现在会**顺带重载卷设置**。

优先级链：**运行期规则（StateStore，`volume_policy/<卷名>`）> `extra.block_rules` 静态基线
> 卷默认策略**。运行期规则经 Web UI 卷详情（或 `PUT /api/volumes/{name}/settings/{section}`）维护，
持久化依赖 `state_store`（未装配时该分区只读）。

### 3.5 preserve_mtime

默认（`false`）底层 blob mtime = 原始 mtime + 随机偏移（0-48h），打散同文件分片的时间聚类特征；
逻辑层 Stat/ListDir **暴露** meta 密文内原始 mtime（UnixNano；文件条目有值、目录条目恒 0），
不受打散影响；`preserve_mtime: true` 才把原始 mtime 也透传到底层 blob。
**2026-10-18 勘误**：旧文案称「恒用 mtime 排序」与实现不符——列表**排序**是「目录优先 + 名称升序」，
且此前 `Entry.MTime` 根本没填（上层 `ModTime` 因此恒 0，已修）。

### 3.6 targets（多副本，实验性）

`targets: [<root1>, <root2>, ...]` 声明 extra 本地副本根列表：写路径把自包含容器复制到全部 target，
读取主 target 失败回退副本。跨外部卷（baidupcs/s3/webdav/嵌套）接线留后续片；当前仅多 local root。

### 3.7 erasure（XOR parity，实验性）

`erasure: true` 启用 k-of-k+1 纠错：对 ≥2 个数据分块按最大长度补零对齐后逐字节 XOR 生成 parity
段（独立加密分块文件），任一分块丢失/损坏可由其余分块 XOR 复原。纯 stdlib，**未生产验证**，默认关
闭。

#### 3.7.1 评估与启用判据（2026-12-05）

**要解决的问题（真实数据）**：存量 28 个文件各缺 1 个数据分块（合计缺失 144 MB），
全量重传需 1.6 GB；而 `erasure` 的 parity 段本可 XOR 复原**任意一个**丢失的数据分块
（前提：该文件 ≥2 个数据块）。

**代价（与 k 的关系）**：XOR parity 是 k-of-k+1，每个文件多存 **1 个分块**：

| 文件分块数 k | 冗余开销 ≈ 1/k | 单块丢失可自愈 |
|---|---|---|
| 2 | +50% | ✅ |
| 4 | +25% | ✅ |
| 8 | +12.5% | ✅ |
| 1 | 0（**不生成 parity**） | ❌（已有装配期 `erasure × single` 告警） |

**已具备 / 缺口**

| 项 | 状态 |
|---|---|
| parity 生成与 `OpenRangeRead` 的 erasure 感知读取 | 已实现（§3.7，「实验性」） |
| 单块丢失 ⇒ 从 parity 复原并**写回**缺失块 | ✅ 2026-12-05（`repair-chunks --from-parity`，先备份、按 `OrigSHA256` 校验） |
| parity 自身丢失的可见性 | ✅ 2026-12-08：审计已在 `MetaAuditReport.MissingParity` 统计；现在会登记 **`blob_parity_missing`**（卷级汇总、`needs_human`），detail 明确「数据仍可读、失去丢 1 块可自愈」 |
| 单块/parity 丢失的真机验证 | ⚠️ 单测已覆盖「删 1 块 ⇒ parity 复原写回、内容一致」「parity 缺失 ⇒ fail-closed」；真机矩阵仍待做 |

**读取期缺失可见性（2026-12-07）**：范围读命中后端 `not found` 且无 parity 时，除返回错误外
还会登记 `blob_chunk_missing` 事项（`retryable=false`，detail 含 chunk / 容器 / 原始错误）。
依据真机数据：同一 baidu blob `not found` 在 10 分钟内触发 **114 次** `/download/chunk` 500，
此前只能 grep 日志定位；现在可在 `sclient issues` 直接看到并按 detail 的指引从源重传。

**已 opt-in（2026-12-08，仅归档卷）**：本机 `baidu` 卷按本条在卷 `extra` 加了 `erasure: true`，
实测新写入文件带 `parity` 段（`volume trace` 可见），`repair-chunks --from-parity --dry-run` 走通、
全文件回读 sha256 与源一致。**只影响此后新写入的文件**（旧文件仍是原布局、无 parity，依旧只能从源修）；
`k=1`（单块）文件不生成 parity（装配期有 `erasure × single` 告警）。

**建议（默认仍关闭）**：把 `erasure` 作为**按卷 opt-in**，仅用于归档型卷（写入后极少改写），
并补齐三件事后再默认开启评估：

1. `repair-chunks` 增加 **parity 优先**路径：有 parity ⇒ 无需外部源即可自愈（成本最低，
   且不依赖原分享是否还有效）；
2. parity 缺失/不可用时登记事项（与 `blob_chunk_missing` 同级），避免「以为有冗余」；
3. 真机验证矩阵：删 1 个数据块 / 删 parity / 同时删两块（应失败且明确报错）。

**不推荐的场景**：`k=1` 的文件（无冗余）、频繁改写/重传的卷（parity 需与数据同事务更新，
写入放大翻倍）、存储已接近配额的卷（+12.5%~+50%）。

#### 3.7.1a 装配期列举重试：单次等待封顶（2026-12-05）

装配期对每个容器列举失败会重试 6 次（外部网盘抖动/限流属瞬时；重试耗尽仍 **fail-closed**，
绝不挂载不完整视图）。原退避为 `n² × 5s = 5/20/45/80/125` 秒（**每容器累计 ≈ 4.6 分钟**）——
真机远端 `31034` 抖动时多波容器重试叠加，把启动拖到 **20–40 分钟**。

现改为**单次封顶 20s**：`5/20/20/20/20`（累计 ≈ **85 秒**，约 3 倍缩短），尝试次数不变
（仍覆盖分钟级抖动）；长时间宕机仍 fail-closed。`Options.listRetryBase` / `listRetryAttempts`
仍可覆盖；封顶是常量（不做配置，避免又一个可漂移参数）。

#### 3.7.1b 扫描断点续扫与限流（2026-12-27）

远程加密卷首次注册/无快照重启需扫描容器树 + 目录 meta + 全部文件 meta（可达数分钟），
深目录 + 大量文件会触发网盘限流（31034）。现补齐：

- **并发限制**：容器树递归列举并发 `maxContainerWalkParallel` 8 → **4**；容器内文件 meta
  加载新增 `scanMetaGate`，并发不超过 `min(loadGate, maxContainerScanParallel=4)`（保留
  `loadGate` 的 scrypt 内存预算约束）。
- **断点续扫（`.scan` 检查点）**：启用索引快照路径时（用户 secretdata 卷已**默认注入**
  `index_snapshot_path` 或专用 `scan_checkpoint_path`；远端 target 默认仅注入检查点路径、不持久
  完整快照；本地 target 后端会清空快照路径），**Phase 0 容器树列举完成后即写
  容器清单检查点（`phase=containers`）**，重启直接复用清单跳过 dirContainers 递归列举；
  **Phase 1 目录 meta 扫描按批推进并周期写 `phase=dir_metas` 检查点（`DirScans` + 已完成
  容器）**，重启跳过已完成容器；Phase 2 路径解析完成后改写为 `phase=file_metas` Partial
  检查点（目录映射 + 已完成容器），文件 meta 阶段**按批并发**推进（每批 ≤
  `maxContainerScanParallel=4` 并行容器，内部文件读取仍受 `scanMetaGate≤4`；确定性容器顺序），
  检查点间隔默认取 `max(16, total/8)`（约 ≤8 次全量检查点写，避免大卷每 16 容器序列化/加密
  落盘的 O(N²) 写放大；测试可注 `scanCheckpointEvery`）。中断/重启时 `loadIndex` 优先尝试完整快照 →
  容器清单检查点（跳 Phase 0）→ `dir_metas` 检查点（跳已完成 Phase 1）→ `file_metas` 检查点
  续扫；成功后写完整快照并删除 `.scan`。
- **安全语义**：`Partial` 检查点**绝不作为可用索引直接服务**（完整快照路径显式拒绝）；续扫前
  与完整快照走同一套校验（顶层容器集合 + 抽样 Stat；任一步失效即丢弃 `.scan` 回退全量扫描）；
  续扫模式下单个文件 meta 读取失败先做有限次退避重试（默认 3 次含首次，5s/20s 封顶，锁外退避），
  重试耗尽仍**中止并保留检查点**（下次重试），不再静默跳过造成不完整视图。
- **失效与清理**：写操作调用 `invalidateIndexSnapshot` 时同时删除完整快照与 `.scan`（防止旧检查点
  在写后重启被误续扫）；命中完整快照（含顶层目录不存在）也清理残留 `.scan`。
- **审计 WAL + 恢复包**：每次扫描/续扫用确定性审计作用域 `volscan.<owner>.<name>.<hash>`
  （`pkg/audit` Scope.Save 记录 `phase/done/total`；仅实际写过扫描进度时 MarkDone，完整快照命中不追加
  冗余 WAL；同进程重建/重扫经 `Scope.Reopen` 续写；中断则保留未完成作用域）；启动恢复协调器
  （`pkg/recovery` legacy `user-volume-scan`）枚举未完成作用域并在日志可见，实际续扫由用户卷后台
  恢复发现 `.scan` 自动接续。
- **启动恢复非阻塞**：`restoreUserVolumesAsync` 同步阶段只读 store 并标记 `scanning`（API/UI
  显示「扫描中…」且暂不可用/不可删），后台按有界并发（`restoreMaxParallel=4`）按依赖分轮恢复；
  扫描完成才 `AddExternalVolume`（数据面 fail-closed）并转 `active`；失败转 `disabled+原因`。运行时状态键为
  `(owner, 卷名)`（不同 owner 同名卷状态互不影响），删除/重建成功清除旧状态残留。**初始恢复失败的卷**
  在记录仍存在时**立即**进入后台退避自动重试（不等待其它慢卷初始扫描完成；30s 起倍增封顶 10m；重试前转 `scanning`、成功后 `active`；
  每轮与注册前后都复核 store 记录，已删除记录不复活）。每卷完成门经
  `syncmgr.ManagerOptions.RecoverGate(owner, volume)` 按卷唤醒已持久化同步任务（`kind=volume` 等
  对应卷；direct/mesh 任务不等待），避免一个慢扫描卷阻塞健康卷的任务恢复。退出/装配失败时先
  cancel 根 ctx，再等待后台恢复收敛（上限 30s）后执行 teardown。
  注：此异步路径适用于**持久化用户卷**（动态创建后重启恢复）；配置 `volumes[]` 声明的
  系统卷仍按装配期同步 fail-closed 装配（可能被其它配置卷/依赖链引用，保持启动一致性）。

#### 3.6.7 来源地址的读取优先级（2026-12-06 真机）

按 `meta.source_url` 自动修复时，来源地址按下列优先级读取（只读不猜，全空 ⇒ `ErrMetaSourceMissing`）：

1. `Meta.SourceURL`（顶层字段）；
2. **`Meta.Extra["source_url"]`** —— **实际数据最常见的落点**。真机 `EXAMPLE-035` 实测：
   顶层为空，来源在 `extra.source_url`（keepshare 分享页），另有 `extra.share_url`；
3. `Meta.Extra["share_url"]`（转存场景）。

若只读顶层，则该功能在真实数据上**恒报「未记录来源」**（能力形同未接通）。

#### 3.6.8 缺块事项的 retryable 随部署能力（2026-12-06）

`blob_chunk_missing` 由三处上报：周期元数据审计、**读路径**（后端 not-found）、**写后断言**。
此前只有审计那一条会按能力标记 `retryable`，读/写路径硬编码 `false` ⇒ 即便配了
`repair_auto_backup_dir`，这些（通常是最早发现的）事项也永远人工。

现统一由 `Options.AutoRepairChunks`（装配层按 `repair_auto_backup_dir` 判定）决定：
配了 ⇒ `retryable=true` 进入引擎自动链路；卷级真不可修（未启用 erasure 且未开来源解析）由执行器
返回 `issues.ErrNotApplicable` ⇒ 立即转人工、不消耗额度（见 #1868）。

#### 3.6.9 事项 detail 的长度约定（2026-12-06）

真机：`blob_chunk_missing` / `blob_read_failed` 的 detail 曾拼接**完整容器路径** + 后端原始错误
（`baidupcs: not found: <完整远端路径>`）⇒ 单条 600–900 字符，`sclient issues` 输出被淹没。

约定：detail 只留**可操作事实**（缺几块、哪个分块、怎么处置），容器与后端错误详情留在服务端
**WARN 日志**（按 rel 可检索），需要时用 `sclient volume trace "卷:/路径"` 下钻；统一上限
`issueDetailMaxRunes = 320`（按 rune 截断，避免中文被切半）。

#### 3.7.0 写后「全块可见」断言的可见性宽限期（2026-12-06）

新目录树在远端 5–10 分钟可能列举不全（`docs/external-dependencies.md` §7.9）。写后断言原先只跳过
「**本次写**新建的容器」；若容器由**更早的失败写/并发写**创建（本次 `created` 为空但仍在窗口内），
断言会把「还没可见」误报成 `blob_chunk_missing`（needs_human，不可自愈）。

真机证据：`testdata/t3.txt`（4 字节、1 个分块）被报「缺 2 个分块」，随后 `sclient meta` 显示文件与
checksum 均正常。

修法：进程内记录**本进程新建容器**的时间（`recentContainers`，受 `s.mu` 保护，上限 4096 条），
写后断言在**创建后 10 分钟内**跳过；窗口后仍由周期元数据审计复核（真丢失照样会被抓到）。

#### 3.7.1b 装配期扫描：系统性失败熔断（2026-12-06）

远端整体故障时，装配期扫描原本会让**每个容器**跑满 6 次重试（封顶 20s，累计 ≤85s）：
292 容器 ÷ 并发 4–8 ⇒ 启动可拖到 **20–40 分钟**，最后仍 fail-closed（拒绝挂载不完整视图）。

现加**熔断**：累计 4 个容器列举失败 ⇒ 立即 cancel 其余容器（排队者直接放弃、退避中的 sleep
被 ctx 打断）。**语义不变**（仍 fail-closed，错误里注明「系统性故障，已提前中止」），
但把「磨到最后一波」变成**分钟级失败**。

#### 3.7.2 索引重建（refresh）的可用性语义（2026-12-05）

`POST /api/volumes/refresh`（及 `sclient volume refresh`）在 secretdata 卷上触发**索引重建**：

| 阶段 | 读（ListDir/Stat/OpenRead） | 写（上传/删除/改名/建目录） |
|---|---|---|
| 重建中 | ✅ 继续命中**旧索引**（影子构建，不持 live 写锁） | ❌ 快速失败 `ErrRefreshInProgress`（可重试） |
| 换入（短锁） | 毫秒级阻塞 | 同上 |
| 完成 | ✅ 新索引 | ✅ 恢复 |
| 失败/取消 | ✅ 旧索引继续服务 | ✅ 恢复（屏障解除） |

设计要点：影子扫描必须**禁用索引快照**（否则「重建」会命中旧快照 = 悄悄不重建）；换入时同步
清空块级派生缓存（旧 key 在新索引下可能指向已删除对象）。状态端点带 `phase`（scanning/swapping）。

### 3.8 嵌套封装（`target: <卷名>/<新子目录>`，2026-10-06 用户确认语义）

封装卷（secretdata/secrets）支持以「已创建卷 + **新空子目录**」作为底层根，**不新建底层卷**：

- **target 语法（用户面，保留兼容）**：`<卷名>/<子目录>`（如 `main/videos`，子目录可多级
  `a/b`）；必须含子目录。装配层把该语法**翻译**为装配侧声明词汇（`extra.source: "<卷>:<子目录>"`，
  见 `pkg/server/enclosure/nested.go`；`extra.wrapper` 是冗余键**不再书写**——处理层恒等于卷
  类型本身，装配侧缺省回落 v.Type，显式写出且不一致则 fail-closed）——**卷描述 Type 保持
  wrapper 类型**（enclosure 只是内部装配机制，不是对外卷类型；见 §3.9），持久化形态与用户面
  语法零变化（Web UI/sclient/config 输入不破），物理落点亦不变（`<基卷根>/<子目录>/…`）。
- **互斥占用**：同基底卷上两条**互不相关**声明的封印足迹不得重叠（父/子/同目录）→ 装配期
  fail-closed（`enclosure.ErrFootprintOverlap`；精确相等另有 `ErrConflictClaim`）。链内叠加
  （`outer: inner:` 逐层封装）**允许**重叠——外层变换的是内层已变换的字节，封印象限由最外层
  承担。同卷不同分支（`main/photos` vs `main/movies`）、跨卷互不影响。**不再有「子目录必须
  不存在」前置条件**：区域本就是既有数据的落点，同一区间可被声明唯一占有（重建/重启天然可复用）。
- **写保护（只读）**：源区间对**一切直连操作**关闭——写恒拒（`storage.ErrSealed`，HTTP 409，
  无配置开关，含「移入/移出封印区」），读默认按「不存在」处理（404 + 父目录列举过滤），可用
  `source_read_mode: readable` 放开只读透视。强制点是**公共底座**而非逐面补丁：本地源卷在
  `storage.Root`（HTTP/API/S3/上传/块写/版本/回收站/分享/预览/搜索索引全部经它），外部/远端
  源卷在后端 FS 的装配处（`enclosure.SealFS`）。唯一例外是 **S3 预签名直传**（客户端直连
  对象存储，绕过一切 FS 装饰器）——只能签发期按封印规则拦截（`presignSealedGuard`）。
- **键空间（阶段 2 迁移①起）**：封装卷与其它外部卷**同口径**——所有读写/删除/列举/转存/
  镜像/du 统一经 `volume.ResolveUserLocation().FSPath()`，即卷内键恒为
  `<owner>/user/<rel>`（物理落盘 `<底层卷>/<子目录>/<owner>/user/<rel>`）。此前过渡实现给
  嵌套封装卷开过 owner-less 例外（`user/<rel>`），导致 **cloud 转存写入的文件落错位置、
  列举/下载/删除不可见**（遗留①，已修）。注意：旧例外布局下已落盘的数据在新键空间下不可见
  （该能力未发布，无迁移包袱）。
- **历史路径零回归**：`target: local + extra.root`（config/CLI）为本地根整卷，不进互斥占用校验。
- **唯一可写声明形态 = wrapper 类型 + `extra.source`**：`type` 就是处理层名（`secretdata`/
  `secrets`），wrapper 缺省即卷类型本身。`type: enclosure` **不是可写卷类型**——配置校验
  （`Config.Validate`）与建卷 API（`POST /api/volumes/user`）均 fail-closed 拒绝并提示改用
  wrapper 类型 + source/target；`enclosure.TypeEnclosure` 的唯一用途是这些**拒绝判据的单一
  事实源**（配置校验 / 建卷 API / 存量卷恢复三处引用，无日志/诊断/构造用途）。
  wrapper 类型而**无** `extra.source` 的卷不是封装声明（如 `target: local` 的本地整卷形态），
  走按类型分派的常规构造。
- **覆盖（test）**：多层嵌套链由 `cmd/sproxy/secret_register_test.go` 钉住——
  `TestSetupSecretBackends_ConfigSecretdata_Assembled/multi_layer_nesting_chain`（**本地底座**：
  `secrets` over `secretdata` 的四层链）与同父用例的 `multi_layer_chain_over_external_source`
  （**外部底座**：`secrets` over `secretdata` over 外部卷——以测试注册的外部后端替身替代需要真实
  账号/网络的 baidupcs/s3；两者装配接线口径相同：外部源封印套在该后端 `FS()` 上、封装卷经
  `UnsealedSource` 取特权视图）。断言覆盖各层装配、写读往返、密文真落到**外部后端的物理目录**
  与「直连外部后端写封装区恒 `storage.ErrSealed`」。

### 3.9 阶段 2 迁移状态

嵌套封装（§3.8）**已完成迁移**到通用封装底座（**声明词汇**：`extra.source: "<源卷>:<子路径>"`
（`extra.wrapper` 仅为兼容读取的冗余键），见 `docs/config.md`、设计文档 `docs/archive/2026-10-11-enclosure-volume.md`）：
源目录封印（`storage.SealRule` 唯一事实源，写恒拒/读 hidden|readable）、`sync.PrefixFS` 区域
视图、`enclosure.AttachAll` 推迟装配、`quota.NewPoolWithParent` 容量继承。用户面 `target:` 语法
在**装配层翻译**为底座声明（config 装配 / 建卷 API / 重启恢复三入口共用
`pkg/server.TranslateNestedVolume`），持久化形态与物理落点均不变（无数据迁移）。

过渡层（`pkg/sync.SubFS`、`pkg/server/volume_links.go`、`pkg/volume/nested_target.go`、
`registry.Set.DelegatePool/IsDelegated`、逐面 `checkWrapperOccupiedWrite`/`occupiedGuardFS`/
`syncexec.WriteGuard`、`resolveNestedTargetFS`/`adoptNestedDir` 重启收养）**已全部删除**。
迁移清单与文件级映射见 `docs/archive/stage2-migration.md`；当前状态：

| 批次 | 内容 | 状态 |
|---|---|---|
| ① | 外部卷键空间统一 owner 维度（去掉嵌套封装 owner-less 例外；转存与读写列举同键，遗留①） | 已完成 |
| ③（部分） | 删除 `pkg/server/config_writer.go`：运行时用户卷持久化归一 `user_volume_store` 台账 | 已完成 |
| ② | 嵌套封装 `target:` → 封装装配（翻译层 + 运行期装配/拆除闭环；过渡文件与逐面 guard 全删） | 已完成 |
| ⑤ | enclosure **内部化**（方案甲）：嵌套封装卷的对外 `Type` 保持 wrapper 类型（secretdata/secrets/…），装配由**声明判据**（`enclosure.IsDeclared`）接管而非按类型分派——修正「type=enclosure」造成的 `SchemeOf` 无协议（cloud 转存/归档被拒）、`CategoryOf≠wrapper`（建卷表单/防环失据）、API/CLI 回显泄漏内部机制 | 已完成 |
| ④ | 遗留②「owner Scope 幻影释放」（cloud 转存只写目标卷 FS、不经路由 commit，删除时仍对 owner 全局 Scope 做未曾提交的释放） | 已完成（写入侧结算：转存写成功后按 `TargetQuotaScopeFor`/`TargetPhysChargeFor` 与删除侧**同账本同口径**差分入账） |
| ⑥ | enclosure **纯内部化**：`IsDeclared` 判据收敛为「wrapper 类型 + `extra.source`」（去 `type: enclosure` 分支与条件式 wrapper 回落）；`type: enclosure` 在 config 校验与建卷 API 处 fail-closed 拒绝；`ErrMissingSource`/`ErrMissingWrapper` 随判据收紧成为不可达死哨兵 → 移除 | 已完成 |
| ⑧ | **config 声明顺序限制解除**（2026-10-15）：装配序拆为四步（Store 卷集 → 先行补装 → `enclosure.AttachAll` → 后置补装），使 config 可同时声明「嵌套 secrets 卷」与「`secret_url` 指向它的 secretdata 卷」（旧序下密钥解析遇「源卷后端未装配」必然 boot fail）。判据取**静态声明**（`secretdataRefsEnclosureVolume`），不靠「试装失败」的错误文案重试 | 已完成 |
| ⑦ | **per-owner 默认 secrets 卷**（用户裁定 2026-10-15）：`default-secrets` 成为**每个 owner 各自的**默认桶（`<storage_root>/<owner>/meta/secrets/`——owner 租户根的 **meta 桶**内，免声明、首次使用自动派生、`/api/secrets` 恒作用于请求者桶 ⇒ per-owner 隔离）；删除「全局默认 secrets 卷 + 多全局卷确定性选取（`extra.default` 标记 / 基础卷优先 / 卷名升序）」整套模型与 `extra.wrapper` 冗余键书写；`secret_url` 双寻址：`secrets://default-secrets/<名>` → per-owner 桶（需请求 owner 上下文），其它卷名 → 显式声明的 secrets 卷（含多层嵌套链，如 secrets over secretdata over baidupcs） | 已完成 |

### 3.10 索引快照与元数据缓存分层（2026-11-12）

- **问题**：启动期加密卷内存峰值可达 GB 级（WSL OOM）。根因是内存索引把**单个文件的冷结构
  `Meta`**（含 `Chunks[].Blocklets`，实测单文件常驻 **78 MB**）焊进热记录，而热路径（`ListDir`/
  `Stat`）根本不用它——`ensureEntryMeta`/`readFileMetaFast` 的**按需加载**设计被快照绕过。
- **四层**：L0 热索引（本地快照，必常驻，~150 B/文件：`rel→{size,mtime,origSHA256,…}`，覆盖
  list/stat/search）；L1a 元数据磁盘缓存（`metacache`，持久 + 配额 + LRU，跨重启）；L1b 元数据内存
  LRU（**字节计量 + 硬上限**，仅缓存最近真正被读取的 meta）；L2 远端 meta blob（权威）。
- **关键改动**：快照**不再序列化 `Meta`**（加载后 `e.meta = nil`，交既有 `ensureEntryMeta`）；
  `origSHA256` 提升为 **L0 扁平字段** ⇒ `Stat`/checksum 巡检**零 meta 加载**。
- **命中率组合策略**：**按字段级别路由**（能在 L0 满足的绝不碰 meta）；批量操作两阶段（全量查
  L1b→L1a → 只对 miss 集走 L2）；回填 + single-flight 去重 + 限速；预热（只写 L1a 磁盘）。
- **配置**（见 §3.2 表）：`meta_cache_bytes`（L1b，默认 256 MiB）/`meta_cache_quota_bytes`
  （L1a，默认 2 GiB）/`disable_meta_prewarm`（默认 false = 开启预热）。
- **实测修正**：L1b 只保证「热集 ≤ 预算」时的复用（单条大 meta ~78 MB ⇒ 256 MiB 只容纳 ~3 条，
  全量操作第二轮命中率极低）⇒ 批量「大概率命中」**只能靠字段级别路由**；L1a 只省带宽不省 CPU
  （命中后仍要解密+解析）。**加载并发硬性封顶**（实测吞吐在并发 4 后饱和、内存 ≈ 并发 × 单条
  常驻 ⇒ 上限 `min(4, 内存预算/单条)`）。
- **不选**：WAL + 定期压缩（解决写放大，而瓶颈是读内存，且与 `pkg/recovery`/`pkg/audit` 职责
  重叠）；按目录聚合清单缓存（热字段提升到 L0 后已无必要）。
- 设计全文：`docs/archive/2026-11-12-secretdata-index-lazy-meta-and-cache-layers.md`。

### 3.11 内容缓存迁移：span/stage 磁盘层 → 缓存池（2026-11-27）

secretdata 原有的两套**内容**磁盘缓存已删除，读加速改由通用「远程卷本地缓存池」承担
（[config.md](./config.md)「远程卷本地缓存池」/ [architecture.md](./architecture.md)「远程卷本地缓存」）：

| 旧实现 | 现状 |
|---|---|
| `span_disk_cache.go`（span 密文磁盘缓存，默认 512 MiB） | **删除**；由缓存池的 4 MiB 对齐窗口部分条目承担。旧配置 `span_cache_dir` / `span_cache_bytes` 启动期**仅内存**映射为专用池 `legacy-<密文目标卷>` + 目标卷 `extra.cache`（不写回配置、不删除旧目录、不迁移旧格式条目） |
| `stage_downloader.go` 的磁盘落盘 + 清扫 | **删除磁盘部分**；内存 `windowBlobCache`（256 MiB 窗口密文）与前瞻 `lookAheadTracker` 保留 |
| `blocklet_cache.go`（64 MiB 明文内存） | **保留**（进程内 L1；仅请求覆盖块 ≥ 半且块 ≤ 预算时整块预取并缓存，小范围 Range 只走段读不预取整块） |

> **前瞻速率口径（2026-12-20 修正）**：`lookAheadTracker` 仅在消费**新窗口**时更新速率（同窗内多个 256KiB blocklet Range 不重复计样本），首个样本只建基线；快速消费时每窗平滑 `+1`（上限 `MaxLookAhead`），慢消费回落 `-1`（下限 `MinLookAhead`）。旧实现按每个 Range 请求计时，首个请求即把前瞻拉满 16 窗并整文件并发抢带宽，造成 40MiB 冷流每个 4MiB 窗口边界等待。
| 元数据 L0/L1a/L1b/预热/并发闸 | **保留**（§3.10；元数据层与内容缓存是两回事，不并入） |

**窗口对齐与 4 MiB 边界**：缓存池的部分条目按缓存自己的 **4 MiB 对齐窗口**落盘（避免精确区间键
导致的远端放大；`alignSpanToWindow` 已随旧 span 磁盘层删除，语义由池的窗口对齐承担——池是
窗口的唯一提供方）；blocklet 边界可与 4 MiB 不等。跨 4 MiB 边界的读只会多**一次** Range 往返
（对齐窗口尾已裁到文件末尾，**字节不放大**；实测 4 MiB 恰好 1 次、4 MiB+168B 为 2 次且字节等于
请求量），该放大已接受并有测试锁定。

**salt 不再持久化**：旧 span 磁盘缓存会把每块 32B salt 落盘，重启后首读零远端；现在 salt 只进
内存 L1 ⇒ **每进程每块首次读多一次 ~28–32B Range**。属实现收敛的既有副作用（旧实现也仅在配置了
`span_cache_dir` 时才避免），本版接受。

**装配决策（避免双份落盘）**：密文目标卷已声明 `extra.cache` ⇒ 由目标卷的 `CachedFS` 承担加速，
secretdata **不再**单独缓存；否则回落旧键派生池 / 同名 `default` 池（存在才生效），无池 = 不缓存
（零回归）。缓存内容**只存密文**：读侧 GCM + 写侧窗口 checksum 双保险，篡改 ⇒ 校验失败 ⇒ 失效该
对象回源。

## 4. 寻址

```
secrets://<卷>/<name>           # secrets 卷内 secret 名（默认卷可省略：secrets://default/<name>）
secretdata://<卷>/<path>        # secretdata 卷内文件路径
```

- **默认 secrets 是 per-owner 的**（用户裁定 2026-10-15）：不再有全局单卷——每个 owner 各有
  一个同名默认卷，落**该 owner 租户根的 meta 桶内** `<storage_root>/<owner>/meta/secrets/`（免声明、
  首次使用时自动派生，MkdirAll 0700 + 密钥文件 0600）。放在 meta 桶内（与 `<owner>/meta/credentials.json`
  同族）使密钥字节按**服务端内部账本**口径归类：`stats`/`du` 与容量扫描只按功能桶分类，裸的未知段会
  被兜底算作该 owner 的**用户文件**（污染配额水位与文件计数），meta 桶则天然排除。`/api/secrets` 的创建/列表/导出/删除恒作用于
  **请求者 owner** 的桶 ⇒ 不同 owner 的同名 secret 互不可见（per-owner 隔离）。
  - 因此**没有「多个全局 secrets 卷选哪个」的模型**（`extra.default` 标记与「基础卷优先/卷名升序」
    的启发式选取已随本次重构移除）。
  - **显式自定义 secrets 卷并存**：`volumes[]` 里声明的 `type: secrets` 卷（本地 root，或经
    `extra.source`/`extra.target` 封装在任意已装配卷/子目录之上——含多层嵌套链，如
    `secrets` over `secretdata` over `baidupcs`）仍然支持，供跨 owner 共享密钥库/Federation 等场景；
    它们只是**不被默认寻址**（`/api/secrets` 恒用 per-owner 桶）。
  - **边界（owner 限定的封装声明可封印密钥桶 ⇒ fail-closed，不静默损坏）**：per-owner 桶位于
    owner 租户根的 **meta 桶内**，而 owner 限定封装声明的封印足迹覆盖该 owner 的**全部保留功能桶**
    （`storage.ReservedBucketNames()`：user/cloud/archive/chunk/version/**meta**/trash/backup）。
    故若显式把封装区声明到 `<owner>/meta/…`（覆盖到 `meta/secrets`），该 owner 的密钥桶会同被封印
    ⇒ `/api/secrets` 读写与该 owner 的 `secret_url`（per-owner 默认桶）密钥解析**全部 fail-closed**
    （拒绝而非腐坏；`errors.Is(err, storage.ErrSealed)`）。属稀有显式配置——需要封装的目录请避开 `meta/`。
- **`secret_url` 的两条寻址路径**（`pkg/volume/secretdata` 消费）：
  - `secrets://default-secrets/<name>`（亦接受 `secrets://default/<name>`）：per-owner 默认桶——
    需要**请求 owner 上下文**（带身份的建卷请求注入），装配期（boot / config 声明）无 owner ⇒
    fail-closed 并提示改用显式命名的 secrets 卷；
  - `secrets://<卷名>/<name>`：该**显式声明**的 secrets 卷（须先装配；`default-secrets` 之外的名字
    不与 per-owner 桶冲突）。
- 寻址由装配层 `registry.ResolveURL` 处理；`secretdata://` 全集 `sproxy 寻址`（`volumes[]` 装配时经
  registry 注入）。

## 5. 目录与移动语义

secretdata 卷的底层**没有 `data`/`meta` 顶层目录**，而是一个随机命名容器目录；容器**物理嵌套**
（子容器落在父容器目录内，2026-10-14 用户口径）⇒ **底层目录树与逻辑目录树同形**：

```
<secretdata根>/<randDir 5-30>/          # 逻辑根目录的容器（顶层唯一）
    目录 meta（q 标记，存 {name, parent_dir_id} 父引用）
    文件 meta（z 标记，存文件根信息）
    加密分块（无标记）
    <randDir 5-30>/                     # 逻辑子目录的容器（落在**父容器内**）
        目录 meta / 文件 meta / 加密分块
        …                               # 逐级嵌套，深度 = 逻辑目录深度
```

- **为什么嵌套**：扁平布局（所有容器都是卷根下的兄弟目录）在**存储上看不出父子关系**——备份/迁移/
  人工排查无法对应逻辑树。嵌套后底层目录树即逻辑树（名字仍全匿名）。
- **只支持嵌套布局（不提供兼容）**：加载侧**递归**收集容器（`dirContainers`）后校验
  **容器物理位置 == 逻辑父目录的容器位置**（`validateNestedContainers`）；旧**扁平**布局（所有容器都是
  卷根下的兄弟目录）⇒ **fail-closed 拒绝挂载**（报错提示重建该卷）。逻辑路径仍沿 `parent_dir_id`
  父引用重算（与物理位置解耦，但物理位置必须与之一致）。

- **父引用解耦**：目录 meta 不关心父目录物理在哪，逻辑路径沿 parent 链重算（根 → … → name）。
  目录间完全解耦（task10），父引用断裂 fail-closed 跳过该容器。
- **目录移动/改名 = 仅重写被移动目录的 `name`/`parent_dir_id` 引用（一个文件集）**，子树内任何
  目录/文件 meta 与分块零改动 → 校验上完全解耦。
- **文件移动（跨目录、basename 不变）**：文件 blob 自包含 → 物理复制分块 + 文件 meta 到目标容器
  （零改内容、哈希不变）→ 删源副本 → 索引迁移，重启后按新容器路径解析。文件改名（basename 变）仍
  走 delete+write。
- **空目录语义**：删目录内最后文件时连目录 meta + 注册一并删，并递归回收成空祖先目录；根容器恒
  保留（重启不复现已删的空目录）。

## 6. 删除与 GC（即时物理删 + GC 可选孤儿兜底）

- **删除默认即付物**：Delete 一次删完数据文件（分块 + parity + 去重池 blob）后**最后删 meta**，
  **不再写墓碑**——删即释放，正确性不依赖后台 GC。数据删除失败 ⇒ **保留 meta** 并上报可重试事项
  （避免「meta 先清、数据文件残留」的孤儿方向）；全部数据成功后才删 meta（meta 删失败只残留
  无引用的 meta blob，由事项/GC 上收）。重启不复现、无残留。
- **GC 收敛为可选维护工具**：默认 `gc_interval` 缺省 0 不启动后台 GC；显式维护用 `fs.GC()`（仅远程
  卷/多进程共享场景由 config `gc_interval > 0` 启用），作孤儿兜底（磁盘既有墓碑 meta / 孤儿分块
  清理）。**GC 顺序**：先扫并删孤儿/墓碑数据分块，全部成功后才删确认墓碑 meta；分块删除失败保留
  meta（下轮重试），避免数据残留。墓碑仅在「多进程共享卷 + 后台 GC 启用」场景保留（跨进程并发读
  保护）；已知 epoch 窗口作可选工具可接受，不再作为默认正确性依赖。
- 覆盖写（`secretdata`）原子化：新随机名先传成功后 switch 索引再删旧；中途失败删新留旧，旧数据完好。

## 7. 安全性

### 7.1 段边界保密（仅密文可见）

底层卷上每段 = `[R 固定长度随机首部（默认 128B）][8B 密文长][salt][nonce][密文+GCM tag]`，首部是每文件
随机字节，无格式指纹（magic/file 检测全随机；首部无 `meta` 特征）；R 段不参与校验。分块内置 blocklet
段边界**不明文**（type/off/len 只作 GCM AAD），段间 0-64B 随机 padding 间隙混淆边界，观察者只见随机
字节流、不可区分段。

### 7.2 匿名性三维

底层不可观察：
1. **文件名长度**：分块/file meta/目录 meta 三类文件名**同一分布 35-43 字符**（三段 9 字符 base62：加密 blob SHA-256 两窗口 + HMAC 组签，+ 随机段），
   标记字符（`-`/`_`/`@`）替换随机段内一个字符、不改变总长——无法凭长度区分类型。
2. **文件大小**：meta 明文加密后仅几百字节，padding 到分块大小范围（密文内 padding + 4B json 前缀，
   长度头与文件大小线性一致）→ meta 与分块大小同分布（≥1MiB，无 KB 级孤点）。
3. **文件首部**：固定长度随机首部 R——无格式指纹、magic 检测全随机，无法凭首部结构识别「这是加密卷
   文件」、更无法区分 meta 与分块。

另：目录名随机 5-30 `[A-Za-z0-9]`，生成时重掷规避 `meta`/`data`/`secret` 等结构词；分块文件名中的加密
blob SHA-256 窗口属「密文自校验层」——**密文 blob 已防内容，保留为命名关联**，不扩大内容风险；HMAC 组签
（中段）无密钥无法反推明文或做内容存在性探测。

### 7.3 meta 加密

文件 meta 只存文件根信息（basename + stat + chunks），文件 meta 明文 JSON 加密后落盘线上
`[4B jsonLen][metaJSON][rand]` → 整体 GCM 加密（meta 名三段哈希锚定 MetaBlob）；原始文件名 / size /
sha256 / 逻辑路径 / 目录层级**全部密文** → 底层卷零文件名/路径/元数据泄漏。GCM 认证 → 任何篡改（删
sha256、改 chunks、改 name/path）解密失败 fail-closed。

### 7.4 KDF 档位论证

见 §3.3：secret 是 256-bit 高熵随机，暴力破解不可枚举；KDF（scrypt 档）只做域分离与抗离线字典，不影
响高熵密钥的暴力破解成本。淘宝低档期（low）只影响派生速度，不弱化高熵密钥的安全性——跨档 fail-closed
保证不同档派生 key 不同，不会用错误 key 解出内容。

**口令派生（双口令，仅 CLI）**：`secret = scrypt(SHA256(口令A), salt=SHA256(口令B), **high 档**, 32B)`
→ hex 64（与随机模式产物同构）。salt 就是 `SHA256(口令B)`（**无公开盐** ⇒ 重建 = 重输两口令 + 固定档位，
密钥无存储）。**公开面固定 high 档**（不暴露 tier，防误降）。**安全边界**：有效安全 = 输入口令熵
（两口令各 40-70 bit ⇒ 约 110-160 bit），**不是 2^256**（SHA-256 不增熵）；任一口令空/全空白
fail-closed；两口令不得合置一处。实现见 `pkg/volume/secrets/passphrase.go`。

## 8. 未来方向与预留

> 完整预留全景见设计文档 §13；以下为使用者的演进路径（每项给状态）。

### 8.1 已实现但实验性 / 预留

| 能力 | 状态 | 演进路径 |
|------|------|----------|
| **Erasure（XOR parity）** | 已实现、**实验性**（`extra.erasure`），未生产验证，默认关 | 生产采用前需专项验证单块丢失/损坏恢复的可靠性；后续扩展 Reed-Solomon 跨块纠错（§8.3） |
| **乐观锁（base_version）** | 已实现写入 Meta.BaseVersion，多进程 `WriteFileIfVersion`/`CurrentVersion` 预留 API | 多进程覆盖写场景启用 CAS 校验；单进程写路径版本天然单调 |
| **GC（孤儿兜底）** | 已实现、**可选、默认关**（`gc_interval` 缺省 0） | 远程卷/多进程共享场景显式启用；仅作孤儿兜底，不参与默认正确性 |
| **Dedup（内容去重）** | **降级为预留**：不接线（装配层不解析 `extra.dedup`）、不实现整文件池 | 未来由独立内容寻址子系统承接（Meta.RefCount/BlobTypeRef 槽位已预留） |
| **墓碑 + GC** | 可选、默认关（Delete 默认即时物理删、弃墓碑） | 仅「多进程共享卷 + GC 启用」场景保留作跨进程并发读保护 |

### 8.2 未实现

- **压缩**（`Meta.Compressed` / `Compression`，独立注册表，改压缩算法不升级加密版本）
- **Reed-Solomon 纠删码**（GF(2^8) 手写 ~千行负担大；k-of-k+1 单块起步，奇偶系统多块纠错平滑演进）
- ~~CLI 接线加密卷文件面~~ **已接线（2026-10-13 收口）**：`pkg/files` 经
  `WriteTarget` 外部卷分支（#765 统一写内核）与外部卷对象接缝（Stat 明文 checksum / 列举 /
  改名 / 硬删）覆盖加密卷的文件面；e2e `TestE2E_CLI_Secretdata_CliFileOps` 钉住
  upload/list/meta/download/mv/delete 全链。**仍限**：`list` 未指定 `--volume` 时只列本地卷
  （外部/加密卷需显式 `--volume`，见下节已知限制）；文件**改名**已收口为「只重写 meta」（O(meta)，
  内容零改动，2026-10-13；旧文案「非原地改名」已过时）
- **内容寻址去重**（由独立内容寻址子系统承接；Dedup 预留的权威落点）

### 8.3 KDF 档位扩展

`algorithm` 新增档位即注册新 `AlgoVersion` + 派生域（`RegisterAlgorithm`），新增档 fail-closed、不破坏既有
档位 blob；解/解密按注册表升序试派生定位，secretdata 零改动。所有预留字段/类型位于密文内 + AAD 内，
`omitempty` 空余——**旧版本永远能安全读取新版本留下的空白**。

### 8.4 units 单位抽象

字节大小配置已统一 `pkg/units/sizex.ByteSize`（人类可读 `"1GiB"`/`"5GB"`/纯数字；YAML 与 viper 双解码），
替代裸 int64 字节字段。internal/size 逻辑保留不动，后续单独统一迁到本包。

## 9. 已知限制

- **加密卷文件面已接线，但有四条边界要知道**：
  ① 未指定卷的 `list` 只列**本地卷**（搜索索引不含外部卷）——浏览加密卷请显式指定卷
  （`sclient list vault:/`，或 `sclient cd vault:/` 后直接 `list`；见 `docs/cli.md`「卷感知工作目录」）；
  ② 文件**改名**（basename 变化）= **只重写 meta blob**（文件名只存在于加密 meta 内；分块名 = 密文
  内容哈希 ⇒ 内容零改动、不重加密；先写新 meta 成功再删旧 meta ⇒ 崩溃只留双份，不丢数据）；
  ③ **跨卷移动/复制**（`mv … --to-volume` / `cp` / `volume copy|move`）**已覆盖外部/加密卷**
  （2026-10-13）：复制段走统一写内核（配额双账本 / sidecar / 封印与上传同口径），移动 = 复制成功
  **之后**删源（外部卷经接缝硬删）；移动非原子（删源失败会报错并说明「已复制到目标，源删除失败」）。
  同一 rel 在**其它**卷已存在 → 409（AD-4；移动豁免源卷本身）；
  ④ 加密卷上**删除目录（`rmdir`）已接线**：经接缝**递归删除**（先子后父；卷侧新增显式「删空目录」
  能力——目录不参与文件索引，`Delete` 对目录键是 no-op），删除只落在该卷键空间，**绝不**牵连本地
  同名目录；服务端恒要求 `force=true` 确认。
  （mkdir / 列目录 / 上传 / 下载 / 删文件 / 改名 / 删目录 / 明文 checksum 均已可用。）
- **同卷复制（已接线：`cp` / `/api/volumes/copy`）**：`CopyFile` = 同容器**零 blob 写共享**（引用计数为
  「存在即引用」，删源或删副本都安全、重启天然恢复）／跨容器**字节拷贝**（内容零改动，不重新加密）；
  跨卷复制因目标卷独立密钥仍需重新加密。
  - **源=目标 ⇒ 幂等成功**（不写任何 blob/meta；此前该分支返回零值 `src` 而调用方未识别哨兵，
    直接 nil 解引用 panic）。
  - **复制期间登记在途写**（`beginInflightWrite`）：复制是「锁外上传分块/meta → 锁内提交」，
    与 `writeFile` 同形；如果不登记，并发删除同目录最后一个文件触发的空目录回收会把这个
    刚建、索引里还没有条目的容器连同正在上传的内容一起回收 ⇒ 提交出「条目在、blob 不在」
    的幽灵条目。判据：`writesInFlight > 0` 时删除/GC 一律不回收容器。
  文档首个 secret 密钥需手工放置（无 CLI 交互创建）。
- **卷声明顺序无关（2026-10-13 实测修正；2026-10-15 扩展到嵌套 secrets 卷）**：补装在**全卷集装配
  完成之后**进行（secretdata 走 `MarkDeferred`，嵌套封装卷走 `enclosure.IsDeclared` 判据），四步序见 §2；
  故 `type: secretdata` 卷既可与被引用的 secrets 卷任意排序，也可让 `secret_url` 指向**嵌套** secrets
  卷。锚点：e2e `TestE2E_CLI_Secretdata_DeclaredBeforeSecrets`（平铺顺序无关）+ 单测
  `TestSetupSecretBackends_ConfigSecretdata_Assembled/config_secretdata_refs_nested_secrets`
  （config 声明「嵌套 secrets 卷 + 引用它的 secretdata 卷」，旧序必红）。
  **两种 target 形态**（2026-10-19 校正）：① **嵌套子目录** `target: "<源卷>/<子路径>"`——已支持，由装配层
  翻译为封装声明（`extra.source` + `enclosure.BuildBackend`，如「外部/远端卷的某个子目录作加密层底层」）；
  ② **独立整卷** `target: "<外部卷名>"`（无 `/`）——**未支持**，解析不到嵌套语法 ⇒ `resolveTargetFS` fail-closed（不静默降级为本地）。
  secrets 卷的嵌套封装 target 已支持（多层链如 secrets over secretdata 亦然）。
- **随机访问粒度（2026-12-19 修订：范围感知预取）**：底层实现 `RangeReader` 时（LocalFS/S3 等）
  `OpenRangeRead` 按 blocklet 段局部读取（GCM 最小认证单位 = blocklet）：
  - **小范围请求（与块相交 < 半块）**：只拉含目标 blocklet 的密文段 + salt，**不整块预取/不写整块
    明文缓存**（此前因 `Chunk.OrigSize ≤ BlockletCacheBytes(64MiB)` 无条件整块预取，导致 4KiB/64KiB
    冷 Range 拉 5–15MB 并污染缓存池）；
  - **大范围请求（覆盖块 ≥ 半块且块 ≤ BlockletCacheBytes）**：保留整块预取 + 进程内明文 LRU（后续窗口
    直接切缓存）；
  - **底层缓存窗口不再二次放大**：小范围段读（`<512KiB`）经 `cache.WithExactRangeRead` 上下文请求底层
    CachedFS 在 miss 时精确直读请求区间（**不新建 4MiB 对齐窗口 Part**；既有整文件/Part 仍命中）——
    否则 blocklet 256KiB 段读会被窗口缓存再放大为 4MiB×N Part（实测 64KiB Range 仍填 10.8MB/6.6MB）；
  - **服务端 Range 窗口**：`/download` 的 `RangeSeeker` 自适应（首窗 256KiB→顺序读翻倍至 4MiB，
    小 Range/seek 不直接拉 4MiB）；`/download/chunk` 由 `WithChunkReadLength` 按 `min(length,4MiB)`
    选窗；`SkipChunkAhead` 同时跳过 Range 尾部半块回读补验（底层 secretdata 逐 blocklet GCM/窗口
    checksum 已覆盖），避免 `VerifyReadSeeker` 为补验把 64KiB Range 扩成整块回读；
  - **请求级 RangeIntent（2026-12-19 扩展）**：`/download` 单区间 Range 解析为 `sync.RangeIntent`
    （显式闭区间/后缀/开放区间；多区间/If-Range/transform 不注入）；`/download/chunk` 以 effective
    offset/length 构造同一 RangeIntent（并继续用 `WithChunkReadLength` 定窗），小分块顺序请求同样受益。
    `RangeSeeker` 把窗口裁剪到请求终点（1MiB 请求窗口 = 256K+512K+256K，不越界多读）；外部源对
    `/download` **孤立 ≤4MiB 单区间**归一化 `ExactRead`：secretdata 禁止整块预取/整块内存缓存，
    CachedFS miss 直读请求区间不建 Part；`/download/chunk` 的精确阈值取 **<4MiB**（默认 4MiB
    整块 chunk 仍正常缓存，保持 `--chunked` 整文件 100% 缓存，仅小分块孤立请求不放大）。
    顺序相邻请求（`offset==流 end`、间隔 ≤30s，且连续累计 ≥512KiB、至少 2 段）提升 `PromoteCache`：
    解除精确读，允许 CFS Part 回填（视频 256KiB 步进顺序播放能复用 4MiB 窗口）；每文件保留最多
    4 条并发顺序流（交错读者互不覆盖），非相邻跳转/过期/TTL 重置；追踪器仅进程内、有界 512 文件键、
    不持久化、不影响正确性。外部读取源实现 `ChecksumSource` 时 `/download` 同时透出
    `X-File-Checksum` + 强 ETag（If-Range 条件请求/断点续传可用），Open 已读取同次 FileMeta ⇒ 无额外远端读。
    决策指标经 `/metrics` 暴露（`sproxy_range_intent_total{endpoint,mode}` /
    `sproxy_range_intent_requested_bytes_total` / `sproxy_range_intent_skipped_total{endpoint,reason}`，见 `docs/api.md`）。
  - 仅**未实现 `RangeReader` 的底层**才回退「整块下载 + 段内定位」。块内 blocklet 索引内建；`OpenRead`
    的可 seek 句柄经 `sync.RangeSeeker`（4MiB 窗口、跨窗续读）复用**同一**原语，无第二套实现。
- **流式写覆盖边界**：可 seek 源（multipart 上传 / `*os.File` / 转存本地产物 / sync / 备份恢复 /
  video-keyframe 块模式 / trusted 装饰器）均走流式；**纯流**（无 seek）与**加密同步 `io.Pipe`**
  回退整读；**带宽限速启用时**（`rateLimitReader` 包装剥 seek）也回退整读（功能不变，仅内存不省）。

### 9.1 生产加固审核（2026-10-18）已修 + 已登记残余

**本批已修（4 路独立子 agent 对抗审核 + 主管逐条复核，均为确定性用例先红后绿）**：
| 缺陷 | 性质 | 修法 |
|---|---|---|
| 覆盖写清理旧版本时 `chunkSetStillReferenced` **在锁外**遍历 `s.index` | **P1**：Go `fatal error: concurrent map iteration and map write`（不可 recover ⇒ 打崩服务） | 判定与删除回到锁内（与 `Delete` 路径一致）；确定性用例 `TestConcurrentOverwrite_NoIndexDataRace`（预置大索引拉长窗口 ⇒ 修复前必红） |
| 同卷**跨容器**移动逐 blob `Rename`（真 mv）且 meta 最后搬 | **P1**：崩在中途 ⇒ 源 meta 引用已被搬走的分块、目标分块无引用被 GC 清扫 ⇒ **单文件永久不可恢复** | 改为「**复制分块 → 搬/换 meta → 最后删源**」（与 §5 设计一致）；用例 `TestRename_CrossContainer_CrashAtAnyStep_NoDataLoss`（枚举每个崩溃点，修复前 k=1..8 全部「源与目标都不可读」） |
| **目录**跨父移动「先搬容器、后写 meta」 | **P1**：崩在两步之间 ⇒ 物理位置 ≠ meta 声明 ⇒ 加载侧严格校验 fail-closed ⇒ **整卷拒挂载 = 启动失败** | ① 顺序改为**先写 meta、后搬容器**（中间态信息不丢）；② 加载侧新增 `repairInterruptedDirMoves` **按 meta 声明位置确定性修复**（新序=完成、旧序遗留态=回滚），旧扁平布局仍 fail-closed（判据：物理父**不是已识别容器**）；用例 `TestRenameDir_InterruptedMove_CrashAtAnyStep_MountsAndKeepsData` |
| `Stat`/`ListDir` **不填 `Entry.MTime`** | **P2**：上层 `ModTime` 恒 0（`list --json`/`meta` 的 `mod_time` 为 0，并削弱同步比对） | 暴露 `metaEntry.mtime`（UnixNano）；用例 `TestStat_ListDir_ExposeLogicalMTime`（含重启后重载） |
| 内存写路径 `writeCtx` **漏填 size** | **P2**：`Usage()` 记账恒 +0（覆盖写还会误减） | 显式填 `size`（`commitEntry`/覆盖写清理按 `wc.size` 记账）。**注**：两条写路径对**调用方声明 size** 的口径仍**有意不同**（流式按 size 读、内存读全），已自陈并列为已登记残余（见本节末项） |
| 流式路径的 Erasure 分支传 `data=nil` | **P2**（当前不可达的**陷阱**） | 改为显式 fail-closed + 准确错误信息（放宽分流条件时不会静默写坏 parity） |
| 文档/注释漂移 6 处（README「mtime/模式」与「副本卷名」、§3.5「按 mtime 排序」、§8.2 旧「非原地改名」、`files_phys.go` 头注释自相矛盾、`writeFileStream` 的 keyframe 注释等） | **P2**：注释强于实现会误导维护者 | 逐条按实现勘误。**更正（2026-10-19）**：此前“keyframe 走上层 ReadAll 回退”的结论已被**证伪**——`shardseal` 的 keyframe parseOnce 经 io.ReaderAt 扫描、与流式逐块加密兼容，**上层无 ReadAll 回退分支**（`shardseal_stream_test.go:TestEncryptShardsReader_VideoKeyframeParity` 锁定），该条注释已一并修正 |

**已登记残余（如实记录，未修）**：
- ~~读放大~~ **已根治（2026-10-18，Step 1 + Step 2）**：读路径不再复制密文、也不再落明文——
  `openRead` 返回**按需解密、可 seek** 的句柄（`pkg/volume/secretdata/read_seeker.go`）：只解密
  「当前读位置所在的 blocklet」并缓存（内存上界 = 单 blocklet；legacy meta 无 blocklet 索引时
  退化为单块），**temp → 0**；底层实现 `RangeReader` 时只拉目标 blocklet 段的密文（最小下载），
  缺失块仍可走 parity 恢复。**语义变化（已文档化）**：整文件 SHA-256 由「服务首字节之前全量校验」
  改为「从头顺序读完时于 EOF 校验」——逐 blocklet 的 GCM 认证始终生效，且下载路径消费侧
  `meta.VerifyReadSeeker` 另有逐块校验层 ⇒ 端到端保证不减；任何 seek 使该顺序校验失效。
  顺带修复：parity 恢复结果现按 `ci.OrigSHA256` 校验（此前缺失多于一块时会静默返回垃圾 ✗）。
  **启动清理**：temp 内 `decrypt-*` 明文残留（升级前崩溃遗留）在 `NewFS` 时清除。
  已知残余：legacy meta（无 blocklet 索引）读时内存退化为单块；读句柄持 ctx 以保留审计 span 与
  取消语义（`containedctx` 门禁已按理由豁免）。
- ~~外部/加密卷账本不收敛~~ **已修复（2026-10-18）**：账本 → 真值收敛的唯一入口
  `correctLedgerToTruth` 此前只被 `adjustVolumePool` 调用，而后者只对出现在 `volumeBuckets` 里的卷
  执行；`reconcileVolumesFromDisk` 明确跳过 `RootDir == ""` 的卷（外部/加密卷无本地根）⇒ 这类卷的
  LedgerCounter **永不收敛** ✗。**修法**：在跳过分支里对这类卷**只**做账本真值收敛
  （`h.correctLedgerToTruth(v.Name)`；不做本地桶扫描——无本地根，扫描语义不适用；无真值报告者时是
  no-op ⇒ 未接线卷零回归）。回归用例只走**生产入口** `reconcileVolumesFromDisk`
  （既有用例走 `reconcileVolumes` 直接喂桶 ⇒ 绕过该门、掩盖了缺口），**变异验证**：撤销修复 ⇒ 必红。

- **卷非空却无可用根容器时挂载仍放行**：根目录 meta 缺失/损坏/父引用断裂 ⇒ 子容器父链断裂、索引
  近乎为空，而 `NewFS` 仍成功 ⇒ 用户看到「空卷」（静默空视图）。**未修**：与「密钥错误」在挂载期不可
  区分，且既有用例 `TestWrongSecretFails` 显式锁定「挂载放行、读时失败」的语义（便于运维诊断）⇒ 需
  产品口径（是否给「卷非空但根不可解析」单独的 fail-closed 判据）。
- **两条写路径对声明 size 的口径不同**：流式（可 seek）按 size 读、多余丢弃；内存（非 seek）读全、
  **忽略**声明 size（`TestWriteFile_NonSeekableReadsAll` 锁定）。**未修**：统一会破坏既有锁定场景。

### 9.2 上传路径与启动索引性能（2026-10-21 设计落地）

**上传提示（`pkg/sync.UploadHints`，跨后端中性通道）**：写面把「已算好的 md5/sha256/size 等」经 ctx
（`syncpkg.WithUploadHints`）传给任意后端，后端按各自协议 adapter 映射（baidupcs → sliceMD5/crc32/
blockMD5s；s3/webdav/本地按需；未知后端安全忽略，零回归）。`Merge` 只补空字段（调用方源头值优先）⇒
「外层未知 ⇒ 内层首次算一次、之后全程复用」，避免重复整块重读。

- **`RandomContent` 语义边界（用户裁定，红线）**：只跳 pre-Stat（秒传探测），**绝不跳上传后 md5 刷新/
  复核**——块列表（sliceMD5/blockMD5s）必算、秒传刷新恒做（文件一致性硬保证，任何内容形态都不得绕过；
  `TestStorage_PutFromStagedPath_RandomBlobStillRefreshesMD5` 钉住）。

**secretdata 装配期索引快照（启动快速装载）**：`SecretdataFS` 把装配期索引加密落盘
（`extra.index_snapshot_path`，经 `volume_state` 装配时注入；`volume_state.disable` 不注入 ⇒ 零回归）。
2026-12-27 安全边界校正：**远端 target 默认不再持久/信任完整索引快照**（仅注入运行时
`scan_checkpoint_path` 用于中断续扫，成功即删；避免多实例/客户端带外改写后旧快照长期陈旧），
仅**本地 target 或显式配置 `index_snapshot_path`** 时启用完整索引快照加速。完整快照/检查点载入
仍校验顶层容器集合 + 抽样 Stat。

- `NewFS` 启动先读快照直接装内存索引（免递归列容器 + 逐 meta 解密，对 baidupcs 是「35min 未完成
  → 秒级」的差异）；**快照损坏 / 版本不匹配 / 与物理不一致 ⇒ 回退全量重建**（fail-closed，不静默空视图）。
- 写路径在 commit 时更新内存索引并异步落快照；**本进程发生任何写操作后置位抑制标记**，禁止异步回写
  陈旧快照（对齐 `pkg/files` 的 `index_save_interval` 取舍）。
- **不改磁盘格式**：快照是**辅助索引**，任何时刻可删；物理布局 / meta / 块命名零变化，已落盘卷零迁移。
- **用户卷删除即回收默认快照/检查点**：`uservolume.Store.Delete` 在删除元数据后删除隐式默认的
  `index_snapshot_path` 与 `scan_checkpoint_path`（含 `.scan` 未完成扫描检查点；显式配置由 helper 跳过；
  best-effort，失败不影响删除）。否则同名重建可能命中指向已删除内容的旧索引/旧扫描进度。

**本地临时目录与孤儿清理（`pkg/tempclean`，2026-12-04 修正判定口径）**：默认临时根是
`<Temp>/sproxy-secretdata/<pid>-<rand>`（**进程级**，启动建一次），单任务工作目录是其中的
`sd-ch-*` / `sd-dd-*` / `sd-mt-*`（按逻辑 rel 确定性命名 + 进程内互斥）。

- 周期清理（启动 + 每小时，阈值 6h）**必须**满足两条，否则会毁掉在途上传：
  ① **跳过命名 `<当前 pid>-` 的目录**——服务端清理跑在自己进程里，删自己等于清掉在途暂存；
  ② **超龄看子树最新 mtime**，不能只看顶层目录——写文件发生在深层，顶层只在新建子目录时刷新
     （一次长上传可能远超 6h）。实现见 `keepLiveDir` / `dirIsActive`。

**仍开（后续片）**：baidupcs 库路径「流式直传」（staging 单块密文直接分片上传，省一次整文件拷贝，
需上游库支持流源分片）；「单次 API 递归列举卷根」替代逐目录 `ls`+`meta`。

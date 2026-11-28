<!--
Copyright 2026 The Cocomhub Authors. All rights reserved.
SPDX-License-Identifier: Apache-2.0
-->

# 远程卷本地缓存卷 实现计划

> **面向 AI 代理的工作者：** 必需子技能：使用 subagent-driven-development（推荐）或 executing-plans 逐任务实现此计划。步骤使用复选框（`- [ ]`）语法来跟踪进度。

**目标：** 为 WebDAV/SFTP/FTP/S3/baidupcs/federated 等远程卷提供节点本地的多盘缓存池，实现读写加速、LRU 过期、同步写穿与崩溃恢复，并收敛 secretdata 现有磁盘缓存与本地 staging。

**架构：** 单实现包 `pkg/volume/cache`（Pool + CachedFS + 快照状态库 + 策略），通过 `capacity.SetFSDecorator` 在 `capacity.WrapStorageVolume` 唯一入口内部套 FS 装饰器，覆盖配置卷/用户卷/secretdata/恢复卷 4 个装配入口；规则匹配内核抽为 `pkg/matchrule` 供 `shardseal/policy` 与缓存策略共用。

**技术栈：** Go 1.27、标准库（`log/slog`、`sync`、`encoding/json`、`regexp`）、`pkg/sync`、`pkg/quota`、`pkg/waitq`、`pkg/recovery`；不新增第三方依赖。

**规格：** `docs/designs/2026-11-27-remote-cache-volume.md`（执行者两份都读）

## 全局约束

- 所有 Go 文件带 SPDX 头（`Copyright 2026 The Cocomhub Authors. All rights reserved.` / `SPDX-License-Identifier: Apache-2.0`），UTF-8 无 BOM。
- 新测试默认 `t.Parallel()`；确需串行的按 R18 登记 `internal/archcheck/serial_budgets.tsv`。
- 字节大小配置一律 `pkg/units/sizex.ByteSize`（硬规则 19）。
- 不新增第三方依赖；HTTP 客户端一律 `netutil.IsolatedTransport()`（R19）。
- **不得上调门禁基线**：`external_fs_calls.tsv`（R27）与 `localFSCallAllowlist`（R26）只允许新增带理由的单行，不得改既有计数；`NewLocalFS` 仅在 `pkg/volume/cache` 单一构造点。
- 测试 HTTP 服务监听 `127.0.0.1`；Windows 兼容。
- 缓存目录是服务端内部数据，不经 `storage.Root`（R25 理由写进代码注释）。
- 提交信息中文 Conventional Commits，不加署名行；每任务一个 commit。

## 审查重点（Review Focus）

| # | 输入/条件 | 期望行为 | 钉住它的测试 |
|---|---|---|---|
| 1 | 状态库丢失/损坏，且存在未上传的 `local_only` | 重建为 `unverified`（远端不存在则 `local_only`），**绝不**当 `clean`；LRU 不淘汰 | 任务 7 `TestRebuild_MarksUnverified_NotClean`、任务 8 `TestEvict_NeverEvictsLocalOnly` |
| 2 | 写穿过程中本地盘 ENOSPC/EIO | 远端流不中断（容错 tee）；远端成功后不产生缓存条目；已消费输入后不得回退直传 | 任务 13 `TestWriteFile_LocalFails_RemoteStillCompletes`、`TestWriteFile_NoFallbackAfterConsumed` |
| 3 | Range 读的任意 offset/size（视频 seek） | 按 4 MiB 对齐窗口落 Part；相邻请求命中同一窗口，不产生精确区间键 | 任务 10 `TestOpenRangeRead_AlignsToWindow`、`TestOpenRangeRead_AdjacentWindowsHit` |
| 4 | `WriteIfAbsent` 的 inner 未实现，reader 仍可读 | 立即返回 `ErrUnsupported`，**不消费** reader（上层会回退 `Stat+WriteFile`） | 任务 13 `TestWriteIfAbsent_Unsupported_DoesNotConsumeReader` |
| 5 | 私密卷（secretdata / 非直链）与 `persist_private=false` | 完全不缓存；缓存目录无明文内容与真实文件名；secretdata 源卷按「密文可缓存」处理 | 任务 5 `TestPolicy_PrivateVolumeNoCache`、任务 12 `TestWiring_PrivateVolumeNotCached` |

---

## 文件结构

| 文件 | 职责 |
|---|---|
| `pkg/matchrule/matchrule.go` | 路径正则 + 体积区间 + 优先级的编译/匹配内核（纯函数） |
| `pkg/cryptox/shardseal/policy/policy.go`（改） | 改为复用 matchrule 的匹配，保留既有 Rule/Mode 行为 |
| `pkg/sync/budgetlru.go` | 从 secretdata 上移的字节/条目预算 LRU（唯一实现） |
| `pkg/volume/secretdata/budget_lru.go`（删） | 改引用 `pkg/sync` |
| `pkg/volume/cache/entry.go` | `EntryRef`/`Entry`/物理名构造/路径安全校验 |
| `pkg/volume/cache/state.go` | 单文件快照状态库（无 WAL） |
| `pkg/volume/cache/selector.go` | 多盘水位优先 + 文件亲和选盘 |
| `pkg/volume/cache/policy.go` | 缓存决策（内置规则 + 用户规则） |
| `pkg/volume/cache/pool.go` | 池门面：Lookup/BeginWrite/Commit/Invalidate/Reserve |
| `pkg/volume/cache/evict.go` | 成组淘汰、pin、后台 worker |
| `pkg/volume/cache/rebuild.go` | 启动重建（unverified 语义） |
| `pkg/volume/cache/cachedfs.go` | `sync.FS` 装饰器：读命中/回填/Range/Inner/能力转发 |
| `pkg/volume/cache/cachedfs_write.go` | 同步写穿（tee 双写）、`WriteIfAbsent` 探测 |
| `pkg/volume/cache/recover.go` | `local_only` 补传（`recovery.Legacy`） |
| `pkg/volume/cache/staging.go` | `StagingProvider` 实现 |
| `pkg/volume/capacity/capacity.go`（改） | 新增 `SetFSDecorator` 并在 `WrapStorageVolume` 内部应用 |
| `pkg/sync/staging_provider.go` | `StagingRef`/`StagingProvider` 能力声明 |
| `pkg/server/config/cache.go` | `cache_pools` 配置结构与默认值 |
| `pkg/server/config/validate.go`（改） | `cache_pools` 与 `extra.cache` 校验 |
| `pkg/server/volume_cache_wiring.go` | 装配：构造 Pool、注入 decorator、settings 分区、metrics |
| `pkg/server/cache_api.go` | `/api/cache/pools`、`/api/cache/purge` |
| `pkg/volume/secretdata/*`（改） | 删 span/stage 磁盘层，改注入 Pool |
| `web/static/*` | 卷缓存配置段 + 池管理页 |

---

## 阶段 S0：共享内核（独立可合）

### 任务 0：`pkg/matchrule` 匹配内核

**文件：**
- 创建：`pkg/matchrule/matchrule.go`
- 创建：`pkg/matchrule/matchrule_test.go`
- 修改：`pkg/cryptox/shardseal/policy/policy.go`（内部改用 matchrule）
- 测试：`pkg/cryptox/shardseal/policy/policy_test.go`（既有，须全绿）

- [ ] **步骤 1：编写失败的测试**

```go
func TestCompile_ResolveBySubstringAndSize(t *testing.T) {
	t.Parallel()
	c, err := matchrule.Compile([]matchrule.Rule{
		{Match: `\.jpg$`, MaxBytes: 1 << 20, Priority: 10},
		{Match: `^archive/`, Priority: 5},
	})
	if err != nil { t.Fatal(err) }
	if _, ok := c.Resolve("photos/a.jpg", 1024); !ok { t.Fatal("expected jpg hit") }
	if _, ok := c.Resolve("photos/a.jpg", 2<<20); ok { t.Fatal("size must miss") }
	if r, ok := c.Resolve("archive/x.zip", 1); !ok || r.Priority != 5 { t.Fatal("expected archive hit") }
}

func TestCompile_InvalidRegex(t *testing.T) {
	t.Parallel()
	if _, err := matchrule.Compile([]matchrule.Rule{{Match: `(`}}); err == nil {
		t.Fatal("expected error")
	}
}
```

- [ ] **步骤 2：运行测试验证失败**

运行：`go test -count=1 -race ./pkg/matchrule/`
预期：FAIL（package not found / undefined）

- [ ] **步骤 3：实现 `pkg/matchrule/matchrule.go`**

签名（语义照抄 `shardseal/policy` 的实测订正：**子串匹配**，不自动加 `^...$`）：

```go
type Rule struct {
	Match    string // RE2；子串匹配
	MinBytes int64  // 0 = 不限
	MaxBytes int64  // 0 = 不限
	Priority int    // 越大越先命中；同优先级按声明顺序
}
type Compiled struct{ rules []compiledRule }
func Compile(rules []Rule) (*Compiled, error)
func (c *Compiled) Resolve(path string, size int64) (Rule, bool)
```

- [ ] **步骤 4：改造 `shardseal/policy` 复用内核**

在 `policy.go` 的 `Compile` 内用 `matchrule.Compile` 编译（`PathRegex/MinSize/MaxSize/Priority` 映射），`Resolve` 委托；`Mode` 等字段与对外行为不变。
**注意**：`policy.Rule` 的 `MaxSize=0` 语义与 matchrule 一致（0=不限）。

- [ ] **步骤 5：运行全部相关测试**

运行：`go test -count=1 -race ./pkg/matchrule/ ./pkg/cryptox/shardseal/...`
预期：PASS（既有 policy 测试无一改变）

- [ ] **步骤 6：Commit**

```bash
git add pkg/matchrule pkg/cryptox/shardseal/policy
git commit -m "refactor(policy): 抽取路径+体积匹配内核到 pkg/matchrule" \
  -m "shardseal/policy 与后续缓存策略共用同一编译/匹配实现，避免第二份正则与区间语义漂移；子串匹配语义保持不变。"
```

### 任务 1：预算 LRU 上移 `pkg/sync`

**文件：**
- 创建：`pkg/sync/budgetlru.go`（从 `pkg/volume/secretdata/budget_lru.go` 迁移并导出）
- 删除：`pkg/volume/secretdata/budget_lru.go`
- 修改：`pkg/volume/secretdata/blocklet_cache.go`、`meta_l1b.go`、`window_blob_cache.go`（改引用）
- 测试：`pkg/sync/budgetlru_test.go`（从 `secretdata/budget_lru_test.go` 迁移）

- [ ] **步骤 1：先跑既有 secretdata 缓存测试作为基线**

运行：`go test -count=1 ./pkg/volume/secretdata/ -run 'TestBudgetLRU|TestBlockletCache|TestWindowBlobCache'`
预期：PASS（记录基线）

- [ ] **步骤 2：迁移实现与测试到 `pkg/sync`**

导出类型 `BudgetLRU[V]`，方法保持 `Get/Put/Delete/Len/Bytes/Clear/InvalidatePrefix`（以现有调用点为准）；单条超预算拒收、重复 put 先扣旧值、`Put` 返回被淘汰 key 列表（调用方在锁外删文件）。

- [ ] **步骤 3：secretdata 改引用**

`blocklet_cache.go`、`window_blob_cache.go`、`meta_l1b.go` 使用 `syncpkg.NewBudgetLRU(...)`；删除旧文件与旧测试。

- [ ] **步骤 4：运行测试**

运行：`go test -count=1 -race ./pkg/sync/ ./pkg/volume/secretdata/`
预期：PASS（行为与基线一致）

- [ ] **步骤 5：Commit**

```bash
git add pkg/sync pkg/volume/secretdata
git commit -m "refactor(sync): 预算 LRU 上移为通用实现" \
  -m "缓存池与 secretdata 共用同一字节预算 LRU，消除即将出现的第二份实现；secretdata 缓存行为不变。"
```

---

## 阶段 S1：缓存内核（`pkg/volume/cache`，无装配）

### 任务 2：条目身份与物理名

**文件：**
- 创建：`pkg/volume/cache/entry.go`
- 创建：`pkg/volume/cache/entry_test.go`

- [ ] **步骤 1：编写失败的测试**

```go
func TestEntryRef_LocalName(t *testing.T) {
	t.Parallel()
	whole := cache.EntryRef{Owner: "alice", Volume: "cloud", Path: "alice/user/docs/a.txt"}
	if got := whole.LocalName(); got != "alice/user/docs/a.txt" {
		t.Fatalf("whole name = %q", got)
	}
	part := whole
	part.Part = &cache.Part{Window: 3, Off: 4 << 20, End: 5 << 20}
	if got := part.LocalName(); got != "alice/user/docs/a.txt.sproxy-part.3.W4194304-5242880" {
		t.Fatalf("part name = %q", got)
	}
}

func TestEntryRef_Validate(t *testing.T) {
	t.Parallel()
	bad := []string{"../x", "/abs", "a/../../b", "a:b", "CON", "a/ ", ""}
	for _, p := range bad {
		if err := (cache.EntryRef{Owner: "o", Volume: "v", Path: p}).Validate(); err == nil {
			t.Errorf("path %q should be rejected", p)
		}
	}
}
```

- [ ] **步骤 2：运行测试验证失败**

运行：`go test -count=1 -race ./pkg/volume/cache/ -run 'TestEntryRef'`
预期：FAIL（undefined）

- [ ] **步骤 3：实现 `entry.go`**

```go
type Part struct{ Window int; Off, End int64 } // End exclusive
type EntryRef struct{ Owner, Volume, Path string; Part *Part }

type State string
const (
	StateClean      State = "clean"
	StateLocalOnly  State = "local_only"
	StateUnverified State = "unverified"
)

type Entry struct {
	Owner, Volume, Path string
	Part *Part          `json:",omitempty"`
	Size, MTime         int64
	ETag                string `json:",omitempty"`
	LocalHash           string
	State               State
	Storage             int
	AccessAt            int64
	LastVerifyAt        int64
	Rebuilt             bool
}
func (r EntryRef) LocalName() string
func (r EntryRef) Validate() error
func SafeSegment(s string) bool // 拒绝 ..、绝对、非法/保留名、尾随点空格、超 long
```

`LocalName`：无 Part 返回 `Path`；有 Part 返回 `Path + ".sproxy-part.<W>.W<Off>-<End>"`。
`Validate`：Owner/Volume/Path 逐段 `SafeSegment`；Path 不得为空、不得以 `/` 开头。
同时提供 `ConflictsCaseInsensitive(names []string) (string, bool)` 供落盘前检测。

- [ ] **步骤 4：运行测试验证通过**

运行：`go test -count=1 -race ./pkg/volume/cache/ -run 'TestEntryRef'`
预期：PASS

- [ ] **步骤 5：Commit**

```bash
git add pkg/volume/cache/entry.go pkg/volume/cache/entry_test.go
git commit -m "feat(cache): 缓存条目身份与物理名" \
  -m "完整条目物理名严格等于远端相对路径；部分条目追加 4MiB 对齐窗口位点后缀；路径安全校验拒绝穿越、非法字符与保留名。"
```

### 任务 3：快照状态库

**文件：**
- 创建：`pkg/volume/cache/state.go`
- 创建：`pkg/volume/cache/state_test.go`

- [ ] **步骤 1：编写失败的测试**

```go
func TestStore_SaveLoadAndMergeAccess(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s, err := cache.OpenStore(filepath.Join(dir, "state.json"))
	if err != nil { t.Fatal(err) }
	ref := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	if err := s.Put(cache.Entry{Owner: "o", Volume: "v", Path: "o/user/a", Size: 10, State: cache.StateClean, AccessAt: 100}); err != nil { t.Fatal(err) }
	if err := s.Flush(); err != nil { t.Fatal(err) }
	s2, err := cache.OpenStore(filepath.Join(dir, "state.json"))
	if err != nil { t.Fatal(err) }
	e, ok := s2.Get(ref)
	if !ok || e.Size != 10 || e.State != cache.StateClean { t.Fatalf("got %+v ok=%v", e, ok) }
}

func TestStore_CorruptFileStartsEmpty(t *testing.T) {
	t.Parallel()
	p := filepath.Join(t.TempDir(), "state.json")
	if err := os.WriteFile(p, []byte("{broken"), 0o600); err != nil { t.Fatal(err) }
	s, err := cache.OpenStore(p)
	if err != nil { t.Fatal(err) }
	if s.Len() != 0 { t.Fatalf("len=%d", s.Len()) }
}
```

- [ ] **步骤 2：运行测试验证失败**

运行：`go test -count=1 -race ./pkg/volume/cache/ -run 'TestStore'`
预期：FAIL（undefined）

- [ ] **步骤 3：实现 `state.go`**

```go
type Store struct{ path string; mu sync.RWMutex; entries map[string]Entry; dirty bool }
func OpenStore(path string) (*Store, error) // 损坏 ⇒ 空库 + 日志，不返回错误
func (s *Store) Get(ref EntryRef) (Entry, bool)
func (s *Store) Put(e Entry) error
func (s *Store) UpdateAccess(ref EntryRef, at int64) // 仅内存
func (s *Store) Delete(ref EntryRef)
func (s *Store) Snapshot() []Entry
func (s *Store) Len() int
func (s *Store) Flush() error // tmp+rename，0600
```
键为 `EntryRef` 的稳定字符串（Owner/Volume/Path/Part）。**不引入 WAL**。

- [ ] **步骤 4：运行测试**

运行：`go test -count=1 -race ./pkg/volume/cache/ -run 'TestStore'`
预期：PASS

- [ ] **步骤 5：Commit**

```bash
git add pkg/volume/cache/state.go pkg/volume/cache/state_test.go
git commit -m "feat(cache): 单文件快照状态库" \
  -m "条目状态以 tmp+rename 快照持久化，无 WAL；损坏时以空库启动并由重建流程恢复（unverified 语义）。"
```

### 任务 4：多盘选盘（水位 + 亲和）

**文件：**
- 创建：`pkg/volume/cache/selector.go`
- 创建：`pkg/volume/cache/selector_test.go`

- [ ] **步骤 1：编写失败的测试**

```go
func TestSelector_PicksMostAvailableAboveWatermark(t *testing.T) {
	t.Parallel()
	sel := cache.NewSelector([]cache.Storage{
		{Index: 0, Root: "/a", MaxBytes: 100, Used: 90},   // 90% 超水位
		{Index: 1, Root: "/b", MaxBytes: 100, Used: 10},
	}, cache.SelectorOptions{Watermark: 0.9, ReserveMin: 0})
	st, err := sel.Pick(10)
	if err != nil || st.Index != 1 { t.Fatalf("st=%+v err=%v", st, err) }
}

func TestSelector_AffinityWins(t *testing.T) {
	t.Parallel()
	sel := cache.NewSelector(..., cache.SelectorOptions{Watermark: 0.9})
	ref := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	if err := sel.Bind(ref, 1); err != nil { t.Fatal(err) }
	if st, ok := sel.Affinity(ref); !ok || st.Index != 1 { t.Fatal("affinity lost") }
}
```

- [ ] **步骤 2：运行测试验证失败**

运行：`go test -count=1 -race ./pkg/volume/cache/ -run 'TestSelector'`
预期：FAIL

- [ ] **步骤 3：实现 `selector.go`**

```go
type Storage struct{ Index int; Root string; MaxBytes, Used int64; Unavailable bool }
type SelectorOptions struct{ Watermark float64; ReserveMin int64 }
func NewSelector(storages []Storage, opt SelectorOptions) *Selector
func (s *Selector) Pick(size int64) (*Storage, error)
func (s *Selector) Bind(ref EntryRef, storage int) error
func (s *Selector) Affinity(ref EntryRef) (Storage, bool)
func (s *Selector) MarkUnavailable(idx int, unavailable bool)
```
`Pick`：跳过 `Unavailable`；`Used+size+ReserveMin <= MaxBytes*Watermark`；取剩余最多者。
`Bind`/`Affinity`：按 `(Owner,Volume,Path)` 记录亲和盘（内存 map）。

- [ ] **步骤 4：运行测试**

运行：`go test -count=1 -race ./pkg/volume/cache/ -run 'TestSelector'`
预期：PASS

- [ ] **步骤 5：Commit**

```bash
git add pkg/volume/cache/selector.go pkg/volume/cache/selector_test.go
git commit -m "feat(cache): 多盘水位优先选盘与文件亲和" \
  -m "每次分配在可用空间最多且不超水位的盘上落条目；同一远端文件的全部条目固定在首次分配的盘，保证成组淘汰。"
```

### 任务 5：缓存策略（内置规则不可覆盖）

**文件：**
- 创建：`pkg/volume/cache/policy.go`
- 创建：`pkg/volume/cache/policy_test.go`

- [ ] **步骤 1：编写失败的测试**

```go
func TestPolicy_BuiltinsAndPrivate(t *testing.T) {
	t.Parallel()
	p, err := cache.NewPolicy(cache.PolicyConfig{DefaultAction: cache.ActionCache}, cache.BuiltinContext{})
	if err != nil { t.Fatal(err) }
	cases := []struct {
		rel  string
		priv bool
		want cache.Action
	}{
		{"alice/user/a.mp4", false, cache.ActionCache},
		{"alice/meta/credentials.json", false, cache.ActionNoCache},
		{"alice/user/a.mp4", true, cache.ActionNoCache},
		{"audit-archive/x.tar", false, cache.ActionNoCache},
		{"alice/user/a.txt", false, cache.ActionCache},
	}
	for _, c := range cases {
		got := p.Decide(c.rel, 1024, cache.EntryContext{Private: c.priv}).Action
		if got != c.want { t.Errorf("%q priv=%v: got %v want %v", c.rel, c.priv, got, c.want) }
	}
}

func TestPolicy_UserCannotOverrideBuiltin(t *testing.T) {
	t.Parallel()
	p, _ := cache.NewPolicy(cache.PolicyConfig{
		DefaultAction: cache.ActionCache,
		Rules: []cache.PolicyRule{{Match: "meta/", Action: cache.ActionCache}},
	}, cache.BuiltinContext{})
	if p.Decide("alice/meta/x", 1, cache.EntryContext{}).Action != cache.ActionNoCache {
		t.Fatal("builtin must win")
	}
}
```

- [ ] **步骤 2：运行测试验证失败**

运行：`go test -count=1 -race ./pkg/volume/cache/ -run 'TestPolicy'`
预期：FAIL

- [ ] **步骤 3：实现 `policy.go`**

```go
type Action int
const (ActionCache Action = iota; ActionNoCache)
type PartMode int
const (PartWindow PartMode = iota; PartWhole)
type PolicyRule struct{ Match string; MinBytes, MaxBytes int64; Action Action; Part PartMode; Priority int; TTL time.Duration }
type PolicyConfig struct{ DefaultAction Action; Rules []PolicyRule }
type EntryContext struct{ Private bool; IllegalPath bool }
type Decision struct{ Action Action; Part PartMode; TTL time.Duration }
func NewPolicy(cfg PolicyConfig, b BuiltinContext) (*Policy, error)
func (p *Policy) Decide(rel string, size int64, ctx EntryContext) Decision
```
内置判定（先于用户规则）：`volume.BucketOf(rel)` 的桶不是 `user` ⇒ nocache；`strings.HasSuffix(rel,".meta")` ⇒ nocache；`.sproxy-staging/` ⇒ nocache；`ctx.Private` 且未允许 ⇒ nocache；`ctx.IllegalPath` ⇒ nocache。
用户规则用 `matchrule.Compile`。

- [ ] **步骤 4：运行测试**

运行：`go test -count=1 -race ./pkg/volume/cache/ -run 'TestPolicy'`
预期：PASS

- [ ] **步骤 5：Commit**

```bash
git add pkg/volume/cache/policy.go pkg/volume/cache/policy_test.go
git commit -m "feat(cache): 缓存策略与内置排除规则" \
  -m "内置规则按卷桶结构、sidecar 后缀、私密卷与非法路径先行判定且用户不可覆盖；用户规则基于 pkg/matchrule 编译。"
```

### 任务 6：Pool 门面与写入事务

**文件：**
- 创建：`pkg/volume/cache/pool.go`
- 创建：`pkg/volume/cache/pool_test.go`

- [ ] **步骤 1：编写失败的测试**

```go
func TestPool_WriteCommitLookup(t *testing.T) {
	t.Parallel()
	p := newTestPool(t)
	ref := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	h, err := p.BeginWrite(ref, 5)
	if err != nil { t.Fatal(err) }
	if _, err := h.Write([]byte("hello")); err != nil { t.Fatal(err) }
	if err := h.Commit(5); err != nil { t.Fatal(err) }
	e, ok := p.Lookup(ref)
	if !ok || e.State != cache.StateClean { t.Fatalf("e=%+v ok=%v", e, ok) }
	b, err := os.ReadFile(filepath.Join(p.Root(0), ref.LocalName()))
	if err != nil || string(b) != "hello" { t.Fatalf("b=%q err=%v", b, err) }
}

func TestPool_InvalidatePrefix(t *testing.T) {
	t.Parallel()
	p := newTestPool(t)
	// 写 whole + part，按前缀失效后两者都不可命中
}
```

- [ ] **步骤 2：运行测试验证失败**

运行：`go test -count=1 -race ./pkg/volume/cache/ -run 'TestPool'`
预期：FAIL

- [ ] **步骤 3：实现 `pool.go`**

```go
type Config struct{ Storages []Storage; Store *Store; Policy *Policy; Watermark float64; ReserveMin int64; MaxEntryBytes int64 }
type Pool struct{ ... }
func Open(cfg Config) (*Pool, error)
func (p *Pool) Root(idx int) string
func (p *Pool) Lookup(ref EntryRef) (Entry, bool)
func (p *Pool) BeginWrite(ref EntryRef, size int64) (*WriteHandle, error)
func (p *Pool) Commit(e Entry) error
func (p *Pool) InvalidatePrefix(volume, pathPrefix string) error
func (p *Pool) Reserve(size int64) error
func (p *Pool) Close() error
type WriteHandle struct{ ... }
func (h *WriteHandle) Write(p []byte) (int, error)
func (h *WriteHandle) Abort()
func (h *WriteHandle) Commit(size int64) error
```
`BeginWrite`：策略/上限/选盘/落 `.sproxy-staging.<nonce>.tmp`；`Commit`：fsync → rename → 状态 `clean`（写穿正常路径）或由调用方指定 `local_only`。
**文件 IO 一律在池锁外**。

- [ ] **步骤 4：运行测试**

运行：`go test -count=1 -race ./pkg/volume/cache/ -run 'TestPool'`
预期：PASS

- [ ] **步骤 5：Commit**

```bash
git add pkg/volume/cache/pool.go pkg/volume/cache/pool_test.go
git commit -m "feat(cache): 缓存池门面与写入事务" \
  -m "BeginWrite 负责策略、单条目上限、选盘与中间文件；Commit 以 fsync+rename 转正并更新快照；前缀失效覆盖整文件与全部部分条目。"
```

### 任务 7：启动重建（unverified 语义）

**文件：**
- 创建：`pkg/volume/cache/rebuild.go`
- 创建：`pkg/volume/cache/rebuild_test.go`

- [ ] **步骤 1：编写失败的测试**

```go
func TestRebuild_MarksUnverified_NotClean(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	// 物理存在 o/user/a，但状态库缺失
	writeFile(t, filepath.Join(dir, "o/user/a"), "data")
	p := newTestPoolWithRoot(t, dir)
	if err := p.Rebuild(); err != nil { t.Fatal(err) }
	e, ok := p.Lookup(cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"})
	if !ok || e.State != cache.StateUnverified {
		t.Fatalf("state=%v ok=%v (must not be clean)", e.State, ok)
	}
}

func TestRebuild_RemovesStagingFiles(t *testing.T) {
	t.Parallel()
	// .sproxy-staging/x.tmp 必须被清理
}
```

- [ ] **步骤 2：运行测试验证失败**

运行：`go test -count=1 -race ./pkg/volume/cache/ -run 'TestRebuild'`
预期：FAIL

- [ ] **步骤 3：实现 `rebuild.go`**

`Rebuild()`：分批遍历各盘（限速，避免启动全扫卡顿），`*.sproxy-staging.*.tmp` 删除；完整文件建 `unverified`；`*.sproxy-part.*` 解析窗口建 `unverified`；无法解析的跳过并计数。
**禁止**把任何重建条目置为 `clean`。

- [ ] **步骤 4：运行测试**

运行：`go test -count=1 -race ./pkg/volume/cache/ -run 'TestRebuild'`
预期：PASS

- [ ] **步骤 5：Commit**

```bash
git add pkg/volume/cache/rebuild.go pkg/volume/cache/rebuild_test.go
git commit -m "feat(cache): 启动重建以 unverified 兜底" \
  -m "状态库缺失或损坏时，扫描物理目录一律标记 unverified（远端核对后才升 clean），杜绝把未上传的 local_only 误当 clean 后淘汰。"
```

### 任务 8：成组淘汰与 pin

**文件：**
- 创建：`pkg/volume/cache/evict.go`
- 创建：`pkg/volume/cache/evict_test.go`

- [ ] **步骤 1：编写失败的测试**

```go
func TestEvict_NeverEvictsLocalOnly(t *testing.T) {
	t.Parallel()
	p := newTestPool(t)
	storeClean(p, "o/user/a", 1)      // clean
	storeLocalOnly(p, "o/user/b", 1)  // local_only
	p.EvictTo(0) // 强制清空
	if _, ok := p.Lookup(cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/b"}); !ok {
		t.Fatal("local_only must survive eviction")
	}
	if _, ok := p.Lookup(cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}); ok {
		t.Fatal("clean should be evicted")
	}
}

func TestEvict_GroupsPartsByPath(t *testing.T) { /* whole+part 成组 */ }
```

- [ ] **步骤 2：运行测试验证失败**

运行：`go test -count=1 -race ./pkg/volume/cache/ -run 'TestEvict'`
预期：FAIL

- [ ] **步骤 3：实现 `evict.go`**

`EvictTo(targetBytes)`：候选仅 `clean` 且非 pin；按 `(priority↑, accessAt↑)`；同一 `(Owner,Volume,Path)` 成组；返回待删物理路径列表，由调用方在锁外删除。
`Pin(ref)/Unpin(ref)`：引用计数 + 租约时间（超时自动 unpin）。

- [ ] **步骤 4：运行测试**

运行：`go test -count=1 -race ./pkg/volume/cache/ -run 'TestEvict'`
预期：PASS

- [ ] **步骤 5：Commit**

```bash
git add pkg/volume/cache/evict.go pkg/volume/cache/evict_test.go
git commit -m "feat(cache): 成组 LRU 淘汰与 pin 保护" \
  -m "只淘汰 clean 条目；local_only/unverified 与在读 pin 永不淘汰；同一文件全部条目成组淘汰，物理删除在池锁外执行。"
```

---

## 阶段 S2：装配与读缓存

### 任务 9：`capacity.SetFSDecorator` 唯一入口装饰

**文件：**
- 修改：`pkg/volume/capacity/capacity.go`
- 创建：`pkg/volume/capacity/fsdecorator_test.go`

- [ ] **步骤 1：编写失败的测试**

```go
func TestWrapStorageVolume_AppliesFSDecorator(t *testing.T) {
	t.Parallel()
	calls := 0
	capacity.SetFSDecorator(func(name string, raw sync.FS) sync.FS {
		calls++
		return &markerFS{FS: raw}
	})
	t.Cleanup(func() { capacity.SetFSDecorator(nil) })
	be := newFakeBackend()
	wrapped := capacity.WrapStorageVolume("v", be, nil, nil, 0, 0)
	if calls != 1 { t.Fatalf("decorator calls=%d", calls) }
	if _, ok := wrapped.FS().(*markerFS); ok { t.Fatal("marker should be under CapacityFS, not top") }
}
```

- [ ] **步骤 2：运行测试验证失败**

运行：`go test -count=1 -race ./pkg/volume/capacity/ -run 'TestWrapStorageVolume_AppliesFSDecorator'`
预期：FAIL（undefined SetFSDecorator）

- [ ] **步骤 3：实现**

`capacity.go` 新增（进程级，装配期一次性设置；用 `atomic.Value` 或 `sync.RWMutex`）：

```go
type FSDecorator func(volumeName string, raw syncpkg.FS) syncpkg.FS
func SetFSDecorator(fn FSDecorator) // 传 nil 恢复
```

`WrapStorageVolume` 内：`raw := be.FS()` 之后

```go
data := raw
if d := currentFSDecorator(); d != nil { data = d(name, raw) }
counter = newVolumeLedgerCounter(raw, ...) // 账本底座仍是 raw
return &Backend{ExternalBackend: be, fs: Wrap(data, counter), quota: qv}
```

- [ ] **步骤 4：运行测试**

运行：`go test -count=1 -race ./pkg/volume/capacity/`
预期：PASS（既有测试全绿；`.FS()` 计数不变）

- [ ] **步骤 5：Commit**

```bash
git add pkg/volume/capacity
git commit -m "feat(capacity): 整卷入口支持 FS 装饰器" \
  -m "缓存等横切 FS 装饰在 WrapStorageVolume 唯一入口内部应用，4 个装配点零改动即自动继承；账本底座保持未装饰的原始 FS，不新增 .FS() 直连点。"
```

### 任务 10：`CachedFS` 读路径与能力转发

**文件：**
- 创建：`pkg/volume/cache/cachedfs.go`
- 创建：`pkg/volume/cache/cachedfs_test.go`
- 修改：`internal/archcheck/capability_parity_gate_test.go`（登记装饰器）

- [ ] **步骤 1：编写失败的测试**

```go
func TestOpenRead_MissThenHit(t *testing.T) {
	t.Parallel()
	inner := newCountingFS("payload")
	fs := cache.NewCachedFS(inner, testPool(t), cache.FSOptions{Volume: "v"})
	rc, err := fs.OpenRead(context.Background(), "o/user/a")
	...
	// 第一次：inner 被读 1 次；第二次：inner 计数不变（命中本地）
}

func TestOpenRangeRead_AlignsToWindow(t *testing.T) {
	t.Parallel()
	// 请求 offset=100,size=100 ⇒ 缓存键窗口 W0 (0,4MiB)
}

func TestInner_DelegatesToRaw(t *testing.T) {
	t.Parallel()
	if syncpkg.Innermost(fs) != inner { t.Fatal("Inner chain broken") }
}
```

- [ ] **步骤 2：运行测试验证失败**

运行：`go test -count=1 -race ./pkg/volume/cache/ -run 'TestOpenRead|TestOpenRangeRead|TestInner'`
预期：FAIL

- [ ] **步骤 3：实现 `cachedfs.go`**

- 实现 `sync.FS` 7 方法；`ListDir/Stat/MakeDir` 透传；`Stat` 对 `local_only` 合成 size/mtime。
- `OpenRead`：命中直接开本地；miss 用 `io.TeeReader` 写 staging，读到 EOF 才 Commit；调用方提前 Close 则 Abort。
- `OpenRangeRead`：`alignWindow(off,size)` 到 4 MiB；命中读本地；miss 委托 `inner` 的 `RangeReader`（无则整读到该段）并落 Part。
- `Inner() sync.FS` 返回 inner。
- 实现 `DecoratorCapabilities` 全量转发（`WriteIfAbsent`、`ReserveSpace`、`Mover/Copier/Linker`、`StagedPathReuse`、`NameLister`、`DirectURLProvider`、`MetaExtraUpdater`、`BatchVerifier/RapidRefresher`、`StorageInspector/TreeInspector`、`DirMetaCleaner`、`ContentLocator`、`OrphanAuditor/MetaAuditor`）。
- single-flight：per-`(volume,path,part)` 用 `pkg/waitq` 去重（确认 waitq 无反向依赖后使用）。

- [ ] **步骤 4：登记门禁并运行**

在 `internal/archcheck/capability_parity_gate_test.go` 的 `decoratorsForGate()` 加入 `(*cache.CachedFS)(nil)`；运行：

`go test -count=1 ./internal/archcheck/ -run 'TestCapabilityParity|TestWrapperFSDiscovered|TestDecoratorCapabilities'`
`go test -count=1 -race ./pkg/volume/cache/`

预期：PASS

- [ ] **步骤 5：Commit**

```bash
git add pkg/volume/cache/cachedfs.go pkg/volume/cache/cachedfs_test.go internal/archcheck
git commit -m "feat(cache): CachedFS 读缓存与能力全量转发" \
  -m "命中本地直接返回；miss 边回源边落盘；Range 读按 4MiB 对齐窗口；实现 Inner 与 DecoratorCapabilities 全量转发，避免装饰链静默降级。"
```

### 任务 11：配置结构与校验

**文件：**
- 创建：`pkg/server/config/cache.go`
- 修改：`pkg/server/config/validate.go`
- 创建：`pkg/server/config/cache_test.go`

- [ ] **步骤 1：编写失败的测试**

```go
func TestCachePools_DefaultsAndValidation(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	if len(cfg.CachePools) != 0 { t.Fatal("no pools by default") }
	bad := config.Default()
	bad.CachePools = []config.CachePoolConfig{{Name: "p", Storages: []config.CacheStorageConfig{{Path: "relative"}}}}
	if err := bad.Validate(); err == nil { t.Fatal("relative path must be rejected") }
}
```

- [ ] **步骤 2：运行测试验证失败**

运行：`go test -count=1 ./pkg/server/config/ -run 'TestCachePools'`
预期：FAIL

- [ ] **步骤 3：实现**

```go
type CachePoolConfig struct {
	Name string
	Storages []CacheStorageConfig
	MaxBytes sizex.ByteSize
	Watermark float64
	ReserveMin sizex.ByteSize
	MaxEntryBytes sizex.ByteSize
	TTLVerify time.Duration
	VerifyBudget int
	DefaultAction string
	Policy []CachePolicyConfig
}
type CacheStorageConfig struct { Path string; MaxBytes sizex.ByteSize }
```
校验：`Name` 非空且唯一；`Path` 绝对路径、存在或可创建、非符号链接、不与任何卷根重叠；`Watermark ∈ (0,1)`；`default_action ∈ {cache,nocache}`；正则可编译。
`extra.cache` 校验：`pool` 存在；`enabled` bool；`persist_private` bool。

- [ ] **步骤 4：运行测试**

运行：`go test -count=1 ./pkg/server/config/`
预期：PASS

- [ ] **步骤 5：Commit**

```bash
git add pkg/server/config
git commit -m "feat(config): 缓存池与卷级缓存配置" \
  -m "新增 cache_pools 静态段与 extra.cache 校验；字节字段统一 ByteSize，非法路径/水位/动作 fail-closed。"
```

### 任务 11.5：新鲜度核对 worker（计划缺口补入，2026-11-27 裁决）

> 来源：任务 11 审查发现 `ttl_verify`/`verify_budget` 无消费方、任务 7 重建产出的 `unverified` 永不升 `clean`
> （淘汰只接受 `clean` ⇒ 缓存容量只增不减）。本任务补齐设计 §12 的核对能力。

**文件：**
- 创建：`pkg/volume/cache/verify.go`
- 创建：`pkg/volume/cache/verify_test.go`
- 修改：`pkg/volume/cache/pool.go`（新增 `VerifyEntry`/状态迁移入口）
- 修改：`pkg/server/config/cache.go`（无池时零 FS 探测；darwin 大小写折叠）

- [ ] **步骤 1：编写失败的测试**

```go
func TestVerify_UnverifiedBecomesCleanWhenRemoteMatches(t *testing.T) {
	t.Parallel()
	// 构造 unverified 条目；fake inner Stat 返回同 size/mtime
	// 调用 VerifyOnce；断言状态变 clean
}
func TestVerify_RemovesEntryWhenRemoteDiffersOrMissing(t *testing.T) { /* 不一致/不存在 ⇒ 删条目 */ }
func TestVerify_NeverPromotesLocalOnly(t *testing.T) { /* local_only 保持不变 */ }
func TestVerify_RespectsBudget(t *testing.T) { /* 每轮最多 verify_budget 次 Stat */ }
```

- [ ] **步骤 2：运行测试验证失败**

运行：`go test -count=1 -race ./pkg/volume/cache/ -run 'TestVerify'`
预期：FAIL（undefined）

- [ ] **步骤 3：实现 `verify.go`**

```go
type VerifyStats struct{ Checked, Promoted, Removed, Failed int }
// VerifyOnce 按 budget 抽样核对 clean/unverified；与远端 Stat 比对 size/mtime。
// 规则：一致 ⇒ clean；不一致或远端不存在 ⇒ 删条目（local_only 不参与）；
// 远端 Stat 真错误 ⇒ 保留条目并计数（不降级、不删除）。
func (p *Pool) VerifyOnce(ctx context.Context, budget int, stat func(ctx context.Context, rel string) (size, mtime int64, err error)) (VerifyStats, error)
// StartVerify(ctx, interval, budget, stat) / StopVerify()（与淘汰 worker 同生命周期模式）
```
- 与 `rebuilding`、`evict` 的锁纪律一致（IO 在池锁外）。
- 失败退避：连续 Stat 错误时本轮提前结束并计数。

- [ ] **步骤 4：运行测试 + 门禁**

运行：`go test -count=1 -race ./pkg/volume/cache/ ./pkg/server/config/`
`go test -count=1 ./internal/archcheck/`
预期：PASS

- [ ] **步骤 5：Commit**

```bash
git add pkg/volume/cache pkg/server/config
git commit -m "feat(cache): 新鲜度核对 worker" \
  -m "按 ttl_verify/verify_budget 抽样核对条目：一致升 clean、不一致删除、local_only 不参与；补上重建 unverified 的收敛路径；无池时配置校验零文件系统探测。"
```

### 任务 12：装配接线与私密卷策略

**文件：**
- 创建：`pkg/server/volume_cache_wiring.go`
- 修改：`pkg/server/volumes.go`（装配期注入 decorator）
- 创建：`pkg/server/volume_cache_wiring_test.go`
- 修改：`pkg/volume/cache/pool.go`（`os.Root` 符号链接围栏，安全审查义务）

- [ ] **步骤 1：编写失败的测试**

```go
func TestWiring_PrivateVolumeNotCached(t *testing.T) {
	t.Parallel()
	h := newTestHandlersWithCache(t) // 池开启
	// 私密卷（非直链）即使 extra.cache.enabled=true，其 FS 也不应是 CachedFS
}

func TestWiring_AllFourEntriesGetDecorator(t *testing.T) {
	t.Parallel()
	// 配置卷 + 用户卷 + 恢复卷路径：WrapStorageVolume 后 FS 链含 CachedFS
}
```

- [ ] **步骤 2：运行测试验证失败**

运行：`go test -count=1 ./pkg/server/ -run 'TestWiring_'`
预期：FAIL

- [ ] **步骤 3：实现 wiring**

- 构造各池 `cache.Pool`（Open + Rebuild + evict worker Start）。
- **核对 worker 接线**：按池配置调用 `StartVerify(ctx, TTLVerify, VerifyBudget, statFn)`，`statFn` 走 `VolumeView(ViewUser).Stat`（与用户读共用远端预算，必要时用 `pkg/waitq`/`ratelimit` 包裹）；关闭时 `StopVerify`。
- `capacity.SetFSDecorator(func(name string, raw sync.FS) sync.FS { ... })`：
  查卷配置与 `extra.cache`；私密卷（`volumePrivate`）且未 `persist_private` ⇒ 返回 raw；
  否则返回 `cache.NewCachedFS(raw, pool, opts)`。
- settings 分区：`cache` section 的 `SettingsProvider/Writer`（复用 `pkg/volume/registry` 机制，挂到卷设置）。
- 关闭装配时 `SetFSDecorator(nil)` 并停止 worker。
- presign 直传完成路径调用 `pool.InvalidatePrefix`。

- [ ] **步骤 4：运行测试**

运行：`go test -count=1 -race ./pkg/server/ -run 'TestWiring_'`
预期：PASS

- [ ] **步骤 5：Commit**

```bash
git add pkg/server/volume_cache_wiring.go pkg/server/volumes.go pkg/server/volume_cache_wiring_test.go
git commit -m "feat(server): 缓存池装配与私密卷默认排除" \
  -m "在整卷唯一入口注入缓存装饰，覆盖配置卷/用户卷/secretdata/恢复卷；私密卷默认不缓存，secretdata 源卷按密文可缓存处理；presign 直传后失效。"
```

### 任务 13：同步写穿（tee 双写）与 `WriteIfAbsent`

**文件：**
- 创建：`pkg/volume/cache/cachedfs_write.go`
- 创建：`pkg/volume/cache/cachedfs_write_test.go`

- [ ] **步骤 1：编写失败的测试**

```go
func TestWriteFile_LocalFails_RemoteStillCompletes(t *testing.T) {
	t.Parallel()
	// 本地盘注入 ENOSPC；inner 必须收到完整内容；返回值 nil；无缓存条目
}

func TestWriteFile_NoFallbackAfterConsumed(t *testing.T) {
	t.Parallel()
	// inner 返回错误且本地未完整 ⇒ 返回错误，不得把已消费 reader 再交给 inner
}

func TestWriteIfAbsent_Unsupported_DoesNotConsumeReader(t *testing.T) {
	t.Parallel()
	f := &probeReader{read: false}
	_, err := fs.WriteIfAbsent(ctx, "o/user/a", f, 3, 0)
	if !errors.Is(err, syncpkg.ErrUnsupported) { t.Fatal(err) }
	if f.read { t.Fatal("reader must not be consumed") }
}
```

- [ ] **步骤 2：运行测试验证失败**

运行：`go test -count=1 -race ./pkg/volume/cache/ -run 'TestWriteFile|TestWriteIfAbsent'`
预期：FAIL

- [ ] **步骤 3：实现 `cachedfs_write.go`**

- `WriteFile`：预检（策略/上限/`Reserve`）→ 容错 tee（本地错误只标记）→ `inner.WriteFile` 同时消费 →
  远端成功且本地完整 ⇒ fsync+rename+`clean`；远端失败且本地完整 ⇒ `local_only` + 入恢复队；否则返回错误。
- 已消费字节后**绝不**回退直传。
- `WriteIfAbsent`：先 `if _, ok := inner.(syncpkg.WriteIfAbsent); !ok { return false, syncpkg.ErrUnsupported }`，再 tee。
- `WriteFromStagedPath`：复制到缓存 + `inner`，成功后 `clean`。

- [ ] **步骤 4：运行测试**

运行：`go test -count=1 -race ./pkg/volume/cache/ -run 'TestWriteFile|TestWriteIfAbsent'`
预期：PASS

- [ ] **步骤 5：Commit**

```bash
git add pkg/volume/cache/cachedfs_write.go pkg/volume/cache/cachedfs_write_test.go
git commit -m "feat(cache): 同步写穿改为流水线双写" \
  -m "上传与本地落盘同时消费同一输入流，避免整文件二次拷贝；本地写失败不中断远端；WriteIfAbsent 先探测能力、未实现时不消费 reader。"
```

### 任务 14：`local_only` 补传与恢复

**文件：**
- 创建：`pkg/volume/cache/recover.go`
- 创建：`pkg/volume/cache/recover_test.go`
- 修改：`pkg/server/volume_cache_wiring.go`（注入 uploader）

- [ ] **步骤 1：编写失败的测试**

```go
func TestRecover_LocalOnlyUploadsViaCompleteChain(t *testing.T) {
	t.Parallel()
	var uploaded string
	mgr := cache.NewRecoverManager(pool, func(ctx context.Context, ref cache.EntryRef, path string) error {
		uploaded = ref.Path
		return nil
	})
	storeLocalOnly(pool, "o/user/a")
	n, err := mgr.Recover(ctx)
	if err != nil || n != 1 || uploaded != "o/user/a" { t.Fatalf("n=%d up=%q err=%v", n, uploaded, err) }
	if e, _ := pool.Lookup(ref); e.State != cache.StateClean { t.Fatal("should become clean") }
}
```

- [ ] **步骤 2：运行测试验证失败**

运行：`go test -count=1 -race ./pkg/volume/cache/ -run 'TestRecover'`
预期：FAIL

- [ ] **步骤 3：实现**

`RecoverManager` 提供 `Legacy() recovery.Legacy{Kind:"cache", Recover: mgr.Recover}`（在装配层注册，cache 包本身只定义 `Recover(ctx) (int,error)` 与 uploader 接口，不 import recovery）。
uploader 由装配层实现：`h.volSet.VolumeView(vol, ViewUser).WriteFile(...)`，保证 capacity/trusted/台账/sidecar 齐全。
幂等：上传前先远端 `Stat`；一致 ⇒ 直接 `clean`。

- [ ] **步骤 4：运行测试**

运行：`go test -count=1 -race ./pkg/volume/cache/ -run 'TestRecover'`
`go test -count=1 ./internal/archcheck/ -run 'TestRecovery'`
预期：PASS（`recovery_handlers.tsv` 登记 `cache`）

- [ ] **步骤 5：Commit**

```bash
git add pkg/volume/cache pkg/server/volume_cache_wiring.go internal/archcheck
git commit -m "feat(cache): local_only 补传与崩溃恢复" \
  -m "恢复注册到 pkg/recovery 唯一协调器；补传经完整装饰链（容量记账/可信 sidecar/台账），上传前远端 Stat 幂等去重。"
```

### 任务 15：`StagingProvider` 与 staging 收敛

**文件：**
- 创建：`pkg/sync/staging_provider.go`
- 创建：`pkg/volume/cache/staging.go`
- 修改：`pkg/volume/ext/baidupcs/*`、`pkg/files/chunked_store.go`（接入）
- 测试：`pkg/volume/cache/staging_test.go`

- [ ] **步骤 1：编写失败的测试**

```go
func TestStagingProvider_PathAndCommit(t *testing.T) {
	t.Parallel()
	sp := cache.NewStagingProvider(pool)
	p, err := sp.StagingPath(ctx, syncpkg.StagingRef{Owner: "o", Volume: "v", Path: "o/user/a"})
	if err != nil { t.Fatal(err) }
	if !strings.Contains(p, ".sproxy-staging.") || !strings.HasSuffix(p, ".tmp") { t.Fatalf("p=%q", p) }
	...
}
```

- [ ] **步骤 2：运行测试失败**

运行：`go test -count=1 -race ./pkg/volume/cache/ -run 'TestStagingProvider'`
预期：FAIL

- [ ] **步骤 3：实现**

`pkg/sync/staging_provider.go`：接口声明（`StagingRef`/`StagingProvider`，含 `StagingPath/CommitStaging/AbortStaging`）；`pkg/volume/cache` 用类型别名导出，消费方统一引用 `pkg/sync`。
`pkg/volume/cache/staging.go`：实现，路径 `<storage>/.sproxy-staging/<rel>.<nonce>.tmp`。
baidupcs 与 chunked upload 在未配置本地目录时优先取 `StagingProvider`；未开缓存卷回退现状。

> **实施订正（2026-11-28，实现时落定）**：
> 1. 分块上传的 complete 转存**不**落 provider 目录，也**不**经 ctx 透传路径——改为对写面
>    断言 `sync.StagedPathReuse` 并调 `WriteFromStagedPath`（可信卷据此生成 sidecar、secretdata
>    据此加密；ctx 会被内层原样继承，把明文误当 sidecar/密文内容）。
> 2. 分块上传的**在途整文件**仍落默认卷租户（其删除安全闸门依赖 `.inflight-*` 形态 + 租户根
>    相对解析），未接入 provider。
> 3. **推迟（未覆盖，勿当作已完成）**：cloud 转存、备份、归档转存、分块在途文件均仍用各自
>    既有本地临时目录；接入需与各自的重试/续传/清理语义一并设计。

- [ ] **步骤 4：运行测试**

运行：`go test -count=1 -race ./pkg/volume/cache/ ./pkg/volume/ext/baidupcs/ ./pkg/files/`
预期：PASS

- [ ] **步骤 5：Commit**

```bash
git add pkg/sync/staging_provider.go pkg/volume/cache pkg/volume/ext/baidupcs pkg/files
git commit -m "feat(staging): 本地中间态统一到缓存池" \
  -m "新增 StagingProvider 可选能力；缓存写穿、baidupcs 上传与分块上传共用同一本地中间目录，中间文件带特殊后缀，完整文件名转正后才出现。"
```

---

## 阶段 S4：secretdata 收敛

### 任务 16：删除 span/stage 磁盘层并接入池

**文件：**
- 修改：`pkg/volume/secretdata/secretdata.go`、`stage_downloader.go`、`erasure.go`
- 删除：`pkg/volume/secretdata/span_disk_cache.go` 及其测试
- 修改：`cmd/sproxy/secret_register.go`（配置映射）
- 测试：`pkg/volume/secretdata/*_test.go`（既有）

- [ ] **步骤 1：基线基准（前置门槛）**

运行：`go test -count=1 -run '^$' -bench 'BenchmarkStage|BenchmarkSpan' ./pkg/volume/secretdata/`
记录现有 span/stage 磁盘缓存的命中率/远端字节基线；另写 `BenchmarkCachedSource` 用新池对同一负载测量。**新方案命中率或远端字节不劣于基线才允许删除。**（数据落在计划执行记录里，不写入仓库真实数据）

- [ ] **步骤 2：编写失败测试（行为锁定）**

```go
func TestStageRead_UsesPoolWhenConfigured(t *testing.T) {
	t.Parallel()
	// 注入 fake pool，断言窗口读先查 pool.Lookup，miss 后 Commit
}
```

- [ ] **步骤 3：改造实现**

- `SecretdataFS` Options 增加 `CachePool *cache.Pool`（与 `SpanCacheDir` 互斥；后者非空时映射到池并在启动迁移/清理）。
- `readChunkRangeBySegments` 移除 `spanDiskCache`/`stageDL` 磁盘分支；窗口读走 `cache.Pool` 的 Part 条目；内存 `windowBlobCache`、`lookAheadTracker` 保留。
- 删除 `span_disk_cache.go`、`stage_downloader.go` 的磁盘落盘/清扫函数。
- `cmd/sproxy/secret_register.go`：`span_cache_dir/span_cache_bytes` 映射到池配置；未配置则用默认池（若存在）。

- [ ] **步骤 4：运行回归**

运行：`go test -count=1 -race ./pkg/volume/secretdata/ ./pkg/cryptox/... ./cmd/sproxy/`
预期：PASS；再跑一次基准与基线对比。

- [ ] **步骤 5：Commit**

```bash
git add pkg/volume/secretdata cmd/sproxy
git commit -m "refactor(secretdata): 磁盘缓存收敛到缓存池" \
  -m "删除 span/stage 两套自有磁盘缓存，窗口/跨度条目统一由 pkg/volume/cache 管理；保留进程内明文/密文 L1 与前瞻调度；旧 span_cache_dir 配置自动映射到池。"
```

---

## 阶段 S5：观测、UI 与文档

### 任务 17：指标与 API

**文件：**
- 修改：`pkg/server/metrics.go`（或对应注册点）
- 创建：`pkg/server/cache_api.go`
- 修改：`pkg/server/routes_files.go`（注册路由）
- 测试：`pkg/server/cache_api_test.go`

- [ ] **步骤 1：编写失败的测试**

```go
func TestCachePoolsAPI_ReportsStorageUsage(t *testing.T) {
	t.Parallel()
	// GET /api/cache/pools ⇒ 200，含 pool/storages/used/entries
}

func TestCachePurge_RejectsWhenLocalOnly(t *testing.T) {
	t.Parallel()
	// 存在 local_only ⇒ 409 且 body 含 pending 数
}
```

- [ ] **步骤 2：运行测试失败**

运行：`go test -count=1 ./pkg/server/ -run 'TestCachePoolsAPI|TestCachePurge'`
预期：FAIL

- [ ] **步骤 3：实现**

- metrics：`sproxy_cache_hits_total/misses_total/bytes/evictions_total/entries/verify_mismatch_total/degraded_total/hit_latency`。
- `GET /api/cache/pools`、`GET /api/cache/volumes/{name}`、`POST /api/cache/purge`；经 `router.Routes()` 注册，响应 `internal/httpjson`。
- `purge`：`force=false` 且存在 `local_only` ⇒ 409 + pending 数。

- [ ] **步骤 4：运行测试**

运行：`go test -count=1 -race ./pkg/server/ -run 'TestCache'`
预期：PASS；`go test ./internal/archcheck/`（R38/R54/R55）通过

- [ ] **步骤 5：Commit**

```bash
git add pkg/server
git commit -m "feat(cache): 指标与池运维 API" \
  -m "暴露命中率、用量、淘汰与核对失败指标；提供池状态查询与按卷清空，local_only 未补传时默认拒绝清空。"
```

### 任务 18：Web UI

**文件：**
- 修改：`web/static/vol-manage-format.js`、`user-volumes.js`、`v2/*`（卷配置卡片）
- 创建：`web/static/cache-pools.js`、`web/static/cache-pools.test.js`
- 修改：`web/e2e/*`（卷缓存开关与清空确认）
- 修改：`Makefile`（`web-test` 登记新 JS）

- [ ] **步骤 1：编写失败的 `node --test`**

```js
import test from 'node:test';
import assert from 'node:assert/strict';
import { formatCacheUsage } from './cache-pools.js';

test('formatCacheUsage renders bytes and hit rate', () => {
  assert.equal(formatCacheUsage({ used: 1024, max: 4096, hits: 4, misses: 4 }), '1.0 KiB / 4.0 KiB · 50.0%');
});
```

- [ ] **步骤 2：运行验证失败**

运行：`node --test web/static/cache-pools.test.js`
预期：FAIL

- [ ] **步骤 3：实现**

卷配置卡片「本地缓存」段（开关/池/占用/命中率/待补传/清空）；池管理页；清空二次确认；`PATCH` 不新增，走 `PUT /api/volumes/{name}/settings/cache`。

- [ ] **步骤 4：运行**

运行：`make web-test`（或 `node --test web/static/*.test.js`）
预期：PASS；Playwright e2e 通过（`make test-e2e` 或 `web/e2e` 对应套件）

- [ ] **步骤 5：Commit**

```bash
git add web/static web/e2e Makefile
git commit -m "feat(ui): 远程卷本地缓存配置与池管理" \
  -m "每个支持缓存的远程卷提供开关/池选择/占用与命中率展示、带确认的清空；新增缓存池水位与条目统计页。"
```

### 任务 19：权威文档收敛

**文件：**
- 修改：`docs/config.md`（`cache_pools`、`extra.cache`、重启/动态开关语义）
- 修改：`docs/architecture.md`（装饰链位置、缓存层职责）
- 修改：`docs/secret-volume.md`（span/stage 迁移说明）
- 修改：`docs/api.md`（新 API）
- 修改：`docs/gates.md`（R26 白名单与 R27 不新增的说明）
- 修改：`config.example.yaml`

- [ ] **步骤 1：逐文档改写并自检**

按 `.pi/skills/sproxy-docs-lifecycle/SKILL.md`，把设计结论收敛进权威文档；设计文档保留为历史设计（或按惯例归档），过程计划不留在 master。

**任务 15 移交的文档边界（必须一并写进 `docs/architecture.md` / `docs/config.md`）**：已开缓存卷上，
外层 `CachedFS` 写穿 tee 与内层 baidupcs 的 `StagingProvider` **各写一份完整中间文件到同一池**
（瞬时 2× 池占用与写放大）；缓存回填由外层 tee 负责，provider 只负责「未配置本地目录时不落
系统临时目录」。消除双写需 CachedFS 与 provider 复用同一 staging（未排期）⇒ 文档按现状描述
容量口径（瞬时峰值可能达条目大小的 2 倍）。另：cloud 转存/备份/归档转存/分块在途文件**未**接入
provider（仍用各自本地临时目录），勿在文档中宣称已全覆盖。

- [ ] **步骤 2：验证**

运行：`git grep -n "span_cache_dir\|cache_pools" docs/`
预期：文档描述与实现一致，无过期表述

- [ ] **步骤 3：Commit**

```bash
git add docs config.example.yaml
git commit -m "docs: 缓存卷能力收敛进权威文档" \
  -m "config/architecture/secret-volume/api/gates 同步缓存池配置、装配位置、secretdata 迁移与新 API；示例配置补齐。"
```

---

## 执行顺序与并行性

- **串行前置**：任务 0 → 1 → 2 → 3 → 4 → 5 → 6 → 7 → 8（内核链，彼此有类型依赖）。
- **S2**：任务 9 可与任务 10 并行（接口约定在任务 9 的 `FSDecorator` 签名）；任务 11 可并行；任务 12 依赖 9/10/11。
- **S3**：任务 13 依赖 10；任务 14 依赖 13 + 12；任务 15 依赖 6。
- **S4**：任务 16 依赖 10/13/14（前置基准门槛）。
- **S5**：任务 17/18 可并行，依赖 12/14；任务 19 最后。

## 自检结果

- 规格覆盖：§4 包位置（任务 0/2-10）、§4.2 装配（9/12）、§5 配置（11/12/18）、§6 布局（2/4）、§7 状态机（3/7/8/14）、§8 读写（10/13/15）、§9 staging（15）、§10 策略（5）、§11 淘汰（8）、§12 一致性（10/17）、§13 收敛（16）、§14 对照表（16 基准 + 各任务测试）、§15 观测（17/18）、§16 门禁（9/10/14/17）、§17 测试（贯穿）、§18 阶段（对应 S0-S5）。
- 审查重点 5 条均已分配测试任务（见上文表格）。
- 类型一致性：`EntryRef`/`Entry`/`State`/`Pool`/`CachedFS`/`StagingProvider` 在任务间命名一致；`SetFSDecorator` 仅任务 9 定义、12 使用。

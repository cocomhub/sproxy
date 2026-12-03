// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package meta 提供文件配套元数据（FileMeta）——可信卷（Trusted Volume）核心：
// 卷提供文件 meta 接口后成为可信卷，上传/下载按总哈希 + 分块哈希逐分片校验。
//
// FileMeta 是**明文通用版**元数据（隐藏、占配额），字段与加密卷 shardseal.Meta
// 对齐（校验/分块/扩展/版本），可互转。Extra 用 map[string]any（用户裁定：都是 JSON
// 序列化，[]byte 无优势且无法存 int/string 等结构化扩展信息）。
package meta

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/cocomhub/sproxy/pkg/volume"
)

// metaVersion 是 FileMeta 结构版本。
const metaVersion = 1

// maxMetaSidecarBytes 是 meta sidecar 读取上限（64MiB——合理 FileMeta 远小于此，
// 防被注入超大 JSON 的 OOM DoS；超限视为 meta 缺失 → 读侧不校验）。供 trusted 装饰器与
// 装配层下载校验（filesMetaPolicy.VerifyDownload）复用同一防护口径。
const maxMetaSidecarBytes = 64 << 20

// maxMetaChunkJSONBytes 是单条 ChunkMeta 序列化后的保守字节上界（含 index/offset/size
// 数字 + sha256(64hex) + md5(32hex) + JSON 字段名/分隔符）。
// 用于使 maxMetaChunks 与 maxMetaSidecarBytes **自洽**——否则合法 meta（块数 ≤ 上限）
// 仍可能超过读取上限 → 读路径静默降级为不校验（P3 对抗评审）。
const maxMetaChunkJSONBytes = 192

// maxMetaChunks 是 FileMeta 分块数上限（防恶意/损坏 meta 的 O(n) 内存 DoS），
// 与 maxMetaSidecarBytes 自洽：合法 meta 必落在读取上限内。
const maxMetaChunks = maxMetaSidecarBytes / maxMetaChunkJSONBytes

// ChunkMeta 是单个分块的校验元信息（偏移 + 大小 + sha256 + md5 双算法）。
type ChunkMeta struct {
	Index  int    `json:"index"`
	Offset int64  `json:"offset"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
	MD5    string `json:"md5,omitempty"`
}

// FileMeta 是文件的配套元数据（隐藏、占配额）。字段与 shardseal.Meta 对齐
// （Original/Chunk/Extra/版本），去加密专属字段，供普通本地卷/外部卷使用。
type FileMeta struct {
	Version     int            `json:"version"`
	Size        int64          `json:"size"`
	TotalSHA256 string         `json:"total_sha256"`
	TotalMD5    string         `json:"total_md5,omitempty"`
	ChunkSize   int64          `json:"chunk_size"`
	Chunks      []ChunkMeta    `json:"chunks"`
	Name        string         `json:"name,omitempty"` // 裸 basename
	MTime       string         `json:"mtime,omitempty"`
	CTime       string         `json:"ctime,omitempty"` // 创建时间
	MediaType   string         `json:"media_type,omitempty"`
	Extra       map[string]any `json:"extra,omitempty"` // 自定义扩展信息（创建人/email/校验信息等任意数据）
	// Tags 是用户标签（2026-12 用户裁定：tags 与 meta 同源，不再单独存 `.tags` 文件）。
	//
	// 为什么并入 meta：标签与 meta 都是「与文件强关联、按 rel 键存储、随文件移动/删除」的
	// 数据。分成两个文件时，rename/delete/回收站清空必须**两处同步**（实测漏过 3 次），
	// 且用户无法从"副本有标签但无历史"推断出一致语义。并入后：一次原子写、一次删除、
	// 一次改名。
	//
	// 与 Extra 的分工：Extra 是**白名单化的自定义字段**（受 max_file_meta_bytes 约束、
	// 有 A/B/C 档语义）；Tags 是**一等公民**（有独立校验/上限/API），故单独成字段而非塞进 Extra。
	Tags        []string `json:"tags,omitempty"`
	BaseVersion int64    `json:"base_version,omitempty"`
	// Signature 是预留字段（当前不写/不校验，A-MAJOR 如实降级）：完整 meta HMAC 需要
	// 服务级签名密钥 + 全部写路径签名 + 读路径恒时校验。当前信任根由「meta 桶用户
	// 不可达」+「写路径独占约束」提供（转存/上传侧构造，无用户侧旁路）。启用前不得
	// 依赖该字段做防篡改（读路径不校验）。
	Signature string `json:"signature,omitempty"`
}

// Validate 校验 meta 字段完备性（fail-closed：残缺即不可信）。
// 校验依据与 shardseal.validateMeta 对齐：Version/Size/TotalSHA256/分块非空/分块
// 覆盖 [0, Size) 连续无空洞。**零字节文件**（Size==0）无分块（空文件天然无 chunk），
// 放行——只要求总哈希非空（空文件 sha256 恒 e3b0c442...，校验可用）。
// A-MAJOR-1 加固：Size==0 但 Chunks 非空（size 声明失真产物）→ 拒绝（不短路放行，
// 否则失真 meta 落盘且 FixSizeFromChunks 不触发）。
func Validate(m *FileMeta) error {
	if err := validateHeader(m); err != nil {
		return err
	}
	if m.Size == 0 {
		if len(m.Chunks) > 0 {
			return fmt.Errorf("meta: Size==0 但分块非空（size 声明失真，须按实写修正）")
		}
		return nil // 零字节文件：无分块合法（A-CRITICAL 修复——装饰器写 0 字节不再失败）
	}
	return validateChunkCoverage(m)
}

// FixSizeFromChunks 把 FileMeta.Size 重设为分块覆盖和（m1 修复：流式计算 size 声明失真
// 时，分块哈希是实写内容的真实累计，唯一可能错的字段是 Size——调用方 Content-Length
// 撒谎/传输截断时按实写自愈，产出正确 meta 而非报错留半途文件）。返回 ok=false =
// 无分块（零字节，无需修正）。
func FixSizeFromChunks(m *FileMeta) bool {
	if len(m.Chunks) == 0 {
		return false
	}
	var sum int64
	for _, c := range m.Chunks {
		sum += c.Size
	}
	m.Size = sum
	return true
}

// validateHeader 校验 meta 头部字段（nil/版本/size/总哈希/分块大小/非空分块）。
func validateHeader(m *FileMeta) error {
	if m == nil {
		return fmt.Errorf("meta: FileMeta 为 nil")
	}
	if m.Version != metaVersion {
		return fmt.Errorf("meta: 未知版本 %d", m.Version)
	}
	if m.Size < 0 {
		return fmt.Errorf("meta: size 非法 %d", m.Size)
	}
	if m.TotalSHA256 == "" {
		return fmt.Errorf("meta: 整文件 SHA-256 缺失（完整性校验不可用，fail-closed）")
	}
	if m.ChunkSize <= 0 {
		return fmt.Errorf("meta: 分块大小非法 %d", m.ChunkSize)
	}
	// 分块数上限（防恶意/损坏 meta 的 O(n) 内存与 DoS；正常文件 32MiB 块下 1e6 块 = 32TiB）。
	if len(m.Chunks) > maxMetaChunks {
		return fmt.Errorf("meta: 分块数 %d 超上限 %d", len(m.Chunks), maxMetaChunks)
	}
	return nil
}

// validateChunkCoverage 校验分块连续覆盖 [0, Size)：首块 Offset=0、逐块相接、
// 末块覆盖到 Size；逐块 index/offset/size/sha256 完备。
func validateChunkCoverage(m *FileMeta) error {
	cur := int64(0)
	for i, c := range m.Chunks {
		if c.Index != i {
			return fmt.Errorf("meta: 分块 %d index %d 不连续", i, c.Index)
		}
		if c.Offset != cur {
			return fmt.Errorf("meta: 分块 %d 偏移 %d，期望 %d（不连续）", i, c.Offset, cur)
		}
		if c.Size <= 0 {
			return fmt.Errorf("meta: 分块 %d 大小非法 %d", i, c.Size)
		}
		if c.SHA256 == "" {
			return fmt.Errorf("meta: 分块 %d 缺失 SHA-256", i)
		}
		// 累加溢出防御：分块覆盖和不得超过 Size（否则 cur 回绕可能使后续 offset 判定失真）。
		if c.Size > m.Size-cur {
			return fmt.Errorf("meta: 分块 %d 覆盖和超出 Size %d", i, m.Size)
		}
		cur += c.Size
	}
	if cur != m.Size {
		return fmt.Errorf("meta: 分块覆盖 [0,%d)，期望 [0,%d)", cur, m.Size)
	}
	return nil
}

// Marshal 序列化为 JSON（紧凑，供落盘/传输）。
// fail-closed：分块数超读侧上限（maxMetaChunks）时**拒绍序列化**——落盘后读侧 Validate
// 必拒（该文件永久读校验失败）；在写侧提前失败可让调用方走「不落 sidecar → 读侧不校验
// + 日志」，优于落一个必被拒的 sidecar。
func Marshal(m *FileMeta) ([]byte, error) {
	if m == nil {
		return nil, fmt.Errorf("meta: FileMeta 为 nil")
	}
	if len(m.Chunks) > maxMetaChunks {
		return nil, fmt.Errorf("meta: 分块数 %d 超上限 %d（拒绝序列化）", len(m.Chunks), maxMetaChunks)
	}
	return json.Marshal(m)
}

// Unmarshal 反序列化 + 校验（fail-closed）。
func Unmarshal(data []byte) (*FileMeta, error) {
	var m FileMeta
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("meta: 解析失败: %w", err)
	}
	if err := Validate(&m); err != nil {
		return nil, err
	}
	return &m, nil
}

// ChunkSizeForSize 按总文件大小返回分块大小（用户裁定：大文件分块大一点，6G 家常便饭）。
//
//	<16MiB           → 1MiB
//	16MiB ~ 256MiB   → 4MiB
//	256MiB ~ 1GiB    → 8MiB
//	1GiB ~ 4GiB      → 16MiB
//	≥4GiB            → 32MiB（6G ≈ 192 块，逐分片校验/流量成本可控）
func ChunkSizeForSize(size int64) int64 {
	const miB = 1 << 20
	switch {
	case size <= 0:
		// 未知大小（流式写，无 Content-Length）：**取最粗档 32MiB**。未知大小的流无法
		// 事后重分块（分块哈希已逐个累计），若取 1MiB，超过 maxMetaChunks×1MiB（约
		// 341GiB）的流会产出超 sidecar 上限的 meta → 读侧 Validate 必拒（永久降级）。
		// 32MiB 把该上限推到 ~11TiB，实际不可达；同时 Marshal 仍 fail-closed 兑底。
		return 32 * miB
	case size < 16*miB:
		return 1 * miB
	case size < 256*miB:
		return 4 * miB
	case size < 1<<30: // 1GiB
		return 8 * miB
	case size < 4<<30: // 4GiB
		return 16 * miB
	default:
		return 32 * miB
	}
}

// MinMetaChunkSize 是可信卷分块大小下界（1MiB）：配置极小 chunk_size（如 1B）时
// 大文件按 1B 分块会产生数百万 ChunkMeta（meta JSON GB 级 → 落盘爆配额/读侧 OOM）。
// 写侧（本地卷 filesMetaPolicy / 外部卷 trusted 装饰器）共用该下界。
const MinMetaChunkSize = 1 << 20

// MaxMetaChunkSize 是可信卷分块大小上界（32MiB）：配置过大 chunk_size（如 8GiB）时
// 钳到上界——否则逐分块校验退化为整文件级、且 Range/分块请求全不校验（静默安全降级，
// 与文档「自适应 1MiB~32MiB」口径一致；P3 对抗评审）。
const MaxMetaChunkSize = 32 << 20

// ResolveChunkSize 按配置值 + 文件大小解析分块大小：配置 <=0 → 按大小自适应
// （ChunkSizeForSize）；配置 < MinMetaChunkSize → 钳到下界；否则用配置值。
// 本地卷与外部卷装饰器共用同一口径（防两处实现漂移）。
func ResolveChunkSize(configured, size int64) int64 {
	cs := configured
	switch {
	case configured <= 0:
		cs = ChunkSizeForSize(size)
	case configured < MinMetaChunkSize:
		cs = MinMetaChunkSize
	case configured > MaxMetaChunkSize:
		cs = MaxMetaChunkSize
	}
	// P2（第 5 轮对抗评审）：分块数上界**自洽**——`maxMetaChunks` 只在读侧 Validate
	// 生效，而写侧按配置档位分块：配置 `chunk_size=1MiB` 时 >341GiB 文件会写出「显著但
	// 被读侧拒绝」的 sidecar → 该文件**永久静默零校验**（本地卷）或把已成功写盘的上传
	// 判为失败（外部卷）。此处上抬档位至满足分块数上限，保证合法写出的 meta 必可读。
	if size > 0 && cs > 0 {
		need := (size + int64(maxMetaChunks) - 1) / int64(maxMetaChunks)
		if need > cs {
			cs = min(need, MaxMetaChunkSize)
		}
	}
	return cs
}

// Provider 是 FS 的**自带 meta 提供能力**（用户裁定 2026-10-07：卷自身提供正确 meta
// 接口的无需 trusted 封装——如 secretdata 已有 shardseal.Meta 加密 meta，内含总
// sha256 + 分块 sha256，直接转换即完整 FileMeta）。实现者：secretdata 等封装卷。
// 使用方（trusted.Wrap）经类型断言探测：实现 Provider 的卷**不包装饰器**（交给卷
// 处理），未实现才兜底封装。
type Provider interface { // NOSONAR: S8196 — 能力接口（非 -er 角色命名），表达能力语义，设计保留
	// FileMeta 返回 rel 对应文件的完整 FileMeta（fail-closed：文件不存在/不可解析
	// 返回错误；卷自带 meta 缺失时也应能计算或明确错误）。
	FileMeta(ctx context.Context, rel string) (*FileMeta, error)
}

// metaSuffix 是 FileMeta sidecar 文件后缀。
const metaSuffix = ".meta"

// IsMetaName 判定文件名/路径是否为 FileMeta sidecar（`.meta` 后缀）。
// **预留**：当前无生产调用（隐藏过滤走 IsMetaPath 结构解析）；保留供显式识别 sidecar 名。
// 注：sidecar 已独立 meta 桶，user 桶内用户真实 `.meta` 文件合法可见——本判定仅供
// 显式识别 sidecar 名（如删除/移动联动），**不用于列表/搜索隐藏过滤**（隐藏过滤走
// IsMetaPath 结构解析，防误判用户目录）。
func IsMetaName(name string) bool {
	return strings.HasSuffix(name, metaSuffix)
}

// MetaPath 返回文件对应的 FileMeta sidecar 路径。
//
// **sidecar 移出 user/ 桶（用户裁定 2026-10-07）**：经 volume.RebucketTo 把键的
// user 桶段替换为 **meta 功能桶** `…/meta/<sub>.meta`——物理隔离，杜绝与用户真实
// `.meta` 文件名冲突。volume.BucketOf/RebucketTo 是**结构解析单一权威**（首段命中
// 桶 → 桶段=首段；共享卷 owner 前缀 → 桶段=次段），不靠字符串子串匹配——用户真实
// 目录 `user/dir/meta/x.bin`、`user/user/x.bin` 不会被误判（内层段是用户子目录）。
func MetaPath(rel string) string {
	if rebucketed, ok := volume.RebucketTo(rel, "meta"); ok {
		return rebucketed + metaSuffix
	}
	// 无桶段（调用方传用户相对路径而非 `<owner>/<bucket>/...` 键）：**fail-closed 落
	// meta 桶**（`meta/<rel>.meta`），绝不落用户可见目录。原实现回落 `rel + ".meta"`
	// （与用户真实 `x.meta` 同路径互盖、`IsMetaPath` 不过滤 → 同步引擎把 sidecar 当用户
	// 文件、下载侧按 `<owner>/meta/...` 又找不到 → 零校验）。
	// 语义：
	//   - 本地卷（FS 根 = 租户根）：`meta/<rel>.meta` 正是正确落点；
	//   - 共享/外部卷（键空间 `<owner>/...`）：桶段判为 meta → 业务层守卫拒绝写入
	//     （fail-closed，不产生错误键空间数据）；正确做法是装配点加前缀视图
	//     （`syncpkg.PrefixFS`，见 cmd/sproxy/baidupcs_sync.go）。
	return "meta/" + rel + metaSuffix
}

// MetaDirPath 返回路径 rel（目录）对应的 **sidecar 子树目录**（= MetaPath(rel) 去掉结尾
// “.meta”）：子条目的 sidecar 就落在这里，目录级 Rename/Move/Copy 需整棵子树迁移/复制。
//
//	MetaDirPath("dir")            = "meta/dir"
//	MetaDirPath("alice/user/dir") = "alice/meta/dir"
func MetaDirPath(rel string) string {
	return strings.TrimSuffix(MetaPath(rel), metaSuffix)
}

// IsMetaPath 判定路径是否落在 meta 桶（sidecar 或 meta 桶目录，隐藏过滤用）。
// 结构解析（volume.BucketOf）而非后缀/子串匹配：sidecar 独立桶后，用户真实 `*.meta`
// 文件在 user 桶合法可见（不再误隐藏）；仅 meta 桶路径（桶段=="meta"）隐藏。
func IsMetaPath(p string) bool {
	bucket, _, ok := volume.BucketOf(p)
	return ok && bucket == "meta"
}

// nowRFC3339 供 CTime/MTime 使用（测试可注入可变时钟）。
var nowRFC3339 = func() string { return time.Now().UTC().Format(time.RFC3339) }

// sanitizeName 取裸 basename（去路径分隔符，防 meta.Name 注入）。
func sanitizeName(name string) string {
	name = strings.ReplaceAll(name, "\\", "/")
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	return name
}

// FromFile 计算本地文件的完整 FileMeta（双算法整文件 + 分块）。
// **预留**：当前无生产调用（写侧从流计算、本地卷经 filesMetaPolicy.computeMeta）；
// 保留供离线/工具场景。
// chunkSize <= 0 时按 ChunkSizeForSize 自适应。mtime/ctime 取自文件 stat。
func FromFile(path string, chunkSize int64, extra map[string]any) (*FileMeta, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("meta: 打开 %s: %w", path, err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("meta: stat %s: %w", path, err)
	}
	c, err := NewCalculator(fi.Size(), chunkSize)
	if err != nil {
		return nil, err
	}
	// 分块读取：按 chunkSize 分段读，逐块累计 sha256/md5（一次性两遍哈希齐算）。
	if _, err := c.ReadFrom(f); err != nil {
		return nil, fmt.Errorf("meta: 计算 %s: %w", path, err)
	}
	m := c.Finish()
	m.Name = sanitizeName(fi.Name())
	m.MTime = fi.ModTime().UTC().Format(time.RFC3339)
	m.CTime = nowRFC3339()
	m.Extra = extra
	return m, nil
}

// MaxMetaSidecarBytes 是 meta sidecar 读取上限（64MiB——合理 FileMeta 远小于此，
// 防被注入超大 JSON 的 OOM DoS；超限视为 meta 缺失 → 读侧不校验）。
// 供 trusted 装饰器与装配层下载校验（filesMetaPolicy.VerifyDownload）复用同一防护口径。
func MaxMetaSidecarBytes() int64 { return maxMetaSidecarBytes }

// MaxMetaChunks 是 FileMeta 分块数上限（供写侧 ResolveChunkSize 保证「写出即可读」）。
func MaxMetaChunks() int { return maxMetaChunks }

// NewSingleChunk 构造「内容已在位、只有整文件 SHA-256」的 FileMeta（presign 直传用）。
// 分块退化为一个覆盖 [0,Size) 的块；读侧仍可做整文件流式校验，但不提供细粒度分块
// 定位（直传服务端未读取内容，无法产出每块哈希）。size==0 时无分块（合法空文件）。
func NewSingleChunk(size int64, totalSHA256, mtime, ctime string, extra map[string]any) *FileMeta {
	chunkSize := int64(1)
	fm := &FileMeta{
		Version: metaVersion, Size: size, TotalSHA256: totalSHA256,
		ChunkSize: chunkSize, MTime: mtime, CTime: ctime, Extra: extra,
	}
	if size > 0 {
		fm.ChunkSize = size
		fm.Chunks = []ChunkMeta{{Index: 0, Offset: 0, Size: size, SHA256: totalSHA256}}
	}
	return fm
}

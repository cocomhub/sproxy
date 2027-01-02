// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// extra.go 定义随上传写入 .meta sidecar 的自定义元数据（Extra）schema 与校验。
//
// 设计（用户裁定 2026-10-24）：上传/补录时把「站点元数据 + 溯源信息」写入
// FileMeta.Extra（已有扩展字段）。本包是**字段白名单 + 类型 + 长度**的单一事实源，
// 防任意键注入（安全）、防超大对象（完整性）、保证可检索（稳定键）。
//
// 字段分档：
//
//	A（内容）：code/maker/maker_slug/label/series/actress/genres/director/release_date/
//	           title_ja/title_cn/page_url/site
//	B（溯源）：origin_name/source/share_url/share_id/share_file_name/
//	           share_file_id/share_hash/downloaded_at/mirror_urls/nfo_ref
//	C（可选）：duration_sec/resolution/uncensored/has_cn_sub/subtitle_files
package meta

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// DefaultMaxExtraBytes 是 Extra 序列化后的默认大小上限（10 MiB）。
//
// 用户裁定（2026-11-10）：自定义扩展支持嵌套结构，不再限制深度/键数，只限制
// **完整 JSON 序列化后**的大小；服务端可经 max_file_meta_bytes 覆盖本默认值。
const DefaultMaxExtraBytes = 10 << 20

// CustomKeyPrefix 是「客户端自定义扩展字段」的键前缀。
//
// 设计（用户裁定 2026-10-26）：除固定白名单（A/B/C 档，跨站点通用语义）外，客户端/站点
// 可能需要携带自身特有字段（新站点元数据、实验字段等）。若每次新增都要改服务端白名单，
// 会形成「客户端扩展 → 服务端发版」的强耦合。约定：**以 `x_` 前缀的键视为自定义扩展**——
//   - 不做键白名单校验（任意键名），但仍受可 JSON 序列化 + 总大小约束（防注入与膨胀）；
//   - 允许任意 JSON 可序列化的嵌套结构（map/array/标量），不再限制深度/键数；
//   - 键名限 `x_` + [a-z0-9_]（≤64 字符）；完整序列化大小受 ValidateExtraLimit 限制。
//
// 与服务端白名单字段并存：白名单字段走严格语义校验，`x_` 字段走通用约束。
const CustomKeyPrefix = "x_"

// FieldSpec 描述一个字段的类型与约束。
type FieldSpec struct {
	Type     string   // string | []string | int64 | bool
	MaxLen   int      // string/数组元素最大长度
	Optional bool     // 是否必填（当前全部可选）
	Allowed  []string // string 枚举（空 = 任意）
}

// spec 是字段白名单（键 → 规格）。新增字段须在此登记（唯一事实源）。
var spec = map[string]FieldSpec{
	// A 档：内容元数据
	"code":         {Type: "string", MaxLen: 1024},
	"maker":        {Type: "string", MaxLen: 1024},
	"maker_slug":   {Type: "string", MaxLen: 1024},
	"label":        {Type: "string", MaxLen: 1024},
	"series":       {Type: "string", MaxLen: 1024},
	"actress":      {Type: "[]string", MaxLen: 1024},
	"genres":       {Type: "[]string", MaxLen: 1024},
	"director":     {Type: "string", MaxLen: 1024},
	"release_date": {Type: "string", MaxLen: 1024},
	"title_ja":     {Type: "string", MaxLen: 1024},
	"title_cn":     {Type: "string", MaxLen: 1024},
	"page_url":     {Type: "string", MaxLen: 1024},
	"site":         {Type: "string", MaxLen: 1024}, // 站点名（如视频站/网盘站），自由字符串
	// B 档：溯源
	"origin_name": {Type: "string", MaxLen: 1024},
	// transfer = 云端下载转存产物（服务端自动写入；此前未登记 ⇒ 写入值落在枚举外，
	// 一旦该路径改为经 ValidateExtra 校验会整批拒写）。用户裁定 2026-10-28。
	// manual_upload = 人工下载后上传的归档（内容与分享一致、由人工搬运到这里；与
	// transfer 区分「服务端自动转存」与「人工上传」，便于审计/来源统计）。2026-10-28。
	"source":          {Type: "string", MaxLen: 1024, Allowed: []string{"cloud_share", "http_direct", "hls", "local_upload", "manual_upload", "transfer"}},
	"share_url":       {Type: "string", MaxLen: 1024}, // 分享链接（网盘/中转等，不绑定厂商）
	"share_id":        {Type: "string", MaxLen: 1024},
	"share_file_name": {Type: "string", MaxLen: 1024}, // 分享内目标文件名
	"share_file_id":   {Type: "string", MaxLen: 1024},
	"share_hash":      {Type: "string", MaxLen: 1024}, // 分享内文件哈希
	"downloaded_at":   {Type: "string", MaxLen: 1024},
	// 转存来源链接 + 转存完成时刻（服务端 buildTransferSourceMeta 写入；登记以支持客户端
	// 按源 1:1 补录/迁移——否则跨租户搬迁/灾后重建会丢这两个字段）。2026-10-28。
	"source_url":     {Type: "string", MaxLen: 1024},
	"transferred_at": {Type: "string", MaxLen: 1024},
	// 转存来源/完整性字段（服务端 transfer 路径写入；登记以支持客户端补录/修复与统一校验）。
	"etag":                     {Type: "string", MaxLen: 1024},
	"checksum":                 {Type: "string", MaxLen: 1024},
	"checksum_algorithm":       {Type: "string", MaxLen: 1024},
	"authority_hash":           {Type: "string", MaxLen: 1024},
	"authority_hash_algorithm": {Type: "string", MaxLen: 1024},
	"mirror_urls":              {Type: "[]string", MaxLen: 1024},
	"nfo_ref":                  {Type: "string", MaxLen: 1024},
	// C 档：可选
	"duration_sec":   {Type: "int64"},
	"resolution":     {Type: "string", MaxLen: 1024, Allowed: []string{"480p", "720p", "1080p", "4k"}},
	"uncensored":     {Type: "bool"},
	"has_cn_sub":     {Type: "bool"},
	"subtitle_files": {Type: "[]string", MaxLen: 1024},
	// tags 是用户标签（2026-12-10 统一存入 Extra：与原生 meta 卷同形态，消除
	// FileMeta.Tags / Extra["tags"] 双份存储）。元素规则同打标接口：1-32 字符。
	"tags": {Type: "[]string", MaxLen: 32},
}

// ValidateExtra 校验 Extra 对象（使用默认大小上限）。
// 返回错误即拒绝写入（fail-closed：不合法不落 meta）。
func ValidateExtra(extra map[string]any) error {
	return ValidateExtraLimit(extra, DefaultMaxExtraBytes)
}

// ValidateExtraLimit 校验 Extra 对象：键白名单（+ `x_` 自定义扩展）+ 类型 + 长度 +
// **完整 JSON 序列化后的总大小上限**（maxBytes）。
//
// 自定义扩展（x_ 前缀）允许任意可 JSON 序列化的嵌套结构（map/array/标量），不再做
// 深度/键数限制；安全边界由 maxBytes 与键名规则共同保证。maxBytes <= 0 时使用
// DefaultMaxExtraBytes。
func ValidateExtraLimit(extra map[string]any, maxBytes int64) error {
	if len(extra) == 0 {
		return nil
	}
	if maxBytes <= 0 {
		maxBytes = DefaultMaxExtraBytes
	}
	b, err := json.Marshal(extra)
	if err != nil {
		return fmt.Errorf("meta: extra 序列化失败: %w", err)
	}
	if int64(len(b)) > maxBytes {
		return fmt.Errorf("meta: extra 超上限 %d B（实际 %d）", maxBytes, len(b))
	}
	for k, v := range extra {
		if err := validateOneKey(k, v); err != nil {
			return err
		}
	}
	return nil
}

// validateOneKey 校验单个 extra 键：自定义扩展（x_ 前缀）或白名单字段。
func validateOneKey(k string, v any) error {
	if strings.HasPrefix(k, CustomKeyPrefix) {
		// 客户端自定义扩展：键名限 `x_` + [a-z0-9_]；值可为任意可 JSON 序列化的嵌套结构。
		if !isCustomKey(k) {
			return fmt.Errorf("meta: extra 自定义键 %q 非法（须 x_ 前缀 + 小写字母数字下划线，≤64 字符）", k)
		}
		// 自定义扩展：值已随整个 Extra 通过 json.Marshal 校验（可序列化），
		// 总大小由 ValidateExtraLimit 控制；此处只校验键名命名空间。
		return nil
	}
	fs, ok := spec[k]
	if !ok {
		return fmt.Errorf("meta: extra 未知字段 %q（白名单外；自定义扩展请用 %s 前缀）", k, CustomKeyPrefix)
	}
	return validateField(k, v, fs)
}

// isCustomKey 校验自定义扩展键名（x_ 前缀 + [a-z0-9_]，≤64）。
func isCustomKey(k string) bool {
	if !strings.HasPrefix(k, CustomKeyPrefix) || len(k) > 64 || len(k) == len(CustomKeyPrefix) {
		return false
	}
	for _, r := range k[len(CustomKeyPrefix):] {
		if !isCustomKeyChar(r) {
			return false
		}
	}
	return true
}

// isCustomKeyChar 判断字符是否允许出现在自定义扩展键名中（小写字母/数字/下划线）。
func isCustomKeyChar(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_'
}

// tagPattern 与打标接口（pkg/files/tags.go）同一规则：1-32 字符，仅字母/数字/下划线/
// 中划线/Unicode 字母。放在本包作为单一规则副本（meta 不可反向依赖 pkg/files）。
var tagPattern = regexp.MustCompile(`^[A-Za-z0-9_\pL-]{1,32}$`)

// maxTagsPerFile 与打标接口一致：每文件最多 20 个标签。
const maxTagsPerFile = 20

// validateField 校验单字段类型/长度/枚举。
func validateField(k string, v any, fs FieldSpec) error {
	if k == TagsExtraKey {
		return validateTagsField(k, v)
	}
	switch fs.Type {
	case "string":
		return validateStringField(k, v, fs)
	case "[]string":
		return validateStringSliceField(k, v, fs)
	case "int64":
		if !isNumber(v) {
			return fmt.Errorf("meta: extra 字段 %q 应为数字", k)
		}
	case "bool":
		if _, ok := v.(bool); !ok {
			return fmt.Errorf("meta: extra 字段 %q 应为 bool", k)
		}
	default:
		return fmt.Errorf("meta: extra 未支持类型 %q", fs.Type)
	}
	return nil
}

// validateTagsField 校验 extra.tags（白名单字段中的特殊规则）：数组元素必须为
// 字符串、最多 20 个、逐个匹配标签正则（按字符而非字节计长，允许 32 个中文标签）。
func validateTagsField(k string, v any) error {
	var items []any
	switch t := v.(type) {
	case []string:
		items = make([]any, len(t))
		for i, s := range t {
			items[i] = s
		}
	case []any:
		items = t
	default:
		return fmt.Errorf("meta: extra 字段 %q 应为 []string", k)
	}
	if len(items) > maxTagsPerFile {
		return fmt.Errorf("meta: extra 字段 %q 标签数量超限 %d（上限 %d）", k, len(items), maxTagsPerFile)
	}
	for _, item := range items {
		s, ok := item.(string)
		if !ok {
			return fmt.Errorf("meta: extra 字段 %q 数组元素应为 string", k)
		}
		if !tagPattern.MatchString(s) {
			return fmt.Errorf("meta: extra 字段 %q 标签 %q 非法（仅字母/数字/下划线/中划线/Unicode 字母，长度 1-32）", k, s)
		}
	}
	return nil
}

// validateStringField 校验 string 字段（长度 + 枚举）。
func validateStringField(k string, v any, fs FieldSpec) error {
	s, ok := v.(string)
	if !ok {
		return fmt.Errorf("meta: extra 字段 %q 应为 string", k)
	}
	if len(s) > fs.MaxLen {
		return fmt.Errorf("meta: extra 字段 %q 超长 %d（上限 %d）", k, len(s), fs.MaxLen)
	}
	if len(fs.Allowed) > 0 && !contains(fs.Allowed, s) {
		return fmt.Errorf("meta: extra 字段 %q 值 %q 不在枚举内", k, s)
	}
	return nil
}

// validateStringSliceField 校验 []string 字段（元素长度；兼容 JSON 反序列化 []any）。
func validateStringSliceField(k string, v any, fs FieldSpec) error {
	switch t := v.(type) {
	case []string:
		return checkElems(k, t, fs.MaxLen)
	case []any:
		for _, item := range t {
			s, ok := item.(string)
			if !ok {
				return fmt.Errorf("meta: extra 字段 %q 数组元素应为 string", k)
			}
			if len(s) > fs.MaxLen {
				return fmt.Errorf("meta: extra 字段 %q 元素超长 %d（上限 %d）", k, len(s), fs.MaxLen)
			}
		}
		return nil
	default:
		return fmt.Errorf("meta: extra 字段 %q 应为 []string", k)
	}
}

// checkElems 校验 []string 元素长度。
func checkElems(k string, arr []string, maxLen int) error {
	for _, s := range arr {
		if len(s) > maxLen {
			return fmt.Errorf("meta: extra 字段 %q 元素超长 %d（上限 %d）", k, len(s), maxLen)
		}
	}
	return nil
}

// isNumber 判断是否 JSON 数字（float64）或整型。
func isNumber(v any) bool {
	switch v.(type) {
	case float64, int, int64:
		return true
	}
	return false
}

func contains(list []string, s string) bool {
	return slices.Contains(list, s)
}

// Trim 对字符串字段做 trim + 去空（避免空白键污染 meta）。
func TrimExtra(extra map[string]any) map[string]any {
	out := make(map[string]any, len(extra))
	for k, v := range extra {
		switch t := v.(type) {
		case string:
			if s := strings.TrimSpace(t); s != "" {
				out[k] = s
			}
		default:
			out[k] = v
		}
	}
	return out
}

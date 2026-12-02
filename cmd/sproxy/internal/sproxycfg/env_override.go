// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// env_override.go 实现「环境变量 > 配置文件」的覆盖（`docs/config.md` 声明的配置优先级）。
//
// 为什么不能只靠 viper 的 `AutomaticEnv`（2026-12-02 实测）：
//
// `AutomaticEnv` 只在**某个键被查询**时才去读环境变量，而「键会被查询」的前提是它进了
// `AllKeys()`——`AllKeys()` 只汇总 override / pflag / env 注册表 / 配置文件 / default。
// 于是：
//   - `addr` / `storage_root` 能认 env，只因为 root.go 对它们调过 `BindPFlag`；
//   - 其余 277 个标量配置项**全部静默失效**（`SPROXY_METRICS_TOKEN` / `SPROXY_HUB_ENABLED` /
//     `SPROXY_LOGGING_LEVEL` … 实测全为默认值）；
//   - 嵌套键的真实 env 名还带点（`SPROXY_TLS.ENABLED`），shell 根本无法设置。
//
// 本文件的方案：**不做 viper 层的键注册**（`BindEnv` 会把键塞进 `AllSettings`，nil 值参与
// 解码会污染 `Default()` 合成出来的集合字段），改为在 `Unmarshal` 之后做一次**独立的 env
// 覆盖**：
//
//  1. 反射遍历 Config 的标量叶子字段，得到「点分路径 → 类型」；
//  2. 对每个路径查 `SPROXY_<PATH_UPPER_SNAKE>`；
//  3. 命中的值组装成**嵌套 map**，交给 mapstructure 解码（复用与 viper 同一条 decode hook
//     链：duration / ByteSize 的解析语义完全一致）。
//
// 这样做的好处：零副作用（配置文件的集合字段、`SetDefaults` 的零值兜底全部不受影响），
// 且「哪些字段支持 env」由反射自动跟随模型演进——新增配置字段不需要再补一行绑定。
package sproxycfg

import (
	"fmt"
	"os"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/go-viper/mapstructure/v2"
)

// envPrefix 是服务端配置的环境变量前缀（与 viper 的 SetEnvPrefix 保持一致）。
const envPrefix = "SPROXY_"

// EnvKeyPaths 返回配置的**标量叶子**键（点分路径，升序）。
//
// 「标量叶子」= 可被单个环境变量表达的值（bool / string / 数值 / duration / ByteSize）。
// 集合字段（slice / map，如 `volumes` / `api_keys.keys` / `alerts.rules`）**不在其内**：
// 环境变量天然只能表达单值，集合配置请走配置文件或专用变量（见 apiKeysFromEnv）。
//
// 导出是为了让测试与实现共用同一份「哪些键支持 env」的定义，避免两处漂移；
// 测试另用独立反射遍历做覆盖校验（防止本函数自己漏键）。
func EnvKeyPaths() []string {
	leaves := scalarLeavesOf(reflect.TypeOf(config.Config{}), "")
	out := make([]string, 0, len(leaves))
	for _, l := range leaves {
		out = append(out, l.path)
	}
	sort.Strings(out)
	return out
}

// EnvNameFor 把配置点分路径转成环境变量名（`logging.max_size` → `SPROXY_LOGGING_MAX_SIZE`）。
func EnvNameFor(path string) string {
	return envPrefix + strings.ToUpper(strings.ReplaceAll(path, ".", "_"))
}

// leafField 是标量叶子字段的路径与类型。
type leafField struct {
	path string
	typ  reflect.Type
}

// scalarLeavesOf 递归收集标量叶子字段（跳过集合字段与非导出/忽略字段）。
func scalarLeavesOf(t reflect.Type, prefix string) []leafField {
	var out []leafField
	collectScalarLeaves(t, prefix, &out, 0)
	return out
}

func collectScalarLeaves(t reflect.Type, prefix string, out *[]leafField, depth int) {
	if depth > 16 {
		return
	}
	byteSizeType := reflect.TypeOf(config.ByteSize(0))
	durationType := reflect.TypeOf(time.Duration(0))
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		tag, _, _ := strings.Cut(f.Tag.Get("mapstructure"), ",")
		if tag == "" || tag == "-" {
			continue
		}
		path := tag
		if prefix != "" {
			path = prefix + "." + tag
		}
		ft := f.Type
		for ft.Kind() == reflect.Pointer {
			ft = ft.Elem()
		}
		switch {
		case ft == byteSizeType, ft == durationType:
			*out = append(*out, leafField{path: path, typ: ft})
		case ft.Kind() == reflect.Struct:
			collectScalarLeaves(ft, path, out, depth+1)
		case ft.Kind() == reflect.Slice, ft.Kind() == reflect.Map, ft.Kind() == reflect.Array:
			// 集合字段不支持 env（见包注释）：跳过而非误报。
			continue
		default:
			*out = append(*out, leafField{path: path, typ: ft})
		}
	}
}

// envHits 收集所有「已被设置」的环境变量覆盖，组装成嵌套 map。
//
// 只返回**非空**环境变量：`os.LookupEnv` 命中但值为空串时也要应用（显式置空是合法意图，
// 例如 `SPROXY_LOGGING_FILE=""` 表示回切到仅 stdout）。
func envHits() map[string]any {
	root := map[string]any{}
	for _, path := range EnvKeyPaths() {
		if v, ok := os.LookupEnv(EnvNameFor(path)); ok {
			setNested(root, path, v)
		}
	}
	return root
}

// setNested 把点分路径写入嵌套 map。
func setNested(root map[string]any, path, value string) {
	segs := strings.Split(path, ".")
	cur := root
	for _, seg := range segs[:len(segs)-1] {
		next, ok := cur[seg].(map[string]any)
		if !ok {
			next = map[string]any{}
			cur[seg] = next
		}
		cur = next
	}
	cur[segs[len(segs)-1]] = value
}

// applyEnvOverrides 把环境变量覆盖应用到解码后的配置上。
//
// 复用与 viper 相同的 decode hook 链（duration / ByteSize）与 `WeaklyTypedInput`，
// 使「env 里写 "42m"」与「配置文件里写 42m」的解码语义完全一致。
func applyEnvOverrides(obj any) error {
	hits := envHits()
	// 集合字段的专用环境变量（viper 通用机制无法表达列表）。
	if keys, ok := os.LookupEnv(envPrefix + "API_KEYS"); ok && strings.TrimSpace(keys) != "" {
		parsed, err := parseAPIKeysEnv(keys)
		if err != nil {
			return fmt.Errorf("%sAPI_KEYS 解析失败: %w", envPrefix, err)
		}
		hits["api_keys"] = map[string]any{"enabled": "true", "keys": parsed}
	}
	if len(hits) == 0 {
		return nil
	}
	dc := &mapstructure.DecoderConfig{
		DecodeHook:       composedDecodeHook(),
		Result:           obj,
		WeaklyTypedInput: true,
	}
	dec, err := mapstructure.NewDecoder(dc)
	if err != nil {
		return fmt.Errorf("环境变量覆盖：构建解码器失败: %w", err)
	}
	if err := dec.Decode(hits); err != nil {
		return fmt.Errorf("环境变量覆盖失败（检查 SPROXY_* 变量的取值格式）: %w", err)
	}
	return nil
}

// parseAPIKeysEnv 解析 `SPROXY_API_KEYS`：逗号分隔的 `name:key[:permission]`。
//
// 为什么单独支持：compose / Helm Secret 一直这么写（`--set secret.apiKeys=user:key`），
// 但 viper 的 env 机制无法表达列表；不特判就等于「清单里的注入静默失效」。
func parseAPIKeysEnv(raw string) ([]map[string]any, error) {
	parts := strings.Split(raw, ",")
	out := make([]map[string]any, 0, len(parts))
	for _, item := range parts {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		fields := strings.Split(item, ":")
		if len(fields) < 2 || strings.TrimSpace(fields[0]) == "" || strings.TrimSpace(fields[1]) == "" {
			return nil, fmt.Errorf("条目 %q 非法（需 name:key[:permission]）", item)
		}
		entry := map[string]any{
			"name": strings.TrimSpace(fields[0]),
			"key":  strings.TrimSpace(fields[1]),
		}
		if len(fields) >= 3 && strings.TrimSpace(fields[2]) != "" {
			entry["permission"] = strings.TrimSpace(fields[2])
		}
		out = append(out, entry)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("未解析出任何条目")
	}
	return out, nil
}

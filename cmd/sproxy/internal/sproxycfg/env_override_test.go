// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// env_override_test.go 锁定「文档承诺的配置优先级」：
//
//	CLI 旗标 > 环境变量（前缀 SPROXY_）> 配置文件 YAML > Default()
//
// 背景（2026-12-02 实测）：`New()` 只调了 `SetEnvPrefix` + `AutomaticEnv`，
// 既没有 `SetEnvKeyReplacer(".", "_")`，也没有对配置键 `SetDefault`。viper 的
// `AutomaticEnv` 只对**已知键**（配置文件出现 / BindPFlag / SetDefault）查环境变量，
// 因此实测只有 `addr` / `storage_root`（它们被 BindPFlag）能认 env；其余全部静默失效：
//
//	SPROXY_METRICS_TOKEN   → cfg.MetricsToken == ""
//	SPROXY_API_KEYS        → cfg.APIKeys.Keys == nil
//	SPROXY_HUB_ENABLED     → cfg.Hub.Enabled == false
//	SPROXY_LOGGING_LEVEL   → cfg.Logging.Level == ""
//	SPROXY_TLS_ENABLED     → 无效（嵌套键的真实 env 名带点：SPROXY_TLS.ENABLED，shell 无法设置）
//
// 后果：docker-compose / Helm 里写的 `SPROXY_LOG_LEVEL` / `SPROXY_TLS_ENABLED` /
// `SPROXY_METRICS_TOKEN` / 注入 Secret 的 `SPROXY_API_KEYS` 全部**不生效且不报错**，
// 运维以为改了、实际没改。
//
// 本用例的做法：**遍历 config.Config 的全部标量叶子字段**（303 个），为每个字段设置
// `SPROXY_<PATH_UPPER_SNAKE>`，断言 Unmarshal 后该字段确实被环境变量覆盖。这比
// 手工挑几个键强得多——它一开始就红，而且以后新增配置字段自动纳入覆盖。
package sproxycfg_test

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/cmd/sproxy/internal/sproxycfg"
	"github.com/cocomhub/sproxy/pkg/server"
	"github.com/cocomhub/sproxy/pkg/server/config"
)

// leafField 是一个标量叶子字段（路径 + 类型）。
type leafField struct {
	Path string // 点分路径，如 "logging.level"
	Type reflect.Type
}

// scalarLeaves 递归收集 Config 的标量叶子字段。
//
// 跳过：切片/映射字段（viper 的 env 覆盖不支持列表元素；`volumes[]` 这类
// 集合配置本来也只能走配置文件）、`mapstructure:"-"` 字段。
func scalarLeaves(t reflect.Type, prefix string, out *[]leafField, depth int) {
	if depth > 12 {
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
			*out = append(*out, leafField{Path: path, Type: ft})
		case ft.Kind() == reflect.Struct:
			scalarLeaves(ft, path, out, depth+1)
		case ft.Kind() == reflect.Slice, ft.Kind() == reflect.Map, ft.Kind() == reflect.Array:
			// 集合字段不参与 env 覆盖（见函数注释）。
			continue
		default:
			*out = append(*out, leafField{Path: path, Type: ft})
		}
	}
}

// envName 把配置路径转成环境变量名：`logging.max_size` → `SPROXY_LOGGING_MAX_SIZE`。
func envName(path string) string {
	return "SPROXY_" + strings.ToUpper(strings.ReplaceAll(path, ".", "_"))
}

// lookupByPath 按点分路径从结构体取值（用于读 Default() 的当前值与断言结果）。
func lookupByPath(t *testing.T, v reflect.Value, path string) reflect.Value {
	t.Helper()
	cur := v
	for _, seg := range strings.Split(path, ".") {
		for cur.Kind() == reflect.Pointer {
			if cur.IsNil() {
				t.Fatalf("路径 %q: 中途遇到 nil 指针", path)
			}
			cur = cur.Elem()
		}
		if cur.Kind() != reflect.Struct {
			t.Fatalf("路径 %q: 期望 struct，实际 %s", path, cur.Kind())
		}
		var next reflect.Value
		for i := range cur.NumField() {
			f := cur.Type().Field(i)
			tag, _, _ := strings.Cut(f.Tag.Get("mapstructure"), ",")
			if tag == seg && f.IsExported() {
				next = cur.Field(i)
				break
			}
		}
		if !next.IsValid() {
			t.Fatalf("路径 %q: 段 %q 未找到", path, seg)
		}
		cur = next
	}
	return cur
}

// envValueFor 为一个叶子字段构造「必然与默认值不同」的环境变量取值。
//
// 布尔一律取反（这样「env 生效」与「默认值恰好相同」不会给出假绿）；其余类型取
// 不可能等于默认值的标记值。
func envValueFor(t *testing.T, leaf leafField, def reflect.Value) string {
	t.Helper()
	byteSizeType := reflect.TypeOf(config.ByteSize(0))
	durationType := reflect.TypeOf(time.Duration(0))
	switch leaf.Type {
	case byteSizeType:
		return "17MiB" // 17825792，与任何常见默认值都不同
	case durationType:
		return "42m"
	}
	switch leaf.Type.Kind() {
	case reflect.Bool:
		if def.Bool() {
			return "false"
		}
		return "true"
	case reflect.String:
		return "env-marker-" + strings.ReplaceAll(leaf.Path, ".", "-")
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		if def.Int() == 4242 {
			return "4243"
		}
		return "4242"
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		if def.Uint() == 4242 {
			return "4243"
		}
		return "4242"
	case reflect.Float32, reflect.Float64:
		if def.Float() == 4.25 {
			return "4.75"
		}
		return "4.25"
	default:
		t.Fatalf("字段 %q 的类型 %s 未在 envValueFor 中覆盖（新增类型请补）", leaf.Path, leaf.Type)
		return ""
	}
}

// assertLeafMatches 比较实际值与期望（按 kind 分派，避免 interface{} 比较的类型陷阱）。
func assertLeafMatches(actual reflect.Value, leaf leafField, env string) bool {
	byteSizeType := reflect.TypeOf(config.ByteSize(0))
	durationType := reflect.TypeOf(time.Duration(0))
	switch leaf.Type {
	case byteSizeType:
		return int64(actual.Interface().(config.ByteSize)) == 17*1024*1024
	case durationType:
		return actual.Interface().(time.Duration) == 42*time.Minute
	}
	switch leaf.Type.Kind() {
	case reflect.Bool:
		return actual.Bool() == (env == "true")
	case reflect.String:
		return actual.String() == env
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		n, err := parseIntString(env)
		return err == nil && actual.Int() == n
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		n, err := parseIntString(env)
		return err == nil && actual.Uint() == uint64(n)
	case reflect.Float32, reflect.Float64:
		f, err := parseFloatString(env)
		return err == nil && actual.Float() == f
	}
	return false
}

func parseIntString(s string) (int64, error) {
	var n int64
	_, err := fmt.Sscan(s, &n)
	return n, err
}

func parseFloatString(s string) (float64, error) {
	var f float64
	_, err := fmt.Sscan(s, &f)
	return f, err
}

// TestEnvOverridesEveryConfigField 是**主判据**：每个标量配置项都必须能被
// `SPROXY_<PATH_UPPER_SNAKE>` 覆盖（文档承诺 env > 配置文件）。
func TestEnvOverridesEveryConfigField(t *testing.T) {
	// 不能用 t.Parallel：t.Setenv 禁止并行（R18 已由 t.Setenv 豁免串行登记）。
	var leaves []leafField
	scalarLeaves(reflect.TypeOf(config.Config{}), "", &leaves, 0)
	if len(leaves) < 250 {
		t.Fatalf("只收集到 %d 个标量字段（期望 >=250）：扫描面被改窄，本门禁会静默空转", len(leaves))
	}
	defaults := reflect.ValueOf(server.Default()).Elem()

	var failed []string
	for _, leaf := range leaves {
		def := lookupByPath(t, defaults, leaf.Path)
		env := envValueFor(t, leaf, def)
		key := envName(leaf.Path)
		// 空配置文件 + 该环境变量。
		vp := sproxycfg.New(filepath.Join(t.TempDir(), "none.yaml"))
		t.Setenv(key, env)

		cfg := server.Default()
		if err := vp.Unmarshal(cfg); err != nil {
			failed = append(failed, fmt.Sprintf("%-46s %s=%q → 解码失败: %v", leaf.Path, key, env, err))
			continue
		}
		actual := lookupByPath(t, reflect.ValueOf(cfg).Elem(), leaf.Path)
		if !assertLeafMatches(actual, leaf, env) {
			failed = append(failed, fmt.Sprintf("%-46s %s=%-22q → 未生效（实际 %v，默认 %v）",
				leaf.Path, key, env, actual.Interface(), def.Interface()))
		}
	}

	if len(failed) > 0 {
		sort.Strings(failed)
		t.Fatalf("%d/%d 个配置项**不认** SPROXY_ 环境变量（文档承诺 env > 配置文件）：\n  %s\n\n"+
			"修法：provider.New() 里 `SetEnvKeyReplacer(strings.NewReplacer(\".\", \"_\"))` + 对全部配置键 SetDefault。",
			len(failed), len(leaves), strings.Join(failed, "\n  "))
	}
}

func TestEnvOverridesConfigFileValues(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "c.yaml")
	yaml := "logging:\n  level: \"info\"\n  file: \"\"\ntls:\n  enabled: true\n"
	if err := os.WriteFile(p, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SPROXY_LOGGING_LEVEL", "debug")
	t.Setenv("SPROXY_LOGGING_FILE", "/var/log/sproxy-env.log")
	t.Setenv("SPROXY_TLS_ENABLED", "false")

	cfg := server.Default()
	if err := sproxycfg.New(p).Unmarshal(cfg); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if cfg.Logging.Level != "debug" {
		t.Errorf("logging.level = %q，期望 env 覆盖文件里的 \"info\" → \"debug\"", cfg.Logging.Level)
	}
	if cfg.Logging.File != "/var/log/sproxy-env.log" {
		t.Errorf("logging.file = %q，期望 env 覆盖文件里的显式空串", cfg.Logging.File)
	}
	if cfg.TLS.Enabled {
		t.Errorf("tls.enabled = true，期望 env `SPROXY_TLS_ENABLED=false` 覆盖文件里的 true")
	}
}

// TestEnvLegacyLoggingKeysStillWarn 锁定：迁移后旧键仍然只告警（不因为 env 改造而丢失）。
func TestEnvLegacyLoggingKeysStillWarn(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	p := filepath.Join(dir, "legacy.yaml")
	if err := os.WriteFile(p, []byte("log_level: \"debug\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := sproxycfg.New(p).StaleLoggingKeys(); len(got) != 1 || got[0] != "log_level" {
		t.Fatalf("StaleLoggingKeys = %v，期望 [log_level]", got)
	}
}

// TestAPIKeysFromEnv 锁定 `SPROXY_API_KEYS`（Helm Secret / compose 的注入形态）。
//
// 为什么单独支持：viper 的 env 机制无法表达列表，而 compose/Helm 一直按
// `name:key[,name:key...]` 注入——不支持就等于「清单里写了但静默失效」。
func TestAPIKeysFromEnv(t *testing.T) {
	t.Setenv("SPROXY_API_KEYS", "alice:secret1,bob:secret2:read")
	cfg := server.Default()
	if err := sproxycfg.New(filepath.Join(t.TempDir(), "n.yaml")).Unmarshal(cfg); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if !cfg.APIKeys.Enabled {
		t.Error("api_keys.enabled 应被 SPROXY_API_KEYS 置为 true")
	}
	if len(cfg.APIKeys.Keys) != 2 {
		t.Fatalf("api_keys.keys 条数 = %d，期望 2（%+v）", len(cfg.APIKeys.Keys), cfg.APIKeys.Keys)
	}
	if cfg.APIKeys.Keys[0].Name != "alice" || cfg.APIKeys.Keys[0].Key != "secret1" {
		t.Errorf("第 1 条 = %+v，期望 alice/secret1", cfg.APIKeys.Keys[0])
	}
	if cfg.APIKeys.Keys[1].Permission != "read" {
		t.Errorf("第 2 条 permission = %q，期望 read", cfg.APIKeys.Keys[1].Permission)
	}
}

// TestAPIKeysFromEnvInvalid 锁定 fail-closed：非法条目必须报错而不是静默丢弃。
func TestAPIKeysFromEnvInvalid(t *testing.T) {
	t.Setenv("SPROXY_API_KEYS", "no-colon-here")
	cfg := server.Default()
	err := sproxycfg.New(filepath.Join(t.TempDir(), "n.yaml")).Unmarshal(cfg)
	if err == nil {
		t.Fatal("非法 SPROXY_API_KEYS 应返回错误（fail-closed，不静默丢弃）")
	}
	if !strings.Contains(err.Error(), "API_KEYS") {
		t.Errorf("错误应指明 SPROXY_API_KEYS，got: %v", err)
	}
}

// TestAPIKeysEnvEmptyKeepsConfig 锁定：未设置该 env 时不得改动配置文件里的 api_keys。
func TestAPIKeysEnvEmptyKeepsConfig(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	p := filepath.Join(dir, "c.yaml")
	yaml := "api_keys:\n  enabled: true\n  keys:\n    - name: file-user\n      key: file-secret\n"
	if err := os.WriteFile(p, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := server.Default()
	if err := sproxycfg.New(p).Unmarshal(cfg); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if len(cfg.APIKeys.Keys) != 1 || cfg.APIKeys.Keys[0].Name != "file-user" {
		t.Fatalf("配置文件里的 api_keys 被改动: %+v", cfg.APIKeys.Keys)
	}
}

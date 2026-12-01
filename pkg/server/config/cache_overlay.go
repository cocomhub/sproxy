// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// CachePoolsOverlayRelPath 是 Web UI 创建/删除缓存池的持久化位置（相对 storage_root）。
//
// 为什么不改写 sproxy.yaml：配置文件是人写的（注释/顺序/环境变量覆盖），程序回写会丢注释、
// 打乱顺序，并且在「配置只读挂载」的部署下直接失败。改用**独立声明文件**：启动时在 YAML
// 之后合并（同名 YAML 声明优先），语义与 YAML 声明等价（同样走 Validate）。
// state-write-exempt: 本文件是**声明式配置**覆盖（Web UI 创建的池声明），不是运行期状态；
// 不走 pkg/state StateStore（那是运行期状态抽象），与 sproxy.yaml 同级语义。
const CachePoolsOverlayRelPath = "meta/cache-pools.ui.yaml"

// cachePoolsOverlayFile 是覆盖文件的磁盘形态。
type cachePoolsOverlayFile struct {
	Version int               `yaml:"version"`
	Pools   []CachePoolConfig `yaml:"pools"`
}

// cachePoolsOverlayVersion 是当前覆盖文件版本（未知版本拒绝加载，避免误读未来格式）。
const cachePoolsOverlayVersion = 1

// CachePoolsOverlayPath 返回覆盖文件的绝对路径。
func CachePoolsOverlayPath(storageRoot string) string {
	return filepath.Join(storageRoot, filepath.FromSlash(CachePoolsOverlayRelPath))
}

// LoadCachePoolsOverlay 读取覆盖文件；文件不存在 ⇒ (nil, nil)（首次运行）。
//
// 解析失败/版本不支持 ⇒ 返回错误（调用方 WARN 后忽略覆盖，绝不让 UI 产物阻断启动）。
func LoadCachePoolsOverlay(path string) ([]CachePoolConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("读取缓存池覆盖文件 %q: %w", path, err)
	}
	var f cachePoolsOverlayFile
	if err := yaml.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("解析缓存池覆盖文件 %q: %w", path, err)
	}
	if f.Version != cachePoolsOverlayVersion {
		return nil, fmt.Errorf("缓存池覆盖文件 %q 版本 %d 不受支持（期望 %d）", path, f.Version, cachePoolsOverlayVersion)
	}
	return f.Pools, nil
}

// SaveCachePoolsOverlay 原子写覆盖文件（tmp+rename，0600）；空列表也写（显式表达「无 UI 池」）。
func SaveCachePoolsOverlay(path string, pools []CachePoolConfig) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("创建缓存池覆盖目录: %w", err)
	}
	body, err := yaml.Marshal(cachePoolsOverlayFile{Version: cachePoolsOverlayVersion, Pools: pools})
	if err != nil {
		return fmt.Errorf("序列化缓存池覆盖文件: %w", err)
	}
	header := "# 由 Web UI 创建/删除缓存池时自动维护（POST/DELETE /api/cache/pools）。\n" +
		"# 同名池以 sproxy.yaml 的声明优先；手工编辑后重启生效。\n"
	tmp, err := os.CreateTemp(filepath.Dir(path), ".cache-pools.ui-*.tmp")
	if err != nil {
		return fmt.Errorf("创建缓存池覆盖临时文件: %w", err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if _, err := tmp.WriteString(header); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("写入缓存池覆盖文件: %w", err)
	}
	if _, err := tmp.Write(body); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("写入缓存池覆盖文件: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("同步缓存池覆盖文件: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("关闭缓存池覆盖文件: %w", err)
	}
	if err := os.Chmod(tmpName, 0o600); err != nil {
		return fmt.Errorf("设置缓存池覆盖文件权限: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("替换缓存池覆盖文件: %w", err)
	}
	return nil
}

// ApplyCachePoolsOverlay 把覆盖文件中的池并入配置（**YAML 同名优先**），并记录 UI 归属。
//
// 返回 added（实际并入的池名）与 skipped（因 YAML 已声明而跳过的池名），供启动日志与
// 删除授权判定（只有 UI 创建的池允许经 API 删除）。不校验：调用方随后必须跑 Validate
// （与 YAML 声明同一条 fail-closed 路径）。
func (c *Config) ApplyCachePoolsOverlay(pools []CachePoolConfig) (added, skipped []string) {
	if c == nil {
		return nil, nil
	}
	if c.uiCachePools == nil {
		c.uiCachePools = map[string]struct{}{}
	}
	for _, p := range pools {
		name := strings.TrimSpace(p.Name)
		if name == "" {
			continue
		}
		if _, ok := c.CachePoolByName(name); ok {
			skipped = append(skipped, name)
			continue
		}
		p.Name = name
		c.CachePools = append(c.CachePools, p)
		c.uiCachePools[name] = struct{}{}
		added = append(added, name)
	}
	return added, skipped
}

// UICachePool 报告该池是否由 Web UI 创建（决定是否允许经 API 删除）。
func (c *Config) UICachePool(name string) bool {
	if c == nil {
		return false
	}
	_, ok := c.uiCachePools[name]
	return ok
}

// MarkUICachePool 登记/撤销 UI 归属（运行期创建/删除后同步内存状态）。
func (c *Config) MarkUICachePool(name string, owned bool) {
	if c == nil {
		return
	}
	if c.uiCachePools == nil {
		c.uiCachePools = map[string]struct{}{}
	}
	if owned {
		c.uiCachePools[name] = struct{}{}
		return
	}
	delete(c.uiCachePools, name)
}

// RemoveCachePool 从内存配置中移除池声明（仅用于 UI 删除；YAML 声明的池不允许走这里）。
func (c *Config) RemoveCachePool(name string) bool {
	if c == nil {
		return false
	}
	out := c.CachePools[:0]
	removed := false
	for _, p := range c.CachePools {
		if p.Name == name {
			removed = true
			continue
		}
		out = append(out, p)
	}
	c.CachePools = out
	if removed {
		delete(c.uiCachePools, name)
	}
	return removed
}

// UICachePools 返回当前 UI 创建的池声明（供覆盖文件重写；顺序即创建顺序）。
func (c *Config) UICachePools() []CachePoolConfig {
	if c == nil {
		return nil
	}
	out := make([]CachePoolConfig, 0, len(c.uiCachePools))
	for _, p := range c.CachePools {
		if c.UICachePool(p.Name) {
			out = append(out, p)
		}
	}
	return out
}

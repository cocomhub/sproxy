// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// state-write-exempt: 本文件写的是**声明式配置覆盖**（运行期卷↔缓存池绑定，语义与
// sproxy.yaml 的 volumes[].extra.cache.pool 同级），不是运行期状态 KV；且必须在
// volumecache.Build（卷装配之前）读取，无法走卷设置 StateStore（那时还未绑定）。
//
// volume_cache_bindings.go 承载「卷 ↔ 缓存池」运行期绑定的持久化与有效绑定解析。
//
// 设计（docs/config.md「远程卷本地缓存池」）：
//   - 声明式基线：卷配置 `extra.cache.pool`（改 yaml 重启生效）；
//   - 运行期覆盖：`PUT /api/volumes/{name}/settings/cache` 写 `pool`（admin，立即生效且
//     持久化到 `<storage_root>/meta/cache-bindings.ui.yaml`，重启自动恢复）；
//   - 优先级：运行期覆盖 > 声明式基线；`pool: ""` 清除覆盖（回到基线）；
//   - 持久化独立于 settings store 的原因：`volumecache.Build` 在 `assembleVolumes` **之前**
//     执行，需要在这里就能读到运行期绑定并完成装饰（settings store 在卷装配之后才绑定）。
//
// 覆盖文件只含 volume→pool 映射（不含 enabled/persist_private/cipher_prefixes）；
// enabled 仍由设置 store 维护（`cache/<volume>`），两者互不覆盖。

package volumecache

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/volume"
)

// ErrCachePoolNotBindable 表示卷当前没有缓存装饰器（未声明 extra.cache 且未运行期绑定过），
// 运行期无法直接切换绑定；需在卷配置声明 extra.cache（重启）或新建卷时选择缓存池。
var ErrCachePoolNotBindable = errors.New("该卷未启用缓存装饰器：请在卷配置声明 extra.cache（重启生效），或新建卷时选择缓存池")

const cacheBindingsRelPath = "meta/cache-bindings.ui.yaml"

// cacheBindingsDoc 是运行期绑定覆盖文件结构。
type cacheBindingsDoc struct {
	Version  int                  `yaml:"version"`
	Bindings []cacheBindingRecord `yaml:"bindings"`
}

// cacheBindingRecord 是单卷绑定记录（仅运行期覆盖；不含基线）。
type cacheBindingRecord struct {
	Owner  string `yaml:"owner,omitempty"`
	Volume string `yaml:"volume"`
	Pool   string `yaml:"pool"`
}

// cacheBindingsPath 返回覆盖文件绝对路径。
func cacheBindingsPath(storageRoot string) string {
	return filepath.Join(storageRoot, cacheBindingsRelPath)
}

// loadRuntimeBindings 读取覆盖文件；文件不存在视为空（零回归）。
// 解析/读取失败只记 Warn 并按空处理（缓存是加速层，不因覆盖文件损坏阻断启动）。
func (s *Service) loadRuntimeBindings(storageRoot string) {
	if s == nil {
		return
	}
	s.bindingsMu.Lock()
	defer s.bindingsMu.Unlock()
	s.bindingsPath = cacheBindingsPath(storageRoot)
	s.bindings = map[string]string{}
	raw, err := os.ReadFile(s.bindingsPath)
	if err != nil {
		if !os.IsNotExist(err) && s.log != nil {
			s.log.Warn("读取运行期缓存绑定覆盖失败（忽略，使用声明式基线）", "path", s.bindingsPath, "error", err)
		}
		return
	}
	var doc cacheBindingsDoc
	if uerr := yaml.Unmarshal(raw, &doc); uerr != nil {
		if s.log != nil {
			s.log.Warn("运行期缓存绑定覆盖文件损坏（忽略，使用声明式基线）", "path", s.bindingsPath, "error", uerr)
		}
		return
	}
	for _, b := range doc.Bindings {
		v := strings.TrimSpace(b.Volume)
		o := strings.TrimSpace(b.Owner)
		p := strings.TrimSpace(b.Pool)
		if v == "" || p == "" {
			continue
		}
		s.bindings[volume.VolumeInstanceKey(o, v)] = p
	}
}

// runtimeBinding 返回某卷的运行期池覆盖（无覆盖或空串 ⇒ ""）。
func (s *Service) runtimeBinding(key string) string {
	if s == nil || key == "" {
		return ""
	}
	s.bindingsMu.Lock()
	defer s.bindingsMu.Unlock()
	if p, ok := s.bindings[key]; ok {
		return p
	}
	// 兼容按显示名调用（配置卷/单 owner 测试）：显示名唯一命中时返回。
	if _, _, isUser := volume.SplitVolumeInstanceKey(key); !isUser {
		var val string
		n := 0
		for k, p := range s.bindings {
			disp := k
			if _, name, ok := volume.SplitVolumeInstanceKey(k); ok {
				disp = name
			}
			if disp == key {
				val, n = p, n+1
			}
		}
		if n == 1 {
			return val
		}
	}
	return ""
}

// setRuntimeBinding 更新内存中的运行期绑定（pool 为空 ⇒ 清除覆盖）。
func (s *Service) setRuntimeBinding(volume, pool string) {
	if s == nil || volume == "" {
		return
	}
	s.bindingsMu.Lock()
	defer s.bindingsMu.Unlock()
	if s.bindings == nil {
		s.bindings = map[string]string{}
	}
	if strings.TrimSpace(pool) == "" {
		delete(s.bindings, volume)
		return
	}
	s.bindings[volume] = strings.TrimSpace(pool)
}

// saveRuntimeBindings 原子写覆盖文件（0600；临时文件同目录 rename）。
func (s *Service) saveRuntimeBindings() error {
	if s == nil {
		return fmt.Errorf("缓存绑定服务未装配")
	}
	s.bindingsMu.Lock()
	path := s.bindingsPath
	records := make([]cacheBindingRecord, 0, len(s.bindings))
	for k, p := range s.bindings {
		rec := cacheBindingRecord{Volume: k, Pool: p}
		if owner, name, ok := volume.SplitVolumeInstanceKey(k); ok {
			rec.Owner, rec.Volume = owner, name
		}
		records = append(records, rec)
	}
	s.bindingsMu.Unlock()
	if path == "" {
		return fmt.Errorf("运行期缓存绑定覆盖路径未初始化")
	}
	sort.Slice(records, func(i, j int) bool {
		if records[i].Owner != records[j].Owner {
			return records[i].Owner < records[j].Owner
		}
		return records[i].Volume < records[j].Volume
	})
	doc := cacheBindingsDoc{Version: 1, Bindings: records}
	data, err := yaml.Marshal(doc)
	if err != nil {
		return fmt.Errorf("序列化运行期缓存绑定: %w", err)
	}
	dir := filepath.Dir(path)
	if mkerr := os.MkdirAll(dir, 0o700); mkerr != nil {
		return fmt.Errorf("创建运行期缓存绑定目录: %w", mkerr)
	}
	tmp, err := os.CreateTemp(dir, ".cache-bindings-*.tmp")
	if err != nil {
		return fmt.Errorf("创建运行期缓存绑定临时文件: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }
	if _, werr := tmp.Write(data); werr != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("写入运行期缓存绑定临时文件: %w", werr)
	}
	if cerr := tmp.Chmod(0o600); cerr != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("设置运行期缓存绑定文件权限: %w", cerr)
	}
	if serr := tmp.Sync(); serr != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("同步运行期缓存绑定临时文件: %w", serr)
	}
	if cerr := tmp.Close(); cerr != nil {
		cleanup()
		return fmt.Errorf("关闭运行期缓存绑定临时文件: %w", cerr)
	}
	if rerr := os.Rename(tmpName, path); rerr != nil {
		cleanup()
		return fmt.Errorf("替换运行期缓存绑定覆盖文件: %w", rerr)
	}
	return nil
}

// effectiveCacheExtra 计算卷的**有效**缓存配置：
//   - 基线：extra.cache 解析结果（未声明 ⇒ configured=false）；
//   - 运行期覆盖：bindings[volume] 非空 ⇒ 覆盖 Pool（并令 configured=true）；
//   - fromRuntime 标记池是否来自运行期覆盖（用于跳过静态声明卷集合守卫）。
func (s *Service) effectiveCacheExtra(name string, info volumeCacheInfo) (ex config.VolumeCacheExtra, configured bool, fromRuntime bool, err error) {
	ex, configured, err = volumeCacheExtra(name, info.extra)
	if err != nil {
		return ex, false, false, err
	}
	if pool := s.runtimeBinding(name); pool != "" {
		if !configured {
			// 运行期绑定一棵此前未声明缓存的卷：默认开启、私密策略保持安全默认。
			ex = config.VolumeCacheExtra{Pool: pool}
		} else {
			ex.Pool = pool
		}
		return ex, true, true, nil
	}
	return ex, configured, false, nil
}

// forgetRuntimeBinding 清除某卷的运行期池绑定并落盘（卷删除/回滚时调用）。
// 不清理会让已删卷继续占住缓存池（PoolUsers 阻塞删池），同名重建还会继承旧池绑定。
func (s *Service) forgetRuntimeBinding(name string) {
	if s == nil || name == "" {
		return
	}
	s.bindingUpdateMu.Lock()
	defer s.bindingUpdateMu.Unlock()
	s.bindingsMu.Lock()
	_, exists := s.bindings[name]
	if exists {
		delete(s.bindings, name)
	}
	s.bindingsMu.Unlock()
	if !exists {
		return
	}
	if err := s.saveRuntimeBindings(); err != nil && s.log != nil {
		s.log.Warn("清除运行期缓存绑定落盘失败（内存已清，重启后可能恢复旧绑定）",
			"volume", name, "error", err)
	}
}

// boundVolumesForPool 返回运行期覆盖指向该池的卷名快照。
func (s *Service) boundVolumesForPool(pool string) []string {
	if s == nil || pool == "" {
		return nil
	}
	s.bindingsMu.Lock()
	defer s.bindingsMu.Unlock()
	var out []string
	for v, p := range s.bindings {
		if p == pool {
			out = append(out, v)
		}
	}
	sort.Strings(out)
	return out
}

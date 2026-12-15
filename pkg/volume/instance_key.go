// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volume

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

const instanceKeySep = "\x00"

// VolumeInstanceKey 返回卷实例的内部唯一键：全局配置卷（owner==""）为卷名本身；
// 用户卷为 owner+"\x00"+name（用户维度卷命名空间下不同 owner 可同名）。
// 仅用于进程内 map/索引键，不进入路径/API 显示。
func VolumeInstanceKey(owner, name string) string {
	if owner == "" {
		return name
	}
	return owner + instanceKeySep + name
}

// SplitVolumeInstanceKey 拆分 VolumeInstanceKey；非用户卷键（无 NUL）ok=false。
func SplitVolumeInstanceKey(key string) (owner, name string, ok bool) {
	owner, name, ok = strings.Cut(key, instanceKeySep)
	if !ok || owner == "" || name == "" {
		return "", "", false
	}
	return owner, name, true
}

// CacheVolumeSegment 返回缓存池条目的卷段名（物理缓存路径首段，须满足 ValidSegmentName）：
// 全局卷用卷名（零回归）；用户卷用确定性哈希段（u-<sha256前16B hex>，34 字符）——
// 不同 owner 同名用户卷在缓存池/状态统计/整卷 purge 中物理隔离，且不暴露内部拼接字符。
func CacheVolumeSegment(owner, name string) string {
	if owner == "" {
		return name
	}
	sum := sha256.Sum256([]byte(owner + instanceKeySep + name))
	return "u-" + hex.EncodeToString(sum[:16])
}

// FindUniqueVolumeByName 按显示卷名查找唯一卷（owner-less 兼容路径用）：
// 0 个或多个同名卷（跨 owner 重名）⇒ fail-closed 返回 false；配置卷与单 owner 场景零回归。
func FindUniqueVolumeByName(vols []Volume, name string) (Volume, bool) {
	if name == "" {
		return Volume{}, false
	}
	var found Volume
	n := 0
	for _, v := range vols {
		if v.Name == name {
			found = v
			n++
		}
	}
	if n != 1 {
		return Volume{}, false
	}
	return found, true
}

// VolumeNameExists 报告集合中是否存在任意 owner 的指定显示名卷（跨 owner 同名也返回 true）。
func VolumeNameExists(vols []Volume, name string) bool {
	for _, v := range vols {
		if v.Name == name {
			return true
		}
	}
	return false
}

// VolumesByName 返回集合中所有显示名等于 name 的卷（跨 owner 同名按声明顺序返回）。
func VolumesByName(vols []Volume, name string) []Volume {
	var out []Volume
	for _, v := range vols {
		if v.Name == name {
			out = append(out, v)
		}
	}
	return out
}

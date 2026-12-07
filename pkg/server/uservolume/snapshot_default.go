// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package uservolume

import (
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/secretdata"
)

// TargetOfExtra 读 `extra.target`（无/非字符串 ⇒ 空）。
func TargetOfExtra(extra map[string]any) string {
	s, _ := extra["target"].(string)
	return s
}

// EnsureDefaultSecretSnapshotPath 给用户 secretdata 卷补默认索引快照路径（已配置 ⇒ 原样）。
//
// 仅用于 **本地 target** 的用户卷：远端卷可能被带外改写，索引快照会陈旧；本地卷的写路径
// 全部经 sproxy，快照失效钩子完整。返回 extra（nil 时新建 map），调用方需把返回值放回
// 运行期卷描述（**不写回 store**：绝对路径与节点绑定）。
func EnsureDefaultSecretSnapshotPath(storageRoot, owner, name, typ string, extra map[string]any, localTarget bool) map[string]any {
	if typ != volume.TypeSecretdata || !localTarget {
		return extra
	}
	if v, ok := extra["index_snapshot_path"].(string); ok && v != "" {
		return extra
	}
	if extra == nil {
		extra = make(map[string]any, 1)
	}
	extra["index_snapshot_path"] = secretdata.DefaultIndexSnapshotPath(storageRoot, owner, name)
	return extra
}

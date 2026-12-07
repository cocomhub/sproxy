// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package uservolume

import (
	"errors"
	"io/fs"
	"os"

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

// RemoveDefaultSecretSnapshot 删除用户卷 Create 时**隐式注入**的默认索引快照。
//
// 为什么需要：默认快照路径不在 store 中（节点绑定，不写回）；卷删除后文件会永久残留，
// 同名重建若 target 未变而数据被清理，旧快照可能通过抽样校验并让索引指向已删除内容。
// 只删「未显式配置」的默认路径：用户显式给出的 index_snapshot_path 不归本函数管。
// 不存在 ⇒ nil（幂等）；其它删除错误由调用方 Warn（删除卷已成功，不因缓存回收失败回滚）。
func RemoveDefaultSecretSnapshot(storageRoot, owner, name, typ string, extra map[string]any, localTarget bool) error {
	if typ != volume.TypeSecretdata || !localTarget {
		return nil
	}
	if v, ok := extra["index_snapshot_path"].(string); ok && v != "" {
		return nil
	}
	err := os.Remove(secretdata.DefaultIndexSnapshotPath(storageRoot, owner, name))
	if err == nil || errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

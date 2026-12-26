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
// 2026-12-27 变更（断点续扫 + 启动恢复异步）：**远端 target 也默认注入**——同路径 `.scan`
// 检查点让长扫描中断后可续扫，完整快照让重启免全量重扫。安全边界：快照/检查点均在本地
// `<storage>/<owner>/meta/cache/secret-index/` 且加密落盘（卷密钥派生 key），载入时仍校验
// 顶层容器集合 + 抽样 Stat（远端带外改写可被采样发现，必要时手动 refresh）。返回 extra
// （nil 时新建 map），调用方需把返回值放回运行期卷描述（**不写回 store**：绝对路径与节点绑定）。
// localTarget 参数保留兼容（本地 target 后端工厂会自行清空快照路径——微秒级读取无收益）。
func EnsureDefaultSecretSnapshotPath(storageRoot, owner, name, typ string, extra map[string]any, _ bool) map[string]any {
	if typ != volume.TypeSecretdata {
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
func RemoveDefaultSecretSnapshot(storageRoot, owner, name, typ string, extra map[string]any, _ bool) error {
	if typ != volume.TypeSecretdata {
		return nil
	}
	if v, ok := extra["index_snapshot_path"].(string); ok && v != "" {
		return nil
	}
	p := secretdata.DefaultIndexSnapshotPath(storageRoot, owner, name)
	// 删除完整快照 + 未完成扫描的 `.scan` 检查点（同名重建不得继承旧扫描进度）。
	var firstErr error
	for _, path := range []string{p, p + ".scan"} {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

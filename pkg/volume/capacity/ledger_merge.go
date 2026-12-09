// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package capacity

import (
	"encoding/json"
	"os"
	"runtime"
	"strconv"
	"strings"
)

// mergeJournal 记录已合并的旧分片：Total 读取时加 total 并跳过 names（防崩溃窗口双计）。
type mergeJournal struct {
	Entries []mergeEntry `json:"entries"`
}

type mergeEntry struct {
	Names []string `json:"names"`
	Total int64    `json:"total"`
}

func mergeJournalName(node string) string { return "merge." + node + ".json" }

// loadMergeJournalLocked 读取本节点合并日志；缺失 ⇒ 空；损坏 ⇒ fail-closed。
func (l *Ledger) loadMergeJournalLocked() error {
	if l.mergeLoaded {
		return nil
	}
	l.mergeLoaded = true
	l.mergeTotal = 0
	l.mergeSkip = map[string]struct{}{}
	b, ok, err := l.store.readFile(mergeJournalName(l.node))
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	var j mergeJournal
	if uerr := json.Unmarshal(b, &j); uerr != nil {
		return uerr
	}
	for _, e := range j.Entries {
		l.mergeTotal += e.Total
		for _, n := range e.Names {
			l.mergeSkip[n] = struct{}{}
		}
	}
	return nil
}

// mergeLegacyShards 把**同主机、PID 已退出**的旧 hostname-pid 分片折叠进合并日志。
//
// 旧版本节点名是 hostname-PID，每次重启产生新分片；新版本使用稳定槽位后旧分片不再增长，
// 但历史残留仍需收敛。顺序：先原子写合并日志（Total 从此加 total 并跳过旧名），再删旧文件；
// 崩溃在两步之间 ⇒ 重启仍跳过旧分片（不会双计）。
// 仅 Linux 做 PID 存活判定；其它平台保守跳过（宁可不合并，不误合并活进程分片）。
func (l *Ledger) mergeLegacyShards() error {
	if runtime.GOOS != "linux" || !acquireLedgerMergeLock() {
		return nil
	}
	if err := l.loadMergeJournalLocked(); err != nil {
		return err
	}
	names, err := l.store.list()
	if err != nil {
		return err
	}
	byNode := collectLegacyByNode(names, ledgerNodeHost(l.node))
	if len(byNode) == 0 {
		return nil
	}
	j, err := l.readMergeJournalForMerge()
	if err != nil {
		return err
	}
	for _, raws := range byNode {
		if journalHas(j, raws) {
			continue // 上次已录入日志，只需重试删除
		}
		j.Entries = append(j.Entries, mergeEntry{Names: raws, Total: legacyShardTotal(l, raws)})
	}
	b, merr := json.Marshal(j)
	if merr != nil {
		return merr
	}
	if werr := l.store.writeAtomic(mergeJournalName(l.node), b); werr != nil {
		return werr
	}
	for _, raws := range byNode {
		for _, raw := range raws {
			_ = l.store.deleteFile(raw)
		}
	}
	l.mergeLoaded = false // 下一次 scan 重新加载
	return nil
}

// collectLegacyByNode 收集同主机、PID 已退出的旧 hostname-pid 分片原始名。
func collectLegacyByNode(names []string, host string) map[string][]string {
	byNode := map[string][]string{}
	for _, raw := range names {
		base := raw
		if i := strings.LastIndex(raw, "/"); i >= 0 {
			base = raw[i+1:]
		}
		node, ok := legacyLedgerNode(base)
		if !ok || strings.Contains(node, "-slot-") || ledgerNodeHost(node) != host {
			continue
		}
		if pid, ok := legacyPID(node); !ok || pid == os.Getpid() || processAlive(pid) {
			continue
		}
		byNode[node] = append(byNode[node], raw)
	}
	return byNode
}

func (l *Ledger) readMergeJournalForMerge() (mergeJournal, error) {
	b, ok, err := l.store.readFile(mergeJournalName(l.node))
	if err != nil {
		return mergeJournal{}, err
	}
	if !ok {
		return mergeJournal{}, nil
	}
	var j mergeJournal
	if uerr := json.Unmarshal(b, &j); uerr != nil {
		return mergeJournal{}, uerr
	}
	return j, nil
}

func legacyShardTotal(l *Ledger, raws []string) int64 {
	var total int64
	for _, raw := range raws {
		base := raw
		if i := strings.LastIndex(raw, "/"); i >= 0 {
			base = raw[i+1:]
		}
		switch {
		case strings.HasPrefix(base, ledgerSnapPrefix):
			if n, ok := l.readNumberLocked(raw); ok {
				total += n
			}
		case strings.HasPrefix(base, ledgerShardPrefix):
			if n, ok := l.shardTotalLocked(raw); ok {
				total += n
			}
		}
	}
	return total
}

func journalHas(j mergeJournal, names []string) bool {
	want := make(map[string]struct{}, len(names))
	for _, n := range names {
		want[n] = struct{}{}
	}
	for _, e := range j.Entries {
		if len(e.Names) != len(want) {
			continue
		}
		ok := true
		for _, n := range e.Names {
			if _, hit := want[n]; !hit {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

func legacyLedgerNode(base string) (string, bool) {
	if after, ok := strings.CutPrefix(base, ledgerSnapPrefix); ok {
		return after, true
	}
	if strings.HasPrefix(base, ledgerShardPrefix) && strings.HasSuffix(base, ledgerShardSuffix) {
		return strings.TrimSuffix(strings.TrimPrefix(base, ledgerShardPrefix), ledgerShardSuffix), true
	}
	return "", false
}

func legacyPID(node string) (int, bool) {
	i := strings.LastIndex(node, "-")
	if i < 0 || i == len(node)-1 {
		return 0, false
	}
	pid, err := strconv.Atoi(node[i+1:])
	return pid, err == nil && pid > 0
}

func ledgerNodeHost(node string) string {
	if i := strings.LastIndex(node, "-slot-"); i >= 0 {
		return node[:i]
	}
	// 旧版 hostname-PID：去掉最后一个数字段；非数字后缀视为完整 hostname。
	if i := strings.LastIndex(node, "-"); i >= 0 {
		if _, err := strconv.Atoi(node[i+1:]); err == nil {
			return node[:i]
		}
	}
	return node
}

func processAlive(pid int) bool {
	if runtime.GOOS != "linux" {
		return true
	}
	_, err := os.Stat("/proc/" + strconv.Itoa(pid))
	return err == nil
}

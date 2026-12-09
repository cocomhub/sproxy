// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package capacity

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/cocomhub/sproxy/pkg/leader"
)

// 账本节点身份（稳定槽）：
// 旧实现用 hostname-pid ⇒ 每次重启新分片、旧分片永久累积。这里在**节点本地缓存目录**
// 用 pkg/leader 的 flock/LockFileEx 抢占 0..maxLedgerSlots-1 的本地槽位；进程重启后同一
// 槽位可再次获得 ⇒ 分片名稳定，并通过本地锁保证同主机多进程使用不同分片。
const maxLedgerSlots = 16

var (
	ledgerSlotOnce  sync.Once
	ledgerSlotNode  string
	ledgerSlotLocks []*leader.LocalLeaderElector // 进程生命周期内保持锁句柄
	ledgerMergeLock *leader.LocalLeaderElector
	ledgerMergeBase string
)

func stableLedgerNodeID(host string) string {
	ledgerSlotOnce.Do(func() {
		base, err := os.UserCacheDir()
		if err != nil || base == "" {
			base = os.TempDir()
		}
		root := filepath.Join(base, "sproxy", "ledger-slots", sanitizeLedgerNode(host))
		for i := range maxLedgerSlots {
			e := leader.NewLocalLeaderElector(filepath.Join(root, fmt.Sprintf("slot-%d", i)))
			ok, lerr := e.TryAcquire(context.Background(), "ledger", 24*time.Hour)
			if lerr != nil || !ok {
				continue
			}
			ledgerSlotLocks = append(ledgerSlotLocks, e)
			ledgerSlotNode = fmt.Sprintf("%s-slot-%d", host, i)
			return
		}
	})
	return ledgerSlotNode
}

// acquireLedgerMergeLock 用本地锁串行化「旧 shard 合并」（同主机多进程只允许一个）。
func acquireLedgerMergeLock() bool {
	if ledgerMergeBase == "" {
		base, err := os.UserCacheDir()
		if err != nil || base == "" {
			base = os.TempDir()
		}
		ledgerMergeBase = filepath.Join(base, "sproxy", "ledger-slots", "merge")
	}
	if ledgerMergeLock != nil {
		return true
	}
	e := leader.NewLocalLeaderElector(filepath.Join(ledgerMergeBase, "merge"))
	ok, err := e.TryAcquire(context.Background(), "ledger-merge", 24*time.Hour)
	if err != nil || !ok {
		return false
	}
	ledgerMergeLock = e
	return true
}

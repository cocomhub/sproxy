// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package mux

import "sync/atomic"

// rejectReason 是进程级拒流计数的原因分类（与单 mux 的 StreamsRejected* 对应）。
type rejectReason int

const (
	rejectReasonPeer rejectReason = iota // 对端 reject 帧（只计入 total）
	rejectReasonAcceptChFull
	rejectReasonMaxStreams
)

// processStreamRejections 汇总**进程内所有 mux** 的拒流计数。
//
// 单 mux 指标只对持有该 mux 的组件可见（Hub 节点经 RouteTable 聚合到 /metrics），
// 但 xfer listener 的 mux 不属于 RouteTable ⇒ 进程级计数让 /metrics 仍能观测拒绝
// （背压到 acceptCh 满 / maxStreams 时的排障依据）。计数单调只增，重置由进程重启承担。
var processStreamRejections struct {
	total  atomic.Int64
	accCh  atomic.Int64
	maxStr atomic.Int64
}

// ProcessStreamRejections 返回进程累计被拒绝的流数及原因拆分：
// total 包含对端 reject 帧；acceptChFull / maxStreams 只统计本端两类拒绝。
func ProcessStreamRejections() (total, acceptChFull, maxStreams int64) {
	return processStreamRejections.total.Load(), processStreamRejections.accCh.Load(), processStreamRejections.maxStr.Load()
}

// recordStreamRejectedProcess 由 handleOpenFrame/handleRejectFrame 的三处拒绝路径调用。
func recordStreamRejectedProcess(r rejectReason) {
	processStreamRejections.total.Add(1)
	switch r {
	case rejectReasonAcceptChFull:
		processStreamRejections.accCh.Add(1)
	case rejectReasonMaxStreams:
		processStreamRejections.maxStr.Add(1)
	case rejectReasonPeer:
	}
}

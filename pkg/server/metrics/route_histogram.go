// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// writeRouteHistogram 渲染单路由的延迟直方图（带 route 标签）。
//
// 不复用 WriteHistogram：那个是**无标签**形态，这里每行都要带 `route="..."`。

package metrics

import (
	"fmt"
	"strings"
	"time"
)

func writeRouteHistogram(b *strings.Builder, route string, thresholds []time.Duration, buckets []int64, sumNanos, count int64) {
	const (
		name = "sproxy_http_request_duration_seconds"
		help = "HTTP request duration by route (seconds)"
	)
	fmt.Fprintf(b, "# HELP %s %s\n# TYPE %s histogram\n", name, help, name)
	label := fmt.Sprintf("route=%q", EscapeLabel(route))
	var cum int64
	for i, th := range thresholds {
		cum += buckets[i]
		fmt.Fprintf(b, "%s_bucket{%s,le=%q} %d\n", name, label, formatSeconds(th), cum)
	}
	cum += buckets[len(thresholds)]
	fmt.Fprintf(b, "%s_bucket{%s,le=\"+Inf\"} %d\n", name, label, cum)
	fmt.Fprintf(b, "%s_sum{%s} %s\n", name, label, formatSeconds(time.Duration(sumNanos)))
	fmt.Fprintf(b, "%s_count{%s} %d\n\n", name, label, count)
}

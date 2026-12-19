// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package audit

import "strings"

// effectiveVolume 返回条目的结构化卷归属；旧条目未写 Volume 时回退解析 detail 中的
// `volume=<name>` 词元（历史上上传/删除等 detail 携带该词元），避免按卷筛选与上传
// 聚合把旧条目算错或让跨卷同名文件碰撞。
func effectiveVolume(e Entry) string {
	if e.Volume != "" {
		return e.Volume
	}
	return volumeFromDetail(e.Detail)
}

func volumeFromDetail(detail string) string {
	for f := range strings.FieldsSeq(detail) {
		if after, ok := strings.CutPrefix(f, "volume="); ok {
			return after
		}
	}
	return ""
}

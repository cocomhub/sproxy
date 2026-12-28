// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package filesmeta

import (
	"context"
	"errors"
	"os"

	"github.com/cocomhub/sproxy/pkg/files/meta"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// ReadSidecarFileMeta 读取 sidecar 并解析为 FileMeta；缺失/畸形 ⇒ (nil,nil)（不猜不造）。
// 供装配层只读适配器（S3/DAV）复用 sidecar 读取 + 解析，避免各自复制一份解包逻辑。
func ReadSidecarFileMeta(ctx context.Context, root *storage.Root, mrel string) (*meta.FileMeta, error) {
	if root == nil {
		return nil, nil
	}
	raw, err := ReadMetaSidecarBytes(ctx, root, mrel)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	fm, uerr := meta.Unmarshal(raw)
	if uerr != nil {
		return nil, nil
	}
	return fm, nil
}

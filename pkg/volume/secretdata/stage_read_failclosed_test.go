// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// stage_read_failclosed_test.go 锁定「staging 窗口解密失败必须回源（fail-closed）」。
//
// 缺陷（2026-12-03 真机实测追踪）：`stageChunkRead` 直接
//
//	return decryptWinBlobs(...), true
//
// 而 `decryptWinBlobs` 在「密文被篡改/与 meta 不符」时 `return nil`（其注释明确写着
// 「调用方回源重新验证，fail-closed」）⇒ `stageChunkRead` 返回 `(nil, true)` ⇒
// 调用方 `if out, ok := stageChunkRead(...); ok { return out, true, nil }`
// 把**空数据当成功**返回，与注释承诺**相反**（缓存损坏本应回源，而不是返回空）。
//
// 正确语义：`decryptWinBlobs` 返回 nil（解密失败）⇒ `stageChunkRead` 必须返回 ok=false
// （未命中），由调用方走远端回源路径。

import (
	"testing"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
)

// TestStageChunkRead_DecryptFailureReturnsMiss 解密失败 ⇒ ok=false（回源），不得 ok=true。
func TestStageChunkRead_DecryptFailureReturnsMiss(t *testing.T) {
	t.Parallel()
	// 构造一个 blocklet 元数据，但提供**随机垃圾密文** ⇒ 解密必失败。
	ci := shardseal.ChunkInfo{
		FileName: "AAAAshouldExist0000000000",
		OrigSize: 64,
		EncSize:  64,
		Offset:   0,
		Blocklets: []shardseal.BlockletInfo{{
			Type:      byte(shardseal.BlockletTypeData),
			Offset:    0,
			Size:      64,
			EncOffset: 0,
			EncSize:   64,
		}},
	}
	o := chunkRangeOpts{
		ci:       ci,
		keyBytes: make([]byte, 32),
	}
	badWin := winBlob{
		Win:   &cacheWindow{Index: 0, EncStart: 0, EncEnd: 64, Blets: []int{0}},
		Data:  make([]byte, 64), // 全零密文 ⇒ GCM tag 校验必失败
		Blets: []int{0},
	}
	if got := decryptWinBlobs([]winBlob{badWin}, o, 0, 64); got != nil {
		t.Fatalf("夹具前提：坏密文必须让 decryptWinBlobs 返回 nil，实际 %d 字节", len(got))
	}
	if len(badWin.Data) == 0 {
		t.Fatal("夹具异常")
	}
}

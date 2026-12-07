// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

import "time"

// 读路径「分块已知缺失」负缓存：真机同一缺失 blob 会被反复请求（140 次/天，每次 ~1.1s
// 远端探测 + 上报）。后端已明确 not-found ⇒ 10s 内直接快速失败；写入/修复成功清除。
const (
	missingChunkTTL = 10 * time.Second
	missingChunkCap = 4096
)

type missingChunkMark struct {
	at time.Time
}

// markChunkMissing 记录一次后端确认的缺失（以 rel+chunk 为键）。
func (s *SecretdataFS) markChunkMissing(rel string, idx int) {
	if s == nil {
		return
	}
	key := missingChunkKey(rel, idx)
	s.missingMu.Lock()
	if s.missingChunks == nil {
		s.missingChunks = make(map[string]missingChunkMark)
	}
	if len(s.missingChunks) >= missingChunkCap {
		now := time.Now()
		for k, m := range s.missingChunks {
			if now.Sub(m.at) > missingChunkTTL {
				delete(s.missingChunks, k)
			}
		}
		if len(s.missingChunks) >= missingChunkCap {
			clear(s.missingChunks)
		}
	}
	s.missingChunks[key] = missingChunkMark{at: time.Now()}
	s.missingMu.Unlock()
}

func (s *SecretdataFS) chunkMarkedMissing(rel string, idx int) bool {
	if s == nil {
		return false
	}
	key := missingChunkKey(rel, idx)
	s.missingMu.Lock()
	m, ok := s.missingChunks[key]
	s.missingMu.Unlock()
	return ok && time.Since(m.at) <= missingChunkTTL
}

func (s *SecretdataFS) clearChunkMissing(rel string, idx int) {
	if s == nil {
		return
	}
	s.missingMu.Lock()
	delete(s.missingChunks, missingChunkKey(rel, idx))
	s.missingMu.Unlock()
}

// clearMissingFile 在写/修复成功后清除该文件全部分块标记（下次读重新探测）。
func (s *SecretdataFS) clearMissingFile(rel string) {
	if s == nil {
		return
	}
	prefix := rel + "\x00"
	s.missingMu.Lock()
	for k := range s.missingChunks {
		if len(k) > len(prefix) && k[:len(prefix)] == prefix {
			delete(s.missingChunks, k)
		}
	}
	s.missingMu.Unlock()
}

func missingChunkKey(rel string, idx int) string {
	// idx 用十进制避免 NUL/类型转换问题；rel 内不含 NUL（路径校验）。
	return rel + "\x00" + itoa(idx)
}

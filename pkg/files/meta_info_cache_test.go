// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/volume"
)

type metaCacheFakeVolumes struct{ VolumeRouter }

func (metaCacheFakeVolumes) Volumes() VolumeSet { return metaCacheFakeSet{} }

type metaCacheFakeSet struct{ VolumeSet }

func (metaCacheFakeSet) All() []volume.Volume {
	return []volume.Volume{{Name: "ext", Type: "secretdata"}}
}
func (metaCacheFakeSet) HasLocalRoot(string) bool { return false }

type metaCacheFakeOps struct {
	ExternalVolumeOps
	calls *atomic.Int64
}

func (o metaCacheFakeOps) ExternalMetaInfo(context.Context, string, string, string) (map[string]any, string, string, bool, error) {
	o.calls.Add(1)
	return map[string]any{"k": "v"}, "2026-01-01T00:00:00Z", "", true, nil
}

// TestGetMetaInfo_ExternalCacheHitInvalidateTTL 锁定外部卷 meta 5s 报告缓存：
// 命中不重复远端读、写后失效、过期回落。
func TestGetMetaInfo_ExternalCacheHitInvalidateTTL(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	s := &Service{rt: runtime{
		volumes:     metaCacheFakeVolumes{},
		externalOps: metaCacheFakeOps{calls: &calls},
	}}
	const owner, rel = "o", "a/b.txt"
	if _, _, _, err := s.getMetaExternalInfo(context.Background(), owner, rel); err != nil {
		t.Fatalf("首次读取: %v", err)
	}
	if _, _, _, err := s.getMetaExternalInfo(context.Background(), owner, rel); err != nil {
		t.Fatalf("二次读取: %v", err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("TTL 内应命中缓存：calls=%d，want 1", got)
	}
	s.invalidateMetaInfo(owner, rel)
	if _, _, _, err := s.getMetaExternalInfo(context.Background(), owner, rel); err != nil {
		t.Fatalf("失效后读取: %v", err)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("失效后应重新读取：calls=%d，want 2", got)
	}
	// 过期后回落（直接改 at，避免 sleep）。
	s.metaInfoMu.Lock()
	e := s.metaInfoCache[metaInfoCacheKey(owner, rel)]
	e.at = time.Now().Add(-externalMetaInfoTTL - time.Second)
	s.metaInfoCache[metaInfoCacheKey(owner, rel)] = e
	s.metaInfoMu.Unlock()
	if _, _, _, err := s.getMetaExternalInfo(context.Background(), owner, rel); err != nil {
		t.Fatalf("过期后读取: %v", err)
	}
	if got := calls.Load(); got != 3 {
		t.Fatalf("过期后必须重读：calls=%d，want 3", got)
	}
}

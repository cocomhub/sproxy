// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

import (
	"context"
	"net/http"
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
	calls   *atomic.Int64
	missing bool
}

func (o metaCacheFakeOps) ExternalMetaInfo(context.Context, string, string, string) (map[string]any, string, string, bool, error) {
	o.calls.Add(1)
	if o.missing {
		return nil, "", "", false, &HTTPError{Status: http.StatusNotFound, Message: errMsgFileNotFound}
	}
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

// TestGetMetaInfo_ExternalMissCache 锁定外部卷 meta 404 的 2s 负缓存：重复探测不重扫，
// 写路径失效后重新扫描。
func TestGetMetaInfo_ExternalMissCache(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	s := &Service{rt: runtime{
		volumes:     metaCacheFakeVolumes{},
		externalOps: metaCacheFakeOps{calls: &calls, missing: true},
	}}
	const owner, rel = "o", "missing.txt"
	for i := range 2 {
		_, _, _, err := s.getMetaExternalInfo(context.Background(), owner, rel)
		if err == nil {
			t.Fatalf("第 %d 次应返回 404", i+1)
		}
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("负缓存内应只扫描一次：calls=%d，want 1", got)
	}
	s.invalidateMetaInfo(owner, rel)
	if _, _, _, err := s.getMetaExternalInfo(context.Background(), owner, rel); err == nil {
		t.Fatal("失效后仍应返回 404")
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("失效后应重新扫描：calls=%d，want 2", got)
	}
}

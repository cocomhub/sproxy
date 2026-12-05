// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// flushIndexSnapshotForTest 同步写一次索引快照（测试用；生产走 debounce）。
func (s *SecretdataFS) flushIndexSnapshotForTest() {
	s.mu.RLock()
	containers := s.gcContainersLocked()
	s.mu.RUnlock()
	s.writeIndexSnapshot(s.buildIndexSnapshot(containers))
}

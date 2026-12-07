// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumecache

// volume_cache_part_wiring_test.go 锁定 `policy[].part=whole` 的装配侧行为：
//
//   - 密文源登记（`markCipherSource`）在「目标卷策略判为 PartWhole」时仍能返回（一次性告警
//     路径不得在持有 cipherMu 时回调 policyFor/读取密文前缀——那会自锁）；
//   - 登记结果可见（前缀确实进入 cipherSources）。

import (
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/server/config"
)

// TestWiring_WholePartCipherRegistrationDoesNotDeadlock 密文源登记 + PartWhole 策略组合：
// 登记必须在有界时间内返回，且前缀登记生效。
//
// 锁定点：告警检查（warnWholePartForCipher）会回调 policyFor 与 cipherPrefixes —— 后者自己
// 取 cipherMu。若在**持有 cipherMu** 时调用告警，登记路径会自锁（非重入互斥）。（变异验证：
// 把告警调用移回 cipherMu 临界区内，本用例在 5s 处失败。）
func TestWiring_WholePartCipherRegistrationDoesNotDeadlock(t *testing.T) {
	t.Parallel()
	w := newCacheWiringFixture(t, func(cfg *config.Config) {
		cfg.CachePools[0].Policy = []config.CachePolicyConfig{{
			Match: ".", Action: "cache", Part: "whole", Priority: 10,
		}}
		cfg.Volumes = append(cfg.Volumes,
			config.VolumeConfig{Name: "base", Type: "webdav", Extra: cacheWiringExtra(true)})
	})

	done := make(chan struct{})
	go func() {
		defer close(done)
		w.markCipherSource("sd-wrapper", "base", "alice/user/docs")
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("密文源登记在 PartWhole 策略下未返回（疑似 cipherMu 自锁）")
	}
	if got := w.cipherPrefixes("base"); len(got) != 1 || got[0] != "alice/user/docs" {
		t.Fatalf("密文前缀登记未生效：%v", got)
	}
	// 同一 wrapper 重复登记幂等（不抬高引用计数），仍只保留一个前缀。
	w.markCipherSource("sd-wrapper", "base", "alice/user/docs")
	if got := w.cipherPrefixes("base"); len(got) != 1 {
		t.Fatalf("重复登记不得产生重复前缀：%v", got)
	}
}

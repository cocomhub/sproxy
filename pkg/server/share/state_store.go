// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package share

// state_share.go 是分享链接的 StateStore 适配（statestore.md §5.1 P1）：
//   - StateBackedStore 实现 StoreIface：逐 token key `share/<token>` 委托
//     StateStore.Get/Put/Delete；
//   - **Consume 计数走 CAS**（Get → 改 Downloads → CAS 冲突重试，有界）：一次性/限量
//     分享并发消费不超发（设计决策：副本节点 503 防超发，见 cluster-state-migration.md §3.4）；
//   - 双读单写（零回归铁律，statestore.md §5.1）：StateStore 未命中回退读旧
//     <meta>/share/<token>.json（legacyDir，迁移前存量零丢失）；首写恒写 StateStore
//     新路径（旧文件仅删除清理）。
//
// 序列化格式与既有 LinkPersist JSON 逐字一致（读旧格式兼容）。

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/cocomhub/sproxy/pkg/rootfs"
	"github.com/cocomhub/sproxy/pkg/state"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// maxConsumeRetries 是 Consume CAS 冲突重试上限（有界循环，对齐 statestore.md §4）。
const maxConsumeRetries = 8

// Spec 是创建分享链接的入参（逐字段映射到 Link 元数据；TTL 经 now.Add 落盘）。
type Spec struct {
	Filename      string
	TenantID      string
	Rel           string
	Volume        string
	Owner         string
	TTL           time.Duration
	MaxDownloads  int
	OneTime       bool
	ReadOnly      bool
	WatermarkSeed string
	// PasswordHash 是访问口令哈希（空 = 无口令；明文不落库）。
	PasswordHash string
}

// StoreIface 是分享存储的业务接口（*Store 本地形态与 *StateBackedStore
// StateStore 形态共用；handlers 装配层持接口，测试可直接构造具体类型）。
type StoreIface interface {
	Create(spec Spec) (*Link, error)
	Peek(token string) *Link
	Consume(token string) *Link
	List(owner string) []*Link
	Revoke(token, owner string) error
	EnablePersist(root *storage.Root, rel string)
	CleanupExpired()
	Stop()
}

var _ StoreIface = (*Store)(nil)

// StateBackedStore 是 StoreIface 的 StateStore 适配（装配层用）。
// legacyRoot/legacyRel 定位旧 <meta>/share（回退读；root 为 nil = 不回退）。
// 回退读同样经**卷句柄**（加密卷上旧记录是密文，裸 os 读会解析失败）。
type StateBackedStore struct {
	st         state.StateStore
	legacyRoot *storage.Root // 旧 <meta>/share 所在卷句柄；nil = 不回退
	legacyRel  string        // 旧 <meta>/share 卷内相对目录
	logger     *slog.Logger
}

// NewStateBackedStore 构造 StateStore 后端分享存储（legacyRoot 为空 = 不回退读旧 meta）。
func NewStateBackedStore(st state.StateStore, legacyRoot *storage.Root, legacyRel string, logger *slog.Logger) *StateBackedStore {
	return &StateBackedStore{st: st, legacyRoot: legacyRoot, legacyRel: rootfs.RelDir(legacyRel), logger: logger}
}

// shareKey 返回 token 对应的 StateStore key（statestore.md §2.3：share/<token> 两段式）。
func shareKey(token string) string { return sharePrefix + token }

// EnablePersist 装配层调用：把 legacyRoot/legacyRel 置为旧 <meta>/share（回退读路径；
// 惰性，无扫描）。语义对齐 *Store.EnablePersist 的装配时机（首次请求前，幂等）。
func (s *StateBackedStore) EnablePersist(root *storage.Root, rel string) {
	if root == nil || rel == "" {
		return
	}
	s.legacyRoot = root
	s.legacyRel = rootfs.RelDir(rel)
}

// LegacyRelPath 返回 token 对应的旧落盘文件卷内相对路径（未启用回退时为空串）。
func (s *StateBackedStore) LegacyRelPath(token string) string {
	if s.legacyRoot == nil || !validShareToken(token) {
		return ""
	}
	return rootfs.RelJoin(s.legacyRel, token+".json")
}

// loadFromState 从 StateStore 读单条（未命中 → nil，不报错）。
func (s *StateBackedStore) loadFromState(ctx context.Context, token string) (*Link, error) {
	if !validShareToken(token) {
		return nil, nil
	}
	data, err := s.st.Get(ctx, shareKey(token))
	if err != nil {
		if errors.Is(err, state.ErrKeyNotFound) {
			return nil, nil
		}
		return nil, fmt.Errorf("分享 StateStore 读取失败: %w", err)
	}
	var pl LinkPersist
	if err := json.Unmarshal(data, &pl); err != nil {
		return nil, fmt.Errorf("分享 StateStore 值解析失败: %w", err)
	}
	return pl.toLink(), nil
}

// loadLegacy 读旧 <meta>/share/<token>.json（未命中/损坏 → nil）。经**卷句柄**读
// （加密卷上旧记录是密文，裸 os 读会解析失败）。
func (s *StateBackedStore) loadLegacy(token string) *Link {
	rel := s.LegacyRelPath(token)
	if rel == "" {
		return nil
	}
	rc, err := rootfs.OpenUserVisibleRead(s.legacyRoot, rel)
	if err != nil {
		return nil
	}
	data, rdErr := io.ReadAll(io.LimitReader(rc, maxShareLinkBytes+1))
	_ = rc.Close()
	if rdErr != nil || len(data) > maxShareLinkBytes {
		return nil
	}
	var pl LinkPersist
	if err := json.Unmarshal(data, &pl); err != nil {
		s.logger.Warn("旧分享文件解析失败，跳过", "file", rel, "error", err)
		return nil
	}
	return pl.toLink()
}

// cleanupLegacy 尽力删除旧 meta 文件（失败仅 Warn，不向调用方传播）。
func (s *StateBackedStore) cleanupLegacy(token string) {
	if err := s.removeLegacy(token); err != nil {
		s.logger.Warn("清理旧 meta 文件失败", "token", token, "error", err)
	}
}

// removeLegacy 删除旧落盘文件（未启用 legacyDir 时 no-op；文件不存在静默）。
func (s *StateBackedStore) removeLegacy(token string) error {
	rel := s.LegacyRelPath(token)
	if rel == "" {
		return nil
	}
	if err := s.legacyRoot.Remove(rel); err != nil && !os.IsNotExist(err) {
		s.logger.Warn("旧分享文件删除失败", "token", token, "error", err)
		return err
	}
	return nil
}

// Create 生成新的分享链接并写入 StateStore（逐 token key）。
func (s *StateBackedStore) Create(spec Spec) (*Link, error) {
	ctx := context.Background()
	// 容量上限：先清理过期条目再计数（与 *Store.Create 同语义）。
	s.CleanupExpired()

	const maxTokenRetries = 10
	var token string
	var link *Link
	for range maxTokenRetries {
		b := make([]byte, 16)
		if _, err := rand.Read(b); err != nil {
			return nil, fmt.Errorf("生成 token 失败: %w", err)
		}
		token = hex.EncodeToString(b)
		if _, err := s.st.Get(ctx, shareKey(token)); errors.Is(err, state.ErrKeyNotFound) {
			break
		}
	}
	if link == nil {
		// token 冲突重试耗尽（或全部被占用）→ 报错（对齐 *Store 语义）。
		if _, err := s.st.Get(ctx, shareKey(token)); err == nil {
			return nil, fmt.Errorf("无法生成唯一的分享 token（重试 %d 次后仍冲突）", maxTokenRetries)
		}
	}

	now := time.Now()
	link = &Link{
		Token: token, Filename: spec.Filename, TenantID: spec.TenantID, Rel: spec.Rel,
		Volume: spec.Volume, Owner: spec.Owner,
		CreatedAt: now, ExpiresAt: now.Add(spec.TTL), MaxDownloads: spec.MaxDownloads,
		OneTime: spec.OneTime, ReadOnly: spec.ReadOnly, WatermarkSeed: spec.WatermarkSeed,
		PasswordHash: spec.PasswordHash,
	}
	// 容量淘汰（与 *Store 同语义：仍满按创建时间淘汰最旧 10%）。
	keys, err := s.st.List(ctx, sharePrefix)
	if err == nil && len(keys) >= MaxShareEntries {
		if evictErr := s.evictLocked(ctx, keys); evictErr != nil {
			s.logger.Warn("分享容量淘汰失败", "error", evictErr)
		}
	}
	data, err := json.Marshal(link.ToPersist())
	if err != nil {
		return nil, fmt.Errorf("分享序列化失败: %w", err)
	}
	if err := s.st.Put(ctx, shareKey(token), data); err != nil {
		return nil, fmt.Errorf("分享 StateStore 写入失败: %w", err)
	}
	if lerr := s.removeLegacy(token); lerr != nil { // 首写迁移：旧同名文件清理（防双写残留）
		s.logger.Warn("创建分享后清理同名旧 meta 文件失败", "token", token, "error", lerr)
	}
	return link, nil
}

// evictLocked 容量淘汰：清理过期条目；仍满按创建时间淘汰最旧 10%（对齐 *Store.Create）。
func (s *StateBackedStore) evictLocked(ctx context.Context, keys []string) error {
	now := time.Now()
	var active []*Link
	for _, k := range keys {
		link, err := s.loadFromState(ctx, strings.TrimPrefix(k, sharePrefix))
		if err != nil || link == nil {
			continue
		}
		if !now.Before(link.ExpiresAt) {
			token := strings.TrimPrefix(k, sharePrefix)
			_ = s.st.Delete(ctx, k)
			s.cleanupLegacy(token)
			continue
		}
		active = append(active, link)
	}
	if len(active) < MaxShareEntries {
		return nil
	}
	sort.Slice(active, func(i, j int) bool { return active[i].CreatedAt.Before(active[j].CreatedAt) })
	evictCount := MaxShareEntries / 10
	for i := 0; i < evictCount && i < len(active); i++ {
		_ = s.st.Delete(ctx, shareKey(active[i].Token))
		s.cleanupLegacy(active[i].Token)
		s.logger.Warn("分享容量满，淘汰最旧分享（活跃链接将失效）",
			"token", active[i].Token, "created_at", active[i].CreatedAt.Format(time.RFC3339))
	}
	return nil
}

// Peek 返回指定 token 的分享链接副本，不修改状态。
func (s *StateBackedStore) Peek(token string) *Link {
	if !validShareToken(token) {
		return nil
	}
	ctx := context.Background()
	link, err := s.loadFromState(ctx, token)
	if err != nil {
		s.logger.Warn("分享 Peek 读取失败", "token", token, "error", err)
		return nil
	}
	if link == nil {
		// 双读：StateStore 未命中回退旧 meta 文件。
		link = s.loadLegacy(token)
	}
	if link == nil {
		return nil
	}
	c := *link
	return &c
}

// Consume 原子性地检查并消费一个分享链接（Downloads 计数走 CAS，冲突重试有界）。
// 一次性分享：CAS(old=cur, new=nil) 删除；限量分享：CAS 递增 Downloads。
// 返回链接信息供后续使用，如果链接无效则返回 nil。
func (s *StateBackedStore) Consume(token string) *Link {
	if !validShareToken(token) {
		return nil
	}
	ctx := context.Background()
	key := shareKey(token)
	for range maxConsumeRetries {
		if result, retry := s.consumeOnce(ctx, key, token); !retry {
			return result
		}
	}
	s.logger.Warn("分享 Consume CAS 重试耗尽", "token", token)
	return nil
}

// consumeOnce 单次消费尝试：返回最终结果与是否需重试（retry=true 表示 CAS 冲突，
// 调用方按有界次数重试；retry=false 时 result 即最终消费结果）。
func (s *StateBackedStore) consumeOnce(ctx context.Context, key, token string) (res *Link, retry bool) {
	cur, err := s.st.Get(ctx, key)
	if err != nil {
		if errors.Is(err, state.ErrKeyNotFound) {
			// 双读：回退旧 meta 文件（一次性删除 + 计数型尽力而为更新）。
			return s.consumeLegacy(token), false
		}
		s.logger.Warn("分享 Consume 读取失败", "token", token, "error", err)
		return nil, false
	}
	var pl LinkPersist
	if err := json.Unmarshal(cur, &pl); err != nil {
		s.logger.Warn("分享 StateStore 值解析失败，视为已消费", "token", token, "error", err)
		return nil, false
	}
	link := pl.toLink()
	// 「过期」比较用 !Before（对齐 *Store.Consume 的 Windows 单调时钟语义）。
	if now := time.Now(); !now.Before(link.ExpiresAt) {
		_ = s.st.Delete(ctx, key) // 过期即删除（CAS 不必要：过期由时间推进保证）
		s.cleanupLegacy(token)
		return nil, false
	}
	if link.MaxDownloads > 0 && link.Downloads >= link.MaxDownloads {
		_ = s.st.Delete(ctx, key)
		s.cleanupLegacy(token)
		return nil, false
	}
	if link.OneTime {
		// 一次性：CAS(old=cur, new=nil)——防并发双消费。
		if result, done := s.consumeOneTimeCAS(ctx, key, token, cur, link); done {
			return result, false
		}
		return nil, true // 冲突重试（他人已消费/已改）
	}
	// 计数递增：CAS(old=cur, new=bumped)。
	if result, done := s.consumeBumpCountCAS(ctx, key, token, cur, pl, link); done {
		return result, false
	}
	return nil, true // 冲突重试（并发消费，读取最新再改）
}

// consumeOneTimeCAS 一次性分享消费：CAS(old=cur, new=nil) 删除，防并发双消费。
// done=false 表示 CAS 冲突（他人已消费/已改），由调用方继续重试。
func (s *StateBackedStore) consumeOneTimeCAS(ctx context.Context, key, token string, cur []byte, link *Link) (result *Link, done bool) {
	// 先删旧 meta 同名残留（双读回退路径）：删除失败则 fail-closed 拒绝消费，
	// 否则 StateStore 键删后回退旧文件可被再次消费（一次性承诺失效）。
	if lerr := s.removeLegacy(token); lerr != nil {
		return nil, true
	}
	if cerr := s.st.CAS(ctx, key, cur, nil); cerr == nil {
		return link, true
	} else if errors.Is(cerr, state.ErrCASMismatch) {
		return nil, false
	} else {
		s.logger.Warn("分享一次性删除 CAS 失败", "token", token, "error", cerr)
		return nil, true
	}
}

// consumeBumpCountCAS 限量分享消费：CAS 递增 Downloads 计数（old=cur, new=bumped）。
// done=false 表示 CAS 冲突（并发消费，读取最新再改），由调用方继续重试。
func (s *StateBackedStore) consumeBumpCountCAS(ctx context.Context, key, token string, cur []byte, pl LinkPersist, link *Link) (result *Link, done bool) {
	newPL := pl
	newPL.Downloads++
	data, merr := json.Marshal(newPL)
	if merr != nil {
		s.logger.Warn("分享计数序列化失败", "token", token, "error", merr)
		return nil, true
	}
	if cerr := s.st.CAS(ctx, key, cur, data); cerr == nil {
		link.Downloads = newPL.Downloads
		return link, true
	} else if errors.Is(cerr, state.ErrCASMismatch) {
		return nil, false
	} else {
		s.logger.Warn("分享计数 CAS 失败", "token", token, "error", cerr)
		return nil, true
	}
}

// consumeLegacy 回退消费旧 <meta>/share/<token>.json（迁移前存量；尽力而为）。
// 一次性：删除旧文件；计数型：更新旧文件计数。StateStore 迁移后该路径不再被写。
func (s *StateBackedStore) consumeLegacy(token string) *Link {
	link := s.loadLegacy(token)
	if link == nil {
		return nil
	}
	if now := time.Now(); !now.Before(link.ExpiresAt) {
		s.cleanupLegacy(token)
		return nil
	}
	if link.MaxDownloads > 0 && link.Downloads >= link.MaxDownloads {
		s.cleanupLegacy(token)
		return nil
	}
	if link.OneTime {
		if lerr := s.removeLegacy(token); lerr != nil {
			return nil // 删除失败 fail-closed：不得授权后让链接再次可消费
		}
		return link
	}
	link.Downloads++
	if rel := s.LegacyRelPath(token); rel != "" {
		if data, err := json.Marshal(link.ToPersist()); err == nil {
			// 经卷句柄写（卷决定是否加密）。
			if w, werr := rootfs.WriteUserVisible(s.legacyRoot, rel, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600); werr == nil {
				_, _ = w.Write(data)
				_ = w.Close()
			}
		}
	}
	return link
}

// List 返回所有分享链接的副本（StateStore 全量 + 旧 meta 补列）。
func (s *StateBackedStore) List(owner string) []*Link {
	ctx := context.Background()
	seen := map[string]bool{}
	result := make([]*Link, 0)
	result = s.listFromState(ctx, owner, seen, result)
	result = s.listFromLegacy(owner, seen, result)
	return result
}

// listFromState 从 StateStore 列出 owner 可见的分享链接（追加到 result，seen 表去重）。
func (s *StateBackedStore) listFromState(ctx context.Context, owner string, seen map[string]bool, result []*Link) []*Link {
	keys, err := s.st.List(ctx, sharePrefix)
	if err == nil {
		for _, k := range keys {
			token := strings.TrimPrefix(k, sharePrefix)
			link, lerr := s.loadFromState(ctx, token)
			if lerr != nil || link == nil {
				continue
			}
			if owner != "" && link.Owner != owner {
				continue
			}
			seen[token] = true
			cp := *link
			result = append(result, &cp)
		}
	}
	return result
}

// listFromLegacy 从旧 meta 目录补列迁移前存量分享（StateStore 未命中且未在 seen 表中的）。
func (s *StateBackedStore) listFromLegacy(owner string, seen map[string]bool, result []*Link) []*Link {
	// 旧 meta 补列（迁移前存量在 StateStore 尚未写入时的可见性）。
	if s.legacyRoot != nil {
		entries, rerr := s.legacyRoot.ReadDir(s.legacyRel)
		if rerr == nil {
			for _, e := range entries {
				if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
					continue
				}
				token := strings.TrimSuffix(e.Name(), ".json")
				result = s.listLegacyEntry(owner, token, seen, result)
			}
		}
	}
	return result
}

// listLegacyEntry 处理单个旧 meta 分享文件：有效且 owner 匹配的追加到 result（seen 表去重）。
func (s *StateBackedStore) listLegacyEntry(owner, token string, seen map[string]bool, result []*Link) []*Link {
	if seen[token] {
		return result
	}
	link := s.loadLegacy(token)
	if link == nil {
		return result
	}
	if owner != "" && link.Owner != owner {
		return result
	}
	seen[token] = true
	cp := *link
	result = append(result, &cp)
	return result
}

// Revoke 删除指定 token 的分享链接（StateStore + 旧 meta 双删）。
// 多租户：owner 非空时必须与链接创建者一致，否则拒绝。
func (s *StateBackedStore) Revoke(token, owner string) error {
	if !validShareToken(token) {
		return fmt.Errorf("分享链接不存在: %s", token)
	}
	ctx := context.Background()
	link, err := s.loadFromState(ctx, token)
	if err != nil {
		return fmt.Errorf("分享链接不存在: %s", token)
	}
	if link == nil {
		link = s.loadLegacy(token)
	}
	if link == nil {
		return fmt.Errorf("分享链接不存在: %s", token)
	}
	if owner != "" && link.Owner != owner {
		return fmt.Errorf("分享链接不存在: %s", token) // 跨租户视为不存在（防枚举）
	}
	// 先删旧 meta（删除失败即返回错误，不删除 StateStore 键：否则双读回退旧文件会复活）。
	if lerr := s.removeLegacy(token); lerr != nil {
		return fmt.Errorf("分享旧 meta 删除失败: %w", lerr)
	}
	if derr := s.st.Delete(ctx, shareKey(token)); derr != nil {
		return fmt.Errorf("分享 StateStore 删除失败: %w", derr)
	}
	return nil
}

// CleanupExpired 清理所有已过期的分享链接（StateStore 全量 + 旧 meta 目录扫描）。
func (s *StateBackedStore) CleanupExpired() {
	ctx := context.Background()
	now := time.Now()
	s.cleanupExpiredFromState(ctx, now)
	s.cleanupExpiredFromLegacy(now)
}

// cleanupExpiredFromState 清理 StateStore 中已过期/消费完的分享条目。
func (s *StateBackedStore) cleanupExpiredFromState(ctx context.Context, now time.Time) {
	keys, err := s.st.List(ctx, sharePrefix)
	if err == nil {
		for _, k := range keys {
			token := strings.TrimPrefix(k, sharePrefix)
			link, lerr := s.loadFromState(ctx, token)
			if lerr != nil || link == nil {
				continue
			}
			if !now.Before(link.ExpiresAt) || (link.MaxDownloads > 0 && link.Downloads >= link.MaxDownloads) {
				_ = s.st.Delete(ctx, k)
				s.cleanupLegacy(token)
			}
		}
	}
}

// cleanupExpiredFromLegacy 清理旧 meta 目录中已过期/消费完的分享文件。
func (s *StateBackedStore) cleanupExpiredFromLegacy(now time.Time) {
	if s.legacyRoot == nil {
		return
	}
	entries, rerr := s.legacyRoot.ReadDir(s.legacyRel)
	if rerr != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		link := s.loadLegacy(strings.TrimSuffix(e.Name(), ".json"))
		if link == nil {
			continue
		}
		if !now.Before(link.ExpiresAt) || (link.MaxDownloads > 0 && link.Downloads >= link.MaxDownloads) {
			s.cleanupLegacy(link.Token)
		}
	}
}

// Stop 无后台 goroutine（与 *Store 兼容签名）。
func (s *StateBackedStore) Stop() { /* 无后台 goroutine：状态后端无需清理 */ }

// LegacyRoot 返回旧 meta 目录绑定的存储根（未装配 = nil）。
func (s *StateBackedStore) LegacyRoot() *storage.Root { return s.legacyRoot }

// LegacyRel 返回旧 meta 目录的相对路径。
func (s *StateBackedStore) LegacyRel() string { return s.legacyRel }

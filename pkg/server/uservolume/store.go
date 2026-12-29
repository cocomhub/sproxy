// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package uservolume

// user_volume_store.go 实现用户自有卷（per-owner volume）的持久化：每 owner 的
// volume 元数据存 `<storage_root>/<owner>/meta/volume/<name>.json`（仿凭据 store
// 布局与原子写）。重启后由 ScanRestore 扫描恢复（装配层并入 registry.Set）。
//
// 用户卷（用户 2026-09-17 确认）：仅外部类型（baidupcs 等 backend 插件注册的）、
// 独立卷容量（vol_capacity 不计 owner 配额）、owner 专属（跨用户 404 防枚举）。
//
// 与凭据 store（pkg/accesskey.CredentialStore）同构：临时文件 + fsync + rename 原子写，
// per-owner 锁串行化防 Windows 并发 rename 覆盖。

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/cocomhub/sproxy/internal/atomicfile"
	"github.com/cocomhub/sproxy/pkg/accesskey"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/volume"
)

// Volume 是用户自有卷的持久化描述（JSON 友好）。
type Volume struct {
	Name     string `json:"name"`
	Type     string `json:"type"` // 卷后端类型（仅外部类型：baidupcs 等已注册 backend）
	Owner    string `json:"owner"`
	Capacity int64  `json:"capacity"` // 独立卷容量（0 = 不限制）
	// Usage 是本系统当前已占用该卷的字节（C3 查询 API 填充；0 = 无计数/未装配）。
	Usage int64          `json:"usage,omitempty"`
	Extra map[string]any `json:"extra,omitempty"` // 类型特有配置（bduss/baidu_root/binary_path/local_root）
	// ExtraEnc 是 Extra 的加密信封（base64：nonce || AES-256-GCM 密文）。
	// masterKey 启用时落盘（明文 Extra 不落盘）；旧文件/未启用时为空（读明文 Extra）。
	ExtraEnc string `json:"extra_enc,omitempty"`
	// ACL 是卷访问控制（2026-10-06 S1 修复）：新创建/恢复的用户卷**强制**注入
	// Mode=Allow + 单 owner 白名单（owner-only，防跨 owner 数据面越权）。**已存卷零值
	// 兼容**：旧文件无该字段读回零值 ACL（Mode=="" = 默认开放），维持现状不静默收紧
	// 既有共享卷；新卷 owner-only 语义由创建/恢复路径注入保证。
	ACL volume.ACL `json:"acl"`
}

// VolumeFrom 把 store 持久化模型转换为 pkg/volume.Volume（装配/拆除共用）。
// Owner 不落入 volume.Volume（卷集无 owner 字段）；owner 归属校验由装配层闭包查 store 完成。
func VolumeFrom(uv Volume) volume.Volume {
	return volume.Volume{
		Name:     uv.Name,
		Owner:    uv.Owner,
		Type:     uv.Type,
		Capacity: uv.Capacity,
		Extra:    uv.Extra,
		ACL:      uv.ACL, // 保留持久化 ACL（新卷 owner-only；已存卷零值 = 开放，兼容不收紧）
	}
}

// Store 把每 owner 的卷元数据持久化到
// `<root>/<owner>/meta/volume/<name>.json`。
//
// 敏感字段保护（审查 P2，2026-09-23）：Extra 可能含后端凭据（bduss/access_key_secret 等），
// 此前 JSON 明文落盘（与凭据 store 的 AESGCM 加密不一致）。本修复：
//   - masterKey 非 nil 时，Create 前把 Extra 加密为 `extra_enc`（base64 信封：
//     nonce || AES-256-GCM 密文），落盘不含明文 Extra；Get/List 解密回填 Extra。
//   - masterKey 为 nil（旧装配/未启用 credential_store.encrypt）时保持明文兼容
//     （旧文件可读；新写仍明文——运维应配 master_key_file 后重启启用加密）。
//   - 权限：目录 0755、文件 0600（此前 0644）——未启用加密时也降低暴露面。
type Store struct {
	root      string
	masterKey []byte     // 32B AES-256 master key（nil = 不加密，旧行为）
	muMu      sync.Mutex // 守卫 ownerLocks map
	// ownerLocks 是 owner → 该 owner 的写锁（每 owner 独立串行化原子写，
	// 防 Windows 并发 rename 到同文件 Access denied；跨 owner 不互斥）。
	ownerLocks map[string]*sync.Mutex
	// indexOnce/byName 是**按卷名的惰性索引**（首查时 ScanRestore 一次，之后由 Create/
	// Delete 增量维护）。
	//
	// 为什么需要它：缓存装饰器在 `capacity.WrapStorageVolume` 内部按**卷名**解析卷
	// `extra`（拿不到 owner），且建卷/恢复时序早于 `Set` 注册 ⇒ 需要一份按名的卷事实
	// 来源。全部 owner 之间的扁平命名空间无法区分重名 ⇒ 重名按 nil 哨兵处理（查不到，
	// 消费方 fail-open 不缓存）。
	indexOnce sync.Once
	// byName 的值是**卷事实副本**（含 owner）：nil = 卷名冲突（无法唯一归属）。
	byName map[string]*IndexedVolume
	// byKey 是 (owner, name) → 卷事实索引（用户维度命名空间：不同 owner 同名互不覆盖）。
	byKey map[string]*IndexedVolume
	// createFailHook 是测试注入的 Create 失败点（生产恒 nil；参数 owner/name）。
	// 用于覆盖「非重名失败必须撤销缓存登记」的分支（MkdirAll/原子写等真实失败难以
	// 跨平台稳定构造）。
	createFailHook func(owner, name string) error
}

// IndexedVolume 是按名索引条目：卷事实 + 所属 owner。
//
// 为什么额外记 owner：删除只需要摘掉**同一 owner** 的条目——不同 owner 的同名卷是
// 两条独立记录，按名字删除会把别人的卷从索引里抹掉。
type IndexedVolume struct {
	owner string
	vol   Volume
}

// New 创建绑定到存储根（storage_root）的 store。owner 目录在
// <root>/<owner>/meta/volume/ 下（meta 桶仿凭据布局）。masterKey 可选：非 nil 时
// Extra 加密落盘（对齐凭据 store），nil 时明文（旧行为/未启用加密）。
func New(root string, masterKey ...[]byte) *Store {
	s := &Store{root: root, ownerLocks: map[string]*sync.Mutex{}}
	if len(masterKey) > 0 && len(masterKey[0]) == 32 {
		s.masterKey = masterKey[0]
	}
	return s
}

// lockFor 返回 owner 的写锁（懒创建）。
func (s *Store) lockFor(owner string) *sync.Mutex {
	s.muMu.Lock()
	defer s.muMu.Unlock()
	l, ok := s.ownerLocks[owner]
	if !ok {
		l = &sync.Mutex{}
		s.ownerLocks[owner] = l
	}
	return l
}

// dirFor 返回 owner 的卷目录（<root>/<owner>/meta/volume/）。
func (s *Store) dirFor(owner string) string {
	return filepath.Join(s.root, owner, "meta", "volume")
}

// Root 返回用户卷 store 的存储根（counter 持久化用：<root>/<owner>/meta/volume/<name>.capacity（非 .json，避开 store 扫描））。
func (s *Store) Root() string { return s.root }

// PathFor 返回 owner 的卷文件路径。
func (s *Store) PathFor(owner, name string) string {
	return filepath.Join(s.dirFor(owner), name+".json")
}

// validate 校验卷描述（创建时）：owner/name 非空且为合法段名（无路径穿越），
// type 非空（外部类型校验在 API 层）。
func (s *Store) validate(owner string, v Volume) error {
	if !storage.ValidSegmentName(owner) {
		return fmt.Errorf("用户卷 store: 非法 owner %q", owner)
	}
	if !storage.ValidSegmentName(v.Name) {
		return fmt.Errorf("用户卷 store: 非法卷名 %q（拒绝路径穿越/非法字符）", v.Name)
	}
	if strings.TrimSpace(v.Type) == "" {
		return fmt.Errorf("用户卷 store: 卷 %q type 为空（仅外部类型：baidupcs 等）", v.Name)
	}
	return nil
}

// Create 持久化新卷（原子写）。重名 → 明确错误；owner 目录自动创建。
// masterKey 非 nil 时 Extra 加密落盘（extra_enc），明文 Extra 不落盘。
func (s *Store) Create(owner string, v Volume) error {
	if err := s.validate(owner, v); err != nil {
		return err
	}
	v.Owner = owner // owner 以参数为准（防描述字段篡改）
	lock := s.lockFor(owner)
	lock.Lock()
	defer lock.Unlock()
	if s.createFailHook != nil {
		if herr := s.createFailHook(owner, v.Name); herr != nil {
			return herr
		}
	}
	if err := os.MkdirAll(s.dirFor(owner), 0o755); err != nil {
		return fmt.Errorf("用户卷 store: 创建目录失败: %w", err)
	}
	path := s.PathFor(owner, v.Name)
	if _, err := os.Stat(path); err == nil {
		return fmt.Errorf("用户卷 store: 卷 %q（owner %q）已存在", v.Name, owner)
	}
	// 敏感 Extra 加密（审查 P2）：masterKey 非 nil 时把 Extra JSON 封进 extra_enc，
	// 落盘不含明文 Extra（对齐凭据 store EncryptWithKey）。nil 时明文兼容（旧装配）。
	// 索引副本在加密**之前**取：加密时 v.Extra 被置 nil（落盘只留 extra_enc），
	// 索引必须保留明文 Extra，否则缓存装饰按名解析时看不到 extra.cache。
	indexed := Volume{Name: v.Name, Type: v.Type, Owner: v.Owner, Capacity: v.Capacity,
		Extra: v.Extra, ACL: v.ACL}
	if s.masterKey != nil && len(v.Extra) > 0 {
		if enc, err := s.encryptExtra(v.Extra); err != nil {
			return fmt.Errorf("用户卷 store: 加密 Extra 失败: %w", err)
		} else {
			v.ExtraEnc = enc
			v.Extra = nil
		}
	}
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("用户卷 store: 序列化失败: %w", err)
	}
	if werr := s.writeFileAtomic(path, data); werr != nil {
		return werr
	}
	// 缓存装饰按卷名解析 extra：新建卷立即进入索引（否则本进程内到重启前都不缓存）。
	s.indexVolume(owner, indexed)
	return nil
}

// indexVolume 把卷登记进按名索引（索引尚未建立时先建立；建立失败则跳过）。
//
// 同名（不同 owner）已存在 ⇒ 置 nil 哨兵（查不到），与 buildIndex 的重名口径一致。
func (s *Store) indexVolume(owner string, v Volume) {
	s.indexOnce.Do(s.buildIndex)
	s.muMu.Lock()
	defer s.muMu.Unlock()
	if s.byKey == nil {
		s.byKey = map[string]*IndexedVolume{}
	}
	s.byKey[indexVolumeKey(owner, v.Name)] = &IndexedVolume{owner: owner, vol: v}
	if s.byName == nil {
		return
	}
	if prev, dup := s.byName[v.Name]; dup && (prev == nil || prev.owner != owner) {
		s.byName[v.Name] = nil // 重名：无法唯一归属（含既有 nil 哨兵）
		return
	}
	s.byName[v.Name] = &IndexedVolume{owner: owner, vol: v}
}

// indexVolumeKey 计算用户维度卷索引键（owner + NUL + name；owner/name 不含 NUL）。
func indexVolumeKey(owner, name string) string { return owner + "\x00" + name }

// IndexedVolumeFor 按 (owner, name) 返回用户卷（用户维度命名空间查询；不同 owner 同名互不干扰）。
func (s *Store) IndexedVolumeFor(owner, name string) (*Volume, bool) {
	s.indexOnce.Do(s.buildIndex)
	s.muMu.Lock()
	entry := s.byKey[indexVolumeKey(owner, name)]
	s.muMu.Unlock()
	if entry == nil {
		return nil, false
	}
	uv := entry.vol
	return &uv, true
}

// IndexedVolume 按**卷名**返回用户卷（进程内只读索引，首次调用时建立）。
//
// 与 `Get(owner,name)` 的差异：寻址键是卷名而非 (owner,name)——缓存装饰发生在
// `capacity.WrapStorageVolume` 内部，拿不到 owner。重名（不同 owner 建了同名卷）无法
// 唯一归属 ⇒ 返回 (nil, false)（消费方 fail-open，不做猜测）。
//
// 索引只在首次调用时扫描一次（`ScanRestore`），之后只读；运行期新建卷由 `Create` 补登。
// 索引建立失败 ⇒ 返回 (nil, false)（缓存是加速层，绝不因索引问题阻断业务）。
func (s *Store) IndexedVolume(name string) (*Volume, bool) {
	s.indexOnce.Do(s.buildIndex)
	s.muMu.Lock()
	entry, ok := s.byName[name]
	s.muMu.Unlock()
	if !ok || entry == nil {
		return nil, false
	}
	uv := entry.vol
	return &uv, true
}

// buildIndex 扫描全部用户卷并建立「卷名 → 卷事实」索引（重名记为 nil 哨兵 ⇒ 查不到）。
func (s *Store) buildIndex() {
	uvs, err := s.ScanRestore()
	if err != nil {
		return // 索引不可用：IndexedVolume 恒 miss（fail-open）
	}
	idx := make(map[string]*IndexedVolume, len(uvs))
	byKey := make(map[string]*IndexedVolume, len(uvs))
	for i := range uvs {
		uv := uvs[i]
		entry := &IndexedVolume{owner: uv.Owner, vol: uv}
		byKey[indexVolumeKey(uv.Owner, uv.Name)] = entry
		if _, dup := idx[uv.Name]; dup {
			idx[uv.Name] = nil // 重名：无法唯一归属（查不到）
			continue
		}
		idx[uv.Name] = entry
	}
	s.muMu.Lock()
	s.byName = idx
	s.byKey = byKey
	s.muMu.Unlock()
}

// Get 读取指定卷；不存在返回 (nil, nil)。
// masterKey 非 nil 且落盘含 extra_enc 时解密回填 Extra；无 extra_enc（明文旧文件）
// 直接读 Extra（旧装配兼容）；解密失败 fail-closed（返回错误，不静默返回明文）。
func (s *Store) Get(owner, name string) (*Volume, error) {
	if !storage.ValidSegmentName(owner) || !storage.ValidSegmentName(name) {
		return nil, nil
	}
	data, err := os.ReadFile(s.PathFor(owner, name))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("用户卷 store: 读取 %s 失败: %w", s.PathFor(owner, name), err)
	}
	var v Volume
	if err := json.Unmarshal(data, &v); err != nil {
		return nil, fmt.Errorf("用户卷 store: 解析 %s 失败（文件损坏，拒绝静默覆盖）: %w", s.PathFor(owner, name), err)
	}
	if v.ExtraEnc != "" {
		if s.masterKey == nil {
			return nil, fmt.Errorf("用户卷 store: 卷 %q 含加密 Extra 但未配置 master_key（无法解密）", name)
		}
		extra, err := s.decryptExtra(v.ExtraEnc)
		if err != nil {
			return nil, fmt.Errorf("用户卷 store: 解密卷 %q Extra 失败: %w", name, err)
		}
		v.Extra = extra
	}
	return &v, nil
}

// encryptExtra 把 Extra（map）JSON 序列化后用 masterKey 加密为 base64 信封。
func (s *Store) encryptExtra(extra map[string]any) (string, error) {
	data, err := json.Marshal(extra)
	if err != nil {
		return "", err
	}
	enc, err := accesskey.EncryptWithKey(s.masterKey, data)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(enc), nil
}

// decryptExtra 解密 extra_enc（base64 信封 → JSON → map）。
func (s *Store) decryptExtra(enc string) (map[string]any, error) {
	raw, err := base64.StdEncoding.DecodeString(enc)
	if err != nil {
		return nil, fmt.Errorf("base64 解码失败: %w", err)
	}
	plain, err := accesskey.DecryptWithKey(s.masterKey, raw)
	if err != nil {
		return nil, err
	}
	var extra map[string]any
	if err := json.Unmarshal(plain, &extra); err != nil {
		return nil, err
	}
	return extra, nil
}

// ListByOwner 返回 owner 的全部卷（按名排序）。
func (s *Store) ListByOwner(owner string) ([]Volume, error) {
	if !storage.ValidSegmentName(owner) {
		return nil, nil
	}
	dir := s.dirFor(owner)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("用户卷 store: 扫描 %s 失败: %w", dir, err)
	}
	out := make([]Volume, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		name := strings.TrimSuffix(e.Name(), ".json")
		v, err := s.Get(owner, name)
		if err != nil {
			return nil, err
		}
		if v != nil {
			out = append(out, *v)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Delete 删除指定卷；不存在 → 明确错误（fail-closed：静默 no-op 会掩盖调用方卷名笔误）。
func (s *Store) Delete(owner, name string) error {
	if !storage.ValidSegmentName(owner) || !storage.ValidSegmentName(name) {
		return fmt.Errorf("用户卷 store: 非法 owner/卷名 %q/%q", owner, name)
	}
	lock := s.lockFor(owner)
	lock.Lock()
	defer lock.Unlock()
	path := s.PathFor(owner, name)
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("用户卷 store: 卷 %q（owner %q）不存在", name, owner)
		}
		return fmt.Errorf("用户卷 store: 检查 %s 失败: %w", path, err)
	}
	// path 由 PathFor 从入口 242 行 ValidSegmentName 校验后的 owner/name 段构造，
	// Sonar 无法建模该自定义消毒函数（Create/List 同构防护）。
	v, _ := s.Get(owner, name)              // 删除后无法再读；失败不影响删除（快照清理是 best-effort）
	if err := os.Remove(path); err != nil { // NOSONAR
		return fmt.Errorf("用户卷 store: 删除 %s 失败: %w", path, err)
	}
	if v != nil {
		// 默认索引快照与卷同生命周期：路径由节点推导、不落 store，删除卷时一并回收，
		// 避免同名重建命中指向已删内容的旧索引（显式配置路径由 helper 跳过）。
		_ = RemoveDefaultSecretSnapshot(s.root, owner, name, v.Type, v.Extra, true)
	}
	s.ForgetIndexedVolume(owner, name)
	return nil
}

// ForgetIndexedVolume 把**本 owner** 的卷从按名索引中移除（删除成功后调用；索引未建立
// 时为空操作）。不同 owner 的同名卷不受影响；删除后按 byKey 重新计算按名归属：
// 恰好剩一个 owner 的唯一卷 ⇒ 恢复可按名查到（旧实现遇到重名 nil 哨兵直接 return，
// 存活卷直到进程重启都不可按名解析）；仍重名 ⇒ 继续 nil fail-closed；无剩余 ⇒ 删除键。
func (s *Store) ForgetIndexedVolume(owner, name string) {
	s.muMu.Lock()
	defer s.muMu.Unlock()
	delete(s.byKey, indexVolumeKey(owner, name))
	var sole *IndexedVolume
	n := 0
	for _, e := range s.byKey {
		if e != nil && e.vol.Name == name {
			sole = e
			n++
		}
	}
	switch n {
	case 0:
		delete(s.byName, name)
	case 1:
		s.byName[name] = sole
	default:
		s.byName[name] = nil
	}
}

// ScanRestore 扫描全部 owner 的 meta/volume/，返回全部用户卷（重启装配恢复用）。
// 扫描过滤内部目录（.__ / __ 前缀，仿 storage.ListOwners）。
func (s *Store) ScanRestore() ([]Volume, error) {
	baseEntries, err := os.ReadDir(s.root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("用户卷 store: 扫描根 %s 失败: %w", s.root, err)
	}
	var out []Volume
	for _, e := range baseEntries {
		if !e.IsDir() {
			continue
		}
		owner := e.Name()
		if !storage.ValidSegmentName(owner) {
			continue
		}
		if strings.HasPrefix(owner, ".__") || strings.HasPrefix(owner, "__") {
			continue // 内部目录，非租户根
		}
		vols, err := s.ListByOwner(owner)
		if err != nil {
			return nil, err
		}
		out = append(out, vols...)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Owner != out[j].Owner {
			return out[i].Owner < out[j].Owner
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

// writeFileAtomic 用「临时文件 + fsync + rename」原子写（防 Windows 并发 rename 覆盖）。
// 调用方须已持有 owner 锁。文件权限 0600（审查 P2：Extra 可能含凭据，收紧默认权限）。
func (s *Store) writeFileAtomic(path string, data []byte) error {
	// path 由 Create 入口 validate（101 行 ValidSegmentName）后的段构造；
	// 临时文件亦落在该目录内，Sonar 无法建模消毒函数。
	return atomicfile.WriteFile(path, data, 0o600)
}

// SetCreateFailHook 注入 Create 的失败点（**仅供测试**：跨平台难以稳定构造真实写失败）。
//
// 名字前缀 Set + 参数文档说明「仅测试」，与 `NewForTest` 同一策略：
// 不导出私有字段（会破坏不变量），而提供一个**明确用途**的入口。
func (s *Store) SetCreateFailHook(fn func(owner, name string) error) {
	if s == nil {
		return
	}
	s.createFailHook = fn
}

// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// 编解码与原子写（decode*/writeStateFileAtomic/Entry.Ref/cloneEntry）（state.go 拆分，2026-12，纯搬移）。
package cache

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
)

// stateBasePath 返回状态库主路径去掉扩展名后的前缀（分片/侧文件共用）。
func stateBasePath(path string) string {
	return strings.TrimSuffix(path, filepath.Ext(path))
}

// shardDirSuffix 是分片子目录后缀（`<base>.d`），与任何池的主文件名不同域。
const shardDirSuffix = ".d"

// shardName 返回盘索引对应的分片相对名（相对状态目录，"/" 分隔）：
// `<base>.d/<idx>.json`。
func (s *Store) shardName(idx int) string {
	return filepath.Base(stateBasePath(s.path)) + shardDirSuffix + "/" + strconv.Itoa(idx) + ".json"
}

// localOnlyPath 返回 awaiting_upload 侧文件路径。
func (s *Store) localOnlyPath() string { return stateBasePath(s.path) + ".awaiting_upload.json" }

// accessPath 返回 access 侧文件路径。
func (s *Store) accessPath() string { return stateBasePath(s.path) + ".access.json" }

// validShardName 报告清单里的分片名是否可安全读取：必须是**本池分片子目录**下的
// `<N>.json`（`<base>.d/<N>.json`），`<N>` 是规范十进制盘索引。
//
// 分片放在独立子目录而非与池主文件同域（旧形态 `<base>.s<N>.json` 恰是兄弟池 `p.s<N>`
// 的主文件名 ⇒ parser differential / 跨池污染），因此这里**拒绝**任何平铺名。
func (s *Store) validShardName(name string) bool {
	if name == "" || strings.ContainsRune(name, '\\') || strings.ContainsRune(name, 0) {
		return false
	}
	parts := strings.Split(name, "/")
	if len(parts) != 2 {
		return false
	}
	if parts[0] != filepath.Base(stateBasePath(s.path))+shardDirSuffix {
		return false
	}
	stem, ok := strings.CutSuffix(parts[1], ".json")
	if !ok || stem == "" {
		return false
	}
	idx, err := strconv.Atoi(stem)
	return err == nil && idx >= 0 && strconv.Itoa(idx) == stem
}

// assertNotForeignShardPath 在启动期对「状态库路径本身是别池分片形态」给出告警：
// 父目录以 `.d` 结尾且文件名是纯数字 ⇒ 该路径看起来是某个池的分片子目录内容。
func assertNotForeignShardPath(path string) {
	dir := filepath.Base(filepath.Dir(path))
	stem := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	if !strings.HasSuffix(dir, shardDirSuffix) {
		return
	}
	if _, err := strconv.Atoi(stem); err == nil {
		slog.Warn("缓存状态库路径疑似为其它池的分片文件（配置错误？），本池仍按主文件处理",
			"path", path)
	}
}

// decodeEntryFile 流式解码 {"version":N,"entries":[...],"shards":[...]}。
//
// 关键语义：**中途失败也返回已解出的条目**（调用方保留它们并告警），并受 limit 条数上限
// 保护（超限置 truncated 且停止读取）。这保证超大/部分损坏的快照不会导致整库丢弃。
func decodeEntryFile(r io.Reader, limit int) (stateFileData, error) {
	var out stateFileData
	dec := json.NewDecoder(r)
	if err := expectDelim(dec, '{', "cache: 状态文件不是 JSON 对象"); err != nil {
		return out, err
	}
	for dec.More() {
		key, err := nextFieldKey(dec)
		if err != nil {
			return out, err
		}
		truncated, err := decodeField(dec, key, limit, &out)
		if err != nil {
			return out, err
		}
		if truncated {
			return out, nil
		}
	}
	return out, nil
}

// expectDelim 读取下一个 token 并要求它是指定分隔符（否则返回 msg 描述的错误）。
func expectDelim(dec *json.Decoder, want json.Delim, msg string) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if d, ok := tok.(json.Delim); !ok || d != want {
		return errors.New(msg)
	}
	return nil
}

// nextFieldKey 读取对象的下一个字段名。
func nextFieldKey(dec *json.Decoder) (string, error) {
	tok, err := dec.Token()
	if err != nil {
		return "", err
	}
	key, _ := tok.(string)
	return key, nil
}

// decodeField 解码一个字段；truncated=true 表示 entries 达到条数上限，调用方应停止读取。
func decodeField(dec *json.Decoder, key string, limit int, out *stateFileData) (truncated bool, err error) {
	switch key {
	case "version":
		return false, dec.Decode(&out.version)
	case "gen":
		return false, dec.Decode(&out.gen)
	case "entries":
		if derr := decodeEntriesArray(dec, limit, out); derr != nil {
			return false, derr
		}
		return out.truncated, nil
	case "shards":
		out.shardsSeen = true
		return false, dec.Decode(&out.shards)
	case "locals_complete":
		return false, dec.Decode(&out.localsComplete)
	case "layout":
		return false, dec.Decode(&out.layout)
	default:
		var skip json.RawMessage
		return false, dec.Decode(&skip)
	}
}

// decodeEntriesArray 逐条解码 entries 数组（不把整个数组读进内存）。
func decodeEntriesArray(dec *json.Decoder, limit int, out *stateFileData) error {
	if err := expectDelim(dec, '[', "cache: 状态文件 entries 不是数组"); err != nil {
		return err
	}
	for dec.More() {
		if limit > 0 && len(out.entries) >= limit {
			out.truncated = true
			return nil
		}
		var e Entry
		if derr := dec.Decode(&e); derr != nil {
			return derr
		}
		out.entries = append(out.entries, e)
	}
	_, err := dec.Token() // 消费 ']'
	return err
}

// stateTempPrefix 返回 path 这个状态库**专属**的临时文件前缀（`.cache-state-<tag>-`）。
//
// tag 取文件名去扩展名（如 `default.json` → `default`）；名字过长或含非安全字符时退化为
// 文件名的定长短哈希，保证临时文件名不超过文件系统段名上限且不引入通配/分隔歧义。
// **tag 禁止含 `-`**：前缀以 `-` 收尾，若 tag 自身可含 `-`，池名成前缀关系时（`cache` 与
// `cache-2`）两者前缀会互相包含，清理一个池会误删另一个池的临时文件。
func stateTempPrefix(path string) string {
	return stateTempBase + stateTempTag(filepath.Base(path)) + "-"
}

// stateTempTag 由状态库文件名导出临时文件名里的池标识。
func stateTempTag(base string) string {
	tag := strings.TrimSuffix(base, filepath.Ext(base))
	if tag != "" && len(tag) <= stateTempTagMaxLen && safeStateTempTag(tag) {
		return tag
	}
	sum := sha256.Sum256([]byte(base))
	return hex.EncodeToString(sum[:])[:stateTempTagHashLen]
}

// safeStateTempTag 报告 tag 只含文件名安全字符（字母/数字/`_`/`.`），可原样嵌入临时文件名。
//
// 刻意**不接受 `-`**：它是前缀的终止符，允许它会让「标签 A 是标签 B 前缀」成为可能，
// 从而破坏「本池前缀不覆盖其它池临时文件」的边界（hit 即退化哈希，代价只是可读性）。
func safeStateTempTag(tag string) bool {
	if strings.ContainsRune(tag, '-') {
		return false
	}
	for _, r := range tag {
		switch {
		case r >= '0' && r <= '9', r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r == '_', r == '.':
		default:
			return false
		}
	}
	return true
}

// writeStateFileAtomic 以「同目录临时文件 + rename」原子替换 path，权限 0600。
//
// 临时文件名用**池级前缀**（而非目标文件名派生），因此本池的全部状态文件（清单/侧文件在
// 状态库目录、分片在 `<base>.d/`）的临时残留都能被重建按同一条前缀扫描命中——分片子目录
// 由 cleanStateTemps 一并扫描；同目录其它池的临时文件不会被误删。
func writeStateFileAtomic(path, tempPrefix string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("cache: 创建状态库目录 %q: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, tempPrefix+"*"+stateTempSuffix)
	if err != nil {
		return fmt.Errorf("cache: 创建状态库临时文件: %w", err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }() // rename 成功后为 no-op；失败时清理残留
	if _, werr := tmp.Write(data); werr != nil {
		_ = tmp.Close()
		return fmt.Errorf("cache: 写状态库临时文件: %w", werr)
	}
	if serr := tmp.Sync(); serr != nil {
		_ = tmp.Close()
		return fmt.Errorf("cache: 同步状态库临时文件: %w", serr)
	}
	if cerr := tmp.Close(); cerr != nil {
		return fmt.Errorf("cache: 关闭状态库临时文件: %w", cerr)
	}
	if rerr := os.Rename(tmpName, path); rerr != nil {
		return fmt.Errorf("cache: 替换状态库 %q: %w", path, rerr)
	}
	return nil
}

// atomicMax 以 CAS 更新最大值（避免读-改-写竞态丢失较大的观测值）。
func atomicMax(v *atomic.Int64, n int64) {
	for {
		cur := v.Load()
		if n <= cur || v.CompareAndSwap(cur, n) {
			return
		}
	}
}

// Ref 提取条目的身份（Entry 是 EntryRef 的超集）。
//
// 唯一导出真身：状态库键、条目 IO 定位与消费层按身份查询都走它（不留同义薄封装）。
func (e Entry) Ref() EntryRef {
	return EntryRef{Owner: e.Owner, Volume: e.Volume, Path: e.Path, Part: e.Part}
}

// key 返回 EntryRef 的稳定字符串键。
//
// Owner/Volume/Path 由 EntryRef.Validate 保证不含 NUL，故 NUL 作分隔符不会歧义；
// 前缀 F/P 区分「完整条目」与「部分条目」，并编码窗口位点，两类身份永不互覆。
func (r EntryRef) key() string {
	if r.Part == nil {
		return "F\x00" + r.Owner + "\x00" + r.Volume + "\x00" + r.Path
	}
	return "P\x00" + r.Owner + "\x00" + r.Volume + "\x00" + r.Path +
		"\x00" + strconv.Itoa(r.Part.Window) +
		"\x00" + strconv.FormatInt(r.Part.Off, 10) +
		"\x00" + strconv.FormatInt(r.Part.End, 10)
}

// cloneEntry 深拷贝条目的可变字段（Part 指针），避免调用方与状态库互相污染。
func cloneEntry(e Entry) Entry {
	if e.Part != nil {
		part := *e.Part
		e.Part = &part
	}
	return e
}

// RemoveStateFiles 删除某池的**全部**状态产物（主清单 + 分片目录 + 两个侧文件）。
//
// 为什么必须成组删（2026-12-04 生产实测）：只删 `<pool>.json` 会留下
// `<pool>.d/`、`<pool>.awaiting_upload.json`、`<pool>.access.json`。生产取证：删除 `probe-cli`
// 池后 `<meta/cache>/probe-cli.awaiting_upload.json` 仍在。后果不只是磁盘泄漏 ——
// **重建同名池**时会读到旧 `awaiting_upload.json`，把早已不存在的文件当成「待补传唯一副本」
// ⇒ 删除守卫永久 409、待补传计数虚高。
//
// 路径一律从 `stateBasePath` 派生（与 codec 同源，避免手写后缀漂移）；幂等：不存在即视为成功。
// 只命中本池产物（`p.*` 不会碰到 `p2.*` 或历史平铺名 `p.s0.json`）。
func RemoveStateFiles(statePath string) error {
	var errs []error
	for _, p := range stateFileTargets(statePath) {
		if err := os.RemoveAll(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, fmt.Errorf("删除状态文件 %q: %w", p, err))
		}
	}
	return errors.Join(errs...)
}

// RemoveStateFilesIfPresent 与 RemoveStateFiles 相同，但**报告是否真的删除了东西**。
//
// 用途：运行期新建池前清「同名残留」。调用方需要区分「本来就没有残留」（静默）与
// 「清理了历史残留」（必须告警 —— 说明此前有池被删除时漏清了侧文件）。
func RemoveStateFilesIfPresent(statePath string) (bool, error) {
	found := false
	for _, p := range stateFileTargets(statePath) {
		if _, err := os.Stat(p); err == nil {
			found = true
			break
		}
	}
	if !found {
		return false, nil
	}
	return true, RemoveStateFiles(statePath)
}

// stateFileTargets 返回某池状态产物的全部路径（主清单 + 分片目录 + 两个侧文件）。
// 路径一律从 `stateBasePath` 派生，避免手写后缀漂移。
func stateFileTargets(statePath string) []string {
	base := stateBasePath(statePath)
	return []string{
		statePath,
		filepath.Join(filepath.Dir(base), filepath.Base(base)+shardDirSuffix),
		base + ".awaiting_upload.json",
		base + ".access.json",
	}
}

// stateArtifactSuffixes 是状态产物相对基名的后缀（主清单为空后缀）。
//
// 与 `stateFileTargets` 必须保持同一份清单：那边是「删」，这边是「认出」，
// 两处不一致就会出现「删了却仍被报为孤儿」或反之。
var stateArtifactSuffixes = []string{"", ".awaiting_upload.json", ".access.json"}

// ListOrphanStateBases 返回状态库目录里**不属于任何已知池**的状态产物基名（去重、升序）。
//
// 用途（2026-12-04）：让「历史删池漏清的残留」可见。生产长期存在
// `legacy-mydisk.json` / `legacy-mydisk.awaiting_upload.json` / `probe-cli.awaiting_upload.json`
// —— 完全静默，运维既不知道存在，也不知道「重建同名池会继承它们」。
//
// **只报告不删除**：目录里的文件可能对应正在使用的池（调用方给的 known 不全时会误读），
// 删除权留给「重建同名池时的自动清理」（CreatePoolRuntime）或人工。
// 目录不存在 ⇒ (nil, nil)。
func ListOrphanStateBases(storeDir string, known map[string]struct{}) ([]string, error) {
	entries, err := os.ReadDir(storeDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("读取缓存状态库目录 %q: %w", storeDir, err)
	}
	seen := map[string]struct{}{}
	for _, e := range entries {
		base := stateBaseOfDirEntry(e)
		if base == "" {
			continue
		}
		if _, ok := known[base]; ok {
			continue
		}
		seen[base] = struct{}{}
	}
	out := make([]string, 0, len(seen))
	for base := range seen {
		out = append(out, base)
	}
	sort.Strings(out)
	return out, nil
}

// stateBaseOfDirEntry 从目录项还原「状态产物所属池的基名」；非状态产物 ⇒ 空串。
//
// 后缀顺序很重要：先试较长的侧文件后缀，否则 `.json` 会把 `p.awaiting_upload.json`
// 切成 `p.awaiting_upload`，报出一个不存在的池。
func stateBaseOfDirEntry(e os.DirEntry) string {
	name := e.Name()
	if e.IsDir() {
		if trimmed, ok := strings.CutSuffix(name, shardDirSuffix); ok {
			return trimmed
		}
		return ""
	}
	for _, suffix := range stateArtifactSuffixes[1:] {
		if trimmed, ok := strings.CutSuffix(name, suffix); ok {
			return trimmed
		}
	}
	if trimmed, ok := strings.CutSuffix(name, ".json"); ok {
		return trimmed
	}
	return ""
}

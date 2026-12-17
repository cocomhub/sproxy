// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/cocomhub/sproxy/pkg/files/meta"
	"github.com/cocomhub/sproxy/pkg/pathguard"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// block_write.go 实现跨 FS 块级增量同步的服务端写会话（roadmap 4.3 P2 v2）：
// A 侧引擎对远端目标做块级差异写时，经写面链路调本会话：open（预分配 + 临时文件）→
// write（offset 写）→ close（mtime + 原子 rename 覆盖）。失败/超时 → 丢弃 tmp
// （引擎回退整文件复制——WriteFile 原子路径）。

// blockSession 是一次块级写会话（临时文件 + 锁 + 偏移游标）。
type blockSession struct {
	root       *storage.Root
	owner      string      // 归属 owner（meta 配额记账）
	route      UploadRoute // 双账本预留（close 差分结算 / abort·失败归还）
	remotePath string      // 用户可见路径（足迹查询口径）
	tmpRel     string      // 同目录临时文件（原子 rename 覆盖用）
	dstRel     string      // 目标 rel
	size       int64       // 最终大小（预分配）
	mtime      int64       // 完成时设置（UnixNano；0 = 不设置）
	f          *os.File    // 临时文件句柄（write 时使用）
	mu         sync.Mutex
	closed     bool
}

// blockSessions 是活跃块写会话表（block_id → session）。
var blockSessions = struct {
	sync.Mutex
	m map[string]*blockSession
}{m: map[string]*blockSession{}}

// blockSessionTTL 是会话超时（未 close 自动清理；防孤儿 tmp）。
const blockSessionTTL = 10 * time.Minute

// OpenBlockWrite 打开块级写会话：目标同目录创建临时文件（O_EXCL）+ 预分配 size。
// 返回会话 id（写/关引用）。目标不存在也允许（块级覆盖新文件——engine 语义）。
func (s *Service) OpenBlockWrite(ctx context.Context, owner, rel, volume string, size, mtime int64) (string, error) {
	owner = normalizeOwner(owner)
	norm, err := pathguard.ValidateFilePath(rel)
	if err != nil {
		return "", &HTTPError{Status: 400, Message: "非法路径"}
	}
	// remotePath 是用户可见路径（足迹查询口径）；norm 是卷根内的 rel（含 user/ 桶前缀）。
	remotePath := norm
	norm = filepath.ToSlash(filepath.Join("user", norm))
	// 定卷 + 双账本预留：与统一写内核的**显式卷**路径同源（RouteTarget：ACL 校验 + owner
	// Scope/卷容量池双预留、不查重——块级覆盖写语义）。块写此前**绕过配额账本**（唯一不记账
	// 的用户内容写路径），接入后 open 即预留（fail-closed）、close 差分结算、失败/超时归还。
	route, rerr := s.rt.routeTarget(ctx, owner, norm, volume, size)
	if rerr != nil {
		return "", rerr
	}
	// 后续任一失败：归还预留（防幽灵占用）。
	fail := func(err error) (string, error) {
		route.Release()
		return "", err
	}
	if route.Tenant == nil || route.Tenant.Root() == nil {
		return fail(&HTTPError{Status: 404, Message: "卷不存在"})
	}
	root := route.Tenant.Root()
	tmpRel := norm + ".block-tmp"
	// 父目录创建（同 WriteFile 语义：中间目录自动建）。
	dirRel := filepath.ToSlash(filepath.Dir(tmpRel))
	if dirRel != "." {
		if merr := root.MkdirAll(dirRel, 0o755); merr != nil {
			return fail(fmt.Errorf("块写父目录: %w", merr))
		}
	}
	// at-rest 加密卷：块写是**随机定位写**（OpenFile+WriteAt），与 GCM 流式加密不兼容——
	// 写明文会绕过 at-rest 加密（评审 P0 的块写面），故**显式拒绝**（禁静默降级）；
	// 加密卷请走分块上传（finalize 时单遍加密）或整文件上传。
	if root.IsEncrypted() {
		return fail(fmt.Errorf("块写不支持 at-rest 加密卷（GCM 不支持随机定位写）：请使用分块上传或整文件上传"))
	}
	tf, err := root.OpenFile(tmpRel, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fail(fmt.Errorf("块写会话打开临时文件: %w", err))
	}
	// 预分配（稀疏文件语义：写多少占多少）。
	if size > 0 {
		if terr := tf.Truncate(size); terr != nil {
			_ = tf.Close()
			_ = root.Remove(tmpRel)
			return fail(fmt.Errorf("块写预分配: %w", terr))
		}
	}
	sess := &blockSession{
		root: root, owner: owner, route: route, remotePath: remotePath,
		tmpRel: tmpRel, dstRel: norm, size: size, mtime: mtime, f: tf,
	}
	buf := make([]byte, 6)
	_, _ = rand.Read(buf)
	id := hex.EncodeToString(buf)
	blockSessions.Lock()
	blockSessions.m[id] = sess
	blockSessions.Unlock()
	// 超时自动清理（孤儿 tmp 防护 + 会话表摘除）。
	time.AfterFunc(blockSessionTTL, func() { expireBlockSession(id, sess) })
	return id, nil
}

// expireBlockSession 是块写会话的**超时清理**（TTL 到期）：先从会话表摘除、再放弃会话。
//
// 摘除与 abort 必须**成对**：`CloseBlockWrite` 正常结束会摘除表项，而超时路径此前只 abort、
// 不摘除 ⇒ 每个超时会话在 `blockSessions.m` 永久残留一条（无界增长/内存泄漏，且拖住已关闭
// 的文件句柄与 root 引用）。摘除按「当前表项仍指向本会话」判定，避免误删同 id 的新会话
// （id 为 48 位随机，正常不会复用）。
func expireBlockSession(id string, sess *blockSession) {
	blockSessions.Lock()
	cur, ok := blockSessions.m[id]
	if ok && cur == sess {
		delete(blockSessions.m, id)
	}
	blockSessions.Unlock()
	if ok && cur == sess {
		_ = sess.abort()
	}
}

// WriteBlock 往会话写一个差异块（offset 写；越界校验）。
func (s *Service) WriteBlock(ctx context.Context, id string, offset int64, data []byte) error {
	blockSessions.Lock()
	sess, ok := blockSessions.m[id]
	blockSessions.Unlock()
	if !ok {
		return &HTTPError{Status: 404, Message: "块写会话不存在或已过期"}
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	if sess.closed {
		return &HTTPError{Status: 409, Message: "块写会话已关闭"}
	}
	if offset < 0 || offset+int64(len(data)) > sess.size {
		return &HTTPError{Status: 400, Message: "块写偏移越界"}
	}
	if _, err := sess.f.WriteAt(data, offset); err != nil {
		return fmt.Errorf("块写失败: %w", err)
	}
	return nil
}

// CloseBlockWrite 完成会话：设 mtime + 原子 rename 覆盖目标（失败丢弃 tmp）。
func (s *Service) CloseBlockWrite(ctx context.Context, id string) error {
	blockSessions.Lock()
	sess, ok := blockSessions.m[id]
	delete(blockSessions.m, id)
	blockSessions.Unlock()
	if !ok {
		return &HTTPError{Status: 404, Message: "块写会话不存在或已过期"}
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	if sess.closed {
		return nil
	}
	sess.closed = true
	// 任一后续失败：归还双账本预留 + 删 tmp（不留幽灵占用/孤儿文件）。
	fail := func(err error) error {
		_ = sess.f.Close()
		_ = sess.root.Remove(sess.tmpRel)
		sess.route.Release()
		return err
	}
	if err := sess.f.Sync(); err != nil {
		return fail(fmt.Errorf("块写 fsync: %w", err))
	}
	if err := sess.f.Close(); err != nil {
		return fail(fmt.Errorf("块写关闭: %w", err))
	}
	// 覆盖写差分 prev：旧文件的记账字节必须在 rename **之前**取——rename 之后 stat/足迹
	// 都已是新内容。（prevCharge 与 settleSize 同源：卷自报足迹优先，见其注释。）
	measuredPrev := int64(0)
	if st, serr := sess.root.Stat(sess.dstRel); serr == nil && st != nil {
		measuredPrev = st.Size()
	}
	prev := s.prevCharge(sess.route, sess.owner, sess.remotePath, measuredPrev)
	// 原子 rename 覆盖目标（storage.Root.AtomicRename 保持替换语义）。
	if err := sess.root.AtomicRename(sess.tmpRel, sess.dstRel); err != nil {
		return fail(fmt.Errorf("块写原子落位: %w", err))
	}
	// 双账本结算（与写内核同口径）：新文件 prev=0 ⇒ Commit(size)；覆盖写差分收敛
	// （见 UploadRoute.Commit）。
	sess.route.Commit(prev, s.settleSize(sess.route, sess.owner, sess.remotePath, sess.size))
	// 先应用客户端声明 mtime，再生成 sidecar：sidecar 的 MTime 取自文件当前时间，
	// 顺序反了会记录完成时刻而不是源文件时间。
	s.applyUploadMTime(sess.root, sess.dstRel, sess.dstRel, sess.mtime, s.rt.logger())
	// P1-7 修复：块级覆盖写也须重建 meta sidecar——否则旧 sidecar 描述旧内容，
	// 读路径按旧分块校验新内容恒失配 → 文件固化不可下载（直到再次成功覆盖写）。
	// meta 计算失败时删旧 sidecar 退化为 missing（读侧不校验；下次写自愈）。
	if s.rt.fileMetaEnabled() {
		if mErr := s.rt.writeMetaSidecar(ctx, sess.owner, sess.root, sess.dstRel, nil); mErr != nil {
			s.rt.logger().Warn("块写 meta 落盘失败（该文件读侧将不校验）", "file_name", sess.dstRel, "error", mErr)
			_ = sess.root.Remove(meta.MetaPath(sess.dstRel))
		}
	}
	return nil
}

// abort 放弃会话（超时/错误）：关句柄 + 归还预留 + 删 tmp。
func (sess *blockSession) abort() error {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	if sess.closed {
		return nil
	}
	sess.closed = true
	_ = sess.f.Close()
	sess.route.Release()
	return sess.root.Remove(sess.tmpRel)
}

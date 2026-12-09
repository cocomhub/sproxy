// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// manager_query.go 是**任务查询与生命周期操作**：Get/Snapshot/List（按 owner 可见性过滤）、
// CancelTask（取消 + 释放预留）、DeleteTask（删除 + 清理磁盘与台账）。//
// 拆分说明见 manager.go 顶部。

package cloud

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/cocomhub/sproxy/pkg/authn"

	"github.com/cocomhub/sproxy/pkg/audit"
	"github.com/cocomhub/sproxy/pkg/downloader"
)

func (m *CloudDownloadManager) GetTask(id, owner string) (*CloudTask, bool) {
	return m.SnapshotTask(id, owner)
}

// SnapshotTask 返回任务的快照（副本），避免并发修改导致 data race。
// 按请求者 owner 过滤：跨 owner 任务返回 (nil, false)（404 防枚举，不泄露存在性）。
func (m *CloudDownloadManager) SnapshotTask(id, owner string) (*CloudTask, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	t, ok := m.tasks[id]
	if !ok || !authn.OwnerVisible(t.Owner, owner) {
		return nil, false
	}
	return deepCopyTask(t), true
}

// ListTasks 列出任务，支持按 status 过滤与 offset/limit 分页。
// offset<0 时不偏移；limit<=0 时返回全部（兼容现有语义）。
// 排序：CreatedAt 降序 + ID 降序 tie-break。ID 含随机 4 字节 hex，CreatedAt 相等时按
// 随机值排序，但排序本身确定（同输入同输出），分页跨页仍稳定——仅同纳秒创建的任务
// 顺序不代表创建序，属可接受（创建时间戳通常唯一）。
// total 为按 status 过滤后的任务总数（不受分页影响）。
// owner 非空时只返回匹配 owner 与空 owner（全局兼容）的任务；空 owner（管理员/未认证）返回全部。
// SnapshotTasks 按 ID 列表批量取任务快照：只返回**请求者可见**者（same ownerVisible 规则，
// IDOR 防护），并一次持锁遍历——与调用方逐条调用 SnapshotTask 相比不产生嵌套 RLock
// （Go 的 RWMutex 在写者等待时嵌套 RLock 会死锁），故批量场景必须走本方法。
// 快照同样不携带运行时配额句柄（与 SnapshotTask 一致）。
func (m *CloudDownloadManager) SnapshotTasks(ids []string, owner string) []*CloudTask {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []*CloudTask
	for _, id := range ids {
		t, ok := m.tasks[id]
		if !ok || !authn.OwnerVisible(t.Owner, owner) {
			continue
		}
		out = append(out, deepCopyTask(t))
	}
	return out
}

// ListTasks 列出任务（status 过滤 + 分页）。等价于 SearchTasks("", status, ...)。
func (m *CloudDownloadManager) ListTasks(status string, offset, limit int, owner string) ([]*CloudTask, int) {
	return m.SearchTasks("", status, offset, limit, owner)
}

// SearchTasks 在**全量**任务上做文本过滤（文件名 / ID / URL / 状态，大小写不敏感），再分页。
//
// 为什么需要（2026-12-05）：Web UI 的任务搜索此前是前端本地过滤，而列表只取前 200 条 ⇒ 更早的
// 任务搜不到却显示「检索」。搜索必须由服务端在全量上做（过滤 → 排序 → 分页），`total` 是
// **匹配总数**（与 status 过滤同口径，前端据此算页数）。
//
// 与 ListTasks 共用同一条「过滤 → 排序 → 分页」实现（q 为空时行为完全一致），避免两份漂移。
// TaskFilter 是任务列表的**服务端**过滤条件（过滤与分页必须同侧）。
//
// 为什么需要（2026-12-05）：v2 控制台的「卷 / 大小」筛选项此前只作用于**前端已取回的前 200 条**
// —— 数据一多，筛选结果就不是全量结论（"假筛选"），分页计数也随之低估。过滤必须由服务端在
// 全量上做，前端只负责渲染与翻页。
type TaskFilter struct {
	// Q 是文本搜索（文件名 / ID / URL / 状态，大小写不敏感）。
	Q string
	// Status 为空 = 全部；"damaged" 是完整性状态子集（见 ListTasks 注释）。
	Status string
	// Volume 为空 = 全部卷；"__none__" = **未转存**（Transfer 为空或 Volume 为空）。
	Volume string
	// MinSize/MaxSize 是字节区间 [MinSize, MaxSize)；MaxSize<=0 表示不设上界。
	MinSize int64
	// MaxSize 是区间上界（不含）；<=0 表示不设上界。
	MaxSize int64
	// UnknownSize 为 true 时**只**匹配大小未知（TotalSize<=0）的任务，并忽略 Min/MaxSize。
	UnknownSize bool
	// Sort 是排序字段：""/"updated"（默认，UpdatedAt）/ "created" / "size" / "name"。
	Sort string
	// Since 非零时只保留 UpdatedAt >= Since 的任务（KPI「近 1 小时失败数」用它，
	// 否则前端只能对**已取回的一页**计数 —— 数量一多就少算）。
	Since time.Time
	// Order 是 "asc"/"desc"（默认 desc，与既有列表一致）。
	Order  string
	Offset int
	Limit  int
}

// QueryTasks 按 TaskFilter 过滤 + 分页，返回（页内任务, **匹配总数**）。
func (m *CloudDownloadManager) QueryTasks(f TaskFilter, owner string) ([]*CloudTask, int) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	needle := strings.ToLower(strings.TrimSpace(f.Q))
	var all []*CloudTask
	for _, t := range m.tasks {
		if !taskPassesQuery(t, f, needle, owner) {
			continue
		}
		// **必须深拷贝**（与 SnapshotTask 同源，2026-11-27 审查补漏）：浅拷贝
		// `c := *t` 会与活动任务共享 `Chunks` 底层数组（`recordChunkState` **原地改写**
		// `Chunks[i]`）与 `*Diagnostics`（`recordKeptPartial` 锁内写）。调用方（HTTP 层）
		// 在**解锁后**才 json.Marshal；快照一旦逃逸到后续步骤，就与后续锁内写无同步 ⇒ DATA RACE。
		// 直接调用（拿完即序列化）时 mutex 恰好提供了顺序，但"恰好"不能当契约。
		all = append(all, deepCopyTask(t))
	}
	sortTasks(all, f.Sort, f.Order)
	total := len(all)
	offset := f.Offset
	limit := f.Limit
	if offset < 0 {
		offset = 0
	}
	if limit <= 0 {
		return all, total
	}
	if offset >= total {
		return nil, total
	}
	// 防止 offset+limit 溢出（limit 极大如 MaxInt64 时偏移相加可能回绕为负，导致
	// all[offset:end] slice bounds panic）。先钳制 limit 到剩余条数再相加。
	end := offset + min(limit, total-offset)
	return all[offset:end], total
}

// VolumeCounts 返回**按卷的任务数**（对当前过滤条件生效，但**忽略** Volume 过滤 —— 供卷筛选条显示计数）。
func (m *CloudDownloadManager) VolumeCounts(f TaskFilter, owner string) map[string]int {
	m.mu.RLock()
	defer m.mu.RUnlock()

	needle := strings.ToLower(strings.TrimSpace(f.Q))
	f.Volume = ""
	out := map[string]int{}
	for _, t := range m.tasks {
		if !taskPassesQuery(t, f, needle, owner) {
			continue
		}
		v := taskVolumeOf(t)
		if v == "" {
			v = "__none__"
		}
		out[v]++
	}
	return out
}

// taskVolumeOf 返回任务所属卷（未转存 ⇒ 空串）。与 Web UI 的 `taskVolume()` 同口径（`transfer.volume`）。
func taskVolumeOf(t *CloudTask) string {
	if t == nil || t.Transfer == nil {
		return ""
	}
	return t.Transfer.Volume
}

// taskPassesQuery 判断任务是否通过「状态 / 文本 / 卷 / 大小 / owner」全部条件。
func taskPassesQuery(t *CloudTask, f TaskFilter, needle, owner string) bool {
	if !taskMatchesStatus(t, f.Status) || !authn.OwnerVisible(t.Owner, owner) {
		return false
	}
	if !f.Since.IsZero() && t.UpdatedAt.Before(f.Since) {
		return false
	}
	if !taskMatchesTextIfAny(t, needle) {
		return false
	}
	if f.Volume != "" {
		v := taskVolumeOf(t)
		if v == "" {
			v = "__none__"
		}
		if v != f.Volume {
			return false
		}
	}
	return taskMatchesSize(t, f)
}

// taskMatchesSize 实现大小区间过滤：UnknownSize 只匹配未知大小；否则按 [MinSize, MaxSize)。
func taskMatchesSize(t *CloudTask, f TaskFilter) bool {
	size := t.TotalSize
	if f.UnknownSize {
		return size <= 0
	}
	if f.MinSize <= 0 && f.MaxSize <= 0 {
		return true // 未按大小筛选
	}
	// **大小未知（<=0）不参与任何区间判定**：把 0 当成"小于 100 MiB"是编造结论
	// （服务端还没拿到大小时，它既可能很小也可能很大）。需要"未知"请用 UnknownSize。
	if size <= 0 {
		return false
	}
	if f.MinSize > 0 && size < f.MinSize {
		return false
	}
	if f.MaxSize > 0 && size >= f.MaxSize {
		return false
	}
	return true
}

// SearchTasks 是 QueryTasks 的简写（只保留文本 + 状态过滤），供既有调用方/测试零改动。
func (m *CloudDownloadManager) SearchTasks(q, status string, offset, limit int, owner string) ([]*CloudTask, int) {
	return m.QueryTasks(TaskFilter{Q: q, Status: status, Offset: offset, Limit: limit}, owner)
}

// sortTasks 按字段排序（默认 UpdatedAt 降序，与既有列表一致；同值时按 ID 降序保证稳定）。
//
// 为什么排序也在服务端（2026-12-05）：客户端只能对**已取回的一页**排序 —— 那只是"这一页的排序"，
// 用户会以为整表按该字段排好了。排序必须与过滤/分页同侧。
func sortTasks(all []*CloudTask, field, order string) {
	asc := strings.EqualFold(order, "asc")
	cmp := func(a, b *CloudTask) int {
		switch field {
		case "size":
			switch {
			case a.TotalSize < b.TotalSize:
				return -1
			case a.TotalSize > b.TotalSize:
				return 1
			}
			return 0
		case "name":
			return strings.Compare(strings.ToLower(a.Filename), strings.ToLower(b.Filename))
		case "created":
			return a.CreatedAt.Compare(b.CreatedAt)
		default: // updated
			return a.UpdatedAt.Compare(b.UpdatedAt)
		}
	}
	sort.SliceStable(all, func(i, j int) bool {
		c := cmp(all[i], all[j])
		if c == 0 {
			// 同值：ID 降序（稳定、跨页不重叠）——与旧实现一致。
			return all[i].ID > all[j].ID
		}
		if asc {
			return c < 0
		}
		return c > 0
	})
}

// taskMatchesStatus 实现状态过滤（含 damaged 的特例语义）。
func taskMatchesStatus(t *CloudTask, status string) bool {
	if status == "" {
		return true
	}
	// damaged 是完整性状态过滤（completed 任务的子集），非任务状态：damaged 只在完成态写入，
	// 见 resolveIntegrityTaskErr/handleIntegrityExhausted。
	if status == "damaged" {
		return t.Status == "completed" && t.IntegrityStatus == "damaged"
	}
	return t.Status == status
}

// taskMatchesTextIfAny 在 needle 非空时判断是否命中文本查询；needle 为空恒真（零开销）。
func taskMatchesTextIfAny(t *CloudTask, needle string) bool {
	return needle == "" || taskMatchesText(t, needle)
}

// taskMatchesText 判断任务是否命中文本查询（needle 已是小写）。
//
// 口径与前端 `taskMatches` 一致（filename + id + url），另外把 status 也纳入 ——
// 用户在搜索框里输入 "failed" 通常是找失败任务。
func taskMatchesText(t *CloudTask, needle string) bool {
	if t == nil {
		return false
	}
	return strings.Contains(strings.ToLower(t.Filename), needle) ||
		strings.Contains(strings.ToLower(t.ID), needle) ||
		strings.Contains(strings.ToLower(t.URL), needle) ||
		strings.Contains(strings.ToLower(t.Status), needle)
}

// CancelTask 取消正在进行的任务。
// 按请求者 owner 过滤：跨 owner 任务返回 not found（404 防枚举，不泄露存在性）。
func (m *CloudDownloadManager) CancelTask(id, owner string) error {
	m.mu.Lock()
	t, ok := m.tasks[id]
	if !ok || !authn.OwnerVisible(t.Owner, owner) {
		m.mu.Unlock()
		return fmt.Errorf("%w: %s", ErrTaskNotFound, id)
	}
	if status := t.Status; status != "pending" && status != "downloading" {
		// 注意：status 须在解锁前捕获——fmt.Errorf 若直接引用 t.Status 会在 m.mu 释放后
		// 读共享字段，与 ResumeTask 的 task.Status = "pending"（持锁写）构成数据竞争。
		m.mu.Unlock()
		return fmt.Errorf("%w: 当前状态 %q", ErrCannotCancel, status)
	}
	t.Status = "cancelled"
	t.UpdatedAt = time.Now()
	t.ExpiresAt = time.Now().Add(m.config.FailedTaskTTL)

	// 取消 = **中断**（用户 2026-11-26 裁定）：只做一件事——标记状态并停下载。
	//   - **不删任务文件**（.partial / hybrid 断点保留，`retry_download` 才能真续传）；
	//   - 账本**收敛到磁盘实际占用**（不是归零，也不是保留未知大小占位）：断点占的字节继续记账，
	//     未写出的占位立即归还（否则"取消一个未开始的任务"会白占 1 GiB 直到 TTL）。
	// 文件与账本的**整体释放**只由 DELETE 任务（或过期清理）负责。
	// 一个操作只控制一个行为：取消不再顺带"删文件"，也不再把占用一刀切归零。
	if actual := m.diskUsageOfTask(t.Owner, id); t.ReservedSize > actual {
		m.storage.ReleaseCloud(t.ReservedSize - actual)
		t.ReservedSize = actual
	}
	if cancel, ok := m.cancelFuncs[id]; ok {
		cancel()
		delete(m.cancelFuncs, id)
	}
	m.mu.Unlock()

	// 终态持久化失败会丢失 cancelled 状态（重启后可能被当作 downloading 重启），必须显式报错
	if err := m.saveTask(t); err != nil {
		m.logger.Error("persist cancelled task state, state may be lost on restart",
			"task_id", id, "error", err)
	}
	m.metrics.TasksCancelled.Add(1)
	m.logger.Info("cloud download task cancelled", "task_id", id)
	return nil
}

// DeleteTask 删除任务及其云端文件。
// 按请求者 owner 过滤：跨 owner 任务返回 not found（404 防枚举，不泄露存在性）。
func (m *CloudDownloadManager) DeleteTask(id, owner string) error {
	m.mu.Lock()
	t, ok := m.tasks[id]
	if !ok || !authn.OwnerVisible(t.Owner, owner) {
		m.mu.Unlock()
		return fmt.Errorf("%w: %s", ErrTaskNotFound, id)
	}

	// 如果正在下载，先取消
	if cancel, ok := m.cancelFuncs[id]; ok {
		cancel()
		delete(m.cancelFuncs, id)
	}

	delete(m.tasks, id)

	// M2：删除必须同步置 cancelled（与 CancelTask 一致）——transferTaskAborted 在任务
	// 已从 map 删除后，靠 task.Status=="cancelled" 才能判定中止转存（防孤儿写卷）；否则
	// 删除期间转存仍照常写目标卷，产物成为孤儿残留。
	t.Status = "cancelled"

	// 释放实际预留的存储空间（ReservedSize 为准，释放后归零防二次释放）。
	// 必须在锁内释放：failTask 在持有 m.mu 期间读取 ReservedSize 并执行 I/O，
	// 若 DeleteTask 在锁外释放，failTask 可能读到已释放的旧值并再次释放（double release）。
	reserved := t.ReservedSize
	if reserved > 0 {
		t.ReservedSize = 0
	}
	// 锁内捕获 running：决定租户 Scope 释放可否立即执行（同 CancelTask：goroutine 仍
	// 写盘时推迟到其退出路径，否则后续 commit 会把归零的账本抬回）。
	running := m.running[id]
	// 锁内捕获 t.Status：Unlock 后读取会与下载 goroutine 的 failTask/CancelTask 持锁写构成数据竞争。
	delStatus := t.Status
	m.mu.Unlock()

	m.logger.Info("deleting cloud download task", "task_id", id, "filename", t.Filename, "status", delStatus)
	m.deleteTaskFiles(t, id)
	// **产物确认消失后才归还配额**（独立审核 P2，2026-10-18）：此前先释放后删除，而删除失败
	// （Windows 共享违规/杀软持句柄，重试耗尽）只 Warn ⇒ 文件仍在盘、账本已归还 ⇒ 租户在下次
	// 扫描（≤30min）前可越过 max_storage_bytes / owner 配额（**fail-open**），且对用户仍返回成功。
	// 改为「删除确认 ⇒ 才释放」：确认失败 ⇒ **保留**预留（偏高是 fail-closed 方向，由周期扫描
	// 收敛）并显式告警；同时把删除改为走可注入接缝 + 有界重试（见 deleteTaskFiles）。
	if m.taskPayloadLeft(t.Owner, id) {
		m.logger.Warn("云任务产物未确认删除：保留配额预留（防 fail-open），待周期扫描收敛",
			"task_id", id, "reserved", reserved)
	} else {
		if reserved > 0 {
			m.storage.ReleaseCloud(reserved)
			m.logger.Debug("storage released", "task_id", id, "size", reserved)
		}
		// P4 租户配额：删除即放弃。goroutine 仍存活时由 releaseAbandonedTaskScope（任务已从
		// m.tasks 删除 ⇒ 判定为已放弃）在退出时回拨；否则立即回拨（含下载中边写边记字节）。
		// 锁纪律（NM1 同款）：releaseTaskScope 会写 t.account/t.ReservedSize，与
		// SnapshotTask/ListTasks 的 RLock 读取构成数据竞争——与其他调用点一致在 m.mu 持锁
		// 下完成（此分支任务已从 map 删除，goroutine 判定为已放弃不在此路径并发写）。
		if !running {
			m.mu.Lock()
			m.releaseTaskScope(t)
			m.mu.Unlock()
		}
	}

	m.logger.Info("cloud download task deleted and cleaned up", "task_id", id)
	return nil
}

// taskPayloadLeft 报告任务产物目录是否仍存在（删除未确认 ⇒ 不得归还配额）。
// 用于把「先释放后删除」的 fail-open 改成「删除确认 ⇒ 才释放」。
func (m *CloudDownloadManager) taskPayloadLeft(owner, taskID string) bool {
	dir := m.TaskDirFor(owner, taskID)
	if dir == "" {
		return false
	}
	_, err := os.Stat(dir)
	return err == nil
}

// deleteTaskFiles 删除任务的云端文件、持久化文件与 checksum 记录（按 task owner 落租户桶）。
func (m *CloudDownloadManager) deleteTaskFiles(t *CloudTask, taskID string) {
	// 删除云端文件（按任务 owner 落租户 cloud 桶）
	taskDir := m.TaskDirFor(t.Owner, t.ID)
	if taskDir != "" {
		filePath := filepath.Join(taskDir, t.Filename)
		// 走可注入接缝（与 removeDiscardedTaskFiles 同一实现）⇒ 删除失败可被测试确定性注入；
		// 生产默认即 os.Remove，行为不变。
		fileGone := true
		if err := m.removeFileOrDefault()(filePath); err != nil && !os.IsNotExist(err) {
			fileGone = false
			m.logger.Warn("failed to remove cloud file", "task_id", taskID, "path", filePath, "error", err)
		}
		// **仅当主文件已删（或本就不存在）才清目录**（独立审核 P2）：文件被占用而删不掉时，
		// RemoveAll 会连文件一起抹掉 ⇒ 掩盖失败 ⇒ 上层误判「产物已清」⇒ 归还配额 = fail-open。
		// 带界重试（瞬时占用：Windows 共享违规/杀软持句柄）；失败不再静默。
		if fileGone {
			if err := m.removeTaskDirWithRetry(t.Owner, t.ID); err != nil {
				m.logger.Warn("failed to remove task dir", "task_id", taskID, "path", taskDir, "error", err)
			}
		}
	}
	// 删除持久化文件（按任务 owner 落租户 meta/cloud；经 Root ⇒ 封印区间同样被拒）
	if root := m.cloudStateRootFor(t.Owner); root != nil {
		persistRel := cloudStateRel + "/" + t.ID + ".json"
		if err := root.Remove(persistRel); err != nil && !os.IsNotExist(err) {
			m.logger.Warn("failed to remove persist file", "task_id", taskID, "error", err)
		}
	}
	// 清理 checksum（per-tenant store + 相对租户根 key，与写入端一致；ToSlash 归一见写端注释）
	if cs := m.checksumStoreFor(t.Owner); cs != nil {
		relKey := filepath.ToSlash(filepath.Join("cloud", t.ID, t.Filename))
		cs.Delete(relKey)
		m.logger.Debug("checksum deleted", "task_id", taskID, "rel", relKey)
	}
	// 清理审计 sink 文件（R1：任务删除即清，防 <用户缓存目录>/sproxy/audit/ 无限累积）。
	m.removeTaskAuditFile(taskID)
}

// deepCopyTask 返回任务的**深拷贝**快照（调用方持 m.mu 读锁）。
//
// 为什么必须深拷贝（2026-11-27 审查）：快照会被 HTTP 层在**解锁后**序列化，而任务的可变字段
// （Diagnostics 指针、Chunks/Progress 切片、Transfer 指针、FallbackSources、MetaExtra、Audit）
// 在锁内被下载 goroutine 持续改写 ⇒ 浅拷贝会让"读 marshal"与"写字段"无同步（DATA RACE）。
// 深拷贝后快照与任务完全隔离，代价是每任务最多 ~240 采样 + ~128 块 + 小 map 的复制。
func deepCopyTask(t *CloudTask) *CloudTask {
	if t == nil {
		return nil
	}
	c := *t
	c.account = nil // 快照不暴露运行时配额句柄（QW 由下载 goroutine 独占使用）
	if t.Diagnostics != nil {
		d := *t.Diagnostics
		c.Diagnostics = &d
	}
	if t.Transfer != nil {
		tr := *t.Transfer
		c.Transfer = &tr
	}
	if t.DownloadStats != nil {
		ds := *t.DownloadStats
		c.DownloadStats = &ds
	}
	if t.Progress != nil {
		c.Progress = append([]ProgressSample(nil), t.Progress...)
	}
	if t.Chunks != nil {
		c.Chunks = append([]downloader.ChunkState(nil), t.Chunks...)
	}
	if t.FallbackSources != nil {
		c.FallbackSources = append([]string(nil), t.FallbackSources...)
	}
	if t.Audit != nil {
		c.Audit = append([]audit.Entry(nil), t.Audit...)
	}
	if t.MetaExtra != nil {
		c.MetaExtra = maps.Clone(t.MetaExtra)
	}
	return &c
}

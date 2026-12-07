// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// chunked_upload.go 承载分块上传的**Init 阶段**：参数解析/校验、chunk 尺寸协商、
// 已存在文件判定与 Init 响应。
//
// 文件分工（2026-12 拆分，纯搬移）：
//
//	chunked_upload.go         Init 入口与初始化校验
//	chunked_upload_session.go 会话创建与临时文件
//	chunked_chunk.go          UploadChunk（分块写入与校验）
//	chunked_status.go         会话/文件名/进度查询
//	chunked_complete.go       UploadComplete（合并、外部转存、配额结算）
package files

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"

	"github.com/cocomhub/sproxy/internal/httpx"
	"github.com/cocomhub/sproxy/internal/shortid"
	"github.com/cocomhub/sproxy/internal/size"
	"github.com/cocomhub/sproxy/pkg/pathguard"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// validateChunkChecksum 校验 chunk_checksum 是否为有效的 64 位 hex 字符串。
// 使用 hex.DecodeString + 长度检查实现，一次调用即可完成验证。
func validateChunkChecksum(checksum string) bool {
	if len(checksum) != 64 {
		return false
	}
	_, err := hex.DecodeString(checksum)
	return err == nil
}

// chunkOverheadMargin 是 multipart 表单开销的预估余量，超过此值的 chunk 会被服务端裁剪。
// 客户端 chunk 实际数据 + 此余量必须 ≤ DefaultChunkBodyLimit。
const chunkOverheadMargin = 4 * 1024 // 4 KiB

// negotiateChunkSize 协商分块大小：使用客户端传入的值，但不超过服务端上限。
func negotiateChunkSize(clientChunkSize, cfgChunkSize int64) (chunkSize int64, adjusted bool) {
	chunkSize = clientChunkSize
	if chunkSize <= 0 {
		chunkSize = cfgChunkSize
	}
	if chunkSize <= 0 {
		chunkSize = size.DefaultChunkSize
	}
	if chunkSize > size.DefaultChunkBodyLimit-chunkOverheadMargin {
		chunkSize = size.DefaultChunkBodyLimit - chunkOverheadMargin
		adjusted = true
	}
	return chunkSize, adjusted
}

// checkExistingFileForInit 检查目标文件（租户 user 桶内）是否已存在。
// tnt 非 nil、rel 为租户根内 user 桶相对路径（uploadInit 已解析）。返回 true 表示已处理（调用方应 return）。
func (s *Service) checkExistingFileForInit(w http.ResponseWriter, tnt *storage.Tenant, rel, filename, fileChecksum string) bool {
	if tnt == nil || tnt.Root() == nil {
		s.sendJSON(w, ChunkedInitResponse{Success: false, Message: errMsgInvalidPath}, http.StatusBadRequest)
		return true
	}
	root := tnt.Root()
	stat, err := root.Stat(rel)
	if err != nil {
		return false // 文件不存在，继续正常流程
	}
	if verifyFileWithChecksumRoot(root, rel, fileChecksum) {
		s.rt.logger().Info("文件已存在，跳过上传", "file_name", filename, "size", stat.Size(), "checksum", shortid.ShortHash(fileChecksum))
		s.sendJSON(w, ChunkedInitResponse{
			Success:  true,
			UploadID: "already_exists",
			Message:  fmt.Sprintf(errFmtFileExists, stat.Size()),
		}, http.StatusOK)
		return true
	}
	// 文件存在但 checksum 不匹配：versioning 开启时视为有意覆盖旧版本（进入分块流程，
	// 由 complete 先 SaveVersion 备份再覆盖，配额完整对账）；否则不允许覆盖。
	if s.rt.versioningEnabled() {
		s.rt.logger().Info("同名文件已存在但 checksum 不匹配，versioning 开启视为覆盖",
			"file_name", filename, "old_size", stat.Size())
		return false
	}
	s.rt.logger().Warn("同名文件已存在但 checksum 不匹配", "file_name", filename)
	s.sendJSON(w, ChunkedInitResponse{Success: false, Message: "同名文件已存在但 checksum 不匹配"}, http.StatusConflict)
	return true
}

// parseChunkFormParams 解析分块上传请求中的表单参数。
func parseChunkFormParams(r *http.Request) (uploadID string, chunkIndex int, chunkChecksum string, ok bool) {
	uploadID = r.FormValue("upload_id")
	chunkIndexStr := r.FormValue("chunk_index")
	chunkChecksum = r.FormValue("chunk_checksum")

	if uploadID == "" || chunkIndexStr == "" {
		return "", 0, "", false
	}
	if !validateChunkChecksum(chunkChecksum) {
		return "", 0, "", false
	}
	if _, err := fmt.Sscanf(chunkIndexStr, "%d", &chunkIndex); err != nil {
		return "", 0, "", false
	}
	return uploadID, chunkIndex, chunkChecksum, true
}

// maxTotalChunks 是单个分块上传会话允许的最大分块数（服务端元数据上界，DoS 防护）。
//
// 为何需要上界：ChunkedUploadSession 按 total_chunks **等长分配**两块元数据——
// ReceivedChunks([]bool) 与 ChunkChecksums([]string)，约 17 B/块（1 B 位 + 16 B 字符串头），
// 而 init 此前只校验 total_chunks > 0 ⇒ 单个请求即可让服务端为一个会话分配 GiB 级内存
// （实测：total_chunks=2^24 ⇒ 堆增长 ~528 MiB，线性放大）。
//
// 取值 1<<16（65536）的依据（两侧夹逼，非拍脑袋）：
//   - 不得拒掉合法大文件：本仓客户端 pkg/client/chunked.go 的分块协商把分块数控制在
//     **~512 量级**（chunkSize 从首选值翻倍直到 chunkSize*512 >= fileSize，上限
//     size.DefaultMaxChunkSize=64 MiB）⇒ 65536 是其 128 倍余量。
//   - 元数据必须小：65536 块 ⇒ 约 2 MiB/会话。
//
// 边界与裁剪交互（复核 S1，均经推导/实测）：拒绝 ⇔ `ceil(total_size / chunk_size) > maxTotalChunks`，
// 其中第二道校验用的是**裁剪后**的 chunk_size（上限 `DefaultChunkBodyLimit - chunkOverheadMargin`
// = 67,104,768 B）⇒ 各 chunk_size 下可上传的最大单文件：
//
//	64 MiB（客户端自适应上限）→ 65536 × 67,104,768 ≈ 3.9990 TiB
//	4 MiB（SDK / sclient / Web UI 默认起点）→ 256 GiB
//	1 MiB（`--chunk-size 1MiB` 合法取值）→ 64 GiB
//	4 KiB → 256 MiB
//
// 因此「恰好 4 TiB」会被拒：声明 64 MiB 时 65536 块过第一道，裁剪到 67,104,768 后 ceil 得 65,546
// ⇒ 第二道 400（这正是第二道校验的真实作用）。默认客户端不受影响（`pkg/client` 的 calcChunkSize
// 自适应 4→64 MiB，≤32 GiB 文件恒 ~512 块）；受影响的是「用户自设极小 chunk_size + 大文件」与
// TiB 级单文件，属针对 DoS 的必要取舍，已写入 docs/api.md。
// 另：单测 `TestMaxTotalChunksDerivedFromLimits` 钉住「上界不得小到装不下 UploadBodyLimit 级别的文件」，
// 降低上界必须同步改文档/契约。
const maxTotalChunks = 1 << 16

// validateChunkPlan 校验客户端声明的分块计划：上下界 + 乘法溢出 + 覆盖性
// （chunk_size*total_chunks >= total_size）。返回的 error 文案直接作为对外 400 消息
// （与拆分前的四条校验文案逐字一致，避免客户端/用例感知变化）。
// 抽成纯函数是为了让边界与溢出可被确定性单测覆盖（HTTP 层只做接线）。
func validateChunkPlan(totalSize, chunkSize int64, totalChunks int) error {
	if totalSize <= 0 {
		return errors.New("total_size 必须大于 0")
	}
	if chunkSize <= 0 {
		return errors.New("chunk_size 必须大于 0")
	}
	if totalChunks <= 0 {
		return errors.New("total_chunks 必须大于 0")
	}
	if totalChunks > maxTotalChunks {
		return fmt.Errorf("total_chunks 超出上限 %d", maxTotalChunks)
	}
	// 溢出安全：chunk_size 与 total_chunks 都是客户端输入，直接相乘可能 int64 回绕（回绕后的值
	// 小于 total_size 时下面的覆盖性检查会误判）。先判乘法是否溢出，再比较。
	// 注（复核 S5 修正口径）：真正乘积 > MaxInt64 时乘积必然 ≥ total_size，所以回绕**不会**让
	// 「覆盖不足」的计划被放行；这条判据的意义是拦下荒谬声明（如 chunk_size=MaxInt64）并让 int64
	// 语义明确，而不是补一个可被绕过的漏洞（旧注释的说法过强）。
	if chunkSize > math.MaxInt64/int64(totalChunks) {
		return errors.New("chunk_size 过大：chunk_size * total_chunks 超出 int64 范围")
	}
	if chunkSize*int64(totalChunks) < totalSize {
		return errors.New("chunk_size * total_chunks 应 >= total_size")
	}
	return nil
}

// UploadInit 初始化一个分块上传会话。
func (s *Service) UploadInit(w http.ResponseWriter, r *http.Request) {
	// 限制请求体大小（基础字段 1MB；meta_extra 可配置到 10MB，需为其预留余量）。
	r.Body = http.MaxBytesReader(w, r.Body, s.initBodyLimit())
	var req ChunkedInitRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.sendJSON(w, ChunkedInitResponse{Success: false, Message: "请求体解析失败"}, http.StatusBadRequest)
		return
	}
	// I-3：读完全部 body 触发 bodyValidator EOF 哈希校验（Decode 不读到 EOF）。
	if err := httpx.DrainAndVerifyBody(r); err != nil {
		s.sendJSON(w, UploadResponse{Success: false, Message: "请求体校验失败"}, http.StatusBadRequest)
		return
	}

	s.rt.logger().Debug("uploadInit 请求", "file_name", req.Filename, "total_size", req.TotalSize,
		"chunk_size", req.ChunkSize, "total_chunks", req.TotalChunks,
		"file_checksum", shortid.ShortHash(req.FileChecksum), "upload_id", req.UploadID)

	// 校验字段
	if !s.validateInitRequest(w, &req) {
		return
	}
	// 首次初始化即携带的元数据：白名单/类型/长度校验（fail-closed 400，不静默丢弃）。
	if !s.validateInitMetaExtra(w, &req) {
		return
	}

	owner, store, defTnt, rel, ok := s.initUploadContext(w, r, &req)
	if !ok {
		return
	}

	// 排他上传检查：同一文件不能并发上传（与单次上传共用 FileLocks 键空间）
	releaseUpload, acquired := s.rt.fileLocks().TryMark(owner, rel, req.UploadID)
	if !acquired {
		s.sendJSON(w, ChunkedInitResponse{Success: false, Message: "该文件正在上传中"}, http.StatusConflict)
		return
	}
	defer releaseUpload()

	// 目标卷路由准备（AD-5：init 即定卷——chunk/temp/complete 与最终 user 文件同卷，rename
	// 原子）。语义与 upload handler 对齐：
	//   - 显式 volume（非空）→ 只该卷候选（routeUpload 唯一性 409），不做 home dup-check；
	//   - auto（显式空）→ 写前 locateOwnerFile 定位 rel home 卷：命中 → 在该 home 卷根做
	//     幂等/冲突/版本检查，覆盖写 stay-home（forceHomeVol=home）；locate miss → 新文件
	//     交容量路由（无 dup-check）。volSet nil（旧装配单卷）跳过定位（唯一根即 home）。
	//   - 实际 routeUpload（预留）延到 GetOrCreateSession 之后仅对新会话执行（续传会话复用
	//     已定卷与预留，避免双计）。
	explicitVol := req.Volume
	if explicitVol == "" {
		explicitVol = r.URL.Query().Get("volume")
	}
	forceHomeVol := ""
	if explicitVol == "" {
		// home dup-check 只在「文件确实存在于 owner 视图」时执行（幂等 200 / versioning 关
		// checksum 冲突 409）；locate miss（视图内无此 rel）视为新文件跳过——防对无权卷遗留
		// 文件做版本化覆盖写/假冲突（AD-6 写侧闭合，F-1 同族）。volSet nil（旧装配唯一根）
		// 恒在默认租户 dup-check（单卷零回归）。
		if handled, homeVol := s.checkInitHomeDup(w, owner, rel, &req, defTnt); handled {
			return
		} else {
			forceHomeVol = homeVol
		}
	}

	// 分块大小协商
	chunkSize, ok := s.negotiateInitChunkSize(w, &req)
	if !ok {
		return
	}

	// 任务 4 设计决策②：同名存活 session 同 checksum 复用续传、不同 checksum 直拒（Conflict）。
	// 预检 + 会话创建/续传 + 新会话路由预留与在途临时文件。详细语义见 createChunkedSession。
	session, reused, ok := s.createChunkedSession(r.Context(), &chunkedInit{w: w, r: r, store: store, owner: owner, rel: rel, explicitVol: explicitVol, forceHomeVol: forceHomeVol}, &req, chunkSize)
	if !ok {
		return
	}

	// 首次初始化携带的元数据存入会话（续传复用时以既有会话为准，不覆盖）：
	// complete 时随 .meta sidecar 落盘（避免「先传完再补录」窗口）。
	if !reused && len(req.MetaExtra) > 0 {
		session.MetaExtra = req.MetaExtra
		_ = store.PersistNowIfCurrent(session) // best-effort 持久化（失败下次 init/续传重建）
	}

	msg := s.initSuccessMessage(session, reused)

	s.sendJSON(w, ChunkedInitResponse{
		Success:   true,
		UploadID:  session.UploadID,
		ChunkSize: session.ChunkSize,
		Message:   msg,
	}, http.StatusOK)
}

// initBodyLimit 返回 /upload/init 请求体上限：基础字段 1MB；meta_extra 上限可配置到
// 10MB（默认），为其预留 1MB JSON 外壳/转义余量。
func (s *Service) initBodyLimit() int64 {
	return max(int64(size.MultipartBufSize), s.rt.metaExtraLimit()+(1<<20))
}

// initSuccessMessage 组装 init 成功文案（续传恢复 vs 新会话），并输出对应日志。
func (s *Service) initSuccessMessage(session *ChunkedUploadSession, reused bool) string {
	msg := "上传会话已创建"
	if reused {
		missing := MissingChunks(session)
		msg = fmt.Sprintf("续传会话已恢复，缺失 %d 个分块", len(missing))
		s.rt.logger().Info("续传会话", "upload_id", session.UploadID, "file_name", session.Filename,
			"missing", len(missing), "total", session.TotalChunks)
	} else {
		s.rt.logger().Info("新上传会话", "upload_id", session.UploadID, "file_name", session.Filename,
			"total_size", session.TotalSize, "total_chunks", session.TotalChunks)
	}
	return msg
}

// chunkedInit 是分块上传 init 流程的共享 HTTP 上下文（S107：收敛 createChunkedSession /
// initNewSession / abortInitOrphanRollback 多参数；w/r/store/owner/rel/explicitVol/forceHomeVol
// 在 init 全程不变）。
type chunkedInit struct {
	w            http.ResponseWriter
	r            *http.Request
	store        *UploadStore
	owner        string
	rel          string
	explicitVol  string
	forceHomeVol string
}

// createChunkedSession 同名会话冲突预检 + 会话创建/续传（GetOrCreateSession）+ 新会话
// 路由预留与在途临时文件装配（initNewSession）。返回 (session, reused, ok)。
func (s *Service) createChunkedSession(ctx context.Context, i *chunkedInit, req *ChunkedInitRequest, chunkSize int64) (*ChunkedUploadSession, bool, bool) {
	// 任务 4 设计决策②：同名存活 session 同 checksum 复用续传、不同 checksum 直拒（Conflict）。
	// 预检：存在未完成同名会话但 checksum/大小不一致 → 拒绝（避免同目标两个在途会话）。
	if !s.rejectConflictingSession(i.w, i.store, req) {
		return nil, false, false
	}
	// 会话直接以裸 id 创建于本租户 i.store（无 i.owner 前缀；隔离靠 per-tenant chunk 桶）
	session, reused, err := i.store.GetOrCreateSession(req.UploadID, req.Filename,
		req.TotalSize, chunkSize, req.TotalChunks, req.FileChecksum, req.FileModTime)
	if err != nil {
		s.rt.logger().Error("创建/续传上传会话失败", "upload_id", req.UploadID, "error", err)
		s.sendJSON(i.w, ChunkedInitResponse{Success: false, Message: errMsgCreateSession}, http.StatusInternalServerError)
		return nil, false, false
	}
	if !reused {
		// 任务 4：在途整文件（user 桶目标同目录）与配额预留。
		// 多卷（AD-5/AD-7）：routeUpload 先定卷 + i.owner 全局 Scope + 卷容量池双 TryReserve
		// （507 时清理 session 返回 507，不创建临时名）；tnt 为 route 目标卷租户（temp/complete
		// 同卷 rename 原子）。单卷旧装配（volSet nil）：routeUpload 回落既有 scope TryReserve
		// 语义；scope 未装配（quota nil）时回退旧 storageMgr 预留（与改造前一致，零回归）。
		if !s.initNewSession(ctx, i, session, req) {
			return nil, false, false
		}
	}
	return session, reused, true
}

// validateInitRequest 校验 init 请求字段：upload_id 非空 + 段名合法（防路径穿越）、
// filename 路径合法、分块计划（上下界 + 乘法溢出 + 覆盖性）、file_checksum hex 格式。
// 任一失败回 400 并返回 false。
func (s *Service) validateInitRequest(w http.ResponseWriter, req *ChunkedInitRequest) bool {
	if req.UploadID == "" {
		s.sendJSON(w, ChunkedInitResponse{Success: false, Message: "缺少 upload_id"}, http.StatusBadRequest)
		return false
	}
	// upload_id 用裸 id，过 pkg/storage.ValidSegmentName（段名校验单一权威）防路径穿越：
	// 拒绝 / \、".."、".__" 前缀、Windows 非法字符与保留设备名、尾点/尾空格、超长。
	// 租户隔离由 per-tenant chunk 桶物理保证（会话只在本租户 chunk/ 下创建），无需 owner 前缀。
	if !storage.ValidSegmentName(req.UploadID) {
		s.sendJSON(w, ChunkedInitResponse{Success: false, Message: "无效的 upload_id"}, http.StatusBadRequest)
		return false
	}
	if _, err := pathguard.ValidateFilePath(req.Filename); err != nil {
		s.sendJSON(w, ChunkedInitResponse{Success: false, Message: errMsgInvalidFilename}, http.StatusBadRequest)
		return false
	}
	// 分块计划校验（上下界 + 乘法溢出 + 覆盖性）：ChunkedUploadSession 按 total_chunks
	// **等长分配**两块元数据（ReceivedChunks/ChunkChecksums）⇒ 无上界即单请求内存放大，
	// 且 chunk_size*total_chunks 可回绕绕过覆盖性检查。判据见 maxTotalChunks/validateChunkPlan。
	if err := validateChunkPlan(req.TotalSize, req.ChunkSize, req.TotalChunks); err != nil {
		s.sendJSON(w, ChunkedInitResponse{Success: false, Message: err.Error()}, http.StatusBadRequest)
		return false
	}
	if !validateChunkChecksum(req.FileChecksum) {
		s.sendJSON(w, ChunkedInitResponse{Success: false, Message: "file_checksum 不是有效的 hex"}, http.StatusBadRequest)
		return false
	}
	return true
}

// checkInitHomeDup 对 auto 定卷路径执行 home dup-check：locateOwnerFile 命中（文件确实
// 存在于 owner 视图）→ 在该 home 卷根做幂等/冲突/版本检查（checkExistingFileForInit，
// 已回包时 handled=true）；locate miss / 单卷旧装配 → 恒默认租户 dup-check。返回
// (handled, forceHomeVol)——handled=true 表示已回包，调用方直接返回。
func (s *Service) checkInitHomeDup(w http.ResponseWriter, owner, rel string, req *ChunkedInitRequest, defTnt *storage.Tenant) (handled bool, forceHomeVol string) {
	var homeTnt *storage.Tenant
	if s.rt.volSet() == nil {
		homeTnt = defTnt
	} else if loc, found := s.rt.locateOwnerFile(owner, rel); found && loc.Tenant != nil {
		forceHomeVol = loc.VolumeName
		homeTnt = loc.Tenant
	}
	if homeTnt != nil {
		if s.checkExistingFileForInit(w, homeTnt, rel, req.Filename, req.FileChecksum) {
			return true, "" // 幂等 200 / checksum 冲突 409（versioning 关）已回包
		}
	}
	return false, forceHomeVol
}

// negotiateInitChunkSize 协商分块大小（超出服务端上限自动裁剪并重算分块数、复验分块
// 计划）；裁剪路径不合法 → 回 400 返回 false。
func (s *Service) negotiateInitChunkSize(w http.ResponseWriter, req *ChunkedInitRequest) (int64, bool) {
	chunkSize, adjusted := negotiateChunkSize(req.ChunkSize, s.rt.chunkSize())
	if adjusted {
		s.rt.logger().Info("chunk_size 超出服务端上限，自动裁剪",
			"client_chunk_size", req.ChunkSize,
			"max_chunk_upload_bytes", size.DefaultChunkBodyLimit,
			"file_name", req.Filename,
			"upload_id", shortid.ShortHash(req.UploadID))
		// 重算后的分块数同样必须过校验：这条路径的输入（total_size）仍来自客户端，
		// 否则「超大 total_size + 被裁剪的 chunk_size」可以绕过上界。
		// 用除法算 ceil 而非 (size+chunkSize-1)/chunkSize，后者对超大 total_size 会溢出。
		totalChunks := req.TotalSize / chunkSize
		if req.TotalSize%chunkSize != 0 {
			totalChunks++
		}
		req.TotalChunks = int(totalChunks)
		if err := validateChunkPlan(req.TotalSize, chunkSize, req.TotalChunks); err != nil {
			s.sendJSON(w, ChunkedInitResponse{Success: false, Message: err.Error()}, http.StatusBadRequest)
			return 0, false
		}
	}
	return chunkSize, true
}

// rejectConflictingSession 预检同名存活会话：checksum/大小不一致 → 拒绝创建新会话
// （避免同目标两个在途会话）；一致（可续传）或无名会话 → 放行。
func (s *Service) rejectConflictingSession(w http.ResponseWriter, store *UploadStore, req *ChunkedInitRequest) bool {
	if existing := store.GetSessionByFilename(req.Filename); existing != nil {
		if existing.FileChecksum != req.FileChecksum || existing.TotalSize != req.TotalSize {
			s.rt.logger().Warn("同名会话已存在但 checksum 不匹配，拒绝创建新会话",
				"file_name", req.Filename, "upload_id", req.UploadID)
			s.sendJSON(w, ChunkedInitResponse{Success: false, Message: "同名文件正在上传中且 checksum 不一致"}, http.StatusConflict)
			return false
		}
	}
	return true
}

// defaultVolumeNameOf 返回卷集合的默认卷名（nil 集合 → ""，调用方按无卷语义处理）。
func defaultVolumeNameOf(vs VolumeSet) string {
	if vs == nil {
		return ""
	}
	return vs.Default().Name
}

// sessionStagingTenant 返回会话在途临时文件（分块内容）的写盘租户。
//
// 外部卷目标（2026-10-22 缺陷修复）：分块链路（init 建在途文件 / chunk seek 直写 / complete
// 全文件校验）依赖本地租户根，而外部卷（baidupcs/secretdata）`route.Tenant == nil`
// （`registry.Set.Tenant` 对无本地根的卷恒返回 nil）⇒ 此前直接 400「无效的文件路径」，
// 外部卷 + 大文件（>100MiB 自动分块 / >1GiB 普通上传上限）完全不可用。
// 修复：分块内容落**默认卷**（本地 staging 区，逐块 SHA-256 校验 + complete 全文件校验），
// complete 通过后经 route.Sink 转存到目标外部卷。本地卷目标 → 目标卷租户（零回归）。
func (s *Service) sessionStagingTenant(owner string, route UploadRoute) *storage.Tenant {
	if route.Tenant != nil && route.Tenant.Root() != nil {
		return route.Tenant
	}
	if route.Sink != nil {
		return s.rt.tenantOf(owner)
	}
	return nil
}

// publishExternalStaging 外部卷目标（route.Sink 非 nil 且无本地租户）时，把分块内容落点
// 钉在**默认卷**（本地 staging，session.StagingVolume）并标记 ExternalTarget（complete 走
// staging 转存路径而非本地 rename）。本地卷目标 → no-op（true）。身份门控发布，任一失败即 false。
func (s *Service) publishExternalStaging(i *chunkedInit, session *ChunkedUploadSession, route UploadRoute) bool {
	if route.Sink == nil || route.Tenant != nil {
		return true
	}
	ok := true
	if stagingVol := defaultVolumeNameOf(s.rt.volSet()); stagingVol != "" {
		ok = i.store.setSessionStagingVolumeIfCurrent(session, stagingVol)
	}
	return i.store.setSessionExternalTargetIfCurrent(session) && ok
}

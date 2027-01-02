// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package s3

// s3_multipart.go 是 S3 分块上传（roadmap P2 S3 服务端扩展）：
//
//   - s3InitiateMultipart：POST ?uploads → UploadId（chunk 桶会话 meta）。
//   - s3UploadPart：PUT ?partNumber&uploadId → part 落盘 <key>.part.<N>。
//   - s3CompleteMultipart：POST ?uploadId（body）→ 按序拼接目标文件 + 清 parts。
//   - s3AbortMultipart：DELETE ?uploadId → 清 parts + meta（会话残留清理）。
//
// CompleteMultipartUpload 正确性加固（roadmap 11.2 审查待办，设计文档：
// docs/archive/2026-09-24-s3-complete-etag.md + 2026-09-24-s3-complete-quota.md）：
// meta key 一致性 409 / 逐 part ETag 校验 400 / PartNumber 范围+重复 400 / body 有界 413 /
// 失败清理半截目标（不变量）/ 双账本 TryReserve-Commit 507 / 失败双 Release。

import (
	"crypto/md5" //nolint:gosec // G501: S3 ETag 协议要求 MD5（非安全用途）
	"crypto/rand"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cocomhub/sproxy/internal/size"
	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/rootfs"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// MultipartPartPrefix 是 part 文件前缀（chunk 桶内）。
const MultipartPartPrefix = "s3mp-"

// S3CompleteTempPrefix 是 CompleteMultipartUpload 拼接临时文件前缀（chunk 桶内）：
// 成功 AtomicRename 到目标，失败/崩溃残留由 SweepStaleMultipart 清理（不计账）。
const S3CompleteTempPrefix = "s3complete-"

// MultipartPartETagPrefix 是 **part ETag sidecar** 前缀（chunk 桶内，形如 `s3etag-<id>-<N>`）。
//
// 为什么要落盘：`ListParts` 必须给出**当初返回给客户端**的 part ETag（断点续传靠它判断
// 「这个分块还要不要重传」）。重算 md5 要读回全部 part（5 GiB 上传 = 读 5 GiB），不可接受。
// 用独立前缀而不复用 `s3mp-<id>.part.` 前缀：后者会被 `removeSessionParts` 按前缀整批删除
// 并**按文件大小释放记账**——ETag sidecar 从未计入账本，混进去会造成账本漂移。
const MultipartPartETagPrefix = "s3etag-"

// MultipartPartETagRel 返回某个 part 的 ETag sidecar 路径（chunk 桶内相对路径）。
func MultipartPartETagRel(uploadID, partNum string) string {
	return storage.ChunkPrefix + MultipartPartETagPrefix + uploadID + "-" + partNum
}

// removePartETags 清理某会话的 part ETag sidecar（不计账：它们从未被计入）。
// 删除失败只 Warn（会话主件已清，残留 sidecar 是无害小文件；但**不外静默**）。
func (s *Service) removePartETags(root *storage.Root, entries []os.DirEntry, uploadID string) {
	prefix := MultipartPartETagPrefix + uploadID + "-"
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), prefix) {
			continue
		}
		if err := root.Remove(storage.ChunkPrefix + e.Name()); err != nil {
			s.d.Logger.Warn("s3: 清理 part ETag sidecar 失败", "session", uploadID, "entry", e.Name(), "error", err)
		}
	}
}

// MaxParts 是单个分块会话允许的最大 part 数（对齐分块上传 maxTotalChunks 语义，
// 防 partNum 无上限 DoS：partNum 任意大 → 无数量上限，磁盘/内存耗尽）。
const MaxParts = 10000

// CompletePart 是 CompleteMultipartUpload 请求体单个 <Part> 的解析结果
// （PartNumber + 客户端回传 ETag）。
type CompletePart struct {
	PartNumber int    `xml:"PartNumber"`
	ETag       string `xml:"ETag"`
}

// s3MultipartKeyRequired 拒绝分块上传的空对象键：S3 对象键非空；空 key 还会让
// requireMultipartSession 的 key 绑定校验被跳过（`if key != "" && metaKey != key`），
// 导致可对任意自有会话上传 part / 列出 part / 完成会话（跨 key 绑定失效）。
func s3MultipartKeyRequired(w http.ResponseWriter, key string) bool {
	if key == "" || key == "/" {
		http.Error(w, "s3: key 不能为空", http.StatusBadRequest)
		return false
	}
	return true
}

// s3MultipartKeyAndAuth 合并分块写端点的「key 非空 + 认证头」预检（控制 gocognit）。
func s3MultipartKeyAndAuth(w http.ResponseWriter, r *http.Request, key string) bool {
	return s3MultipartKeyRequired(w, key) && s3RequireAuthHeader(w, r)
}

// s3InitiateMultipart 创建分块上传会话（POST ?uploads）。
func (s *Service) s3InitiateMultipart(w http.ResponseWriter, r *http.Request, key string) {
	if !s3MultipartKeyRequired(w, key) {
		return
	}
	owner := s.s3AuthOwner(w, r, nil)
	if owner == "" {
		return
	}
	tnt := s.TenantFor(owner, r)
	if tnt == nil || tnt.Root() == nil {
		http.Error(w, msgS3VolumeUnavailable, http.StatusBadRequest)
		return
	}
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		http.Error(w, "s3: 会话创建失败", http.StatusInternalServerError)
		return
	}
	// M9a（第 7 轮 MAJOR）：清扫**过期孤儿会话**（客户端崩溃/断连未发 abort → parts + meta
	// 永久残留占 chunk 桶与配额）。懒触发（每次 init 顺带一次，零后台 goroutine）：
	// meta 超过 MultipartOrphanTTL 未更新的会话，其 parts 与 meta 一并删除（best-effort）。
	s.SweepStaleMultipart(tnt.Root())
	uploadID := hex.EncodeToString(b)
	// meta 内容 = `owner\nkey`（两行）：owner 供 sweepStaleMultipart 释放**在途 part 记账**
	// （chunk 桶 Scope 是 per-owner 的，仅凭 uploadID 无法定位账本）；key 供 complete 校验
	// 会话归属。旧格式（单行 key）仍可解析（owner 未知 → 清扫时不释放，见 ReadMultipartMeta）。
	mpMetaRel := storage.ChunkPrefix + MultipartPartPrefix + uploadID + ".meta"
	if err := RootWriteFile(tnt.Root(), mpMetaRel, []byte(owner+"\n"+key)); err != nil {
		http.Error(w, "s3: 会话创建失败", http.StatusInternalServerError)
		return
	}
	w.Header().Set(headerContentType, "application/xml")
	fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?><InitiateMultipartUploadResult><Bucket>%s</Bucket><Key>%s</Key><UploadId>%s</UploadId></InitiateMultipartUploadResult>`,
		XMLEscapeText(bucketNameOf(r)), XMLEscapeText(key), uploadID)
}

// readPartBody 有界读取 part 请求体（超限 413 / 读失败 400），返回 ok=false 表示已回包。
//
// 为什么必须有界（审查批次10 P1）：`io.ReadAll` 无上限 = OOM DoS；上限对齐分块上传
// `size.DefaultChunkBodyLimit`（64 MiB）。
func (s *Service) readPartBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, size.DefaultChunkBodyLimit)
	body, err := io.ReadAll(r.Body)
	if err == nil {
		return body, true
	}
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		http.Error(w, "s3: part 过大", http.StatusRequestEntityTooLarge)
		return nil, false
	}
	http.Error(w, "s3: part 读取失败", http.StatusBadRequest)
	return nil, false
}

// s3UploadPart 上传一个 part（PUT ?partNumber&uploadId）。
func (s *Service) s3UploadPart(w http.ResponseWriter, r *http.Request, key string) {
	if !s3MultipartKeyAndAuth(w, r, key) {
		return
	}
	body, ok := s.readPartBody(w, r)
	if !ok {
		return
	}
	owner := s.s3AuthOwner(w, r, body)
	if owner == "" {
		return
	}
	tnt := s.TenantFor(owner, r)
	if tnt == nil || tnt.Root() == nil {
		http.Error(w, msgS3VolumeUnavailable, http.StatusBadRequest)
		return
	}
	uploadID := r.URL.Query().Get("uploadId")
	partNum := r.URL.Query().Get("partNumber")
	if uploadID == "" || partNum == "" {
		http.Error(w, "s3: 缺 uploadId/partNumber", http.StatusBadRequest)
		return
	}
	// partNum 校验（审查批次10 P1 修复）：必须是合法正整数且 ≤ MaxParts——
	// 直接拼路径 <key>.part.<partNum>，非法值（含 / 或 .. 或非数字）会路径注入
	// （os.Root 防逃逸但 DoS）或超数量上限磁盘耗尽。
	pn, perr := strconv.Atoi(partNum)
	if perr != nil || pn <= 0 || pn > MaxParts {
		http.Error(w, "s3: 非法 partNumber", http.StatusBadRequest)
		return
	}
	// **会话必须存在且属于本 owner、且 key 一致**（2026-12-04 真机 E2E 抓到）：
	// 此前只校验参数形态 ⇒ 对**任意** uploadId 都写 part。这些 part 不与任何会话 meta 关联，
	// 而孤儿清扫与 abort 都以 meta 为入口 ⇒ **永久残留**（占磁盘与配额，没有任何路径能回收）。
	// 放在 partNumber 校验**之后**：参数非法仍是 400（参数错误优先于存在性）。
	if !s.requireMultipartSession(w, tnt.Root(), owner, key, uploadID) {
		return
	}
	if r.Header.Get("x-amz-copy-source") != "" {
		s.s3UploadPartCopy(w, r, owner, tnt, uploadID, partNum, key)
		return
	}
	if rejectBadContentMD5(w, r, body) {
		return
	}
	etag, ok := s.storeS3Part(w, tnt, owner, uploadID, partNum, body)
	if !ok {
		return
	}
	w.Header().Set("ETag", `"`+etag+`"`)
	w.WriteHeader(http.StatusOK)
}

// storeS3Part 落一个 part（含在途双账本与 ETag sidecar）；返回 clean ETag。
func (s *Service) storeS3Part(w http.ResponseWriter, tnt *storage.Tenant, owner, uploadID, partNum string, body []byte) (string, bool) {
	partRel := storage.ChunkPrefix + MultipartPartPrefix + uploadID + storage.PartSuffix + partNum
	// **在途 part 记账**（设计 §12.1 第 1 项）：part 落盘即占磁盘与配额，必须当场入双账本
	// （chunk 桶 Scope + 卷容量池），否则 24h 孤儿窗口内可反复超配额写盘。无状态方案：
	// 先 TryReserve 强制额度 → 写成功 → Commit；失败回滚。同 partNumber 重传时旧 part 已计入
	// （prev），写成功后按差分释放（净账 = 新 part 大小）。
	led := s.newS3PartLedger(owner, tnt)
	prev := int64(0)
	if st, serr := tnt.Root().Stat(partRel); serr == nil && st != nil {
		prev = st.Size()
	}
	// 覆盖写/重传同一 part 按**净增量**预留（同大小重传净增量 0，配额恰好用满时不应误 507）；
	// 写失败必须释放本次预留（旧实现失败直接 500 ⇒ reserved 永久泄漏，后续写入假 507）。
	delta := int64(len(body)) - prev
	var resv *PartReservation
	if delta > 0 {
		resv = led.Reserve(delta)
		if resv == nil {
			http.Error(w, "s3: 配额不足", http.StatusInsufficientStorage)
			return "", false
		}
	}
	if err := RootWriteFile(tnt.Root(), partRel, body); err != nil {
		if resv != nil {
			resv.Release()
		}
		http.Error(w, "s3: part 写入失败", http.StatusInternalServerError)
		return "", false
	}
	if resv != nil {
		resv.Commit(led, delta)
	}
	if delta < 0 {
		led.ReleaseCommitted(-delta)
	}
	etag := md5Hex(body)
	s.storePartETag(tnt.Root(), uploadID, partNum, etag)
	return etag, true
}

// s3CompleteMultipart 完成分块上传（POST ?uploadId，body CompleteMultipartUpload）。
//
// 加固数据流（设计文档 2026-09-24-s3-complete-etag.md §数据流 + 配额片）：
//
//  1. body 有界读取（MaxBytesReader）→ 超限 413 / 读失败 400；
//
//  2. 验签 s3AuthOwner → 401/403；
//
//  3. s3TenantFor → 卷不可用 400；uploadId 空 → 400；
//
//  4. xml.Unmarshal 失败 → 400；Parts 空 → 400；
//
//  5. ValidateCompleteParts（范围+重复，排序前）→ 400；
//
//  6. ReadMultipartMeta：meta 缺失或内容 != 当前 key → 409（会话归属校验）；
//
//  7. sort 升序；UserRel/MkdirAll；
//
//  8. s3PartTotalSize（Stat 合计）+ 目标 prev 预读（覆盖写差分）→ 结算句柄（**不再预留**：
//     在途 part 上传时已入账，见 s3_part_ledger.go）；
//
//  9. 逐 part 单遍拷贝+哈希（io.MultiWriter(f, md5.New())）→ ETag 比对 400 / IO 错误 500 /
//     part 缺失 400；任一失败关目标 + best-effort 清理临时文件，parts 不删除；
//
//  10. 成功：Close f、AtomicRename 目标、再删除 parts/ETag sidecar/会话 meta 并逐个释放
//     记账，目标按 prev→total 差分计入（净账 = 目标大小）。
//
// 清理不变量：任何 400/500 返回前，若目标已 OpenFile，必须 Close + best-effort Remove(rel)；
// part 文件只在成功拷贝后移除（失败保留，允许重试 complete）——保留的 parts 仍占盘，
// 其记账也**必须保留**（不得释放，否则失败重试可兑换超额写入）。
// s3CompletePlan 是 s3CompleteMultipart 的解析/校验结果（校验失败时已回包并终止）。
type s3CompletePlan struct {
	owner    string
	tnt      *storage.Tenant
	root     *storage.Root
	uploadID string
	parts    []CompletePart
	rel      string
	// led 是 part 所在（chunk 桶）的双账本句柄：complete 逐 part 删除时逐个释放记账。
	led *PartLedger
}

// CompleteSettlement 是 complete 的配额**转移**结算句柄：把在途 part 已记的账转移到目标
// 文件（净账 = 目标大小，不双计；不变量见 s3_part_ledger.go）。
type CompleteSettlement struct {
	Scope *quota.Scope
	Pool  *quota.Pool
	Prev  int64
}

// s3TargetPhysSize 返回目标文件的**落盘**字节数（加密卷 = 密文长度）——结算口径的唯一事实源。
//
// stat 失败/为 0 时回落 fallback（parts 合计）：宁可沿用逻辑值，也不记 0——0 会把已落盘的
// 字节**完全漏账**（比少记 overhead 更差）。
func s3TargetPhysSize(root *storage.Root, rel string, fallback int64) int64 {
	if info, err := root.Stat(rel); err == nil && info != nil && info.Size() > 0 {
		return info.Size()
	}
	return fallback
}

// commitTarget 把目标文件计入账本：覆盖写按 prev→total 差分，新文件按 0→total。
//
// 此处**不做预留**：这批字节在 part 上传时已预留+提交（上传期强制额度），complete 只是
// 把它们从 parts 释放再转到目标；若在此处再预留 total 会把同一批字节双计（峰值 ≈ 2×），
// 使「配额刚好等于文件大小」的 multipart 上传恒被 507 拒绝。
//
// **口径（2026-10-16 高风险区审核修复）**：入账尺寸取**目标落盘真值**（`root.Stat` = 加密卷上
// 的密文长度），而非 `total`（= parts 的**明文**合计——in-flight part 是明文暂存）。目标经
// `writeUserVisible` **透明加密** ⇒ 用 total 会把已落盘字节**少记** `(物理 − 逻辑)`；且 `prev`
// 本就取自 `root.Stat`（**物理**）⇒ 用 total 会是**混口径 Adjust**（覆盖写双向出错）。
// 与归档路径（`cloudArchiveSettleQuota` 的 `actual = root.Stat(rel).Size()`）同源。
func (s *CompleteSettlement) CommitTarget(root *storage.Root, rel string, total int64) {
	if s == nil || total < 0 {
		return
	}
	total = s3TargetPhysSize(root, rel, total)
	if s.Scope != nil {
		s.Scope.Adjust(s.Prev, total)
	}
	if s.Pool != nil {
		s.Pool.Adjust(s.Prev, total)
	}
}

// s3CompleteReadBody 有界读取 complete 请求体（超限 413 / 读失败 400）；失败时已回包，返回 ok=false。
func s3CompleteReadBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	// 1. body 有界（审查批次10 P1 姊妹面，OOM DoS）。
	r.Body = http.MaxBytesReader(w, r.Body, size.DefaultChunkBodyLimit)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		httpsError := &http.MaxBytesError{}
		if errors.As(err, &httpsError) {
			http.Error(w, "s3: complete 请求体过大", http.StatusRequestEntityTooLarge)
		} else {
			http.Error(w, "s3: complete 请求体读取失败", http.StatusBadRequest)
		}
		return nil, false
	}
	return body, true
}

// s3CompletePrepare 完成验签/卷校验/body 解析/part 校验/会话归属/排序与目标路径；
// 任一失败已回包，返回 ok=false。
func (s *Service) s3CompletePrepare(w http.ResponseWriter, r *http.Request, key string, body []byte) (*s3CompletePlan, bool) {
	// 2. 验签（body 参与 SigV4）。
	owner := s.s3AuthOwner(w, r, body)
	if owner == "" {
		return nil, false
	}
	// 3. 卷/uploadId。
	tnt := s.TenantFor(owner, r)
	if tnt == nil || tnt.Root() == nil {
		http.Error(w, msgS3VolumeUnavailable, http.StatusBadRequest)
		return nil, false
	}
	root := tnt.Root()
	uploadID := r.URL.Query().Get("uploadId")
	if uploadID == "" {
		http.Error(w, "s3: 缺 uploadId", http.StatusBadRequest)
		return nil, false
	}
	// 4. 解析 body。
	var req struct {
		Parts []CompletePart `xml:"Part"`
	}
	if xml.Unmarshal(body, &req) != nil {
		http.Error(w, "s3: CompleteMultipartUpload body 解析失败", http.StatusBadRequest)
		return nil, false
	}
	if len(req.Parts) == 0 {
		http.Error(w, "s3: 无 part", http.StatusBadRequest)
		return nil, false
	}
	// 5. PartNumber 范围/重复（排序前）。
	if verr := ValidateCompleteParts(req.Parts); verr != nil {
		http.Error(w, "s3: "+verr.Error(), http.StatusBadRequest)
		return nil, false
	}
	// 6. 会话归属校验：meta 缺失 / owner 不匹配 / 内容 != 当前 key → 409
	// （chunk 桶按卷共享，meta owner 是跨 owner 越权的唯一判据，不能只看 key）。
	metaOwner, metaKey, merr := ReadMultipartMeta(root, uploadID)
	if merr != nil || metaOwner != owner || metaKey != key {
		http.Error(w, "s3: 会话无效或 key 不匹配", http.StatusConflict)
		return nil, false
	}
	// 7. 排序 + 目标路径。
	sort.Slice(req.Parts, func(i, j int) bool { return req.Parts[i].PartNumber < req.Parts[j].PartNumber })
	rel, ok := tnt.UserRel(key)
	if !ok {
		http.Error(w, "s3: 路径非法", http.StatusBadRequest)
		return nil, false
	}
	if dir := pathDir(rel); dir != "." {
		_ = root.MkdirAll(dir, 0o755)
	}
	return &s3CompletePlan{
		owner:    owner,
		tnt:      tnt,
		root:     root,
		uploadID: uploadID,
		parts:    req.Parts,
		rel:      rel,
		led:      s.newS3PartLedger(owner, tnt),
	}, true
}

// s3CompleteMeasure 合计 parts 大小（= 在途 part 已记的字节）并预读目标 prev，返回结算句柄；
// 任一 part 缺失 → 400（同 ETag 片语义），返回 ok=false。
func (s *Service) s3CompleteMeasure(w http.ResponseWriter, plan *s3CompletePlan) (int64, *CompleteSettlement, bool) {
	// 8. 合计 parts（缺失即 400，同 ETag 片语义）。
	total, terr := s3PartTotalSize(plan.root, plan.uploadID, plan.parts)
	if terr != nil {
		http.Error(w, "s3: "+terr.Error(), http.StatusBadRequest)
		return 0, nil, false
	}
	//    prev 预读（覆盖写差分）。
	prev := int64(0)
	if st, statErr := plan.root.Stat(plan.rel); statErr == nil && st != nil {
		prev = st.Size()
	}
	return total, &CompleteSettlement{
		Scope: s.d.QuotaScopeFor(plan.owner, plan.rel),
		Pool:  s.d.VolumePoolForTenant(plan.tnt),
		Prev:  prev,
	}, true
}

// s3CompleteTempRel 返回本次 complete 的拼接临时路径（chunk 桶内，成功后原子 rename 到目标）。
func s3CompleteTempRel(uploadID string) string {
	return storage.ChunkPrefix + S3CompleteTempPrefix + uploadID + ".tmp"
}

// validateCompletePartETags 在写出/删除任何 part 之前预校验全部 part 的 ETag：
// 优先读 part ETag sidecar（上传时落盘，零读取）；旧会话无 sidecar 时回退读 part 重算。
// 返回 HTTP 状态码（0 = 通过）与错误。
func (s *Service) validateCompletePartETags(plan *s3CompletePlan) (int, error) {
	for _, p := range plan.parts {
		numStr := strconv.Itoa(p.PartNumber)
		actual := ""
		if b, err := readRootFile(plan.root, MultipartPartETagRel(plan.uploadID, numStr)); err == nil && len(b) > 0 {
			actual = string(b)
		} else {
			partRel := storage.ChunkPrefix + MultipartPartPrefix + plan.uploadID + storage.PartSuffix + numStr
			rc, oerr := plan.root.Open(partRel)
			if oerr != nil {
				return http.StatusBadRequest, fmt.Errorf("part %d 缺失", p.PartNumber)
			}
			b, rerr := io.ReadAll(io.LimitReader(rc, size.DefaultChunkBodyLimit))
			_ = rc.Close()
			if rerr != nil {
				return http.StatusInternalServerError, fmt.Errorf("part %d 读取失败", p.PartNumber)
			}
			actual = md5Hex(b)
		}
		if NormalizeETag(p.ETag) != actual {
			return http.StatusBadRequest, fmt.Errorf("part %d ETag 不匹配（期望 %s 实际 %s）",
				p.PartNumber, NormalizeETag(p.ETag), actual)
		}
	}
	return 0, nil
}

// s3CompleteWriteParts 把各 part 顺序拼接到**临时文件**（逐 part 单遍拷贝+哈希+ETag 校验）；
// 任一失败已回包并清理临时文件（**既有目标对象保持原样**，S3 语义：失败的 complete 不得
// 破坏替换前的对象），返回 ok=false。此处**不删除任何 part**（删除与释放记账统一延后到
// 目标原子替换成功之后，保证失败可重试）。
func (s *Service) s3CompleteWriteParts(w http.ResponseWriter, plan *s3CompletePlan) (string, []byte, bool) {
	tempRel := s3CompleteTempRel(plan.uploadID)
	removeTemp := func() { _ = plan.root.Remove(tempRel) }
	// 目标写走**用户可见**入口：加密卷 transparent 加密落盘（raw OpenFile 会写明文 =
	// at-rest 加密被绕过，评审 P0 的 multipart 面）。in-flight part 仍是明文暂存（分片
	// 可续传，且 GCM 流不可拼接）——finalize 单遍加密。
	f, err := rootfs.WriteUserVisible(plan.root, tempRel, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		http.Error(w, "s3: 目标创建失败", http.StatusInternalServerError)
		return "", nil, false
	}
	// 各 part 原始 md5 字节（复合 ETag 用：hex(md5(concat(md5(p1)...)))-N）。
	var partMd5s []byte
	for _, p := range plan.parts {
		partRel := storage.ChunkPrefix + MultipartPartPrefix + plan.uploadID + storage.PartSuffix + strconv.Itoa(p.PartNumber)
		pf, perr := plan.root.Open(partRel)
		if perr != nil {
			_ = f.Close()
			removeTemp()
			http.Error(w, fmt.Sprintf("s3: part %d 缺失", p.PartNumber), http.StatusBadRequest)
			return "", nil, false
		}
		hasher := md5.New() //nolint:gosec // G401: S3 ETag 协议要求 MD5（内容校验标识，非安全用途）
		_, cerr := io.Copy(io.MultiWriter(f, hasher), pf)
		_ = pf.Close()
		if cerr != nil {
			_ = f.Close()
			removeTemp()
			http.Error(w, "s3: part 拼接失败", http.StatusInternalServerError)
			return "", nil, false
		}
		actual := hex.EncodeToString(hasher.Sum(nil))
		if NormalizeETag(p.ETag) != actual {
			_ = f.Close()
			removeTemp()
			http.Error(w, fmt.Sprintf("s3: part %d ETag 不匹配（期望 %s 实际 %s）", p.PartNumber, NormalizeETag(p.ETag), actual), http.StatusBadRequest)
			return "", nil, false
		}
		partMd5s = append(partMd5s, hasher.Sum(nil)...)
	}
	if f.Close() != nil {
		removeTemp()
		http.Error(w, "s3: 目标关闭失败", http.StatusInternalServerError)
		return "", nil, false
	}
	return tempRel, partMd5s, true
}

// finalizeCompletedParts 在目标已成功替换后删除各 part、释放记账并清理 ETag sidecar。
// 返回是否全部 part 都删除成功；有残留时调用方保留会话 meta 让孤儿清扫后续回收。
func (s *Service) finalizeCompletedParts(plan *s3CompletePlan) bool {
	allRemoved := true
	for _, p := range plan.parts {
		numStr := strconv.Itoa(p.PartNumber)
		partRel := storage.ChunkPrefix + MultipartPartPrefix + plan.uploadID + storage.PartSuffix + numStr
		if !plan.led.removePartReleasing(plan.root, partRel) {
			allRemoved = false
			s.d.Logger.Warn("s3: 清理已完成会话 part 失败（保留 meta 待清扫）", "session", plan.uploadID, "part", p.PartNumber)
			continue
		}
		if err := plan.root.Remove(MultipartPartETagRel(plan.uploadID, numStr)); err != nil && !errors.Is(err, os.ErrNotExist) {
			s.d.Logger.Warn("s3: 清理 part ETag sidecar 失败", "session", plan.uploadID, "part", p.PartNumber, "error", err)
		}
	}
	return allRemoved
}

func (s *Service) s3CompleteMultipart(w http.ResponseWriter, r *http.Request, key string) {
	if !s3MultipartKeyAndAuth(w, r, key) {
		return
	}
	// 1. body 有界（审查批次10 P1 姊妹面，OOM DoS）。
	body, ok := s3CompleteReadBody(w, r)
	if !ok {
		return
	}
	// 2-7. 验签/卷校验/body 解析/part 校验/会话归属/排序与目标路径。
	plan, ok := s.s3CompletePrepare(w, r, key, body)
	if !ok {
		return
	}
	// 8. 配额**转移**测量（设计文档 2026-09-24-s3-complete-quota.md + 2026-10-11 §12.1）。
	total, settle, ok := s.s3CompleteMeasure(w, plan)
	if !ok {
		return
	}
	// 8.5 ETag 预校验：必须在写出/删除任何 part 之前完成（后续 part ETag 错时不得删已拷贝 part，
	// 否则客户端修正后重试仍报缺 part，必须重传）。
	if status, verr := s.validateCompletePartETags(plan); verr != nil {
		http.Error(w, "s3: "+verr.Error(), status)
		return
	}
	// 9. 写临时拼接文件 + 逐 part 单遍拷贝+哈希（删除即释放该 part 的在途记账）。
	tempRel, partMd5s, ok := s.s3CompleteWriteParts(w, plan)
	if !ok {
		return
	}
	// 10. 原子替换目标（临时文件 → 目标）：rename 失败（如封印/父路径被占）时旧对象保持原样，
	// 只清临时文件；成功后旧对象才被新内容替换（失败不掉旧数据的 S3 语义）。
	if rerr := plan.root.AtomicRename(tempRel, plan.rel); rerr != nil {
		_ = plan.root.Remove(tempRel)
		http.Error(w, "s3: 目标替换失败", http.StatusInternalServerError)
		return
	}
	// 11. 只有目标已成功替换后才删 parts/释放记账/清 ETag sidecar（失败保留 parts 可重试）。
	allPartsRemoved := s.finalizeCompletedParts(plan)
	// 12. 目标计入（parts → 目标，净账 = 目标大小；口径折算在 commitTarget 内，见其注释）。
	settle.CommitTarget(plan.root, plan.rel, total)
	metaRel := storage.ChunkPrefix + MultipartPartPrefix + plan.uploadID + ".meta"
	if allPartsRemoved {
		if err := plan.root.Remove(metaRel); err != nil && !errors.Is(err, os.ErrNotExist) {
			s.d.Logger.Warn("s3: 删除已完成会话 meta 失败", "session", plan.uploadID, "error", err)
		}
	} else {
		s.d.Logger.Warn("s3: 已完成会话仍有残留 part，保留 meta 待孤儿清扫", "session", plan.uploadID)
	}
	// 复合 ETag **必须先算**：它是本响应与后续 HEAD 的共同事实，要随 sidecar 一起落盘。
	comp := md5.Sum(partMd5s) //nolint:gosec // G401: S3 复合 ETag 协议要求 MD5（非安全用途）
	compositeETag := hex.EncodeToString(comp[:]) + "-" + strconv.Itoa(len(plan.parts))
	// M1 修复：multipart complete 是本地旁路写（root 直写不经 files.Service）——补
	// 「到达即建」meta（与单次 s3 PUT/上传一致）；失败 Warn 兜底不阻断成功响应。
	// `s3_etag` 一并落盘（带引号的 HTTP 形态）：否则 HEAD 只能现算 md5（读全对象）或给不出
	// ETag，与本次响应矛盾。XML body 里的 ETag 按 S3 惯例**不带**引号。
	if s.d.Meta != nil {
		if mErr := s.d.Meta.WriteMeta(r.Context(), plan.owner, plan.root, plan.rel, map[string]any{MetaETagKey: `"` + compositeETag + `"`}); mErr != nil {
			s.d.Logger.Warn("s3 multipart 写后 meta 落盘失败（读侧将不校验）", "key", key, "error", mErr)
		}
	}
	// 响应：Bucket/Key（XML 转义防注入）+ 复合 ETag（S3 分块标准形态；哈希已在循环内）。
	w.Header().Set(headerContentType, "application/xml")
	fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?><CompleteMultipartUploadResult><Bucket>%s</Bucket><Key>%s</Key><ETag>%s</ETag></CompleteMultipartUploadResult>`,
		XMLEscapeText(bucketNameOf(r)), XMLEscapeText(key), compositeETag)
}

// MultipartOrphanTTL 是孤儿分块会话的存活上限（秒）：超过则视为客户端已放弃——
// Initiate→Complete 的正常窗口是分钟级（大文件 ≤ 小时级），24h 足够宽裕且防无限残留。
const MultipartOrphanTTL = 24 * time.Hour

// sweepStaleMultipart 清扫过期孤儿分块会话（M9a）：遍历 chunk 桶内 `s3mp-<id>.meta`，
// meta mtime 早于 TTL 的会话，删除其全部 `s3mp-<id>-<part>` 与 meta 本身（best-effort；
// 删除失败只记 Warn，不阻断新会话创建）。返回清扫的会话数（供测试/可观测）。
func (s *Service) SweepStaleMultipart(root *storage.Root) int {
	entries, err := root.ReadDir("chunk")
	if err != nil {
		return 0
	}
	swept := 0
	for _, e := range entries {
		uploadID, stale := staleMultipartSession(e, time.Now())
		if !stale {
			continue
		}
		if s.removeMultipartSession(root, entries, uploadID) {
			swept++
		}
	}
	s.sweepStaleCompleteTemps(root, entries)
	if swept > 0 {
		s.d.Logger.Info("s3: 清扫过期孤儿分块会话", "sessions", swept)
	}
	return swept
}

// sweepStaleCompleteTemps 清理崩溃残留的 complete 拼接临时文件（chunk 桶内
// `s3complete-*.tmp`，超过 MultipartOrphanTTL 才清；不计账——临时文件从未入账）。
func (s *Service) sweepStaleCompleteTemps(root *storage.Root, entries []os.DirEntry) {
	now := time.Now()
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), S3CompleteTempPrefix) {
			continue
		}
		info, err := e.Info()
		if err != nil || now.Sub(info.ModTime()) < MultipartOrphanTTL {
			continue
		}
		if rerr := root.Remove(storage.ChunkPrefix + e.Name()); rerr != nil {
			s.d.Logger.Warn("s3: 清理过期 complete 临时文件失败", "entry", e.Name(), "error", rerr)
		}
	}
}

// staleMultipartSession 判定条目是否为**过期的**分块会话 meta（`s3mp-<id>.meta` 且 mtime
// 早于 TTL）；返回上传 ID 与是否过期。
func staleMultipartSession(e os.DirEntry, now time.Time) (string, bool) {
	name := e.Name()
	if !strings.HasPrefix(name, MultipartPartPrefix) || !strings.HasSuffix(name, ".meta") {
		return "", false
	}
	info, err := e.Info()
	if err != nil || now.Sub(info.ModTime()) < MultipartOrphanTTL {
		return "", false
	}
	uploadID := strings.TrimSuffix(strings.TrimPrefix(name, MultipartPartPrefix), ".meta")
	return uploadID, uploadID != ""
}

// removeMultipartSession 删除某会话的全部 parts 与 meta，并对**删除成功**的 part 逐个
// 释放双账本记账（owner 从会话 meta 解析：chunk 桶 Scope 是 per-owner 的；旧格式 meta
// 无 owner 行 ⇒ 账本为 no-op，只清文件不误扣他人账）。
//
// 返回值：part 全部清空（含无 part）⇒ true；有 part 删除失败 ⇒ false 且**保留 meta**，
// 下次 SweepStaleMultipart 仍能找到入口重试（旧实现忽略删除失败仍删 meta ⇒ 残留 part
// 永久成为无主孤儿，磁盘/配额永不释放）。meta 删除失败仍返回 true（parts 已清，仅 meta
// 残留，下次扫到再删）。
func (s *Service) removeMultipartSession(root *storage.Root, entries []os.DirEntry, uploadID string) bool {
	s.removePartETags(root, entries, uploadID)
	owner, _, _ := ReadMultipartMeta(root, uploadID)
	var led *PartLedger
	if owner != "" {
		led = s.newS3PartLedger(owner, s.d.TenantFor(owner))
	} else {
		led = &PartLedger{}
	}
	n, bytes, failed := led.removeSessionParts(root, entries, uploadID)
	if n > 0 {
		s.d.Logger.Info("s3: 释放孤儿 part 记账", "session", uploadID, "parts", n, "bytes", bytes)
	}
	metaRel := storage.ChunkPrefix + MultipartPartPrefix + uploadID + ".meta"
	if failed > 0 {
		s.d.Logger.Warn("s3: 孤儿分块会话仍有 part 删除失败，保留 meta 待重试",
			"session", uploadID, "failed", failed, "meta", metaRel)
		return false
	}
	if rerr := root.Remove(metaRel); rerr != nil {
		s.d.Logger.Warn("s3: 清理孤儿分块会话 meta 失败", "meta", metaRel, "error", rerr)
	}
	return true
}

// readRootFile 读取 root 内的小文件（storage.Root 只暴露 Open，无 ReadFile）。
func readRootFile(root *storage.Root, rel string) ([]byte, error) {
	rc, err := root.Open(rel)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rc.Close() }()
	return io.ReadAll(io.LimitReader(rc, 4096))
}

// partETagOf 读 ETag sidecar；缺失（旧会话）时**重算该 part 的 md5**（单块 ≤ 64 MiB，有界）。
func (s *Service) partETagOf(root *storage.Root, uploadID, numStr, partRel string) string {
	if b, err := readRootFile(root, MultipartPartETagRel(uploadID, numStr)); err == nil && len(b) > 0 {
		return string(b)
	}
	rc, oerr := root.Open(partRel)
	if oerr != nil {
		return ""
	}
	defer func() { _ = rc.Close() }()
	b, rerr := io.ReadAll(io.LimitReader(rc, size.DefaultChunkBodyLimit))
	if rerr != nil {
		return ""
	}
	return md5Hex(b)
}

// storePartETag 落 part 的 ETag sidecar（ListParts 原样回读；见 MultipartPartETagPrefix）。
// 失败只 Warn：ListParts 会回退到「重算该 part 的 md5」（正确性不受影响，只是更慢）。
func (s *Service) storePartETag(root *storage.Root, uploadID, partNum, etag string) {
	if err := RootWriteFile(root, MultipartPartETagRel(uploadID, partNum), []byte(etag)); err != nil {
		s.d.Logger.Warn("s3: part ETag sidecar 写入失败（ListParts 将回退重算）",
			"session", uploadID, "part", partNum, "error", err)
	}
}

// requireMultipartSession 校验会话归属并写 404；返回 false 表示已回包。
func (s *Service) requireMultipartSession(w http.ResponseWriter, root *storage.Root, owner, key, uploadID string) bool {
	if err := s.assertMultipartSession(root, owner, key, uploadID); err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return false
	}
	return true
}

// assertMultipartSession 校验分块会话存在、属于 owner、且与本请求 key 一致。
//
// 返回 error 时调用方回 404（不泄露他人会话存在性：不存在/不属于自己/不匹配一律同一结论）。
func (s *Service) assertMultipartSession(root *storage.Root, owner, key, uploadID string) error {
	metaOwner, metaKey, err := ReadMultipartMeta(root, uploadID)
	if err != nil || metaOwner != owner {
		return errS3SessionNotFound
	}
	if key != "" && metaKey != key {
		return errS3SessionNotFound
	}
	return nil
}

// s3AbortMultipart 中止分块上传（DELETE ?uploadId → 清 parts + meta）。
func (s *Service) s3AbortMultipart(w http.ResponseWriter, r *http.Request, key string) {
	if !s3MultipartKeyRequired(w, key) {
		return
	}
	owner := s.s3AuthOwner(w, r, nil)
	if owner == "" {
		return
	}
	tnt := s.TenantFor(owner, r)
	if tnt == nil || tnt.Root() == nil {
		http.Error(w, msgS3VolumeUnavailable, http.StatusBadRequest)
		return
	}
	uploadID := r.URL.Query().Get("uploadId")
	if uploadID == "" {
		http.Error(w, "s3: 缺 uploadId", http.StatusBadRequest)
		return
	}
	// 会话归属/存在性/key 校验：越权或不存在一律 404，不得删除他人会话的 parts/meta
	// （也不得用调用方账本去释放他人凭证背书的 part 记账）。
	root := tnt.Root()
	if !s.requireMultipartSession(w, root, owner, key, uploadID) {
		return
	}
	// 清全部 parts（遍历 chunk 桶匹配前缀），并**逐个删除即释放**在途 part 记账：abort 是
	// 「客户端主动放弃」路径，字节已消失，账本必须同步回收（设计 §12.1 第 1 项）。
	entries, rerr := root.ReadDir("chunk")
	if rerr != nil && !os.IsNotExist(rerr) {
		s.d.Logger.Warn("s3: abort 读取 chunk 桶失败，保留会话 meta 待重试",
			"session", uploadID, "error", rerr)
		http.Error(w, "s3: 中止分块上传失败", http.StatusInternalServerError)
		return
	}
	if rerr == nil {
		led := s.newS3PartLedger(owner, tnt)
		n, bytes, failed := led.removeSessionParts(root, entries, uploadID)
		if n > 0 {
			s.d.Logger.Info("s3: abort 释放 part 记账", "session", uploadID, "parts", n, "bytes", bytes)
		}
		s.removePartETags(root, entries, uploadID)
		if failed > 0 {
			// 保留 meta：残留 part 需由清扫器继续重试（meta 是唯一会话入口）。
			s.d.Logger.Warn("s3: abort 有 part 删除失败，保留会话 meta 待重试",
				"session", uploadID, "failed", failed)
			http.Error(w, "s3: 中止分块上传失败（部分 part 未清理）", http.StatusInternalServerError)
			return
		}
	}
	_ = root.Remove(storage.ChunkPrefix + MultipartPartPrefix + uploadID + ".meta")
	w.WriteHeader(http.StatusNoContent)
}

// s3RequireAuthHeader 在读取请求体之前做廉价认证头预检：缺失 ⇒ 401、格式不对 ⇒ 403
// （与 s3AuthOwner 的错误面一致）。先于 body 读取拒绝，避免未认证客户端用大 body/慢流
// 在鉴权前消耗内存与连接；真正验签仍由 s3AuthOwner 在读完 body 后完成。
func s3RequireAuthHeader(w http.ResponseWriter, r *http.Request) bool {
	auth := r.Header.Get("Authorization")
	if auth == "" {
		http.Error(w, msgS3Unauth, http.StatusUnauthorized)
		return false
	}
	if !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 ") {
		http.Error(w, msgS3AuthFailed, http.StatusForbidden)
		return false
	}
	return true
}

// s3AuthOwner 验签 + 返回 owner（失败写响应并返回空串）。
func (s *Service) s3AuthOwner(w http.ResponseWriter, r *http.Request, body []byte) string {
	ak, err := s.sigV4Verify(r, body)
	if err != nil {
		if r.Header.Get("Authorization") == "" {
			http.Error(w, msgS3Unauth, http.StatusUnauthorized)
			return ""
		}
		http.Error(w, msgS3AuthFailed, http.StatusForbidden)
		return ""
	}
	return ak
}

func pathDir(rel string) string {
	idx := strings.LastIndex(rel, "/")
	if idx < 0 {
		return "."
	}
	return rel[:idx]
}

// RootWriteFile 用 OpenFile 写（Root 无 WriteFile——OpenFile + 全量写）。
func RootWriteFile(root *storage.Root, rel string, data []byte) error {
	if dir := pathDir(rel); dir != "." {
		_ = root.MkdirAll(dir, 0o755)
	}
	f, err := root.OpenFile(rel, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	_, cerr := f.Write(data)
	_ = f.Close()
	return cerr
}

// md5Hex 返回 data 的 MD5 hex（S3 ETag 语义——S3 协议要求，非安全用途）。
//
//nolint:gosec // G401: S3 ETag 协议要求 MD5（仅内容校验标识）
func md5Hex(data []byte) string {
	h := md5.Sum(data) // NOSONAR: S4790 — S3 ETag 协议强制要求 MD5（非安全用途，同上方 gosec 说明）
	return hex.EncodeToString(h[:])
}

// ReadMultipartMeta 读取 init 写入的会话 meta（chunk/s3mp-<uploadID>.meta，内容 = `owner\nkey`），
// 返回 owner 与 key。不存在/读失败返回错误（调用方按 409「会话无效」处理）。
// 是 RootWriteFile 的反向（设计文档 2026-09-24-s3-complete-etag.md §组件）。
//
// 兼容旧格式（单行 = key）：owner 返回空串——sweepStaleMultipart 对 owner 未知的会话只清
// 文件、不释放记账（宁可少释放，也不误扣其他 owner 的账本）。
func ReadMultipartMeta(root *storage.Root, uploadID string) (owner, key string, err error) {
	metaRel := storage.ChunkPrefix + MultipartPartPrefix + uploadID + ".meta"
	f, err := root.Open(metaRel)
	if err != nil {
		return "", "", err
	}
	defer f.Close()
	b, rerr := io.ReadAll(f)
	if rerr != nil {
		return "", "", rerr
	}
	content := string(b)
	if before, after, ok := strings.Cut(content, "\n"); ok {
		return before, after, nil
	}
	return "", content, nil
}

// NormalizeETag 归一客户端回传的 part ETag：去引号——兼容带引号（upload-part 返回
// `"md5"`，AWS SDK/rclone 原样回传）与不带引号两种形态（设计文档 §组件）。
func NormalizeETag(s string) string {
	return strings.Trim(s, `"`)
}

// ValidateCompleteParts 在排序前校验每个 PartNumber ∈ [1, MaxParts] 且无重复
// （设计文档 §组件：范围/重复 → 400）。
func ValidateCompleteParts(parts []CompletePart) error {
	seen := make(map[int]struct{}, len(parts))
	for _, p := range parts {
		if p.PartNumber < 1 || p.PartNumber > MaxParts {
			return fmt.Errorf("非法 PartNumber %d", p.PartNumber)
		}
		if _, dup := seen[p.PartNumber]; dup {
			return fmt.Errorf("重复 PartNumber %d", p.PartNumber)
		}
		seen[p.PartNumber] = struct{}{}
	}
	return nil
}

// s3PartTotalSize 逐个 root.Open(partRel) + Stat 求和（合计 parts 大小，配额预留用）。
// Stat 而非读内容——part 已上传并校验过，避免二次 IO；与 s3UploadPart 的
// size.DefaultChunkBodyLimit 上限配合，总量有界（设计文档 2026-09-24-s3-complete-quota.md）。
// 任一 part Open/Stat 失败返回错误（调用方按 400 part 缺失）。
func s3PartTotalSize(root *storage.Root, uploadID string, parts []CompletePart) (int64, error) {
	var total int64
	for _, p := range parts {
		partRel := storage.ChunkPrefix + MultipartPartPrefix + uploadID + storage.PartSuffix + strconv.Itoa(p.PartNumber)
		pf, err := root.Open(partRel)
		if err != nil {
			return 0, fmt.Errorf("part %d 缺失", p.PartNumber)
		}
		st, serr := pf.Stat()
		pf.Close()
		if serr != nil {
			return 0, serr
		}
		total += st.Size()
	}
	return total, nil
}

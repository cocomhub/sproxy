// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package s3

// s3_server.go 是 S3 兼容服务端（roadmap P2 S3 兼容服务端）：
//
//   - /s3/<key> 路由：AWS SigV4 签名认证（Authorization: AWS4-HMAC-SHA256）。
//     AccessKey = sproxy 凭据 AK → ring 查 SK → hmac 重算签名比对（常量时间）。
//   - 端点：GET（下载）/ PUT（上传）/ DELETE（删除）。
//   - owner 映射：AK 的 owner 即请求者（AuthActorFrom）；路径相对 user 桶。
//
// 纯标准库实现 SigV4 验签（crypto/hmac + sha256 + crypto/subtle），不引第三方。

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/cocomhub/sproxy/internal/httpx"
	"github.com/cocomhub/sproxy/pkg/cryptox"
	"github.com/cocomhub/sproxy/pkg/rootfs"

	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/volume"
)

// s3ServiceName 是 SigV4 签名服务名（S3）。
const s3ServiceName = "s3"

// XMLEscapeText 转义 XML 文本特殊字符（& < > " '）。
func XMLEscapeText(s string) string {
	replacer := strings.NewReplacer(
		"&", "&amp;",
		"<", "&lt;",
		">", "&gt;",
		"\"", "&quot;",
		"'", "&apos;",
	)
	return replacer.Replace(s)
}

// s3ListBuckets 处理 GET /s3/（无 list-type）：ListAllMyBucketsResult XML。
// 枚举请求者 ACL 可见的本地卷名（卷即桶语义；外部卷不列——其无本地 user 桶形态）。
// 复用 sigV4Verify 验签 + volume.AllowedVolumes（ACL 视图）。
func (s *Service) s3ListBuckets(w http.ResponseWriter, r *http.Request) {
	ak, err := s.sigV4Verify(r, nil)
	if err != nil {
		if r.Header.Get("Authorization") == "" {
			http.Error(w, msgS3Unauth, http.StatusUnauthorized)
			return
		}
		http.Error(w, msgS3AuthFailed, http.StatusForbidden)
		return
	}
	owner := ak
	w.Header().Set(headerContentType, "application/xml")
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?><ListAllMyBucketsResult><Owner><ID>sproxy</ID><DisplayName>sproxy</DisplayName></Owner><Buckets>`)
	if s.d.Volumes != nil {
		for _, v := range volume.AllowedVolumes(s.d.Volumes.All(), owner) {
			// 只列本地卷（`HasLocalRootFor` = 本地根形态；外部卷无 user 桶语义不列）。
			if s.d.Volumes.HasLocalRootFor(owner, v.Name) {
				fmt.Fprintf(&b, `<Bucket><Name>%s</Name><CreationDate>%s</CreationDate></Bucket>`,
					XMLEscapeText(v.Name), time.Now().UTC().Format(time.RFC3339))
			}
		}
	}
	b.WriteString(`</Buckets></ListAllMyBucketsResult>`)
	_, _ = w.Write([]byte(b.String()))
}

// sigV4Verify 验签 SigV4 Authorization 头。
// 返回 (ak, nil) 成功；失败返回错误（调用方映射 401/403）。
func (s *Service) sigV4Verify(r *http.Request, body []byte) (string, error) {
	auth := r.Header.Get("Authorization")
	if !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 ") {
		return "", fmt.Errorf("s3: 缺少 SigV4 认证头")
	}
	// 解析 Credential=AK/date/region/s3/aws4_request, SignedHeaders=..., Signature=...
	var ak, dateStamp, signedHeaders, signature string
	for part := range strings.SplitSeq(strings.TrimPrefix(auth, "AWS4-HMAC-SHA256 "), ", ") {
		kv := strings.SplitN(part, "=", 2)
		if len(kv) != 2 {
			continue
		}
		switch kv[0] {
		case "Credential":
			creds := strings.Split(kv[1], "/")
			if len(creds) == 5 {
				ak, dateStamp = creds[0], creds[1]
			}
		case "SignedHeaders":
			signedHeaders = kv[1]
		case "Signature":
			signature = kv[1]
		}
	}
	if ak == "" || dateStamp == "" || signature == "" {
		return "", fmt.Errorf("s3: SigV4 头字段缺失")
	}
	// ring 查 AK 的最新存活 SK（S3 AK = sproxy AccessKey，不依赖 skeyID）。
	if s.d.Credentials == nil {
		return "", fmt.Errorf("s3: 凭据表不可用")
	}
	entry := s.d.Credentials.CoreEntry(ak)
	if entry == nil || len(entry.SK) == 0 {
		return "", fmt.Errorf("s3: AK %s 无效", ak)
	}
	// S3 客户端配的 SecretAccessKey = SproxySig SK 的 64-hex（与 SproxySig 验签同源）。
	sk := hex.EncodeToString(entry.SK)
	// 重算签名。
	amzDate := r.Header.Get("x-amz-date")
	region := "us-east-1" // 兼容端点固定 region（客户端配置一致）
	payloadHash := hex.EncodeToString(sha256sumBody(body, r))
	canonicalHeaders := "host:" + r.Host + "\nx-amz-content-sha256:" + payloadHash + "\nx-amz-date:" + amzDate + "\n"
	signedList := strings.Join(strings.Split(signedHeaders, ";"), ";")
	canonicalRequest := strings.Join([]string{r.Method, r.URL.EscapedPath(), r.URL.RawQuery, canonicalHeaders, signedList, payloadHash}, "\n")
	scope := strings.Join([]string{dateStamp, region, s3ServiceName, "aws4_request"}, "/")
	hashCR := hex.EncodeToString(SHA256Sum([]byte(canonicalRequest)))
	stringToSign := strings.Join([]string{"AWS4-HMAC-SHA256", amzDate, scope, hashCR}, "\n")
	kDate := cryptox.HMACSHA256([]byte("AWS4"+sk), []byte(dateStamp))
	kRegion := cryptox.HMACSHA256(kDate, []byte(region))
	kService := cryptox.HMACSHA256(kRegion, []byte(s3ServiceName))
	kSigning := cryptox.HMACSHA256(kService, []byte("aws4_request"))
	expect := hex.EncodeToString(cryptox.HMACSHA256(kSigning, []byte(stringToSign)))
	if subtle.ConstantTimeCompare([]byte(expect), []byte(signature)) != 1 {
		return "", fmt.Errorf("s3: 签名不匹配")
	}
	return ak, nil
}

func SHA256Sum(b []byte) []byte {
	h := sha256.Sum256(b)
	return h[:]
}

func sha256sumBody(b []byte, r *http.Request) []byte {
	if b == nil {
		// GET/DELETE 无 body：用声明的 x-amz-content-sha256（空哈希）。
		if h := r.Header.Get("x-amz-content-sha256"); h != "" {
			if dec, err := hex.DecodeString(h); err == nil && len(dec) == 32 {
				return dec
			}
		}
		h := sha256.Sum256(nil)
		return h[:]
	}
	h := sha256.Sum256(b)
	return h[:]
}

// s3Handler 处理 /s3/<key>。
func (s *Service) Handler(w http.ResponseWriter, r *http.Request) {
	key := strings.TrimPrefix(r.URL.Path, "/s3/")
	// S3 多桶语义（roadmap P2 残余）：key 首段 = 已装配卷名时视为 bucket，
	// 映射该卷 user 桶（rclone/aws bucket 名 = 卷名，多卷共存）；否则普通 key（默认卷）。
	// bucket 卷名经 ctx 注入（不动 URL/query → 不影响 SigV4 验签 canonicalRequest）。
	key, r = s.s3ResolveBucket(r, key)
	// DeleteObjects（`POST /s3/<bucket>?delete`）：aws-cli `s3 rm --recursive` / `rclone purge`
	// 的批量删除入口——缺失时它们不是慢一点，而是整条命令失败。
	if r.Method == http.MethodPost && r.URL.Query().Has("delete") {
		s.s3DeleteObjects(w, r)
		return
	}
	// S3 分块上传（init/part/complete/abort）与 ListObjectsV2 前置分发。
	if s.s3DispatchMultipart(w, r, key) {
		return
	}
	if key == "" || key == "/" {
		// 空 key：HEAD = 桶存在性（200）；GET = ListBuckets；其余 400。
		s.s3HandleEmptyKey(w, r)
		return
	}
	s.s3ServeObject(w, r, key)
}

// s3ResolveBucket 把 key 首段解析为 bucket 卷名（相等卷已装配时映射该卷 relativ 路径并注入 ctx）。
func (s *Service) s3ResolveBucket(r *http.Request, key string) (string, *http.Request) {
	if s.d.Volumes == nil {
		return key, r
	}
	// 两种形态都识别命名桶（2026-12-04 审计）：
	//   ① `/s3/<vol>/<key>`  → 桶 = vol，对象 key = rest；
	//   ② `/s3/<vol>`（单段）→ **桶级请求**（HEAD/GET/PUT/DELETE bucket）。
	// 此前只识别 ①，于是 `HEAD /s3/<已装配卷名>` 落到对象路径 ⇒ 404「文件不存在」，
	// 客户端据此认为桶不存在；`GET /s3/<vol>` 也拿不到对象列表。
	vol, rest, ok := splitS3Bucket(key)
	if !ok {
		vol, rest = strings.TrimSuffix(strings.TrimPrefix(key, "/"), "/"), ""
	}
	if vol == "" {
		return key, r
	}
	if !volume.VolumeNameExists(s.d.Volumes.All(), vol) {
		return key, r
	}
	return rest, r.WithContext(s.d.WithAuditVolume(WithBucket(r.Context(), vol), vol))
}

// s3DispatchMultipart 分发 S3 分块上传的四个阶段（init/part/complete/abort）与
// ListObjectsV2（GET ?list-type=2）。命中且已处理返回 true。
func (s *Service) s3DispatchMultipart(w http.ResponseWriter, r *http.Request, key string) bool {
	// S3 分块上传（roadmap P2 S3 服务端扩展）：POST ?uploads（init）/
	// PUT ?partNumber&uploadId（upload part）/ POST ?uploadId（complete）/
	// DELETE ?uploadId（abort）。
	// ListMultipartUploads（GET ?uploads）与 ListParts（GET ?uploadId=）：断点续传/清理残留
	// 会话的唯一入口——缺失时客户端只能整文件重传。
	if r.Method == http.MethodGet && r.URL.Query().Has("uploads") {
		s.s3ListMultipartUploads(w, r)
		return true
	}
	if r.Method == http.MethodGet && r.URL.Query().Get("uploadId") != "" {
		s.s3ListParts(w, r, key)
		return true
	}
	if r.Method == http.MethodPost && r.URL.Query().Has("uploads") {
		s.s3InitiateMultipart(w, r, key)
		return true
	}
	if r.Method == http.MethodPut && r.URL.Query().Get("partNumber") != "" {
		s.s3UploadPart(w, r, key)
		return true
	}
	if r.Method == http.MethodPost && r.URL.Query().Get("uploadId") != "" {
		s.s3CompleteMultipart(w, r, key)
		return true
	}
	if r.Method == http.MethodDelete && r.URL.Query().Get("uploadId") != "" {
		s.s3AbortMultipart(w, r, key)
		return true
	}
	// ListObjectsV2（GET /s3/?list-type=2）：空 key + list-type=2 → 列对象。
	if r.Method == http.MethodGet && r.URL.Query().Get("list-type") == "2" {
		s.s3ListObjectsV2(w, r)
		return true
	}
	return false
}

// s3HandleEmptyKey 处理空 key 的桶级操作：HEAD = 桶存在性（200），GET = ListBuckets。
func (s *Service) s3HandleEmptyKey(w http.ResponseWriter, r *http.Request) {
	// 走到这里 key 必为空 ⇒ 只有两种可能：`/s3/`（默认桶）或 `/s3/<已装配卷名>`（命名桶，
	// `s3ResolveBucket` 已把桶名注入 ctx 并把 key 清空）。因此**不需要**再判存在性——
	// 不存在的桶名不会被解析成桶（它会作为默认桶里的对象键继续走对象路径，得到 404）。
	//
	// 语义按方法定（2026-12-04 审计）：此前 HEAD 恒 200、GET 恒 ListBuckets、其余 400
	// 「key 不能为空」——Create/Delete Bucket 回 400 会让工具把「不支持」误读成「参数错误」。
	bucket := bucketSegmentOf(r)
	// 命名桶的桶级 HEAD/PUT/DELETE 必须先鉴权 + ACL：否则未认证客户端可用
	// 「已知卷名 HEAD 200 / 未知卷名 401」枚举已装配卷名（含他人私有用户卷）。
	if bucket != "" && r.Method != http.MethodGet {
		owner := s.s3AuthOwner(w, r, nil)
		if owner == "" {
			return
		}
		if s.TenantFor(owner, r) == nil {
			http.Error(w, "s3: 桶不存在或无权访问", http.StatusNotFound)
			return
		}
	}
	switch r.Method {
	case http.MethodHead:
		w.WriteHeader(http.StatusOK)
	case http.MethodGet:
		if bucket == "" {
			s.s3ListBuckets(w, r) // `GET /s3/`：ListBuckets（卷即桶）
			return
		}
		// `GET /s3/<bucket>`（无 list-type=2，即 ListObjects v1）：复用 v2 实现——两者的
		// `<Contents>/<IsTruncated>` 同名，v1 客户端可解析（多出的 KeyCount 被忽略）。
		s.s3ListObjectsV2(w, r)
	case http.MethodPut, http.MethodDelete:
		// CreateBucket / DeleteBucket：**显式 501**（不是 400 参数错误）。桶 = 已装配卷，
		// 生命周期由卷管理负责（配置文件 / `sclient volume`），S3 面不提供。
		http.Error(w, msgS3BucketLifecycleUnsupported, http.StatusNotImplemented)
	default:
		http.Error(w, "s3: 方法不支持", http.StatusMethodNotAllowed)
	}
}

// bucketSegmentOf 返回请求路径的桶段（`/s3/<bucket>/...` 的首段；空 = 默认桶）。
func bucketSegmentOf(r *http.Request) string {
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/s3/"), "/")
	if rest == "" {
		return ""
	}
	if before, _, ok := strings.Cut(rest, "/"); ok {
		return before
	}
	return rest
}

// s3ServeObject 校验 SproxySig 后按方法分发对象级操作（HEAD/GET/PUT/DELETE）。
func (s *Service) s3ServeObject(w http.ResponseWriter, r *http.Request, key string) {
	// 前置：验签 → 卷解析 → 路径校验 → Head 短路；分发在 s3DispatchObject（降复杂度）。
	tnt, rel, owner, body, ok := s.s3ServeObjectPrepare(w, r, key)
	if !ok {
		return
	}
	if r.Method == http.MethodHead {
		s.s3HeadObject(w, r, tnt.Root(), rel)
		return
	}
	s.s3DispatchObject(w, r, tnt, tnt.Root(), rel, owner, body)
}

// s3ServeObjectPrepare 验签/卷/路径 解析（失败已回包）。
func (s *Service) s3ServeObjectPrepare(w http.ResponseWriter, r *http.Request, key string) (*storage.Tenant, string, string, []byte, bool) {
	if !s3RequireAuthHeader(w, r) {
		return nil, "", "", nil, false
	}
	body, ok := s.s3ReadBody(w, r)
	if !ok {
		return nil, "", "", nil, false
	}
	ak, err := s.sigV4Verify(r, body)
	if err != nil {
		if r.Header.Get("Authorization") == "" {
			http.Error(w, msgS3Unauth, http.StatusUnauthorized)
		} else {
			http.Error(w, msgS3AuthFailed, http.StatusForbidden)
		}
		return nil, "", "", nil, false
	}
	owner := ak
	tnt := s.TenantFor(owner, r)
	if tnt == nil || tnt.Root() == nil {
		http.Error(w, msgS3VolumeUnavailable, http.StatusBadRequest)
		return nil, "", "", nil, false
	}
	rel, ok := tnt.UserRel(key)
	if !ok {
		http.Error(w, "s3: 路径非法", http.StatusBadRequest)
		return nil, "", "", nil, false
	}
	return tnt, rel, owner, body, true
}

// s3DispatchObject 按方法分发 GET/PUT/DELETE（统一写/读/删内核）。
func (s *Service) s3DispatchObject(w http.ResponseWriter, r *http.Request, tnt *storage.Tenant, root *storage.Root, rel string, owner string, body []byte) {
	switch r.Method {
	case http.MethodGet:
		if s.s3GetIfMatchRejected(w, r, root, rel) {
			return
		}
		if r.URL.Query().Has("attributes") {
			s.s3GetObjectAttributes(w, r, root, rel)
			return
		}
		s.s3GetObject(w, r, root, rel)
	case http.MethodPut:
		// CopyObject：`x-amz-copy-source` 存在即服务端复制（不再读 body 落盘）。
		if r.Header.Get("x-amz-copy-source") != "" {
			s.s3CopyObject(w, r, tnt, rel, owner)
			return
		}
		s.s3PutWithQuota(w, r, owner, tnt, root, rel, body)
	case http.MethodDelete:
		s.s3DeleteObject(w, r, tnt, root, rel, owner)
	default:
		http.Error(w, "s3: 方法不支持", http.StatusMethodNotAllowed)
	}
}

// s3DeleteObject 处理单对象 DELETE（幂等 204；目录前缀无对象 ⇒ 204 不删目录）。
func (s *Service) s3DeleteObject(w http.ResponseWriter, r *http.Request, tnt *storage.Tenant, root *storage.Root, rel, owner string) {
	// **统一删内核**（DeleteFile）：锁 + rename-to-quarantine TOCTOU 加固 + sidecar/配额对称
	// 清理，全部内聚——不再手工 root.Remove + s3DeleteMetaAfter。显式卷 = bucket 卷名；
	// AllowMissing=true：S3 DeleteObject 幂等——对象不存在也返回 204（客户端重试/清理
	// 已删除键不失败）；条件删除仍先 checkIfMatch（缺失 + If-Match ⇒ 412）。
	// **SkipChecksumVerify**：S3 的 DeleteObject **没有 checksum 语义**（客户端不发
	// X-File-Checksum）——不显式跳过会让既有对象恒 400「缺少 X-File-Checksum 请求头」
	// （#765 归口时引入的回归）。安全由同 rel 文件锁 + 本地卷 quarantine 承担。
	// 条件删除：`If-Match` 不匹配 ⇒ 412（不得静默删掉别人刚写的新版本）。
	if cerr := s.checkIfMatch(r, tnt, rel); cerr != nil {
		writePutPreconditionFailed(w)
		return
	}
	// 目录前缀不是对象 ⇒ DeleteObject 幂等 204，且绝不删除目录（及其下对象）。
	if fi, serr := root.Stat(rel); serr == nil && fi != nil && fi.IsDir() {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	volName, _ := r.Context().Value(s3BucketCtxKey{}).(string)
	remotePath := strings.TrimPrefix(rel, tnt.UserRoot()+"/")
	_, derr := s.d.FileService().DeleteFile(r.Context(), files.DeleteFileInput{
		Owner: owner, RemotePath: remotePath, ExplicitVol: volName, AllowMissing: true,
		SkipChecksumVerify: true,
	})
	if derr != nil {
		if he, ok := derr.(*files.HTTPError); ok {
			http.Error(w, "s3: "+he.Message, he.Status)
			return
		}
		http.Error(w, "s3: 删除失败", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// s3ReadBody 读取并限长 PUT body（P2：未认证请求不得无界占内存）。
// 返回 ok=false 表示已写错误响应（超限）。
func (s *Service) s3ReadBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	limit := int64(64 << 20)
	if s.d.Cfg != nil {
		if cfg := s.d.Cfg.Load(); cfg != nil && cfg.MaxUploadBytes > 0 {
			limit = int64(cfg.MaxUploadBytes)
		}
	}
	// 无 body（DELETE/HEAD 直调 handler 的测试路径 r.Body 可为 nil；生产路径服务器恒填
	// http.NoBody，零回归）——直接跳过读（验签用空 body 哈希）。
	if r.Body == nil {
		return nil, true
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			http.Error(w, "s3: 对象超过单请求上限", http.StatusRequestEntityTooLarge)
			return nil, false
		}
		// 读失败：直接 400，**不得**回落客户端声明的 x-amz-content-sha256 继续验签——
		// 声明值可能与空 body 哈希一致，导致 PUT 以空 body 通过并落 0 字节对象（静默数据损坏）。
		http.Error(w, "s3: 读取请求体失败", http.StatusBadRequest)
		return nil, false
	}
	return body, true
}

// s3PutWithQuota 处理 S3 单对象 PUT：**统一写内核**（WriteTarget，显式卷 = bucket 卷名、
// Verify=false 无客户端校验和；锁 + 双账本 + 原子写 + sidecar 内置 + 台账全部内聚）。
// 此前的手工样板（s3PutReserve/s3PutReservation/s3PutObject/s3WriteMetaAfter）删除——
// 语义对齐 files 域上传（409/507/400 文案、失败保留旧文件、meta 恒生成）。
func (s *Service) s3PutWithQuota(w http.ResponseWriter, r *http.Request, owner string, tnt *storage.Tenant, root *storage.Root, rel string, body []byte) {
	if rejectBadContentMD5(w, r, body) {
		return
	}
	// 目标 rel（user/<key>）→ WriteTarget 的 RemotePath（去 user/ 前缀的桶内路径）由
	// `writeObjectWithMeta` 统一计算（显式卷 = bucket 卷名，s3ResolveBucket 已注入）。
	// **ETag 落进 sidecar**：单 PUT 的 ETag（= 内容 md5）在 HEAD 时不可能再廉价重算
	// （读全对象），且派生值会与 multipart 的复合 ETag（`<md5>-<n>`）矛盾 ⇒ 写时落盘、
	// 读时取用，HEAD/GET 与 PUT 响应**恒一致**。
	etagSingle := `"` + md5Hex(body) + `"`
	// **条件写**（乐观并发，2026-12-04）：`If-Match` / `If-None-Match` 是 S3 上唯一的原子
	// 并发保护。缺了它，两个客户端同时写同一键时后写者静默覆盖前写者、双方都收到 200。
	createOnly, cerr := s.checkIfNoneMatch(r, tnt, rel)
	if cerr != nil {
		writePutPreconditionFailed(w)
		return
	}
	if cerr := s.checkIfMatch(r, tnt, rel); cerr != nil {
		writePutPreconditionFailed(w)
		return
	}
	if werr := s.writeObjectWithMeta(r, owner, tnt, rel, body, etagSingle, createOnly); werr != nil {
		if createOnly && isConflictError(werr) {
			// O_EXCL 命中「已存在」⇒ 前置条件不满足（不是 409 冲突语义）。
			writePutPreconditionFailed(w)
			return
		}
		s.s3WriteError(w, werr, "s3: 写入失败")
		return
	}
	// **ETag = 内容 md5**（AWS 单对象 PUT 语义）：此前 PUT 完全不设 ETag ⇒ S3 客户端做
	// 完整性/条件请求时拿不到校验器（空对象尤其明显：`d41d8cd9…` 是唯一可验证的产物）。
	// multipart 完成的对象走各自的 `"<md5>-<n>"` 形态（见 complete 路径），这里只覆盖单 PUT。
	w.Header().Set("ETag", etagSingle)
	w.WriteHeader(http.StatusCreated)
}

// s3WriteError 把统一写内核的错误映射为 S3 响应：*files.HTTPError 的 Status/Message 直接采用
// （对齐上传文案）；未知错误回落 500。
func (s *Service) s3WriteError(w http.ResponseWriter, err error, fallback string) {
	if he, ok := err.(*files.HTTPError); ok {
		http.Error(w, he.Message, he.Status)
		return
	}
	http.Error(w, fallback, http.StatusInternalServerError)
}

func (s *Service) s3HeadObject(w http.ResponseWriter, r *http.Request, root *storage.Root, rel string) {
	// 目录前缀不是对象（键空间扁平）⇒ 404（此前按目录项大小回 200，HEAD/GET 语义矛盾）。
	fi, objOK := s3ObjectStat(root, rel)
	if !objOK {
		http.Error(w, "s3: 文件不存在", http.StatusNotFound)
		return
	}
	size, serr := rootfs.UserVisibleSize(root, rel)
	if serr != nil {
		http.Error(w, "s3: 文件不存在", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Accept-Ranges", "bytes")
	// **Last-Modified 必须给**（2026-12-04 审计）：此前 HEAD 只有 Content-Length ⇒
	// `rclone`/`aws s3 sync` 这类「按 size+modtime 判断是否需要复制」的工具拿不到时间，
	// 表现为「每次都重传/每次都警告 no modtime」。S3 的 HEAD 是**同步判定的唯一来源**。
	modtime := fi.ModTime()
	w.Header().Set("Last-Modified", modtime.UTC().Format(http.TimeFormat))
	// ETag 只在**我们确实存过**的时候给（PUT/complete 写进 sidecar 的 `s3_etag`）：
	// 再算一次 md5 要读全对象，而派生值可能与当初返回的复合 ETag（`<md5>-<n>`）不一致 ⇒
	// 「不知道就不说」，而不是给一个和 PUT 响应矛盾的校验器。
	etag := s.s3ObjectETag(r.Context(), root, rel)
	if etag != "" {
		w.Header().Set("ETag", etag)
	}
	// 条件请求：If-Match 不匹配 ⇒ 412；If-Unmodified-Since 已修改 ⇒ 412（If-Match 优先）；
	// If-None-Match 命中 / If-Modified-Since 未变 ⇒ 304。
	if ifMatchNotSatisfied(r.Header.Get("If-Match"), etag) {
		writePutPreconditionFailed(w)
		return
	}
	if ifUnmodifiedSinceFailed(r, modtime) {
		writePutPreconditionFailed(w)
		return
	}
	if notModified(r, etag, modtime) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.WriteHeader(http.StatusOK)
}

// s3ObjectETag 读取 PUT/complete 落进 sidecar 的 `s3_etag`（未装配/未写入 ⇒ 空）。
func (s *Service) s3ObjectETag(ctx context.Context, root *storage.Root, rel string) string {
	if s.d.MetaETag == nil {
		return ""
	}
	v, err := s.d.MetaETag(ctx, root, rel)
	if err != nil {
		return ""
	}
	return v
}

// ifUnmodifiedSinceFailed 判断 If-Unmodified-Since 是否失败（对象在给定时间之后修改过）。
// RFC 7232：`If-Match` 存在时忽略 If-Unmodified-Since；非法日期头忽略（宽松处理）。
func ifUnmodifiedSinceFailed(r *http.Request, modtime time.Time) bool {
	if modtime.IsZero() || strings.TrimSpace(r.Header.Get("If-Match")) != "" {
		return false
	}
	raw := strings.TrimSpace(r.Header.Get("If-Unmodified-Since"))
	if raw == "" {
		return false
	}
	t, err := http.ParseTime(raw)
	if err != nil {
		return false
	}
	return modtime.Truncate(time.Second).After(t)
}

// notModified 判断条件请求是否应回 304（`If-None-Match` 优先于 `If-Modified-Since`，同 RFC 7232）。
func notModified(r *http.Request, etag string, modtime time.Time) bool {
	if inm := r.Header.Get("If-None-Match"); inm != "" {
		for cand := range strings.SplitSeq(inm, ",") {
			tok := strings.TrimSpace(cand)
			if tok == "*" {
				return true // 通配符匹配任意存在的表示（不依赖 ETag 已知，与 ServeContent 的 GET 一致）
			}
			if etag != "" && normalizeETagWeak(tok) == normalizeETagWeak(etag) {
				return true
			}
		}
		return false
	}
	ims := r.Header.Get("If-Modified-Since")
	if ims == "" || modtime.IsZero() {
		return false
	}
	t, perr := http.ParseTime(ims)
	if perr != nil {
		return false
	}
	return !modtime.Truncate(time.Second).After(t)
}

// s3GetObject 返回对象内容（application/octet-stream；不存在 404）。
// P2 对抗评审：S3 网关 GET 与 /download 同口径接本地卷读校验（meta.VerifyReadSeeker
// 逐分块比对，损坏 fail-closed）——此前直读 storage.Root 绕过校验。
// s3ObjectStat 返回对象的文件信息（非目录）；不存在或路径是目录（S3 键空间扁平：目录前缀
// 不是对象，只是其它对象键的公共前缀）返回 ok=false。
func s3ObjectStat(root *storage.Root, rel string) (os.FileInfo, bool) {
	fi, err := root.Stat(rel)
	if err != nil || fi == nil || fi.IsDir() {
		return nil, false
	}
	return fi, true
}

// s3GetIfMatchRejected 处理 GET 的 If-Match 条件；返回 true 表示已回包（404/412）。
// ServeContent 不处理 If-Match，故在打开/下发内容前显式 fail-closed 校验。
func (s *Service) s3GetIfMatchRejected(w http.ResponseWriter, r *http.Request, root *storage.Root, rel string) bool {
	im := strings.TrimSpace(r.Header.Get("If-Match"))
	if im == "" {
		return false
	}
	if _, objOK := s3ObjectStat(root, rel); !objOK {
		http.Error(w, "s3: 文件不存在", http.StatusNotFound)
		return true
	}
	if ifMatchNotSatisfied(im, s.s3ObjectETag(r.Context(), root, rel)) {
		writePutPreconditionFailed(w)
		return true
	}
	return false
}

func (s *Service) s3GetObject(w http.ResponseWriter, r *http.Request, root *storage.Root, rel string) {
	// 目录前缀不是对象（键空间扁平）：GET 目录键 ⇒ 404，不得打开目录后读失败中断连接。
	st, objOK := s3ObjectStat(root, rel)
	if !objOK {
		http.Error(w, "s3: 文件不存在", http.StatusNotFound)
		return
	}
	// 加密卷与明文卷统一走**用户可见**入口（加密卷透明解密；raw Open 会下发密文）。
	// 加密卷完整性由卷内 GCM 认证保证，sidecar 逐分块校验不适用（filesMetaPolicy 亦已跳过）；
	// 两条路径共用同一 ServeContent 出口，Range/Content-Length/ETag/条件请求保持一致。
	f, err := rootfs.OpenUserVisibleRead(root, rel)
	if err != nil {
		http.Error(w, "s3: 文件不存在", http.StatusNotFound)
		return
	}
	srf, ok := f.(files.SeekReadCloser)
	if !ok {
		_ = f.Close()
		http.Error(w, "s3: 流不支持 Range", http.StatusInternalServerError)
		return
	}
	rc, verr := s.verifyS3ObjectRead(root, rel, srf)
	if verr != nil {
		// 鉴柄已开但校验器装配失败（如畸形 sidecar）：不得下发半截内容。
		_ = f.Close()
		http.Error(w, "s3: 校验装配失败", http.StatusInternalServerError)
		return
	}
	defer rc.Close()
	w.Header().Set(headerContentType, "application/octet-stream")
	// **Range 必须真正生效**（2026-12-04 审计）：此前 GET 忽略 `Range` 头、一律整对象 200 ——
	// S3 客户端（SDK 分段下载 / `mc cat --range` / 断点续传）会拿到全量响应，甚至把整对象当作
	// 自己请求的区间。改由 `http.ServeContent` 按 RFC 7233 处理：无 Range ⇒ 200 全量、
	// 有 Range ⇒ 206 + `Content-Range`、不可满足 ⇒ 416、带 `If-Range` 且校验器不匹配 ⇒ 200。
	// 它还需要 `Content-Length`/`Accept-Ranges`/`Last-Modified`：由 ServeContent 依 name/modtime 填写。
	w.Header().Set("Accept-Ranges", "bytes")
	// ETag 与 HEAD 同源（sidecar 的 s3_etag）：ServeContent 据此处理 `If-None-Match` ⇒ 304。
	if etag := s.s3ObjectETag(r.Context(), root, rel); etag != "" {
		w.Header().Set("ETag", etag)
	}
	logicalSize, lerr := rootfs.UserVisibleSize(root, rel)
	if lerr != nil {
		// 逻辑长度读取失败不阻断内容下发（句柄已开）：退化为整对象流式（无 Range）。
		if _, cerr := io.Copy(w, rc); cerr != nil {
			panic(http.ErrAbortHandler)
		}
		return
	}
	// If-Unmodified-Since：在 Range/ServeContent 之前校验（已修改 ⇒ 412，不得下发 200/206）。
	if ifUnmodifiedSinceFailed(r, st.ModTime()) {
		writePutPreconditionFailed(w)
		return
	}
	// 空对象 + 任何 Range ⇒ 416（`bytes */0`）：ServeContent 对 size=0 会直接 200 全量，
	// 而 RFC 7233 要求「不可满足」返回 416 —— 小对象/SDK 探针依赖该结论。
	if logicalSize == 0 && r.Header.Get("Range") != "" {
		w.Header().Set("Content-Range", "bytes */0")
		http.Error(w, "s3: 请求区间不可满足", http.StatusRequestedRangeNotSatisfiable)
		return
	}
	// 校验流的 Range 端点提示（与 /download 同一实现）：块边界对齐的单区间请求在 Close 收尾
	// 补验尾部半块；多区间/非法 Range 不设提示（避免误报）。
	normalizeS3RangeHeader(r, logicalSize)
	_ = httpx.ArmExpectedEnd(rc, r.Header.Get("Range"), logicalSize)
	// **读取错误必须中断连接**：`http.ServeContent` 会**吞掉** io.Copy 错误且响应头已发出
	// ⇒ 客户端只收到短包（200 + 静默截断对象）。包一层「非 EOF 即 panic(ErrAbortHandler)」，
	// 与 /download 的 firstErrReadSeeker 同语义（测试 TestGetObject_VerifyFailureAbortsConnection）。
	http.ServeContent(w, r, st.Name(), st.ModTime(), abortOnReadError{inner: rc, size: logicalSize})
}

// verifyS3ObjectRead 给明文卷读流套逐分块校验包装（加密卷由卷内 GCM 认证；Meta 未装配时
// 按 Deps.Meta 文档契约「nil = 不校验零回归」直通）。
func (s *Service) verifyS3ObjectRead(root *storage.Root, rel string, srf files.SeekReadCloser) (files.SeekReadCloser, error) {
	if root.IsEncrypted() || s.d.Meta == nil {
		return srf, nil
	}
	vf, verr := s.d.Meta.VerifyDownload(context.Background(), root, rel, srf)
	if verr != nil {
		return nil, verr
	}
	if vf != nil {
		return vf, nil // 逐分块校验包装（Close 透传底层）
	}
	return srf, nil
}

// normalizeS3RangeHeader 将零长度后缀 Range 归一化为不可满足区间（ServeContent → 416）。
func normalizeS3RangeHeader(r *http.Request, size int64) {
	if norm := httpx.NormalizeRangeHeaderForSize(r.Header.Get("Range"), size); norm != r.Header.Get("Range") {
		r.Header.Set("Range", norm)
	}
}

// abortOnReadError 是 `http.ServeContent` 的输入包装，解决两件事：
//
//  1. **读取错误必须中断连接**：ServeContent 会**吞掉** io.Copy 的错误且响应头已发出 ⇒
//     客户端只收到短包（200 + 静默截断对象）。非 EOF 错误 ⇒ panic(ErrAbortHandler)
//     （与 `/download` 的 firstErrReadSeeker 同语义）。
//  2. **尺寸由已知 stat 提供**：ServeContent 用 `Seek(0, io.SeekEnd)` 探测长度；校验流的
//     Seek 可能是桩实现（返回 0）⇒ 它会把对象当 0 字节、直接 200 空体。这里拦下该探测，
//     返回**真实 size**（`root.Stat` 已给出），其余 Seek 透传。
type abortOnReadError struct {
	inner io.ReadSeeker
	size  int64
}

func (a abortOnReadError) Read(p []byte) (int, error) {
	n, err := a.inner.Read(p)
	if err != nil && err != io.EOF {
		panic(http.ErrAbortHandler)
	}
	return n, err
}

func (a abortOnReadError) Seek(offset int64, whence int) (int64, error) {
	if whence == io.SeekEnd && offset == 0 {
		return a.size, nil // ServeContent 的尺寸探测：用 stat 的真值，别信流的 Seek 桩
	}
	return a.inner.Seek(offset, whence)
}

// splitS3Bucket 解析 key 首段：'vol/rest' → (vol, rest, true)；单段 → (_, key, false)。
func splitS3Bucket(key string) (string, string, bool) {
	trimmed := strings.TrimPrefix(key, "/")
	i := strings.IndexByte(trimmed, '/')
	if i <= 0 {
		return "", key, false
	}
	return trimmed[:i], trimmed[i+1:], true
}

// WithBucket 把命名桶（卷名）绑定进请求 ctx（装配层与测试构造用；空名不写）。
func WithBucket(ctx context.Context, name string) context.Context {
	if name == "" {
		return ctx
	}
	return context.WithValue(ctx, s3BucketCtxKey{}, name)
}

// s3BucketCtxKey 是请求 ctx 中 S3 bucket 卷名的私有 key 类型。
type s3BucketCtxKey struct{}

// s3TenantFor 按 ctx 中 bucket 卷名解析租户；无 bucket → 默认卷。
func (s *Service) TenantFor(owner string, r *http.Request) *storage.Tenant {
	if vol, _ := r.Context().Value(s3BucketCtxKey{}).(string); vol != "" && s.d.Volumes != nil {
		v, ok := s.d.Volumes.ByNameFor(owner, vol)
		if !ok || !v.Authorize(owner) {
			// 命名桶不可见/ACL 拒绝：**不得回落到默认卷**（否则同一请求会以默认卷语义继续
			// 读写，语义漂移且仍是越权面）——返回 nil 由调用方按「卷不可用」fail-closed。
			return nil
		}
		return s.d.Volumes.Tenant(vol, owner, s.d.Logger)
	}
	return s.d.TenantFor(owner)
}

// s3DispatchObject 按方法分发 GET/PUT/DELETE（统一写/读/删内核）。

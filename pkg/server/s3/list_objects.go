// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// list_objects.go 实现 **完整的 ListObjectsV2**（`GET /s3/<bucket>?list-type=2`）。
//
// 为什么重写：此前实现只 `ReadDir("user")` 顶层 + `IsTruncated` 恒 false + 忽略
// `delimiter`/`max-keys`/`continuation-token` ⇒ **子目录里的对象完全不可见**。这让
// `rclone lsf`/`aws s3 ls`/`mc ls` 看到「桶几乎是空的」，`rclone sync` 据此做出错误决策
// ——读面撒谎，比报错危险。
//
// 实现要点（对齐 S3 语义）：
//   - 键空间 = 用户桶内相对路径（`user/` 前缀之后），**递归**枚举；
//   - `prefix` 过滤；`delimiter`（通常 `/`）把「prefix 之后第一个 delimiter」之前的部分
//     聚成 `<CommonPrefixes>`，其余进 `<Contents>`；
//   - 结果按键字典序排序，`max-keys` 默认/上限 1000，`continuation-token` 为**上一页最后
//     一个键**（客户端原样回传即下一页）；有更多结果时 `IsTruncated=true` + `NextContinuationToken`；
//   - `KeyCount` = Contents + CommonPrefixes 条目数；
//   - `start-after` 支持（与 continuation-token 互斥，AWS 亦如此）。
package s3

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cocomhub/sproxy/pkg/rootfs"
	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

const (
	// s3ListDefaultMaxKeys 是 ListObjectsV2 的默认/最大页大小（AWS 上限 1000）。
	s3ListDefaultMaxKeys = 1000
	// s3ListMaxScan 是单次请求的**扫描上限**（防御性：桶内对象极多时不做无界内存累积）。
	// 超过即按「已完成扫描的部分」返回并置 `IsTruncated=true`（**不**悄悄少给）。
	s3ListMaxScan = 200_000
)

// listObjectsQuery 是一次 ListObjectsV2 的规范化参数。
type listObjectsQuery struct {
	Prefix     string
	Delimiter  string
	MaxKeys    int
	Token      string // continuation-token（上一页最后一个键）
	StartAfter string
	BucketName string
	// EncodingType = "url" 时，响应里的键/前缀必须 URL 编码（否则客户端二次解码会破坏含
	// `%`/特殊字符的键：我们返回原始 `%20`，客户端解码成空格 ⇒ 键被篡改）。
	EncodingType string
	// V1 表示 ListObjects v1（无 list-type=2）：分页用 marker/NextMarker 而非
	// continuation-token/NextContinuationToken（两者复用同一分页核心）。
	V1     bool
	Marker string
	// MaxScan 是本次扫描条目上限（默认 s3ListMaxScan；单测可注入小值验证游标推进）。
	MaxScan int
}

// parseListObjectsQuery 解析并归一 query 参数：显式非法 max-keys（非整数/负数）返回错误
// （AWS 返回 400 InvalidArgument；不得静默回落默认 1000 造成假分页）。
func parseListObjectsQuery(r *http.Request, bucketName string) (listObjectsQuery, error) {
	q := listObjectsQuery{
		Prefix:       r.URL.Query().Get("prefix"),
		Delimiter:    r.URL.Query().Get("delimiter"),
		Token:        r.URL.Query().Get("continuation-token"),
		StartAfter:   r.URL.Query().Get("start-after"),
		BucketName:   bucketName,
		EncodingType: r.URL.Query().Get("encoding-type"),
		V1:           r.URL.Query().Get("list-type") != "2",
	}
	if q.EncodingType != "" && q.EncodingType != "url" {
		return listObjectsQuery{}, fmt.Errorf("s3: 不支持的 encoding-type: %q", q.EncodingType)
	}
	if q.V1 {
		q.Marker = r.URL.Query().Get("marker")
		if q.Token == "" {
			q.Token = q.Marker
		}
	}
	q.MaxKeys = s3ListDefaultMaxKeys
	if raw := r.URL.Query().Get("max-keys"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			return listObjectsQuery{}, fmt.Errorf("s3: 非法 max-keys: %q", raw)
		}
		q.MaxKeys = n
	}
	if q.MaxKeys > s3ListDefaultMaxKeys {
		q.MaxKeys = s3ListDefaultMaxKeys
	}
	if q.MaxScan <= 0 {
		q.MaxScan = s3ListMaxScan
	}
	return q, nil
}

// listEntry 是一个候选对象（键 + 展示用元信息）。
type listEntry struct {
	Key      string
	Size     int64
	Modified time.Time
}

// listObjectsPage 是一页结果。
type listObjectsPage struct {
	Contents   []listEntry
	Prefixes   []string
	Truncated  bool
	NextToken  string
	ScanCapped bool // 扫描触达 s3ListMaxScan（结果可能不完整）
}

// gatherObjects 递归枚举用户桶内的对象（键 = 桶内相对路径）。
//
// 用 `syncpkg.WalkEntries`（能力包唯一实现）而不是手写 walk：内部目录（`.__*`）跳过、
// 符号链接不跟随等语义都由它统一处理。
func (s *Service) gatherObjects(ctx context.Context, root *storage.Root, tnt *storage.Tenant, q listObjectsQuery) ([]listEntry, bool, error) {
	fs := syncpkg.NewPrefixFS(rootfs.New(root), tnt.UserRoot()+"/")
	// 桶根必须是目录：`user` 位置被普通文件占据时 `WalkEntries` 会把它当**单个文件**返回
	// （不报错），结果是「列表返回一个假键」。这里显式判目录，保持 500 列目录失败语义。
	st, serr := fs.Stat(ctx, "")
	if serr != nil {
		return nil, false, serr
	}
	if st == nil || !st.IsDir {
		return nil, false, fmt.Errorf("s3: 桶根不是目录")
	}
	entries, err := syncpkg.WalkEntries(ctx, fs, "", true, false, nil)
	if err != nil {
		return nil, false, err
	}
	// 先按键排序，保证「扫描上限 + 游标」截断按字典序推进（否则 Walk 顺序不确定
	// 会让续页漏/重键）。游标之前的键在截断计数前跳过，使大桶能跨 200k 继续往后翻。
	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
	limit := q.MaxScan
	if limit <= 0 {
		limit = s3ListMaxScan
	}
	out := make([]listEntry, 0, min(len(entries), limit))
	for _, e := range entries {
		if e.IsDir || e.IsSymlink || e.Path == "" {
			continue
		}
		if !listKeyPassesCursor(e.Path, q) {
			continue
		}
		if len(out) >= limit {
			return out, true, nil
		}
		out = append(out, listEntry{
			Key:      e.Path,
			Size:     e.Size,
			Modified: time.Unix(0, e.MTime),
		})
	}
	return out, false, nil
}

// listKeyPassesCursor 判断原始键在本次列举游标之后（prefix/start-after/continuation-token
// 或 v1 marker）。delimiter 启用时游标比较的是「聚合后的项键」（公共前缀或原键），
// 与 buildListPage 的项排序同一口径，避免把公共前缀下的后续原始键误判为已跳过。
func listKeyPassesCursor(key string, q listObjectsQuery) bool {
	if q.Prefix != "" && !strings.HasPrefix(key, q.Prefix) {
		return false
	}
	itemKey := key
	if cp, ok := commonPrefixOf(key, q.Prefix, q.Delimiter); ok {
		itemKey = cp
	}
	// start-after 与 continuation-token/v1 marker 同口径：都按聚合后的项键比较，
	// 否则 start-after=dir/ 时 dir/ 下的原始键仍通过过滤、CommonPrefix dir/ 被重复返回。
	if q.StartAfter != "" && itemKey <= q.StartAfter {
		return false
	}
	if q.Token == "" {
		return true
	}
	return itemKey > q.Token
}

// listItem 是「键」或「公共前缀」二选一的展示单元。
type listItem struct {
	key      string
	entry    *listEntry
	isPrefix bool
}

// buildListPage 把候选键按 prefix/delimiter/分页规则切成**一页**结果（纯函数，无 I/O）。
// scanCapped 表示底层扫描在达到上限时还有更多候选（本页返回完后仍须 IsTruncated=true +
// NextToken，否则超过扫描上限的对象会被静默漏掉）。
func buildListPage(keys []listEntry, q listObjectsQuery, scanCapped bool) listObjectsPage {
	if q.MaxKeys == 0 { // max-keys=0 是显式“空页”，不得回落默认/报截断
		return listObjectsPage{}
	}
	items := collapseDelimiter(sortAndFilter(keys, q), q)
	start, end := paginateWindow(items, q)
	page := listObjectsPage{Truncated: end < len(items) || scanCapped}
	for _, it := range items[start:end] {
		if it.isPrefix {
			page.Prefixes = append(page.Prefixes, it.key)
			continue
		}
		page.Contents = append(page.Contents, *it.entry)
	}
	if page.Truncated && end > start {
		page.NextToken = items[end-1].key
	}
	return page
}

// sortAndFilter 应用 prefix / start-after 过滤并按键字典序排序（S3 保证按键序返回）。
func sortAndFilter(keys []listEntry, q listObjectsQuery) []listEntry {
	out := make([]listEntry, 0, len(keys))
	for _, k := range keys {
		if q.Prefix != "" && !strings.HasPrefix(k.Key, q.Prefix) {
			continue
		}
		if k.Key <= q.StartAfter {
			continue
		}
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

// collapseDelimiter 把「prefix 之后第一个 delimiter」之前的部分聚成公共前缀。
func collapseDelimiter(sorted []listEntry, q listObjectsQuery) []listItem {
	items := make([]listItem, 0, len(sorted))
	seen := map[string]bool{}
	for i := range sorted {
		key := sorted[i].Key
		if cp, ok := commonPrefixOf(key, q.Prefix, q.Delimiter); ok {
			if !seen[cp] {
				seen[cp] = true
				items = append(items, listItem{key: cp, isPrefix: true})
			}
			continue
		}
		items = append(items, listItem{key: key, entry: &sorted[i]})
	}
	return items
}

// commonPrefixOf 判断 key 是否应被聚合：返回 (公共前缀, true)。
func commonPrefixOf(key, prefix, delimiter string) (string, bool) {
	if delimiter == "" {
		return "", false
	}
	rest := strings.TrimPrefix(key, prefix)
	idx := strings.Index(rest, delimiter)
	if idx < 0 {
		return "", false
	}
	return prefix + rest[:idx+len(delimiter)], true
}

// paginateWindow 按 continuation-token（= 上一页最后一个键）+ max-keys 计算本页窗口。
func paginateWindow(items []listItem, q listObjectsQuery) (start, end int) {
	if q.Token != "" {
		start = sort.Search(len(items), func(i int) bool { return items[i].key > q.Token })
	}
	end = min(start+q.MaxKeys, len(items))
	return start, end
}

// s3ListObjectsV2 处理 `GET /s3/<bucket>?list-type=2`。
func (s *Service) s3ListObjectsV2(w http.ResponseWriter, r *http.Request) {
	ak, r, ok := s.s3ListAuth(w, r)
	if !ok {
		return
	}
	tnt := s.TenantFor(ak, r)
	if tnt == nil || tnt.Root() == nil {
		http.Error(w, msgS3VolumeUnavailable, http.StatusBadRequest)
		return
	}
	q, qerr := parseListObjectsQuery(r, bucketNameOf(r))
	if qerr != nil {
		http.Error(w, qerr.Error(), http.StatusBadRequest)
		return
	}
	page, err := s.listObjectsPage(r.Context(), tnt, q)
	if err != nil {
		http.Error(w, "s3: 列目录失败", http.StatusInternalServerError)
		return
	}
	s.writeListObjectsResult(w, q, page)
}

// listObjectsPage 执行一次 ListObjects 的扫描 + 分页（抽离便于单测扫描上限/游标推进）。
func (s *Service) listObjectsPage(ctx context.Context, tnt *storage.Tenant, q listObjectsQuery) (listObjectsPage, error) {
	if q.MaxKeys == 0 {
		return listObjectsPage{}, nil
	}
	objects, capped, err := s.gatherObjects(ctx, tnt.Root(), tnt, q)
	if err != nil {
		return listObjectsPage{}, err
	}
	page := buildListPage(objects, q, capped)
	page.ScanCapped = capped
	return page, nil
}

// keyEncoder 返回键渲染函数：`encoding-type=url` ⇒ S3 口径的 URL 编码（RFC 3986：保留
// 未保留字符 + `/`，空格编码为 `%20`），再 XML 转义；其它情况只做 XML 转义（原样）。
//
// 为什么不用 `url.QueryEscape`：它把空格编码成 `+`、把 `/` 编码成 `%2F`——与 S3 不一致
// （客户端按 S3 口径解码，`+` 会变成字面加号、`%2F` 变成斜杠但语义已漂移）。
func keyEncoder(encodingType string) func(string) string {
	if encodingType != "url" {
		return XMLEscapeText
	}
	return func(s string) string { return XMLEscapeText(s3URLEncodeKey(s)) }
}

// s3URLEncodeKey 按 S3 的 encoding-type=url 口径编码：未保留字符与 `/` 原样，其余百分号编码。
func s3URLEncodeKey(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if isUnreservedURLByte(c) || c == '/' {
			b.WriteByte(c)
			continue
		}
		const hexDigits = "0123456789ABCDEF"
		b.WriteByte('%')
		b.WriteByte(hexDigits[c>>4])
		b.WriteByte(hexDigits[c&0x0f])
	}
	return b.String()
}

// isUnreservedURLByte 判断 RFC 3986 的未保留字符（A-Z a-z 0-9 - . _ ~）。
func isUnreservedURLByte(c byte) bool {
	switch {
	case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9':
		return true
	case c == '-', c == '.', c == '_', c == '~':
		return true
	}
	return false
}

// bucketNameOf 返回请求的桶名（路径首段；空 = 默认桶）。
func bucketNameOf(r *http.Request) string {
	name := strings.Trim(strings.TrimPrefix(r.URL.Path, "/s3/"), "/")
	if name == "" {
		return "default"
	}
	if i := strings.IndexByte(name, '/'); i >= 0 {
		name = name[:i]
	}
	return name
}

// writeListObjectsResult 渲染 `<ListBucketResult>`（含 IsTruncated/NextContinuationToken/KeyCount）。
func (s *Service) writeListObjectsResult(w http.ResponseWriter, q listObjectsQuery, page listObjectsPage) {
	enc := keyEncoder(q.EncodingType)
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?><ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">`)
	fmt.Fprintf(&b, `<Name>%s</Name><Prefix>%s</Prefix><KeyCount>%d</KeyCount><MaxKeys>%d</MaxKeys>`,
		XMLEscapeText(q.BucketName), enc(q.Prefix), len(page.Contents)+len(page.Prefixes), q.MaxKeys)
	if q.EncodingType != "" {
		fmt.Fprintf(&b, `<EncodingType>%s</EncodingType>`, XMLEscapeText(q.EncodingType))
	}
	if q.Delimiter != "" {
		fmt.Fprintf(&b, `<Delimiter>%s</Delimiter>`, enc(q.Delimiter))
	}
	if q.V1 {
		// Marker/NextMarker 是「键值」：`encoding-type=url` 时与 Key/Prefix 同口径编码
		// （boto3/aws-cli v1 paginator 会 unquote NextMarker 再回传；原始键含 `%20` 会错位）。
		fmt.Fprintf(&b, `<Marker>%s</Marker>`, enc(q.Marker))
	} else if q.Token != "" {
		fmt.Fprintf(&b, `<ContinuationToken>%s</ContinuationToken>`, XMLEscapeText(q.Token))
	}
	b.WriteString(`<IsTruncated>`)
	b.WriteString(strconv.FormatBool(page.Truncated))
	b.WriteString(`</IsTruncated>`)
	if page.NextToken != "" {
		if q.V1 {
			fmt.Fprintf(&b, `<NextMarker>%s</NextMarker>`, enc(page.NextToken))
		} else {
			fmt.Fprintf(&b, `<NextContinuationToken>%s</NextContinuationToken>`, XMLEscapeText(page.NextToken))
		}
	}
	for _, e := range page.Contents {
		fmt.Fprintf(&b, `<Contents><Key>%s</Key><Size>%d</Size><LastModified>%s</LastModified></Contents>`,
			enc(e.Key), e.Size, e.Modified.UTC().Format("2006-01-02T15:04:05.000Z"))
	}
	for _, p := range page.Prefixes {
		fmt.Fprintf(&b, `<CommonPrefixes><Prefix>%s</Prefix></CommonPrefixes>`, enc(p))
	}
	b.WriteString(`</ListBucketResult>`)
	w.Header().Set(headerContentType, "application/xml")
	w.WriteHeader(http.StatusOK)
	if _, err := io.WriteString(w, b.String()); err != nil {
		s.d.Logger.Warn("s3: 列表响应写出失败", "error", err)
	}
}

// s3ListAuth 验签 + 命名桶 ctx 绑定，返回**可能已改写**的请求（桶 ctx 供 TenantFor 定卷）。
//
// 列表请求的桶名在路径首段（无对象 key）⇒ 不能用 s3ResolveBucket；这里按同一口径
// `ByName` + `Authorize` 绑定，未授权时**不绑定**（TenantFor 随后回落默认卷 ACL 判定）。
func (s *Service) s3ListAuth(w http.ResponseWriter, r *http.Request) (string, *http.Request, bool) {
	ak, err := s.sigV4Verify(r, nil)
	if err != nil {
		if r.Header.Get("Authorization") == "" {
			http.Error(w, msgS3Unauth, http.StatusUnauthorized)
		} else {
			http.Error(w, msgS3AuthFailed, http.StatusForbidden)
		}
		return "", r, false
	}
	// 桶 ctx 由 `s3ResolveBucket` 统一注入（同一实现，不再在此重复解析）。
	return ak, r, true
}

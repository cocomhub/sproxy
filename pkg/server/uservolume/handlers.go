// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package uservolume

// user_volume_api.go 实现用户自有卷管理 API（U3，用户确认）：
//   - POST   /api/volumes/user：创建用户卷（仅外部类型，type 已注册 backend + extra 合法）
//   - GET    /api/volumes/user：列出我的用户卷（owner 过滤）
//   - DELETE /api/volumes/user?name=<n>：删除（运行中引用 → 409；跨 owner → 404）
//
// 用户卷语义（用户 2026-09-17 定案）：
//   - 仅外部类型（baidupcs 等 backend 插件注册的）——本地卷归系统卷（config volumes[]）；
//   - 独立卷容量（Volume.Capacity，不计 owner 配额）；
//   - 运行中引用删除 → 409（syncmgr 活跃任务引用检查）；
//   - owner 校验：所有操作以请求主体（ownerFromRequest）为准，跨 owner 404 防枚举。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"

	"github.com/cocomhub/sproxy/internal/httpx"
	"github.com/cocomhub/sproxy/pkg/authn"

	serverenclosure "github.com/cocomhub/sproxy/pkg/server/enclosure"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/capacity"
	"github.com/cocomhub/sproxy/pkg/volume/enclosure"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
	"github.com/cocomhub/sproxy/pkg/volume/secrets"
)

// errVolumeCycle 是封装卷底层卷成环引用哨兵错误：建卷时沿 target 链向上遍历，若回落到
// 自身/已访问节点 → 400（fail-closed，不落盘）。环的成因是装配期/config 绕过本校验的历史
// 遗留（建卷校验保证 API 自建的链恒无环），本检测兜底拒绝把新卷链入已存在的环。
var errVolumeCycle = errors.New("volume: 底层卷成环引用")

// createUserVolumeRequest 是 POST /api/volumes/user 请求体。
type createUserVolumeRequest struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Capacity int64  `json:"capacity"`
	// Unlimited 显式声明「不限容量」（F6）：`capacity:0` 默认含义是**未声明**（沿用同名卷
	// 已持久化的上限，防 delete+recreate 把上限变不限）；确需不限必须显式置本字段。
	Unlimited bool           `json:"unlimited"`
	Extra     map[string]any `json:"extra"`
}

// ListResponse 是 GET /api/volumes/user 响应。
type ListResponse struct {
	Volumes []View `json:"volumes"`
}

// View 是用户卷的对外投影：持久化字段 + **运行时装配状态**。
//
// `state` ∈ {`active`, `scanning`, `disabled`}：`disabled` 表示记录存在但本次启动装配失败（原因见 `reason`）——
// 只列记录会让运维以为卷可用（2026-12-05 生产实测：`vault` 因源路径冲突静默不可用）。
type View struct {
	Volume
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
}

// validateWrapperVolumeReq 校验封装卷建卷请求（防成环 fail-closed，不落盘）：
//
//  1. type 的 schema 中 volume-select 必填字段逐一校验 Extra[key] 非空；
//  2. 底层卷必须存在且为**本 owner 可用**（volume.AllowedVolumes 命中，含本地 config 卷
//     与既有外部卷；无权/不存在统一文案不区分——防枚举 + 防跨 owner 封装他人私有卷）；
//  3. AllowWrapper=false 的 volume-select 目标不得再是 wrapper（链必须终止于叶子）；
//  4. 沿 target 链向上遍历（仅遍历 owner 可用的卷），若回落自身/已访问节点 → errVolumeCycle。
//
// 未注册 type / 无 schema（后端未实现 SchemaProvider 且未登记静态 schema）→ 若该类型是
// wrapper category（secretdata/secrets/egress）则兜底强制 target 必填（否则防环空转）；
// 非 wrapper 无 schema → 跳过（type 未注册由后续 NewBackend fail-fast 拦截）。
func validateWrapperVolumeReq(owner, name, typ string, extra map[string]any, vs *registry.Set) error {
	var allowed []volume.Volume
	if vs != nil {
		allowed = volume.AllowedVolumes(vs.All(), owner)
	}
	fields := registry.BackendSchema(typ)
	if len(fields) == 0 && registry.CategoryOf(typ) == "wrapper" {
		// 兜底：wrapper 类型即使未登记 schema 也强制 target 校验（fail-closed 防环）。
		fields = []registry.FieldSchema{{Key: "target", Type: "volume-select", Required: true, AllowWrapper: true}}
	}
	return validateWrapperFields(name, fields, extra, allowed)
}

// validateWrapperFields 逐一校验类型 schema 的 volume-select 必填字段。
func validateWrapperFields(name string, fields []registry.FieldSchema, extra map[string]any, allowed []volume.Volume) error {
	for _, f := range fields {
		if f.Type != "volume-select" || !f.Required {
			continue
		}
		if err := validateWrapperTarget(name, f, extra, allowed); err != nil {
			return err
		}
	}
	return nil
}

// validateWrapperTarget 校验单个 volume-select 字段：Extra 非空 + 底层卷存在且 owner
// 可用 + AllowWrapper 约束 + 防环。target 支持两种形态：
//   - 裸卷名（如 `main`）；
//   - 嵌套封装 `卷名/新子目录`（如 `main/videos`，用户 2026-10-06 确认语义）——取卷名段
//     校验存在性/防环，子目录段的互斥占用与「须不存在」由 validateNestedWrapperTarget 负责。
func validateWrapperTarget(name string, f registry.FieldSchema, extra map[string]any, allowed []volume.Volume) error {
	target, _ := extra[f.Key].(string)
	if strings.TrimSpace(target) == "" {
		return fmt.Errorf("volume: 底层卷字段 %s 必填", f.Key)
	}
	// 嵌套形态：校验对象为卷名段（子目录不是卷）。
	base := target
	if b, _, ok := serverenclosure.ParseNestedTarget(target); ok {
		base = b
	}
	if !volumeInSet(allowed, base) {
		// 统一文案：不存在 / 无权限不区分（防跨 owner 探测私有卷存在性）。
		return fmt.Errorf("volume: 底层卷 %q 不存在或无权访问", base)
	}
	if !f.AllowWrapper {
		if _, isWrapper := wrapperTargetOfSet(allowed, base); isWrapper {
			return fmt.Errorf("volume: 底层卷 %q 不允许再套封装卷", base)
		}
	}
	return detectWrapperCycle(name, base, allowed)
}

// volumeInSet 判定卷是否在给定（owner 可访问）集合中。
func volumeInSet(vols []volume.Volume, name string) bool {
	for _, v := range vols {
		if v.Name == name {
			return true
		}
	}
	return false
}

// wrapperTargetOfSet 返回 owner 可访问集合中卷的 Extra["target"]（该卷是封装卷且已设底层
// 卷时）；非 wrapper / 无 target / 不在集合（他人私有卷不可见）→ ok=false（链在此终止）。
// 嵌套 target（`卷/子目录`）归一为卷名段（子目录不是卷，链上节点以卷为单位判环）。
func wrapperTargetOfSet(vols []volume.Volume, name string) (string, bool) {
	for _, v := range vols {
		if v.Name != name {
			continue
		}
		t, ok := v.Extra["target"].(string)
		if !ok || strings.TrimSpace(t) == "" {
			return "", false
		}
		if base, _, nested := serverenclosure.ParseNestedTarget(t); nested {
			return base, true
		}
		return t, true
	}
	return "", false
}

// detectWrapperCycle 沿 target 链向上遍历（仅 owner 可访问卷）：从新卷的底层卷 start
// 出发，把新卷名预置为已访问，链上任何节点回落已访问集合 → errVolumeCycle（fail-closed）。
// 链深防御上限 1000（防恶意超长链耗尽 CPU）；上限外同样按环处理。
func detectWrapperCycle(name, start string, allowed []volume.Volume) error {
	visited := map[string]bool{name: true}
	for cur, i := start, 0; i < 1000; i++ {
		if visited[cur] {
			return errVolumeCycle
		}
		visited[cur] = true
		next, ok := wrapperTargetOfSet(allowed, cur)
		if !ok {
			return nil // 叶子/非 wrapper 卷 → 链终止，无环。
		}
		cur = next
	}
	return errVolumeCycle
}

// createUserVolumeHandler 处理 POST /api/volumes/user。
//
// 流程：owner 派生 → 请求体解码与静态校验 → **入口占用检查**（重名/全局名占用/封装声明/
// owner-only ACL）→ 分支：嵌套封装走 enclosure 装配，普通外部卷走 backend 构造 + 容量记账
// + store 落盘 + Set 注册。两条分支各自的失败回滚语义见各 helper 的注释。
func (s *Service) HandleCreate(w http.ResponseWriter, r *http.Request) {
	if s == nil {
		sendJSON(w, map[string]string{"error": msgUserVolumeUnavailable}, http.StatusServiceUnavailable)
		return
	}
	owner := storage.NormalizeOwner(authn.ActorFrom(r.Context()))
	if s.userVolumes == nil {
		sendJSON(w, map[string]string{"error": "用户卷功能未装配"}, http.StatusBadRequest)
		return
	}
	req, ok := decodeCreateUserVolumeRequest(w, r)
	if !ok {
		return
	}
	acl := ownerOnlyACL(owner)
	// 用户 secretdata 卷默认启用索引快照：否则每次重启全量扫描（真机 vaultlocal 5.5s/次）；
	// 路径在节点本地，快照写/失效/代际校验均由 secretdata 自身完成。
	// **只注入到运行期卷描述，不写回 store**：绝对路径与节点绑定，持久化会让换节点后失效。
	v := volume.Volume{Name: req.Name, Owner: owner, Type: req.Type, Capacity: req.Capacity, Extra: req.Extra, ACL: acl}
	localTarget := false
	if base, _, nested := serverenclosure.ParseNestedTarget(TargetOfExtra(v.Extra)); nested && s.volSet != nil {
		localTarget = s.set().HasLocalRoot(base)
	}
	v.Extra = EnsureDefaultSecretSnapshotPath(s.userVolumes.Root(), owner, req.Name, req.Type, v.Extra, localTarget)
	if !s.CheckUserVolumeSlotFree(w, owner, req) {
		return
	}
	if createAsyncRequested(r) {
		// 异步建卷：静态/无副作用校验先同步拦（即时 4xx），其余（含昂贵扫描）后台执行。
		if tv, nested := serverenclosure.TranslateNestedVolume(v); nested {
			if err := validateNewEnclosure(secrets.WithOwner(r.Context(), owner), s.set(), tv, req.Capacity); err != nil {
				sendJSON(w, map[string]string{"error": err.Error()}, enclosureErrStatus(err))
				return
			}
		} else if !registry.IsUserCreatableBackendType(v.Type) {
			sendJSON(w, map[string]string{"error": "type 未注册或 extra 非法: 不支持的类型 " + v.Type}, http.StatusBadRequest)
			return
		}
		s.startCreateAsync(w, r, owner, req, v, acl)
		return
	}
	if s.createJobRunning(owner, req.Name) {
		sendJSON(w, map[string]string{"error": "该卷正在后台创建中，请稍后重试（或用 async=true 查询状态）"}, http.StatusConflict)
		return
	}
	// **owner 贯穿**（2026-10-15）：后端构造在请求内发生 ⇒ 把请求 owner 注入 ctx，使
	// `extra.secret_url: secrets://default-secrets/<name>` 能解析到**本 owner 的**默认桶
	// （per-owner 默认 secrets 卷的「谁创建 = 谁的桶」语义闭环）。
	volCtx := s.wrapScanJournal(secrets.WithOwner(r.Context(), owner), owner, v.Type, req.Name)

	if tv, nested := serverenclosure.TranslateNestedVolume(v); nested {
		s.CreateNestedUserVolume(w, r, volCtx, owner, req, v, acl, tv)
		return
	}
	s.CreatePlainUserVolume(w, r, volCtx, owner, req, v, acl)
}

// decodeCreateUserVolumeRequest 解码并做**无副作用**的静态校验（必填字段 / enclosure 类型
// 误用 / 卷名合法性）。返回 ok=false 表示已写回错误响应。
func decodeCreateUserVolumeRequest(w http.ResponseWriter, r *http.Request) (createUserVolumeRequest, bool) {
	var req createUserVolumeRequest
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields() // 未知字段不得静默忽略（建卷含 extra 凭据/配置）
	if err := dec.Decode(&req); err != nil {
		sendJSON(w, map[string]string{"error": "请求体非法: " + err.Error()}, http.StatusBadRequest)
		return req, false
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		sendJSON(w, map[string]string{"error": "请求体含多余内容"}, http.StatusBadRequest)
		return req, false
	}
	// 读至 EOF 触发 SproxySig bodyValidator 哈希比对（Decode 不保证读到 EOF）。
	if err := httpx.DrainAndVerifyBody(r); err != nil {
		sendJSON(w, map[string]string{"error": "请求体校验失败"}, http.StatusBadRequest)
		return req, false
	}
	if req.Name == "" || req.Type == "" {
		sendJSON(w, map[string]string{"error": "name/type 必填"}, http.StatusBadRequest)
		return req, false
	}
	if req.Capacity < 0 {
		sendJSON(w, map[string]string{"error": "capacity 不能为负数"}, http.StatusBadRequest)
		return req, false
	}
	if req.Unlimited && req.Capacity > 0 {
		sendJSON(w, map[string]string{"error": "unlimited 与正数 capacity 不能同时设置"}, http.StatusBadRequest)
		return req, false
	}
	// enclosure 是**内部装配机制**，不是可建卷类型：本字段唯一合法形态是 wrapper 类型
	// （secretdata/secrets…，经 extra.target 声明嵌套封装）。显式拒绝并提示正确写法——
	// 否则会走到 registry.NewBackend 报「类型未注册后端」，客户端无从判断该怎么改。
	if req.Type == enclosure.TypeEnclosure {
		sendJSON(w, map[string]string{
			"error": "enclosure 是内部装配机制，不是可建卷类型；请用 wrapper 类型（如 secretdata/secrets）+ extra.target=\"<底层卷>/<子目录>\" 声明封装",
		}, http.StatusBadRequest)
		return req, false
	}
	// F7（评审 P3）：**先校验卷名再拼路径/IO**——下方 limitPath 由 req.Name 拼接，而真正的
	// 卷名校验此前只在 store.Create 内（更晚）。名字含分隔符/`..` 时会读到 meta 目录之外的
	// `*.limit`（且读失败直接 500），顺序与错误码都不当。此处与 store 用**同一判定**
	// （storage.ValidSegmentName），提前使路径安全不依赖下游副作用。
	if !storage.ValidSegmentName(req.Name) {
		sendJSON(w, map[string]string{"error": "卷名非法"}, http.StatusBadRequest)
		return req, false
	}
	return req, true
}

// ownerOnlyACL 返回新用户卷的 owner-only ACL。
//
// 评审 S1（2026-10-06）：新卷注入 Mode=Allow + 单 owner 白名单，使 data 面（列表/下载/
// wrapper 底层/转存目标）对非 owner fail-closed——此前注入零值 ACL（Mode==""）令
// volume.Authorize 对**任意 owner** 恒 true，跨 owner 枚举/写滥用/封装成链。
// 已存卷（旧 store 文件）零值兼容不静默收紧，仅新卷 owner-only。
func ownerOnlyACL(owner string) volume.ACL {
	return volume.ACL{Mode: volume.ModeAllow, Owners: map[string]struct{}{owner: {}}}
}

// checkUserVolumeSlotFree 做**装饰前**的占用检查（重名 / 全局名占用 / 封装声明合法性）。
// 返回 false 表示已写回错误响应。
func (s *Service) CheckUserVolumeSlotFree(w http.ResponseWriter, owner string, req createUserVolumeRequest) bool {
	// **重名前置拒绝**（审查 I-1）：重名时不得进入下方 `cacheNoteVolume` / `WrapStorageVolume`
	// ——装饰会把既有卷的 `liveCFS` 换成本次失败尝试的装饰器，失败回滚 `cacheForgetVolume`
	// 再让核对重估看到「0 卷」而停掉**仍然存活**的卷的 worker（无重启路径 ⇒ unverified 永不
	// 收敛）。store.Create 仍会拒重名（并发建卷的最终防线），此处只是把常见路径挡在装饰之前。
	if existing, gerr := s.userVolumes.Get(owner, req.Name); gerr != nil {
		sendJSON(w, map[string]string{"error": "读取用户卷失败: " + gerr.Error()}, http.StatusInternalServerError)
		return false
	} else if existing != nil {
		sendJSON(w, map[string]string{"error": "用户卷已存在: " + req.Name}, http.StatusConflict)
		return false
	}
	// **全局卷（配置/系统卷，Owner==""）名保留**：用户卷不得与全局卷同名（用户维度命名
	// 空间允许不同 owner 各自拥有同名用户卷，对方卷不在本人视图内）。用 ByNameFor("") 只查
	// 全局卷，避免跨 owner 同名误拒（设计 docs/designs/2026-12-15-user-volume-namespace.md）。
	if s.volSet != nil {
		if _, taken := s.set().ByNameFor("", req.Name); taken {
			sendJSON(w, map[string]string{"error": "卷名已被占用（与系统卷冲突）: " + req.Name}, http.StatusConflict)
			return false
		}
	}
	// 封装卷校验（防成环，fail-closed）：schema 中 volume-select 必填字段逐一校验
	// Extra 非空 + 底层卷存在 + AllowWrapper=false 目标非 wrapper + 沿 target 链防环。
	// 不落盘、不注册 Set，失败在 NewBackend 前返回。
	if err := validateWrapperVolumeReq(owner, req.Name, req.Type, req.Extra, s.set()); err != nil {
		sendJSON(w, map[string]string{"error": err.Error()}, http.StatusBadRequest)
		return false
	}
	return true
}

// createNestedUserVolume 走嵌套封装装配路径（`target: <卷>/<子目录>`）。
//
// 声明校验（含**足迹重叠互斥**）+ 封印注入 + 配额继承 + 后端构造全部由
// serverenclosure.AttachEnclosureVolume 完成；持久化仍存**原形态**（store 字节零变化）。
// 失败语义：声明/足迹校验失败 ⇒ 不落盘；store.Create 成功后 Attach 失败 ⇒ 回滚 store。
func (s *Service) CreateNestedUserVolume(
	w http.ResponseWriter, r *http.Request, volCtx context.Context,
	owner string, req createUserVolumeRequest, v volume.Volume, acl volume.ACL, tv volume.Volume,
) {
	if err := validateNewEnclosure(volCtx, s.set(), tv, req.Capacity); err != nil {
		sendJSON(w, map[string]string{"error": err.Error()}, enclosureErrStatus(err))
		return
	}
	uv := Volume{Name: req.Name, Type: req.Type, Owner: owner, Capacity: req.Capacity, Extra: req.Extra, ACL: acl}
	if err := s.userVolumes.Create(owner, uv); err != nil {
		sendJSON(w, map[string]string{"error": err.Error()}, http.StatusConflict)
		return
	}
	if aerr := serverenclosure.AttachEnclosureVolume(volCtx, s.set(), s.logger, s.userVolumes.Root(), tv); aerr != nil {
		_ = s.userVolumes.Delete(owner, req.Name)
		sendJSON(w, map[string]string{"error": "装配失败: " + aerr.Error()}, http.StatusBadRequest)
		return
	}
	// 缓存事实登记（传**用户面原形态**：noteVolume 内部自行翻译出封装判据，并保留
	// `target` 以登记密文容器前缀）——不登记会让本进程内该卷到重启前都不缓存；
	// 失败分支已在上方还原 store，无需额外清理。
	s.NoteCache(owner, v)
	s.clearState(owner, req.Name)
	s.RecordUserVolumeCreated(r.Context(), req)
	sendJSON(w, map[string]bool{"success": true}, http.StatusOK)
}

// createPlainUserVolume 走普通外部卷路径：类型守卫 → backend 构造 → 容量记账装饰 →
// store 落盘 → Set 注册，每步失败按「分因 + 按全局 name 键空间」回滚缓存事实。
func (s *Service) CreatePlainUserVolume(
	w http.ResponseWriter, r *http.Request, volCtx context.Context,
	owner string, req createUserVolumeRequest, v volume.Volume, acl volume.ACL,
) {
	// **用户可创建类型**守卫（M1b）：本地卷**不允许**经建卷 API 创建 —— 本地卷由**配置声明**
	// （`volumes[]` 含 `Root`/加密 key）；若允许，调用方可指定任意 `RootDir` ⇒ **路径/权限面** ✗。
	// 此前该拒绝由 `registry.NewBackend` 硬拒 local 实现；M1b 后 `NewBackend("local")` 可用
	// ⇒ 守卫**前移到此**，保证建卷 API 行为**不变** ✓（空串类型同样拒，与今日一致 ✓）。
	if !registry.IsUserCreatableBackendType(v.Type) {
		sendJSON(w, map[string]string{"error": "type 未注册或 extra 非法: 不支持的类型 " + v.Type}, http.StatusBadRequest)
		return
	}
	// fail-fast 试构造：type 已注册 + extra 合法（registry.NewBackend 分派）。
	// 失败 → 400（未注册 backend / 凭据缺失等），不落盘。
	// Capacity 回填（B3-I1）：委托配额经底层池子 Scope 生效，Volume.Capacity 一并带配额，
	// 使 /api/volumes（卷仪表）与 /api/volumes/user（卷管理）对封装卷显示一致容量——此前
	// 建卷不加 Capacity，仪表读 v.Capacity 恒 0 显示「不限」与实际 507 冲突。
	// 生效上限必须先于 backend/卷集登记计算并回填到 v（可能来自持久化继承而非请求值）：
	// 旧实现用请求 v（capacity=0）进 Set ⇒ `/api/volumes` 等运行时视图显示「不限」，
	// 但 WrapStorageVolume 已按继承的 limit 强制配额（两侧口径不一致）。
	limitPath := capacity.VolumeLimitPath(s.userVolumes.Root(), owner, req.Name)
	limit, baselineUsed := loadUserVolumeAccounting(limitPath, req)
	v.Capacity = limit
	be, err := registry.NewBackend(volCtx, v)
	if err != nil {
		sendJSON(w, map[string]string{"error": "type 未注册或 extra 非法: " + err.Error()}, http.StatusBadRequest)
		return
	}
	// 缓存装饰的卷事实登记：必须在 WrapStorageVolume 之前——运行期建卷此刻尚未落盘/
	// 注册进卷集合，装饰器查不到卷事实就不会缓存（配置了 extra.cache 却无声不生效）。
	//
	// **先快照既有事实**（安全审查 HIGH）：`infos`/`liveCFS`/`cipherSources` 是**全局 name
	// 维度**，而 store 是 (owner,name) 维度 ⇒ 跨 owner 同名卷时不能用 owner 维度判定回滚
	// 范围。失败时按快照恢复（既有同名卷的事实/装饰器/核对 worker 原样保留），只有快照
	// 为空（本次尝试才是登记的来源）才整卷撤销。
	facts := s.SnapshotCache(volume.VolumeInstanceKey(owner, req.Name))
	s.NoteCache(owner, v)
	wrapOpts := append(s.UserVolumeWrapOptions(owner, v), capacity.WithFSDecoratorKey(volume.VolumeInstanceKey(owner, v.Name)))
	be = capacity.WrapStorageVolume(v.Name, be, nil, nil, limit, baselineUsed, wrapOpts...)
	// store 落盘（重名拒绝）——**store 是运行时用户卷的唯一事实源**（重启由 ScanRestore
	// 恢复；历史 config YAML 写回机制已随阶段 2 迁移移除）。
	// Owner 一并设置（C4 CRITICAL 复测补直）：owner 以参数为准，使本链产出的 Volume
	// 同时携带正确 Owner 与 ACL（ACL 是键空间稳定性的载体：owner-only ⇒ 重启后 Shared()
	// 与键空间不变，见 user_volume_store 的 ACL 持久化用例），Owner 字段供任何以
	// Volume.Owner 为键的消费方读取。
	// 生效上限（可能来自继承）落元数据（master F6）——否则重启 restore 会用请求里的 0 把
	// 继承的上限抹掉。
	uv := Volume{Name: req.Name, Type: req.Type, Owner: owner, Capacity: limit, Extra: req.Extra, ACL: acl}
	if cerr := s.userVolumes.Create(owner, uv); cerr != nil {
		// 回滚要**分因 + 按全局 name 键空间**（审查第 4/5 轮）：只有 `!existed`（本次尝试
		// 才登记的事实）才撤销；既有同名卷（任何 owner，含并发重名）的事实/liveCFS/核对
		// worker 一律保留。非重名失败（MkdirAll/Marshal/原子写/磁盘满）撤销幻影事实，
		// 否则同池会把 1 卷算成 2 卷并停掉合法卷的核对。
		s.RestoreCache(volume.VolumeInstanceKey(owner, req.Name), facts)
		sendJSON(w, map[string]string{"error": cerr.Error()}, http.StatusConflict)
		return
	}
	// Set 注册（失败回滚 store.Delete——保持一致）。缓存回滚同 Create 分支：仅撤销本次
	// 新建的登记（AddExternalVolume 失败同样可能因并发/跨 owner 同名冲突）。
	if aerr := s.set().AddExternalVolume(v, be); aerr != nil {
		_ = s.userVolumes.Delete(owner, req.Name)
		s.RestoreCache(volume.VolumeInstanceKey(owner, req.Name), facts)
		sendJSON(w, map[string]string{"error": "register failed: " + aerr.Error()}, http.StatusInternalServerError)
		return
	}
	// 只有卷已成功落 store 并登记进卷集后才持久化容量状态：失败路径（重名/存储失败/
	// 注册失败）不得留下状态文件，否则同名重试（capacity:0）会继承失败请求的上限/基线。
	if lerr := capacity.WriteVolumeState(limitPath, limit, baselineUsed); lerr != nil {
		s.logger.Warn("用户卷状态持久化失败（重建将无法继承上限/用量）", "volume", req.Name, "owner", owner, "error", lerr)
	}
	s.clearState(owner, req.Name)
	s.RecordUserVolumeCreated(r.Context(), req)
	sendJSON(w, map[string]bool{"success": true}, http.StatusOK)
}

// loadUserVolumeAccounting 解析生效容量上限与用量基线。
//
// F6（用户裁定 2026-10-12）：`capacity:0` 且未显式 unlimited ⇒ **继承已持久化上限**
// （远端字节仍在）——否则 delete+recreate 写 capacity:0 即解除上限。
//
// 用量基线（**恒可用的本地状态**）：卷内账本是 best-effort（卷 FS 可能承载不了 ⇒ 内存降级
// ⇒ 不持久 ✗），而「delete+recreate 不得归零绕过限额」是**硬要求** ✓ ⇒ 创建时把本地基线
// **注入**账本（幂等：仅当账本为空时写）✓。账本仍是权威（强制与查询都用它）✓。
func loadUserVolumeAccounting(limitPath string, req createUserVolumeRequest) (limit, baselineUsed int64) {
	limit = capacity.LoadVolumeLimit(limitPath, req.Capacity, req.Unlimited)
	baselineUsed = capacity.LoadVolumeUsed(limitPath)
	return limit, baselineUsed
}

// userVolumeWrapOptions 返回建卷期的容量装饰选项。
//
// 账本落点：secretdata（加密卷）按**底层本地性**（探测在 WrapStorageVolume 内部）——
// 本地 ⇒ 落**节点本地**明文目录（写卷 FS 上会被加密成随机内容分块，污染卷物理布局）；
// 共享 ⇒ 账本留卷 FS（跨进程正确，配额不被绕过）。其余类型默认卷内账本。
func (s *Service) UserVolumeWrapOptions(owner string, v volume.Volume) []capacity.WrapOption {
	if v.Type != volume.TypeSecretdata {
		return nil
	}
	return []capacity.WrapOption{capacity.WithLedgerDirIfLocal(
		filepath.Join(s.userVolumes.Root(), owner, "meta", "quota", v.Name))}
}

// recordUserVolumeCreated 记录建卷审计。
//
// **外部卷**创建成功此前只有嵌套封装分支埋点 ✗ ⇒ 普通外部卷建卷无痕，而建卷是资源分配类
// 操作，必须可追溯；两条分支共用同一 action/object 语义。
func (s *Service) RecordUserVolumeCreated(ctx context.Context, req createUserVolumeRequest) {
	s.audit(ctx, Record{
		Action: "user_volume_create", ObjectType: "volume", Object: req.Name, Result: ResultSuccess,
		Detail: "type=" + req.Type,
	})
}

// validateNewEnclosure 建卷前置校验（嵌套封装，无副作用）：① 声明合法性（含足迹重叠互斥）；
// ② 足迹区间可独占（防误删：既有非本卷内容 ⇒ 拒绝，见 enclosure.CheckFootprintRegionsFree）；
// ③ capacity 不超有效源卷池余量（过度承诺的运行期快速失败——即便不校验，父链聚合也会在写入时
// 507，但此处能给出可读的 400）。
func validateNewEnclosure(ctx context.Context, set *registry.Set, tv volume.Volume, capacity int64) error {
	d, decls, err := serverenclosure.ValidateEnclosureDecl(set, tv)
	if err != nil {
		return err
	}
	if rerr := enclosure.CheckFootprintRegionsFreeFor(ctx, set, tv.Owner, d, decls); rerr != nil {
		return rerr
	}
	base, _ := enclosure.EffectiveTarget(d, decls)
	if bv, ok := set.ByNameFor(tv.Owner, base); ok {
		if pool := set.PoolFor(bv.Owner, bv.Name); pool != nil {
			mx := pool.MaxBytes()
			if mx > 0 && capacity > 0 {
				avail := mx - pool.Usage() - pool.Reserved()
				if capacity > avail {
					return fmt.Errorf("超出底层卷可用配额（capacity=%d > 余量=%d，底层卷 %q）", capacity, avail, base)
				}
			}
		}
	}
	return nil
}

// enclosureErrStatus 把封装声明校验错误映射为 HTTP 状态码：**互斥占用冲突**（足迹重叠/同一路径
// 双声明/**声明与既有内容冲突**，都是「该区间已被占用」）→ 409；其余（缺 source/未注册 wrapper/环/
// 超深/源卷不存在/源卷已加密）→ 400。哨兵由 pkg/volume/enclosure 单一提供，不做字符串匹配。
func enclosureErrStatus(err error) int {
	switch {
	case errors.Is(err, enclosure.ErrFootprintOverlap),
		errors.Is(err, enclosure.ErrConflictClaim),
		errors.Is(err, enclosure.ErrRegionOccupied):
		return http.StatusConflict
	default:
		return http.StatusBadRequest
	}
}

// listUserVolumesHandler 处理 GET /api/volumes/user。只列 owner 自己的卷。
func (s *Service) HandleList(w http.ResponseWriter, r *http.Request) {
	if s == nil {
		sendJSON(w, ListResponse{Volumes: []View{}}, http.StatusOK)
		return
	}
	owner := storage.NormalizeOwner(authn.ActorFrom(r.Context()))
	if s.userVolumes == nil {
		sendJSON(w, ListResponse{Volumes: []View{}}, http.StatusOK)
		return
	}
	vols, err := s.userVolumes.ListByOwner(owner)
	if err != nil {
		sendJSON(w, map[string]string{"error": err.Error()}, http.StatusInternalServerError)
		return
	}
	// C3：每卷带本系统已用/限额（外部卷容量纳管查询）。
	//
	// **来源统一**（2026-10-17）：经 `volumeUsage` **单一查询面**（配额层 → 容量池 → 后端
	// `UsageProvider`）—— 此前本列表自持一份 `UsageProvider` 覆盖（与 `/api/volumes` 仪表
	// 双链 ⇒ **多漂移面**），已收敛为唯一实现（门禁 R30 钉住）。
	for i := range vols {
		if s.set() != nil {
			vols[i].Usage, _ = s.usageOf(volume.Volume{Name: vols[i].Name, Owner: owner, Type: vols[i].Type}, owner)
		}
		// 敏感信息防护（D-CRITICAL 修复）：store.Get 已把 ExtraEnc 解密回填 Extra——
		// 直接序列化会把凭据（bduss/stoken/access_key/secret_key 等）明文回传给浏览器。
		// 列表响应只暴露非敏感配置（root/capacity/binary_path），凭据键剔除；
		// 内部持久化字段 extra_enc（凭据密文信封）不下发客户端（不可解密且属内部布局）。
		vols[i].Extra = redactVolumeExtra(vols[i].Extra)
		vols[i].ExtraEnc = ""
	}
	views := make([]View, 0, len(vols))
	for _, v := range vols {
		view := View{Volume: v}
		view.State, view.Reason = s.volumeStateOf(owner, v.Name)
		views = append(views, view)
	}
	sendJSON(w, ListResponse{Volumes: views}, http.StatusOK)
}

// sensitiveVolumeExtraKeys 是卷 Extra 中的凭据/敏感键（回显时剔除）。
var sensitiveVolumeExtraKeys = []string{
	"bduss", "stoken", "ptoken", "cookies", "access_key_secret", "secret_key",
	"access_key", "client_secret", "password", "token",
}

// redactVolumeExtra 剔除卷 Extra 中的凭据键（保留配置键如 root/local_root/binary_path/capacity）。
// 防御纵深：即使 store 未加密（masterKey 为 nil 旧装配）也不把凭据回传。
func redactVolumeExtra(extra map[string]any) map[string]any {
	if len(extra) == 0 {
		return extra
	}
	return redactVolumeMap(extra)
}

// redactVolumeMap 递归脱敏 map（JSON extra 可含任意嵌套对象/数组；只滤顶层会把内层
// password/token/secret 原样回显给浏览器）。不改写入参 map。
func redactVolumeMap(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		if isSensitiveVolumeKey(k) {
			continue
		}
		out[k] = redactVolumeValue(v)
	}
	return out
}

func redactVolumeValue(v any) any {
	switch x := v.(type) {
	case map[string]any:
		return redactVolumeMap(x)
	case []any:
		if x == nil {
			return x
		}
		out := make([]any, len(x))
		for i, it := range x {
			out[i] = redactVolumeValue(it)
		}
		return out
	default:
		return v
	}
}

// isSensitiveVolumeKey 判定卷 Extra 键是否为凭据（含 key/secret/password/token 形态）。
//
// **分隔符归一**（2026-12-13 修）：客户端可用任意写法提交 extra 键（`access-key` /
// `access.key` / `Access Key`），此前只做小写化 + 下划线匹配 ⇒ 这些变体**不被识别**而
// 原样回显（store 加密了 Extra 也会被接口自己conceded回来）。这里把 `-` `.` 空格统一
// 归一为 `_` 后再匹配，覆盖全部常见写法；配置键（root/local_root/binary_path…）不含这些
// 敏感子串，归一不会误伤。
func isSensitiveVolumeKey(k string) bool {
	lk := strings.ToLower(k)
	if slices.Contains(sensitiveVolumeExtraKeys, lk) {
		return true
	}
	norm := strings.NewReplacer("-", "_", ".", "_", " ", "_").Replace(lk)
	// secret_url 是密钥引用地址（secrets://...），不是密钥值本身；列表回显需要它供前端
	// 展示/删除密钥引用保护（凭据值由 secret_url 指向的 secrets 桶独立保存，不在此回显）。
	if norm == "secret_url" {
		return false
	}
	// 子串判据需覆盖实际凭据键名的常见变体：refresh_token / auth_token / api-key /
	// private_key / passwd / credential / authorization 等（精确清单只认单词 token/api_key，
	// 会把这些键原样回显到列表接口）。同时去掉分隔符后匹配驼峰写法（privateKey / accessKey）。
	compact := strings.NewReplacer("_", "", "-", "", " ", "", ".", "").Replace(norm)
	return hasSensitiveSubstring(norm) || hasSensitiveSubstring(compact)
}

// hasSensitiveSubstring 判定归一化键名（含分隔符或紧凑形式）是否含凭据语义子串。
func hasSensitiveSubstring(k string) bool {
	return strings.Contains(k, "secret") || strings.Contains(k, "password") ||
		strings.Contains(k, "passwd") ||
		strings.Contains(k, "bduss") || strings.Contains(k, "stoken") ||
		strings.Contains(k, "token") || strings.Contains(k, "access_key") ||
		strings.Contains(k, "accesskey") || strings.Contains(k, "api_key") ||
		strings.Contains(k, "apikey") || strings.Contains(k, "private_key") ||
		strings.Contains(k, "privatekey") || strings.Contains(k, "credential") ||
		strings.Contains(k, "authorization")
}

// deleteUserVolumeHandler 处理 DELETE /api/volumes/user?name=<n>。
//
// 流程：owner 派生 → store.Get（不存在/跨 owner → 404）→ syncmgr 引用检查（活跃任务
// 引用 → 409）→ Set.RemoveExternalVolume（Close 后端）→ store.Delete。
//
//nolint:gocognit // S3776: 用户卷删除装配流程（master F9 flush + 过渡层关联/子目录清理，2026-10）；阶段 2 迁 enclosure 后拆分
func (s *Service) HandleDelete(w http.ResponseWriter, r *http.Request) {
	if s == nil {
		sendJSON(w, map[string]string{"error": msgUserVolumeUnavailable}, http.StatusServiceUnavailable)
		return
	} // NOSONAR: S3776 — 同理由
	owner := storage.NormalizeOwner(authn.ActorFrom(r.Context()))
	if s.userVolumes == nil {
		sendJSON(w, map[string]string{"error": "用户卷功能未装配"}, http.StatusBadRequest)
		return
	}
	q, _ := url.ParseQuery(r.URL.RawQuery)
	name := q.Get("name")
	if name == "" {
		sendJSON(w, map[string]string{"error": "name 必填"}, http.StatusBadRequest)
		return
	}
	if s.createJobRunning(owner, name) {
		sendJSON(w, map[string]string{"error": "该卷正在后台创建中，暂不可删除，请等待创建完成"}, http.StatusConflict)
		return
	}
	// 存在性 + owner 校验（跨 owner 404 防枚举）。
	v, err := s.userVolumes.Get(owner, name)
	if err != nil {
		sendJSON(w, map[string]string{"error": err.Error()}, http.StatusInternalServerError)
		return
	}
	if v == nil {
		sendJSON(w, map[string]string{"error": "卷不存在"}, http.StatusNotFound)
		return
	}
	if st, _ := s.volumeStateOf(owner, name); st == "scanning" {
		sendJSON(w, map[string]string{"error": "卷正在扫描目录中，暂不可删除"}, http.StatusConflict)
		return
	}
	// 运行中引用检查（活跃同步任务引用该卷 → 409）。
	if s.syncMgr != nil && s.syncMgr.VolumeInUse(owner, name) {
		sendJSON(w, map[string]string{"error": "卷被活跃同步任务引用，请先取消任务"}, http.StatusConflict)
		return
	}
	// 嵌套封装引用检查（阶段 2 迁移：声明即事实源）：本卷若被其它封装声明的 `source` 直接
	// 引用（`<本卷>:<子路径>`）→ 409（先删引用方，防占用悬空）。查「声明的 Source 指向它」
	// 取代过渡层的 links 注册表——声明集合本身就是权威（config/store 即事实源）。
	if refs := s.EnclosureRefsOf(owner, name); len(refs) > 0 {
		sendJSON(w, map[string]string{"error": "卷是封装卷的底层卷（存在嵌套封装引用: " + strings.Join(refs, ", ") + "），请先删除引用它的封装卷"}, http.StatusConflict)
		return
	}
	// 先删 store 元数据（失败则 Set 不变，无需回滚），再摘除运行时卷，最后清计数文件。
	if err := s.userVolumes.Delete(owner, name); err != nil {
		sendJSON(w, map[string]string{"error": err.Error()}, http.StatusInternalServerError)
		return
	}
	// 用量基线快照（**本地状态，恒可用**）：账本可能因卷 FS 能力而内存降级（不持久 ✗）⇒
	// 「delete+recreate 不得归零绕过限额」必须由本地状态兜住（设计 §3.6.3）✓。
	if lerr := capacity.WriteVolumeState(
		capacity.VolumeLimitPath(s.userVolumes.Root(), owner, name),
		v.Capacity, usageIgnoringKnown(s.usageOf(VolumeFrom(*v), owner))); lerr != nil {
		s.logger.Warn("用户卷删除：用量基线持久化失败（重建将无法继承用量）",
			"volume", name, "owner", owner, "error", lerr)
	}
	// F9：摘除前把计数快照 flush（`Release` 是节流的）——否则本次进程对该卷的删除量丢失，
	// 同名重建时 used 偏高（伪 507）。best-effort + 可观测。
	if be := s.set().ExternalFor(owner, name); be != nil {
		if fl, ok := be.(interface{ Flush() error }); ok {
			if ferr := fl.Flush(); ferr != nil {
				s.logger.Warn("用户卷摘除：容量计数快照落盘失败", "volume", name, "owner", owner, "error", ferr)
			}
		}
	}
	if err := s.set().RemoveExternalVolumeFor(owner, name); err != nil {
		// store 已删但 Set 摘除失败：回滚重建 store 元数据（Set 未变，保持一致）。
		_ = s.userVolumes.Create(owner, *v)
		sendJSON(w, map[string]string{"error": err.Error()}, http.StatusInternalServerError)
		return
	}
	// 删除成功 ⇒ 清掉该卷的运行时残留（disabled/scanning），避免同名重建继承旧状态。
	s.clearState(owner, name)
	// **不删容量计数文件**：卷删除仅移除元数据/句柄，远端已写入的字节仍在（本系统不删
	// 远端内容）；保留 used 使同名重建时 Load 到旧占用（否则 delete+recreate 把上限变成
	// 「每轮限额 × 轮数」，绕过「Σ占用 ≤ 卷限额」）。计数文件为安全保留，非泄漏。
	// 删除成功：若本卷是嵌套封装卷（用户面 target 语法），拆除底座侧的落地物——回收源卷封印
	// （否则源区间永久只读）、归还并摘除继承容量池、擦除独占区间内容（阶段 2 迁移：取代过渡层
	// 的 clearWrapperLinks/clearWrapperQuota/cleanupWrapperBaseDir）。
	if tv, nested := serverenclosure.TranslateNestedVolume(VolumeFrom(*v)); nested {
		serverenclosure.DetachEnclosureVolume(s.set(), s.logger, tv)
	}
	// 卷设置（分块规则）随卷一起回收：持久化键只按卷名，残留会让**同名重建**的卷静默
	// 继承旧规则（安全审查 MEDIUM）。放在摘除之后、审计之前。
	if s.forgetSettings != nil {
		s.forgetSettings(r.Context(), owner, name)
	}
	// 缓存条目同样按 (owner, 卷名, 路径) 归属：同名重建指向不同远端时，旧 clean/unverified
	// 条目会被当成新卷缓存命中（错误数据 + 隐私面）并长期占盘 ⇒ 清本实例卷事实 + 整卷失效；
	// 缓存键按实例键隔离，删除只影响本人卷，不误清其它 owner 的同名卷缓存。
	cacheKey := volume.VolumeInstanceKey(owner, name)
	s.ForgetCache(cacheKey)
	s.InvalidateCache(cacheKey)
	// 审计：用户卷删除成功（破坏性操作必须可追溯）。
	s.audit(r.Context(), Record{
		Action: "user_volume_delete", ObjectType: "volume", Object: name, Result: ResultSuccess,
	})
	sendJSON(w, map[string]bool{"success": true}, http.StatusOK)
}

// enclosureRefsOf 返回在**当前声明集合**中以 name 作为直接 source（底层卷）的封装卷名
// （删底层卷前查引用 → 409）。声明即事实源：不需要任何运行期注册表。
func (s *Service) EnclosureRefsOf(owner, name string) []string {
	if s == nil || s.set() == nil {
		return nil
	}
	decls, err := serverenclosure.OwnerScopeDecls(s.set(), owner)
	if err != nil {
		return nil // 声明集合当前非法（运维侧问题）：不阻塞删除（另有装配期 fail-closed 兜底）
	}
	var out []string
	for _, d := range decls {
		if d.Source == name {
			out = append(out, d.Vol)
		}
	}
	return out
}

// cacheNoteVolume 把运行期新增卷的缓存事实登记给缓存装配（未装配缓存时为空操作）。
//
// owner 用于密文目标/secret_url 的归属校验（只允许同 owner 的卷互相标记）。
func (s *Service) NoteCache(owner string, v volume.Volume) {
	if s.cachesOrNil() != nil {
		s.cachesOrNil().NoteVolume(owner, v)
	}
}

// cacheSnapshotVolume 快照某卷名当前的缓存登记（建卷失败回滚用）。
//
// 为什么是「快照 + 恢复」而不是「按 owner 判存在与否」（安全审查 HIGH）：`infos`/
// `liveCFS`/`cipherSources` 是**全局 name 维度**，store 是 (owner,name) 维度。跨 owner
// 同名卷场景下，仅凭本次请求的 owner 无法判断要撤销的登记是否属于既有卷 ⇒ 直接全撤销
// 会误伤 A 失败尝试之外的 B 卷事实与核对 worker。
func (s *Service) SnapshotCache(name string) CacheSnapshot {
	if s.cachesOrNil() == nil {
		return nil
	}
	return s.cachesOrNil().SnapshotVolumeHandle(name)
}

// cacheRestoreVolume 把卷名的缓存登记恢复到建卷尝试前的快照。
//
// 快照为空（本次尝试才是登记来源）⇒ 整卷撤销（清理幻影事实，防同池多算一卷）；快照非空
// （既有同名卷，任何 owner）⇒ 原样恢复事实/装饰器/密文前缀并按池重估（保持其核对 worker）。
func (s *Service) RestoreCache(name string, snap CacheSnapshot) {
	if s.cachesOrNil() == nil {
		return
	}
	if snap == nil {
		s.cachesOrNil().ForgetVolume(name)
		return
	}
	s.cachesOrNil().RestoreVolumeHandle(name, snap)
}

// cacheForgetVolume 清除缓存的卷事实（建卷失败回滚 / 卷删除时调用；未装配缓存时为空操作）。
//
// 建卷路径在 WrapStorageVolume 之前登记卷事实（装饰器此刻还查不到 store/卷集合）。
// **失败回滚不要直接调本函数**：登记是全局 name 维度而 store 是 (owner,name) 维度，
// 跨 owner 同名卷会误伤——改用 `cacheSnapshotVolume` + `cacheRestoreVolume`。
func (s *Service) ForgetCache(name string) {
	if s.cachesOrNil() != nil {
		s.cachesOrNil().ForgetVolume(name)
	}
}

// cacheInvalidateVolume 失效某卷的全部缓存条目（卷删除成功后调用；未装配缓存时为空操作）。
//
// 幂等重建的风险：同名重建可能指向不同远端，旧条目若保留会被当成新卷的缓存命中。
func (s *Service) InvalidateCache(name string) {
	if s.cachesOrNil() != nil {
		s.cachesOrNil().InvalidateVolume(name)
	}
}

// cacheInvalidatePath 失效某卷内单个路径前缀（presign 直传完成后调用；未装配缓存时空操作）。
//
// 直传内容绕过 FS 装饰器写进对象存储 ⇒ 缓存层看不到该次写，必须按同一坐标显式失效。
func (s *Service) InvalidatePath(name, fsPath string) {
	if s.cachesOrNil() != nil {
		s.cachesOrNil().InvalidatePath(name, fsPath)
	}
}

// cacheInvalidateObject 失效某卷内**单个远端对象**的全部缓存条目（含 awaiting_upload，不影响
// 同前缀的其它对象）。用于「该对象的远端内容已确定，且它在用户视图已不存在/已被替换」的
// 用户显式动作（delete / rmdir），防 awaiting_upload 残留可读与补传复活。
func (s *Service) InvalidateObject(name, fsPath string) {
	if s.cachesOrNil() != nil {
		s.cachesOrNil().InvalidateObject(name, fsPath)
	}
}

// presignInvalidateTarget 把 presign complete 的输入收敛为**缓存失效目标**（卷根相对键）。
//
// 契约：`path` 必须是 `presignPathFor` 产出的完整键 `<owner>/user/<rel>`——缓存条目的路径
// 就是这个键空间（`externalUploadSink.ownerKey`/读路径同源）。传入 `user/<rel>`、裸 `rel`
// 或跨 owner 的键一律报错：键空间漂移会让失效落空（旧副本继续被命中），必须显式暴露。
func PresignInvalidateTarget(owner, path string) (string, error) {
	owner = storage.NormalizeOwner(owner)
	prefix := owner + "/user/"
	rel, ok := strings.CutPrefix(path, prefix)
	if !ok || strings.TrimSpace(rel) == "" {
		return "", fmt.Errorf("presign 缓存失效目标非法: %q（需要 %q 前缀的卷根相对键）", path, prefix)
	}
	return prefix + rel, nil
}

// cacheInvalidatePresignTarget 是 presign 直传后的失效入口（校验键空间后委托装饰器）。
//
// 目标非法只告警：登记/直传本身已发生，缓存失效是加速层收口，不应让错误目标升级为请求失败。
func (s *Service) InvalidatePresignTarget(name, owner, path string) {
	// owner 先归一化再同时用于键空间校验与实例键：未规范化（""）时 target 会按 anonymous 前缀
	// 通过校验、实例键却落成全局卷键（`VolumeInstanceKey("", name)` = name），两者错位 ⇒
	// 失效打在无关条目上、旧副本继续命中。
	owner = storage.NormalizeOwner(owner)
	target, err := PresignInvalidateTarget(owner, path)
	if err != nil {
		if s.logger != nil {
			s.logger.Warn("presign 缓存失效目标非法，跳过失效", "volume", name, "path", path, "error", err)
		}
		return
	}
	s.InvalidatePath(volume.VolumeInstanceKey(owner, name), target)
}

// usageIgnoringKnown 取用量值、忽略「未知」标记：用于**只写数值**的场景（如删除前落盘的
// 用量基线）。未知时返回 0 是既有语义（基线 0 = 不继承），与「显示」无关。
func usageIgnoringKnown(usage int64, _ bool) int64 { return usage }

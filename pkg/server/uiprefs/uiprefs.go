// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package uiprefs

// uiprefs.go 是**用户维度的页面配置**（按功能类别分组）：GET/PUT /api/ui/prefs。
//
// 为什么需要（用户 2026-11-26）：页面上的破坏性行为应按「功能类别」配置默认选项，而不是由
// 前端硬编码。首个类别是**删除**：默认删除是否直接硬删——缺省仍是**软删进回收站**（可恢复），
// 只有用户显式把默认改成 hard 才会硬删；回收站内的删除始终是硬删（那是"彻底删除"语义）。
//
// 存储：`<租户根>/meta/ui/prefs.json`（每 owner 一份；随租户卷加密/封印一并生效）。
// 未配置 = 零值 = 全部**安全默认**（安全语义必须是默认值，见 AGENTS.md 7c）。

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cocomhub/sproxy/internal/httpjson"
	"github.com/cocomhub/sproxy/internal/httpx"
	"github.com/cocomhub/sproxy/pkg/rootfs"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// UIPrefs 是用户维度的页面配置（JSON 持久化）。
type UIPrefs struct {
	// Delete 是「删除」功能类别的默认行为。
	Delete UIDeletePrefs `json:"delete"`
}

// UIDeletePrefs 是删除类别的配置。
type UIDeletePrefs struct {
	// DefaultMode 是**页面默认删除方式**：`soft`（缺省，进回收站可恢复）/ `hard`（直接删除）。
	// 回收站内的删除恒为硬删，不受本配置影响（"彻底删除"就是彻底删除）。
	DefaultMode string `json:"default_mode"`
	// SkipConfirm 为 true 时页面删除**不再弹二次确认**（危险操作一次性授权）。
	//
	// 默认 **false**（确认框开启）：按 AGENTS 7c 纪律，布尔配置必须默认 false，
	// 且字段名必须表达「关闭某安全能力」（`skip_confirm` 而非 `confirm`）——
	// 这样「未配置」与「显式开启确认」不会混淆。回收站里的「彻底删除」**也**走这个开关
	// （它就是删除确认的一部分，单独给例外只会让规则难记）。
	SkipConfirm bool `json:"skip_confirm"`
}

// 删除默认方式取值（稳定字符串，前端与 CLI 共用）。
const (
	UIDeleteModeSoft = "soft"
	UIDeleteModeHard = "hard"
)

// uiPrefsRel 是配置在租户根内的相对路径。
const uiPrefsRel = "meta/ui/prefs.json"

// normalize 把零值/非法值归一为**安全默认**（soft）。
func (p UIPrefs) Normalize() UIPrefs {
	out := UIPrefs{Delete: UIDeletePrefs{
		DefaultMode: p.Delete.DefaultMode,
		SkipConfirm: p.Delete.SkipConfirm, // 显式 true 保留；零值 false = 确认框开启（安全默认）
	}}
	switch out.Delete.DefaultMode {
	case UIDeleteModeSoft, UIDeleteModeHard:
	default:
		out.Delete.DefaultMode = UIDeleteModeSoft
	}
	return out
}

// uiPrefsStore 是页面配置读写（每 owner 一份，未配置返回安全默认）。
type uiPrefsStore struct {
	mu sync.Mutex
	// tenantFor 解析 owner 的租户根（owner 不可用 → 返回 nil，按默认处理）。
	tenantFor func(owner string) *storage.Tenant
}

// Load 读取 owner 的配置；文件不存在/损坏/租户不可用 ⇒ **安全默认**（soft），绝不报错阻断删除。
func (s *uiPrefsStore) Load(owner string) UIPrefs {
	if s == nil {
		return UIPrefs{}
	}
	def := UIPrefs{}.Normalize()
	if s == nil || s.tenantFor == nil {
		return def
	}
	tnt := s.tenantFor(owner)
	if tnt == nil || tnt.Root() == nil {
		return def
	}
	raw, err := readRootFileLimited(tnt.Root(), uiPrefsRel, 64<<10)
	if err != nil {
		return def
	}
	var p UIPrefs
	if json.Unmarshal(raw, &p) != nil {
		return def
	}
	return p.Normalize()
}

// Save 写入 owner 的配置（原子写：临时文件 + rename）。
func (s *uiPrefsStore) Save(owner string, p UIPrefs) error {
	if s == nil || s.tenantFor == nil {
		return errors.New("页面配置未装配")
	}
	tnt := s.tenantFor(owner)
	if tnt == nil || tnt.Root() == nil {
		return errors.New("租户不可用")
	}
	norm := p.Normalize()
	raw, err := json.MarshalIndent(norm, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')

	s.mu.Lock()
	defer s.mu.Unlock()
	root := tnt.Root()
	if derr := rootfs.EnsureDir(root, path.Dir(uiPrefsRel), 0o755); derr != nil {
		return derr
	}
	// 经 Root 的用户可见写入口（加密卷透明加密、版本封印检查），tmp→rename 原子替换。
	tmpRel := fmt.Sprintf("%s.tmp.%d", uiPrefsRel, time.Now().UnixNano())
	w, err := rootfs.WriteUserVisible(root, tmpRel, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, werr := w.Write(raw)
	cerr := w.Close()
	if werr != nil {
		return cleanupPrefsTmp(root, tmpRel, werr)
	}
	if cerr != nil {
		return cleanupPrefsTmp(root, tmpRel, cerr)
	}
	if rerr := root.Rename(tmpRel, uiPrefsRel); rerr != nil {
		return cleanupPrefsTmp(root, tmpRel, rerr)
	}
	return nil
}

// cleanupPrefsTmp 在写入/重命名失败后清理临时文件；清理失败与原始错误一并返回（不静默吞）。
func cleanupPrefsTmp(root *storage.Root, tmpRel string, cause error) error {
	if rerr := root.Remove(tmpRel); rerr != nil && !os.IsNotExist(rerr) {
		return errors.Join(cause, rerr)
	}
	return cause
}

// readRootFileLimited 读 root 内的相对文件（限长，防超大文件 OOM）。
func readRootFileLimited(root *storage.Root, rel string, maxBytes int64) ([]byte, error) {
	f, err := rootfs.OpenUserVisibleRead(root, rel)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	// 多读 1 字节以区分「恰好达到上限」与「超过上限」（不能读完上限即停，否则超限尾部被忽略）。
	data, rerr := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if rerr != nil {
		return nil, rerr
	}
	if int64(len(data)) > maxBytes {
		return nil, errors.New("页面配置文件过大")
	}
	return data, nil
}

// uiPrefsStoreFor 返回本 Handlers 的页面配置存储（惰性构造，只依赖 tenantFor 闭包）。
func (s *Service) storeFor() *uiPrefsStore {
	if s == nil {
		return nil
	}
	s.once.Do(func() {
		s.store = &uiPrefsStore{tenantFor: s.tenantFor}
	})
	return s.store
}

// DeleteDefaultSoft 报告 owner 的「默认删除」是否为软删（页面未显式指定时的行为）。
// 配置损坏/租户不可用一律回落到 **soft**（安全默认）。
func (s *Service) DeleteDefaultSoft(owner string) bool {
	if s == nil {
		return true // nil Service ⇒ 安全默认（软删）
	}
	p := s.storeFor().Load(owner)
	return p.Delete.DefaultMode != UIDeleteModeHard
}

// uiPrefsHandler 处理 GET /api/ui/prefs：返回请求者 owner 的页面配置（未配置 = 安全默认）。
func (s *Service) HandleUIPrefs(w http.ResponseWriter, r *http.Request) {
	owner := storage.NormalizeOwner(s.requestOwner(r))
	p := s.storeFor().Load(owner)
	httpjson.Send(w, http.StatusOK, map[string]any{
		"prefs": p,
		// defaults 回显服务端的**安全默认**，前端据此标注「未设置」。
		"defaults": UIPrefs{}.Normalize(),
	})
}

// uiPrefsUpdateRequest 是 PUT /api/ui/prefs 的请求体：**部分更新**（只改出现的字段）。
type uiPrefsUpdateRequest struct {
	Delete *struct {
		DefaultMode *string `json:"default_mode"`
		SkipConfirm *bool   `json:"skip_confirm"`
	} `json:"delete"`
}

// updateUIPrefsHandler 处理 PUT /api/ui/prefs：**部分更新**删除类别（默认方式 / 跳过确认）。
//
// 校验：`default_mode` ∈ {soft, hard}（大小写不敏感，归一为小写）；其它值 400 不落盘
// （fail-closed——破坏性行为的配置不接受"看不懂就随便存"）。
func (s *Service) HandleUpdateUIPrefs(w http.ResponseWriter, r *http.Request) {
	owner := storage.NormalizeOwner(s.requestOwner(r))
	var req uiPrefsUpdateRequest
	if err := decodeSmallJSON(r, &req); err != nil {
		httpjson.SendError(w, http.StatusBadRequest, msgInvalidRequestBody)
		return
	}
	if err := httpx.DrainAndVerifyBody(r); err != nil {
		httpjson.SendError(w, http.StatusBadRequest, msgInvalidRequestBody)
		return
	}
	if req.Delete == nil {
		httpjson.SendError(w, http.StatusBadRequest, "delete 不能为空")
		return
	}
	// 部分更新：只处理出现的字段；一个都没有 ⇒ 400（不落盘）。
	if req.Delete.DefaultMode == nil && req.Delete.SkipConfirm == nil {
		httpjson.SendError(w, http.StatusBadRequest, "delete 至少要有一个字段（default_mode / skip_confirm）")
		return
	}
	var details []string
	mode := ""
	if req.Delete.DefaultMode != nil {
		m := strings.ToLower(strings.TrimSpace(*req.Delete.DefaultMode))
		if m != UIDeleteModeSoft && m != UIDeleteModeHard {
			httpjson.SendError(w, http.StatusBadRequest, "delete.default_mode 必须是 soft 或 hard")
			return
		}
		mode = m
		details = append(details, "delete.default_mode="+m)
	}
	store := s.storeFor()
	next := store.Load(owner)
	if mode != "" {
		next.Delete.DefaultMode = mode
	}
	if req.Delete.SkipConfirm != nil {
		next.Delete.SkipConfirm = *req.Delete.SkipConfirm
		details = append(details, "delete.skip_confirm="+strconv.FormatBool(*req.Delete.SkipConfirm))
	}
	if err := store.Save(owner, next); err != nil {
		httpjson.SendError(w, http.StatusInternalServerError, "页面配置保存失败: "+err.Error())
		return
	}
	s.recordAudit(r.Context(), Event{
		Action: "ui_prefs_update", ObjectType: "config", Object: "ui/prefs",
		Result: "success", Detail: strings.Join(details, " "),
	})
	httpjson.Send(w, http.StatusOK, map[string]any{"prefs": next.Normalize()})
}

// decodeSmallJSON 解码 ≤4KiB 的 JSON 请求体（页面配置体量固定且很小）。
func decodeSmallJSON(r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(nil, r.Body, 4096)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		if err != nil {
			return err
		}
		return errors.New("请求体含多余内容")
	}
	return nil
}

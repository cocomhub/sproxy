// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package trash

// trash.go 是回收站 HTTP 端点（roadmap P2 回收站）：
//   - GET /api/trash[?volume=<卷>]：列出回收站条目（trash 桶内文件 + 解析原路径）。
//     **缺省 = 汇总**（owner 可见的全部本地卷，每条带 `volume` 字段）；`?volume=` 只列该卷。
//   - POST /api/trash/restore?file=<trashRel>[&volume=<卷>]：恢复回 user/ 原路径；
//     缺省跨卷定位（条目只存在于软删时所在卷）。
//   - POST /api/trash/empty[?volume=<卷>|all=1]：清空回收站——`volume` 只清该卷、`all=1` 清全部卷、
//     **二者皆无仍只清默认卷**（既有语义，破坏性默认不静默扩大）。
//   - 软删经 delete?soft=true（files.DeleteFile SoftDelete 透传）。
//
// **多卷语义（用户裁定 2026-10-19 ③：各卷独立管理 + 汇总展示）**：软删落**文件所在卷**的 trash
// ⇒ 列表/恢复/清空必须按卷遍历（此前只看默认卷 ⇒ 其它卷条目不可见、不可恢复）。
//
// 域实现见 pkg/files/trash.go（softDeleteToTrash/RestoreTrash/EmptyTrash/CleanupTrash）。

import (
	"context"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/cocomhub/sproxy/internal/httpjson"
	"github.com/cocomhub/sproxy/pkg/files"
)

// ListHandler 列出回收站条目。
// Entry 是回收站列表条目（TrashRel 含分层路径、Name 解码原 rel）。
type Entry struct {
	TrashRel string `json:"trash_rel"`
	Name     string `json:"name"`
	// Volume 是条目所在卷（多卷汇总视图必需；单卷客户端可忽略——纯新增字段，向后兼容）。
	Volume string `json:"volume"`
}

func (s *Service) ListHandler(w http.ResponseWriter, r *http.Request) {
	if s.files() == nil {
		httpjson.Send(w, http.StatusServiceUnavailable, response{Success: false, Message: "文件服务未装配"})
		return
	}
	owner := s.owner(r)
	volumeName := r.URL.Query().Get("volume")
	roots, rerr := s.files().TrashRoots(owner, volumeName)
	if rerr != nil {
		if he, ok := rerr.(*files.HTTPError); ok {
			httpjson.Send(w, he.Status, map[string]any{"entries": []string{}, "message": he.Message})
			return
		}
		httpjson.Send(w, http.StatusInternalServerError, map[string]any{"entries": []string{}})
		return
	}
	var out []Entry
	// **失败隔离 + 标注**（读面契约，2026-12-04；与 `/api/files` 的 partial 同口径）：
	// 逐卷遍历时某卷读不到（Abs 失败 / WalkDir 出错）此前是**静默跳过**——响应仍 200 且
	// 无任何标记 ⇒ 用户以为「回收站里只有这些」（可能误以为已彻底删干净，或找不到要恢复的
	// 文件）。回收站是「还剩什么」的唯一视图，漏卷必须说出来。
	failed := s.collectTrash(roots, &out)
	if out == nil {
		out = []Entry{} // 契约同 /api/files：空集合是 `[]`，不是 `null`
	}
	resp := map[string]any{"entries": out}
	if len(failed) > 0 {
		resp["partial"] = true
		resp["failed_volumes"] = failed
	}
	httpjson.Send(w, http.StatusOK, resp)
}

// collectTrash 逐卷收集回收站条目，返回**读不到的卷名**（失败隔离：不影响其它卷）。
func (s *Service) collectTrash(roots []files.TrashVolumeRoot, out *[]Entry) []string {
	return collectTrashWith(roots, out, filepath.WalkDir, s.walkEntries)
}

// collectTrashWith 是 collectTrash 的实现，遍历函数与回调工厂经参数注入。
//
// 为什么参数化 walk：失败分支（权限/IO 导致 WalkDir 中止）在真实文件系统上难以确定性
// 制造，注入后可用「返回错误的 walk」精确验证「保留已收集条目 + 报出卷名」两条判据
// （禁全局可变 seam，见 AGENTS.md 测试注入纪律）。
func collectTrashWith(
	roots []files.TrashVolumeRoot,
	out *[]Entry,
	walk func(string, fs.WalkDirFunc) error,
	makeEntries func(trashAbs, volumeName string, out *[]Entry) fs.WalkDirFunc,
) (failed []string) {
	for _, vr := range roots {
		trashAbs, ok := vr.Root.Abs("trash")
		if !ok {
			failed = append(failed, vr.Volume)
			continue
		}
		if werr := walk(trashAbs, makeEntries(trashAbs, vr.Volume, out)); werr != nil {
			// 该卷遍历中止（权限/IO）：已收集的条目保留，但卷名必须报上去。
			failed = append(failed, vr.Volume)
		}
	}
	return failed
}

// walkEntries 是 ListHandler 的 WalkDir 回调（S107 拆分降 gocognit）：收集
// 主文件条目（跳过 meta sidecar 与目录），TrashRel 含分层路径、Name 解码原 rel。
func (s *Service) walkEntries(trashAbs, volumeName string, out *[]Entry) fs.WalkDirFunc {
	return func(absPath string, d os.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(trashAbs, absPath)
		if rerr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		idx := strings.LastIndex(rel, files.TrashDeletedSuffix())
		if idx < 0 {
			return nil
		}
		// 跳过 meta sidecar 条目（软删随迁的服务端内部文件）：只看**条目 basename**
		// 是否以 `files.TrashMetaMarker()` 结尾（主文件条目的 basename 是 base64，不含 `.`；
		// 不能用 Contains 扫整段路径，否则目录名含 `.meta` 的真实条目会被隐藏）。
		if strings.HasSuffix(rel[:idx], files.TrashMetaMarker()) {
			return nil
		}
		*out = append(*out, Entry{
			TrashRel: "trash/" + rel,
			Name:     files.UnflattenTrashRel(rel[:idx]),
			Volume:   volumeName,
		})
		return nil
	}
}

// RestoreHandler 恢复回收站条目。
func (s *Service) RestoreHandler(w http.ResponseWriter, r *http.Request) {
	if s.files() == nil {
		httpjson.Send(w, http.StatusServiceUnavailable, response{Success: false, Message: "文件服务未装配"})
		return
	}
	s.trashEntryOp(w, r, s.files().RestoreTrashIn, "已恢复", "恢复失败", "恢复回收站条目失败")
}

func (s *Service) PurgeHandler(w http.ResponseWriter, r *http.Request) {
	if s.files() == nil {
		httpjson.Send(w, http.StatusServiceUnavailable, response{Success: false, Message: "文件服务未装配"})
		return
	}
	s.trashEntryOp(w, r, s.files().PurgeTrashEntry, "已彻底删除", "删除失败", "彻底删除回收站条目失败")
}

// trashEntryOp 是回收站「单条目操作」handler 的**唯一实现**（restore / purge 共用）。
//
// 收敛理由（2026-12-05，dupl 检出）：两个 handler 此前是**同构的 20 行**——参数校验 → 调领域
// 方法 → HTTPError 透传 → 非 HTTPError 留痕 + 500 → 成功文案。差异只有「调哪个方法 / 三处文案」
// ⇒ 抽成本函数，新增操作（如「按规则批量恢复」）只需一行。
//
// op 的签名与 restic 的领域方法一致：(ctx, owner, volume, file) → error。
func (s *Service) trashEntryOp(w http.ResponseWriter, r *http.Request,
	op func(ctx context.Context, owner, volume, file string) error,
	okMsg, failMsg, logMsg string) {
	file := r.URL.Query().Get("file")
	if file == "" {
		httpjson.Send(w, http.StatusBadRequest, response{Success: false, Message: "file 不能为空"})
		return
	}
	volume := r.URL.Query().Get("volume")
	if err := op(r.Context(), s.owner(r), volume, file); err != nil {
		if he, ok := err.(*files.HTTPError); ok {
			httpjson.Send(w, he.Status, response{Success: false, Message: he.Message})
			return
		}
		// 非 HTTPError 的真实失败必须留痕（此前只回通用文案 ⇒ 排查无线索；多卷跨卷定位后
		// 更易出现「某个卷上不可预期的错误」，需可诊断）。
		s.logger().Error(logMsg, "file", file, "volume", volume, "error", err.Error())
		httpjson.Send(w, http.StatusInternalServerError, response{Success: false, Message: failMsg})
		return
	}
	httpjson.Send(w, http.StatusOK, response{Success: true, Message: okMsg})
}

// EmptyHandler 清空回收站。
func (s *Service) EmptyHandler(w http.ResponseWriter, r *http.Request) {
	if s.files() == nil {
		httpjson.Send(w, http.StatusServiceUnavailable, response{Success: false, Message: "文件服务未装配"})
		return
	}
	// volume=<卷> ⇒ 只清该卷；all=1 ⇒ 清全部卷；二者皆无 ⇒ 只清默认卷（既有语义，零回归）。
	volumeName := r.URL.Query().Get("volume")
	all := r.URL.Query().Get("all") == "1"
	if volumeName != "" && all {
		httpjson.Send(w, http.StatusBadRequest, response{Success: false, Message: "volume 与 all=1 不能同时指定"})
		return
	}
	removed, err := s.files().EmptyTrashIn(r.Context(), s.owner(r), volumeName, all)
	if err != nil {
		if he, ok := err.(*files.HTTPError); ok {
			httpjson.Send(w, he.Status, response{Success: false, Message: he.Message})
			return
		}
		httpjson.Send(w, http.StatusInternalServerError, response{Success: false, Message: "清空失败"})
		return
	}
	// 说真话：删除 0 条时不得声称「已清空」——用户无从判断是「本来就没有」还是「清了但没生效」。
	msg := fmt.Sprintf("已清空 %d 个条目", removed)
	if removed == 0 {
		msg = "回收站本来就是空的"
	}
	if all && removed > 0 {
		msg = fmt.Sprintf("全部卷回收站已清空（%d 个条目）", removed)
	} else if volumeName != "" && removed > 0 {
		msg = fmt.Sprintf("该卷回收站已清空（%d 个条目）", removed)
	}
	httpjson.Send(w, http.StatusOK, EmptyResponse{Success: true, Message: msg, Removed: removed})
}

// EmptyResponse 是「清空回收站」的响应：除成功与文案外，给出**本次真正删除的条目数**
// （机器可判定；0 = 回收站本来就是空的，此时文案不得声称「已清空」）。
type EmptyResponse struct {
	Success bool   `json:"success"`
	Message string `json:"message"`
	Removed int    `json:"removed"`
}

var _ = filepath.Join

// response 是本域的通用回包体（与服务端 `UploadResponse` 字段同名同义）。
//
// 为什么自带一份而不用装配层的：`pkg/server` 是本包的**上层**，引用它即违反 R6
// （server 作用域包不得 import 装配根）。HTTP 契约只取决于 JSON 字段，与 Go 类型无关。
type response struct {
	Success bool   `json:"success"`
	Message string `json:"message"`
}

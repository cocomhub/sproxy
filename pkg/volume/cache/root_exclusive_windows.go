// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// ensureRootDir 创建（不存在时）缓存盘根，并把 DACL 收紧为**仅服务账号可写**，随后校验。
//
// 为什么必须收紧而不是只校验：盘根通常位于用户临时目录之类路径下，那里的
// `Authenticated Users:(OI)(CI)(IO)(M)` 是**可继承** ACE——新建目录继承后同为可写，
// 只校验会把 sproxy 自己刚建的缓存目录判成不可用（缓存静默关闭）。因此建目录后显式写入
// 受保护 DACL（`PROTECTED_DACL` 阻断继承），只授予当前进程令牌用户与 SYSTEM 完全控制。
//
// 读路径在 Windows 走 `Lstat → Open`（存在「检查后换成链接」的窗口，最坏读到根内另一份
// 缓存文件、不越根）；独占 DACL 移除该窗口的利用前提（不可信主体能写盘根）。父目录的
// 可写性不在此校验，部署前提见 docs/config.md。
func ensureRootDir(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		// 记下本次将新建的祖先链（含叶子），MkdirAll 后自上而下逐个收紧：否则 MkdirAll
		// 顺带建的父目录仍沿用卷默认 ACL（可写），与「盘根及其父目录必须独占」矛盾——
		// 未授权写者可在下次启动前整体替换盘根/预置 junction。
		created := missingAncestors(path)
		if mkErr := os.MkdirAll(path, 0o700); mkErr != nil {
			return fmt.Errorf("cache: 创建盘根目录 %q: %w", path, mkErr)
		}
		for _, dir := range created {
			if tightErr := tightenRootDACL(dir); tightErr != nil {
				return tightErr
			}
		}
	}
	if info != nil && !info.IsDir() {
		return fmt.Errorf("cache: 盘根 %q 不是目录", path)
	}
	return validateRootExclusive(path)
}

// missingAncestors 返回 path 及其祖先中**尚不存在**的目录（按从高到低排列）。
//
// 调用方在 MkdirAll 之前取快照，MkdirAll 之后逐个收紧——只处理本次新建的目录，不修改
// 运维预先建好的祖先 ACL（其独占性是部署前提，见 docs/config.md）。
func missingAncestors(path string) []string {
	var missing []string
	for cur := path; ; cur = filepath.Dir(cur) {
		if _, err := os.Stat(cur); err == nil {
			break
		}
		missing = append(missing, cur)
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
	}
	// 反转成「高 → 低」，保证父目录先收紧、再在其下建/收紧子目录。
	for i, j := 0, len(missing)-1; i < j; i, j = i+1, j-1 {
		missing[i], missing[j] = missing[j], missing[i]
	}
	return missing
}

// tightenRootDACL 把盘根 DACL 替换为「当前用户 + SYSTEM 完全控制」并阻断继承。
//
// **运维警示**：DACL 绑定的是「创建时的服务账号 SID」。更换运行账号后，旧的自建缓存根
// 对新账号不再可写（OpenRoot 失败 ⇒ 该盘降级为无缓存并 Warn）。换账号时请删除并重建缓存
// 根（或按 docs/config.md 手工收紧 ACL）。
func tightenRootDACL(path string) error {
	tu, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return fmt.Errorf("cache: 读取服务账号 SID: %w", err)
	}
	system, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err != nil {
		return fmt.Errorf("cache: 构造 SYSTEM SID: %w", err)
	}
	entries := make([]windows.EXPLICIT_ACCESS, 0, 2)
	for _, sid := range []*windows.SID{tu.User.Sid, system} {
		entries = append(entries, windows.EXPLICIT_ACCESS{
			AccessPermissions: windows.GENERIC_ALL,
			AccessMode:        windows.GRANT_ACCESS,
			Inheritance:       windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT,
			Trustee: windows.TRUSTEE{
				TrusteeForm:  windows.TRUSTEE_IS_SID,
				TrusteeType:  windows.TRUSTEE_IS_USER,
				TrusteeValue: windows.TrusteeValueFromSID(sid),
			},
		})
	}
	acl, err := windows.ACLFromEntries(entries, nil)
	if err != nil {
		return fmt.Errorf("cache: 构造盘根 %q 的 DACL: %w", path, err)
	}
	// PROTECTED_DACL 让新 DACL 不再继承父目录 ACE（否则父目录上「Authenticated Users 可写」
	// 的可继承权限会重新出现在本目录）。
	err = windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil, nil, acl, nil)
	if err != nil {
		return fmt.Errorf("cache: 收紧盘根 %q 的 DACL: %w", path, err)
	}
	return nil
}

// validateRootExclusive 校验缓存盘根**只允许服务账号/系统/管理员写**（启动期强校验）。
//
// 判据（正向语义）：DACL 中**没有任何 allow ACE** 向「宽派主体」授予写类访问即通过。
// 宽派主体集合 = World / Builtin Users / Authenticated Users / INTERACTIVE / LOCAL /
// 各域的 Domain Users 与 Domain Computers（按 SID 形态识别，不依赖本机域可用）——这些
// 都是「非服务账号的特权集合」，其中任一可写就等于 TOCTOU 窗口对第三方开放。
//
// 局限（已在 docs/config.md 登记）：本校验识别的是**常见宽派用户主体**，不覆盖
// 自定义域组（RID>1000）、AppContainer（`S-1-15-2-*`）与 capability（`S-1-15-3-*`）——
// 这些 SID 的写授权会被放行（若改成「所有 allow-write ACE 只允许当前账号/SYSTEM/
// Administrators」会对运维预建的合法 ACL 造成大面积误伤，故不采用）；也不枚举 deny ACE
// 的覆盖关系、不校验（预存在的）父目录。部署前提是「盘根及其父目录由服务账号独占」。
func validateRootExclusive(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("cache: 校验盘根 %q: %w", path, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("cache: 盘根 %q 不是目录", path)
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("cache: 读取盘根 %q 的 DACL: %w", path, err)
	}
	// **NULL DACL 的唯一拦截点是下面的 `dacl == nil`**：实测 x/sys v0.48.0 下
	// `sd.DACL()` 对无 DACL 的对象返回 `(nil, false, nil)`（present=true 是不准确的直觉，
	// 实际既无 err、dacl 也是 nil；删掉该分支会直接 nil deref panic）。err 分支只覆盖
	// 「DACL 存在但不可解析」的异常。
	dacl, _, err := sd.DACL()
	if err != nil {
		return fmt.Errorf("cache: 盘根 %q 的 DACL 段缺失或不可解析（NULL DACL 由空指针分支单独拦截；"+
			"请把盘根 ACL 收紧为仅服务账号可写，升级前已存在的目录需手工调整）: %w", path, err)
	}
	if dacl == nil {
		return fmt.Errorf("cache: 盘根 %q 的 DACL 为空（等价 Everyone 完全控制），拒绝使用", path)
	}
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if gerr := windows.GetAce(dacl, i, &ace); gerr != nil {
			continue // 非 allow ACE（deny/audit 等）：本校验只看显式授权
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			continue
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		if !isWideSID(sid) {
			continue
		}
		if uint32(ace.Mask)&windowsWriteMask() != 0 {
			return fmt.Errorf("cache: 盘根 %q 的 ACL 向非独占主体 %s 授予写权限，拒绝使用（"+
				"请把盘根 ACL 收紧为仅服务账号可写；升级前已存在的目录需手工调整）", path, sid.String())
		}
	}
	return nil
}

// isWideSID 报告 sid 是否属于「非服务账号的宽派主体」（见 validateRootExclusive 的集合）。
func isWideSID(sid *windows.SID) bool {
	for _, t := range []windows.WELL_KNOWN_SID_TYPE{
		windows.WinWorldSid, windows.WinBuiltinUsersSid, windows.WinAuthenticatedUserSid,
	} {
		if known, cerr := windows.CreateWellKnownSid(t); cerr == nil && sid.Equals(known) {
			return true
		}
	}
	// INTERACTIVE(S-1-5-4) / LOCAL(S-1-2-0) / Authenticated Users(S-1-5-11) 的字符串形态
	// 兜底（CreateWellKnownSid 不覆盖 INTERACTIVE）；任意域的 Domain Users
	// (S-1-5-21-<domain>-513) 与 Domain Computers (-515) 同样按字符串形态识别，不依赖本机
	// 域可用。用字符串而非 `IdentifierAuthority()/SubAuthority()`：ACE 内的 SID 指针指向
	// ACL 缓冲区内部，`-race` 下 checkptr 会对该子结构指针运算报错（实测
	// "checkptr: pointer arithmetic result points to invalid allocation"）。
	s := sid.String()
	switch s {
	case "S-1-5-4", "S-1-2-0", "S-1-5-11":
		return true
	}
	if len(s) > len("S-1-5-21-") && s[:len("S-1-5-21-")] == "S-1-5-21-" {
		if strings.HasSuffix(s, "-513") || strings.HasSuffix(s, "-515") {
			return true
		}
	}
	return false
}

// windowsWriteMask 返回「写类」访问位集合（含泛化写、数据/属性写、改 DACL/属主、删除）。
func windowsWriteMask() uint32 {
	return windows.GENERIC_WRITE | windows.GENERIC_ALL |
		windows.FILE_WRITE_DATA | windows.FILE_APPEND_DATA | windows.FILE_WRITE_EA |
		windows.FILE_WRITE_ATTRIBUTES | windows.WRITE_DAC | windows.WRITE_OWNER | windows.DELETE
}

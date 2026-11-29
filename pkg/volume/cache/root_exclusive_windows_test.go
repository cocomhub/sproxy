// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache

// root_exclusive_windows_test.go 覆盖 Windows 独占校验的**正向自建目录**与**拒绝分支**
// （安全门禁必须有确定性测试）：目录属主拥有隐式 WRITE_DAC，可给自己的临时目录设
// Everyone 写 / NULL DACL，因此拒绝路径可以在无管理员权限下构造。

import (
	"path/filepath"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// TestEnsureRootDir_CreatesExclusiveRoot 锁定 Important-1：sproxy 自己新建的盘根必须通过
// 独占校验——建目录后要写入**受保护** DACL（阻断父目录的可继承 ACE），而不是被继承的
// 「Authenticated Users 可写」误伤成不可用。
func TestEnsureRootDir_CreatesExclusiveRoot(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "cache-disk")
	if err := ensureRootDir(path); err != nil {
		t.Fatalf("自建盘根必须通过独占校验：%v", err)
	}
	if err := validateRootExclusive(path); err != nil {
		t.Fatalf("二次校验应通过：%v", err)
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatalf("GetNamedSecurityInfo: %v", err)
	}
	control, _, cerr := sd.Control()
	if cerr != nil {
		t.Fatalf("Control: %v", cerr)
	}
	if control&windows.SE_DACL_PROTECTED == 0 {
		t.Fatal("自建盘根的 DACL 必须为 protected（阻断父目录可继承 ACE）")
	}
	dacl, _, derr := sd.DACL()
	if derr != nil || dacl == nil {
		t.Fatalf("DACL = (%v, %v)", dacl, derr)
	}
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if gerr := windows.GetAce(dacl, i, &ace); gerr != nil {
			continue
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			continue
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		if isWideSID(sid) && uint32(ace.Mask)&windowsWriteMask() != 0 {
			t.Fatalf("自建盘根 DACL 仍向宽派主体 %s 授予写权限", sid.String())
		}
	}
}

// TestEnsureRootDir_BlocksWideInheritance 直接复现 Important-1 的自伤场景：父目录带
// 「Everyone 可继承写」，sproxy 新建的子目录必须因 protected DACL 而不继承它并通过校验。
func TestEnsureRootDir_BlocksWideInheritance(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	if err := grantEveryoneInheritable(base); err != nil {
		t.Fatalf("grantEveryoneInheritable: %v", err)
	}
	path := filepath.Join(base, "cache-disk")
	if err := ensureRootDir(path); err != nil {
		t.Fatalf("继承来的 Everyone 可写不得让自建盘根不可用：%v", err)
	}
}

// TestEnsureRootDir_TightensNewAncestors 锁定 Important-B：MkdirAll 顺带新建的**祖先**
// 也必须收紧（否则未授权写者可替换盘根），而已存在的祖先保持运维设定不动。
func TestEnsureRootDir_TightensNewAncestors(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	// base 带「Everyone 可继承写」：若不收紧新建的祖先，它们会继承该可写 ACE 并被校验
	// 判为不可用（这正是未授权写者可替换盘根的入口）。
	if err := grantEveryoneInheritable(base); err != nil {
		t.Fatalf("grantEveryoneInheritable: %v", err)
	}
	// base 下多级尚不存在的路径 ⇒ 本次会新建两级祖先 + 盘根。
	path := filepath.Join(base, "a", "b", "disk")
	if err := ensureRootDir(path); err != nil {
		t.Fatalf("ensureRootDir: %v", err)
	}
	for _, dir := range []string{filepath.Join(base, "a"), filepath.Join(base, "a", "b"), path} {
		if verr := validateRootExclusive(dir); verr != nil {
			t.Fatalf("新建的祖先/盘根 %q 必须独占：%v", dir, verr)
		}
	}
	// 对照：预先存在的 base 未被收紧（仍继承 Everyone 可写）——只处理本次新建的目录。
	if verr := validateRootExclusive(base); verr == nil {
		t.Fatal("预先存在的祖先不应被修改（运维设定保持）")
	}
}

// grantEveryoneInheritable 给目录设置「Everyone (OI)(CI) 完全控制」（可继承）。
func grantEveryoneInheritable(dir string) error {
	world, err := windows.CreateWellKnownSid(windows.WinWorldSid)
	if err != nil {
		return err
	}
	acl, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{{
		AccessPermissions: windows.GENERIC_ALL,
		AccessMode:        windows.GRANT_ACCESS,
		Inheritance:       windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT,
		Trustee: windows.TRUSTEE{
			TrusteeForm:  windows.TRUSTEE_IS_SID,
			TrusteeType:  windows.TRUSTEE_IS_WELL_KNOWN_GROUP,
			TrusteeValue: windows.TrusteeValueFromSID(world),
		},
	}}, nil)
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION, nil, nil, acl, nil)
}

// TestValidateRootExclusive_RejectsEveryoneWrite 「Everyone 可写」的既有目录必须被拒绝。
func TestValidateRootExclusive_RejectsEveryoneWrite(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	world, err := windows.CreateWellKnownSid(windows.WinWorldSid)
	if err != nil {
		t.Fatalf("WinWorldSid: %v", err)
	}
	acl, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{{
		AccessPermissions: windows.GENERIC_ALL,
		AccessMode:        windows.GRANT_ACCESS,
		Inheritance:       windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT,
		Trustee: windows.TRUSTEE{
			TrusteeForm:  windows.TRUSTEE_IS_SID,
			TrusteeType:  windows.TRUSTEE_IS_WELL_KNOWN_GROUP,
			TrusteeValue: windows.TrusteeValueFromSID(world),
		},
	}}, nil)
	if err != nil {
		t.Fatalf("ACLFromEntries: %v", err)
	}
	if serr := windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION, nil, nil, acl, nil); serr != nil {
		t.Fatalf("SetNamedSecurityInfo: %v", serr)
	}
	t.Cleanup(func() { _ = tightenRootDACL(dir) })
	verr := validateRootExclusive(dir)
	if verr == nil {
		t.Fatal("Everyone 可写的盘根必须被拒绝")
	}
	// 断言走的是「宽派写 ACE」分支（而非 NULL DACL 分支），避免两条拒绝用例语义重叠。
	if !strings.Contains(verr.Error(), "授予写权限") {
		t.Fatalf("应命中宽派写 ACE 分支：%v", verr)
	}
}

// TestValidateRootExclusive_RejectsNullDACL NULL DACL（等价 Everyone 完全控制）必须被拒绝。
func TestValidateRootExclusive_RejectsNullDACL(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if serr := windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION, nil, nil, nil, nil); serr != nil {
		t.Fatalf("Set NULL DACL: %v", serr)
	}
	t.Cleanup(func() { _ = tightenRootDACL(dir) })
	verr := validateRootExclusive(dir)
	if verr == nil {
		t.Fatal("NULL DACL 的盘根必须被拒绝")
	}
	// NULL DACL 由 `dacl == nil` 分支拦截（实测 sd.DACL() 返回 (nil, _, nil)）。
	if !strings.Contains(verr.Error(), "DACL 为空") {
		t.Fatalf("应命中 NULL DACL 分支：%v", verr)
	}
}

// TestValidateRootExclusive_AcceptsUserTempDir 默认用户临时目录应通过独占校验。
func TestValidateRootExclusive_AcceptsUserTempDir(t *testing.T) {
	t.Parallel()
	if verr := validateRootExclusive(t.TempDir()); verr != nil {
		t.Fatalf("默认用户临时目录应通过独占校验：%v", verr)
	}
}

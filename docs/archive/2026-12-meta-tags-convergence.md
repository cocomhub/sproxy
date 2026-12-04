# meta / tags 能力收敛与一致性修复（2026-12）

> 归档性质：本文件汇总一轮集中治理（11 个 PR）的**设计结论与踩坑经验**，供后续维护者当背景知识。
> 操作过程（分支/rebase/CI 轮询）不入档。

## 一、治理主线：三个"分叉点"

### 1. meta blob 上传：同一语义有两条实现

`secretdata` 有两个上传入口：

| 入口 | 延迟校验是否生效 |
| --- | --- |
| `uploadBlob`（内存直传） | ❌ 只满足 `DeferVerify`，缺"暂存路径"这半个双断言 |
| `uploadBlobStagedDeferred`（暂存 + `DeferVerify`） | ✅ |

`putDeferredIfRequested` 的生效条件是**双断言**：`UploadHints.DeferVerify` **且** ctx 带暂存路径。
百度新目录树远端可见性延迟 **5–10 分钟** ⇒ 内存直传的即时 ETag 复核必然拿到空值 ⇒ 重试 3 次 ⇒ 500
（`上传后内容复核不匹配超过 3 次（远端 ETag=）`）。

**收敛过程**（4 个 PR）：
1. 打标路径 `UpdateMetaExtra` 改走暂存（它是 2026-12 新增路径，选错了入口）。
2. `PutHints.DeferVerify` **从"定义了从未被读取"变成真正生效**（复核点直接判定），
   并把 hint 精确限定在 meta blob 上（数据 blob 的内容一致性红线不放宽）。
3. 容器 dir meta（`createContainerLocked`）收敛；顺带修掉**副作用分叉**：
   `uploadBlobStagedDeferred` 不写 metacache 而 `uploadBlob` 会写 ⇒ 换入口就静默丢缓存。
4. 剩余 2 处 file meta 收敛 ⇒ **R68 登记表清空**（secretdata 内已无 meta 直传点）。

**门禁 R68**：`secretdata_meta_upload_gate_test.go` 扫描"函数体含 `uploadBlob(...)` + meta 产出调用
（`EncryptMetaJSON|encryptMetaBlob|dirMetaNameFor`）"，未登记即红；带扫描面下限防门禁空转。
**判据必须是函数级**——行内正则（`metaName|metaBlob`）可被变量命名绕过
（实证：`createContainerLocked` 写的是 dir meta，变量却叫 `blob`）。

### 2. 标签归属：五种操作语义必须同时成立

| 操作 | 标签语义 | 理由 |
| --- | --- | --- |
| copy 到新 rel | 继承源标签 | 内容来自源 |
| 跨卷 move 同 rel | 保持 | 标签是 owner 级、rel 未变 |
| move 到新 rel | 迁移 | 源清、目标有 |
| **覆盖写**（同路径换内容） | **保留** | 标签属**文件本身**，不属某次内容版本 |
| **force 复制**（源覆盖目标） | **目标被源替换** | 目标旧标签属被替换掉的**那个文件** |

**已修缺陷**：`inheritOldExtra` 只继承 `Extra` 而漏了 `Tags`，而 `fm.Tags` 仅由 `UpdateMetaTags`
设置、写路径从不设置 ⇒ **覆盖写（版本恢复 / 重传 / S3 / DAV）后标签恒丢**。

### 3. 并发语义：锁外 IO 的窗口

`UpdateMetaExtra` 在**锁外**上传 meta blob（窗口长），与全程持锁的 `rename` / `delete` 交错时：

| 场景 | 修复前 | 修复后 |
| --- | --- | --- |
| 并发打标同一文件 | 后到者 500 | 有界重试（24 次 × 退避封顶 64ms），不丢更新 |
| 打标 × rename/delete | 500「标签保存失败」 | **404「文件不存在」** |
| 并发 rename 同目标 | 全程持锁 ⇒ 安全 | 不变 |

**判据**：条目被移走时用**标准哨兵** `fs.ErrNotExist`（`syncpkg.IsNotExist`）表达，
不要为"不存在"再造项目私有哨兵（那是能力重复）。

## 二、孤儿 blob：为什么会有，以及本仓已有的正确姿势

### 产生路径
`rename` / 覆盖写 / `UpdateMetaExtra` 都遵循「**先写新，再删旧**」（崩溃窗口只会多一份，绝不会两份都没）。
但"删旧"是 best-effort ⇒ 失败即留孤儿。`secretdata` 内有 **14 处** `_ = s.inner.Delete(...)` 静默丢弃错误。

### 已有机制（只覆盖了目录 meta）
`KindDirMetaCleanupFailed`（`dir_meta_cleanup_failed`）：注释写明「**可自动重试**」，
生产者在 `rename_move.go` 的 `reportStorageIssue(...)`，执行器在 `issues_executors.go`，
周期任务 5 分钟（`RegisterIssuesRetryTask`）。

### 结论（用户裁定 2026-12-04）
> **删除失败应该登记 issue 后续重试，而不是留孤儿等可选 GC 上收。**

`GCInterval` 默认 0（禁用）且注释自承「可选维护工具，正确性不依赖 GC」⇒ 孤儿**不导致功能错误**，
但只要没人配 `gc_interval`，孤儿就永久累积（远程卷尤甚：占用网盘配额）。

**正确姿势**：把 14 处静默丢弃改为「失败（且非 `ErrNotExist`）⇒ 登记可重试事项」，
复用 `KindDirMetaCleanupFailed` 的既有模式（新增 `KindBlobCleanupFailed` + 执行器删指定 blob）。

## 三、方法论（每条都有实证）

1. **fake 掩盖真 bug**：`pkg/files` 的标签夹具把 tags 存在独立 map，覆盖写根本不经过它
   ⇒ 缺陷被掩盖（我第一版测试因此假绿）。**夹具必须在被测层的真实执行路径上**。
2. **单测注册函数 ≠ 接线生效**：把 `routes.go` 的周期任务注册点注释掉，
   「注册成功」「间隔合理」两测试**依然全绿**，只有源码扫描式接线测试能抓。
3. **"发现异常" ≠ "发现缺陷"**：staging 残留（`tempclean` 已有）、缓存失效（内容寻址不需要）、
   锁外 IO（`Flush` 有 rev 校验）、23 处"错误吞噬"（文案已表达语义）、51 个结构体字段（全接线）
   —— 验证下来**全是设计正确**。
4. **变异必须命中**：不红的测试等于没写；变异后代码必须能编译（否则编译失败不算命中）。

## 四、遗留

- **零字节文件**：`shardseal.validateMeta` 拒绝零分块（`meta 无分块`），而 `pkg/files/meta.Validate`
  允许「Size==0 零分块」⇒ 两层口径不一致。完整支持需改写/读/加载三处加密核心，风险高于收益；
  当前保持 **fail-fast + 准确哨兵**（`ErrEmptyFileUnsupported`）。
- **远程卷 GC**：建议配置 `gc_interval`，配合上述「删除失败记 issue」后，孤儿问题才算真正闭环。

<!--
Copyright 2026 The Cocomhub Authors. All rights reserved.
SPDX-License-Identifier: Apache-2.0
-->

# Changelog

本文件遵循 [Keep a Changelog](https://keepachangelog.com/zh-CN/1.1.0/) 风格。
版本号遵循 [SemVer 2.0.0](https://semver.org/lang/zh-CN/)。

> 变更类型：`Added` 新增 / `Changed` 变更 / `Deprecated` 弃用 / `Removed` 移除 /
> `Fixed` 修复 / `Security` 安全。0.1.0–0.11.0 的版本 tag 按提交时间线回溯建立，
> 每个版本对应的提交范围见文末链接。

## [0.34.0](https://github.com/cocomhub/sproxy/compare/v0.33.0...v0.34.0) (2027-01-02)


### Added

* **mcp:** 扩充分享/同步/重复文件工具至 13 个 ([#2994](https://github.com/cocomhub/sproxy/issues/2994)) ([0f866f7](https://github.com/cocomhub/sproxy/commit/0f866f78267268658a18b6d1f48d955fd1f51cfa))
* **mcp:** 新增 events_watch 短时订阅文件事件工具 ([#2999](https://github.com/cocomhub/sproxy/issues/2999)) ([1619c9f](https://github.com/cocomhub/sproxy/commit/1619c9f17ea21e11de72002264ddb5074caa85e6))
* **sclient:** 新增 dedup 子命令查询重复文件报告 ([#2985](https://github.com/cocomhub/sproxy/issues/2985)) ([dc7e34a](https://github.com/cocomhub/sproxy/commit/dc7e34ab90fc456250c777f488b6f87527004a0a))


### Fixed

* **auditview:** 审计列表 limit 非负整数语义（0 返回空页，非法 400） ([#2998](https://github.com/cocomhub/sproxy/issues/2998)) ([72b1c25](https://github.com/cocomhub/sproxy/commit/72b1c25a4e664e74420269ab008c87ce417ea63d))
* **cloudtasks:** 任务/组恢复请求体严格解析（空体允许，畸形/未知字段/尾随 400） ([#2987](https://github.com/cocomhub/sproxy/issues/2987)) ([9c32149](https://github.com/cocomhub/sproxy/commit/9c32149739d000df460f9190cbe8cfe057bdc1cc))
* **cloudtasks:** 归档名归一把 Windows 反斜杠也视为分隔符（跨平台一致） ([#2983](https://github.com/cocomhub/sproxy/issues/2983)) ([b324711](https://github.com/cocomhub/sproxy/commit/b324711fc5aaf34ab8b2173a4321f77f14cd0614))
* **credentials:** renew 请求体限长并拒绝尾随内容（历史字段仍忽略） ([#2997](https://github.com/cocomhub/sproxy/issues/2997)) ([1232c73](https://github.com/cocomhub/sproxy/commit/1232c73b635a9e402d3b59bdf9dd20bd574fa07e))
* **dav:** WebDAV LOCK 按 owner/卷共享锁系统，跨请求生效 ([#2989](https://github.com/cocomhub/sproxy/issues/2989)) ([1fa14e5](https://github.com/cocomhub/sproxy/commit/1fa14e59b533be4a6db3d127f3cf11949e8249c8))
* **issues:** nil *API 的 Snapshot/audit 不再 panic；覆盖率 93.3%→96.4% ([#2986](https://github.com/cocomhub/sproxy/issues/2986)) ([de0667c](https://github.com/cocomhub/sproxy/commit/de0667cfce424d4db8f53c9dc7ed6ba1affd1280))
* **mcp:** SSE 异步工具调用使用会话 context，拒绝超大请求体 ([#2996](https://github.com/cocomhub/sproxy/issues/2996)) ([4035450](https://github.com/cocomhub/sproxy/commit/40354501fd43fbb4dbec35be69da18a72199fa89))
* **ops:** /api/stats 管理员角色优先于 actor（SproxySig admin 仍见全局聚合） ([#2995](https://github.com/cocomhub/sproxy/issues/2995)) ([f705cd8](https://github.com/cocomhub/sproxy/commit/f705cd8d12f4950efb73737ffd6b4474ebf1e87d))
* **s3:** ListObjects 不支持的 encoding-type 显式 400（不再回显假编码） ([#2992](https://github.com/cocomhub/sproxy/issues/2992)) ([8a02704](https://github.com/cocomhub/sproxy/commit/8a0270489cf2f08d5c389a1701a0d072f260a949))
* **s3:** ListObjects 显式 max-keys=0 返回空页（不再回落默认 1000） ([#2981](https://github.com/cocomhub/sproxy/issues/2981)) ([62a8de3](https://github.com/cocomhub/sproxy/commit/62a8de30625eb7bdaa86ef2085a7e350e9bafa55))
* **volumecache:** 单卷缓存状态读面补卷 ACL（防越权读他人私有卷统计） ([#2991](https://github.com/cocomhub/sproxy/issues/2991)) ([74a0c6b](https://github.com/cocomhub/sproxy/commit/74a0c6b1b477f8bf4f5ad2aedc341d52e0a9badb))


### Changed

* **authn:** 补 OwnerVisible 三态与会话管理 TTL/KeyLen/密钥回落（覆盖率 79.7%→89.1%）（[#2988](https://github.com/cocomhub/sproxy/issues/2988)） ([8f28993](https://github.com/cocomhub/sproxy/commit/8f28993ccc7ed4c2ef26218e875ffc4f70271b3c))
* **config:** 补明文暴露判定/池生效值/斜杠路径/变量展开边界；覆盖率 93.7%→94.9% ([#2980](https://github.com/cocomhub/sproxy/issues/2980)) ([f4ab7a0](https://github.com/cocomhub/sproxy/commit/f4ab7a0de2b0b45a5236c46df359f93f761c3dcf))
* **meta:** 补 WrapReader/单块 meta/Validate 与序列化拒绝分支（覆盖率 80.0%→88.2%）（[#2993](https://github.com/cocomhub/sproxy/issues/2993)） ([3e4312a](https://github.com/cocomhub/sproxy/commit/3e4312ae7dbe8b3a47e5313fe9bf449da7d4bbc6))
* **storage:** 补加密卷块大小/逻辑尺寸/封印错误/变更观察者等边界（覆盖率 79.7%→85.9%）（[#2982](https://github.com/cocomhub/sproxy/issues/2982)） ([1a53600](https://github.com/cocomhub/sproxy/commit/1a536003d0769116d94faeca25129f265d0a2900))
* **volumeexport:** 补 retryOverwrite/导入权限/导出辅助分支；覆盖率 92.4%→94.7% ([#2990](https://github.com/cocomhub/sproxy/issues/2990)) ([455e622](https://github.com/cocomhub/sproxy/commit/455e622d00ee020fed4d31c2da2956c02ba608eb))

## [0.33.0](https://github.com/cocomhub/sproxy/compare/v0.32.0...v0.33.0) (2027-01-02)


### Added

* **backup:** create 增加 --verify 创建后自检归档 ([#2927](https://github.com/cocomhub/sproxy/issues/2927)) ([6ca93bd](https://github.com/cocomhub/sproxy/commit/6ca93bd450d95c198c7094ea17a7bd46f931bd01))
* **backup:** create 输出 plan 告警（外部文件排除/缺失等） ([#2892](https://github.com/cocomhub/sproxy/issues/2892)) ([96b1c13](https://github.com/cocomhub/sproxy/commit/96b1c1364869e1e0c13017dbc786471b81868dbd))
* **backup:** meta profile 输出权威布局清单并锁定保留桶覆盖 ([#2747](https://github.com/cocomhub/sproxy/issues/2747)) ([dbf0bd9](https://github.com/cocomhub/sproxy/commit/dbf0bd9f517f36ccffeed6356ed2eb6826973404))
* **backup:** restore plan/apply 支持 --target-base 自动目标映射 ([#2802](https://github.com/cocomhub/sproxy/issues/2802)) ([33791da](https://github.com/cocomhub/sproxy/commit/33791da778ebdbeab289f9946d0a92a238f5a852))
* **backup:** verify 报告补齐 archive sha256/大小/source_os/created_at ([#2978](https://github.com/cocomhub/sproxy/issues/2978)) ([8ece620](https://github.com/cocomhub/sproxy/commit/8ece62092d3ca7425f2adcd4922308c635404721))
* **backup:** verify 支持 --progress（逐条目与大文件字节进度） ([#2909](https://github.com/cocomhub/sproxy/issues/2909)) ([2d99a8e](https://github.com/cocomhub/sproxy/commit/2d99a8e1c2efddd3fe501267f9c718847fa6eaad))
* **backup:** 动态 UI 缓存池外部盘纳入 full 备份与待上传扫描 ([#2800](https://github.com/cocomhub/sproxy/issues/2800)) ([5868915](https://github.com/cocomhub/sproxy/commit/586891572e68532d4e75a6b9cd18c714ca9183d8))
* **backup:** 备份/恢复支持 --progress 节流进度输出 ([#2897](https://github.com/cocomhub/sproxy/issues/2897)) ([fc825b1](https://github.com/cocomhub/sproxy/commit/fc825b1288b326853a259d594591c0d6ed46c0f4))
* **backup:** 外部文件收集告警未纳入项并锁定已存在目标边界 ([#2767](https://github.com/cocomhub/sproxy/issues/2767)) ([119cfef](https://github.com/cocomhub/sproxy/commit/119cfef81898942a1345f1db1ba10ba293b6ac36))
* **backup:** 大文件复制期间按 8MiB 步长输出字节进度 ([#2904](https://github.com/cocomhub/sproxy/issues/2904)) ([08c9ee1](https://github.com/cocomhub/sproxy/commit/08c9ee19566937b2d1a8d9fb3d05ee25ce110f23))
* **backup:** 恢复 --portable-config 保留路径模板并生成 paths-out ([#2810](https://github.com/cocomhub/sproxy/issues/2810)) ([2221714](https://github.com/cocomhub/sproxy/commit/22217147fd7cba668c1ec02ce09fd99cac3ec3c4))
* **backup:** 恢复支持 --target-os 跨平台预检（含 macOS 冲突/长度/setuid） ([#2807](https://github.com/cocomhub/sproxy/issues/2807)) ([587a210](https://github.com/cocomhub/sproxy/commit/587a210631d908e00c42fe0f2c02a9dde9e0bc08))
* **backup:** 恢复计划增加挂载卷/空间/祖先目录预检 ([#2817](https://github.com/cocomhub/sproxy/issues/2817)) ([4d5e216](https://github.com/cocomhub/sproxy/commit/4d5e216af4ac626a34263c4292765bf4ff8a2898))
* **backup:** 支持显式纳入外部文件并改写恢复配置 ([#2724](https://github.com/cocomhub/sproxy/issues/2724)) ([a5d611a](https://github.com/cocomhub/sproxy/commit/a5d611add49237e88ca5437f1b01554f7f8dd662))
* **backup:** 新增 --cache-scope full/pending/config 缓存迁移范围 ([#2815](https://github.com/cocomhub/sproxy/issues/2815)) ([5873729](https://github.com/cocomhub/sproxy/commit/587372940f806b824049f506d2923192aa7ba862))
* **backup:** 离线备份恢复事务与配置迁移 ([#2674](https://github.com/cocomhub/sproxy/issues/2674)) ([aaf4e76](https://github.com/cocomhub/sproxy/commit/aaf4e7691bf905c602090d7d09a1e376c591f0fa))
* **backup:** 输出备份/校验/恢复摘要统计（条目类型/字节/归档体积） ([#2861](https://github.com/cocomhub/sproxy/issues/2861)) ([a45f3aa](https://github.com/cocomhub/sproxy/commit/a45f3aadebb79eba2212006bb2d037a2f6fb7024))
* **cli:** `--skip-existing` 跳过时提示「meta/tags 未应用到远端」 ([#2567](https://github.com/cocomhub/sproxy/issues/2567)) ([d7c0f4b](https://github.com/cocomhub/sproxy/commit/d7c0f4b32a0f164fe898da896b28ae1a94843f41))
* **cli:** backup plan 对齐外部文件清单并限制归档规模 ([#2733](https://github.com/cocomhub/sproxy/issues/2733)) ([6d6b317](https://github.com/cocomhub/sproxy/commit/6d6b317e5050f5d27a069949a440b61638da6730))
* **cli:** backup/restore --json 失败输出结构化错误 ([#2781](https://github.com/cocomhub/sproxy/issues/2781)) ([83bdab5](https://github.com/cocomhub/sproxy/commit/83bdab5079c6cb85c1ae0e8399f8ec250289ba7f))
* **cli:** 清单条目支持可选 `size` ⇒ `--manifest` 也能 `--skip-existing` ([#2559](https://github.com/cocomhub/sproxy/issues/2559)) ([06471bd](https://github.com/cocomhub/sproxy/commit/06471bd316bd50f591904180e9bbcbe46f07a0ad))
* **config:** 支持 base_dir 与受限路径变量解析 ([#2799](https://github.com/cocomhub/sproxy/issues/2799)) ([4afe8d2](https://github.com/cocomhub/sproxy/commit/4afe8d244ac4377195d798b8b371ee8a08853c4e))
* **restore:** apply 报告展示 pinned archive sha256 ([#2973](https://github.com/cocomhub/sproxy/issues/2973)) ([8360e0f](https://github.com/cocomhub/sproxy/commit/8360e0f3787c07f256045892064f4e632e50fff8))
* **restore:** apply 报告输出 paths_out 并在写入失败时说明已恢复 ([#2937](https://github.com/cocomhub/sproxy/issues/2937)) ([950fd58](https://github.com/cocomhub/sproxy/commit/950fd582b3fac1b5a412197d75bf706a4aa65c50))
* **restore:** CLI ApplyRestoreWithPlan 复用预校验 plan，提取期单次摘要校验 ([#2923](https://github.com/cocomhub/sproxy/issues/2923)) ([e2bd6fa](https://github.com/cocomhub/sproxy/commit/e2bd6fae2c063b1a9722994abdf6ee753122eb86))
* **restore:** plan 预检 config-out/journal/paths-out 父目录可写性（POSIX） ([#2953](https://github.com/cocomhub/sproxy/issues/2953)) ([40493da](https://github.com/cocomhub/sproxy/commit/40493da31072561e121d0de227005d6daf351cee))
* **restore:** plan 预检目标父目录可写性（POSIX） ([#2948](https://github.com/cocomhub/sproxy/issues/2948)) ([02ddefb](https://github.com/cocomhub/sproxy/commit/02ddefb9fd4c2133715adbb712b44f9d8fec6b9d))
* **restore:** recover 增加 --dry-run 只读预演 journal 回滚 ([#2890](https://github.com/cocomhub/sproxy/issues/2890)) ([d35a488](https://github.com/cocomhub/sproxy/commit/d35a488558fd82e7467e9b7eb6f2c81f3a537f90))
* **restore:** restore plan 输出摘要统计（JSON stats + 文本统计行） ([#2913](https://github.com/cocomhub/sproxy/issues/2913)) ([5e1fca9](https://github.com/cocomhub/sproxy/commit/5e1fca9ccf06b1903bc1fc79b538e6dcf8e5e9f1))
* **restore:** restore plan/apply 校验阶段接入 --progress 进度 ([#2918](https://github.com/cocomhub/sproxy/issues/2918)) ([7639464](https://github.com/cocomhub/sproxy/commit/76394640de464a47ee68074d0275bc8e74aee815))
* **restore:** 支持 --pre-restore-keep 保留最新 N 份旧目标备份 ([#2866](https://github.com/cocomhub/sproxy/issues/2866)) ([aaacf1a](https://github.com/cocomhub/sproxy/commit/aaacf1af58fd36b7d74273cc314e1986886e5fc7))
* **s3:** DeleteObjects 校验 Content-MD5 ([#2600](https://github.com/cocomhub/sproxy/issues/2600)) ([8f3c95c](https://github.com/cocomhub/sproxy/commit/8f3c95c00e4d1d81cf71cec13f15d4ff54896ba3))
* **s3:** PutObject/UploadPart 校验 Content-MD5 ([#2599](https://github.com/cocomhub/sproxy/issues/2599)) ([937343e](https://github.com/cocomhub/sproxy/commit/937343e70c6f5a77c28b42677e1788e90f5b85c1))
* **server:** AI 域 5 个 HTTP 端点归域 pkg/server/ai（Phase 6 P6-3）（[#2717](https://github.com/cocomhub/sproxy/issues/2717)） ([b11b484](https://github.com/cocomhub/sproxy/commit/b11b48411e079956e531345ed7261bd4624b3801))
* **server:** 下载族三个薄适配归域 fileops（Phase 6 P6-3j）（[#2768](https://github.com/cocomhub/sproxy/issues/2768)） ([bfc437b](https://github.com/cocomhub/sproxy/commit/bfc437b912e6590b73458e6d2511c7ce85c946cd))
* **server:** 公开探针与基础端点归域 pkg/server/health（Phase 6 P6-3k）（[#2774](https://github.com/cocomhub/sproxy/issues/2774)） ([dfbaaa9](https://github.com/cocomhub/sproxy/commit/dfbaaa9e1473c6e4d71590031ef9320d012125ba))
* **server:** 存储统计 GET /api/stats 归域 pkg/server/ops（Phase 6 P6-3h）（[#2749](https://github.com/cocomhub/sproxy/issues/2749)） ([ebc6b27](https://github.com/cocomhub/sproxy/commit/ebc6b27caa01dd7e5d6154706faf73e9d6acae5c))
* **server:** 审计读面 HTTP 3 端点归域 pkg/server/auditview（Phase 6 P6-3g）（[#2741](https://github.com/cocomhub/sproxy/issues/2741)） ([029d869](https://github.com/cocomhub/sproxy/commit/029d869acb6d605b34d730e4e3644aab83593abe))
* **server:** 归档打包 HTTP 面归域 pkg/server/archive（Phase 6 P6-3i）（[#2758](https://github.com/cocomhub/sproxy/issues/2758)） ([1b848ea](https://github.com/cocomhub/sproxy/commit/1b848eaa3098e17d97b049aa711d377e6b8c6121))
* **server:** 用户卷启动异步恢复与扫描断点续扫 ([#2560](https://github.com/cocomhub/sproxy/issues/2560)) ([33f25c3](https://github.com/cocomhub/sproxy/commit/33f25c3b2e29635aca40c960771944b3a1d27d99))
* **server:** 用户卷支持后台异步创建与扫描中提示 ([#2557](https://github.com/cocomhub/sproxy/issues/2557)) ([e73a355](https://github.com/cocomhub/sproxy/commit/e73a355104c82ac3490223af2606f74873916d56))
* **server:** 目录用量统计 GET /api/du 归域 pkg/server/ops（Phase 6 P6-3d）（[#2725](https://github.com/cocomhub/sproxy/issues/2725)） ([b2469df](https://github.com/cocomhub/sproxy/commit/b2469df85fc5823698b1d53929e225aef52afccc))
* **server:** 计量报告 GET /api/usage/report 归域 pkg/server/ops（Phase 6 P6-3e）（[#2729](https://github.com/cocomhub/sproxy/issues/2729)） ([8a4aa41](https://github.com/cocomhub/sproxy/commit/8a4aa4162ed6f8327950f168fc510cc7f69c3e4b))
* **server:** 跨卷配额视图归域 pkg/server/ops（Phase 6 P6-3c）（[#2723](https://github.com/cocomhub/sproxy/issues/2723)） ([131603f](https://github.com/cocomhub/sproxy/commit/131603f058b0a91108fe9317051c039d04f0f3bb))
* **server:** 运行时配置 GET/PUT /api/config 归域 pkg/server/configview（Phase 6 P6-3l）（[#2782](https://github.com/cocomhub/sproxy/issues/2782)） ([534c5f2](https://github.com/cocomhub/sproxy/commit/534c5f201fe246b3030a1a5a5838fa37dbd91715))
* **server:** 重复文件报告 GET /api/dedup/report 归域 pkg/server/dedupview（Phase 6 P6-3f）（[#2734](https://github.com/cocomhub/sproxy/issues/2734)） ([0747d0a](https://github.com/cocomhub/sproxy/commit/0747d0a26761138e3dca70edc14818f54b5559d8))
* **share:** 响应补 Last-Modified 并支持 If-Range ([#2611](https://github.com/cocomhub/sproxy/issues/2611)) ([7d5f466](https://github.com/cocomhub/sproxy/commit/7d5f4664685825c2ffb82679bf920e522dd1d293))
* **web:** 文件页 URL 指定卷与 preview 深链 ([#2554](https://github.com/cocomhub/sproxy/issues/2554)) ([55874c9](https://github.com/cocomhub/sproxy/commit/55874c9ffb8aa079c27e02ad92f2acf068dde91e))
* **web:** 预览头部增加复制链接按钮 ([#2556](https://github.com/cocomhub/sproxy/issues/2556)) ([1de655f](https://github.com/cocomhub/sproxy/commit/1de655f9a7324d3d16a03bf25ee468928598d363))
* **web:** 预览打开/关闭同步 URL 的 preview 参数 ([#2555](https://github.com/cocomhub/sproxy/issues/2555)) ([a432ca1](https://github.com/cocomhub/sproxy/commit/a432ca13e0d95653486d9f85a8fae8f750a3e71b))


### Fixed

* **ai:** /api/ai/quota 跨 owner 查询按 Principal.Role 判定 admin ([#2877](https://github.com/cocomhub/sproxy/issues/2877)) ([8213560](https://github.com/cocomhub/sproxy/commit/8213560ed3372b1c8b1aa04ae7f038883a467135))
* **ai:** AI 洞察端点缓存未注入时跳过缓存避免 nil panic；覆盖率 84.0%→97.8% ([#2925](https://github.com/cocomhub/sproxy/issues/2925)) ([c4f1f23](https://github.com/cocomhub/sproxy/commit/c4f1f233439e90cf7b4cfb5c0d8e8c4580e15138))
* **ai:** AI 端点 owner 统一归一 anonymous（与 privacy/清除同口径） ([#2882](https://github.com/cocomhub/sproxy/issues/2882)) ([b596958](https://github.com/cocomhub/sproxy/commit/b596958619626162b6a476806516d92a3e00c18d))
* **archive:** 加密卷单文件归档上限按明文大小判定（修密文开销致误拒） ([#2650](https://github.com/cocomhub/sproxy/issues/2650)) ([1f9dec0](https://github.com/cocomhub/sproxy/commit/1f9dec087f436253f8e208c331a5447f9fd7891a))
* **archive:** 加密多文件归档响应文件名补 .aes 后缀 ([#2838](https://github.com/cocomhub/sproxy/issues/2838)) ([7f29e17](https://github.com/cocomhub/sproxy/commit/7f29e17ffaeec2bdbad4e420697feb8d39d02b0c))
* **archive:** 归档请求体严格解析并读至 EOF 校验 ([#2756](https://github.com/cocomhub/sproxy/issues/2756)) ([e4fa4ab](https://github.com/cocomhub/sproxy/commit/e4fa4abe3fd29b2d6a34e94ea41d6ee4f1294f9a))
* **archive:** 目录归档子文件内容写入失败必须中止（不再吞错写残缺 tar） ([#2688](https://github.com/cocomhub/sproxy/issues/2688)) ([8a0e870](https://github.com/cocomhub/sproxy/commit/8a0e870214fe7d56255f33706ca3ad2da6848d07))
* **auditview:** 冷段区间读短读/错误返回 500（不先写 200+Content-Length） ([#2979](https://github.com/cocomhub/sproxy/issues/2979)) ([ca99578](https://github.com/cocomhub/sproxy/commit/ca9957889a4a3fc49113084d28c7850104611ec4))
* **audit:** 冷段区间空区间不再输出倒置 Content-Range/整段字节 ([#2619](https://github.com/cocomhub/sproxy/issues/2619)) ([99f3b6b](https://github.com/cocomhub/sproxy/commit/99f3b6b433b970df836f08e02e1470b6523c88b7))
* **audit:** 扫描审计作用域重开与无进度不写冗余 WAL + 坏检查点测试 ([#2575](https://github.com/cocomhub/sproxy/issues/2575)) ([7636bb6](https://github.com/cocomhub/sproxy/commit/7636bb694307c895b7f5ce531f866119c7bd8294))
* **backends:** 已配置卷直传登记在文件服务未装配时 nil 指针 panic；覆盖率 76.9%→87.3% ([#2816](https://github.com/cocomhub/sproxy/issues/2816)) ([f765a53](https://github.com/cocomhub/sproxy/commit/f765a53cc1161927c5b1ae1c08d7de0ba0128627))
* **backup:** journal 记录 archive sha256，补自检失败回滚与一致性边界文档 ([#2934](https://github.com/cocomhub/sproxy/issues/2934)) ([4e6b0f6](https://github.com/cocomhub/sproxy/commit/4e6b0f6a2da2cfbdbd42bf82ee07e8a2a643ae87))
* **backup:** manifest 临时文件使用唯一键，修复并发备份竞态 ([#2635](https://github.com/cocomhub/sproxy/issues/2635)) ([45ee290](https://github.com/cocomhub/sproxy/commit/45ee290c7a81846e93e92db7fb68060d4fcc8b2a))
* **backup:** portable 恢复将 base 内外置文件路径相对化 ([#2842](https://github.com/cocomhub/sproxy/issues/2842)) ([d86d6af](https://github.com/cocomhub/sproxy/commit/d86d6af85d923b389893e3f572db1c755d1d0930))
* **backupview:** 严格校验备份请求体并拒绝非法 exclude glob ([#2681](https://github.com/cocomhub/sproxy/issues/2681)) ([4eebeb9](https://github.com/cocomhub/sproxy/commit/4eebeb92ad204ecae07d26ab1b9157a7a4c14329))
* **backup:** 加固跨平台路径变量维护与 portable 恢复 ([#2833](https://github.com/cocomhub/sproxy/issues/2833)) ([7eca766](https://github.com/cocomhub/sproxy/commit/7eca7667a4b38e3f91fdd5c930fdacf2fd0bb666))
* **backup:** 加密密钥权限过宽错误提示 chmod 600 并补跨平台说明 ([#2876](https://github.com/cocomhub/sproxy/issues/2876)) ([14fb385](https://github.com/cocomhub/sproxy/commit/14fb385a7ed096bf91378a09616e46edd0c6bdee))
* **backup:** 增量命中 manifest 后复核目标存在与 size ([#2629](https://github.com/cocomhub/sproxy/issues/2629)) ([5ee7945](https://github.com/cocomhub/sproxy/commit/5ee7945551195fb8552ce36a0f5a0b5525b04ccb))
* **backup:** 备份失败路径 nil logger 解引用 panic；覆盖率 75.8%→92.4% ([#2864](https://github.com/cocomhub/sproxy/issues/2864)) ([04fa5c7](https://github.com/cocomhub/sproxy/commit/04fa5c755d5d7d77ac0ec595ffb6cbaa96d0cbfb))
* **backup:** 失败恢复清理空父目录并加固恢复边界 ([#2676](https://github.com/cocomhub/sproxy/issues/2676)) ([897dd15](https://github.com/cocomhub/sproxy/commit/897dd158f6b91670481ab5496500cf1474944c76))
* **backup:** 恢复改写动态 UI 缓存池与用户卷 extra 路径 ([#2797](https://github.com/cocomhub/sproxy/issues/2797)) ([45177ae](https://github.com/cocomhub/sproxy/commit/45177ae5cd28fb0bbe004554466bb942e437c016))
* **backup:** 恢复路径变量/base_dir 配置时展开旧路径并重写 ([#2803](https://github.com/cocomhub/sproxy/issues/2803)) ([f7302a2](https://github.com/cocomhub/sproxy/commit/f7302a2a71bff547726ecc74639280a16e306abe))
* **backup:** 恢复配置补写 root 内路径与 pikpak/repair 外部路径 ([#2796](https://github.com/cocomhub/sproxy/issues/2796)) ([9592708](https://github.com/cocomhub/sproxy/commit/9592708762438db037959d5e2119b30d920c96ce))
* **backup:** 支持 Windows/Linux/macOS 跨系统备份恢复路径重写 ([#2837](https://github.com/cocomhub/sproxy/issues/2837)) ([a7e2866](https://github.com/cocomhub/sproxy/commit/a7e28667395c362f37d155dcf5854b9688675250))
* **backup:** 标准化跨平台归档条目类型与链接目标语义 ([#2847](https://github.com/cocomhub/sproxy/issues/2847)) ([7951151](https://github.com/cocomhub/sproxy/commit/7951151f974c44df9a2eb29ff169bd8bf5e1c2c9))
* **backup:** 补全外部文件依赖清单 ([#2682](https://github.com/cocomhub/sproxy/issues/2682)) ([fcaa6ab](https://github.com/cocomhub/sproxy/commit/fcaa6abd6bea1fd71afc5019161cdab2b983de7c))
* **backup:** 覆盖写只按净增量预留且向内层传逻辑长度 ([#2696](https://github.com/cocomhub/sproxy/issues/2696)) ([1dd04df](https://github.com/cocomhub/sproxy/commit/1dd04dfe7c4b6d9067de1f8b6d418e1bdc80d4ee))
* **backup:** 识别并拒绝 Windows junction/reparse point，补硬链接失败提示 ([#2855](https://github.com/cocomhub/sproxy/issues/2855)) ([126a491](https://github.com/cocomhub/sproxy/commit/126a491dcabd817654b317e03b8bd17f7a451021))
* **backup:** 跨平台归一化 Windows 权限位并告警可执行位丢失 ([#2852](https://github.com/cocomhub/sproxy/issues/2852)) ([5df63d4](https://github.com/cocomhub/sproxy/commit/5df63d44670b4a3a12cfe7d1b5228a7dc4077992))
* **cache:** file 网格显式 basis 非法时 400（不再静默回落默认 4MiB） ([#2675](https://github.com/cocomhub/sproxy/issues/2675)) ([3a473eb](https://github.com/cocomhub/sproxy/commit/3a473eb1005a6e3af4ce3a74ff97c706a3964f7b))
* **cache:** 创建缓存池拒绝负 TTL 参数 ([#2615](https://github.com/cocomhub/sproxy/issues/2615)) ([cb7cdb0](https://github.com/cocomhub/sproxy/commit/cb7cdb0178334846408523725f1eaa864fbc4414))
* **cache:** 删除卷清除运行期缓存池绑定（不再阻塞删池/同名继承旧绑定） ([#2653](https://github.com/cocomhub/sproxy/issues/2653)) ([9bfe987](https://github.com/cocomhub/sproxy/commit/9bfe98764db8e52ea0875e87c41308cd52138daa))
* **cache:** 单条缓存删除同时匹配 volume，避免误删其它卷同 path 条目 ([#2651](https://github.com/cocomhub/sproxy/issues/2651)) ([3f0cbc2](https://github.com/cocomhub/sproxy/commit/3f0cbc214111a600adfc2e0c7f842b2a3f62a1c3))
* **cache:** 无认证读取缓存设置按 anonymous owner 与 PUT 对齐键空间 ([#2686](https://github.com/cocomhub/sproxy/issues/2686)) ([b71651a](https://github.com/cocomhub/sproxy/commit/b71651a0306d1e71fb40e42fdf544fc7524794e8))
* **cache:** 淘汰时间片预算可能在切片开头就耗尽 ⇒ 整轮 EvictTo 中途中止 ([#2712](https://github.com/cocomhub/sproxy/issues/2712)) ([da5bb81](https://github.com/cocomhub/sproxy/commit/da5bb8101dd48ffed1b9fb386a8b416f0e6742c6))
* **cache:** 清空缓存请求体严格解析并读至 EOF 校验哈希 ([#2705](https://github.com/cocomhub/sproxy/issues/2705)) ([a0dd74f](https://github.com/cocomhub/sproxy/commit/a0dd74f22932c8bf446a317126baeb2f9c0e8022))
* **cache:** 缓存分页参数显式校验（非法 limit/offset 400 不再静默回落） ([#2818](https://github.com/cocomhub/sproxy/issues/2818)) ([48add90](https://github.com/cocomhub/sproxy/commit/48add9092c9f5d1156dec670cef7d5d5c355d2c8))
* **cache:** 缓存池创建请求体严格解析并读至 EOF 完成哈希校验 ([#2698](https://github.com/cocomhub/sproxy/issues/2698)) ([1c68701](https://github.com/cocomhub/sproxy/commit/1c68701cd51631028393c5aa103bb21da6eddc9c))
* **cache:** 缓存池绑定更新与设置 CAS 回滚串行化且恢复实际旧绑定 ([#2666](https://github.com/cocomhub/sproxy/issues/2666)) ([302a75c](https://github.com/cocomhub/sproxy/commit/302a75cee23043760ca57cea31e2621503f06402))
* **capacity:** LedgerCounter.Capacity 的 nil 接收者解引用 panic；覆盖率 82.6%→88.5% ([#2896](https://github.com/cocomhub/sproxy/issues/2896)) ([621230b](https://github.com/cocomhub/sproxy/commit/621230bb5066bf79e8cda546a6f054a8ddaadf96))
* **chunkrepair:** repair-chunks 请求体严格解析并读至 EOF 校验 ([#2710](https://github.com/cocomhub/sproxy/issues/2710)) ([c9bc291](https://github.com/cocomhub/sproxy/commit/c9bc291ea8f7bfffa17e65b2d1166d05eae9093f))
* **chunkrepair:** 修复目标路径拒绝父段/内部保留前缀 ([#2792](https://github.com/cocomhub/sproxy/issues/2792)) ([d38fbbb](https://github.com/cocomhub/sproxy/commit/d38fbbbe5bf965900591db18fdfaaa2073fd5f85))
* **cli,client:** 上传下载收敛审查修补（删误提交残留 + 前缀/404/ctx 一致性） ([#2598](https://github.com/cocomhub/sproxy/issues/2598)) ([9abcc5a](https://github.com/cocomhub/sproxy/commit/9abcc5a65676b2d3c9ff9ac02c18bfbcd079da1c))
* **cli,client:** 单文件下载指向远端目录时提示「用 -r」（原报 404 文件不存在） ([#2596](https://github.com/cocomhub/sproxy/issues/2596)) ([0d49aa9](https://github.com/cocomhub/sproxy/commit/0d49aa9f782d07a01f55a279887d2a8d68d42160))
* **cli:** 「远端是目录」提示对 Stat 404 的卷也生效（改用 List 兜底） ([#2597](https://github.com/cocomhub/sproxy/issues/2597)) ([71abc49](https://github.com/cocomhub/sproxy/commit/71abc49d7f9aa9caade0479f47ed4de4dd484c24))
* **cli:** `--jobs` 显式取值必须 &gt;= 1（0/-1 此前静默按串行跑） ([#2589](https://github.com/cocomhub/sproxy/issues/2589)) ([a078a70](https://github.com/cocomhub/sproxy/commit/a078a701b98b3b872325e5c48ca86ac69e303a1e))
* **cli:** `--skip-existing` 命中时不再先打印「上传失败」噪声 ([#2569](https://github.com/cocomhub/sproxy/issues/2569)) ([e0d1ca4](https://github.com/cocomhub/sproxy/commit/e0d1ca4abae035db9bd5c71f9a1139a5e32339ce))
* **cli:** `download -r` 指向单文件时提示「去掉 -r」（原误报「目录为空或不存在」） ([#2580](https://github.com/cocomhub/sproxy/issues/2580)) ([06889e1](https://github.com/cocomhub/sproxy/commit/06889e124b8bd0b7157dfea6d75482b0b9361a5c))
* **cli:** `download -r` 缺本地目录参数时报错并指路 ([#2588](https://github.com/cocomhub/sproxy/issues/2588)) ([83a0a4c](https://github.com/cocomhub/sproxy/commit/83a0a4cc0b1fd6cb011f1899d965d9245d8837ed))
* **cli:** `upload-direct` 完成提示输出了字面 `\n`（转义写成了双反斜杠） ([#2587](https://github.com/cocomhub/sproxy/issues/2587)) ([bc989b1](https://github.com/cocomhub/sproxy/commit/bc989b18f5e3ab2fc9d19acdcebc62d19e2d1f99))
* **cli:** cloud list 校验分页/刷新参数并让 --watch 透传 --offset/--limit ([#2636](https://github.com/cocomhub/sproxy/issues/2636)) ([f145c97](https://github.com/cocomhub/sproxy/commit/f145c973ab761702ccfa0944438283dc6944e696))
* **cli:** cloud 下载三个入口拒绝 --concurrency 负数（不再静默变不限制） ([#2683](https://github.com/cocomhub/sproxy/issues/2683)) ([6dc4763](https://github.com/cocomhub/sproxy/commit/6dc47634ce16fd06c43c42b26567f5ac0dc35aa8))
* **cli:** config migrate 就地更新保留符号链接并补复杂 YAML 测试 ([#2753](https://github.com/cocomhub/sproxy/issues/2753)) ([40eafa3](https://github.com/cocomhub/sproxy/commit/40eafa3a1fa84689b86de82ede754217715739f7))
* **client:** share list 自动翻页取全量（不再静默漏 &gt;200 条分享） ([#2628](https://github.com/cocomhub/sproxy/issues/2628)) ([9d62e0b](https://github.com/cocomhub/sproxy/commit/9d62e0b90a508b5538b271a988d66db4799fb1b9))
* **cli:** ls / cloud-download-group list / issues 拒绝负数分页参数（不再静默忽略） ([#2638](https://github.com/cocomhub/sproxy/issues/2638)) ([5961649](https://github.com/cocomhub/sproxy/commit/59616495f864bdbca623933b3036e78ca7baa67a))
* **cli:** restore apply 固定计划阶段摘要防 sidecar 同换 ([#2692](https://github.com/cocomhub/sproxy/issues/2692)) ([bce74ba](https://github.com/cocomhub/sproxy/commit/bce74babbb901ef37ea1aa2d2754b085bab11ab4))
* **cli:** share create 卷 URI/相对路径解析（修 `vault:/x` 恒 400「文件名不合法」） ([#2613](https://github.com/cocomhub/sproxy/issues/2613)) ([d13dcc0](https://github.com/cocomhub/sproxy/commit/d13dcc094cc2f40ac7b07f3aba6a838f89b0fdd9))
* **cli:** share create 拒绝非法 --ttl / 负数 --max-downloads（不再静默回落） ([#2616](https://github.com/cocomhub/sproxy/issues/2616)) ([d559634](https://github.com/cocomhub/sproxy/commit/d55963453c0328d075b8b7d93be97078fd4af6be))
* **cli:** tree --depth 负数显式报错（不再静默当 0 不限深度） ([#2679](https://github.com/cocomhub/sproxy/issues/2679)) ([217663a](https://github.com/cocomhub/sproxy/commit/217663a3f1b3811620ddf00aaafc66e50b5c2f85))
* **cli:** 下载落点预检补两处（尾分隔符输出 + `-r` 输出是文件） ([#2574](https://github.com/cocomhub/sproxy/issues/2574)) ([154682a](https://github.com/cocomhub/sproxy/commit/154682ab95b3b52f839e06c5e2d9c68b8d4cf0c8))
* **cli:** 分块参数（`--chunk-size`/`--concurrency`）拒绝负数 ([#2592](https://github.com/cocomhub/sproxy/issues/2592)) ([d24c111](https://github.com/cocomhub/sproxy/commit/d24c111c73213e4bc2359e674b9ca485014ddeb5))
* **cli:** 区间下载 `--json` 契约（stdout 输出 stats JSON；无 output 时显式拒绝） ([#2585](https://github.com/cocomhub/sproxy/issues/2585)) ([d423586](https://github.com/cocomhub/sproxy/commit/d423586f98a81f575295235426e1fd2195f7f76e))
* **cli:** 单文件 `--skip-existing --with-meta` 跳过时不写侧车 ([#2563](https://github.com/cocomhub/sproxy/issues/2563)) ([39c9d56](https://github.com/cocomhub/sproxy/commit/39c9d56e3c3532ab05665f4d6bd5f00d82d66844))
* **cli:** 单文件下载输出是目录时**下载前**报错（不再下完才 rename 失败） ([#2573](https://github.com/cocomhub/sproxy/issues/2573)) ([15d37cf](https://github.com/cocomhub/sproxy/commit/15d37cfc17e40dfd823e2b68594eabde64c2eb6f))
* **cli:** 备份归档与 sidecar 成对提交并拒绝旧 sidecar ([#2701](https://github.com/cocomhub/sproxy/issues/2701)) ([ac7829a](https://github.com/cocomhub/sproxy/commit/ac7829aa7f3f0d57f3cafb40e6bcc2452c2919c7))
* **cli:** 备份归档提交阶段原子拒绝覆盖同名输出 ([#2695](https://github.com/cocomhub/sproxy/issues/2695)) ([11a3cca](https://github.com/cocomhub/sproxy/commit/11a3cca01029ad4bd2966e1a5cdede95e9d2905d))
* **cli:** 批量下载（`-r` / `--manifest`）使用命令 context（此前用 Background） ([#2594](https://github.com/cocomhub/sproxy/issues/2594)) ([ef54a31](https://github.com/cocomhub/sproxy/commit/ef54a3173c5fe8f3019a0f6ce56109dbdb0be8bb))
* **cli:** 拒绝同时给位置参数 `<output>` 与 `--output`（后者静默覆盖前者） ([#2602](https://github.com/cocomhub/sproxy/issues/2602)) ([0b3b487](https://github.com/cocomhub/sproxy/commit/0b3b4879e2fd8ce6c7511d56346fe4f2d8d55423))
* **cli:** 显式 `--jobs 1` 不再反向提示「可用 --jobs 4」+ U/D 内 ctx 统一走 cmdContext ([#2604](https://github.com/cocomhub/sproxy/issues/2604)) ([d2eb014](https://github.com/cocomhub/sproxy/commit/d2eb014b701f2f4da472f649435dbd08b47917b9))
* **cli:** 清单 `--skip-existing` 的 size 预检提前到建目录之前 ([#2566](https://github.com/cocomhub/sproxy/issues/2566)) ([d95d61b](https://github.com/cocomhub/sproxy/commit/d95d61b99d27e637159a1d823d7465ea7cc7bc1c))
* **cli:** 清单 `size: 0` 被当成「缺省」（空文件永远不被跳过） ([#2561](https://github.com/cocomhub/sproxy/issues/2561)) ([e3faf45](https://github.com/cocomhub/sproxy/commit/e3faf4543b0ca93d27f3a6489d9b54eef75dd064))
* **cli:** 清单全跳过时输出「无需下载」（与 `-r` 对称）+ 文档补 size 不核对远端 ([#2601](https://github.com/cocomhub/sproxy/issues/2601)) ([2681d92](https://github.com/cocomhub/sproxy/commit/2681d922a2bf5055174410f2b8f00dcc08c891fe))
* **cli:** 省略 `output` 时下游**全链路**用解析后的落点（解密/stats/chunked） ([#2584](https://github.com/cocomhub/sproxy/issues/2584)) ([3e06602](https://github.com/cocomhub/sproxy/commit/3e06602d19de829adc1a215677b5794e48a93de8))
* **cli:** 省略 `output` 时打印空落点、`--with-meta` 侧车写到 `.spxmeta.json` ([#2581](https://github.com/cocomhub/sproxy/issues/2581)) ([2f9f26c](https://github.com/cocomhub/sproxy/commit/2f9f26c0003ff94573b4e35f14da5770ade46506))
* **cli:** 链式 cloud-download 透传 --expect-checksum/--fallback-url 且非法 --meta-extra 报错 ([#2646](https://github.com/cocomhub/sproxy/issues/2646)) ([879c500](https://github.com/cocomhub/sproxy/commit/879c50069612756b13fe30fb84f30eed2708241d))
* **cloud:** fallback_urls 走 SSRF/清洗校验并归一为完整源列表（修自动换源失效/SSRF 绕过） ([#2644](https://github.com/cocomhub/sproxy/issues/2644)) ([1e3a2bf](https://github.com/cocomhub/sproxy/commit/1e3a2bf08d0fbafb69aa425f56879526208cc9ef))
* **cloudtasks:** Audit 未注入时默认空实现避免端点 panic；覆盖率 89.6%→95.0% ([#2946](https://github.com/cocomhub/sproxy/issues/2946)) ([15db9ec](https://github.com/cocomhub/sproxy/commit/15db9ec67fd6859d0fefdcde5c93d0af59a54a96))
* **cloudtasks:** retry 请求体严格解析并拒绝负数 limit ([#2745](https://github.com/cocomhub/sproxy/issues/2745)) ([3f22a2f](https://github.com/cocomhub/sproxy/commit/3f22a2ffed59eb26f4716b222fd1ba6f2575d141))
* **cloudtasks:** 云任务列表非法 min_size/max_size 返回 400 ([#2845](https://github.com/cocomhub/sproxy/issues/2845)) ([2e42dcf](https://github.com/cocomhub/sproxy/commit/2e42dcf01cad2e40d1c2e30433e9d8de1e203f79))
* **cloudtasks:** 云归档三入口请求体严格解析并读至 EOF 校验 ([#2776](https://github.com/cocomhub/sproxy/issues/2776)) ([030e37e](https://github.com/cocomhub/sproxy/commit/030e37e593cc5161a82ce3313aeca4f388b9f604))
* **cloudtasks:** 任务列表未知 status 过滤值显式 400 ([#2893](https://github.com/cocomhub/sproxy/issues/2893)) ([b8a8aee](https://github.com/cocomhub/sproxy/commit/b8a8aeee86257da4c0eca1648da6253d1949d4d5))
* **cloudtasks:** 任务创建三入口请求体严格解析（单条/批量/组） ([#2760](https://github.com/cocomhub/sproxy/issues/2760)) ([14b002a](https://github.com/cocomhub/sproxy/commit/14b002aeea88f62d8b6c7006ae15e4a2aa25a2c5))
* **cloudtasks:** 任务动作端点请求体严格解析并读至 EOF 哈希校验 ([#2755](https://github.com/cocomhub/sproxy/issues/2755)) ([4e13bd8](https://github.com/cocomhub/sproxy/commit/4e13bd80d2502f63d178569e376fe4c070070bed))
* **cloudtasks:** 任务组列表未知 status 过滤值显式 400 ([#2969](https://github.com/cocomhub/sproxy/issues/2969)) ([f9a1a3f](https://github.com/cocomhub/sproxy/commit/f9a1a3f367571f2708600425d3ae3ceada6496b2))
* **cloudtasks:** 切源时备选 URL 同步叠加 target_file 的 spx_target ([#2699](https://github.com/cocomhub/sproxy/issues/2699)) ([a2d1300](https://github.com/cocomhub/sproxy/commit/a2d1300459302de975b8314ccf8facea79200925))
* **cloudtasks:** 列表 since 缺省使用零值（不再构造 1970 过滤） ([#2672](https://github.com/cocomhub/sproxy/issues/2672)) ([e282c10](https://github.com/cocomhub/sproxy/commit/e282c10812342fadecf8ec75266b0f31dd415bf0))
* **cloudtasks:** 并发归档每请求使用唯一 .part 工作文件 ([#2824](https://github.com/cocomhub/sproxy/issues/2824)) ([d8d3b49](https://github.com/cocomhub/sproxy/commit/d8d3b4914327d31bcd7f71773dcef18ebe1efa8f))
* **cloudtasks:** 归档最终提交改为硬链接 no-clobber（并发冲突必须 409 不得伪成功） ([#2715](https://github.com/cocomhub/sproxy/issues/2715)) ([5e669e1](https://github.com/cocomhub/sproxy/commit/5e669e14dacb840a76b93afad9a2c1503b7ed971))
* **cloudtasks:** 归档打包失败不得删除并发提交的最终归档 ([#2949](https://github.com/cocomhub/sproxy/issues/2949)) ([7a6c99c](https://github.com/cocomhub/sproxy/commit/7a6c99c51e6d192548ff6b3ca6f6b03fe45c68a5))
* **cloudtasks:** 归档源大小按用户可见明文口径（加密 cloud 桶不再用密文高估） ([#2932](https://github.com/cocomhub/sproxy/issues/2932)) ([29799c5](https://github.com/cocomhub/sproxy/commit/29799c52a6688608ebebd0cf9983a5f343281511))
* **cloudtasks:** 归档目标记账对本地加密卷折算物理字节（修少记 C−P） ([#2732](https://github.com/cocomhub/sproxy/issues/2732)) ([e78e45e](https://github.com/cocomhub/sproxy/commit/e78e45e924cb66b3c90cdf8b315967d551da456e))
* **cloudtasks:** 本地归档旁路 checksum 台账剥 owner 前缀（修 list/stat 永远 miss） ([#2711](https://github.com/cocomhub/sproxy/issues/2711)) ([e86b7c5](https://github.com/cocomhub/sproxy/commit/e86b7c5b05549d325cd8c054b3b2356907846c0f))
* **cloudtasks:** 清理陈旧归档工作文件（唯一 .part 遗留） ([#2849](https://github.com/cocomhub/sproxy/issues/2849)) ([5eb4f99](https://github.com/cocomhub/sproxy/commit/5eb4f99f0c88e7dd4ebbaf90f4df83357b219142))
* **cloud:** 未认证回环云任务按 anonymous 租户隔离（不再看成空 owner 管理员） ([#2895](https://github.com/cocomhub/sproxy/issues/2895)) ([4684bd5](https://github.com/cocomhub/sproxy/commit/4684bd5d18a0ae351fba233e42d8aa478bc65a26))
* **cloud:** 重试任务选择按创建时间稳定排序并先排序后截断 limit ([#2694](https://github.com/cocomhub/sproxy/issues/2694)) ([13ed662](https://github.com/cocomhub/sproxy/commit/13ed6628d364b56aedb0a98c5e04da267371ac1d))
* **config:** 配置更新失败不提前应用容量上限副作用 ([#2743](https://github.com/cocomhub/sproxy/issues/2743)) ([71f2a1b](https://github.com/cocomhub/sproxy/commit/71f2a1b0c5ae1680d78b4fbcb7136fdd72e3cb3a))
* **config:** 配置更新请求体严格解析并读至 EOF 校验 ([#2762](https://github.com/cocomhub/sproxy/issues/2762)) ([5d269fd](https://github.com/cocomhub/sproxy/commit/5d269fd87621094d8593d7f4fa11d8b4b4882b89))
* **credentials:** 凭据变更请求体严格解析并读至 EOF 校验 ([#2735](https://github.com/cocomhub/sproxy/issues/2735)) ([ac33a8b](https://github.com/cocomhub/sproxy/commit/ac33a8b200e5bd9c09dd46c491ef224e4a833bb5))
* **dav:** Copy/Link 保留源 meta sidecar，仅目标重链 ([#2641](https://github.com/cocomhub/sproxy/issues/2641)) ([4a9ced1](https://github.com/cocomhub/sproxy/commit/4a9ced154b31253440b41d4fb0ef8ecee2bd8538))
* **dav:** DELETE 文件走统一删除内核，释放配额与台账 ([#2645](https://github.com/cocomhub/sproxy/issues/2645)) ([aca175b](https://github.com/cocomhub/sproxy/commit/aca175b4f36e5a5d13eea83ae261a5b4c22df8dc))
* **dav:** MKCOL/目录 DELETE 走统一目录内核（目录配额/审计/事件） ([#2649](https://github.com/cocomhub/sproxy/issues/2649)) ([de26fa4](https://github.com/cocomhub/sproxy/commit/de26fa40fc690be9743be67f92dd4001d7b32cda))
* **dav:** MOVE 走统一重命名内核（迁移 checksum/标签/版本/配额） ([#2647](https://github.com/cocomhub/sproxy/issues/2647)) ([a3d046d](https://github.com/cocomhub/sproxy/commit/a3d046d1d1da3dd3058430a5ce50e56a2f523cb3))
* **dav:** RegisterMeta 不再对 PrefixFS 双加 user/ 前缀 ([#2784](https://github.com/cocomhub/sproxy/issues/2784)) ([c66cb99](https://github.com/cocomhub/sproxy/commit/c66cb9910ee72fe9434a8478fd62ccb3e2fdf8a9))
* **dav:** 匿名 owner 的 DAV 写/删/改名/目录 op 也走统一内核 ([#2787](https://github.com/cocomhub/sproxy/issues/2787)) ([62a962d](https://github.com/cocomhub/sproxy/commit/62a962dd3b928f0f89c8b56b0bc5ca28c0b37b3f))
* **dav:** 显式 volume 的 PUT 写入所选卷（不再落默认卷） ([#2643](https://github.com/cocomhub/sproxy/issues/2643)) ([5989891](https://github.com/cocomhub/sproxy/commit/598989143f10e129f96c4e9883ddab931be83562))
* **dedup:** 同名用户卷重复文件扫描按 (owner, name) 取外部 FS ([#2825](https://github.com/cocomhub/sproxy/issues/2825)) ([8193a9c](https://github.com/cocomhub/sproxy/commit/8193a9c4e8fcba945bfa9fc8f5db29d8034c4801))
* **download:** 媒体下载与分享直链返回正确 Content-Type 并支持内联播放 ([#2795](https://github.com/cocomhub/sproxy/issues/2795)) ([0f23dc6](https://github.com/cocomhub/sproxy/commit/0f23dc62493d6a1f59da6fa9b865ca6b45dc082a))
* **du:** 同名用户卷外部卷目录统计按 (owner, name) 取 FS ([#2819](https://github.com/cocomhub/sproxy/issues/2819)) ([9562d5b](https://github.com/cocomhub/sproxy/commit/9562d5b25d26915662ba868f1f1333bb82a474f8))
* **e2e:** 卡片布局测量移入 WaitForFunction，消除卷列表重载 TOCTOU 偶发红 ([#2789](https://github.com/cocomhub/sproxy/issues/2789)) ([8bed3de](https://github.com/cocomhub/sproxy/commit/8bed3de6dec1060f9b3995fadb31c46ae793d6a3))
* **enclosure:** ownerFS Trace/Explain/TraceTree/LookupByChecksum 漏映射与漏剥离键空间；覆盖率 82.6%→85.5% ([#2887](https://github.com/cocomhub/sproxy/issues/2887)) ([295e408](https://github.com/cocomhub/sproxy/commit/295e4082c9f443d24fa476e99c119b584e37d97f))
* **eventbus:** nil Service/EventBus 不再 panic（HandleEvents 503 + 空安全） ([#2955](https://github.com/cocomhub/sproxy/issues/2955)) ([b7ec2ac](https://github.com/cocomhub/sproxy/commit/b7ec2acb87fab1f8b14177bf812180825c970fe9))
* **eventbus:** 事件环满后真正淘汰最旧事件（不再覆盖末槽丢最近条目） ([#2945](https://github.com/cocomhub/sproxy/issues/2945)) ([c09a748](https://github.com/cocomhub/sproxy/commit/c09a7480e48db2e9efbb6265f0b1548d3d717e36))
* **events:** SSE 订阅显式 owner 仅允许本人/admin/匿名桥接 ([#2873](https://github.com/cocomhub/sproxy/issues/2873)) ([bfa7902](https://github.com/cocomhub/sproxy/commit/bfa7902a9dbeca8e179d350fb1cd37fbc57a12ec))
* **externalops:** 删除重复测试文件（master 测试包编译失败）（[#2828](https://github.com/cocomhub/sproxy/issues/2828)） ([227e3b7](https://github.com/cocomhub/sproxy/commit/227e3b75e7fbca42a9293455460aa44b493ece2e))
* **federation:** 非 200 转发错误原因跳过头部块；relaystream 覆盖率 69.9%→84.6% ([#2793](https://github.com/cocomhub/sproxy/issues/2793)) ([b29e487](https://github.com/cocomhub/sproxy/commit/b29e487ae708f460f0cd65c89664a814ed2a91e6))
* **files:** locate 空数组、批量删除错卷失败与搜索索引过期快照 ([#2564](https://github.com/cocomhub/sproxy/issues/2564)) ([7a2b03a](https://github.com/cocomhub/sproxy/commit/7a2b03a5475ba8c09135cbabc8afd84401f346e7))
* **filesmeta:** delete 模式忽略值不再被 TrimExtra 丢键 ([#2558](https://github.com/cocomhub/sproxy/issues/2558)) ([732b3a8](https://github.com/cocomhub/sproxy/commit/732b3a8702ade3ad46d6fb8f7231d24f8229c368))
* **filesmeta:** 主文件缺失时拒绝 Extra/标签更新（不再写孤儿 sidecar） ([#2926](https://github.com/cocomhub/sproxy/issues/2926)) ([2cd01ef](https://github.com/cocomhub/sproxy/commit/2cd01efb8f6a09d4258dbd0c80fb97ff63c466a7))
* **filesmeta:** 更新文件元数据请求体严格解析并读至 EOF 校验 ([#2728](https://github.com/cocomhub/sproxy/issues/2728)) ([4b87f14](https://github.com/cocomhub/sproxy/commit/4b87f1411fc6f6289ae714e34d81a2a5fba171f1))
* **filesmeta:** 标签更新校验主文件大小与 sidecar 一致（拒绝写陈旧基线） ([#2899](https://github.com/cocomhub/sproxy/issues/2899)) ([125a6ca](https://github.com/cocomhub/sproxy/commit/125a6caa47227679c4d286f1ea4cd4947030e72c))
* **files:** transform 缓存命中按变换恢复响应头（修 gzip 命中丢 Content-Encoding/Type） ([#2654](https://github.com/cocomhub/sproxy/issues/2654)) ([4368628](https://github.com/cocomhub/sproxy/commit/4368628b50df415f6a9be493b17ef672e2893cb3))
* **files:** 令牌桶空闲信用封顶 burst（修带宽限速被空闲时间「免费」补回）（[#2788](https://github.com/cocomhub/sproxy/issues/2788)） ([a5f4780](https://github.com/cocomhub/sproxy/commit/a5f4780fb5c916f5db8a525602e5a565230103e2))
* **files:** 分块 init/complete 与批量删除/改名请求体严格 JSON 解析 ([#2790](https://github.com/cocomhub/sproxy/issues/2790)) ([d9c2833](https://github.com/cocomhub/sproxy/commit/d9c2833ee052601f14dcec165567ffe31929eb1c))
* **files:** 回收站单条彻底删除释放 meta 配额且删除成功后再记配额 ([#2627](https://github.com/cocomhub/sproxy/issues/2627)) ([e360d3c](https://github.com/cocomhub/sproxy/commit/e360d3c00210fd3665a710004fd76a7d1221ccf5))
* **files:** 批量打标请求体严格解析并读至 EOF 校验 ([#2812](https://github.com/cocomhub/sproxy/issues/2812)) ([f382eed](https://github.com/cocomhub/sproxy/commit/f382eed8cd47d623132c6bfafe823031dfb87203))
* **files:** 按内容反查外部卷按 (owner, 卷名) 取卷视图 ([#2831](https://github.com/cocomhub/sproxy/issues/2831)) ([11495a5](https://github.com/cocomhub/sproxy/commit/11495a5621329f3d3fd74c5d2d1dfea9d20b7928))
* **files:** 跨卷同 rel 复制豁免源卷 AD-4 查重 ([#2582](https://github.com/cocomhub/sproxy/issues/2582)) ([6dd7585](https://github.com/cocomhub/sproxy/commit/6dd758590b645ec1dab1f081b39bb9f43b3e4697))
* **ftp:** PASV 端口段与 SIZE 回包解析错误被当 0（连错端口 / 未知大小谎报成空文件） ([#2737](https://github.com/cocomhub/sproxy/issues/2737)) ([032a470](https://github.com/cocomhub/sproxy/commit/032a470a8d5d909b7c425fd4a6570db061dcfc2d))
* **gzip:** 二进制流式/区间端点跳过 gzip ([#2621](https://github.com/cocomhub/sproxy/issues/2621)) ([e8fb3bf](https://github.com/cocomhub/sproxy/commit/e8fb3bfa3950eca2bd215d588e273e5361b02bff))
* **issues:** blob 清理执行器对 ErrNotExist 幂等归一；覆盖率 86.7%→93.3% ([#2929](https://github.com/cocomhub/sproxy/issues/2929)) ([2e7b7a3](https://github.com/cocomhub/sproxy/commit/2e7b7a30467d23f53c5dc7924937ac371c966219))
* **issues:** 列表分页显式非法 limit/offset 返回 400 ([#2834](https://github.com/cocomhub/sproxy/issues/2834)) ([36b64e7](https://github.com/cocomhub/sproxy/commit/36b64e7833f51364b669f2091851238961e6703e))
* **meta-remote:** 远程 meta 面按 (owner,卷名) 取卷视图（同名用户卷不再恒 404） ([#2875](https://github.com/cocomhub/sproxy/issues/2875)) ([5ca6662](https://github.com/cocomhub/sproxy/commit/5ca66620ba47e94888c7ad9f72e03a9bea095241))
* **metaaudit:** 卷审计/维护任务按 (owner, 卷名) 隔离，同名用户卷不再 404/串任务 ([#2867](https://github.com/cocomhub/sproxy/issues/2867)) ([049cb1e](https://github.com/cocomhub/sproxy/commit/049cb1ebaed767f5023a4589990d151b06ae734a))
* **metaaudit:** 受理启动即按 202 回（快完成的审计不再偶发 200/503）（[#2857](https://github.com/cocomhub/sproxy/issues/2857)） ([58e8a9a](https://github.com/cocomhub/sproxy/commit/58e8a9a2b6c312555c26cd2aaaa7e5bb2eea47b5))
* **metaaudit:** 回收孤儿/stray meta 请求体严格解析并读至 EOF 校验 ([#2708](https://github.com/cocomhub/sproxy/issues/2708)) ([ecb83dc](https://github.com/cocomhub/sproxy/commit/ecb83dc371bde2e3e025d269200477ad2d56777e))
* **metaaudit:** 孤儿审计「不支持」映射 501（此前为 503）；覆盖率 74.1%→88.4% ([#2839](https://github.com/cocomhub/sproxy/issues/2839)) ([f60e507](https://github.com/cocomhub/sproxy/commit/f60e5075746aaa544a7b4fcc1680d2c15a054dd5))
* **metaaudit:** 孤儿审计状态机用例改用阻塞通道消除 202/200 时序竞态 ([#2858](https://github.com/cocomhub/sproxy/issues/2858)) ([d035d18](https://github.com/cocomhub/sproxy/commit/d035d18a859a4d528f4fd054fd9e9b0bbb13eb89))
* **meta:** extra.tags 校验对齐打标规则（非法标签/超量/Unicode 长度） ([#2905](https://github.com/cocomhub/sproxy/issues/2905)) ([b15bd01](https://github.com/cocomhub/sproxy/commit/b15bd01a5aeff6cb86365b5eba9d332b33019824))
* **notify:** 审计事件异步通知脱离请求取消 ([#2736](https://github.com/cocomhub/sproxy/issues/2736)) ([52de71f](https://github.com/cocomhub/sproxy/commit/52de71f4497b10bfa4037f093513130ba3d3196d))
* **notify:** 渠道自检发送失败时审计记 error（此前恒记 success） ([#2648](https://github.com/cocomhub/sproxy/issues/2648)) ([6403dee](https://github.com/cocomhub/sproxy/commit/6403dee38e5395d32aae566356d3e4a14731dd56))
* **notify:** 通知 HTTP 端点 nil Service 不再 panic；覆盖率 91.8%→97.6% ([#2944](https://github.com/cocomhub/sproxy/issues/2944)) ([d6a5b2b](https://github.com/cocomhub/sproxy/commit/d6a5b2b688c23845d332afcd4a429087991688a3))
* **ops:** 无认证回环 stats 按 anonymous 租户隔离（不再遍历全局根） ([#2853](https://github.com/cocomhub/sproxy/issues/2853)) ([5bb0b7e](https://github.com/cocomhub/sproxy/commit/5bb0b7ec0ad4098dc898fec7a8474b28fd0caafb))
* **ops:** 用量报告 CSV 额外 kind 未排序（每次导出顺序随机）；覆盖率 81.4%→90.4% ([#2891](https://github.com/cocomhub/sproxy/issues/2891)) ([a63f5b0](https://github.com/cocomhub/sproxy/commit/a63f5b0c0c101df1621b58cb4d3363d4c3446be2))
* **ops:** 用量报告未认证主体显式查 owner=anonymous 误 403 ([#2950](https://github.com/cocomhub/sproxy/issues/2950)) ([11f6b64](https://github.com/cocomhub/sproxy/commit/11f6b6480525708df7a5920f648a82b44de358e5))
* **ops:** 计量报告管理员判定优先 Principal.Role=admin ([#2883](https://github.com/cocomhub/sproxy/issues/2883)) ([fb1e5a9](https://github.com/cocomhub/sproxy/commit/fb1e5a9a85881330a864d75f46914f0a56cd192a))
* **ops:** 配额视图按 (owner, 卷名) 解析配额层（同名用户卷不再漏记账/串账） ([#2870](https://github.com/cocomhub/sproxy/issues/2870)) ([b6b2267](https://github.com/cocomhub/sproxy/commit/b6b22678e175249e41c1f6a50a1a061d741a8c68))
* **pikpak:** 转存目标未出现时不再回退选中文件夹内旧文件 ([#2798](https://github.com/cocomhub/sproxy/issues/2798)) ([2f68ba9](https://github.com/cocomhub/sproxy/commit/2f68ba9d32ea07a67081de4b3886a2658ca2f7cb))
* **progressgrid:** ceil(total/basis) 防溢出（巨大 basis 不再产出 0 格） ([#2670](https://github.com/cocomhub/sproxy/issues/2670)) ([c07c4c3](https://github.com/cocomhub/sproxy/commit/c07c4c3c9bd0004c121e53cd1c847b1963cc63e6))
* **register:** 注册端点请求体严格解析并读至 EOF 校验 ([#2773](https://github.com/cocomhub/sproxy/issues/2773)) ([213d46a](https://github.com/cocomhub/sproxy/commit/213d46a858b1c53ccdfe878352477a54017939a1))
* **relaystream:** 中继流请求体严格解析并读至 EOF 校验 ([#2764](https://github.com/cocomhub/sproxy/issues/2764)) ([65f03e0](https://github.com/cocomhub/sproxy/commit/65f03e0f3c9a0acf0be930dad1412689f780fa4a))
* **remotefs:** 块级写面把畸形 size/offset 当成 0（可截断目标文件 / 覆盖块首） ([#2730](https://github.com/cocomhub/sproxy/issues/2730)) ([c7defcf](https://github.com/cocomhub/sproxy/commit/c7defcff084deff6ac03fcc3a0f9242ee08431d9))
* **remote:** 块写会话 Writer/Closer 同一实例（关闭后 WriteAt 守卫失效）+ 补读面/块面错误分支（覆盖率 77.9%→86.7%）（[#2963](https://github.com/cocomhub/sproxy/issues/2963)） ([1a818ce](https://github.com/cocomhub/sproxy/commit/1a818cec8cc8c9b33c9ac5c6c5890bba5d3a2498))
* **restore:** journal 读取预校验 state，未知状态提前拒绝 ([#2967](https://github.com/cocomhub/sproxy/issues/2967)) ([791d72d](https://github.com/cocomhub/sproxy/commit/791d72d2efd0265fd615a20dce7fceac71496915))
* **restore:** journal 路径互斥扩展到互相包含/重叠 ([#2957](https://github.com/cocomhub/sproxy/issues/2957)) ([e4e33a2](https://github.com/cocomhub/sproxy/commit/e4e33a2bd658a03e36f90c593a359bc07ae02686))
* **restore:** journal 路径互斥校验，修正 allow-plaintext 过时提示 ([#2943](https://github.com/cocomhub/sproxy/issues/2943)) ([4be35a9](https://github.com/cocomhub/sproxy/commit/4be35a992caed5c587f0dea580ce28cef6955c23))
* **restore:** Windows 恢复预检启用磁盘可用空间校验 ([#2871](https://github.com/cocomhub/sproxy/issues/2871)) ([824b5d0](https://github.com/cocomhub/sproxy/commit/824b5d0f4e29f3c3109e541a8d1a214040eb1cf1))
* **restore:** 拒绝归档/config-out/journal/paths-out 路径互相冲突 ([#2962](https://github.com/cocomhub/sproxy/issues/2962)) ([b0e9a04](https://github.com/cocomhub/sproxy/commit/b0e9a041212b566a0129101deac4bd8d9119918d))
* **restore:** 清理只读旧配置备份前解除 Windows 只读属性 ([#2880](https://github.com/cocomhub/sproxy/issues/2880)) ([f2916e7](https://github.com/cocomhub/sproxy/commit/f2916e7e5a023dd9c0dc538ceda50e28444365d6))
* **retention:** 卷级 VersionTTL 清理只读取本卷版本目录 ([#2677](https://github.com/cocomhub/sproxy/issues/2677)) ([5f19857](https://github.com/cocomhub/sproxy/commit/5f1985764691bf709b8b3ec0024907d97f646b1e))
* **s3:** abort/孤儿清扫遇 part 删除失败保留会话 meta 供重试 ([#2830](https://github.com/cocomhub/sproxy/issues/2830)) ([eadd630](https://github.com/cocomhub/sproxy/commit/eadd630849f26d66966eaf9e0ed3ce3380f1bc87))
* **s3:** AbortMultipartUpload 校验会话归属与 key ([#2637](https://github.com/cocomhub/sproxy/issues/2637)) ([2108ac8](https://github.com/cocomhub/sproxy/commit/2108ac83e06f42b5a3f315a9c4d923f0fbf3dc7f))
* **s3:** complete 仅在目标替换成功后删 parts 并清理 ETag sidecar ([#2693](https://github.com/cocomhub/sproxy/issues/2693)) ([ae0f1e0](https://github.com/cocomhub/sproxy/commit/ae0f1e00f5c12ab4a76f6f7590040fc7aba4a3d8))
* **s3:** CompleteMultipartUpload 在删任何 part 前预校验全部 ETag（失败可直接重试） ([#2632](https://github.com/cocomhub/sproxy/issues/2632)) ([7a8fdd6](https://github.com/cocomhub/sproxy/commit/7a8fdd68ef12eb9e411291ca4618a20b59fedbf9))
* **s3:** CompleteMultipartUpload 失败不得破坏既有目标（临时文件 + 原子替换） ([#2623](https://github.com/cocomhub/sproxy/issues/2623)) ([3188fc3](https://github.com/cocomhub/sproxy/commit/3188fc36ad93b6bc0344557ffbe6192b24b6591b))
* **s3:** CompleteMultipartUpload 校验会话 owner ([#2639](https://github.com/cocomhub/sproxy/issues/2639)) ([cb29561](https://github.com/cocomhub/sproxy/commit/cb295613f575e69f31744d153a1cac825a03d97e))
* **s3:** CopyObject 遵守目标条件头 + If-None-Match 通配符只认独立 `*` + 复制源条件优先级 ([#2620](https://github.com/cocomhub/sproxy/issues/2620)) ([9991d97](https://github.com/cocomhub/sproxy/commit/9991d97f5b39429e5d27042ead8301588ca1ac87))
* **s3:** copyPartSourceLocation 未装配/nil 租户 fail-closed + isConflictError 支持包装；覆盖率 89.2%→90.6% ([#2951](https://github.com/cocomhub/sproxy/issues/2951)) ([671c0f5](https://github.com/cocomhub/sproxy/commit/671c0f5e8a44c243087383da0f8186cd62f99397))
* **s3:** DeleteObjects 目录前缀键按幂等成功处理（不再误报文件校验失败） ([#2657](https://github.com/cocomhub/sproxy/issues/2657)) ([2b29f18](https://github.com/cocomhub/sproxy/commit/2b29f18bcb15ff4fd11467d770357a7ee5730ae8))
* **s3:** GetObjectAttributes Checksum 返回对象 sidecar SHA-256 ([#2655](https://github.com/cocomhub/sproxy/issues/2655)) ([737561d](https://github.com/cocomhub/sproxy/commit/737561d4c4d5b6fde0459afa2027bee627148a7b))
* **s3:** GetObjectAttributes 补齐 If-None-Match/If-Unmodified-Since 条件语义 ([#2771](https://github.com/cocomhub/sproxy/issues/2771)) ([d894396](https://github.com/cocomhub/sproxy/commit/d8943965789e3a73d82997734b4bb4da8e88ca77))
* **s3:** HEAD If-None-Match:* 与 GET 一致（无 s3_etag 对象也回 304） ([#2630](https://github.com/cocomhub/sproxy/issues/2630)) ([96caa5c](https://github.com/cocomhub/sproxy/commit/96caa5c0c97ed1b069b9af1a4b190787d6d48781))
* **s3:** HEAD/GET 支持 If-Unmodified-Since 前置条件 ([#2591](https://github.com/cocomhub/sproxy/issues/2591)) ([c43b3d4](https://github.com/cocomhub/sproxy/commit/c43b3d404a6ed1c04e39df0d2ec22c3ef7bc00c2))
* **s3:** If-None-Match 具体 ETag 遇未知 ETag 时 fail-closed 412 ([#2689](https://github.com/cocomhub/sproxy/issues/2689)) ([1c950f0](https://github.com/cocomhub/sproxy/commit/1c950f05e2e16731c96968dd5a959ff0145c4f77))
* **s3:** If-None-Match 按 RFC 弱比较匹配弱 ETag（修 PUT 静默覆盖/HEAD 200） ([#2766](https://github.com/cocomhub/sproxy/issues/2766)) ([b2114b8](https://github.com/cocomhub/sproxy/commit/b2114b8bd8107344e3bca89cd0ec65dd079fc73b))
* **s3:** ListMultipartUploads 支持同键 upload-id-marker 复合游标 ([#2605](https://github.com/cocomhub/sproxy/issues/2605)) ([83e6a9b](https://github.com/cocomhub/sproxy/commit/83e6a9bcd6993618bf82f64e043074892cde4976))
* **s3:** ListObjects v1 支持 marker/NextMarker 分页 ([#2607](https://github.com/cocomhub/sproxy/issues/2607)) ([4e90178](https://github.com/cocomhub/sproxy/commit/4e90178f41d5183eb84f1b8b62774dc8dd40110a))
* **s3:** ListObjects v1 的 Marker/NextMarker 在 encoding-type=url 时同口径 URL 编码 ([#2609](https://github.com/cocomhub/sproxy/issues/2609)) ([23b87e5](https://github.com/cocomhub/sproxy/commit/23b87e594fd944819a56d43a7436ba6d2efd06e1))
* **s3:** ListObjects 显式非法 max-keys 返回 400（不再静默回落默认 1000） ([#2971](https://github.com/cocomhub/sproxy/issues/2971)) ([5c9b49a](https://github.com/cocomhub/sproxy/commit/5c9b49a747fc246829daa09459e5fc2f1c7cb259))
* **s3:** ListObjectsV2 start-after 按聚合后项键比较（delimiter 下不再重复返回公共前缀） ([#2863](https://github.com/cocomhub/sproxy/issues/2863)) ([764497a](https://github.com/cocomhub/sproxy/commit/764497a3bf0da96480a2a5386792fc8f6f87c5fa))
* **s3:** multipart 响应 Bucket 回显真实桶名 + Deps.Meta nil 契约不 panic ([#2625](https://github.com/cocomhub/sproxy/issues/2625)) ([00ab293](https://github.com/cocomhub/sproxy/commit/00ab29313d7f11359621ea53ce488322b30c83b3))
* **s3:** part 写失败释放预留并按净增量预留（同大小重传不再误 507） ([#2720](https://github.com/cocomhub/sproxy/issues/2720)) ([671aa97](https://github.com/cocomhub/sproxy/commit/671aa9750bde24297d37d05b7955f1a07c88ff6e))
* **s3:** UploadPartCopy 源与目标同对象返回 400（不再静默成功） ([#2907](https://github.com/cocomhub/sproxy/issues/2907)) ([9d7e1d5](https://github.com/cocomhub/sproxy/commit/9d7e1d51832ea36f4f7b4d99dc1118c41a0667f4))
* **s3:** 写端点在读请求体前预检认证头（拒绝未认证大 body/慢流） ([#2961](https://github.com/cocomhub/sproxy/issues/2961)) ([4554df8](https://github.com/cocomhub/sproxy/commit/4554df81e8175f76946db587d75de2e2439c5522))
* **s3:** 分块列举的非法分页参数返回 400（max-parts / marker / max-uploads） ([#2975](https://github.com/cocomhub/sproxy/issues/2975)) ([725634d](https://github.com/cocomhub/sproxy/commit/725634d165a91e1b8bcbc42159e150a290924ad0))
* **s3:** 分块端点拒绝空对象键（防幽灵会话与 key 绑定校验被绕过） ([#2965](https://github.com/cocomhub/sproxy/issues/2965)) ([f38ad6a](https://github.com/cocomhub/sproxy/commit/f38ad6abd3ddcac9208a8e499c6e36fa845b2c37))
* **s3:** 列表扫描上限按游标续扫并保留截断标记 ([#2612](https://github.com/cocomhub/sproxy/issues/2612)) ([d7fbf14](https://github.com/cocomhub/sproxy/commit/d7fbf14019720d118665078cd8df2cb4c06f16cd))
* **s3:** 单对象 DeleteObject 不存在也返回 204（幂等） ([#2617](https://github.com/cocomhub/sproxy/issues/2617)) ([809042b](https://github.com/cocomhub/sproxy/commit/809042b0d7f9e0a531c8c8a83c4be77d89f9857d))
* **s3:** 命名桶的桶级 HEAD/PUT/DELETE 先鉴权与 ACL（防未认证枚举卷名） ([#2956](https://github.com/cocomhub/sproxy/issues/2956)) ([38b8aed](https://github.com/cocomhub/sproxy/commit/38b8aed6b33b4fb3729d44b7fca8464e24316ce4))
* **s3:** 复制同对象判定规范化默认桶别名（显式 /&lt;默认卷&gt;/key 不再绕过） ([#2916](https://github.com/cocomhub/sproxy/issues/2916)) ([95e0b19](https://github.com/cocomhub/sproxy/commit/95e0b1982c4bbb64df0759408fa6f6eab7316c18))
* **s3:** 复制源 if-match 存在时忽略 if-unmodified-since ([#2595](https://github.com/cocomhub/sproxy/issues/2595)) ([078c5a9](https://github.com/cocomhub/sproxy/commit/078c5a9b46a2f9c34ff4349454eaba944a48354f))
* **s3:** 目录前缀键不是对象（HEAD/GET/attributes 404，DELETE 幂等 204 不删目录） ([#2634](https://github.com/cocomhub/sproxy/issues/2634)) ([e3f7ba6](https://github.com/cocomhub/sproxy/commit/e3f7ba67b52bdb3b1cd7d8f319cfc58af1559423))
* **secretdata:** 审计与回收按 Dedup 开关解析旧 meta 并补齐淘汰活引用 ([#2706](https://github.com/cocomhub/sproxy/issues/2706)) ([bf73a4a](https://github.com/cocomhub/sproxy/commit/bf73a4a0f56446c11ff1ce38f8843642f1104a46))
* **secretdata:** 扫描断点续扫增加容器树阶段检查点 ([#2568](https://github.com/cocomhub/sproxy/issues/2568)) ([9070d44](https://github.com/cocomhub/sproxy/commit/9070d44f003ff03953df2917d69a99974d73e707))
* **secretdata:** 续扫增加 Phase 1 目录 meta 检查点 ([#2570](https://github.com/cocomhub/sproxy/issues/2570)) ([adbb781](https://github.com/cocomhub/sproxy/commit/adbb781aeae9242359df0d8a6f3c44372cf504dc))
* **secretdata:** 远端卷默认仅启用续扫检查点不再信任完整快照 ([#2571](https://github.com/cocomhub/sproxy/issues/2571)) ([f1bb4a3](https://github.com/cocomhub/sproxy/commit/f1bb4a348352680db26204a2459394b82b477e37))
* **secrets:** 创建 secret 请求体严格解析并读至 EOF 校验 ([#2714](https://github.com/cocomhub/sproxy/issues/2714)) ([b9049d2](https://github.com/cocomhub/sproxy/commit/b9049d259d6b7b7c8a6de24f6f8faff2a6ae4414))
* **server:** 修复用户卷扫描检查点残留与运行时状态跨 owner 泄漏 ([#2562](https://github.com/cocomhub/sproxy/issues/2562)) ([cfdc9e8](https://github.com/cocomhub/sproxy/commit/cfdc9e877e64166ef78e7edaf79f27ca3bf6be9c))
* **server:** 加固 recover journal 文件校验并补恢复边界测试 ([#2703](https://github.com/cocomhub/sproxy/issues/2703)) ([2303570](https://github.com/cocomhub/sproxy/commit/23035709bead7652506964fa06bd298c7d955ed6))
* **server:** 恢复 apply 同步校验归档摘要防替换 ([#2687](https://github.com/cocomhub/sproxy/issues/2687)) ([29ff3f8](https://github.com/cocomhub/sproxy/commit/29ff3f8569c4c06f0dc30f7474cd749b3f7e12ba))
* **server:** 恢复计划提示历史 pre-restore 备份并明确属性边界 ([#2713](https://github.com/cocomhub/sproxy/issues/2713)) ([93a1ce6](https://github.com/cocomhub/sproxy/commit/93a1ce6deca14f23d89e399ce52b297a2ec6da49))
* **server:** 校验/恢复计划同流核对归档摘要 ([#2690](https://github.com/cocomhub/sproxy/issues/2690)) ([eba54e0](https://github.com/cocomhub/sproxy/commit/eba54e0744289ae65f5fc7853d7a5517bfcd4357))
* **server:** 用户卷启动恢复失败后台自动退避重试且不复活已删除记录 ([#2576](https://github.com/cocomhub/sproxy/issues/2576)) ([6ef0aab](https://github.com/cocomhub/sproxy/commit/6ef0aabbf5dc63ba09de27fde091f70eba138e7c))
* **server:** 用户卷启动恢复并发/按卷门控 + 续扫 meta 瞬时重试 ([#2565](https://github.com/cocomhub/sproxy/issues/2565)) ([c9a3088](https://github.com/cocomhub/sproxy/commit/c9a30886170950b8da59bc5c6bc6d797e550046d))
* **server:** 用户卷恢复失败立即调度重试不再等待其它慢卷 ([#2579](https://github.com/cocomhub/sproxy/issues/2579)) ([1c8230a](https://github.com/cocomhub/sproxy/commit/1c8230a44b74457ddd43b9e3d2ade0d9d1353dc1))
* **server:** 限制 restore journal 大小与条目数并输出 verify 告警 ([#2709](https://github.com/cocomhub/sproxy/issues/2709)) ([b07ebbc](https://github.com/cocomhub/sproxy/commit/b07ebbc1d29fa02fbff9f5b94c4accf3de6813ba))
* **share:** 416 不消耗下载额度且失效链接先判有效性 ([#2590](https://github.com/cocomhub/sproxy/issues/2590)) ([c54e3be](https://github.com/cocomhub/sproxy/commit/c54e3be6472adfc8dfc8666fa85184f1525f2965))
* **share:** StateStore 后端创建分享保留 PasswordHash ([#2697](https://github.com/cocomhub/sproxy/issues/2697)) ([a247d4b](https://github.com/cocomhub/sproxy/commit/a247d4bb7dac89904d1cf0be3f5ad8c3a16229c7))
* **share:** transform 未装配文件服务时 501 且不消费额度（修 nil panic） ([#2658](https://github.com/cocomhub/sproxy/issues/2658)) ([ce108e0](https://github.com/cocomhub/sproxy/commit/ce108e06f4c0b4d1d06218f08e38ed068ccfe8fb))
* **share:** 分享 token 拒绝路径穿越（防误删 meta 下其它 JSON/StateStore 键） ([#2928](https://github.com/cocomhub/sproxy/issues/2928)) ([c7b15b5](https://github.com/cocomhub/sproxy/commit/c7b15b5b6a71ba13d3222ddbfe463ac584e07e6a))
* **share:** 分享列表分页参数显式校验非法 limit/offset 返回 400 ([#2843](https://github.com/cocomhub/sproxy/issues/2843)) ([e627aeb](https://github.com/cocomhub/sproxy/commit/e627aeb50dc5544272b21c975e68c2d123134155))
* **share:** 分享口令创建/访问两侧统一 TrimSpace 归一（修首尾空格口令永不匹配） ([#2642](https://github.com/cocomhub/sproxy/issues/2642)) ([f63d985](https://github.com/cocomhub/sproxy/commit/f63d985b1ae9c3399eab3a3f3750b174c2535734))
* **share:** 创建分享请求体严格解析并读至 EOF 校验 ([#2738](https://github.com/cocomhub/sproxy/issues/2738)) ([ed18455](https://github.com/cocomhub/sproxy/commit/ed1845500f96d113841ff3ad9885ad5424641047))
* **share:** 到期边界统一按 now &gt;= expires_at 判过期 ([#2678](https://github.com/cocomhub/sproxy/issues/2678)) ([7ee2e42](https://github.com/cocomhub/sproxy/commit/7ee2e42434cfe725aaa4241412a92cc96718eb8a))
* **share:** 匿名 actor 不得借 Store 空 owner 语义列出/撤销他人分享 ([#2779](https://github.com/cocomhub/sproxy/issues/2779)) ([ebd9119](https://github.com/cocomhub/sproxy/commit/ebd91197f60f7d885318045cebbb960c2bd49a56))
* **share:** 外部卷派生不支持时 501 不消耗访问额度 ([#2618](https://github.com/cocomhub/sproxy/issues/2618)) ([4fe8841](https://github.com/cocomhub/sproxy/commit/4fe8841bf2ac7e130d2f1f16a07f699ce438c597))
* **share:** 多区间 Range 打开首区间成功后才消费额度（修 206 空响应/烧额度） ([#2751](https://github.com/cocomhub/sproxy/issues/2751)) ([d6ffd84](https://github.com/cocomhub/sproxy/commit/d6ffd84da2f9a0d63467919a8ecf3dd30dcb59d0))
* **share:** 支持数值 TTL 并拒绝负数 max_downloads ([#2603](https://github.com/cocomhub/sproxy/issues/2603)) ([3ab29f5](https://github.com/cocomhub/sproxy/commit/3ab29f5d21b09645dd99952942fa2eabcf35465c))
* **share:** 旧 meta 删除失败时一次性消费 fail-closed、撤销报错 ([#2974](https://github.com/cocomhub/sproxy/issues/2974)) ([00f8106](https://github.com/cocomhub/sproxy/commit/00f81062a8388160b81b99bceb030de918fa4603))
* **share:** 派生下载路径租户不可得时 fail-closed（修 nil 解引用 panic） ([#2727](https://github.com/cocomhub/sproxy/issues/2727)) ([3b153c4](https://github.com/cocomhub/sproxy/commit/3b153c4b1a8cbf211a8de20d422b2c640f17a739))
* **share:** 派生内容打开源成功后才消费额度（修打开失败烧额度/误 501） ([#2742](https://github.com/cocomhub/sproxy/issues/2742)) ([63d122d](https://github.com/cocomhub/sproxy/commit/63d122d7996565c4d04b8e6fd2b49e774e454a1f))
* **share:** 源文件打开失败（500）不再消耗访问额度（先开后 consume） ([#2660](https://github.com/cocomhub/sproxy/issues/2660)) ([9f1b5dd](https://github.com/cocomhub/sproxy/commit/9f1b5dd196bd95adebaaf3a65a49fc412cdcc7e2))
* **signaling:** 信令 poll 未知 kind 过滤值显式 400（不再静默挂起到超时） ([#2856](https://github.com/cocomhub/sproxy/issues/2856)) ([0a09005](https://github.com/cocomhub/sproxy/commit/0a09005f5f7a5153cc0cf24d142268bf5759ba50))
* **signaling:** 信令消息体严格解析并读至 EOF 校验 ([#2780](https://github.com/cocomhub/sproxy/issues/2780)) ([76aebcd](https://github.com/cocomhub/sproxy/commit/76aebcde478d56417b1b770c65a47e31448d8d12))
* **sourceview:** 区间回落读在可 Seek 源上越界不报错（空流当成功）+ 覆盖率 60.0%→90.5% ([#2716](https://github.com/cocomhub/sproxy/issues/2716)) ([2a6e3a9](https://github.com/cocomhub/sproxy/commit/2a6e3a91ac6db189049972d2106685e88c0a1d24))
* **sproxyauth:** 自 renew 引导不再回填 hdr.EntryID（此前 canonical 变化 ⇒ 恒「签名不匹配」）（[#2958](https://github.com/cocomhub/sproxy/issues/2958)） ([7b2c634](https://github.com/cocomhub/sproxy/commit/7b2c6348002b371f93c843293f1b1de76e47d6a5))
* **syncview:** 冲突写回重建 sidecar 失败且未注入日志器时 nil 解引用 panic；覆盖率 84.1%→95.4% ([#2902](https://github.com/cocomhub/sproxy/issues/2902)) ([be0edf1](https://github.com/cocomhub/sproxy/commit/be0edf15c00e6178bd2bd0da1fb718b453b87fe2))
* **syncview:** 同步任务创建/重试请求体严格解析并读至 EOF 校验 ([#2805](https://github.com/cocomhub/sproxy/issues/2805)) ([aa45580](https://github.com/cocomhub/sproxy/commit/aa4558092fae93f1dd15c66bd3a00224e2d5d898))
* **syncview:** 同步冲突条目绑定 owner 并隔离列表/详情/解决 ([#2942](https://github.com/cocomhub/sproxy/issues/2942)) ([1ba4c82](https://github.com/cocomhub/sproxy/commit/1ba4c8282e523776465831f5bc33baac46c5ead2))
* **syncview:** 未认证回环同步任务按 anonymous 租户隔离（不再空 owner 全量） ([#2901](https://github.com/cocomhub/sproxy/issues/2901)) ([670e725](https://github.com/cocomhub/sproxy/commit/670e725f5012e4c6f364147ff4257448875f8a48))
* **sync:** 冲突解决严格解析请求体并按请求者 owner 加密写回 ([#2721](https://github.com/cocomhub/sproxy/issues/2721)) ([adf0639](https://github.com/cocomhub/sproxy/commit/adf063903a727328d0a102cb8fc7a0fc1cf5d406))
* **sync:** 删除传播对并发删除 nil panic；Stat 失败被当已删；根目录副本永不修剪；覆盖率 83.7%→86.2% ([#2879](https://github.com/cocomhub/sproxy/issues/2879)) ([73a837b](https://github.com/cocomhub/sproxy/commit/73a837b3387e0b99c98f3ea040751b87a8a1c1ac))
* **sync:** 纯 ReaderAt 空输入长度探测返回 1 而非 0；覆盖率 74.4%→76.8% ([#2854](https://github.com/cocomhub/sproxy/issues/2854)) ([ac84635](https://github.com/cocomhub/sproxy/commit/ac84635e6ddd069b76e4ed193ee7a7fff33c1107))
* **tempclean:** 覆盖全部 spool 临时前缀并删除前统计 FreedBytes ([#2707](https://github.com/cocomhub/sproxy/issues/2707)) ([06ca550](https://github.com/cocomhub/sproxy/commit/06ca55055e819c43243881abfc66f2ec17596348))
* **trash:** TTL 清理按主文件→meta 两遍执行且计数只数主条目 ([#2663](https://github.com/cocomhub/sproxy/issues/2663)) ([f93c04b](https://github.com/cocomhub/sproxy/commit/f93c04b4a0752e12e91a20b7c3ac18e39ff2a6f7))
* **trash:** 列表只按 basename 后缀跳过 meta sidecar，不隐藏 .meta 目录下条目 ([#2665](https://github.com/cocomhub/sproxy/issues/2665)) ([f8694ae](https://github.com/cocomhub/sproxy/commit/f8694aeecb58722ed7a88b3d5952f4ac321ac7d6))
* **trash:** 回收站条目路径严格归一校验，拒绝越出 trash 的穿越删除 ([#2661](https://github.com/cocomhub/sproxy/issues/2661)) ([2766303](https://github.com/cocomhub/sproxy/commit/276630301497a4909a2a7d2c1b3ba1eeb75168c6))
* **trash:** 恢复 meta sidecar 失败不再静默成功并回滚主文件 ([#2922](https://github.com/cocomhub/sproxy/issues/2922)) ([31bd82d](https://github.com/cocomhub/sproxy/commit/31bd82d4ad6a36ea066c5cd632fc0586b0bee1d9))
* **trash:** 按最后一个 __deleted__ 后缀解析回收站条目，支持目录名含该串 ([#2669](https://github.com/cocomhub/sproxy/issues/2669)) ([3261922](https://github.com/cocomhub/sproxy/commit/3261922912e445fbf7952f325569511bf01bf8c4))
* **trash:** 清空回收站同时传 volume 与 all=1 时 400 不删除 ([#2785](https://github.com/cocomhub/sproxy/issues/2785)) ([1724c0e](https://github.com/cocomhub/sproxy/commit/1724c0e56ee6dd3328321e7a316cab5c065355d0))
* **trusted:** MetaBucketGuard.RegisterMeta 漏桶守卫（写路径可穿透保留桶）+ 覆盖率 71.4%→75.7% ([#2769](https://github.com/cocomhub/sproxy/issues/2769)) ([1afa01d](https://github.com/cocomhub/sproxy/commit/1afa01db8d1cdec4179f32bdbe7bd9ccb4514900))
* **uiprefs:** 页面配置写入请求体严格解析并读至 EOF 校验 ([#2783](https://github.com/cocomhub/sproxy/issues/2783)) ([3c89ff8](https://github.com/cocomhub/sproxy/commit/3c89ff8a428ed1711744d89435375a0873fbf330))
* **uiprefs:** 页面配置经 Root 透明加密原子写并严格拒绝超限文件 ([#2910](https://github.com/cocomhub/sproxy/issues/2910)) ([02e1852](https://github.com/cocomhub/sproxy/commit/02e185235d56e88d4f72d7994e9606bf4e69ea61))
* **uservolume:** Extra 凭据脱敏递归覆盖嵌套对象/数组 ([#2656](https://github.com/cocomhub/sproxy/issues/2656)) ([2bb1e12](https://github.com/cocomhub/sproxy/commit/2bb1e12eb65ada30831c4755fa5d8208b2351b64))
* **uservolume:** presign 缓存失效在未规范化 owner 下键空间错位；覆盖率 75.5%→85.2% ([#2872](https://github.com/cocomhub/sproxy/issues/2872)) ([69741ae](https://github.com/cocomhub/sproxy/commit/69741aedfa938bc2e807f39c4e3461b803d0e067))
* **uservolume:** 列表 Extra 脱敏覆盖驼峰凭据键（privateKey/accessKey） ([#2915](https://github.com/cocomhub/sproxy/issues/2915)) ([2db5ac0](https://github.com/cocomhub/sproxy/commit/2db5ac0b19ab0911423bcf26633ab960f038233d))
* **uservolume:** 列表接口不再回显内部 extra_enc 密文信封 ([#2931](https://github.com/cocomhub/sproxy/issues/2931)) ([288ecfa](https://github.com/cocomhub/sproxy/commit/288ecfa9397279d0040ddc39cfc4bc2f39c1665f))
* **uservolume:** 创建失败不残留容量状态文件 ([#2702](https://github.com/cocomhub/sproxy/issues/2702)) ([6c89558](https://github.com/cocomhub/sproxy/commit/6c89558dcaac9474873b26ada521802194561965))
* **uservolume:** 创建用户卷请求体严格解析并读至 EOF 校验 ([#2731](https://github.com/cocomhub/sproxy/issues/2731)) ([9784922](https://github.com/cocomhub/sproxy/commit/9784922a0737f162f3a631cd8d9f7c49ecc7d537))
* **uservolume:** 删除重名卷之一后恢复剩余唯一卷的按名索引 ([#2671](https://github.com/cocomhub/sproxy/issues/2671)) ([b853e37](https://github.com/cocomhub/sproxy/commit/b853e371082da2bb13250fbfde5446e0f89371d0))
* **uservolume:** 卷 Extra 回显脱敏覆盖 token/api_key/private_key/passwd 键名变体 ([#2652](https://github.com/cocomhub/sproxy/issues/2652)) ([2fffdc9](https://github.com/cocomhub/sproxy/commit/2fffdc94c5a6f9d27f6698fb10e402fbe7c7d279))
* **uservolume:** 继承容量上限回填运行时卷集（/api/volumes 与 store 口径一致） ([#2664](https://github.com/cocomhub/sproxy/issues/2664)) ([3461a80](https://github.com/cocomhub/sproxy/commit/3461a8052a942c43a44ae0ae7cb7e2890e83a8a9))
* **verify:** ListTenantIDs 未注入时全租户巡检 nil 函数调用 panic；覆盖率 79.5%→98.5% ([#2860](https://github.com/cocomhub/sproxy/issues/2860)) ([cd655b9](https://github.com/cocomhub/sproxy/commit/cd655b929094b49ae9a0fb7841046bf0d5e69ce9))
* **verify:** 显式卷过滤对缺失条目按台账卷维度先行过滤 ([#2960](https://github.com/cocomhub/sproxy/issues/2960)) ([c7fc79c](https://github.com/cocomhub/sproxy/commit/c7fc79c7185b0d4ddebd448675b96e3c400d6432))
* **verify:** 未认证回环 verify 按 anonymous 租户巡检（不再跨租户扫描/隔离） ([#2889](https://github.com/cocomhub/sproxy/issues/2889)) ([88a6750](https://github.com/cocomhub/sproxy/commit/88a67502368992a05db76bbf593ae58304072b9e))
* **verify:** 巡检请求体严格解析并读至 EOF 校验 ([#2752](https://github.com/cocomhub/sproxy/issues/2752)) ([50f7ff1](https://github.com/cocomhub/sproxy/commit/50f7ff181fc308c7e7988733dfba209423d7a7a0))
* **versioning:** 全局版本保留期 GC 覆盖非默认卷并发现跨卷 owner ([#2684](https://github.com/cocomhub/sproxy/issues/2684)) ([8a56163](https://github.com/cocomhub/sproxy/commit/8a56163eead2dcc947f8740a12cf36d0af059859))
* **versioning:** 删除版本按物理口径释放配额（加密卷不再残留 C−P 幽灵占用） ([#2704](https://github.com/cocomhub/sproxy/issues/2704)) ([0350722](https://github.com/cocomhub/sproxy/commit/03507228bb95180d822daedf122dcb2a662fe1a7))
* **versioning:** 版本列表 size 返回明文逻辑长度（加密卷不再报密文字节） ([#2659](https://github.com/cocomhub/sproxy/issues/2659)) ([da2b276](https://github.com/cocomhub/sproxy/commit/da2b27688ec1db0934681efcb20d187363186734))
* **versioning:** 版本列表分页参数显式校验非法 limit/offset 返回 400 ([#2841](https://github.com/cocomhub/sproxy/issues/2841)) ([48a5677](https://github.com/cocomhub/sproxy/commit/48a5677e06c96f814446edc040c28697cadf26e4))
* **versioning:** 版本列表按 version_id 倒序返回 ([#2586](https://github.com/cocomhub/sproxy/issues/2586)) ([202d8b7](https://github.com/cocomhub/sproxy/commit/202d8b775b65cf94647dee263847c4abf2ee095f))
* **versioning:** 版本恢复的配额预留/结算按目标卷物理记账口径 ([#2673](https://github.com/cocomhub/sproxy/issues/2673)) ([eee59a0](https://github.com/cocomhub/sproxy/commit/eee59a05a0fbc5e9721001352bf5300c58318958))
* **versioning:** 覆盖式版本恢复只按净增量预留配额 ([#2700](https://github.com/cocomhub/sproxy/issues/2700)) ([8ab0516](https://github.com/cocomhub/sproxy/commit/8ab051636572515ab44c5499610138eca4cabc79))
* **volumecache:** purge_on_disable 按缓存物理卷段清理用户卷条目 ([#2940](https://github.com/cocomhub/sproxy/issues/2940)) ([2ef51a0](https://github.com/cocomhub/sproxy/commit/2ef51a0eaaea402a8f95dfeb7ccb2cb787f2b70e))
* **volumecache:** 快照句柄避免 typed-nil + 设置存储空目录兜底；覆盖率 81.1%→83.9% ([#2935](https://github.com/cocomhub/sproxy/issues/2935)) ([cdb4402](https://github.com/cocomhub/sproxy/commit/cdb4402eea0ff7c588aa61609fab2f5643d96b4d))
* **volumeexport:** manifest.json 独立 64 MiB 内存上限（防导入 OOM） ([#2859](https://github.com/cocomhub/sproxy/issues/2859)) ([e9e9bd3](https://github.com/cocomhub/sproxy/commit/e9e9bd35f0e3189adac1f026b09b3fa8f80b4422))
* **volumeexport:** manifest.json 读取失败也 fail-closed（不再降级无清单导入） ([#2912](https://github.com/cocomhub/sproxy/issues/2912)) ([a89bb70](https://github.com/cocomhub/sproxy/commit/a89bb703375b2eae9bec891f4e47a332b1d9bfba))
* **volumeexport:** writeImportBlob 未注入 fileService 返回 errNotWired 不 panic；覆盖率 85.5%→92.4% ([#2970](https://github.com/cocomhub/sproxy/issues/2970)) ([8373731](https://github.com/cocomhub/sproxy/commit/83737317d6ffbcb7ea44f0cb7d29d076117a795c))
* **volumeexport:** 导入恢复文件 mtime ([#2624](https://github.com/cocomhub/sproxy/issues/2624)) ([0bb2b2a](https://github.com/cocomhub/sproxy/commit/0bb2b2a75fa4bc7f7146fbe66e87405c92478d43))
* **volumeexport:** 导入显式卷先做 ACL/存在性预检（403 且不 spool 请求体） ([#2668](https://github.com/cocomhub/sproxy/issues/2668)) ([c2b080b](https://github.com/cocomhub/sproxy/commit/c2b080b49037b65a7c843eca16bd1422b51ee54f))
* **volumeexport:** 导入条目必须位于 user/ 下并拒绝 .. 父段 ([#2968](https://github.com/cocomhub/sproxy/issues/2968)) ([ae97d0f](https://github.com/cocomhub/sproxy/commit/ae97d0fd6ffdecba21ecae64b34f37b9a963c10b))
* **volumeexport:** 导入校验 manifest 条目 size ([#2633](https://github.com/cocomhub/sproxy/issues/2633)) ([a9e1e44](https://github.com/cocomhub/sproxy/commit/a9e1e447d8a1dedb3a67ac8c8750c5cc4787974d))
* **volumeexport:** 导入覆盖走领域删除释放旧配额/清理 sidecar ([#2622](https://github.com/cocomhub/sproxy/issues/2622)) ([acb0bb3](https://github.com/cocomhub/sproxy/commit/acb0bb3a392bcb27131b8ae5ba8701ad552d94f3))
* **volumeexport:** 导入遇畸形 manifest.json 时 fail-closed（不得静默跳过完整性校验） ([#2640](https://github.com/cocomhub/sproxy/issues/2640)) ([4eafe45](https://github.com/cocomhub/sproxy/commit/4eafe4509b0f3c83f46fbc5b0d2a35d2200fb695))
* **volumeexport:** 导出 manifest 摘要改为写入时流式计算（单次读，与实际 tar 字节一致） ([#2667](https://github.com/cocomhub/sproxy/issues/2667)) ([713d93d](https://github.com/cocomhub/sproxy/commit/713d93deca36e0e897d5bbacdd7efe3f56803690))
* **volumeexport:** 拒绝顶层非对象的 manifest（null 不再绕过导入完整性校验） ([#2662](https://github.com/cocomhub/sproxy/issues/2662)) ([7af967c](https://github.com/cocomhub/sproxy/commit/7af967cdb494488db105c6b30b9f837170659068))
* **volumeexport:** 条目内容写入失败必须中止（不再吞错产出残缺 tar） ([#2685](https://github.com/cocomhub/sproxy/issues/2685)) ([4b70ee9](https://github.com/cocomhub/sproxy/commit/4b70ee9b24ba7c989c0372924d51001b90a22f0e))
* **volumehealth:** 外部卷健康探针缓存按 (owner, 卷名) 隔离 ([#2862](https://github.com/cocomhub/sproxy/issues/2862)) ([84afc52](https://github.com/cocomhub/sproxy/commit/84afc520657cd9a4eeb3507d892fbf720e3543ae))
* **volumeinspect:** trace 缓存键纳入 owner，隔离同名用户卷跨 owner 泄漏 ([#2811](https://github.com/cocomhub/sproxy/issues/2811)) ([89dc1e4](https://github.com/cocomhub/sproxy/commit/89dc1e46e36d23d8e6afb289933a04988d726a79))
* **volumesettings:** 缓存分区未装配 405 补 denied 审计 ([#2936](https://github.com/cocomhub/sproxy/issues/2936)) ([01d236d](https://github.com/cocomhub/sproxy/commit/01d236df158f76f3cfab3279dd72b27f5a5942cc))
* **volumesettings:** 缓存未装配时 PUT 缓存设置分区 nil 接口 panic；覆盖率 73.5%→83.3% ([#2809](https://github.com/cocomhub/sproxy/issues/2809)) ([2ee6308](https://github.com/cocomhub/sproxy/commit/2ee63082e3629331ff892cf1f389a2e1e521e8ca))
* **volumesettings:** 缓存设置分区读取失败必须 500（不再被吞成 200 空分区） ([#2848](https://github.com/cocomhub/sproxy/issues/2848)) ([f7c3d4b](https://github.com/cocomhub/sproxy/commit/f7c3d4b383ca6cb34417aee0d1b8b59518f5d695))
* **volumes:** 用户卷创建拒绝负数/冲突容量参数 ([#2614](https://github.com/cocomhub/sproxy/issues/2614)) ([c7ec82f](https://github.com/cocomhub/sproxy/commit/c7ec82f528f00933fc7adcd4d3abc3ebac3cadd2))
* **volume:** 跨卷移动/复制/再平衡的卷容量池按 (owner,卷名) 解析 ([#2921](https://github.com/cocomhub/sproxy/issues/2921)) ([2ce75d4](https://github.com/cocomhub/sproxy/commit/2ce75d43cd2622003f43b0a7970acad6ad505ed1))
* **web,upload,download:** 上传取消全路径生效与下载交互反馈 ([#2551](https://github.com/cocomhub/sproxy/issues/2551)) ([7b7b841](https://github.com/cocomhub/sproxy/commit/7b7b84110522d235c70c8569ef8d819222c828aa))
* **web,upload,preview:** 上传全链路阶段与分块自愈 + 文本预览 Range 限读 ([#2553](https://github.com/cocomhub/sproxy/issues/2553)) ([e8ea0bc](https://github.com/cocomhub/sproxy/commit/e8ea0bc4c8b61d99bf09f8c4b768280b3026dec6))
* **webdav:** COPY/MOVE 目标为源祖先（含根）时预检 403，避免 RemoveAll 先删源 ([#2610](https://github.com/cocomhub/sproxy/issues/2610)) ([2a8c53e](https://github.com/cocomhub/sproxy/commit/2a8c53e79c0f30b44dfa0a869cd15ca3d7986405))
* **webdav:** If-Match 存在时忽略 If-Unmodified-Since ([#2593](https://github.com/cocomhub/sproxy/issues/2593)) ([a51c712](https://github.com/cocomhub/sproxy/commit/a51c7120904b293aa438d9332e3258502383531f))
* **webdav:** PUT 覆盖写刷新 mtime（不再沿用旧条目的 mtime） ([#2631](https://github.com/cocomhub/sproxy/issues/2631)) ([319e148](https://github.com/cocomhub/sproxy/commit/319e148d5c951ac9006ef3271457e955c26a4a19))
* **webdav:** 修正 MKCOL 父缺失/MOVE 语义与递归 DELETE ([#2583](https://github.com/cocomhub/sproxy/issues/2583)) ([4f2799d](https://github.com/cocomhub/sproxy/commit/4f2799dcf24b87865a358b5f4957aca2eac2244a))
* **webdav:** 拒绝 COPY/MOVE 集合到自身或子树 ([#2608](https://github.com/cocomhub/sproxy/issues/2608)) ([ddc3f30](https://github.com/cocomhub/sproxy/commit/ddc3f30062a3db95e59f74a9bdfa67c835326e52))
* **webdav:** 条件写存在性探测失败 fail-closed 且 If-Match 强比较 ([#2691](https://github.com/cocomhub/sproxy/issues/2691)) ([bc4b6cd](https://github.com/cocomhub/sproxy/commit/bc4b6cdda45a5e49793d38b18e70d18c36eae350))
* **web:** scanning 轮询退避封顶并支持页面隐藏暂停 ([#2572](https://github.com/cocomhub/sproxy/issues/2572)) ([b2462a1](https://github.com/cocomhub/sproxy/commit/b2462a1553208958c8fccb0a9fafe51d8d3400ff))
* **webui:** 预览深链只在真的打开后才消费（修偶发 30s 超时）（[#2794](https://github.com/cocomhub/sproxy/issues/2794)） ([e7d8a39](https://github.com/cocomhub/sproxy/commit/e7d8a398d4cae8762acd6f86c03b3082d0733848))


### Changed

* **agents:** 能力矩阵补充用户卷生命周期与扫描续扫审计能力 ([#2578](https://github.com/cocomhub/sproxy/issues/2578)) ([3eb7bce](https://github.com/cocomhub/sproxy/commit/3eb7bcec89eb16298d833036208ca7062ff858fa))
* **archive:** 覆盖率 14.9%→84.6%（归档 HTTP 面：严格解析 / 算法 fail-closed / 目录多卷） ([#2765](https://github.com/cocomhub/sproxy/issues/2765)) ([0076757](https://github.com/cocomhub/sproxy/commit/00767571f92b6d3893cd4504fd7fc5d7d7e20077))
* **auditview:** 覆盖率 24.1%→88.4%（权限 / partial 可见 / 冷段白名单与区间） ([#2748](https://github.com/cocomhub/sproxy/issues/2748)) ([660be23](https://github.com/cocomhub/sproxy/commit/660be23a4c77f20d78ccf172f017a2210ee41928))
* **audit:** 补 null-object/时钟/RingIndex 边界与输入归一 helper（覆盖率 76.9%→80.2%）（[#2933](https://github.com/cocomhub/sproxy/issues/2933)） ([9deaa79](https://github.com/cocomhub/sproxy/commit/9deaa79b5c6686da0a264b12af30607849ca2a63))
* **authstate:** 补 Obtain/LockedUntil 与 Add 清理/淘汰分支（覆盖率 76.6%→94.7%）（[#2908](https://github.com/cocomhub/sproxy/issues/2908)） ([2883cb2](https://github.com/cocomhub/sproxy/commit/2883cb2138c4a40d330cde9c1b2ceb38abb814ea))
* **authstate:** 补齐 NoncePool/FailTracker 剩余分支；覆盖率 76.6%→100% ([#2906](https://github.com/cocomhub/sproxy/issues/2906)) ([51eef70](https://github.com/cocomhub/sproxy/commit/51eef70ea29197148a20098d410fbedb1a424671))
* **backup:** E2E 实测含空格/中文路径的 portable 迁移与外部卷 ([#2821](https://github.com/cocomhub/sproxy/issues/2821)) ([8c853a8](https://github.com/cocomhub/sproxy/commit/8c853a8093523a3c135507639d5e744b0e438814))
* **backup:** 恢复后 awaiting_upload 条目经缓存补传管理器实际消费 ([#2772](https://github.com/cocomhub/sproxy/issues/2772)) ([eab4d4a](https://github.com/cocomhub/sproxy/commit/eab4d4a5a936fcbf218dbd972aa0617aecee19cc))
* **backup:** 扩展 E2E 缓存范围/路径变量/跨平台预检并补齐 create flag ([#2826](https://github.com/cocomhub/sproxy/issues/2826)) ([87efa24](https://github.com/cocomhub/sproxy/commit/87efa24adadbdcba4a6c3130177c7fd50ddfc7e1))
* **backup:** 注入 ENOSPC/EIO 故障验证恢复回滚与告警 ([#2777](https://github.com/cocomhub/sproxy/issues/2777)) ([da2190a](https://github.com/cocomhub/sproxy/commit/da2190a741753b65de5330a5aa6b43c361db4b80))
* **backup:** 真实 SIGKILL 注入配置 promote 关键阶段并验证 recover ([#2761](https://github.com/cocomhub/sproxy/issues/2761)) ([6fcc999](https://github.com/cocomhub/sproxy/commit/6fcc9995975b15bad193a48ad8c16c7e184592fe))
* **backup:** 补充备份恢复失败与权限边界测试 ([#2680](https://github.com/cocomhub/sproxy/issues/2680)) ([791d7e3](https://github.com/cocomhub/sproxy/commit/791d7e3087a07e52005477fdb85d7d06e4ec6420))
* **backup:** 补全 staging 写入/Sync/回滚失败故障注入 ([#2791](https://github.com/cocomhub/sproxy/issues/2791)) ([6f0f052](https://github.com/cocomhub/sproxy/commit/6f0f052e0e5f7b67040d9b4118724f3b1bfa8a36))
* **backup:** 补齐外部文件加密/symlink 与真实 TLS 恢复启动验证 ([#2739](https://github.com/cocomhub/sproxy/issues/2739)) ([a648d3c](https://github.com/cocomhub/sproxy/commit/a648d3c0181313ff2cb59d343c74ad41f4de0bdb))
* **capacity:** 旧分片合并用例先探宿主机单飞锁（修 CI 偶发假红） ([#2722](https://github.com/cocomhub/sproxy/issues/2722)) ([7eff8f9](https://github.com/cocomhub/sproxy/commit/7eff8f9ef2bfbbbcd106547f35cac7e30b2ceea7))
* **capacity:** 覆盖率 77.6%→82.6%（剩余能力转发 / 写路径记账回滚 / 账本落点与状态文件） ([#2850](https://github.com/cocomhub/sproxy/issues/2850)) ([c62957d](https://github.com/cocomhub/sproxy/commit/c62957de7c920c58465b1f1e2ce5e5601740376e))
* **client:** 补 ChainResult 序列化/链式选项/runner 注册表/访问器/台账重建（覆盖率 76.1%→77.7%）（[#2938](https://github.com/cocomhub/sproxy/issues/2938)） ([07e3892](https://github.com/cocomhub/sproxy/commit/07e3892579f0010bb696cc8359826db61c367447))
* **clustercoord:** 补集群索引同步装配与失败分支（覆盖率 72.4%→87.0%）（[#2836](https://github.com/cocomhub/sproxy/issues/2836)） ([3e927b5](https://github.com/cocomhub/sproxy/commit/3e927b5463ef9b3fbee29dd9e801315cd9991d1f))
* **clustercoord:** 覆盖率 72.4%→92.1%（索引同步 Stop/退避退出 / 损坏信封 Invalidate / 装配入口） ([#2835](https://github.com/cocomhub/sproxy/issues/2835)) ([dd6c8a3](https://github.com/cocomhub/sproxy/commit/dd6c8a359cce764402ee8da43d1404c8aa5c0cce))
* **cluster:** 锁定出口卷 FS 透传与区间读契约（覆盖率 72.5%→89.9%）（[#2814](https://github.com/cocomhub/sproxy/issues/2814)） ([bb41679](https://github.com/cocomhub/sproxy/commit/bb416799bc9b84cae2cbe666cfa6da5de7ec74dc))
* **compressx:** 补 Ext/ContentType 与 Parse 精确匹配（覆盖率 74.0%→90.0%）（[#2840](https://github.com/cocomhub/sproxy/issues/2840)） ([2852824](https://github.com/cocomhub/sproxy/commit/28528245f75420bac8d98b6f30410a4734c7538d))
* **configview:** 补齐运行时配置面的更新/拒绝与 nil 访问器分支；覆盖率 80.4%→97.9% ([#2914](https://github.com/cocomhub/sproxy/issues/2914)) ([36057ac](https://github.com/cocomhub/sproxy/commit/36057acd60548f760f6c61475ba90680eeb735ee))
* **config:** 补齐配置默认值/缓存池校验/路径变量分支；覆盖率 90.9%→93.7% ([#2954](https://github.com/cocomhub/sproxy/issues/2954)) ([57d4122](https://github.com/cocomhub/sproxy/commit/57d41226a833b68369f7ec5b2ff83f065c8c4b27))
* **credentials:** 覆盖率 62.1%→68.7%（HandleAkAdd 执行体 + 提权红线） ([#2719](https://github.com/cocomhub/sproxy/issues/2719)) ([dba1a92](https://github.com/cocomhub/sproxy/commit/dba1a92230063f132a1c4733fb90592ea58ab528))
* **credentials:** 覆盖率 70.0%→85.8%（SK 续租信封 / AK 删除二次确认与 admin 红线） ([#2775](https://github.com/cocomhub/sproxy/issues/2775)) ([bf75d12](https://github.com/cocomhub/sproxy/commit/bf75d120cc16d6b8db0378a18e79acfc6e90e9de))
* **databackup:** 补齐外部文件 staging/校验与配置路径重写分支；覆盖率 78.0%→80.3% ([#2919](https://github.com/cocomhub/sproxy/issues/2919)) ([9bf516b](https://github.com/cocomhub/sproxy/commit/9bf516b25cae283fe190e8ac2d9022568f7bc858))
* **dav:** 补齐 meta 装饰器可选能力转发测试；覆盖率 87.5%→93.2% ([#2930](https://github.com/cocomhub/sproxy/issues/2930)) ([c09e8d8](https://github.com/cocomhub/sproxy/commit/c09e8d80fe566dd87b4a68678f8ba740331d5424))
* **dedupview:** 覆盖率 23.7%→86.8%（跨租户 admin 闸门 / 扫描目标卷解析 / 指标） ([#2746](https://github.com/cocomhub/sproxy/issues/2746)) ([959c4ef](https://github.com/cocomhub/sproxy/commit/959c4ef7bfc8958429be1e983168ff803df3f66a))
* **deps:** bump codecov/codecov-action from 7.1.1 to 7.2.0 ([#2885](https://github.com/cocomhub/sproxy/issues/2885)) ([414a703](https://github.com/cocomhub/sproxy/commit/414a703507e70f0c9c7f4a2965ecc8097c3f38c8))
* **deps:** bump golangci/golangci-lint-action from 9.3.0 to 10.0.0 ([#2884](https://github.com/cocomhub/sproxy/issues/2884)) ([a8fa6db](https://github.com/cocomhub/sproxy/commit/a8fa6dbfad25e6d38893810038680aa072f7abe8))
* **deps:** bump googleapis/release-please-action from 5.0.0 to 5.0.4 ([#2886](https://github.com/cocomhub/sproxy/issues/2886)) ([0e9863a](https://github.com/cocomhub/sproxy/commit/0e9863a2fbddd782ed8d89287322ec12532d03c7))
* **deps:** bump the gomod-minor-patch group with 17 updates ([#2801](https://github.com/cocomhub/sproxy/issues/2801)) ([daf936d](https://github.com/cocomhub/sproxy/commit/daf936d2c432f9300e30e90a496f9783583b7a04))
* **downloader:** 覆盖率 73.9%→90.1%（注册表回落 / 探测器限额 / 拨号注入隔离 / SSRF 二次校验） ([#2813](https://github.com/cocomhub/sproxy/issues/2813)) ([f15d328](https://github.com/cocomhub/sproxy/commit/f15d3280d51703a6534860914c4a3aab077d0006))
* **enclosure:** 覆盖率 74.8%→82.6%（ownerFS 非法键 fail-closed / attach 拒止路径）；并去重 externalops 重复夹具 ([#2829](https://github.com/cocomhub/sproxy/issues/2829)) ([1da3da8](https://github.com/cocomhub/sproxy/commit/1da3da8aa341d3ce90198fbc00f8eb4cbd56013e))
* **externalops:** 恢复被并发去重误删的 meta/改名覆盖（覆盖率 70.2%→85.9%） ([#2832](https://github.com/cocomhub/sproxy/issues/2832)) ([62c2ccf](https://github.com/cocomhub/sproxy/commit/62c2ccf3418dfbf714f6bd293d7fdf8bd3ae5e6a))
* **externalops:** 补 ExternalMetaInfo/Update 与改名错误映射（覆盖率 69.0%→85.1%）（[#2822](https://github.com/cocomhub/sproxy/issues/2822)） ([12a34b3](https://github.com/cocomhub/sproxy/commit/12a34b368d1b90e7758c496c2a6e86a6355b185f))
* **externalops:** 覆盖率 69.0%→85.9%（meta 读写未命中/无载体/fail-closed / 改名回退 / 父目录冲突） ([#2823](https://github.com/cocomhub/sproxy/issues/2823)) ([8d17e59](https://github.com/cocomhub/sproxy/commit/8d17e5935ac0a5291e1572fa5bd28caf7bf6617f))
* **externalsource:** 覆盖率 65.2%→83.6%（/api/resolve 状态机 + 外部卷候选 ACL） ([#2757](https://github.com/cocomhub/sproxy/issues/2757)) ([35aea7b](https://github.com/cocomhub/sproxy/commit/35aea7b59dc4749a9fb6a1cbfdff36ec2c00ac43))
* **federation:** 覆盖率 72.5%→88.5%（联邦对端筛选 + 拨号握手/数据面透传） ([#2740](https://github.com/cocomhub/sproxy/issues/2740)) ([a5c4a17](https://github.com/cocomhub/sproxy/commit/a5c4a17b453e16b36cdd0d451d71d15a6154cdf7))
* **fileops:** 补剩余 4 端点 503、台账不可用 503 分支与 logWarn（覆盖率 76.7%→98.3%）（[#2903](https://github.com/cocomhub/sproxy/issues/2903)） ([3772d7a](https://github.com/cocomhub/sproxy/commit/3772d7ad28e19da6732a89c9a1b6a5a49d8d75fc))
* **filesmeta:** 补路由表/探针/覆盖写继承/失败分支并删死 nil 守卫（覆盖率 74.7%→83.4%）（[#2846](https://github.com/cocomhub/sproxy/issues/2846)） ([fbea807](https://github.com/cocomhub/sproxy/commit/fbea8076bbfc612ad490e09b560206baba50849a))
* **filesmeta:** 补齐 handler 与 sidecar 策略剩余分支；覆盖率 83.4%→94.2% ([#2898](https://github.com/cocomhub/sproxy/issues/2898)) ([c754aff](https://github.com/cocomhub/sproxy/commit/c754aff5277520623ad7a311895bc863dba4716c))
* **filesphys:** 补齐 Footprinter 能力探测与拒绝分支；覆盖率 79.1%→97.0% ([#2911](https://github.com/cocomhub/sproxy/issues/2911)) ([5611a56](https://github.com/cocomhub/sproxy/commit/5611a56a731b37c8e9c6d2f1b10651550e981adf))
* **files:** 补会话清理/元数据头解析/索引信封边界（覆盖率 79.4%→79.6%）（[#2977](https://github.com/cocomhub/sproxy/issues/2977)） ([12807f6](https://github.com/cocomhub/sproxy/commit/12807f686e66a96ce169dc62b64771a3e7fa6597))
* **ftp:** 补登录/重命名/数据面失败分支与 backend 端点（覆盖率 74.6%→89.3%）（[#2851](https://github.com/cocomhub/sproxy/issues/2851)） ([40578ec](https://github.com/cocomhub/sproxy/commit/40578ec158be4c75d04d9f624e548b5b14691d3d))
* **hubview:** 覆盖率 74.9%→97.1%（联邦候选 mesh 隔离真用例 / 质量分档全矩阵 / RTT 未知值 / 踢节点同步 DHT） ([#2820](https://github.com/cocomhub/sproxy/issues/2820)) ([5f9be17](https://github.com/cocomhub/sproxy/commit/5f9be17b74aed7c494e67f51b08343709fc72c9d))
* **leader:** 覆盖率 65.9%→83.2%（优雅重启锁继承 fail-closed + 退避/租约参数） ([#2754](https://github.com/cocomhub/sproxy/issues/2754)) ([ee40c65](https://github.com/cocomhub/sproxy/commit/ee40c6582f7101e8233265e5e7b9cb4020069533))
* **metastore:** 补 raw 构造/路径归一并锁定写入失败清理（覆盖率 78.6%→94.6%）（[#2966](https://github.com/cocomhub/sproxy/issues/2966)） ([38f56e7](https://github.com/cocomhub/sproxy/commit/38f56e71eeb68495f29d0fac7b1fe93149f1e809))
* **ops:** 补路由表 + nil 安全 + admin 聚合/回退（覆盖率 71.7%→80.2%）（[#2827](https://github.com/cocomhub/sproxy/issues/2827)） ([97a6d47](https://github.com/cocomhub/sproxy/commit/97a6d4777015cfca6e2af719600aa64796db1cf9))
* **ops:** 覆盖率 59.9%→71.4%（GET /api/du HTTP 面：卷 URI / 外部卷 / fail-closed） ([#2750](https://github.com/cocomhub/sproxy/issues/2750)) ([2bc17ad](https://github.com/cocomhub/sproxy/commit/2bc17ad60bb12cf533f9f5c1a426159774ea9391))
* **registry:** 覆盖率 67.2%→73.4%（blob 解析器登记「首个为准」+ 推迟装配标记） ([#2759](https://github.com/cocomhub/sproxy/issues/2759)) ([f73a09a](https://github.com/cocomhub/sproxy/commit/f73a09a6111be24d46a659b2bb140f9790c32e69))
* **registry:** 覆盖率 73.6%→89.6%（用户维度访问器 / 句柄替换同步 / 配额层剩余分支） ([#2806](https://github.com/cocomhub/sproxy/issues/2806)) ([d9f6f03](https://github.com/cocomhub/sproxy/commit/d9f6f035e5cbeeeefd1f9b64daf2584c2f596a27))
* **rootfs:** 补卷根映射/列目录/Stat/写失败/EnsureDir 边界（覆盖率 76.1%→93.5%）（[#2920](https://github.com/cocomhub/sproxy/issues/2920)） ([bc34dad](https://github.com/cocomhub/sproxy/commit/bc34dad5ee84c05134c57c23df28f2b5986e57f7))
* **s3,cli:** 修正 Content-MD5 注释（响应是纯文本）+ 补 `--output` 互斥说明 + 正向用例 ([#2606](https://github.com/cocomhub/sproxy/issues/2606)) ([f5a3481](https://github.com/cocomhub/sproxy/commit/f5a348150f78ec3f04c6deafd2bfc45cb4f44e30))
* **s3:** 补充分块 complete/finalize 与 copy 区间/列举分支；覆盖率 90.6%→91.7% ([#2959](https://github.com/cocomhub/sproxy/issues/2959)) ([05e33f0](https://github.com/cocomhub/sproxy/commit/05e33f08e80fc540417bb88b52c6cd6be7c9752d))
* **secretdata:** Phase 3 文件 meta 批量并发并自适应检查点间隔 ([#2577](https://github.com/cocomhub/sproxy/issues/2577)) ([817be5e](https://github.com/cocomhub/sproxy/commit/817be5e9980ef30a3238f2de7a17d0fbc97a53c5))
* **secretsview:** 覆盖率 64.6%→81.9%（import/export/list/delete 与审计脱敏） ([#2718](https://github.com/cocomhub/sproxy/issues/2718)) ([2f7a70c](https://github.com/cocomhub/sproxy/commit/2f7a70c1ca504e4a123e98c855ebbcce4690f517))
* **secrets:** 覆盖率 73.8%→87.1%（owner 上下文 / Exists·Remove 错误分支 / chmod 失败 / URL 形态） ([#2770](https://github.com/cocomhub/sproxy/issues/2770)) ([112cb85](https://github.com/cocomhub/sproxy/commit/112cb85c8b97b37383abb478c0db4fc03c5735c5))
* **selfupdate:** 补 Checksums/ExtractBinaryFromFile/SwapBinary 与解包失败分支（76.5%→86.9%）（[#2924](https://github.com/cocomhub/sproxy/issues/2924)） ([fc49ebf](https://github.com/cocomhub/sproxy/commit/fc49ebf4ee86a614e5cfc7efdd57716756459253))
* **sftp:** 覆盖率 70.6%→91.2%（认证分支 / 幂等删除与失败路径 / 后端访问器与 OpenURL） ([#2786](https://github.com/cocomhub/sproxy/issues/2786)) ([14f678f](https://github.com/cocomhub/sproxy/commit/14f678f4e80d1a1b9181ed699ceed0b9eee3d305))
* **share:** 补齐公网 Range/HEAD/multipart 与访问校验分支；覆盖率 77.8%→90.2% ([#2869](https://github.com/cocomhub/sproxy/issues/2869)) ([a66a6fe](https://github.com/cocomhub/sproxy/commit/a66a6fe9a569684cbe09028e5927323a1eb863f7))
* **share:** 覆盖率 67.4%→74.9%（创建分享 HTTP 面：口令哈希/校验/TTL/审计） ([#2726](https://github.com/cocomhub/sproxy/issues/2726)) ([db2de66](https://github.com/cocomhub/sproxy/commit/db2de66ebecb5f78b5b4df386725c6192a21e014))
* **socks5:** 补协议解析/应答的错误与边界分支（覆盖率 77.5%→94.7%）（[#2947](https://github.com/cocomhub/sproxy/issues/2947)） ([bef4c40](https://github.com/cocomhub/sproxy/commit/bef4c40cc7477d0ce339ebcc45e9f0424b6ba03c))
* **syncexec:** 补 quotaLocalFS 能力转发面与 Executor 小访问器（覆盖率 76.4%→91.9%）（[#2917](https://github.com/cocomhub/sproxy/issues/2917)） ([df177c6](https://github.com/cocomhub/sproxy/commit/df177c68560a741458b1fbbe59dfed7dc62917f0))
* **sync:** 补 Engine 修剪/空目录/删除传播/块级回退分支（83.8%→86.1%）并删死方法（[#2881](https://github.com/cocomhub/sproxy/issues/2881)） ([f07cfc9](https://github.com/cocomhub/sproxy/commit/f07cfc94b9fc26abb36d765a843bb91defd7df89))
* **sync:** 补 PrefixFS 其余转发/merge3 决策矩阵/原子写失败分支（80.4%→83.8%）并去掉 M3 内容日志（[#2874](https://github.com/cocomhub/sproxy/issues/2874)） ([1d79cc7](https://github.com/cocomhub/sproxy/commit/1d79cc7202776779f291b0909e096c3dec6a9b5e))
* **sync:** 补 StagingQuotaGate 能力转发面与 RangeSeeker/整流边界（88.6%→90.8%）（[#2894](https://github.com/cocomhub/sproxy/issues/2894)） ([d19851c](https://github.com/cocomhub/sproxy/commit/d19851c0938126316d22e4cce5c61ce187b435e0))
* **sync:** 补可选能力探针/ctx helper/PrefixFS 转发与 LocalFS 块级能力（覆盖率 76.7%→80.4%）（[#2868](https://github.com/cocomhub/sproxy/issues/2868)） ([d645729](https://github.com/cocomhub/sproxy/commit/d64572966ca754e3148f543c2b2dfde246c86c58))
* **sync:** 补审查/审计转发、merge3 引擎回退与 RangeReadAll/区间读边界（86.3%→88.5%）（[#2888](https://github.com/cocomhub/sproxy/issues/2888)） ([a656077](https://github.com/cocomhub/sproxy/commit/a656077ac245c070ae91876e118cee441059362f))
* **tempclean:** 补周期清理入口 Start 的启动/间隔/停止/默认值分支（覆盖率 77.4%→93.4%）（[#2941](https://github.com/cocomhub/sproxy/issues/2941)） ([1792f3b](https://github.com/cocomhub/sproxy/commit/1792f3b96223efb75b06a41daacd12f230e43c54))
* **transfer:** 补 AutoRel/加密 writer/注册 panic/tar 条目/覆盖保护与清理分支（78.8%→90.5%）（[#2972](https://github.com/cocomhub/sproxy/issues/2972)） ([aa2be50](https://github.com/cocomhub/sproxy/commit/aa2be509ef0ff8f7ae4cc374280e181b3cca06bc))
* **trusted:** 覆盖率 75.7%→87.4%（两装饰器剩余能力转发 / 写读路径逐条守门 / writeMetaAfter） ([#2844](https://github.com/cocomhub/sproxy/issues/2844)) ([6a54b19](https://github.com/cocomhub/sproxy/commit/6a54b19ed6b2925c29be93b238ba5afe4491414e))
* **versioning:** 补恢复/删除/GC 编排 helper 分支（覆盖率 76.0%→86.5%）（[#2900](https://github.com/cocomhub/sproxy/issues/2900)） ([e681399](https://github.com/cocomhub/sproxy/commit/e6813991b425d2a4bf8736add920525961fc93e8))
* **versioning:** 覆盖率 69.0%→75.2%（恢复配额预留的净增量与回滚契约） ([#2744](https://github.com/cocomhub/sproxy/issues/2744)) ([d10b176](https://github.com/cocomhub/sproxy/commit/d10b176698e9167272200bdc4dfaec32a1a391db))
* **viperload:** 补构造选项透传/空 env 前缀/读入失败告警（覆盖率 75.0%→100%）（[#2865](https://github.com/cocomhub/sproxy/issues/2865)） ([b24e4f1](https://github.com/cocomhub/sproxy/commit/b24e4f14d4033026e1ff42ceb76ed2a650bd39b5))
* **volumecache:** 补 invalidate/persistPrivate/remoteHash/probe 分支；覆盖率 83.9%→84.9% ([#2964](https://github.com/cocomhub/sproxy/issues/2964)) ([0a0cb78](https://github.com/cocomhub/sproxy/commit/0a0cb78d4bc08822240ac10a3a0c88be31f97732))
* **volumecache:** 补错误映射/verify 视图/composite 卷事实分支；覆盖率 84.9%→86.1% ([#2976](https://github.com/cocomhub/sproxy/issues/2976)) ([239d848](https://github.com/cocomhub/sproxy/commit/239d848eb652e1ad2867be52c13d16fbfad7ad16))
* **volumeexport:** 导入条目落盘暂存，避免整批驻留内存 ([#2626](https://github.com/cocomhub/sproxy/issues/2626)) ([3978661](https://github.com/cocomhub/sproxy/commit/397866195b00765cb2a68ded4c0b39c0be54e050))
* **volumeexport:** 补齐导入错误分类/配额跳过/覆盖分支；覆盖率 82.5%→86.4% ([#2939](https://github.com/cocomhub/sproxy/issues/2939)) ([8264e50](https://github.com/cocomhub/sproxy/commit/8264e50abfad9f014855b761e91337e8a2ed27bc))
* **volumeinspect:** 覆盖率 69.8%→95.7%（访问器 nil 安全 / 审查错误映射 / trace 缓存容量） ([#2778](https://github.com/cocomhub/sproxy/issues/2778)) ([f6012f1](https://github.com/cocomhub/sproxy/commit/f6012f1c9c33556fd21a8bda9da7af893a3c9e24))
* **volume:** 补实例键/租户定位/路径归一/Shared/指纹比较等小函数（覆盖率 77.8%→95.4%）（[#2952](https://github.com/cocomhub/sproxy/issues/2952)） ([9582c24](https://github.com/cocomhub/sproxy/commit/9582c241e97aac23d8ce45982226fe57ac8489f2))
* **webdavtest:** MemFS 夹具补单层 ListDir / 目录 Rename / 哨兵语义（覆盖率 52.0%→95.1%）（[#2808](https://github.com/cocomhub/sproxy/issues/2808)） ([96ef2da](https://github.com/cocomhub/sproxy/commit/96ef2dafd11248746c71c71910f14f982e144abf))

## [0.32.0](https://github.com/cocomhub/sproxy/compare/v0.31.0...v0.32.0) (2026-12-20)


### Added

* **baidupcs:** 支持零字节文件（真 0 字节远端对象） ([#2523](https://github.com/cocomhub/sproxy/issues/2523)) ([4907112](https://github.com/cocomhub/sproxy/commit/4907112f0c3928e6136219ff4868e4aa0fea53ba))
* **chunk:** /download/chunk 复用 RangeIntent 支持小分块顺序提升 ([#2531](https://github.com/cocomhub/sproxy/issues/2531)) ([2693699](https://github.com/cocomhub/sproxy/commit/269369984f680b53a2375cc36027056a90468c31))
* **metrics:** RangeIntent 决策/请求字节/跳过原因接入 /metrics ([#2532](https://github.com/cocomhub/sproxy/issues/2532)) ([4916538](https://github.com/cocomhub/sproxy/commit/49165385d3da3ca93d1e34ab9917a9bada738897))
* **rename:** 外部卷支持目录重命名 ([#2537](https://github.com/cocomhub/sproxy/issues/2537)) ([319c00a](https://github.com/cocomhub/sproxy/commit/319c00a0514156c423de7e5501596ace3733ab5a))
* **s3:** CopyObject/UploadPartCopy 支持复制源条件头 ([#2547](https://github.com/cocomhub/sproxy/issues/2547)) ([adac61f](https://github.com/cocomhub/sproxy/commit/adac61f8074e7f004d5d1d27323b66c1e19838c7))
* **s3:** 支持 GetObjectAttributes 对象属性查询 ([#2548](https://github.com/cocomhub/sproxy/issues/2548)) ([1e5ad2a](https://github.com/cocomhub/sproxy/commit/1e5ad2a0bd616e5816c2e6246813919ce0610287))
* **s3:** 支持 UploadPartCopy 服务端分块复制 ([#2544](https://github.com/cocomhub/sproxy/issues/2544)) ([1dbf028](https://github.com/cocomhub/sproxy/commit/1dbf028cf13b0e215f7a70b6959d6ff10ecc6655))
* **secretdata:** 支持零字节文件（仅 meta 落盘） ([#2522](https://github.com/cocomhub/sproxy/issues/2522)) ([8caeed6](https://github.com/cocomhub/sproxy/commit/8caeed6054529ac02dcdec382c04048ef3d6a245))
* **share:** 分享链接支持单区间 Range 下载 ([#2535](https://github.com/cocomhub/sproxy/issues/2535)) ([b0173dd](https://github.com/cocomhub/sproxy/commit/b0173dd9457398f47d866d361823dc92ef6248d8))
* **share:** 多区间 Range 返回 multipart/byteranges ([#2538](https://github.com/cocomhub/sproxy/issues/2538)) ([b3bce7a](https://github.com/cocomhub/sproxy/commit/b3bce7adc056fac3c6699a6794fc6be175294744))
* **upload:** 上传记录可观测视图与卷归属回退 ([#2520](https://github.com/cocomhub/sproxy/issues/2520)) ([7c46a79](https://github.com/cocomhub/sproxy/commit/7c46a79140a47b6cb46539f7a4560932e1fdaac5))
* **upload:** 上传记录阶段耗时与 MD5 收敛统计 ([#2519](https://github.com/cocomhub/sproxy/issues/2519)) ([8358d69](https://github.com/cocomhub/sproxy/commit/8358d69606a8a433538777ec82d4b89325bcb76b))


### Fixed

* **audit-ui:** 无数据分块上传记录不显示 0/0 blob ([#2525](https://github.com/cocomhub/sproxy/issues/2525)) ([a1eea1f](https://github.com/cocomhub/sproxy/commit/a1eea1f1cbbf40a9e0a42ab54bbec761d1a62c62))
* **baidupcs:** 0 字节能力边界映射 400 + 延迟校验路径锁测 ([#2527](https://github.com/cocomhub/sproxy/issues/2527)) ([e075d02](https://github.com/cocomhub/sproxy/commit/e075d02ca318d77907f6973a2de8f9978b408278))
* **baidupcs:** 延迟批量校验大对象时登记 md5 未权威待复查 ([#2516](https://github.com/cocomhub/sproxy/issues/2516)) ([b8b66aa](https://github.com/cocomhub/sproxy/commit/b8b66aacb8823650d39deb05f7f9200af8ba286b))
* **cache:** 窗口落盘失败由静默降级为节流告警 ([#2536](https://github.com/cocomhub/sproxy/issues/2536)) ([ad7a88d](https://github.com/cocomhub/sproxy/commit/ad7a88d0444f333ca2167a8ee88d4a41bbf9f6ce))
* **client:** 0 字节文件分块上传/下载自动回落常规路径 ([#2524](https://github.com/cocomhub/sproxy/issues/2524)) ([f418c0f](https://github.com/cocomhub/sproxy/commit/f418c0fd1e3af750224a8fd92b4dccd23c0ca7b8))
* **cli:** 显式 --chunked=false 关闭大文件自动分块 ([#2541](https://github.com/cocomhub/sproxy/issues/2541)) ([102af06](https://github.com/cocomhub/sproxy/commit/102af06fb4a43cc617b974737b0a4b01fe1fe0ec))
* **download:** bytes=-0 返回 416 并覆盖 S3/remote 读面 ([#2534](https://github.com/cocomhub/sproxy/issues/2534)) ([e22d053](https://github.com/cocomhub/sproxy/commit/e22d053ac07e5cfd95ff7a60f0d3f19fee2ff2b7))
* **download:** 外部下载 ETag/校验和透出与顺序追踪加固 ([#2530](https://github.com/cocomhub/sproxy/issues/2530)) ([85915c9](https://github.com/cocomhub/sproxy/commit/85915c98ce49550897b928e4a2a72c76cd030845))
* **files:** 外部卷改名自动建父目录、mkdir 同名文件 409 与 force 覆盖 ([#2550](https://github.com/cocomhub/sproxy/issues/2550)) ([f433863](https://github.com/cocomhub/sproxy/commit/f43386394d2de53c761d8eabc7bbe3fc3a1eba7a))
* **files:** 拒绝目录移动到自身子树并避免脏父目录 ([#2549](https://github.com/cocomhub/sproxy/issues/2549)) ([83afc96](https://github.com/cocomhub/sproxy/commit/83afc96d8a461a40c917d6e7db02a5b332596631))
* **s3:** CopyObject 继承源 s3_etag 使复制结果与 HEAD 可用 ([#2542](https://github.com/cocomhub/sproxy/issues/2542)) ([161a4a0](https://github.com/cocomhub/sproxy/commit/161a4a016b5e206f079a27238c1e6d1c8b5a825d))
* **s3:** 修正 HEAD If-Modified-Since 判定并支持 GET/HEAD If-Match 412 ([#2545](https://github.com/cocomhub/sproxy/issues/2545)) ([2f762be](https://github.com/cocomhub/sproxy/commit/2f762bea78b64316e29ca977b5355a6ec2b15470))
* **s3:** 加密卷 GET 统一 ServeContent 支持 Range/Content-Length/条件请求 ([#2546](https://github.com/cocomhub/sproxy/issues/2546)) ([875588b](https://github.com/cocomhub/sproxy/commit/875588b7e842d4ee64118ee62d1a59cc13f45e45))
* **secretdata:** 冷区间读不再整块放大与缓存窗口二次放大 ([#2528](https://github.com/cocomhub/sproxy/issues/2528)) ([ba9aacc](https://github.com/cocomhub/sproxy/commit/ba9aacccacd989c444d2c637e50d4447f533a6ec))
* **secretdata:** 动态前瞻按窗口消费计速并平滑增长 ([#2543](https://github.com/cocomhub/sproxy/issues/2543)) ([b813b65](https://github.com/cocomhub/sproxy/commit/b813b65781694f9641f55ae32a796a58eff851fa))
* **secretdata:** 请求级 RangeIntent 消除中等 Range 放大并支持顺序小请求缓存 ([#2529](https://github.com/cocomhub/sproxy/issues/2529)) ([e20f7a8](https://github.com/cocomhub/sproxy/commit/e20f7a80da02561775a37533c51f9d75d0131df3))
* **secretdata:** 重命名/移动/复制后同步条目逻辑路径 ([#2533](https://github.com/cocomhub/sproxy/issues/2533)) ([1bc6c32](https://github.com/cocomhub/sproxy/commit/1bc6c32bd12eeb7224037476d28d4298ba787967))
* **share:** HEAD 不消耗访问计数并支持 Range 头响应 ([#2540](https://github.com/cocomhub/sproxy/issues/2540)) ([5a114a9](https://github.com/cocomhub/sproxy/commit/5a114a910e9a2913177732a810abce53262ec7ff))
* **webdav:** 修复零后缀 Range 与带 /dav 前缀的 MOVE/COPY Destination ([#2539](https://github.com/cocomhub/sproxy/issues/2539)) ([2abd54f](https://github.com/cocomhub/sproxy/commit/2abd54f6688efe0b1b92b6968b4a0565561bebd4))
* **web:** 上传表窄屏操作列宽度容下按钮 ([#2521](https://github.com/cocomhub/sproxy/issues/2521)) ([6803883](https://github.com/cocomhub/sproxy/commit/68038835e3aa1caf98feedd4b8c991766eb6e5fe))
* **web:** 刷新后按已保存卷加载文件列表 ([#2518](https://github.com/cocomhub/sproxy/issues/2518)) ([ece0eb7](https://github.com/cocomhub/sproxy/commit/ece0eb7366baf306d4e85eba743b239571fb76c0))


### Changed

* **dav:** 锁定 0 字节文件 WebDAV 全流程 ([#2526](https://github.com/cocomhub/sproxy/issues/2526)) ([336bb1d](https://github.com/cocomhub/sproxy/commit/336bb1d3f933237b47d961a9cc034e3ee059bf39))

## [0.31.0](https://github.com/cocomhub/sproxy/compare/v0.30.0...v0.31.0) (2026-12-18)


### Added

* **api:** 显式卷定位接口 + 用户维度卷命名空间设计（[#2455](https://github.com/cocomhub/sproxy/issues/2455)） ([5e341d0](https://github.com/cocomhub/sproxy/commit/5e341d081d9dd1364267807c7971f8ced54fafc5))
* **cache:** 运行期缓存池绑定、建卷缓存池选择、settings label_en 与文件操作显式卷（[#2454](https://github.com/cocomhub/sproxy/issues/2454)） ([1a0c868](https://github.com/cocomhub/sproxy/commit/1a0c8684078a3bf8358b0c675b7cec8a1fd71a0b))
* **volume:** 云下载与归档转存目标卷按 owner 解析 ([#2464](https://github.com/cocomhub/sproxy/issues/2464)) ([9d28987](https://github.com/cocomhub/sproxy/commit/9d289872732ef71717d3c04cbd3cac0c2f318367))
* **volume:** 分块修复与元审计预检优先按 owner 解析卷 ([#2466](https://github.com/cocomhub/sproxy/issues/2466)) ([2c80761](https://github.com/cocomhub/sproxy/commit/2c8076154204acd4e7987e15f16af9e1344377e7))
* **volume:** 剩余服务面 owner-scoped 查询扩展 + R85 按名查卷棘轮门禁（[#2460](https://github.com/cocomhub/sproxy/issues/2460)） ([e8f8038](https://github.com/cocomhub/sproxy/commit/e8f803807d5d4d1d45e1b07a597447648a1180a1))
* **volume:** 服务面按卷 owner 解析并清零 R85 存量 ([#2462](https://github.com/cocomhub/sproxy/issues/2462)) ([dc95d76](https://github.com/cocomhub/sproxy/commit/dc95d762b14d6ead94806e1e6cfbebcb45a2d58f))
* **volume:** 用户卷缓存按 owner 命名空间隔离 ([#2461](https://github.com/cocomhub/sproxy/issues/2461)) ([0a529a6](https://github.com/cocomhub/sproxy/commit/0a529a6a73150967c468fc83dfff76cf2b8a921f))
* **volume:** 用户卷设置持久化键 owner 隔离（P3 首批）（[#2458](https://github.com/cocomhub/sproxy/issues/2458)） ([6c0fe16](https://github.com/cocomhub/sproxy/commit/6c0fe16818adc96c221cae81cc80a402967aad9d))
* **volume:** 用户维度卷命名空间 P0 基础原语（Owner/VolumeKey/owner-scoped 查询）（[#2456](https://github.com/cocomhub/sproxy/issues/2456)） ([af947a3](https://github.com/cocomhub/sproxy/commit/af947a3ead71025a3776979234e7f81846d3be7d))
* **volume:** 用户维度卷命名空间 P1/P2 核心——同名用户卷隔离与全链路 owner-scoped（[#2457](https://github.com/cocomhub/sproxy/issues/2457)） ([2593193](https://github.com/cocomhub/sproxy/commit/2593193e97624bd05c41331c3f2bcb58450cd688))
* **volume:** 缺失卷歧义 fail-closed 并补齐 owner 解析边界 ([#2467](https://github.com/cocomhub/sproxy/issues/2467)) ([c99b3df](https://github.com/cocomhub/sproxy/commit/c99b3df5092c8f85f90481d43c6bd72c9d5f3998))
* **volume:** 跨节点读写面按 owner 候选解析同名卷 ([#2465](https://github.com/cocomhub/sproxy/issues/2465)) ([baf7377](https://github.com/cocomhub/sproxy/commit/baf7377918f281c1de2e850ec648191fca6c4956))
* **volume:** 迁移剩余按名卷查询并扩展 R85 门禁 ([#2463](https://github.com/cocomhub/sproxy/issues/2463)) ([87f8bfc](https://github.com/cocomhub/sproxy/commit/87f8bfc8912552cc144100871eb978a3e978671f))
* **webui:** v2 页面易用性与视觉精修 ([#2484](https://github.com/cocomhub/sproxy/issues/2484)) ([c76af5c](https://github.com/cocomhub/sproxy/commit/c76af5c11140eaeb21d014a1a4b687fdd6d3e59b))
* **web:** 新增首次使用引导（欢迎卡 + 向导弹层） ([#2469](https://github.com/cocomhub/sproxy/issues/2469)) ([49111e2](https://github.com/cocomhub/sproxy/commit/49111e250fd3ddfef7157a5b74a6108c490de83b))


### Fixed

* **cache:** 区间读远端大小不可判定时补记 miss 计量并修正过期注释 ([#2512](https://github.com/cocomhub/sproxy/issues/2512)) ([accd76f](https://github.com/cocomhub/sproxy/commit/accd76f78bf40b7af5bebb098067d657088ca422))
* **cache:** 空配置首个运行期缓存池补装装饰器并订正缓存绑定提示 ([#2468](https://github.com/cocomhub/sproxy/issues/2468)) ([d42cb34](https://github.com/cocomhub/sproxy/commit/d42cb34eb99680da85e71087f487d52176e8d196))
* **e2e:** 回收站/文件行等待排除「加载中…」占位行（修 onboarding 用例 flake） ([#2507](https://github.com/cocomhub/sproxy/issues/2507)) ([ffb8159](https://github.com/cocomhub/sproxy/commit/ffb8159cbc50db980e857579376db6165aa76ed2))
* **enclosure:** 封装卷封印拒绝 meta 写时如实返回 ErrSealed，不再静默吞成成功 ([#2480](https://github.com/cocomhub/sproxy/issues/2480)) ([8cc15ab](https://github.com/cocomhub/sproxy/commit/8cc15ab46d158c30a0e390d0afc7d075ee96c08f))
* **enclosure:** 跨 owner 同名封装卷按 owner 作用域解析声明 ([#2472](https://github.com/cocomhub/sproxy/issues/2472)) ([826de36](https://github.com/cocomhub/sproxy/commit/826de365dfa230e14cd76727daa818ed28182962))
* **files:** Exclusive 写本地卷按物理足迹结算配额 ([#2499](https://github.com/cocomhub/sproxy/issues/2499)) ([f3313f7](https://github.com/cocomhub/sproxy/commit/f3313f7ac8d7c3b11efc5d3acf6cbed63e816011))
* **files:** transform 派生下载关闭原文件句柄并补下载计量 ([#2510](https://github.com/cocomhub/sproxy/issues/2510)) ([cf671e4](https://github.com/cocomhub/sproxy/commit/cf671e48e3b69b49563411f76722ca70b5bb99da))
* **files:** WriteTarget 族外部卷写补记 per-owner 上传计量 ([#2491](https://github.com/cocomhub/sproxy/issues/2491)) ([68fb287](https://github.com/cocomhub/sproxy/commit/68fb287a456b75f942bd5744799f2fdac3ac982a))
* **files:** 分块 complete 配额结算按卷自报足迹（与写入侧同源） ([#2506](https://github.com/cocomhub/sproxy/issues/2506)) ([b0a1d1f](https://github.com/cocomhub/sproxy/commit/b0a1d1f7560993c00be4334ebb9d554a15b60454))
* **files:** 分块上传 complete 失败路径补记卷 IO ([#2490](https://github.com/cocomhub/sproxy/issues/2490)) ([cff875b](https://github.com/cocomhub/sproxy/commit/cff875be61845e4a1e2eacf853fa8a863098c096))
* **files:** 分块上传 complete 补记上传计量与卷 IO ([#2489](https://github.com/cocomhub/sproxy/issues/2489)) ([91f3803](https://github.com/cocomhub/sproxy/commit/91f3803ec7f993ccce276033379773524dfc1087))
* **files:** 分层嵌套版本目录 GC 枚举改用递归，卷级 retention 复用同一实现 ([#2483](https://github.com/cocomhub/sproxy/issues/2483)) ([2ea1b63](https://github.com/cocomhub/sproxy/commit/2ea1b63db5d0d6ad457e767eff17f7b7c950ee42))
* **files:** 块级写会话接入 owner 配额双账本并修复超时会话表泄漏 ([#2485](https://github.com/cocomhub/sproxy/issues/2485)) ([315b9af](https://github.com/cocomhub/sproxy/commit/315b9af2da64214621b32e969e6c48a75e0eecb8))
* **files:** 外部卷上传不再重复全局上传计量 ([#2488](https://github.com/cocomhub/sproxy/issues/2488)) ([152f03b](https://github.com/cocomhub/sproxy/commit/152f03b0e2b040c70cad2e4ef68374e92a3768c3))
* **files:** 外部卷写失败的错误归类收口到单一实现（能力边界 400 / 后端不可达 502 / 封印 409） ([#2481](https://github.com/cocomhub/sproxy/issues/2481)) ([e57ef28](https://github.com/cocomhub/sproxy/commit/e57ef289813d23f7f45ffdec307efcc69ea8f47c))
* **files:** 外部卷分块下载补齐 per-owner 下载计量 ([#2487](https://github.com/cocomhub/sproxy/issues/2487)) ([e0c733f](https://github.com/cocomhub/sproxy/commit/e0c733f3f4a3d5e083de3a2a58220cac6e709e01))
* **files:** 外部卷零字节文件分块下载不再返回非法 Content-Range ([#2482](https://github.com/cocomhub/sproxy/issues/2482)) ([9eac454](https://github.com/cocomhub/sproxy/commit/9eac4542245e01a7bc2e70b274f5f6dded94a7fe))
* **files:** 统一写内核本地卷写面上报上传计量（与外部卷同源） ([#2508](https://github.com/cocomhub/sproxy/issues/2508)) ([47279d9](https://github.com/cocomhub/sproxy/commit/47279d9b72585e0be7a908fa0c73594218cef517))
* **mesh:** AutoRegister 系列用例有界等待节点入表，消除时序抖动 ([#2494](https://github.com/cocomhub/sproxy/issues/2494)) ([da132f4](https://github.com/cocomhub/sproxy/commit/da132f457544acec5623d2265c9c87fc2d80542b))
* **onboarding:** CLI 简单模式注册与零配置引导、schema label_en、一次性密钥展示修复（[#2452](https://github.com/cocomhub/sproxy/issues/2452)） ([962aa85](https://github.com/cocomhub/sproxy/commit/962aa85f22f229b132bb14dff1487eec38132b79))
* **onboarding:** 空配置新用户注册/登录、建卷、缓存池与删除全流程可用（[#2449](https://github.com/cocomhub/sproxy/issues/2449)） ([3b9628e](https://github.com/cocomhub/sproxy/commit/3b9628e2ae363bc51ff8fecb15c3cbaac01ba9d5))
* **secrets:** 列表回显 secret_url 引用以启用删除保护 ([#2477](https://github.com/cocomhub/sproxy/issues/2477)) ([bb9b5df](https://github.com/cocomhub/sproxy/commit/bb9b5dfcd544609f1eeb5e5c69fdd874653fa708))
* **secrets:** 后端拦截删除被卷引用的默认密钥 ([#2476](https://github.com/cocomhub/sproxy/issues/2476)) ([31de8eb](https://github.com/cocomhub/sproxy/commit/31de8eb768ed7b74f7a4bd4f505e4c6f204a3f48))
* **server:** 显式卷写路由 ACL/未知卷拒绝映射为契约错误 ([#2513](https://github.com/cocomhub/sproxy/issues/2513)) ([69a399f](https://github.com/cocomhub/sproxy/commit/69a399f4eac9f89fb2eb7a496d11bc6bd0ae376f))
* **server:** 脱敏跨 owner 冲突并补齐外部卷健康探测 ([#2473](https://github.com/cocomhub/sproxy/issues/2473)) ([b303bd0](https://github.com/cocomhub/sproxy/commit/b303bd0050a94c456e9bc63719ef8330869aa2e0))
* **share:** 分享直链原始流式下发接带宽限速与下载计量（[#2514](https://github.com/cocomhub/sproxy/issues/2514)） ([6870ab5](https://github.com/cocomhub/sproxy/commit/6870ab541c45465f1956db9cfe74dd1275ca2edb))
* **volumehealth:** 探针未实现(ErrUnsupported)进短时缓存，避免每次 State 重探 ([#2500](https://github.com/cocomhub/sproxy/issues/2500)) ([a725d84](https://github.com/cocomhub/sproxy/commit/a725d84460a28697eb8e6f373771e6b3348591ba))
* **volumestate:** stateGenOf 逐层下探装饰链找内层 StateGeneration ([#2502](https://github.com/cocomhub/sproxy/issues/2502)) ([a1eba83](https://github.com/cocomhub/sproxy/commit/a1eba839cd0d115c2498dca292868481a0ad1c19))
* **volumestate:** 失效同步清理落盘快照的子树与祖先 ([#2503](https://github.com/cocomhub/sproxy/issues/2503)) ([f5e8c8c](https://github.com/cocomhub/sproxy/commit/f5e8c8c799e87e4885edeb8d7077013c339c66f2))
* **volume:** 封装/加密后端转发健康探测能力 ([#2475](https://github.com/cocomhub/sproxy/issues/2475)) ([ce884dd](https://github.com/cocomhub/sproxy/commit/ce884dd51735bfd37f2f19857ee4f5968424e0cc))
* **volume:** 用户卷删除按 owner 清理设置并避免误清同名卷缓存事实（[#2459](https://github.com/cocomhub/sproxy/issues/2459)） ([2b89cf7](https://github.com/cocomhub/sproxy/commit/2b89cf75e51f1f81ef0768f645d77405786010d3))
* **webui:** 主内容改用 &lt;main&gt; 地标（Lighthouse a11y 100）+ 登记 Lighthouse 基线 ([#2495](https://github.com/cocomhub/sproxy/issues/2495)) ([4ab3b01](https://github.com/cocomhub/sproxy/commit/4ab3b0147aa066e45e1cb4b225e7efdbd699f1e9))
* **webui:** 卷异步到达后重算文件页空态，修空目录出路按钮永久 hidden ([#2493](https://github.com/cocomhub/sproxy/issues/2493)) ([fad7250](https://github.com/cocomhub/sproxy/commit/fad7250a89a9b9fc45cc09b7a2996f23a1280934))
* **webui:** 新人实测体验修正：回收站展示名、删除确认文案、缓存用量与注册凭据复制（[#2453](https://github.com/cocomhub/sproxy/issues/2453)） ([da4f7e8](https://github.com/cocomhub/sproxy/commit/da4f7e875afc40d1c4c5d739e8d6f2693aba5b4f))
* **webui:** 空配置新手的注册指引、建卷提示与卷上下文（[#2451](https://github.com/cocomhub/sproxy/issues/2451)） ([e89ff52](https://github.com/cocomhub/sproxy/commit/e89ff5227105bf90aa2c38df942466d4cb269ef8))
* **web:** 保留一次性注册凭据并完善建卷/密钥体验 ([#2474](https://github.com/cocomhub/sproxy/issues/2474)) ([5477e0c](https://github.com/cocomhub/sproxy/commit/5477e0c2eff622b60c1ad859abb7547e4f2aae4f))
* **web:** 首次引导建卷预设目标补全子目录并隔离匿名完成事件 ([#2470](https://github.com/cocomhub/sproxy/issues/2470)) ([50f8f96](https://github.com/cocomhub/sproxy/commit/50f8f96c8e91c729b9157b8f94af1d85427c1c9d))
* **enclosure,volumestate:** 修复封印 sidecar 写面绕过与卷状态缓存计量漂移 ([#2478](https://github.com/cocomhub/sproxy/issues/2478)) ([ebd3919](https://github.com/cocomhub/sproxy/commit/ebd39191bc41e3448fe8450af92a9ab7c87d917c))


### Changed

* **cache:** 校正成组淘汰语义注释并删除失效死代码 ([#2479](https://github.com/cocomhub/sproxy/issues/2479)) ([d3627c0](https://github.com/cocomhub/sproxy/commit/d3627c074fec2030120937705dc0782b977656d6))
* **docs:** 权威文档纠偏与索引补全（含运行时治理/GitHub 故障经验提炼）([#2515](https://github.com/cocomhub/sproxy/issues/2515)) ([be85629](https://github.com/cocomhub/sproxy/commit/be85629b2d679725f81b0a2af44e6e079996ba05))
* **feature-review:** 功能对抗审查全记录——批次 1-13（roadmap 20 项 + 新实现 34 项） ([#509](https://github.com/cocomhub/sproxy/issues/509)) ([269a986](https://github.com/cocomhub/sproxy/commit/269a986e1d0ca4411ea5181c95c04425771eeeb3))
* **skill:** 增加全新部署与首次引导验收技能 ([#2471](https://github.com/cocomhub/sproxy/issues/2471)) ([6ddaaa8](https://github.com/cocomhub/sproxy/commit/6ddaaa8fd17c68a1ebf39a2a14879ee6e28d01b8))
* **webui:** index.html 内联宽度收敛为 .w-N 工具类并补门禁 ([#2498](https://github.com/cocomhub/sproxy/issues/2498)) ([23ce050](https://github.com/cocomhub/sproxy/commit/23ce0500e8bdc37afc034367af7bebf7a6e8e4ed))
* **webui:** index.html 剩余内联样式收敛为类并升级为「禁止内联」门禁 ([#2501](https://github.com/cocomhub/sproxy/issues/2501)) ([85540d9](https://github.com/cocomhub/sproxy/commit/85540d9b62945f6c0e8c6ea012938238cc1ba38b))
* **webui:** 为 7 个核心视图模块的纯函数补行为单测 ([#2504](https://github.com/cocomhub/sproxy/issues/2504)) ([5ec931b](https://github.com/cocomhub/sproxy/commit/5ec931b8c89124e6674dc763db62cae309348640))
* **webui:** 建立 v2 生产 P0 追踪机制，收敛 cutover §5.1 豁免 ([#2497](https://github.com/cocomhub/sproxy/issues/2497)) ([43869fc](https://github.com/cocomhub/sproxy/commit/43869fc4e38ccee1b8afe8766278f87bfa33c36b))
* **webui:** 拆分 cache-pools.js 纯函数层到 cache-pools-format.js ([#2505](https://github.com/cocomhub/sproxy/issues/2505)) ([3856dbc](https://github.com/cocomhub/sproxy/commit/3856dbc46e26311d009def09524de3550c0fb7fb))
* **webui:** 拆分 cloud-tasks.js 纯函数层到 cloud-tasks-format.js ([#2509](https://github.com/cocomhub/sproxy/issues/2509)) ([1c183c1](https://github.com/cocomhub/sproxy/commit/1c183c1c27d7124756a7be2792f636d810b6b699))
* **webui:** 拆分 console.js 纯函数层到 console-format.js ([#2511](https://github.com/cocomhub/sproxy/issues/2511)) ([4750b00](https://github.com/cocomhub/sproxy/commit/4750b00ee0f15d4b530c0eecc96139eaf5473a44))
* **webui:** 移除 v1 旧页，/ 与 /ui/ 统一 301 到 /ui/v2/（前端收敛单轨） ([#2492](https://github.com/cocomhub/sproxy/issues/2492)) ([3a83cef](https://github.com/cocomhub/sproxy/commit/3a83ceff8c82617e89ab46e2458730351c0d7281))

## [0.30.0](https://github.com/cocomhub/sproxy/compare/v0.29.0...v0.30.0) (2026-12-14)


### Added

* **archcheck:** R81 同族变体棘轮 + 迁移 relaystream 中继测试（第 4 批）（[#2306](https://github.com/cocomhub/sproxy/issues/2306)） ([8994d11](https://github.com/cocomhub/sproxy/commit/8994d11534bc13a80979931105d84755ed94f3a8))
* **cli:** --skip-existing 支持单文件下载 ([#2382](https://github.com/cocomhub/sproxy/issues/2382)) ([db2fffb](https://github.com/cocomhub/sproxy/commit/db2fffb35a1ac97978fcfd333fa01d3495abb8f1))
* **cli,client:** `upload --skip-existing`（目标已存在时跳过而非失败） ([#2321](https://github.com/cocomhub/sproxy/issues/2321)) ([47eff96](https://github.com/cocomhub/sproxy/commit/47eff96ce19417f010e2d250a18632c9b9a3f1dc))
* **cli:** `--json` 部分失败时把已成功项统计合并进**错误对象** ([#2425](https://github.com/cocomhub/sproxy/issues/2425)) ([4e231c1](https://github.com/cocomhub/sproxy/commit/4e231c1318ed63b179c3f8f826b682394432dee0))
* **cli:** `download --jobs/-r/--manifest` **逐文件输出 + 传输统计**（与 upload 对称） ([#2251](https://github.com/cocomhub/sproxy/issues/2251)) ([b60f373](https://github.com/cocomhub/sproxy/commit/b60f3736a6e9f937ac8ec2d5de753b6f2ac16811))
* **cli:** `download -r --skip-existing`（本地已有且大小一致则跳过） ([#2332](https://github.com/cocomhub/sproxy/issues/2332)) ([187ac9a](https://github.com/cocomhub/sproxy/commit/187ac9af525e9375b1fdc6cc1949b700d0b0768a))
* **cli:** E2EE 上传**加密缓存**（续传可复用 + 纳入临时清理） ([#2262](https://github.com/cocomhub/sproxy/issues/2262)) ([3bede0b](https://github.com/cocomhub/sproxy/commit/3bede0b867ba850ead5730f9dff6e465751eeca7))
* **cli:** files[].remote 统一记录远端路径 ([#2420](https://github.com/cocomhub/sproxy/issues/2420)) ([da036f2](https://github.com/cocomhub/sproxy/commit/da036f2747fa21353c51fdafef38631d1c2ba5f5))
* **cli:** 上传全部被跳过时输出「无需上传」总结（与下载对称） ([#2409](https://github.com/cocomhub/sproxy/issues/2409)) ([42e1cb9](https://github.com/cocomhub/sproxy/commit/42e1cb994359d070848fc91306dcaa616f759e54))
* **cli:** 上传结果语义可见（新建/覆盖/秒传）+ 统计「秒传 N」 ([#2343](https://github.com/cocomhub/sproxy/issues/2343)) ([573361a](https://github.com/cocomhub/sproxy/commit/573361a6503e8be58f883aef6307da0c375fcedf))
* **cli:** 批量串行时提示可用 --jobs（实测快 2×） ([#2406](https://github.com/cocomhub/sproxy/issues/2406)) ([e53d81f](https://github.com/cocomhub/sproxy/commit/e53d81f50cdbcb9e5f1492926ace2ac06e977379))
* **cli:** 批量部分失败时仍输出**已成功项**的统计（文本模式） ([#2411](https://github.com/cocomhub/sproxy/issues/2411)) ([3af3827](https://github.com/cocomhub/sproxy/commit/3af38276eb2a543b932a05acf265bc03d6354d72))
* **cli:** 统计增加 `skipped_files`（脚本可审计「哪些没传/没下」） ([#2390](https://github.com/cocomhub/sproxy/issues/2390)) ([142c469](https://github.com/cocomhub/sproxy/commit/142c4696b96cbfe04582ef1f521f4b5400044578))
* **server:** checksum 台账重建 HTTP 面归域 fileops（Phase 6 P6-2b） ([#2443](https://github.com/cocomhub/sproxy/issues/2443)) ([f5ce895](https://github.com/cocomhub/sproxy/commit/f5ce895c72d1f4fc7339eb0f6b3e350f6b6c3f2d))
* **server:** verify 巡检与文件 meta 读写 HTTP 面归域（Phase 6 P6-2）（[#2441](https://github.com/cocomhub/sproxy/issues/2441)） ([c39c0d0](https://github.com/cocomhub/sproxy/commit/c39c0d0f7158579e3c8024ec167b5609e9d205ed))
* **server:** 文件操作 HTTP 面归域 pkg/server/fileops（Phase 6 P6-1）（[#2436](https://github.com/cocomhub/sproxy/issues/2436)） ([4ecf414](https://github.com/cocomhub/sproxy/commit/4ecf4146dcedd7daa97696186793166a3882cae0))
* **server:** 通用 URL 解析入口归域 externalsource（Phase 6 P6-3）（[#2445](https://github.com/cocomhub/sproxy/issues/2445)） ([f13dace](https://github.com/cocomhub/sproxy/commit/f13dace638a1ed45786c2a8daacd4e3158081a47))
* **volume:** Phase4-P2-1 抽 volume.Resolver（owner+rel → 卷/租户唯一实现）+ 新旧对照测试（[#2279](https://github.com/cocomhub/sproxy/issues/2279)） ([cddec8c](https://github.com/cocomhub/sproxy/commit/cddec8c82e9ccd626994891c6fa18562de1e2c56))
* **webui-v2:** 事项页筛选进 URL（与传输页/审计页同口径） ([#2438](https://github.com/cocomhub/sproxy/issues/2438)) ([51359e9](https://github.com/cocomhub/sproxy/commit/51359e9523852417f9a554cd7249c51624ec8e03))
* **webui-v2:** 任务行标出「产物已清理」（记录保留但内容已没） ([#2283](https://github.com/cocomhub/sproxy/issues/2283)) ([5556058](https://github.com/cocomhub/sproxy/commit/5556058431b8a8e42ef6d926d664d8422e0b4ae0))
* **webui-v2:** 任务详情补「记录保留至」（服务端 expires_at 之前完全没展示） ([#2447](https://github.com/cocomhub/sproxy/issues/2447)) ([771ac00](https://github.com/cocomhub/sproxy/commit/771ac009de392e8592b1f20035b9bba26b09ad5a))
* **webui-v2:** 命令面板 Home/End + 关闭焦点兜底；空目录给上传/新建目录出路 ([#2431](https://github.com/cocomhub/sproxy/issues/2431)) ([ecc9f1d](https://github.com/cocomhub/sproxy/commit/ecc9f1da48e1b0c59ac12b4c3ba4638712cf2c90))
* **webui-v2:** 文件页搜索词进 URL（刷新/复制链接/回退不丢筛选） ([#2276](https://github.com/cocomhub/sproxy/issues/2276)) ([6132e96](https://github.com/cocomhub/sproxy/commit/6132e9630799cfe694e0d05286fa9d3505b069c5))
* **webui-v2:** 筛选无结果时给「清除筛选」按钮（状态/控件/URL 一起复位） ([#2435](https://github.com/cocomhub/sproxy/issues/2435)) ([2d30557](https://github.com/cocomhub/sproxy/commit/2d305574ba60fe374945536b3eef7da99c042bb8))
* **webui-v2:** 设置面板保存按钮按「是否改动」启用 + 修保存成功后又变可点 ([#2424](https://github.com/cocomhub/sproxy/issues/2424)) ([22bfd20](https://github.com/cocomhub/sproxy/commit/22bfd205cadf1c90c82a6e776e292eb06a75b3b7))


### Fixed

* **backupview:** 审计 sink 未注入时 RecordAudit panic + 覆盖率 50.3%→57.4% ([#2389](https://github.com/cocomhub/sproxy/issues/2389)) ([e763f32](https://github.com/cocomhub/sproxy/commit/e763f327e924c7ccdc004d73d81e018724eadc2c))
* **baidupcs:** 0 字节上传**前置拒绝**（百度不创建空对象，此前重传 3 次后 500） ([#2293](https://github.com/cocomhub/sproxy/issues/2293)) ([af3da4c](https://github.com/cocomhub/sproxy/commit/af3da4c679da0fab464d976329964ed181e7af1f))
* **baidupcs:** 0 字节文件上传后复核不再误判（此前重传 3 次后 500） ([#2290](https://github.com/cocomhub/sproxy/issues/2290)) ([eb65b3e](https://github.com/cocomhub/sproxy/commit/eb65b3ed80f3ac2b03584464595415726a7acce2))
* **capacity:** 写失败结算重复删除同一对象 + 覆盖率 62.6%→65.1%（[#2322](https://github.com/cocomhub/sproxy/issues/2322)） ([1b53cbd](https://github.com/cocomhub/sproxy/commit/1b53cbd6c187336f00700d8033bc6fc5cb87c2fd))
* **capacity:** 账本合并锁惰性初始化是 DATA RACE（并发建卷/装配即触发） ([#2423](https://github.com/cocomhub/sproxy/issues/2423)) ([e2e6900](https://github.com/cocomhub/sproxy/commit/e2e6900b64c5d84e05acc7151901e74149a626b5))
* **cli,client:** `Skipped` 的 JSON tag 撞名 + 哨兵前置破坏错误文案 ([#2324](https://github.com/cocomhub/sproxy/issues/2324)) ([3237cf5](https://github.com/cocomhub/sproxy/commit/3237cf5630149c782d4a1223248d3c1d7e6e9493))
* **cli,client:** E2EE 加密上传记录**源文件 mtime**（此前是加密时刻） ([#2267](https://github.com/cocomhub/sproxy/issues/2267)) ([4e4e3e4](https://github.com/cocomhub/sproxy/commit/4e4e3e47762b1320f7edaf41c32525638133e576))
* **cli:** `--decrypt` 覆盖**所有**下载路径（此前 chunked / -r / --manifest 静默忽略） ([#2254](https://github.com/cocomhub/sproxy/issues/2254)) ([cef8549](https://github.com/cocomhub/sproxy/commit/cef8549f5480b40e02ab8a24ab704d82f243b766))
* **cli:** `--e2ee-key` 必须配 `--encrypt`/`--decrypt`（此前静默忽略） ([#2261](https://github.com/cocomhub/sproxy/issues/2261)) ([2655999](https://github.com/cocomhub/sproxy/commit/2655999bad0afa71502d7306aa29f8048b99b4df))
* **cli:** `--json` 时 **stdout 只放 JSON**（人类进度行改走 stderr） ([#2302](https://github.com/cocomhub/sproxy/issues/2302)) ([7aef087](https://github.com/cocomhub/sproxy/commit/7aef087848c6304487845c30fc3be4003900f1e8))
* **cli:** `--offset/--length` 与 `--with-meta` **互斥**（片段内容 + 完整元信息 = 不一致） ([#2266](https://github.com/cocomhub/sproxy/issues/2266)) ([8c44d19](https://github.com/cocomhub/sproxy/commit/8c44d195d28009ccc0b87c0ba9bfc5419e537d13))
* **cli:** `--skip-existing` 与 `--offset/--length` 互斥（语义冲突） ([#2386](https://github.com/cocomhub/sproxy/issues/2386)) ([219d475](https://github.com/cocomhub/sproxy/commit/219d475434d30920efc6a2197be5513d7b76f65e))
* **cli:** `--skip-existing` 的 help 文案与实际语义对齐 ([#2417](https://github.com/cocomhub/sproxy/issues/2417)) ([68c834a](https://github.com/cocomhub/sproxy/commit/68c834a2e15e2b443836db50e90f2716cb6123de))
* **cli:** `download --skip-existing` **从未注册**到命令（功能静默无效） ([#2335](https://github.com/cocomhub/sproxy/issues/2335)) ([41cf216](https://github.com/cocomhub/sproxy/commit/41cf21617d22770f8c6e7331d491844cd13f8908))
* **cli:** `download -r` 全部跳过时误报「远端目录为空或不存在」 ([#2337](https://github.com/cocomhub/sproxy/issues/2337)) ([980f269](https://github.com/cocomhub/sproxy/commit/980f269785abd2eb4d00b05d5682acde6e0a9010))
* **cli:** `download -r` 的**统计打印回归丢失**（--json 时 stdout 为空） ([#2304](https://github.com/cocomhub/sproxy/issues/2304)) ([9901bad](https://github.com/cocomhub/sproxy/commit/9901bada4f21692fb91613b1c242798fdf54eac0))
* **cli:** `download` 冲突参数组合**显式报错**（此前静默忽略） ([#2259](https://github.com/cocomhub/sproxy/issues/2259)) ([d0a5c06](https://github.com/cocomhub/sproxy/commit/d0a5c06f8f003ed1b43ad178cce0d186757f9816))
* **cli:** `meta set` 未解析卷 URI（路径被拼上 cwd，服务端 409） ([#2249](https://github.com/cocomhub/sproxy/issues/2249)) ([8e330af](https://github.com/cocomhub/sproxy/commit/8e330afdb7d7844f8f712abe73ba6000c08ccbe1))
* **cli:** `upload --encrypt` 覆盖**分块路径**（此前 --chunked/大文件上传明文） ([#2255](https://github.com/cocomhub/sproxy/issues/2255)) ([efd0c70](https://github.com/cocomhub/sproxy/commit/efd0c706014cae3e8b2c316cd6955c2f573403da))
* **cli:** `upload -r` 空目录**不再静默成功**（与 `download -r` 对称） ([#2277](https://github.com/cocomhub/sproxy/issues/2277)) ([12157f6](https://github.com/cocomhub/sproxy/commit/12157f6f11ce2015484bfc61c123c33b13a6fca4))
* **cli:** `upload` 预检**远端路径冲突**（多个本地文件写到同一远端路径） ([#2316](https://github.com/cocomhub/sproxy/issues/2316)) ([9c59b89](https://github.com/cocomhub/sproxy/commit/9c59b898d9f9d4751bff4b558de74b7bccde4670))
* **cli:** E2EE 加密缓存键加**内容指纹**（防上传旧密文） ([#2357](https://github.com/cocomhub/sproxy/issues/2357)) ([dee3c16](https://github.com/cocomhub/sproxy/commit/dee3c16e234e9984b87bbee4cb7cdf541df3cb13))
* **client:** 409「已存在」提示不再断言「内容不同」（真机相同内容也 409） ([#2345](https://github.com/cocomhub/sproxy/issues/2345)) ([0fcad0e](https://github.com/cocomhub/sproxy/commit/0fcad0e78309ef8cdea3edc912e50f099c16f201))
* **client:** 413 自动转分块时透传源 mtime（E2EE 上传记录错误时间） ([#2350](https://github.com/cocomhub/sproxy/issues/2350)) ([cace552](https://github.com/cocomhub/sproxy/commit/cace552efe665c0740905e4d655c1076a506b4ef))
* **client:** 普通上传的 409 也带指路文案（与分块路径同一实现） ([#2346](https://github.com/cocomhub/sproxy/issues/2346)) ([e1e623f](https://github.com/cocomhub/sproxy/commit/e1e623f92d9f269f98ca1bb6457679e234452f90))
* **cli:** meta 相关失败也带文件路径 ([#2374](https://github.com/cocomhub/sproxy/issues/2374)) ([4f35dee](https://github.com/cocomhub/sproxy/commit/4f35deeb12e57caf4bde576168673809e1400055))
* **cli:** skipped_files 按路径稳定排序 ([#2394](https://github.com/cocomhub/sproxy/issues/2394)) ([f774358](https://github.com/cocomhub/sproxy/commit/f774358a75a7c9922f7e55dd153d865d8663e022))
* **cli:** 上传/下载**参数顺序写反**时给出指路（此前误导为「文件不存在」） ([#2312](https://github.com/cocomhub/sproxy/issues/2312)) ([276bf15](https://github.com/cocomhub/sproxy/commit/276bf15ef4d085d63d3fe3fce8824f0d52561f2e))
* **cli:** 上传错误不再重复「上传失败」前缀 ([#2366](https://github.com/cocomhub/sproxy/issues/2366)) ([624ce39](https://github.com/cocomhub/sproxy/commit/624ce39eb272ed285142248758062577a2e79130))
* **cli:** 上传错误里的文件路径只出现**一次**（单一前缀层） ([#2368](https://github.com/cocomhub/sproxy/issues/2368)) ([881a3e8](https://github.com/cocomhub/sproxy/commit/881a3e8bc64121b5d604aa1b96061d4d4e82beb3))
* **cli:** 下载侧分块专属参数也要求 `--chunked`（与上传对称） ([#2363](https://github.com/cocomhub/sproxy/issues/2363)) ([35d7a79](https://github.com/cocomhub/sproxy/commit/35d7a79f7ea6d8c823d136c4abd90d17448a1a80))
* **cli:** 下载清单预检 `..` 段（含行号）+ 文档说明纯路径的卷判定 ([#2432](https://github.com/cocomhub/sproxy/issues/2432)) ([1085784](https://github.com/cocomhub/sproxy/commit/1085784af5810d42312f1cd0466bbc74bafae644))
* **cli:** 下载解密的**可诊断错误** + 分块数计算去掉额外远端 Stat ([#2264](https://github.com/cocomhub/sproxy/issues/2264)) ([8a5f502](https://github.com/cocomhub/sproxy/commit/8a5f502ae93e6979ee66b435dccadb640d626e7f))
* **cli:** 下载错误也用**单一前缀层**（与上传同构） ([#2369](https://github.com/cocomhub/sproxy/issues/2369)) ([02faf52](https://github.com/cocomhub/sproxy/commit/02faf52bc82d708aa8423ef5fa1100ef1f51d53f))
* **cli:** 传输统计 `files` **按路径稳定排序**（并发输出可复现） ([#2297](https://github.com/cocomhub/sproxy/issues/2297)) ([2f2f1e5](https://github.com/cocomhub/sproxy/commit/2f2f1e593debcb0b908360008eba769ad65c586b))
* **cli:** 分块专属参数必须配 --chunked（否则静默无效） ([#2361](https://github.com/cocomhub/sproxy/issues/2361)) ([420c6dd](https://github.com/cocomhub/sproxy/commit/420c6dde3fe237b721de8aa1c8f27881bc2ef819))
* **cli:** 单文件 `--json` 的**字节进度**与侧车提示改走 stderr ([#2305](https://github.com/cocomhub/sproxy/issues/2305)) ([e7c2e23](https://github.com/cocomhub/sproxy/commit/e7c2e235e8c5b1eed48936dbbfb91ebb8540e549))
* **cli:** 单文件 `--skip-existing --json` 输出空 stdout（`--json` 契约缺口） ([#2384](https://github.com/cocomhub/sproxy/issues/2384)) ([ee56d1b](https://github.com/cocomhub/sproxy/commit/ee56d1b914c7669f7e977a28f10f3942d981e542))
* **cli:** 并发上传失败汇总带**原因**（与下载对称） ([#2364](https://github.com/cocomhub/sproxy/issues/2364)) ([9a30c41](https://github.com/cocomhub/sproxy/commit/9a30c41b310d7507a0220e00ede0f3ee0ae64d99))
* **cli:** 并发下载的**进度关闭失效**（接口签名少参数，断言恒 false） ([#2252](https://github.com/cocomhub/sproxy/issues/2252)) ([14743a9](https://github.com/cocomhub/sproxy/commit/14743a9cf3178b4b54b1e26b0cd4fc9f1d53f26a))
* **cli:** 清单 local 为目录时**带行号指路** + 侧车 size 兜底 + 构造器收敛 ([#2272](https://github.com/cocomhub/sproxy/issues/2272)) ([e1e49e9](https://github.com/cocomhub/sproxy/commit/e1e49e9855fb6fef393b4e3fc511826a1a6e1121))
* **cli:** 清单下载部分失败时也输出已成功项统计（补齐第三条路径） ([#2428](https://github.com/cocomhub/sproxy/issues/2428)) ([5e4683b](https://github.com/cocomhub/sproxy/commit/5e4683bdbe601e1f9fcd91c592240e060502c912))
* **cli:** 补上 upload 部分失败时的统计输出（[#2411](https://github.com/cocomhub/sproxy/issues/2411) 的 upload 侧未生效） ([#2414](https://github.com/cocomhub/sproxy/issues/2414)) ([28beaf2](https://github.com/cocomhub/sproxy/commit/28beaf247976e499268890802ff318386992f32b))
* **cli:** 跳过的文件仍写 meta 侧车 + `--skip-existing` 与 `--decrypt` 互斥 ([#2353](https://github.com/cocomhub/sproxy/issues/2353)) ([69bd3d6](https://github.com/cocomhub/sproxy/commit/69bd3d6e523c3993ecf0e965779d245f279dc24b))
* **cli:** 递归上传「全被跳过」的报错文案要说明跳过了什么 ([#2379](https://github.com/cocomhub/sproxy/issues/2379)) ([f98ec39](https://github.com/cocomhub/sproxy/commit/f98ec3937ce15d18d85867f17ba2ac8cd52fcbc7))
* **cli:** 递归上传跳过本地传输残留（`.part`）+ 全部跳过时文案 ([#2341](https://github.com/cocomhub/sproxy/issues/2341)) ([40a9188](https://github.com/cocomhub/sproxy/commit/40a918839d1ffbc3a526ff9984095b0605ce2e48))
* **cloud:** 源 404 归类 + 任务详情「最后阶段」 + 英文模式中文残留 ([#2362](https://github.com/cocomhub/sproxy/issues/2362)) ([d066620](https://github.com/cocomhub/sproxy/commit/d0666201eb3bbad3e5de9244cd3b4d107e81a37a))
* **e2e:** 「等在途请求归零」的辅助函数从未生效（读 window. 而变量是顶层 let） ([#2404](https://github.com/cocomhub/sproxy/issues/2404)) ([974f3f2](https://github.com/cocomhub/sproxy/commit/974f3f262b521d4a0a502a24e21872849cea44e4))
* **enclosure:** ListDirWithMD5 漏映射区域前缀（封装卷列举越界）+ 覆盖率 56.6%→63.6%（[#2318](https://github.com/cocomhub/sproxy/issues/2318)） ([fee40f4](https://github.com/cocomhub/sproxy/commit/fee40f46dc89c6005cf29b7d8080d3a05200427a))
* **externalsource:** AssertDirectURL 返回值必须先判 nil（否则外部卷下载 panic） ([#2380](https://github.com/cocomhub/sproxy/issues/2380)) ([63a543e](https://github.com/cocomhub/sproxy/commit/63a543e0afcadd7ac7ebb48e1bbca91eb7b15836))
* **files:** 「卷不支持该操作」两条写路径**都映射 400**（此前只有一条） ([#2285](https://github.com/cocomhub/sproxy/issues/2285)) ([3b40a49](https://github.com/cocomhub/sproxy/commit/3b40a49e31272ac44694b46f95b717460a629039))
* **files:** 0 字节上传统一 400 拒绝（此前 500/成功并存） ([#2281](https://github.com/cocomhub/sproxy/issues/2281)) ([35be4c5](https://github.com/cocomhub/sproxy/commit/35be4c51cabbd4a52e0e8d0c6aa8440500338042))
* **files:** 中文/日文/emoji 文件名上传必失败 + 分享面板链接重复呈现 ([#2355](https://github.com/cocomhub/sproxy/issues/2355)) ([9d86b83](https://github.com/cocomhub/sproxy/commit/9d86b8336a48a6f18e6af1974bd02790c80209c6))
* **hub:** 注册助手等节点真正入表再返回（修 disc 身份校验偶发「目标未注册」） ([#2320](https://github.com/cocomhub/sproxy/issues/2320)) ([38795a6](https://github.com/cocomhub/sproxy/commit/38795a6420862a34856460f1916990daf4491b03))
* **metaaudit:** 「不支持审计」被降级成 503 故障（501 分支实际不可达）+ 覆盖率 65.5%→72.9% ([#2418](https://github.com/cocomhub/sproxy/issues/2418)) ([2fbe540](https://github.com/cocomhub/sproxy/commit/2fbe54035df54c910bdbfa59e101126c9fb89692))
* **race:** 下载进度行锁外读 + 卷集合关闭清空与并发读 + 注册表测试隔离 ([#2339](https://github.com/cocomhub/sproxy/issues/2339)) ([11dde7d](https://github.com/cocomhub/sproxy/commit/11dde7d6f3fedd4b6d9b8f85dfe78ff9e99b8e22))
* **secretdata:** 消除测试改包级 seam 导致的 DATA RACE（改为实例级禁用退避）（[#2298](https://github.com/cocomhub/sproxy/issues/2298)） ([07c05a3](https://github.com/cocomhub/sproxy/commit/07c05a38155b56e92963cf66511e1b1b93554a3a))
* **share:** 源可读性探测用请求 ctx（原 Background 取消失效）+ 块快照用例补确定性断言 ([#2442](https://github.com/cocomhub/sproxy/issues/2442)) ([1e45c84](https://github.com/cocomhub/sproxy/commit/1e45c84e79153bfa7f498e8df0e1b591317d9ae0))
* **test:** 两处测试夹具竞态/flake（假后端 Close 无锁 + 硬编码 PID 可能存活） ([#2403](https://github.com/cocomhub/sproxy/issues/2403)) ([540d119](https://github.com/cocomhub/sproxy/commit/540d1197cd0638b3cb4b6bf7a2ff60322aca7711))
* **uservolume:** 凭据键大小写/分隔符变体未被脱敏（access-key 会原样回显） ([#2399](https://github.com/cocomhub/sproxy/issues/2399)) ([139b951](https://github.com/cocomhub/sproxy/commit/139b9513afc0b646c2876282575a21da3babeb5a))
* **webui-v2:** 「加载更多」后焦点掉到 body（应落在新加载的第一行） ([#2408](https://github.com/cocomhub/sproxy/issues/2408)) ([50394e3](https://github.com/cocomhub/sproxy/commit/50394e3e7536f405adce7159dbf84cce1db72ca6))
* **webui-v2:** 上传/导入 TSV 入口键盘不可达（label + hidden input） ([#2367](https://github.com/cocomhub/sproxy/issues/2367)) ([fc8a481](https://github.com/cocomhub/sproxy/commit/fc8a48138be2e9d983ab550958cbc11ed74a4ec6))
* **webui-v2:** 上传暂停/继续/取消无播报 + 「已暂停」是虚假状态 ([#2401](https://github.com/cocomhub/sproxy/issues/2401)) ([0cee72a](https://github.com/cocomhub/sproxy/commit/0cee72a359cd3a407897e5d2497b61812c3461ed))
* **webui-v2:** 云端任务批量动作部分失败说不出「哪一条」+ 最近操作英文残留 ([#2416](https://github.com/cocomhub/sproxy/issues/2416)) ([9fd0e4e](https://github.com/cocomhub/sproxy/commit/9fd0e4ec588414747d671fe85d7b4857fa952b87))
* **webui-v2:** 列表统一「加载中…」占位（九个列表，首帧不再被当成空） ([#2265](https://github.com/cocomhub/sproxy/issues/2265)) ([e670ee1](https://github.com/cocomhub/sproxy/commit/e670ee1881c284b9b4cbb9f0872bcea0611e24ec))
* **webui-v2:** 动态模态缺可访问名 / 无 Esc / 校验与 400 落在框外 ([#2377](https://github.com/cocomhub/sproxy/issues/2377)) ([c66595c](https://github.com/cocomhub/sproxy/commit/c66595c97704c7ffcc077920ae63aa8c548ed41a))
* **webui-v2:** 卡片态动作按钮左对齐（flex 容器不认 text-align） ([#2313](https://github.com/cocomhub/sproxy/issues/2313)) ([4d28f90](https://github.com/cocomhub/sproxy/commit/4d28f90ffe52688ef712815265a31db7b9337dcb))
* **webui-v2:** 小号强调文字改用 --accent-text（浅色 hover 行对比度 4.19→5.27） ([#2287](https://github.com/cocomhub/sproxy/issues/2287)) ([84a179f](https://github.com/cocomhub/sproxy/commit/84a179f036c4f7ba8e7af23c6add2d48a3b888c3))
* **webui-v2:** 平板宽度（768/1024）三处布局溢出 + 任务列被压成竖条 ([#2307](https://github.com/cocomhub/sproxy/issues/2307)) ([0c5cf72](https://github.com/cocomhub/sproxy/commit/0c5cf72a815540f53225bd6d851ddedb3e5d8594))
* **webui-v2:** 快捷键按路由分能力 + 排序/抽屉/页签播报 + 编辑面按改动启用 ([#2336](https://github.com/cocomhub/sproxy/issues/2336)) ([ae6ec36](https://github.com/cocomhub/sproxy/commit/ae6ec36bd850a41791c5f23358e38d1d64b08b60))
* **webui-v2:** 文件页勾选在刷新/上传后静默清空 ([#2397](https://github.com/cocomhub/sproxy/issues/2397)) ([a845629](https://github.com/cocomhub/sproxy/commit/a845629ca2dc55357c458ac51d77c72ef207636c))
* **webui-v2:** 浮层统一跟路由关闭 + 修 confirm 回车抛 ReferenceError（带输入框回车不提交） ([#2444](https://github.com/cocomhub/sproxy/issues/2444)) ([107961d](https://github.com/cocomhub/sproxy/commit/107961de1d17e3c602380a38fbb8c5e144e0cf7d))
* **webui-v2:** 焦点环内圈改实色（对比度 1.33/1.66 → 6.02/5.99） ([#2294](https://github.com/cocomhub/sproxy/issues/2294)) ([89800d3](https://github.com/cocomhub/sproxy/commit/89800d34f0545d2ae03e7baf80258e407254fbea))
* **webui-v2:** 状态色小字改用 *-text 变体（浅色 hover 行 pill 对比度 4.01→5.54） ([#2301](https://github.com/cocomhub/sproxy/issues/2301)) ([fece9e8](https://github.com/cocomhub/sproxy/commit/fece9e8b92ffb02b7a3487d314407a2dc86ae966))
* **webui-v2:** 离开文件视图时详情抽屉仍开着（遮罩盖住新页面 + 焦点被拖走） ([#2440](https://github.com/cocomhub/sproxy/issues/2440)) ([c0e6b35](https://github.com/cocomhub/sproxy/commit/c0e6b351c1e8ea165a085a25bf65b4ce08fc3fae))
* **webui-v2:** 窄屏分区左栏关闭态 inert + 路由/分区切换后焦点归位 ([#2258](https://github.com/cocomhub/sproxy/issues/2258)) ([85ba425](https://github.com/cocomhub/sproxy/commit/85ba4258de17cc175e512e8600a38e4a4176d8eb))
* **webui-v2:** 详情面板点击即反馈 + 卷详情失败不再编造空态 ([#2271](https://github.com/cocomhub/sproxy/issues/2271)) ([115eb98](https://github.com/cocomhub/sproxy/commit/115eb9853d9d0b79423e7090225546f1d34b21fc))
* **webui-v2:** 跨域分区纠正 URL + 审计筛选进 URL + 动作失败可归因 + 分页禁用自解释 ([#2340](https://github.com/cocomhub/sproxy/issues/2340)) ([171aa02](https://github.com/cocomhub/sproxy/commit/171aa029b39c336eb4e0412b71690b7dd3e5cc01))
* **webui-v2:** 轮询/刷新后焦点降级成整行 + 视频预览被抢方向键 ([#2373](https://github.com/cocomhub/sproxy/issues/2373)) ([e65e37b](https://github.com/cocomhub/sproxy/commit/e65e37b63198c0dedf2d9a1c07d4ac768b825ffa))
* **webui-v2:** 配置保存列出提交字段 + 修「幽灵字段」 ([#2319](https://github.com/cocomhub/sproxy/issues/2319)) ([902ad2a](https://github.com/cocomhub/sproxy/commit/902ad2a9d91d488af936f307fa0a40babdae47e9))
* **webui-v2:** 配置分区未保存标记 + Hub 未启用/失败单一口径 ([#2263](https://github.com/cocomhub/sproxy/issues/2263)) ([6399e0f](https://github.com/cocomhub/sproxy/commit/6399e0ff39969c9f720f947a5d3a4128d928323a))


### Changed

* **accesskey:** 「像未加密凭据 JSON」判定收为唯一导出实现（credentials 不再复制） ([#2315](https://github.com/cocomhub/sproxy/issues/2315)) ([53315f5](https://github.com/cocomhub/sproxy/commit/53315f5e64dda25e92d3ab02458055a59ae0e407))
* **accesskey:** AK/SK 摘要契约归入 accesskey 能力包（4 份副本 → 1） ([#2278](https://github.com/cocomhub/sproxy/issues/2278)) ([c4e16e1](https://github.com/cocomhub/sproxy/commit/c4e16e10e40c1210a81d5df46515f797fc71e08d))
* **ai:** 文件事件快照统一到 api.FileEvent（3 份形状 → 1，删一处逐字段拷贝） ([#2296](https://github.com/cocomhub/sproxy/issues/2296)) ([8a05ba2](https://github.com/cocomhub/sproxy/commit/8a05ba25d8e1b4a0b8f39cefef379618369ba61e))
* **api:** du 用量契约并入 pkg/api（client.DuResult ↔ ops.Data 2 份 → 1） ([#2274](https://github.com/cocomhub/sproxy/issues/2274)) ([9c7bdef](https://github.com/cocomhub/sproxy/commit/9c7bdefc2f45032378c47b927e35b47eaf3833ca))
* **api:** RelayStreamRequest 并入 pkg/api（client ↔ relaystream 2 份 → 1） ([#2286](https://github.com/cocomhub/sproxy/issues/2286)) ([b5862d3](https://github.com/cocomhub/sproxy/commit/b5862d31c3c4671c2dc9f9ec08fd2cb92bce3139))
* **api:** 云下载三组 wire 类型并入 pkg/api（6 份副本 → 1） ([#2273](https://github.com/cocomhub/sproxy/issues/2273)) ([0b9a7f0](https://github.com/cocomhub/sproxy/commit/0b9a7f0fcdbd820e91b155be2f9d7d41a3431549))
* **api:** 五个 *api 契约包合并为单一 pkg/api（可见域收敛） ([#2269](https://github.com/cocomhub/sproxy/issues/2269)) ([5542f17](https://github.com/cocomhub/sproxy/commit/5542f1780e547299196c9ecbfbcc113824a618e4))
* **architecture:** 契约归属优先级（能力包优先，pkg/api 只收跨侧且无归属的类型） ([#2280](https://github.com/cocomhub/sproxy/issues/2280)) ([0ae03ef](https://github.com/cocomhub/sproxy/commit/0ae03efad8f8992c54151cd9c45f9a54ccf8d2bd))
* **architecture:** 线上契约统一 pkg/api + 测试辅助包命名规则 ([#2270](https://github.com/cocomhub/sproxy/issues/2270)) ([aa7aebc](https://github.com/cocomhub/sproxy/commit/aa7aebc810e947c2d98e865b877606714596a401))
* **architecture:** 补「重复实现扫描」的两条新轴 + 归属决策优先级 + typed-nil 提醒 ([#2310](https://github.com/cocomhub/sproxy/issues/2310)) ([0f167ac](https://github.com/cocomhub/sproxy/commit/0f167ac27b99d1a3cf96fe4e50c097c9f1de6e3b))
* **architecture:** 装配根瘦身 Phase 4 设计（依赖实证 + 存储上下文解析收敛）（[#2268](https://github.com/cocomhub/sproxy/issues/2268)） ([3a7e09e](https://github.com/cocomhub/sproxy/commit/3a7e09e7e119b32ab9465dd15662734b51ffd95f))
* **architecture:** 装配根瘦身 Phase 5 设计（生命周期 + 配额状态两个 God-group）（[#2387](https://github.com/cocomhub/sproxy/issues/2387)） ([4e75e22](https://github.com/cocomhub/sproxy/commit/4e75e224236ea698936905903dfb6f54548d3e1a))
* **architecture:** 记录 P5-B 第二步「评估后不做」的实测成本（[#2405](https://github.com/cocomhub/sproxy/issues/2405)） ([a8bb1fa](https://github.com/cocomhub/sproxy/commit/a8bb1fa0d99d771dbbe8086900b4fe8644a4edf6))
* **assembly:** Phase 6 设计「HTTP 面归域」+ 判据 50–53（[#2434](https://github.com/cocomhub/sproxy/issues/2434)） ([08042ca](https://github.com/cocomhub/sproxy/commit/08042ca3b2793fbb73081f75d5359c19d62d2eac))
* **audit:** 业务侧审计事件输入收进 pkg/audit.Input（7 份副本 → 1） ([#2292](https://github.com/cocomhub/sproxy/issues/2292)) ([c47e004](https://github.com/cocomhub/sproxy/commit/c47e004ad38c84cf25b3ee65adf846a5d780cc94))
* **authn:** OIDC/LDAP 配置形状收敛为唯一定义（消除两侧 7 字段重复） ([#2349](https://github.com/cocomhub/sproxy/issues/2349)) ([26002ba](https://github.com/cocomhub/sproxy/commit/26002ba448a57d849b1981eebfd5d4f3e37977c8))
* **backends:** 覆盖率 58.7%→76.9%（直传登记闸门） ([#2412](https://github.com/cocomhub/sproxy/issues/2412)) ([032f055](https://github.com/cocomhub/sproxy/commit/032f05519b2e9004d4ca06a6105b1cb659f841d9))
* **backupview:** 覆盖率 57.4%→72.8%（目标装配命名空间 + 自备份守卫 + 502 判定） ([#2429](https://github.com/cocomhub/sproxy/issues/2429)) ([2f23d4a](https://github.com/cocomhub/sproxy/commit/2f23d4af55d2a813952ae89eb92fa8fa717568b8))
* **baidupcs:** binaryAdapter 三个文件操作的三段契约（覆盖率 66.6%→68.4%） ([#2427](https://github.com/cocomhub/sproxy/issues/2427)) ([a58c201](https://github.com/cocomhub/sproxy/commit/a58c201666cda697688e9fc26f4077101c736497))
* **baidupcs:** 锁定 `ls -l` 回填链的两条不变式（覆盖率 66.6%→67.5%）（[#2421](https://github.com/cocomhub/sproxy/issues/2421)） ([e225bf6](https://github.com/cocomhub/sproxy/commit/e225bf684a504a1a225f8df49f3051f939b7de06))
* **cache:** 三处缓存 restore 也声明「失败不红」（修存储后端 404 抖动阻塞合并） ([#2326](https://github.com/cocomhub/sproxy/issues/2326)) ([0737e62](https://github.com/cocomhub/sproxy/commit/0737e62bcba8e7ace5fe06682fe9ed024775ee8e))
* **capacity:** 修复/回收/GC/审查能力转发全覆盖（覆盖率 65.2%→76.9%）（[#2352](https://github.com/cocomhub/sproxy/issues/2352)） ([5dca21d](https://github.com/cocomhub/sproxy/commit/5dca21d1b195bb60600e872f8089e2df9d4d2380))
* **capacity:** 覆盖率 65.1%→74.5%（合并判定 + 装饰器转发/回退契约） ([#2334](https://github.com/cocomhub/sproxy/issues/2334)) ([5e601f2](https://github.com/cocomhub/sproxy/commit/5e601f225fc65a9a3cc2141d7d5643b797b5653a))
* **checksum:** 覆盖率 62.9%→83.6%（双键空间契约 + 两个实现等价性）（[#2325](https://github.com/cocomhub/sproxy/issues/2325)） ([016c959](https://github.com/cocomhub/sproxy/commit/016c959cf10c3d9e6984b68347ab068491c4f61d))
* **chunkapi:** 分块上传协议契约下沉为零依赖包（SDK ↔ pkg/files 3 份副本 → 1） ([#2260](https://github.com/cocomhub/sproxy/issues/2260)) ([82cc853](https://github.com/cocomhub/sproxy/commit/82cc853dfe553aee78644ab69786b47df3a6ede7))
* **cli:** `download -r` 目录列举**并发化**（上限 4，输出顺序稳定） ([#2309](https://github.com/cocomhub/sproxy/issues/2309)) ([962e548](https://github.com/cocomhub/sproxy/commit/962e5487c21020b099d92cede109338972d82cc3))
* **client:** 6 个 SDK 结果类型改别名到领域包（去掉重复定义） ([#2256](https://github.com/cocomhub/sproxy/issues/2256)) ([576cced](https://github.com/cocomhub/sproxy/commit/576cced28a45cbc5fc40960731eb5df04aa7eeb5))
* **cli:** 两个 JSONL 清单共用**唯一扫描实现**（行级规则不再复制两份） ([#2247](https://github.com/cocomhub/sproxy/issues/2247)) ([30ac215](https://github.com/cocomhub/sproxy/commit/30ac2158e267a8ddf10ba048670ee1169335ba94))
* **cli:** 传输统计 JSON 收敛到**单一事实源**（删手写 map 的 FormatJSON） ([#2328](https://github.com/cocomhub/sproxy/issues/2328)) ([e89ab26](https://github.com/cocomhub/sproxy/commit/e89ab26c796ff2d1ab08b7efcd83f1f59e833ac2))
* **cli:** 修正 upload/download 的 `--skip-existing` 语义（此前串段） ([#2398](https://github.com/cocomhub/sproxy/issues/2398)) ([e36c4b8](https://github.com/cocomhub/sproxy/commit/e36c4b874caa47953adf9770bb811f9a3695344e))
* **cli:** 进度能力加**编译期断言**（签名抄错变成编译失败） ([#2253](https://github.com/cocomhub/sproxy/issues/2253)) ([81a66ab](https://github.com/cocomhub/sproxy/commit/81a66abaecccaf998ed946c7e5735d759880af35))
* **cloudtasks:** tar.gz 归档编排收为唯一实现（两条路径共用，P1 收尾顺序只留一处） ([#2311](https://github.com/cocomhub/sproxy/issues/2311)) ([e273954](https://github.com/cocomhub/sproxy/commit/e2739549951d45c7508b3e8416205a942655cf33))
* **cloud:** 超时随 -race 放大（修 Test (ubuntu, +Vault) 的续传 flake） ([#2351](https://github.com/cocomhub/sproxy/issues/2351)) ([507f8ee](https://github.com/cocomhub/sproxy/commit/507f8eeb5abacfe5b4f82c06a260ca701a639a85))
* **credentials:** 覆盖率 35.4%→43.3%（凭据选取与安全判定纯函数） ([#2354](https://github.com/cocomhub/sproxy/issues/2354)) ([216fa7c](https://github.com/cocomhub/sproxy/commit/216fa7cf59fe69720767fec4fe38c052617b334f))
* **credentials:** 覆盖率 43.3%→47.6%（新增 AK 的管理面准入闸门） ([#2385](https://github.com/cocomhub/sproxy/issues/2385)) ([878105b](https://github.com/cocomhub/sproxy/commit/878105b1e7cbb760faa062c6e4c5a921f3b40888))
* **credentials:** 覆盖率 47.9%→62.1%（SK 生命周期与吊销面） ([#2400](https://github.com/cocomhub/sproxy/issues/2400)) ([dc6fdcc](https://github.com/cocomhub/sproxy/commit/dc6fdcc2bd7dd7b1e953eeddc0f5826c08da838e))
* **dedup:** 消除 3 处 wire/config 形状重复（含已漂移的 tag） ([#2347](https://github.com/cocomhub/sproxy/issues/2347)) ([5d4245d](https://github.com/cocomhub/sproxy/commit/5d4245d15e824a3cf9191069b1c9c37e60a8e022))
* **enclosure,registry:** 覆盖率 54.3%→82.1% + 修 SetPool nil map panic ([#2378](https://github.com/cocomhub/sproxy/issues/2378)) ([7c5e006](https://github.com/cocomhub/sproxy/commit/7c5e006919981ea08756df6cdd19690bef9b2f56))
* **enclosure:** ownerFS 20 个能力转发逐个钉「键已映射」+ 覆盖率 63.6%→74.0%（[#2333](https://github.com/cocomhub/sproxy/issues/2333)） ([0bb7e4a](https://github.com/cocomhub/sproxy/commit/0bb7e4a8b971dfd7862cf0a8f1f434c4b8fcd2a3))
* **eventbus:** 覆盖率 35.7%→94.4%（SSE 推送面） ([#2358](https://github.com/cocomhub/sproxy/issues/2358)) ([f71ae35](https://github.com/cocomhub/sproxy/commit/f71ae3538845c6dce51e3cd7b0b9e1391811256c))
* **externalops:** 覆盖率 46.9%→57.1%（破坏性/事务性操作）+ hub VIP 用例顺序契约 ([#2359](https://github.com/cocomhub/sproxy/issues/2359)) ([77569fe](https://github.com/cocomhub/sproxy/commit/77569fe2006f9b3de2292efdf545f28492e0eb49))
* **externalops:** 覆盖率 57.1%→63.4%（外部卷目录删除的四条破坏性契约） ([#2448](https://github.com/cocomhub/sproxy/issues/2448)) ([ccc486f](https://github.com/cocomhub/sproxy/commit/ccc486f1c24a8d1e48437955eedb7c120f694833))
* **externalsource:** 覆盖率 61.0%→70.4%（Stat/Open 的时间与校验语义） ([#2407](https://github.com/cocomhub/sproxy/issues/2407)) ([9813c7f](https://github.com/cocomhub/sproxy/commit/9813c7f093fe07b6890fb8d8fe7a27a10547810b))
* **fileops:** 覆盖率 19.6%→82.1%（未装配 503 + 跨租户重建授权 + 审计） ([#2446](https://github.com/cocomhub/sproxy/issues/2446)) ([ad64dff](https://github.com/cocomhub/sproxy/commit/ad64dffe7d90602ee47641334886139c3f7aa24c))
* **filesmeta:** 覆盖率 66.2%→73.6%（meta 更新模式与写失败配额处置） ([#2415](https://github.com/cocomhub/sproxy/issues/2415)) ([f62a013](https://github.com/cocomhub/sproxy/commit/f62a01384006696a139c2fc22f18b8fbf71ae3bc))
* **files:** 会话元信息转换收为唯一实现（测试替身不再自己搬字段） ([#2300](https://github.com/cocomhub/sproxy/issues/2300)) ([ca46b77](https://github.com/cocomhub/sproxy/commit/ca46b77e4d1c0aca8800b918f0a8bd62a8d2e11f))
* **files:** 搜索用例显式放宽单卷超时（修 -race 下 truncated 假红） ([#2323](https://github.com/cocomhub/sproxy/issues/2323)) ([be304fa](https://github.com/cocomhub/sproxy/commit/be304faefa7cde827c5e81e66a2ad68fe30e6514))
* **gates:** fuzz 回归不变量改为「拒绝原因白名单」+ SSRF DNS 失败分支补确定用例 ([#2437](https://github.com/cocomhub/sproxy/issues/2437)) ([909d86e](https://github.com/cocomhub/sproxy/commit/909d86e23a33a6c3825cb76eda87e7d72e9fb477))
* **gates:** 清掉 4 处「掩盖回归」的 t.Skip（2 处把夹具缺陷伪装成环境不支持） ([#2433](https://github.com/cocomhub/sproxy/issues/2433)) ([ec3094f](https://github.com/cocomhub/sproxy/commit/ec3094f99dba7b6d84f19f9d01e51e1900ea91eb))
* **hubview:** 覆盖率 54.4%→74.9%（节点/服务列表回包契约） ([#2395](https://github.com/cocomhub/sproxy/issues/2395)) ([375604d](https://github.com/cocomhub/sproxy/commit/375604db63a2edbbc4bdb56302b1c740b60705c6))
* **integrity,xfer:** GCID 复算族 + builtin Metrics 桥（70.0%→82.9% / 66.7%→100%） ([#2371](https://github.com/cocomhub/sproxy/issues/2371)) ([696b8a1](https://github.com/cocomhub/sproxy/commit/696b8a11eabbf08bc10a23b8c3df869838ed2f4b))
* **mcp:** 补 6 个文件工具的用例（覆盖率 67.4%→83.3%）（[#2338](https://github.com/cocomhub/sproxy/issues/2338)） ([54d992a](https://github.com/cocomhub/sproxy/commit/54d992ad2945a48efe26fbd41920015971c0b6d5))
* **meta:** 订正 .tags 定位（能力降级通道，非冗余；与 meta 路径互斥） ([#2250](https://github.com/cocomhub/sproxy/issues/2250)) ([e0b47b1](https://github.com/cocomhub/sproxy/commit/e0b47b169aea73b62ec28cc3b28fab0d45eb030b))
* **ops:** 两条用量统计遍历合并为共享骨架（跳过规则单源） ([#2317](https://github.com/cocomhub/sproxy/issues/2317)) ([144d817](https://github.com/cocomhub/sproxy/commit/144d817c7a5c94cb69218de9cacdf80e3fe55367))
* **relaystream:** 覆盖率 64.8%→69.7%（拨号结果的 502/504 契约） ([#2422](https://github.com/cocomhub/sproxy/issues/2422)) ([991e5be](https://github.com/cocomhub/sproxy/commit/991e5be29738471ea0d6e149715a7e4c3c532ffc))
* **s3:** 用最小 S3 假端点覆盖核心 FS 操作（覆盖率 56.2%→81.9%） ([#2430](https://github.com/cocomhub/sproxy/issues/2430)) ([56b5734](https://github.com/cocomhub/sproxy/commit/56b57340d7e8f3b18364e47e280155a4a5ce4491))
* **sclient:** 把 6 个「无断言」用例改成真断言（2 个从未产生过被测行为） ([#2439](https://github.com/cocomhub/sproxy/issues/2439)) ([6e7acec](https://github.com/cocomhub/sproxy/commit/6e7acecf812c94d4eb6266e8eb89718e1011775f))
* **searchview:** 覆盖率 43.3%→100%（ListAll 的回落 vs 报错边界） ([#2372](https://github.com/cocomhub/sproxy/issues/2372)) ([89b5803](https://github.com/cocomhub/sproxy/commit/89b5803cf94dc7eafce5eb7b2ce131473feac0c4))
* **secretsview:** 覆盖率 53.3%→58.8%（secrets FS 原语 + 0600 加固） ([#2393](https://github.com/cocomhub/sproxy/issues/2393)) ([e1f485e](https://github.com/cocomhub/sproxy/commit/e1f485ef93b2b2c7f0d4d2c8a044db7d47b73a70))
* **server,sync:** 遗留测试迁移批次 1（4 个文件按归属落位，含一次归属纠错）（[#2282](https://github.com/cocomhub/sproxy/issues/2282)） ([f376fdf](https://github.com/cocomhub/sproxy/commit/f376fdf3c3943aa1c6589f303cc431e5df8b5c38))
* **server:** 9 个域包的 owner 注入删除，直调 authn.ActorFrom（判据 45） ([#2413](https://github.com/cocomhub/sproxy/issues/2413)) ([67b4710](https://github.com/cocomhub/sproxy/commit/67b4710bf57a223b371934aa2c797201bf5130c8))
* **server:** cloud owner 测试改用本地下载源（去掉外网依赖，全包 211s→~40s）（[#2376](https://github.com/cocomhub/sproxy/issues/2376)） ([d5ca6a9](https://github.com/cocomhub/sproxy/commit/d5ca6a984746002f2d094ab27f6f100ade8b2f54))
* **server:** cloudtasks adapter 用例改用本地下载源（2.9–4.4s → 0.7s，去外网依赖）（[#2410](https://github.com/cocomhub/sproxy/issues/2410)） ([1256b66](https://github.com/cocomhub/sproxy/commit/1256b669830472b09a5a0d2a5d5737d67ec7cd9c))
* **server:** Phase4-P1 消除 7 处 owner 归一化注入 + 迁 4 个遗留测试到领域包（[#2275](https://github.com/cocomhub/sproxy/issues/2275)） ([bdc1287](https://github.com/cocomhub/sproxy/commit/bdc1287e8beb3f159f207c519b83c966256f0e4f))
* **server:** Phase4-P2-2 装配根改委托 volume.Resolver（4 变体 → 2，删 fileLocation）（[#2288](https://github.com/cocomhub/sproxy/issues/2288)） ([22a2382](https://github.com/cocomhub/sproxy/commit/22a2382c485cf49015cdc37e3945f0c9706fadfe))
* **server:** Phase4-P2-3 域包 Deps 收成单 Locate（变体 4→1，指标口径修正）（[#2295](https://github.com/cocomhub/sproxy/issues/2295)） ([518c8e4](https://github.com/cocomhub/sproxy/commit/518c8e4eb92cc2ce77e2e12a04ab9ee2a7880c23))
* **server:** Phase5-P5B 配额/staging 状态收敛为 quotaState（volumeDeps 34→28）（[#2402](https://github.com/cocomhub/sproxy/issues/2402)） ([b5a8517](https://github.com/cocomhub/sproxy/commit/b5a851753e5bc1494af3752a94808c61314dca6d))
* **server:** 带宽限速断言自带归因（区分「配置没生效 / 令牌桶异常 / 装配旁路」） ([#2426](https://github.com/cocomhub/sproxy/issues/2426)) ([a089344](https://github.com/cocomhub/sproxy/commit/a089344167cf31d602af2c3b48cb2be4aba1bcbd))
* **server:** 带宽限速用例缩到 4KB@4KB/s（29s → 4s，断言强度不变） ([#2381](https://github.com/cocomhub/sproxy/issues/2381)) ([1f1a63a](https://github.com/cocomhub/sproxy/commit/1f1a63a62603858925eefeb312527069a998186f))
* **server:** 消除 2 个迁移期别名 shim（删弱冗余用例 + 内联真实类型）（[#2314](https://github.com/cocomhub/sproxy/issues/2314)） ([1cfb5aa](https://github.com/cocomhub/sproxy/commit/1cfb5aa66527caf6b81b2c6d3a0d5029f593de69))
* **server:** 清理 routes_dataplane.go 的 40 行孤儿注释（243→203 行） ([#2360](https://github.com/cocomhub/sproxy/issues/2360)) ([ec30b71](https://github.com/cocomhub/sproxy/commit/ec30b71949e77f4b96c1ef8458ad2070acf6dc5a))
* **server:** 遗留测试迁移批次 2（3 个文件 + 1 个夹具留根说明）（[#2291](https://github.com/cocomhub/sproxy/issues/2291)） ([0b9f3d7](https://github.com/cocomhub/sproxy/commit/0b9f3d77f8336f6d18f1ff26bcfdee319ae7580f))
* **server:** 遗留测试迁移批次 3（meta 台账按域拆分 + 三个审计假阳性纠错）（[#2299](https://github.com/cocomhub/sproxy/issues/2299)） ([5529434](https://github.com/cocomhub/sproxy/commit/55294346d5352e2d010b913da8088119f5fc12ff))
* **share:** 为 Link ↔ LinkPersist 加字段等价与暴露面守卫（无法合并的类型补上护栏） ([#2303](https://github.com/cocomhub/sproxy/issues/2303)) ([dccd29f](https://github.com/cocomhub/sproxy/commit/dccd29f5383116207d30cd358245a464bc1425f6))
* **sproxysig:** 补签名侧与宽容解析（覆盖率 69.6%→94.8%，钉签/验对称性）（[#2342](https://github.com/cocomhub/sproxy/issues/2342)） ([3650854](https://github.com/cocomhub/sproxy/commit/36508547a0ed883396057d245d228f1b93395614))
* **syncview:** 覆盖率 43.7%→76.1%（同步任务面的状态码契约） ([#2375](https://github.com/cocomhub/sproxy/issues/2375)) ([99fdf34](https://github.com/cocomhub/sproxy/commit/99fdf3492bfcfe4b83677e17b3a09e4d12162c0b))
* **trash:** 覆盖率 52.5%→82.2%（回收站列表/清空的诚实回包） ([#2370](https://github.com/cocomhub/sproxy/issues/2370)) ([1ef2e05](https://github.com/cocomhub/sproxy/commit/1ef2e05dc37993fb73c2431c9c0bfa135d0c0eb8))
* **trusted:** 两个透明装饰器的能力转发全覆盖（覆盖率 68.0%→71.4%）（[#2348](https://github.com/cocomhub/sproxy/issues/2348)） ([651c28d](https://github.com/cocomhub/sproxy/commit/651c28dd3385039b6862cf94c7cc3145bd80bd21))
* **uservolume:** 覆盖率 31.0%→39.0%（封装卷防环与越权判定） ([#2356](https://github.com/cocomhub/sproxy/issues/2356)) ([5915c1c](https://github.com/cocomhub/sproxy/commit/5915c1cd81212aab340a049e4a3aad224cbb40ae))
* **uservolume:** 覆盖率 39.0%→41.9%（建卷请求的静态校验与 owner-only ACL） ([#2388](https://github.com/cocomhub/sproxy/issues/2388)) ([282f013](https://github.com/cocomhub/sproxy/commit/282f013fe819b67a75212100e9c3556e03c8c07b))
* **uservolume:** 覆盖率 41.9%→45.5%（建卷前的占用检查三道闸门） ([#2396](https://github.com/cocomhub/sproxy/issues/2396)) ([37fd063](https://github.com/cocomhub/sproxy/commit/37fd0639c41264c7d80a415152ebfc3c42d25e70))
* **uservolume:** 覆盖率 47.9%→58.9%（建卷主流程与回滚） ([#2419](https://github.com/cocomhub/sproxy/issues/2419)) ([e1c7590](https://github.com/cocomhub/sproxy/commit/e1c75909089a11fc6d7c45cbba229979baa95260))
* **volume:** locateForRead 收敛为单源 + R81 判据收紧（去掉对正确答案的误伤）（[#2365](https://github.com/cocomhub/sproxy/issues/2365)） ([4c6d545](https://github.com/cocomhub/sproxy/commit/4c6d545df596503221f36d8e478d30ad097ee346))
* **volumestate:** 覆盖率 64.2%→78.5%（显式刷新必须连落盘快照一起清）（[#2327](https://github.com/cocomhub/sproxy/issues/2327)） ([cf080a7](https://github.com/cocomhub/sproxy/commit/cf080a799ff4a307f4358dbbac4c22b133ed7db5))
* **volumestate:** 覆盖率 64.2%→82.9%（写后失效逐个锁 + 刷新清落盘） ([#2329](https://github.com/cocomhub/sproxy/issues/2329)) ([185d5b7](https://github.com/cocomhub/sproxy/commit/185d5b7f02447ce371903c220fbf5803ebd50cd3))
* **volume:** 共享 helper 契约测试归位（覆盖率 68.4%→80.1%，补 3 个从无测试的 helper）（[#2344](https://github.com/cocomhub/sproxy/issues/2344)） ([8061320](https://github.com/cocomhub/sproxy/commit/8061320558ea75aa3e65fabedb72bc273c2e7d48))
* **volume:** 租户→卷定位下沉 pkg/volume（3 份同构循环 → 1，删源码体守卫） ([#2308](https://github.com/cocomhub/sproxy/issues/2308)) ([7dc2b8e](https://github.com/cocomhub/sproxy/commit/7dc2b8e17e20ae89a80fa8027eaf2313b389d750))
* **volume:** 缓存管理面/保留策略/修复报告三组契约归入能力包（4 组重复 → 1） ([#2284](https://github.com/cocomhub/sproxy/issues/2284)) ([eaf2751](https://github.com/cocomhub/sproxy/commit/eaf275115919e1229ded307db7a162e121389667))
* **vpn:** 覆盖率 65.7%→82.1%（装配兜底与诊断门面） ([#2331](https://github.com/cocomhub/sproxy/issues/2331)) ([24bd811](https://github.com/cocomhub/sproxy/commit/24bd811858053e876c008851b4665913e82d067c))
* **webdav,volumestate:** webdav 覆盖率 66%→93.6% + volumestate 补遗留两处 ([#2330](https://github.com/cocomhub/sproxy/issues/2330)) ([7ba1ef5](https://github.com/cocomhub/sproxy/commit/7ba1ef564179ff377f76d68fc947ef9cb381e458))
* **webdav,xfer:** 覆盖率 webdav 55.3%→66.0% / xfer 核心 54.5%→100%（[#2257](https://github.com/cocomhub/sproxy/issues/2257)） ([99ff8e1](https://github.com/cocomhub/sproxy/commit/99ff8e1de1e0fffceac94d17f78da59c054901ce))
* **webui-v2:** 状态横幅与模板替换各收敛为唯一实现 ([#2383](https://github.com/cocomhub/sproxy/issues/2383)) ([741f561](https://github.com/cocomhub/sproxy/commit/741f5614f79c57e1891255878c7631b151dd6556))
* **webui:** HTML 转义 / inflight 委托 / 批量逐项结果收敛 + 修批量重命名遮蔽崩溃 ([#2391](https://github.com/cocomhub/sproxy/issues/2391)) ([4895a3e](https://github.com/cocomhub/sproxy/commit/4895a3e5368704efd20e466118bc3c108bfd1383))
* **xfer:** 连接级传输统计形状收进 xfer 能力包（4 份副本 → 1） ([#2289](https://github.com/cocomhub/sproxy/issues/2289)) ([ae2461d](https://github.com/cocomhub/sproxy/commit/ae2461d7cce4f44fb419e30ab7dd086fd53af2d0))

## [0.29.0](https://github.com/cocomhub/sproxy/compare/v0.28.0...v0.29.0) (2026-12-10)


### Added

* **audit:** 孤儿块回收入口（`volume reclaim-orphans`：先落盘清单，再删） ([#2117](https://github.com/cocomhub/sproxy/issues/2117)) ([40f02be](https://github.com/cocomhub/sproxy/commit/40f02befbbdb4b379e062c2304b486fdb4917f3e))
* **audit:** 暴露 volume gc（显式触发卷内 GC） ([#2133](https://github.com/cocomhub/sproxy/issues/2133)) ([04483ad](https://github.com/cocomhub/sproxy/commit/04483ad2c5b629b95d63023f8375a09f1afee03d))
* **audit:** 索引外 meta 的安全回收（先备份、再删 meta 与无引用块） ([#2102](https://github.com/cocomhub/sproxy/issues/2102)) ([ed7aed0](https://github.com/cocomhub/sproxy/commit/ed7aed0c958c3617d4fe0723a1b87e35501eab6a))
* **cli:** `download --manifest` 卷信息可从清单读取（无需 cd/--volume） ([#2228](https://github.com/cocomhub/sproxy/issues/2228)) ([06b6ddb](https://github.com/cocomhub/sproxy/commit/06b6ddb803f3be25608079188c7300cf07a00fca))
* **cli:** `download --manifest`（批量下载清单）+ `download -r --with-meta` ([#2223](https://github.com/cocomhub/sproxy/issues/2223)) ([2a72f63](https://github.com/cocomhub/sproxy/commit/2a72f633dbaa2147cfaf65d4e5da230d0c1f7951))
* **cli:** `download` 支持目录（`-r/--recursive`，与 upload 对称） ([#2184](https://github.com/cocomhub/sproxy/issues/2184)) ([b156e27](https://github.com/cocomhub/sproxy/commit/b156e2712e88c62aa5d89103235db60b29540fb7))
* **cli:** `search --json` + **截断/部分失败可见**（此前信息被丢弃） ([#2198](https://github.com/cocomhub/sproxy/issues/2198)) ([fd45d7c](https://github.com/cocomhub/sproxy/commit/fd45d7c464e5a328bf6e382e02d3c7b962434dde))
* **cli:** `tree --json`（结构化目录树，与文本模式同口径） ([#2204](https://github.com/cocomhub/sproxy/issues/2204)) ([ea3fefd](https://github.com/cocomhub/sproxy/commit/ea3fefd0ab52abf3df4c1478f29e66141d4f2b7f))
* **cli:** `upload --jobs N` / `download -r --jobs N` 并发传输 ([#2189](https://github.com/cocomhub/sproxy/issues/2189)) ([42459f6](https://github.com/cocomhub/sproxy/commit/42459f6caef5ab60a112eea6ca6276985fb13954))
* **cli:** `upload` 支持目录（`-r/--recursive`，保留目录内相对结构） ([#2178](https://github.com/cocomhub/sproxy/issues/2178)) ([c988742](https://github.com/cocomhub/sproxy/commit/c98874255e93666c3ed17ea31e19de753940cfec))
* **cli:** 上传/下载显示实时进度（限频 + 非 TTY 分档） ([#2173](https://github.com/cocomhub/sproxy/issues/2173)) ([f288bc7](https://github.com/cocomhub/sproxy/commit/f288bc7bcb1024d84533635242cbd5bc515a02f7))
* **gc:** 卷 GC 改**异步作业**（真机 5 分钟，同步必撞客户端 300s 超时） ([#2140](https://github.com/cocomhub/sproxy/issues/2140)) ([db362d3](https://github.com/cocomhub/sproxy/commit/db362d364d4fb141c23ec5320f5244dbfb3a5df9))
* **meta:** 本地 meta 侧车 `<file>.spxmeta.json`（`upload --meta-sidecar` / `download --with-meta`） ([#2214](https://github.com/cocomhub/sproxy/issues/2214)) ([602608b](https://github.com/cocomhub/sproxy/commit/602608b80f367c98f7f9e2bc4920cd2e662d9b45))
* **reclaim:** 回收端点统一异步+轮询（与 gc 一致） ([#2153](https://github.com/cocomhub/sproxy/issues/2153)) ([170f323](https://github.com/cocomhub/sproxy/commit/170f323c97e2569e78bca93c7d8065604f640305))
* **search:** 外部 secretdata 搜索直读加密索引快照（免远端逐目录遍历）（[#2110](https://github.com/cocomhub/sproxy/issues/2110)） ([2626b9a](https://github.com/cocomhub/sproxy/commit/2626b9a9e5dce91e484675397149b9955b09cad6))
* **search:** 外部卷搜索支持显式 timeout（默认 3s，上限 30s）（[#2154](https://github.com/cocomhub/sproxy/issues/2154)） ([d182a49](https://github.com/cocomhub/sproxy/commit/d182a494b6008cc65198ec475f10926c38c41f2b))
* **search:** 支持 --volume 定向搜索 + 单卷 3s 上限（全卷 10s→3s）（[#2114](https://github.com/cocomhub/sproxy/issues/2114)） ([9ba83f4](https://github.com/cocomhub/sproxy/commit/9ba83f4aa5f87ffe9d0b7e0a3b8f0c2efd727b43))
* **upload:** 逐文件 meta 清单 `--meta-manifest` + 修分块上传丢弃 `--meta-extra` ([#2213](https://github.com/cocomhub/sproxy/issues/2213)) ([f1a0acb](https://github.com/cocomhub/sproxy/commit/f1a0acbe4009458cbeb37e3e963560c9281520d1))
* **webui-v2:** 传输页接管任务表（片 4） ([#2180](https://github.com/cocomhub/sproxy/issues/2180)) ([dcb1aca](https://github.com/cocomhub/sproxy/commit/dcb1acaf3237501950cbdaec7d16ee6db220852b))
* **webui-v2:** 待处理事项可排障化（诊断/CSV/扫描忙碌/窄屏路径） ([#2236](https://github.com/cocomhub/sproxy/issues/2236)) ([560bb89](https://github.com/cocomhub/sproxy/commit/560bb899b5b8a30e2b54cf0653f52ac302beaf09))
* **webui-v2:** 控制台/系统两域拆分 + 可折叠左栏（骨架） ([#2138](https://github.com/cocomhub/sproxy/issues/2138)) ([54102fc](https://github.com/cocomhub/sproxy/commit/54102fcf428e752791bd67f3d3d9b2cb7faf519c))
* **webui-v2:** 行键盘导航补齐 ↑/↓ 与 Home/End，修轮询抹焦点与关闭抽屉可 Tab 进入 ([#2238](https://github.com/cocomhub/sproxy/issues/2238)) ([addd05d](https://github.com/cocomhub/sproxy/commit/addd05d8752ad0ac595c5ce6f31d09e88871d3ac))
* **webui-v2:** 长文本与深层目录的呈现优化 + 无障碍/键盘实测修补 ([#2192](https://github.com/cocomhub/sproxy/issues/2192)) ([4ab0990](https://github.com/cocomhub/sproxy/commit/4ab0990454d332dc2c23db0033d93365ff95baa8))


### Fixed

* **audit:** 卷级维护作业互斥（gc / reclaim-* 同卷不能并发） ([#2157](https://github.com/cocomhub/sproxy/issues/2157)) ([73f4e8d](https://github.com/cocomhub/sproxy/commit/73f4e8d230ece5de862420cc9afa6f9d78e654d0))
* **audit:** 卷级聚合事项在**问题消失**时自动闭环（不再挂着 needs_human） ([#2107](https://github.com/cocomhub/sproxy/issues/2107)) ([468894b](https://github.com/cocomhub/sproxy/commit/468894b8af97ddb3b2315d99c693533102844a40))
* **audit:** 闭环走 Center.ResolveIssue（否则生产路径类型断言失败，事项仍挂着） ([#2109](https://github.com/cocomhub/sproxy/issues/2109)) ([001cc56](https://github.com/cocomhub/sproxy/commit/001cc56e663011e3f361be8031e4632307f2b60c))
* **cache,preview:** 缓存运维面按角色可用、URL 票 TTL 与服务端实际值对齐（修预览 401/条目 403）（[#2246](https://github.com/cocomhub/sproxy/issues/2246)） ([8de28b8](https://github.com/cocomhub/sproxy/commit/8de28b8b56064ab9ae317862c08403d2c387ca58))
* **cache:** deleting 栅栏改为引用计数，防并发删除提前放行读路径（[#2139](https://github.com/cocomhub/sproxy/issues/2139)） ([4e34ca0](https://github.com/cocomhub/sproxy/commit/4e34ca08e91f0ff4ed5bfb6daab193be06880083))
* **cache:** 单条删除复核 awaiting_upload 且物理删除移到锁外（[#2134](https://github.com/cocomhub/sproxy/issues/2134)） ([22c22a6](https://github.com/cocomhub/sproxy/commit/22c22a673d265ad2cf57e3586e8034bed8066ea6))
* **cipherstream:** 密文头缺少 4B chunk-size 时 fail-closed（[#2193](https://github.com/cocomhub/sproxy/issues/2193)） ([582b585](https://github.com/cocomhub/sproxy/commit/582b5853b6d8202d9903f5c88b85d199d1c856e4))
* **cli:** `download --manifest` 卷边界（跨卷必须报错，否则静默 404） ([#2227](https://github.com/cocomhub/sproxy/issues/2227)) ([028a832](https://github.com/cocomhub/sproxy/commit/028a83204935f49b3fe0236f71df70606df1c5f1))
* **cli:** `download --manifest` 零位置参数 panic（分支顺序） ([#2225](https://github.com/cocomhub/sproxy/issues/2225)) ([8b27f19](https://github.com/cocomhub/sproxy/commit/8b27f1906d96c4b464b3f275b0e4ba2708ad9722))
* **cli:** `download` / `backup` 不再静默忽略多余参数 ([#2194](https://github.com/cocomhub/sproxy/issues/2194)) ([b07329e](https://github.com/cocomhub/sproxy/commit/b07329e289182733a321be7870bd2ef4548ccc45))
* **cli:** `meta --json` 输出**单个 JSON 文档**（此前两段，脚本无法解析） ([#2245](https://github.com/cocomhub/sproxy/issues/2245)) ([5067b80](https://github.com/cocomhub/sproxy/commit/5067b802bf1e5dd5d5597a7a432df75495900e55))
* **cli:** `upload --meta-manifest --jobs N` 的 **data race**（共享 used map） ([#2244](https://github.com/cocomhub/sproxy/issues/2244)) ([021519c](https://github.com/cocomhub/sproxy/commit/021519c52f5d33ae53674178c6a5eaff9d55be18))
* **cli:** stat &lt;文件&gt; 不再静默忽略参数（指路 meta） ([#2167](https://github.com/cocomhub/sproxy/issues/2167)) ([56e25e2](https://github.com/cocomhub/sproxy/commit/56e25e2b0c5f0529084034a637b8e7e6b047216d))
* **cli:** 清单卷 **显式优先于 cd**（此前误报冲突） ([#2229](https://github.com/cocomhub/sproxy/issues/2229)) ([d5a78ed](https://github.com/cocomhub/sproxy/commit/d5a78ed1029c6ff888b435a42e1c7e8c1b697adb))
* **cloud:** 跳过读侧校验必须留痕（skip_verify 不再静默） ([#2127](https://github.com/cocomhub/sproxy/issues/2127)) ([5d12d66](https://github.com/cocomhub/sproxy/commit/5d12d664f9fb89d33deb1610e1ce29f58df4d4cf))
* **download:** 加密卷密文头截断/损坏不得当作 0 字节成功下载（[#2131](https://github.com/cocomhub/sproxy/issues/2131)） ([d43be67](https://github.com/cocomhub/sproxy/commit/d43be670b90128bd089858281260598a56bc3d03))
* **e2e:** 停轮询先于等归零 + 分享创建断言改有界等待（修两个 UI e2e flake） ([#2122](https://github.com/cocomhub/sproxy/issues/2122)) ([182c44b](https://github.com/cocomhub/sproxy/commit/182c44b6600f6e87f328a4b5c444c32a8a5a8bf7))
* **files:** complete 元数据失败也必须完成会话（防临时文件已 rename 后死锁）（[#2130](https://github.com/cocomhub/sproxy/issues/2130)） ([33db50c](https://github.com/cocomhub/sproxy/commit/33db50cc7fed6ce08b73949e8ed9fd17bc63136e))
* **files:** complete 版本备份/覆盖审计使用 WithoutCancel 上下文（[#2183](https://github.com/cocomhub/sproxy/issues/2183)） ([4dd376a](https://github.com/cocomhub/sproxy/commit/4dd376ab0df519ef05d588cf8f2f3421af4d7639))
* **files:** rmdir 删除 meta 失败时不得释放配额（[#2217](https://github.com/cocomhub/sproxy/issues/2217)） ([3e60141](https://github.com/cocomhub/sproxy/commit/3e60141a34bce20c14592e8ff0ba4c49cb4762b4))
* **files:** session 持久化临时文件移出会话目录（防清理撞 Windows 占用）（[#2158](https://github.com/cocomhub/sproxy/issues/2158)） ([a8c85f5](https://github.com/cocomhub/sproxy/commit/a8c85f53f2bba921b625795d9892cd22bbc7ba5e))
* **files:** session 持久化在 rename 前做最终身份复核（[#2142](https://github.com/cocomhub/sproxy/issues/2142)） ([7aea4ec](https://github.com/cocomhub/sproxy/commit/7aea4ec58e20d26ee8b77cedd3203af5acd4e27e))
* **files:** session 持久化快照复制与提交身份复核（修两个 race）（[#2145](https://github.com/cocomhub/sproxy/issues/2145)） ([9209cab](https://github.com/cocomhub/sproxy/commit/9209cab82a1b64fe7a5af99053747f3a2cb85939))
* **files:** 会话清理容忍原子写在途临时名（修 Windows CI 红灯） ([#2155](https://github.com/cocomhub/sproxy/issues/2155)) ([0059ec4](https://github.com/cocomhub/sproxy/commit/0059ec439d2defa85d40274338a2e3a2360b043b))
* **files:** 分块读取短读必须 500（拒绝 200 + 截断体）（[#2100](https://github.com/cocomhub/sproxy/issues/2100)） ([bbec2ec](https://github.com/cocomhub/sproxy/commit/bbec2ec5c51df5399bc68c4aec2da5d138619ee9))
* **files:** 启动清理 session 持久化孤儿临时文件（[#2172](https://github.com/cocomhub/sproxy/issues/2172)） ([d61c9a3](https://github.com/cocomhub/sproxy/commit/d61c9a31c7bdb02bf604826bcc31025ea40c7b9e))
* **files:** 异步 session 持久化复核身份，防旧快照覆盖同 id 新会话（[#2136](https://github.com/cocomhub/sproxy/issues/2136)） ([e0a2c78](https://github.com/cocomhub/sproxy/commit/e0a2c78e4d44048f0c21038768876f3653db276b))
* **files:** 版本 GC 删除文件后同步清理 checksum 台账（[#2203](https://github.com/cocomhub/sproxy/issues/2203)） ([8f32565](https://github.com/cocomhub/sproxy/commit/8f325659cfe20a0d51ac6c04dc26516b4f3744fa))
* **files:** 版本文件 Sync 失败保留真实错误原因（[#2188](https://github.com/cocomhub/sproxy/issues/2188)） ([e676ed3](https://github.com/cocomhub/sproxy/commit/e676ed3a152d2c39871a3b22dbc8d45451ba9cc9))
* **files:** 版本文件 Sync/Close 成功后才写 checksum 台账（[#2200](https://github.com/cocomhub/sproxy/issues/2200)） ([98ae3fa](https://github.com/cocomhub/sproxy/commit/98ae3fa4b942013c79bd012e40549ffe55f2ba33))
* **hub:** 注册 ACK 必须先于「节点入路由表」（修真实竞态与长期 CI flake） ([#2116](https://github.com/cocomhub/sproxy/issues/2116)) ([1c69916](https://github.com/cocomhub/sproxy/commit/1c69916074577037ac522a57c67652a30d99027f))
* **hub:** 补上顺序修正遗留的「紧接 ACK 就断言已注册」用例 ([#2151](https://github.com/cocomhub/sproxy/issues/2151)) ([c9fbd83](https://github.com/cocomhub/sproxy/commit/c9fbd83092978a0eee51361bdc03e38480ef5c54))
* **hub:** 补齐「紧接注册就断言已入表」的剩余 3 处（外部测试包 + router） ([#2190](https://github.com/cocomhub/sproxy/issues/2190)) ([f7c41a7](https://github.com/cocomhub/sproxy/commit/f7c41a77981ae40102bd71b6b198ca0ceb20cf98))
* **meta:** `GET /api/files/meta` 的 tags 与 `GET /api/tags` **同源**（此前两条读路径） ([#2237](https://github.com/cocomhub/sproxy/issues/2237)) ([fe0a80a](https://github.com/cocomhub/sproxy/commit/fe0a80ada7717ce14d613cf436287fc5ff4f3eb8))
* **meta:** meta sidecar 删除失败时不得释放配额（[#2224](https://github.com/cocomhub/sproxy/issues/2224)） ([18c34be](https://github.com/cocomhub/sproxy/commit/18c34bebad8016090476ad43ab5fea9a59c77023))
* **reclaim:** 「同 sha256」是安全信号——冗余 meta 只删 meta、不删块 ([#2105](https://github.com/cocomhub/sproxy/issues/2105)) ([9670698](https://github.com/cocomhub/sproxy/commit/9670698fa5d07276757e52f2c58974a903ed8b1b))
* **reclaim:** 冗余 meta 的无引用块也回收（否则留下 24-33 个孤儿块/文件） ([#2113](https://github.com/cocomhub/sproxy/issues/2113)) ([f3ec5fc](https://github.com/cocomhub/sproxy/commit/f3ec5fcc9f0d4eb546807ee965420f5f160a2e72))
* **remotefs:** 夹具独占 xfer 身份文件（修 Windows 并行 rename 失败） ([#2149](https://github.com/cocomhub/sproxy/issues/2149)) ([b48b2af](https://github.com/cocomhub/sproxy/commit/b48b2af26d4a7e71d76e30fc7025e2b0648c2581))
* **remotefs:** 身份路径改 fail-closed（禁止回落到共享临时路径） ([#2156](https://github.com/cocomhub/sproxy/issues/2156)) ([3c639c3](https://github.com/cocomhub/sproxy/commit/3c639c38f1856db744b3a1ed587348d792530c06))
* **s3:** multipart complete 失败清理 meta 时同步释放配额（[#2230](https://github.com/cocomhub/sproxy/issues/2230)） ([0999650](https://github.com/cocomhub/sproxy/commit/09996509ad97f09c549c5dc87d1e18a44992aa1f))
* **search:** walk worker 在队列结束即退出（修「搜索恒 3s + 完整结果被误标 truncated」） ([#2164](https://github.com/cocomhub/sproxy/issues/2164)) ([dd0fbf2](https://github.com/cocomhub/sproxy/commit/dd0fbf24a486965c6bd5d0dcae675434edd7e1d8))
* **search:** 显式 timeout 同步放宽全局 deadline（否则 &gt;10s 仍被截断）（[#2177](https://github.com/cocomhub/sproxy/issues/2177)） ([ecf9809](https://github.com/cocomhub/sproxy/commit/ecf98098c91b7f2d75bf384891f6221b685d361d))
* **tags:** 能力未实现返回 **501**（此前 500 误报服务器故障）+ client `ErrUnsupported` 哨兵 ([#2215](https://github.com/cocomhub/sproxy/issues/2215)) ([4441dfb](https://github.com/cocomhub/sproxy/commit/4441dfb908014033998cdcceb8eff774200d4f78))
* **test:** 12 处「租户目录不可用 ⇒ t.Skip」收敛为 mustTaskDir 硬断言 ([#2112](https://github.com/cocomhub/sproxy/issues/2112)) ([d82c876](https://github.com/cocomhub/sproxy/commit/d82c87689fcf32683e9c9e5b7f7f6ae58b33088e))
* **webui-v2:** 任务表全选与 Ctrl+A 目标 + 配置校验字段级错误 ([#2212](https://github.com/cocomhub/sproxy/issues/2212)) ([a4b26bf](https://github.com/cocomhub/sproxy/commit/a4b26bfa937b0d446d1f337dae0fcae06cbeccc0))
* **webui-v2:** 可排序表头 aria-label 改为动态 ([#2098](https://github.com/cocomhub/sproxy/issues/2098)) ([46dfcb6](https://github.com/cocomhub/sproxy/commit/46dfcb6c52ba4a5f72bc9d216c6135f8b311726c))
* **webui-v2:** 左栏折叠空白 + 副标题矛盾 + 表头 aria 混杂 ([#2197](https://github.com/cocomhub/sproxy/issues/2197)) ([5989386](https://github.com/cocomhub/sproxy/commit/5989386017b29660d039da01383f07944f6cd2fe))
* **webui-v2:** 打包在途保护 + 巡检播报 + 拖拽层/切换按钮语义 ([#2211](https://github.com/cocomhub/sproxy/issues/2211)) ([4fbb3df](https://github.com/cocomhub/sproxy/commit/4fbb3dfaed0808a651833aea9e32c756d0ae4d69))
* **webui-v2:** 控制台任务表支持行导航键 ([#2128](https://github.com/cocomhub/sproxy/issues/2128)) ([295b038](https://github.com/cocomhub/sproxy/commit/295b038413c832b65bd49a4fb6232953bb1cb5fd))
* **webui-v2:** 控制台分区顺序以导航 DOM 为唯一来源 ([#2124](https://github.com/cocomhub/sproxy/issues/2124)) ([85cdeb6](https://github.com/cocomhub/sproxy/commit/85cdeb62051e6d20ad4a5eacddf00bd48ba41a86))
* **webui-v2:** 搜索框按 Esc 清空/失焦 ([#2120](https://github.com/cocomhub/sproxy/issues/2120)) ([20bb8dd](https://github.com/cocomhub/sproxy/commit/20bb8ddc18eadda06da35dd17dd7d5b95553c926))
* **webui-v2:** 搜索重建出路 + 上传播报不刷屏 + 预览可访问名 + 横幅竞态 ([#2220](https://github.com/cocomhub/sproxy/issues/2220)) ([bfc4e76](https://github.com/cocomhub/sproxy/commit/bfc4e760b22defb5ba55d4770014a2ecc7215d74))
* **webui-v2:** 焦点在复选框时行导航仍生效 ([#2111](https://github.com/cocomhub/sproxy/issues/2111)) ([8661c57](https://github.com/cocomhub/sproxy/commit/8661c57d1ff65d5ea31bf795ac990ce80d492cfd))
* **webui-v2:** 移动端抽屉打不开 + inflight 丢 label + 命令面板错域 ([#2207](https://github.com/cocomhub/sproxy/issues/2207)) ([497a9c3](https://github.com/cocomhub/sproxy/commit/497a9c3ab08582efe398dcabd6c6db42c5a2b135))
* **webui-v2:** 窄屏「更多」菜单支持方向键 ([#2115](https://github.com/cocomhub/sproxy/issues/2115)) ([303bb2f](https://github.com/cocomhub/sproxy/commit/303bb2f69dcaa14150c1c059f6b2d906a2c9b5bc))
* **webui-v2:** 筛选 chip 给整句 aria-label ([#2104](https://github.com/cocomhub/sproxy/issues/2104)) ([60382b6](https://github.com/cocomhub/sproxy/commit/60382b657aecbd7247c5d4833cc38b23448a555e))
* **webui-v2:** 长文本适配容器宽度（表格不再横向滚动，预览标题换行） ([#2241](https://github.com/cocomhub/sproxy/issues/2241)) ([9ef6c05](https://github.com/cocomhub/sproxy/commit/9ef6c051b93b7c7ff0074bef5883de9dff0d6fda))
* **webui-v2:** 预览切换文件时向读屏播报 ([#2108](https://github.com/cocomhub/sproxy/issues/2108)) ([bafccff](https://github.com/cocomhub/sproxy/commit/bafccff731f6d0f018008abdc068da3751e94d12))


### Changed

* **agents:** 沉淀数据面删除/并发/账本硬化纪律与归档（[#2126](https://github.com/cocomhub/sproxy/issues/2126)） ([7d676d2](https://github.com/cocomhub/sproxy/commit/7d676d292262fcca93768bea38947e4a28a2ac66))
* **architecture:** 判据 26–39 入权威文档 + 拆包检查清单 + 瘦身终态（[#2162](https://github.com/cocomhub/sproxy/issues/2162)） ([5173fc0](https://github.com/cocomhub/sproxy/commit/5173fc0694186eb2883e531cef6ec37f8ab50ddf))
* **architecture:** 判据 40–42 入权威文档 + 重复实现扫描方法沉淀（[#2209](https://github.com/cocomhub/sproxy/issues/2209)） ([46179da](https://github.com/cocomhub/sproxy/commit/46179daba555f959d88d1948601d3615b8482836))
* **architecture:** 补「服务端域包索引」（54 个 pkg/server/* 包）（[#2218](https://github.com/cocomhub/sproxy/issues/2218)） ([d6fde28](https://github.com/cocomhub/sproxy/commit/d6fde28ecab0a91f9cfd748ab8123529b38e39ad))
* **archive:** 修正 secretdata 缓存验证结论（private 策略不缓存）（[#2174](https://github.com/cocomhub/sproxy/issues/2174)） ([98dd728](https://github.com/cocomhub/sproxy/commit/98dd72888ce0fe91e6ffb0b3ed6029e1cdf4e5fe))
* **archive:** 记录存储/缓存优化决策与剩余项验证口径（[#2170](https://github.com/cocomhub/sproxy/issues/2170)） ([e20a824](https://github.com/cocomhub/sproxy/commit/e20a824327b0fdd345092107e4de6022c7bd4005))
* **audit:** 冷段首/末时间缓存，避免每次查询重复区间探测（[#2152](https://github.com/cocomhub/sproxy/issues/2152)） ([e616f00](https://github.com/cocomhub/sproxy/commit/e616f00d2e9e1da52603f164ce62460617219b6e))
* **authstate:** 认证运行期状态下放 pkg/server/authstate（-270 行）（[#2150](https://github.com/cocomhub/sproxy/issues/2150)） ([b30954e](https://github.com/cocomhub/sproxy/commit/b30954e42f064ffc07524a92d1fd242e8a05fa5a))
* **backupview,syncview:** 覆盖率补洼 28.0%→47.7% / 24.1%→43.7%（含 2 个 nil 缺口修复）（[#2185](https://github.com/cocomhub/sproxy/issues/2185)） ([fa2e797](https://github.com/cocomhub/sproxy/commit/fa2e797c6e7802245e7fc7ad0067ffe595b57600))
* **cache:** 大范围失效/清空改为 deleting 栅栏 + 锁外删除（不长期持池锁）（[#2119](https://github.com/cocomhub/sproxy/issues/2119)） ([588d55a](https://github.com/cocomhub/sproxy/commit/588d55a994e78598670b6ee49f50a82b66ca23e9))
* **cache:** 读命中把 deleting 栅栏检查与 Pin 合并为一次锁（[#2123](https://github.com/cocomhub/sproxy/issues/2123)） ([275fbaa](https://github.com/cocomhub/sproxy/commit/275fbaa7005503b49a70f701dc9eef1775a7e69e))
* **capacity:** 账本稳定槽位实例身份 + 旧 hostname-PID 分片合并（[#2121](https://github.com/cocomhub/sproxy/issues/2121)） ([4feadc7](https://github.com/cocomhub/sproxy/commit/4feadc7aa49c7d1f63b378d785849ade6d825fd1))
* **certmgr:** ACMEConfig 收敛为单一定义（config 侧改别名，删掉逐字段转换） ([#2243](https://github.com/cocomhub/sproxy/issues/2243)) ([6668414](https://github.com/cocomhub/sproxy/commit/6668414b65b0658e87395e80c0a79576aceedb7f))
* **cli:** `tree --json` 节点复用 `client.FileInfo`（与 list/search 同形状） ([#2235](https://github.com/cocomhub/sproxy/issues/2235)) ([74d2860](https://github.com/cocomhub/sproxy/commit/74d28601a718edcb2fb67a6a25c31262e82d87ab))
* **client:** 卷导出归档夹具收敛为 clienttest.VolumeExportTar（两份逐字副本 → 1） ([#2187](https://github.com/cocomhub/sproxy/issues/2187)) ([d05c14d](https://github.com/cocomhub/sproxy/commit/d05c14df539bd1740649da77f7151204837c86dc))
* **cloud:** 异步下载用例降到 3MiB（消掉负载敏感超时族，I/O 降 10×） ([#2221](https://github.com/cocomhub/sproxy/issues/2221)) ([da5c5d2](https://github.com/cocomhub/sproxy/commit/da5c5d2a3b71c9e86157969e60b66cc7a9affcca))
* **dedup:** 收敛 6 组重复实现（卷 extra / meta 合并 / 前缀判定 / owner 可见性 / 远端路径 / Move）（[#2160](https://github.com/cocomhub/sproxy/issues/2160)） ([735bcf4](https://github.com/cocomhub/sproxy/commit/735bcf49ec1c9fd29462700a01fd3ed3f59d7c73))
* **dedup:** 第二轮收敛（errString 4 份 → pkg/errtext；volumeTypePrivate 2 份 → volume.TypePrivate）（[#2205](https://github.com/cocomhub/sproxy/issues/2205)） ([8415253](https://github.com/cocomhub/sproxy/commit/8415253b445bd673e398295a4a911add54c9e686))
* **e2e:** Playwright 动作级超时 519 处内联数字收敛为 e2eTimeout() ([#2137](https://github.com/cocomhub/sproxy/issues/2137)) ([dabe158](https://github.com/cocomhub/sproxy/commit/dabe158e7c926098f8f2cd634247dca76ce53d6d))
* **e2e:** waitLoc 统一套用窗口下限（522 个调用点一次性受益） ([#2132](https://github.com/cocomhub/sproxy/issues/2132)) ([9b366ce](https://github.com/cocomhub/sproxy/commit/9b366ce66e35f004052e95342c98155f42f5555d))
* **e2e:** 等待窗口下限与「等文本」轮询收敛为唯一实现 ([#2129](https://github.com/cocomhub/sproxy/issues/2129)) ([98effe3](https://github.com/cocomhub/sproxy/commit/98effe38f3f18cd6fb28e666e242eaa932f4f2fe))
* **externalops,tiermanager:** 覆盖率补洼 10.9%→46.9% / 9.0%→87.8%（[#2171](https://github.com/cocomhub/sproxy/issues/2171)） ([afc82a7](https://github.com/cocomhub/sproxy/commit/afc82a7d2d34d9833b4a1bd8b672a6587b4d622f))
* **externalops:** 外部卷对象操作下放 pkg/server/externalops（-552 行）（[#2143](https://github.com/cocomhub/sproxy/issues/2143)） ([13836e6](https://github.com/cocomhub/sproxy/commit/13836e6171732d718f9e98e74a4363cddb3171b8))
* **filesmeta,volumeexport:** 覆盖率补洼 7.8%→66.3% / 8.6%→18.3%（[#2168](https://github.com/cocomhub/sproxy/issues/2168)） ([e5bb443](https://github.com/cocomhub/sproxy/commit/e5bb44346a24c948c068e8bd346c8e8ba6b37bb1))
* **filesmeta:** meta sidecar 策略下放 pkg/server/filesmeta（-559 行）（[#2135](https://github.com/cocomhub/sproxy/issues/2135)） ([8815ae1](https://github.com/cocomhub/sproxy/commit/8815ae17cbd429b9b8a6b9f8c1e0974691fdc03b))
* **files:** 索引快照条目/信封收敛为**单一类型**（删 3 个冗余结构别名） ([#2239](https://github.com/cocomhub/sproxy/issues/2239)) ([9c234da](https://github.com/cocomhub/sproxy/commit/9c234daef6af0c09fce5f5414dee1d36ba405046))
* **gc:** 标注 GC 在远端大卷的真实成本（&gt;15 分钟）并指引优先用 reclaim-* ([#2144](https://github.com/cocomhub/sproxy/issues/2144)) ([512739f](https://github.com/cocomhub/sproxy/commit/512739f4fb2d648fedc357d70a00cc2140b77912))
* **gc:** 网络列举与 scrypt 解密移出写锁 + 并发列举（远端大卷 GC 不再长时间阻塞写） ([#2148](https://github.com/cocomhub/sproxy/issues/2148)) ([3b8901f](https://github.com/cocomhub/sproxy/commit/3b8901fcc6547b76d30c2ab958986c0b14e35864))
* **media:** 覆盖率 44.1%→97.1%（共享装配 + 选型委托）（[#2226](https://github.com/cocomhub/sproxy/issues/2226)） ([7b57024](https://github.com/cocomhub/sproxy/commit/7b570246baab7c8a18ab974aab3768c9e59bf1c0))
* **meshapi:** mesh 只读面契约上移为公共包（SDK ↔ 服务端视图 5 份副本 → 1） ([#2234](https://github.com/cocomhub/sproxy/issues/2234)) ([872e211](https://github.com/cocomhub/sproxy/commit/872e211c0d60a24c0505bbf9a54551a2fe656bbf))
* **meta:** sidecar 原始字节读取收敛为唯一实现（远程面复用 + 补 ctx 短路） ([#2159](https://github.com/cocomhub/sproxy/issues/2159)) ([ac21f96](https://github.com/cocomhub/sproxy/commit/ac21f96b3046e54239ba0738b72a101c3765bb67))
* **meta:** 响应/CLI 去冗余——标签只在**顶层投影**出现（extra 不再重复 tags） ([#2233](https://github.com/cocomhub/sproxy/issues/2233)) ([8f9762d](https://github.com/cocomhub/sproxy/commit/8f9762d4372a8448e61bbbfd94efd75394bcb6a9))
* **meta:** 字段权威表（checksum 家族 + tags 三层语义） ([#2242](https://github.com/cocomhub/sproxy/issues/2242)) ([f483212](https://github.com/cocomhub/sproxy/commit/f483212eaaff8d098c84c326bf4788ea0aac7f25))
* **meta:** 标签统一存 `Extra["tags"]`（消除双份存储）+ 侧车格式去冗余 ([#2216](https://github.com/cocomhub/sproxy/issues/2216)) ([bb6d61b](https://github.com/cocomhub/sproxy/commit/bb6d61b90f250e59b3026cacdb8788b44cb096b8))
* **metrics:** 桶直方图收敛为 internal/histogram 唯一实现（两处副本 + 重复测试） ([#2169](https://github.com/cocomhub/sproxy/issues/2169)) ([35e9867](https://github.com/cocomhub/sproxy/commit/35e986748c2605df4bb298a6fb422ab856a1a363))
* **remove:** 删除重试统一到 internal/fsretry（收敛三份实现） ([#2161](https://github.com/cocomhub/sproxy/issues/2161)) ([48a951c](https://github.com/cocomhub/sproxy/commit/48a951cf2cd9368df8f3576f3cde5cbe16781be2))
* **rootfs:** 覆盖率 59.8%→76.1%（FS 写面三操作 + 加密卷改名不变式）（[#2231](https://github.com/cocomhub/sproxy/issues/2231)） ([b7b5e96](https://github.com/cocomhub/sproxy/commit/b7b5e9696c46a0d3c2c31cc72ac7434856e2617a))
* **secretdata:** 覆盖写旧版本数据删除移出卷锁（数据先、meta 后）（[#2097](https://github.com/cocomhub/sproxy/issues/2097)） ([f2b6c7f](https://github.com/cocomhub/sproxy/commit/f2b6c7f084419973ff3f6cdd3bb6d3267d51a37f))
* **secretsview:** 覆盖率 23.3%→53.7% + 修复 secret 名路径穿越（[#2191](https://github.com/cocomhub/sproxy/issues/2191)） ([b53d3c2](https://github.com/cocomhub/sproxy/commit/b53d3c21357547bd1cb4c23d01633114852bb8f3))
* **server:** UploadResponse 改别名到 pkg/files（三处定义 → 1，删掉漂移守卫） ([#2219](https://github.com/cocomhub/sproxy/issues/2219)) ([fea442d](https://github.com/cocomhub/sproxy/commit/fea442d5a23c1ba569b085e459cab072c4bc10d3))
* **server:** 测试夹具收敛为 servertest / testutil.ServeRequest（并修一处潜在 nil deref） ([#2195](https://github.com/cocomhub/sproxy/issues/2195)) ([b091146](https://github.com/cocomhub/sproxy/commit/b091146578584fa0b6b3cfd2417b9037ab404cbf))
* **server:** 配额视图与 rebalance 响应改别名到 client（wire 单源）+ client e2e 转外部测试包 ([#2232](https://github.com/cocomhub/sproxy/issues/2232)) ([cc70d3d](https://github.com/cocomhub/sproxy/commit/cc70d3d7f2d4f83b6f46ba8f33ef41f489af1d63))
* **storage:** LogicalSize 复用明文大小缓存，加密分块下载不再每块扫描全文件（[#2147](https://github.com/cocomhub/sproxy/issues/2147)） ([b142cef](https://github.com/cocomhub/sproxy/commit/b142cef622b699b8be01511fa1c60e2c715b9781))
* **sync:** Link / WriteFromStagedPath 转发收敛为唯一 helper（21 份手写副本 → 1） ([#2165](https://github.com/cocomhub/sproxy/issues/2165)) ([b1d2170](https://github.com/cocomhub/sproxy/commit/b1d21707cc545c1ebcdb4fe6e223fda7c1cd66ed))
* **sync:** Move / Copy / WriteIfAbsent 转发收敛为唯一 helper（21 份手写副本） ([#2166](https://github.com/cocomhub/sproxy/issues/2166)) ([00a9cc1](https://github.com/cocomhub/sproxy/commit/00a9cc14d82675dbd3ffed50c47a8e9956cef6d9))
* **sync:** ReserveSpace 转发收敛为唯一 helper（10 份手写副本 → 1） ([#2163](https://github.com/cocomhub/sproxy/issues/2163)) ([a43dbc2](https://github.com/cocomhub/sproxy/commit/a43dbc2ab70f719a5c16bfe07cc04848f0253560))
* **sync:** 新增 pkg/sync/fstest FS 核心契约套件（ftp/sftp 用例收敛 + 修正口径分叉） ([#2182](https://github.com/cocomhub/sproxy/issues/2182)) ([eca8fd7](https://github.com/cocomhub/sproxy/commit/eca8fd7d1ec48073af3cc60093931bc3e07ccffe))
* **testutil:** 260 处测试 HTTP 调用改走独立连接池（硬规则 17 落地） ([#2141](https://github.com/cocomhub/sproxy/issues/2141)) ([5636594](https://github.com/cocomhub/sproxy/commit/5636594ee36f962204b76c497569c3cb67b6edd3))
* **testutil:** multipart 上传助手收敛为 testutil.UploadMultipart（两份逐字副本 → 1） ([#2186](https://github.com/cocomhub/sproxy/issues/2186)) ([9488bcf](https://github.com/cocomhub/sproxy/commit/9488bcfacc9f8bf4235fc1c8a9d0ec3fd96d7108))
* **testutil:** 回环 echo 服务夹具收敛为 testutil.StartEchoServer（7 份 → 1） ([#2202](https://github.com/cocomhub/sproxy/issues/2202)) ([c05536e](https://github.com/cocomhub/sproxy/commit/c05536e6d498e2574e1c8ef52bd4b60f477e1b90))
* **testutil:** 本地写文件夹具收敛为 testutil.WriteFile（5 份逐字副本 → 1） ([#2201](https://github.com/cocomhub/sproxy/issues/2201)) ([f316ec9](https://github.com/cocomhub/sproxy/commit/f316ec9d592a67b59f0f8bbe8118f58a9f744da9))
* **testutil:** 本地读写文件夹具收敛为 testutil.WriteFile/ReadFile（syncexec ↔ syncmgr） ([#2208](https://github.com/cocomhub/sproxy/issues/2208)) ([fe1fa65](https://github.com/cocomhub/sproxy/commit/fe1fa658be2667ade361569a7fd12c06a92dbbc4))
* **testutil:** 语料播种 + 明文扫描夹具收敛（migrate 2 份、cloud/server 2 份） ([#2206](https://github.com/cocomhub/sproxy/issues/2206)) ([235cac2](https://github.com/cocomhub/sproxy/commit/235cac2d62d329e53ba66e30f82fc4f15259d7af))
* **textx:** 字符串截断 6 份副本收敛为 internal/textx，统一按 rune 切 ([#2101](https://github.com/cocomhub/sproxy/issues/2101)) ([4be1e5c](https://github.com/cocomhub/sproxy/commit/4be1e5c50bd13c1a44b3f108cb23e3651c2e4654))
* **uservolumeview:** 用户卷 HTTP 面下放 pkg/server/uservolumeview（-638 行）（[#2118](https://github.com/cocomhub/sproxy/issues/2118)） ([09ce4d2](https://github.com/cocomhub/sproxy/commit/09ce4d25722bab8e989a499c0f6f679d8e610f6e))
* **uservolume:** 合并 uservolumeview 回单一领域包（消除为拆而拆）（[#2125](https://github.com/cocomhub/sproxy/issues/2125)） ([347b6ca](https://github.com/cocomhub/sproxy/commit/347b6cad52efda339e481de45a24bc46bcf0743a))
* **versioncmd:** 两个二进制的 version 命令装配收敛为 internal/versioncmd ([#2106](https://github.com/cocomhub/sproxy/issues/2106)) ([fce283d](https://github.com/cocomhub/sproxy/commit/fce283d8df2404deea0d3b0d6891c736135af88d))
* **versioning:** 覆盖率 10.9%→22.6% + 清理 4 处遗留 DEBUG println（[#2196](https://github.com/cocomhub/sproxy/issues/2196)） ([db884e0](https://github.com/cocomhub/sproxy/commit/db884e00645f344edd77a14d9840f54ee2c1d261))
* **versioning:** 覆盖率 22.6%→68.9%（真实版本桶端到端 + 3 处 nil 缺口）（[#2210](https://github.com/cocomhub/sproxy/issues/2210)） ([dc08609](https://github.com/cocomhub/sproxy/commit/dc08609c89338c097f07598dac3060369041d7d4))
* **volumeexport:** 卷导出/导入 HTTP 面下放 pkg/server/volumeexport（-586 行）（[#2103](https://github.com/cocomhub/sproxy/issues/2103)） ([fb3ee21](https://github.com/cocomhub/sproxy/commit/fb3ee21300ed78c21c4fef0f56d5848c976ccafe))
* **volumeexport:** 覆盖率 18.3%→74.3%（端到端导出/导入 + 1 处 nil 缺口）（[#2199](https://github.com/cocomhub/sproxy/issues/2199)） ([685f623](https://github.com/cocomhub/sproxy/commit/685f6231a60de9c802ae8e35f9492c400679860e))
* **volumesettings:** 覆盖率补洼 14.8%→72.7%（[#2179](https://github.com/cocomhub/sproxy/issues/2179)） ([f4f0849](https://github.com/cocomhub/sproxy/commit/f4f084954fefbb157e270fd0f349bb7a32771352))
* **webdav:** 测试夹具与重复断言收敛（memFS 两份逐字副本 + size 解析表两处） ([#2175](https://github.com/cocomhub/sproxy/issues/2175)) ([c1c958c](https://github.com/cocomhub/sproxy/commit/c1c958ce42804a83fbf1efe62f9714330f08453b))
* **webui:** 两域 IA 与任务表迁移的路由收尾 ([#2181](https://github.com/cocomhub/sproxy/issues/2181)) ([8e79bbb](https://github.com/cocomhub/sproxy/commit/8e79bbb757b6dac69fbf33a23015928f0fcc94a3))
* **wire:** 版本/密钥/事件三组 wire 契约上移为公共包（6 份副本 → 3 个契约包） ([#2240](https://github.com/cocomhub/sproxy/issues/2240)) ([57a7542](https://github.com/cocomhub/sproxy/commit/57a75423965bc8aaa4f5a715499a3538e2e9cc87))
* **xfer:** ReceiveInto 一致性套件收为一份（四个传输各写一遍 → xfertest） ([#2176](https://github.com/cocomhub/sproxy/issues/2176)) ([cfa22f1](https://github.com/cocomhub/sproxy/commit/cfa22f156463cbd17f87d3d64b05a55caa181cd1))

## [0.28.0](https://github.com/cocomhub/sproxy/compare/v0.27.0...v0.28.0) (2026-12-08)


### Added

* **api,cli:** 「只修缺失分块」HTTP 面 + sclient 命令（先备份再写） ([#1700](https://github.com/cocomhub/sproxy/issues/1700)) ([75a2ac6](https://github.com/cocomhub/sproxy/commit/75a2ac62236bb94cfb090c06af03502324dad318))
* **archcheck,webui:** 写面契约反向门禁（R81）+ 视图不得重定义能力全局 ([#1774](https://github.com/cocomhub/sproxy/issues/1774)) ([f0a94a7](https://github.com/cocomhub/sproxy/commit/f0a94a7c9aeaa6c190f9bd4f7f1bff43ae799037))
* **archcheck:** R80 收录 concurrent（「本次没跑」也属读面契约） ([#1900](https://github.com/cocomhub/sproxy/issues/1900)) ([b58d3af](https://github.com/cocomhub/sproxy/commit/b58d3af5b5213fb52fbbee3fe5abb5d859cf5402))
* **archcheck:** 权威文档引用代码位置不得漂移（R74）+ 修 cache staging 并发竞态 ([#1660](https://github.com/cocomhub/sproxy/issues/1660)) ([e3e8881](https://github.com/cocomhub/sproxy/commit/e3e8881752960aa64f3e7b77030d125699674fa5))
* **audit,webui:** 审计 limit 截断显式标 truncated + 能力矩阵「关键 API」门禁 ([#1760](https://github.com/cocomhub/sproxy/issues/1760)) ([6ed1f96](https://github.com/cocomhub/sproxy/commit/6ed1f967f8f07789d9202d459405a41158cd0fb3))
* **audit:** 「无主缺失」单独计数并登记事项（指标可归因才能行动） ([#2059](https://github.com/cocomhub/sproxy/issues/2059)) ([d445b06](https://github.com/cocomhub/sproxy/commit/d445b06329a063dd78cc32d1d58156a937e56835))
* **audit:** 审计历史读取失败必须标 partial（+ 读面契约收口成独立文档） ([#1734](https://github.com/cocomhub/sproxy/issues/1734)) ([ad0420e](https://github.com/cocomhub/sproxy/commit/ad0420e6163bd8fd51c5f163298ec77679495ad6))
* **audit:** 索引外 meta 登记为可处置事项（`blob_stray_meta`） ([#2094](https://github.com/cocomhub/sproxy/issues/2094)) ([b87d35d](https://github.com/cocomhub/sproxy/commit/b87d35d5f20f6a67a9122c748f476b6f8673d2b5))
* **audit:** 索引外 meta 的事项带上**位置样例**（可直接定位清理） ([#2095](https://github.com/cocomhub/sproxy/issues/2095)) ([1932a21](https://github.com/cocomhub/sproxy/commit/1932a210ef250a41ce87b9bb616a0c4759e36155))
* **audit:** 索引外 meta 的样例带摘要（size/sha256/missing_chunks）——可判定「残留」还是「索引漏登记」 ([#2096](https://github.com/cocomhub/sproxy/issues/2096)) ([9106b67](https://github.com/cocomhub/sproxy/commit/9106b679ebc64bc999c8b33fdd241a1ed2f6468e))
* **cache-ui:** 未解析列显示原因分布 ([#1688](https://github.com/cocomhub/sproxy/issues/1688)) ([39e551b](https://github.com/cocomhub/sproxy/commit/39e551ba186cc8ca6fb33b0964a866384255f2bb))
* **cache-ui:** 非 admin 不再看到管理入口 ([#1648](https://github.com/cocomhub/sproxy/issues/1648)) ([0f71154](https://github.com/cocomhub/sproxy/commit/0f71154e57fe6f674a2d94e1015cd21400eac282))
* **cache:** 「配置了但装配失败」的池必须可见 ([#1658](https://github.com/cocomhub/sproxy/issues/1658)) ([59c7031](https://github.com/cocomhub/sproxy/commit/59c70318bae630e886901a28f0f9097ed34b3290))
* **cache:** awaiting_upload 周期补传（此前只在进程启动时跑一轮）([#1657](https://github.com/cocomhub/sproxy/issues/1657)) ([348acc7](https://github.com/cocomhub/sproxy/commit/348acc77aa1ee8c5ab6f804bd14c7b6a4c5c9cf0))
* **cache:** 不可达条目优先淘汰（未解析孤儿不再只等容量压力）([#1680](https://github.com/cocomhub/sproxy/issues/1680)) ([281df86](https://github.com/cocomhub/sproxy/commit/281df86cc71b7ad0528d0bb7d2cfd4498028926c))
* **cache:** 决策原因/落盘失败可观测；真机定位「满水位」导致 0 命中 ([#1848](https://github.com/cocomhub/sproxy/issues/1848)) ([ac4d478](https://github.com/cocomhub/sproxy/commit/ac4d478fdda6ef61cad8835a16eda4a03ffc8ccc))
* **cache:** 启动时报出「无主状态产物」([#1639](https://github.com/cocomhub/sproxy/issues/1639)) ([0794d4f](https://github.com/cocomhub/sproxy/commit/0794d4f7b38514e14758e3ce8d53aea6ecc69b8b))
* **cache:** 未解析条目给出分类原因与可操作建议 ([#1670](https://github.com/cocomhub/sproxy/issues/1670)) ([5acd9bd](https://github.com/cocomhub/sproxy/commit/5acd9bdfd8ba5fcf967227085e96c17f300d77d2))
* **cache:** 池列表回显「哪些卷在用」([#1633](https://github.com/cocomhub/sproxy/issues/1633)) ([32e076c](https://github.com/cocomhub/sproxy/commit/32e076c868c1e44c9a792963aa77633191f7ded1))
* **cli:** `sclient issues-resolve`（事项人工闭环，补全运维面） ([#1860](https://github.com/cocomhub/sproxy/issues/1860)) ([622d1bc](https://github.com/cocomhub/sproxy/commit/622d1bc67b2a36016e4cf5a1e393ae22b6e46135))
* **cli:** `sclient resolve <url>`（分享→直链，补齐排障/修复前置能力） ([#1889](https://github.com/cocomhub/sproxy/issues/1889)) ([4d3ba7c](https://github.com/cocomhub/sproxy/commit/4d3ba7c5f6fa89d7a29bf884ac59b9fed8c0b6a8))
* **cli:** issues 批量闭环 + 展示 last_error ([#1872](https://github.com/cocomhub/sproxy/issues/1872)) ([04d4ebf](https://github.com/cocomhub/sproxy/commit/04d4ebf99e67b09a4d8b378e775ed5dafdd7ecfc))
* **cli:** sclient issues（待处理事项只读运维面） ([#1838](https://github.com/cocomhub/sproxy/issues/1838)) ([f8fa474](https://github.com/cocomhub/sproxy/commit/f8fa474c690303d4f0a3cc15305214e81dadbf22))
* **cli:** 刷新期打印重建阶段（scanning → swapping），把「慢」与「卡住」分开 ([#1805](https://github.com/cocomhub/sproxy/issues/1805)) ([05c5b56](https://github.com/cocomhub/sproxy/commit/05c5b56820cc70e93bbfe5911fa0d447a4a25b69))
* **cli:** 审计结果来自缓存时明确提示（`--refresh` 才取现场值） ([#2063](https://github.com/cocomhub/sproxy/issues/2063)) ([72073f8](https://github.com/cocomhub/sproxy/commit/72073f877d38f4f1c85947868d9755eca43e69c8))
* **cloud:** 任务搜索下推服务端（修 v2「假搜索」）([#1769](https://github.com/cocomhub/sproxy/issues/1769)) ([f95c7ba](https://github.com/cocomhub/sproxy/commit/f95c7bac94477bcd6f93cffa3f8d71ade5638489))
* **config:** hub.max_streams + relay start --max-streams（并发流上限可配） ([#1749](https://github.com/cocomhub/sproxy/issues/1749)) ([f5d5f12](https://github.com/cocomhub/sproxy/commit/f5d5f123d68c1c130f2f97121ffa8745ff8f5b36))
* **config:** 事项执行节奏可配置（tick_budget / item_timeout / max_attempts） ([#2021](https://github.com/cocomhub/sproxy/issues/2021)) ([87c3c9b](https://github.com/cocomhub/sproxy/commit/87c3c9bce6f15f496a57a7aac33031afc75ede13))
* **dav:** 条件请求（If-Match/If-None-Match/If-Unmodified-Since）+ 强 ETag ([#1828](https://github.com/cocomhub/sproxy/issues/1828)) ([2c40fb5](https://github.com/cocomhub/sproxy/commit/2c40fb5aafc06877a53487310006f92b7d9fef4e))
* **issues:** 「不适用自动处理」立即转人工，不消耗重试额度 ([#1868](https://github.com/cocomhub/sproxy/issues/1868)) ([f97e9d8](https://github.com/cocomhub/sproxy/commit/f97e9d8cf2ba81eeafaa6c877681fd1a9f91deb5))
* **issues:** /api/issues 实现 q + offset/limit 分页，UI 改用服务端分页 ([#1894](https://github.com/cocomhub/sproxy/issues/1894)) ([4379687](https://github.com/cocomhub/sproxy/commit/43796871df2abe33b56a2bcbccfe551c6db9d668))
* **issues:** blob_chunk_missing 自动修复执行器（parity 自愈，默认关闭） ([#1818](https://github.com/cocomhub/sproxy/issues/1818)) ([ad8b65a](https://github.com/cocomhub/sproxy/commit/ad8b65a8d2f4934221bda6e6c496a394b15d360d))
* **issues:** parity 段缺失登记为事项（避免"以为还有冗余"） ([#2038](https://github.com/cocomhub/sproxy/issues/2038)) ([10fd87a](https://github.com/cocomhub/sproxy/commit/10fd87a649bd180ba138bf0d16f35502f52477c8))
* **issues:** reopen 支持 --force（清除过期的 retryable 标记） ([#2041](https://github.com/cocomhub/sproxy/issues/2041)) ([650106d](https://github.com/cocomhub/sproxy/commit/650106dd27b649fc48760e6d8b10665b52d4c022))
* **issues:** 目标失效自动闭环 + 取消不烧重试额度（打通"事项→修复"最后一段） ([#1987](https://github.com/cocomhub/sproxy/issues/1987)) ([2737d2f](https://github.com/cocomhub/sproxy/commit/2737d2fdff6666b8e1f6c46204373271aad5b27a))
* **issues:** 重新排队端点 + issues-retry CLI ([#2012](https://github.com/cocomhub/sproxy/issues/2012)) ([2760e93](https://github.com/cocomhub/sproxy/commit/2760e93f0da280c8c4fb05ba1dd3f58127fe64d6))
* **mesh:** mesh node --max-streams（中继/直连 Serve 并发流上限可配） ([#1758](https://github.com/cocomhub/sproxy/issues/1758)) ([32def82](https://github.com/cocomhub/sproxy/commit/32def825c6b6f4c76a95bd3d18d503aade049d9c))
* **mesh:** 多跳 E2E 默认开启（--no-e2e 逃生） ([#1698](https://github.com/cocomhub/sproxy/issues/1698)) ([a02a61e](https://github.com/cocomhub/sproxy/commit/a02a61e9792099049ecdd575c45c41866e5b1dc6))
* **metrics:** 进程级拒流计数（xfer listener 拒绝可观测） ([#1754](https://github.com/cocomhub/sproxy/issues/1754)) ([d37f3d2](https://github.com/cocomhub/sproxy/commit/d37f3d2c406c9a826e09b553bf4aeff9fad7b1fd))
* **mkdir:** 目录已存在不得声称「已创建」（成功语义 outcome 扩到 mkdir） ([#1686](https://github.com/cocomhub/sproxy/issues/1686)) ([c8da615](https://github.com/cocomhub/sproxy/commit/c8da615b7dfcb6e7f68981ae048be35be1681f5f))
* **p2p:** p2p listen --max-streams（直连 Serve 并发流上限可配） ([#1765](https://github.com/cocomhub/sproxy/issues/1765)) ([c3fc897](https://github.com/cocomhub/sproxy/commit/c3fc897902a71f912efd3b21ab749a2224d1c27e))
* **read:** 聚合列表「某卷读不到」必须显式标 partial，不得显示成「本来没有」 ([#1722](https://github.com/cocomhub/sproxy/issues/1722)) ([24266aa](https://github.com/cocomhub/sproxy/commit/24266aa368d9fcca151c5a44df2dd250b18d82b1))
* **relay:** Serve 并发流上限 256（背压），补中继面同类 DoS 缺口 ([#1742](https://github.com/cocomhub/sproxy/issues/1742)) ([1b3299f](https://github.com/cocomhub/sproxy/commit/1b3299fac953f14125b65c338e19b987672546a9))
* **rename,delete:** 成功语义 outcome 收口（renamed/unchanged、deleted/absent） ([#1697](https://github.com/cocomhub/sproxy/issues/1697)) ([1654a13](https://github.com/cocomhub/sproxy/commit/1654a13191b7bc40568824826ef0aea24ed422f9))
* **repair:** `repair-chunks` 成功后自动闭环 `blob_chunk_missing` 事项 ([#1874](https://github.com/cocomhub/sproxy/issues/1874)) ([73d1092](https://github.com/cocomhub/sproxy/commit/73d1092033b3073e1adb406be71a47dcb9d1fec1))
* **repair:** v1 随机档支持单块修复（重新加密 + 回写 meta） ([#1970](https://github.com/cocomhub/sproxy/issues/1970)) ([a269b6b](https://github.com/cocomhub/sproxy/commit/a269b6bdbbbf25eebd3a43925610fc123717c703))
* **repair:** 从 erasure parity 自愈缺失分块（无需外部源） ([#1810](https://github.com/cocomhub/sproxy/issues/1810)) ([472a0e5](https://github.com/cocomhub/sproxy/commit/472a0e5838f71c602e10d4ce1c122c0d2ac63831))
* **repair:** 取源前探测「尾部可读性」，截断源直接转人工（不再白读上百 MB） ([#1999](https://github.com/cocomhub/sproxy/issues/1999)) ([3d0280f](https://github.com/cocomhub/sproxy/commit/3d0280f368e3f7d17dd7865290232fc9a8c3ceea))
* **repair:** 来源已失效判不适用（转人工换源） ([#2001](https://github.com/cocomhub/sproxy/issues/2001)) ([a45de54](https://github.com/cocomhub/sproxy/commit/a45de5426a920036ebaf45ba1e838da26c1cb2c8))
* **repair:** 缺块修复支持 pikpak 账号区直链（转存 → 取直链 → 修完删副本） ([#1919](https://github.com/cocomhub/sproxy/issues/1919)) ([d2a1f05](https://github.com/cocomhub/sproxy/commit/d2a1f053d5c88325a2f2a6354f9790a2cc75e00c))
* **repair:** 缺块修复支持远端直链源（https + 主机白名单 + 只拉缺失区间） ([#1757](https://github.com/cocomhub/sproxy/issues/1757)) ([05ee771](https://github.com/cocomhub/sproxy/commit/05ee77163715338b995fcdb0b19defd4f4f5c857))
* **repair:** 缺失分块支持**用卷内同内容副本**修复（零外部依赖） ([#2082](https://github.com/cocomhub/sproxy/issues/2082)) ([6b49116](https://github.com/cocomhub/sproxy/commit/6b4911668a37560500e49b340a75782802160611))
* **repair:** 自动修复接入「meta.source_url → 解析器 → 直链」源（缺块零人工的最后一块） ([#1832](https://github.com/cocomhub/sproxy/issues/1832)) ([6d017bd](https://github.com/cocomhub/sproxy/commit/6d017bd16f93622e985cf6019471d073967d87ef))
* **s3:** 支持 CopyObject 服务端复制；顺带修「force 复制到不存在目标恒 400」 ([#1804](https://github.com/cocomhub/sproxy/issues/1804)) ([c68743c](https://github.com/cocomhub/sproxy/commit/c68743cf10d674015462e7be5bc33b03b919161d))
* **s3:** 支持 DeleteObjects 批量删除（aws-cli/rclone 批量删除的唯一入口） ([#1801](https://github.com/cocomhub/sproxy/issues/1801)) ([c5a7323](https://github.com/cocomhub/sproxy/commit/c5a7323ced14a11ad5334468ef90956f9b349a50))
* **s3:** 条件写/条件删除（If-None-Match: * 原子创建 + If-Match 乐观并发） ([#1821](https://github.com/cocomhub/sproxy/issues/1821)) ([eef12b4](https://github.com/cocomhub/sproxy/commit/eef12b45946c9b71a5aca422de9fc4050b66df80))
* **s3:** 补 ListParts / ListMultipartUploads（断点续传与残留会话清理的入口） ([#1812](https://github.com/cocomhub/sproxy/issues/1812)) ([ed34227](https://github.com/cocomhub/sproxy/commit/ed34227b4362ba552aaea164aaa2f06e4d1728bc))
* **sclient:** download --offset/--length 精准区间读（定位缺失分块/校验） ([#1841](https://github.com/cocomhub/sproxy/issues/1841)) ([33f4dbf](https://github.com/cocomhub/sproxy/commit/33f4dbfd831e170087ba3e0b694ef651398fa46e))
* **search:** 外部卷遍历触达上限必须标 truncated（「没读完」≠「只有这些」） ([#1726](https://github.com/cocomhub/sproxy/issues/1726)) ([7601a06](https://github.com/cocomhub/sproxy/commit/7601a06767afd07b4008a99a7073e0f3fd3dc0dc))
* **secretdata:** 「同 rel 落选 meta」可审计收敛（复核后删 + 冲突转人工 + 可续跑） ([#1721](https://github.com/cocomhub/sproxy/issues/1721)) ([e6526fd](https://github.com/cocomhub/sproxy/commit/e6526fd8241753ae3dcf5b25a6dc370670d0e901))
* **secretdata:** 写后 debounce 重建索引快照（重启 320s → 20s）([#1693](https://github.com/cocomhub/sproxy/issues/1693)) ([108870c](https://github.com/cocomhub/sproxy/commit/108870cd70e71b017561f047b3aef2527d374770))
* **secretdata:** 写后「全块可见」断言——单块在提交后消失不再静默 ([#1685](https://github.com/cocomhub/sproxy/issues/1685)) ([4b263ca](https://github.com/cocomhub/sproxy/commit/4b263cacafff02d20d988c2372db51bf3fbdb842))
* **secretdata:** 收敛档重传只传缺失分块（已存在分块零传输） ([#1674](https://github.com/cocomhub/sproxy/issues/1674)) ([544a941](https://github.com/cocomhub/sproxy/commit/544a94103a04213db8e4e87885fdf37573b0bd6b))
* **secretdata:** 新增 cleanup-safe（只删无争议重复容器）+ 文档化 normalize_names 运维动作 ([#1637](https://github.com/cocomhub/sproxy/issues/1637)) ([892f91e](https://github.com/cocomhub/sproxy/commit/892f91ee6a9142c1e6a2f6e5e3869adf59f1e186))
* **secretdata:** 索引重建改为影子构建 + 原子换入（重建期间读不中断） ([#1787](https://github.com/cocomhub/sproxy/issues/1787)) ([004adea](https://github.com/cocomhub/sproxy/commit/004adea90952b1310d6a71ca596a7dfb2bf2af41))
* **secretdata:** 读/写路径上报的缺块事项也随部署能力进入自动修复 ([#1879](https://github.com/cocomhub/sproxy/issues/1879)) ([c441dc2](https://github.com/cocomhub/sproxy/commit/c441dc230a6535aba89dcb9d5776e1fcb8221eb5))
* **secretdata:** 重复容器从 363 条 WARN 收敛为「每组一条事项 + 一条汇总」 ([#1634](https://github.com/cocomhub/sproxy/issues/1634)) ([a23b782](https://github.com/cocomhub/sproxy/commit/a23b7828dab112a6a2b1a9e12ace26e1c7644138))
* **server:** 元数据审计的分块缺失登记为事项（`blob_chunk_missing`） ([#1665](https://github.com/cocomhub/sproxy/issues/1665)) ([a6bcf22](https://github.com/cocomhub/sproxy/commit/a6bcf2269846e1a77c01d0f168702ca4234078ce))
* **server:** 周期元数据审计（默认关闭）——分块丢失当天可见并可跟踪 ([#1682](https://github.com/cocomhub/sproxy/issues/1682)) ([313ffc6](https://github.com/cocomhub/sproxy/commit/313ffc63cf10f4f1963dc7a7346eda8d922b7cf9))
* **shardseal,secretdata:** 单块重加密 + 只修复缺失分块（下载/上传都只针对问题块） ([#1694](https://github.com/cocomhub/sproxy/issues/1694)) ([3de3c19](https://github.com/cocomhub/sproxy/commit/3de3c19c2966741e38e89e76182e181ae2eff8b9))
* **stats,archcheck:** 分类统计的跳过也标 partial + 写面契约枚举两端门禁（R79） ([#1755](https://github.com/cocomhub/sproxy/issues/1755)) ([fef1d70](https://github.com/cocomhub/sproxy/commit/fef1d7099951a5968a69b16028daed00df1b3ab0))
* **stats:** 统计不完整必须标 partial（跳过路径 / 磁盘探测失败） ([#1730](https://github.com/cocomhub/sproxy/issues/1730)) ([534708a](https://github.com/cocomhub/sproxy/commit/534708a7863bdb9c0b7714ff63729136db11016f))
* **sync:** 失败分类进入 FileResult（「整批是否可重试」不再看文案） ([#1643](https://github.com/cocomhub/sproxy/issues/1643)) ([5e16407](https://github.com/cocomhub/sproxy/commit/5e1640708f5ccf1ef4c4ce77214eef1e93549420))
* **tasks:** since 服务端时间过滤 + 「近 1h 失败」KPI 改用 total ([#1907](https://github.com/cocomhub/sproxy/issues/1907)) ([3734861](https://github.com/cocomhub/sproxy/commit/373486145291d0f09b646d069f2205a15593d324))
* **tasks:** 任务表的过滤/排序/分页下推服务端（消除「假筛选」）([#1898](https://github.com/cocomhub/sproxy/issues/1898)) ([678b3df](https://github.com/cocomhub/sproxy/commit/678b3df975bb238b64ee0c52002f7a5423ce84c8))
* **tools:** blob-restore —— 从原始 URL 恢复缺失分块（dry-run 默认 + checksum 门禁） ([#1679](https://github.com/cocomhub/sproxy/issues/1679)) ([059bea5](https://github.com/cocomhub/sproxy/commit/059bea52c4f5ff1a1cf85e8302b10506638110d6))
* **trash:** 清空回收站回「实际删除几条」，0 条不得声称「已清空」 ([#1692](https://github.com/cocomhub/sproxy/issues/1692)) ([d95ad77](https://github.com/cocomhub/sproxy/commit/d95ad77e896c977e395eaa18811ca1e7f1284a46))
* **tunnel:** Serve 并发流上限 256（背压），防单连接无限开流 ([#1741](https://github.com/cocomhub/sproxy/issues/1741)) ([ba456d4](https://github.com/cocomhub/sproxy/commit/ba456d4d5b446284e0385d4a973793666c12a6af))
* **tunnel:** 流帧 v2 绑定（方向子密钥 + 单调序号），防重放/乱序/反射 ([#1689](https://github.com/cocomhub/sproxy/issues/1689)) ([de9dfc9](https://github.com/cocomhub/sproxy/commit/de9dfc9275599428eea390c029107d596d922828))
* **tunnel:** 流式加密按次 Read 分块 + http.Flusher（SSE 低延迟） ([#1761](https://github.com/cocomhub/sproxy/issues/1761)) ([c6a5925](https://github.com/cocomhub/sproxy/commit/c6a59259ca12d58225889a0205b192179af9e990))
* **upload:** 成功语义机器可判定（outcome）+ 显式卷不再挡住幂等/版本化 ([#1683](https://github.com/cocomhub/sproxy/issues/1683)) ([891307d](https://github.com/cocomhub/sproxy/commit/891307dd3d11aaf919480879a3770e38d84c83d8))
* **versions:** /api/versions 分页 + truncated（无限增长与「只给 N 个」当全部） ([#1857](https://github.com/cocomhub/sproxy/issues/1857)) ([b28f92d](https://github.com/cocomhub/sproxy/commit/b28f92d19e775d29e22ecbb756d423c21ec2f24e))
* **volumes:** 卷索引刷新异步化（202 + 状态轮询），大卷不再被客户端超时误判失败 ([#1728](https://github.com/cocomhub/sproxy/issues/1728)) ([b1556e7](https://github.com/cocomhub/sproxy/commit/b1556e7f3260aaab6bec794a85a977542c5297a2))
* **volumes:** 用户卷装配失败在列表里可见 ([#1699](https://github.com/cocomhub/sproxy/issues/1699)) ([57e63a5](https://github.com/cocomhub/sproxy/commit/57e63a5a792e7812e555f87b4a29bf4a27772ea7))
* **volumes:** 用量「未知」不再显示成 0 + 读面契约两端门禁（R78） ([#1740](https://github.com/cocomhub/sproxy/issues/1740)) ([b96c254](https://github.com/cocomhub/sproxy/commit/b96c254681c11d4060e617ebaf9736416883fe34))
* **webui-v2:** 「全选」标明真实范围（只选已加载，此前是假全选）([#1789](https://github.com/cocomhub/sproxy/issues/1789)) ([e63399e](https://github.com/cocomhub/sproxy/commit/e63399e5b3175ba51e098d9f20560c8da7e9511b))
* **webui-v2:** 「强制刷新卷」走异步 + 轮询 ([#1835](https://github.com/cocomhub/sproxy/issues/1835)) ([56d6691](https://github.com/cocomhub/sproxy/commit/56d6691945fdb4125ba0822d37f3ac73082e5879))
* **webui-v2:** 三处破坏性确认框的 onOk 返回 Promise ([#1842](https://github.com/cocomhub/sproxy/issues/1842)) ([54a714e](https://github.com/cocomhub/sproxy/commit/54a714ef09400e4b548549a46a81bafff507cd11))
* **webui-v2:** 卷分区显示用户卷装配状态 ([#1711](https://github.com/cocomhub/sproxy/issues/1711)) ([4e89468](https://github.com/cocomhub/sproxy/commit/4e894688d533e70a0ff33681b812c40e4cd2debd))
* **webui-v2:** 命令面板补 aria-activedescendant ([#1806](https://github.com/cocomhub/sproxy/issues/1806)) ([e992e0b](https://github.com/cocomhub/sproxy/commit/e992e0b6a27d7ad7edfdfac1f67d902b8c9d6234))
* **webui-v2:** 批量删除目录显示进度（对话框保持打开）([#1837](https://github.com/cocomhub/sproxy/issues/1837)) ([3072db0](https://github.com/cocomhub/sproxy/commit/3072db0f24074b31a9c31f78f7975415f56b7ec1))
* **webui-v2:** 控制台卷列表显示「装配失败的用户卷」([#1704](https://github.com/cocomhub/sproxy/issues/1704)) ([99e1e51](https://github.com/cocomhub/sproxy/commit/99e1e516b37374f49a20016af42d3d4e1ade21b5))
* **webui-v2:** 控制台各分区错误横幅补「重试」([#1752](https://github.com/cocomhub/sproxy/issues/1752)) ([921ab52](https://github.com/cocomhub/sproxy/commit/921ab523e32107c78b8feb6a606aae2eaa6e17cc))
* **webui-v2:** 控制台表格加载态（此前是纯空白）([#1737](https://github.com/cocomhub/sproxy/issues/1737)) ([eb58b22](https://github.com/cocomhub/sproxy/commit/eb58b22a8dcb18023ae1fbe2fbd99cf19f958449))
* **webui-v2:** 模态打开时锁背景滚动（此前全仓一处都没有）([#1759](https://github.com/cocomhub/sproxy/issues/1759)) ([6c719ab](https://github.com/cocomhub/sproxy/commit/6c719ab802e0a8b0bdb7ea9db1068482c4e88b96))
* **webui-v2:** 状态横幅收敛到唯一实现（修 kind=error 语义缺口 + 门禁按行为判定）([#1748](https://github.com/cocomhub/sproxy/issues/1748)) ([1777c2b](https://github.com/cocomhub/sproxy/commit/1777c2bab5e43619457ea4ac074e04727204ea4c))
* **webui-v2:** 确认框的字段校验错误可被读屏关联 ([#1802](https://github.com/cocomhub/sproxy/issues/1802)) ([0c9f28d](https://github.com/cocomhub/sproxy/commit/0c9f28dfd81945748ba377971513887f8f22b3dc))
* **webui-v2:** 窄屏卡片列名从表头自动派生 ([#1824](https://github.com/cocomhub/sproxy/issues/1824)) ([15e2394](https://github.com/cocomhub/sproxy/commit/15e239468a0ff25d28569318c5264c615f3292cd))
* **webui-v2:** 窄屏卡片化表格补列名 ([#1820](https://github.com/cocomhub/sproxy/issues/1820)) ([323eb1c](https://github.com/cocomhub/sproxy/commit/323eb1c9e6d35f7a1b17305b6f05b309c6151f9a))
* **webui-v2:** 筛选无结果时不再显示「暂无 X」([#1784](https://github.com/cocomhub/sproxy/issues/1784)) ([b9f6784](https://github.com/cocomhub/sproxy/commit/b9f6784276e08e08752b1503416e33db2385c9cf))
* **webui-v2:** 翻页/排序/搜索后列表回到起始位置 ([#1811](https://github.com/cocomhub/sproxy/issues/1811)) ([ac5d868](https://github.com/cocomhub/sproxy/commit/ac5d868f1073bc2e687dae204f7f72060642d8c3))
* **webui-v2:** 表格行内动作按钮带可辨识名称 ([#1816](https://github.com/cocomhub/sproxy/issues/1816)) ([0a54b86](https://github.com/cocomhub/sproxy/commit/0a54b86cfd347953200af4d77f015d2edc708054))
* **webui-v2:** 错误横幅支持「重试」([#1736](https://github.com/cocomhub/sproxy/issues/1736)) ([3ef5ea3](https://github.com/cocomhub/sproxy/commit/3ef5ea3d23874e9967565f282ca1944b686fcd9f))
* **webui-v2:** 长表格滚动时表头吸顶（列名不再滚出视口）([#1794](https://github.com/cocomhub/sproxy/issues/1794)) ([32e791f](https://github.com/cocomhub/sproxy/commit/32e791f6b2201f99a7ad9fc411c330fce6965bf7))
* **webui,archcheck:** 去掉重复的 v2toast 全局定义 + 两条门禁（公共全局唯一 / 未知字段必须登记） ([#1767](https://github.com/cocomhub/sproxy/issues/1767)) ([f748a75](https://github.com/cocomhub/sproxy/commit/f748a758ac8d3330db9e6d684b0887ee7a80f509))
* **webui:** 「我的用户卷」显示装配失败徽标与修复建议 ([#1705](https://github.com/cocomhub/sproxy/issues/1705)) ([05e323e](https://github.com/cocomhub/sproxy/commit/05e323eb684442d120889b17fa70a2ebfb6809d3))
* **webui:** i18n 支持命名占位符，恢复筛选空态的精确文案 ([#1903](https://github.com/cocomhub/sproxy/issues/1903)) ([ebe3adc](https://github.com/cocomhub/sproxy/commit/ebe3adca96121de6987a3ed9eb5b7f5ebefca070))
* **webui:** v1 缓存视图「点击复制路径」单元格键盘可达 ([#1743](https://github.com/cocomhub/sproxy/issues/1743)) ([d6f6828](https://github.com/cocomhub/sproxy/commit/d6f68283edbb6c42a660b959468150fc7819feee))
* **webui:** 缓存文件行键盘可达 ([#1733](https://github.com/cocomhub/sproxy/issues/1733)) ([cae713e](https://github.com/cocomhub/sproxy/commit/cae713e3679f296070cd8f3172500d76523f2b52))


### Fixed

* **ai:** 抽样读失败一律说成「文件不存在」+ 哨兵用 == 比较 + R73 门禁 ([#1654](https://github.com/cocomhub/sproxy/issues/1654)) ([17e0e1c](https://github.com/cocomhub/sproxy/commit/17e0e1cb1645b7d79c46526e7fb370d4d34dd800))
* **archcheck:** R68 扩展第四类 _ = WalkDir(...)（丢弃遍历错误 = 把部分结果当全部） ([#1891](https://github.com/cocomhub/sproxy/issues/1891)) ([5bcd93b](https://github.com/cocomhub/sproxy/commit/5bcd93b228348eb7e6302587d8062da0605d0a06))
* **audit:** 无主缺失加容器唯一性兜底 + 必须留日志（否则只能看到数字） ([#2087](https://github.com/cocomhub/sproxy/issues/2087)) ([fb5c96b](https://github.com/cocomhub/sproxy/commit/fb5c96b6a22159d0aa6200ca5d2f2e4bd8062c6b))
* **audit:** 疑似缺失必须现场复核（消除快照假阳性），新容器按宽限期跳过 ([#2056](https://github.com/cocomhub/sproxy/issues/2056)) ([6be52c9](https://github.com/cocomhub/sproxy/commit/6be52c96960dbf010314f036aff0533966eed133))
* **audit:** 索引外 meta 的缺失不再算成文件的缺块（消除假缺失） ([#2092](https://github.com/cocomhub/sproxy/issues/2092)) ([d72554d](https://github.com/cocomhub/sproxy/commit/d72554d3420bd2f1b9703168bb36939559b47a18))
* **audit:** 缺块归因精确到 meta 所属文件（同容器多文件不再错记） ([#2086](https://github.com/cocomhub/sproxy/issues/2086)) ([cdf04ab](https://github.com/cocomhub/sproxy/commit/cdf04ab2b82191b4593d86763ee164ac07e39e9b))
* **cache-cli:** 有不可读子树时 doctor 仍给出「干净」结论 ([#1647](https://github.com/cocomhub/sproxy/issues/1647)) ([e5714d9](https://github.com/cocomhub/sproxy/commit/e5714d9ac16c8c058f71a8d96cdc600b31d5a9bb))
* **cache:** 「账本有条目但盘上无文件」被报成「盘上多 -N 个」([#1652](https://github.com/cocomhub/sproxy/issues/1652)) ([5c19386](https://github.com/cocomhub/sproxy/commit/5c1938633e286fca1a6ad39eb2d9d6ef43e1cfa9))
* **cache:** purge 先删数据文件最后摘状态记录（失败保留可重试）（[#2018](https://github.com/cocomhub/sproxy/issues/2018)） ([f3c8390](https://github.com/cocomhub/sproxy/commit/f3c8390eea950909aec5d239abf62ac9472e71c1))
* **cache:** staging 残留被算作孤儿 + fs-stat 补「盘上总字节」([#1666](https://github.com/cocomhub/sproxy/issues/1666)) ([4169a0a](https://github.com/cocomhub/sproxy/commit/4169a0ac26ca3225a000759acbd01e425c94f2e9))
* **cache:** 三类写路径统一走「重建目录+有界重试」内核（空目录回收竞态） ([#1667](https://github.com/cocomhub/sproxy/issues/1667)) ([3868048](https://github.com/cocomhub/sproxy/commit/386804892fd0e23d9bf635388236eeaa14ae397d))
* **cache:** 删池残留分片/awaiting_upload/access 侧文件（补 [#1630](https://github.com/cocomhub/sproxy/issues/1630) 遗漏）([#1635](https://github.com/cocomhub/sproxy/issues/1635)) ([4142c70](https://github.com/cocomhub/sproxy/commit/4142c704d7807c4252d35f9769808417ef3b9719))
* **cache:** 删池残留分片/侧文件 + 并发删除全部返回成功 ([#1630](https://github.com/cocomhub/sproxy/issues/1630)) ([8e5db3e](https://github.com/cocomhub/sproxy/commit/8e5db3efbfdafcc76492e791784fde0e6dcd200c))
* **cache:** 单对象失效也先删数据文件最后摘状态（失败保留可重试）（[#2032](https://github.com/cocomhub/sproxy/issues/2032)） ([abc95c1](https://github.com/cocomhub/sproxy/commit/abc95c14d8253287fbd19111dce426cff31e5a54))
* **cache:** 单条缓存删除也先删数据文件最后摘状态（失败保留可重试）（[#2025](https://github.com/cocomhub/sproxy/issues/2025)） ([373eacb](https://github.com/cocomhub/sproxy/commit/373eacb29dce4951965815735a200ba07f4f5f00))
* **cache:** 可达性判定在池锁外读字段（数据竞争）+ 解析配额 ([#1687](https://github.com/cocomhub/sproxy/issues/1687)) ([cb8b6ee](https://github.com/cocomhub/sproxy/commit/cb8b6ee6ffa3fdc4458f920b068cb56dacbf3eab))
* **cache:** 建池提示指向不存在的能力 + 禁用池 fs-stat 报「不存在」([#1661](https://github.com/cocomhub/sproxy/issues/1661)) ([d2bd7e3](https://github.com/cocomhub/sproxy/commit/d2bd7e3ad70d1db9976cfc78176015607211e66d))
* **cache:** 强制前缀失效也先删数据文件最后摘状态（失败保留可重试）（[#2040](https://github.com/cocomhub/sproxy/issues/2040)） ([319d995](https://github.com/cocomhub/sproxy/commit/319d995fae69ea7d0a45a2ed7d59488ca1eafb60))
* **cache:** 显式密文前缀不再要求 Private（直链外部卷可缓存） ([#1844](https://github.com/cocomhub/sproxy/issues/1844)) ([8f5113e](https://github.com/cocomhub/sproxy/commit/8f5113e539807fe833c22a02ec5c32c2d20ed6f6))
* **cache:** 核对清理物理删除失败时恢复状态/记账（避免孤儿缓存文件）（[#2053](https://github.com/cocomhub/sproxy/issues/2053)） ([02d3400](https://github.com/cocomhub/sproxy/commit/02d340045316cb1b467db02573544d06e182e6ec))
* **cache:** 淘汰 worker 预留头空间，消除「满水位死区」 ([#1854](https://github.com/cocomhub/sproxy/issues/1854)) ([8835c76](https://github.com/cocomhub/sproxy/commit/8835c76eaff5ceeafe2ab56d3e560961bf5f8363))
* **cache:** 淘汰失败恢复记录时同步恢复盘亲和（避免同 ref 跨盘分裂）（[#2058](https://github.com/cocomhub/sproxy/issues/2058)） ([aca9de7](https://github.com/cocomhub/sproxy/commit/aca9de7ef6eddc9de6cf2fa6b519cf0b36f93db7))
* **cache:** 淘汰物理删除失败时恢复状态/记账（避免孤儿缓存文件）（[#2051](https://github.com/cocomhub/sproxy/issues/2051)） ([97c818b](https://github.com/cocomhub/sproxy/commit/97c818b6050f71f8dae3cc36a965d42b39183cc2))
* **cache:** 覆盖写/删除前 clean 前缀失效也先删数据文件最后摘状态（[#2047](https://github.com/cocomhub/sproxy/issues/2047)） ([cb0b766](https://github.com/cocomhub/sproxy/commit/cb0b766875265733bd73477ae657f0aeb8b90437))
* **cache:** 重建同名池会继承历史残留 ([#1636](https://github.com/cocomhub/sproxy/issues/1636)) ([9bce291](https://github.com/cocomhub/sproxy/commit/9bce29158a23c0f44f758e75d2b775a1824e0ea6))
* **ci:** sonar 缓存改日桶（22 条/8.5GB 顶爆配额）+ prune 绑 workflow_run 事件 ([#1671](https://github.com/cocomhub/sproxy/issues/1671)) ([61ea1b3](https://github.com/cocomhub/sproxy/commit/61ea1b398349d2a92efde36bb066e5a8165d5b01))
* **cli:** 「缓存结果」提示改用进入时的 refresh（带 --refresh 不再误报） ([#2070](https://github.com/cocomhub/sproxy/issues/2070)) ([35a7c75](https://github.com/cocomhub/sproxy/commit/35a7c75919f182f2fe1004bd1ee51b5d7583a7f4))
* **cli:** `volume meta-audit` 轮询不再刷重复 JSON（同一状态只打印一次） ([#1955](https://github.com/cocomhub/sproxy/issues/1955)) ([de48bc0](https://github.com/cocomhub/sproxy/commit/de48bc013a74ba3c33717930a8ac5d6fab1e8453))
* **cli:** repair-chunks 接受 `<卷>:<路径>` 写法（无需额外斜杠） ([#1701](https://github.com/cocomhub/sproxy/issues/1701)) ([61091c9](https://github.com/cocomhub/sproxy/commit/61091c9c7f7596cd62ee8730246b422757ac8805))
* **dav:** 读写路径把整个对象放进内存（大文件 GET/PUT 直接 OOM） ([#1795](https://github.com/cocomhub/sproxy/issues/1795)) ([842fb63](https://github.com/cocomhub/sproxy/commit/842fb63bda8850964451b1737ad627305a304b54))
* **download:** 空文件分块下载发出非法的 Content-Range + 区间契约测试 ([#1781](https://github.com/cocomhub/sproxy/issues/1781)) ([111af00](https://github.com/cocomhub/sproxy/commit/111af00f7bf3c92e96003175134f4e4011baf723))
* **files:** 会话目录清理先删数据文件、最后删 session.json（[#2069](https://github.com/cocomhub/sproxy/issues/2069)） ([1c2683d](https://github.com/cocomhub/sproxy/commit/1c2683dd47d1980c57f5fe89724f0e0d758c73e0))
* **files:** 写封装卷占用的源区间返回 500（且 mkdir 丢原因），应为 409 ([#1651](https://github.com/cocomhub/sproxy/issues/1651)) ([4f993a4](https://github.com/cocomhub/sproxy/commit/4f993a4d7a29e5930900341f7d564b739339b9f0))
* **files:** 卷容量不足与 owner 配额同文案；只读卷回 generic 500 ([#1659](https://github.com/cocomhub/sproxy/issues/1659)) ([4c9e04d](https://github.com/cocomhub/sproxy/commit/4c9e04d91300c2de5ab692f3cb74d07af2ce47a7))
* **files:** 卷维护期写操作回 503 + Retry-After（不再伪装 500） ([#1792](https://github.com/cocomhub/sproxy/issues/1792)) ([4b516fe](https://github.com/cocomhub/sproxy/commit/4b516fe5fc5fdf285be4bf9c26c75939c076c25a))
* **files:** 回收站单条硬删拒绝 meta 路径（防 meta 先清）（[#2088](https://github.com/cocomhub/sproxy/issues/2088)） ([50bc896](https://github.com/cocomhub/sproxy/commit/50bc896caa5e9e3d074ffc91ced43b34bb0f9974))
* **files:** 回收站恢复拒绝 meta sidecar 路径（防污染 user 路径）（[#2090](https://github.com/cocomhub/sproxy/issues/2090)） ([ac69b92](https://github.com/cocomhub/sproxy/commit/ac69b92d48eec87a03a7ed992a144e4478526f70))
* **files:** 图片变换可被「解压炸弹」打出 OOM；width 无上界且超限静默回原图 ([#1798](https://github.com/cocomhub/sproxy/issues/1798)) ([66574c8](https://github.com/cocomhub/sproxy/commit/66574c8240e20b2b2763f127c82b06c6a658ab73))
* **files:** 打标撞上并发 rename/delete 时返回 404 而非 500 ([#1642](https://github.com/cocomhub/sproxy/issues/1642)) ([e9d6fe2](https://github.com/cocomhub/sproxy/commit/e9d6fe211369b7deb26a0c5aa11769eac0e28ebd))
* **files:** 新会话创建失败回滚也先删数据文件、最后删 session.json（[#2071](https://github.com/cocomhub/sproxy/issues/2071)） ([6adf226](https://github.com/cocomhub/sproxy/commit/6adf2268389b080759a9e3a5326608f7c568d703))
* **files:** 清空回收站先删主文件、最后删 meta sidecar（失败即中止）（[#2079](https://github.com/cocomhub/sproxy/issues/2079)） ([4653b79](https://github.com/cocomhub/sproxy/commit/4653b7923b0d12b0b7609c065c4072b698189f03))
* **files:** 清空回收站用 RemoveAll 会删掉并发软删的唯一副本 ([#1673](https://github.com/cocomhub/sproxy/issues/1673)) ([a84eadb](https://github.com/cocomhub/sproxy/commit/a84eadbafab9351edaff82ddab002e176992b840))
* **files:** 读取失败日志有界去抖（同一文件同类故障 2 分钟一条 ERROR） ([#1744](https://github.com/cocomhub/sproxy/issues/1744)) ([3451087](https://github.com/cocomhub/sproxy/commit/3451087d319f1a6ff125e7ffc2293f0a7eb9cfb5))
* **flake:** cache grid 硬超时与 v2 检查器回填竞态改为确定性判据 ([#2010](https://github.com/cocomhub/sproxy/issues/2010)) ([74ec976](https://github.com/cocomhub/sproxy/commit/74ec976d3d6f2e93af18b71ef5531bb79306a13e))
* **http:** 两处手写 Content-Disposition（引号截断参数 / 非 ASCII 丢下载名）+ 新门禁 R84 ([#1911](https://github.com/cocomhub/sproxy/issues/1911)) ([16792f8](https://github.com/cocomhub/sproxy/commit/16792f8688a2ac929c39c0a14a041abdaa1a45f3))
* **hub:** 无 mux 的节点被报成 healthy；控制台原样显示英文机器值 ([#1839](https://github.com/cocomhub/sproxy/issues/1839)) ([1e4b0ef](https://github.com/cocomhub/sproxy/commit/1e4b0ef53c4447b4b8c31b6b0fe4d9466d28c5de))
* **issues:** 单条执行独立超时（默认 3m），一条卡住不再吃掉整轮 tick ([#2016](https://github.com/cocomhub/sproxy/issues/2016)) ([b77213b](https://github.com/cocomhub/sproxy/commit/b77213b0b25e7b9ae13db53c9547518a2a4ea98f))
* **issues:** 单条执行超时计入 attempt（与「进程关停取消」区分） ([#2031](https://github.com/cocomhub/sproxy/issues/2031)) ([ca38b99](https://github.com/cocomhub/sproxy/commit/ca38b991826800231087adbf5fa144c827c14686))
* **mesh:** E2E 字节流 conn 转发 CloseWrite 半关闭（避免整关截断反向数据） ([#1723](https://github.com/cocomhub/sproxy/issues/1723)) ([b7a78d5](https://github.com/cocomhub/sproxy/commit/b7a78d5646fcdd9eb0e959d3fb4e487c5b0d2fef))
* **notify:** /api/notify/history 静默截断（只给最近 N 条却说成「全部」） ([#1834](https://github.com/cocomhub/sproxy/issues/1834)) ([b9f9110](https://github.com/cocomhub/sproxy/commit/b9f9110e4a092af465516a191676276afa851f31))
* **pikpak:** 列举默认排除回收站条目 + 转存异步轮询 + 容忍去重重命名 ([#1939](https://github.com/cocomhub/sproxy/issues/1939)) ([b3aa937](https://github.com/cocomhub/sproxy/commit/b3aa93761097b635dfbe8b09c9fba5f002ec7d79))
* **repair,cli:** 远端源参数错误回 400；volume refresh 接受裸卷名 ([#1780](https://github.com/cocomhub/sproxy/issues/1780)) ([015fbcf](https://github.com/cocomhub/sproxy/commit/015fbcf8d691bbf184d58bddd2ec8d599233416c))
* **repair:** keepshare 归一必须带 HTTP client（否则容器 id 被当 share id ⇒ NOT_FOUND） ([#1930](https://github.com/cocomhub/sproxy/issues/1930)) ([8b7d78a](https://github.com/cocomhub/sproxy/commit/8b7d78abcab467c9fa6a82da2beb1a3a1322740f))
* **repair:** parity 不可用（卷未启用 erasure）回 400，而非 500 ([#1830](https://github.com/cocomhub/sproxy/issues/1830)) ([ecafe1e](https://github.com/cocomhub/sproxy/commit/ecafe1e5d9c2008aecaedbeada81bafb74baf711))
* **repair:** v1 随机档判「不适用」而非失败（不再每 tick 白跑 20 条） ([#1962](https://github.com/cocomhub/sproxy/issues/1962)) ([5eafd80](https://github.com/cocomhub/sproxy/commit/5eafd80ad75af570ff4a3ef83e3be094a11cc058))
* **repair:** v1 随机档读源前拒绝单块修复 + 修外部卷解析器惰性初始化竞态 ([#1941](https://github.com/cocomhub/sproxy/issues/1941)) ([015da21](https://github.com/cocomhub/sproxy/commit/015da210a01f669938b2e7839bbe33c782d292ae))
* **repair:** 传输层失败归入「源本次不可用」（触发换链/回落账号区） ([#1992](https://github.com/cocomhub/sproxy/issues/1992)) ([db96495](https://github.com/cocomhub/sproxy/commit/db964950225b306cb05e23310293ef0e250762eb))
* **repair:** 分享内挑文件必须先同大小（拒绝按名字回落 ⇒ 不再白转存错文件） ([#1977](https://github.com/cocomhub/sproxy/issues/1977)) ([d5aabb3](https://github.com/cocomhub/sproxy/commit/d5aabb3c549b689c4e8cd6e33c42401930c5796c))
* **repair:** 分享内选文件改为「size 唯一命中优先，再按 name」（修真机 0 命中） ([#1899](https://github.com/cocomhub/sproxy/issues/1899)) ([c72c06b](https://github.com/cocomhub/sproxy/commit/c72c06becf515b0e687b8a604b5c74330db76773))
* **repair:** 去重引用文件按 dataDir 修复（此前判无缺失 / 写错容器） ([#2052](https://github.com/cocomhub/sproxy/issues/2052)) ([04d72ef](https://github.com/cocomhub/sproxy/commit/04d72efa7feecae01c4901a09682d41bbba657f9))
* **repair:** 复核发现「已无缺失分块」时应闭环，而不是报失败 ([#1966](https://github.com/cocomhub/sproxy/issues/1966)) ([0dd0f71](https://github.com/cocomhub/sproxy/commit/0dd0f71cc5e4671525e3dbb433193987afc80bd6))
* **repair:** 来源地址回落 `meta.Extra["source_url"]`（真机数据落在 extra） ([#1887](https://github.com/cocomhub/sproxy/issues/1887)) ([985c106](https://github.com/cocomhub/sproxy/commit/985c106c5fef4d82385e7507bfe5bebcaedd7c82))
* **repair:** 账号区 linker 改「懒读」（修装配顺序导致回落匿名直链） ([#1921](https://github.com/cocomhub/sproxy/issues/1921)) ([96b477b](https://github.com/cocomhub/sproxy/commit/96b477b07b5fe09e55c7ea81c121486e70ceff26))
* **repair:** 账号区修复前先归一分享地址（keepshare 容器 id → 真实 share id） ([#1927](https://github.com/cocomhub/sproxy/issues/1927)) ([4ab3aa8](https://github.com/cocomhub/sproxy/commit/4ab3aa8669eb825313d24182d1fa6587286a43dc))
* **repair:** 转存副本清理必须**永久删除**（软删只进垃圾箱仍占配额） ([#1951](https://github.com/cocomhub/sproxy/issues/1951)) ([79b049f](https://github.com/cocomhub/sproxy/commit/79b049f6172232942d43580c8212ac22ade4fa35))
* **repair:** 转存后先比大小再取直链（避免对已截断源反复 416） ([#1982](https://github.com/cocomhub/sproxy/issues/1982)) ([5506c66](https://github.com/cocomhub/sproxy/commit/5506c66a0eee96de832ccee7e8b156d4ec7406cd))
* **repair:** 转存后定位真实文件（Pack From Shared 是文件夹）+ 修 R78 越界 ([#1926](https://github.com/cocomhub/sproxy/issues/1926)) ([407a945](https://github.com/cocomhub/sproxy/commit/407a9458141322b826742f9a0be01d94515ee0c1))
* **repair:** 转存命中「回收站副本」时永久删除并重转一次 ([#1932](https://github.com/cocomhub/sproxy/issues/1932)) ([33ea2be](https://github.com/cocomhub/sproxy/commit/33ea2bea9929a2f10262df2efb0f50332fe2681c))
* **repair:** 远端源大块读取改为 4 MiB 分窗（修 151MB 单请求超时） ([#1893](https://github.com/cocomhub/sproxy/issues/1893)) ([1dd49b9](https://github.com/cocomhub/sproxy/commit/1dd49b960c6036793b2f3f90eadde7075fd8bd06))
* **repair:** 远端源窗口被截断时自适应减半（真机 4MiB 被限到 3.42MB） ([#1904](https://github.com/cocomhub/sproxy/issues/1904)) ([8a745ac](https://github.com/cocomhub/sproxy/commit/8a745aceae924473c34f98da49b9795de029b1d0))
* **repair:** 远端源被掐断时换新直链续读（pikpak 单链接约 140 MiB 上限） ([#1897](https://github.com/cocomhub/sproxy/issues/1897)) ([6ae200a](https://github.com/cocomhub/sproxy/commit/6ae200ac50eb629610315141c87655a62c1902bf))
* **s3:** GET 完全忽略 Range + PUT 不设 ETag（空对象暴露） ([#1785](https://github.com/cocomhub/sproxy/issues/1785)) ([a536368](https://github.com/cocomhub/sproxy/commit/a5363687ab9c84b7df7a66b18e14fe733973ba3b))
* **s3:** HEAD 缺 Last-Modified/ETag + 条件请求恒 200（同步工具无法判定） ([#1791](https://github.com/cocomhub/sproxy/issues/1791)) ([cd1c1ec](https://github.com/cocomhub/sproxy/commit/cd1c1ec67b37f68cb50d7edd65b22e28c5da5551))
* **s3:** ListObjectsV2 只列顶层 + IsTruncated 恒 false + 忽略 delimiter/分页 ([#1808](https://github.com/cocomhub/sproxy/issues/1808)) ([fe9ef5c](https://github.com/cocomhub/sproxy/commit/fe9ef5c487ccd604c855223a28672cc60ac90cb6))
* **s3:** ListObjectsV2 忽略 encoding-type=url（含 % 的键被客户端二次解码篡改） ([#1822](https://github.com/cocomhub/sproxy/issues/1822)) ([8e04d13](https://github.com/cocomhub/sproxy/commit/8e04d13b1dd20e421bd2315d094b6941d3cc635b))
* **s3:** 桶级语义说真话（单段桶名不被识别 / GET 桶回 ListBuckets / Create-Delete 回 400） ([#1815](https://github.com/cocomhub/sproxy/issues/1815)) ([ce74101](https://github.com/cocomhub/sproxy/commit/ce74101949e4089655dc0a56945e3ae451216e4f))
* **secretdata:** GC 先清孤儿分块、全部成功后才删墓碑 meta（[#2048](https://github.com/cocomhub/sproxy/issues/2048)） ([505840f](https://github.com/cocomhub/sproxy/commit/505840f453c92d399e7c7e04455cc42029df8cb3))
* **secretdata:** meta 重写后必须失效索引快照（修「重启后 metaName 漂移 ⇒ 读 meta 404」） ([#1712](https://github.com/cocomhub/sproxy/issues/1712)) ([705be75](https://github.com/cocomhub/sproxy/commit/705be758e56dd088e3ebbf9b56a148c36369efa9))
* **secretdata:** 事项 detail 收敛（去长路径 + 统一 320 rune 上限） ([#1856](https://github.com/cocomhub/sproxy/issues/1856)) ([1a90e05](https://github.com/cocomhub/sproxy/commit/1a90e05c46d170f545ce7782b390bd7bd3342c65))
* **secretdata:** 写后全块断言加新容器可见性宽限期（修 t3.txt 误报） ([#1853](https://github.com/cocomhub/sproxy/issues/1853)) ([b76bcf8](https://github.com/cocomhub/sproxy/commit/b76bcf87be73b2bfd0e91982e87ec4644cb6fa11))
* **secretdata:** 写后全块断言把可见性延迟误报成分块缺失 ([#1690](https://github.com/cocomhub/sproxy/issues/1690)) ([c8844a2](https://github.com/cocomhub/sproxy/commit/c8844a2d18afff140422f54741290cd1aba47f84))
* **secretdata:** 删除先清数据文件最后删 meta（防 meta 先清致数据残留）（[#2014](https://github.com/cocomhub/sproxy/issues/2014)） ([8cb7255](https://github.com/cocomhub/sproxy/commit/8cb7255ea9240a2547b6a64bf1b92ab8792a6f34))
* **secretdata:** 删除失败登记可重试事项，彻底杜绝孤儿（含 R76 门禁与项目纪律）([#1676](https://github.com/cocomhub/sproxy/issues/1676)) ([720eb48](https://github.com/cocomhub/sproxy/commit/720eb481985919dfccecbe6c747fb54ca828ab88))
* **secretdata:** 复制到自己 panic + 复制期间未登记在途写导致容器被回收 ([#1669](https://github.com/cocomhub/sproxy/issues/1669)) ([bd0f9b5](https://github.com/cocomhub/sproxy/commit/bd0f9b51a01805445ae27c9cfc854596aae5384e))
* **secretdata:** 完全空的目录不再当容器（消除「整卷 meta 不可解密」误报）+ 容器列表确定性排序 ([#1656](https://github.com/cocomhub/sproxy/issues/1656)) ([e6c69da](https://github.com/cocomhub/sproxy/commit/e6c69da08ab5aa936d4e468dfe6824994a599a15))
* **secretdata:** 容器回收按 数据分块 → 文件 meta → 目录 meta 删除（[#2037](https://github.com/cocomhub/sproxy/issues/2037)） ([79b9595](https://github.com/cocomhub/sproxy/commit/79b9595930fb39eef285b5e885fdc29cbd216ba2))
* **secretdata:** 并发打标同一文件有界重试（此前后到者直接 500）([#1640](https://github.com/cocomhub/sproxy/issues/1640)) ([9be640b](https://github.com/cocomhub/sproxy/commit/9be640ba4240a52b3418afa9f037beeae93ad24b))
* **secretdata:** 空容器树清理按 数据 → 文件 meta → 目录 meta 删除（[#2075](https://github.com/cocomhub/sproxy/issues/2075)） ([8eaafd8](https://github.com/cocomhub/sproxy/commit/8eaafd87ef36de6c0a54b25193818149ec34bda3))
* **secretdata:** 装配期列举重试预算 3→6 次（真机一天 2 次服务起不来）+ 重试可见 ([#1649](https://github.com/cocomhub/sproxy/issues/1649)) ([e5f4039](https://github.com/cocomhub/sproxy/commit/e5f4039e66d8641e14542722ba06db46a4372d2d))
* **secretdata:** 读取期 blob 缺失登记 blob_chunk_missing 事项（真机 114 次 500 可操作化） ([#1833](https://github.com/cocomhub/sproxy/issues/1833)) ([8bb5b7b](https://github.com/cocomhub/sproxy/commit/8bb5b7b02c5546e23c73bfb57b037c468328dabf))
* **secretdata:** 重复容器清理逐条容错（真机在 121/363 处因单条删除失败中止） ([#1641](https://github.com/cocomhub/sproxy/issues/1641)) ([a892ffc](https://github.com/cocomhub/sproxy/commit/a892ffc6b823bcbf1fb475368b0f776b81fd3e85))
* **secretdata:** 零字节文件 fail-fast 返回准确哨兵（不再冒泡成 500）([#1645](https://github.com/cocomhub/sproxy/issues/1645)) ([f32c5a2](https://github.com/cocomhub/sproxy/commit/f32c5a2c919739279e788e7269c99e49bb8a1fc1))
* **server:** trash 的 Logger 漏网 nil 缺陷 + 补 handler 单测（20%→49.5%） ([#1890](https://github.com/cocomhub/sproxy/issues/1890)) ([9fc4a2f](https://github.com/cocomhub/sproxy/commit/9fc4a2f605e8ef53ced3cb4df6a7f203123a10ac))
* **server:** 下放外部卷健康探测到 volumehealth（修复 R78 棘轮红灯） ([#1881](https://github.com/cocomhub/sproxy/issues/1881)) ([23c2fce](https://github.com/cocomhub/sproxy/commit/23c2fce7259ab3cc28608d233573d9e7268d02fb))
* **server:** 修 6 个新包的 nil 安全缺陷（Deps 访问器写了但调用点未用） ([#1880](https://github.com/cocomhub/sproxy/issues/1880)) ([c5efc16](https://github.com/cocomhub/sproxy/commit/c5efc16c180d16e3c3ecabf41b8f1c7b1bf7905b))
* **server:** 启动日志显式告警非回环明文暴露 ([#1675](https://github.com/cocomhub/sproxy/issues/1675)) ([ca06a3f](https://github.com/cocomhub/sproxy/commit/ca06a3fabc192b5a52f4fbd5f0b42972f8657c4f))
* **server:** 覆盖写保留文件标签（此前 Tags 恒丢）([#1662](https://github.com/cocomhub/sproxy/issues/1662)) ([b48cc51](https://github.com/cocomhub/sproxy/commit/b48cc51c24433f8b9275e63bfaee828bf27dfc4d))
* **settings:** 「后端未实现持久化设置」不再是 WARN 噪声（三态注入） ([#1753](https://github.com/cocomhub/sproxy/issues/1753)) ([723b7e5](https://github.com/cocomhub/sproxy/commit/723b7e5e5174b156c348fe2210b8153012f6b4fc))
* **shares:** /api/shares 顺序每次刷新都在变 + 无分页无截断标注 ([#1862](https://github.com/cocomhub/sproxy/issues/1862)) ([9e607c4](https://github.com/cocomhub/sproxy/commit/9e607c460ffe0dd1fa8c7224eaf80716a6d2f66d))
* **shutdown:** 关停不再无界挂死（调度器有界停止 + Close 看门狗 + SIGQUIT 栈快照） ([#1800](https://github.com/cocomhub/sproxy/issues/1800)) ([4ca8e54](https://github.com/cocomhub/sproxy/commit/4ca8e54efda71839d82c4873b4f1f24f5729951d))
* **storage:** 租户枚举跳过保留功能桶（修每次启动 3 条 `owner=meta` 误导 WARN） ([#1653](https://github.com/cocomhub/sproxy/issues/1653)) ([3e39bb6](https://github.com/cocomhub/sproxy/commit/3e39bb67903b9d867facbeb2828fa71ccc73510a))
* **storage:** 租户根判据收敛为单一事实源，修复 refresh 对保留桶误报「创建租户失败 owner=meta」 ([#1750](https://github.com/cocomhub/sproxy/issues/1750)) ([a5a762c](https://github.com/cocomhub/sproxy/commit/a5a762c090efc082aa562312f92071ff5db64d32))
* **sync:** 删除幂等靠「文件不存在」文案判定 + R72 门禁补齐 helper 形态与自测 ([#1638](https://github.com/cocomhub/sproxy/issues/1638)) ([6d6ba2c](https://github.com/cocomhub/sproxy/commit/6d6ba2c884b0c249789a6661ba7d87e0befcdc09))
* **sync:** 原子替换在 Windows 遇到 sharing violation 时改为有界重试 ([2ff3e05](https://github.com/cocomhub/sproxy/commit/2ff3e05b5f809395650136fe9b9eeae2b0d1e950))
* **sync:** 原子替换在 Windows 遇到 sharing violation 时改为有界重试 ([#1695](https://github.com/cocomhub/sproxy/issues/1695)) ([2ff3e05](https://github.com/cocomhub/sproxy/commit/2ff3e05b5f809395650136fe9b9eeae2b0d1e950))
* **tempclean:** 周期清理会删掉本进程的临时根与长上传的工作目录 ([#1677](https://github.com/cocomhub/sproxy/issues/1677)) ([7b95925](https://github.com/cocomhub/sproxy/commit/7b95925e003796cab40d8e81b223621bed8b999c))
* **test:** 三处「固定等待等异步」改条件等待/确定性屏障 ([#2027](https://github.com/cocomhub/sproxy/issues/2027)) ([f73830e](https://github.com/cocomhub/sproxy/commit/f73830eec00075a6d6aa00847d04ad8aeabcfe7f))
* **test:** 复核退避改为**实例级注入**（修 CI flake：并发用例篡改包级 seam） ([#2067](https://github.com/cocomhub/sproxy/issues/2067)) ([156b2e8](https://github.com/cocomhub/sproxy/commit/156b2e8e8a4b9109bc4e12e636313d8923e818b7))
* **trash:** 某卷回收站读不到时静默跳过（200 无标记 ⇒ 误以为已彻底删干净） ([#1885](https://github.com/cocomhub/sproxy/issues/1885)) ([3280cec](https://github.com/cocomhub/sproxy/commit/3280cecaf2bf440ae91c1abf322ed42a296e3758))
* **tunnel:** mux 服务端早拒绝时有界 drain 请求体（修先写后读互等死锁） ([#1727](https://github.com/cocomhub/sproxy/issues/1727)) ([6fb9b3e](https://github.com/cocomhub/sproxy/commit/6fb9b3eae870091a4e7b468384170056cbc1d64d))
* **tunnel:** streamBody 关闭底层流并消除 Close/Read 数据竞争 ([#1714](https://github.com/cocomhub/sproxy/issues/1714)) ([5d15eff](https://github.com/cocomhub/sproxy/commit/5d15effa435e43828149f95000c6cae7ab712fc6))
* **tunnel:** 传统 /tunnel SSE 增量下发（外层 ResponseWriter 逐块 Flush） ([#1771](https://github.com/cocomhub/sproxy/issues/1771)) ([665e4f4](https://github.com/cocomhub/sproxy/commit/665e4f4e1ffc441a15e087e884827055a480f7af))
* **tunnel:** 传统 /tunnel 响应体 Close 同时关闭外层请求 ([#1735](https://github.com/cocomhub/sproxy/issues/1735)) ([67ddf7a](https://github.com/cocomhub/sproxy/commit/67ddf7a288ca726baae448462d6ce2c5539c70c4))
* **tunnel:** 外部转发出站策略默认拒绝内网目标（SSRF） ([#1672](https://github.com/cocomhub/sproxy/issues/1672)) ([df7b57a](https://github.com/cocomhub/sproxy/commit/df7b57a5fa085e1bc4c7c6c3098d975d3afc2602))
* **tunnel:** 客户端读响应 metadata 补 1 MiB 长度上限（防远程 OOM） ([#1731](https://github.com/cocomhub/sproxy/issues/1731)) ([5920336](https://github.com/cocomhub/sproxy/commit/5920336e4e48d1011db7be9836334820d53669ea))
* **uservolume:** 删除卷回收隐式默认索引快照（防同名重建命中旧索引）（[#2005](https://github.com/cocomhub/sproxy/issues/2005)） ([a2d5e55](https://github.com/cocomhub/sproxy/commit/a2d5e551d3b3fc422f5c2941f57d34c0f0cbf42f))
* **webui-v2:** 「创建分享」补在途保护 ([#1995](https://github.com/cocomhub/sproxy/issues/1995)) ([b6b1b9c](https://github.com/cocomhub/sproxy/commit/b6b1b9cfedd250037420a6b2523846774f45c14b))
* **webui-v2:** 「校验」列改为「已登记/未登记」 ([#2072](https://github.com/cocomhub/sproxy/issues/2072)) ([3269885](https://github.com/cocomhub/sproxy/commit/3269885ba0a29fd26059fe40b5dfcb81fc04ad40))
* **webui-v2:** 「链式下载」提交补在途保护 ([#1989](https://github.com/cocomhub/sproxy/issues/1989)) ([ba66d3a](https://github.com/cocomhub/sproxy/commit/ba66d3a24cc52e10073bdb6cd0b7e1a4945fdb9f))
* **webui-v2:** 不限容量统一显示「不限」 ([#2019](https://github.com/cocomhub/sproxy/issues/2019)) ([d8dc6b0](https://github.com/cocomhub/sproxy/commit/d8dc6b09a1729f5edfc286c85f18034bdb394f8c))
* **webui-v2:** 两个抽屉补焦点陷阱与焦点归还 ([#1968](https://github.com/cocomhub/sproxy/issues/1968)) ([debc18f](https://github.com/cocomhub/sproxy/commit/debc18facb06aa0a87a4dce7957e3eebd94f9072))
* **webui-v2:** 事项表「显式渲染上限」([#1888](https://github.com/cocomhub/sproxy/issues/1888)) ([fee0738](https://github.com/cocomhub/sproxy/commit/fee0738d0e07548e7578d70f695a01d9e2cd13ae))
* **webui-v2:** 云端任务「确认覆盖写入」期间保持对话框 ([#1869](https://github.com/cocomhub/sproxy/issues/1869)) ([a1b6d83](https://github.com/cocomhub/sproxy/commit/a1b6d83fd4ae5b584be0c9a7225988121ec1e3be))
* **webui-v2:** 任务行动作按钮补在途保护 ([#1986](https://github.com/cocomhub/sproxy/issues/1986)) ([49a65d4](https://github.com/cocomhub/sproxy/commit/49a65d40e01a291aac31226cc158b2a64ef7d077))
* **webui-v2:** 任务选择跨页保留并可见 ([#1912](https://github.com/cocomhub/sproxy/issues/1912)) ([c9969d7](https://github.com/cocomhub/sproxy/commit/c9969d7de4fe2f2079f18c8f599d6c46c8c6b89a))
* **webui-v2:** 传输页加载失败时隐藏空态 ([#1850](https://github.com/cocomhub/sproxy/issues/1850)) ([d4ceda6](https://github.com/cocomhub/sproxy/commit/d4ceda6aaf43b34af8ffb5e8f06b5557dfb8eca9))
* **webui-v2:** 修改时间跨年显示年份 ([#2026](https://github.com/cocomhub/sproxy/issues/2026)) ([a5012fd](https://github.com/cocomhub/sproxy/commit/a5012fd25b4303134c45c4acb614c94fd103b3c5))
* **webui-v2:** 分享下载上限填错必须报错 ([#2042](https://github.com/cocomhub/sproxy/issues/2042)) ([5a3cc22](https://github.com/cocomhub/sproxy/commit/5a3cc221a59dea59ef6a7f387a43e15d2e41e517))
* **webui-v2:** 切换分区时向读屏播报新分区 ([#2054](https://github.com/cocomhub/sproxy/issues/2054)) ([6f81666](https://github.com/cocomhub/sproxy/commit/6f81666f0ff4fc9557553504f98ab110fb96ba4f))
* **webui-v2:** 动态创建的输入控件补可访问名称 ([#1858](https://github.com/cocomhub/sproxy/issues/1858)) ([4b333ef](https://github.com/cocomhub/sproxy/commit/4b333ef69732fc3bbec7cdd7ce153da6bac0e212))
* **webui-v2:** 卷详情抽屉有未保存规则时关闭要先确认 ([#1954](https://github.com/cocomhub/sproxy/issues/1954)) ([1331f89](https://github.com/cocomhub/sproxy/commit/1331f897648d0f9b1b0fc711e722afb86f4eb0d1))
* **webui-v2:** 去掉破坏性确认文案里的字面星号 ([#2009](https://github.com/cocomhub/sproxy/issues/2009)) ([0c94afa](https://github.com/cocomhub/sproxy/commit/0c94afa2e6c546fa71019e85c09f69ad2f08bd1b))
* **webui-v2:** 回收站「恢复/彻底删除」补在途保护 ([#1983](https://github.com/cocomhub/sproxy/issues/1983)) ([185e20e](https://github.com/cocomhub/sproxy/commit/185e20ee01e5171a6684c53ec9654fe31f314b25))
* **webui-v2:** 建卷容量非法输入显式报错 ([#2034](https://github.com/cocomhub/sproxy/issues/2034)) ([b361348](https://github.com/cocomhub/sproxy/commit/b3613488f56e56f152ec96de4666880a7fdc2e4f))
* **webui-v2:** 快捷键帮助改由唯一来源渲染 ([#2080](https://github.com/cocomhub/sproxy/issues/2080)) ([7241c58](https://github.com/cocomhub/sproxy/commit/7241c58bb59f6b8ee969ce139f0930a36807ef94))
* **webui-v2:** 批量任务动作补在途保护 ([#2000](https://github.com/cocomhub/sproxy/issues/2000)) ([11acca4](https://github.com/cocomhub/sproxy/commit/11acca4f25f93bb731eb098ee0d42c1ed50d3146))
* **webui-v2:** 批量按钮置灰时说明原因 ([#2060](https://github.com/cocomhub/sproxy/issues/2060)) ([c4a5408](https://github.com/cocomhub/sproxy/commit/c4a54083fb3af0f8058126d72f29862637fddebe))
* **webui-v2:** 控制台「刷新卷」改走异步+轮询 ([#2008](https://github.com/cocomhub/sproxy/issues/2008)) ([3fdd08b](https://github.com/cocomhub/sproxy/commit/3fdd08bdf455a4595d84b986de11a8aed92df2a2))
* **webui-v2:** 文件检查器有未保存 Meta 修改时关闭要先确认 ([#1959](https://github.com/cocomhub/sproxy/issues/1959)) ([2db38b8](https://github.com/cocomhub/sproxy/commit/2db38b899e8e1f5df9fc552a085c439b8ba1f617))
* **webui-v2:** 文件行内动作完成后焦点回到列表 ([#1924](https://github.com/cocomhub/sproxy/issues/1924)) ([835089d](https://github.com/cocomhub/sproxy/commit/835089d30470b0767d851538eba63529dfa58410))
* **webui-v2:** 文件页批量按钮置灰时说明原因 ([#2066](https://github.com/cocomhub/sproxy/issues/2066)) ([5d21f33](https://github.com/cocomhub/sproxy/commit/5d21f337c48768be3602165d200a39cd7140ce1e))
* **webui-v2:** 新建目录/重命名的校验错误显示在框内并关联输入框 ([#1873](https://github.com/cocomhub/sproxy/issues/1873)) ([379b09b](https://github.com/cocomhub/sproxy/commit/379b09b3e012c24f460c089dbf03f56b4e304973))
* **webui-v2:** 无过期时间的分享显示「永久」 ([#2022](https://github.com/cocomhub/sproxy/issues/2022)) ([dea6c54](https://github.com/cocomhub/sproxy/commit/dea6c5483f2b16d03200ba506c6acbc09b799fe3))
* **webui-v2:** 未知大小的任务显示「未知」 ([#2029](https://github.com/cocomhub/sproxy/issues/2029)) ([a15724e](https://github.com/cocomhub/sproxy/commit/a15724e14192a43132e32b2cee952cb78f32e7f3))
* **webui-v2:** 未知用量统一显示「未知」 ([#2033](https://github.com/cocomhub/sproxy/issues/2033)) ([1ea9fa1](https://github.com/cocomhub/sproxy/commit/1ea9fa12c39aefa8110489f3dd3e37c84c6ef049))
* **webui-v2:** 目录行卷列显示当前卷/跨卷 ([#2077](https://github.com/cocomhub/sproxy/issues/2077)) ([15ce08b](https://github.com/cocomhub/sproxy/commit/15ce08bb7046047e1ae139be9dd7e22dee1cb8b8))
* **webui-v2:** 破坏性确认默认聚焦「取消」，Enter 尊重当前焦点 ([#1947](https://github.com/cocomhub/sproxy/issues/1947)) ([e21dbb5](https://github.com/cocomhub/sproxy/commit/e21dbb55c4fe537d90c83c5c7c271c22c7daea6c))
* **webui-v2:** 确认框多行文案真的分行显示 ([#2013](https://github.com/cocomhub/sproxy/issues/2013)) ([f8a2ffe](https://github.com/cocomhub/sproxy/commit/f8a2ffeeb0ce5377b858a4a53ce3e6339af19476))
* **webui-v2:** 禁用卷的「详情」按钮点了必然 404 ([#1729](https://github.com/cocomhub/sproxy/issues/1729)) ([4903d31](https://github.com/cocomhub/sproxy/commit/4903d31cf7bc9cec371c73b870c5b9addca914c9))
* **webui-v2:** 筛选/排序变更后也向读屏播报结果 ([#2089](https://github.com/cocomhub/sproxy/issues/2089)) ([ffe2255](https://github.com/cocomhub/sproxy/commit/ffe22550fb4304c85909fbc2235421bcb8bef28e))
* **webui-v2:** 缓存删池/删条目期间对话框保持打开 ([#1938](https://github.com/cocomhub/sproxy/issues/1938)) ([87c57b4](https://github.com/cocomhub/sproxy/commit/87c57b49a42762881acd3aa3936fa391d9344e7a))
* **webui-v2:** 翻页时向读屏播报分页信息 ([#2084](https://github.com/cocomhub/sproxy/issues/2084)) ([cca7d3c](https://github.com/cocomhub/sproxy/commit/cca7d3c5fecbb22fd8a60e7b10952bde55380e8a))
* **webui-v2:** 行内动作后焦点归位扩散到回收站/分享/事项 ([#1929](https://github.com/cocomhub/sproxy/issues/1929)) ([8e39ed7](https://github.com/cocomhub/sproxy/commit/8e39ed72e355f082d711aa61fd934021752848da))
* **webui-v2:** 设置面板与卷抽屉的写按钮补在途保护 ([#1978](https://github.com/cocomhub/sproxy/issues/1978)) ([c209576](https://github.com/cocomhub/sproxy/commit/c209576b7151b0db749295baaea5b11a3315b255))
* **webui-v2:** 设置面板有未保存修改时关闭要先确认 ([#1965](https://github.com/cocomhub/sproxy/issues/1965)) ([f4b15c4](https://github.com/cocomhub/sproxy/commit/f4b15c4c7a7da25fb80e75a8c7beb100592321f9))
* **webui-v2:** 超长文件名/任务名在单元格内换行 ([#2046](https://github.com/cocomhub/sproxy/issues/2046)) ([a4e38cd](https://github.com/cocomhub/sproxy/commit/a4e38cd8e4dc1855d97c084952cecbec3641266f))
* **webui-v2:** 配置页数字输入填错必须报错 ([#2039](https://github.com/cocomhub/sproxy/issues/2039)) ([40fcf2f](https://github.com/cocomhub/sproxy/commit/40fcf2fdd81137d2dcad42868eb0e4d79c18bb36))
* **webui-v2:** 重命名/新建目录失败时保留输入并显示在框内 ([#1943](https://github.com/cocomhub/sproxy/issues/1943)) ([0c80c2c](https://github.com/cocomhub/sproxy/commit/0c80c2ca2fe9dbef2285268b647b567fd083518d))
* **webui-v2:** 隧道开关写明作用域 ([#2050](https://github.com/cocomhub/sproxy/issues/2050)) ([6b9966a](https://github.com/cocomhub/sproxy/commit/6b9966ac7ee2e610bfa29f52dbd30df7bf9ae866))
* **webui:** 「不可用卷」建议补上「删重建即时生效」([#1724](https://github.com/cocomhub/sproxy/issues/1724)) ([935a5b0](https://github.com/cocomhub/sproxy/commit/935a5b04a39c692b2a294fe48fc0b3fb8c502e5c))
* **webui:** meta 编辑框的迟到响应会拼坏用户输入（加 dirty + 只预填一次） ([#1708](https://github.com/cocomhub/sproxy/issues/1708)) ([added04](https://github.com/cocomhub/sproxy/commit/added04beacde4285aadc17fb477ae46094821db))
* **webui:** 事项表把协议枚举（blob_chunk_missing / needs_human）直接显示给用户 ([#1849](https://github.com/cocomhub/sproxy/issues/1849)) ([a203983](https://github.com/cocomhub/sproxy/commit/a203983def0b5a5a5d139a71c203204832efd734))
* **webui:** 切走再切回「配置」分区会静默丢弃未保存的输入 ([#1713](https://github.com/cocomhub/sproxy/issues/1713)) ([651e984](https://github.com/cocomhub/sproxy/commit/651e98415d0b001d13ff8e333762cced1a5176b8))
* **webui:** 删除用户卷的确认文案与事实相反 ([#1717](https://github.com/cocomhub/sproxy/issues/1717)) ([1b7027f](https://github.com/cocomhub/sproxy/commit/1b7027fe0ef719b5c60f7f7f8283a6af7b0e35e8))
* **webui:** 卷状态缺字段被默认成 healthy/active，且机器枚举原样显示 ([#1843](https://github.com/cocomhub/sproxy/issues/1843)) ([c591020](https://github.com/cocomhub/sproxy/commit/c59102004070cfe33843143e1a75502f206cca83))
* **webui:** 审计失败（error）在概览汇总表里被渲染成中性灰，且结果列显示英文枚举 ([#1851](https://github.com/cocomhub/sproxy/issues/1851)) ([a8d4f14](https://github.com/cocomhub/sproxy/commit/a8d4f147cfca9c5110556ecdb9df3f413b23dd54))
* **webui:** 导出（CSV/TSV）转义收口到 shared/csv.js 并防公式注入 ([#1883](https://github.com/cocomhub/sproxy/issues/1883)) ([88c0aae](https://github.com/cocomhub/sproxy/commit/88c0aaee3acad0ec26537316d2fa161df87f92e3))
* **webui:** 已完成传输项按 kind 分组时「白名单外 kind」被静默丢弃 ([#1864](https://github.com/cocomhub/sproxy/issues/1864)) ([e86c15e](https://github.com/cocomhub/sproxy/commit/e86c15e87eb0ef63868c778beef23ddd00f27e45))
* **webui:** 巡检「被跳过」被渲染成「0 个核对项 · 全部一致」 ([#1895](https://github.com/cocomhub/sproxy/issues/1895)) ([5233b2c](https://github.com/cocomhub/sproxy/commit/5233b2cb7de3dda85f2507e877ed4d484e60c405))


### Changed

* **api:** 错误语义与状态码权威对照（error-semantics.md） ([#1655](https://github.com/cocomhub/sproxy/issues/1655)) ([f23d0a3](https://github.com/cocomhub/sproxy/commit/f23d0a36be505fe0189c8da8ae6bffc9bb9a0f51))
* **archcheck:** R76 推广到全仓「远端静默删除」次数棘轮 ([#1678](https://github.com/cocomhub/sproxy/issues/1678)) ([4605f36](https://github.com/cocomhub/sproxy/commit/4605f36324cd1397fe2573869ff7a46a456d7e6a))
* **architecture:** 沉淀 25 条实施判据 + 修 3 处权威文档断链（[#1993](https://github.com/cocomhub/sproxy/issues/1993)） ([f3e9ac4](https://github.com/cocomhub/sproxy/commit/f3e9ac41823eaf2bfac202bab5ddd466ad6b8197))
* **architecture:** 装配根瘦身收尾——判据精华并入权威文档 + 设计文档归档（[#1957](https://github.com/cocomhub/sproxy/issues/1957)） ([ff9280b](https://github.com/cocomhub/sproxy/commit/ff9280b55791dd529b8e00a3b6e2618e42115eb0))
* **archive:** 归档 meta/tags 收敛治理 + 修正门禁编号冲突（R68 → R75）([#1668](https://github.com/cocomhub/sproxy/issues/1668)) ([ae940f8](https://github.com/cocomhub/sproxy/commit/ae940f884fe6ab36c991fff41c6f5e4f53efbbff))
* **atomicfile:** 原子落盘与 rename 重试收敛为唯一实现，并修掉一条数据丢失路径 ([#1971](https://github.com/cocomhub/sproxy/issues/1971)) ([289b809](https://github.com/cocomhub/sproxy/commit/289b80919c4620b3175217d737d2c0bb0fd418a1))
* **audit:** 审计尾读从段末尾倒扫（50k 行 116ms→0.7ms） ([#1949](https://github.com/cocomhub/sproxy/issues/1949)) ([92542f9](https://github.com/cocomhub/sproxy/commit/92542f96799f8b24de1c40d62bead5076b0b9af2))
* **audit:** 新增《代码审计手册》（九类高发模式 + 判据 + 被证伪的假缺陷）([#1684](https://github.com/cocomhub/sproxy/issues/1684)) ([5aa7dcb](https://github.com/cocomhub/sproxy/commit/5aa7dcb2cdc4d4fc2f9d5c3488952463c20ed19a))
* **authn:** SproxySig 认证器上移到 pkg/authn/sproxyauth（横切能力上移第二片）（[#2036](https://github.com/cocomhub/sproxy/issues/2036)） ([e137708](https://github.com/cocomhub/sproxy/commit/e13770810b3406ff606d5f0906db4f5929f018d8))
* **authn:** 请求身份上下文上移到 pkg/authn（横切能力上移第一片）（[#2030](https://github.com/cocomhub/sproxy/issues/2030)） ([b1078aa](https://github.com/cocomhub/sproxy/commit/b1078aa004556b3031bae6236088ac47ca86a12f))
* **backends,uiprefs:** 补下放包内单测（uiprefs 9.9%→81.6%、backends 27.4%→32.6%）（[#1963](https://github.com/cocomhub/sproxy/issues/1963)） ([18e70db](https://github.com/cocomhub/sproxy/commit/18e70db7d44b3151dddcdb7fd089f206dbe1fc38))
* **backup:** 备份 HTTP 面 + 配额装饰器拆分（-702 行）（[#2049](https://github.com/cocomhub/sproxy/issues/2049)） ([40ab928](https://github.com/cocomhub/sproxy/commit/40ab92806f6b88513cbb01fa86a701959411e86a))
* **baidupcs:** 上传后可见性等待「先列举、后 Stat」（新目录首次写入不再白等 Stat 超时） ([#1896](https://github.com/cocomhub/sproxy/issues/1896)) ([0a1c69b](https://github.com/cocomhub/sproxy/commit/0a1c69b6bd50320c3a746dabc83fbbbc490683ea))
* **cache:** 三个后台 worker 的启停逻辑收敛为 bgLoop（唯一实现） ([#1958](https://github.com/cocomhub/sproxy/issues/1958)) ([3de6b14](https://github.com/cocomhub/sproxy/commit/3de6b14bbbf710f607cbece7eb93a75f12cfe8c0))
* **cache:** 删池按卷批量清空（落盘 O(条目数)→O(卷数)）([#1646](https://github.com/cocomhub/sproxy/issues/1646)) ([e0d7865](https://github.com/cocomhub/sproxy/commit/e0d7865e7ab214e8048a76e6f7c4a99d673e5732))
* **cache:** 移除「重建同名池清残留」防御（脏数据已清）([#1644](https://github.com/cocomhub/sproxy/issues/1644)) ([6dd646c](https://github.com/cocomhub/sproxy/commit/6dd646cbb6b87673f9b7afc0a7d68b92b997080b))
* **cache:** 锁定 PathHasPrefix 的路径段边界 ([#1663](https://github.com/cocomhub/sproxy/issues/1663)) ([06ff025](https://github.com/cocomhub/sproxy/commit/06ff025a1aaca670ccdb42894760e5db1b7787dd))
* **capacity:** 分片求和缓存持久化（重启后首次用量 6.39s→76ms） ([#1964](https://github.com/cocomhub/sproxy/issues/1964)) ([6255792](https://github.com/cocomhub/sproxy/commit/6255792a6b23e05446ef4aa6a5000f3272e551d7))
* **capacity:** 账本分片求和按 size/mtime 缓存（全量扫描 4s→30ms） ([#1866](https://github.com/cocomhub/sproxy/issues/1866)) ([17992fd](https://github.com/cocomhub/sproxy/commit/17992fdc15d3d25b9cc3aebf44395edfa3a4fe3e))
* **chunkrepair,clustercoord:** 补包内单测并修 2 个真实 nil panic（56.4%→77.2% / 57.7%→64.4%）（[#1980](https://github.com/cocomhub/sproxy/issues/1980)） ([c7e262c](https://github.com/cocomhub/sproxy/commit/c7e262cbf37779b9ab0b253443ea7dc953457a03))
* **cli:** 写明 repair-chunks 两个硬前提（仅收敛档 / 匿名分享直链不可作源） ([#1914](https://github.com/cocomhub/sproxy/issues/1914)) ([58f35c0](https://github.com/cocomhub/sproxy/commit/58f35c0a720937c5ba8b92fce9c0bcf06900c2aa))
* **cli:** 异步任务轮询的去重打印收敛为唯一实现（orphans 也复用） ([#2035](https://github.com/cocomhub/sproxy/issues/2035)) ([4aeeed1](https://github.com/cocomhub/sproxy/commit/4aeeed1b4c28cf8cd781f05c047d5643f67b726e))
* **cloud:** 全仓清除「用错误文案做判定」的调用点 + R72 门禁 ([#1631](https://github.com/cocomhub/sproxy/issues/1631)) ([c026003](https://github.com/cocomhub/sproxy/commit/c026003a601fb226642b23488fd8c9745baca1ec))
* **concurrency:** 收口「清理动作 vs 并发写者」不变量 ([#1681](https://github.com/cocomhub/sproxy/issues/1681)) ([787076d](https://github.com/cocomhub/sproxy/commit/787076d50ec68913d3c01e1d18b25a515086dc79))
* **credentials:** 凭据运维面并入 pkg/server/credentials（-772 行）（[#2044](https://github.com/cocomhub/sproxy/issues/2044)） ([7367f7b](https://github.com/cocomhub/sproxy/commit/7367f7b64aeb77118e0ce6e61823b8a5cf423c2f))
* **dav:** 补真实二进制 E2E；抓到「覆盖写保留 mtime ⇒ ETag 不变 ⇒ 条件请求全失效」 ([#1876](https://github.com/cocomhub/sproxy/issues/1876)) ([c6c2ecb](https://github.com/cocomhub/sproxy/commit/c6c2ecb99dd3bb93c8c866dd7b0f6eafb86683df))
* **deploy:** 隧道并发容量口径（入口 256 流/连接、中继 256 流/节点） ([#1746](https://github.com/cocomhub/sproxy/issues/1746)) ([611c0ff](https://github.com/cocomhub/sproxy/commit/611c0ffa2680a4af8fce95fde94954047d220e84))
* **dup:** OpenURL 解析与内部桶下载项约定收敛为唯一实现 ([#1981](https://github.com/cocomhub/sproxy/issues/1981)) ([3e49848](https://github.com/cocomhub/sproxy/commit/3e4984849209b56fd00f3764e6fa7f28f01185bf))
* **dup:** 三组「无门禁保护的重复实现」收敛（equalFold / isFileAction / settingsErrorStatus） ([#1953](https://github.com/cocomhub/sproxy/issues/1953)) ([0c31db7](https://github.com/cocomhub/sproxy/commit/0c31db75104f81647de77218d80163e312b778f8))
* **dup:** 三组跨协议重复收敛（父目录铺设 / 直连拨号 / 归档下载命令） ([#1979](https://github.com/cocomhub/sproxy/issues/1979)) ([f37815c](https://github.com/cocomhub/sproxy/commit/f37815c7cc2ebc012bc776f6aae29880ba3c4fc2))
* **dup:** 请求体收尾、恢复端点骨架、配置加载骨架三处收敛 ([#1991](https://github.com/cocomhub/sproxy/issues/1991)) ([c88d9ea](https://github.com/cocomhub/sproxy/commit/c88d9ea20f1c5ccb15a88d0e2c68e52a151efa24))
* **dup:** 近似重复扫描后收敛四组（netip 算术 / Range 解析 / TLSConfig / sclient stats） ([#1974](https://github.com/cocomhub/sproxy/issues/1974)) ([5316a6c](https://github.com/cocomhub/sproxy/commit/5316a6c2dbcb906defbb9727a86df7ab87d1268d))
* **eventbus:** 文件变更事件总线 + SSE 面下放到 pkg/server/eventbus（[#2024](https://github.com/cocomhub/sproxy/issues/2024)） ([e2710d9](https://github.com/cocomhub/sproxy/commit/e2710d9d8742866799a582d9a3f51befde25280e))
* **externalsource,metaaudit:** 补下放包内单测（36.7%→50.0% / 40.5%→49.7%）（[#1969](https://github.com/cocomhub/sproxy/issues/1969)） ([b279cb7](https://github.com/cocomhub/sproxy/commit/b279cb7d8367af79ad7620ef6ddc704962d3aa06))
* **externalsource:** 外部卷 stat/checksum 走条目热字段（589ms→81ms） ([#1928](https://github.com/cocomhub/sproxy/issues/1928)) ([2b6257a](https://github.com/cocomhub/sproxy/commit/2b6257a7007f64d86d607333ce4bede290bfe2b9))
* **external:** 修正 pikpak 限流定性——免费账号(novip) 直链在数据末尾截断（非配额/限速） ([#1910](https://github.com/cocomhub/sproxy/issues/1910)) ([7ff7dda](https://github.com/cocomhub/sproxy/commit/7ff7dda8c706beef781eb9e5e9612a41af20f173))
* **external:** 登记 pikpak 直链「按 fid 限流」实测（约 140 MiB / 单响应 3.42 MB / 不随冷却恢复） ([#1902](https://github.com/cocomhub/sproxy/issues/1902)) ([f49fad1](https://github.com/cocomhub/sproxy/commit/f49fad115e9ebc246e8ae2c2c6300c275b92c14c))
* **external:** 补「pikpak 累计配额耗尽」判定（新链接仅余 ~277KB） ([#1908](https://github.com/cocomhub/sproxy/issues/1908)) ([1f279ac](https://github.com/cocomhub/sproxy/commit/1f279ac3299fd1d040a310b693553304731f1a9a))
* **filesphys:** 物理足迹适配器下放到 pkg/server/filesphys（[#2020](https://github.com/cocomhub/sproxy/issues/2020)） ([f1581ed](https://github.com/cocomhub/sproxy/commit/f1581ed4ae9c92717eaf226008186368a1547218))
* **files:** rmdir 逐卷存在性探测并行（404 3.5s→0.7s） ([#1901](https://github.com/cocomhub/sproxy/issues/1901)) ([994ad09](https://github.com/cocomhub/sproxy/commit/994ad097b87a759eccccaa10f13616e62c19ee05))
* **files:** stat 大文件不再整文件哈希（小文件/台账/sidecar 保持） ([#1945](https://github.com/cocomhub/sproxy/issues/1945)) ([20240a1](https://github.com/cocomhub/sproxy/commit/20240a1eadc7fff47ff5f28339278c638f63249e))
* **files:** 分块下载用 ChunkSource 免整文件 meta 校验包装 ([#1935](https://github.com/cocomhub/sproxy/issues/1935)) ([6f40f7b](https://github.com/cocomhub/sproxy/commit/6f40f7bd7674884278e095d4495fefe100df8df0))
* **files:** 分块读取缓冲池（4MiB 分配 1→0/清零复用） ([#1937](https://github.com/cocomhub/sproxy/issues/1937)) ([17f0734](https://github.com/cocomhub/sproxy/commit/17f073437efc02342ff20bc09fb06a6121691768))
* **files:** 加密卷分块下载改用 Seek 定位（免解密前缀）（[#1988](https://github.com/cocomhub/sproxy/issues/1988)） ([2808b48](https://github.com/cocomhub/sproxy/commit/2808b48ccc0635da5baa1239e3298bb3ee96cc2c))
* **files:** 外部卷 meta 404 负缓存 2s ([#1923](https://github.com/cocomhub/sproxy/issues/1923)) ([d254058](https://github.com/cocomhub/sproxy/commit/d25405829cdfbf5a97bad8fed0f317f9d3a98c8e))
* **files:** 外部卷 meta 读取 5s 缓存（重复打开 600ms→毫秒） ([#1884](https://github.com/cocomhub/sproxy/issues/1884)) ([34bf3d0](https://github.com/cocomhub/sproxy/commit/34bf3d0fdab4ccd1716de500423c3e3cbad2e885))
* **files:** 外部卷分块读取用精确缓冲（4MiB alloc 30→2 次） ([#1909](https://github.com/cocomhub/sproxy/issues/1909)) ([7f317b6](https://github.com/cocomhub/sproxy/commit/7f317b6925319c941ac48a836bce75db839e9880))
* **files:** 外部卷搜索冷启动并行下探（5.36s→1.64s） ([#1961](https://github.com/cocomhub/sproxy/issues/1961)) ([d839a8d](https://github.com/cocomhub/sproxy/commit/d839a8def164710aa2d3dfad8ddf16eb060c8408))
* **files:** 批量打标存在性探测并行 ([#1905](https://github.com/cocomhub/sproxy/issues/1905)) ([89e75fb](https://github.com/cocomhub/sproxy/commit/89e75fb4e9a9370d6364f31c7c830a66e8b42e26))
* **files:** 批量打标并行写 meta（4 路） ([#1867](https://github.com/cocomhub/sproxy/issues/1867)) ([2bf8991](https://github.com/cocomhub/sproxy/commit/2bf8991931c49ec3f1d1b346e389c74907fe620f))
* **files:** 抽 tagSaveHTTPError 纯函数并锁定「并发消失 → 404」([#1650](https://github.com/cocomhub/sproxy/issues/1650)) ([b57fde7](https://github.com/cocomhub/sproxy/commit/b57fde71f38ef65ce143419cd48af84101b3758b))
* **files:** 收敛重复的错误文案常量 + 消除硬编码 ([#1720](https://github.com/cocomhub/sproxy/issues/1720)) ([707a394](https://github.com/cocomhub/sproxy/commit/707a3946afc63da18f7dcb31c4a9cff3dd3bd938))
* **files:** 本地/加密分块读取复用 4MiB 缓冲池（免每块大分配）（[#2064](https://github.com/cocomhub/sproxy/issues/2064)） ([16c7e86](https://github.com/cocomhub/sproxy/commit/16c7e86ce4729407239bb392f565368170ed045e))
* **files:** 标签读取 5s 缓存（写/删/改名显式失效） ([#1913](https://github.com/cocomhub/sproxy/issues/1913)) ([7b9b513](https://github.com/cocomhub/sproxy/commit/7b9b513441626f8c4ac64ec9c6d890d802b982ed))
* **files:** 清空回收站改两遍扫描（O(1) 内存，meta pass 防并发新条目误删）（[#2083](https://github.com/cocomhub/sproxy/issues/2083)） ([256e27d](https://github.com/cocomhub/sproxy/commit/256e27de93a2dfd522b19a2b2e61ddd87118d33f))
* **files:** 锁定「force 复制用源标签替换目标标签」([#1664](https://github.com/cocomhub/sproxy/issues/1664)) ([b53817e](https://github.com/cocomhub/sproxy/commit/b53817ed899905880a45cd5f974ddce7d8b3069d))
* **flake:** 修两个既有 flake（固定时间窗口断言） ([#1823](https://github.com/cocomhub/sproxy/issues/1823)) ([5cf6489](https://github.com/cocomhub/sproxy/commit/5cf6489eebd31b60227fc69d42fa43ae254e4cfa))
* **gates:** 门禁成对原则沉淀 + R82 契约页字段必须进端点页 ([#1778](https://github.com/cocomhub/sproxy/issues/1778)) ([db87069](https://github.com/cocomhub/sproxy/commit/db87069bdf8f6adc345e11467cbb035b920056f4))
* **hashx:** 文件 SHA-256 的 5 份副本收敛为 internal/hashx（唯一实现） ([#1960](https://github.com/cocomhub/sproxy/issues/1960)) ([2d9968f](https://github.com/cocomhub/sproxy/commit/2d9968ffff54055352263887507e4472992394a9))
* **hexstr:** 十六进制字符串校验 6 份副本收敛为 internal/hexstr ([#2073](https://github.com/cocomhub/sproxy/issues/2073)) ([55ac935](https://github.com/cocomhub/sproxy/commit/55ac9351232af9f8a2561962ab90a30ee0823dfa))
* **httpx:** ContentDisposition 收敛为唯一实现（删除两份副本 + 一致性门禁） ([#1917](https://github.com/cocomhub/sproxy/issues/1917)) ([37ddcaa](https://github.com/cocomhub/sproxy/commit/37ddcaa25eff0121bd691abe0ebe7108c35a854b))
* **httpx:** drainAndVerifyBody 收敛为唯一实现（删除三份副本 + parity 门禁） ([#1931](https://github.com/cocomhub/sproxy/issues/1931)) ([dbdf485](https://github.com/cocomhub/sproxy/commit/dbdf48556c364ff0de78a71b89f641ddc796165a))
* **httpx:** HTTP 头名常量收敛为唯一来源（7 处重复定义）+ 门禁 ([#1944](https://github.com/cocomhub/sproxy/issues/1944)) ([354baf3](https://github.com/cocomhub/sproxy/commit/354baf3a48bd99a8e1c578b6cdaeb73f0a679d95))
* **httpx:** 协议头名收敛到单一来源（修「唯一」假注释 + R77 门禁）([#1715](https://github.com/cocomhub/sproxy/issues/1715)) ([f394732](https://github.com/cocomhub/sproxy/commit/f3947325e8cc6752ad2724980247db6a2557c8b6))
* **httpx:** 域错误→状态码映射与错误响应体收敛为唯一实现 ([#1996](https://github.com/cocomhub/sproxy/issues/1996)) ([ae1436d](https://github.com/cocomhub/sproxy/commit/ae1436d431f6d060f29a9f5d7fddb53c98fb9439))
* **httpx:** 常用媒体类型常量收敛为唯一来源（json 5 份 / octet-stream 3 份）+ 门禁扩容 ([#1948](https://github.com/cocomhub/sproxy/issues/1948)) ([44a145c](https://github.com/cocomhub/sproxy/commit/44a145c22013cea7b5d6321573ca072658a35184))
* **iostream:** 「写足」原语 3 份副本收敛为 iostream.WriteFull ([#2065](https://github.com/cocomhub/sproxy/issues/2065)) ([8fed97b](https://github.com/cocomhub/sproxy/commit/8fed97b463455fa700512508d3e432f11e74255e))
* **issues:** 缺块事项处置指引改为「先只补缺失块，再全量重传」 ([#1770](https://github.com/cocomhub/sproxy/issues/1770)) ([c8e04f9](https://github.com/cocomhub/sproxy/commit/c8e04f938b1b3c78b60eeedf0640bb696f042555))
* **meshview,trusted,capacity:** 补包内单测 + 修 nil 访问器（69.7%→86.8% / 58.7%→61.8% / 63.4%→65.4%）（[#1985](https://github.com/cocomhub/sproxy/issues/1985)） ([9ba07b4](https://github.com/cocomhub/sproxy/commit/9ba07b4ef8da69e55fa09453deff0ef05041512d))
* **mesh:** 修复 TestDialSmart_CacheFailFallback 的确定性缺口（gate 只能保证开始顺序） ([#1764](https://github.com/cocomhub/sproxy/issues/1764)) ([d5470e0](https://github.com/cocomhub/sproxy/commit/d5470e0023445c3fd26789e83cb6a87cad99e140))
* **mux:** 帧编码复用池化缓冲，消除每帧 64 KiB 分配 ([#1706](https://github.com/cocomhub/sproxy/issues/1706)) ([c2fcecb](https://github.com/cocomhub/sproxy/commit/c2fcecb8b3d71cbaeab6f0feabc8acf350085e37))
* **mux:** 接收侧零拷贝解码（DecodeFrameView），锁定 Receive 缓冲所有权契约 ([#1709](https://github.com/cocomhub/sproxy/issues/1709)) ([08eb9a1](https://github.com/cocomhub/sproxy/commit/08eb9a1e583f9a3370fe37a42ed9fd733fc2bee3))
* **orphan:** 孤儿扫描并发化 + 输出顺序稳定 ([#2076](https://github.com/cocomhub/sproxy/issues/2076)) ([02e54d8](https://github.com/cocomhub/sproxy/commit/02e54d8129083b3b44f6095f364734637163201d))
* **perf:** 真机负载分析（瓶颈在后端/缓存覆盖，不在隧道） ([#1829](https://github.com/cocomhub/sproxy/issues/1829)) ([32f1ed7](https://github.com/cocomhub/sproxy/commit/32f1ed7eb0eb13676a40327b69a538beb6910c2f))
* **relaystream:** 删除收敛后遗留的函数文档注释（函数已迁 httpx） ([#1934](https://github.com/cocomhub/sproxy/issues/1934)) ([3171727](https://github.com/cocomhub/sproxy/commit/3171727ee5385149f148c217d7e01d9232e95fda))
* **relaystream:** 补防环头解析与半关闭退化单测（58.1% → 64.8%）（[#1975](https://github.com/cocomhub/sproxy/issues/1975)） ([a15b76f](https://github.com/cocomhub/sproxy/commit/a15b76f5ffa3dcc67c0d15420a0e3c91a7b2f61f))
* **remotefs:** 只读面与写面的启动序列收敛为 startListener ([#1984](https://github.com/cocomhub/sproxy/issues/1984)) ([c8891b7](https://github.com/cocomhub/sproxy/commit/c8891b7eefee0451aad80fe1e3e24ec9565ee086))
* **repair:** 匿名直链优先，仅在源不可用时才转存（不冗余下载） ([#1976](https://github.com/cocomhub/sproxy/issues/1976)) ([d37eab8](https://github.com/cocomhub/sproxy/commit/d37eab8a943270561ccf9a2754d4d1e1770f53d7))
* **repair:** 新增《缺失分块修复链路（权威）》并挂入索引 ([#2045](https://github.com/cocomhub/sproxy/issues/2045)) ([4e125d0](https://github.com/cocomhub/sproxy/commit/4e125d0bfc9f643785420916de7454c95a385f2b))
* **repair:** 账号区修复内部序列 + 整文件重写收尾流程（2026-12-07 真机） ([#1946](https://github.com/cocomhub/sproxy/issues/1946)) ([cc8b700](https://github.com/cocomhub/sproxy/commit/cc8b7003092ff22c8ec47d1a6e7d357254f258e2))
* **s3:** 补真实二进制 E2E；当场抓到「未知会话的 part 上传会永久残留孤儿」 ([#1870](https://github.com/cocomhub/sproxy/issues/1870)) ([5d13e1e](https://github.com/cocomhub/sproxy/commit/5d13e1e6dc3ef4a882658b99e87216d804021fbf))
* **sanitize:** 全仓清除真实番号/真实分享 id/真实 AK，测试与文档统一占位数据 ([#1952](https://github.com/cocomhub/sproxy/issues/1952)) ([e1e7a2c](https://github.com/cocomhub/sproxy/commit/e1e7a2c34d8b1050495f457dcb576ee2388376d5))
* **sclient:** 修 CI QUIC relay flake（无 deadline 卡死 5 分钟 + 握手偶发慢重试）([#1696](https://github.com/cocomhub/sproxy/issues/1696)) ([214764a](https://github.com/cocomhub/sproxy/commit/214764a809889f1fdabe3c7eee32e2d8388f7461))
* **secret-volume:** 记录 erasure 已在 baidu 卷 opt-in（2026-12-08 实测） ([#2028](https://github.com/cocomhub/sproxy/issues/2028)) ([086627e](https://github.com/cocomhub/sproxy/commit/086627ecee0ee196516ebaa14976895aab0f4943))
* **secret-volume:** 记录默认索引快照随用户卷删除回收（[#2006](https://github.com/cocomhub/sproxy/issues/2006)） ([2b3961e](https://github.com/cocomhub/sproxy/commit/2b3961e1a7476cb6f9a5ee5f4c440f7be1472f8b))
* **secretdata:** file meta 全量收敛到暂存上传（R68 登记表清空）([#1629](https://github.com/cocomhub/sproxy/issues/1629)) ([e621049](https://github.com/cocomhub/sproxy/commit/e6210490329ddee020df427b0764b417472af4bf))
* **secretdata:** 分块物理删除移出卷锁（避免删除期间阻塞整卷） ([#1892](https://github.com/cocomhub/sproxy/issues/1892)) ([9ee5124](https://github.com/cocomhub/sproxy/commit/9ee51245cbe471e2b473420efd84b6ecf188e048))
* **secretdata:** 删除分块/parity 并行（上限 8） ([#1871](https://github.com/cocomhub/sproxy/issues/1871)) ([e4cc669](https://github.com/cocomhub/sproxy/commit/e4cc6696cd61dbedd8a3997b5964cb55b1dc3f52))
* **secretdata:** 夹具分块策略收成共用常量 + 构造期代价预算（防「参数相乘失控」再生） ([#1925](https://github.com/cocomhub/sproxy/issues/1925)) ([a8bdc10](https://github.com/cocomhub/sproxy/commit/a8bdc108062c626c8c12b20c9580ba8ec2a2e93e))
* **secretdata:** 本地 target 用户卷默认启用索引快照（重启免全扫） ([#1972](https://github.com/cocomhub/sproxy/issues/1972)) ([1a90fb7](https://github.com/cocomhub/sproxy/commit/1a90fb7ad13879346c1a59e5bd9e708dd256308a))
* **secretdata:** 缺失分块 10s 负缓存（重复读快速失败） ([#1942](https://github.com/cocomhub/sproxy/issues/1942)) ([1401b21](https://github.com/cocomhub/sproxy/commit/1401b217f66d9111a9b7c05ca8cd3d0a99b59633))
* **secretdata:** 装配期列举重试单次等待封顶 20s（启动最坏等待约缩短 3 倍） ([#1813](https://github.com/cocomhub/sproxy/issues/1813)) ([841fb8c](https://github.com/cocomhub/sproxy/commit/841fb8cee38c5aa554d80728b110211d4f1e86ec))
* **secretdata:** 装配期扫描加「系统性失败熔断」（远端整体故障时启动不再磨数十分钟） ([#1845](https://github.com/cocomhub/sproxy/issues/1845)) ([947afde](https://github.com/cocomhub/sproxy/commit/947afde622fe8ba6e9adbf2d7126a5ecc7631110))
* **secret:** erasure 评估（代价表 / 缺口 / 启用判据） ([#1768](https://github.com/cocomhub/sproxy/issues/1768)) ([43503b2](https://github.com/cocomhub/sproxy/commit/43503b2f5118ac8cd20036b4d157cbc2713c9c24))
* **secretsview:** owner 默认 secrets 卷管理面下放到 pkg/server/secretsview（[#2003](https://github.com/cocomhub/sproxy/issues/2003)） ([e294313](https://github.com/cocomhub/sproxy/commit/e29431377e97cde89145aa868f332bc141c4344e))
* **server,client:** 收敛 4 组重复实现（dupl 生产代码 44 → 0）([#1710](https://github.com/cocomhub/sproxy/issues/1710)) ([01377dc](https://github.com/cocomhub/sproxy/commit/01377dc3dfb9a7fcd3402f0738a2955ea1dfa09e))
* **server:** backends 运维面下放 pkg/server/backends（第 11 例，-411 行） ([#1814](https://github.com/cocomhub/sproxy/issues/1814)) ([d67e0a2](https://github.com/cocomhub/sproxy/commit/d67e0a28f29c781cba29a13721b5208759bb36b7))
* **server:** cacheWiring 公开 API 表面收敛（19 个成员全部导出，为整包搬迁铺路） ([#1863](https://github.com/cocomhub/sproxy/issues/1863)) ([d7bedf0](https://github.com/cocomhub/sproxy/commit/d7bedf0f692e639c50eda4c4e0893cee55a8b3c2))
* **server:** downloadPath 收敛到领域类型 files.DownloadPath（消除同构重复定义） ([#1809](https://github.com/cocomhub/sproxy/issues/1809)) ([122cb45](https://github.com/cocomhub/sproxy/commit/122cb459bd4a353b319103157beca8b53b1cbd8e))
* **server:** external 下载解析下放 pkg/server/externalsource（第 12 例，-311 行） ([#1819](https://github.com/cocomhub/sproxy/issues/1819)) ([d47b442](https://github.com/cocomhub/sproxy/commit/d47b4423b7a034855fe2bfad6317ae702c49b227))
* **server:** hub 视图面下放 pkg/server/hubview（每域一个 Service 模式第 9 例） ([#1790](https://github.com/cocomhub/sproxy/issues/1790)) ([2d718a4](https://github.com/cocomhub/sproxy/commit/2d718a48dede3ba5eb92c4ba116daabc25d1b041))
* **server:** nil 安全访问器（logger / cfg）收敛到唯一实现 ([#2081](https://github.com/cocomhub/sproxy/issues/2081)) ([d12cea9](https://github.com/cocomhub/sproxy/commit/d12cea9c65603974bc0ac94ea0b84e0e4c8b91ee))
* **server:** P1 下放 ops 域基础设施到 pkg/server/opsapi（装配根 -479 行）([#1745](https://github.com/cocomhub/sproxy/issues/1745)) ([77f32aa](https://github.com/cocomhub/sproxy/commit/77f32aa1e69e17c5a08d3436d43869d0b765b9f3))
* **server:** P2 下放 cluster 凭证/索引同步到 pkg/server/clusterapi（装配根 -424 行）([#1751](https://github.com/cocomhub/sproxy/issues/1751)) ([fa2248f](https://github.com/cocomhub/sproxy/commit/fa2248f539cda292742adb24a33ef95a422285f0))
* **server:** P2 下放 mesh 视图到 pkg/server/meshapi（装配根 -161 行 + 类型别名收口）([#1756](https://github.com/cocomhub/sproxy/issues/1756)) ([566cf38](https://github.com/cocomhub/sproxy/commit/566cf38be76223131f0e2239b65e50cc74c10335))
* **server:** P2 收尾 — 回收站面下放到 pkg/server/trash（装配根 -135 行）([#1766](https://github.com/cocomhub/sproxy/issues/1766)) ([e72734b](https://github.com/cocomhub/sproxy/commit/e72734b87ea584e8d58b8cf7702601c6faf129c3))
* **server:** relay 流中继下放 pkg/server/relaystream（第 10 例，-631 行） ([#1796](https://github.com/cocomhub/sproxy/issues/1796)) ([138702f](https://github.com/cocomhub/sproxy/commit/138702fc228f013450612d11ef62a24046f442a2))
* **server:** UserVolumeStore 上移到 pkg/server/uservolume（为 cache 域下放铺路） ([#1836](https://github.com/cocomhub/sproxy/issues/1836)) ([878de52](https://github.com/cocomhub/sproxy/commit/878de5242947f252c6641eba8518488d8ee0b5e2))
* **server:** volume trace 5s 缓存（重复诊断 919ms→1.3ms） ([#1920](https://github.com/cocomhub/sproxy/issues/1920)) ([62ebc21](https://github.com/cocomhub/sproxy/commit/62ebc21756d7c3b825adcb79b5e6a74656062544))
* **server:** 为 cacheWiring 补 Cfg()/Log() 访问器（解除 api 层对私有字段的依赖） ([#1852](https://github.com/cocomhub/sproxy/issues/1852)) ([608b377](https://github.com/cocomhub/sproxy/commit/608b377f55ff3cbeba15d6cab1b1ccb5511e53dc))
* **server:** 卷用量 stale-while-revalidate（轮询不再等账本扫描） ([#1865](https://github.com/cocomhub/sproxy/issues/1865)) ([1a80b38](https://github.com/cocomhub/sproxy/commit/1a80b383a846fd0d7d72af1e73da75acd2acb8c9))
* **server:** 卷用量报告 TTL 缓存（/metrics 3.9s→3ms） ([#1859](https://github.com/cocomhub/sproxy/issues/1859)) ([58fd394](https://github.com/cocomhub/sproxy/commit/58fd394f92aaf43d338ebb56f31ce491da9702c0))
* **server:** 外部卷健康探测 stale-while-revalidate（不再持锁阻塞列表） ([#1877](https://github.com/cocomhub/sproxy/issues/1877)) ([cca0140](https://github.com/cocomhub/sproxy/commit/cca014017448bf1171a227df633b0868d74d561a))
* **server:** 子包命名收敛（合并 api 包 + 职责后缀消歧）+ R79 命名门禁 ([#1762](https://github.com/cocomhub/sproxy/issues/1762)) ([c594dfd](https://github.com/cocomhub/sproxy/commit/c594dfd1779acde3e229434f4f113d593f7d93a3))
* **server:** 抽出共享容器 pkg/server/jobreg（解 meta/hub 下放的真正卡点） ([#1776](https://github.com/cocomhub/sproxy/issues/1776)) ([c128622](https://github.com/cocomhub/sproxy/commit/c128622fd1272e38138e4a85becddabba7f26e08))
* **server:** 拆锁第一步 — staging 从 tenantMu 分离出独立 stagingMu ([#1826](https://github.com/cocomhub/sproxy/issues/1826)) ([bd2f52c](https://github.com/cocomhub/sproxy/commit/bd2f52c0b93dec9502427ec478586f6836920775))
* **server:** 拆锁第三步 — tenantMu 彻底拆分（checksum/upload/dedup 三把独立锁） ([#1846](https://github.com/cocomhub/sproxy/issues/1846)) ([6085034](https://github.com/cocomhub/sproxy/commit/608503445b8ec2f8e65fc35762aeea41d94d0f0f))
* **server:** 拆锁第二步 — quota 从 tenantMu 分离出独立 quotaMu ([#1831](https://github.com/cocomhub/sproxy/issues/1831)) ([baf8775](https://github.com/cocomhub/sproxy/commit/baf8775f76d29994b88619f3a8af80511b38acad))
* **server:** 搬迁前必做三类 grep + 已完成清单 + cache 域精确方案 ([#1840](https://github.com/cocomhub/sproxy/issues/1840)) ([d84917f](https://github.com/cocomhub/sproxy/commit/d84917f2235d0220d393ce42f3e048ad4ddc51b9))
* **server:** 补 backends 的 presign 路径守卫单测（20.5%→27.4%） ([#1886](https://github.com/cocomhub/sproxy/issues/1886)) ([442853f](https://github.com/cocomhub/sproxy/commit/442853fc6286f8dd27038e5132c8f97f4f6d5738))
* **server:** 补 hubview / clustercoord 的 handler 与越权防护单测（26.6%→41.6% / 43.0%→53.8%） ([#1882](https://github.com/cocomhub/sproxy/issues/1882)) ([4ec36e0](https://github.com/cocomhub/sproxy/commit/4ec36e0d485fcee20d9144afd8e24bab020c35ed))
* **server:** 补 hubview / externalsource 的安全关键单测（10.4%→26.6% / 19.9%→28.4%） ([#1875](https://github.com/cocomhub/sproxy/issues/1875)) ([85707fb](https://github.com/cocomhub/sproxy/commit/85707fb2056800756bf82d093cf7e5e46b46a1d7))
* **server:** 装配根再下放 2 域 notify/uiprefs（[#1950](https://github.com/cocomhub/sproxy/issues/1950)） ([e78efa0](https://github.com/cocomhub/sproxy/commit/e78efa0b139bace918dc4bde034e8764f4701d01))
* **server:** 装配根再下放 3 域 signaling/clustercoord/chunkrepair（[#1936](https://github.com/cocomhub/sproxy/issues/1936)） ([e0ed282](https://github.com/cocomhub/sproxy/commit/e0ed282d456b6fe4d84adb8512ec069547bb4302))
* **server:** 装配根瘦身判据细化（实测修正）+ 实施进度与剩余域评估 ([#1772](https://github.com/cocomhub/sproxy/issues/1772)) ([992b68a](https://github.com/cocomhub/sproxy/commit/992b68a699d2c7885ad355269abadc8aab562304))
* **server:** 装配根瘦身方案与分期（现状实测 + 可拆判据 + R78 棘轮）([#1725](https://github.com/cocomhub/sproxy/issues/1725)) ([caa9031](https://github.com/cocomhub/sproxy/commit/caa9031670abd0e2687f3800f32a10a3a68c2afb))
* **server:** 领域数据领域自持 — jobreg 上移 pkg/ + meta/orphans 审计域下放 ([#1782](https://github.com/cocomhub/sproxy/issues/1782)) ([d380e8b](https://github.com/cocomhub/sproxy/commit/d380e8b6cdd10a45c958323cf9343f6f337c315c))
* **share:** 分享 HTTP 面并入 pkg/server/share + 抽离共享 Source 类型（-1,457 行）（[#2074](https://github.com/cocomhub/sproxy/issues/2074)） ([f95fe3f](https://github.com/cocomhub/sproxy/commit/f95fe3f8a12691224be0309e0f85c5bb111ac3c3))
* **sleepctx:** 「可取消等待」5 份副本收敛为 internal/sleepctx ([#2091](https://github.com/cocomhub/sproxy/issues/2091)) ([49553e5](https://github.com/cocomhub/sproxy/commit/49553e54cce9e3d6fe726e4b67bf57bc06643cc7))
* **sourcepath:** 「本地可重读路径」判定 3 份副本收敛，统一 fail-closed ([#2078](https://github.com/cocomhub/sproxy/issues/2078)) ([676ffb9](https://github.com/cocomhub/sproxy/commit/676ffb9c5afeede4df491c18d990e8620073afa1))
* **storage:** 加密流定位避免冗余重开（已在位/未读直跳）（[#1998](https://github.com/cocomhub/sproxy/issues/1998)） ([f0f17d9](https://github.com/cocomhub/sproxy/commit/f0f17d95940085728a82150f5f5e407edd549c21))
* **success:** 收口写操作的「成功契约」（枚举/数量/三条陷阱） ([#1702](https://github.com/cocomhub/sproxy/issues/1702)) ([64fe5c9](https://github.com/cocomhub/sproxy/commit/64fe5c9ee2fd6c2e0d441c60cffeefad9c581301))
* **sync,cache:** 可 Seek 句柄跳前缀改 O(1)（免整流/回源读前缀）（[#1994](https://github.com/cocomhub/sproxy/issues/1994)） ([b00bfe3](https://github.com/cocomhub/sproxy/commit/b00bfe3dd5bf1dc36a8579322bec303e61d24b37))
* **sync:** 同步任务/冲突 HTTP 面下放 pkg/server/syncview（-831 行）（[#2062](https://github.com/cocomhub/sproxy/issues/2062)） ([9021cb9](https://github.com/cocomhub/sproxy/commit/9021cb98a75dd8d69469cefcb65b9ca96c41cfa1))
* **sync:** 第三批装饰器转发（meta 四能力）收敛，逐层语义保留 ([#2015](https://github.com/cocomhub/sproxy/issues/2015)) ([d0e7431](https://github.com/cocomhub/sproxy/commit/d0e7431751e0b29c972466b55b5673c811b580b4))
* **sync:** 第二批装饰器转发能力收敛（6 组），保留封印与过滤语义 ([#2007](https://github.com/cocomhub/sproxy/issues/2007)) ([684ac69](https://github.com/cocomhub/sproxy/commit/684ac69497dbcbe4f50f2dd6164b308b746c23dd))
* **sync:** 补齐漏迁的 18 个转发方法，装饰器转发家族复核完毕 ([#2023](https://github.com/cocomhub/sproxy/issues/2023)) ([e68bd15](https://github.com/cocomhub/sproxy/commit/e68bd15dcf7806a89b9dbd815d9b278a61e118c2))
* **sync:** 装饰器转发可选能力的 10 组副本收敛为唯一实现 ([#2004](https://github.com/cocomhub/sproxy/issues/2004)) ([68f4176](https://github.com/cocomhub/sproxy/commit/68f4176ef4abe1f0bec302e95fe87339a7e134d5))
* **tcp:** Send 去掉每帧 4+len 拼接（64 KiB 帧省一次 64 KiB 分配） ([#1719](https://github.com/cocomhub/sproxy/issues/1719)) ([5bea4d0](https://github.com/cocomhub/sproxy/commit/5bea4d024393883c0bf8eb7f4d66f554e3b5c257))
* **testing:** 补 §18.6 CI 实测（Test Heavy windows go test 815s→268s、wall 993s→418s） ([#1918](https://github.com/cocomhub/sproxy/issues/1918)) ([1da912f](https://github.com/cocomhub/sproxy/commit/1da912feb157728a0053c13056f3aa36cd39b64d))
* **test:** pkg/server 7 处 secretdata 夹具改用 mock KDF（WSL 4 核实测 43s→31s）+ R66 第四层扩面 ([#1956](https://github.com/cocomhub/sproxy/issues/1956)) ([ffba8d8](https://github.com/cocomhub/sproxy/commit/ffba8d8194b334a7fb43bd7a14de9bc22688f5be))
* **test:** secretdata 两个夹具块大小 64–128B → 4–8KiB（隔离用例 4–16×） ([#1916](https://github.com/cocomhub/sproxy/issues/1916)) ([af3f8cf](https://github.com/cocomhub/sproxy/commit/af3f8cff8f8120417a53f2e8ea8580000225a8cf))
* **test:** 三处手写轮询循环收敛到 testutil.WaitFor ([#2055](https://github.com/cocomhub/sproxy/issues/2055)) ([ed51c55](https://github.com/cocomhub/sproxy/commit/ed51c55ac608b16c651ec8bb18ffad6c9291952a))
* **tier:** 分层迁移管理下放 pkg/server/tiermanager（-357 行）（[#2057](https://github.com/cocomhub/sproxy/issues/2057)） ([8b44ce3](https://github.com/cocomhub/sproxy/commit/8b44ce38328930d7ced66371a90648912fb2dfff))
* **totp:** TOTP 注册 pending 表下放到 pkg/server/totp（[#2011](https://github.com/cocomhub/sproxy/issues/2011)） ([b372dc3](https://github.com/cocomhub/sproxy/commit/b372dc3e58ae1f04993d529baa499edc4714c6c7))
* **trash,hubview:** 补下放包内单测（49.5%→52.4% / 41.6%→54.3%）（[#1973](https://github.com/cocomhub/sproxy/issues/1973)） ([e6bab2a](https://github.com/cocomhub/sproxy/commit/e6bab2aed3779ef1238f22cab086783b80f5aac9))
* **trash:** 修 CI 偶发红的夹具子串匹配 ([#2043](https://github.com/cocomhub/sproxy/issues/2043)) ([3786306](https://github.com/cocomhub/sproxy/commit/3786306f57ec18d017ac876e71a9066fa974b241))
* **tunnel:** dataCh 元素 32→24B（cap 哨兵）+ 真实 TCP 加密隧道 benchmark ([#1799](https://github.com/cocomhub/sproxy/issues/1799)) ([54cd47d](https://github.com/cocomhub/sproxy/commit/54cd47d385eb98248a48e0ca34432bf861d56872))
* **tunnel:** meta 与首块 body 合并写（1 KiB 请求 565–707µs → 238–303µs） ([#1817](https://github.com/cocomhub/sproxy/issues/1817)) ([9c8a2e4](https://github.com/cocomhub/sproxy/commit/9c8a2e4ac546e7fc0d73a4a266752f57fb0b78c6))
* **tunnel:** meta 帧合并（空请求延迟 −30%）+ 延迟优化 wave2 计划 ([#1803](https://github.com/cocomhub/sproxy/issues/1803)) ([6a99253](https://github.com/cocomhub/sproxy/commit/6a99253772ead01504b43e043527d7c73a6374e2))
* **tunnel:** mux 零分配收帧（ReceiveInto + payload 池化） ([#1783](https://github.com/cocomhub/sproxy/issues/1783)) ([d641a09](https://github.com/cocomhub/sproxy/commit/d641a090e4690c42bc7666e2b89a89c7584adc97))
* **tunnel:** P2 请求体解密去 pipe 评估（1 MiB 吞吐 −20–25%，不采用）+ 1 MiB 基线 ([#1807](https://github.com/cocomhub/sproxy/issues/1807)) ([a21a6bd](https://github.com/cocomhub/sproxy/commit/a21a6bd01f98eebbb1fba4519f5b372153ef9434))
* **tunnel:** P3 自适应响应评估（B/op 3–5×、延迟回退，不采用） ([#1827](https://github.com/cocomhub/sproxy/issues/1827)) ([afa94f7](https://github.com/cocomhub/sproxy/commit/afa94f7877d1a48d1afa96dda64fbb9e16eae2f3))
* **tunnel:** Receive 缓冲池初步剖析（benchmark 被测试 harness 主导，门禁未过） ([#1775](https://github.com/cocomhub/sproxy/issues/1775)) ([a789ac3](https://github.com/cocomhub/sproxy/commit/a789ac3dc97ad6d0597c8621e302687c42b535b0))
* **tunnel:** streamBody 预读缓冲池化复用（小响应体不再每请求分配 64 KiB） ([#1716](https://github.com/cocomhub/sproxy/issues/1716)) ([ba0cdee](https://github.com/cocomhub/sproxy/commit/ba0cdee356b5f2ee2da7b135f857023f82f0ef67))
* **tunnel:** tcp 小帧合并单次写（1 KiB 请求 ~2×，空请求延迟 ~2×） ([#1825](https://github.com/cocomhub/sproxy/issues/1825)) ([cefb8dc](https://github.com/cocomhub/sproxy/commit/cefb8dceafd499d0b242145660651b96c52e7297))
* **tunnel:** ws/quic/webrtc 实现 ReceiveInto（零分配收帧）+ quic Send 去拼帧 ([#1786](https://github.com/cocomhub/sproxy/issues/1786)) ([b3d7173](https://github.com/cocomhub/sproxy/commit/b3d7173c8a354522902673ef18eecd237087d07a))
* **tunnel:** 传输层 Receive 缓冲池设计（未实施，含决策门禁） ([#1763](https://github.com/cocomhub/sproxy/issues/1763)) ([952e3be](https://github.com/cocomhub/sproxy/commit/952e3be6297bd9a5bfe5510d7d702f34468b0330))
* **tunnel:** 修 ECDH keyed-listener 用例的 Windows flake（确定性握手失败替代 cancel 竞态） ([#1738](https://github.com/cocomhub/sproxy/issues/1738)) ([c59befe](https://github.com/cocomhub/sproxy/commit/c59befee3caa0194e07e859c2591feddca4766e4))
* **tunnel:** 固化组网安全边界与「不做什么」决策 ([#1691](https://github.com/cocomhub/sproxy/issues/1691)) ([1469bd4](https://github.com/cocomhub/sproxy/commit/1469bd4f593b915e8a36aa5a00cfd1bf9f9bb2b9))
* **tunnel:** 按隧道 key 缓存 AEAD（短请求加密初始化 8→2 次） ([#1788](https://github.com/cocomhub/sproxy/issues/1788)) ([8059b63](https://github.com/cocomhub/sproxy/commit/8059b63cbdce6e81226c1e70da8ac48b1ea30b9b))
* **tunnel:** 每流内存/短命流池化评估（结论不采用，附实测数据） ([#1797](https://github.com/cocomhub/sproxy/issues/1797)) ([28a20aa](https://github.com/cocomhub/sproxy/commit/28a20aa84ae68ae7e7fbb5c7359fd9f4a0088bea))
* **tunnel:** 流帧加解密复用池化缓冲，消除每块 64 KiB 分配 ([#1703](https://github.com/cocomhub/sproxy/issues/1703)) ([cdfb6f1](https://github.com/cocomhub/sproxy/commit/cdfb6f1d615e04ec9d776505a4ac79a8ca3b049d))
* **tunnel:** 真实 TCP mux benchmark（Receive 分配占 85.8%，门禁 1 通过） ([#1779](https://github.com/cocomhub/sproxy/issues/1779)) ([bb3ab63](https://github.com/cocomhub/sproxy/commit/bb3ab63e7d08b62e47bb38154360f68f8e4f3938))
* **tunnel:** 经典 /tunnel 路径复用 AEAD 缓存（Handler/Client） ([#1793](https://github.com/cocomhub/sproxy/issues/1793)) ([b93eef4](https://github.com/cocomhub/sproxy/commit/b93eef49a3914f4c185f58545619e4d45d4813d7))
* **units:** 人类可读字节格式化 4 份副本收敛为 sizex.FormatHuman ([#2061](https://github.com/cocomhub/sproxy/issues/2061)) ([7af8818](https://github.com/cocomhub/sproxy/commit/7af8818c428d1c8b9ec9384b94cbfc48b7daf5f3))
* **uservolume,enclosure:** 补包内单测（69.8%→72.4% / 51.3%→54.3%）（[#1990](https://github.com/cocomhub/sproxy/issues/1990)） ([257e8dc](https://github.com/cocomhub/sproxy/commit/257e8dc06355be99511357e2c4a4f69ccdadb5d2))
* **versioning:** 文件版本管理 HTTP 面下放 pkg/server/versioning（-698 行）（[#2093](https://github.com/cocomhub/sproxy/issues/2093)） ([4ede57f](https://github.com/cocomhub/sproxy/commit/4ede57f48221cca91c2801388c9609959f2fa126))
* **volumecache:** 缓存域整体下放到 pkg/server/volumecache（源码 + 测试）（[#1915](https://github.com/cocomhub/sproxy/issues/1915)） ([9e5c520](https://github.com/cocomhub/sproxy/commit/9e5c520af4a536bf44187ef357287cf05e3dae2c))
* **volume:** defaultVolumeAllows 收敛为唯一实现（删除两侧副本 + parity 门禁） ([#1922](https://github.com/cocomhub/sproxy/issues/1922)) ([4165e14](https://github.com/cocomhub/sproxy/commit/4165e1455c96ec91b8363cbba5f760a70ccdd6df))
* **volumeinspect:** 存储审查面下放到 pkg/server/volumeinspect（[#1997](https://github.com/cocomhub/sproxy/issues/1997)） ([eb29cd7](https://github.com/cocomhub/sproxy/commit/eb29cd7cb766cabba7723d25729b55197210a9cb))
* **volume:** locateForRead 显式卷分支 + 存在性探针收敛为唯一实现（最后一份 parity 门禁） ([#1940](https://github.com/cocomhub/sproxy/issues/1940)) ([760a34c](https://github.com/cocomhub/sproxy/commit/760a34c22abeff4c1fa8c0f3335658dbe055989f))
* **volumesettings:** 卷设置 HTTP 面下放 pkg/server/volumesettings（-431 行）（[#2085](https://github.com/cocomhub/sproxy/issues/2085)） ([7c635c9](https://github.com/cocomhub/sproxy/commit/7c635c9aac73988754e08853e416743069bc79bd))
* **webui-v2:** 给本轮反馈类能力补真实浏览器 e2e（重试/加载态/滚动锁）([#1777](https://github.com/cocomhub/sproxy/issues/1777)) ([b7a38ed](https://github.com/cocomhub/sproxy/commit/b7a38ed42f37e3d6636b9aaf524c42719adaef45))
* **webui-v2:** 门禁「确认回调发写请求必须返回 Promise」+ 修分享撤销漏网 ([#1847](https://github.com/cocomhub/sproxy/issues/1847)) ([6fb51c6](https://github.com/cocomhub/sproxy/commit/6fb51c652d03142bd189f892a0188af173183499))
* **webui:** 「不可用卷」原因解读抽成共享模块 ([#1707](https://github.com/cocomhub/sproxy/issues/1707)) ([d94a619](https://github.com/cocomhub/sproxy/commit/d94a619c841263096813a9cebc29e8efaab2ca51))
* **webui:** 「回填不得冲掉用户输入」判据收敛为唯一实现 v2dirty ([#1718](https://github.com/cocomhub/sproxy/issues/1718)) ([da117d3](https://github.com/cocomhub/sproxy/commit/da117d3ec02d8c77b08aca929ee1e188bf659938))
* **webui:** 能力矩阵同步 2026-12-05 的 30 项前端改进 ([#1855](https://github.com/cocomhub/sproxy/issues/1855)) ([19abd0a](https://github.com/cocomhub/sproxy/commit/19abd0aa1a64388256742d809f94d01e47ace4a9))

## [0.27.0](https://github.com/cocomhub/sproxy/compare/v0.26.0...v0.27.0) (2026-12-03)


### ⚠ BREAKING CHANGES

* **logging:** 旧顶层 `log_level` / `log_format` 不再生效，请迁移到 `logging.level` / `logging.format`。

### Added

* **alerts:** SLO 错误预算接入告警引擎（source=slo_error_budget，threshold=burn rate） ([#1540](https://github.com/cocomhub/sproxy/issues/1540)) ([9f89d3e](https://github.com/cocomhub/sproxy/commit/9f89d3ef4f52895ec4d70181195b9d4bb1332000))
* **archcheck:** R65 门禁——「按 rel 派生的存储路径」必须登记迁移方式 ([#1492](https://github.com/cocomhub/sproxy/issues/1492)) ([9763b16](https://github.com/cocomhub/sproxy/commit/9763b16bde5b7e94580368fdd402473b7b90768e))
* **archcheck:** 能力矩阵（前端+后端）实时准确 + 双向门禁 ([#1549](https://github.com/cocomhub/sproxy/issues/1549)) ([59f18d7](https://github.com/cocomhub/sproxy/commit/59f18d74feda1ba120b3a123ecf4200a2b42deed))
* **baidupcs:** 存量 blob md5 批量修复（RepairUnreliableMD5），不再依赖外部脚本（[#1441](https://github.com/cocomhub/sproxy/issues/1441)） ([84583f0](https://github.com/cocomhub/sproxy/commit/84583f06f5e9d03d4d99c84ed6787bfa82bfb558))
* **cache-cli:** 补齐缓存池管理命令族（pools/pool-create/pool-delete）([#1623](https://github.com/cocomhub/sproxy/issues/1623)) ([3c2f971](https://github.com/cocomhub/sproxy/commit/3c2f971f74a56abba143d7c3e3e84bc062c2e5c5))
* **cache-doctor:** 单列「结构锚点空目录」，结论文案不再误导重启（[#1598](https://github.com/cocomhub/sproxy/issues/1598)） ([0314165](https://github.com/cocomhub/sproxy/commit/0314165b3aee4c451462ee039f379dc22e2fd22d))
* **cache-ui:** 卷缓存统计按状态分桶（[#1565](https://github.com/cocomhub/sproxy/issues/1565)） ([0a5715d](https://github.com/cocomhub/sproxy/commit/0a5715d88dfa2bfcd5dae506f3e7522ee81a302a))
* **cache-ui:** 排序/分页 + 长路径中间省略（完整值可悬停可复制）（[#1551](https://github.com/cocomhub/sproxy/issues/1551)） ([dc43ab9](https://github.com/cocomhub/sproxy/commit/dc43ab9e3dc7ad5d08f46aba26dc3e67e2f9ec1b))
* **cache-ui:** 条目列举支持排序（最久未访问 / 最大 / 待处置优先）（[#1560](https://github.com/cocomhub/sproxy/issues/1560)） ([9c47d1c](https://github.com/cocomhub/sproxy/commit/9c47d1c3ae07d1354383fb3c92f164baa17a67f6))
* **cache-ui:** 条目浏览器显示窗口区间（[#1537](https://github.com/cocomhub/sproxy/issues/1537)） ([0ec4a69](https://github.com/cocomhub/sproxy/commit/0ec4a69aab838a294415d28dabd415ab50bfb833))
* **cache-ui:** 池卡片展示性能观测行（[#1561](https://github.com/cocomhub/sproxy/issues/1561)） ([8e68973](https://github.com/cocomhub/sproxy/commit/8e68973ae716110165ab06eb6c812e2904a5a22a))
* **cache-ui:** 池配置回显（重启是否丢失一眼可见）+ 创建提示与绝对路径校验 ([#1614](https://github.com/cocomhub/sproxy/issues/1614)) ([30d7402](https://github.com/cocomhub/sproxy/commit/30d7402bb0be50da7ce4c64bf358fa4fa56c7080))
* **cache,cli:** 条目列举暴露窗口区间（同一 blob 多窗口不再无法区分）（[#1473](https://github.com/cocomhub/sproxy/issues/1473)） ([2d13dcf](https://github.com/cocomhub/sproxy/commit/2d13dcf2f178bbe2f7a4c72a32a0a08fb7decf1b))
* **cache,ui:** 池视图暴露 hits/misses（UI 命中率不再显示「—」）（[#1403](https://github.com/cocomhub/sproxy/issues/1403)） ([b34e7b7](https://github.com/cocomhub/sproxy/commit/b34e7b78bee7ee2308d5a42b6a205b07a0df99fd))
* **cache,ui:** 缓存按原始文件聚合 + 分块进度网格（[#1414](https://github.com/cocomhub/sproxy/issues/1414)） ([5c42383](https://github.com/cocomhub/sproxy/commit/5c423835f0636ea7675b14cb3eaf68d47ec9107c))
* **cache,ui:** 缓存池可在控制台创建/删除 + 条目浏览器与内容片段查看（[#1407](https://github.com/cocomhub/sproxy/issues/1407)） ([984078b](https://github.com/cocomhub/sproxy/commit/984078bbaad29549d8607da71a1eb48ebcddf84c))
* **cache:** 「删除即自动清理目录」可观测（[#1604](https://github.com/cocomhub/sproxy/issues/1604)） ([e1b3e93](https://github.com/cocomhub/sproxy/commit/e1b3e93b11b6a65d9ffb7941fdd66b9b97c75121))
* **cache:** extra.cache.cipher_prefixes —— 显式声明密文子树，让既有布局也能缓存（[#1371](https://github.com/cocomhub/sproxy/issues/1371)） ([d57066c](https://github.com/cocomhub/sproxy/commit/d57066c6b0c9089d64ad0fec6ac0a41ceceb7e30))
* **cache:** policy part/ttl 接线（whole 粒度与条目级核对到期）([#1360](https://github.com/cocomhub/sproxy/issues/1360)) ([19dead7](https://github.com/cocomhub/sproxy/commit/19dead7fbc7e51d8da200009915ca028094bb553))
* **cache:** purge_on_disable 接线与多卷共池运行期守卫（[#1359](https://github.com/cocomhub/sproxy/issues/1359)） ([6604ee4](https://github.com/cocomhub/sproxy/commit/6604ee4a7ceb180f573a46b1c55b8c816b12423d))
* **cache:** 启动重建回收历史空目录（[#1584](https://github.com/cocomhub/sproxy/issues/1584)） ([04a17b7](https://github.com/cocomhub/sproxy/commit/04a17b7c4cfcf3d31d51ff4a4de6960280d684bc))
* **cache:** 文件大小下界在 CLI/UI 显式标注（≥）（[#1532](https://github.com/cocomhub/sproxy/issues/1532)） ([f3ebe29](https://github.com/cocomhub/sproxy/commit/f3ebe29f1f50370a243b982b3ee344c40d2c4703))
* **cache:** 新增 cache doctor 物理事实自检（盘上 vs 账本，只读）（[#1591](https://github.com/cocomhub/sproxy/issues/1591)） ([2c23d7b](https://github.com/cocomhub/sproxy/commit/2c23d7b224299a1d24cab0f0ee3d2ee91f647b45))
* **cache:** 缓存物理路径含卷名段并迁移旧布局（多卷共池根治串卷）([#1361](https://github.com/cocomhub/sproxy/issues/1361)) ([5c84146](https://github.com/cocomhub/sproxy/commit/5c84146a2156d5c8831e730838f9caf7e4fa18b2))
* **cache:** 解密失败自动失效缓存并重试，缓存损坏不再导致永久读失败 ([#1563](https://github.com/cocomhub/sproxy/issues/1563)) ([84921a4](https://github.com/cocomhub/sproxy/commit/84921a4df71e91bb862195874487830990c5cedb))
* **cache:** 远程卷本地缓存池（多盘缓存 + 写穿 + 补传 + staging 收敛）([#1358](https://github.com/cocomhub/sproxy/issues/1358)) ([02468c4](https://github.com/cocomhub/sproxy/commit/02468c4e1a8d1d9e6eb0b074fac8191a678752ea))
* **cache:** 重建也回收 staging 下的容器链空目录（[#1586](https://github.com/cocomhub/sproxy/issues/1586)） ([2d96dba](https://github.com/cocomhub/sproxy/commit/2d96dbafb79c364411d50cb22bddb97a5f417790))
* **ci:** per-package 覆盖率报告 + 顺序依赖探测 + 依赖漏洞扫描 ([#1504](https://github.com/cocomhub/sproxy/issues/1504)) ([5f95f05](https://github.com/cocomhub/sproxy/commit/5f95f05a64c58ae79943ca8ddfaea07a54c66cb3))
* **cli:** cache files/entries 暴露 --sort（[#1568](https://github.com/cocomhub/sproxy/issues/1568)） ([31d748a](https://github.com/cocomhub/sproxy/commit/31d748af3a26e0573e4cc036bccd701b78c13e15))
* **cli:** cache grid 增加 --missing-only / --missing-min（未缓存区间清单一目了然）（[#1456](https://github.com/cocomhub/sproxy/issues/1456)） ([9c83326](https://github.com/cocomhub/sproxy/commit/9c83326bbc286726ca957018ea240259e70ffceb))
* **cli:** sclient cache entries（物理条目列举，排查为何不可淘汰/落在哪块盘）（[#1470](https://github.com/cocomhub/sproxy/issues/1470)） ([7e70bf7](https://github.com/cocomhub/sproxy/commit/7e70bf79133ac6face7b973075f9e90eaace09d6))
* **cli:** sclient cache grid —— 按原始文件的分块进度网格（终端 ASCII）（[#1435](https://github.com/cocomhub/sproxy/issues/1435)） ([6273605](https://github.com/cocomhub/sproxy/commit/62736052680c7c457d120ccbcd4b20f1fb1118b1))
* **cli:** sclient cache grid 支持 --watch（转存/下载进行中持续观察）（[#1438](https://github.com/cocomhub/sproxy/issues/1438)） ([8d255a9](https://github.com/cocomhub/sproxy/commit/8d255a90dc65fa992e46e7e8413d92b1d26b79bf))
* **cli:** sclient cache purge（按卷/前缀清空本地缓存，默认拒绝丢弃待补传副本）（[#1465](https://github.com/cocomhub/sproxy/issues/1465)） ([070099d](https://github.com/cocomhub/sproxy/commit/070099d8bf8abe5b61d7e21c714e07dc40fea4e9))
* **cli:** 新增隐藏命令 sclient cache files（缓存聚合判据）（[#1423](https://github.com/cocomhub/sproxy/issues/1423)） ([7742403](https://github.com/cocomhub/sproxy/commit/774240354d12d97a1e90cdd5526889efebd128d8))
* **cloud:** 任务失败不删已下载产物（仅空间不足才清理）+ 事项留痕（[#1242](https://github.com/cocomhub/sproxy/issues/1242)） ([1c00961](https://github.com/cocomhub/sproxy/commit/1c009611a304dd6f21331d4a8c9929a3f54af10a))
* **cloud:** 任务记录与产物保留期分离（过期只删产物，记录长期可查）（[#1382](https://github.com/cocomhub/sproxy/issues/1382)） ([67fc698](https://github.com/cocomhub/sproxy/commit/67fc6980466b986305a59ab8634837bf82708efa))
* **cloud:** 分块状态通道 + v2 块矩阵 + damaged 定点修复（rebuild 接入）（[#1274](https://github.com/cocomhub/sproxy/issues/1274)） ([10fc21b](https://github.com/cocomhub/sproxy/commit/10fc21b446872ecb8c0c37241224f9b822c8eb20))
* **cloud:** 动作生产加固 + 重下清空旧块矩阵（[#1278](https://github.com/cocomhub/sproxy/issues/1278)） ([dece550](https://github.com/cocomhub/sproxy/commit/dece5503921a3dfcb247cd1bdd086c19185e7298))
* **cloud:** 取消 = 中断（保留断点与账本），删除才清理（[#1293](https://github.com/cocomhub/sproxy/issues/1293)） ([7ff8cc1](https://github.com/cocomhub/sproxy/commit/7ff8cc1e3beacc270966c1f3ad0b367aab90e6f7))
* **cloud:** 失败任务细粒度人工处理 + v2 动作菜单（续传/仅重做转存/换源/清残留）（[#1275](https://github.com/cocomhub/sproxy/issues/1275)） ([3e24bcf](https://github.com/cocomhub/sproxy/commit/3e24bcf6a5b9ac191f7b03e8977a145e1773d3e2))
* **cloud:** 覆盖转存 + 换链接重试 + 批量动作（[#1302](https://github.com/cocomhub/sproxy/issues/1302)） ([f9c890b](https://github.com/cocomhub/sproxy/commit/f9c890ba4c19c8be501fc8089ceb652863faf614))
* **cloud:** 转存支持显式覆盖（transfer.overwrite）+ 幂等冲突归类（[#1235](https://github.com/cocomhub/sproxy/issues/1235)） ([284db77](https://github.com/cocomhub/sproxy/commit/284db777bdc847a6d10f5e0bd273f3119c22bad0))
* **cloud:** 长任务进度可观测（采样降采样 + ETA + 阶段时间轴）（[#1309](https://github.com/cocomhub/sproxy/issues/1309)） ([3c4b41f](https://github.com/cocomhub/sproxy/commit/3c4b41f3cc4b3e93885e3b956dac26dcbde384b2))
* **cluster:** 节点状态机接线优雅下线 + 配置文档补齐 + TOTP 时钟构造注入 ([#1469](https://github.com/cocomhub/sproxy/issues/1469)) ([ffcf5a0](https://github.com/cocomhub/sproxy/commit/ffcf5a07fc8b36a6c50445c0a1bdc36eb25a5c88))
* **config:** alerts 规则 source/channels 启动校验 + 配置死字段对账工具 ([#1523](https://github.com/cocomhub/sproxy/issues/1523)) ([97e9578](https://github.com/cocomhub/sproxy/commit/97e957821a1eee17ba1d973f0b51c91caa1af998))
* **config:** reconcile_scan_prefix 支持包装卷翻译 + 配置问题显式告警 ([#1496](https://github.com/cocomhub/sproxy/issues/1496)) ([e9011fb](https://github.com/cocomhub/sproxy/commit/e9011fbb60b8b0ec37bc2a41617bba6a04ccbd02))
* **dedup:** 重复文件发现 HTTP 面（GET /api/dedup/report）+ 扫描指标 ([#1535](https://github.com/cocomhub/sproxy/issues/1535)) ([7c47cf8](https://github.com/cocomhub/sproxy/commit/7c47cf858f9107fd9386de077de24ee2b6446393))
* **dedup:** 重复文件扫描支持外部卷（优先用远端 sha256，不全量下载） ([#1552](https://github.com/cocomhub/sproxy/issues/1552)) ([b11d6ec](https://github.com/cocomhub/sproxy/commit/b11d6ecfd31a11d34692d8b4b9707f04f43f3774))
* **deploy:** 容器加固基线 + iac-lint 接入 check-ci + Chart 版本自动化 ([#1494](https://github.com/cocomhub/sproxy/issues/1494)) ([612963b](https://github.com/cocomhub/sproxy/commit/612963ba58282aecd70fba31bcb06f1881088f75))
* **deploy:** 环境变量覆盖全部配置项 + Helm 探针 scheme 与 tls.enabled 同源 ([#1467](https://github.com/cocomhub/sproxy/issues/1467)) ([7ae8715](https://github.com/cocomhub/sproxy/commit/7ae8715d49c1d411ab1a8d1db06f4131f07b4196))
* **files:** tags 并入 meta 的能力层（FileMeta.Tags + MetaTagsUpdater）([#1562](https://github.com/cocomhub/sproxy/issues/1562)) ([fd5f427](https://github.com/cocomhub/sproxy/commit/fd5f427c521324fcc69508cfe183e80b085c5fed))
* **files:** tags 读写接线到 meta（meta 优先 + .tags 惰性迁移）([#1567](https://github.com/cocomhub/sproxy/issues/1567)) ([31a4af5](https://github.com/cocomhub/sproxy/commit/31a4af5fdc8e26af01d965d66ed9de23d3a0cb99))
* **files:** 写后校验判据可观测 + 修「用错键误删正常文件」（真机实测） ([#1601](https://github.com/cocomhub/sproxy/issues/1601)) ([65441ba](https://github.com/cocomhub/sproxy/commit/65441babda0e684091b4e6ed8d0d8a3f89f324a8))
* **files:** 复制继承用户标签 + 移动的标签语义统一（同 rel 保持 / 新 rel 迁移）([#1501](https://github.com/cocomhub/sproxy/issues/1501)) ([e9278b7](https://github.com/cocomhub/sproxy/commit/e9278b7fbdc410db3c9853f3578215b1f11ddf6b))
* **files:** 外部卷 tags 读写走该卷自己的 meta（meta 跟随数据闭环）([#1577](https://github.com/cocomhub/sproxy/issues/1577)) ([7135ffc](https://github.com/cocomhub/sproxy/commit/7135ffc26791bcb673d381c1be7ede27fccf74c3))
* **files:** 外部卷写入时同卷落侧车 meta（meta 跟随数据 + 原子替换）([#1570](https://github.com/cocomhub/sproxy/issues/1570)) ([7272c6a](https://github.com/cocomhub/sproxy/commit/7272c6a46dd6d545b80e52ddd76b6575c8bc4646))
* **files:** 目录重命名/移动 + 预览关闭交互修复 ([#1271](https://github.com/cocomhub/sproxy/issues/1271)) ([1badd67](https://github.com/cocomhub/sproxy/commit/1badd67214f1ea06de4f3f5b7f86e2453f6f9db3))
* **files:** 补全外部卷写后校验（页面分块 + /upload 两条漏网路径）+ 门禁 R67 ([#1583](https://github.com/cocomhub/sproxy/issues/1583)) ([c8b4b5d](https://github.com/cocomhub/sproxy/commit/c8b4b5d72fa1f1a4cead8da6d3be2ddb16a4e0be))
* **logging:** logging 配置段 + 日志落盘与按大小轮转 ([#1416](https://github.com/cocomhub/sproxy/issues/1416)) ([4798cc6](https://github.com/cocomhub/sproxy/commit/4798cc6691f9c9401df82f3300a39996ea801e74))
* **meta:** 支持 presign 直传登记 meta ([#1297](https://github.com/cocomhub/sproxy/issues/1297)) ([d969b6b](https://github.com/cocomhub/sproxy/commit/d969b6b0843acc3eb16bd11c71b990b0466d9af7))
* **observability:** panic 兜底（500+日志+5xx 指标）+ Server.ErrorLog 走 slog ([#1474](https://github.com/cocomhub/sproxy/issues/1474)) ([3682f41](https://github.com/cocomhub/sproxy/commit/3682f41b7609027dfe0630cdc577ebde73643fda))
* **observability:** per-route 指标（route×class + 延迟直方图）+ 请求日志降噪 ([#1482](https://github.com/cocomhub/sproxy/issues/1482)) ([9147822](https://github.com/cocomhub/sproxy/commit/9147822d65e04488721eeaa5352a53eb7a435087))
* **pikpak:** 1MiB 子块续传 + chunk 自适应(≤20 行) + 提交复用/幂等 + 进度打点与速率曲线（[#1272](https://github.com/cocomhub/sproxy/issues/1272)） ([288ee5d](https://github.com/cocomhub/sproxy/commit/288ee5def9cc73c5ab6ee88463e890e4cfdab31f))
* **pikpak:** GCID 失配自愈配置化 + 与 pikget 防漂移门禁（收敛 A）（[#1269](https://github.com/cocomhub/sproxy/issues/1269)） ([ce2cf87](https://github.com/cocomhub/sproxy/commit/ce2cf8786a2968019c6ab1f4149570d0c588925d))
* **s3:** 实现 OpenRangeRead（缓存窗口读不再退化整文件读）（[#1490](https://github.com/cocomhub/sproxy/issues/1490)） ([0801e63](https://github.com/cocomhub/sproxy/commit/0801e638deae376f089f5f8daafda3b03cb4c32e))
* **sclient:** `--force` 补 Linux 习惯 shorthand `-f` ([#1542](https://github.com/cocomhub/sproxy/issues/1542)) ([229e136](https://github.com/cocomhub/sproxy/commit/229e1365432e95aecb3a86b3bf740437329c492b))
* **sclient:** `mv -f` 覆盖已存在目标（含目标旧标签/版本清理）([#1550](https://github.com/cocomhub/sproxy/issues/1550)) ([5d400d6](https://github.com/cocomhub/sproxy/commit/5d400d634cf73689a085460e98789b6a9b9266fd))
* **sclient:** `tag` 命令族 + GET /api/tags（命令行 meta/tags 能力）([#1589](https://github.com/cocomhub/sproxy/issues/1589)) ([570c1c4](https://github.com/cocomhub/sproxy/commit/570c1c409db373be0d686ca39052fba9f59d7336))
* **secretdata,server:** 读取解密失败登记事项 + 用户卷恢复幂等（部署实测） ([#1618](https://github.com/cocomhub/sproxy/issues/1618)) ([a301923](https://github.com/cocomhub/sproxy/commit/a301923dbb1e73117da7d02a80217d726f9748d4))
* **secretdata:** 分块规则引擎与整文件单块模式（Web UI 可调）([#1317](https://github.com/cocomhub/sproxy/issues/1317)) ([580361d](https://github.com/cocomhub/sproxy/commit/580361d1bc8032e6ce097d25b6ff91bf1e2efaa5))
* **server,secretdata:** 读取失败日志降噪（客户端取消非 ERROR）+ 卷级 meta 不可解密登记事项 ([#1621](https://github.com/cocomhub/sproxy/issues/1621)) ([a5cb0ca](https://github.com/cocomhub/sproxy/commit/a5cb0cac8373a14315d6679bfc3a2e46b886a6b1))
* **share:** 分享口令实现 + TTL 兼容天数 + 控制台分享分区 ([#1273](https://github.com/cocomhub/sproxy/issues/1273)) ([669d030](https://github.com/cocomhub/sproxy/commit/669d03059c6e8c0ce3294a033ba496585f924df9))
* **slo:** 错误预算（滚动窗口对齐分桶）+ 7 个 sproxy_slo_* 指标 ([#1530](https://github.com/cocomhub/sproxy/issues/1530)) ([c50833e](https://github.com/cocomhub/sproxy/commit/c50833ed843af20ef7b67a718fd1697a650db6d0))
* **sproxy:** 存量 blob md5 不可靠纳入 issues 自动收敛（扫描登记 + RepairOne 无副本修复）（[#1479](https://github.com/cocomhub/sproxy/issues/1479)） ([9da399c](https://github.com/cocomhub/sproxy/commit/9da399cba437a14bc91391bb481a078f2e282253))
* **sync:** 通用「写后读回校验」+ 跨卷 Move 删源前校验（防静默丢数据） ([#1558](https://github.com/cocomhub/sproxy/issues/1558)) ([a16559f](https://github.com/cocomhub/sproxy/commit/a16559f44ef582865b044f7ab1c214e33fd3be92))
* **ui,archcheck:** 上传有限并发 + R61 后端能力必须被包装器转发门禁 ([#1340](https://github.com/cocomhub/sproxy/issues/1340)) ([dcde354](https://github.com/cocomhub/sproxy/commit/dcde35425350e154d0a55bf533c2125fed42f41a))
* **ui,cache:** 网格加「已缓存/未缓存区间」摘要 + 只看缺失 / 最小缺失段筛选（[#1461](https://github.com/cocomhub/sproxy/issues/1461)） ([419dac9](https://github.com/cocomhub/sproxy/commit/419dac93d95997d320366bbaa8749856e315b357))
* **ui,cloud:** 任务落点清晰可见（转存卷:路径/cloud 桶临时目录）+ 删除审计带取证摘要（[#1398](https://github.com/cocomhub/sproxy/issues/1398)） ([96786cd](https://github.com/cocomhub/sproxy/commit/96786cdaa9aa2657240310b05dcc9787406b9274))
* **ui:** i18n 全量收口（剩余 299 条视图文案）+ 门禁覆盖全部 JS ([#1488](https://github.com/cocomhub/sproxy/issues/1488)) ([5b72c52](https://github.com/cocomhub/sproxy/commit/5b72c52dae2c99c861ed92e3359d5dd7298e93e6))
* **ui:** v2 toast 统一实现（失败常驻 + 同文案合并），补齐 parity A7 ([#1395](https://github.com/cocomhub/sproxy/issues/1395)) ([d133eb1](https://github.com/cocomhub/sproxy/commit/d133eb16c762bbb8d12b39c36d12db0c73223a76))
* **ui:** v2 收敛评估（删旧页暂缓）+ 双轨入口互相可达 + 修 pikpak 顺序断言 flake ([#1376](https://github.com/cocomhub/sproxy/issues/1376)) ([c0e7a7d](https://github.com/cocomhub/sproxy/commit/c0e7a7dea4b34248e49fec50ad9cb4cb8d1c9bdf))
* **ui:** v2 模态加焦点陷阱 + 焦点恢复（WCAG 2.4.3）([#1357](https://github.com/cocomhub/sproxy/issues/1357)) ([326d14d](https://github.com/cocomhub/sproxy/commit/326d14d0c027efd97715201dcfe38eacae6c35c5))
* **ui:** 上传队列状态机 + 窄屏文件表卡片化 + 页面配置第二类别（跳过删除确认） ([#1328](https://github.com/cocomhub/sproxy/issues/1328)) ([4ab131b](https://github.com/cocomhub/sproxy/commit/4ab131be85dfae29112998fe70b027ebb7125a29))
* **ui:** 事项卡片可执行动作（P3）—— 按服务端判据给下一步 ([#1369](https://github.com/cocomhub/sproxy/issues/1369)) ([0cdb9dd](https://github.com/cocomhub/sproxy/commit/0cdb9ddd34492df8759d4dec95b9d677fe85e06c))
* **ui:** 云任务按服务端 action plan 渲染 + 断点可视化 + 三表卡片化 + 对抗审查修复 3 项 ([#1332](https://github.com/cocomhub/sproxy/issues/1332)) ([be8e6a1](https://github.com/cocomhub/sproxy/commit/be8e6a17a9f48c67c51122d94519419181c68a93))
* **ui:** 云任务详情重构（固定字段栅格/阶段条/原始 JSON/产物已清理）+ 修复详情常驻（[#1394](https://github.com/cocomhub/sproxy/issues/1394)） ([db57743](https://github.com/cocomhub/sproxy/commit/db57743e6efeb5babf75ed63419dfa0be49693d2))
* **ui:** 共享文案模块整类收口 + i18n 覆盖率门禁 ([#1486](https://github.com/cocomhub/sproxy/issues/1486)) ([e460922](https://github.com/cocomhub/sproxy/commit/e4609227eb54a89cdd56c19a66376ccc1e289fe8))
* **ui:** 写操作按钮在途保护（v2/inflight.js），修连点重复提交 ([#1408](https://github.com/cocomhub/sproxy/issues/1408)) ([2b032e3](https://github.com/cocomhub/sproxy/commit/2b032e329bd046acfb8c57b45997e472915ffe63))
* **ui:** 列表分页/列头排序/拖拽上传/预览相邻切换 + 修 i18n 抹掉表头子元素 ([#1291](https://github.com/cocomhub/sproxy/issues/1291)) ([6ca59d3](https://github.com/cocomhub/sproxy/commit/6ca59d3b209c32fcfb97a6a4e42076fc4f6c4654))
* **ui:** 列表加载最新请求胜出（v2/latest.js），修交错响应错配 ([#1410](https://github.com/cocomhub/sproxy/issues/1410)) ([ac06547](https://github.com/cocomhub/sproxy/commit/ac065474be069dc1bb003f6856ba4eaf6020c451))
* **ui:** 剪贴板收敛单一实现 + 可复制诊断文本（v2/copy.js）([#1411](https://github.com/cocomhub/sproxy/issues/1411)) ([3d9278c](https://github.com/cocomhub/sproxy/commit/3d9278cde281d4bc1c34bd4121775b643f0e0ec3))
* **ui:** 批量动作走服务端端点 + 控制台 13 表卡片化 + 审查修 ListTasks 浅拷贝竞争 ([#1336](https://github.com/cocomhub/sproxy/issues/1336)) ([ab3141d](https://github.com/cocomhub/sproxy/commit/ab3141df102f41a60acebf4bda2094801bbf6f3f))
* **ui:** 控制台分区栏折叠 + 6 组分类，修掉「概览工具栏在所有分区说谎」 ([#1588](https://github.com/cocomhub/sproxy/issues/1588)) ([e059fae](https://github.com/cocomhub/sproxy/commit/e059faef653adfbf3b01fa08861502158b70b410))
* **ui:** 概览 KPI 可下钻（补齐方案 A1）+ 修 s3 篡改夹具 1/256 flake ([#1373](https://github.com/cocomhub/sproxy/issues/1373)) ([6976cea](https://github.com/cocomhub/sproxy/commit/6976cea7af74a7671267b9bc841f8dc02619e550))
* **ui:** 概览「下一步」建议（P2）—— 把零入口变成 3 个可执行动作 ([#1366](https://github.com/cocomhub/sproxy/issues/1366)) ([e891abc](https://github.com/cocomhub/sproxy/commit/e891abcaf0a8922c042acabb6fbeed5bacabc7ec))
* **ui:** 用户维度页面配置（按功能类别：删除默认方式）([#1284](https://github.com/cocomhub/sproxy/issues/1284)) ([2e9a26b](https://github.com/cocomhub/sproxy/commit/2e9a26b7a36ca05c48c80f929a62f859cf0944a6))
* **ui:** 移动端可用性（P4）—— 工具栏折叠 / 导航提示 / 粗指针 32px ([#1368](https://github.com/cocomhub/sproxy/issues/1368)) ([dcc1075](https://github.com/cocomhub/sproxy/commit/dcc1075a93991df8b6c89d3639f9f45a464d0a11))
* **ui:** 补 v2 缺失的「取消选择」入口 ([#1518](https://github.com/cocomhub/sproxy/issues/1518)) ([bb424e3](https://github.com/cocomhub/sproxy/commit/bb424e383eb51a1d1340367a79304f67d62758d9))
* **ui:** 补 v2 缺失的同步冲突面板 + 修拼接型错误文案不翻译 ([#1515](https://github.com/cocomhub/sproxy/issues/1515)) ([50f901e](https://github.com/cocomhub/sproxy/commit/50f901e4991aa5bcf90ab507001177a3a2ef5e58))
* **ui:** 补齐两处后端字段消费缺口（事项时间线 + v2 配额视图） ([#1510](https://github.com/cocomhub/sproxy/issues/1510)) ([b080af8](https://github.com/cocomhub/sproxy/commit/b080af82a408979a4c734c3722fd704b26417a9f))
* **ui:** 配额视图展示等待队列（后端一直返回、v2 整块丢弃） ([#1575](https://github.com/cocomhub/sproxy/issues/1575)) ([2ccffa4](https://github.com/cocomhub/sproxy/commit/2ccffa4fbcc44970928b9a543838ca318dcacdc5))
* **volume:** 新增 metastore——volume 层通用 meta 读写（基于 FS 原语）([#1559](https://github.com/cocomhub/sproxy/issues/1559)) ([1f17105](https://github.com/cocomhub/sproxy/commit/1f17105b194222f31e0798bb1d93c5badbf05d3d))
* **webui:** Hub 节点踢出（仅 admin + 二次确认） ([#1264](https://github.com/cocomhub/sproxy/issues/1264)) ([a5d932a](https://github.com/cocomhub/sproxy/commit/a5d932af130f6d6c8de3b79a1f50795d403b5019))
* **webui:** TOTP 注册迁入 v2 + 概览卡片与 dedup 竞争修复 ([#1256](https://github.com/cocomhub/sproxy/issues/1256)) ([070ca2c](https://github.com/cocomhub/sproxy/commit/070ca2c6a5fcfcf17b0bd39446f27253e603c69f))
* **webui:** v2 控制台概览、云端任务与待处理事项 ([#1238](https://github.com/cocomhub/sproxy/issues/1238)) ([85acd38](https://github.com/cocomhub/sproxy/commit/85acd381804e6f879ea577e77747ae41c37c323e))
* **webui:** Web UI v2 壳层与文件、传输页 ([#1236](https://github.com/cocomhub/sproxy/issues/1236)) ([8b7ad18](https://github.com/cocomhub/sproxy/commit/8b7ad18c8e71f8ddc80d869ccd92cad56d9baa15))
* **webui:** 上传指定卷与按卷记忆目录 ([#1259](https://github.com/cocomhub/sproxy/issues/1259)) ([cd2ed50](https://github.com/cocomhub/sproxy/commit/cd2ed50c87e0b0d3c75be83fb0d3bedf31eb7b7e))
* **webui:** 事项筛选导出与 Ctrl+A/Delete，parity 表核验 ([#1255](https://github.com/cocomhub/sproxy/issues/1255)) ([3b06505](https://github.com/cocomhub/sproxy/commit/3b065056bfcebbcd63fd2689668a0fe1aa4610b0))
* **webui:** 云任务产物在线预览 ([#1265](https://github.com/cocomhub/sproxy/issues/1265)) ([c2f9999](https://github.com/cocomhub/sproxy/commit/c2f99992aabd86df8b8e94d7c76dfc63f51bfc2d))
* **webui:** 云任务体积区间筛选 ([#1257](https://github.com/cocomhub/sproxy/issues/1257)) ([1795cdd](https://github.com/cocomhub/sproxy/commit/1795cdda71471d622d791008ba5ace70fbfcdae6))
* **webui:** 云任务卷分组、排序分页与深链 ([#1249](https://github.com/cocomhub/sproxy/issues/1249)) ([52f57a4](https://github.com/cocomhub/sproxy/commit/52f57a4cec8fd9d605e8899497f5045422b5f19c))
* **webui:** 云端任务按目标卷分组 + 面板内操作审计流（[#1228](https://github.com/cocomhub/sproxy/issues/1228)） ([570d19d](https://github.com/cocomhub/sproxy/commit/570d19d0a952887cb01d9126fe0f30bb0a13cdd4))
* **webui:** 同步任务载体列 + 权威文档收敛与归档 ([#1260](https://github.com/cocomhub/sproxy/issues/1260)) ([ce1629d](https://github.com/cocomhub/sproxy/commit/ce1629d4766320429ddac55ef7543554b98312d0))
* **webui:** 壳层中英语言切换 ([#1248](https://github.com/cocomhub/sproxy/issues/1248)) ([8e91625](https://github.com/cocomhub/sproxy/commit/8e916257b25139b735ebb2809a0cf0d827dd52e0))
* **webui:** 弹窗/toast 中英词条与建卷表单化 ([#1254](https://github.com/cocomhub/sproxy/issues/1254)) ([802cd57](https://github.com/cocomhub/sproxy/commit/802cd57fab947299bcc7e2c8d29db76815fd02da))
* **webui:** 批量重命名、打包下载与云任务 TSV 导入 ([#1245](https://github.com/cocomhub/sproxy/issues/1245)) ([8ddaf69](https://github.com/cocomhub/sproxy/commit/8ddaf69018a81aeb8f0f56848f8ef7dd230199b0))
* **webui:** 控制台 Mesh 与 Hub 只读视图 ([#1247](https://github.com/cocomhub/sproxy/issues/1247)) ([a4c7af0](https://github.com/cocomhub/sproxy/commit/a4c7af020aea3cbb82510b8b34aaa7d182382b13))
* **webui:** 控制台卷视图与云任务批量操作 ([#1244](https://github.com/cocomhub/sproxy/issues/1244)) ([62e6674](https://github.com/cocomhub/sproxy/commit/62e6674050fcfc5edf3a796f77ab5d595e5fa21d))
* **webui:** 控制台审计查询与运行时配置 ([#1239](https://github.com/cocomhub/sproxy/issues/1239)) ([ef6b9e8](https://github.com/cocomhub/sproxy/commit/ef6b9e85115483c3827dcb887131777795ab29fd))
* **webui:** 控制台通知、巡检与接入分区 ([#1240](https://github.com/cocomhub/sproxy/issues/1240)) ([5be07ee](https://github.com/cocomhub/sproxy/commit/5be07ee4c2bed549b82984c8459085ce1684609a))
* **webui:** 文件检索、卷过滤与回收站（含恢复校验和修复） ([#1243](https://github.com/cocomhub/sproxy/issues/1243)) ([10689c2](https://github.com/cocomhub/sproxy/commit/10689c2196832f1f04f1f9a5b39667f46ec41498))
* **webui:** 旧页 e2e 迁移清单 + 任务完整性徽标与事项立即扫描 ([#1258](https://github.com/cocomhub/sproxy/issues/1258)) ([577348a](https://github.com/cocomhub/sproxy/commit/577348a31e3395e7462b56bcf5ffb8e8822286c7))
* **webui:** 未完成上传跨刷新续传 ([#1253](https://github.com/cocomhub/sproxy/issues/1253)) ([fd2027e](https://github.com/cocomhub/sproxy/commit/fd2027e558e6c5fec3fc34f20f50ec61eb03c947))
* **webui:** 用户卷与 Secret 卷创建删除 ([#1251](https://github.com/cocomhub/sproxy/issues/1251)) ([3e26a87](https://github.com/cocomhub/sproxy/commit/3e26a87c4ef0f791691cd54a2ae221588edb3d50))
* **webui:** 表头与空态文案中英切换 ([#1250](https://github.com/cocomhub/sproxy/issues/1250)) ([9f68fa6](https://github.com/cocomhub/sproxy/commit/9f68fa62a7433118d0765e0a42c2ef9d3296ed0e))
* **webui:** 连接设置、TOTP 登录与概览趋势 ([#1246](https://github.com/cocomhub/sproxy/issues/1246)) ([16a7d27](https://github.com/cocomhub/sproxy/commit/16a7d27fd9dbc15d8718d88faaf5a74c59076c21))
* **webui:** 链式下载（组编排 + 全有归档）与失败事项动作 ([#1263](https://github.com/cocomhub/sproxy/issues/1263)) ([934977c](https://github.com/cocomhub/sproxy/commit/934977c07880410cda82e47af613561fe4185f3f))
* **webui:** 键盘导航、命令面板与可访问性 ([#1241](https://github.com/cocomhub/sproxy/issues/1241)) ([17ee6f4](https://github.com/cocomhub/sproxy/commit/17ee6f47dfe01b7a3700f0a0371620070035603c))


### Fixed

* **a11y:** 7 个模态没有焦点陷阱 + trap 用容器级监听（Tab 逃出模态） ([#1525](https://github.com/cocomhub/sproxy/issues/1525)) ([e78babc](https://github.com/cocomhub/sproxy/commit/e78babc02376f1181bcf82fe0a0c77294f033b9f))
* **a11y:** 三个浮层的遮罩从未显示、设置关闭后焦点留在已隐藏元素 ([#1596](https://github.com/cocomhub/sproxy/issues/1596)) ([49d3cb7](https://github.com/cocomhub/sproxy/commit/49d3cb7a482362b007a43f86f37ffcc97ceb9b4f))
* **a11y:** 两处文本对比度差一点不合格（WCAG AA）+ 对比度门禁 ([#1534](https://github.com/cocomhub/sproxy/issues/1534)) ([1bbbea4](https://github.com/cocomhub/sproxy/commit/1bbbea4bca06ba65f99848a7dccc8190c2294ccf))
* **a11y:** 表单校验错误无法被读屏关联（裸 role=status + 无 aria-invalid） ([#1555](https://github.com/cocomhub/sproxy/issues/1555)) ([7b94f81](https://github.com/cocomhub/sproxy/commit/7b94f81a44fcc7ff8d7030366e2ce100bde17850))
* **api:** 外部后端不可达被当成「空目录 / 500 保存失败 / 404 文件不存在」 ([#1625](https://github.com/cocomhub/sproxy/issues/1625)) ([6b1ac56](https://github.com/cocomhub/sproxy/commit/6b1ac562a6b8ea6524d2db006e585e8f2be2be76))
* **api:** 空实例上 6 个列表端点仍返回 null（部署实测）+ 集合契约门禁 ([#1602](https://github.com/cocomhub/sproxy/issues/1602)) ([d1ee42a](https://github.com/cocomhub/sproxy/commit/d1ee42afc9fb5b938b8bd444ebe8953ef3661046))
* **api:** 空集合序列化成 null（真实部署发现）+ 三个对话框的模态契约 ([#1599](https://github.com/cocomhub/sproxy/issues/1599)) ([1bc667c](https://github.com/cocomhub/sproxy/commit/1bc667cc2282c73fede15bdd34af8da79262060e))
* **api:** 面向用户的错误文案是英文开发者短语 + 状态码靠文案子串匹配 ([#1628](https://github.com/cocomhub/sproxy/issues/1628)) ([f7f5028](https://github.com/cocomhub/sproxy/commit/f7f5028d192420cdcd353e01afea18bb672f4dd4))
* **baidupcs:** DeferVerify 真正生效 + R68 函数级门禁（防 meta 上传能力再分叉）([#1622](https://github.com/cocomhub/sproxy/issues/1622)) ([bc839f7](https://github.com/cocomhub/sproxy/commit/bc839f7a16c93b46dbdcffbef11cc308af922549))
* **baidupcs:** 精确判定 md5 不可靠——「(截图请打码)」不算，只有「(可能不正确)」才算（[#1449](https://github.com/cocomhub/sproxy/issues/1449)） ([663f2bd](https://github.com/cocomhub/sproxy/commit/663f2bd2d8b068386094de9b3e029b8b1dc66eba))
* **baidupcs:** 路径穿越校验先于归一（`..` 曾能绕过并指向网盘前缀根） ([#1569](https://github.com/cocomhub/sproxy/issues/1569)) ([c9cdca3](https://github.com/cocomhub/sproxy/commit/c9cdca35f50e53efa29b0ceb72816e383cc4879e))
* **build:** 去掉非法泛型方法 + gofmt 绑定同工具链（修 make build 解析失败）（[#1230](https://github.com/cocomhub/sproxy/issues/1230)） ([657d3c3](https://github.com/cocomhub/sproxy/commit/657d3c3139a98d4fa3e0c99ec917a633b0a8d91d))
* **cache-cli:** 分页越界被说成「没有缓存条目」([#1620](https://github.com/cocomhub/sproxy/issues/1620)) ([190e21c](https://github.com/cocomhub/sproxy/commit/190e21ccc773c0df00d1bbadf09423baf387d7ed))
* **cache,trusted:** 缓存与可信卷 metadata 链路修复（local_only 覆盖/非合成 Stat/陈旧 sidecar/sidecar 往返）（[#1362](https://github.com/cocomhub/sproxy/issues/1362)） ([d8d1520](https://github.com/cocomhub/sproxy/commit/d8d1520f7bbd988408f53442840949472ae41a24))
* **cache,ui:** 缓存改回按原始文件聚合 + 网格状态色用主题 token + v2 云任务详情补阶段条（[#1421](https://github.com/cocomhub/sproxy/issues/1421)） ([350b956](https://github.com/cocomhub/sproxy/commit/350b956ea4afad0eba2a6e1bd63c013222adc310))
* **cache:** 「已缓存区间」只报实际填充字节，与「未缓存区间」严格互补（[#1512](https://github.com/cocomhub/sproxy/issues/1512)） ([8abd64d](https://github.com/cocomhub/sproxy/commit/8abd64ddabdda0eb33f5651f21e7b1f5dddca3e9))
* **cache:** fs-stat 排除盘根内部文件（锁文件曾让 orphan 恒假阳性）（[#1594](https://github.com/cocomhub/sproxy/issues/1594)） ([e5104d1](https://github.com/cocomhub/sproxy/commit/e5104d1c8649eb284f934edb50453fecb42413c3))
* **cache:** UI 创建的缓存池重启后消失（覆盖文件写了但启动从不加载）([#1611](https://github.com/cocomhub/sproxy/issues/1611)) ([79dafca](https://github.com/cocomhub/sproxy/commit/79dafca62703fc8e0cf042d45a6ff61751317830))
* **cache:** 区间读越出「远端 Stat 大小」时 fail-open 直读（生产实测 P0）（[#1365](https://github.com/cocomhub/sproxy/issues/1365)） ([70c49d3](https://github.com/cocomhub/sproxy/commit/70c49d333b133b82b7f14a072bbc8c71b799a7b1))
* **cache:** 已缓存区间改由服务端给出权威逻辑区间（[#1514](https://github.com/cocomhub/sproxy/issues/1514)） ([cde4cde](https://github.com/cocomhub/sproxy/commit/cde4cded4bbe32057858989b02ea8e3eac399146))
* **cache:** 无解析器卷的窗口条目按窗口位点推文件大小（[#1529](https://github.com/cocomhub/sproxy/issues/1529)） ([2675ed2](https://github.com/cocomhub/sproxy/commit/2675ed2cbfd6441a51022f899fb2ee37276f4c54))
* **cache:** 核对不得一轮删条目（两轮佐证）+ 空条目按不可判定（[#1374](https://github.com/cocomhub/sproxy/issues/1374)） ([0816b7c](https://github.com/cocomhub/sproxy/commit/0816b7ce5a031497ba4a2d83716d27bbd4398257))
* **cache:** 核对陈旧判定也需两轮佐证 + 修核对路径 pin map 数据竞争（[#1378](https://github.com/cocomhub/sproxy/issues/1378)） ([ed271f3](https://github.com/cocomhub/sproxy/commit/ed271f32b98dda5cb1967777693691af195f61b2))
* **cache:** 池恢复结论只落 stdout（logging.file 里查不到）([#1624](https://github.com/cocomhub/sproxy/issues/1624)) ([cafe76d](https://github.com/cocomhub/sproxy/commit/cafe76d752926d01808a9e343c47bb905e713252))
* **cache:** 空目录泄漏 + 状态更名 awaiting_upload + clean 条目可淘汰（[#1572](https://github.com/cocomhub/sproxy/issues/1572)） ([4edfa92](https://github.com/cocomhub/sproxy/commit/4edfa9230efea5628c7eb2b48f7f5c0239103cbe))
* **cache:** 窗口放大短读降级为精确区间回源（[#1500](https://github.com/cocomhub/sproxy/issues/1500)） ([930ecbf](https://github.com/cocomhub/sproxy/commit/930ecbf49ecdd722bf6d522677d64c262c752cf7))
* **cache:** 缓存失效必须映射键空间（否则「已失效」但重试仍读坏数据） ([#1574](https://github.com/cocomhub/sproxy/issues/1574)) ([ad9b828](https://github.com/cocomhub/sproxy/commit/ad9b8285eefdc8f20b4ad683b1f5cfca4be9b87c))
* **cache:** 聚合列表的 cached_bytes 改按并集计算（与网格同口径）（[#1521](https://github.com/cocomhub/sproxy/issues/1521)） ([1c06e49](https://github.com/cocomhub/sproxy/commit/1c06e497166bb537f4ef5117113586a59740368e))
* **cache:** 远端 Stat 不可靠时 fail-open 直读（生产实测：secretdata 段读被打断）（[#1367](https://github.com/cocomhub/sproxy/issues/1367)） ([f0d7b7d](https://github.com/cocomhub/sproxy/commit/f0d7b7d7b99933fbdbd3e7aa61ecbda2b8c7c1ab))
* **cache:** 非法 state 过滤值静默返回 0 条（与「真没有」同形）([#1619](https://github.com/cocomhub/sproxy/issues/1619)) ([2815baf](https://github.com/cocomhub/sproxy/commit/2815bafc562f70cdc09478c5aad38a68515cf33b))
* **cipherstream:** 明文偏移等于总长时应定位成功（加密卷 Range bytes=N- 此前 500）([#1519](https://github.com/cocomhub/sproxy/issues/1519)) ([2cfc983](https://github.com/cocomhub/sproxy/commit/2cfc983bbbf77e10d0487a2515180017f464051d))
* **ci:** 构建缓存的 save 移到测试步骤之后（此前存的是「刚恢复的旧缓存」） ([#1600](https://github.com/cocomhub/sproxy/issues/1600)) ([b062c82](https://github.com/cocomhub/sproxy/commit/b062c82ab9f15ec9abbf16c602b9c95fe4af642c))
* **client,ci,docs:** 上传冲突可操作指引 + nightly 幂等重传验收 + pikpak 性能修复审查 ([#1345](https://github.com/cocomhub/sproxy/issues/1345)) ([8963557](https://github.com/cocomhub/sproxy/commit/8963557228ef9e2fd093f0d1bd861a723204f313))
* **client,ui,ci:** 修复覆盖上传静默成功(P1) + v2 去原生弹窗 + 模态层级 + nightly 覆盖写验收 ([#1344](https://github.com/cocomhub/sproxy/issues/1344)) ([2220a3a](https://github.com/cocomhub/sproxy/commit/2220a3aa1f742975fd272d17962d0f34730c5949))
* **client:** UpdateStorageConfig 改调 PUT /api/config（原端点已删除，恒 404）([#1453](https://github.com/cocomhub/sproxy/issues/1453)) ([68f1a84](https://github.com/cocomhub/sproxy/commit/68f1a84f0076c7937f0951e9667849ee8332a010))
* **client:** 分块下载改原子提交（.part → 校验 → rename），消除「中间态冒充成品」 ([#1539](https://github.com/cocomhub/sproxy/issues/1539)) ([a60e174](https://github.com/cocomhub/sproxy/commit/a60e174dd38a3005f9c79754e898132208ab286a))
* **client:** 单流下载（含续传）也改原子提交，覆盖失败不再毁旧文件 ([#1543](https://github.com/cocomhub/sproxy/issues/1543)) ([ec7c2ef](https://github.com/cocomhub/sproxy/commit/ec7c2ef463a0cd670fdd258b6c584c99115454a7))
* **cloud,archcheck:** findByURL 快照深拷贝(同族第三次) + R62 门禁 ([#1350](https://github.com/cocomhub/sproxy/issues/1350)) ([16146af](https://github.com/cocomhub/sproxy/commit/16146af760452a3db8a0cb7cac40b752cb69fc18))
* **cloud:** batch 增加 --transfer-volume（缺卷的 TransferSpec 服务端会判无效）（[#1234](https://github.com/cocomhub/sproxy/issues/1234)） ([7074691](https://github.com/cocomhub/sproxy/commit/707469196af53c60ecbfe1608693764f77c15fa3))
* **cloud:** resume 回滚恢复完整任务状态（产物标记/分块/完整性）（[#1324](https://github.com/cocomhub/sproxy/issues/1324)） ([7e7c7a0](https://github.com/cocomhub/sproxy/commit/7e7c7a0448a672d0b96bf32681585896dc269780))
* **cloudtasks:** 归档落盘改原子提交（.part → rename），SIGKILL 不再留不完整归档 ([#1547](https://github.com/cocomhub/sproxy/issues/1547)) ([29b9bdd](https://github.com/cocomhub/sproxy/commit/29b9bdd1225832ed999f2f79a390437a966b46b1))
* **cloud:** 任务快照深拷贝（消除 marshal 与下载期改写的 DATA RACE）（[#1327](https://github.com/cocomhub/sproxy/issues/1327)） ([3e8cd8f](https://github.com/cocomhub/sproxy/commit/3e8cd8fbdcfa0babef1534758c2a73a107f0641d))
* **cloud:** 取消任务保留期改用 TaskTTL（24h），避免断点长期占配额（[#1313](https://github.com/cocomhub/sproxy/issues/1313)） ([f215b62](https://github.com/cocomhub/sproxy/commit/f215b62e0dfcd40839f0328e0f66d66ddada3179))
* **cloud:** 复活任务清空上一轮分块状态（避免陈旧块矩阵）（[#1314](https://github.com/cocomhub/sproxy/issues/1314)） ([b6dcfed](https://github.com/cocomhub/sproxy/commit/b6dcfedf097c6f37c58972440f652f5a9d479276))
* **cloud:** 失败任务默认保留期回到 7d（服务端配置曾用 1h，覆盖了 pkg/cloud 的 7d 回落）（[#1381](https://github.com/cocomhub/sproxy/issues/1381)） ([7b35db3](https://github.com/cocomhub/sproxy/commit/7b35db3f0ea7920a91f645662ae5845cd8ebb3e5))
* **cloud:** 失败按阶段处置产物（下载失败清理残留）+ 重试进度不再归零（[#1261](https://github.com/cocomhub/sproxy/issues/1261)） ([3385fb0](https://github.com/cocomhub/sproxy/commit/3385fb0cc33961f3398b2d74657a4b250551cd5f))
* **cloud:** 失败断点处置按磁盘真实情况 + 诚实提示（含账本归还）（[#1318](https://github.com/cocomhub/sproxy/issues/1318)） ([6df5899](https://github.com/cocomhub/sproxy/commit/6df58993725c2fe47a8246cc9258646707122d4e))
* **cloud:** 失败诊断变更落盘 + 日志脱敏覆盖单段 token（[#1321](https://github.com/cocomhub/sproxy/issues/1321)） ([bffcbeb](https://github.com/cocomhub/sproxy/commit/bffcbebc86b632624a5ea3e2c2922c1622f09b07))
* **cloud:** 快照路径补齐（snapshotTask 深拷贝 + 提交响应返回快照）（[#1329](https://github.com/cocomhub/sproxy/issues/1329)） ([9e47b7e](https://github.com/cocomhub/sproxy/commit/9e47b7e53a286762cc006d90581ddd39654fac63))
* **cloud:** 批量提交端点透传期望校验/备选源（[#1232](https://github.com/cocomhub/sproxy/issues/1232)） ([3c2bdb5](https://github.com/cocomhub/sproxy/commit/3c2bdb539aa290628ccdc4d36270656faa993817))
* **cloud:** 新增 target_unavailable 分类（目标卷未装配应可重试）（[#1233](https://github.com/cocomhub/sproxy/issues/1233)） ([a2db6b0](https://github.com/cocomhub/sproxy/commit/a2db6b03bd1d11e91b2e89f68e9552b4bf63c468))
* **cloud:** 日志 checksum 越界 panic + 自动清理失败未落盘（[#1335](https://github.com/cocomhub/sproxy/issues/1335)） ([93c7924](https://github.com/cocomhub/sproxy/commit/93c7924159e54d408415323f3ec77e1d71d65b85))
* **cloud:** 日志脱敏（任务 URL 中的分享 token / 签名 query 不再落盘）（[#1300](https://github.com/cocomhub/sproxy/issues/1300)） ([fa01fb2](https://github.com/cocomhub/sproxy/commit/fa01fb284eb043971cc5522946abb777f2fe1268))
* **cloud:** 期望校验 fail-closed + 链式路径透传（修「错误期望值仍 completed」）（[#1231](https://github.com/cocomhub/sproxy/issues/1231)） ([eadc080](https://github.com/cocomhub/sproxy/commit/eadc0803a652b03be458eadef2b9d1e3597d9613))
* **cloud:** 瞬态失败保留断点（续传真正有效）+ 复用需同文件名（[#1286](https://github.com/cocomhub/sproxy/issues/1286)） ([51f5cec](https://github.com/cocomhub/sproxy/commit/51f5cec16316c6a6db46cd2a2383f6770d13b18d))
* **cloud:** 组快照深拷贝 TaskIDs（消除 marshal 与组状态改写的 DATA RACE）（[#1331](https://github.com/cocomhub/sproxy/issues/1331)） ([babac65](https://github.com/cocomhub/sproxy/commit/babac65d7eff9ad6a4167489a16679c70db2b787))
* **cloud:** 转存路径创建期校验（非法路径 400，不再等到转存阶段失败）（[#1295](https://github.com/cocomhub/sproxy/issues/1295)） ([bbee1bd](https://github.com/cocomhub/sproxy/commit/bbee1bdd22a61a424b68d7e48b0ba357f82dea90))
* **cloud:** 配额类失败归类为 disk_full（UI 显示空间不足、按人工处置）（[#1298](https://github.com/cocomhub/sproxy/issues/1298)） ([ee3d314](https://github.com/cocomhub/sproxy/commit/ee3d31428b15d1cb8d9688c3879128d7c50a1690))
* **config:** 4 个死配置——3 项接线（漏实现）+ 1 项删除（无效内容） ([#1487](https://github.com/cocomhub/sproxy/issues/1487)) ([ae3fdcd](https://github.com/cocomhub/sproxy/commit/ae3fdcd78c351d755ae0f328bbd22c629e0448d3))
* **data:** 下载 Sync 失败被忽略（未落盘文件被提升为最终文件）+ R68 门禁 ([#1557](https://github.com/cocomhub/sproxy/issues/1557)) ([bacd407](https://github.com/cocomhub/sproxy/commit/bacd407b9ec02de3ef94712f74b232448f7ad1aa))
* **dedup,baidupcs:** 外部卷扫描用卷键空间 + 存量 md5 修复只碰 sproxy blob ([#1566](https://github.com/cocomhub/sproxy/issues/1566)) ([a631dcd](https://github.com/cocomhub/sproxy/commit/a631dcdf2651d3840dc4c5917f7fd6ae9ec89eb9))
* **files:** ExternalStat 兜底必须剥 user/ 前缀（否则恒不命中）([#1597](https://github.com/cocomhub/sproxy/issues/1597)) ([8b1caf5](https://github.com/cocomhub/sproxy/commit/8b1caf576578e3a26430684aa494f696a31ca5c7))
* **files:** 写后校验补 md5/block_list + 修 sink 不暴露 FS（校验此前整体空转） ([#1592](https://github.com/cocomhub/sproxy/issues/1592)) ([040f458](https://github.com/cocomhub/sproxy/commit/040f4587c52fec5768ca2332fada8315f88433f3))
* **files:** 原生 meta 打标必须用卷内完整路径（含 owner 前缀）([#1610](https://github.com/cocomhub/sproxy/issues/1610)) ([fedba3d](https://github.com/cocomhub/sproxy/commit/fedba3d73dfb6f398d0c7687cdc8253bd7bbe9a7))
* **files:** 回收站永久删除时清理用户标签 ([#1509](https://github.com/cocomhub/sproxy/issues/1509)) ([ac4ca71](https://github.com/cocomhub/sproxy/commit/ac4ca71a14a5058c7df9872038964956520d053e))
* **files:** 块写关闭应用客户端 mtime ([#1334](https://github.com/cocomhub/sproxy/issues/1334)) ([0fed6d3](https://github.com/cocomhub/sproxy/commit/0fed6d3ca7ecd55001b96acb9da965e223043bd9))
* **files:** 打标卷解析与索引解耦（修复 tags 不落卷原生 meta）([#1607](https://github.com/cocomhub/sproxy/issues/1607)) ([287aab6](https://github.com/cocomhub/sproxy/commit/287aab625325aa9a052d9464424b26be803d904d))
* **files:** 打标的存在性探测对外部卷加直连兜底（索引滞后导致 404）([#1595](https://github.com/cocomhub/sproxy/issues/1595)) ([18ed1d6](https://github.com/cocomhub/sproxy/commit/18ed1d62298e7a995f08e1632219b27f171150df))
* **files:** 批量删除支持软删（与单条一致）+ 修复 R58 CRLF 失效 ([#1281](https://github.com/cocomhub/sproxy/issues/1281)) ([9cb0291](https://github.com/cocomhub/sproxy/commit/9cb029124aa99bba463897cd8088ae6ed37c4a6c))
* **files:** 改名时迁移版本目录（改名后历史版本查不到）([#1485](https://github.com/cocomhub/sproxy/issues/1485)) ([1cd962b](https://github.com/cocomhub/sproxy/commit/1cd962bd7fadd1e3316ca677961e6fcf10b8e944))
* **files:** 改名时迁移用户标签（标签按 rel 哈希存储，此前改名即丢）([#1489](https://github.com/cocomhub/sproxy/issues/1489)) ([f93159f](https://github.com/cocomhub/sproxy/commit/f93159f53793246f2d58af7638d868c0f3e07919))
* **files:** 本地卷 meta 记录客户端 mtime ([#1330](https://github.com/cocomhub/sproxy/issues/1330)) ([b6f0db2](https://github.com/cocomhub/sproxy/commit/b6f0db2088f8f195d6ad138ed0e6183c94ce1f7c))
* **files:** 硬删清理用户标签 + R65 扩展为衍生数据完整生命周期语义 ([#1499](https://github.com/cocomhub/sproxy/issues/1499)) ([7e5b879](https://github.com/cocomhub/sproxy/commit/7e5b87909291d0b815e6ce7fcb54625b40a37b6b))
* **files:** 读标签不做存在性校验（外部卷索引滞后导致 404）([#1593](https://github.com/cocomhub/sproxy/issues/1593)) ([72b3af9](https://github.com/cocomhub/sproxy/commit/72b3af9c804ecc02fc913702db77dc00d19f1f11))
* **files:** 远端卷搜索恢复默认开启 + 改为有界并行（多卷延迟 ≈1/N）([#1475](https://github.com/cocomhub/sproxy/issues/1475)) ([9e1a537](https://github.com/cocomhub/sproxy/commit/9e1a53752e3ab30951cce404ed6ca4671460da31))
* **i18n:** 无数字的拼接文案永远不翻译（上传 toast / 云端任务动作按钮） ([#1581](https://github.com/cocomhub/sproxy/issues/1581)) ([2741646](https://github.com/cocomhub/sproxy/commit/2741646ee14c8d11a9b86f226c82fd2180a1e878))
* **issues:** 按 kind 轮转 + 单 tick 预算，修复慢 kind 饿死其他 kind ([#1503](https://github.com/cocomhub/sproxy/issues/1503)) ([5c405ec](https://github.com/cocomhub/sproxy/commit/5c405ecde3e6d8d248cf5aa5e4c625d263b1b715))
* **issues:** 补齐事项域三处未接线（概览卡片恒 0 / 变更无审计 / 路由未受 R38 校验）([#1459](https://github.com/cocomhub/sproxy/issues/1459)) ([6f73557](https://github.com/cocomhub/sproxy/commit/6f73557c704ce4e16779176ef93412228e6bf155))
* **logging:** 旧 log_level/log_format 仍存在时打印迁移告警 ([#1417](https://github.com/cocomhub/sproxy/issues/1417)) ([7a65dee](https://github.com/cocomhub/sproxy/commit/7a65deedb9220938b70fb95dfddd94c167d9adb7))
* **meta:** HTTP 外部卷写面透传 meta_extra ([#1288](https://github.com/cocomhub/sproxy/issues/1288)) ([5a3031a](https://github.com/cocomhub/sproxy/commit/5a3031a8074ab879b2472cc09afeb368853ccf18))
* **meta:** 外部卷 meta 更新能力与 stat 时间一致 ([#1292](https://github.com/cocomhub/sproxy/issues/1292)) ([9660c7c](https://github.com/cocomhub/sproxy/commit/9660c7c58c998a16fc9083dd6f0574b52189866f))
* **meta:** 统一外部卷 meta_extra 与 mtime ([#1285](https://github.com/cocomhub/sproxy/issues/1285)) ([fc4e9c0](https://github.com/cocomhub/sproxy/commit/fc4e9c057b9f20c209d68f6b49d416fc99b23d64))
* **pikpak:** GCID 失配时清理续传状态并从零重下（[#1252](https://github.com/cocomhub/sproxy/issues/1252)） ([084eb9c](https://github.com/cocomhub/sproxy/commit/084eb9c77aa551a1c86196d6b273b66424458c93))
* **pikpak:** manifest 原子写（tmp+rename）+ 损坏归档留证（[#1346](https://github.com/cocomhub/sproxy/issues/1346)） ([ab55ef5](https://github.com/cocomhub/sproxy/commit/ab55ef5ed817aed1f21eef7078d39c52e34776aa))
* **pikpak:** WAL 分块几何不一致拒绝合并 + 真实文件 WAL 续传端到端用例（[#1355](https://github.com/cocomhub/sproxy/issues/1355)） ([aa2c426](https://github.com/cocomhub/sproxy/commit/aa2c426a0ad49012747345675bfc0edfce756439))
* **pikpak:** WAL 持续失败时降级为节流写（兜底不能退化成 O(n²)）([#1356](https://github.com/cocomhub/sproxy/issues/1356)) ([b75f507](https://github.com/cocomhub/sproxy/commit/b75f507e8967be9afa92aa46a106dc57d409c959))
* **pikpak:** 转存副本释放加退避重试（修「副本漏删占满账号空间」）（[#1262](https://github.com/cocomhub/sproxy/issues/1262)） ([eee0d56](https://github.com/cocomhub/sproxy/commit/eee0d56183d14f855c7408eff30b36c5c63dca99))
* **progressgrid:** 覆盖率改按区间并集计算（重叠不再虚高，可超 100%）（[#1516](https://github.com/cocomhub/sproxy/issues/1516)） ([444d104](https://github.com/cocomhub/sproxy/commit/444d104a46d58cd8082e78ddfa0cf9a4e16f72de))
* **quota:** /api/quota 的 kind 把 uint8 枚举当字节串（JSON 里是控制字符） ([#1573](https://github.com/cocomhub/sproxy/issues/1573)) ([3dcc9bc](https://github.com/cocomhub/sproxy/commit/3dcc9bc0d2006d39dc1741f0f8e448114801137e))
* **release:** Chart 版本改用 generic extra-file，避免发布 PR 抹掉 SPDX 头（[#1608](https://github.com/cocomhub/sproxy/issues/1608)） ([f919c4f](https://github.com/cocomhub/sproxy/commit/f919c4f01992c9396a2084e0dbf233f20aaea406))
* **scheduler,baidupcs:** 上传后 md5 未权威不再静默通过——调度器补启动 + 登记待复查自动收敛（[#1412](https://github.com/cocomhub/sproxy/issues/1412)） ([7d91e12](https://github.com/cocomhub/sproxy/commit/7d91e12b394a71b398dd0f23ff1736fc3652882e))
* **sclient:** --access-key 只给 AK 时 secret 回落配置 ([#1315](https://github.com/cocomhub/sproxy/issues/1315)) ([494f406](https://github.com/cocomhub/sproxy/commit/494f406734979c25fb7f8449874f3b952ba79b65))
* **sclient:** `ls --subdir <dir>` 此前被完全忽略（flag 定义但从未读取）([#1533](https://github.com/cocomhub/sproxy/issues/1533)) ([af28aa4](https://github.com/cocomhub/sproxy/commit/af28aa4bfd47b5449d0866c464f422b8bcf0e983))
* **sclient:** upload-direct 配置 server 时不切隧道 ([#1322](https://github.com/cocomhub/sproxy/issues/1322)) ([58f6bec](https://github.com/cocomhub/sproxy/commit/58f6becf6ee9aa9cb2db6f7e2fc0614148e4b393))
* **sclient:** 显式 server/AK flag 走直连并支持 access-key-id ([#1305](https://github.com/cocomhub/sproxy/issues/1305)) ([6c41138](https://github.com/cocomhub/sproxy/commit/6c4113861ecede84b97972e974ee22425f233a10))
* **secretdata,issues,sync:** 待复核事项真正收敛——长窗口 + 目标消失 resolve + 仍不可见不计失败（[#1424](https://github.com/cocomhub/sproxy/issues/1424)） ([ace73c5](https://github.com/cocomhub/sproxy/commit/ace73c528634b48ebf574a37c1741cc7139db6ca))
* **secretdata,ui:** 审查跟进——基线可见/重载三态与包装器透传/窗口就绪判据/卡片并发重放（[#1325](https://github.com/cocomhub/sproxy/issues/1325)） ([0d88f93](https://github.com/cocomhub/sproxy/commit/0d88f9365d3206ad79e13d496cded0c4fa100e1f))
* **secretdata:** 「卷 meta 不可解密」告警必须带卷名 + 内部凭据存储给出稳定卷名 ([#1627](https://github.com/cocomhub/sproxy/issues/1627)) ([c229b18](https://github.com/cocomhub/sproxy/commit/c229b18082fb85506357a38d0373a113235fb216))
* **secretdata:** blob 解析改为自底向上匹配容器前缀（生产 5/6 条未解析）（[#1428](https://github.com/cocomhub/sproxy/issues/1428)） ([a28ebd3](https://github.com/cocomhub/sproxy/commit/a28ebd3ad03996b7b4e3a62875d90c64f9f6978c))
* **secretdata:** staging 窗口解密失败必须回源（此前把空数据当成功） ([#1571](https://github.com/cocomhub/sproxy/issues/1571)) ([40dc55e](https://github.com/cocomhub/sproxy/commit/40dc55ec173076bae7194c6ae7f66ae8624d7bc6))
* **secretdata:** 分块规则生产高可用补强（配置早失败/多实例收敛/生效来源回显）([#1320](https://github.com/cocomhub/sproxy/issues/1320)) ([54103fc](https://github.com/cocomhub/sproxy/commit/54103fcba226d6a324430b8ce80c1cfb66ce79ae))
* **secretdata:** 容器 dir meta 改走暂存上传（收敛掉最后一处 meta 直传点）([#1626](https://github.com/cocomhub/sproxy/issues/1626)) ([90eb287](https://github.com/cocomhub/sproxy/commit/90eb287be4e8e59f72e6d850d8a6b7ca507449dc))
* **secretdata:** 打标 meta 上传走暂存+DeferVerify（并加 R68 门禁防再分叉）([#1615](https://github.com/cocomhub/sproxy/issues/1615)) ([def4bd4](https://github.com/cocomhub/sproxy/commit/def4bd489debd33cb7ff5005a62064ff336525d6))
* **secretdata:** 窗口缓存命中后不再双重解密（修 CI 偶发「blocklet 段越出合并区间」） ([#1306](https://github.com/cocomhub/sproxy/issues/1306)) ([db46d2b](https://github.com/cocomhub/sproxy/commit/db46d2b0461100ad342888958ef663eeaec65853))
* **secretdata:** 重校验改强校验三档（md5 必须一致，绝不放宽成只看大小） ([#1520](https://github.com/cocomhub/sproxy/issues/1520)) ([f05385f](https://github.com/cocomhub/sproxy/commit/f05385f7abe32bb9e2c5731e5db262a8d234e9b4))
* **server,files:** 修外部卷 AD-4 查重完全失效 + force 复制被拦死 ([#1445](https://github.com/cocomhub/sproxy/issues/1445)) ([ac490d8](https://github.com/cocomhub/sproxy/commit/ac490d821fee72a1362ee7df6fbcdca122febc0e))
* **server:** meta tmp 清扫节流状态改为可注入，消除并行用例竞态 flake ([#1447](https://github.com/cocomhub/sproxy/issues/1447)) ([2886536](https://github.com/cocomhub/sproxy/commit/28865362138d63c0391d7323869e02f34abd3c6d))
* **share:** 分享缩略图/水印从未生效（文档声称但实现缺失） ([#1276](https://github.com/cocomhub/sproxy/issues/1276)) ([422ed31](https://github.com/cocomhub/sproxy/commit/422ed31c91c5b4de201bad28e251c7ac18e8f899))
* **sproxy:** 待复核执行器沿装饰链下探——修 291 条 blob_pending_verify 永不收敛（[#1418](https://github.com/cocomhub/sproxy/issues/1418)） ([9787ce1](https://github.com/cocomhub/sproxy/commit/9787ce1d96f0db19529b2923f8020a5aaf4a6261))
* **syncmgr,archcheck:** 同族快照浅拷贝再犯 + R62 泛化门禁 ([#1351](https://github.com/cocomhub/sproxy/issues/1351)) ([261a641](https://github.com/cocomhub/sproxy/commit/261a641b252fc8d1b1f128abc748aeeff7ed0704))
* **sync:** 键空间装饰器补齐 key 映射，修复 254 条 pending_verify 永不收敛 ([#1513](https://github.com/cocomhub/sproxy/issues/1513)) ([3e81b28](https://github.com/cocomhub/sproxy/commit/3e81b283ef148b89856438b740357d91b01e6850))
* **test:** e2e 端口分配进程内去重（消除 bind 冲突 flake）([#1508](https://github.com/cocomhub/sproxy/issues/1508)) ([e06d767](https://github.com/cocomhub/sproxy/commit/e06d767045f48c4a27228441b31c492064cf66cc))
* **test:** 修 dir-meta 每跑必 SKIP + cloud 裸 10s 窗口（R63 收紧到 434）([#1436](https://github.com/cocomhub/sproxy/issues/1436)) ([9401500](https://github.com/cocomhub/sproxy/commit/94015009bc5c7888fa37ea46855a98130ba57b9e))
* **test:** 根治 pkg/cloud 全包 -race 负载型超时 flake（ScaleTimeout）([#1353](https://github.com/cocomhub/sproxy/issues/1353)) ([1750857](https://github.com/cocomhub/sproxy/commit/17508577280e331fe1cef458656f02636c4507c2))
* **test:** 测试夹具释放全部系统资源（os.Root 句柄 + checksum debounce 协程） ([#1312](https://github.com/cocomhub/sproxy/issues/1312)) ([3d7aae6](https://github.com/cocomhub/sproxy/commit/3d7aae64ad93fbce7dd62e6ddc1cef41c9bb3a42))
* **test:** 浏览器缺失不得静默 SKIP（此前整套 UI e2e 假全绿）([#1430](https://github.com/cocomhub/sproxy/issues/1430)) ([e4aafc3](https://github.com/cocomhub/sproxy/commit/e4aafc39c995d3842795a50274e1e82d8fc4515e))
* **tier,files:** 修复两处未接线——warm 阈值被变异残留覆盖、search_remote 配置失效 ([#1452](https://github.com/cocomhub/sproxy/issues/1452)) ([f999277](https://github.com/cocomhub/sproxy/commit/f99927791a5626eab24b5c6de93824aa71f58565))
* **ui,cache:** 池卡片命中率接线（API 早就有 hits/misses，UI 漏传致恒不显示）（[#1442](https://github.com/cocomhub/sproxy/issues/1442)） ([82c6f5f](https://github.com/cocomhub/sproxy/commit/82c6f5fc52c46e0928559547fb9d868002199802))
* **ui,ci,archcheck:** 破坏性动作必须确认 + R60 扩 TenantCache + nightly 修 2 项 P2 ([#1341](https://github.com/cocomhub/sproxy/issues/1341)) ([dfd24c3](https://github.com/cocomhub/sproxy/commit/dfd24c37e1718d73373d1790a088a4e44cdd1a4e))
* **ui:** 「接口不存在」被当成可重试错误（刷新一万次也一样） ([#1613](https://github.com/cocomhub/sproxy/issues/1613)) ([73f4a3b](https://github.com/cocomhub/sproxy/commit/73f4a3bcc6eccdccbf742e0da7f7fd93a772f3c1))
* **ui:** 「更多」菜单 aria-expanded 在宽屏说谎 ([#1476](https://github.com/cocomhub/sproxy/issues/1476)) ([a87b5ad](https://github.com/cocomhub/sproxy/commit/a87b5ade3691e925bfa55764c2e23b882f9a5492))
* **ui:** 「未知」不再显示成 0（数量三态 v2/count.js）+ 修 cache 夹具淘汰 flake ([#1422](https://github.com/cocomhub/sproxy/issues/1422)) ([44df6fd](https://github.com/cocomhub/sproxy/commit/44df6fdfb360a65a40dcdfde0a1fc700d2af95ee))
* **ui:** verify 分区首次进入一片空白 + 全站运行时错误扫描 ([#1553](https://github.com/cocomhub/sproxy/issues/1553)) ([7c1ba22](https://github.com/cocomhub/sproxy/commit/7c1ba222b73ebb6d98d5ff707bfe3eaeaa8e9ae5))
* **ui:** 三个视图的错误别名兜底会伪造「可重试」 + 修 quota 自旋等待 flake ([#1617](https://github.com/cocomhub/sproxy/issues/1617)) ([bdfd875](https://github.com/cocomhub/sproxy/commit/bdfd875d52d28af37eda73f5d4ad1207af7b7392))
* **ui:** 上传失败行接入统一错误映射（入参错误不再给无意义重试）([#1397](https://github.com/cocomhub/sproxy/issues/1397)) ([4e0c9a2](https://github.com/cocomhub/sproxy/commit/4e0c9a2d199832277c755f18835d6a472324c6dd))
* **ui:** 传输页云任务/任务组分页（修静默截断与假筛选计数） ([#1296](https://github.com/cocomhub/sproxy/issues/1296)) ([d441c3d](https://github.com/cocomhub/sproxy/commit/d441c3d156286d10d5ce64c63db345b9c5f4423a))
* **ui:** 修 4 个死类（滚轮穿透/标题无样式）+ CSS 类名门禁 ([#1454](https://github.com/cocomhub/sproxy/issues/1454)) ([9379a9d](https://github.com/cocomhub/sproxy/commit/9379a9d9df3687861b567d5c4128fd165d9cb12e))
* **ui:** 修 hidden 被组件 CSS 压掉的系统缺陷 + 文件页失败可原地重试 ([#1393](https://github.com/cocomhub/sproxy/issues/1393)) ([c863a6f](https://github.com/cocomhub/sproxy/commit/c863a6ffe91d542b804818ff3d2b5e759522603c))
* **ui:** 修「读取失败+暂无数据」假空态（5 视图）+ 输入框可访问名 ([#1420](https://github.com/cocomhub/sproxy/issues/1420)) ([61c2204](https://github.com/cocomhub/sproxy/commit/61c2204f0042d14057c4f79da44446dace68ae8b))
* **ui:** 修复 v2 体验缺陷（游离卡片 / 窄屏无导航 / 假计数 / 过期文案）([#1289](https://github.com/cocomhub/sproxy/issues/1289)) ([964171f](https://github.com/cocomhub/sproxy/commit/964171f9ed8a2bcae0beb530bf08f97f42ba6a7b))
* **ui:** 写失败提示丢掉原因、配额错给「重试」、mkdir 撞文件返回 500 ([#1609](https://github.com/cocomhub/sproxy/issues/1609)) ([a1baad3](https://github.com/cocomhub/sproxy/commit/a1baad3b5e7e91fb601080b38ed86e90b8265a35))
* **ui:** 回收站保留期显示真实值 + 按卷筛选 + 单条彻底删除 ([#1294](https://github.com/cocomhub/sproxy/issues/1294)) ([efebe38](https://github.com/cocomhub/sproxy/commit/efebe384028a954a189f3a78dcdf6dad2f4a34a2))
* **ui:** 属性文案不翻译 + 主题按钮说反话 + 补串行登记缺口 ([#1478](https://github.com/cocomhub/sproxy/issues/1478)) ([8d1e3e6](https://github.com/cocomhub/sproxy/commit/8d1e3e661639d2166ff60b9af8629e012d331b19))
* **ui:** 异步确认纪律推广到全部调用点 + 结构级门禁 ([#1406](https://github.com/cocomhub/sproxy/issues/1406)) ([0f8901f](https://github.com/cocomhub/sproxy/commit/0f8901fbab26c33d5c821830f9c60dbc14dedb2a))
* **ui:** 排序改为本地记忆 + 全部卷禁止上传（单卷自动选中） ([#1301](https://github.com/cocomhub/sproxy/issues/1301)) ([68d9925](https://github.com/cocomhub/sproxy/commit/68d99255a03f0bbcd43bb1c2c4411cd856f7ee24))
* **ui:** 控制台分区读不到数据时无声空白（错误写到别的分区 + 3 处把失败显示成没有） ([#1498](https://github.com/cocomhub/sproxy/issues/1498)) ([9e95f6b](https://github.com/cocomhub/sproxy/commit/9e95f6b6c7d20610b5dde363098b4f5504d210e1))
* **ui:** 服务端错误统一映射为用户语言（能力未启用不再显示成失败）([#1396](https://github.com/cocomhub/sproxy/issues/1396)) ([bf23a85](https://github.com/cocomhub/sproxy/commit/bf23a8578a52805122e8967e8ca4bb6f1719c78a))
* **ui:** 框架样板错误体原样显示给用户 + 巡检报告的空集合 ([#1605](https://github.com/cocomhub/sproxy/issues/1605)) ([3e13f8b](https://github.com/cocomhub/sproxy/commit/3e13f8bed76493a5587fe6453dd475725a960591))
* **ui:** 检查器早发的慢响应覆盖新保存的值（定位并修掉 1/6 的 flake） ([#1544](https://github.com/cocomhub/sproxy/issues/1544)) ([62b9745](https://github.com/cocomhub/sproxy/commit/62b97458006a8d1c68508c9d64385d6327f7ed6e))
* **ui:** 概览把「未知」显示成 0（缺字段一律 || 0，编造确定值） ([#1493](https://github.com/cocomhub/sproxy/issues/1493)) ([10081f6](https://github.com/cocomhub/sproxy/commit/10081f6b18d815af7caab4fb90ebcd2ae21315db))
* **ui:** 概览漏展示服务端一直在返回的 3 组字段（磁盘水位/累计吞吐/统计快照） ([#1507](https://github.com/cocomhub/sproxy/issues/1507)) ([6f33ec8](https://github.com/cocomhub/sproxy/commit/6f33ec889d11449f53a5fca687879dbeb954c473))
* **ui:** 浮层不翻译 + 切语言把真实计数换成静态假数据 ([#1466](https://github.com/cocomhub/sproxy/issues/1466)) ([6fa4902](https://github.com/cocomhub/sproxy/commit/6fa4902c30c5c824f3124c4f388928da63bb8750))
* **ui:** 确认框文案从不翻译（写死中文 + 前缀带变量 + 后开不补扫） ([#1483](https://github.com/cocomhub/sproxy/issues/1483)) ([675d115](https://github.com/cocomhub/sproxy/commit/675d115f063112cbcb294874b43c2f5d4977057a))
* **ui:** 英文模式大体仍是中文（64→470 词条 + 模板匹配 + 可逆切换） ([#1462](https://github.com/cocomhub/sproxy/issues/1462)) ([b9d7c2b](https://github.com/cocomhub/sproxy/commit/b9d7c2b9c50af7fe5020ae95923b3840e8c37e58))
* **ui:** 英文模式改为扫全部元素（漏了 a/p/code/td/summary） ([#1471](https://github.com/cocomhub/sproxy/issues/1471)) ([f79c46b](https://github.com/cocomhub/sproxy/commit/f79c46b8b98de7d2ada4c1a9c0c72edceb848987))
* **ui:** 补齐 4 处破坏性动作确认 + 已中文化错误不再被压掉 ([#1402](https://github.com/cocomhub/sproxy/issues/1402)) ([e723b72](https://github.com/cocomhub/sproxy/commit/e723b726779be4499838af3a4b9b204cae0ccd7b))
* **ui:** 进度条一直没有基础样式（5 视图静默退化）+ unknown 语义 ([#1450](https://github.com/cocomhub/sproxy/issues/1450)) ([13beb4f](https://github.com/cocomhub/sproxy/commit/13beb4f38c5bf28fa7aa070692b26b7f09e898d2))
* **volume,ui:** refresh 职责解耦 + 包装器能力全覆盖 + 审查 nit 收敛（[#1333](https://github.com/cocomhub/sproxy/issues/1333)） ([5aa448c](https://github.com/cocomhub/sproxy/commit/5aa448cc6b05d48827fbf3f70aa159252e2277ac))
* **volumestate:** 目录失效同时清理后代缓存（删/移目录树后子目录返回幽灵条目）([#1477](https://github.com/cocomhub/sproxy/issues/1477)) ([8604f3c](https://github.com/cocomhub/sproxy/commit/8604f3c9a79a886e653faf7988ffe7e4c8f1c4b0))
* **webui:** 搜索结果路径拼接与检查器 meta 污染等审查修复 ([#1266](https://github.com/cocomhub/sproxy/issues/1266)) ([7a0cd65](https://github.com/cocomhub/sproxy/commit/7a0cd65ffca86cc07e0cdc06b040ff8741fcb60e))


### Changed

* **archcheck,server:** 用测试锁定本轮的三个回归点（门禁误报 / 生产 sink 能力 / 键口径） ([#1606](https://github.com/cocomhub/sproxy/issues/1606)) ([0fcdd2e](https://github.com/cocomhub/sproxy/commit/0fcdd2e90e70517809119574ec911f74088712b7))
* **archcheck:** R57 门禁——文档声明的 query 参数必须真的被读取 ([#1277](https://github.com/cocomhub/sproxy/issues/1277)) ([52a019d](https://github.com/cocomhub/sproxy/commit/52a019d9dfe4e53766fe3e4c928bcbd1da5ea48b))
* **archcheck:** R58 门禁——文档 JSON 字段必须存在于源码 ([#1280](https://github.com/cocomhub/sproxy/issues/1280)) ([6476436](https://github.com/cocomhub/sproxy/commit/64764362fdff58349c32315173f1319badff5d33))
* **archcheck:** R63 等待窗口必须 race 感知（棘轮 439 只减不增）([#1379](https://github.com/cocomhub/sproxy/issues/1379)) ([4da64df](https://github.com/cocomhub/sproxy/commit/4da64dfdb3f9aa2f30f25f490491d0d5c9d80943))
* **archcheck:** 新增 R60 门禁——测试夹具必须释放系统资源（全仓清 35 处） ([#1316](https://github.com/cocomhub/sproxy/issues/1316)) ([c0b1195](https://github.com/cocomhub/sproxy/commit/c0b1195f5c484dded7056cd24ad71017738b23a5))
* **arch:** 云下载内核收敛进架构文档 + 设计文档归档（[#1283](https://github.com/cocomhub/sproxy/issues/1283)） ([b92f1b5](https://github.com/cocomhub/sproxy/commit/b92f1b51ca650fdd3a4747f2e33c3a8a4f8b5750))
* **baidupcs,sync:** metaByExactList 改走 ls -l（41.8s→0.4s）+ MD5Lister 纳入装饰器聚合接口（[#1468](https://github.com/cocomhub/sproxy/issues/1468)） ([cda65ed](https://github.com/cocomhub/sproxy/commit/cda65ed585151777246070d4993452abcfff0e13))
* **baidupcs:** 存量 md5 扫描改用 ls -l 一次拿全（20+ 分钟 → ~8.5 分钟）（[#1458](https://github.com/cocomhub/sproxy/issues/1458)） ([6f960ab](https://github.com/cocomhub/sproxy/commit/6f960abbeccd0d5c3128b98502a35eaa19440cb1))
* **cache:** F12 订正——s3 已实现 RangeReader（[#1491](https://github.com/cocomhub/sproxy/issues/1491)） ([9d64bfd](https://github.com/cocomhub/sproxy/commit/9d64bfd79287c56b24e60944d531579fcf10541b))
* **cache:** 拆分 cache 包 4 个大文件（1687/1502/1417/1398 → 20 文件）([#1446](https://github.com/cocomhub/sproxy/issues/1446)) ([e72d782](https://github.com/cocomhub/sproxy/commit/e72d782282ae6f1466c6891dcf7194b48ff6e8ea))
* **cache:** 按原始文件聚合不再取全表快照（[#1541](https://github.com/cocomhub/sproxy/issues/1541)） ([b5aa224](https://github.com/cocomhub/sproxy/commit/b5aa22450581283d59b5423fccd5ad1a7f58b8f7))
* **cache:** 条目列举与单条目定位不再取全表快照（[#1545](https://github.com/cocomhub/sproxy/issues/1545)） ([90ccbdd](https://github.com/cocomhub/sproxy/commit/90ccbdd305bdde3f91a4e43eba1c203ee8fda6b3))
* **cache:** 示例配置去掉过时的「一池一卷」+ 架构文档补 cipher_prefixes 与缺失判定保守（[#1375](https://github.com/cocomhub/sproxy/issues/1375)） ([5a219b5](https://github.com/cocomhub/sproxy/commit/5a219b5b05a58900a3a26327030214ff1ee0ddcb))
* **cache:** 缓存按原始文件聚合 + 分块进度网格设计（[#1409](https://github.com/cocomhub/sproxy/issues/1409)） ([fa70435](https://github.com/cocomhub/sproxy/commit/fa704358191a22e5b843ec0d2f872b60dec8da11))
* **cache:** 缓存池跨操作不变量 + 随机读写内容正确性测试（[#1497](https://github.com/cocomhub/sproxy/issues/1497)） ([a729eae](https://github.com/cocomhub/sproxy/commit/a729eaebbd6dee3bf7e48f2f9c81343a32a13338))
* **cache:** 锁定无区间能力时窗口条目只存一个窗口跨度（[#1505](https://github.com/cocomhub/sproxy/issues/1505)） ([a3bbf31](https://github.com/cocomhub/sproxy/commit/a3bbf3160d7e89c8718ec6e5a2b3063530492bd5))
* **ci:** Build 矩阵 3 job → 1（build-all 本就只编 host，变了 3 遍） ([#1460](https://github.com/cocomhub/sproxy/issues/1460)) ([f7c8fb9](https://github.com/cocomhub/sproxy/commit/f7c8fb973e570db67f27c3d05b9c8989dc427f35))
* **ci:** cache 与 server 拆成两个 job（本机 172s → 63s/116s 真并行） ([#1457](https://github.com/cocomhub/sproxy/issues/1457)) ([62afb90](https://github.com/cocomhub/sproxy/commit/62afb90d2662de19885ca47dead9d29088919636))
* **ci:** CI 关键路径 857s → 559s（重包拆 job + 纯等待用例 + 排队治理）([#1419](https://github.com/cocomhub/sproxy/issues/1419)) ([0a17ed6](https://github.com/cocomhub/sproxy/commit/0a17ed6c17879aa4dab9853e48dbb9dee0e250ed))
* **ci:** CI 耗时治理收口总结（wall 830s → 494s，−40%） ([#1484](https://github.com/cocomhub/sproxy/issues/1484)) ([0cceeb1](https://github.com/cocomhub/sproxy/commit/0cceeb15622028ed0668b0a48da7bf5fe84b1ff4))
* **ci:** e2e 拆两段 + 去掉 chaos 重复跑（本机 198s → 103s/146s 并行） ([#1448](https://github.com/cocomhub/sproxy/issues/1448)) ([a23ceff](https://github.com/cocomhub/sproxy/commit/a23ceffa716d61bf585d9264c20d30f64ce87f47))
* **ci:** R66 补「卷声明」与「非 ASCII 函数名」两个判据维度，cmd/sproxy 全包 -race 116–150s → 26–30s ([#1576](https://github.com/cocomhub/sproxy/issues/1576)) ([589effe](https://github.com/cocomhub/sproxy/commit/589effefe19b398224684ca42d41052d2a3b3a61))
* **ci:** Sonar 排除误纳入的 Python 脚本（省 5.4s）+ 缓存 sensor cache（省 2.3s） ([#1616](https://github.com/cocomhub/sproxy/issues/1616)) ([69e0a1f](https://github.com/cocomhub/sproxy/commit/69e0a1f8018f0ee456d529f6aad1b0ed43f1f914))
* **ci:** Test Heavy 再拆两段（secretdata / cache+server 各占一台 runner） ([#1444](https://github.com/cocomhub/sproxy/issues/1444)) ([a8cc4b1](https://github.com/cocomhub/sproxy/commit/a8cc4b1504f8f4e86513c9e0b15cce894faa97e6))
* **ci:** test-heavy(ubuntu) 去掉 -race（竞态检出由 windows 变体承担），解除关键路径 gate ([#1554](https://github.com/cocomhub/sproxy/issues/1554)) ([81871a4](https://github.com/cocomhub/sproxy/commit/81871a46f1f34cb9a8e0a34b525170de918442b6))
* **ci:** 删掉 test/test-windows 里重复的 `go vet`（实测等价，各省 med 38–40s） ([#1480](https://github.com/cocomhub/sproxy/issues/1480)) ([b603152](https://github.com/cocomhub/sproxy/commit/b6031520e6c6378606e58a053781d2c30dc43738))
* **ci:** 实验性缓存 Go 构建缓存以测冷/暖两相净收益 ([#1590](https://github.com/cocomhub/sproxy/issues/1590)) ([8425c88](https://github.com/cocomhub/sproxy/commit/8425c886d08bcc79cd868c964c96b955b8f4bf52))
* **ci:** 测试文件移出 Sonar 分析（裁定 B），Go 扫描面 2860 → 1050 文件（−63%） ([#1580](https://github.com/cocomhub/sproxy/issues/1580)) ([dd512af](https://github.com/cocomhub/sproxy/commit/dd512af6822e92ef1705074c1865eae6964981f0))
* **ci:** 消除两个 CI flake 的时间阈值/导航竞态（不调阈值、不改产品代码）（[#1363](https://github.com/cocomhub/sproxy/issues/1363)） ([0c0e97a](https://github.com/cocomhub/sproxy/commit/0c0e97a53e48bf11bdcce527a8115b6807257710))
* **ci:** 第二轮并行化——fuzz 拆 job + 子 module 测试/lint 并行（-297s） ([#1431](https://github.com/cocomhub/sproxy/issues/1431)) ([f6d2a51](https://github.com/cocomhub/sproxy/commit/f6d2a519df30baf9f754baa5294669f244fb5aa4))
* **ci:** 缓存上限治理（日桶 key 限速 + 每日裁剪），稳态从 9.69GB 降到 ~2.5GB ([#1603](https://github.com/cocomhub/sproxy/issues/1603)) ([d241285](https://github.com/cocomhub/sproxy/commit/d24128567421c436d7245ad9c590b9bb9b150bdc))
* **ci:** 装配层 secretdata 夹具改用 mock KDF 档 + R66 门禁扩面到 cmd/sproxy + SUBMODULE_JOBS=6 ([#1564](https://github.com/cocomhub/sproxy/issues/1564)) ([e880de5](https://github.com/cocomhub/sproxy/commit/e880de58d12bddc04d71c2f5eff9a1f3d0d11bb1))
* **ci:** 高耗时步骤深度剖析（profile 归因：真算 vs 用例问题） ([#1495](https://github.com/cocomhub/sproxy/issues/1495)) ([f8147c5](https://github.com/cocomhub/sproxy/commit/f8147c5db8d51516c5231bcb22bb0d7271da1565))
* **client,baidupcs:** 拆分 chunked.go(1738) 与 storage.go(1799)([#1440](https://github.com/cocomhub/sproxy/issues/1440)) ([1eec304](https://github.com/cocomhub/sproxy/commit/1eec3046b0b59cd9ba42add75e75700fe9f982b5))
* **cloud:** 整条下载生命周期的并发读守卫（-race）+ 修 s3 夹具的第四层句柄泄漏 ([#1319](https://github.com/cocomhub/sproxy/issues/1319)) ([05213ef](https://github.com/cocomhub/sproxy/commit/05213ef898f6b096a6eeb4eefbe08b5de827f418))
* **cloud:** 锁住「失败产物处置」与后台持久化的并发安全（-race 回归守卫） ([#1308](https://github.com/cocomhub/sproxy/issues/1308)) ([a46cedc](https://github.com/cocomhub/sproxy/commit/a46cedce4dc7d54370bf80187a7520c109eb5b36))
* **config:** `auto_provision` 文档写默认 true，实为未接线的预留字段 ([#1536](https://github.com/cocomhub/sproxy/issues/1536)) ([58e3194](https://github.com/cocomhub/sproxy/commit/58e3194234487dbad206e8b087b7b797e0cd1498))
* **config:** 示例配置同步 hybrid 新语义（chunk_size=0 自适应 / GCID 自愈开关）（[#1279](https://github.com/cocomhub/sproxy/issues/1279)） ([62c1faf](https://github.com/cocomhub/sproxy/commit/62c1faf6108b65eb25a0d988a87791bf94d2073f))
* **config:** 逐字段核对修正 3 处文档—实现漂移（含 tier warm 档已实装）([#1455](https://github.com/cocomhub/sproxy/issues/1455)) ([de0887c](https://github.com/cocomhub/sproxy/commit/de0887c41f3cc0e977a2d26fe60930b35af34cf4))
* **deps:** bump actions/github-script from 7.0.1 to 9.0.0 ([#1425](https://github.com/cocomhub/sproxy/issues/1425)) ([12f387c](https://github.com/cocomhub/sproxy/commit/12f387c0e82be5927af6a80688f8e1aa9e2cd2de))
* **deps:** bump sonarsource/sonarqube-scan-action from 8.4.0 to 8.5.1 ([#1426](https://github.com/cocomhub/sproxy/issues/1426)) ([14faadb](https://github.com/cocomhub/sproxy/commit/14faadb69e96206b44f0e851a7fedab6ed2ec71f))
* **deps:** bump the gomod-minor-patch group with 23 updates ([#1427](https://github.com/cocomhub/sproxy/issues/1427)) ([1d38c89](https://github.com/cocomhub/sproxy/commit/1d38c89bda855849abae0706adb03ec1f9820a58))
* **design:** PikPak 下载内核收敛 + 细粒度进度观测 + 子块续传（[#1267](https://github.com/cocomhub/sproxy/issues/1267)） ([c896527](https://github.com/cocomhub/sproxy/commit/c89652776540a5c98346e415da0b26c20a3fb907))
* **design:** 子块细化到 1MiB + chunk 按 ≤20 行自适应 + 分享/账号边界按小块对齐（[#1270](https://github.com/cocomhub/sproxy/issues/1270)） ([419a548](https://github.com/cocomhub/sproxy/commit/419a5485c88be98da198b0b1a24b464a873645da))
* **e2e:** nightly MinIO 改用 quay 官方镜像 ([#1338](https://github.com/cocomhub/sproxy/issues/1338)) ([94390b2](https://github.com/cocomhub/sproxy/commit/94390b2d41a759ad405129ccbcb1206152643b28))
* **e2e:** nightly 改用自带 mc 的 MinIO 镜像 ([#1339](https://github.com/cocomhub/sproxy/issues/1339)) ([36cb85d](https://github.com/cocomhub/sproxy/commit/36cb85d80af8b5b8062473ade8b7b772dbc2e00a))
* **e2e:** UI E2E 复用进程级 browser + 每用例独立 context（本机 605s→258s） ([#1439](https://github.com/cocomhub/sproxy/issues/1439)) ([f21b558](https://github.com/cocomhub/sproxy/commit/f21b558ce7e465d54ba26f44028a815996343349))
* **e2e:** 批量动作真交互 + 修断点诊断 -race（[#1304](https://github.com/cocomhub/sproxy/issues/1304)） ([595c4d7](https://github.com/cocomhub/sproxy/commit/595c4d77aa68a28166e71b66b81ed70c55b46f9f))
* **e2e:** 消除两处固定等待（本机 -cpu2 -parallel2 全量 480s → 221s） ([#1517](https://github.com/cocomhub/sproxy/issues/1517)) ([bb386c1](https://github.com/cocomhub/sproxy/commit/bb386c151defded1b09390074d5420aa80930294))
* **e2e:** 禁止静默跳过（R64 门禁）+ 修 2 个长期空跑用例 ([#1433](https://github.com/cocomhub/sproxy/issues/1433)) ([142fda2](https://github.com/cocomhub/sproxy/commit/142fda2e252633f88cc5aa1672809a6d3b98b510))
* **e2e:** 跨存储 meta 一致性 nightly ([#1337](https://github.com/cocomhub/sproxy/issues/1337)) ([5586c28](https://github.com/cocomhub/sproxy/commit/5586c28060f01cb176a4d9e9c2ea9d221056dc6d))
* **e2e:** 跨存储 meta 一致性验收 ([#1311](https://github.com/cocomhub/sproxy/issues/1311)) ([fabc8c9](https://github.com/cocomhub/sproxy/commit/fabc8c97333c20bce0198e4a25bb7b5ea8e70039))
* **e2e:** 配额等待注入收敛到单一入口 + 区分「验证排队语义」的用例 ([#1526](https://github.com/cocomhub/sproxy/issues/1526)) ([3f20c62](https://github.com/cocomhub/sproxy/commit/3f20c625c2ee0decb6bf24685bd04fda9434f36c))
* **enclosure:** 覆盖封装卷拆除生命周期（25.4% → 54.3%，含擦除防误删红线）([#1522](https://github.com/cocomhub/sproxy/issues/1522)) ([de7cdad](https://github.com/cocomhub/sproxy/commit/de7cdadd9f0de060a696c7c4dc2dd9f6fea8177a))
* **federation:** 覆盖跨 hub 转发协议层（32.5% → 72.5%）([#1524](https://github.com/cocomhub/sproxy/issues/1524)) ([3260dc6](https://github.com/cocomhub/sproxy/commit/3260dc62dc474aee1dee989ce289b449b81a4396))
* **files,pikpak,cloud:** 三个 2k+ 行大文件按职责拆分（纯搬移）([#1434](https://github.com/cocomhub/sproxy/issues/1434)) ([329cd74](https://github.com/cocomhub/sproxy/commit/329cd7434f643d55d1fb05fe2c947e02e9421dd8))
* **files:** 分块 ack 不再整份重写 session.json（消除平方级写放大）+ 清位删 sidecar（[#1377](https://github.com/cocomhub/sproxy/issues/1377)） ([54b6252](https://github.com/cocomhub/sproxy/commit/54b6252a638c0d859bc639ef6c32d9b50efb6013))
* **files:** 拆分 chunked_upload.go(1933) 与 chunked_store.go(1681)([#1437](https://github.com/cocomhub/sproxy/issues/1437)) ([438f652](https://github.com/cocomhub/sproxy/commit/438f652814344f0de45a19b3d140592e15f8741f))
* **files:** 搜索 × 增删改查 矩阵用例（锁定操作后结果准确）([#1481](https://github.com/cocomhub/sproxy/issues/1481)) ([1118d51](https://github.com/cocomhub/sproxy/commit/1118d51dc8e38dfed39abd6d1a9bb1b88b9e5c6a))
* **files:** 标签存储收敛为单一能力协商点（卷自带 meta 优先，不写额外 .meta）([#1582](https://github.com/cocomhub/sproxy/issues/1582)) ([6bee4b9](https://github.com/cocomhub/sproxy/commit/6bee4b955d692f8bbf4748c6f28dd37c89faf540))
* **files:** 补 [#1377](https://github.com/cocomhub/sproxy/issues/1377) 崩溃恢复契约用例 + [#1377](https://github.com/cocomhub/sproxy/issues/1377)/[#1378](https://github.com/cocomhub/sproxy/issues/1378) 审查 ([#1380](https://github.com/cocomhub/sproxy/issues/1380)) ([a01f7f9](https://github.com/cocomhub/sproxy/commit/a01f7f92d903f16dc4a1e92e32a079e9ccc97632))
* **httpc:** 消除 4 份重复的 isHTTPStatusError（收敛到 httpc.IsHTTPError）([#1443](https://github.com/cocomhub/sproxy/issues/1443)) ([37f457b](https://github.com/cocomhub/sproxy/commit/37f457bcf6ed55fc491d9ff7a43b5bdf0786bc4b))
* **infra:** 基础设施加固路线图（B1–B8 批次 + 取证方法） ([#1463](https://github.com/cocomhub/sproxy/issues/1463)) ([c81872f](https://github.com/cocomhub/sproxy/commit/c81872f976b0ad1f434831c29fe65a63635b6117))
* **meta:** 锁定 secretdata meta 一致性 ([#1287](https://github.com/cocomhub/sproxy/issues/1287)) ([79c7f15](https://github.com/cocomhub/sproxy/commit/79c7f152365deb14d7ae375d5e3edd5bab95ec3d))
* **pikpak,ci,docs:** 锁位图不得跳过已完成 chunk + nightly 空间账本验收 + 审查 [#1346](https://github.com/cocomhub/sproxy/issues/1346) ([#1348](https://github.com/cocomhub/sproxy/issues/1348)) ([c20ba39](https://github.com/cocomhub/sproxy/commit/c20ba39ef6352c9fba74d5cfccee0d80854824d8))
* **pikpak:** manifest 内存镜像 + 子块位图写盘节流（消除 O(n²) 读放大）（[#1342](https://github.com/cocomhub/sproxy/issues/1342)） ([6433ff6](https://github.com/cocomhub/sproxy/commit/6433ff6282d44c89ffb744a262eb0e1de5309b0e))
* **pikpak:** 分片完成只追加 WAL，不再重写 manifest（内存为主、文件仅恢复用）（[#1347](https://github.com/cocomhub/sproxy/issues/1347)） ([ff5bf95](https://github.com/cocomhub/sproxy/commit/ff5bf9509661e160e70bb0e5b323454499e4307c))
* **pikpak:** 子块进度收敛到 audit WAL（manifest 退化为整块检查点）（[#1343](https://github.com/cocomhub/sproxy/issues/1343)） ([3cdb276](https://github.com/cocomhub/sproxy/commit/3cdb27629969ff960c4d657045549fbbc1801c8a))
* **pikpak:** 流式 1MiB 子块打点（崩溃粒度从 chunk 降到 1MiB）+ 位图零洞剔除（[#1370](https://github.com/cocomhub/sproxy/issues/1370)） ([54bb6ce](https://github.com/cocomhub/sproxy/commit/54bb6cee4afffdc2491a525027d461bbee0199fe))
* **pikpak:** 解析吞吐优化（fileInfo 并行）+ 可选 gateway 转发器（[#1268](https://github.com/cocomhub/sproxy/issues/1268)） ([d0adc5e](https://github.com/cocomhub/sproxy/commit/d0adc5e464a87c33120ff2de66fa6e9faba709d9))
* **pikpak:** 边界拆分用例 + 阶段打点 + UI 禁用动作防护（[#1282](https://github.com/cocomhub/sproxy/issues/1282)） ([78ee954](https://github.com/cocomhub/sproxy/commit/78ee954ca3c748ba55bcdafd85b2029c4be87f9c))
* **repo:** 删除死代码 pkg/store 与过程产物，web-test 改为自动发现 ([#1429](https://github.com/cocomhub/sproxy/issues/1429)) ([29cf51b](https://github.com/cocomhub/sproxy/commit/29cf51bd38b19df93f04fab2d53d796aebf4be63))
* **sclient:** API-only 命令不装配隧道回归 ([#1326](https://github.com/cocomhub/sproxy/issues/1326)) ([cf6c2a1](https://github.com/cocomhub/sproxy/commit/cf6c2a1a6f765b87e2ef73dad7068dc7cbcd8d8a))
* **secretdata,s3,docs:** ScaleTimeout 推广 + S3 稳定性探针 + 台账纪律 ([#1354](https://github.com/cocomhub/sproxy/issues/1354)) ([2dab1d0](https://github.com/cocomhub/sproxy/commit/2dab1d06ba461cd0d0e86d61e4f505aaa9911ed2))
* **secretdata:** 按职责拆分 5667 行 secretdata.go（12 个同包文件）([#1432](https://github.com/cocomhub/sproxy/issues/1432)) ([6b1dcd3](https://github.com/cocomhub/sproxy/commit/6b1dcd3e79015d449334164e31e048b6df6ca615))
* **server:** createUserVolumeHandler 183→26 行拆分（消掉 create 的 S3776 豁免） ([#1527](https://github.com/cocomhub/sproxy/issues/1527)) ([c20527a](https://github.com/cocomhub/sproxy/commit/c20527a4784cc01af828650aefc3b6f5e3651064))
* **server:** MetricsHandler 190→25 行 + 外部攻击面 fuzz（6→9） ([#1511](https://github.com/cocomhub/sproxy/issues/1511)) ([a7de38d](https://github.com/cocomhub/sproxy/commit/a7de38ded3bad0bc2b924be98869d7b2aafc0fab))
* **server:** RegisterRoutes 429→196 行拆分（golden 路由锁先行） ([#1546](https://github.com/cocomhub/sproxy/issues/1546)) ([1787867](https://github.com/cocomhub/sproxy/commit/17878679ef3f73bd141a2ecb8d26ed4d7f6720e7))
* **server:** 标注未接线/未清除的两处遗留（节点状态机、默认值例外）([#1464](https://github.com/cocomhub/sproxy/issues/1464)) ([748bc8c](https://github.com/cocomhub/sproxy/commit/748bc8c59c3bcbb64df014eb52b24bfa43ea490b))
* **server:** 锁「retention GC 会删过期版本」（覆盖写回收的承重墙）([#1349](https://github.com/cocomhub/sproxy/issues/1349)) ([aa3c300](https://github.com/cocomhub/sproxy/commit/aa3c300db8c65262baafe423c8b52cb52caadada))
* **tags:** 标签改路径派生存储（meta/user/&lt;rel&gt;.tags）([#1556](https://github.com/cocomhub/sproxy/issues/1556)) ([79249b5](https://github.com/cocomhub/sproxy/commit/79249b57e19305a1d180547ca7bc832d115b08b2))
* **test:** 40 个中文命名的测试函数改为 ASCII + 新增门禁 R69（禁止中文标识符） ([#1578](https://github.com/cocomhub/sproxy/issues/1578)) ([a6d0e8d](https://github.com/cocomhub/sproxy/commit/a6d0e8dc4a1e8c5619624913e2dd999b43b017b3))
* **testing:** 云下载/转存实测矩阵（35 用例，可复现）（[#1310](https://github.com/cocomhub/sproxy/issues/1310)） ([734cabf](https://github.com/cocomhub/sproxy/commit/734cabfceaf265dadbc21db61bf2754934fc05e1))
* **testing:** 补裁定 B 的 CI 实测数据（Go 安全性分析 48.4s → 4ms）与 wall 未同步下降的如实说明 ([#1585](https://github.com/cocomhub/sproxy/issues/1585)) ([43c3ba7](https://github.com/cocomhub/sproxy/commit/43c3ba7032c32d7d3c41af402899065271c509f5))
* **testing:** 记录 CI 关键路径已收敛到 Sonar（wall 385s，−54%）与三项待决策 ([#1579](https://github.com/cocomhub/sproxy/issues/1579)) ([740d6fb](https://github.com/cocomhub/sproxy/commit/740d6fbe8a551dca22028a6894b24a053156ff25))
* **test:** pkg/volume/cache 大池用例去掉冗余规模（WSL 4 核实测 115s → 56s） ([#1612](https://github.com/cocomhub/sproxy/issues/1612)) ([d55c370](https://github.com/cocomhub/sproxy/commit/d55c370f2795b31736e29f1846e8fe87ace952b2))
* **test:** 测试不再无理由用生产 KDF 档（secretdata -race 205s → 117s）+ R66 门禁 ([#1506](https://github.com/cocomhub/sproxy/issues/1506)) ([09bd661](https://github.com/cocomhub/sproxy/commit/09bd66109835c261e58796db49a5694838c7bca2))
* **ui-e2e:** 语言切换矩阵的固定 sleep 换成条件轮询（−23s），并补防假绿基线断言 ([#1531](https://github.com/cocomhub/sproxy/issues/1531)) ([b5dd241](https://github.com/cocomhub/sproxy/commit/b5dd2417c4a7cb4811245b1dfc4348eb88179833))
* **ui,cloud:** 云任务分块矩阵改用共享 progress-grid 适配器（P2）（[#1451](https://github.com/cocomhub/sproxy/issues/1451)） ([003362c](https://github.com/cocomhub/sproxy/commit/003362c4d18e4afb44a494a27d6029f4ce8b6989))
* **ui:** el/enc/pct/banner 收敛到 v2/dom.js（22+4+3+12 份 → 1 份）([#1415](https://github.com/cocomhub/sproxy/issues/1415)) ([4146536](https://github.com/cocomhub/sproxy/commit/41465368ade42ad9d0b7a25fcf5f57510e4a7d38))
* **ui:** Web UI 体验产品方案（实测驱动）+ 落地 P1 文案分层 ([#1364](https://github.com/cocomhub/sproxy/issues/1364)) ([6e4e561](https://github.com/cocomhub/sproxy/commit/6e4e561ede15e2c539affc0ae6cf2a96612c9281))
* **ui:** 工具层唯一装配点 v2util + 依赖纪律门禁 ([#1413](https://github.com/cocomhub/sproxy/issues/1413)) ([8c96647](https://github.com/cocomhub/sproxy/commit/8c9664726d016ce90b982a5d59d771e8fc8dcf0f))
* **ui:** 收敛到 latest.js 唯一实现 + 门禁强制所有列表加载加守卫 ([#1548](https://github.com/cocomhub/sproxy/issues/1548)) ([75eb381](https://github.com/cocomhub/sproxy/commit/75eb381a66f7c0948ab8769be87a28aa5e1345dd))
* **ui:** 错误映射与状态横幅收敛为单一实现（16+13 份重复）+ 7 条门禁 ([#1404](https://github.com/cocomhub/sproxy/issues/1404)) ([c9bd3f5](https://github.com/cocomhub/sproxy/commit/c9bd3f5c6629f434e594e859e1ee3f0f5d6ba323))
* **ui:** 页面隐藏时停轮询（能耗/QPS）+ 缓存池审查 + cache 延迟阈值 race 化 ([#1372](https://github.com/cocomhub/sproxy/issues/1372)) ([1664baf](https://github.com/cocomhub/sproxy/commit/1664baf330ee880c53f6db0aff52c6705d5be775))

## [0.26.0](https://github.com/cocomhub/sproxy/compare/v0.25.0...v0.26.0) (2026-11-23)


### ⚠ BREAKING CHANGES

* **secretdata:** 孤儿审计工作集改为「索引 ∪ 列举」。
* **secretdata:** 容器目录名与目录 meta 格式变更（去 `parent_dir_id`、派生域升 v2）；存量卷必须先迁移。
* **server:** POST /api/share 改为 POST /api/shares，与同资源的 GET /api/shares、DELETE /api/shares/{token} 对齐（集合语义），消除同一资源的单复数并存。外部调用方需改路径；本仓 pkg/client / cmd/sclient / web/static 已同步。

### Added

* **archcheck:** 新增 R51 别名棘轮与 R52 Deps 字段上限（[#944](https://github.com/cocomhub/sproxy/issues/944)） ([5762983](https://github.com/cocomhub/sproxy/commit/57629831e60fe468bc3bf7c2e5d3cabe06ac9d3f))
* **archcheck:** 新增 R53 测试临时目录门禁，修复 e2e/分块测试残留点（[#980](https://github.com/cocomhub/sproxy/issues/980)） ([02b7dad](https://github.com/cocomhub/sproxy/commit/02b7dad7da3badbb76c5a9c0131912ed9c3daba2))
* **archcheck:** 新增 R55 API 文档与路由表一致性门禁（[#1009](https://github.com/cocomhub/sproxy/issues/1009)） ([8640787](https://github.com/cocomhub/sproxy/commit/8640787b77684ade537b123b0e6b818922eece97))
* **audit:** meta 审计区分「数据块缺失」与「校验块缺失」（[#1207](https://github.com/cocomhub/sproxy/issues/1207)） ([c7a61e2](https://github.com/cocomhub/sproxy/commit/c7a61e2907927dfdf29820db9dff9dd9d1b6db92))
* **audit:** 孤儿审计改为后台任务 + 轮询（修「同步请求必超时」）（[#1203](https://github.com/cocomhub/sproxy/issues/1203)） ([0717c9a](https://github.com/cocomhub/sproxy/commit/0717c9a5bc4f85d276239bf3d810d0df60a01a69))
* **audit:** 孤儿条目带上「所属文件 rel」（[#1204](https://github.com/cocomhub/sproxy/issues/1204)） ([5202b21](https://github.com/cocomhub/sproxy/commit/5202b219fdec4128ffedbf914dd5dd5f029f82b4))
* **audit:** 新增只读「元数据审计」（墓碑/损坏/缺失分块）（[#1205](https://github.com/cocomhub/sproxy/issues/1205)） ([539bc92](https://github.com/cocomhub/sproxy/commit/539bc922d93f7dfd994d95691d47707a990b3cb6))
* **audit:** 暴露孤儿分块审计（HTTP 端点 + sclient volume-orphans）（[#1196](https://github.com/cocomhub/sproxy/issues/1196)） ([7b80dcc](https://github.com/cocomhub/sproxy/commit/7b80dcce788537644c6a9f4544cc0a9eb8234974))
* **baidupcs:** 「待复查副本」纳入专用配额记账（方案 A）（[#1146](https://github.com/cocomhub/sproxy/issues/1146)） ([09d1a53](https://github.com/cocomhub/sproxy/commit/09d1a53b6047b5a6e99fe3e492a3e95d2410254b))
* **baidupcs:** blob md5 未收敛的本地副本保留 + 事项自动重试闭环（[#1143](https://github.com/cocomhub/sproxy/issues/1143)） ([731e4b7](https://github.com/cocomhub/sproxy/commit/731e4b7d020f8a248ca16024cbebd45d522e282d))
* **baidupcs:** 上传内核路径可观测（分因计数 + 访问器 + 首次跳过日志） ([873f499](https://github.com/cocomhub/sproxy/commit/873f499d8146cf880913d70eff3ae216118dd9cb))
* **baidupcs:** 上传内核路径可观测（分因计数 + 访问器 + 首次跳过日志）([#1075](https://github.com/cocomhub/sproxy/issues/1075)) ([873f499](https://github.com/cocomhub/sproxy/commit/873f499d8146cf880913d70eff3ae216118dd9cb))
* **baidupcs:** 上传可靠性加固（崩溃续传 + 每卷并发闸 + 统一入口 + 降级冷却）([#1081](https://github.com/cocomhub/sproxy/issues/1081)) ([78f8743](https://github.com/cocomhub/sproxy/commit/78f8743bbf1a1f9890e5cbe7474b5411537d783a))
* **baidupcs:** 上传后校验改用 block_list 逐块对账，替代 size 容差等弱判据（[#1139](https://github.com/cocomhub/sproxy/issues/1139)） ([8db7c6d](https://github.com/cocomhub/sproxy/commit/8db7c6d1b66b2419d887bbcf58fe20737f038e47))
* **baidupcs:** 并发闸缺省不启用 + 上传内核文档收敛（P3）([#1083](https://github.com/cocomhub/sproxy/issues/1083)) ([186c691](https://github.com/cocomhub/sproxy/commit/186c69117af9d5b371da1db089c613be8d7ebb1a))
* **baidupcs:** 抽样读回拦「假一致」（复用既有 GetRange 区间随机读）（[#1148](https://github.com/cocomhub/sproxy/issues/1148)） ([3166fde](https://github.com/cocomhub/sproxy/commit/3166fdefb26d6b642878905e7b2c4026c2520827))
* **baidupcs:** 自研分片上传内核 + 通用 HTTP 编排基座 + R57 门禁 ([#1057](https://github.com/cocomhub/sproxy/issues/1057)) ([49d7ad1](https://github.com/cocomhub/sproxy/commit/49d7ad1851cd49ce2712042904b706a050a473fa))
* **client:** SDK 的 ResolvedFile 补齐媒体探测字段（width/height/resolution）（[#1154](https://github.com/cocomhub/sproxy/issues/1154)） ([52ac008](https://github.com/cocomhub/sproxy/commit/52ac0085af1fa6d97463795d44da727cdcb497a0))
* **client:** 导出分块上传状态查询 API UploadStatus（含服务端阶段进度）（[#1164](https://github.com/cocomhub/sproxy/issues/1164)） ([c3ce7bd](https://github.com/cocomhub/sproxy/commit/c3ce7bd61f0a8bafa9e1c9d802682836538697e9))
* **cli:** 新增隐藏子命令 sclient perf（pprof profile / metrics），固化内存排查能力（[#1115](https://github.com/cocomhub/sproxy/issues/1115)） ([c82b56f](https://github.com/cocomhub/sproxy/commit/c82b56fc1848918284d0c884530aa5c45be32e73))
* **cloud:** 下载失败自动进事项中心并按类别重试（P3）（[#1210](https://github.com/cocomhub/sproxy/issues/1210)） ([3ab9944](https://github.com/cocomhub/sproxy/commit/3ab99446e645a13ad95af58b5ca24a18e40f7bf7))
* **cloud:** 多源切换 + 转存前期望校验（P4 成功率闭环）（[#1211](https://github.com/cocomhub/sproxy/issues/1211)） ([58b6965](https://github.com/cocomhub/sproxy/commit/58b6965189149a3642c28fc9049a2e3bdebf4f52))
* **cloud:** 失败任务可长期复查 + 按条件重试（修「任务消失、无法重试」）（[#1209](https://github.com/cocomhub/sproxy/issues/1209)） ([99d02a9](https://github.com/cocomhub/sproxy/commit/99d02a982540229b78964211e1d796d450cdf658))
* **cloud:** 失败原因指标 + list --watch + 批量编排（P5）（[#1212](https://github.com/cocomhub/sproxy/issues/1212)） ([8277588](https://github.com/cocomhub/sproxy/commit/82775888ebd6ed2b2023601730cf1934af0956b9))
* **downloader:** /api/resolve 解析结果补充媒体探测（width/height/resolution）（[#1153](https://github.com/cocomhub/sproxy/issues/1153)） ([394c3b3](https://github.com/cocomhub/sproxy/commit/394c3b3bca4475800a501578e3558193a81ad443))
* **httpc:** 4 处外部幂等 GET 接入重试编排 + 按 Action 区分写操作幂等性 ([#1067](https://github.com/cocomhub/sproxy/issues/1067)) ([9c78880](https://github.com/cocomhub/sproxy/commit/9c788801f7c1be77ee75f7e1d8aaaf22b3217f88))
* **httpc:** 命名退避策略 + 按用途收敛客户端 + 默认共享连接池（Isolated 显式化）([#1059](https://github.com/cocomhub/sproxy/issues/1059)) ([f45366f](https://github.com/cocomhub/sproxy/commit/f45366f295316c1195d7084dc09858ed7a846a77))
* **httpc:** 外部幂等调用统一编排（accesskey/oidcldap/hub）+ 连接池关闭契约 ([#1062](https://github.com/cocomhub/sproxy/issues/1062)) ([b744ef1](https://github.com/cocomhub/sproxy/commit/b744ef13a57a3a057853d901350af1e80531211f))
* **inspect:** trace 递归树（--depth N），子项纯索引展开（[#1046](https://github.com/cocomhub/sproxy/issues/1046)） ([c069f11](https://github.com/cocomhub/sproxy/commit/c069f11949aefdb2f5005d2c03a90c96ee2b748e))
* **inspect:** 树形输出显示容器真实名→逻辑目录名 + 上传中可见（[#1044](https://github.com/cocomhub/sproxy/issues/1044)） ([3ddde0c](https://github.com/cocomhub/sproxy/commit/3ddde0ce1bfa15b5cf4d1d8140efaa5771e22d90))
* **inspect:** 真实存储审查能力 volume trace / explain（secretdata 首实现）（[#1043](https://github.com/cocomhub/sproxy/issues/1043)） ([ca6d134](https://github.com/cocomhub/sproxy/commit/ca6d134789388d6be845e1b73eba26f81ad807a8))
* **integrity:** 导出候选顺序推导 + 对目标 hash 集合的反查（与下载校验同源）([#1048](https://github.com/cocomhub/sproxy/issues/1048)) ([83dfe1d](https://github.com/cocomhub/sproxy/commit/83dfe1d91db943393efc66e3d8514011d72cbbea))
* **issues:** 待处理事项机制（登记/重试/人工接入）+ 启动存储审查 + Web UI 面板（[#1090](https://github.com/cocomhub/sproxy/issues/1090)） ([b7736a2](https://github.com/cocomhub/sproxy/commit/b7736a2bf53ada251b523bf7e44eeca7fd8cef2f))
* **issues:** 自动重试执行器 + 定期调度（登记 → 定期重试 → 成功解除/转人工 闭环）（[#1091](https://github.com/cocomhub/sproxy/issues/1091)） ([e72ee30](https://github.com/cocomhub/sproxy/commit/e72ee3003c43fa1d057bc521391ca7ab00030445))
* **locate:** 按内容 sha256 反查卷内路径，解耦改名纠正/目录搬移导致的 rel 失效（[#1189](https://github.com/cocomhub/sproxy/issues/1189)） ([3f9875e](https://github.com/cocomhub/sproxy/commit/3f9875e58555cd8431b18ed3bfe483424a9cfd78))
* **meta,config:** extra 字段上限统一放宽到 1024 + web session 默认 7 天（[#978](https://github.com/cocomhub/sproxy/issues/978)） ([f1b9361](https://github.com/cocomhub/sproxy/commit/f1b93611824504e12212fc63703bae449256b0a8))
* **meta:** 支持嵌套 map 与可配置大小上限 ([#1087](https://github.com/cocomhub/sproxy/issues/1087)) ([5c052fa](https://github.com/cocomhub/sproxy/commit/5c052fa5c8a68b210139884fd35e7c13c7b3c406))
* **metrics:** /metrics 暴露上传内核路径计数（sproxy_volume_upload_core_total） ([61b06f5](https://github.com/cocomhub/sproxy/commit/61b06f5e30fcd210c5002f3d4510b1731bad1db9))
* **metrics:** /metrics 暴露上传内核路径计数（sproxy_volume_upload_core_total）([#1076](https://github.com/cocomhub/sproxy/issues/1076)) ([61b06f5](https://github.com/cocomhub/sproxy/commit/61b06f5e30fcd210c5002f3d4510b1731bad1db9))
* **progress:** 服务端写入阶段进度（加密/远端卷上传）可查询（[#1086](https://github.com/cocomhub/sproxy/issues/1086)） ([b8c8c15](https://github.com/cocomhub/sproxy/commit/b8c8c15a360e3e35ab6f074616e96a9f5e049b27))
* **quota:** Settlement 增加排队预留 ReserveWait（[#964](https://github.com/cocomhub/sproxy/issues/964)） ([5a721bb](https://github.com/cocomhub/sproxy/commit/5a721bb1d9a5ba9cd47f2dc6748d89ef841acd69))
* **quota:** 新增配额结算状态机 Settlement（[#961](https://github.com/cocomhub/sproxy/issues/961)） ([2c2f790](https://github.com/cocomhub/sproxy/commit/2c2f790dcb1af7f93042e5cc5596f870b664e9a8))
* **sclient:** config set 支持 TLS 策略键 insecure/ca_file（一次配置持久生效，免每次传 flag）（[#1178](https://github.com/cocomhub/sproxy/issues/1178)） ([22c2e20](https://github.com/cocomhub/sproxy/commit/22c2e204e923c04f258a52f654b95c0a9ea78612))
* **secretdata:** L1b 内存缓存上限可配置（meta_cache_bytes）+ 文档补记（[#1137](https://github.com/cocomhub/sproxy/issues/1137)） ([d6a53a4](https://github.com/cocomhub/sproxy/commit/d6a53a4df3ca2b15d3445143795f4b23db5d49b4))
* **secretdata:** meta 加载有界并发闸（P3）—— 防并发雪崩 OOM，上限 min(4, 预算/单条)（[#1135](https://github.com/cocomhub/sproxy/issues/1135)） ([528374c](https://github.com/cocomhub/sproxy/commit/528374c3725f54c9f822ab34171dc8f10a6e99e8))
* **secretdata:** P3 扫描期 meta 交由 L1b 约束（扫描常驻与文件数解耦）+ P1+P2 内存量化验证（[#1120](https://github.com/cocomhub/sproxy/issues/1120)） ([e216521](https://github.com/cocomhub/sproxy/commit/e21652196017b508879e6714f43de4fbc57730d8))
* **secretdata:** P4 后台限速预热 L1a（磁盘）+ 只对外部卷 + 可选能力接口 + 装配接线（[#1142](https://github.com/cocomhub/sproxy/issues/1142)） ([88aa7b5](https://github.com/cocomhub/sproxy/commit/88aa7b5a3660cb0f465fe8cd6f4253aeb6189fc4))
* **secretdata:** P5 字段级别路由第一片——轻量 checksum 能力让热路径免加载冷结构 meta（[#1127](https://github.com/cocomhub/sproxy/issues/1127)） ([7de2296](https://github.com/cocomhub/sproxy/commit/7de22961bcc9bdf76104f1074410e62025f363cf))
* **secretdata:** 元数据内存缓存 L1b（P2）—— 按字节预算 LRU + 淘汰回清，锁定常驻上限（[#1118](https://github.com/cocomhub/sproxy/issues/1118)） ([eecfb20](https://github.com/cocomhub/sproxy/commit/eecfb20625842cbb383dca5f4fe3a116639c95fe))
* **secretdata:** 命名/ID 只依赖自身（去 parent_dir_id），移动零重算、同目录跨父完全一致（[#1194](https://github.com/cocomhub/sproxy/issues/1194)） ([322c738](https://github.com/cocomhub/sproxy/commit/322c738233864866f2e685c808300d9f82bbcdc4))
* **secretdata:** 容器名确定性命名根治重复容器 + 历史容器审计/导出/清理/迁移 ([#1047](https://github.com/cocomhub/sproxy/issues/1047)) ([c74aa1b](https://github.com/cocomhub/sproxy/commit/c74aa1b536407097210c116eebd7d9b943a37a16))
* **secretdata:** 收敛档密文确定性（AlgoV2GCM）——同一明文同卷 ⇒ 同名同字节，网盘秒传可命中（[#1176](https://github.com/cocomhub/sproxy/issues/1176)） ([4fd0127](https://github.com/cocomhub/sproxy/commit/4fd01272b90bd5dd29bb8dc3c2ca9d8f33f7c3bf))
* **secretdata:** 新增只读孤儿分块审计 OrphanChunks（先出清单，不删除）（[#1195](https://github.com/cocomhub/sproxy/issues/1195)） ([a303236](https://github.com/cocomhub/sproxy/commit/a303236c50e6331a60287aa42565de81f42a6ee0))
* **secretdata:** 派生完全确定（padding/dir_id/ctime 去随机）+ 两卷整树字节一致全场景锁定（[#1193](https://github.com/cocomhub/sproxy/issues/1193)） ([3cc175a](https://github.com/cocomhub/sproxy/commit/3cc175a7f14701835caacf9845e6762ce1019fc3))
* **secretdata:** 精简 meta 缓存（L1a）磁盘配额 + 最旧优先淘汰 + 两项缓存配置接线（[#1138](https://github.com/cocomhub/sproxy/issues/1138)） ([ef58493](https://github.com/cocomhub/sproxy/commit/ef58493959b5d0a23fc3a6dc81d3cf194f6b78f9))
* **secretdata:** 索引快照热/冷分层（设计 + P1 实现）—— 去掉冷结构 Meta，启动内存 GB 级 → 可忽略（[#1117](https://github.com/cocomhub/sproxy/issues/1117)） ([5ef04d5](https://github.com/cocomhub/sproxy/commit/5ef04d5670aeb3876ff044a4f36ef601a3737682))
* **server:** cloudtasks 窄接口与装配适配器（P1-c S1）（[#968](https://github.com/cocomhub/sproxy/issues/968)） ([d06359f](https://github.com/cocomhub/sproxy/commit/d06359fc3dddd2f1e56c3c1bce8cfd5952cf83ba))
* **server:** 分享创建端点归一为 POST /api/shares（[#1005](https://github.com/cocomhub/sproxy/issues/1005)） ([660ffdc](https://github.com/cocomhub/sproxy/commit/660ffdc3db270718741b0f753ceac6437307ca3e))
* **server:** 外部卷 checksum 交叉校验改走轻量路径（P5 第二片：免加载冷结构 meta）（[#1134](https://github.com/cocomhub/sproxy/issues/1134)） ([a282c4b](https://github.com/cocomhub/sproxy/commit/a282c4b87cf2e34a3823f14c3c34cbee8f8198ee))
* **server:** 路由表数据化 + 组 router，cloudtasks 自管 URL 子路径（[#1002](https://github.com/cocomhub/sproxy/issues/1002)） ([d1f78e3](https://github.com/cocomhub/sproxy/commit/d1f78e36a6aa05c3d0106fe445ca45a3fd8a18ce))
* **sync,archcheck:** 装饰器能力「编译期契约」（聚合接口 + 全装饰器断言 + 覆盖门禁）（[#1129](https://github.com/cocomhub/sproxy/issues/1129)） ([d3abc1f](https://github.com/cocomhub/sproxy/commit/d3abc1fc8fc50edebbd68eca58fc2c3737457b39))
* **sync:** 新增批量校验「全绿才通过」聚合判定 AllVerified（[#1121](https://github.com/cocomhub/sproxy/issues/1121)） ([f46ed34](https://github.com/cocomhub/sproxy/commit/f46ed3421c691cdaa3ce7ef5945f372acb445a48))
* **tools:** e2echeck 内置 -seed 夹具（替代 build/e2e/seed）([#1069](https://github.com/cocomhub/sproxy/issues/1069)) ([427081b](https://github.com/cocomhub/sproxy/commit/427081bc03d0391966a79cb1ba06a1bce94166d1))
* **tools:** e2echeck 内置 -seed 夹具（替代 build/e2e/seed）+ 文档补记 ([427081b](https://github.com/cocomhub/sproxy/commit/427081bc03d0391966a79cb1ba06a1bce94166d1))
* **tools:** 整合有价值的临时程序为仓库正式工具（e2echeck/uploadperf/mutcheck/regression-audit）([#1068](https://github.com/cocomhub/sproxy/issues/1068)) ([d7bd888](https://github.com/cocomhub/sproxy/commit/d7bd888a07561b74917d632c6a75479ffc810d7f))
* **uploadcore:** 会话失效（31066）自动重建会话并全量重传 ([#1082](https://github.com/cocomhub/sproxy/issues/1082)) ([46db5ae](https://github.com/cocomhub/sproxy/commit/46db5aeaebae78981e061d465103cda0d7c0fd46))
* **volumestate:** 本地卷列举自报 checksum（R46 S2：读 sidecar 并随快照缓存）（[#1110](https://github.com/cocomhub/sproxy/issues/1110)） ([e345899](https://github.com/cocomhub/sproxy/commit/e34589974d53f09070bc2eab31d915ee6bd31518))
* **webui:** 事项导出CSV + 云端任务体积阈值筛选（[#1226](https://github.com/cocomhub/sproxy/issues/1226)） ([23c7168](https://github.com/cocomhub/sproxy/commit/23c71688ac6c936ca6921e7d79d5a0f0b5826060))
* **webui:** 事项按类型筛选 + 云端任务导出TSV + 卡片近 1h 失败趋势（[#1221](https://github.com/cocomhub/sproxy/issues/1221)） ([b247cb7](https://github.com/cocomhub/sproxy/commit/b247cb7cef7a15fb31be03c2afec6151e6e6010c))
* **webui:** 云端任务导入TSV重试（导出→导入闭环）+ 概览存储水位（[#1222](https://github.com/cocomhub/sproxy/issues/1222)） ([4c21e65](https://github.com/cocomhub/sproxy/commit/4c21e6568992b69c407fd46e9fb9906f845835e4))
* **webui:** 云端任务排序 + 控制台键盘导航（[#1225](https://github.com/cocomhub/sproxy/issues/1225)） ([f8f890c](https://github.com/cocomhub/sproxy/commit/f8f890cc69080eea7e134b8efc7ff66e43507e0d))
* **webui:** 云端任务详情/批量重试 + 事项中心「重试下载」（[#1217](https://github.com/cocomhub/sproxy/issues/1217)） ([292940b](https://github.com/cocomhub/sproxy/commit/292940b8282df4b84458d56a9d1eb6aa6c03f863))
* **webui:** 云端任务面板（失败可见 + 一键重试 + 自动刷新）（[#1214](https://github.com/cocomhub/sproxy/issues/1214)） ([8f1e7e9](https://github.com/cocomhub/sproxy/commit/8f1e7e9acccdfe37e663f7b5cb751256b624aac0))
* **webui:** 卡片跳转写深链（可分享视图）+ 云端任务批量取消（[#1224](https://github.com/cocomhub/sproxy/issues/1224)） ([5725bf6](https://github.com/cocomhub/sproxy/commit/5725bf6f961809310f4e94c6e143076b05c80d88))
* **webui:** 失败类别一键批量重试 + 快捷键帮助面板（[#1227](https://github.com/cocomhub/sproxy/issues/1227)） ([f548793](https://github.com/cocomhub/sproxy/commit/f548793be78d3333a6a17fb5206a4bb0fde492af))
* **webui:** 概览卡片 + 云端任务筛选/复制 + 事项批量操作（[#1218](https://github.com/cocomhub/sproxy/issues/1218)） ([63d2fe6](https://github.com/cocomhub/sproxy/commit/63d2fe6dfd79d050ccc921b75213e4cc5ebbd56a))
* **webui:** 概览卡片一键跳转 + 任务分页 + 最近审计流（[#1220](https://github.com/cocomhub/sproxy/issues/1220)） ([ad709c2](https://github.com/cocomhub/sproxy/commit/ad709c2c13f27fff03cfeaabd2bbcfb4518908b1))
* **webui:** 深链携带过滤条件 + 事项行内联详情（[#1223](https://github.com/cocomhub/sproxy/issues/1223)） ([68d1e1d](https://github.com/cocomhub/sproxy/commit/68d1e1d88f1fed89e91202b922ce9ebb1f61a81d))
* **webui:** 监控弹窗改为全屏控制台（侧栏导航 + 深链 + 响应式）（[#1216](https://github.com/cocomhub/sproxy/issues/1216)） ([94d5869](https://github.com/cocomhub/sproxy/commit/94d5869a3abeeb7fd725182a6d0baac44570e35b))


### Fixed

* **ai:** NormalizeTags 按 maxTagRunes 截断每个标签（[#954](https://github.com/cocomhub/sproxy/issues/954)） ([8df4218](https://github.com/cocomhub/sproxy/commit/8df4218cc58f8f9e6215d8a2f41713f5684865ec))
* **ai:** tag 端点缓存写入键与读取键不一致（[#1012](https://github.com/cocomhub/sproxy/issues/1012)） ([499a90e](https://github.com/cocomhub/sproxy/commit/499a90e0912e24b11199c93eaaa773b6cd048d32))
* **archcheck:** R35-c 扫描根改为 moduleRoot，修补只扫 internal/ 的盲区（[#1008](https://github.com/cocomhub/sproxy/issues/1008)） ([540f4fd](https://github.com/cocomhub/sproxy/commit/540f4fdec0ce42645001737d1fb8920de814a6de))
* **archcheck:** R38 解析插件登录面路由，关闭动态注册盲区（[#1007](https://github.com/cocomhub/sproxy/issues/1007)） ([0ceb7fe](https://github.com/cocomhub/sproxy/commit/0ceb7fe3b63495d2ca3a0e998bb8ee19a867ea7c))
* **archcheck:** R38/R35-b 扫描面补 .Handle 注册，修补 12 条路由的分类盲区（[#1006](https://github.com/cocomhub/sproxy/issues/1006)） ([82bdba2](https://github.com/cocomhub/sproxy/commit/82bdba25da9f78f3657ed44b9bda2305b1813e19))
* **archcheck:** 修复 R35-a 审计棘轮扫描面（此前只扫 internal/）（[#967](https://github.com/cocomhub/sproxy/issues/967)） ([8bb3ffc](https://github.com/cocomhub/sproxy/commit/8bb3ffcfdc67f57fa443b0fb331c5dc3a0e36998))
* **baidupcs:** 上传内核多分片 md5 不权威（真实网盘定位）+ 尺寸护栏 + upload_core 配置项 ([1ccd953](https://github.com/cocomhub/sproxy/commit/1ccd95378ca68d16e8a67cdfe6706e94b03a3a79))
* **baidupcs:** 上传内核多分片 md5 不权威（真实网盘定位）+ 尺寸护栏 + upload_core 配置项 ([#1072](https://github.com/cocomhub/sproxy/issues/1072)) ([1ccd953](https://github.com/cocomhub/sproxy/commit/1ccd95378ca68d16e8a67cdfe6706e94b03a3a79))
* **baidupcs:** 人类可读大小不再当字节精确值比较，修「1 MB 写入百度卷恒 500」（[#1184](https://github.com/cocomhub/sproxy/issues/1184)） ([c3f4de5](https://github.com/cocomhub/sproxy/commit/c3f4de5b3909476686ba391ccb45a6123b9707f5))
* **baidupcs:** 修复大文件下载 403 —— Range 块上限 4MiB（根因）+ 下载路径网盘 UA 对齐 ([cd8785b](https://github.com/cocomhub/sproxy/commit/cd8785bbe8377a43a2ff38e19578a6f5655c4912))
* **baidupcs:** 修复大文件下载 403 —— Range 块上限 4MiB（根因）+ 下载路径网盘 UA 对齐（[#1079](https://github.com/cocomhub/sproxy/issues/1079)） ([cd8785b](https://github.com/cocomhub/sproxy/commit/cd8785bbe8377a43a2ff38e19578a6f5655c4912))
* **baidupcs:** 外部二进制调用真正有界（WaitDelay + 进程树终止），修「启动可永久卡死」（[#1175](https://github.com/cocomhub/sproxy/issues/1175)） ([b1abb92](https://github.com/cocomhub/sproxy/commit/b1abb926c77161c02c0b72988afc460bc506b587))
* **baidupcs:** 多分片 md5 校验失败根因修复——秒传刷新必须带会话 uploadid（+ 退避重试） ([598fa07](https://github.com/cocomhub/sproxy/commit/598fa0737428e18a76bf42c3f3910e1363d2aec7))
* **baidupcs:** 多分片 md5 校验失败根因修复——秒传刷新必须带会话 uploadid（+ 退避重试）([#1078](https://github.com/cocomhub/sproxy/issues/1078)) ([598fa07](https://github.com/cocomhub/sproxy/commit/598fa0737428e18a76bf42c3f3910e1363d2aec7))
* **baidupcs:** 大文件上传后可见性轮询等待 + 外部卷目录已存在区分完整/残缺（[#950](https://github.com/cocomhub/sproxy/issues/950)） ([8813288](https://github.com/cocomhub/sproxy/commit/88132888424871e4b5a7b48f043901fde24d5aa6))
* **baidupcs:** 移动假失败修复 + 库上传 fail-closed + 真实网盘行为探针 ([#1056](https://github.com/cocomhub/sproxy/issues/1056)) ([654df16](https://github.com/cocomhub/sproxy/commit/654df163be17653c2c4bf617246878867c0a13aa))
* **baidupcs:** 纠正多分片结论——内容正确、ETag 不可用于判权威（校验语义修正 + 验收口径改为回读） ([463a51c](https://github.com/cocomhub/sproxy/commit/463a51caf30faac76a048d696e804e66beca9b65))
* **baidupcs:** 纠正多分片结论——内容正确、ETag 不可用于判权威（校验语义修正 + 验收口径改为回读）([#1073](https://github.com/cocomhub/sproxy/issues/1073)) ([463a51c](https://github.com/cocomhub/sproxy/commit/463a51caf30faac76a048d696e804e66beca9b65))
* **capacity:** 记账包装透传 seek/ReaderAt，修大文件上传整读内存 OOM（1.5GiB⇒+3.3GB，6GiB⇒+16.5GB）（[#1167](https://github.com/cocomhub/sproxy/issues/1167)） ([71f0133](https://github.com/cocomhub/sproxy/commit/71f013354d70463a336125c079df984aab76c908))
* **cli,secretdata:** 所有子命令统一 silence + 修分块上传 flake ([#1054](https://github.com/cocomhub/sproxy/issues/1054)) ([2919854](https://github.com/cocomhub/sproxy/commit/29198548fd6f7060358cca1018983a9f47d40022))
* **client,server:** 200+JSON null 不得当成功 —— 静默零值防御（[#1105](https://github.com/cocomhub/sproxy/issues/1105)） ([2a311a5](https://github.com/cocomhub/sproxy/commit/2a311a507fdd0c635641f32ce3cc5f5349ce8ab3))
* **client:** 签名临时文件孤儿改为按时间节流清理（修残留累积 64GiB）（[#1089](https://github.com/cocomhub/sproxy/issues/1089)） ([28dcdd9](https://github.com/cocomhub/sproxy/commit/28dcdd90e15f15b50c307112c61d04c65bf3f7b6))
* **cli:** Windows 盘符路径不再被误判为卷 URI，绝对路径上传只取末段（[#1020](https://github.com/cocomhub/sproxy/issues/1020)） ([96a2061](https://github.com/cocomhub/sproxy/commit/96a2061a029948d64b883245d8272b7cd8e59f6a))
* **cli:** 漫游当前目录按 context 隔离，切断跨环境串目录（[#1040](https://github.com/cocomhub/sproxy/issues/1040)） ([f560bc7](https://github.com/cocomhub/sproxy/commit/f560bc72b3e145038f577e87be22b52d0b63bb53))
* **cp:** 同卷复制可省略卷参数，由服务端按文件实际所在卷解析（[#1022](https://github.com/cocomhub/sproxy/issues/1022)） ([b18e483](https://github.com/cocomhub/sproxy/commit/b18e483fc0d344b7de60e4b233a37cee98a78d6e))
* **download:** 修服务端掐断长下载 + 续传强校验同一文件（移除 --resume）([#1055](https://github.com/cocomhub/sproxy/issues/1055)) ([14dd59f](https://github.com/cocomhub/sproxy/commit/14dd59f21e50fd91f0d3a4f187005d2a1388f7cc))
* **download:** 弱网大文件可续传 + CLI 错误不再刷 help ([#1051](https://github.com/cocomhub/sproxy/issues/1051)) ([7a65a70](https://github.com/cocomhub/sproxy/commit/7a65a70e9fc9f9f802ccc0e36ac421fbbb3ce1e9))
* **download:** 强杀续传可靠落盘 + Windows --decrypt 替换重试 ([#1052](https://github.com/cocomhub/sproxy/issues/1052)) ([b84bc0f](https://github.com/cocomhub/sproxy/commit/b84bc0f3cb66c458a8379db57cfc29422eb3e6d3))
* **files:** /upload/status 按 filename 返回服务端阶段进度（含单次上传装配进度回调、进度键口径统一）（[#1165](https://github.com/cocomhub/sproxy/issues/1165)） ([f184db6](https://github.com/cocomhub/sproxy/commit/f184db6345ae512130e59542a24a7e4da6c2279c))
* **files:** list 采用卷自报 checksum（修 list/search 读口径漂移，R46 S1）（[#1098](https://github.com/cocomhub/sproxy/issues/1098)） ([3339c54](https://github.com/cocomhub/sproxy/commit/3339c54b5172571d53aea9a6a91e9fc87637da6a))
* **files:** 分块 complete 的外部卷转存装配写入阶段进度，修「长尾转存只见疑似停滞」（[#1186](https://github.com/cocomhub/sproxy/issues/1186)） ([19e6606](https://github.com/cocomhub/sproxy/commit/19e66066017fba964b2ea4652016ded45de346b2))
* **httpc:** 修复默认池改共享后 4 处「隔离能力遗失」+ 新增 R58 门禁 ([#1063](https://github.com/cocomhub/sproxy/issues/1063)) ([d9a5f67](https://github.com/cocomhub/sproxy/commit/d9a5f678f003e843eb039586e3169f135b019e52))
* **httpc:** 返回的响应体不得被单次尝试 ctx 提前取消（sclient upgrade 真实失败） ([3895337](https://github.com/cocomhub/sproxy/commit/389533781439b9cee733a1cc7137b24fbfd8f8a2))
* **httpc:** 返回的响应体不得被单次尝试 ctx 提前取消（sclient upgrade 真实失败）（[#1080](https://github.com/cocomhub/sproxy/issues/1080)） ([3895337](https://github.com/cocomhub/sproxy/commit/389533781439b9cee733a1cc7137b24fbfd8f8a2))
* **inspect:** 对抗性修复——不读分块内容 / 有界并发探测 / 单遍索引 / 退出码口径（[#1045](https://github.com/cocomhub/sproxy/issues/1045)） ([653cdc2](https://github.com/cocomhub/sproxy/commit/653cdc247d3a4380d47f08437a55bd999d2e56f9))
* **issues:** 待复核块接入自动重试 + 达上限转人工，修「索引说成功但远端 blob 不存在」（[#1188](https://github.com/cocomhub/sproxy/issues/1188)） ([15f6f56](https://github.com/cocomhub/sproxy/commit/15f6f5666e99b42c8d065d6354d20a9fc861ec9d))
* **meta:** 本地卷 sidecar 保存原始文件 mtime ([#1088](https://github.com/cocomhub/sproxy/issues/1088)) ([ab0bab9](https://github.com/cocomhub/sproxy/commit/ab0bab9e303b9c47d3ebad602ecf56cc2327e4c3))
* **metrics:** RecordAuditRotate 的 nil 接收者不再 panic（[#947](https://github.com/cocomhub/sproxy/issues/947)） ([119c078](https://github.com/cocomhub/sproxy/commit/119c0783bf9b966c5695fee60916499ef3ad9d72))
* **pikpak:** keepshare 重定向上限 5→10 + 循环检测（上游链路变更/自跳）([#982](https://github.com/cocomhub/sproxy/issues/982)) ([031e119](https://github.com/cocomhub/sproxy/commit/031e119da9dd53fbd7f64aa1096247ab73b17e5a))
* **s3:** 请求体读取失败必须 400，禁止回落客户端声明哈希（[#948](https://github.com/cocomhub/sproxy/issues/948)） ([e7f1a0d](https://github.com/cocomhub/sproxy/commit/e7f1a0d8aa43ec3278e2ee3c0ef69525a4d83687))
* **sclient:** --insecure/--ca-file 覆盖全部 TLS 面（含传统隧道）与配置全局回落（[#1170](https://github.com/cocomhub/sproxy/issues/1170)） ([54eb77d](https://github.com/cocomhub/sproxy/commit/54eb77d8562c032a4f744358800d5e9304dcc7d2))
* **sclient:** locate 增加 --volume（修「非 cd 卷上下文下恒 400 不可用」）（[#1190](https://github.com/cocomhub/sproxy/issues/1190)） ([d91d5f1](https://github.com/cocomhub/sproxy/commit/d91d5f10c807a9132035b3e2130607309e687da4))
* **sclient:** 根治 NewRootCmd 包级可变状态数据竞争（CI 复发 ≥2 次）+ 全部 flake 组织化清单（[#1130](https://github.com/cocomhub/sproxy/issues/1130)） ([11dea87](https://github.com/cocomhub/sproxy/commit/11dea87ee5753dcaf33fe73c296d0c61baf0bad6))
* **secretdata,baidupcs:** 批量校验按大小分派判据 + 有界化/覆盖写重传（消除「1MB 写 5 分钟+HTTP 500」）（[#1180](https://github.com/cocomhub/sproxy/issues/1180)） ([2dccea2](https://github.com/cocomhub/sproxy/commit/2dccea27b0d34b82c17dc57d4d14922efa346c82))
* **secretdata:** 「远端可见性滞后」不再判失败（计入待复核并成功），修「新目录树必 500」（[#1182](https://github.com/cocomhub/sproxy/issues/1182)） ([3835c13](https://github.com/cocomhub/sproxy/commit/3835c13734a60dfadb8dca79addeab1a7af9e75e))
* **secretdata:** meta blob 上传补 DeferVerify，修「新目录树可见性滞后 ⇒ 上传 meta 失败 ⇒ 写入 500」（[#1183](https://github.com/cocomhub/sproxy/issues/1183)） ([dfd7f6b](https://github.com/cocomhub/sproxy/commit/dfd7f6b804092b271a2a501d320ad60a036a82fc))
* **secretdata:** P1 遗漏的按需加载（P5）—— meta 为 nil 的路径不得报「不存在/元信息缺失」（[#1122](https://github.com/cocomhub/sproxy/issues/1122)） ([0d59cdb](https://github.com/cocomhub/sproxy/commit/0d59cdb5fd770f2ba6429b174501e177c019ac94))
* **secretdata:** 临时目录父链缺失时补建，消除本地 staging 误判导致的写入降级（50MiB 写入 19 分钟回归）（[#1179](https://github.com/cocomhub/sproxy/issues/1179)） ([5177880](https://github.com/cocomhub/sproxy/commit/5177880a94986d129a572cc7698571cefe6154c9))
* **secretdata:** 去重容器名与 meta 盐改确定性派生（消除重复容器/重复 meta）（[#1174](https://github.com/cocomhub/sproxy/issues/1174)） ([d11a2f7](https://github.com/cocomhub/sproxy/commit/d11a2f7cd91277e94c4e524ac9aff5c05e2ce710))
* **secretdata:** 孤儿审计 fail-closed（索引未就绪/覆盖率异常 ⇒ 拒绝出清单）（[#1199](https://github.com/cocomhub/sproxy/issues/1199)） ([c3e44da](https://github.com/cocomhub/sproxy/commit/c3e44da5766c512277994e485b3aa2b8ce048131))
* **secretdata:** 孤儿审计必须覆盖全部 file meta（修误删被引用分块）（[#1206](https://github.com/cocomhub/sproxy/issues/1206)） ([13f08a1](https://github.com/cocomhub/sproxy/commit/13f08a1c3720b4c5e7af77f58615e9d5cb7181e3))
* **secretdata:** 孤儿审计改以磁盘树重建引用集合（修 19,073 个 100% 误判）（[#1200](https://github.com/cocomhub/sproxy/issues/1200)） ([c14d5d7](https://github.com/cocomhub/sproxy/commit/c14d5d733c3cf99cb4f4bf5bc15aae5f86ea6c2f))
* **secretdata:** 改名幂等判定「源已消失即完成」+ 单容器失败不中止整轮 ([#1050](https://github.com/cocomhub/sproxy/issues/1050)) ([8704ffb](https://github.com/cocomhub/sproxy/commit/8704ffb9be7caef3b21ab6bf6bdf03c86489db9e))
* **secretdata:** 本地确定性化 —— 索引快照 nonce 派生 + 分块临时目录复用（避免本地重复存储）（[#1177](https://github.com/cocomhub/sproxy/issues/1177)） ([8b6e532](https://github.com/cocomhub/sproxy/commit/8b6e53222b89408d0dbc263f759ecba61ba3df82))
* **secretdata:** 覆盖写重传前加有界收敛等待（修「延迟可见 ⇒ 重传仍失败 ⇒ HTTP 500」）（[#1181](https://github.com/cocomhub/sproxy/issues/1181)） ([bc553a6](https://github.com/cocomhub/sproxy/commit/bc553a6fd30ab025d765f19261e8b10490dc34f9))
* **server:** Handlers.Close 关闭 per-owner 校验台账，修「Close 后仍写租户 meta」（[#1038](https://github.com/cocomhub/sproxy/issues/1038)） ([5f16b0c](https://github.com/cocomhub/sproxy/commit/5f16b0cde134f0f4d73a9bbff911bea89d23d6fe))
* **server:** 修复模式串与具体路径不匹配导致的 500/越权，并补装配面回归（[#1018](https://github.com/cocomhub/sproxy/issues/1018)） ([92a4a9d](https://github.com/cocomhub/sproxy/commit/92a4a9d0b256236e61528ee4a803f89bbbc4a682))
* **server:** 恢复 [#927](https://github.com/cocomhub/sproxy/issues/927) 遗失的 TestConfigValidate_MaintenanceWindow 并加测试完整性门禁（[#940](https://github.com/cocomhub/sproxy/issues/940)） ([8d3e28f](https://github.com/cocomhub/sproxy/commit/8d3e28f3c0b9130b9b3538c5b8f4872401f8b1d4))
* **server:** 未指定卷导出返回 403 而非 500（[#1019](https://github.com/cocomhub/sproxy/issues/1019)） ([2c9bf9a](https://github.com/cocomhub/sproxy/commit/2c9bf9a2884843131728db934084d1583eb521a4))
* **shardseal:** 冻结容器名派生映射（回退拒绝采样）+ 金值回归测试 ([#1049](https://github.com/cocomhub/sproxy/issues/1049)) ([e4b9c34](https://github.com/cocomhub/sproxy/commit/e4b9c34df78f5f7d4311e8f3f4c38162cf28186a))
* **sync,volume:** 补齐 10 个装饰器对新可选能力 ChecksumProvider 的转发（否则 P5 收益归零）（[#1128](https://github.com/cocomhub/sproxy/issues/1128)） ([8ba8d1a](https://github.com/cocomhub/sproxy/commit/8ba8d1aea1362117708449e351d0f89aefaf7ae4))
* **syncmgr:** 持久化目录必须是绝对路径（修复 pkg/server/alice 残留）（[#977](https://github.com/cocomhub/sproxy/issues/977)） ([4e67aaa](https://github.com/cocomhub/sproxy/commit/4e67aaa635bc12cdd421ff763f9b356176cc1776))
* **sync:** 孤儿审计能力纳入 DecoratorCapabilities 并全包装器转发（[#1198](https://github.com/cocomhub/sproxy/issues/1198)） ([9fbe38f](https://github.com/cocomhub/sproxy/commit/9fbe38f058cb43096f220212d2468b16bb7d3503))
* **temp:** 临时文件泄露治理（固定目录 + 启动/周期清理 + multipart RemoveAll + 配额对账维度）（[#969](https://github.com/cocomhub/sproxy/issues/969)） ([5a1af08](https://github.com/cocomhub/sproxy/commit/5a1af0875ecd7ef1566556a485d448ad20f3efff))
* **test:** 测试临时目录不再残留（%TEMP% 累积约 1,900 个目录）（[#979](https://github.com/cocomhub/sproxy/issues/979)） ([d18c033](https://github.com/cocomhub/sproxy/commit/d18c03389643e103f0e375a88fc5f8f65a266beb))
* **tunnel:** 消除 TestGetBuf_PutBuf 的数据竞争（读已归还池 buffer）—— flake C 根治（[#1140](https://github.com/cocomhub/sproxy/issues/1140)） ([6fc7edf](https://github.com/cocomhub/sproxy/commit/6fc7edf255766e044cc8cc5faaccdded4c090856))
* **verify:** 按卷巡检真正生效（volName 过滤 + 不误隔离其它卷）（[#956](https://github.com/cocomhub/sproxy/issues/956)） ([5e69808](https://github.com/cocomhub/sproxy/commit/5e69808d060aa479e3a3bde2f59cc1be918f005f))
* **webui:** 卷路径下刷新页面丢失 volume 导致列表为空（[#1215](https://github.com/cocomhub/sproxy/issues/1215)） ([3efedcc](https://github.com/cocomhub/sproxy/commit/3efedcc523da922f43b9b3c3b2eaa8884b04a543))


### Changed

* **agent-rules:** 记录「功能开工前必须探索到代码行」纪律 + 能力不遗失验收清单 ([#1064](https://github.com/cocomhub/sproxy/issues/1064)) ([34f1ca2](https://github.com/cocomhub/sproxy/commit/34f1ca2a09b6725cf7800269ecfedfe36d13e121))
* **agents:** worktree 由「默认禁用」改为「强制使用」，并绝对禁止直接修改主库工作区（[#1151](https://github.com/cocomhub/sproxy/issues/1151)） ([898e99c](https://github.com/cocomhub/sproxy/commit/898e99cccddd5a52d9cf2a2c92ed00cbb48fca56))
* **ai:** 写入门禁铁律+决策流程；明确 AGENTS.md 为权威源；清理 README 残留并实测核对准确性（[#1145](https://github.com/cocomhub/sproxy/issues/1145)） ([b7cbfd5](https://github.com/cocomhub/sproxy/commit/b7cbfd5029f5ff387fc1d10fd7b0bed74baaad79))
* **api:** 补云端任务/AI/通知等 17 个端点文档（[#1011](https://github.com/cocomhub/sproxy/issues/1011)） ([58629e7](https://github.com/cocomhub/sproxy/commit/58629e7f747604c73fbfeeb09e29ffad1ce827b5))
* **api:** 补控制台能力速查（[#1219](https://github.com/cocomhub/sproxy/issues/1219)） ([812bf3e](https://github.com/cocomhub/sproxy/commit/812bf3eef1d4408c4e49c9bf09c1d288a016c709))
* **api:** 补齐剩余 41 条路由文档并修复 R55 终态缺陷（[#1014](https://github.com/cocomhub/sproxy/issues/1014)） ([f9a8e5b](https://github.com/cocomhub/sproxy/commit/f9a8e5be42461071c07e635bbe3548104da06251))
* **archcheck:** 变异审计第二批门禁（R35-b/R47/R53/R54），结论写入索引（[#1029](https://github.com/cocomhub/sproxy/issues/1029)） ([ff69f13](https://github.com/cocomhub/sproxy/commit/ff69f13f4bf691328e7fcf25d6c5aa23a5922173))
* **archcheck:** 新增 R56 门禁索引防腐化门禁，并变异验证 R25/R26/R27 扫描面可信（[#1027](https://github.com/cocomhub/sproxy/issues/1027)） ([d408c54](https://github.com/cocomhub/sproxy/commit/d408c54434f64bb8b44d763ddd2aeb3d0a57de35))
* **architecture:** 回填 P2 交付结果与总体度量（[#998](https://github.com/cocomhub/sproxy/issues/998)） ([b20d1b4](https://github.com/cocomhub/sproxy/commit/b20d1b4f7583633486aeab141c4fea317fbffd3b))
* **architecture:** 补齐 S9–S13 切片记录并写明剩余三块的收敛判据（[#938](https://github.com/cocomhub/sproxy/issues/938)） ([f6a85ac](https://github.com/cocomhub/sproxy/commit/f6a85acd8d3e4e6a8e586285dec015853fd6aec7))
* **architecture:** 记录 P1-a/b/c 交付结果与 cloudtasks 最终形态（[#976](https://github.com/cocomhub/sproxy/issues/976)） ([4e74899](https://github.com/cocomhub/sproxy/commit/4e7489992d4f62616035b844333060307f916f42))
* **archive:** designs 批次 A 归档 22 篇（已落地且已提炼）+ 消除断链（[#1156](https://github.com/cocomhub/sproxy/issues/1156)） ([19ce78d](https://github.com/cocomhub/sproxy/commit/19ce78d9cf9e4c3bb95bad2ec0375a904ea6369b))
* **archive:** designs 批次 B 归档 14 篇（已落地且已提炼）+ 消除断链（[#1157](https://github.com/cocomhub/sproxy/issues/1157)） ([bb9cfe4](https://github.com/cocomhub/sproxy/commit/bb9cfe4ef449ffb39d62366cd1db662c75e0f186))
* **archive:** designs 批次 C 归档 7 篇 + 补 6 项权威文档（[#1159](https://github.com/cocomhub/sproxy/issues/1159)） ([d2562c0](https://github.com/cocomhub/sproxy/commit/d2562c009f5b2bf048d294184082bd154ecfac8d))
* **archive:** designs 批次 D 归档 4 篇 + 补 3 项权威文档（含 6 篇 WebUI 未实现判定）（[#1160](https://github.com/cocomhub/sproxy/issues/1160)） ([c7f3c44](https://github.com/cocomhub/sproxy/commit/c7f3c4405acc8a4d25c9ced8069b2c3250ade6bb))
* **archive:** designs 批次 E 归档 14 篇 + 补 4 项权威文档（大体积设计）（[#1161](https://github.com/cocomhub/sproxy/issues/1161)） ([e09eccd](https://github.com/cocomhub/sproxy/commit/e09eccd337798a39e2d21c63b235c9e41f02561c))
* **archive:** designs 批次 F 归档 12 篇 + 补权威文档（派生状态/装配/路由族）（[#1162](https://github.com/cocomhub/sproxy/issues/1162)） ([bcc3eb4](https://github.com/cocomhub/sproxy/commit/bcc3eb4bc8b8e0cc084a0387fd5e0bd5e0124da4))
* **archive:** designs 试点批次归档 7 篇（已落地且已提炼）+ 消除断链（[#1155](https://github.com/cocomhub/sproxy/issues/1155)） ([c2944fb](https://github.com/cocomhub/sproxy/commit/c2944fbc7306b73291d82e2046f3bc43a9bc390b))
* **archive:** 整理 plans/specs（精简归档）+ 知识库定稿 cocomhub/knowledge（三仓库通用）（[#1152](https://github.com/cocomhub/sproxy/issues/1152)） ([487673e](https://github.com/cocomhub/sproxy/commit/487673ea23af543e3da756700003c33b799a8010))
* **archive:** 补齐 10 项权威文档并归档对应设计稿（保留篇目清零）（[#1158](https://github.com/cocomhub/sproxy/issues/1158)） ([6f6c696](https://github.com/cocomhub/sproxy/commit/6f6c6969cf685cbd6a58f979766343f271e060df))
* **audit:** R35-b 补齐 6 条场景证据（pending 42→36）并使门禁识别非导出动作常量（[#1095](https://github.com/cocomhub/sproxy/issues/1095)） ([879bd60](https://github.com/cocomhub/sproxy/commit/879bd60e3fe756198f37ed57c866f97cea6e700e))
* **baidupcs:** e2e 用例的真实网盘根路径改由 env 传入（AGENTS 21b 合规）（[#1147](https://github.com/cocomhub/sproxy/issues/1147)） ([7342761](https://github.com/cocomhub/sproxy/commit/73427619a15b7dacd3b95a9af8f935d12b3cd97a))
* **baidupcs:** L2 契约层把上传协议三条事实锁进 CI + adapter 依赖收窄 ([#1060](https://github.com/cocomhub/sproxy/issues/1060)) ([76e94d3](https://github.com/cocomhub/sproxy/commit/76e94d390d6e5f67629ca8f348c90ace20be5129))
* **baidupcs:** 补真实网盘 e2e——新目录树批量上传（PutDeferred）+ 批量延迟校验（VerifyMany） ([c08580a](https://github.com/cocomhub/sproxy/commit/c08580a7e3c87d6f029006e9d5334fc9947d64d3))
* **baidupcs:** 补真实网盘 e2e——新目录树批量上传（PutDeferred）+ 批量延迟校验（VerifyMany）([#1074](https://github.com/cocomhub/sproxy/issues/1074)) ([c08580a](https://github.com/cocomhub/sproxy/commit/c08580a7e3c87d6f029006e9d5334fc9947d64d3))
* **baidupcs:** 记录「对齐 ETag 语义（方案 B）」的 3 组真实网盘逆向实验 + 诊断用例 ([e6ef55c](https://github.com/cocomhub/sproxy/commit/e6ef55c0a7cca393dc77723dd73b6cd7ae0d5671))
* **baidupcs:** 记录「对齐 ETag 语义（方案 B）」的 3 组真实网盘逆向实验 + 诊断用例 ([#1077](https://github.com/cocomhub/sproxy/issues/1077)) ([e6ef55c](https://github.com/cocomhub/sproxy/commit/e6ef55c0a7cca393dc77723dd73b6cd7ae0d5671))
* **cipherstream:** 分块加密帧格式收敛为唯一实现 + R59 跨实现互解锁 ([#1066](https://github.com/cocomhub/sproxy/issues/1066)) ([8767eff](https://github.com/cocomhub/sproxy/commit/8767effaf6d573f3655f67ff797aa49c5bdf33b4))
* **ci:** 归档并行 PR 三条硬教训（不拆过细 / 合并前必 rebase / 删分支前查 state）+ flake 治理纪律（[#1141](https://github.com/cocomhub/sproxy/issues/1141)） ([ef15e6a](https://github.com/cocomhub/sproxy/commit/ef15e6a4992309cee8c5e31434a08d611430e966))
* **ci:** 补记 paths-ignore 验证记录（本 PR 即验证样本：只改 docs/ 跳过完整 CI）（[#1125](https://github.com/cocomhub/sproxy/issues/1125)） ([404cb5b](https://github.com/cocomhub/sproxy/commit/404cb5b3704f7e23e926c7d44ca910b7c6bac1bb))
* **cloud:** 停止/等待判据放宽到 30s，修满载下的假红（[#1013](https://github.com/cocomhub/sproxy/issues/1013)） ([1c82b6b](https://github.com/cocomhub/sproxy/commit/1c82b6b577f953e07f82c7e32dd5b7e7262705ce))
* **crypto:** 分块加密帧格式收敛为唯一实现 pkg/cipherstream（删除 3 份复制）（[#1039](https://github.com/cocomhub/sproxy/issues/1039)） ([4072c75](https://github.com/cocomhub/sproxy/commit/4072c755e76bfdc116db7803cf23cb5695af8472))
* **deps:** bump actions/cache from 4.3.0 to 6.1.0 ([#992](https://github.com/cocomhub/sproxy/issues/992)) ([a5c924b](https://github.com/cocomhub/sproxy/commit/a5c924b214f610ad652f6dfc57345c7dd248d1d4))
* **deps:** bump actions/download-artifact from 8.0.1 to 8.0.2 ([#993](https://github.com/cocomhub/sproxy/issues/993)) ([28e8d84](https://github.com/cocomhub/sproxy/commit/28e8d8497f7e105ef7b903d02d34eb4412f66fd1))
* **deps:** bump actions/upload-artifact from 7.0.1 to 7.0.2 ([#990](https://github.com/cocomhub/sproxy/issues/990)) ([213dce1](https://github.com/cocomhub/sproxy/commit/213dce12bb4a1e20d11c79a6190078644deeae0a))
* **deps:** bump sonarsource/sonarqube-scan-action from 8.2.2 to 8.4.0 ([#991](https://github.com/cocomhub/sproxy/issues/991)) ([2b6dd7d](https://github.com/cocomhub/sproxy/commit/2b6dd7d5c0d9cbc82e9766aebce0582d5181f3c6))
* **design:** checksum 单源化方案深析与处理建议（含实测读/写放大数据）（[#1166](https://github.com/cocomhub/sproxy/issues/1166)） ([eeeb5b3](https://github.com/cocomhub/sproxy/commit/eeeb5b359ede3bdac2b08ac93b63f130ffe2dd60))
* **design:** checksum 台账只读化读路径口径裁定（视图自报优先 + 台账兜底）（[#1094](https://github.com/cocomhub/sproxy/issues/1094)） ([141b21d](https://github.com/cocomhub/sproxy/commit/141b21d90ec044edfbac43f04f00bbd9dd0a35e8))
* **design:** cloudtasks 依赖映射（30→≤8 接口）（[#966](https://github.com/cocomhub/sproxy/issues/966)） ([2299d0e](https://github.com/cocomhub/sproxy/commit/2299d0e89aa29a30ff8cb2ae9ed6e638f4560988))
* **design:** secretdata 真实存储审查能力（volume trace / explain）设计（[#1041](https://github.com/cocomhub/sproxy/issues/1041)） ([caca3e2](https://github.com/cocomhub/sproxy/commit/caca3e249ad44d7f1c70e0f6ae11cc7d203f1947))
* **design:** 两份索引/缓存设计交叉引用——划清「快照热/冷分层」与「目录 checksum 索引（dirindex）」边界（[#1123](https://github.com/cocomhub/sproxy/issues/1123)） ([b238ebd](https://github.com/cocomhub/sproxy/commit/b238ebdb55cdba5644880cf0c751b6da10a13f44))
* **design:** 云端下载可见性/重试/成功率设计（[#1208](https://github.com/cocomhub/sproxy/issues/1208)） ([16a3caa](https://github.com/cocomhub/sproxy/commit/16a3caa5f38bf94fe1c01931d9d46a87fa4afa04))
* **design:** 云端下载方案 P1–P5 落地记录（[#1213](https://github.com/cocomhub/sproxy/issues/1213)） ([d91bdac](https://github.com/cocomhub/sproxy/commit/d91bdacede4f4123628b78e7817663f90d876618))
* **design:** 剩余装配根优化设计（T1/T2/T3）（[#989](https://github.com/cocomhub/sproxy/issues/989)） ([9c0891c](https://github.com/cocomhub/sproxy/commit/9c0891c0114fb04d8ccaf4c7c094a6b9c649cd3d))
* **design:** 核实配额覆盖面（三路径均已覆盖）+ 订正 §7.12（[#1149](https://github.com/cocomhub/sproxy/issues/1149)） ([b273041](https://github.com/cocomhub/sproxy/commit/b273041928b9d9b48c4849931602fbcb9ef3b422))
* **design:** 确定性 blob 收敛加密（S1/S2/S3）设计与审计结论（[#1173](https://github.com/cocomhub/sproxy/issues/1173)） ([ad0f72c](https://github.com/cocomhub/sproxy/commit/ad0f72c6a77e00055ef48e5b2a8e616ad3fb9e62))
* **design:** 装配层策略对象抽取（volume.Router / quota.Settlement / cloudtasks）（[#957](https://github.com/cocomhub/sproxy/issues/957)） ([74a884c](https://github.com/cocomhub/sproxy/commit/74a884cf9baf81bfd1f06ebf2f0513ce69f080d7))
* **design:** 路由注册下放与 URL 命名规范化设计（[#1003](https://github.com/cocomhub/sproxy/issues/1003)） ([8dcf5d2](https://github.com/cocomhub/sproxy/commit/8dcf5d2646bf7dc46647fa2f40be558272ac35a5))
* **dev-tools:** 补记分支/工作区清理流程与 3 个实测陷阱 ([#1070](https://github.com/cocomhub/sproxy/issues/1070)) ([4a38033](https://github.com/cocomhub/sproxy/commit/4a38033a936f507b290a5c2ead8209bb1ab7f75d))
* **download:** 分块下载降内存 + 本地卷带宽限速 + CLI 错误输出收口 ([#1053](https://github.com/cocomhub/sproxy/issues/1053)) ([0d98672](https://github.com/cocomhub/sproxy/commit/0d986724016550289511142b03e2a7a8372695ef))
* **e2e:** 修复 upgrade 重试复用 exec.Cmd 导致的 "exec: already started" flake（[#1032](https://github.com/cocomhub/sproxy/issues/1032)） ([fd0f456](https://github.com/cocomhub/sproxy/commit/fd0f4560cc73f04aa44160f95e6178f6cda6f4e5))
* **e2e:** 新增「分类表声明 = 鉴权实际生效」行为门禁，并修正 /metrics 分类口径（[#1031](https://github.com/cocomhub/sproxy/issues/1031)） ([f2e3ae8](https://github.com/cocomhub/sproxy/commit/f2e3ae88b030bea0fe7a55169dea60b64f24000e))
* **e2e:** 路由冒烟门禁（遍历分类表，禁止 5xx/接线错误）+ 修复 secret 读取缺失 500（[#1021](https://github.com/cocomhub/sproxy/issues/1021)） ([f066fc4](https://github.com/cocomhub/sproxy/commit/f066fc4b10773190c98fc9d22daa81f94cc0dff0))
* **external-deps:** 去掉对未入库脚本的引用，改指向入库的 e2e 用例（[#1150](https://github.com/cocomhub/sproxy/issues/1150)） ([36870ca](https://github.com/cocomhub/sproxy/commit/36870ca72b5460b29d6db4287cf985b9d42ed26c))
* **external-deps:** 登记「百度 ls -l 大小是人类可读值（2 位小数）」及其判据要求（[#1185](https://github.com/cocomhub/sproxy/issues/1185)） ([c1401d2](https://github.com/cocomhub/sproxy/commit/c1401d2fc924ea75778022edd5d735bd9d0c0dfd))
* **files:** list 视图路径台账改惰性获取（避免每次列表触发全卷重建）（[#1169](https://github.com/cocomhub/sproxy/issues/1169)） ([8e29606](https://github.com/cocomhub/sproxy/commit/8e29606e057e2a41ac67a80dba4381ceecb844d6))
* **files:** 多卷列举改为「取数有界并发 + 归并保序」（P0.2）（[#1171](https://github.com/cocomhub/sproxy/issues/1171)） ([fbea3a2](https://github.com/cocomhub/sproxy/commit/fbea3a2fdab69e7d0acfb58a90221ced37948826))
* **files:** 补限速包装器与分块读取的契约测试（[#1033](https://github.com/cocomhub/sproxy/issues/1033)） ([963fac5](https://github.com/cocomhub/sproxy/commit/963fac500adafd13532836885d248369d5cc5a50))
* **files:** 重建期 sidecar 读改有界并发（P0.4，实测 2.9×）+ 性能项决策记录（[#1172](https://github.com/cocomhub/sproxy/issues/1172)） ([c2d7371](https://github.com/cocomhub/sproxy/commit/c2d7371efe2896b3630f92c513ed954cfa5ddbc5))
* **gates:** R27 清理陈旧登记并修正 root.go 登记理由（[#1096](https://github.com/cocomhub/sproxy/issues/1096) 后现状）（[#1100](https://github.com/cocomhub/sproxy/issues/1100)） ([36a5e5d](https://github.com/cocomhub/sproxy/commit/36a5e5dee64bf822a26b1f8a95f5a53c7c9febfa))
* **gates:** 削减棘轮基线（R27/R28/R51/R57/R18）并清理陈旧登记（[#1093](https://github.com/cocomhub/sproxy/issues/1093)） ([62d1180](https://github.com/cocomhub/sproxy/commit/62d118059ff4f0ae5246524483786f512e22d984))
* **gates:** 回填 23 条未登记的门禁索引（[#1010](https://github.com/cocomhub/sproxy/issues/1010)） ([2e0577d](https://github.com/cocomhub/sproxy/commit/2e0577d7fee64e65b419889601c48755bf34c018))
* **gates:** 登记 R49 测试注释悬空与 R50 测试数量棘轮（[#942](https://github.com/cocomhub/sproxy/issues/942)） ([2d821bf](https://github.com/cocomhub/sproxy/commit/2d821bf9c264df933db0e61df7fa2980dfa2c26a))
* **github:** 恢复 docs/md 到 pull_request.paths-ignore（纯文档 PR 秒合并）+ 修正机制归因（[#1124](https://github.com/cocomhub/sproxy/issues/1124)） ([24c43a2](https://github.com/cocomhub/sproxy/commit/24c43a29543a2e11644cda45dcc8f089a7d20cd5))
* **httpc:** 全量回归审计结论（每个 PR 逐一确认）+ notify 共享池取舍记录 ([ed02870](https://github.com/cocomhub/sproxy/commit/ed0287086d9470f6f365f27f493088ee74502beb))
* **httpc:** 全量回归审计结论（每个 PR 逐一确认）+ notify 共享池取舍记录 ([#1065](https://github.com/cocomhub/sproxy/issues/1065)) ([ed02870](https://github.com/cocomhub/sproxy/commit/ed0287086d9470f6f365f27f493088ee74502beb))
* **httpc:** 存量 HTTP 构造点与重复退避统一收敛到基座（46 处，基线 37→1）([#1058](https://github.com/cocomhub/sproxy/issues/1058)) ([31cf9f4](https://github.com/cocomhub/sproxy/commit/31cf9f44c204b50ac0af9ba66141ee8adffa88ce))
* **iocopy:** ctx 感知拷贝收敛为唯一实现 internal/iocopy（[#1035](https://github.com/cocomhub/sproxy/issues/1035)） ([941a071](https://github.com/cocomhub/sproxy/commit/941a071f5ee66bf4d2756641c9d408b9fb7b3ddf))
* **issues:** 事项修复目标改经统一卷视图 + 装饰链穿透（消除 R27 最后一条后端直连）（[#1102](https://github.com/cocomhub/sproxy/issues/1102)） ([d0e6d70](https://github.com/cocomhub/sproxy/commit/d0e6d703e9e7f01308306eb012ac7492e5328f26))
* **memory:** 记录 server 治理切片系列终态与剩余三块判据（[#939](https://github.com/cocomhub/sproxy/issues/939)） ([f0331ae](https://github.com/cocomhub/sproxy/commit/f0331aed9bdf3b478f994b0e9e88bfbb6e53793d))
* **memory:** 记录切片覆盖率基线与补测纪律、R49-R52 门禁（[#949](https://github.com/cocomhub/sproxy/issues/949)） ([91a2995](https://github.com/cocomhub/sproxy/commit/91a299566f2f742bf9ae5c62dd751cfb43d834b0))
* **metrics:** 删除废弃的 skipped_oversize 上传内核计数口径 ([#1084](https://github.com/cocomhub/sproxy/issues/1084)) ([d25ae0b](https://github.com/cocomhub/sproxy/commit/d25ae0b76d8c159f88b9d05f5405093f3d81c79f))
* **perf:** R14 条件轮询改走 testutil.WaitForBool（固定等待 61→57）（[#1103](https://github.com/cocomhub/sproxy/issues/1103)） ([9c022f8](https://github.com/cocomhub/sproxy/commit/9c022f8a8f2ab199ebf6293c970a91c640802fee))
* **perf:** R18 串行并行化批次 3+4（1631→1426）（[#1104](https://github.com/cocomhub/sproxy/issues/1104)） ([1a3a9b0](https://github.com/cocomhub/sproxy/commit/1a3a9b0c54ceb388bfa63e2597ec14b38a5cf36d))
* **perf:** R18 串行批次 1 并行化 104 例（1825→1721）（[#1097](https://github.com/cocomhub/sproxy/issues/1097)） ([27b202b](https://github.com/cocomhub/sproxy/commit/27b202b2fe0d46c613f8234790fdab5b86cf49a3))
* **perf:** R18 串行批次 2 并行化 85 例（httptest 类，1721→1631）（[#1099](https://github.com/cocomhub/sproxy/issues/1099)） ([b5991fd](https://github.com/cocomhub/sproxy/commit/b5991fd521d15453b71dd708c3e286b410d88c50))
* **perf:** R18 串行批次 5 并行化 140 例（1426→1286）（[#1106](https://github.com/cocomhub/sproxy/issues/1106)） ([3b00713](https://github.com/cocomhub/sproxy/commit/3b00713010c17ad61c5ed9e679fe4bbb57f15fa7))
* **perf:** R18 串行批次 6 并行化 127 例（1286→1159）（[#1109](https://github.com/cocomhub/sproxy/issues/1109)） ([98c0ca7](https://github.com/cocomhub/sproxy/commit/98c0ca726a526652740c3a228a01f056fda87480))
* **perf:** R18 串行批次 7 并行化 85 例（1159→1075）（[#1111](https://github.com/cocomhub/sproxy/issues/1111)） ([ecdc155](https://github.com/cocomhub/sproxy/commit/ecdc1553d44f91f71205cae2c122ace69c1a17cc))
* **perf:** R18 串行批次 8 并行化 110 例（1075→965）+ 覆盖探针下限同步下调（[#1112](https://github.com/cocomhub/sproxy/issues/1112)） ([b4a323e](https://github.com/cocomhub/sproxy/commit/b4a323e7a96e76946584d53c2da4c21cf730ba93))
* **perf:** R18 串行批次 9 并行化 101 例（965→865）；并评估「meta 单源 + 目录 checksum 索引」方案（[#1114](https://github.com/cocomhub/sproxy/issues/1114)） ([c89e7eb](https://github.com/cocomhub/sproxy/commit/c89e7ebe8f633bc9560ebaec70def6bef352ff4a))
* **pikpak:** 锁定 keepshare 跟随链必须保留 magnet 参数 ([#1085](https://github.com/cocomhub/sproxy/issues/1085)) ([fd1c09e](https://github.com/cocomhub/sproxy/commit/fd1c09e38b78b8cdba5024c73c0e15a33dd6fe14))
* **pipe,httpc:** 收敛 pikpak/downloader/selfupdate/notify 的重复重试与客户端使用 ([#1061](https://github.com/cocomhub/sproxy/issues/1061)) ([91c7153](https://github.com/cocomhub/sproxy/commit/91c715349084c1daac78435a0e693752bd4eebbf))
* **remotefs:** 只读/写面共用一份 accept 循环（[#1015](https://github.com/cocomhub/sproxy/issues/1015)） ([20c93f7](https://github.com/cocomhub/sproxy/commit/20c93f77ddeecef9305b5e55f9e8b1d4c468b0fb))
* **roadmap:** 历史规划提炼后移除，roadmap 1309→321 行（保留紧凑 Backlog）（[#1163](https://github.com/cocomhub/sproxy/issues/1163)） ([0ba6c53](https://github.com/cocomhub/sproxy/commit/0ba6c53dd0caf8477033981f32ad441e2c9c8fd0))
* **s3:** 补 10 个失败路径测试（覆盖率 92.7%→97.5%） ([f367666](https://github.com/cocomhub/sproxy/commit/f3676668b845bf3e65de2a1290635060ca623aba))
* **s3:** 补 10 个失败路径测试（覆盖率 92.7%→97.5%）([#1071](https://github.com/cocomhub/sproxy/issues/1071)) ([f367666](https://github.com/cocomhub/sproxy/commit/f3676668b845bf3e65de2a1290635060ca623aba))
* **sclient:** 孤儿审计改为 `volume orphans` 子命令（[#1197](https://github.com/cocomhub/sproxy/issues/1197)） ([461ed5d](https://github.com/cocomhub/sproxy/commit/461ed5dfbe25b854d4374e9cc1b18ba115fde628))
* **secretdata:** meta blob 改「暂存+延迟上传」并纳入批量校验，修「1 MB 写入百度卷 300s」（[#1187](https://github.com/cocomhub/sproxy/issues/1187)） ([1286dc5](https://github.com/cocomhub/sproxy/commit/1286dc59186fcdcb82c05d228fb13e44236a772e))
* **secretdata:** P4 预热改为经后端句柄暴露能力（不再直连 FS，R27 登记已撤销）（[#1144](https://github.com/cocomhub/sproxy/issues/1144)） ([c05bbdf](https://github.com/cocomhub/sproxy/commit/c05bbdf3068c9bc8a31ef4c9d6cf820a7ab54ef9))
* **secretdata:** 块级并发上传 + 批量延迟校验 + 新目录可见性修复 ([#1042](https://github.com/cocomhub/sproxy/issues/1042)) ([92489e1](https://github.com/cocomhub/sproxy/commit/92489e19a11b65b921f0d4db4abf44fb4c410604))
* **secretdata:** 外部卷启动从 20-30 分钟降到 14 秒（轻量列举 + 索引快照 + meta 缓存）（[#943](https://github.com/cocomhub/sproxy/issues/943)） ([93d69b0](https://github.com/cocomhub/sproxy/commit/93d69b0c93d9b0d9e37d8d988ac4352c6f0728e7))
* **secretdata:** 孤儿审计按容器有界并发（[#1201](https://github.com/cocomhub/sproxy/issues/1201)） ([07d7135](https://github.com/cocomhub/sproxy/commit/07d7135d3055ae951ed79278a9660b741ddafc5b))
* **secretdata:** 孤儿审计直接用索引键读 meta（免 895 次容器列举）（[#1202](https://github.com/cocomhub/sproxy/issues/1202)） ([c8c528c](https://github.com/cocomhub/sproxy/commit/c8c528ca19213e35e5832b69bccd848dfb4db737))
* **secretdata:** 批量校验窗口 15s → 2s，修「每写一个新目录 +15s」（[#1192](https://github.com/cocomhub/sproxy/issues/1192)） ([f78d98d](https://github.com/cocomhub/sproxy/commit/f78d98d8e05f24db10dab7cd90fdac81ad4dbe68))
* **secretdata:** 索引快照 gzip 直连解码（解压 buffer 不再物化），启动内存峰值降为约 1/3（[#1116](https://github.com/cocomhub/sproxy/issues/1116)） ([5950d27](https://github.com/cocomhub/sproxy/commit/5950d27b7eaa333691ef942fe689996139c95932))
* **secretdata:** 索引快照内存优化 —— 进程内缓存 + 原地解密（P0 内存/OOM 根因）（[#1113](https://github.com/cocomhub/sproxy/issues/1113)） ([563fe72](https://github.com/cocomhub/sproxy/commit/563fe72fd7064bce5534b1da4915f5d1c3e1588e))
* **secretdata:** 补 P3 并发上限实测曲线（并发 4 后吞吐饱和，内存才是瓶颈）（[#1133](https://github.com/cocomhub/sproxy/issues/1133)） ([d9c6a5c](https://github.com/cocomhub/sproxy/commit/d9c6a5cc0abadf90b526f43eaf99b14e22639601))
* **secretdata:** 量化 L1b 预算与批量命中率——实测修正 §4.3「第二次全命中」乐观假设（[#1126](https://github.com/cocomhub/sproxy/issues/1126)） ([17e5e2e](https://github.com/cocomhub/sproxy/commit/17e5e2e3b5e708b9075376fdf11dd5c59b2af347))
* **server:** ai 包内单测（覆盖率 15.3%→98.4%）（[#952](https://github.com/cocomhub/sproxy/issues/952)） ([cd01bc6](https://github.com/cocomhub/sproxy/commit/cd01bc6a1ab9f284e14288f5c606b6a8c91d71b4))
* **server:** AI 域下沉 pkg/server/ai（EventSource 依赖倒置）（[#931](https://github.com/cocomhub/sproxy/issues/931)） ([ac98762](https://github.com/cocomhub/sproxy/commit/ac987626f751182f8123fba49672fbce74a1ce14))
* **server:** alerts 包内单测（覆盖率 69.0%→100%）（[#958](https://github.com/cocomhub/sproxy/issues/958)） ([f02ac22](https://github.com/cocomhub/sproxy/commit/f02ac22cdb7e0bb9e55a58445a02020149dcdc41))
* **server:** archive 包内单测（覆盖率 69.1%→96.4%）（[#959](https://github.com/cocomhub/sproxy/issues/959)） ([1716744](https://github.com/cocomhub/sproxy/commit/1716744df7692b5a1af1df85e1ea554f22476e6e))
* **server:** checksum 巡检下沉 pkg/server/verify（摘要统一 checksum.File）（[#934](https://github.com/cocomhub/sproxy/issues/934)） ([2c2c851](https://github.com/cocomhub/sproxy/commit/2c2c85175e781daf3f5ee796a688a138cc473a32))
* **server:** cloudtasks 包内单测（覆盖率 39.3%→95.4%）（[#981](https://github.com/cocomhub/sproxy/issues/981)） ([badbece](https://github.com/cocomhub/sproxy/commit/badbece0f4ba958ccd198d06bdebb8606a7013c7))
* **server:** config 包内单测（覆盖率 80.7%→99.5%）（[#985](https://github.com/cocomhub/sproxy/issues/985)） ([0f4ce73](https://github.com/cocomhub/sproxy/commit/0f4ce731d14bc7195160e2c7675a2e9f3f1b4c5c))
* **server:** dav 包内单测（覆盖率 33.2%→98.1%）（[#953](https://github.com/cocomhub/sproxy/issues/953)） ([6778ea5](https://github.com/cocomhub/sproxy/commit/6778ea5099a062ac187ba112b1e4619982b9517f))
* **server:** Handlers 收敛为 12 个分域 Deps，新增 R7 防回退门禁（[#928](https://github.com/cocomhub/sproxy/issues/928)） ([a8b4f48](https://github.com/cocomhub/sproxy/commit/a8b4f48327b03adb1a6b9dd8753fabb1531e8c96))
* **server:** JSON 响应写出全面收敛，R54 升级为硬禁止（[#999](https://github.com/cocomhub/sproxy/issues/999)） ([57d0fec](https://github.com/cocomhub/sproxy/commit/57d0fec1aa23329c7ce83dbc156a88116c388c06))
* **server:** JSON 响应写出收敛为 internal/httpjson 唯一实现（[#995](https://github.com/cocomhub/sproxy/issues/995)） ([400cd2c](https://github.com/cocomhub/sproxy/commit/400cd2caf8ccd71b170c2d2d2f48f1364f496b07))
* **server:** metrics 包内单测（覆盖率 12.6%→96.3%）（[#945](https://github.com/cocomhub/sproxy/issues/945)） ([0001092](https://github.com/cocomhub/sproxy/commit/0001092b5d9c78830b08a109c6a2036946448f5d))
* **server:** notify 包内单测（覆盖率 85.1%→99.5%）（[#984](https://github.com/cocomhub/sproxy/issues/984)） ([459169a](https://github.com/cocomhub/sproxy/commit/459169a9bd5197303d426b2c6ec5da06499ea3b1))
* **server:** ops 包内单测（覆盖率 78.6%→99.3%）（[#983](https://github.com/cocomhub/sproxy/issues/983)） ([06c4f1e](https://github.com/cocomhub/sproxy/commit/06c4f1eac5683ffa4631dae055b51857f54b6e10))
* **server:** S3 兼容网关下沉 pkg/server/s3（依赖倒置 Deps）（[#929](https://github.com/cocomhub/sproxy/issues/929)） ([f4c1d7d](https://github.com/cocomhub/sproxy/commit/f4c1d7dd9a26b65fa3b846d993a7d972b71dce21))
* **server:** s3 包内单测（覆盖率 3.6%→92.5%）（[#946](https://github.com/cocomhub/sproxy/issues/946)） ([d0e8af2](https://github.com/cocomhub/sproxy/commit/d0e8af26163d106f180632c7f52d1cf1b549f23b))
* **server:** share 包内单测（覆盖率 25.2%→95.9%）（[#951](https://github.com/cocomhub/sproxy/issues/951)） ([04a392f](https://github.com/cocomhub/sproxy/commit/04a392fcac69cb45804a32a93c10935d8f218bc8))
* **server:** share/notify/ai/verify 路由下放到各自包（[#1004](https://github.com/cocomhub/sproxy/issues/1004)） ([ed827cc](https://github.com/cocomhub/sproxy/commit/ed827cc016cda2aa7100bdefdc9cfe3520983f38))
* **server:** verify 包补真实单测（覆盖率 5.9%→67.6%）并移除未用的 Deps.Alert（[#941](https://github.com/cocomhub/sproxy/issues/941)） ([aa51347](https://github.com/cocomhub/sproxy/commit/aa51347e1a1739975c2df2763d5d683a68787e89))
* **server:** verify 包覆盖率提升（67.6%→100%）（[#955](https://github.com/cocomhub/sproxy/issues/955)） ([26a6722](https://github.com/cocomhub/sproxy/commit/26a67228714f93f6829c0cb03edde9697ddb6dcc))
* **server:** WebDAV 挂载面下沉 pkg/server/dav（MetaPolicy 依赖倒置）（[#930](https://github.com/cocomhub/sproxy/issues/930)） ([f21d3a3](https://github.com/cocomhub/sproxy/commit/f21d3a35cff5525e25217276fe9a74ca54702901))
* **server:** 两个 flake 的根因修法（可注入时钟 + 断言 complete 状态码）（[#1030](https://github.com/cocomhub/sproxy/issues/1030)） ([cb749d6](https://github.com/cocomhub/sproxy/commit/cb749d6d3b2591c6d29fe886007e520102e94f6c))
* **server:** 云任务 CRUD 迁入 cloudtasks（P1-c S2a）（[#970](https://github.com/cocomhub/sproxy/issues/970)） ([6a351cc](https://github.com/cocomhub/sproxy/commit/6a351cc495a9f1207027999a4497500294396540))
* **server:** 云任务组迁入 cloudtasks（P1-c S2b）（[#971](https://github.com/cocomhub/sproxy/issues/971)） ([439c192](https://github.com/cocomhub/sproxy/commit/439c1928772a96a1303f8bfe90b0c90ce29e60fc))
* **server:** 云归档 task/batch 迁入 cloudtasks（P1-c S3a）（[#972](https://github.com/cocomhub/sproxy/issues/972)） ([5b1e334](https://github.com/cocomhub/sproxy/commit/5b1e33437e43348dbdb7424edbfeb4b9b8207d88))
* **server:** 云归档转存核心迁入 cloudtasks（P1-c S3c）（[#974](https://github.com/cocomhub/sproxy/issues/974)） ([63663a2](https://github.com/cocomhub/sproxy/commit/63663a2d5790fe3c09e5558663439d67c67d34a6))
* **server:** 云归档配额结算迁移到 quota.Settlement（[#965](https://github.com/cocomhub/sproxy/issues/965)） ([62b8862](https://github.com/cocomhub/sproxy/commit/62b886208dcade41a587e885933151b5b5c1ae53))
* **server:** 云组归档迁入 cloudtasks（P1-c S3b）（[#973](https://github.com/cocomhub/sproxy/issues/973)） ([6ad4ac6](https://github.com/cocomhub/sproxy/commit/6ad4ac6ad5224ff22a5459f276edf41c0f024852))
* **server:** 写面判定改为声明式（Route.Mutating），删除第二份路径清单（[#1028](https://github.com/cocomhub/sproxy/issues/1028)） ([1c24afb](https://github.com/cocomhub/sproxy/commit/1c24afbe6eeb852e397befaab6d7e58910e5533e))
* **server:** 凭据 API 路由表化 + Guard 维度，修复隧道内层凭据入口 panic（[#1026](https://github.com/cocomhub/sproxy/issues/1026)） ([b1c88dc](https://github.com/cocomhub/sproxy/commit/b1c88dcb36f926bbe9419d3791cab773d53e5b35))
* **server:** 凭据存储与主密钥解析下沉 pkg/server/credentials（[#997](https://github.com/cocomhub/sproxy/issues/997)） ([a1b1cba](https://github.com/cocomhub/sproxy/commit/a1b1cbae8bc2deed7089480eec935533883c7e94))
* **server:** 分享存储下沉 pkg/server/share（[#932](https://github.com/cocomhub/sproxy/issues/932)） ([0e5d5eb](https://github.com/cocomhub/sproxy/commit/0e5d5eb71c0efd510d43ac98ea2ed5de31b148ed))
* **server:** 删除 5 个迁移期别名文件，调用点直连真实包（[#1000](https://github.com/cocomhub/sproxy/issues/1000)） ([cc544ae](https://github.com/cocomhub/sproxy/commit/cc544aeb791483a1d442f2c5653c02f337bcec19))
* **server:** 卷定位委托 volume.Router（P1-a 接线）（[#962](https://github.com/cocomhub/sproxy/issues/962)） ([072dec8](https://github.com/cocomhub/sproxy/commit/072dec869dc028568502a6241ecfbc534e6c6a8a))
* **server:** 同步/回收站路由改为单一声明点（双 mux 不再各写一遍）（[#1023](https://github.com/cocomhub/sproxy/issues/1023)） ([8840699](https://github.com/cocomhub/sproxy/commit/88406999bc29d32229a597ccb4640747bd39ba47))
* **server:** 审查收口 —— 直接断言装饰后的 FS，不再 Innermost 解包 + 补 ErrUnsupported→501（[#1101](https://github.com/cocomhub/sproxy/issues/1101)） ([3f3ad11](https://github.com/cocomhub/sproxy/commit/3f3ad114f265debd0a8270e260a7c8073d6f93b3))
* **server:** 封装卷翻译与装配下沉 pkg/server/enclosure（[#996](https://github.com/cocomhub/sproxy/issues/996)） ([d36a620](https://github.com/cocomhub/sproxy/commit/d36a6209f80058b0483c8fda7c304c6d916d9d08))
* **server:** 归档 tar 助手下沉 pkg/server/archive，删除 user_visible_io 薄封装（[#937](https://github.com/cocomhub/sproxy/issues/937)） ([04b21aa](https://github.com/cocomhub/sproxy/commit/04b21aae5d7abc29b5305622f8fe1f9989230fc4))
* **server:** 归档 tar 助手迁入 cloudtasks（P1-c S4 收尾）（[#975](https://github.com/cocomhub/sproxy/issues/975)） ([406a5cb](https://github.com/cocomhub/sproxy/commit/406a5cbbc507b60b965127784de854c2466bb554))
* **server:** 文件域分类改为模式串查表，删除两个字符串白名单谓词（[#1025](https://github.com/cocomhub/sproxy/issues/1025)） ([2cd1561](https://github.com/cocomhub/sproxy/commit/2cd1561290ef8a72d114d99435d6abe13294d60e))
* **server:** 文件域路由单一声明点 + R38 分类双向锁（[#1017](https://github.com/cocomhub/sproxy/issues/1017)） ([c604740](https://github.com/cocomhub/sproxy/commit/c6047407b7151073ea1077f5494105b7b1deafa8))
* **server:** 服务端配置下沉 pkg/server/config 并建立作用域门禁（[#924](https://github.com/cocomhub/sproxy/issues/924)） ([0e5377f](https://github.com/cocomhub/sproxy/commit/0e5377fd42e68749e16deff03d04e5d932474592))
* **server:** 用量统计下沉 pkg/server/ops（du + stats 纯遍历）（[#935](https://github.com/cocomhub/sproxy/issues/935)） ([d897d6f](https://github.com/cocomhub/sproxy/commit/d897d6f06276c78e589116a6b7c441cb665d71ac))
* **server:** 统一周期任务调度器下沉 pkg/server/scheduler（[#927](https://github.com/cocomhub/sproxy/issues/927)） ([1716633](https://github.com/cocomhub/sproxy/commit/171663312f82baa98ae4c0ffd5fbf9b04ac7cd89))
* **server:** 补齐 files/volumes 适配器与卷 API 的回落与错误分支（[#1016](https://github.com/cocomhub/sproxy/issues/1016)） ([4eebc71](https://github.com/cocomhub/sproxy/commit/4eebc717a86aebacdf3aa3105df3a07d1092d0fc))
* **server:** 装配层单包覆盖率 85.7% 提升到 88.6%（[#1001](https://github.com/cocomhub/sproxy/issues/1001)） ([3eabe05](https://github.com/cocomhub/sproxy/commit/3eabe05f3ccd0d51b311548c66605433d4979012))
* **server:** 跨 hub 转发能力下沉 pkg/server/federation（[#986](https://github.com/cocomhub/sproxy/issues/986)） ([281cc03](https://github.com/cocomhub/sproxy/commit/281cc035315241838148ad13703cc6f60f4e099a))
* **server:** 跨节点读写面下沉 pkg/server/remotefs（[#994](https://github.com/cocomhub/sproxy/issues/994)） ([df6d6dc](https://github.com/cocomhub/sproxy/commit/df6d6dc190e4bea629c11a16247aee5652b0fa2f))
* **server:** 跨进程文件锁原语抽为 pkg/server/filelock（[#987](https://github.com/cocomhub/sproxy/issues/987)） ([fe9767a](https://github.com/cocomhub/sproxy/commit/fe9767afb7fee0609f069ad8b66173f2857801a8))
* **server:** 运维/管理面路由改为单一声明点（27 处注册 → 一份表）（[#1024](https://github.com/cocomhub/sproxy/issues/1024)） ([041022d](https://github.com/cocomhub/sproxy/commit/041022df4b799caaaefd512e7f2e7e01f8f4fc68))
* **server:** 运行时指标注册表下沉 pkg/server/metrics（[#933](https://github.com/cocomhub/sproxy/issues/933)） ([fd1d99e](https://github.com/cocomhub/sproxy/commit/fd1d99eb406b1bb667716f6eabbaf9a51d52ec46))
* **server:** 通知域下沉 pkg/server/notify 并倒置事件依赖（[#926](https://github.com/cocomhub/sproxy/issues/926)） ([4eb21dc](https://github.com/cocomhub/sproxy/commit/4eb21dc501c8fa6d6a5e29ba93f5933ed3e4502e))
* **server:** 锁定云归档配额预留的排队语义（P1-b 试点结论）（[#963](https://github.com/cocomhub/sproxy/issues/963)） ([2ee06b7](https://github.com/cocomhub/sproxy/commit/2ee06b75959678537e5a8b2b4ed9a944dc7f0450))
* **server:** 阈值告警引擎下沉 pkg/server/alerts（[#936](https://github.com/cocomhub/sproxy/issues/936)） ([9ccd973](https://github.com/cocomhub/sproxy/commit/9ccd973e9d2f705afe2493e9998deb800a577045))
* **server:** 限流能力下沉 pkg/server/ratelimit（[#988](https://github.com/cocomhub/sproxy/issues/988)） ([e7ee255](https://github.com/cocomhub/sproxy/commit/e7ee255f93c516169ebb7bf8029b2920c7432672))
* **size:** internal/size 解析委托 pkg/units/sizex，删除逐字重复的第二份实现（[#1034](https://github.com/cocomhub/sproxy/issues/1034)） ([2cfd2f9](https://github.com/cocomhub/sproxy/commit/2cfd2f97c7f6dbb5bce0d6f1bf34c22b0de22d0a))
* **sync:** ContentLocator 纳入聚合接口 + 12 个装饰器转发，修「按内容反查装配后恒不可用」（[#1191](https://github.com/cocomhub/sproxy/issues/1191)） ([d35e1fc](https://github.com/cocomhub/sproxy/commit/d35e1fce36aedce41828391c9a63bbcbfbe39407))
* **sync:** DirMetaCleaner 能力下沉并全装饰器转发（消除 CleanupTargetResolver 的 Innermost）（[#1108](https://github.com/cocomhub/sproxy/issues/1108)） ([0d8f199](https://github.com/cocomhub/sproxy/commit/0d8f19934b0c4a44f30e78ebb8b53f45aafe276b))
* **sync:** 存储审查能力下沉 pkg/sync + 11 装饰器补齐转发 + 修复 paths-ignore 致 CI 不触发（[#1096](https://github.com/cocomhub/sproxy/issues/1096)） ([ddad58b](https://github.com/cocomhub/sproxy/commit/ddad58b304d3559761e890d014a1bb9299b96ecd))
* **testing:** 新增 Flake 台账（可追踪 + 取证纪律 + 更正 setup-go 误判）（[#1132](https://github.com/cocomhub/sproxy/issues/1132)） ([63958c6](https://github.com/cocomhub/sproxy/commit/63958c6f0cc41cd55ed8fa09de1c7adf27ae073e))
* **ui-e2e:** Playwright 依赖安装失败时回退为仅装浏览器（apt 镜像 DNS 抖动不再判 job 失败）（[#1107](https://github.com/cocomhub/sproxy/issues/1107)） ([61f3a78](https://github.com/cocomhub/sproxy/commit/61f3a788118b62db1cbb9e0cd6de7126c5825777))
* **volumestate:** 本地卷 checksum 补全改有界并发批量读（实测 4.6×）+ 指标（[#1168](https://github.com/cocomhub/sproxy/issues/1168)） ([0915d24](https://github.com/cocomhub/sproxy/commit/0915d245a0065073b2beacaa82fcf4ecf64b7d03))
* **volume:** 新增卷路由与 ACL 单一实现 volume.Router（[#960](https://github.com/cocomhub/sproxy/issues/960)） ([c59eb5e](https://github.com/cocomhub/sproxy/commit/c59eb5e3e74fc4d09699a8987411cba64769683f))
* **webdav:** 删除与 webdavcore 整文件重复的实现，webdav 只保留 remote 适配（[#1036](https://github.com/cocomhub/sproxy/issues/1036)） ([bcbead8](https://github.com/cocomhub/sproxy/commit/bcbead8fc4f44d553ae8c1c3795a2a58a57ad182))

## [0.25.0](https://github.com/cocomhub/sproxy/compare/v0.24.0...v0.25.0) (2026-10-30)


### ⚠ BREAKING CHANGES

* **volume:** 卷用量/上限判定改按物理占用——加密卷同一批文件的 `usage` 会显著变大，原本「看起来没满」的卷可能立即触达 `capacity` 上限（507）。这是本次裁决的目标行为。
* **volume:** 卷状态缓存默认永不过期 + 强制刷新入口（CLI/WebUI/API）（#896）
* **audit:** 审计 API 整体替换 —— 旧 `pkg/server` 的 audit store/API 删除，读写统一走 `pkg/audit` （`Service`/`Journal`/`Scope`）；直接依赖旧审计 API 的嵌入方需迁移。HTTP 侧 `/api/audit`、 `/api/audit/export` 语义不变（**admin-only、fail-closed**；非管理员 403，查询参数不能放宽）。 新增配置：`audit.max_total_bytes`（默认 1 GiB）、`audit.archive_dir`、`audit.archive_keep`、 `audit.archive_volume`（卷优先于目录）。旧位置 `<卷根>/audit/` 的段文件启动期一次性迁入 `<卷根>/__audit__/hot/`（best-effort）。

### Added

* **archcheck:** R40/R43 门禁 + 修复停服 volSet 置 nil 的 -race 竞态（[#881](https://github.com/cocomhub/sproxy/issues/881)） ([f761de8](https://github.com/cocomhub/sproxy/commit/f761de897cb2bcd525b1face5ebf202d6b364c7a))
* **archcheck:** R41 影子台账——list/search 数据源直调点棘轮（[#888](https://github.com/cocomhub/sproxy/issues/888)） ([8877474](https://github.com/cocomhub/sproxy/commit/8877474f9a1422606b751bd06b73668f08b65f24))
* **audit:** pkg/audit 唯一提供方 + WAL 恢复 + 冷热归档 + 读面收敛 ([#833](https://github.com/cocomhub/sproxy/issues/833)) ([e81619a](https://github.com/cocomhub/sproxy/commit/e81619a9a471ecc9506f80d9cea07af18c96165b))
* **audit:** R13 剩余项全部关闭——卷维度 · R35-b/e 门禁 · 冷段尾读与区间读 · 归档卷专用性 ([#837](https://github.com/cocomhub/sproxy/issues/837)) ([49c9910](https://github.com/cocomhub/sproxy/commit/49c9910aea0a26b94ad25f63a606f5da354f056d))
* **checksum:** checksum 台账显式重建命令（sclient checksum rebuild）（[#889](https://github.com/cocomhub/sproxy/issues/889)） ([00619ce](https://github.com/cocomhub/sproxy/commit/00619ce45f68e9282c00dea410ab3accdfab5e97))
* **checksum:** 台账丢失时从对象 meta 一次性重建（§15.1 步骤①+②）（[#887](https://github.com/cocomhub/sproxy/issues/887)） ([756e3c4](https://github.com/cocomhub/sproxy/commit/756e3c4749eb34421ddb63efa099762827776ac2))
* **cli,webui:** 分享/回收站客户端接入卷感知（share 卷 URI、trash --volume/--all、行卷透传） ([#845](https://github.com/cocomhub/sproxy/issues/845)) ([010b1cd](https://github.com/cocomhub/sproxy/commit/010b1cd83196cb436472c8a8cdb058d2372c31c3))
* **downloader:** 通用 URL 解析接口 /api/resolve + 分享内目标文件选择（spx_target）([#849](https://github.com/cocomhub/sproxy/issues/849)) ([82d1a00](https://github.com/cocomhub/sproxy/commit/82d1a00b52c3030431a849619045d42603e54fe8))
* **files,client,cli,server:** meta extra 读写闭环（读端点 + 默认合并 + replace/delete + 外部卷不丢）（[#857](https://github.com/cocomhub/sproxy/issues/857)） ([038ef68](https://github.com/cocomhub/sproxy/commit/038ef6844041444fe4593c6499c0599d5321d50b))
* **files,client,meta:** 文件元数据 extra 上传/补录 + 分块 init 携带 + x_ 自定义扩展（[#851](https://github.com/cocomhub/sproxy/issues/851)） ([5536519](https://github.com/cocomhub/sproxy/commit/553651963263ec115ff1697430451db690fcd72d))
* **files:** list 经卷状态视图列举（§15.2 步骤 2）+ 观察者两阶段接线修复（[#895](https://github.com/cocomhub/sproxy/issues/895)） ([fd1ce97](https://github.com/cocomhub/sproxy/commit/fd1ce973843fa49ed811bc0b3098bad27ae2ccd4))
* **files:** 全卷搜索（外部卷经缓存递归聚合，深度/条目/超时上限）（[#910](https://github.com/cocomhub/sproxy/issues/910)） ([4a98ef0](https://github.com/cocomhub/sproxy/commit/4a98ef0e5489f0eaa8d4b887ba47fa4dff355576))
* **files:** 分块上传外部卷——本地 staging 校验后转存目标卷 + 外部卷容量账本热数据落节点本地 ([#848](https://github.com/cocomhub/sproxy/issues/848)) ([510df36](https://github.com/cocomhub/sproxy/commit/510df367f7af6749477fad9f7492cc5a654110ea))
* **files:** 搜索可选分页 + 索引/磁盘等价性测试 + 审计归档（[#907](https://github.com/cocomhub/sproxy/issues/907)） ([a1a17d3](https://github.com/cocomhub/sproxy/commit/a1a17d36fb5aa0122323c595833288905ba74cfa))
* **pikpak,cloud,client,sclient,webui:** 分享源归一与转存幂等收敛 + 转存来源 meta（含客户端 meta_extra）([#870](https://github.com/cocomhub/sproxy/issues/870)) ([89d8e5b](https://github.com/cocomhub/sproxy/commit/89d8e5bbe0e952824f9bedfabeddaab82372accc))
* **pikpak,cloud:** 源文件时间与下载审计元数据 + 下载收敛 hybrid（[#876](https://github.com/cocomhub/sproxy/issues/876)） ([842a048](https://github.com/cocomhub/sproxy/commit/842a048f1e99d80c9f290bc95bdeb081477ad266))
* **pikpak:** 匿名区上限自动探测 + 进度 WAL 重启恢复 + 能力收敛到领域包（[#877](https://github.com/cocomhub/sproxy/issues/877)） ([2847194](https://github.com/cocomhub/sproxy/commit/2847194fbd8a9f55e2638606ea20bc7d4db876e4))
* **secretdata,baidupcs:** 跨容器复制对齐写路径 + 写面失效目标直链（[#866](https://github.com/cocomhub/sproxy/issues/866)） ([d69d198](https://github.com/cocomhub/sproxy/commit/d69d1987c73ff9c959968b1738bfc99b8686c6d7))
* **secretdata,media,webui:** 加密卷读写提速 + 视频扩展名关键帧选型 + 播放入口扩展 ([#846](https://github.com/cocomhub/sproxy/issues/846)) ([49044e6](https://github.com/cocomhub/sproxy/commit/49044e603848eea16ee4ca8dbc25000a373c1793))
* **storage,files:** 目录变异事件语义（IsDir）+ 目录 rename 全投影（去显式索引搬移）（[#908](https://github.com/cocomhub/sproxy/issues/908)） ([afad10b](https://github.com/cocomhub/sproxy/commit/afad10bd7fc03e5ef377dbbd1b66443cf5895a3a))
* **volume,cli,server:** 删除即失效派生缓存 + 列表带 checksum + 索引重建（S1-S5）（[#861](https://github.com/cocomhub/sproxy/issues/861)） ([1815d1d](https://github.com/cocomhub/sproxy/commit/1815d1d9a25a36a25bd49baa2f953242d1a1d20d))
* **volume:** 卷容量按实际占用记账（加密卷不再按逻辑字节低估）（[#903](https://github.com/cocomhub/sproxy/issues/903)） ([28036eb](https://github.com/cocomhub/sproxy/commit/28036eb5580b247d61da2c67bf39169ee792afb6))
* **volume:** 卷状态缓存 V1+V2——装饰器机制 + 外部卷接入（list/checksum 收敛）（[#875](https://github.com/cocomhub/sproxy/issues/875)） ([d8f9309](https://github.com/cocomhub/sproxy/commit/d8f930980efbe908a45fca0f2481a4ab41a0d915))
* **volume:** 卷状态缓存默认开启 + TTL 5 分钟 + 本地卷纳入（含 CopyFile 失效）（[#892](https://github.com/cocomhub/sproxy/issues/892)） ([2389b28](https://github.com/cocomhub/sproxy/commit/2389b2802000a98aa1824f87ee880810821fbaf1))
* **volume:** 卷状态缓存默认永不过期 + 强制刷新入口（CLI/WebUI/API）（[#896](https://github.com/cocomhub/sproxy/issues/896)） ([fded5d4](https://github.com/cocomhub/sproxy/commit/fded5d4769c634a4244e55e8ebbce44c1b1be98b))
* **volume:** 本地卷内容写事件（MarkWritten）+ R42 门禁（FS 实现自述代际）（[#884](https://github.com/cocomhub/sproxy/issues/884)） ([9a0ec82](https://github.com/cocomhub/sproxy/commit/9a0ec8257987733af9b58d50ba1c889e7ebcde71))
* **volume:** 本地卷派生状态由 Root 变异事件自动维护（V3 阶段一）（[#880](https://github.com/cocomhub/sproxy/issues/880)） ([b2c5353](https://github.com/cocomhub/sproxy/commit/b2c535395f119775b69b5728940820194767ef91))
* **volume:** 统一存储卷模型——本地卷装配 StorageVolume + 按用途 VolumeView + 转存支持本地卷 + local://（[#872](https://github.com/cocomhub/sproxy/issues/872)） ([2322207](https://github.com/cocomhub/sproxy/commit/2322207b5db9edbb4f7b9bf58ebcc0898dbeb3e3))
* **webui,files,server:** meta extra Web UI 展示编辑 + 修本地卷补录 503 / 单次上传丢 extra（[#859](https://github.com/cocomhub/sproxy/issues/859)） ([947aa2f](https://github.com/cocomhub/sproxy/commit/947aa2f5be6f95fad9e4548be30f567e0189d9c7))
* **webui,files:** 卷操作收敛为单一卷上下文 + 外部卷删除改名 checksum 兜底（[#860](https://github.com/cocomhub/sproxy/issues/860)） ([e1c6917](https://github.com/cocomhub/sproxy/commit/e1c691706001d484358ca49dbae420724b716833))
* **webui,secretdata,files:** RefreshIndex 收敛测试 + 批量兜底 e2e + 卷面板重建索引 + 修批量 rename 外部卷 404（[#864](https://github.com/cocomhub/sproxy/issues/864)） ([bbac741](https://github.com/cocomhub/sproxy/commit/bbac741792e9192f5ea1da204011e152f6b8bd52))
* **web:** 不可播格式改用本地播放器兜底（不再黑屏）+ URL 票 TTL 3h（[#923](https://github.com/cocomhub/sproxy/issues/923)） ([edae27d](https://github.com/cocomhub/sproxy/commit/edae27dd8d49c0641a77242d907db668b39bcd82))


### Fixed

* **audit:** R13 剩余三项——冷段 TTL · R39 可达性判据 · 归档不可用时保留封段 ([#836](https://github.com/cocomhub/sproxy/issues/836)) ([8a2ee48](https://github.com/cocomhub/sproxy/commit/8a2ee4870c59cbf3b971e5f083949387b914b576))
* **audit:** R13 对抗评审修复——归档内容寻址(P0 证据丢失) + 读面/指标/归档安全/语义 ([#835](https://github.com/cocomhub/sproxy/issues/835)) ([4241c58](https://github.com/cocomhub/sproxy/commit/4241c580a905dc9c70adbcf91c4ea9a1b5701c82))
* **checksum:** 集群后端实现卷维度键（多卷同名文件 checksum 不再串值）（[#920](https://github.com/cocomhub/sproxy/issues/920)） ([3b24c66](https://github.com/cocomhub/sproxy/commit/3b24c66b95309813128f0816ccafbe35b5161fe8))
* **ci:** 消除三类偶发红根因（chunk ACK 持久化 / 事件等待 / 动态端口）（[#904](https://github.com/cocomhub/sproxy/issues/904)） ([b3d5e7a](https://github.com/cocomhub/sproxy/commit/b3d5e7a3704fc729d5047ab07513aa0edbf04bdc))
* **cloud:** 「任务已停止」通知移到配额释放之后（消除 CI 偶发 Usage 残留）（[#912](https://github.com/cocomhub/sproxy/issues/912)） ([b5bca0d](https://github.com/cocomhub/sproxy/commit/b5bca0dca0ef805e57d8ff77cf636057f36b79a1))
* **cloud:** 429/408 视为瞬时并可重试，尊重 Retry-After 退避（[#922](https://github.com/cocomhub/sproxy/issues/922)） ([dcb49e4](https://github.com/cocomhub/sproxy/commit/dcb49e4ecd515e8ebffaf66afdec9fe233072128))
* **files:** 搜索索引失效代际化 + refresh 联动 + 写后 debounce 落盘（[#905](https://github.com/cocomhub/sproxy/issues/905)） ([d22cd42](https://github.com/cocomhub/sproxy/commit/d22cd42cfd6e384f10e9984607db6e6a99b795eb))
* **files:** 集群后端 checksum 台账经领域层可见（不再被具体类型断言丢弃）（[#917](https://github.com/cocomhub/sproxy/issues/917)） ([b1d609b](https://github.com/cocomhub/sproxy/commit/b1d609b938dd805a4b48ec6b0d6ac30db21b0fc4))
* **meta:** 转存来源键 source_url/transferred_at 纳入白名单（元数据可 1:1 补录）（[#890](https://github.com/cocomhub/sproxy/issues/890)） ([7906a25](https://github.com/cocomhub/sproxy/commit/7906a253af605d958b6037e2e3d6c56b1671511b))
* **pikpak:** drive 模式（账号网盘文件）也落进度 WAL（[#882](https://github.com/cocomhub/sproxy/issues/882)） ([2f026d9](https://github.com/cocomhub/sproxy/commit/2f026d9f0311bea5e5a5803afc4966d28e6fdb80))
* **pikpak:** URL 解析支持 keepshare 镜像 + pikpak.insecure_tls 配置生效（[#858](https://github.com/cocomhub/sproxy/issues/858)） ([384295f](https://github.com/cocomhub/sproxy/commit/384295ffe3a87084b1ee0a2d6393ddf955e6eda2))
* **pikpak:** WAL 进度代际作废（数据缺失/已完成/换源）+ 补齐场景覆盖（[#883](https://github.com/cocomhub/sproxy/issues/883)） ([cc1aa1c](https://github.com/cocomhub/sproxy/commit/cc1aa1c28467a08cdfaa8615d33374aa315182ef))
* **pikpak:** 独立 module 的 sibling 依赖改用真实伪版本（外部消费者可解析）（[#879](https://github.com/cocomhub/sproxy/issues/879)） ([9700137](https://github.com/cocomhub/sproxy/commit/97001375f3fcb6c9d51b5156699a3d6cce0f49a0))
* **secretdata,audit,cloud,baidupcs:** 生产稳定性第一批——卷锁死锁/并发丢数据/审计读面/归档校验/网盘重试 ([#841](https://github.com/cocomhub/sproxy/issues/841)) ([f3e2abc](https://github.com/cocomhub/sproxy/commit/f3e2abc3b6fdfc57f84c7fedcf95a55705d97aaf))
* **secretdata,audit,cloud,baidupcs:** 生产稳定性第二批——目录 meta 仲裁/审计提交语义/隔离段/恢复有界/配额释放 ([#842](https://github.com/cocomhub/sproxy/issues/842)) ([bca7877](https://github.com/cocomhub/sproxy/commit/bca787784bf717284e24331a7189838ae0de5436))
* **server:** PUT /api/files/meta 补入文件操作组清单（修 meta set 恒 500）（[#855](https://github.com/cocomhub/sproxy/issues/855)） ([29b5774](https://github.com/cocomhub/sproxy/commit/29b5774484d060f7d94976fd858c9b42f96a2e72))
* **server:** R14 生产可用性加固——重启续传/配额等待/写锁令牌/加密卷 Seek/审计链路 ([#838](https://github.com/cocomhub/sproxy/issues/838)) ([4b420f8](https://github.com/cocomhub/sproxy/commit/4b420f84e7ce45576eb702f5d4f3c7a0a1559502))
* **server:** 装配注册 pikpak URL 解析扩展（修 /api/resolve 分享回落 generic）([#856](https://github.com/cocomhub/sproxy/issues/856)) ([938269a](https://github.com/cocomhub/sproxy/commit/938269ab051001a1b464ef6b725b84c410b9638b))
* **server:** 集群后端 dedup 台账按 owner 缓存（消除每请求全量读 StateStore）（[#918](https://github.com/cocomhub/sproxy/issues/918)） ([e07cf01](https://github.com/cocomhub/sproxy/commit/e07cf01fccceb9037791120a4712b1ea8cb802ea))
* **share,ai,version,archive:** 加密卷/外部卷按路径寻址场景统一收敛（分享 404 等） ([#844](https://github.com/cocomhub/sproxy/issues/844)) ([74e5fee](https://github.com/cocomhub/sproxy/commit/74e5fee1e80c8b9710204a90bdce0d318c82119e))
* **volume:** checksum 台账按卷维度隔离，修跨卷同名文件串值（§15.1.1）（[#900](https://github.com/cocomhub/sproxy/issues/900)） ([33c5974](https://github.com/cocomhub/sproxy/commit/33c59749c5275eb817609dd9b407ba20780c0d66))
* **volume:** R16 对抗评审——cloud 转存到本地卷补容量记账/探测 + VolumeView use 校验（[#873](https://github.com/cocomhub/sproxy/issues/873)） ([6bb9c02](https://github.com/cocomhub/sproxy/commit/6bb9c0290235c4593bfaa47e448418c0f2458fc7))
* **volume:** R16 缺陷族——旁路写登记派生状态（list checksum 空/条目缺失）（[#874](https://github.com/cocomhub/sproxy/issues/874)） ([eb46a98](https://github.com/cocomhub/sproxy/commit/eb46a98b7977012bd93bcefc64b3ee5f6fcc0406))
* **volume:** 删除路径按卷清理 checksum 台账 + §15.1.3 遗留项裁决记档（[#901](https://github.com/cocomhub/sproxy/issues/901)） ([c2e2c4c](https://github.com/cocomhub/sproxy/commit/c2e2c4ced67d2457b5cca6bb1f926d3a82926314))
* **volume:** 外部源封装卷容量账本落节点本地（修 secretdata over 网盘上传必失败）（[#852](https://github.com/cocomhub/sproxy/issues/852)） ([904f114](https://github.com/cocomhub/sproxy/commit/904f114f906cf4ea26320d911fe8d5e2ce6b9fa4))
* **webui,cmd:** 凭据生效后刷新派生状态（卷下拉/事件流/续传/监控）+ 外部卷类型注册前移 ([#843](https://github.com/cocomhub/sproxy/issues/843)) ([7b9e00b](https://github.com/cocomhub/sproxy/commit/7b9e00b48a8a41e3339c177711ed10d88bfb5571))


### Changed

* **archcheck:** 补齐 R43 状态恢复覆盖 · R44 账本直调点登记 ([#839](https://github.com/cocomhub/sproxy/issues/839)) ([01cd04e](https://github.com/cocomhub/sproxy/commit/01cd04e621a408ed2b43d43b75c97619ed60aa7f))
* **archive:** CI 耗时优化五批全集归档（[#871](https://github.com/cocomhub/sproxy/issues/871)） ([408df2d](https://github.com/cocomhub/sproxy/commit/408df2db29cf484831d0e2b6ac78383a43e4b6af))
* **checksum:** 台账落盘改为 debounce 合并（消除批量写 O(N²) I/O）（[#914](https://github.com/cocomhub/sproxy/issues/914)） ([1ebdfb4](https://github.com/cocomhub/sproxy/commit/1ebdfb406562789f0274e74284f99b691a611805))
* **checksum:** 抽取唯一落盘合并器，集群后端也合并写 + 实例按 owner 缓存（[#916](https://github.com/cocomhub/sproxy/issues/916)） ([8e41584](https://github.com/cocomhub/sproxy/commit/8e415841d7475f993c72dfc3677450fe548c2cb8))
* **ci:** Playwright 浏览器二进制缓存（UI E2E -25s）（[#868](https://github.com/cocomhub/sproxy/issues/868)） ([1532b4d](https://github.com/cocomhub/sproxy/commit/1532b4d35c8a42de8b92aa116a9966e469496fe1))
* **ci:** Test job 剔除 archcheck 的 race 全量（-87s windows / -70s ubuntu）（[#869](https://github.com/cocomhub/sproxy/issues/869)） ([9eb33c7](https://github.com/cocomhub/sproxy/commit/9eb33c7494b65e3054fd6bb511b1787a0f3470e7))
* **ci:** 测试等待上限注入 + 覆盖率单遍采集，测试时长 -74%（[#862](https://github.com/cocomhub/sproxy/issues/862)） ([7e8d4b3](https://github.com/cocomhub/sproxy/commit/7e8d4b314a6fa73967a6bbe92b2210bc75abfdc2))
* **ci:** 覆盖率并入第一遍测试 + fuzz 减半 + gofix-all 并行（[#867](https://github.com/cocomhub/sproxy/issues/867)） ([9d9cdb7](https://github.com/cocomhub/sproxy/commit/9d9cdb78768cafc14182973c21a363f98013591a))
* **dedup:** 台账落盘复用通用合并器（消除批量写 O(N²) I/O）+ 合并器上移（[#919](https://github.com/cocomhub/sproxy/issues/919)） ([dce1096](https://github.com/cocomhub/sproxy/commit/dce10967bd29a61213d5438c341c11e524296d8f))
* **e2e:** sproxy/sclient 二进制统一构建，整包只 build 一次（[#865](https://github.com/cocomhub/sproxy/issues/865)） ([e841b1a](https://github.com/cocomhub/sproxy/commit/e841b1adcec94c7bcf237eb1331ec60eb853f863))
* **e2e:** 恢复功能端到端覆盖——状态×阶段矩阵（含分块上传与配额等待） ([#840](https://github.com/cocomhub/sproxy/issues/840)) ([8548e47](https://github.com/cocomhub/sproxy/commit/8548e471b1492e032d5dc15cbf9e5c9e023661f2))
* **files:** list 不再依赖 searchIndex（§15.2 步骤 3），R41 硬禁 index.list（[#897](https://github.com/cocomhub/sproxy/issues/897)） ([c8fb4b9](https://github.com/cocomhub/sproxy/commit/c8fb4b934c61c51475bcfe25e90740d2873f2fca))
* **files:** 搜索 checksum 改逐条惰性查找（消除每请求 O(N) 台账拷贝）（[#911](https://github.com/cocomhub/sproxy/issues/911)） ([14f74c7](https://github.com/cocomhub/sproxy/commit/14f74c7e257f4ed7ed55e8e0b934442175496e51))
* **files:** 搜索索引 LRU 上限 + 锁外标签清理 + 派生状态指标（[#906](https://github.com/cocomhub/sproxy/issues/906)） ([c0edc95](https://github.com/cocomhub/sproxy/commit/c0edc951108b1b3de5f93ac203f5c54380d942ab))
* **files:** 派生状态单一写入口（去写内核双写）+ R47 门禁（[#909](https://github.com/cocomhub/sproxy/issues/909)） ([450070b](https://github.com/cocomhub/sproxy/commit/450070b905091a158211cdcb08780dd4b347e843))
* **files:** 目录列举 checksum 改逐条惰性（消除每卷全量台账拷贝）（[#913](https://github.com/cocomhub/sproxy/issues/913)） ([8c2078f](https://github.com/cocomhub/sproxy/commit/8c2078ff7d3400eee4cb90ad0a779e19a0e188be))
* **hooks:** pre-commit SPDX 检查增量化为 addlicense -check（[#863](https://github.com/cocomhub/sproxy/issues/863)） ([2e8aee8](https://github.com/cocomhub/sproxy/commit/2e8aee823f900855383e9bb4631334a4f39c335f))
* **secretdata,baidupcs,client:** 外部卷大文件读侧多级窗口缓存 + 完整性加固（[#850](https://github.com/cocomhub/sproxy/issues/850)） ([0dc48fd](https://github.com/cocomhub/sproxy/commit/0dc48fdc46e086fdbd55d2247c5a2e4acc6e2638))
* **secretdata,download:** 加密卷随机读提速（salt+段合并/本地性分流）+ URL 票免 401 预览 ([#847](https://github.com/cocomhub/sproxy/issues/847)) ([ed08dcf](https://github.com/cocomhub/sproxy/commit/ed08dcfd5a6a0bd202ee9b453522bc74e596a4a0))
* **trusted:** §8 残余状态校正（回收站多卷/presign 已修，仅剩容量语义待口径）（[#902](https://github.com/cocomhub/sproxy/issues/902)） ([ca34953](https://github.com/cocomhub/sproxy/commit/ca349538e5898c579af1bb4956656c970e59c34e))
* **verify:** 巡检改为分批遍历台账（消除 GetAll 全量拷贝）（[#921](https://github.com/cocomhub/sproxy/issues/921)） ([e686b4a](https://github.com/cocomhub/sproxy/commit/e686b4aaa5b687fc23f3814877936e1d2d3e095c))
* **volume:** §15.1 台账只读化口径侦察（跨卷同名 checksum 覆盖缺陷）（[#899](https://github.com/cocomhub/sproxy/issues/899)） ([881bb7f](https://github.com/cocomhub/sproxy/commit/881bb7f7cfa5be41b9f5f85fb0423abd5d71554c))
* **volume:** §15.3 记录 searchIndex→TreeView 步骤 2 的前置分析（缓存语义与决策点）（[#891](https://github.com/cocomhub/sproxy/issues/891)） ([ee8685f](https://github.com/cocomhub/sproxy/commit/ee8685fda20f49672860bad4df8b784184ae1988))
* **volumestate:** 缓存增加总条目预算（约束单目录大快照占用的内存）（[#915](https://github.com/cocomhub/sproxy/issues/915)） ([6408999](https://github.com/cocomhub/sproxy/commit/64089999204279fd0d5d956dbac24e3a3cd07e6d))
* **volume:** 卷状态缓存端到端验证 + 修复外部卷写面绕过 VolumeView（[#878](https://github.com/cocomhub/sproxy/issues/878)） ([bbf7290](https://github.com/cocomhub/sproxy/commit/bbf729039c7f6a0838de02b54a77dbe07ea063d2))
* **volume:** 本地卷旁路写只补 checksum（V4 阶段一）（[#885](https://github.com/cocomhub/sproxy/issues/885)） ([2eca7cc](https://github.com/cocomhub/sproxy/commit/2eca7ccd0dbbf670fbdfab71d1778cc7f08cfb0d))
* **volume:** 目录列举统一为唯一入口 VolumeViewLister（本地卷 + 外部卷）（[#898](https://github.com/cocomhub/sproxy/issues/898)） ([f4f513c](https://github.com/cocomhub/sproxy/commit/f4f513cc2f7acc93e5697286559431ff02bd6282))
* **volume:** 跨卷搬移只迁移 checksum，索引交由 Root 事件（V4 阶段二）（[#886](https://github.com/cocomhub/sproxy/issues/886)） ([9386d30](https://github.com/cocomhub/sproxy/commit/9386d300693ac9e2d08a59491b7239465a1f2830))

## [0.24.0](https://github.com/cocomhub/sproxy/compare/v0.23.0...v0.24.0) (2026-10-19)


### ⚠ BREAKING CHANGES

* **secretdata:** 物理树始终镜像逻辑树（移动用底层卷 mv 真实搬移）+ 只支持嵌套布局（旧扁平 fail-closed） ([#809](https://github.com/cocomhub/sproxy/issues/809))

### Added

* **archcheck:** 用户可见入口门禁 R25（root.Open/OpenFile 白名单制）+ 门禁驱动新收敛 ([8faf2dd](https://github.com/cocomhub/sproxy/commit/8faf2ddb40317950d74c6e5a0c48fb5647c1f0e1))
* **archcheck:** 用户可见入口门禁 R25（root.Open/OpenFile 白名单制）+ 门禁驱动新收敛 ([#762](https://github.com/cocomhub/sproxy/issues/762)) ([8faf2dd](https://github.com/cocomhub/sproxy/commit/8faf2ddb40317950d74c6e5a0c48fb5647c1f0e1))
* **audit,webui,volumes:** 审计包 + v0.23 Web UI 补齐 + 封装/配额收尾（含 4 处记账口径缺陷修复） ([#741](https://github.com/cocomhub/sproxy/issues/741)) ([832941f](https://github.com/cocomhub/sproxy/commit/832941f7ae5a0233b6332ad5c0e7edfba021e3fb))
* **capacity:** 配额记账唯一实现（分片日志账本）+ 卷 FS not-exist 契约收敛 + Web UI/真浏览器 e2e ([#826](https://github.com/cocomhub/sproxy/issues/826)) ([73c4502](https://github.com/cocomhub/sproxy/commit/73c4502b43f3ce4d64650722b085c952e077db92))
* **client:** 401 → ErrUnauthorized 哨兵——供调用方精确区分签名失效（仅 401 触发 SK 轮换） ([#742](https://github.com/cocomhub/sproxy/issues/742)) ([56210e2](https://github.com/cocomhub/sproxy/commit/56210e27a2da501a9b0127c9eafc469dd53c6c55))
* **cli:** quota 命令展示跨卷联邦配额视图（片 5 读侧端到端可用） ([#818](https://github.com/cocomhub/sproxy/issues/818)) ([a6c916f](https://github.com/cocomhub/sproxy/commit/a6c916f95e71351dc85540aaf077b5ff21a5d708))
* **cli:** sclient secret create --out 保存派生密钥到本地文件 ([#802](https://github.com/cocomhub/sproxy/issues/802)) ([7a92b8d](https://github.com/cocomhub/sproxy/commit/7a92b8d81e7438b04cdef787ddd89ee0c646a4ad))
* **cli:** sclient 统一 context 配置（config.yaml 单一事实源，根除双源分裂）([#832](https://github.com/cocomhub/sproxy/issues/832)) ([d5023aa](https://github.com/cocomhub/sproxy/commit/d5023aa21172110c04027007a11285ef33a20f2c))
* **cli:** 卷 URI 统一寻址（移除 --volume/--to-volume）+ Linux 命令集（ls/tree/rm）+ upload 卷 URI 目标 ([#807](https://github.com/cocomhub/sproxy/issues/807)) ([c066e6d](https://github.com/cocomhub/sproxy/commit/c066e6d5f9ed94d53305e1351935782fe9526086))
* **cli:** 卷感知工作目录（cd A:/path）+ 卷 URI 绝对语义 + 外部卷 mkdir 接线 ([#784](https://github.com/cocomhub/sproxy/issues/784)) ([b553beb](https://github.com/cocomhub/sproxy/commit/b553beb8b056d8c97e65dd297da4f5f2d354f064))
* **cli:** 新增 cp 命令（同卷/跨卷/卷 URI）+ 复制配额双账本（含加密卷部分 Range 校验修复） ([#786](https://github.com/cocomhub/sproxy/issues/786)) ([a1a928d](https://github.com/cocomhub/sproxy/commit/a1a928d4c7a07fe47c22b5285090de77ad0d4357))
* **cli:** 新增 sclient sealfile 本地加解密命令族（与 secretdata 卷同内核，产物可作卷加载直接播放） ([#796](https://github.com/cocomhub/sproxy/issues/796)) ([9f8c44f](https://github.com/cocomhub/sproxy/commit/9f8c44f94f5658f1462c841e7be0b41c4a33e767))
* **cloud:** 云端下载后转存（transfer 到目标卷——secretdata 自动加密/普通卷纯上传 + 三行为正交）([#732](https://github.com/cocomhub/sproxy/issues/732)) ([e7588b2](https://github.com/cocomhub/sproxy/commit/e7588b23efde4c67967ba285459c72437a73974a))
* **cluster:** 集群出口——凭证下发 + 出口卷访问持有节点真实卷（mesh 转发）([#739](https://github.com/cocomhub/sproxy/issues/739)) ([8706c1f](https://github.com/cocomhub/sproxy/commit/8706c1f84c6bb8dede6cb93f954419876e2fac93))
* **files:** 统一用户写内核 WriteTarget（全写面单一入口）+ S3/DAV 协议适配化 ([0d43a55](https://github.com/cocomhub/sproxy/commit/0d43a55055e5e4f745e02c99afb2e343b6e35880))
* **files:** 统一用户写内核 WriteTarget（全写面单一入口）+ S3/DAV 协议适配化 ([#765](https://github.com/cocomhub/sproxy/issues/765)) ([0d43a55](https://github.com/cocomhub/sproxy/commit/0d43a55055e5e4f745e02c99afb2e343b6e35880))
* **integrity:** 云端下载完整性校验——checksum 三态 + 语义校验管道 + 资源配额隔离 + damaged 重下闭环（[#743](https://github.com/cocomhub/sproxy/issues/743)） ([6504dc6](https://github.com/cocomhub/sproxy/commit/6504dc6e5b87e1a23306fd2bd79234bf772a3b9b))
* **lint:** 新增 containedctx + gocognit=15 双引擎对齐，落地 lint+Sonar 双排除纪律 ([#727](https://github.com/cocomhub/sproxy/issues/727)) ([1dc9140](https://github.com/cocomhub/sproxy/commit/1dc91401a35a297b67137f56cb7d2a98a301a552))
* **pikpak:** hybrid 多账号分片——账号区 chunk 分摊多账号并行下载（[#737](https://github.com/cocomhub/sproxy/issues/737)） ([d66927c](https://github.com/cocomhub/sproxy/commit/d66927c116230322248493cf63c562d16f358f92))
* **pikpak:** hybrid 混合下载器——分享直链+账号流量分片并行（[#734](https://github.com/cocomhub/sproxy/issues/734)） ([d5571dc](https://github.com/cocomhub/sproxy/commit/d5571dcf14f3470424996565f478c7a82a821d02))
* **pikpak:** hybrid 混合下载增强——.hybrid.downloading 临时文件/GCID 大小引导校验+命中轮次统计/去重增强/每 source 并发/32MiB ([#744](https://github.com/cocomhub/sproxy/issues/744)) ([8b2a42f](https://github.com/cocomhub/sproxy/commit/8b2a42ff4439e69c80d44b54d52975d5f09efbb3))
* **pikpak:** PikPak 网盘中转后端（官方 CLI 完整下载 + 分享自动发现） ([c36db9b](https://github.com/cocomhub/sproxy/commit/c36db9bcf9933041a5eb38ecbcbc3b684f27a1aa))
* **pikpak:** 多账号会话文件池——配额轮换 + 加密凭据卷（secretdata/shardseal）+ 账号管理命令 ([#725](https://github.com/cocomhub/sproxy/issues/725)) ([b46d36c](https://github.com/cocomhub/sproxy/commit/b46d36c3b67121d14f7d2ea2255e8684b29a40b6))
* **quota:** secretdata 卷按卷自报物理足迹记账（parity + meta pad）+ 外部卷删除释放 ([#799](https://github.com/cocomhub/sproxy/issues/799)) ([3a9569f](https://github.com/cocomhub/sproxy/commit/3a9569fb1558db1edcf6b8c24bca37ab80aa3283))
* **quota:** 加密卷容量按物理占用记账（S2 加密本地卷）+ 修删除路径单位陷阱 ([#798](https://github.com/cocomhub/sproxy/issues/798)) ([9dde51d](https://github.com/cocomhub/sproxy/commit/9dde51d2ae87901f0b67c09205209a92de4498b3))
* **quota:** 目录（mkdir/rmdir）按卷自报物理足迹记账（含递归祖先链） ([#801](https://github.com/cocomhub/sproxy/issues/801)) ([7becd46](https://github.com/cocomhub/sproxy/commit/7becd46e3d8d93be356a25e4df753c2eb1ccd39a))
* **quota:** 真值报告接入对账（secretdata 物理占用 + 卷池真值优先） ([#757](https://github.com/cocomhub/sproxy/issues/757)) ([18be15a](https://github.com/cocomhub/sproxy/commit/18be15aa121fed44936a34977c2ab0785f9db61a))
* **quota:** 配额查询联邦化——用户视图跨卷求和（片 5 读侧） ([#816](https://github.com/cocomhub/sproxy/issues/816)) ([1eab906](https://github.com/cocomhub/sproxy/commit/1eab906a4f9f10969df0bfc76581e55812098cd4))
* **quota:** 配额模型 v3 基础——分配账本 + 运维余量 + 排队重试（含规格文档） ([#797](https://github.com/cocomhub/sproxy/issues/797)) ([f855051](https://github.com/cocomhub/sproxy/commit/f855051f9660059ab261b7c48567d99805cab449))
* **secretdata:** 同卷复制 = 底层 blob 直拷 + 新 meta（同容器零 blob 写、走引用计数） ([#785](https://github.com/cocomhub/sproxy/issues/785)) ([98ae21d](https://github.com/cocomhub/sproxy/commit/98ae21de6672b5d6dfa7f04c2c0f4772f4e29aa1))
* **secretdata:** 流式加密写路径——可 seek 源逐块加密，内存峰值 O(单块) ([#763](https://github.com/cocomhub/sproxy/issues/763)) ([1bff025](https://github.com/cocomhub/sproxy/commit/1bff025092dc79f5104a4399dd529a3fc413afcf))
* **secretdata:** 物理树始终镜像逻辑树（移动用底层卷 mv 真实搬移）+ 只支持嵌套布局（旧扁平 fail-closed） ([#809](https://github.com/cocomhub/sproxy/issues/809)) ([c4da82e](https://github.com/cocomhub/sproxy/commit/c4da82e34925d932b2c6a68aecafc030e99b869f))
* **secretdata:** 目录容器物理嵌套 + 修递归 mkdir 配额静默不记账（P0）/外部卷 rmdir 释放 ([#806](https://github.com/cocomhub/sproxy/issues/806)) ([83c1a23](https://github.com/cocomhub/sproxy/commit/83c1a23d07854e4778e9ef2615b278aa69fd9073))
* **secret:** secret 加密卷 blob 命名匿名性收敛——base62 窗口 + HMAC 组签 + 256-bit 校验（[#740](https://github.com/cocomhub/sproxy/issues/740)） ([75fe1d2](https://github.com/cocomhub/sproxy/commit/75fe1d256d003ff26a4730eab5eaa65ea66cf6c8))
* **secret:** secret 加密卷——shardseal 分块加密 + secret_data/secrets 封装卷 + 目录保密/即时删/冗余扩展 ([#723](https://github.com/cocomhub/sproxy/issues/723)) ([4736424](https://github.com/cocomhub/sproxy/commit/473642435ac357c5f9f8eafd99035bbfa65c9155))
* **secrets:** secret 卷管理接线——双口令派生 + /api/secrets 端点 + CLI/WebUI ([#731](https://github.com/cocomhub/sproxy/issues/731)) ([7d12416](https://github.com/cocomhub/sproxy/commit/7d12416a7e7ab0955ef93007b143b9a82bb3f40a))
* **secret:** 加密卷 HTTP Range 随机访问播放 + 通用文件获取三态（共享/独享自动适配）([#735](https://github.com/cocomhub/sproxy/issues/735)) ([776c79d](https://github.com/cocomhub/sproxy/commit/776c79d3e4776ddf302805b00128634a36b01ad5))
* **secret:** 视频关键帧分块——加密卷 seek 只解目标段（边缓冲边播地基）([#733](https://github.com/cocomhub/sproxy/issues/733)) ([8c492a1](https://github.com/cocomhub/sproxy/commit/8c492a1a421ab4d96fab4472799043a8134cd782))
* **sync:** LogicalKey 归属键通道——sync.FS.WriteFile 携带归属（签名变更，零行为变更） ([#815](https://github.com/cocomhub/sproxy/issues/815)) ([eff3d95](https://github.com/cocomhub/sproxy/commit/eff3d950bcab89ea5123d0750b006062fae9f84a))
* **sync:** 本地 staging 路径复用机制（需暂存的卷只落一份，峰值 1×size） ([#752](https://github.com/cocomhub/sproxy/issues/752)) ([2c2db77](https://github.com/cocomhub/sproxy/commit/2c2db77b4cfb2ec7f65e3f6ca2b5e52c0c64bc09))
* **transfer:** 统一转存——归档=转存+预处理（可信卷接线 + 卷 URI 目标 + 加密/压缩） ([#805](https://github.com/cocomhub/sproxy/issues/805)) ([313ec8e](https://github.com/cocomhub/sproxy/commit/313ec8e4a03400f61f84c5761d3d3bef9516718c))
* **trash:** 回收站各卷独立 + 跨卷汇总（服务面/API/GC/WebUI 全链路 + 真浏览器 e2e） ([#830](https://github.com/cocomhub/sproxy/issues/830)) ([42abafa](https://github.com/cocomhub/sproxy/commit/42abafa4e2e7f25630b924d593b069ba20b27786))
* **trusted:** 可信卷——整文件完整性 sidecar + 卷级容量强制 + 元信息桶隔离 ([#746](https://github.com/cocomhub/sproxy/issues/746)) ([500b61f](https://github.com/cocomhub/sproxy/commit/500b61f9f02226cd57b0fa8d31019df0b34f5e80))
* **trusted:** 备份目标容量账本强一致 + 本地写后校验收敛 + meta tmp 孤儿清扫扩面 ([#754](https://github.com/cocomhub/sproxy/issues/754)) ([659a02c](https://github.com/cocomhub/sproxy/commit/659a02cbe20a19baf86ca2f91c59e97135c50485))
* **volume:** 外部卷源的封印机制（FS 级封印装饰器 + 装配处收口 + 防绕过门禁） ([869946b](https://github.com/cocomhub/sproxy/commit/869946b38f6df165b3de390014fa87c6b35a6d75))
* **volume:** 外部卷源的封印机制（FS 级封印装饰器 + 装配处收口 + 防绕过门禁） ([#788](https://github.com/cocomhub/sproxy/issues/788)) ([869946b](https://github.com/cocomhub/sproxy/commit/869946b38f6df165b3de390014fa87c6b35a6d75))
* **volume:** 统一存储卷模型——Kind/能力接口 + 配额层接线 + 单一查询面（含 4 处真实缺陷修复） ([#814](https://github.com/cocomhub/sproxy/issues/814)) ([87b0ee1](https://github.com/cocomhub/sproxy/commit/87b0ee171ebd6f2547208101092910d055cb7cef))
* **volume:** 跨卷移动/目录删除覆盖加密卷 + 修 CLI rmdir 恒 400（AD-4 源卷豁免） ([869946b](https://github.com/cocomhub/sproxy/commit/869946b38f6df165b3de390014fa87c6b35a6d75))
* **volume:** 跨卷移动/目录删除覆盖加密卷 + 修 CLI rmdir 恒 400（AD-4 源卷豁免） ([93d4a5a](https://github.com/cocomhub/sproxy/commit/93d4a5acd7cbfd0c62008a6df032116c97095494))
* **volume:** 跨卷移动/目录删除覆盖加密卷 + 修 CLI rmdir 恒 400（AD-4 源卷豁免） ([#787](https://github.com/cocomhub/sproxy/issues/787)) ([869946b](https://github.com/cocomhub/sproxy/commit/869946b38f6df165b3de390014fa87c6b35a6d75))
* **volume:** 跨卷移动/目录删除覆盖加密卷 + 修 CLI rmdir 恒 400（AD-4 源卷豁免） ([#787](https://github.com/cocomhub/sproxy/issues/787)) ([93d4a5a](https://github.com/cocomhub/sproxy/commit/93d4a5acd7cbfd0c62008a6df032116c97095494))
* **volume:** 通用封装卷机制（源目录封印）+ 用户可见加解密面收敛 + 真实占用配额与门禁强化 ([#755](https://github.com/cocomhub/sproxy/issues/755)) ([a8314ca](https://github.com/cocomhub/sproxy/commit/a8314cabe3b6a9a0c03d2c9c1aa7c370fa7f0f84))


### Fixed

* **backup:** 备份源经 Root（加密卷/封印卷可用）+「空路径 = 卷根/整卷」语义一致性 ([7f2dfda](https://github.com/cocomhub/sproxy/commit/7f2dfda1450cbb019adf26c5f99bafa3fa18ac0b))
* **backup:** 备份源经 Root（加密卷/封印卷可用）+「空路径 = 卷根/整卷」语义一致性 ([#773](https://github.com/cocomhub/sproxy/issues/773)) ([7f2dfda](https://github.com/cocomhub/sproxy/commit/7f2dfda1450cbb019adf26c5f99bafa3fa18ac0b))
* **capacity:** 容量/staging 记账残余收口（写失败复核 / 未知长度流式预留 / 排队唤醒 / 损坏指标） ([28d0b22](https://github.com/cocomhub/sproxy/commit/28d0b222d1e6beb7f35d9d498fc7c11d2e5e23ab))
* **capacity:** 容量/staging 记账残余收口（写失败复核 / 未知长度流式预留 / 排队唤醒 / 损坏指标） ([#767](https://github.com/cocomhub/sproxy/issues/767)) ([28d0b22](https://github.com/cocomhub/sproxy/commit/28d0b222d1e6beb7f35d9d498fc7c11d2e5e23ab))
* **capacity:** 用户卷上限继承 + 计数落盘策略（评审 F6/F9） ([#770](https://github.com/cocomhub/sproxy/issues/770)) ([e0f4d96](https://github.com/cocomhub/sproxy/commit/e0f4d9625d969abc13806cca737d50ee9203e52d))
* **checksum:** 校验和台账经 storage.Root（加密卷密文落盘 + 封印生效） ([#781](https://github.com/cocomhub/sproxy/issues/781)) ([674ec51](https://github.com/cocomhub/sproxy/commit/674ec51c5d6cbc1277e1a8a7bbce39405f4a7b6b))
* **cloud:** 云端下载三行为全链可靠收口 ([#738](https://github.com/cocomhub/sproxy/issues/738)) ([f9e9f07](https://github.com/cocomhub/sproxy/commit/f9e9f07fbb45582c81dfd62e674cc63ccece5975))
* **cloud:** 续传用例去掉时序敏感（消除负载下假红） ([#753](https://github.com/cocomhub/sproxy/issues/753)) ([4711953](https://github.com/cocomhub/sproxy/commit/47119530726c05ffaadbfc3f5293b54fa04f2bd9))
* **du:** 支持卷 URI 卷根与外部卷（此前 du &lt;卷&gt;:/ 恒 400、外部卷恒 404） ([#810](https://github.com/cocomhub/sproxy/issues/810)) ([e224e24](https://github.com/cocomhub/sproxy/commit/e224e24d14ca5c8b4d74cc5f07e0abb8cd998da2))
* **enclosure:** owner 限定声明改为「两个视图 + 全桶封印足迹」（A 方案修订版） ([c70e60b](https://github.com/cocomhub/sproxy/commit/c70e60b3f1ce685aaf5671aca16624e4bb3c40ad))
* **enclosure:** owner 限定声明改为「两个视图 + 全桶封印足迹」（A 方案修订版） ([#789](https://github.com/cocomhub/sproxy/issues/789)) ([c70e60b](https://github.com/cocomhub/sproxy/commit/c70e60b3f1ce685aaf5671aca16624e4bb3c40ad))
* **enclosure:** 封装卷在生产真正可用（secretdata wrapper 注册 + 防护薄层接线） ([f3c1c69](https://github.com/cocomhub/sproxy/commit/f3c1c697337356483299a0120d74b183be3e511a))
* **enclosure:** 封装卷在生产真正可用（secretdata wrapper 注册 + 防护薄层接线） ([#772](https://github.com/cocomhub/sproxy/issues/772)) ([f3c1c69](https://github.com/cocomhub/sproxy/commit/f3c1c697337356483299a0120d74b183be3e511a))
* **files:** rename/rmdir 释放口径与结算同源（secretdata 少释放 ⇒ 幽灵占用） ([#824](https://github.com/cocomhub/sproxy/issues/824)) ([946c8f5](https://github.com/cocomhub/sproxy/commit/946c8f5e082ff35598edc65fee2134e4dc2116a4))
* **files:** 删除释放金额不得被二次足迹查询覆盖（chargedHint 是唯一权威） ([#822](https://github.com/cocomhub/sproxy/issues/822)) ([fdc3a2c](https://github.com/cocomhub/sproxy/commit/fdc3a2c190d534efc3975eabf769f6d0a13a6890))
* **files:** 回收站清理按「用户可见逻辑长度」释放配额（加密卷配额漂移） ([f5a234c](https://github.com/cocomhub/sproxy/commit/f5a234c064f659f74d82a11fa0a1af4141b276a0))
* **files:** 回收站清理按「用户可见逻辑长度」释放配额（加密卷配额漂移） ([#774](https://github.com/cocomhub/sproxy/issues/774)) ([f5a234c](https://github.com/cocomhub/sproxy/commit/f5a234c064f659f74d82a11fa0a1af4141b276a0))
* **files:** 外部卷上传 checksum 回归 + 统一写内核 checksum/流式下沉 + trusted/keyframe ([#764](https://github.com/cocomhub/sproxy/issues/764)) ([60676a1](https://github.com/cocomhub/sproxy/commit/60676a1de0ef0a75dbc2d6f076ca2353b01ff692))
* **files:** 外部卷对象的硬删入口 + 修 S3 DELETE 缺 checksum 回归（评审 F1，P1） ([84f891a](https://github.com/cocomhub/sproxy/commit/84f891acdf21362966ce9c101048bdfddd79940a))
* **files:** 外部卷对象的硬删入口 + 修 S3 DELETE 缺 checksum 回归（评审 F1，P1） ([e0f4d96](https://github.com/cocomhub/sproxy/commit/e0f4d9625d969abc13806cca737d50ee9203e52d))
* **files:** 外部卷对象的硬删入口 + 修 S3 DELETE 缺 checksum 回归（评审 F1，P1） ([#771](https://github.com/cocomhub/sproxy/issues/771)) ([84f891a](https://github.com/cocomhub/sproxy/commit/84f891acdf21362966ce9c101048bdfddd79940a))
* **files:** 外部卷软删 fail-closed（此前静默降级为不可恢复硬删） ([#811](https://github.com/cocomhub/sproxy/issues/811)) ([5689778](https://github.com/cocomhub/sproxy/commit/5689778ca36cc18fee790dafd9f1264ea2a7b530))
* **files:** 搜索索引快照经 Root（加密卷上文件名密文落盘 + 封印生效） ([2e1a3ae](https://github.com/cocomhub/sproxy/commit/2e1a3ae3bdf11f25558617c163f9cc07cd842535))
* **files:** 搜索索引快照经 Root（加密卷上文件名密文落盘 + 封印生效） ([#777](https://github.com/cocomhub/sproxy/issues/777)) ([2e1a3ae](https://github.com/cocomhub/sproxy/commit/2e1a3ae3bdf11f25558617c163f9cc07cd842535))
* **files:** 版本字节按卷自报足迹记账（secretdata 少计 ⇒ 可超限） ([#823](https://github.com/cocomhub/sproxy/issues/823)) ([e861154](https://github.com/cocomhub/sproxy/commit/e8611543f10de167e5001aa69c589722fef2274a))
* **files:** 用户标签经 Root（加密卷上标签密文落盘 + 封印生效） ([4da43d1](https://github.com/cocomhub/sproxy/commit/4da43d176539aea7720bd54b2fb96eb4f947c71b))
* **files:** 用户标签经 Root（加密卷上标签密文落盘 + 封印生效） ([#778](https://github.com/cocomhub/sproxy/issues/778)) ([4da43d1](https://github.com/cocomhub/sproxy/commit/4da43d176539aea7720bd54b2fb96eb4f947c71b))
* **hooks:** pre-push 门禁按 sha 判定推送对 + 工作区一致性检查 ([#791](https://github.com/cocomhub/sproxy/issues/791)) ([3b47994](https://github.com/cocomhub/sproxy/commit/3b4799453544f89542b4cb51748df1fde99277a4))
* **hooks:** pre-push 门禁按 sha 判定推送对 + 工作区一致性检查（防「提交进索引旧版本」） ([3b47994](https://github.com/cocomhub/sproxy/commit/3b4799453544f89542b4cb51748df1fde99277a4))
* **hub:** 原子替换加有界重试（Windows sharing violation）——flake 收口第 1 批 ([a6e9a19](https://github.com/cocomhub/sproxy/commit/a6e9a19fe0a69d3361d7b471d4c5753268dde11b))
* **hub:** 原子替换加有界重试（Windows sharing violation）+ flake 清单分诊 ([#792](https://github.com/cocomhub/sproxy/issues/792)) ([a6e9a19](https://github.com/cocomhub/sproxy/commit/a6e9a19fe0a69d3361d7b471d4c5753268dde11b))
* **kad:** FlushPersist join 在途回调根治 TempDir 清理竞态 + sonar 排除体系 ([#716](https://github.com/cocomhub/sproxy/issues/716)) ([0913767](https://github.com/cocomhub/sproxy/commit/09137671eb6dca18474c003bcefbb2037de4b293))
* **mux:** 心跳 Pong 用例等待门补齐「指标已落账」（消除 CI 假红） ([#780](https://github.com/cocomhub/sproxy/issues/780)) ([459b69a](https://github.com/cocomhub/sproxy/commit/459b69a91e2930159bbc3e20e73c579e632e0c7a))
* **pikpak:** hybrid 下载韧性 + 零尾定点重建 + 凭证自动续期 ([#749](https://github.com/cocomhub/sproxy/issues/749)) ([56869bd](https://github.com/cocomhub/sproxy/commit/56869bd73200ff70fb34c5e721db4aa3f23963c7))
* **pikpak:** REST 鉴权 token 改读会话凭据文件 + 真实 API 兼容（size string/自分享免 restore）([#729](https://github.com/cocomhub/sproxy/issues/729)) ([84d517a](https://github.com/cocomhub/sproxy/commit/84d517a2dd5cc43eeac7b59a1c4f508385ba0c23))
* **quota,volume,transfer,cloud,secretdata,files,server:** 生产加固审核全量修复（根因收敛 + 门禁 R31–R34 + 记账同源 + §S4 分配账本接线）([#827](https://github.com/cocomhub/sproxy/issues/827)) ([3885807](https://github.com/cocomhub/sproxy/commit/388580791a38a3595e276c1b4216a6f1a86c02b7))
* **quota:** 卷真值计入目录 meta blob（对账同源，防周期对账改回目录字节） ([#804](https://github.com/cocomhub/sproxy/issues/804)) ([d704eb5](https://github.com/cocomhub/sproxy/commit/d704eb5aaf816c8b261cc76d5635a4efde1ba52d))
* **quota:** 外部卷改名按前后实测足迹调整配额（secretdata 改名重写 meta blob） ([#803](https://github.com/cocomhub/sproxy/issues/803)) ([705fcb8](https://github.com/cocomhub/sproxy/commit/705fcb848ac862dc85c56219b1c826c6ddd432ee))
* **s3:** S3 multipart 在途 part 记账（上传期强制额度 + complete 账目转移） ([#756](https://github.com/cocomhub/sproxy/issues/756)) ([513cc27](https://github.com/cocomhub/sproxy/commit/513cc276d2b073edf3ddeba57843dab9ee4c942b))
* **secretdata:** ListDir 跨源去重（同一目录不再重复出现） ([#808](https://github.com/cocomhub/sproxy/issues/808)) ([d11f8ff](https://github.com/cocomhub/sproxy/commit/d11f8ff00770f96841baedce2dbc7c470567137d))
* **secretdata:** 加密卷 CLI 文件面收口（list/checksum/改名）+ 卷 URI 寻址（A:/a/b/c） ([#782](https://github.com/cocomhub/sproxy/issues/782)) ([32c6f8a](https://github.com/cocomhub/sproxy/commit/32c6f8a26162a507be781fbe8019a6192eda5d7c))
* **secretdata:** 生产加固全量修复（4×P1）+ 读路径架构级根治（复用既有 RangeSeeker/OpenRangeRead，temp → 0，净减 83 行）([#828](https://github.com/cocomhub/sproxy/issues/828)) ([fdf5f84](https://github.com/cocomhub/sproxy/commit/fdf5f845551781a0a334f5817d34b5a27444a850))
* **secrets:** 卷内 secrets 目录经 Root（加密卷上密钥材料密文落盘） ([3a2515a](https://github.com/cocomhub/sproxy/commit/3a2515a5740225e637128bceeefef504a8fb25e0))
* **secrets:** 卷内 secrets 目录经 Root（加密卷上密钥材料密文落盘） ([#776](https://github.com/cocomhub/sproxy/issues/776)) ([3a2515a](https://github.com/cocomhub/sproxy/commit/3a2515a5740225e637128bceeefef504a8fb25e0))
* **server:** presign 直传 complete 强制登记（双账本 + sidecar/台账）——关闭容量/配额旁路（P0） ([4c244c0](https://github.com/cocomhub/sproxy/commit/4c244c0ee6c4aea8ded15abfcfc146cb23ef91c0))
* **server:** presign 直传 complete 强制登记（双账本 + sidecar/台账）——关闭容量/配额旁路（P0） ([#793](https://github.com/cocomhub/sproxy/issues/793)) ([4c244c0](https://github.com/cocomhub/sproxy/commit/4c244c0ee6c4aea8ded15abfcfc146cb23ef91c0))
* **server:** 用户内容读写一律经用户可见入口（加密卷读密文/写明文收敛 + 归档 TOCTOU 降级） ([d441524](https://github.com/cocomhub/sproxy/commit/d4415248ed95b8f5e7e223389abc85926665526a))
* **server:** 用户内容读写一律经用户可见入口（加密卷读密文/写明文收敛 + 归档 TOCTOU 降级） ([#761](https://github.com/cocomhub/sproxy/issues/761)) ([d441524](https://github.com/cocomhub/sproxy/commit/d4415248ed95b8f5e7e223389abc85926665526a))
* **sonar:** JS NOSONAR 改裸格式 + kad_test S8193——SonarJS 不支持规则号后缀 ([#718](https://github.com/cocomhub/sproxy/issues/718)) ([defd9ae](https://github.com/cocomhub/sproxy/commit/defd9ae2212c520f16f9afbc43a5e2b1194e1d37))
* **sonar:** master 非 JS issue 清零——S1192 flag 常量 + S107 参数收敛 + S3776 handle 深收敛 ([#730](https://github.com/cocomhub/sproxy/issues/730)) ([36f15b1](https://github.com/cocomhub/sproxy/commit/36f15b166af3c41a4e6da8cc371df242b849fd28))
* **storage:** 封印比较补 Unicode NFC 归一 + Windows 8.3 短名别名展开（含平台实测） ([f1ae907](https://github.com/cocomhub/sproxy/commit/f1ae907ed90cc3b4e0748b4c1cce6e6dc66aa4e2))
* **storage:** 封印比较补 Unicode NFC 归一 + Windows 8.3 短名别名展开（含平台实测） ([#758](https://github.com/cocomhub/sproxy/issues/758)) ([f1ae907](https://github.com/cocomhub/sproxy/commit/f1ae907ed90cc3b4e0748b4c1cce6e6dc66aa4e2))
* **sync:** RangeReader 长度契约显式化 + 三处实现对齐（消除尾开区间与静默短读） ([8240f06](https://github.com/cocomhub/sproxy/commit/8240f0648fca333c2f3c6f175903e3f7bc14befd))
* **sync:** RangeReader 长度契约显式化 + 三处实现对齐（消除尾开区间与静默短读） ([#790](https://github.com/cocomhub/sproxy/issues/790)) ([8240f06](https://github.com/cocomhub/sproxy/commit/8240f0648fca333c2f3c6f175903e3f7bc14befd))
* **test:** SignalShutdown/GoroutineLeak 收敛判据——根治 [#584](https://github.com/cocomhub/sproxy/issues/584)/[#585](https://github.com/cocomhub/sproxy/issues/585) flake ([#736](https://github.com/cocomhub/sproxy/issues/736)) ([e26713f](https://github.com/cocomhub/sproxy/commit/e26713f0701a5b081d16cdb474b016145bf07d05))
* **trusted:** UpdateMetaExtra 远端前置交叉校验收口（第 7 轮评审 ⑤ M9c 残余） ([abcc530](https://github.com/cocomhub/sproxy/commit/abcc530698fbf9e46cca01bf323c30752a470b4d))
* **trusted:** UpdateMetaExtra 远端前置交叉校验收口（第 7 轮评审 ⑤ M9c 残余） ([#769](https://github.com/cocomhub/sproxy/issues/769)) ([abcc530](https://github.com/cocomhub/sproxy/commit/abcc530698fbf9e46cca01bf323c30752a470b4d))
* **trusted:** 崩溃窗口的陈旧 sidecar 分类与可修复化（不再永久无提示 fail-closed） ([fc52b90](https://github.com/cocomhub/sproxy/commit/fc52b90cc6e9a4abecb46b6e79e9138faea0126d))
* **trusted:** 崩溃窗口的陈旧 sidecar 分类与可修复化（不再永久无提示 fail-closed） ([#759](https://github.com/cocomhub/sproxy/issues/759)) ([fc52b90](https://github.com/cocomhub/sproxy/commit/fc52b90cc6e9a4abecb46b6e79e9138faea0126d))
* **trusted:** 第 10 批——远端写后轻量交叉校验 / md5 非权威先刷新重验 / S3 孤儿会话清扫 / 重试归因 ([#751](https://github.com/cocomhub/sproxy/issues/751)) ([760f59a](https://github.com/cocomhub/sproxy/commit/760f59ada54593b514e305e57df765ac1433b31a))
* **trusted:** 第 7 轮 C 面 CRITICAL 全修——同步前缀视图/损坏 sidecar fail-closed/Range 先验后发/302 直链约束 ([#747](https://github.com/cocomhub/sproxy/issues/747)) ([75275fa](https://github.com/cocomhub/sproxy/commit/75275fa29b4ce7a0157e4f50084d3007095d29fc))
* **trusted:** 第 8 批 M1/M2/M5/M7/M8 + MINOR（写面联动/锁键归一/staging 独立池/组合链测试/装饰器平权） ([#748](https://github.com/cocomhub/sproxy/issues/748)) ([468a459](https://github.com/cocomhub/sproxy/commit/468a45925c3438d83bba147e6305adf4ebd1b069))
* **trusted:** 第 9 批——skip_verify 装配告警 / Inner 逃生口门禁 R22 / staging 观察者收敛 / 去掉转存死值 ([#750](https://github.com/cocomhub/sproxy/issues/750)) ([16ade95](https://github.com/cocomhub/sproxy/commit/16ade95880d0fd2bc69f870ef49bc4ca22162703))
* **trusted:** 集群出口卷的真实完整性校验（remote meta 面 + 出口自带 meta.Provider） ([80d59b2](https://github.com/cocomhub/sproxy/commit/80d59b287d51c47445f5a523263391521549b150))
* **trusted:** 集群出口卷的真实完整性校验（remote meta 面 + 出口自带 meta.Provider） ([#766](https://github.com/cocomhub/sproxy/issues/766)) ([80d59b2](https://github.com/cocomhub/sproxy/commit/80d59b287d51c47445f5a523263391521549b150))
* **volumes:** 卷内元数据台账（云任务状态/分享/计量）一律经 storage.Root + 加密卷 e2e（[#779](https://github.com/cocomhub/sproxy/issues/779)） ([a70e2b8](https://github.com/cocomhub/sproxy/commit/a70e2b8690d5e4347fc1de74637dd7143a0bb244))


### Changed

* **archcheck:** 新增「卷根直连适配器」门禁 R26（NewLocalFS 调用点登记制） ([eef49f8](https://github.com/cocomhub/sproxy/commit/eef49f8f67d3044e3219b0c33f2bf1fc5fde39e9))
* **archcheck:** 新增「卷根直连适配器」门禁 R26（NewLocalFS 调用点登记制） ([#775](https://github.com/cocomhub/sproxy/issues/775)) ([eef49f8](https://github.com/cocomhub/sproxy/commit/eef49f8f67d3044e3219b0c33f2bf1fc5fde39e9))
* **baidupcs:** secretdata over 真实百度网盘 e2e（凭据门控 + WSL 实跑通过 + 卷根范围修正） ([#831](https://github.com/cocomhub/sproxy/issues/831)) ([e7bd6d4](https://github.com/cocomhub/sproxy/commit/e7bd6d4655fc4fb95a2f69b87772f980b2c8ba20))
* **closeout:** 容量计数器读侧加锁（防御性）+ 清理两处 stale 设计文档残余 ([853575c](https://github.com/cocomhub/sproxy/commit/853575c7e6df460012b46d540384e46c3e85350b))
* **closeout:** 容量计数器读侧加锁（防御性）+ 清理两处 stale 设计文档残余 ([#795](https://github.com/cocomhub/sproxy/issues/795)) ([853575c](https://github.com/cocomhub/sproxy/commit/853575c7e6df460012b46d540384e46c3e85350b))
* **deps:** bump actions/download-artifact from 7.0.0 to 8.0.1 ([#721](https://github.com/cocomhub/sproxy/issues/721)) ([093f3ed](https://github.com/cocomhub/sproxy/commit/093f3edf6d34db0db243a043c49b433568af06dd))
* **deps:** bump benchmark-action/github-action-benchmark ([#719](https://github.com/cocomhub/sproxy/issues/719)) ([45151c9](https://github.com/cocomhub/sproxy/commit/45151c9b80de28ba6526d69cf5e9fda3928752f3))
* **deps:** bump codecov/codecov-action from 7.0.0 to 7.1.1 ([#722](https://github.com/cocomhub/sproxy/issues/722)) ([d72e245](https://github.com/cocomhub/sproxy/commit/d72e245f29b5719da8835080b9e1837086636fa0))
* **deps:** bump sonarsource/sonarqube-scan-action from 8.2.1 to 8.2.2 ([#720](https://github.com/cocomhub/sproxy/issues/720)) ([131ec9f](https://github.com/cocomhub/sproxy/commit/131ec9f373b4f7e722ad6e2c969304fe9fbc4c33))
* **design:** §13.1b 重新裁定——§13 收益被高估，不建议实施（3 条前提逐条证伪） ([#821](https://github.com/cocomhub/sproxy/issues/821)) ([3b7b376](https://github.com/cocomhub/sproxy/commit/3b7b376086c7abd0bee513ed046b77ab89f96a5b))
* **design:** 写侧统一目标架构定稿（QuotaVolume 单一记账权威）+ 前提更正 ([#819](https://github.com/cocomhub/sproxy/issues/819)) ([d56fd39](https://github.com/cocomhub/sproxy/commit/d56fd3937dbf5d1a00232eadb92e7d3195e95b17))
* **design:** 更正 §13.2 目标形态为依赖倒置（分层门禁 R2 禁止 pkg/files → registry） ([#820](https://github.com/cocomhub/sproxy/issues/820)) ([2ca5fb4](https://github.com/cocomhub/sproxy/commit/2ca5fb46e78e52ea15dc29865850f46daa58f72d))
* **flake:** 收口第 2 批——watch 负向判据去弱化 + notify 等待放宽 + 3 条核实 stale ([cb967fe](https://github.com/cocomhub/sproxy/commit/cb967febdadfd0d44d32938e9ac836569ef0b3c4))
* **flake:** 收口第 2 批——watch 负向判据去弱化 + notify 等待放宽 + 3 条核实 stale ([#794](https://github.com/cocomhub/sproxy/issues/794)) ([cb967fe](https://github.com/cocomhub/sproxy/commit/cb967febdadfd0d44d32938e9ac836569ef0b3c4))
* **hooks:** pre-commit 增量轻量化 + 新增 pre-push 全量门禁 + 错误落盘回归锁定 ([#726](https://github.com/cocomhub/sproxy/issues/726)) ([bf9f705](https://github.com/cocomhub/sproxy/commit/bf9f7058325d09d9d0806b4331e2741565d0a473))
* **pikpak:** 修续传用例的时序竞态断言 + 补确定性「已记录分片必跳过」用例 ([#812](https://github.com/cocomhub/sproxy/issues/812)) ([47b8c23](https://github.com/cocomhub/sproxy/commit/47b8c2307f06b3d705477fdf8083afbd880e6f87))
* **pikpak:** 子模块 go.mod 去 replace——支持外部直接 import 特定 commit ([#745](https://github.com/cocomhub/sproxy/issues/745)) ([cb55fb4](https://github.com/cocomhub/sproxy/commit/cb55fb4dd0bea053f93618dd8052e50a23fc4c2d))
* **sclient:** cmd/sclient 23 处复杂度设计修复 + 移除 lint 豁免 ([#728](https://github.com/cocomhub/sproxy/issues/728)) ([d6145ea](https://github.com/cocomhub/sproxy/commit/d6145ea6ada190af387f8d0c064dc3b243eae704))
* **secretdata:** 块级交错上传 + 秒传按块刷新 + 三轮独立审核全量修复 ([#829](https://github.com/cocomhub/sproxy/issues/829)) ([89275aa](https://github.com/cocomhub/sproxy/commit/89275aab68733915f6b9d6ad93f794e603c2309f))
* **secretdata:** 文件改名只重写 meta blob（内容零改动、不重加密） ([#783](https://github.com/cocomhub/sproxy/issues/783)) ([bc35d02](https://github.com/cocomhub/sproxy/commit/bc35d022b245f93122977d8f16f843bca02cdd90))
* **server:** meta tmp 孤儿清扫加进程级节流（消除写路径全目录 O(n²) 枚举） ([272a144](https://github.com/cocomhub/sproxy/commit/272a1447b29d66b3b26142c2f3d169b2b1d5150b))
* **server:** meta tmp 孤儿清扫加进程级节流（消除写路径全目录 O(n²) 枚举） ([#760](https://github.com/cocomhub/sproxy/issues/760)) ([272a144](https://github.com/cocomhub/sproxy/commit/272a1447b29d66b3b26142c2f3d169b2b1d5150b))
* **server:** 卷用量查询收敛为唯一实现 + R30 棘轮门禁 ([#817](https://github.com/cocomhub/sproxy/issues/817)) ([0fa8046](https://github.com/cocomhub/sproxy/commit/0fa80465d35d1aadb0566d16d3d82d0357065fea))
* **trusted:** 读侧「直算兜底」措辞全量纠正为「读侧不校验（sidecar 缺失=零校验）」 ([c6d48d4](https://github.com/cocomhub/sproxy/commit/c6d48d477f9eb6f0968b0010ea6969d80e7c693b))
* **trusted:** 读侧「直算兜底」措辞全量纠正为「读侧不校验（sidecar 缺失=零校验）」 ([#768](https://github.com/cocomhub/sproxy/issues/768)) ([c6d48d4](https://github.com/cocomhub/sproxy/commit/c6d48d477f9eb6f0968b0010ea6969d80e7c693b))
* **volume:** migrate pkg/baidupcs to pkg/volume/ext/baidupcs ([#724](https://github.com/cocomhub/sproxy/issues/724)) ([39a7864](https://github.com/cocomhub/sproxy/commit/39a7864cb1414e5450cd84ea9311ffe689edd3d2))

## [0.23.0](https://github.com/cocomhub/sproxy/compare/v0.22.0...v0.23.0) (2026-10-01)


### Added

* **ai:** AI 事件流水线——AIEventConsumer 变更事件 → 去重入队 ([#667](https://github.com/cocomhub/sproxy/issues/667)) ([bd25919](https://github.com/cocomhub/sproxy/commit/bd259191b3543e40c3e513ae1f44b2be98cfcc6a))
* **client:** sclient 接线下载回退代理——--download-proxy / download_proxy 配置 ([#706](https://github.com/cocomhub/sproxy/issues/706)) ([f944e89](https://github.com/cocomhub/sproxy/commit/f944e89843354f26179cbaf51409c693972303e0))
* **client:** 下载直连失败/超时自动回退本地代理重发 ([#699](https://github.com/cocomhub/sproxy/issues/699)) ([215ad9d](https://github.com/cocomhub/sproxy/commit/215ad9dca9ed3b05836f9b2f8dedcae9a30e11e0))
* **sonar:** 新增防回归 SKILL 契约 + CI 接入新 issue 质量门禁 + 配置收敛归档 ([#713](https://github.com/cocomhub/sproxy/issues/713)) ([2368e54](https://github.com/cocomhub/sproxy/commit/2368e5474e5a4b9eed68b576b78abe02b96cf901))


### Fixed

* **build:** make fmt-all 分块+正斜杠 gofmt（Windows 32K 命令行上限） ([3e49dd8](https://github.com/cocomhub/sproxy/commit/3e49dd8c77f0b3e9f493ed8e7f14ee230ebf523a))
* **cloud:** stall 型测试 DownloadTimeout 300ms→2s——修 CI 偶发超时 ([#709](https://github.com/cocomhub/sproxy/issues/709)) ([423d7fc](https://github.com/cocomhub/sproxy/commit/423d7fcdf55ec3ddc5339143eb46ff9a1f8e073a))
* **cloud:** 云下载链校验通过才删云端 ([#700](https://github.com/cocomhub/sproxy/issues/700)) ([f037114](https://github.com/cocomhub/sproxy/commit/f0371140c2016da536e79079f6ee41a723b03189))
* **s3:** S3 bucket 测试签名与 x-amz-date 头时间同源 ([#702](https://github.com/cocomhub/sproxy/issues/702)) ([b002fc4](https://github.com/cocomhub/sproxy/commit/b002fc4ed9442b1034264ec90062f864c19a95bb))
* **sclient:** runBatchConcurrent 返回后 progress 终值收敛 ([#703](https://github.com/cocomhub/sproxy/issues/703)) ([add4b57](https://github.com/cocomhub/sproxy/commit/add4b57ae2e78bd9c8266a997b853bdcdb349ad8))
* **sonar:** archcheck S3776×17 注释豁免 + dnspod 空 go.sum——收尾剩余项 ([#711](https://github.com/cocomhub/sproxy/issues/711)) ([98ff809](https://github.com/cocomhub/sproxy/commit/98ff8096e585136fc406b386a93971988dd9a88d))
* **sonar:** BLOCKER NOSONAR 格式修正 + pkg/backup S107 参数收敛 ([#692](https://github.com/cocomhub/sproxy/issues/692)) ([e093030](https://github.com/cocomhub/sproxy/commit/e0930306522970db5550c2b79dcc21a507ccab7e))
* **sonar:** NOSONAR 改行尾格式——S2083/S6096/S1313/S2092/S8196 真正生效 ([#704](https://github.com/cocomhub/sproxy/issues/704)) ([64565b1](https://github.com/cocomhub/sproxy/commit/64565b164b8adea7d51b7eb5141f0dcf84478c5a))
* **sonar:** S8193 内联/S8205 双层命名/S7688 [[ ]]——[#705](https://github.com/cocomhub/sproxy/issues/705) 复核残留 ([#707](https://github.com/cocomhub/sproxy/issues/707)) ([5c95c6d](https://github.com/cocomhub/sproxy/commit/5c95c6d60a0c9054206268da2cc9285637a44d29))
* **sonar:** S8242 结构体 ctx 字段豁免 + cipher/transform 注册表测试竞态修复 ([#701](https://github.com/cocomhub/sproxy/issues/701)) ([4e72aed](https://github.com/cocomhub/sproxy/commit/4e72aed296b212c537d9ddcb98219ef20b7575fb))
* **sonar:** upload.js S9382 NOSONAR 改行尾格式——[#708](https://github.com/cocomhub/sproxy/issues/708) 遗留 ([#710](https://github.com/cocomhub/sproxy/issues/710)) ([3f94821](https://github.com/cocomhub/sproxy/commit/3f94821f34f36818b2923cc11d6a0f560ab98f4c))
* **sonar:** 修复 63 项安全/可靠性告警（P1 根因批） ([35c229c](https://github.com/cocomhub/sproxy/commit/35c229ceb08545c7a05dd666b9b872d7f794f613))
* **sonar:** 修复 grpc/webrtc 排除移除后暴露的 12 个 issue + sonar test 口径 + 门禁非阻断 ([#715](https://github.com/cocomhub/sproxy/issues/715)) ([68a15dd](https://github.com/cocomhub/sproxy/commit/68a15dd1364c3eb5ad885d3366f27e0e91af91a9))


### Changed

* **infra:** 覆盖率聚合全部 module + Sonar 纯消费 + fuzz 并入 chaos + MinIO 迁移 ([#712](https://github.com/cocomhub/sproxy/issues/712)) ([6cd6686](https://github.com/cocomhub/sproxy/commit/6cd6686ab92031a8145acb41e2db30d14e99b194))
* **roadmap:** 12.2-4 AI 事件流水线已落地（[#667](https://github.com/cocomhub/sproxy/issues/667)） ([#669](https://github.com/cocomhub/sproxy/issues/669)) ([9be7467](https://github.com/cocomhub/sproxy/commit/9be7467c5309d7e6b55719cbbb07a4d582a68915))
* **roadmap:** 13.1 WebUI 易用性系列 V2-V6 设计文档 ([#680](https://github.com/cocomhub/sproxy/issues/680)) ([3e16e5a](https://github.com/cocomhub/sproxy/commit/3e16e5a83cfd9d27458ab44d844bdd0b08003d23))
* **roadmap:** 第 13 章 v0.23+ 深化规划——Web UI 易用性头等 + 可交互 Hub 拓扑设计 ([#678](https://github.com/cocomhub/sproxy/issues/678)) ([b890154](https://github.com/cocomhub/sproxy/commit/b890154c84c86fec4e5ec4a0e0243c143a4b5333))
* **sonar:** Go misc 12 项清零——S4144 去重/S8209 分组/S8205 命名类型等 ([#705](https://github.com/cocomhub/sproxy/issues/705)) ([c974016](https://github.com/cocomhub/sproxy/commit/c9740164d705c49033d3f488fc311557336042c3))
* **sonar:** misc 批次——S1313/S8193/S8242 NOSONAR + helm/shell 基建 + addlicense 锁文件 ([#698](https://github.com/cocomhub/sproxy/issues/698)) ([0ae0102](https://github.com/cocomhub/sproxy/commit/0ae01024bcd60fe635351c3e06acc7e29371a06d))
* **sonar:** P2-A 消除 86 项命名/空实现告警 + CI/测试隔离修复 ([0713fc6](https://github.com/cocomhub/sproxy/commit/0713fc66883ef130ad8e6c1d0a5eff629330444e))
* **sonar:** P2-B 消除 134 项重复字面量告警（常量抽取 + 依据化） ([9b4f7b0](https://github.com/cocomhub/sproxy/commit/9b4f7b0779ba3b7739248428bb029b417492a95d))
* **sonar:** P2-C 消除 127 项多余变量声明告警（if-init 内联） ([8778543](https://github.com/cocomhub/sproxy/commit/877854388292b4ace6c7ea8e524ca4d20aef36dc))
* **sonar:** P2-D 消除 30 项杂项告警（P2 收官） ([4060617](https://github.com/cocomhub/sproxy/commit/40606177f11ec6a2f69b06af493c6acaadf8310d))
* **sonar:** P3 认知复杂度首拆（Validate 419 + walkDir 41） ([514f9f7](https://github.com/cocomhub/sproxy/commit/514f9f7e751faf09c28eb8857f62e6f61b7fa353))
* **sonar:** P3-a cmd 侧 34 项复杂度抽取 ([6017410](https://github.com/cocomhub/sproxy/commit/6017410b3b47574855d265baf65befe82c308d00))
* **sonar:** P3-b pkg 侧 20 项复杂度抽取（70+ helper） ([058de59](https://github.com/cocomhub/sproxy/commit/058de59b1b514700f3bc26bd98ce025594d424ec))
* **sonar:** P3-c 下一梯队 35 项复杂度抽取（含 P3-a 重叠文件取舍） ([f8ef88b](https://github.com/cocomhub/sproxy/commit/f8ef88b70ad5ec960eba22ecc0debeda5829cca5))
* **sonar:** P3-d server/files 59 项复杂度抽取 ([42cc335](https://github.com/cocomhub/sproxy/commit/42cc335614239de93a54dda2a46d36f8e31ab97e))
* **sonar:** P3-e cloud/sync 29 项复杂度抽取 ([3242844](https://github.com/cocomhub/sproxy/commit/3242844cc4ca7fc8ed398363c5ffe95e21c75f6c))
* **sonar:** P3-f cmd/tunnel/client 80 项复杂度抽取（独立审核 PASS） ([f8951c4](https://github.com/cocomhub/sproxy/commit/f8951c4d6f4ea5d871e5a6d9ad34817a7896c061))
* **sonar:** P3-g cmd 残余 15 项复杂度（runServer 231→1，独立审核 PASS） ([e6692d3](https://github.com/cocomhub/sproxy/commit/e6692d3d43cb4013fcf34a949cd1af6f7fbd7343))
* **sonar:** P3-h pkg/测试残余 14 项复杂度（独立审核 PASS） ([883001a](https://github.com/cocomhub/sproxy/commit/883001a22bb02e5a49f8a941181968800d593978))
* **sonar:** P3-i pkg 生产残余 90 项复杂度（独立审核 PASS） ([3941b49](https://github.com/cocomhub/sproxy/commit/3941b4990a731d159079ae97a137c5e814e8aa39))
* **sonar:** P3-j 测试残余 133 项复杂度清零（独立审核 PASS） ([537595f](https://github.com/cocomhub/sproxy/commit/537595f5a958ff243e3aa0a269910db66ead4a19))
* **sonar:** P3-k web/e2e 测试 13 项复杂度（独立审核 PASS-with-notes） ([fa3f283](https://github.com/cocomhub/sproxy/commit/fa3f2832371671d497f6dea7047353fae65c62c9))
* **sonar:** P4 前端 JS 现代化（可选链/const/三元重组 396 项） ([cc497e0](https://github.com/cocomhub/sproxy/commit/cc497e06187a1bdb3b487a152dd9ea1df95c44ce))
* **sonar:** S-JS promise 100 项清零——S9383 void 标记/S9381 展平/S9382 并行化 ([#708](https://github.com/cocomhub/sproxy/issues/708)) ([8981029](https://github.com/cocomhub/sproxy/commit/8981029c314b940a6a479421886f3dc2c91e03da))
* **sonar:** S-JS 前端残余清理——57 项 web/static Sonar issue 清零 ([#697](https://github.com/cocomhub/sproxy/issues/697)) ([0a541b8](https://github.com/cocomhub/sproxy/commit/0a541b8a8dd9d460085779774055ad95d8ddfe5d))
* **sonar:** S107-a pkg 侧参数分组——27 个超参函数收敛为选项/上下文结构体 ([#696](https://github.com/cocomhub/sproxy/issues/696)) ([3c0cc15](https://github.com/cocomhub/sproxy/commit/3c0cc15a416e9906c25ceba8aad980983dd4584a))
* **sonar:** S107-b tunnel/cmd/downloader 参数分组——29 个超参函数收敛 ([#695](https://github.com/cocomhub/sproxy/issues/695)) ([1c76df4](https://github.com/cocomhub/sproxy/commit/1c76df46d1430caf7e3781d4f0ba8a0c7a20f9a2))
* **sonar:** S107-c 其余包参数收敛——share/volume/sproxysig 等独有改动 ([#694](https://github.com/cocomhub/sproxy/issues/694)) ([96e896a](https://github.com/cocomhub/sproxy/commit/96e896a55fba92e813b2803912f07e28eb4fd10a))
* **sonar:** S1135 TODO 清理 + S3776 残余（contextSetApply/relayDialTransport 拆分） ([#693](https://github.com/cocomhub/sproxy/issues/693)) ([f060d3c](https://github.com/cocomhub/sproxy/commit/f060d3ca586a4f80c7044b2577600b44edababdd))
* **sonar:** 审核发现汇总修复——config_validate 二次分解 + hook 基础设施 ([f34b5ea](https://github.com/cocomhub/sproxy/commit/f34b5ea61559ab45dfadd7c8474d023df7f63791))

## [0.22.0](https://github.com/cocomhub/sproxy/compare/v0.21.0...v0.22.0) (2026-09-27)


### Added

* **backup:** 备份 P2——/api/backup 路由 + federated 写面 + sclient 定时 ([#664](https://github.com/cocomhub/sproxy/issues/664)) ([a5112fd](https://github.com/cocomhub/sproxy/commit/a5112fd4d615372777a5bd0581d803fd612c894c))
* **client:** 运行中凭据自动轮换——RenewAccessKey 热替换 + credrotate 统一工具 ([#641](https://github.com/cocomhub/sproxy/issues/641)) ([d029375](https://github.com/cocomhub/sproxy/commit/d029375e16fe21fd69db748c629f9a1a72bfbd67))
* **cluster:** 只读副本接入——WriteGuard 写面门 + 读面全开（replica 模式） ([#659](https://github.com/cocomhub/sproxy/issues/659)) ([83a4ccf](https://github.com/cocomhub/sproxy/commit/83a4ccffccc6bf8ed3aafa099614cd6d644359f0))
* **cluster:** 集群写面协调——事件→副本索引失效桥接 ([#636](https://github.com/cocomhub/sproxy/issues/636)) ([0cf061d](https://github.com/cocomhub/sproxy/commit/0cf061db8464de552af814e7c0fe512f26bce742))
* **cluster:** 集群扩缩容管理——ClusterConfig + NodeRegistry + /api/cluster 端点 ([#635](https://github.com/cocomhub/sproxy/issues/635)) ([886048f](https://github.com/cocomhub/sproxy/commit/886048f9a82e523f3cae38ca19fb4361d342f421))
* **cluster:** 集群索引一致性——IndexEnvelope + IndexSync 钩子 + Watch/Resync 循环 ([#634](https://github.com/cocomhub/sproxy/issues/634)) ([6c11dd6](https://github.com/cocomhub/sproxy/commit/6c11dd64c2eefee0d98026c39b02fcf227ec8438))
* **deploy:** IaC provider——Helm Secret/HPA/NOTES + Terraform module + Ansible role ([#633](https://github.com/cocomhub/sproxy/issues/633)) ([384c8c1](https://github.com/cocomhub/sproxy/commit/384c8c1e40c58ba218682d5c36b3c47cde3d0a67))
* **proxy:** X-Mesh-Path 路由头 + X-Mesh-Trace 追踪 + 出口标注 ([#661](https://github.com/cocomhub/sproxy/issues/661)) ([8fb46a9](https://github.com/cocomhub/sproxy/commit/8fb46a9df16af55907deeb68dc967159a41786f6))
* **ratelimit:** 限流 config 接线片 2——endpoints 段 + 并发上限装配 + 热更新 ([#650](https://github.com/cocomhub/sproxy/issues/650)) ([07cfc5d](https://github.com/cocomhub/sproxy/commit/07cfc5d92cdc458f20aee5bc7c261b37f59f9dac))
* **sclient:** --upstream-proxy 上游代理 fallback（本地 mesh 失败经国内服务器） ([#658](https://github.com/cocomhub/sproxy/issues/658)) ([0715fe4](https://github.com/cocomhub/sproxy/commit/0715fe47dd1a753cfdfc95a7ef67f7d9dd660dae))
* **sclient:** mesh node / relay start 运行中凭据自动轮换（Credentials 动态 provider） ([#643](https://github.com/cocomhub/sproxy/issues/643)) ([dfcc4d8](https://github.com/cocomhub/sproxy/commit/dfcc4d89f4fa313087c9aeeb394adf35ffcfde7d))
* **sclient:** p2p listen 运行中凭据自动轮换 ([#645](https://github.com/cocomhub/sproxy/issues/645)) ([752e9d3](https://github.com/cocomhub/sproxy/commit/752e9d3404a01bcabd7cb8b4dcf63b0df07ef2b3))
* **state:** F2a checksum+dedup 迁移——StateStore 适配器 + 双读单写 ([#663](https://github.com/cocomhub/sproxy/issues/663)) ([633a9a5](https://github.com/cocomhub/sproxy/commit/633a9a518902b68ea70a701a9cf630dd7a4ec44e))
* **state:** F2b share+index 迁移——逐 token CAS + 快照覆盖 ([#665](https://github.com/cocomhub/sproxy/issues/665)) ([b9d3a2c](https://github.com/cocomhub/sproxy/commit/b9d3a2cf244229f36c96d2f011293ff813cc0c9c))
* **state:** Mongo StateStore + TTL 租约——ext 子 module（F3） ([#656](https://github.com/cocomhub/sproxy/issues/656)) ([9a874ec](https://github.com/cocomhub/sproxy/commit/9a874ec615d246a171c791a53f7f6db4cfa0b40c))
* **state:** 凭据状态上移——StateBacked 生产装配（cluster 模式） ([#651](https://github.com/cocomhub/sproxy/issues/651)) ([9356751](https://github.com/cocomhub/sproxy/commit/93567513bca55a9e22cca01c13839132c5122598))
* **tunnel:** NewIdentityFromSeed（seed 内存构造身份） ([#647](https://github.com/cocomhub/sproxy/issues/647)) ([7c2a32c](https://github.com/cocomhub/sproxy/commit/7c2a32c8c0cc3617bd62bb006d1fed2329fa9f3a))
* **tunnel:** 协议盐自定义（DeriveProtocolSalts + 配置接入防指纹识别） ([#649](https://github.com/cocomhub/sproxy/issues/649)) ([59a993f](https://github.com/cocomhub/sproxy/commit/59a993fabb79377c421a6233659729a62b6e5906))
* **usage:** 计量报告片 2——owner 维度 metrics + 导出端点 + config 接线 ([#652](https://github.com/cocomhub/sproxy/issues/652)) ([2e4800d](https://github.com/cocomhub/sproxy/commit/2e4800d7ad890202f08bdb9e2eae69f77e0dd66a))
* **webui:** 凭据管理 + 同步冲突 + Mesh 状态面板（11.8 B2/B3/B8）([#639](https://github.com/cocomhub/sproxy/issues/639)) ([55b20e5](https://github.com/cocomhub/sproxy/commit/55b20e587658ec98d2b0f3567c8117b2c48d7716))
* **webui:** 卷操作按钮 + 图片缩略图预览（11.8 B1/B4）([#638](https://github.com/cocomhub/sproxy/issues/638)) ([c3ff0e7](https://github.com/cocomhub/sproxy/commit/c3ff0e740b703fb374fd70c35b7f23a1701dfbae))
* **webui:** 审计导出 + 通知测试按钮（11.8 B5/B6）([#637](https://github.com/cocomhub/sproxy/issues/637)) ([f0755cb](https://github.com/cocomhub/sproxy/commit/f0755cb6d05efe58d92552a065670db745c69784))


### Fixed

* **proxylog:** recv 方向错位 + 代理访问日志默认带 route/trace ([#662](https://github.com/cocomhub/sproxy/issues/662)) ([eaddfed](https://github.com/cocomhub/sproxy/commit/eaddfed9770afb675675f247e37bab10d1c6d5ce))
* **sclient:** --exit-only 支持 --exit-group（双出口恒加密） ([#654](https://github.com/cocomhub/sproxy/issues/654)) ([95c8cc9](https://github.com/cocomhub/sproxy/commit/95c8cc99d447a6cebd5047d4422764af2cceef6c))
* **sclient:** mesh node 注册 --renew-interval flag（[#643](https://github.com/cocomhub/sproxy/issues/643) 遗漏） ([#644](https://github.com/cocomhub/sproxy/issues/644)) ([ec3d0b5](https://github.com/cocomhub/sproxy/commit/ec3d0b50a102650c5a150ec4611cf9ba63240adc))
* **sclient:** smart fallback 保留 E2E（禁静默降级明文） ([#657](https://github.com/cocomhub/sproxy/issues/657)) ([2753a80](https://github.com/cocomhub/sproxy/commit/2753a806a22853066b1363251d9f811a8673c333))


### Changed

* **chaos:** 混沌测试框架——ChaosNode + NetChaos + Kill9Restart/NetPartition ([#631](https://github.com/cocomhub/sproxy/issues/631)) ([8290f4b](https://github.com/cocomhub/sproxy/commit/8290f4b701b60ca1c6f60efad967462153228f72))
* **designs:** FTP 后端设计文档——[#617](https://github.com/cocomhub/sproxy/issues/617) 已实现能力面补设计 ([#655](https://github.com/cocomhub/sproxy/issues/655)) ([68ded7a](https://github.com/cocomhub/sproxy/commit/68ded7a8d861271cb0b49418a39bfe2420032ed7))
* **designs:** 运行中凭据自动轮换设计文档 ([#646](https://github.com/cocomhub/sproxy/issues/646)) ([ea47b99](https://github.com/cocomhub/sproxy/commit/ea47b99cfd92bb7a468f5d3088ec332830365e1f))
* **roadmap:** 12.4 人工决策确认——凭据先行/原样 TTL/分享 ACL 不排期 ([#648](https://github.com/cocomhub/sproxy/issues/648)) ([897b72e](https://github.com/cocomhub/sproxy/commit/897b72ee13860657d3e9136b62556f808b69792b))
* **roadmap:** 12.4 回填——F2 全部迁移完成 + 备份 P2（[#651](https://github.com/cocomhub/sproxy/issues/651)/[#663](https://github.com/cocomhub/sproxy/issues/663)/[#665](https://github.com/cocomhub/sproxy/issues/665)/[#664](https://github.com/cocomhub/sproxy/issues/664)） ([#666](https://github.com/cocomhub/sproxy/issues/666)) ([a72ea51](https://github.com/cocomhub/sproxy/commit/a72ea5107a6e86aef8071306af18574d094ece89))
* **roadmap:** 12.4 矩阵回填——12.1-2/3 已落地（[#659](https://github.com/cocomhub/sproxy/issues/659)/[#656](https://github.com/cocomhub/sproxy/issues/656)） ([#660](https://github.com/cocomhub/sproxy/issues/660)) ([7271f1e](https://github.com/cocomhub/sproxy/commit/7271f1e39dcef32d052eb4b2bb08808590d33ce8))
* **roadmap:** 12.4 矩阵状态回填——12.1-1/5/6 已落地（[#651](https://github.com/cocomhub/sproxy/issues/651)/[#652](https://github.com/cocomhub/sproxy/issues/652)/[#650](https://github.com/cocomhub/sproxy/issues/650)） ([#653](https://github.com/cocomhub/sproxy/issues/653)) ([4315725](https://github.com/cocomhub/sproxy/commit/4315725a1210a7120f8439f0d7df56ac086e80e3))
* **roadmap:** 状态回填——zstd 已落地 + 11.11 Leader/状态上移/只读副本 ([#640](https://github.com/cocomhub/sproxy/issues/640)) ([0047089](https://github.com/cocomhub/sproxy/commit/004708936e14aed6a027a8aa739d46e192a21138))
* **roadmap:** 第 12 章——批次14 后新一轮演进规划（v0.22+） ([#642](https://github.com/cocomhub/sproxy/issues/642)) ([5c3bc78](https://github.com/cocomhub/sproxy/commit/5c3bc787c10fca88486ea0757b72eaf5acc48173))

## [0.21.0](https://github.com/cocomhub/sproxy/compare/v0.20.0...v0.21.0) (2026-09-26)


### Added

* **ai:** AI 使用配额/审计——ai.quota 限额 + 429 前置门 + /api/ai/quota ([#629](https://github.com/cocomhub/sproxy/issues/629)) ([54468f4](https://github.com/cocomhub/sproxy/commit/54468f4fd1a48ad5a4fb39fefc114e131f49850c))
* **ai:** AI 文件洞察——/api/ai/summarize + tag + 落盘缓存 ([#627](https://github.com/cocomhub/sproxy/issues/627)) ([085f468](https://github.com/cocomhub/sproxy/commit/085f46891306ea507708484714064e12b9bb70e4))
* **ai:** 向量索引 + 语义搜索——/api/search/semantic + aiembed 客户端 ([#628](https://github.com/cocomhub/sproxy/issues/628)) ([b092de4](https://github.com/cocomhub/sproxy/commit/b092de4525bacf45c507b86b5134c4a53b1d53f1))
* **ai:** 数据隐私——AI 派生数据落盘加密 + 可见性/删除权端点 ([#630](https://github.com/cocomhub/sproxy/issues/630)) ([76d69e6](https://github.com/cocomhub/sproxy/commit/76d69e61e7c0e379bdd5be49127659b5a51beadc))
* **alerts:** NAT 穿透失败告警事件源 ([#595](https://github.com/cocomhub/sproxy/issues/595)) ([c00c5a1](https://github.com/cocomhub/sproxy/commit/c00c5a1ec0b5e2c809700885b24a806fbd92cda1))
* **alerts:** 告警规则 SIGHUP 热加载 ([#594](https://github.com/cocomhub/sproxy/issues/594)) ([e1058f4](https://github.com/cocomhub/sproxy/commit/e1058f4b2f1579d366831a36f816f82a942075c4))
* **auth:** OIDC/LDAP 外部认证——pkg/authn 契约 + ext module + 宿主注入 ([#592](https://github.com/cocomhub/sproxy/issues/592)) ([31ae07d](https://github.com/cocomhub/sproxy/commit/31ae07d30e81ed795fcf78a60f43a558030f0ed0))
* **backup:** 远端卷备份引擎 P1——全量/增量 + 校验 + 报告 ([#619](https://github.com/cocomhub/sproxy/issues/619)) ([4c162f7](https://github.com/cocomhub/sproxy/commit/4c162f763bd7c49d154655b8a6cb5328cd038724))
* **files:** zstd 压缩扩展——注册表 + 传输/存储两用 ([#624](https://github.com/cocomhub/sproxy/issues/624)) ([07e9f70](https://github.com/cocomhub/sproxy/commit/07e9f70bc1f3e92038f1ad52d6fccc6875c9a7e4))
* **files:** 全仓 checksum 巡检——POST /api/verify + 定时巡检 + 告警联动 ([#596](https://github.com/cocomhub/sproxy/issues/596)) ([2d89fa3](https://github.com/cocomhub/sproxy/commit/2d89fa3437f9508a9b08229eab30b4b1e1d97b62))
* **files:** 文件标签系统——POST /api/tags + 搜索按标签 ([#590](https://github.com/cocomhub/sproxy/issues/590)) ([21e47c4](https://github.com/cocomhub/sproxy/commit/21e47c4bd7f9e276cc885429a60bb018e5130ddf))
* **files:** 重复文件发现——dedup 台账快照 + 全仓扫描报告 ([#599](https://github.com/cocomhub/sproxy/issues/599)) ([3f9cedb](https://github.com/cocomhub/sproxy/commit/3f9cedb11b65a449dbb7affb9be8a417dfd9b3bf))
* **mcp:** MCP server——JSON-RPC 工具暴露文件能力 ([#606](https://github.com/cocomhub/sproxy/issues/606)) ([ac967a4](https://github.com/cocomhub/sproxy/commit/ac967a472bc322e7a7fc14947f53fcd3faa9e792))
* **mcp:** sproxy-mcp 二进制——stdio 接线 + 凭据装配 ([#613](https://github.com/cocomhub/sproxy/issues/613)) ([9818ee8](https://github.com/cocomhub/sproxy/commit/9818ee8eb18016a28b2e03b5bf88c7438501ff1d))
* **mcp:** SSE 传输——远程 HTTP + Bearer 认证 ([#615](https://github.com/cocomhub/sproxy/issues/615)) ([fb8c73d](https://github.com/cocomhub/sproxy/commit/fb8c73dce2e659f6daa6e268ef8998c4eae460c9))
* **mesh:** 域名/网段分流——--route 规则统一 4 命令面 ([#598](https://github.com/cocomhub/sproxy/issues/598)) ([ae1baff](https://github.com/cocomhub/sproxy/commit/ae1baff5d0002d3ad90415bbcae2ef0955d2c8c4))
* **mesh:** 多出口负载均衡——轮询/加权替代按序 failover ([#597](https://github.com/cocomhub/sproxy/issues/597)) ([18a1758](https://github.com/cocomhub/sproxy/commit/18a17588240103cde4885c3b0493dfa96a4aae49))
* **notify:** webhook 出站 HMAC 签名——防伪造回调 ([#588](https://github.com/cocomhub/sproxy/issues/588)) ([6ca9c50](https://github.com/cocomhub/sproxy/commit/6ca9c5024451984166f7c7d99209bcc93f8cf007))
* **notify:** 通知 RSS/Atom 订阅端点——/api/notify/feed ([#611](https://github.com/cocomhub/sproxy/issues/611)) ([b6fecde](https://github.com/cocomhub/sproxy/commit/b6fecde8eeaeb758e46ba66c555ccaac9c44ac54))
* **ops:** 运维闭环——审计轮转 + 告警规则 + Helm 多副本 + 优雅重启 ([#584](https://github.com/cocomhub/sproxy/issues/584)) ([5b7dbfe](https://github.com/cocomhub/sproxy/commit/5b7dbfed547046703b446fe61ffe9c9ed4616c9c))
* **proxy:** 代理访问日志通用包（proxylog，httpproxy/socks5 复用） ([#589](https://github.com/cocomhub/sproxy/issues/589)) ([1605d19](https://github.com/cocomhub/sproxy/commit/1605d19b4b0458867c5392066c8763f41b9968b9))
* **sclient:** backup CLI——卷导出到本地 ([#609](https://github.com/cocomhub/sproxy/issues/609)) ([61f812e](https://github.com/cocomhub/sproxy/commit/61f812e0574f2300fc65dae5e104bd38f7b772c3))
* **sclient:** mesh node E2E pinning + http-proxy /bandwidth 短路（dm 代理探测） ([#581](https://github.com/cocomhub/sproxy/issues/581)) ([0cc1c5b](https://github.com/cocomhub/sproxy/commit/0cc1c5bc8428847f8600d3daf4d68f1d7b68441a))
* **sclient:** 多语言输出——i18n 字典 + LC_ALL 感知 ([#626](https://github.com/cocomhub/sproxy/issues/626)) ([a322d75](https://github.com/cocomhub/sproxy/commit/a322d75f62592a00c956543b60e8ebceffecaff6))
* **sclient:** 客户端能力——du/df 空间统计 + 卷操作 CLI ([#587](https://github.com/cocomhub/sproxy/issues/587)) ([25a8468](https://github.com/cocomhub/sproxy/commit/25a8468817325609c7e2ca44e046a65a8ac9ba7d))
* **sclient:** 并发批量 P1——runBatchConcurrent 限流 + batch 命令重建 ([#618](https://github.com/cocomhub/sproxy/issues/618)) ([e8d64c6](https://github.com/cocomhub/sproxy/commit/e8d64c64513b5e2c8ea2fd325788654a569632cf))
* **sclient:** 迁移向导——单机到多卷/联邦自动化迁移 ([#612](https://github.com/cocomhub/sproxy/issues/612)) ([eb4b8c9](https://github.com/cocomhub/sproxy/commit/eb4b8c94bfa44ffcb7de4244bbbde54cb2730c59))
* **server:** 限流维度扩展 P1——per-endpoint + 并发上限 ([#625](https://github.com/cocomhub/sproxy/issues/625)) ([1b682a0](https://github.com/cocomhub/sproxy/commit/1b682a00af6af7671823fc68504c707dc59835c4))
* **skills:** 并行批次实施 skill——并发功能实施流程沉淀 ([#593](https://github.com/cocomhub/sproxy/issues/593)) ([9b8549c](https://github.com/cocomhub/sproxy/commit/9b8549c496715267a41bb14d3cc6950c49ea1c99))
* **usage:** 计量报告 P1——usageStore 周期聚合 + 落盘 ([#623](https://github.com/cocomhub/sproxy/issues/623)) ([3b303d7](https://github.com/cocomhub/sproxy/commit/3b303d760f2eef4c8c4f3a55dc8a24db598fe020))
* **volumes:** FTP 外部后端——sync.FS 实现 + 注册 ([#617](https://github.com/cocomhub/sproxy/issues/617)) ([4f0bca6](https://github.com/cocomhub/sproxy/commit/4f0bca65502f7c68e2e61a2e37a7f2e2af9ed9ef))
* **volumes:** 卷备份/导出——export tar 流式 + import 校验 ([#602](https://github.com/cocomhub/sproxy/issues/602)) ([14128c9](https://github.com/cocomhub/sproxy/commit/14128c9bfb0d07cc2ada089778970733d25704a1))
* **volumes:** 卷级数据保留策略——volumes[].retention ([#591](https://github.com/cocomhub/sproxy/issues/591)) ([a1eb3e1](https://github.com/cocomhub/sproxy/commit/a1eb3e15da3c16f5a16a11dda6c57cc872a19910))
* **volumes:** 联邦卷强一致性——conflict_mode 版本检查/冲突文件 ([#600](https://github.com/cocomhub/sproxy/issues/600)) ([1390ff0](https://github.com/cocomhub/sproxy/commit/1390ff071a1aa9659e4ed516fde5f863550b6868))
* **vpn:** tun/tap 内核 VPN P1——接口 + PlatformProbe + Linux 骨架 + Router ([#607](https://github.com/cocomhub/sproxy/issues/607)) ([b772eda](https://github.com/cocomhub/sproxy/commit/b772eda69eefd12be0024d4cde57b38fc17452ac))
* **web:** Hub 联邦视图——联邦节点/服务展示 ([#620](https://github.com/cocomhub/sproxy/issues/620)) ([922fe06](https://github.com/cocomhub/sproxy/commit/922fe065b8c5ac6fabd2f9033323a5933425d8c9))
* **web:** WebUI 节点拓扑——hub 节点/RTT 可视化 ([#604](https://github.com/cocomhub/sproxy/issues/604)) ([47dc1dc](https://github.com/cocomhub/sproxy/commit/47dc1dc90d1d3ee35a2c89c25a382a5c4a53165a))


### Fixed

* **crypto:** TestCipher_RegisterAndLookup 注册表测试隔离 ([#603](https://github.com/cocomhub/sproxy/issues/603)) ([b302e0f](https://github.com/cocomhub/sproxy/commit/b302e0f4713c3aadddfecce9d16d47c4783929e8))
* **e2e:** 用户卷 BadType 用例修复——backend 下拉动态填充竞态 ([#582](https://github.com/cocomhub/sproxy/issues/582)) ([64526b8](https://github.com/cocomhub/sproxy/commit/64526b8db4501a9aacf1f9782b81100bb7879d4c))
* **mesh:** smart relay 候选补 E2E + 抽公共 dialRelay（修复静默明文降级） ([#586](https://github.com/cocomhub/sproxy/issues/586)) ([f46730e](https://github.com/cocomhub/sproxy/commit/f46730efcc4d7e1e06630e3eecd57d478347ddf4))
* **relay:** E2E 中继死锁——叶子先回 ok 帧再 E2EServe 握手（生产实证） ([#585](https://github.com/cocomhub/sproxy/issues/585)) ([618b10e](https://github.com/cocomhub/sproxy/commit/618b10e57685121f84a9cf7ccf7f5c7a32165218))
* **sclient:** trash restore 契约对齐——?file= query ([#608](https://github.com/cocomhub/sproxy/issues/608)) ([f15d833](https://github.com/cocomhub/sproxy/commit/f15d833fed1f4c3798ed3567ba3edc60a6ce9722))
* **test:** 批量治理 4 项测试 flake——确定性等待替代固定等待/超时 ([#601](https://github.com/cocomhub/sproxy/issues/601)) ([95696c1](https://github.com/cocomhub/sproxy/commit/95696c14a8d82b5a413e06d5ae57ca460aa70d63))


### Changed

* **ai:** S3/WebDAV 直连 + 事件流 AI 接入文档 ([#621](https://github.com/cocomhub/sproxy/issues/621)) ([57c0902](https://github.com/cocomhub/sproxy/commit/57c0902bc4766747d3acd53056b292f4cdcf1381))
* **ops:** 多副本写面限制声明——只读面扩展 + 单写主 ([#616](https://github.com/cocomhub/sproxy/issues/616)) ([442b6b7](https://github.com/cocomhub/sproxy/commit/442b6b7fad3f540acd26d19b829dfac3a0d0f8fa))
* **roadmap:** S3 complete 加固核对表标记已落地 ([#614](https://github.com/cocomhub/sproxy/issues/614)) ([f88962a](https://github.com/cocomhub/sproxy/commit/f88962a6d5cb1738ac592646b08f0caedeed6483))
* **roadmap:** sclient quota CLI 标记已落地（[#571](https://github.com/cocomhub/sproxy/issues/571)） ([#610](https://github.com/cocomhub/sproxy/issues/610)) ([e74b15a](https://github.com/cocomhub/sproxy/commit/e74b15a5db1849d6698a07c1da91459a80cb4a56))
* **roadmap:** 传输指标/oss-cos 标注清理 ([#622](https://github.com/cocomhub/sproxy/issues/622)) ([8ee88a6](https://github.com/cocomhub/sproxy/commit/8ee88a68b9cd23f69fb51821e4bec4e2f1c7adf8))
* **roadmap:** 跨 hub 数据面中继标记已落地 ([#605](https://github.com/cocomhub/sproxy/issues/605)) ([b4e9f68](https://github.com/cocomhub/sproxy/commit/b4e9f682dece50f03cf8cec2d704ae1f55637c08))

## [0.20.0](https://github.com/cocomhub/sproxy/compare/v0.19.0...v0.20.0) (2026-09-24)


### Added

* **ai:** 智能运维 LLM 根因建议——llmgate 网关 + AlertEngine 接线 + ai.enabled 默认关 ([#573](https://github.com/cocomhub/sproxy/issues/573)) ([0cfd437](https://github.com/cocomhub/sproxy/commit/0cfd437bafe1d7f6b88bea931ce9452db954ca17))
* **archive:** 加密归档算法选型（cipher 参数 + fail-closed 预检） ([#552](https://github.com/cocomhub/sproxy/issues/552)) ([4290471](https://github.com/cocomhub/sproxy/commit/429047107843697d940e116ef4cd649b2d5e2353))
* **auth:** IP 白名单/信任代理——allow_ips + X-Forwarded-For 认证前门 ([#572](https://github.com/cocomhub/sproxy/issues/572)) ([dfc154b](https://github.com/cocomhub/sproxy/commit/dfc154b4c56046ac395bf2ee128fac75b713d7de))
* **auth:** RBAC 角色细分——RoleReader 只读子组 + requireRole(reader) ([#566](https://github.com/cocomhub/sproxy/issues/566)) ([0d7cd94](https://github.com/cocomhub/sproxy/commit/0d7cd941791f49444ef6607af2dc74f2f562fb3f))
* **federated:** LWW 冲突语义显式化（后写覆盖） ([#551](https://github.com/cocomhub/sproxy/issues/551)) ([79d393b](https://github.com/cocomhub/sproxy/commit/79d393bc8d8f2581c4033dbd1fb6f1b650b14b51))
* **federated:** 联邦卷本地配额统计（隧道 /remote/stats 展示远端配额） ([#554](https://github.com/cocomhub/sproxy/issues/554)) ([3bb58ad](https://github.com/cocomhub/sproxy/commit/3bb58ad930525b66bc4dd3564728dc3a8677da77))
* **files:** 内容索引（全文词元）可选开关——搜索命中正文 ([#559](https://github.com/cocomhub/sproxy/issues/559)) ([0bb7cdf](https://github.com/cocomhub/sproxy/commit/0bb7cdfb4d769f3fcc88ab24103b26e8a2b94b5f))
* **leader:** LeaderElector 选主——Local flock 恒主 + WriteGuard 写面门 ([#578](https://github.com/cocomhub/sproxy/issues/578)) ([0a0fb1d](https://github.com/cocomhub/sproxy/commit/0a0fb1d1ab2981a6fbb9652d51cecb2bbcd8da65))
* **metrics:** SLO 指标——请求延迟直方图 + Apdex 入 /metrics ([#565](https://github.com/cocomhub/sproxy/issues/565)) ([e0d73cd](https://github.com/cocomhub/sproxy/commit/e0d73cdc3ac456fcdc7837fe027f6b788fe48486))
* **metrics:** 独立指标端口（metrics_port + 令牌门） ([#550](https://github.com/cocomhub/sproxy/issues/550)) ([bc4dd7b](https://github.com/cocomhub/sproxy/commit/bc4dd7b4311d8f9fe1c4f39947b60033d3256fb0))
* **notify:** Alertmanager webhook v2 + Grafana annotations 渠道适配 ([#555](https://github.com/cocomhub/sproxy/issues/555)) ([7d7642d](https://github.com/cocomhub/sproxy/commit/7d7642d46a707312ff731bd25a1afe028fe15246))
* **quic:** 0-RTT 会话恢复（session ticket 缓存 + Allow0RTT） ([#562](https://github.com/cocomhub/sproxy/issues/562)) ([1e7827a](https://github.com/cocomhub/sproxy/commit/1e7827ac4193198db6ffbb543a1a4a34350a2d50))
* **s3:** complete 正确性加固——ETag 校验 + 配额记账 ([#575](https://github.com/cocomhub/sproxy/issues/575)) ([4952f2b](https://github.com/cocomhub/sproxy/commit/4952f2ba313baf0229acb8ab4994d879d9668b2b))
* **s3:** ListBuckets——卷即桶生态兼容（aws s3 ls / rclone 可发现） ([#568](https://github.com/cocomhub/sproxy/issues/568)) ([51fc084](https://github.com/cocomhub/sproxy/commit/51fc084151ec83cb690820adbcea78f5abf87c3b))
* **scheduler:** 通用任务调度器——统一 GC 循环 + 维护窗口 ([#574](https://github.com/cocomhub/sproxy/issues/574)) ([c6a334d](https://github.com/cocomhub/sproxy/commit/c6a334df1223725d68e754d43f6871976ca6b2e7))
* **sclient:** sync conflicts list/resolve CLI（服务端冲突索引闭环） ([#564](https://github.com/cocomhub/sproxy/issues/564)) ([ac3ef10](https://github.com/cocomhub/sproxy/commit/ac3ef10e6087f53d33bb0d5e69f2649ea9e37076))
* **sclient:** sync schedule cron 定时调度同步 ([#561](https://github.com/cocomhub/sproxy/issues/561)) ([eabcf1f](https://github.com/cocomhub/sproxy/commit/eabcf1f17466c55a8a489e42c48876fd1a9caee2))
* **sclient:** trash/quota CLI——回收站 list/restore/empty + 配额水位查询 ([#571](https://github.com/cocomhub/sproxy/issues/571)) ([5633645](https://github.com/cocomhub/sproxy/commit/563364567d502e9de6a21192b65ed6793cec8506))
* **sclient:** upgrade 自更新——GitHub 发布校验 + 原子替换 ([#577](https://github.com/cocomhub/sproxy/issues/577)) ([2183443](https://github.com/cocomhub/sproxy/commit/2183443fe8760c8be6ea3c05460f2fbc5781b939))
* **sclient:** 客户端 E2EE（--encrypt/--decrypt 零知识加解密） ([#553](https://github.com/cocomhub/sproxy/issues/553)) ([8bf5b79](https://github.com/cocomhub/sproxy/commit/8bf5b7906f1499abc870f140d935ae4e6bb7d1e5))
* **skills:** 功能对抗审查 skill——四维度/P0-P3/缺陷模式/变异验证 ([#570](https://github.com/cocomhub/sproxy/issues/570)) ([e114ca7](https://github.com/cocomhub/sproxy/commit/e114ca75b2c3d193b8db94c7f78787cdde54dda1))
* **state:** StateStore 统一状态抽象接口 + Local 默认实现 + R21 门禁 ([#576](https://github.com/cocomhub/sproxy/issues/576)) ([685f7ce](https://github.com/cocomhub/sproxy/commit/685f7ce0bf6eaecb792a66bdc2bd3c06cc38d535))
* **storage:** 加密卷算法选型（volumes[].extra.cipher + fail-closed） ([#556](https://github.com/cocomhub/sproxy/issues/556)) ([5a6a876](https://github.com/cocomhub/sproxy/commit/5a6a87601f047f5e3032a99d4df49a4a41f796a8))
* **sync:** 删除传播冲突语义（目标同步期间被改 → 保留 + skipped_conflict） ([#557](https://github.com/cocomhub/sproxy/issues/557)) ([f84c5b2](https://github.com/cocomhub/sproxy/commit/f84c5b290177d934a222298260cb9712bee490de))
* **webui:** i18n 多语言框架——en/zh 词条 + 切换持久化 + Playwright e2e ([#567](https://github.com/cocomhub/sproxy/issues/567)) ([e3c36cc](https://github.com/cocomhub/sproxy/commit/e3c36cc173c5b6a84fa10daf503b88f8e9406c0c))


### Fixed

* **ci:** minio 镜像换 chainguard——quay.io pull unauthorized 基建修复 ([#579](https://github.com/cocomhub/sproxy/issues/579)) ([d37a867](https://github.com/cocomhub/sproxy/commit/d37a8670158a73dd3e615a960ded3cf510a13059))
* **files:** 加密卷分块下载解密——修复 Open 读密文 + Seek 失败 ([#558](https://github.com/cocomhub/sproxy/issues/558)) ([86c9c75](https://github.com/cocomhub/sproxy/commit/86c9c750b7f34c71b7679a330bbd6a797ffd564e))
* **hub,kad:** flush 停用持久化——杜绝异步落盘与 TempDir 清理竞态 ([#569](https://github.com/cocomhub/sproxy/issues/569)) ([26f9e89](https://github.com/cocomhub/sproxy/commit/26f9e8951ee2920eedb7e6a6d10a6aa78567604f))
* **hub:** FederationClient 并发构造 race + metrics 计数 flake（Clone 不碰共享 + 条件等待） ([#548](https://github.com/cocomhub/sproxy/issues/548)) ([8ac710e](https://github.com/cocomhub/sproxy/commit/8ac710e737e6bf94abcaa4bb7e95669439c5db0f))
* **sftp:** 移除测试死变量 fsRoot——修复并行测试 DATA RACE ([#547](https://github.com/cocomhub/sproxy/issues/547)) ([49f5458](https://github.com/cocomhub/sproxy/commit/49f54587676051773ca1f54a2866baac5d84166e))
* **test:** 消除 remote_read/volumes 测试竞态——listener 关闭重试 + fake 后端反注册 ([#580](https://github.com/cocomhub/sproxy/issues/580)) ([e31dbaa](https://github.com/cocomhub/sproxy/commit/e31dbaa415a54f5827cc413c887fc708eddfd156))


### Changed

* **grafana:** 官方 dashboard JSON + 导入说明 ([#560](https://github.com/cocomhub/sproxy/issues/560)) ([884b8fb](https://github.com/cocomhub/sproxy/commit/884b8fb3ab8b2557e2f540fc40a4dc2fa26cc3f9))
* **roadmap:** 第 11 章完整规划 + 82 项功能设计全覆盖 ([#563](https://github.com/cocomhub/sproxy/issues/563)) ([77d8394](https://github.com/cocomhub/sproxy/commit/77d8394ce88651955680b170df7f67cdde2e4ad6))

## [0.19.0](https://github.com/cocomhub/sproxy/compare/v0.18.0...v0.19.0) (2026-09-23)


### Added

* **alert:** 配额预警（quota_watermark per-owner 水位 + 恢复通知） ([#502](https://github.com/cocomhub/sproxy/issues/502)) ([3da1368](https://github.com/cocomhub/sproxy/commit/3da1368b61a8976fe2a6fae67f80c07ccf3726da))
* **alert:** 阈值告警引擎（磁盘水位/卷 degraded/同步失败/登录锁定） ([#499](https://github.com/cocomhub/sproxy/issues/499)) ([0f11b0a](https://github.com/cocomhub/sproxy/commit/0f11b0a6ea1bd635ada32c360a6f20c4313b7a33))
* **archive:** 加密归档（RegisterCipher + 流式 AES-256-GCM + encrypt 参数） ([#510](https://github.com/cocomhub/sproxy/issues/510)) ([62e6564](https://github.com/cocomhub/sproxy/commit/62e65640f959c073645e6fa52f98870aa298d809))
* **bench:** 端到端全链路吞吐基准（xfertest 跨传输 + tcp/ws/quic） ([#505](https://github.com/cocomhub/sproxy/issues/505)) ([45d8c90](https://github.com/cocomhub/sproxy/commit/45d8c90d696c32336321fb3388d294b8b6b04d26))
* **cli:** sclient mesh up（虚拟子网用户态接入 = SOCKS5 代理） ([#522](https://github.com/cocomhub/sproxy/issues/522)) ([144c738](https://github.com/cocomhub/sproxy/commit/144c738f8b9b5ac5b8819d1c0e70fd414441faad))
* **federated:** 联邦卷回写（写面注入 + WithWriter 转发 + writable 开关） ([#516](https://github.com/cocomhub/sproxy/issues/516)) ([0fb23c2](https://github.com/cocomhub/sproxy/commit/0fb23c28f5a48a64ffe8caa4f9456c012eb8ddc8))
* **files:** gzip 压缩变换（?transform=gzip 流式 + Content-Encoding 头） ([#503](https://github.com/cocomhub/sproxy/issues/503)) ([4f5fdff](https://github.com/cocomhub/sproxy/commit/4f5fdff46906d7b149235eb88233eed0205d7447))
* **files:** 分享图片水印（?transform=thumb&watermark 半透明点阵叠加） ([#517](https://github.com/cocomhub/sproxy/issues/517)) ([64c5900](https://github.com/cocomhub/sproxy/commit/64c5900a965c4262d3b850c3e860d4ba577fa9d5))
* **files:** 回收站/软删除（trash 桶 + /api/trash 列表/恢复/清空 + TTL 清理） ([#506](https://github.com/cocomhub/sproxy/issues/506)) ([5079398](https://github.com/cocomhub/sproxy/commit/50793982eedc126e242c555f67e317f7562c1a12))
* **files:** 搜索索引快照持久化（重启载入免全量 WalkDir） ([#483](https://github.com/cocomhub/sproxy/issues/483)) ([6e51c41](https://github.com/cocomhub/sproxy/commit/6e51c41e1fb22bc14941bc627280606c51e89b58))
* **grpc:** gRPC TLS 传输（SPROXY_GRPC_CERT/KEY/CA，自签回落同 quic） ([#528](https://github.com/cocomhub/sproxy/issues/528)) ([95fb1f2](https://github.com/cocomhub/sproxy/commit/95fb1f236b6e6a189674171a7efc9666f69d7cd4))
* **grpc:** gRPC 传输真实实现 + relay/hub 装配（--transport grpc） ([#523](https://github.com/cocomhub/sproxy/issues/523)) ([26be7f6](https://github.com/cocomhub/sproxy/commit/26be7f62f67aeeea2e1ad26b1fd183c239a98161))
* **grpc:** 会话数上限（MaxConcurrentStreams 128 防 DoS） ([#532](https://github.com/cocomhub/sproxy/issues/532)) ([2e06336](https://github.com/cocomhub/sproxy/commit/2e063366d1f8aceda929081e2228cce3f0383da6))
* **gzip:** 按内容类型自动 gzip（Accept-Encoding + Content-Type 白名单 + SSE/WS 跳过） ([#542](https://github.com/cocomhub/sproxy/issues/542)) ([ba5ab74](https://github.com/cocomhub/sproxy/commit/ba5ab74289b0ca625fb42fa2ccd761d65d91d750))
* **hub:** 服务发现健康化（/api/hub/services 质量分档 + 排序） ([#501](https://github.com/cocomhub/sproxy/issues/501)) ([c01871e](https://github.com/cocomhub/sproxy/commit/c01871e98fb9310a559beee1565db3b58f2c1669))
* **hub:** 跨 hub 服务发现（FederationClient 服务交换 + 聚合 /api/hub/services） ([#511](https://github.com/cocomhub/sproxy/issues/511)) ([3187b32](https://github.com/cocomhub/sproxy/commit/3187b3243d9c84f8b845bd0fa6cd85288652bff5))
* **mesh:** hub 中继 E2E 透传（RelayStreamRequest 带 E2E/Path） ([#539](https://github.com/cocomhub/sproxy/issues/539)) ([44aa53a](https://github.com/cocomhub/sproxy/commit/44aa53a876712834b0ae92112bbdd3e03a8d5ceb))
* **mesh:** 出口节点组 --exit-group（组内按序 failover + 本地优先） ([#508](https://github.com/cocomhub/sproxy/issues/508)) ([72a645e](https://github.com/cocomhub/sproxy/commit/72a645ea4706bfc0b059fcc1ce281bda454b85fd))
* **metrics:** /metrics 可选令牌认证（metrics_token）+ xfer TCP 连接级指标 ([#497](https://github.com/cocomhub/sproxy/issues/497)) ([2edbb00](https://github.com/cocomhub/sproxy/commit/2edbb008e12dd85e45c69f807acd68121e9b7dc4))
* **metrics:** WS/QUIC 传输级指标（conns/messages/bytes + provider 注入） ([#544](https://github.com/cocomhub/sproxy/issues/544)) ([ba1e53e](https://github.com/cocomhub/sproxy/commit/ba1e53e1dc0ec7b699cf48811a53317b5fc84334))
* **metrics:** 节点级状态仪表（/metrics per-node 质量明细 + /api/hub/nodes quality） ([#507](https://github.com/cocomhub/sproxy/issues/507)) ([0cced7c](https://github.com/cocomhub/sproxy/commit/0cced7c1a13f57c8a4732c7a967d5452fd705a49))
* **notify:** 通知中心框架 + 微信渠道（wecom/serverchan）+ 运维端点 ([#496](https://github.com/cocomhub/sproxy/issues/496)) ([9d9d647](https://github.com/cocomhub/sproxy/commit/9d9d647092470f56b7258360d295bd2c5588ab6c))
* **notify:** 邮箱（SMTP）+ Webhook 通用渠道 ([#498](https://github.com/cocomhub/sproxy/issues/498)) ([7125baf](https://github.com/cocomhub/sproxy/commit/7125baf73643c5b3fbf2a935fe7916dcbcd0cb90))
* **s3:** S3 兼容服务端（/s3/ 路由 + SigV4 验签 + owner 卷映射） ([#515](https://github.com/cocomhub/sproxy/issues/515)) ([d55e956](https://github.com/cocomhub/sproxy/commit/d55e956dd1fff69b37128126df6efbed1a242111))
* **s3:** S3 分块上传（init/upload-part/complete，rclone 兼容） ([#525](https://github.com/cocomhub/sproxy/issues/525)) ([afd7aad](https://github.com/cocomhub/sproxy/commit/afd7aad65f1679e4204bbe5762ba503d3a5f8ecc))
* **s3:** S3 分块上传完整闭环 + abort（[#525](https://github.com/cocomhub/sproxy/issues/525) 补回 + abort 清理） ([#531](https://github.com/cocomhub/sproxy/issues/531)) ([b345dfe](https://github.com/cocomhub/sproxy/commit/b345dfeec23fa2afa6188624f448927c058a4205))
* **s3:** S3 服务端扩展——ListObjectsV2 + HeadObject（rclone 兼容） ([#519](https://github.com/cocomhub/sproxy/issues/519)) ([631cfb2](https://github.com/cocomhub/sproxy/commit/631cfb2c2a3dd3d1106d91c5a7cc4726fdc8eb5b))
* **s3:** 多桶语义（/s3/&lt;卷名&gt;/&lt;key&gt; 映射卷 user 桶） ([#545](https://github.com/cocomhub/sproxy/issues/545)) ([9f0d8c8](https://github.com/cocomhub/sproxy/commit/9f0d8c80580ef8c5abb519828e16aed3db1dc880))
* **sclient:** 直传失败自动重试（指数退避 + 重新签发） ([#486](https://github.com/cocomhub/sproxy/issues/486)) ([544c127](https://github.com/cocomhub/sproxy/commit/544c1277232146603680d92fa831a36498a589ee))
* **share:** 分享只读标志（readonly 参数 + 响应 + 访问头语义可见） ([#504](https://github.com/cocomhub/sproxy/issues/504)) ([14bca31](https://github.com/cocomhub/sproxy/commit/14bca3196e5bad132b43a70a13d38c04dfa6afa1))
* **share:** 分享绑定水印种子（watermark 参数 + 持久化 + 响应头） ([#546](https://github.com/cocomhub/sproxy/issues/546)) ([ba9dc06](https://github.com/cocomhub/sproxy/commit/ba9dc065f5ec63520983d439b4a1e2a3a36fe2c5))
* **stats:** /api/stats 暴露配额水位（quota 段） ([#537](https://github.com/cocomhub/sproxy/issues/537)) ([544cf3f](https://github.com/cocomhub/sproxy/commit/544cf3f592dae20c18202f10bdff4e63736af0cf))
* **sync:** at-rest 加密卷（EncryptedFS 透明加密包装） ([#518](https://github.com/cocomhub/sproxy/issues/518)) ([47cae90](https://github.com/cocomhub/sproxy/commit/47cae907573edd5812d153bf1423e0e8092ae5cc))
* **sync:** 冲突保留败方副本（keep-both 防静默丢失，覆盖型策略通用 + merge3 二进制回退） ([#487](https://github.com/cocomhub/sproxy/issues/487)) ([042f1a6](https://github.com/cocomhub/sproxy/commit/042f1a6d90d0bd18f7d2621a9c03cc7103a215b3))
* **sync:** 跨 FS 块级增量 v2（remoteFS BlockAccessor + 写面块会话） ([#494](https://github.com/cocomhub/sproxy/issues/494)) ([b3da646](https://github.com/cocomhub/sproxy/commit/b3da6461a1c0e23a30788a721b23994263d2cd21))
* **trash:** 回收站周期 GC + WebUI 视图（残余清零） ([#534](https://github.com/cocomhub/sproxy/issues/534)) ([699fa98](https://github.com/cocomhub/sproxy/commit/699fa981154c30597f4eb2eda8aaaa5fa7da37de))
* **upload:** 大文件自动转分块回退（X-Auto-Chunked 头） ([#479](https://github.com/cocomhub/sproxy/issues/479)) ([56fbad3](https://github.com/cocomhub/sproxy/commit/56fbad3c8bcb5df58a8bbcc33bba38030f81d3d8))
* **volume:** at-rest 加密卷装配开关（extra.encrypt + key 文件） ([#540](https://github.com/cocomhub/sproxy/issues/540)) ([e9213eb](https://github.com/cocomhub/sproxy/commit/e9213eb04d65bca05bfcf0230f04c2095aa15e2b))
* **volume:** 多副本镜像目标（mirror_targets N 副本） ([#484](https://github.com/cocomhub/sproxy/issues/484)) ([ef85b10](https://github.com/cocomhub/sproxy/commit/ef85b10f4b755ea69deb8ff7e15e099cdf2eb459))
* **volume:** 联邦卷只读适配层（F1 片） ([#490](https://github.com/cocomhub/sproxy/issues/490)) ([f5d2dc0](https://github.com/cocomhub/sproxy/commit/f5d2dc053d31e0a4f508953ff6395a9d1aee9aa3))
* **volume:** 联邦卷端到端（F2+F3 只读挂载远端 mesh 卷） ([#492](https://github.com/cocomhub/sproxy/issues/492)) ([a6b3703](https://github.com/cocomhub/sproxy/commit/a6b3703b2cf4517d74d4beef170b0ab32fe5a6c6))
* **webdav:** enabled 开关 + 多卷 owner 卷选择（残余清零） ([#541](https://github.com/cocomhub/sproxy/issues/541)) ([920a648](https://github.com/cocomhub/sproxy/commit/920a648b151a81b888a4ad761fcbfc5bb9a11034))
* **webdav:** 本地卷 WebDAV 服务端挂载面（/dav/ + authMiddleware） ([#500](https://github.com/cocomhub/sproxy/issues/500)) ([d860aff](https://github.com/cocomhub/sproxy/commit/d860affbd52b99ff74465cdb2f34214ed353a512))
* **webui:** stats 面板通知区（最近通知渲染 + 纯函数单测 + Playwright e2e） ([#533](https://github.com/cocomhub/sproxy/issues/533)) ([40568a2](https://github.com/cocomhub/sproxy/commit/40568a2012732626271a06b1b78811da6f87bf35))


### Fixed

* **federated:** writable 开关真正接线——只读约束 fail-closed + 回写注入生效 ([#520](https://github.com/cocomhub/sproxy/issues/520)) ([9489d95](https://github.com/cocomhub/sproxy/commit/9489d95531f154bd334ec4a6c488433ae5eab7b8))
* **files:** 搜索索引 map 并发读写窗口——copy-on-write 替换指针 ([#512](https://github.com/cocomhub/sproxy/issues/512)) ([be878cc](https://github.com/cocomhub/sproxy/commit/be878cc28df84369a504610d88a0ed55b38d5b90))
* **files:** 水印单次编码 + 缩略图共用缩放实现 ([#527](https://github.com/cocomhub/sproxy/issues/527)) ([076cdca](https://github.com/cocomhub/sproxy/commit/076cdca2c1ce433eefd9043247a016fc7925d58e))
* **files:** 水印参与 transform 缓存键——修复水印绕过/缓存污染 ([#521](https://github.com/cocomhub/sproxy/issues/521)) ([e8948d9](https://github.com/cocomhub/sproxy/commit/e8948d9d17dc5894a77ea7a4d339f92a0a59a823))
* **grpc:** Dial 恒 TLS——修复与 Listen 的 TLS 不对称 ([#535](https://github.com/cocomhub/sproxy/issues/535)) ([2b2f42a](https://github.com/cocomhub/sproxy/commit/2b2f42a10cdad71f6d398549bd8779bea0d24051))
* **ops:** 运维正确性——通知去抖含 Result + 状态机集中迁移校验 + 归档路径双保险 + 文档补齐 ([#514](https://github.com/cocomhub/sproxy/issues/514)) ([db90853](https://github.com/cocomhub/sproxy/commit/db90853f322bc5ac64354fd58239d394853fdc8c))
* **release:** 显式注入 GORELEASER_CURRENT_TAG/PREVIOUS_TAG，根治嵌套 module tag 污染发布版本 ([#482](https://github.com/cocomhub/sproxy/issues/482)) ([8a856a9](https://github.com/cocomhub/sproxy/commit/8a856a9641bd35779c28d9e7ee567af6e25ce708))
* **s3:** ListObjectsV2 XML 转义——防文件名特殊字符注入 ([#536](https://github.com/cocomhub/sproxy/issues/536)) ([41479ef](https://github.com/cocomhub/sproxy/commit/41479efbcdccdf47a5c9cd9e1c17544199a63f70))
* **s3:** 分块上传加固——partNumber 校验 + 请求体限流 ([#538](https://github.com/cocomhub/sproxy/issues/538)) ([a0b49d9](https://github.com/cocomhub/sproxy/commit/a0b49d90e73f145110599237b6370a6e12e00be9))
* **s3:** 移除生产调试日志 + 清理遗留 ([#526](https://github.com/cocomhub/sproxy/issues/526)) ([d044482](https://github.com/cocomhub/sproxy/commit/d04448261d4d6305520274bcff03492321150d15))
* **security:** 文件安全加固——用户卷 Extra 加密 + 分享淘汰可观测 + checksum 常量时间 + 目录下载拒绝 ([#513](https://github.com/cocomhub/sproxy/issues/513)) ([8aa0bbc](https://github.com/cocomhub/sproxy/commit/8aa0bbcdd573356678575bd0d6ab57e6567a253b))


### Changed

* **roadmap:** 收尾审计——联邦卷回写/S3/VPN 补标记 ([#524](https://github.com/cocomhub/sproxy/issues/524)) ([51ada5a](https://github.com/cocomhub/sproxy/commit/51ada5a632c1a1dcbcfd43e0ae578263781ebefe))
* **roadmap:** 收尾标记回填（联邦卷回写/S3） ([#530](https://github.com/cocomhub/sproxy/issues/530)) ([f43b8ec](https://github.com/cocomhub/sproxy/commit/f43b8ec483cd801f70deb472e7b408ad3cbe176e))
* **roadmap:** 新增通知与可观测性、Mesh 私有组网深化方向 ([#493](https://github.com/cocomhub/sproxy/issues/493)) ([6a9af01](https://github.com/cocomhub/sproxy/commit/6a9af0147eaeeccbb9d4208a86f6b977538b406a))
* **roadmap:** 标记上传管线/外部后端/带宽限速/质量指标/QUIC/基准门禁/搜索索引已落地 ([#488](https://github.com/cocomhub/sproxy/issues/488)) ([706f05d](https://github.com/cocomhub/sproxy/commit/706f05d22721b33feeb89c501ce1ea08f887ac11))
* **roadmap:** 标记内存观测+自动调优已落地 ([#491](https://github.com/cocomhub/sproxy/issues/491)) ([4af3260](https://github.com/cocomhub/sproxy/commit/4af3260fcab8b888ae47c111049454ff77a14fac))
* **roadmap:** 标记去重/删除传播/扇出/被动伪装/审计落盘已落地 ([#485](https://github.com/cocomhub/sproxy/issues/485)) ([898d6f2](https://github.com/cocomhub/sproxy/commit/898d6f27d4220530bae434480b3e77266a484571))
* **roadmap:** 标记大文件演进/白皮书/QUIC 已落地 ([#480](https://github.com/cocomhub/sproxy/issues/480)) ([99906ff](https://github.com/cocomhub/sproxy/commit/99906ff34aee4e394c32db9bec9b20758bbeefae))
* **roadmap:** 路线图扩容至十方向 + 15 项待设计演进详设 ([#495](https://github.com/cocomhub/sproxy/issues/495)) ([e428acb](https://github.com/cocomhub/sproxy/commit/e428acbe4d33b816d28707484209ae6d43efed68))
* **roadmap:** 集中回填联邦卷回写/S3 标记 ([#529](https://github.com/cocomhub/sproxy/issues/529)) ([b187234](https://github.com/cocomhub/sproxy/commit/b1872347feecf411fb1f2ce2b6165faf99bde7bd))
* **stealth:** 联邦卷设计规格（roadmap 3.3 P2） ([#489](https://github.com/cocomhub/sproxy/issues/489)) ([e5c2536](https://github.com/cocomhub/sproxy/commit/e5c2536c5f53c45b06412534fee123568711d4a1))

## [0.18.0](https://github.com/cocomhub/sproxy/compare/v0.17.0...v0.18.0) (2026-09-22)


### Added

* **bench:** 基准回归门禁（benchstat 基线入库 + bench-gate 对比，退化超阈值即红） ([#420](https://github.com/cocomhub/sproxy/issues/420)) ([ad32efa](https://github.com/cocomhub/sproxy/commit/ad32efa23534b86779aeef9fbb9abeedc3f05787))
* **cli:** 客户端传输统计（upload/download/cloud-download 输出速率/耗时/分块成功率） ([#436](https://github.com/cocomhub/sproxy/issues/436)) ([250c8d6](https://github.com/cocomhub/sproxy/commit/250c8d6d36faabbbbdac60ef462d2c2578a7e1c7))
* **files:** 内容寻址去重（dedup.enabled 可选，同 checksum 硬链接 + 引用计数台账） ([#424](https://github.com/cocomhub/sproxy/issues/424)) ([69eb262](https://github.com/cocomhub/sproxy/commit/69eb2622c68d5486dde8db0db7799e6fe5bbaced))
* **files:** 列表走增量文件索引（目录条目+元数据，大目录亚秒） ([#423](https://github.com/cocomhub/sproxy/issues/423)) ([e763614](https://github.com/cocomhub/sproxy/commit/e7636140e390cbcc3de9e20747c6c26957223775))
* **files:** 图片缩略图派生缓存（meta/transform 原子落盘） ([#475](https://github.com/cocomhub/sproxy/issues/475)) ([6c2fd46](https://github.com/cocomhub/sproxy/commit/6c2fd46a7d706839642f4d44a193cb99de7f578c))
* **files:** 图片缩略图缓存 GC（孤儿 tmp + TTL 回收） ([#478](https://github.com/cocomhub/sproxy/issues/478)) ([ed10350](https://github.com/cocomhub/sproxy/commit/ed10350e28e1c57bd56629b49f72fc3dedeb5260))
* **files:** 搜索/列表走增量文件索引 + max_upload_bytes 恢复可配 ([#422](https://github.com/cocomhub/sproxy/issues/422)) ([be5359a](https://github.com/cocomhub/sproxy/commit/be5359aba243ecc0d1225f449bb2becc56da3f43))
* **mesh:** relay/hub 装配 QUIC 传输（--transport quic + hub.transports.quic，UDP 形态抗 DPI 干扰） ([#418](https://github.com/cocomhub/sproxy/issues/418)) ([43010a9](https://github.com/cocomhub/sproxy/commit/43010a9a4e5ea7215671fef8060a891cdc2d989f))
* **mesh:** 传输质量感知选路（SmartDial 候选按重传率/延迟加权，mesh connect --quality-routing 显式开关） ([#446](https://github.com/cocomhub/sproxy/issues/446)) ([c527633](https://github.com/cocomhub/sproxy/commit/c527633cce9ed2589610d184b3454eada39ed92f))
* **mesh:** 质量源回填（MuxQualitySource + mesh 建连后注册，SmartDial 加权真实生效） ([#467](https://github.com/cocomhub/sproxy/issues/467)) ([65b0b2d](https://github.com/cocomhub/sproxy/commit/65b0b2d7573ad49e40a2ccb65654134217a6fe3f))
* **mesh:** 质量触发动态切换（劣化连接重拨 + 防抖 + 手动锁定可观测） ([#469](https://github.com/cocomhub/sproxy/issues/469)) ([bf75466](https://github.com/cocomhub/sproxy/commit/bf75466eca589c817bac251457d2b16097c3d59e))
* **mux:** 传输质量指标入 /metrics（重传成功/队列满/耗尽计数器，聚合展示） ([#430](https://github.com/cocomhub/sproxy/issues/430)) ([784c83b](https://github.com/cocomhub/sproxy/commit/784c83b49f608c646f606c8e5e64eae6eb8fc85b))
* **mux:** 大传输缓冲水位自动调整（SendBuffered 统计 + watermark 阈值自适应 + 防抖可观测） ([#470](https://github.com/cocomhub/sproxy/issues/470)) ([826746e](https://github.com/cocomhub/sproxy/commit/826746ef74b4e56dd1db2bce72ef8b0a64cb64dd))
* **sclient:** s3 预签名直传闭环（upload-direct 命令） ([#477](https://github.com/cocomhub/sproxy/issues/477)) ([f5509ec](https://github.com/cocomhub/sproxy/commit/f5509ec02b7a58614753cff8ef7862485fd9d00d))
* **server:** rebalance 迁移进度入 /metrics + WebUI 进度条（按卷对展示百分比） ([#448](https://github.com/cocomhub/sproxy/issues/448)) ([97cf102](https://github.com/cocomhub/sproxy/commit/97cf102f798d273fd232fff597c2ea1c8211544c))
* **server:** s3 预签名直传服务端签发端点 ([#474](https://github.com/cocomhub/sproxy/issues/474)) ([6e324f4](https://github.com/cocomhub/sproxy/commit/6e324f49d3b4328b9b1230e7c1a1b568c5c830f6))
* **server:** 上传管线扩展（RegisterTransform 插件 + 图片缩略图按需生成缓存） ([#472](https://github.com/cocomhub/sproxy/issues/472)) ([39b659e](https://github.com/cocomhub/sproxy/commit/39b659e44656a473380022c88cc638144110c305))
* **server:** 事件流补版本/分享事件（/api/events 支持 version/share 动作，EventBus 加公开 Publish） ([#437](https://github.com/cocomhub/sproxy/issues/437)) ([f33f130](https://github.com/cocomhub/sproxy/commit/f33f1303bfca9434db4d949e2268dc21324fe4ab))
* **server:** 冷热 warm 档位细化（hot→warm→cold 两级降级 + warm 独立阈值） ([#466](https://github.com/cocomhub/sproxy/issues/466)) ([88c7bb8](https://github.com/cocomhub/sproxy/commit/88c7bb86f097bb1af2ee7bac33929ee65e58cf9a))
* **server:** 冷热分层（卷 tier 属性 + 自动降级任务复用 rebalance + 读时按需回迁） ([#452](https://github.com/cocomhub/sproxy/issues/452)) ([75ef458](https://github.com/cocomhub/sproxy/commit/75ef458339a14306c243df780385f45013ede827))
* **server:** 卷健康指标（每卷读写延迟/失败率入 /metrics，带 volume+op 标签） ([#432](https://github.com/cocomhub/sproxy/issues/432)) ([c039106](https://github.com/cocomhub/sproxy/commit/c0391064a8c480b381bdf25eb1122569837d6ad6))
* **server:** 受认证保护 /debug/pprof + 分配指标（debug_pprof_enabled 显式开关默认关） ([#463](https://github.com/cocomhub/sproxy/issues/463)) ([28855e9](https://github.com/cocomhub/sproxy/commit/28855e9fbee2478a3b2031019e835ce27249294b))
* **server:** 审计默认落盘 + /api/audit 过滤查询（重启历史可查） ([#431](https://github.com/cocomhub/sproxy/issues/431)) ([ae2abe2](https://github.com/cocomhub/sproxy/commit/ae2abe269662bfa7c9ab8b6305770e23df799788))
* **server:** 带宽限速接入多实例协调后端（rate_limit.bandwidth.coord_backend=file，跨实例共享字节配额，等待不拒绝） ([#427](https://github.com/cocomhub/sproxy/issues/427)) ([86a501b](https://github.com/cocomhub/sproxy/commit/86a501bfb18d6fbfdd4292999a701d1175d87ec5))
* **server:** 文件变更事件流 SSE /api/events（per-owner 游标回放） ([#433](https://github.com/cocomhub/sproxy/issues/433)) ([18a1ce7](https://github.com/cocomhub/sproxy/commit/18a1ce72eccb31bc5755f5217a695a37cff1a760))
* **server:** 文件级带宽限速（rate_limit.bandwidth per-owner token 桶，upload/download 双路径） ([#425](https://github.com/cocomhub/sproxy/issues/425)) ([437c74f](https://github.com/cocomhub/sproxy/commit/437c74ff532f50f1229c715ba4dccc9fd6202630))
* **sync:** sclient sync watch 补 push/both 方向（双向连续同步，delete 传播可配，防双向死循环） ([#445](https://github.com/cocomhub/sproxy/issues/445)) ([b4a3edc](https://github.com/cocomhub/sproxy/commit/b4a3edcf2ac622d09d43058fed0c4ff11fd52610))
* **sync:** sclient sync watch 连续同步（事件流驱动增量同步，去抖+轮询回退+优雅退出） ([#441](https://github.com/cocomhub/sproxy/issues/441)) ([de6a518](https://github.com/cocomhub/sproxy/commit/de6a5181183c2680cd995b6b031a0bea34d4ff89))
* **sync:** 冲突索引 API（ConflictRecorder 持久化 + GET /api/sync/conflicts + resolve） ([#464](https://github.com/cocomhub/sproxy/issues/464)) ([aa8e190](https://github.com/cocomhub/sproxy/commit/aa8e190e5c79ff6b2eb1229c73c37f0c1041ff3e))
* **sync:** 删除传播（delete_policy=propagate）+ 双向同步（sync both） ([#421](https://github.com/cocomhub/sproxy/issues/421)) ([86221b9](https://github.com/cocomhub/sproxy/commit/86221b9233072e50b53839d0d1591412dc4e5104))
* **sync:** 同步任务失败单文件重试（POST /api/sync/tasks/{id}/retry，sclient sync retry） ([#442](https://github.com/cocomhub/sproxy/issues/442)) ([b45bfbb](https://github.com/cocomhub/sproxy/commit/b45bfbbbb97ae1356d05d4e763570424e886ffaa))
* **sync:** 同步校验与统计报告（--verify 核对 checksum，汇总+失败清单输出） ([#435](https://github.com/cocomhub/sproxy/issues/435)) ([09e9110](https://github.com/cocomhub/sproxy/commit/09e9110339f41f8fb38bd444efbc32b39a4b368a))
* **sync:** 块级增量同步 v1（固定块 SHA-256 比对只传差异块，复用分块 checksum 基建） ([#451](https://github.com/cocomhub/sproxy/issues/451)) ([0b0cfff](https://github.com/cocomhub/sproxy/commit/0b0cfffc033a3337315e2723959e373c26e5bab3))
* **sync:** 多节点扇出（一次 push 到多 sync_remotes，失败节点独立重试 + 汇总视图） ([#459](https://github.com/cocomhub/sproxy/issues/459)) ([f283613](https://github.com/cocomhub/sproxy/commit/f2836136904827ef1006a26f9e0efeb118a156d3))
* **sync:** 文本冲突 3 方合并（diff3 纯 Go + conflict_policy=merge3，冲突写标记文件 + ConflictRecorder 回调） ([#461](https://github.com/cocomhub/sproxy/issues/461)) ([b5f0cab](https://github.com/cocomhub/sproxy/commit/b5f0cab12b78097e15b57e402f0f95580e06c485))
* **tunnel:** WS 路径/升级头自定义（两端一致 + 默认零回归）+ JA3 指纹差异清单文档 ([#462](https://github.com/cocomhub/sproxy/issues/462)) ([555f41a](https://github.com/cocomhub/sproxy/commit/555f41a7a67511adc2c9bbdf3d23c19f7b583a9f))
* **tunnel:** 被动伪装层（TLS cipher/ALPN 可配 + 空闲填充开关 + 启用状态可观测） ([#453](https://github.com/cocomhub/sproxy/issues/453)) ([928c8ae](https://github.com/cocomhub/sproxy/commit/928c8aea1cbee1a4d6466d0a8312451b59a322c2))
* **volume:** s3 大文件分片上传（multipart + 阈值可配 + 失败重试 + 中止清理） ([#460](https://github.com/cocomhub/sproxy/issues/460)) ([5838bee](https://github.com/cocomhub/sproxy/commit/5838beee9272b70200a47b7a604a6de0af9b17be))
* **volume:** s3 签名 v4 直传（presigned URL 签发） ([#473](https://github.com/cocomhub/sproxy/issues/473)) ([21003b1](https://github.com/cocomhub/sproxy/commit/21003b1fc1f19852c019c129521ba6f44856cad4))
* **volume:** SFTP 外部后端（List/Read/Write/Delete + 健康探针 degraded 可观测） ([#454](https://github.com/cocomhub/sproxy/issues/454)) ([1f071b4](https://github.com/cocomhub/sproxy/commit/1f071b42ed8f0ce4ad003ff045c2587de2dd5ec6))
* **volumes:** 跨卷复制与定时镜像（POST /api/volumes/copy + volumes[].mirror_to） ([#419](https://github.com/cocomhub/sproxy/issues/419)) ([f5ae1da](https://github.com/cocomhub/sproxy/commit/f5ae1dae0bc437120aaf06e999ccfe494ff47725))
* **web:** WebUI SSE 实时刷新（EventSource 订阅 /api/events 增量刷新，断线重连+游标回放） ([#434](https://github.com/cocomhub/sproxy/issues/434)) ([6cece42](https://github.com/cocomhub/sproxy/commit/6cece425eff0e93e1cb6bebd05b3a5ba998a4e5e))
* **web:** WebUI 卷健康仪表（/metrics volume_io 解析渲染，healthy/warning/degraded 徽标） ([#440](https://github.com/cocomhub/sproxy/issues/440)) ([3e0abb0](https://github.com/cocomhub/sproxy/commit/3e0abb06bd997fafc217f15bf61bab3dbbf8c3a8))


### Fixed

* **cloud:** quota_sink 测试断言改条件等待（容忍 DeleteTask 异步配额释放时序，根治 CI +Vault 偶发 flake） ([#439](https://github.com/cocomhub/sproxy/issues/439)) ([d151c73](https://github.com/cocomhub/sproxy/commit/d151c734cd6c8a8d9eb78ecc9dc71d8b1d81d3f5))
* **e2e:** TestAuth_SaveKeysSigns 补 v2 签名 skey-id 预置 + 列表渲染正向断言（根治 CI flake） ([#447](https://github.com/cocomhub/sproxy/issues/447)) ([86d8bf0](https://github.com/cocomhub/sproxy/commit/86d8bf07874e56aaa6e722f15d4e36a61a410cda))
* **files:** readChunkBody 先拷贝后归还池条目（根治并发 chunk 上传 DATA RACE） ([#457](https://github.com/cocomhub/sproxy/issues/457)) ([8e0db3a](https://github.com/cocomhub/sproxy/commit/8e0db3ab768c890c246db1991029ef6646463e6c))
* **files:** 去重硬链接 FAT/exFAT 不可用时回退普通复制（内容复制+台账登记+配额双计，上传不报错） ([#429](https://github.com/cocomhub/sproxy/issues/429)) ([192e471](https://github.com/cocomhub/sproxy/commit/192e471a8360d68abca04d3797d03c12c9ea5cde))
* **mux:** StreamID 回绕 fail-closed 防护（ErrStreamIDExhausted） ([#417](https://github.com/cocomhub/sproxy/issues/417)) ([6016948](https://github.com/cocomhub/sproxy/commit/6016948325eeda37b6ab6cc4747bda61a3c6f6b4))
* **syncmgr:** 终态日志锁内快照 + chunk 池按条目归还 + deadcode 升 v0.50.0 + linux 基线补录（修复残余四件套） ([#450](https://github.com/cocomhub/sproxy/issues/450)) ([c8b2a0f](https://github.com/cocomhub/sproxy/commit/c8b2a0f5204603c7ed707a0c84e29407a11952ce))
* **sync:** 块级增量复制 WriterAt 双 Close 消除（显式 Close 置 nil，Windows 句柄偶发占用根治） ([#456](https://github.com/cocomhub/sproxy/issues/456)) ([07d2577](https://github.com/cocomhub/sproxy/commit/07d25774cdb33737b80b926e67f676ea40b68a43))
* **webdav:** 测试注入独立连接池 + pre-commit 排除 worktree（修 CI transport connection broken flake） ([#455](https://github.com/cocomhub/sproxy/issues/455)) ([6f1afea](https://github.com/cocomhub/sproxy/commit/6f1afeac68a2d96a31d0a8ede54682720022c717))


### Changed

* **bench:** Benchmark job 全局互斥 + I/O 塌陷判据阈值 2s→5s（缓解 runner 拥塞误判） ([#428](https://github.com/cocomhub/sproxy/issues/428)) ([f1db417](https://github.com/cocomhub/sproxy/commit/f1db417cf90f52fa96ffcebcc199bd85b469254e))
* **ci:** Benchmark 拆为手动触发 workflow，PR 不再跑基准阻塞检查 ([#458](https://github.com/cocomhub/sproxy/issues/458)) ([355450c](https://github.com/cocomhub/sproxy/commit/355450cf6405aecd6f163a1051131cc750cbc851))
* **core:** 减少隧道/上传/分块路径的重复分配（缓冲池化与复用） ([#444](https://github.com/cocomhub/sproxy/issues/444)) ([245c322](https://github.com/cocomhub/sproxy/commit/245c3228c24061e7653c8b78ea50896f4768c880))
* **docs:** 修复 mesh E2E 接线表述 + 补门禁清单与发布事故归档 ([#416](https://github.com/cocomhub/sproxy/issues/416)) ([54c4a90](https://github.com/cocomhub/sproxy/commit/54c4a9039e8c1167da4a6a3646f2bd5d49be1625))
* **files:** dedup 台账 per-owner 懒建缓存（避免高频上传每次磁盘 Load dedup.json） ([#426](https://github.com/cocomhub/sproxy/issues/426)) ([dc2ef19](https://github.com/cocomhub/sproxy/commit/dc2ef19ab0f3a240729dd7679e805ab4ef8a0cc2))
* **files:** 分块上传读缓冲改为所有权语义（消除整块拷贝 + 修复池泄漏） ([#471](https://github.com/cocomhub/sproxy/issues/471)) ([80cb1d5](https://github.com/cocomhub/sproxy/commit/80cb1d56bd6b5c72bd57cecbe86a539c75bad85c))
* **mux:** 发送缓冲池提升到 mux 级共享（短命流复用 + 免流表锁） ([#465](https://github.com/cocomhub/sproxy/issues/465)) ([560711b](https://github.com/cocomhub/sproxy/commit/560711bb573765710037195265dc5edc839c1627))
* **roadmap:** 新增设计发展规划（文件服务/多卷/云同步/跨墙可识别性/性能五方向路线图） ([#415](https://github.com/cocomhub/sproxy/issues/415)) ([3017286](https://github.com/cocomhub/sproxy/commit/3017286d9115fe0e79b4f985ccd31112a76f8ac1))
* **roadmap:** 标注事件通知/同步校验/客户端传输统计已落地（[#434](https://github.com/cocomhub/sproxy/issues/434)-[#437](https://github.com/cocomhub/sproxy/issues/437)） ([#438](https://github.com/cocomhub/sproxy/issues/438)) ([fd112db](https://github.com/cocomhub/sproxy/commit/fd112db03cb57c9622ccb2493a1d96ec38618c66))
* **roadmap:** 标注冷热 warm 档/冲突索引/内存观测已落地（[#463](https://github.com/cocomhub/sproxy/issues/463)-[#467](https://github.com/cocomhub/sproxy/issues/467)） ([#468](https://github.com/cocomhub/sproxy/issues/468)) ([b223343](https://github.com/cocomhub/sproxy/commit/b2233438d48a078acf94ca69db12547046cefbce))
* **roadmap:** 标注卷健康迁移仪表/传输质量选路已落地（[#445](https://github.com/cocomhub/sproxy/issues/445)-[#448](https://github.com/cocomhub/sproxy/issues/448)） ([#449](https://github.com/cocomhub/sproxy/issues/449)) ([8406c52](https://github.com/cocomhub/sproxy/commit/8406c525e73441ad1350f6de36b6ca04c643133d))
* **roadmap:** 标注连续同步/同步重试/卷健康仪表已落地（[#439](https://github.com/cocomhub/sproxy/issues/439)-[#442](https://github.com/cocomhub/sproxy/issues/442)） ([#443](https://github.com/cocomhub/sproxy/issues/443)) ([47e1322](https://github.com/cocomhub/sproxy/commit/47e132231b13c03b07fba576da5a56e08b4013c7))
* **stealth:** CDN WebSocket 官方前置指南 ([#476](https://github.com/cocomhub/sproxy/issues/476)) ([9c50ebb](https://github.com/cocomhub/sproxy/commit/9c50ebb48a2899295ad838d57e00372d12238202))

## [0.17.0](https://github.com/cocomhub/sproxy/compare/v0.16.0...v0.17.0) (2026-09-20)


### Added

* **mesh:** direct/webrtc 直连端到端加密接线（L⇄T 直连路径 E2E）([#410](https://github.com/cocomhub/sproxy/issues/410)) ([cc35bd7](https://github.com/cocomhub/sproxy/commit/cc35bd7489ee840bf6acbc0f7f9957ae8c67c488))
* **mesh:** via-relay 多跳端到端加密接线（X 中间节点纯字节泵透传）([#408](https://github.com/cocomhub/sproxy/issues/408)) ([aca5ef2](https://github.com/cocomhub/sproxy/commit/aca5ef2b267f3854fdba9a6613e2fd95631cd36f))
* **mesh:** 端到端加密生产接线（一期 L↔T 字节流形态）([#406](https://github.com/cocomhub/sproxy/issues/406)) ([8f4899e](https://github.com/cocomhub/sproxy/commit/8f4899e5f8239821ad40397004e987991f62e6e5))
* **net:** netutil.DefaultTransport 共享工厂 + 装配层默认共享、SDK 库隔离 + option 注入 ([#411](https://github.com/cocomhub/sproxy/issues/411)) ([0a035b3](https://github.com/cocomhub/sproxy/commit/0a035b3ae3f9ef7c7094d6224347308797d4943e))


### Fixed

* **mesh:** via-direct 兼容路径假成功修复（X 未确认出口就绪即失败）([#412](https://github.com/cocomhub/sproxy/issues/412)) ([39b769c](https://github.com/cocomhub/sproxy/commit/39b769cb964047b95a516702028677704e21ffb6))


### Changed

* **archcheck:** CI 挂载 archcheck 门禁 + 测试侧 Transport 统一 netutil.IsolatedTransport + mesh data race 修复 ([#403](https://github.com/cocomhub/sproxy/issues/403)) ([50f7122](https://github.com/cocomhub/sproxy/commit/50f71222c23316b5cdaf72d334a152850cb1decb))
* **net:** 全仓裸 Transport 收敛 IsolatedTransport 基座 + R19 门禁升级拦全部裸构造 ([#407](https://github.com/cocomhub/sproxy/issues/407)) ([225ef9f](https://github.com/cocomhub/sproxy/commit/225ef9ffcdfb00347e02e1d22ffa902afa837330))
* **net:** 生产 http.Client 全显式 Transport 连接池 + R20 门禁 + 测试 client helper 收敛 testutil ([#409](https://github.com/cocomhub/sproxy/issues/409)) ([26a57ad](https://github.com/cocomhub/sproxy/commit/26a57adc36106b6a5db4b541146de4df0d6c024f))
* **release:** 消除同一 tag 双跑 + 修复子 module tag 补建 identity ([#404](https://github.com/cocomhub/sproxy/issues/404)) ([e30538a](https://github.com/cocomhub/sproxy/commit/e30538a564add5763fe91c0f8447ab8a1c09f732))

## [0.16.0](https://github.com/cocomhub/sproxy/compare/v0.15.0...v0.16.0) (2026-09-20)


### ⚠ BREAKING CHANGES

* **cli:** context set 字段 flag 改名（--env → --env-name / --user → --user-name / --volume → --volume-name），脚本需迁移。
* **mesh:** PathProvider 接口从 Dial/Enabled 改为 Expand() []Candidate；缓存 key 从提供者名改为候选 ID。外部实现者需适配。

### Added

* **cli:** cliflag 通用包收敛 flag 读取样板 ([#400](https://github.com/cocomhub/sproxy/issues/400)) ([2a8a1e3](https://github.com/cocomhub/sproxy/commit/2a8a1e30ced06693c92b6f289ce7dafcf21b6493))
* **cli:** context set 字段 flag 改名避免与 root 全局 flag 同名异意 ([#398](https://github.com/cocomhub/sproxy/issues/398)) ([5f2d889](https://github.com/cocomhub/sproxy/commit/5f2d889e4177ad2362f475c9b664da95774efc89))
* **http-proxy:** 经目标节点出口的正向 HTTP 代理 ([#394](https://github.com/cocomhub/sproxy/issues/394)) ([def6fdf](https://github.com/cocomhub/sproxy/commit/def6fdfb98b7563228a0f04053a8db024f003864))
* **mesh:** http-proxy 出口路由并行竞速 + 云端下载经 mesh 出口 ([#395](https://github.com/cocomhub/sproxy/issues/395)) ([6c44290](https://github.com/cocomhub/sproxy/commit/6c4429068f215222205d47a36da491c66028cae8))
* **mesh:** SmartDial 多路径竞速择优（自动选最佳路由） ([#382](https://github.com/cocomhub/sproxy/issues/382)) ([9b2315a](https://github.com/cocomhub/sproxy/commit/9b2315a2119cf7ba2c3e2670e998e1c58aa49a6d))
* **mesh:** via-direct-X 数据面直连多跳（双候选竞速，经 X 打洞免 hub 字节） ([#388](https://github.com/cocomhub/sproxy/issues/388)) ([236f22f](https://github.com/cocomhub/sproxy/commit/236f22fb5ea64695a0e6f4383d0624de1fe22172))
* **mesh:** via-node 多跳提供者（候选展开模型，端到端 RTT 自动择优） ([#385](https://github.com/cocomhub/sproxy/issues/385)) ([4c0a857](https://github.com/cocomhub/sproxy/commit/4c0a8573d13f1e0499f4fd1680a4d0a45cd900bd))
* **mesh:** 候选索引（缓存命中零 Expand 快照复用）+ via-node 真实数据面 e2e ([#386](https://github.com/cocomhub/sproxy/issues/386)) ([2d6bdd1](https://github.com/cocomhub/sproxy/commit/2d6bdd1a7339ce05c72d1bf976ec75d6540e3a04))
* **mesh:** 端到端加密协议层 + SmartDial 竞速精度修正（T1-T7）([#396](https://github.com/cocomhub/sproxy/issues/396)) ([42c842b](https://github.com/cocomhub/sproxy/commit/42c842b20f2a041798c5561a31e6238a0eaea2cd))
* **net:** netutil.IsolatedTransport 统一隔离 Transport 构造 + 门禁 ([#402](https://github.com/cocomhub/sproxy/issues/402)) ([9dbbc7f](https://github.com/cocomhub/sproxy/commit/9dbbc7f391ffd69b5f5805ccd7de146588d18c92))


### Fixed

* **accesskey:** vault 集成测试 HTTP client 按请求自建，隔离共享连接池 ([#399](https://github.com/cocomhub/sproxy/issues/399)) ([2c8564a](https://github.com/cocomhub/sproxy/commit/2c8564a9f8108d205be8bfd29215ac3d89003994))
* **cloud:** 任务配额所有权句柄收敛（TaskAccount）— 根治并发 resume/cancel 账本泄漏 ([#384](https://github.com/cocomhub/sproxy/issues/384)) ([db46e97](https://github.com/cocomhub/sproxy/commit/db46e977bf53f87c6c8b2de232ea893a38dfa4e6))


### Changed

* **agents:** 新增提交/发布纪律项目 skill（破坏性变更格式与补救） ([#387](https://github.com/cocomhub/sproxy/issues/387)) ([3a055ad](https://github.com/cocomhub/sproxy/commit/3a055ad54aaca6194ffc18d6b52e8fcb129fd789))
* **agents:** 新增文档生命周期纪律 skill（设计文档收敛约束）+ .pi/ 纳入 docs-only 忽略清单 ([#391](https://github.com/cocomhub/sproxy/issues/391)) ([acd58b6](https://github.com/cocomhub/sproxy/commit/acd58b63c18a927bd7fa713db6b8dac2102648c3))
* **cli:** 补 mesh connect --smart/--mdns/--virtual-subnet 路由择优文档 ([#390](https://github.com/cocomhub/sproxy/issues/390)) ([f8bd8f8](https://github.com/cocomhub/sproxy/commit/f8bd8f884d21c55adfb68d13f228daba5a846d44))
* **docs:** 整合历史学习文档到权威归档（learnings/.trae/.learnings/.workbuddy 清理） ([#397](https://github.com/cocomhub/sproxy/issues/397)) ([4364e4a](https://github.com/cocomhub/sproxy/commit/4364e4abef5b386559378a28b51f51f724d6e9fa))
* **docs:** 清理历史设计文档并归档经验（docs 功能化整理） ([#389](https://github.com/cocomhub/sproxy/issues/389)) ([eaf241f](https://github.com/cocomhub/sproxy/commit/eaf241f53ad673bc48562f954c18f2ba2bb85c5d))
* **docs:** 补齐 mesh 出口族权威文档缺口 ([#393](https://github.com/cocomhub/sproxy/issues/393)) ([57cdc63](https://github.com/cocomhub/sproxy/commit/57cdc632ea7cdd88ce3d1e57ef07ab1e2441fb93))
* **mesh:** 沉淀 SmartDial/via-node/via-direct 演进经验 + README/architecture 自动选路文档 ([#392](https://github.com/cocomhub/sproxy/issues/392)) ([bb5c46d](https://github.com/cocomhub/sproxy/commit/bb5c46d29b6eac35b6ca7433edec393c275971f9))
* **net:** 全仓消除 http.DefaultClient 共享连接池（测试批量隔离 + 生产兜底自建） ([#401](https://github.com/cocomhub/sproxy/issues/401)) ([d91f530](https://github.com/cocomhub/sproxy/commit/d91f530c1466d0e4ef5c79d8524616d5996baec7))

## [0.15.0](https://github.com/cocomhub/sproxy/compare/v0.14.0...v0.15.0) (2026-09-19)


### ⚠ BREAKING CHANGES

* **context:** sclient 配置从单份平铺 sclient.yaml 重构为 kubectl 式 environments/users/contexts 三件套（~/.config/sproxy/config.yaml）：
    - `--config <path>` 现指向新 config.yaml（旧 sclient.yaml 自动迁移导入为 context，之后 config.yaml 为唯一事实源）；
    - `SCLIENT_ENV` 语义从「切整份文件」变为「映射/选择 environment」（同名 context 优先）；
    - mesh/relay/p2p/socks 默认连接面（hub/node_id/TURN/STUN/virtual_subnet）与凭据改从当前 context 的 env/user 回落（显式 flag 仍优先）；
    - `config show/set` 输出从平铺变为「当前 context 解析后的扁平视图」；
    - `trust login` 不再隐式注册新账号（注册由独立 `trust register` 承担）。

### Added

* **bench:** 总时长守卫（--max-duration 5m，I/O 塌陷聚合慢提前终止） ([#372](https://github.com/cocomhub/sproxy/issues/372)) ([3032ee0](https://github.com/cocomhub/sproxy/commit/3032ee02a77601b2809673e19418086be32328f3))
* **cli:** trust register/login 分家——register 独立注册，login 纯登录免记 AK ([#377](https://github.com/cocomhub/sproxy/issues/377)) ([52fb845](https://github.com/cocomhub/sproxy/commit/52fb845643c91c2e9294ff66f48c718f915edd9a))
* **context:** sclient 多环境多用户 context 模型重构（environments/users/contexts 三件套）([#381](https://github.com/cocomhub/sproxy/issues/381)) ([9c68526](https://github.com/cocomhub/sproxy/commit/9c68526ef2b47912679d9ccbc397f4e354378681))
* **credentials:** TOTP 注册两段式提交（pending 确认制）+ owner 幂等 + 首 admin 单槽 ([#369](https://github.com/cocomhub/sproxy/issues/369)) ([37e32d1](https://github.com/cocomhub/sproxy/commit/37e32d1a6090513ef99a6880ae21ee89edeff92b))
* **deploy:** Docker Compose + Helm chart 部署工件（一键部署 + K8s 支持） ([#379](https://github.com/cocomhub/sproxy/issues/379)) ([a389b65](https://github.com/cocomhub/sproxy/commit/a389b65f5daa388aab65fc29cc35a8e896746143))
* **hub:** 多跳链式中继发现层补全——联邦节点表合并候选，3 hub 递归转发 e2e ([#378](https://github.com/cocomhub/sproxy/issues/378)) ([43edcee](https://github.com/cocomhub/sproxy/commit/43edcee69c0d76360f0954fcdcdceab9a6d71849))
* **login:** 用户名（owner）登录——服务端 owner→AK 反查 + CLI/Web UI 免记 AK ([#374](https://github.com/cocomhub/sproxy/issues/374)) ([0514a4d](https://github.com/cocomhub/sproxy/commit/0514a4d14e320d2d6be559209c87ca06e84f4c47))
* **sclient:** 信令面 --ca-file 支持 + client 创建路径收敛（mesh/p2p/socks/udp/relay 自签 hub 可用） ([#365](https://github.com/cocomhub/sproxy/issues/365)) ([52c2770](https://github.com/cocomhub/sproxy/commit/52c2770c6389dc56169d84698b9b74faefcc5770))
* **volume:** 外部卷容量纳管（独立容量 + 用量查询 + 系统限额） ([#371](https://github.com/cocomhub/sproxy/issues/371)) ([b315b04](https://github.com/cocomhub/sproxy/commit/b315b04f52e5f67554c34519668efea0daa94de0))


### Fixed

* **release:** 子 module tag 自动化（release.yml 挂 tag-release） ([#367](https://github.com/cocomhub/sproxy/issues/367)) ([df8b252](https://github.com/cocomhub/sproxy/commit/df8b25275ebdea932fcdf3e59d184d8f033faf3a))
* **web:** 非 2xx 错误信息解析服务端 error 字段 + 日志审计/Benchmark 方案 ([#368](https://github.com/cocomhub/sproxy/issues/368)) ([fae2fb3](https://github.com/cocomhub/sproxy/commit/fae2fb32b639bc37e9613d81a6f13b0549ba3a7f))


### Changed

* **fix:** go fix stdlib 现代化一次性清理 + PR 前 make build 经验 ([#375](https://github.com/cocomhub/sproxy/issues/375)) ([7aa47d8](https://github.com/cocomhub/sproxy/commit/7aa47d8190456474899e0f3b357128a697aecf0a))
* **gates:** go fix/addlicense/PR title 硬门禁 + 多 module pre-commit ([#376](https://github.com/cocomhub/sproxy/issues/376)) ([728e58d](https://github.com/cocomhub/sproxy/commit/728e58dc0958a2ebc7a4072a32acfb159a6eb3b8))
* **hub:** 单 hub 100+ 节点规模化验证（注册/查找/中继拨号/删除压力） ([#380](https://github.com/cocomhub/sproxy/issues/380)) ([bfdeb42](https://github.com/cocomhub/sproxy/commit/bfdeb423f9d6f85296f4f11605c3a3226b26633b))
* **webdav:** 真实 WebDAV 服务端兼容性测试（可选，WEBDAV_ENDPOINT 驱动） ([#373](https://github.com/cocomhub/sproxy/issues/373)) ([db56d8f](https://github.com/cocomhub/sproxy/commit/db56d8f1c2815e5ce9a797733dc65b57bd565a33))
* **webrtc:** 包级 slog 注入 logger + 凭据轮换测试修复 ([#370](https://github.com/cocomhub/sproxy/issues/370)) ([f1b7a8c](https://github.com/cocomhub/sproxy/commit/f1b7a8c43ff280cb74c6e3cf5f91588344832bb8))

## [0.14.0](https://github.com/cocomhub/sproxy/compare/v0.13.0...v0.14.0) (2026-09-18)


### ⚠ BREAKING CHANGES

* **files:** 删除 SetSessionRoute / SetSessionStorageMgrReserved / SetSessionTempPath 三个导出 setter——生产路径已全用 setSession*IfCurrent 门控变体，外部消费者须改用 GetSession 取会话后调用门控变体（同包测试路径），或经 UploadInit 生产路径。

### Added

* **baidupcs:** P2 库兜底真实现（分片上传+断点续传），脱离二进制完整可用 ([#355](https://github.com/cocomhub/sproxy/issues/355)) ([0e04b05](https://github.com/cocomhub/sproxy/commit/0e04b057b8800f4b2de77c47f14daf0cd5306f28))
* **baidupcs:** P3 sync.FS 适配层 + VolumeBackend，网盘成为可同步存储 ([#354](https://github.com/cocomhub/sproxy/issues/354)) ([0171aba](https://github.com/cocomhub/sproxy/commit/0171abaa376d5894aaea09a45a418e409d0c0175))
* **baidupcs:** P4 双向同步集成 + V3 volume 接入（多盘系统卷，可插拔 backend）([#356](https://github.com/cocomhub/sproxy/issues/356)) ([862572d](https://github.com/cocomhub/sproxy/commit/862572dfb13676f14759daa8125ad12aa466e6d2))
* **baidupcs:** 百度网盘存储后端 plugin（独立 module + 二进制优先/库兜底）([#339](https://github.com/cocomhub/sproxy/issues/339)) ([71f1c87](https://github.com/cocomhub/sproxy/commit/71f1c87f908802270f5238c9ecdd6b81bba8d229))
* **baidupcs:** 百度网盘存储后端（外部 fork + replace 接入，零污染） ([#349](https://github.com/cocomhub/sproxy/issues/349)) ([a170fc3](https://github.com/cocomhub/sproxy/commit/a170fc3877aeb5f4f331670545b4d058a7782a94))
* **config:** 支持人类可读字节大小配置（owner_quotas/bucket_limits/vol_capacity） ([#327](https://github.com/cocomhub/sproxy/issues/327)) ([3260195](https://github.com/cocomhub/sproxy/commit/3260195a15c060c72d410e2dca3e8a44f6fe33c5))
* **credentials:** 凭据定期自动轮换调度器（到期前通知+keep_old 裁剪） ([#337](https://github.com/cocomhub/sproxy/issues/337)) ([bdf204a](https://github.com/cocomhub/sproxy/commit/bdf204a5a1e97a0bf0d95a7ed2bbf70e69251f7b))
* **gateway:** WebDAV 网关 + sproxy dav 本地代理，任意工具访问远端 ([#338](https://github.com/cocomhub/sproxy/issues/338)) ([7ae7a37](https://github.com/cocomhub/sproxy/commit/7ae7a375fabd154ce85b12d57d988b545412ff68))
* **ops:** 备份/恢复脚本 + SIGHUP 热更新范围收敛测试 ([#335](https://github.com/cocomhub/sproxy/issues/335)) ([5fc8f21](https://github.com/cocomhub/sproxy/commit/5fc8f21dcc6eab00ebc65e7081f36c0990823fe6))
* **ratelimit:** 多实例协调限流（文件锁共享计数） ([#334](https://github.com/cocomhub/sproxy/issues/334)) ([f9c3993](https://github.com/cocomhub/sproxy/commit/f9c3993dfd25fc6dcdd3dc0faa29b2fffca988d5))
* **server:** liveness/readiness 探针分离 + 审计导出端点 ([#329](https://github.com/cocomhub/sproxy/issues/329)) ([b336ea5](https://github.com/cocomhub/sproxy/commit/b336ea5188e9286e3e30b8f580e8881144b83c39))
* **share:** 分享链接持久化，重启后恢复未过期分享 ([#328](https://github.com/cocomhub/sproxy/issues/328)) ([cc00e71](https://github.com/cocomhub/sproxy/commit/cc00e71038dd2ab843d2fada351c6e5e956882df))
* **versioning:** 保留期+周期版本 GC ([#330](https://github.com/cocomhub/sproxy/issues/330)) ([fdf8e0f](https://github.com/cocomhub/sproxy/commit/fdf8e0f8f010f47fc4d514f7910f4ff8c6b5fb10))
* **volumes:** /api/volumes/rebalance 卷再平衡端点 ([#336](https://github.com/cocomhub/sproxy/issues/336)) ([cc96b5c](https://github.com/cocomhub/sproxy/commit/cc96b5c5a1f7207d97d0aa028ef5046a1517a2dd))
* **volume:** S3 对象存储后端（go.mod 隔离 + MinIO 容器测试） ([#361](https://github.com/cocomhub/sproxy/issues/361)) ([5dc3b34](https://github.com/cocomhub/sproxy/commit/5dc3b3402eb6ec281f0de16ae2dcff4f967e726d))
* **volume:** V3 通用卷模型框架（Type/Extra + 可插拔后端） ([#357](https://github.com/cocomhub/sproxy/issues/357)) ([004dcbf](https://github.com/cocomhub/sproxy/commit/004dcbf769372348b7cd99843f6867e122f69d19))
* **volume:** WebDAV 存储后端（V3 plugin 第一个真实扩展） ([#360](https://github.com/cocomhub/sproxy/issues/360)) ([d9e7935](https://github.com/cocomhub/sproxy/commit/d9e7935c3aa37c971d163606a4656cb39c985d2e))
* **volume:** 用户卷 quota per-owner 融合 ([#362](https://github.com/cocomhub/sproxy/issues/362)) ([a7620e0](https://github.com/cocomhub/sproxy/commit/a7620e078638536036e18a9c9dab0b1ac4cea8d5))
* **volume:** 用户卷 Web UI + sclient CLI 接入（e2e + Playwright） ([#359](https://github.com/cocomhub/sproxy/issues/359)) ([c9cb2d2](https://github.com/cocomhub/sproxy/commit/c9cb2d2b60f324750bd8db9f5b34ee8cc13b1eca))
* **volume:** 用户卷（per-owner meta store + 管理 API） ([#358](https://github.com/cocomhub/sproxy/issues/358)) ([2f6cff6](https://github.com/cocomhub/sproxy/commit/2f6cff6a072139bc66f22c56a613e4f934481780))


### Fixed

* **baidupcs:** 回退百度网盘 plugin 合并（避免开源实现受 sproxy 强校验污染）([#342](https://github.com/cocomhub/sproxy/issues/342)) ([4c1cd86](https://github.com/cocomhub/sproxy/commit/4c1cd8662037438e1ebb732b87b8151c549196ea))
* **files:** 删除不门控导出 setter（SetSessionX 生产零调用，统一门控变体） ([#363](https://github.com/cocomhub/sproxy/issues/363)) ([892ed21](https://github.com/cocomhub/sproxy/commit/892ed21f78b52afdc6d73ad844cb0468e4e92d08))
* **sclient:** --ca-file/--insecure 在 HTTP 直连面生效（含 trust login TOTP 注册） ([#364](https://github.com/cocomhub/sproxy/issues/364)) ([d68b3fb](https://github.com/cocomhub/sproxy/commit/d68b3fbed9d7fd9bd279b280ae0431d4c29b9965))
* **server:** 写面 TOCTOU 窗口闭合（delete/cloud/version） ([#331](https://github.com/cocomhub/sproxy/issues/331)) ([495a840](https://github.com/cocomhub/sproxy/commit/495a840ca2312f517c36221e2576f56526f54b88))
* **test:** rate limiter 更新配置测试改用 1s 窗口（修 CI Windows flake） ([#346](https://github.com/cocomhub/sproxy/issues/346)) ([0cc7a04](https://github.com/cocomhub/sproxy/commit/0cc7a0451bd8370acd3bce33ccaa4f5327d5d844))


### Changed

* **agents:** 沉淀提交信息与 PR 描述原则（合并信息聚焦功能维度） ([#341](https://github.com/cocomhub/sproxy/issues/341)) ([0960528](https://github.com/cocomhub/sproxy/commit/09605280a8a9b3c235596f3a6214cd74f296aaaf))
* **agents:** 纯文档 PR 规则更新为「走 docs-only 占位通道可秒合并」 ([#348](https://github.com/cocomhub/sproxy/issues/348)) ([ecac08e](https://github.com/cocomhub/sproxy/commit/ecac08e219fc7d49e1f0fd928de86918fb3eeae5))
* **deps:** bump github.com/mxschmitt/playwright-go ([#152](https://github.com/cocomhub/sproxy/issues/152)) ([75d9011](https://github.com/cocomhub/sproxy/commit/75d9011cda8e098a3618a86fff99f0fe81f5ffb4))
* **docs:** 混合代码 PR 不再触发 docs-only（job 级 detect + if 精确判定变更集） ([#352](https://github.com/cocomhub/sproxy/issues/352)) ([c1db862](https://github.com/cocomhub/sproxy/commit/c1db86269762e7e8b2171059d13a5055a12098bc))
* **docs:** 纯文档 PR 用同名占位检查满足必检（免跑完整 CI） ([#345](https://github.com/cocomhub/sproxy/issues/345)) ([9e8695f](https://github.com/cocomhub/sproxy/commit/9e8695f959e10e0c47e73e0e7410cf3946e0472b))
* **git:** ignore .worktrees + docs(plans): 四份实现计划 ([#333](https://github.com/cocomhub/sproxy/issues/333)) ([9599119](https://github.com/cocomhub/sproxy/commit/9599119f03bae405520c266c8c1aa170e0bc71a0))
* **mux,tcp,tunnel:** 协议帧解析 fuzz 扩展 ([#332](https://github.com/cocomhub/sproxy/issues/332)) ([e3f018c](https://github.com/cocomhub/sproxy/commit/e3f018c9a199c48c484da30912f11ab0f7a79798))
* **readme:** 回归验证 docs-only 在混合跳过改动后仍生效 ([#353](https://github.com/cocomhub/sproxy/issues/353)) ([2d18408](https://github.com/cocomhub/sproxy/commit/2d184087e26d56d0c2db04cc35930094aed227c2))
* **readme:** 验证 docs-only 占位检查通道 ([#347](https://github.com/cocomhub/sproxy/issues/347)) ([9b724fb](https://github.com/cocomhub/sproxy/commit/9b724fb973d41f5f5ba2bb965d792f72de233d43))
* **release:** release PR 只触发 docs-only，不再跑完整 CI ([#351](https://github.com/cocomhub/sproxy/issues/351)) ([6b07323](https://github.com/cocomhub/sproxy/commit/6b073237a638914dee235b5fc7d1de9c2ac38e74))
* **release:** release-please 分支只触发 docs-only 占位检查（免跑完整 CI） ([#350](https://github.com/cocomhub/sproxy/issues/350)) ([0e1d05d](https://github.com/cocomhub/sproxy/commit/0e1d05dfe92a2fd7eca955701915dca1e3a9fa93))
* **toolchain:** go work sync 修剪 go.work.sum 过期 sum（pion pin 收束 + playwright [#152](https://github.com/cocomhub/sproxy/issues/152)） ([#326](https://github.com/cocomhub/sproxy/issues/326)) ([6471dac](https://github.com/cocomhub/sproxy/commit/6471dac213af0f56064407e48b579d900b27ae84))

## [0.13.0](https://github.com/cocomhub/sproxy/compare/v0.12.0...v0.13.0) (2026-09-16)


### ⚠ BREAKING CHANGES

* **toolchain:** 消费方工具链需 Go 1.27 以上；Go 语言版本下限从 1.26 提升为 1.27。

### Fixed

* **bench:** 看门狗终止前先发 SIGQUIT 抓 goroutine 栈，卡死现场可定位 ([#319](https://github.com/cocomhub/sproxy/issues/319)) ([50c54fb](https://github.com/cocomhub/sproxy/commit/50c54fbb52fec709955685f8f88b7a52d5e5ee7b))
* **release:** 移除 packages['.'].component，修复 release-please 对 [#282](https://github.com/cocomhub/sproxy/issues/282) 的 untagged 误判 ([#320](https://github.com/cocomhub/sproxy/issues/320)) ([8f745c3](https://github.com/cocomhub/sproxy/commit/8f745c3635e852f85e73054ad93b1099f55dbd4f))


### Changed

* **toolchain:** go get -u 更新全部模块依赖（go1.27） ([#324](https://github.com/cocomhub/sproxy/issues/324)) ([ba64d72](https://github.com/cocomhub/sproxy/commit/ba64d729352e504deb903bf877c7b7545d990266))
* **toolchain:** Go 指令与 CI 工具链升级到 Go 1.27（破坏性变更） ([#322](https://github.com/cocomhub/sproxy/issues/322)) ([8297ae6](https://github.com/cocomhub/sproxy/commit/8297ae6b659ee0e9d7d300a8bc4ade35e94cf1c0))
* **toolchain:** 应用 go1.27 go fix 现代语法转换 ([#323](https://github.com/cocomhub/sproxy/issues/323)) ([05a90db](https://github.com/cocomhub/sproxy/commit/05a90dbce3b0dc30f2376752e17b254106b80637))

## [0.12.0](https://github.com/cocomhub/sproxy/compare/v0.11.1...v0.12.0) (2026-09-16)


### ⚠ BREAKING CHANGES

* **client:** client.WithTracer(nil) 由「保持默认 slog tracer」改为「完全关闭追踪」（不再注入 traceparent）；默认 tracer 的 span 行降为 Debug 级，默认 Info 配置下不再输出。

### Added

* **mux:** 流级可观测性——活跃流数与最久空闲时长指标（审计 F6 修法②） ([#316](https://github.com/cocomhub/sproxy/issues/316)) ([e918765](https://github.com/cocomhub/sproxy/commit/e918765b681afb41c3ad1862ae98625f427984e9))


### Fixed

* **archcheck:** R18 并发门禁改为扫描全仓并重建基线 ([#294](https://github.com/cocomhub/sproxy/issues/294)) ([9d4792b](https://github.com/cocomhub/sproxy/commit/9d4792b0933e224c16ccdc413d7c7dbb61e086c0))
* **archcheck:** R18 门禁堵住两类静默漏检（识别正则与子树覆盖）并统一排除口径 ([#299](https://github.com/cocomhub/sproxy/issues/299)) ([aa717cc](https://github.com/cocomhub/sproxy/commit/aa717cc8c75038234b36bdd72b35623badfe7611))
* **auth:** 认证日志改走可注入 logger，去掉匿名请求的 SproxySig 误报 WARN ([#289](https://github.com/cocomhub/sproxy/issues/289)) ([b6827a4](https://github.com/cocomhub/sproxy/commit/b6827a49d331e46de0a1dbba5a4a5eab38d3c473))
* **bench:** benchmark 入口加包级 -timeout，卡死时输出 goroutine 栈而非被 job 静默取消 ([#300](https://github.com/cocomhub/sproxy/issues/300)) ([e750716](https://github.com/cocomhub/sproxy/commit/e750716944ae33680a8e68f0b431659d029ade7e))
* **bench:** client benchmark 加停滞守卫，把 6 分钟静默超时变成 2 秒响亮失败 ([#287](https://github.com/cocomhub/sproxy/issues/287)) ([770bd5d](https://github.com/cocomhub/sproxy/commit/770bd5d58c894d03d37501f1447d346e55556568))
* **bench:** pkg/server benchmark 走生产装配并真正校验结果（修 401/400 空跑与 make bench 吞失败） ([#285](https://github.com/cocomhub/sproxy/issues/285)) ([83da0f1](https://github.com/cocomhub/sproxy/commit/83da0f155c7d33b122a537d170e43246d8e9f852))
* **bench:** 卡死的 benchmark 由进程外看门狗快速失败并保留日志（-timeout 对 benchmark 无效） ([#312](https://github.com/cocomhub/sproxy/issues/312)) ([6329f32](https://github.com/cocomhub/sproxy/commit/6329f32a2432b0539462dbc749ce53535bcaf5cf))
* **bench:** 并发上传基准不再从 worker goroutine 内 Fatal，并发度随机器而非硬编码 10 ([#295](https://github.com/cocomhub/sproxy/issues/295)) ([7848ddd](https://github.com/cocomhub/sproxy/commit/7848ddd32d4e68422ceadd10ec034b16c49baab2))
* **client:** 分块上传遇「会话缺少在途临时文件」自动重新初始化自愈 ([#317](https://github.com/cocomhub/sproxy/issues/317)) ([8de7480](https://github.com/cocomhub/sproxy/commit/8de748097b083dccf9b95437493dba9e576b6e60))
* **client:** 客户端追踪默认静默（span 行降为 debug）且可按 logger 改道/彻底关闭 ([#293](https://github.com/cocomhub/sproxy/issues/293)) ([ab12cd0](https://github.com/cocomhub/sproxy/commit/ab12cd074ca610996f6d999e198001f6a90ba7c5))
* **cloud:** 丢弃分片时只回拨实际消失的字节，删除失败不再多退配额 ([#305](https://github.com/cocomhub/sproxy/issues/305)) ([7eaacc7](https://github.com/cocomhub/sproxy/commit/7eaacc78b3c49c311b915d0c2f5f63e00ea19ca3))
* **cloud:** 云任务取消后配额归零与删除失败重试，消除状态与磁盘/账本不一致 ([#290](https://github.com/cocomhub/sproxy/issues/290)) ([f27ee6e](https://github.com/cocomhub/sproxy/commit/f27ee6ee40f0c336902645e455878b44ec601047))
* **cloud:** 崩溃后不再遗留永不启动的任务，续传失败不再改写任务终态 ([#298](https://github.com/cocomhub/sproxy/issues/298)) ([56b17d9](https://github.com/cocomhub/sproxy/commit/56b17d943c7989bcaf7fd8ae3598fe294d52aa1c))
* **cloud:** 租户不可用时续传失败不再遗留运行标记与占位 ([#296](https://github.com/cocomhub/sproxy/issues/296)) ([fd32fe8](https://github.com/cocomhub/sproxy/commit/fd32fe8cc7a7d863565c3f88ddf0182168a27125))
* **downloader:** 416 finalize 失败径不再删除 partial，消除配额账本残留 ([#315](https://github.com/cocomhub/sproxy/issues/315)) ([9dce02c](https://github.com/cocomhub/sproxy/commit/9dce02cb3986846c94bac8334edc6cad1dfd8674))
* **files:** 会话释放路径与持久化快照经同一把内嵌锁互斥，消除 DATA RACE ([#314](https://github.com/cocomhub/sproxy/issues/314)) ([87579c2](https://github.com/cocomhub/sproxy/commit/87579c22557fac9fef35bf188d0a086248f5d5fa))
* **files:** 分块上传加 total_chunks 上界与「合并中」屏障（防内存放大与校验-落盘 TOCTOU） ([#303](https://github.com/cocomhub/sproxy/issues/303)) ([d5dd988](https://github.com/cocomhub/sproxy/commit/d5dd9886985fd39bd7189e5663de4653f4951d30))
* **files:** 分块上传的会话状态发布改为锁内写，已完成会话不再释放 P5 预留 ([#304](https://github.com/cocomhub/sproxy/issues/304)) ([8d12c6f](https://github.com/cocomhub/sproxy/commit/8d12c6f11bf0ca088459c45d2a662b67d3511424))
* **files:** 分块会话持久化经会话内嵌串行锁，消除旧快照覆盖新快照的乱序落盘 ([#313](https://github.com/cocomhub/sproxy/issues/313)) ([0f62f7a](https://github.com/cocomhub/sproxy/commit/0f62f7a6c0760c8af4e9f647d113bb3ac620d9bd))
* **files:** 分块会话的状态发布改为按注册世代校验身份 ([#311](https://github.com/cocomhub/sproxy/issues/311)) ([bce7fdd](https://github.com/cocomhub/sproxy/commit/bce7fdd0288b44ef17746a1ce779c328412f3d50))
* **files:** 回收分块会话的孤儿产物，init 发布失败时回滚预留与临时文件 ([#309](https://github.com/cocomhub/sproxy/issues/309)) ([2542d0f](https://github.com/cocomhub/sproxy/commit/2542d0ffbaee18e8c5822bf7c29da2be168bfa75))
* **mux:** readLoop 内的 UDP 转发与心跳回包不再同步阻塞 ([#308](https://github.com/cocomhub/sproxy/issues/308)) ([5b27aa6](https://github.com/cocomhub/sproxy/commit/5b27aa649a9838a0d91b19f6b776bc79d939d84e))
* **mux:** readLoop 内的帧投递不再阻塞，dataCh 满时落入以窗口为上界的溢出缓冲 ([#310](https://github.com/cocomhub/sproxy/issues/310)) ([fef67d3](https://github.com/cocomhub/sproxy/commit/fef67d344861fba5e709aafe4184368853db9a88))
* **mux:** 修远端可触发进程崩溃的短 WindowUpdate 帧，并让 Abort 真正注销流 ([#301](https://github.com/cocomhub/sproxy/issues/301)) ([b6e49e6](https://github.com/cocomhub/sproxy/commit/b6e49e667bcd7a5ad37e74681e66e807b2044b2d))
* **mux:** 窗口信用不再静默丢失，重传队列满改为关连接 ([#306](https://github.com/cocomhub/sproxy/issues/306)) ([770108b](https://github.com/cocomhub/sproxy/commit/770108b0733e3a10c44ab4236c4daf2ae592a816))
* **quota:** 超额释放只按本层实际扣减量传播，不再污染祖先账本 ([#302](https://github.com/cocomhub/sproxy/issues/302)) ([078d219](https://github.com/cocomhub/sproxy/commit/078d219f6f9427e4b340b6ffb5c0a11ccd5aa403))
* **release,cloud:** release PR 标题模板含版本号与 scope + 任务文件删除先于终态发布（修 Windows flake） ([#281](https://github.com/cocomhub/sproxy/issues/281)) ([8763728](https://github.com/cocomhub/sproxy/commit/87637280aa6280586434576b745b35be175138ca))
* **release:** 聚合 PR 标题模板也须含版本号（group-pull-request-title-pattern） ([#284](https://github.com/cocomhub/sproxy/issues/284)) ([3383230](https://github.com/cocomhub/sproxy/commit/338323021aa8cc081621ddcbfd018870b831bb53))
* **telemetry:** span 嵌套层级按父 span 递推，修日志缩进无限增长 ([#286](https://github.com/cocomhub/sproxy/issues/286)) ([9eeaf4f](https://github.com/cocomhub/sproxy/commit/9eeaf4f5b01d1b87946519e19572f6fec0b7c96f))
* **test:** 修掉 pkg/client 测试传输层注册表的跨用例串扰（全局 Clear 与时钟派生重名） ([#297](https://github.com/cocomhub/sproxy/issues/297)) ([09c03ca](https://github.com/cocomhub/sproxy/commit/09c03caf75d4f9501597692e3e9ed23ba747ed6e))
* **test:** 分享用例断言上传/创建链路并钉住空 token 不返回 200（消假绿） ([#291](https://github.com/cocomhub/sproxy/issues/291)) ([36201e3](https://github.com/cocomhub/sproxy/commit/36201e3be47789673abeff800c3d44e2bf0a3f73))


### Changed

* **bench:** client benchmark 夹具不再把上传体落盘 ([#283](https://github.com/cocomhub/sproxy/issues/283)) ([877826a](https://github.com/cocomhub/sproxy/commit/877826a277f28350aa27b6fccd6202ba8140de13))
* **bench:** 删除重复定义的 bench-old 目标 ([#288](https://github.com/cocomhub/sproxy/issues/288)) ([8e0badc](https://github.com/cocomhub/sproxy/commit/8e0badcea1179c44abdfd3694182786912208f35))
* **cloud:** 删除死字段 reservation 并为审计 F2/F5 补判据守卫与注释 ([#307](https://github.com/cocomhub/sproxy/issues/307)) ([1a53174](https://github.com/cocomhub/sproxy/commit/1a531743db8ade2056dbd3081e270650d446a236))
* **httptransport:** deadline 用例改走 synctest 虚拟时钟，去掉 15s 墙钟窗口 ([#292](https://github.com/cocomhub/sproxy/issues/292)) ([5e3337c](https://github.com/cocomhub/sproxy/commit/5e3337c164f6bcdf71102328b5bfb6f8f9dee3fd))

## [0.11.1](https://github.com/cocomhub/sproxy/compare/v0.11.0...v0.11.1) (2026-09-15)


### Removed

- `pkg/tunnel.NewHandler` —— 统一到 `NewLocalHandler`（第二个参数传 `nil` 即纯外部转发，前者是其特例）。
- `(*tunnel.Handler).UpdateKey` —— 空实现；隧道密钥由认证层按 AK→SK 派生并放入请求 ctx，**不可热替换**。
- `pkg/server.TunnelUpdater` 与 `(*server.Handlers).TunnelHandler()` —— 随 `tunnel_key` 废除后已无调用方。
- `pkg/tunnel/xfer/ext/grpc.XferServer` —— 零引用空接口。

### Fixed

* **e2e:** xfer_tls 双端口有界重试（F3 余量收口） ([fc94bda](https://github.com/cocomhub/sproxy/commit/fc94bdaf955ed860e4ffd0bb394a0ec5e4c167d0))
* **files:** rename 竞争窗口收口与 AtomicRename 破坏性删除目标 ([#259](https://github.com/cocomhub/sproxy/issues/259)) ([0fe5d41](https://github.com/cocomhub/sproxy/commit/0fe5d41498f186ee1d940b08f54ca4143cd7374d))
* **lint:** R12 门禁里 err 影子声明（govet shadow） ([#255](https://github.com/cocomhub/sproxy/issues/255)) ([afc0c1c](https://github.com/cocomhub/sproxy/commit/afc0c1cca932cdd0fbf653e3cb0ac545ecdee81c))
* **mux:** 核实消除 retransmitLoop 泄漏技术债（回归钉 + ticker）+ F3 端口重试样板 ([21d2a3f](https://github.com/cocomhub/sproxy/commit/21d2a3fd01ed3a67afcf2cb0076172aead2f3b09))
* **sclient:** --hub 派生 wss→https；删除 test-only 死代码并下沉条目解析 ([#261](https://github.com/cocomhub/sproxy/issues/261)) ([25a9c5e](https://github.com/cocomhub/sproxy/commit/25a9c5eeb589d756fef818ba3a92f6f071a043f1))
* **sclient:** preview 改用 SDK 下载，支持隧道模式与统一认证/传输 ([#257](https://github.com/cocomhub/sproxy/issues/257)) ([e1d1219](https://github.com/cocomhub/sproxy/commit/e1d12194377ebf94de6cce9017bd979ae87f923f))
* **sclient:** relay status/stats/remove-node 改走 SDK，并修正 stats 字段名 ([#258](https://github.com/cocomhub/sproxy/issues/258)) ([8e0bccb](https://github.com/cocomhub/sproxy/commit/8e0bccba044cbbb7d21d501a261f7ddda8cdd5b2))
* **server:** 跨节点 listener 在瞬时 Accept 错误后不再静默死亡 ([#251](https://github.com/cocomhub/sproxy/issues/251)) ([7687e6b](https://github.com/cocomhub/sproxy/commit/7687e6beed780c8de59a7e7bdc2cb584afb384d8))
* **test:** master 合并后首跑补救（隔离连接池/Share Expired 判定/TLS 最低版本语义）+ 新增并发注册门禁 R18 + CHANGELOG 全类型可见 ([#273](https://github.com/cocomhub/sproxy/issues/273)) ([89f83b7](https://github.com/cocomhub/sproxy/commit/89f83b70810cc930d9700e9892d7d341ec13efdd))


### Changed

* **agents:** 修复 AGENTS.md 遗留问题（编号错位/必检项过时/changelog 表述）+ 扩展 R9/R12 文档门禁 ([210fb60](https://github.com/cocomhub/sproxy/commit/210fb60efacdac7ffa791f9825b971f6d27faeee))
* **agents:** 推送规则放宽为 https/SSH 双通道（本机 SSH 已验证可用） ([5f06f1e](https://github.com/cocomhub/sproxy/commit/5f06f1e423ce2510c2fd12e7b93fda54e22f7b62))
* **agents:** 移除全部过时技术债清单（已逐条核实）+ fix(client): TunnelDo 失败且 mux 已终止时立即清缓存 ([395144f](https://github.com/cocomhub/sproxy/commit/395144ffee73095fdc43e319f3987f421a30cdc4))
* **baseline:** 开源库基线标准化——GoReleaser CI 修复 + 死代码清理 + 测试工具归位 + 文档收口 ([#249](https://github.com/cocomhub/sproxy/issues/249)) ([0a1d2f5](https://github.com/cocomhub/sproxy/commit/0a1d2f597659ab4bf8ebec8236b0379efbd15a09))
* **ci:** 修复 make notest 空转假门禁（两处缺陷）+ 补 3 处缺失测试 ([#271](https://github.com/cocomhub/sproxy/issues/271)) ([a8dcb0d](https://github.com/cocomhub/sproxy/commit/a8dcb0d4c8c92f859bf4aa2c1672d1f85ea8dea8))
* **cleanup:** 非测试 TODO 审计收敛（13 处，零行为变更） ([#260](https://github.com/cocomhub/sproxy/issues/260)) ([d8494c8](https://github.com/cocomhub/sproxy/commit/d8494c8ee782b42d7c3f4adea1da9fc8b7020069))
* **client:** 拆分 1896 行的 client.go 为 6 个同包文件（D3 第 2 处，零 API 变更） ([#267](https://github.com/cocomhub/sproxy/issues/267)) ([e5894b9](https://github.com/cocomhub/sproxy/commit/e5894b9340c9f94aaf6a79d00eb8e0d5b49b5abc))
* **cloud:** 拆分 2328 行的 manager.go 为 6 个同包文件（D3 第 1 处，零 API 变更） ([#266](https://github.com/cocomhub/sproxy/issues/266)) ([9ac5474](https://github.com/cocomhub/sproxy/commit/9ac547402daa0f5a9d9f049fc0e3b3378b432e74))
* **flake:** 测试固定等待再条件化（161→136）+ 收尾文档 ([#270](https://github.com/cocomhub/sproxy/issues/270)) ([0cabfae](https://github.com/cocomhub/sproxy/commit/0cabfae91c6f66cb6e79c4c77a5f8f4dc0ffb47e))
* **gates:** 覆盖率门禁去 bc（Windows 静默 PASS）+ 死代码失败门禁 + R11 去 git 依赖 ([#262](https://github.com/cocomhub/sproxy/issues/262)) ([445ddbd](https://github.com/cocomhub/sproxy/commit/445ddbda12f8290af02977d35969b16a0ed354df))
* **p2p:** 手工 SDP 信令下沉 pkg/tunnel/p2p（cmd 薄层 D1-c） ([#265](https://github.com/cocomhub/sproxy/issues/265)) ([291831b](https://github.com/cocomhub/sproxy/commit/291831babac230e0afe6a8242b564be8a3a138fc))
* **release:** CHANGELOG 改由 release-please 单一事实源（废止逐 commit 手改）+ 门禁 R12 ([#254](https://github.com/cocomhub/sproxy/issues/254)) ([0722ad4](https://github.com/cocomhub/sproxy/commit/0722ad45ce1513a03dc75e8426f8c9b11a17d08e))
* **release:** commit-msg 强制 scope 钩子 + release-please 机制文档 + 门禁钉 ([#280](https://github.com/cocomhub/sproxy/issues/280)) ([adf23eb](https://github.com/cocomhub/sproxy/commit/adf23eb2d2d28177d1181af23a23251958fa554a))
* **release:** 发布机制标准化——release-please 接入 + CHANGELOG 单源 + 嵌套模块 tag 脚本 ([#250](https://github.com/cocomhub/sproxy/issues/250)) ([8bd14d2](https://github.com/cocomhub/sproxy/commit/8bd14d2977f22bebde9c71d8da4688906a93e0d5))
* **release:** 固化发布流程踩坑 + R12 守 RELEASING.md ([#256](https://github.com/cocomhub/sproxy/issues/256)) ([bca7705](https://github.com/cocomhub/sproxy/commit/bca7705b92975660ba904f1e9edecf91465fbe4e))
* **repo:** 补齐 CONTRIBUTING/SECURITY 并清除 auth_token 术语残留与零引用导出 ([#264](https://github.com/cocomhub/sproxy/issues/264)) ([5f3b793](https://github.com/cocomhub/sproxy/commit/5f3b793bc3c5a5bb3237b9eaa12e02c9590a25f7))
* **server:** 拆分 1492 行的 config.go 为 4 个同包文件（D3 第 4 处/收官，零 API 变更） ([#269](https://github.com/cocomhub/sproxy/issues/269)) ([f729ab6](https://github.com/cocomhub/sproxy/commit/f729ab60dd04b3365269cac3bb95595e2188336c))
* **server:** 拆分 1547 行的 handlers.go 为 5 个同包文件（D3 第 3 处，零 API 变更） ([#268](https://github.com/cocomhub/sproxy/issues/268)) ([442336f](https://github.com/cocomhub/sproxy/commit/442336f01c3c46137886094961a6b35a20d856a7))
* **tests,docs:** 固定等待棘轮门禁 + WaitFor 助手 + sclient 全局选项文档补全 ([#263](https://github.com/cocomhub/sproxy/issues/263)) ([471b558](https://github.com/cocomhub/sproxy/commit/471b558e16bd4abc85938ad1b63a6bfb977ca345))
* **test:** 分组测试超时统一放宽到 60s（-race 低性能环境） ([#253](https://github.com/cocomhub/sproxy/issues/253)) ([8d05ebc](https://github.com/cocomhub/sproxy/commit/8d05ebcce47c8f41995474dae37d62ac3b9297c1))
* **test:** 消除固定等待并以条件等待/并行化治理 flake（136→38 处，e2e -race 墙钟 174s→58s，单元套件降至 42s） ([13c2852](https://github.com/cocomhub/sproxy/commit/13c2852a2961199183ae2fbba6c8f4ebd54b66c7))
* **docs:** 全量刷新 md 反映最新现状（移除过期路由/配置/传输实现）+ 扩展文档漂移门禁 R9 + fix(build): bench 补 prepare 依赖 ([bb422a9](https://github.com/cocomhub/sproxy/commit/bb422a9e171e3add7de375a93adf7195ae64723d))

## [0.11.0] - 2026-09-14

跨节点访问面与文件服务域收口：跨节点只读/写访问面、remote 传输、`pkg/files` 域操作
API、WebRTC 直连与 mesh 可观测性。

### Added

- 跨节点卷访问：`remote` 传输原语 + B 侧只读 listener，A 侧客户端与 `sync.FS` 实现
  （`remote://` 目标）。
- 跨节点写面：B 侧写 listener（`remote_write` 配置）与写 handler（授权 + 直调域 API），
  A 侧 4 个写方法与 `volwrite` 服务名。
- 卷 ACL 增加 `scope` 轴（`read|write|rw`，缺省 `read`）与 `AuthorizeMeshWrite`；
  新增 `GET /api/mesh/acl` 跨节点授权只读视图（仅 owner 自身）。
- mesh 任务载体可见性：同步任务对外字段新增 `kind`/`transport`/`carriers`，
  新增 `GET /api/mesh/status` 与 `sclient mesh status --server`。
- WebRTC 直连：实例级 ICE 配置（`ICEOptions`）、远端 hub 拨号器（`remote.Dialer`）+
  可选回落选路、A 侧 mesh 客户端配置段（hub 可为远端）与启动期校验。
- 进程内 mesh node 角色（消除 B 侧独立 sidecar 进程）。
- 跨节点带标签 Prometheus 指标（载体 / 回落 / 写面拒绝）。
- 文件服务（`pkg/files`）域操作 API：`List/Search/StatPath/OpenPath`、`WriteFile`、
  `MakeDir/RemoveDir`、`RenameFile/DeleteFile`，批量族在域方法之上循环；新增 Option
  构造入口（唯一必需项编译期保证 + 最小默认能力 + 按需注入接口）。
- `HTTPError.Reason` 原因码与域级测试覆盖、校验和计算收敛为单一事实源。

### Changed

- `pkg/sync` 的 `HTTPTransport` 迁出（网络实现归位），载体模型 `Kind` 一次定清；
  `syncmgr`、`downloader`、`cloud` 提升为顶级包，`pkg/files` 接缝完成全功能迁移。
- 路径安全校验抽为顶级包 `pathguard`；校验和台账、容量核算、卷集合装配分别抽为
  `pkg/checksum`、`pkg/storage` 子包、`pkg/volume` 子包。
- 装配层迁移到 Option 构造，删除 `Deps`/`NewService` 兼容层；`internal/slogutil`
  统一 nil logger 归一化；`storage.Root.AtomicRename` 收敛原 `atomicRenameRoot`。
- **写路径并发语义**：单次上传 / 跨卷 move / 版本 restore / 版本 delete / 分块 init 与
  complete 共用 `<owner>\x00<rel>` 文件级锁，同 rel 并发**非阻塞 409（fail-closed）**，
  客户端应重试；批量删除 / 批量重命名不受该锁影响（逐条继续处理、幂等成功）。

### Fixed

- QUIC 传输：TLS 校验可用性 + `Accept` 死锁 / context / 流控修复。
- mux：帧负载上限收敛（接收窗口 65536 > 帧长上限 65535 导致的静默截断），编码不再
  静默截断。
- xfer：`Send` 改为全或无——短写写足，写错误即关闭连接（issue #215）。
- 版本 ID 生成 int64 溢出修复，`created_at` 毫秒语义还原。
- 多卷：跨卷版本可见性 + 写路径文件锁延伸。
- 同步任务列表投影漏 `kind`/`transport`/`carriers`，导致 Web UI 载体徽标在真实数据下
  永不显示。
- mDNS 测试收敛到单播回环地址，不再触发 Windows 防火墙弹窗（生产路径不变）。

### Security

- 跨节点只读/写面采用白名单路由 + 受限 context 委派 + 操作审计；修复版本存储迁移
  过程中引入的一条授权控制旁路。

## [0.10.0] - 2026-09-09

存储规模化与身份体系：多卷存储全链路、分层配额、凭据安全存储、认证插件化与 TOTP。

### Added

- 多卷存储：卷配置模型（`volumes`/`placement` 配置键）与卷 ACL 域包、卷集合多根 +
  每卷容量池 + reconcile 双目标、upload 卷路由 + 读路径跨卷定位 + reconcile 逐卷校准、
  特征桶跟随 + 默认卷 ACL 门禁、`GET /api/volumes` 与跨卷 move。
- 多卷客户端表面：FileClient 卷上下文、`sclient volumes` / `--volume`、Web UI 卷 badge
  与容量仪表。
- 分层配额封顶 `bucket_limits`，覆盖所有写路径并完成端到端验证。
- 凭据存储接口化：`CredentialStorer`/`SecureStorer` 与 storer 注册表；
  `EncryptingStorer` + AESGCM/KMS 双实现 + master key 装配；Vault Transit 加密后端
  （`credential_store.backend` 分支 + AAD context）。
- 凭据管理：多 SecretKey 轮换（签名 v2）、`trust` 命令、AccessKey 标准化。
- 认证面插件化 + 账号角色模型 + 公开注册端点（简单 AK/SK 默认、首 admin 回环、
  宿主 Authenticator 注入）。
- TOTP 插件：`force_totp` 注册分支 + 动态码登录 + session SK + `trust login`；
  Web 注册/登录页与客户端 JS QR。
- 操作审计日志 Web UI 查看面板。
- OpenTelemetry 装配：tracing 重命名上移 + autoexport + OTLP exporter。
- rate limiter 热更新（`UpdateConfig` 接线 `PUT /api/config`）。

### Fixed

- rate limiter 测试 `do` helper 去重。

## [0.9.0] - 2026-09-02

mesh 组网、文件同步引擎与多租户，并包含一项**破坏性**认证重构。

### Added

- mesh 数据面加固（hub/p2p/relay）；hub 状态持久化（节点/路由/信令重启不失忆）；
  TURN 凭证注入 WebRTC `ICEServers` + TURN REST 短期凭证（coturn 标准，REST 优先、
  静态回落）。
- 去中心化发现与协议通达：mDNS 局域网发现、DHT 接线（`ext/kad` → `hub.DHTRegistry`）、
  SOCKS5 代理出口、UDP 隧道（mux `FrameDatagram`）、hub 裸 TCP 中继、证书身份 +
  对端公钥指纹 pinning（防 MITM）、hub 联邦（节点表同步 + 跨 hub 链式中继）。
- 虚拟 IP / 子网分配（hub 分配 + 出口 NAT + mesh 路由 + CLI + E2E）。
- 文件同步：`pkg/sync` 引擎核心（FS 抽象 / LocalFS / 差异 / 冲突 / 并发编排）、
  HTTPTransport 传输层、服务端 `SyncManager` 任务生命周期、`sclient sync push/pull`、
  Web UI `sync_task` 频道；瞬时网络错误指数退避自动重试（`retrying` 状态）。
- `xfer` tcp+tls 传输 + TLS listener 服务端接线 + sclient 客户端装配 + e2e；
  mesh 服务解析 round-robin（同名多副本均匀分布、失败跳过）。
- `sclient mesh node` 常驻组网；sclient 前端库 + Web UI 迁移；传输管理器
  （数据层 / 下载管线 / 上传真实暂停）。
- 操作审计日志；version/meta/buildinfo 命令收拢；tracing W3C `traceparent` 可观测性
  与配置多环境。
- 多租户存储布局重构：任务级 owner 隔离、租户桶布局、配额池（移除旧 `uploads_dir`）。

### Changed

- **破坏性**：认证改为 access-key 驱动（SproxySig 请求签名 + 隧道 AK/HMAC + hub 准入），
  旧的单一 `auth_token` 模型及相关配置不再兼容。

### Fixed

- 上传断点续传可靠性 + Web UI 渲染重构；隧道断流修复。
- TURN REST 日志凭据脱敏（`Redacted` + 移除 userinfo）。
- syncmgr 测试统一确定性 `started` 信号，消除 flake。

### Security

- 长时身份密钥 + 对端公钥指纹校验，缓解中间人攻击；操作审计日志落地。

## [0.8.0] - 2026-08-21

云端离线下载任务组、续传可靠性与用量账本修正。

### Added

- 云端离线下载任务组：`CloudTask` 增加 `group_id`，组持久化到 `.__downloads__/groups/`，
  重启后自动恢复（含孤儿任务重建最小组）。
- 响应体读取空闲超时 `cloud_download_idle_timeout`（默认 1m），远端停流不再永久挂起。
- 全量下载也写入 `.partial` 文件：任意中断（网络 / 超时 / 进程重启）后均可 Range 续传。
- 排队中的下载任务可取消（`cancelFuncs` 在等信号量前注册），`Close()` 不再因排队任务卡死。
- 任务恢复支持 `cancelled` 状态；`force=false` 真正走 Range 续传。
- Web UI 云端下载新增“创建组”按钮，任务 / 组列表统一 3s 轮询。
- 配置键 `cloud_download_timeout` / `cloud_max_retries` / `cloud_retry_delay` 从 `Config`
  接线到 `CloudDownloadManager`（此前未生效），默认值：30m / 10 次 / 10s。
- 任务 / 组列表分页：`offset`/`limit`（CreatedAt 降序 + ID tie-break），API 返回
  `{tasks, total}`；SDK 新增 `WithTotal` 变体，CLI `list` 增加 `--offset`/`--limit`。
- 云归档加固：三处归档（单任务 / 批量 / 组）`O_EXCL` 防覆盖（同名 409），新增
  `cloud_archive_max_bytes` 总量限制，打包前 `TryReserve` 配额预占、打包后按实际大小对账。
- cancelled 语义统一为失败：batch/group 链与 CLI `wait` 均把取消计入失败并等所有任务
  终态后整体报错；`submitTasks`/`submitGroup` 幂等（提交阶段崩溃恢复不重复提交）。
- CLI 易用性：`list` 展示 ETag/GroupID 字段，`download`/`download-archive`/组 `download`
  增加 `--output-dir`，`delete`/`delete-group` 增加 `--yes` 确认，task/group cancel 404
  幂等统一，`--timeout 0` 表示不限时。
- Web UI：任务清理失败不再静默（toast 提示），链式下载防重入 + 组失败保留供 resume，
  `validateEntries` 改 Map 防原型键误判，host 含空格 / 非法字符的 URL 双端一致拒绝。
- 外部库客户端增强：云下载、分块上传与批量 CLI 操作。

### Fixed

- 下载卡住：默认单次尝试超时 + 空闲超时兜底，信号量不再被挂死任务占满。
- 重试语义：超时 / 网络 / 5xx 自动重试（续传），4xx / SSRF 等确定性失败不重试；
  用户取消不重试且状态不被 `failTask` 覆盖。
- 存储账本：以 `ReservedSize` 为唯一权威，完成 / 取消 / 删除 / 清理按实际预留释放并归零，
  消除每个任务约 1 GiB 的占位泄漏；重启后按磁盘扫描结果重算，避免多退 / 少退。
- 失败任务保留 `.partial` 供续传（此前 `failTask` 用 `RemoveAll` 连同部分文件一起删除）。
- 组归档改为按子任务目录收集已完成文件（此前读不存在的 `.__cloud__/<groupID>/` 恒报错），
  `archive_file` 落库到真实组对象。
- 组状态机修正（completed/partial/failed/cancelled/pending/downloading），`CancelGroup`
  不再强制把含已完成任务的组改为 cancelled。
- 任务删除竞态：删除后完成的下载不再触碰存储 / checksum / 状态。
- pkg/server 大规模代码审查修复。

## [0.7.0] - 2026-08-02

Web UI / CLI / SDK 能力扩展、链式工作流与传输安全强化。

### Added

- Web UI：文件分享、版本管理（查看 / 恢复 / 删除）、目录打包下载、运行时存储限制调整、
  小文件简单上传、文件预览。
- 分享管理（后端 API + CLI + Web UI）；服务器监控与配置管理；Hub 中继管理面板 +
  `relay` 子命令；`cloud-download list/cancel` + `stat`/`version` JSON 输出。
- sclient 抽象层重构：IOStreams / Service 接口 / Factory / State，全部子命令迁移到工厂
  函数模式，移除全局变量依赖。
- 云端下载：批量下载（服务端 + sclient + Web UI）、存储集成（统计字段 / 配置端点 /
  周期扫描 / 批量持久化）。
- 云下载归档工作流（SDK 封装 + 快捷归档 + 一键链式操作）；SDK 完整性
  （Hub/StorageConfig 方法、`ErrNotFound` 哨兵）；链式工作流 API（KVStore /
  ChainRunner / CloudDownloadChain + mtime 全链路保留）。
- TLS 默认启用 + 自签证书自动生成，客户端默认 HTTPS，无认证启动时告警。
- 证书管理重构 + ACME 自动证书 + mTLS 客户端证书 + DNSPod 插件。
- Kademlia DHT 节点发现（`ext/kad` 插件）；WebRTC xfer 适配器与注册。
- mux 异步重传队列 + 加密流读缓冲。

### Changed

- `handlers.go` 按领域拆分为多个 handler 文件。
- 性能：SHA-256 hash pool + AES cipher block cache 优化。

### Fixed

- Web UI：CSP 阻止所有 inline event handler 导致按钮无法点击；统计弹窗无效 CSS。
- 分块上传客户端未使用服务端返回的 adjusted `chunk_size`。
- 续传检测不支持 Tunnel 模式。
- sclient 缺失 `auth_token` 认证支持，`config.go` 中文乱码。

### Security

- 密码学强化：ECDH PFS、AAD 绑定、重放保护、`tunnel_key` 拒绝明文。

## [0.6.0] - 2026-07-01

工程化基座（测试 / 覆盖率 / 基准 / CI / 多 module）与云端下载 v1。

### Added

- 多 module workspace：`cmd/sproxy`、`cmd/sclient` 拆分为独立 `go.mod`，由 `go.work` 管理。
- 覆盖率门禁（CI，阈值 70%）、基准基线系统（本地 10 条记录 + CI artifact + trend）、
  统一覆盖率 / 耗时趋势报告、增强版 linter（revive/gocritic/gosec/whitespace/goimports/
  paralleltest/thelper/reassign）、pre-commit hook（vet/gofmt/loopback）。
- 测试工具集：`pkg/testutil` 及 `mockdht`/`mockxfer`/`mockserver` 子包；
  `ChecksumStoreIface`/`UploadStoreIface` 接口抽象。
- Web UI Playwright 端到端测试（独立 `go.mod`）。
- 云端下载 v1：`downloader` 包 + `CloudDownloadManager` + handlers、`sclient
  cloud-download` 命令、Web UI 管理页、执行器接线 + URL 去重 + 清理校验、重启恢复
  进行中任务、Prometheus 指标、SSRF 深度防护（扩展 blocklist）。
- 存储管理：`StorageManager` + `max_storage_bytes` 配置。
- `plugin` 包从 `pkg/tunnel/plugin` 提升为顶层 `pkg/plugin`。

### Changed

- SonarQube 全量治理：认知复杂度（S3776）、参数过多（S107）、路径注入（S2083）、
  SSRF（S5144）等问题修复；Web UI JS 拆分为多文件并完成 `var` → `let/const` 转换。
- Makefile 三段式标准化 + CI 流水线补齐；viper 抽象为 Provider 接口（cmd 层不再直接
  依赖 viper）；mux `Stream` 接口抽象消除通道竞态；sclient 全部 `os.Exit(1)` 改为
  `RunE` 错误返回。

### Fixed

- mux `acceptCh` 满时回发 `FrameReject` 而非静默丢弃，防止 `Read` 永久阻塞。
- `ListenAndServe` 失败时信号处理 goroutine 泄漏。
- `joinSafePath` 校验失败时记录 warn 日志；`bodyToString` base64 编码二进制响应体。
- WS `Send` 数据竞争与 `Close` 死锁。
- `captureRootCmdArgs` 导致 sclient 3 个测试失败。

### Security

- 所有 `filepath.Join` 替换为 `safePath`，防止路径注入；SSRF 路径校验 + QUIC TLS
  证书验证；路径安全校验改为 fail-close。

## [0.5.0] - 2026-06-13

隧道 v2：可插拔分层传输（xfer / mux / tunnel / hub）与传输插件化。

### Added

- `xfer` 传输抽象层（`Conn{Send/Receive/Close}`）+ 内置 TCP 实现 + `xfertest` 跨传输
  通用测试套件。
- `mux` 多路复用层（帧协议 / 虚拟流 / 心跳 / 流控 / 重传）+ 基于 mux 的
  `Tunnel.Do/Serve`（AES-256-GCM）。
- hub 星型中继路由表 + `sclient relay` 命令 + FileClient `WithXfer`（可插拔传输）。
- WebSocket 传输子模块（`xfer/ext/ws`，独立 go module）并设为默认传输层。
- TCP 直连 / QUIC / WebRTC（骨架）/ gRPC（骨架）传输子模块；DHT 节点发现；
  无 Hub 直连 P2P；Tracing。
- 中继实战化：自动重连 + 鉴权 + Hub 管理 API；流控 + 重传 + 大文件优化；
  Hub Prometheus 指标 + 诊断命令；mTLS 支持。
- `plugin.Registry[T]` 通用注册框架；`/api/relay` 暴露 mux 指标。

### Changed

- HTTP/TCP 传输移入 `xfer/internal/`，WS/QUIC 抽为 `ext/` 独立模块；
  `hub.DHT` / `tracing.Tracer` 抽象化（memory DHT / slog tracer 为内置实现）。

### Fixed

- mux 数据竞争（handleFrame 锁内 send、atomic lastPong、缓存 Context）。
- `bufferedResponseWriter` 数据竞争；wsConn `Send` 数据竞争与 `Close` sendLoop 死锁。

## [0.4.0] - 2026-06-06

安全加固与 P5 功能（版本管理 / 分享 / 监控 / 多用户 / 归档）。

### Added

- 文件版本管理（save/list/restore/delete）。
- 文件分享链接（`POST /api/share` + `GET /s/{token}`）。
- 统计监控（`GET /api/stats` + Web UI 监控面板）与 Prometheus `GET /metrics`。
- 多用户权限系统（API Key + 权限分配）。
- 文件归档下载（tar.gz 流式打包）。
- Web UI：前端分页、批量操作（checkbox + 批量删除 / 重命名）、隧道模式流式下载。
- CORS 配置项；`UploadStore` goroutine 健康检查；运维与发布自动化。

### Changed

- 日志字段名统一为英文 snake_case；`shortHash` 抽取到 `internal/shortid`。
- 服务端 List 分页硬上限（默认 1000）。

### Fixed

- 自动生成的隧道密钥输出到 stderr，不再污染 stdout。

### Security

- AuthToken 常量时间比较；Web UI 静态文件路由添加 CSP 响应头。

## [0.3.0] - 2026-06-04

Phase 1–4：代码质量与覆盖率、搜索 / 分页 / CI / Docker、批量操作 / 压缩 / 限流 /
模糊测试 / 排序、发布自动化 / 基准测试 / 搜索 UI / 隧道优化 / e2e / TLS 自签。

### Added

- Phase 1（代码质量与覆盖）：
  - 测试覆盖率达标：pkg/server 71.6%、pkg/client 60.2%、pkg/tunnel 83.3%
  - 新增 `internal/size` 测试、`cmd/sproxy` 测试、`cmd/sclient` 测试
  - Web UI 新增重命名按钮（调用 POST /rename）
- Phase 2（搜索/分页/CI/Docker）：
  - 文件搜索 API：`GET /api/files/search?q=keyword`（递归 WalkDir + 不区分大小写）
  - 文件列表分页：`GET /api/files?offset=N&limit=M`，响应含 total/offset/limit
  - GitHub Actions CI：lint + test（ubuntu/windows）+ 交叉编译
  - Dockerfile：多阶段构建（golang:1.26-alpine → alpine:3.21），非 root 用户
- Phase 3（批量操作/压缩/限流/模糊测试/排序）：
  - 批量删除 API：`POST /api/batch/delete`，continue-on-error 模式
  - 批量重命名 API：`POST /api/batch/rename`，continue-on-error 模式
  - 传输压缩：GzipMiddleware 透明 gzip 压缩 JSON 响应
  - 速率限制全覆盖：apiHandler 链统一应用 RateLimiter
  - ValidateFilePath 模糊测试：5s 无崩溃，84 个 interesting 输入
  - 文件列表排序：`?sort=name|size|time&order=asc|desc`
- Phase 4（发布自动化/基准测试/搜索UI/隧道优化/e2e/TLS）：
  - goreleaser 发布自动化：5 平台交叉编译 + archive 打包 + changelog
  - pkg/server 基准测试：upload 84MB/s、download 222MB/s、并发/分块
  - pkg/client 基准测试：upload 74MB/s、download 97MB/s、分块/List
  - Web UI 文件搜索：搜索栏 + 清除按钮 + 隧道/非隧道双模式
  - 隧道流性能优化：可配置 chunk 大小 + sync.Pool 减少分配
  - 端到端冒烟测试：test/e2e_test.go，启动子进程跑完整操作流程
  - TLS 自签证书自动生成：ECDSA P-256、10年有效期、含 SAN
- 新增 `internal/size` 包统一管理大小常量（client/server 共享引用），传输上限改为硬限制以消除误配导致的 413。

### Changed

- 配置新增 `tls.auto_tls` 字段：证书缺失时自动生成自签证书
- 服务端中间件链重构：localMux → GzipMiddleware → apiHandler → RateLimiter（可选）
- 文件列表 API 响应扩展：新增 `total`/`offset`/`limit` 字段（向后兼容）
- tunnel 流式加解密支持可配置 chunk 大小

### Fixed

- `context.TODO()` 替换为 `context.Background()`
- `sync.Map uploadCache` 从包级变量迁移为 FileClient 结构体字段
- `json.Encode` 和 `os.MkdirAll` 错误被忽略的问题
- 服务端 API 路由未受速率限制保护的问题
- 分块上传 `uploadComplete` 缺 `MkdirAll` 导致子目录上传失败；Go 1.26 `mime/multipart`
  截断子目录路径（新增 `X-File-Path` 头）；分块下载回退路径 `X-Chunk-Checksum` 头设置顺序错误；
  分块大小协商预留 multipart 开销避免 413。
- sclient `delete` 默认通过远端 stat 获取 checksum（新增 `--check-local`）；`list` 空目录分支遗漏。

## [0.2.0] - 2026-06-02

文件重命名 / 元信息端点、标准 Range 下载、文档体系与 15 项缺陷修复。

### Added

- 新增 `POST /rename` 端点：服务端文件重命名 / 移动，要求 `X-File-Checksum` 头与 delete 对称。
- 新增 `HEAD /api/files/stat` 端点：通过响应头返回单文件 size / checksum / mtime。
- sclient 新增 `mv` 子命令（先 Stat 取 checksum 再 Rename）。
- sclient 新增 `stat` 子命令。
- `GET /download` 支持标准 HTTP `Range` header（206 + `Content-Range`），通过
  `http.ServeContent` 实现，向下兼容旧客户端的全量下载。
- 配置项 `server_timeouts.shutdown`：graceful shutdown 超时（默认 30s）。
- 新增 `docs/` 目录：
  - `docs/api.md`：完整 HTTP API 参考
  - `docs/tunnel.md`：加密隧道协议规范
  - `docs/config.md`：配置字段表 + 优先级 + SIGHUP 范围
  - `docs/cli.md`：sclient 全部子命令参考
- `MaxMetadataBytes` 与 `ErrMetadataTooLarge` 导出，便于第三方实现兼容。

### Changed

- `server.RegisterRoutes` 改为返回 `*Handlers`，新增 `Close()` 用于优雅关停。
  `cmd/sproxy/root.go` 在 `defer` 中调用 `h.Close()`，确保 `UploadStore` 后台
  goroutine 不在进程内重启场景下泄漏。
- shutdown 流程改用 `context.WithTimeout(cfg.ServerTimeouts.Shutdown)`，
  且 `os.Exit(1)` 被替换为 `slog.Error + return`，让 defer 链路完整执行。
- `Config.Validate` 通过 `tunnel.ParseKey` 同时校验 `tunnel_key` 的长度与 hex 格式，
  错误消息更明确。
- `/download` 改用 `http.ServeContent`，不再嗅探覆盖 `Content-Type`。
- `chunk_checksum` 现为 `POST /upload/chunk` 必填字段（要求 64 位 hex）。
- `ChunkedUploadSession` 持久化时先快照 slice 再 marshal，消除与 `MarkChunkReceived` 之间的 data race。
- sclient `resolveRemotePath` 改为返回 `(string, error)`，包含 `..` 的相对路径在客户端就被拒绝。
- `config.example.yaml` 补全 `max_upload_bytes`、`server_timeouts.shutdown` 等字段的注释。

### Fixed

- **CRITICAL**：`tunnel.decodeMetadataFrame` 加入 1 MiB 长度上限，避免恶意客户端通过
  伪造 `metaLen = MaxUint32` 触发 4 GiB 内存分配（远程 OOM 拒绝服务）。
- **HIGH**：`UploadStore` 的 `persistLoop` / `cleanupLoop` goroutine 现在在进程退出
  / Handlers.Close() 时被显式停止，且 `Stop()` 通过 `sync.Once` 实现幂等。
- **HIGH**：`pkg/client.ChunkedDownload` 抽出 `tryDownloadChunk` 辅助函数，
  消除重试循环中 `defer resp.Body.Close()` 累积与双 close 风险。
- 上传 handler 不再对同一 `*os.File` 双 close（删除多余 `defer tempFile.Close()`）。
- `tunnel.dispatchLocal` 使用 `defer + recover()` 兜底，handler panic 时仍能关闭
  `metaReady` channel，避免响应组装 goroutine 永久阻塞。
- `uploadComplete` 合并分块循环改为调用 `mergeOneChunk` 辅助函数，每个 chunk 文件由
  `defer chunkFile.Close()` 落到函数边界，杜绝句柄漏关。
- `client.doRequest` 在 `(resp != nil, err != nil)` 同时返回的非典型场景下兜底关闭
  `resp.Body`，避免连接泄漏。
- `ChecksumStore.saveLocked` 失败时 `defer os.Remove(tmpPath)` 清理 `.tmp` 残留；
  启动时一次性清扫历史残留。
- `tunnel.streamRecorder.Header()` 现在加锁返回，消除潜在的 map 并发读写。

### Security

- 隧道 metadata 帧长度上限防止远程 OOM 拒绝服务。
- `tunnel_key` 严格 hex 校验避免误用非法字符导致运行时密钥解码失败。

## [0.1.0] - 2026-06-01

初始公开版。提供：

- 文件上传 / 下载 / 删除 / list / mkdir / rmdir / 分块上传 / 分块下载 API
- AES-256-GCM 加密隧道（`POST /tunnel`）
- 嵌入式 Web UI（`/ui/`）
- sclient 配套客户端（cobra + viper + XDG）

[Unreleased]: https://github.com/cocomhub/sproxy/compare/v0.11.0...HEAD
[0.11.0]: https://github.com/cocomhub/sproxy/compare/v0.10.0...v0.11.0
[0.10.0]: https://github.com/cocomhub/sproxy/compare/v0.9.0...v0.10.0
[0.9.0]: https://github.com/cocomhub/sproxy/compare/v0.8.0...v0.9.0
[0.8.0]: https://github.com/cocomhub/sproxy/compare/v0.7.0...v0.8.0
[0.7.0]: https://github.com/cocomhub/sproxy/compare/v0.6.0...v0.7.0
[0.6.0]: https://github.com/cocomhub/sproxy/compare/v0.5.0...v0.6.0
[0.5.0]: https://github.com/cocomhub/sproxy/compare/v0.4.0...v0.5.0
[0.4.0]: https://github.com/cocomhub/sproxy/compare/v0.3.0...v0.4.0
[0.3.0]: https://github.com/cocomhub/sproxy/compare/v0.2.0...v0.3.0
[0.2.0]: https://github.com/cocomhub/sproxy/compare/v0.1.0...v0.2.0
[0.1.0]: https://github.com/cocomhub/sproxy/releases/tag/v0.1.0

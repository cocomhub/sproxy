// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// v2 语言切换：壳层/导航/控制台分区等「静态 chrome」的中英词条。
// 动态数据（文件名、任务状态、服务端错误）保持服务端原文，不在此翻译。
'use strict';

(function () {
  var KEY = 'sproxy_v2_lang';
  var DICT = {
    zh: {
      files: '文件', transfer: '传输', trash: '回收站', console: '控制台',
      density: '密度', cmdk: '⌘K', settings: '设置', legacy: '旧版',
      'group.workspace': '工作区', 'group.system': '系统', 'group.ops': '运维', 'system': '系统',
      search: '搜索文件名（/ 聚焦）', searchBtn: '搜索', clear: '清除',
      upload: '上传', mkdir: '新建目录', deleteSel: '删除所选', renameSel: '重命名所选',
      archiveSel: '打包下载', refresh: '刷新', volRefresh: '清缓存',
      'cs.overview': '概览', 'cs.tasks': '云端任务', 'cs.issues': '待处理事项',
      'cs.audit': '审计', 'cs.config': '配置', 'cs.notify': '通知', 'cs.verify': '巡检',
      'cs.access': '接入', 'cs.volumes': '卷', 'cs.mesh': 'Mesh', 'cs.hub': 'Hub', 'cs.shares': '分享链接',
      'cs.cache': '缓存池',
      'cs.sections': '分区', 'cs.grouped': '按功能分组',
      'refresh': '刷新',
      'cp.new': '新建缓存池',
      'cp.optCache': 'cache（缓存）',
      'cp.optNoCache': 'nocache（不缓存）',
      'cp.create': '创建',
      'cp.cancel': '取消',
      'cp.close': '关闭',
      'cp.vol': '卷',
      'cp.state': '状态',
      'cp.all': '全部',
      'cp.optClean': 'clean（已与远端一致）',
      'cp.optAwaiting': 'awaiting_upload（待上传）',
      'cp.optUnverified': 'unverified（待核对）',
      'cp.prefix': '路径前缀',
      'cp.sort': '排序',
      'cp.sortVolPath': '卷 + 路径',
      'cp.sortLru': '最久未访问在前',
      'cp.sortSize': '最大在前',
      'cp.sortState': '待处置在前',
      'cp.query': '查询',
      'cp.path': '路径',
      'cp.size': '大小',
      'cp.access': '最近访问',
      'cp.prev': '上一页',
      'cp.next': '下一页',
      'cp.closeSnippet': '关闭片段',
      'cp.offset': 'offset（字节）',
      'cp.read': '读取',
      'cp.prevChunk': '上一段',
      'cp.nextChunk': '下一段',
      'cp.delEntry': '删除该条目',
      'cp.physVol': '物理卷',
      'cp.origFile': '原始文件',
      'cp.coverage': '缓存覆盖',
      'cp.entries': '条目',
      'cp.unresolved': '未解析',
      'cp.closeGrid': '关闭网格',
      'cp.minGap': '最小缺失段',
      'cp.any': '不限（含碎片）',
      'cp.sortCoverage': '覆盖率最低在前',
      'cp.sortFileSize': '文件最大在前',
      'cp.sortUnresolved': '未解析最多在前',
      'cp.disk': '盘',
      'cp.actions': '操作',
      'cp.usage': '用量',
      'cp.pool': '池',
      'cp.pending': '待补传',
      'cp.none': '没有缓存池',
      'cp.createNote': '新建的池立即生效（Open → Rebuild → 淘汰 worker），并写入 meta/cache-pools.ui.yaml；同名 YAML 声明优先。',
      'cp.createNote2': '盘路径不得与 storage_root 或卷根重叠。',
      'cp.fName': '池名', 'cp.fPath': '缓存目录（绝对路径）',
      'cp.fMax': '容量上限（MiB，0=按物理可用）', 'cp.fAction': '未命中默认动作',
      'cp.fMatch': '仅缓存匹配路径（RE2 子串，可空）',
      'cp.onlyMissing': '只看缺失（隐藏「已缓存区间」摘要）',
      'cp.gridNote': '每格 = 4 MiB 逻辑区间（超出上限时服务端自动放大并标注）；格内填充条 = 已缓存比例；悬停查看逻辑区间与物理落点，点击查看明细。',
      'csg.overview': '总览', 'csg.business': '业务', 'csg.storage': '存储', 'csg.identity': '身份',
      'csg.health': '健康', 'csg.network': '网络', 'csg.settings': '设置',
      'title.files': '文件', 'title.transfer': '传输', 'title.trash': '回收站', 'title.console': '控制台', 'title.system': '系统',
      'subtitle.files': '/ 全部卷', 'subtitle.transfer': '/ 云端任务与任务组',
      'subtitle.trash': '/ 可恢复已删除文件', 'subtitle.console': '/ 概览', 'subtitle.system': '/ 基础设施',
      'dlg.cancel': '取消', 'dlg.ok': '确定', 'dlg.close': '关闭', 'dlg.create': '创建', 'dlg.save': '保存', 'dlg.delete': '删除',
      'dlg.copy': '复制', 'dlg.copied': '已复制',
      'dlg.mkdir.title': '新建目录', 'dlg.mkdir.msg': '在当前目录下创建；名称不能包含 / \ : * ? " < > |',
      'dlg.rename.title': '重命名', 'dlg.rename.current': '当前：',
      'dlg.delSel.title': '删除所选？', 'dlg.delSel.msg': '文件会移入回收站（可恢复）；目录将直接删除并连同内容。',
      'dlg.delSel.hardMsg': '所选文件将被彻底删除（不可恢复）；目录将连同内容直接删除。',
      'toast.paused': '已暂停', 'toast.pausing': '暂停中…', 'toast.resume': '继续', 'toast.uploading': '上传中 ',
      'toast.uploaded': '已上传 ', 'toast.exists': '已存在，跳过 ',
      'toast.replaced': '已覆盖旧版本 ', 'toast.dirCreated': '已创建目录 ', 'toast.dirExists': '目录已存在 ',
      'toast.renameNoop': '名称未变（无需重命名）', 'toast.deleteAbsent': '已不存在 ',
      'toast.uploadFailed': '上传失败：', 'toast.deleted': '已删除 ', 'toast.renamed': '已重命名',
      'toast.renameFailed': '重命名失败：', 'toast.mkdirFailed': '新建目录失败：',
      'toast.network': '网络错误',
      'dlg.delFile.title': '删除文件？', 'dlg.delDir.title': '删除目录？',
      'dlg.hardOnly.title': '该卷不支持回收站', 'dlg.hardOnly.ok': '彻底删除',
      'dlg.delFile.softMsg': '文件将移入回收站（可恢复）：',
      'dlg.delFile.hardMsg': '文件将从存储中彻底删除（不可恢复）：',
      'dlg.delDir.msg': '目录及其内容将被直接删除（不可恢复）：',
      'toast.batchRenameFailed': '批量重命名失败：', 'toast.batchDeleteFailed': '批量删除失败：'
    },
    en: {
      files: 'Files', transfer: 'Transfer', trash: 'Trash', console: 'Console',
      density: 'Density', cmdk: '⌘K', settings: 'Settings', legacy: 'Legacy',
      'group.workspace': 'Workspace', 'group.system': 'System', 'group.ops': 'Operations', 'system': 'System',
      search: 'Search files (/ to focus)', searchBtn: 'Search', clear: 'Clear',
      upload: 'Upload', mkdir: 'New folder', deleteSel: 'Delete selected', renameSel: 'Rename selected',
      archiveSel: 'Download archive', refresh: 'Refresh', volRefresh: 'Clear cache',
      'cs.overview': 'Overview', 'cs.tasks': 'Cloud tasks', 'cs.issues': 'Issues',
      'cs.audit': 'Audit', 'cs.config': 'Config', 'cs.notify': 'Notify', 'cs.verify': 'Verify',
      'cs.access': 'Access', 'cs.volumes': 'Volumes', 'cs.mesh': 'Mesh', 'cs.hub': 'Hub', 'cs.shares': 'Shared links',
      'cs.sections': 'Sections', 'cs.grouped': 'grouped by purpose',
      'cp.new': 'New cache pool',
      'cp.optCache': 'cache (store)',
      'cp.optNoCache': 'nocache (do not cache)',
      'cp.create': 'Create',
      'cp.cancel': 'Cancel',
      'cp.close': 'Close',
      'cp.vol': 'Volume',
      'cp.state': 'Status',
      'cp.all': 'All',
      'cp.optClean': 'clean (matches remote)',
      'cp.optAwaiting': 'awaiting_upload (pending upload)',
      'cp.optUnverified': 'unverified (needs check)',
      'cp.prefix': 'Path prefix',
      'cp.sort': 'Sort',
      'cp.sortVolPath': 'Volume + path',
      'cp.sortLru': 'Least recently accessed first',
      'cp.sortSize': 'Largest first',
      'cp.sortState': 'Needs action first',
      'cp.query': 'Query',
      'cp.path': 'Path',
      'cp.size': 'Size',
      'cp.access': 'Last access',
      'cp.prev': 'Prev',
      'cp.next': 'Next',
      'cp.closeSnippet': 'Close snippet',
      'cp.offset': 'offset (bytes)',
      'cp.read': 'Read',
      'cp.prevChunk': 'Prev chunk',
      'cp.nextChunk': 'Next chunk',
      'cp.delEntry': 'Delete this entry',
      'cp.physVol': 'Physical volumes',
      'cp.origFile': 'Original file',
      'cp.coverage': 'Cache coverage',
      'cp.entries': 'Entries',
      'cp.unresolved': 'Unresolved',
      'cp.closeGrid': 'Close grid',
      'cp.minGap': 'Smallest missing run',
      'cp.any': 'Any (incl. fragments)',
      'cp.sortCoverage': 'Lowest coverage first',
      'cp.sortFileSize': 'Largest file first',
      'cp.sortUnresolved': 'Most unresolved first',
      'cp.disk': 'Disks',
      'cp.actions': 'Actions',
      'cp.usage': 'Usage',
      'cp.pool': 'Pool',
      'cp.pending': 'Pending upload',
      'cp.none': 'No cache pools',
      'cp.createNote': 'A new pool takes effect immediately (Open → Rebuild → evict worker) and is written to meta/cache-pools.ui.yaml; a same-named YAML declaration wins.',
      'cp.createNote2': 'Disk paths must not overlap storage_root or any volume root.',
      'cp.fName': 'Pool name', 'cp.fPath': 'Cache directory (absolute path)',
      'cp.fMax': 'Capacity limit (MiB, 0 = physical free)', 'cp.fAction': 'Default action on miss',
      'cp.fMatch': 'Only cache matching paths (RE2 substring, optional)',
      'cp.onlyMissing': 'Only missing (hide cached-range summary)',
      'cp.gridNote': 'Each cell = one 4 MiB logical range (the server widens and labels it above the cap); the bar shows the cached ratio; hover for the range and physical location, click for details.',
      'csg.overview': 'Overview', 'csg.business': 'Business', 'csg.storage': 'Storage', 'csg.identity': 'Identity',
      'csg.health': 'Health', 'csg.network': 'Network', 'csg.settings': 'Settings',
      'cs.cache': 'Cache pools',
      'title.files': 'Files', 'title.transfer': 'Transfer', 'title.trash': 'Trash', 'title.console': 'Console', 'title.system': 'System',
      'subtitle.files': '/ All volumes', 'subtitle.transfer': '/ Cloud tasks and groups',
      'subtitle.trash': '/ Recoverable deleted files', 'subtitle.console': '/ Overview', 'subtitle.system': '/ Infrastructure',
      'dlg.cancel': 'Cancel', 'dlg.ok': 'OK', 'dlg.close': 'Close', 'dlg.create': 'Create', 'dlg.save': 'Save', 'dlg.delete': 'Delete',
      'dlg.copy': 'Copy', 'dlg.copied': 'Copied',
      'dlg.mkdir.title': 'New folder', 'dlg.mkdir.msg': 'Created under current folder; name must not contain / \ : * ? " < > |',
      'dlg.rename.title': 'Rename', 'dlg.rename.current': 'Current: ',
      'dlg.delSel.title': 'Delete selected items?', 'dlg.delSel.msg': 'Files move to trash (recoverable); folders are deleted with their contents.',
      'dlg.delSel.hardMsg': 'Selected files will be permanently deleted (unrecoverable); folders are deleted with their contents.',
      'toast.paused': 'Paused', 'toast.pausing': 'Pausing…', 'toast.resume': 'Resume', 'toast.uploading': 'Uploading ',
      'toast.uploaded': 'Uploaded ', 'toast.exists': 'Already exists, skipped ',
      'toast.replaced': 'Overwrote existing ', 'toast.dirCreated': 'Created folder ', 'toast.dirExists': 'Folder already exists ',
      'toast.renameNoop': 'Name unchanged (nothing to rename)', 'toast.deleteAbsent': 'Already gone ',
      'toast.uploadFailed': 'Upload failed: ', 'toast.deleted': 'Deleted ', 'toast.renamed': 'Renamed',
      'toast.renameFailed': 'Rename failed: ', 'toast.mkdirFailed': 'Create folder failed: ',
      'toast.network': 'network error',
      'dlg.delFile.title': 'Delete file?', 'dlg.delDir.title': 'Delete folder?',
      'dlg.hardOnly.title': 'This volume has no trash', 'dlg.hardOnly.ok': 'Delete permanently',
      'dlg.delFile.softMsg': 'File will be moved to trash (recoverable): ',
      'dlg.delFile.hardMsg': 'File will be permanently deleted (unrecoverable): ',
      'dlg.delDir.msg': 'Folder and its contents will be permanently deleted: ',
      'toast.batchRenameFailed': 'Batch rename failed: ', 'toast.batchDeleteFailed': 'Batch delete failed: '
    }
  };

  var ZH2EN = {
    "已加载 {{n}} 项": "{{n}} items loaded",
    "/ 基础设施": "/ Infrastructure",
    "{{domain}} / {{section}}": "{{domain}} / {{section}}",
    "收起侧栏": "Collapse sidebar",
    "展开侧栏": "Expand sidebar",
    "第 {{i}} / {{n}} 个：{{name}}": "{{i}} / {{n}}: {{name}}",
    "{{name}}：{{n}} 个任务": "{{name}}: {{n}} tasks",
    "数字后带 + 表示只统计了已加载的任务（还有更多未加载）": "A trailing + means only loaded tasks were counted (more not loaded)",
    "按{{col}}升序排序": "Sort by {{col}} ascending",
    "{{col}}当前降序，按下改为升序": "{{col}}: currently descending, press for ascending",
    "{{col}}当前升序，按下改为降序": "{{col}}: currently ascending, press for descending",
    "筛选已应用：": "Filter applied: ",
    "直接跳转到第 N 个分区": "Jump straight to section N",
    "切换到上一个 / 下一个分区": "Switch to the previous / next section",
    "聚焦搜索框（文件页）": "Focus the search box (files page)",
    "聚焦当前页的搜索/筛选框（文件 / 传输）": "Focus this page's search/filter box (files / transfer)",
    "全选当前已加载的文件（文件页）": "Select all loaded files (files page)",
    "全选当前页（文件 / 任务）": "Select all on this page (files / tasks)",
    "删除所选文件（需确认；文件页）": "Delete the selected files (confirmation required; files page)",
    "删除所选文件（需确认；仅文件页）": "Delete the selected files (confirmation required; files page only)",
    "文件详情抽屉的页签切换（页签聚焦时）": "Switch file-detail drawer tabs (when a tab is focused)",
    "跨卷": "Multi-volume",
    "聚合视图下的逻辑目录：同名目录可能分布在多个卷": "Logical directory in the aggregate view: the same directory may exist on several volumes",
    "已登记": "Registered",
    "未登记": "Not registered",
    "服务端未登记该文件的校验和（不影响下载；秒传/去重不生效）": "No checksum is registered for this file (download unaffected; instant-upload/dedup will not apply)",
    "先勾选文件（可用表头复选框全选已加载项）": "Select files first (use the header checkbox to select all loaded items)",
    "先勾选任务（可跨页）": "Select tasks first (across pages)",
    "所选任务里没有「失败 / 已取消」的": "No failed or cancelled task in the selection",
    "所选任务里没有「排队中 / 进行中」的": "No queued or running task in the selection",
    "只影响旧版页面（/ui/）；v2 页面始终直连 + SproxySig 签名。": "Only affects the legacy UI (/ui/); the v2 UI always connects directly with SproxySig signatures.",
    "只影响旧版页面（/ui/ 的页面内数据面默认是否走隧道）；v2 页面始终直连 + SproxySig 签名。": "Only affects the legacy UI (/ui/ data plane default); the v2 UI always connects directly with SproxySig signatures.",
    "下载上限只能是整数（0 表示不限次数）": "Download limit must be an integer (0 means unlimited)",
    "下载上限数值过大": "Download limit is too large",
    "存储上限：": "Storage limit: ",
    "上传上限：": "Upload limit: ",
    "Meta 上限：": "Meta limit: ",
    "必须是纯字节数（只允许数字，如 1073741824）": "Must be a byte count in digits only (e.g. 1073741824)",
    "数值过大（超出可安全表示的整数范围）": "Value too large (exceeds the safe integer range)",
    "数值": "Value",
    "不能为空（0 表示关闭）": "must not be empty (0 disables it)",
    "必须是非负整数（0 表示关闭）": "must be a non-negative integer (0 disables it)",
    "数值过大": "Value too large",
    "容量必须是非负整数（单位：字节）；留空或 0 表示不限": "Capacity must be a non-negative integer in bytes; leave empty or 0 for unlimited",
    "容量数值过大（超出可安全表示的整数范围）": "Capacity value is too large (exceeds the safe integer range)",
    "该卷暂无用量来源": "No usage source is available for this volume",
    "永久": "Permanent",
    "已触发卷索引重建": "Volume index rebuild triggered",
    "已开始后台重建卷索引（完成后自动刷新）": "Rebuilding the volume index in the background (refreshes when done)",
    "重试中…": "Retrying…",
    "取消中…": "Cancelling…",
    "放弃未保存的设置修改？": "Discard unsaved settings changes?",
    "删除方式还没保存，关闭面板会丢失这次修改。": "The delete mode is not saved yet; closing will discard this change.",
    "放弃未保存的 Meta 修改？": "Discard unsaved Meta changes?",
    "Meta 编辑器里有未保存的修改，关闭抽屉会丢失这些改动。": "The Meta editor has unsaved changes; closing will discard them.",
    "放弃未保存的修改？": "Discard unsaved changes?",
    "块规则尚未保存，关闭抽屉会丢失这些修改。": "Chunk rules are not saved yet; closing will discard them.",
    "放弃修改": "Discard changes",
    "清空选择": "Clear selection",
    "已选 # 项": "# selected",
    "筛选已变更，已清空所选": "Filters changed; selection cleared",
    "没有匹配「{{q}}」的{{label}}": "No {{label}} matching \"{{q}}\"",
    "没有匹配当前筛选的{{label}}": "No {{label}} matching the current filters",
    "第 # / # 页 · 共 # 项": "Page # / # · # items",
    "列表过长，仅显示前 200 条；用筛选缩小范围（导出 CSV 含全部）。": "List is long; showing the first 200 rows. Narrow it with filters (CSV export includes everything).",
    "导出模块未加载（shared/csv.js）": "Export module not loaded (shared/csv.js)",
    "处置说明": "Resolution note",
    "位置": "Location",
    "时间": "Time",
    "尝试": "Attempts",
    "路径": "Path",
    "卷": "Volume",
    "最近": "Last seen",
    "路径匹配（正则）": "Path regex",
    "最小大小": "Min size",
    "最大大小": "Max size",
    "分块模式": "Chunk mode",
    "删除中": "Deleting",
    "刷新状态轮询超时（可稍后刷新页面查看结果）": "Refresh status polling timed out (reload later to see the result)",
    "刷新失败：": "Refresh failed: ",
    "卷索引已重建": "Volume index rebuilt",
    "刷新中…": "Refreshing…",
    "已开始后台重建卷索引（可离开本页，完成后自动刷新）": "Background index rebuild started (you can leave this page; it refreshes when done)",
    "恢复版本 v": "Restore version v",
    "删除版本 v": "Delete version v",
    "删除规则": "Delete rule",
    "只选中已加载的文件；点「加载更多」可扩大范围": "Only loaded files are selected; click \"Load more\" to widen the scope",
    "全选已加载": "Select loaded",
    "没有匹配的结果": "No matching results",
    "清除搜索或筛选条件可查看全部。": "Clear the search or filters to see everything.",
    "清除筛选": "Clear filters",
    "已关闭文件详情；未保存的 Meta 修改已丢弃": "File details closed; unsaved Meta changes were discarded",
    "已关闭设置面板；未保存的修改已丢弃": "Settings closed; unsaved changes were discarded",
    "（回车打开网格）": " (press Enter to open the grid)",
    "该卷未装配（不可用），暂无详情；可删除后重新创建": "This volume is not assembled (unavailable) and has no details; delete and recreate it to fix.",
    "？（只移除配置与访问入口，不删远端数据）": "? (removes only the config and access entry; remote data is kept)",
    "装配失败": "assembly failed",
    "不可用": "Unavailable",
    "（已禁用，未生效）": " (disabled, not active)",
    "只读：需要管理员才能创建/删除缓存池、清空缓存与查看条目内容。": "Read-only: admin required to create/delete pools, purge cache, and view entry contents.",
    "未被任何卷引用（可安全删除）": "Not referenced by any volume (safe to delete)",
    "UI 创建 · 已持久化（重启自动恢复）": "UI-created · persisted (auto-restored on restart)",
    "配置文件声明（改 sproxy.yaml）": "Declared in config file (edit sproxy.yaml)",
    "来源未知": "source unknown",
    "名称": "Name",
    "状态": "Status",
    "卷": "Volume",
    "大小": "Size",
    "修改时间": "Modified",
    "校验": "Checksum",
    "操作": "Actions",
    "任务": "Task",
    "进度": "Progress",
    "更新": "Updated",
    "类型": "Type",
    "模式": "Mode",
    "容量": "Capacity",
    "已用": "Used",
    "用量": "Usage",
    "路径": "Path",
    "详情": "Detail",
    "结果": "Result",
    "动作": "Action",
    "主体": "Actor",
    "对象": "Object",
    "对象 / 详情": "Object / Detail",
    "尝试": "Attempts",
    "最近": "Last seen",
    "服务": "Services",
    "质量": "Quality",
    "节点": "Node",
    "虚拟 IP": "Virtual IP",
    "时间": "Time",
    "渠道": "Channel",
    "方向": "Direction",
    "组": "Group",
    "路径 / 说明": "Path / Detail",
    "面 / 角色": "Face / Role",
    "备注": "Notes",
    "SK 数": "SK count",
    "存活 SK": "Alive SK",
    "AccessKey / Secret": "AccessKey / Secret",
    "TOTP 登录": "TOTP login",
    "任务详情": "Task detail",
    "加密隧道": "Encrypted tunnel",
    "只读信息": "Read-only info",
    "接入指引": "Onboarding",
    "问题明细（只隔离不删除）": "Issues (quarantined, not deleted)",
    "回收站为空": "Trash is empty",
    "无数据": "No data",
    "暂无云端任务": "No cloud tasks",
    "暂无任务组": "No task groups",
    "暂无凭据": "No credentials",
    "暂无卷": "No volumes",
    "暂无同步任务": "No sync tasks",
    "暂无审计条目": "No audit entries",
    "暂无待处理事项": "No pending issues",
    "暂无通知记录": "No notifications",
    "没有可用卷": "No available volumes",
    "没有已注册节点": "No registered nodes",
    "中继节点注册后会在此列出（含在线状态与 RTT）。": "Registered relay nodes will be listed here (with online state and RTT).",
    "没有用户卷": "No user volumes",
    "缓存池": "Cache pools",
    "没有缓存池": "No cache pools",
    "池": "Pool",
    "盘": "Disk",
    "条目": "Entries",
    "待补传": "Pending upload",
    "文件": "Files",
    "/ 全部卷": "/ All volumes",
    "更多 ▾": "More ▾",
    "重试": "Retry",
    "自动续传 / 选择文件": "Auto-resume / Choose file",
    "忽略": "Dismiss",
    "加载更多": "Load more",
    "全部": "All",
    "进行中": "In progress",
    "已完成": "Completed",
    "自动刷新 5s": "Auto refresh 5s",
    "刷新": "Refresh",
    "加载更多任务": "Load more tasks",
    "任务组": "Task groups",
    "链式下载": "Chain download",
    "创建组": "Create group",
    "加载更多组": "Load more groups",
    "同步任务": "Sync tasks",
    "新建同步": "New sync",
    "新建同步任务": "New sync task",
    "远端节点": "Remote node",
    "源路径": "Source path",
    "目标路径": "Target path",
    "冲突策略": "Conflict policy",
    "删除传播": "Delete propagation",
    "skip（不传播）": "skip (do not propagate)",
    "propagate（传播）": "propagate",
    "取消": "Cancel",
    "创建": "Create",
    "创建任务组": "Create task group",
    "组名": "Group name",
    "链接": "Links",
    "创建并开始": "Create and start",
    "目标卷（可选）": "Target volume (optional)",
    "归档名（可选）": "Archive name (optional)",
    "开始链式下载": "Start chain download",
    "回收站": "Trash",
    "清空全部": "Empty all",
    "概览": "Overview",
    "下一步": "Next steps",
    "存储水位": "Storage levels",
    "通知历史": "Notification history",
    "渠道自检": "Channel self-test",
    "checksum 巡检": "Checksum verify",
    "开始巡检": "Start verify",
    "凭据": "Credentials",
    "刷新全部卷": "Refresh all volumes",
    "用户卷": "User volumes",
    "创建用户卷…": "Create user volume…",
    "Secret 卷": "Secret volumes",
    "创建随机密钥": "Generate random key",
    "没有 secret": "No secret",
    "缓存池管理": "Cache pool management",
    "新建缓存池": "New cache pool",
    "cache（缓存）": "cache",
    "nocache（不缓存）": "nocache",
    "关闭": "Close",
    "clean（已与远端一致）": "clean (matches remote)",
    "awaiting_upload（待上传）": "awaiting_upload (pending upload)",
    "unverified（待核对）": "unverified",
    "查询": "Query",
    "上一页": "Previous",
    "已在第一页": "Already on the first page",
    "已是最后一页": "Already on the last page",
    "下一页": "Next",
    "关闭片段": "Close snippet",
    "读取": "Read",
    "上一段": "Previous segment",
    "下一段": "Next segment",
    "删除该条目": "Delete entry",
    "按原始文件": "By original file",
    "关闭网格": "Close grid",
    "未解析条目": "Unresolved entries",
    "Mesh 状态": "Mesh status",
    "Hub 节点": "Hub nodes",
    "分享链接": "Share links",
    "有效": "Active",
    "已失效": "Expired",
    "一次性": "One-time",
    "有口令": "Password protected",
    "暂无分享链接": "No share links",
    "云端任务": "Cloud tasks",
    "按更新时间": "By updated time",
    "按大小": "By size",
    "按文件名": "By name",
    "降序": "Descending",
    "升序": "Ascending",
    "全部大小": "Any size",
    "小于 100 MiB": "Under 100 MiB",
    "大于 10 GiB": "Over 10 GiB",
    "未知大小": "Unknown size",
    "全部状态": "Any status",
    "等待中": "Pending",
    "下载中": "Downloading",
    "已取消": "Cancelled",
    "重试所选": "Retry selected",
    "取消所选": "Cancel selected",
    "导出 TSV": "Export TSV",
    "导入 TSV": "Import TSV",
    "原始 JSON": "Raw JSON",
    "待处理事项": "Pending items",
    "需人工": "Needs attention",
    "等待重试": "Awaiting retry",
    "已解决": "Resolved",
    "导出 CSV": "Export CSV",
    "立即扫描": "Scan now",
    "100 条": "100 rows",
    "200 条": "200 rows",
    "500 条": "500 rows",
    "重置": "Reset",
    "导出 JSON": "Export JSON",
    "运行时配置": "Runtime config",
    "重新载入": "Reload",
    "保存": "Save",
    "当前列表不支持选择": "This list does not support selection",
    "没有需要保存的修改": "No changes to save",
    "菜单里没有可用项（先勾选文件）": "No available items in this menu (select files first)",
    "已按{{col}}升序排序": "Sorted by {{col}}, ascending",
    "已按{{col}}降序排序": "Sorted by {{col}}, descending",
    "文件详情已打开：{{name}}": "File details opened: {{name}}",
    "已切换到 {{tab}}": "Switched to {{tab}}",
    "已聚焦筛选框": "Search box focused",
    "日志级别": "Log level",
    "日志文件": "Log file",
    "存储上限": "Storage limit",
    "上传上限": "Upload limit",
    "Meta 上限": "Meta limit",
    "Web 隧道": "Web tunnel",
    "已提交：{{summary}}": "Submitted: {{summary}}",
    "（共 {{n}} 个字段）": "({{n}} fields)",
    "{{names}}（共 {{n}} 个字段）": "{{names}} ({{n}} fields)",
    "配置已更新（{{n}} 个字段）": "Configuration updated ({{n}} fields)",
    "没有需要保存的变更。": "Nothing to save.",
    "日志格式": "Log format",
    "日志落盘路径": "Log file path",
    "存储上限（字节）": "Storage limit (bytes)",
    "上传上限（字节）": "Upload limit (bytes)",
    "Meta 上限（字节）": "Meta limit (bytes)",
    "限流请求数": "Rate limit requests",
    "限流窗口": "Rate limit window",
    "最近审计": "Recent audit",
    "版本": "Versions",
    "分享": "Share",
    "编辑 extra": "Edit extra",
    "合并（保留未列出的键）": "Merge (keep unlisted keys)",
    "整表替换": "Replace whole table",
    "删除所列键": "Delete listed keys",
    "1 天": "1 day",
    "7 天": "7 days",
    "30 天": "30 days",
    "创建分享": "Create share",
    "卷详情": "Volume detail",
    "此卷暂无可调配置": "No tunable settings for this volume",
    "预览": "Preview",
    "下载": "Download",
    "关闭 ✕": "Close ✕",
    "连接设置": "Connection settings",
    "语言": "Language",
    "中文": "Chinese",
    "Key ID（可选）": "Key ID (optional)",
    "Key ID（手动 AK/SK 登录必填；TOTP 登录自动回填）": "Key ID (required for manual AK/SK; auto-filled by TOTP sign-in)",
    "Key ID 必填：v2 签名要求 SK 条目 ID（注册响应里的 skey_id；TOTP 登录会自动回填）。": "Key ID is required: v2 signing needs the SK entry ID (skey_id from the register response; TOTP sign-in fills it automatically).",
    "Secret（只显示这一次，请立即备份）": "Secret (shown only once, back it up now)",
    "Key ID（登录必填）": "Key ID (required to sign in)",
    "简单 AK/SK 模式（服务端未开启 force_totp）：正在自动保存到本浏览器并校验…": "Simple AK/SK mode (server force_totp is off): saving to this browser and verifying…",
    "已自动保存并校验通过；关闭后重新登录需填写 Secret 与 Key ID。": "Saved and verified automatically; to sign in again after closing, enter the Secret and Key ID.",
    "保存并校验": "Save and verify",
    "退出登录": "Sign out",
    "AccessKey 或用户名": "AccessKey or username",
    "动态码": "One-time code",
    "登录": "Sign in",
    "注册新账号": "Register new account",
    "首次注册仅限服务器本机完成（见下方指引）": "First registration must be done on the server host (see the steps below)",
    "上传中…": "Uploading…",
    "卷名，或 卷名/新子目录（如 default/enc）": "Volume name, or volume/new-subdirectory (e.g. default/enc)",
    "从下拉选择密钥，或填 secrets://default-secrets/【名称】": "Pick a key from the list, or enter secrets://default-secrets/[name]",
    "百度网盘 BDUSS（与 BaiduPCS-Go 路径至少填一个）": "Baidu BDUSS (or the BaiduPCS-Go path — at least one is required)",
    "网盘根路径，如 /来自：本地电脑/sp（空 = /）": "Netdisk root path (empty = /)",
    "BaiduPCS-Go 可执行文件路径（空 = PATH 查找）": "BaiduPCS-Go executable path (empty = look in PATH)",
    "本地中间态目录（空 = 默认）": "Local staging directory (empty = default)",
    "远端地址，如 https://example.com/dav": "Remote URL, e.g. https://example.com/dav",
    "远端根目录（可空）": "Remote root directory (optional)",
    "S3 服务地址": "S3 endpoint",
    "桶名": "Bucket name",
    "访问密钥 ID": "Access key ID",
    "访问密钥 Secret": "Secret access key",
    "区域（可空）": "Region (optional)",
    "用户名 / AccessKey（可选）": "Username / AccessKey (optional)",
    "注册并获取凭据": "Register and get credentials",
    "本地缓存池（可选）": "Local cache pool (optional)",
    "不使用本地缓存": "No local cache",
    "运行期覆盖": "Runtime override",
    "配置默认": "Config default",
    "跟随配置默认": "Follow config default",
    "） · 生效来源：": ") · effective source: ",
    "缓存设置已保存": "Cache settings saved",
    "请先选择具体卷再删除（「全部卷」聚合视图无法确定目标卷）": "Select a specific volume before deleting (the All volumes view cannot determine the target volume)",
    "请先选择具体卷再重命名（「全部卷」聚合视图无法确定目标卷）": "Select a specific volume before renaming (the All volumes view cannot determine the target volume)",
    "请先选择具体卷再批量重命名（无法确定文件所在卷）": "Select a specific volume before batch renaming (cannot determine the file volume)",
    "请先选择具体卷再批量删除（跨卷目录没有单一目标卷）": "Select a specific volume before batch deleting (cross-volume folders have no single target volume)",
    "缓存设置已被他人修改，已重新加载最新版本，请确认后再次保存": "Cache settings changed by someone else; reloaded the latest version, please review and save again",
    "注册（获取登录凭据）": "Register (get sign-in credentials)",
    "保存隧道开关": "Save tunnel switch",
    "软删（进回收站，可恢复）": "Soft delete (to trash, recoverable)",
    "直接删除（不可恢复）": "Delete permanently (unrecoverable)",
    "松开即上传": "Drop to upload",
    "快捷键": "Shortcuts",
    "命令面板": "Command palette",
    "跳到 文件 / 传输 / 回收站 / 控制台 / 系统": "Jump to Files / Transfer / Trash / Console / System",
    "列表下一行 / 上一行": "Next / previous row",
    "跳到列表首行 / 末行": "Jump to first / last row",
    "选中/取消选中当前行": "Toggle current row selection",
    "选中/取消选中当前行（文件 / 任务）": "Toggle current row selection (files / tasks)",
    "打开当前行（目录进入 / 文件预览）": "Open current row (enter dir / preview file)",
    "当前行的主操作（进入目录 / 预览 / 任务详情 / 复制诊断 / 恢复）": "Primary action of the current row (open dir / preview / task detail / copy diagnostics / restore)",
    "本帮助": "This help",
    "关闭面板/帮助/预览": "Close palette / help / preview",
    "载体": "Carrier",
    "过期": "Expires",
    "全部卷": "All volumes",
    "未指定卷": "No volume",
    "Web 域方法默认走加密隧道": "Web domain methods use the encrypted tunnel by default",
    "文件数": "Files",
    "已保存的文件": "Saved files",
    "活跃连接": "Active connections",
    "正在进行的连接": "Connections in progress",
    "请求": "Requests",
    "云任务失败数": "Cloud task failures",
    "近 1h 失败": "Failures in last 1h",
    "上传第一个文件": "Upload your first file",
    "拖拽到窗口任意位置也可以上传": "You can also drop files anywhere in the window",
    "用 sclient 接入": "Connect with sclient",
    "命令行 / 脚本上传下载（也可用 WebDAV、S3）": "Upload/download from CLI or scripts (or WebDAV, S3)",
    "运行一次存储巡检": "Run a storage verify",
    "核对 meta 与分块，确认数据健康": "Check meta and chunks for data health",
    "人工处置需填写说明（写入审计）": "Manual actions require a note (written to audit)",
    "导出失败：{{msg}}": "Export failed: {{msg}}",
    "当前凭据无权限查看审计 —— 请用管理员凭据登录。": "This credential cannot view audit — sign in with an admin credential.",
    "只读展示 + 刷新卷状态": "Read-only view + refresh volume state",
    "仅提交变更字段": "Only changed fields are submitted",
    "核对项": "Checked items",
    "远程卷本地缓存：池/盘水位、条目统计、待补传积压": "Remote volume local cache: pool/disk levels, entry stats, pending upload backlog",
    "未配置 cache_pools 时该能力不可用（静态配置，改动需重启）。": "Unavailable without cache_pools (static config; restart required).",
    "还没有缓存池：点「新建缓存池」创建（立即生效，无需重启；也可在配置文件 cache_pools 里静态声明）。": "No cache pools yet: create one with “New cache pool” (effective immediately, no restart; or declare cache_pools statically in the config file).",
    "还没有密钥": "No keys yet",
    "点「创建随机密钥」生成（服务端随机生成，只显示一次，请立即备份）。": "Click “Generate random key” (generated on the server, shown only once — back it up now).",
    "卷级开关、清空与切换缓存池在对应卷的「详情」抽屉（本地缓存分区，运行期切换立即生效并持久化）；建卷时也可声明 extra.cache.pool，运行期可建/删池。": "Volume-level switch, purge, and pool switching live in the volume “Details” drawer (local cache section; runtime switching takes effect immediately and persists); you can also declare extra.cache.pool when creating a volume, and create/delete pools at runtime.",
    "渠道自检会真实外发一条测试消息": "Channel self-test sends a real test message",
    "仅管理员可见 AK 摘要（不下发明文 SK）": "Admin only: AK summary (SK is never sent in plaintext)",
    "只读：面启用/监听地址/pin 数/角色": "Read-only: faces, listen addresses, pin count, role",
    "注册节点与转发统计；「踢出」仅管理员可见": "Registered nodes and forwarding stats; kick is admin-only",
    "全部链接（含口令/一次性/水印状态）": "All links (password / one-time / watermark state)",
    "系统当前状态一览": "Current system status at a glance",
    "按当前状态推荐": "Recommended based on current state",

    // ---- 带数字的动态文案：`#` 是数字占位，查表时把数字按顺序填回 ----
    "# / # 项": "# / # items",
    "# 项": "# items",
    "已用 / 上限": "Used / limit",
    "# B / 不限": "# B / unlimited",
    "命中率 —（/metrics 暂无 sproxy_remot": "Hit rate — (/metrics has no sproxy_remot",
    "节点 # · 在线 — · 转发 —": "Nodes # · online — · forwarded —",
    "运行期切换立即生效；重启后以配置文件 logging.file 为准": "Takes effect at runtime; after restart the config file logging.file wins",
    "运行期切换立即生效；重启后以配置文件 logging.file 为准": "Takes effect at runtime; after restart the config file logging.file wins",
    "全部卷 #": "All volumes #",
    "未指定卷 #": "No volume #",
    "凭据写入与旧版相同的 sessionStorage 键；刷新/关闭浏览器后需重新登录。": "Credentials use the same sessionStorage keys as the legacy UI; you must sign in again after reload.",
    "删除默认方式": "Default delete mode",
    "页面删除（单条/批量）默认怎么做；显式传 soft 的调用不受影响， 回收站内的删除恒为彻底删除。": "Default behaviour for page deletes (single/batch); calls passing soft explicitly are unaffected.",
    "删除前跳过二次确认": "Skip the confirm dialog before deleting",
    "前往 #": "Go to #",
    "控制台 · #": "Console · #",
    "切换主题（亮/暗）": "Toggle theme (light/dark)",
    "切换表格密度": "Toggle table density",
    "快捷键帮助": "Keyboard shortcuts",
    "打开旧版界面": "Open the legacy UI",
    "↑↓ 选择 · Enter 执行 · Esc 关闭": "↑↓ select · Enter run · Esc close",
    "密度": "Density",
    "设置": "Settings",
    "清缓存": "Clear cache",
    "前往 文件": "Go to Files",
    "前往 传输": "Go to Transfer",
    "前往 回收站": "Go to Trash",
    "前往 控制台": "Go to Console",
    "控制台 · 概览": "Console · Overview",
    "控制台 · 云端任务": "Console · Cloud tasks",
    "控制台 · 待处理事项": "Console · Pending items",
    "控制台 · 审计": "Console · Audit",
    "控制台 · 配置": "Console · Config",
    "控制台 · 通知": "Console · Notify",
    "控制台 · 巡检": "Console · Verify",
    "控制台 · 接入": "Console · Access",
    "# 个任务 · # 进行中": "# tasks · # in progress",
    "# 个任务": "# tasks",
    "# 进行中": "# in progress",
    "# 个可恢复文件": "# recoverable files",
    "/ # 个可恢复文件": "/ # recoverable files",
    "/ # 个任务 · # 进行中": "/ # tasks · # in progress",
    "/ # 项": "/ # items",
    "/ # 个任务": "/ # tasks",

    // ---- 隐藏容器（设置/帮助/命令面板/抽屉/预览/确认框）内的文案 ----
    "在文件检查器的「分享」页签创建。": "Create shares from the Files inspector (Share tab).",
    "仅管理员可读": "Admin read-only",
    "或当前凭据无审计读权限。": "or this credential cannot read audit.",
    "已加载 # / 共 # 条": "Loaded # of # entries",
    "总大小": "Total size",
    "此目录为空，可上传文件或新建目录。": "This directory is empty — upload files or create a folder.",
    "当前是「全部卷」聚合视图：请先在右上角选择具体卷，再上传文件或新建目录。": "You are viewing “All volumes” (aggregate): pick a specific volume at the top right before uploading or creating a folder.",
    "组内任务共享来源与目标卷；组链式即按组批量下载": "Tasks in a group share source and target volumes; chain mode downloads by group.",
    "加载中…": "Loading…",
    "建/删卷请用 CLI 或 API（页面只读）": "Create/delete volumes via CLI or API (read-only here)",
    "缓存覆盖": "Cache coverage",
    "文件占用空间": "File storage used",
    "用户文件": "User files",
    "待处理事项加载：该功能在当前服务端未启用": "Pending items: not enabled on this server",
    "告警规则命中或渠道自检后会在此留痕。": "Alert hits and channel self-tests are recorded here.",
    "窗口条目是区间读产生的片段；awaiting_upload 为尚未补传远端的唯一副本（不可淘汰）": "Window entries come from range reads; awaiting_upload is the only copy not yet uploaded (cannot evict).",
    "每格 = # MiB 逻辑区间（超出上限时服务端自动放大并标注）；格内填充条 = 已缓存比例； 悬停查看逻辑区间与物理落点，点击查看明细。": "Each cell = # MiB logical range (auto-scaled by server); fill = cached ratio; hover for details, click for breakdown.",
    "未启用同步任务 —— 如需使用，请在服务端配置 sync（同步并发与远端）后重启。": "Sync tasks are disabled — configure sync on the server and restart.",
    "云端": "Cloud",
    "存储根": "Storage root",
    "分块大小": "Chunk size",
    "云下载并发": "Cloud download concurrency",
    "匿名": "Anonymous",
    "sclient volume create 可创建外部后端卷。": "sclient volume create adds external backend volumes.",
    "转存并发": "Transfer concurrency",
    "未配置（仅 stdout）": "Not configured (stdout only)",
    "Hub 未启用时此分区不可用。": "Unavailable when Hub is disabled.",
    "push / pull / both；冲突与删除策略按任务独立": "push / pull / both; conflict and delete policy per task",
    "名称 / 类型 / 模式 / 容量": "Name / type / mode / capacity",
    "检查服务端卷配置或 ACL。": "Check the server volume config or ACL.",
    "命中率 —（/metrics 暂无 sproxy_remote_cache_* 样本）": "Hit rate — (no sproxy_remote_cache_* samples yet)",
    "隧道": "Tunnel",
    "创建组后可整组取消/重试。": "After creating a group you can cancel/retry it as a whole.",
    "secretdata 卷的密文条目映射回原始文件；点行查看分块进度网格（不是内容）": "Map secretdata ciphertext entries back to original files; click a row for the chunk grid (not content).",
    "该卷类型未声明设置分区。": "This volume type declares no settings sections.",
    "分块": "Chunks",
    "启用": "Enabled",
    "未启用": "Disabled",
    "日志落盘": "Log file",
    "提交下载链接后，任务会出现在这里。": "Submit download links and tasks will appear here.",
    "密钥只显示一次，请立即备份": "The key is shown once — back it up now",
    "不限（含碎片）": "Unlimited (incl. fragments)",
    "第 # / # 页 · # 项": "Page # / # · # entries",
    "版本管理": "Versioning",
    "上传": "Upload",
    "上传文件": "Upload files",
    "仅编辑 extra（自定义键/字段白名单由服务端校验）；值类型 JSON。 删除模式只需列出键名（值任意）。": "Only extra is edited (custom keys validated server-side); values are JSON. Delete mode just lists keys.",
    "巡检会重算每个台账文件的 SHA-256； 不符的文件被隔离到租户 meta/quarantine/。": "Verify recomputes SHA-256 for each ledger file; mismatches are quarantined under meta/quarantine/.",
    "最近访问": "Last access",
    "原始文件": "Original file",
    "删除的文件可在此恢复；过期由服务端自动清理。": "Deleted files can be restored here; expired ones are cleaned up by the server.",
    "不限": "Unlimited",
    "每行一个下载链接；同组任务按提交顺序执行。": "One download link per line; tasks in a group run in order.",
    "目标路径相对远端节点；删除策略默认不传播。": "Target path is relative to the remote node; delete policy does not propagate by default.",
    "用 sclient trust 或 POST /api/credentials/register 登记。": "Register with sclient trust or POST /api/credentials/register.",
    "命中率读取中…": "Reading hit rate…",
    "命中率 {{pct}}": "Hit rate {{pct}}",
    "使用 {{pct}}%": "Used {{pct}}%",
    "物理卷": "Physical volumes",
    "删除的文件可在此恢复；超过 # 天 后由服务端自动清理。": "Deleted files can be restored here; the server cleans them up after # days.",
    "未登录（loopback 调试）": "Not signed in (loopback debug)",
    "未登录 · 请登录或注册": "Not signed in · please sign in or register",
    "未装配任何卷。": "No volumes attached.",
    "内容为本地缓存副本的原始字节；密文卷（secretdata）此处即密文。ASCII 视图不可打印字节显示为「.」。": "Raw bytes of the local cache copy; for secretdata this is ciphertext. Non-printable bytes show as \".\".",
    "存储审查与上传/重命名会自动登记。": "Storage audits and uploads/renames are recorded automatically.",
    "只读元数据（卷 sidecar / 服务端缓存）": "Read-only metadata (volume sidecar / server cache)",
    "已有链接": "Existing links",
    "上传会话 TTL": "Upload session TTL",
    "同步阈值": "Sync threshold",
    "创建 / 删除池（管理员）；条目浏览器可查看内容片段": "Create/delete pools (admin); the entry browser shows content snippets",
    "提交下载链接后在此查看。": "Submitted download links appear here.",
    "未配置": "Not configured",
    "未装配 secrets 卷时该能力不可用。": "Unavailable when no secrets volume is attached.",
    "地址": "Address",
    "凭据清单读取：当前凭据不足或已失效 —— 请重新登录或检查凭据。": "Reading credentials failed: insufficient or expired — sign in again or check credentials.",
    "Hub 未启用或不可用": "Hub disabled or unavailable",
    "在节点之间创建同步后可在此查看进度。": "Create a sync between nodes and its progress appears here.",
    "卷级开关与清空在对应卷的「详情」抽屉（本地缓存分区）。": "Per-volume switches and purges live in that volume (Detail → local cache).",
    "未解析": "Unresolved",
    "调整过滤条件或等待新的操作记录。": "Adjust the filters or wait for new records.",
    "（服务端 webdav.enabled=true 时可用）": " (available when server webdav.enabled=true)",
    "（服务端 s3 启用时可用，SigV4 凭据在服务端配置）": " (available when S3 is enabled; SigV4 credentials are configured server-side)",
    "URL<TAB>文件名": "URL<TAB>filename",

    // ---- 属性文案（aria-label / title / placeholder，见 applyAttrs） ----
    "0 = 不限制": "0 = unlimited",
    "0 = 关闭": "0 = disabled",
    "上一个文件": "Previous file",
    "上一个（←）": "Previous (←)",
    "下一个文件": "Next file",
    "下一个（→）": "Next (→)",
    "主导航": "Main navigation",
    "主导航（窄屏）": "Main navigation (narrow)",
    "任务数尚未加载": "Task count not loaded yet",
    "全选": "Select all",
    "关键字（文件名/ID/URL）": "Keyword (name / ID / URL)",
    "关键字（路径/说明）": "Keyword (path / detail)",
    "关闭预览": "Close preview",
    "关闭（Esc）": "Close (Esc)",
    "切换亮/暗": "Toggle light/dark",
    "动作（ai. 为前缀族）": "Action (ai. prefix family)",
    "卷（留空 = 全部）": "Volume (blank = all)",
    "口径：当前 HTTP 与隧道连接数": "Current HTTP and tunnel connections",
    "口径：用户桶（不含 chunk/version/cloud 等内部桶）": "User buckets only (excludes chunk/version/cloud)",
    "口径：轻量遍历（disk_usage.total_size），不含回收站与历史版本": "Lightweight walk (disk_usage.total_size); excludes trash and versions",
    "口径：配额层（quota）为权威；不含回收站与历史版本": "Quota layer is authoritative; excludes trash and versions",
    "可选": "Optional",
    "可选，如 user-42": "Optional, e.g. user-42",
    "命令列表": "Command list",
    "命令面板（⌘K / Ctrl+K）": "Command palette (⌘K / Ctrl+K)",
    "回收站数量尚未加载": "Trash count not loaded yet",
    "如 1m": "e.g. 1m",
    "审计读面仅限管理员": "Audit read access is admin-only",
    "待处理事项未装配": "Pending items not available",
    "按主体筛选审计": "Filter audit by actor",
    "按修改时间排序": "Sort by modified time",
    "按动作筛选审计": "Filter audit by action",
    "按卷筛选回收站": "Filter trash by volume",
    "按卷筛选审计": "Filter audit by volume",
    "按卷筛选巡检结果": "Filter verify results by volume",
    "按卷过滤": "Filter by volume",
    "按名称排序": "Sort by name",
    "按大小排序": "Sort by size",
    "按大小筛选": "Filter by size",
    "按状态筛选": "Filter by status",
    "点击复制完整路径": "Click to copy the full path",
    "卷 + 路径": "Volume + path",
    "最久未访问在前": "Least recently accessed first",
    "最大在前": "Largest first",
    "待处置在前": "Needs action first",
    "排序": "Sort",
    "排序方向": "Sort direction",
    "覆盖率最低在前": "Lowest coverage first",
    "文件最大在前": "Largest file first",
    "未解析最多在前": "Most unresolved first",
    "共 # 个文件 · 当前 #–#": "Total # file(s) · showing #–#",
    "控制台分区": "Console sections",
    "搜索命令": "Search commands",
    "搜索命令：文件 / 控制台 / 主题…": "Search commands: files / console / theme…",
    "搜索文件名": "Search file names",
    "搜索文件名（/ 聚焦）": "Search file names (/ to focus)",
    "数据来自 /api/stats 与各分区接口的只读聚合": "Read-only aggregate from /api/stats and section APIs",
    "旧版界面（仅兼容，功能不再更新）": "Legacy UI (compatibility only; no new features)",
    "更多批量操作": "More bulk actions",
    "未登录：仅 loopback 匿名访问": "Not signed in: loopback anonymous only",
    "条数": "Rows",
    "查看详情": "View details",
    "清卷状态缓存": "Clear volume state cache",
    "留空 = chain-<时间戳>.tar.gz": "Blank = chain-<timestamp>.tar.gz",
    "留空 = 自动生成": "Blank = auto-generated",
    "留空 = 默认行为": "Blank = default behaviour",
    "空 = 仅 stdout（服务端重启后仍按配置文件）": "Empty = stdout only (config file wins after restart)",
    "筛选云端任务": "Filter cloud tasks",
    "筛选待处理事项": "Filter pending items",
    "编辑模式": "Edit mode",
    "起始时间": "Start time",
    "默认删除方式": "Default delete mode",
    "删除文件？": "Delete file?",
    "文件将从存储中删除：": "The file will be deleted from storage: ",
    "删除目录？": "Delete folder?",
    "目录及其内容将被删除：": "The folder and its contents will be deleted: ",
    "删除所选？": "Delete selected?",
    "文件会移入回收站（可恢复）；目录将直接删除并连同内容。": "Files go to trash (recoverable); folders are deleted with their contents.",

    // ---- 共享工具模块（error-text / files-ops / count / copy / confirm）与对话框文案 ----
    "该能力由 pikpak 扩展提供，需在服务端注册后才能解析链接。": "This capability comes from the pikpak extension; register it server-side to resolve links.",
    "需要在服务端配置用户卷存储后端。": "A user-volume storage backend must be configured server-side.",
    "刷新后重试；若刚删除可忽略。": "Retry after refresh; ignore if just deleted.",
    "当前没有可用的链接解析能力": "No link resolution capability is available",
    "需要在服务端开启审计归档。": "Audit archiving must be enabled server-side.",
    "需要先配置向量检索后端。": "Configure a vector search backend first.",
    "该功能在当前服务端未启用": "Not enabled on this server",
    "url 解析接口未装配": "URL resolution endpoint is not wired",
    "操作太频繁，请稍后再试": "Too many requests, try again shortly",
    "当前凭据无权限查看审计": "This credential cannot view audit",
    "请重新登录或检查凭据。": "Sign in again or check the credential.",
    "请用管理员凭据登录。": "Sign in with an admin credential.",
    "当前凭据不足或已失效": "This credential is insufficient or expired",
    "未启用同步冲突处理": "Sync conflict handling is not enabled",
    "刷新卷列表后重试。": "Retry after refreshing the volume list.",
    "用户卷功能未装配": "User volume support is not wired",
    "未启用用户卷功能": "User volumes are not enabled",
    "未启用同步任务": "Sync tasks are not enabled",
    "未启用语义检索": "Semantic search is not enabled",
    "刷新后应可见。": "Should be visible after refresh.",
    "审计归档未启用": "Audit archiving is not enabled",
    "未启用审计归档": "Audit archiving is not enabled",
    "刷新后重试。": "Retry after refresh.",
    "卷名已被占用": "Volume name is already taken",
    "用户卷已存在": "User volume already exists",
    "卷不存在": "Volume does not exist",
    "操作失败": "Operation failed",
    "路径不能包含 . 或 ..": "Path must not contain . or ..",
    "名称不能是 . 或 ..": "Name must not be . or ..",
    "单段名称过长（>#）": "A path segment name is too long (>#)",
    "路径过长（>#）": "Path too long (>#)",
    "目录层级过深（>#）": "Directory nesting too deep (>#)",
    "名称过长（>#）": "Name too long (>#)",
    "路径中不能有空段": "Path must not contain empty segments",
    "名称不能为空": "Name must not be empty",
    "未获取到总数：当前只显示已加载的": "Total unknown: showing only loaded",
    "文件数尚未加载": "File count not loaded yet",
    "数量尚未加载": "Count not loaded yet",
    "已全部加载": "All loaded",
    "条未加载": "entries not loaded",
    "还有": "More:",
    "个": "items",
    "用户可见:": "User-facing:",
    "技术原文:": "Technical:",
    "已复制": "Copied",
    "用法": "Usage",
    "如何把该池绑定到卷（可复制配置片段）": "How to bind this pool to a volume (copyable config snippet)",
    "绑定到卷（配置片段）": "Bind to a volume (config snippet)",
    "把以下内容合并到 sproxy.yaml 对应卷的 extra 下，重启服务后生效。": "Merge the following under the target volume's extra in sproxy.yaml; restart the server to apply.",
    "操作:": "Action:",
    "分类:": "Category:",
    "位置:": "Location:",
    "时间:": "Time:",
    "确认操作？": "Confirm action?",
    "处理中…": "Working...",
    "不能为空": "must not be empty",
    "该类型暂不支持在线预览，请下载查看。": "This type cannot be previewed inline, download to view.",
    "该视频格式浏览器不支持播放，请下载后用本地播放器打开。": "The browser cannot play this video format, download and use a local player.",
    "无法生成预览链接：": "Cannot create a preview link: ",
    "…（已截断）": "... (truncated)",
    "仅显示最近一批通知记录（更早的未显示）": "Showing only the most recent notification entries",
    "仅显示最近一批历史版本（更早的未列出）": "Showing only the most recent versions",
    "仅显示最近一批分享链接（更早的未列出；筛选作用于已加载的条目）": "Showing only the most recent share links (the filter applies to loaded entries)",
    "部分卷的回收站读取失败，下列条目可能不完整（可稍后刷新重试）": "Some volumes could not be read; the list below may be incomplete",
    "云端任务 · ": "Cloud task · ",
    "· 目录": "· folder",
    "任务尚未完成，暂无可预览文件": "Task not finished, no artifact to preview yet",
    "项超出单次上限 #，请分次执行": "Items exceed the per-run limit of #, split the run",
    "未完成上传：": "Incomplete uploads: ",
    "，或点「自动续传」": " , or click \"Auto-resume\"",
    "——重新选择同一文件即可从断点继续": " — choose the same file again to resume from the breakpoint",
    "（已接收": " (received",
    "已忽略未完成上传（服务端会话按 TTL 自动过期）": "Ignored incomplete uploads (server sessions expire by TTL)",
    "所选文件与未完成上传不一致": "The chosen file does not match the incomplete upload",
    "登录模块未加载，请使用旧版登录。": "The login module failed to load, use the legacy login.",
    "AccessKey（请妥善保存）": "AccessKey (store it safely)",
    "请立即备份（关闭后无法再次查看）": "Back up now (it cannot be shown again after closing)",
    "页面上的删除将不再进回收站，无法恢复。": "Deletions from this page skip the trash and cannot be undone.",
    "你是首个注册用户，将成为管理员": "You are the first registered user and will become an administrator",
    "AccessKey 与 Secret 都必须填写。": "Both AccessKey and Secret are required.",
    "请输入 AccessKey/用户名与动态码。": "Enter AccessKey/username and the one-time code.",
    "注册完成：用上方密钥在身份验证器添加账号，再用动态码登录。密钥只显示这一次。": "Registered: add the key above to your authenticator, then sign in with the one-time code. The key is shown only once.",
    "该卷当前未启用缓存（统计不可用）": "Caching is disabled for this volume (no stats)",
    "该卷未装配设置持久化后端（state_store），规则只读。": "No state_store backend, block rules are read-only.",
    "该卷未装配设置持久化后端（state_store），开关只读。": "No state_store backend, switches are read-only.",
    "当前生效：运行期规则（已覆盖配置文件基线）": "Active: runtime rules (overriding the config baseline)",
    "当前生效：卷默认分块策略（未配置任何规则）": "Active: volume default chunk policy (no rules configured)",
    "当前生效：配置文件基线（extra.block_rules，共": "Active: config baseline (extra.block_rules, total",
    "当前展示的是静态基线（extra.block_rules，共": "Showing the static baseline (extra.block_rules, total",
    "暂无规则（未命中任何规则的文件使用卷默认分块策略）": "No rules yet (unmatched files use the volume default chunk policy)",
    "只能包含字母、数字、- 和 _，长度 #-#": "Only letters, digits, - and _, length #-#",
    "名称用于卷配置引用；密钥由服务端随机生成": "The name is referenced by volume config; the key is generated server-side",
    "Secret 名称（字母/数字/-/_）": "Secret name (letters/digits/-/_)",
    "path_regex 不能为空": "path_regex must not be empty",
    "path_regex 无法编译:": "path_regex failed to compile: ",
    "path_regex 长度超过 #": "path_regex exceeds # characters",
    "max_size 超过卷块上限": "max_size exceeds the volume chunk limit",
    "max_size 超过硬上限": "max_size exceeds the hard limit",
    "extra 必须是 JSON 对象": "extra must be a JSON object",
    "远程卷内容的本地缓存开关。关闭后立即停止命中与回填（读写纯透传），已缓存内容保留在本地。": "Local cache for remote volume content. Turning it off stops hits and backfill (pure passthrough); cached content stays on disk.",
    "命中率见服务端 /metrics（sproxy_remote_cache_hits_total / misses_total）。": "See hit rate in server /metrics (sproxy_remote_cache_hits_total / misses_total).",
    "开关已被他人修改，已重新加载最新版本，请确认后再次保存": "Someone else changed the switch, latest version reloaded; review and save again",
    "规则已被他人修改，已重新加载最新版本，请确认后再次保存": "Someone else changed the rules, latest version reloaded; review and save again",
    "条尚未补传远端的本地副本？不可恢复。": " local copies not yet uploaded? This cannot be undone.",
    "的本地缓存？远端数据不受影响。": " local cache? Remote data is unaffected.",
    "后不可恢复；引用它的卷将无法解锁。": " is permanent; volumes referencing it can no longer be unlocked.",
    "密钥正被以下卷引用，无法删除：{{names}}（请先修改或删除这些卷）": "This key is referenced by volume(s): {{names}}. Update or delete those volumes first.",
    "检查密钥引用": "Check key references",
    "将在「{{vol}}」卷下新建子目录 {{path}}": "Will create a subdirectory under volume \"{{vol}}\": {{path}}",
    "该子目录独立存储，不会显示该卷已有文件。": "This subdirectory is stored independently and does not show existing files in the volume.",
    "的历史副本将被永久删除，当前文件不受影响。": " previous versions will be deleted permanently; the current file is unaffected.",
    "条；编辑并保存后将生成运行期规则并覆盖基线）": " entries; editing and saving creates runtime rules that override the baseline)",
    "条）。保存后将以运行期规则覆盖基线：基线中未在此列出的规则将不再生效（可从配置文件恢复）。": " entries). Saving overrides the baseline with runtime rules: rules not listed here stop taking effect (recoverable from the config file).",
    "在原名基础上添加前缀/后缀（不改目录）": "Add a prefix/suffix to the name (directory unchanged)",
    "前缀": "Prefix",
    "后缀": "Suffix",
    "额外配置（每行 key=value）": "Extra config (key=value per line)",
    "容量（字节，0 = 不限）": "Capacity (bytes, 0 = unlimited)",
    "链接必须以 http:// 或 https:// 开头": "The link must start with http:// or https://",
    "组内任务不会被删除，但组本身与链式关系将移除。": "Tasks in the group are kept; the group and chain are removed.",
    "任务与已记录的冲突项将一并删除，不可恢复。": "The task and its recorded conflicts will be deleted permanently.",
    "将清空全部卷的回收站条目，此操作不可撤销。": "This empties the trash for ALL volumes and cannot be undone.",
    "将从中继路由与 DHT 中移除，需重新注册才能加入。": "It will be removed from the relay routing table and DHT; re-register to rejoin.",
    "该分享链接将立即失效，已拿到链接的人无法再访问。": "The share link stops working immediately for everyone.",
    "已有巡检在进行中，本次请求被跳过——请稍后重试。": "A verify run is in progress, this request was skipped; retry later.",
    "已保留断点，重试将从断点继续（不重下已完成块）": "Breakpoint kept, retry resumes instead of restarting",
    "把已完成的产物归档为压缩包（允许部分）": "Archive finished artifacts into an archive (partial allowed)",
    "按转存目标或原始链接重新下载": "Re-download from the transfer target or the original link",
    "填写处置说明后关闭该事项（写入审计）": "Close the item with a note (written to audit)",
    "复制类型/路径/说明/尝试次数，粘贴给同事或工单": "Copy type/path/detail/attempts for a colleague or ticket",
    "换链接重试需要提供新的下载链接": "Retrying with a new link requires a new download URL",
    "输入新的下载链接（同名文件；断点可能不适用）": "Enter a new download link (same name; breakpoint may not apply)",
    "将覆盖目标位置已存在的文件（无备份、不可撤销）": "This OVERWRITES the existing file (no backup, irreversible)",
    "请先在右上角选择具体卷（「全部卷」是多卷聚合视图，无法确定目标卷）": "Pick a specific volume first (\"All volumes\" is an aggregate view with no single target)",
    "卷是存储的落点；上传前至少需要一个": "A volume is where data lands, you need one before uploading",
    "存储审查与上传异常会登记在这里": "Storage audits and upload failures are recorded here",
    "释放空间；删除不可恢复": "Free up space; deletion is permanent",
    "已登录 · Key": "Signed in · Key",
    "已配置（SproxySig）": "Configured (SproxySig)",
    "v2toast 未装配": "v2toast is not wired",
    "[v2toast 未装配]": "[v2toast is not wired]",
    "files.js 需要 shared/format.js（请在之前加载）": "files.js requires shared/format.js (load it first)",
    "auth.js 需要 shared/creds.js（请在之前加载）": "auth.js requires shared/creds.js (load it first)",
    "如需使用，请在服务端配置 sync（同步并发与远端）后重启。": "To use it, configure sync (concurrency and remotes) on the server and restart.",
    "与同步任务同一开关，配置 sync 后可用。": "Same switch as sync tasks; available after configuring sync.",
    "任务不存在（可能已被删除）": "Task does not exist (it may have been deleted)",
    "任务组已创建但未能读回": "Task group was created but could not be read back",
    "任务已提交但未能读回": "Task was submitted but could not be read back",
    "内容不存在（可能已被删除）": "Content does not exist (it may have been deleted)",
    "冲突处理方式不合法": "Invalid conflict resolution mode",
    "冲突处理选项不合法": "Invalid conflict resolution option",
    "冲突记录不存在（可能已解决）": "Conflict record does not exist (it may already be resolved)",
    "卷名不合法": "Invalid volume name",
    "卷名非法": "Illegal volume name",
    "卷是封装卷的底层卷": "This volume backs an enclosure volume",
    "卷被活跃同步任务引用": "The volume is referenced by an active sync task",
    "同名用户卷已存在": "A user volume with that name already exists",
    "名称与类型都必须填写": "Both name and type are required",
    "名称必须填写": "Name is required",
    "手动解决冲突时必须填写内容": "Manual conflict resolution requires content",
    "文件名不能为空": "Filename must not be empty",
    "无效请求体": "Invalid request body",
    "没有需要更新的内容": "Nothing to update",
    "空请求体": "Empty request body",
    "该卷是封装卷的底层卷，不能直接操作": "This volume backs an enclosure and cannot be operated on directly",
    // 云端任务动作（文案定义在 v2 复用的 `web/static/cloud-tasks.js` —— **不在** v2 目录下，
    // 但 v2 页面直接渲染这些按钮 ⇒ 英文模式必须可译。实测由
    // `TestV2I18n_NoChineseWithRealDataInEnglish` 抓出：5 个按钮全是中文。）
    "续传下载": "Resume download",
    "仅重做转存": "Redo transfer only",
    "换源重试": "Retry with another source",
    "清残留重下": "Clear partial and redownload",
    "覆盖转存": "Overwrite transfer",
    "换链接重试": "Retry with a new link",
    "保留已下载部分，从断点继续": "Keep the downloaded part and resume from the breakpoint",
    "产物已完整，只重跑转存": "Output is complete; redo only the transfer",
    "产物已清理": "Output cleaned up",
    "产物已按保留策略清理（记录保留）；需要内容请用「换链接重下」": "Output was cleaned up by the retention policy (record kept); provide a new link to re-download",
    "切换到下一个备选源": "Switch to the next candidate source",
    "删除产物与断点，从零重下": "Delete output and checkpoint, then download from scratch",
    "目标已存在时覆盖写入（显式 opt-in）": "Overwrite when the target exists (explicit opt-in)",
    "提供新的源 URL（保留断点）": "Provide a new source URL (checkpoint kept)",
    // 任务详情**字段栅格**（同样定义在 `web/static/cloud-tasks.js`，v2 直接渲染）。
    // 实测（2026-12-12）：英文模式下详情面板有 23 处中文残留 —— 字段标签、阶段条与三处长句说明。
    "任务 ID": "Task ID",
    "文件名": "Filename",
    "状态": "Status",
    "产物": "Output",
    "保留（按保留期自动清理）": "Kept (auto-cleaned after the retention period)",
    "记录保留至": "Record kept until",
    "体积": "Size",
    "已下载": "Downloaded",
    "进度": "Progress",
    "当前阶段": "Current stage",
    "最后阶段": "Last stage",
    "尝试次数": "Attempts",
    "失败类别": "Failure class",
    "失败原文": "Failure message",
    "部分产物": "Partial output",
    "源 URL": "Source URL",
    "转存目标": "Transfer target",
    "落点": "Location",
    "校验和": "Checksum",
    "创建时间": "Created",
    "更新时间": "Updated",
    "未知（查看错误详情）": "Unknown (see the failure message)",
    // 回收站计数 / 缓存池面板（定义在 v2/trash.js 与共享的 web/static/cache-pools.js）。
    // 实测（2026-12-12）：这些**拼接句**在英文模式下原样残留中文。
    "{{n}} / {{total}} 项（卷 {{vol}}）": "{{n}} / {{total}} items (volume {{vol}})",
    "{{n}} 项": "{{n}} items",
    "{{name}}（{{reason}}）": "{{name}} ({{reason}})",
    "{{label}}：已处理 {{ok}}/{{total}} 个任务": "{{label}}: processed {{ok}}/{{total}} tasks",
    "{{base}}；失败 {{names}}{{more}}": "{{base}}; failed: {{names}}{{more}}",
    "（另有 {{n}} 项）": "({{n}} more)",
    "取消失败": "Cancel failed",
    "批量重试": "Batch retry",
    "最近操作：": "Recent actions: ",
    "批量重试 {{n}} 项（提交中）": "Batch retry: {{n}} task(s) submitting",
    "批量取消 {{n}} 项（提交中）": "Batch cancel: {{n}} task(s) submitting",
    "{{label}} {{ok}}/{{total}} 个任务": "{{label}} {{ok}}/{{total}} tasks",
    "{{label}} {{ok}}/{{total}} 个任务 · 失败 {{n}}": "{{label}} {{ok}}/{{total}} tasks · {{n}} failed",
    "导入 TSV · 重试 {{ok}}/{{total}}": "Import TSV · retried {{ok}}/{{total}}",
    "批量取消": "Batch cancel",
    "已重命名 {{n}} 项": "Renamed {{n}} items",
    "正在暂停 {{name}}": "Pausing {{name}}",
    "已暂停 {{name}}": "Paused {{name}}",
    "继续上传 {{name}}": "Resuming {{name}}",
    "已取消上传 {{name}}": "Upload canceled: {{name}}",
    "重命名 {{ok}}/{{total}} 项成功，{{n}} 项失败": "Renamed {{ok}}/{{total}}; {{n}} failed",
    "；另有 {{n}} 项": "; {{n}} more",
    "落盘 {{n}} 次（峰值 {{peak}}，快照 {{snap}} 次 / 峰值 {{snapPeak}}）": "Flushed {{n}}× (peak {{peak}}); snapshots {{snap}}× (peak {{snapPeak}})",
    "淘汰 {{rounds}} 轮 / {{entries}} 条（峰值 {{peak}}）": "Evicted {{rounds}} rounds / {{entries}} entries (peak {{peak}})",
    "{{base}}（不可用）": "{{base}} (unavailable)",
    "需管理员": "Admin only",
    "请填写前缀或后缀（两者不能同时为空）": "Enter a prefix or a suffix (they cannot both be empty)",
    "请先选择具体卷再上传（「全部卷」是多卷聚合视图，无法确定目标卷）": "Select a specific volume first (\"All volumes\" is an aggregate view, so the target is ambiguous)",
    "配置文件声明": "Declared in config file",
    // `errText` 的 `标签：原因` 组合（整句优先翻译；见 error-text.format 的「整句优先」）
    "凭据清单读取：当前凭据不足或已失效": "Reading credentials: insufficient or expired",

    "暂无分块状态（下载开始后按 1MiB 小块显示）": "No chunk status yet (1 MiB chunks appear once the download starts)",
    "cloud 桶临时目录（未转存；删除任务或到期即清理）": "cloud bucket temp dir (not transferred; cleared when the task is deleted or expires)",
    "确认覆盖写入？": "Overwrite the existing file?",
    "覆盖写入": "Overwrite",
    "将覆盖目标位置已存在的文件（无备份、不可撤销）": "This will overwrite the existing file at the target (no backup, irreversible)",
    "分区": "Sections",
    "按功能分组": "grouped by purpose",
    "总览": "Overview",
    "业务": "Business",
    "存储": "Storage",
    "健康": "Health",
    "降级": "Degraded",
    "可用": "Available",
    "目录元信息冲突": "Directory metadata conflict",
    "旧目录元信息删除失败": "Failed to remove stale directory metadata",
    "旧分块删除失败": "Failed to remove stale chunk",
    "容器未索引": "Container not indexed",
    "上传失败": "Upload failed",
    "分块校验值未收敛": "Chunk checksum not converged",
    "分块待确认": "Chunk awaiting confirmation",
    "分块读取失败": "Chunk read failed",
    "卷元信息无法解密": "Volume metadata undecryptable",
    "文件分块缺失": "File chunk missing",
    "校验段(parity)缺失": "Parity segment missing",
    "残留元信息(索引外)": "Stray metadata (not indexed)",
    "缺块(无法归因)": "Missing chunk (unattributed)",
    "目录容器重复": "Duplicate directory container",
    "云端下载失败": "Cloud download failed",
    "其他": "Other",
    "待处理": "Pending",
    "重试中": "Retrying",
    "已解决": "Resolved",
    "需人工处理": "Needs manual action",
    "成功": "Success",
    "已拒绝": "Denied",
    "失败": "Failed",
    "进行中": "In progress",
    "已忽略": "Ignored",
    "不可用": "Unavailable",
    "陈旧": "Stale",
    "网络": "Network",
    "分享链接": "Shared links",
    "目标路径已存在": "Target path already exists",
    "目标路径已被同名文件占用": "Target path is occupied by a file with the same name",
    "目标已存在": "Target already exists",
    "换一个名称，或先删除/重命名目标。": "Choose another name, or delete/rename the target first.",
    "该名称已被文件占用": "That name is taken by a file",
    "换一个目录名，或先删除同名文件。": "Choose another directory name, or delete the file with that name first.",
    "源文件不存在": "Source file does not exist",
    "刷新列表后重试（可能已被移动或删除）。": "Refresh and retry (it may have been moved or deleted).",
    "存储配额不足": "Storage quota exceeded",
    "清理回收站/历史版本，或联系管理员扩容后重试。": "Empty the trash or delete old versions, or ask an admin to raise the quota, then retry.",
    "目标目录配额不足": "Target directory quota exceeded",
    "清理该目录下的文件或提高配额后重试。": "Remove files in that directory or raise the quota, then retry.",
    "外部存储不可达": "External storage unreachable",
    "检查该卷的后端地址/凭据与网络连通性，恢复后重试。": "Check the volume's backend address/credentials and network connectivity, then retry.",
    "该接口不存在": "This endpoint does not exist",
    "可能是服务端版本较旧、或该功能未启用；升级服务端或检查对应配置后重试。": "The server may be an older version, or the feature is disabled; upgrade the server or check the related config and retry.",
    "该接口不接受此操作": "This endpoint does not accept this operation",
    "服务端版本可能较旧（方法/路径已变更）；升级服务端后重试。": "The server may be an older version (method/path changed); upgrade the server and retry.",
    "该功能未启用": "This feature is not enabled",
    "需要在服务端开启对应能力（配置项见 docs/config.md）后重启。": "Enable the corresponding capability on the server (see docs/config.md) and restart.",
    "该功能当前不可用": "This feature is currently unavailable",
    "服务端该能力未装配或正在重启，稍后重试。": "The capability is not assembled or the server is restarting; retry later.",
    "服务端内部错误": "Server internal error",
    "若持续出现请查看服务端日志。": "Check the server logs if this persists.",
    "Hub 未启用": "Hub is not enabled",
    "Hub 未启用（在配置里设 hub.enabled: true 后重启）": "Hub is not enabled (set hub.enabled: true in the config and restart)",
    "未保存的改动": "Unsaved changes",
    "存储卷": "Storage volume",
    "封装卷": "Wrapper volume",
    "无排队观测：该账号可访问的卷未启用等待队列。": "No queue visibility: the volumes this account can access do not enable the wait queue.",
    "等待队列（# 个卷）": "Wait queue (# volumes)",
    "当前等待：#": "waiting now: #",
    "历史峰值：#": "peak: #",
    "累计获取：#": "granted: #",
    "超时：#": "timed out: #",
    "已取消：#": "canceled: #",
    "队列满拒绝：#": "rejected (queue full): #",
    "超容量拒绝：#": "rejected (too large): #",
    "累计等待：# 毫秒": "total wait: # ms",
    "累计等待：# 秒": "total wait: # s",
    "累计等待：# 分钟": "total wait: # min",
    "累计等待：# 小时": "total wait: # h",
    "等待队列（": "Wait queue (",
    "个卷）": " volumes)",
    "当前等待：": "waiting now: ",
    "历史峰值：": "peak: ",
    "累计获取：": "granted: ",
    "超时：": "timed out: ",
    "已取消：": "canceled: ",
    "队列满拒绝：": "rejected (queue full): ",
    "超容量拒绝：": "rejected (too large): ",
    "累计等待：": "total wait: ",
    "毫秒": "ms",
    "秒": "s",
    "存储卷": "Storage volume",
    "封装卷": "Wrapper volume",
    "无排队观测：该账号可访问的卷未启用等待队列。": "No queue visibility: the volumes this account can access do not enable the wait queue.",
    "等待队列（": "Wait queue (",
    " 个卷）": " volumes)",
    "当前等待 ": "waiting now ",
    "历史峰值 ": "peak ",
    "累计获取 ": "granted ",
    "超时 ": "timed out ",
    "取消 ": "canceled ",
    "队列满拒绝 ": "rejected (queue full) ",
    "超容量拒绝 ": "rejected (too large) ",
    "累计等待 ": "total wait ",
    "该卷正被同步任务使用，请先取消任务": "The volume is in use by a sync task, cancel the task first",
    "请求内容不合法": "Invalid request content",
    "请至少填写一个下载链接": "Provide at least one download link",
    "请至少选择一个要删除的键": "Select at least one key to delete",
    "链接不能为空": "Link must not be empty",
    "高级配置不能为空": "Advanced config must not be empty",
    "extra 不能为空": "extra must not be empty",
    "filename 不能为空": "filename must not be empty",
    "url 不能为空": "url must not be empty",
    "name 必填": "name is required",
    "name/type 必填": "name/type are required",
    "mode 非法": "Illegal mode",
    "choice 仅支持": "choice only supports ",
    "manual 解决需显式 content": "manual resolution requires explicit content",
    "--delete 至少指定一个键": "--delete needs at least one key",
    "复制失败：": "Copy failed: ",
    "已复制诊断信息": "Diagnostic info copied",
    "当前环境不允许访问剪贴板（需 https 或浏览器授权），请手动选择文本复制": "Clipboard access is blocked here (needs https or permission), select and copy the text manually",
    "没有可复制的内容": "Nothing to copy",
    "浏览器拒绝了剪贴板访问": "The browser denied clipboard access",
    "，请手动选择文本复制": " , select and copy the text manually",
    "已加载": "Loaded",
    "/ 共": " / of ",
    "条": "entries",
    "项": "items",
    "个任务": "tasks",
    "云端任务 ·": "Cloud task · ",
    "删除的文件可在此恢复；超过 # 天后由服务端自动清理。": "Deleted files can be restored here; the server cleans them up after # days.",

    // ---- 视图自有文案（图形界面各页面） ----
    "/ 不限": " / unlimited",
    "/ 云端任务与任务组": "/ Cloud tasks and groups",
    "/ 可恢复已删除文件": "/ Recoverable deleted files",
    "/ 概览": "/ Overview",
    "JSON 非法：": "Invalid JSON: ",
    "Mesh 状态读取": "Mesh status read",
    "Meta 加载": "Meta load",
    "Secret 卷读取": "Secret volume read",
    "TSV 导入重试": "TSV import retry",
    "api 未装配": "api is not wired",
    "max_size 非法": "Illegal max_size",
    "meta 已保存（": "meta saved (",
    "otpauth 链接": "otpauth link",
    "· 一次性": "· one-time",
    "· 下载": "· download",
    "· 剩余": "· remaining",
    "· 卷": "· volume",
    "· 在线": "· online",
    "· 基线：": "· baseline: ",
    "· 失败": "· failed",
    "· 已失效": "· expired",
    "· 已选": "· selected",
    "· 生效来源：": "· effective source: ",
    "· 转发": "· forwarded",
    "」的文件。": "\" files.",
    "一致": "matches",
    "上传中": "Uploading",
    "上传到": "Upload to ",
    "上传失败": "Upload failed",
    "上传已暂停": "Upload paused",
    "下载链接": "Download link",
    "不符": "mismatch",
    "不符（已隔离）": "mismatch (quarantined)",
    "个可恢复文件": " recoverable files",
    "个失败任务": " failed tasks",
    "个待处理事项": " pending items",
    "主题：": "Theme: ",
    "事项": "Item",
    "事项:": "Item: ",
    "云端任务加载": "Cloud tasks load",
    "亮色": "Light",
    "任务组加载": "Task groups load",
    "任务：": "Task: ",
    "传输": "Transfer",
    "保存失败：": "Save failed: ",
    "保存开关": "Save switch",
    "凭据已保存并通过校验": "Credential saved and verified",
    "凭据校验失败，已回滚：": "Credential verification failed, rolled back: ",
    "凭据清单读取": "Credential list read",
    "分享一个文件": "Share a file",
    "分享列表加载": "Share list load",
    "分块规则": "Chunk rules",
    "分块规则已保存": "Chunk rules saved",
    "分钟": "minutes",
    "切换到亮色主题": "Switch to light theme",
    "切换到暗色主题": "Switch to dark theme",
    "切换到紧凑密度": "Switch to compact density",
    "切换到舒适密度": "Switch to comfortable density",
    "创建中…": "Creating...",
    "创建卷": "Create volume",
    "创建用户卷": "Create user volume",
    "创建第一个卷": "Create your first volume",
    "初始化失败": "Initialisation failed",
    "删除": "Delete",
    "删除 Secret？": "Delete secret?",
    "删除 secret": "Delete secret",
    "删除任务组？": "Delete task group?",
    "删除卷": "Delete volume",
    "删除同步任务？": "Delete sync task?",
    "删除所选": "Delete selected",
    "删除用户卷": "Delete user volume",
    "删除用户卷？": "Delete user volume?",
    "删除的文件可在此恢复；超过": "Deleted files can be restored here; after ",
    "删除该版本？": "Delete this version?",
    "删除默认方式已保存：": "Default delete mode saved: ",
    "加载": "Load",
    "卷:": "Volume: ",
    "卷列表读取": "Volume list read",
    "卷名称必填": "Volume name is required",
    "这个文件名已在另一个卷里使用": "This file name is already used in another volume",
    "多卷部署下文件名全局唯一：改名后重试，或先删除/移走原卷里的同名文件。": "With multiple volumes a file name is globally unique: rename and retry, or delete/move the same-named file in the other volume first.",
    "目标卷已有同名文件": "The target volume already has a file with this name",
    "同名文件已存在于卷": "Same-named file exists in volume",
    "已存在同名文件": "A file with this name already exists",
    "换一个文件名，或先删除/重命名目标卷里的同名文件。": "Use a different file name, or delete/rename the existing file in the target volume first.",
    "请填写必填字段：": "Fill in the required fields: ",
    "{{count}} 项文件位于不支持回收站的卷（加密/远端卷），无法移入回收站。是否彻底删除？此操作不可恢复。": "{{count}} file(s) are on a volume without a trash (encrypted/remote), so they cannot be moved to trash. Delete them permanently? This cannot be undone.",
    "{{name}} 位于不支持回收站的卷（加密/远端卷），无法移入回收站。是否彻底删除？此操作不可恢复。": "{{name}} is on a volume without a trash (encrypted/remote), so it cannot be moved to trash. Delete it permanently? This cannot be undone.",
    "卷详情 ·": "Volume detail · ",
    "及其元数据，不可恢复。": " and its metadata, permanently.",
    "口令": "Password",
    "另有": "and ",
    "只能包含字母、数字、- 和 _，长度 #–#": "Only letters, digits, - and _, length #–#",
    "只读": "Read-only",
    "合并失败": "Merge failed",
    "同步中": "Syncing",
    "同步任务加载": "Sync tasks load",
    "后由服务端自动清理。": " the server cleans them up automatically.",
    "启用本地缓存": "Enable local cache",
    "启用（保留": "Enabled (keep ",
    "响应不是合法 JSON": "Response is not valid JSON",
    "回收站已清空": "Trash emptied",
    "回收站本来就是空的": "Trash was already empty",
    "部分卷读取失败，结果可能不完整：": "Some volumes could not be read; results may be incomplete: ",
    "（可稍后点「刷新」重试）": " (retry with Refresh later)",
    "部分卷读取失败，结果可能不完整（可稍后点「刷新」重试）":
      "Some volumes could not be read; results may be incomplete (retry with Refresh later)",
    "搜索结果达到上限已截断，可缩小关键词或指定卷后重试":
      "Search hit the result limit and was truncated; narrow the query or pick a volume",
    "（统计不完整，实际可能更多）": " (incomplete statistics — actual may be higher)",
    "统计不完整：": "Statistics incomplete: ",
    "审计历史读取不完整": "Audit history is incomplete",
    "还有更早的审计记录（当前只显示最近 ": "Older audit records exist (showing latest ",
    "未知（该卷暂无用量来源）": "Unknown (no usage source for this volume)",
    "（结果可能缺少部分事件）": " (some events may be missing)",
    " 条）——可缩小时间范围或增大 limit": " only) — narrow the time range or raise limit",
    "审计历史读取不完整：": "Audit history is incomplete: ",
    "还有更早的审计记录（当前只显示最近": "Older audit records exist (showing latest ",
    "条）——可缩小时间范围或增大 limit": " only) — narrow the time range or raise limit",
    "审计历史读取不完整（结果可能缺少部分事件）":
      "Audit history is incomplete (some events may be missing)",
    "有未保存的改动，已保留你的输入（点「重新载入」可丢弃改动并刷新）":
      "Unsaved changes kept — your input was not overwritten (use \"Reload\" to discard and refresh)",
    "回收站读取": "Trash read",
    "在预览器中打开已完成文件": "Open finished file in the previewer",
    "处理": "Process",
    "处置说明（必填）": "Resolution note (required)",
    "复制": "Copy",
    "失败：": "Failed: ",
    "字节（0 = 不限制）": "bytes (0 = unlimited)",
    "存在待补传副本": "Pending-upload copies exist",
    "完整": "intact",
    "审计": "Audit",
    "审计读取": "Audit read",
    "密钥": "Key",
    "密钥只显示一次": "The key is shown once",
    "导入 TSV · 重试": "Import TSV · retry",
    "导出": "Export",
    "将覆盖目标位置已存在的文件（无备份、不可撤销）": "This OVERWRITES the existing file (no backup, irreversible)",
    "将清空全部卷的回收站条目，此操作不可撤销。": "This empties the trash for ALL volumes and cannot be undone.",
    "小时": "hours",
    "尚未完成": "not finished",
    "尝试:": "Attempts: ",
    "巡检": "Verify",
    "巡检中…": "Verifying...",
    "工作区": "Workspace",
    "已上传": "Uploaded",
    "已全选": "All selected",
    "已切换到 {{name}}": "Switched to {{name}}",
    "前往 系统": "Go to System",
    "展开全部 {{n}} 层路径": "Show all {{n}} path levels",
    "文件详情分区": "File details sections",
    "开始上传 {{name}}": "Uploading {{name}}",
    "已上传 {{name}}": "Uploaded {{name}}",
    "上传失败 {{name}}": "Upload failed: {{name}}",
    "扫描中…": "Scanning...",
    "{{n}} 次": "{{n}} times",
    "重复发现": "Recurrences",
    "首次发现": "First seen",
    "下次重试": "Next retry",
    "自动重试: 不会（需人工处理）": "Auto retry: never (needs manual handling)",
    "解决于": "Resolved at",
    "来源": "Source",
    "事项": "Issue",
    "错误": "Error",
    "任务": "Task",
    "处置说明": "Resolution note",
    "重建索引并重试": "Rebuild index and retry",
    "没有匹配「{{q}}」的文件。若刚上传过，索引可能尚未包含它 —— 可重建索引后重试。": "No files match \"{{q}}\". If you just uploaded it, the index may not include it yet — rebuild the index and retry.",
    "全选当前页任务": "Select all tasks on this page",
    "全选当前页任务（共 {{n}} 项）": "Select all tasks on this page ({{n}})",
    "已全选当前页任务": "Selected all tasks on this page",
    "已取消选择当前页任务": "Cleared the current page selection",
    "已全选当前页 {{n}} 个任务": "Selected all {{n}} tasks on this page",
    "打包中…": "Archiving...",
    "巡检被跳过：已有一次巡检在进行中": "Verify skipped: another run is already in progress",
    "巡检完成：核对 {{n}} 项，一致 {{ok}}，不符 {{bad}}，缺失 {{miss}}": "Verify finished: {{n}} checked, {{ok}} OK, {{bad}} mismatched, {{miss}} missing",
    "巡检完成：核对 {{n}} 项，一致 {{ok}}，不符 {{bad}}，缺失 {{miss}}，跳过租户 {{skip}}": "Verify finished: {{n}} checked, {{ok}} OK, {{bad}} mismatched, {{miss}} missing, {{skip}} tenants skipped",
    "已创建 secret": "Secret created",
    "已创建分享": "Share created",
    "已创建分享，链接已加入下方列表": "Share created; the link is in the list below",
    "已创建任务组：": "Task group created: ",
    "已创建卷": "Volume created",
    "已创建同步任务": "Sync task created",
    "已创建目录": "Folder created",
    "已创建链式下载组：": "Chain download group created: ",
    "已创建：": "Created: ",
    "已删除": "Deleted",
    "已删除 v": "Deleted v",
    "已删除卷": "Volume deleted",
    "已删除同步任务": "Sync task deleted",
    "已删除组": "Group deleted",
    "已刷新": "Refreshed",
    "已刷新全部卷": "All volumes refreshed",
    "已刷新卷状态": "Volume state refreshed",
    "已取消选择": "Selection cleared",
    "已处理": "Processed",
    "已处理任务": "Processed tasks",
    "已导出审计 JSON": "Audit JSON exported",
    "已开始下载": "Download started",
    "已开始下载归档（": "Started downloading archive (",
    "已彻底删除": "Permanently deleted",
    "已恢复": "Restored",
    "已恢复 v": "Restored v",
    "已打包": "Archived",
    "已执行：": "Done: ",
    "已提交重试": "Retry submitted",
    "已撤销": "Revoked",
    "已撤销分享": "Share revoked",
    "已暂停 ·": "Paused · ",
    "已标记解决": "Marked resolved",
    "已清空": "Emptied",
    "已清空 # 个条目": "Emptied # items",
    // 片段词条：视图里以 `已清空 N 个条目` 拼接（N 是变量）⇒ 门禁按片段校验。
    "个条目": " items",
    "已登录": "Signed in",
    "已触发存储审查": "Storage audit triggered",
    "已踢出节点": "Node kicked",
    "已退出登录": "Signed out",
    "已退出（凭据已清除）。": "Signed out (credential cleared).",
    "已选择": "Selected",
    "强制丢弃": "Force discard",
    "当前不可用": "Currently unavailable",
    "当前没有已登记凭据。": "No credentials registered yet.",
    "彻底删除": "Delete permanently",
    "彻底删除？": "Delete permanently?",
    "快捷键帮助已关闭": "Shortcut help closed",
    "快捷键帮助已打开": "Shortcut help opened",
    "恢复": "Restore",
    "我已备份": "I have backed it up",
    "打包": "Archive",
    "打包下载": "Download as archive",
    "打包全部": "Archive all",
    "打包已完成": "Archiving finished",
    "批量": "Bulk",
    "批量重命名": "Bulk rename",
    "损坏": "damaged",
    "换链接重试": "Retry with a new link",
    "排队": "Queued",
    "排队中": "Queued",
    "排队中…": "Queued...",
    "控制台": "Console",
    "控制台分区：": "Console section: ",
    "搜索": "Search",
    "撤销": "Revoke",
    "撤销分享？": "Revoke share?",
    "撤销后链接立即失效。": "The link stops working immediately after revoking.",
    "操作失败：": "Operation failed: ",
    "改为直接删除": "Switch to permanent delete",
    "改为直接删除？": "Switch to permanent delete?",
    "整组重试": "Retry whole group",
    "断点": "breakpoint",
    "新增规则": "Add rule",
    "新建 Secret": "New secret",
    "新建目录": "New folder",
    "旧版": "Legacy",
    "暂停": "Pause",
    "暂无分享链接。": "No share links yet.",
    "暗色": "Dark",
    "最近:": "Recent: ",
    "有": "has ",
    "有效期": "Expires",
    "未知错误": "Unknown error",
    "未运行": "Not running",
    "未采样": "Not sampled",
    "本地缓存": "Local cache",
    "条（": "entries (",
    "条：": "entries: ",
    "来源:": "Source: ",
    "查看": "View",
    "标记解决": "Mark resolved",
    "次": "times",
    "正在校验凭据…": "Verifying credential...",
    "水印": "Watermark",
    "没有匹配「": "No matches for \"",
    "没有匹配的命令": "No matching commands",
    "没有需要保存的变更。": "No changes to save.",
    "注册": "Register",
    "浏览器拒绝写入会话存储：": "The browser refused to write session storage: ",
    "清理回收站": "Clean up trash",
    "清空": "Empty",
    "清空卷": "Empty volume",
    "清空回收站？": "Empty trash?",
    "清空本地缓存": "Clear local cache",
    "清空缓存": "Clear cache",
    "清除": "Clear",
    "版本加载": "Version load",
    "版）": " version)",
    "生成中…": "Generating...",
    "生成带口令/有效期的链接": "Create a link with password / expiry",
    "登录中…": "Signing in...",
    "登录成功（会话到期": "Signed in (session expires ",
    "登录模块未加载": "The login module failed to load",
    "目录": "Folder",
    "直接删除": "Delete permanently",
    "确定": "OK",
    "确认": "Confirm",
    "确认覆盖写入？": "Confirm overwrite?",
    "秒": "seconds",
    "第": "Page ",
    "系统": "System",
    "运维": "Operations",
    "紧凑": "Compact",
    "统计读取中…": "Reading stats...",
    "统计读取失败：": "Stats read failed: ",
    "继续": "Resume",
    "继续保存？": "Continue saving?",
    "缓存开关已保存": "Cache switch saved",
    "缓存池：": "Cache pool: ",
    "缺失": "missing",
    "自动刷新已关闭": "Auto refresh turned off",
    "舒适": "Comfortable",
    "行：": "rows: ",
    "表格密度：": "Table density: ",
    "覆盖写入": "Overwrite",
    "规则条数": "Rule count",
    "让引擎再试一次": "Let the engine retry",
    "说明:": "Detail: ",
    "读/隔离失败": "Read/quarantine failed",
    "读取卷详情": "Reading volume detail",
    "超过上限": "over the limit",
    "路径:": "Path: ",
    "路径正则": "Path regex",
    "跳过租户": "Skipped tenants",
    "踢出": "Kick",
    "踢出节点？": "Kick node?",
    "软删进回收站": "Soft delete to trash",
    "运行中": "Running",
    "通知读取": "Notification read",
    "配置已更新": "Config updated",
    "配置读取": "Config read",
    "重命名": "Rename",
    "重命名所选": "Rename selected",
    "重复发现:": "Duplicates found: ",
    "重试、换源或查看失败原因": "Retry, switch source, or check the failure reason",
    "重试失败项": "Retry failed items",
    "链式下载完成：全部": "Chain download finished: all",
    "链接已复制": "Link copied",
    "链接已复制（需口令）": "Link copied (password required)",
    "错误": "Error",
    "错误:": "Error: ",
    "隧道开关已保存": "Tunnel switch saved",
    "页 ·": " · ",
    "项…": "items...",
    "项就绪": "items ready",
    "项（卷": "items (volume ",
    "项（提交中）": "items (submitting)",
    "项（部分失败）": "items (partially failed)",
    "项）": "items)",
    "预览已完成": "Preview finished",
    "预览模块不可用": "The preview module is unavailable",
    "（已跳过二次确认）": " (confirmation skipped)",
    "（登记": " (recorded ",
    "共 ": "total ",
    "天": " days",
    "共": "total",
    "authHeaders 需要 signFn": "authHeaders requires signFn",
    "至少一个下载链接": "At least one download link is required",
    "选择任务": "Select tasks",
    "分块进度": "Chunk progress",
    "阶段时间轴": "Stage timeline",
    "TSV 中没有可导入的 id/url 行": "No importable id/url rows in the TSV",
    "剪贴板不可用": "Clipboard unavailable",
    "该事项缺少可重试的来源": "This item has no retryable source",
    "事项未记录任务 ID，无法打包": "The item has no task ID, cannot archive",
    "事项未记录任务 ID，无法预览": "The item has no task ID, cannot preview",
    "没有可导出的条目": "No entries to export",
    "请填写处置说明": "A resolution note is required",
    "待处理事项加载": "Pending items load",
    "存储统计尚未完成首次扫描，稍后刷新。": "Storage stats have not finished their first scan, refresh later.",
    "统计加载": "Stats load",
    "卷加载": "Volume load",
    "扫描": "Scan",
    "请先选择具体卷再用上传（「全部卷」是多卷聚合视图，无法确定上传目标）": "Pick a specific volume before uploading (\"All volumes\" is an aggregate view with no single target)",
    "请先选择具体卷再新建目录（「全部卷」是多卷聚合视图，无法确定创建位置）": "Pick a specific volume before creating a folder (\"All volumes\" is an aggregate view)",
    "请选择文件（目录请用行内「重命名」，批量仅对文件生效）": "Select files (use the row-level Rename for folders; bulk only applies to files)",
    "请填写前缀或后缀": "Provide a prefix or a suffix",
    "重命名成功": "Renamed",
    "正在打包目录…": "Archiving folder...",
    "正在打包": "Archiving",
    "暂无历史版本（需服务端开启 versioning）。": "No previous versions yet (enable versioning server-side).",
    "已创建，但响应中没有 token": "Created, but the response carried no token",
    "选择": "Select",
    "修改": "Modified",
    "重试下载": "Retry download",
    "复制诊断": "Copy diagnostics",
    "未注册任何通知渠道（服务端 notify.channels 为空）。": "No notification channels registered (server notify.channels is empty).",
    "IndexedDB 不可用": "IndexedDB unavailable",
    "续传": "Resume",
    "TOTP 密钥（Base32，录入 Authenticator）": "TOTP key (Base32, add to your authenticator)",
    "个任务 ·": " tasks · ",
    "已取消组": "Group cancelled",
    "已提交整组重试": "Whole-group retry submitted",
    "已提交重试失败项": "Failed items resubmitted for retry",
    "链式下载未全部完成（失败": "Chain download incomplete (failed ",
    "项），请重试失败项或打包已完成": " items), retry the failed items or archive the finished ones",
    "组名不能为空": "Group name must not be empty",
    "已取消同步": "Sync cancelled",
    "请填写远端节点": "Remote node is required",
    "按「路径正则 + 体积区间」选择块级模式：single = 整文件单块（# 个底层 blob，需给 max_size）；": "Block mode is chosen by \"path regex + size range\": single = one blob for the whole file (needs max_size);",
    "random = 卷默认变长分块。规则只影响新写入的文件，不会重写已存在文件。": "random = the volume default variable chunking. Rules only affect newly written files, existing files are not rewritten.",
    "优先级": "Priority",
    "mode 非法（须为 single 或 random）": "Illegal mode (must be single or random)",
    "min_size 非法": "Illegal min_size",
    "min_size 大于 max_size": "min_size is greater than max_size",
    "single 模式需给 max_size（否则整文件单块会让内存峰值不可控）": "single mode requires max_size (a single whole-file blob makes the memory peak unbounded)",
    "个任务 · ": " tasks · ",
    "用户卷读取": "User volume read",
    "累计上传": "Total uploaded",
    "自服务启动以来的上传量": "Uploaded since the server started",
    "累计下载": "Total downloaded",
    "自服务启动以来的下载量": "Downloaded since the server started",
    "磁盘": "Disk",
    "（剩余 ": " (free ",
    "物理磁盘水位（与上面的配额用量是两回事）": "Physical disk usage (separate from the quota usage above)",
    "统计快照：": "Stats snapshot: ",
    "（磁盘水位实时；存储用量按快照）": " (disk waterline is live; storage usage follows the snapshot)",
    "disk": "Disk",
    "首次发现：": "First seen: ",
    "已存在": "Exists for ",
    "下次自动重试：": "Next auto retry: ",
    "不会自动重试（需人工处理）": "No automatic retry (needs manual handling)",
    "解决于：": "Resolved at: ",
    "处置说明：": "Resolution: ",
    " 秒": " s",
    " 分钟": " min",
    " 小时 ": " h ",
    " 天 ": " d ",
    "我的配额": "My quota",
    "按卷明细（未知值不显示成 0）": "Per-volume detail (unknown is never shown as 0)",
    "占比": "Usage",
    "配额读取": "Quota read",
    "没有配额数据": "No quota data",
    "该账号在所有可访问卷上都没有每用户配额权威。": "This account has no per-user quota authority on any accessible volume.",
    "未知": "Unknown",
    "该卷没有针对当前账号的配额权威（未装配配额层或未登记）": "No per-user quota authority for this account on this volume (no quota layer or not registered)",
    "当前配额汇总不完整（部分卷无权威数据），带「≥」的值为下界。": "Quota totals are incomplete (some volumes lack authority); values marked with \"≥\" are lower bounds.",
    " / 不限": " / unlimited",
    "同步冲突": "Sync conflicts",
    "自动合并失败的文件，需要人工选择采用哪一侧": "Files that failed automatic merge; pick a side manually",
    "我方": "Ours",
    "对方": "Theirs",
    "采用我方": "Use ours",
    "采用对方": "Use theirs",
    "解决冲突？": "Resolve conflict?",
    "采用": "Use",
    "版本覆盖：": " version for: ",
    "同步冲突读取": "Sync conflicts read",
    "暂无未解决冲突": "No unresolved conflicts",
    "同步时自动合并失败的文件会出现在这里。": "Files that failed automatic merge during sync appear here.",
    "冲突": "Conflict",
    "已选 ": "Selected: ",
    "  项": " items",
    "已选": "Selected",
    "取消选择": "Clear selection",
    "跳到主内容": "Skip to main content",
    "尚未运行巡检": "Not run yet",
    "点「开始巡检」会重算每个台账文件的 SHA-256。": "Click \"Start verify\" to recompute the SHA-256 of every ledger file.",
    "AccessKey / Secret 登录": "AccessKey / Secret sign in",
    "Key ID（必填）": "Key ID (required)",
    "TOTP 动态码登录": "TOTP code sign in",
    "上传目标卷": "Target volume",
    "下一步：动态码登录": "Next: sign in with code",
    "仅对远程卷（WebDAV / 百度网盘 / S3 等）有意义；本地 default 卷不需要缓存。可在卷详情→本地缓存中开启或切换缓存池。": "Only applies to remote volumes (WebDAV / Baidu Netdisk / S3, etc.); the local default volume does not need caching. You can enable caching or switch pools later in Volume details → Local cache.",
    "准备存储": "Prepare storage",
    "凭据已失效，请重新登录。": "Credentials have expired; please sign in again.",
    "凭据模块未装配，无法保存。": "Credential module is not loaded; cannot save.",
    "凭据流程未加载，请刷新页面重试。": "Credential flow is not loaded; refresh the page and try again.",
    "可创建密钥与加密卷；也可以先跳过，直接使用默认卷。": "You can create a key and an encrypted volume, or skip and use the default volume.",
    "可选：加密保存重要文件": "Optional: encrypt important files",
    "已完成首次配置，可以开始使用 sproxy": "Initial setup complete; you can start using sproxy",
    "已有密钥 {{s}} 个 · 用户卷 {{v}} 个": "Keys: {{s}} · User volumes: {{v}}",
    "当前会话已通过校验。": "Current session is verified.",
    "当前账号无缓存池管理权限，可稍后让管理员配置。": "This account cannot manage cache pools; ask an administrator to configure one later.",
    "当前身份：{{ak}}": "Current identity: {{ak}}",
    "必做 {{r}}/{{rt}} · 可选 {{o}}/{{ot}}": "Required {{r}}/{{rt}} · Optional {{o}}/{{ot}}",
    "我已备份，继续": "I have backed it up, continue",
    "未检测到默认卷 default，请到卷管理检查配置后重试。": "Default volume default was not detected; check volume management and try again.",
    "检测到已有文件，验证步骤已完成。": "Existing files detected; verification is complete.",
    "登录与身份": "Sign in & identity",
    "登录模块未加载，请改用旧版登录。": "Login module is not loaded; use the legacy UI to sign in.",
    "登录身份：{{ak}} · 可用卷 {{v}} 个 · 缓存池 {{c}} 个": "Identity: {{ak}} · Volumes: {{v}} · Cache pools: {{c}}",
    "请先完成登录与身份。": "Please complete sign-in first.",
    "请在文件页上传任意文件以完成首次引导": "Upload any file on the Files page to finish onboarding",
    "请登录已有账号，或首次注册管理员。首次管理员注册仅限服务器本机回环完成。": "Sign in with an existing account, or register the first administrator. The first administrator registration must be done on the server local loopback.",
    "身份与存储已就绪，可以开始上传和管理文件。": "Identity and storage are ready; you can start uploading and managing files.",
    "远程卷本地缓存": "Remote volume local cache",
    "选择要上传到的卷，然后去文件页上传任意一个文件即可完成引导。": "Choose the target volume, then upload any file on the Files page to finish onboarding.",
    "首次配置已完成": "Initial setup complete",
    "默认卷 default 已就绪，可直接保存文件；无需额外配置即可继续。": "Default volume default is ready; you can save files directly and continue without extra setup.",
    "开始使用 sproxy": "Getting started with sproxy",
    "先完成登录或首次注册，然后确认一个可用卷，并上传第一个文件即可开始使用。": "Sign in or register first, confirm a usable volume, and upload your first file to get started.",
    "已有账号登录": "Sign in with an existing account",
    "首次部署：注册管理员": "First deployment: register administrator",
    "首次管理员注册仅限服务器本机回环完成；若远程注册被拒绝，引导会给出可复制的本机命令。": "The first administrator registration must be completed on the server local loopback; if remote registration is rejected, onboarding shows a copyable local command.",
    "首次引导": "Getting started",
    "首次引导：上传任意文件即可完成配置。": "Getting started: upload any file to finish setup.",
    "打开引导": "Open guide",
    "首次使用引导": "Getting started guide",
    "稍后再说": "Later",
    "引导步骤": "Guide steps",
    "引导步骤内容": "Guide step content",
    "打开首次使用引导": "Open getting started guide",
    "切换凭据": "Switch credentials",
    "首次注册": "First registration",
    "登录并继续": "Sign in and continue",
    "动态码登录": "Sign in with code",
    "当前可用卷：{{n}} 个": "Available volumes: {{n}}",
    "创建密钥（可选）": "Create key (optional)",
    "创建加密卷（可选）": "Create encrypted volume (optional)",
    "管理全部卷": "Manage all volumes",
    "去文件页上传": "Go to Files to upload",
    "跳过验证": "Skip verification",
    "当前已有缓存池 {{n}} 个。": "Cache pools available: {{n}}.",
    "去创建缓存池": "Create a cache pool",
    "暂时跳过": "Skip for now",
    "完成并进入 sproxy": "Finish and open sproxy",
    "管理卷": "Manage volumes",
    "凭据管理": "Credential management",
    "输入": "Input",
    "{{label}}（可选）": "{{label}} (optional)",
  };

  /**
   * 静态表头/卡片标题/空态标题的中英替换（原始中文存 dataset.zh，可无损切回）。
   *
   * **必须只改文本节点**：早先直接写 `n.textContent = ...`，会把节点里的**子元素整体删掉**
   * —— 表头里的排序箭头 `<span class="sort-mark">` 就这样被抹掉（切一次语言排序指示就永久消失）。
   * 子元素（label/checkbox/箭头）由各自逻辑维护，翻译只负责文字。
   */
  /**
   * 查词条：先精确匹配；失败则把**数字**归一成 `#` 再匹配，并把原数字按顺序填回译文。
   *
   * 目的：`0 / 0 项`、`第 3 / 7 页`、`节点 5 · 在线 —` 这类「模板 + 数字」文案不该为每种
   * 数量各写一条词典；用 `# / # 项` 一条模板覆盖全部。
   */
  // 拆分式查表的记忆化缓存：同一串文案会被很多节点共用（`共 210 项`、`7 天`…），
  // 逐节点重扫词典代价太高 ⇒ 缓存 + 上限（超出直接清空，避免无界增长）。
  var LOOKUP_CACHE = Object.create(null);
  var LOOKUP_CACHE_MAX = 4000;

  function collapse(s) {
    return String(s).replace(/\s+/g, ' ').trim();
  }

  function lookup(text) {
    var t = text.trim();
    if (ZH2EN[t] != null) { return ZH2EN[t]; }
    var nums = t.match(/[0-9]+(?:\.[0-9]+)?/g) || [];
    var key = t.replace(/[0-9]+(?:\.[0-9]+)?/g, '#');
    var tr = ZH2EN[key];
    if (tr != null) {
      var i = 0;
      return tr.replace(/#/g, function () {
        var v = nums[i] != null ? nums[i] : '#';
        i += 1;
        return v;
      });
    }
    // ②b **分隔符拼接**：`text + ' —— ' + hint`（error-text.format 统一格式）。
    // 两段各自都有词条，但整串查不到 ⇒ 分段翻译再拼回。放在数字分支之前，
    // 因为这种文案可能一个数字都没有。
    var SEP = ' —— ';
    if (t.indexOf(SEP) > 0) {
      var parts = t.split(SEP);
      var trParts = parts.map(function (x) {
        var one = lookup(x);
        return one || x;
      });
      if (LOOKUP_CACHE[t] !== undefined) { return LOOKUP_CACHE[t]; }
      var joined = trParts.join(SEP);
      if (Object.keys(LOOKUP_CACHE).length > LOOKUP_CACHE_MAX) { LOOKUP_CACHE = Object.create(null); }
      LOOKUP_CACHE[t] = joined;
      return joined;
    }
    // ③ **拼接型**文案：`'共 ' + n + ' 项'`、`sec/86400 + ' 天'` —— 整体查不到，
    // 但「最长词条前缀 + 最长词条后缀」都在词典里。这里把它们各自翻译、中间变量原样保留。
    if (!nums.length) {
      // 无数字也可能仍是拼接型：`'已上传 ' + 文件名`（2026-12-03 实测英文模式下漏翻）。
      // 判据：**尾部不含中文**才按前缀翻译 —— 尾部还有中文说明这是一整句，
      // 局部替换只会产出中英混杂（比不翻译更糟）。
      // 注意：本段必须**自包含**（不引用外部变量/函数）——`i18n.test.js` 会切片本函数体
      // 单独求值，任何外部引用都会让那条用例报 ReferenceError（实测过一次）。
      var bestAscii = '';
      for (var pk in ZH2EN) {
        if (!Object.prototype.hasOwnProperty.call(ZH2EN, pk)) { continue; }
        if (pk.length < 2 || pk.length >= t.length) { continue; }
        if (pk.length <= bestAscii.length || t.indexOf(pk) !== 0) { continue; }
        if (/[一-龥]/.test(t.slice(pk.length))) { continue; }
        bestAscii = pk;
      }
      if (!bestAscii) { return ''; }
      var asciiTail = t.slice(bestAscii.length);
      if (!asciiTail.trim()) { return ''; }
      return collapse(ZH2EN[bestAscii] + asciiTail);
    }
    if (LOOKUP_CACHE[t] !== undefined) { return LOOKUP_CACHE[t]; }
    var bestPre = '';
    var bestSuf = '';
    for (var k in ZH2EN) {
      if (!Object.prototype.hasOwnProperty.call(ZH2EN, k)) { continue; }
      if (k.length >= t.length) { continue; }
      if (k.length > bestPre.length && t.indexOf(k) === 0) { bestPre = k; }
      if (k.length > bestSuf.length && t.slice(t.length - k.length) === k) { bestSuf = k; }
    }
    var out = '';
    if (bestPre && bestSuf && bestPre.length + bestSuf.length <= t.length) {
      var mid = t.slice(bestPre.length, t.length - bestSuf.length);
      out = collapse(ZH2EN[bestPre] + ' ' + mid + ' ' + ZH2EN[bestSuf]);
    } else if (bestSuf) {
      // 只有后缀（`7 天`：中间是纯变量）
      out = collapse(t.slice(0, t.length - bestSuf.length) + ' ' + ZH2EN[bestSuf]);
    } else if (bestPre) {
      out = collapse(ZH2EN[bestPre] + ' ' + t.slice(bestPre.length));
    }
    if (Object.keys(LOOKUP_CACHE).length > LOOKUP_CACHE_MAX) { LOOKUP_CACHE = Object.create(null); }
    LOOKUP_CACHE[t] = out;
    return out;
  }

  /** applyTexts 跳过的标签：脚本/样式/文档标题（标题单独处理）。 */
  var SKIP_TAGS = ['SCRIPT', 'STYLE', 'TITLE', 'NOSCRIPT', 'TEXTAREA'];

  /**
   * 前缀感知翻译：`文件将从存储中删除：<文件名>` 这类「固定前缀 + 变量尾部」的文案。
   *
   * 为什么不在 `applyTexts` 里做：那会对**每个元素每次变更**都扫一遍词典（470+ 条 × 每节点），
   * 代价高且容易误伤（任何以某个词条开头的长文本都会被切）。这里只给**明确知道格式**的
   * 调用点用（如确认框 message），代价是每次调用一次线性扫，可控。
   */
  /**
   * fill 用命名占位符替换 `{{name}}`。
   *
   * 为什么需要（2026-12-06，用户裁定「能力要实现，不要为绕开限制而降级文案」）：
   * 带变量的文案此前只能整句固定（`没有匹配的结果`），因为拼接片段既进不了词典也无法翻译
   * （中英语序不同）。用**命名占位符**后，整句仍是词典里的一条，变量在翻译**之后**回填 ——
   * 中文可以写 `没有匹配「{{q}}」的{{label}}`，英文写 `No {{label}} matching "{{q}}"`。
   *
   * @param {string} text 已翻译（或无需翻译）的文本
   * @param {object} [params] 占位符取值
   */
  function fill(text, params) {
    var t = String(text == null ? '' : text);
    if (!params) { return t; }
    Object.keys(params).forEach(function (k) {
      var v = params[k];
      t = t.split('{{' + k + '}}').join(String(v == null ? '' : v));
    });
    return t;
  }

  /**
   * tp 翻译一段**运行时文本**（不是词典 key），可带命名占位符参数。
   *
   * @param {string} text
   * @param {object} [params] 占位符取值（`{{name}}` 形式）
   */
  function tp(text, params) {
    var t = String(text == null ? '' : text);
    if (!t) { return t; }
    // 中文模式：翻译是恒等，但仍要回填占位符（否则界面上会出现字面量 `{{q}}`）。
    if (lang() !== 'en') { return fill(t, params); }
    var exact = lookup(t);
    if (exact) { return fill(exact, params); }
    var bestKey = '';
    for (var k in ZH2EN) {
      if (!Object.prototype.hasOwnProperty.call(ZH2EN, k)) { continue; }
      if (k.length > bestKey.length && t.indexOf(k) === 0) { bestKey = k; }
    }
    if (!bestKey) { return fill(t, params); }
    return fill(ZH2EN[bestKey] + t.slice(bestKey.length), params);
  }

  function applyTexts() {
    var en = lang() === 'en';
    // 覆盖面 = **全部元素**（除外 script/style/title/noscript 与带 data-i18n 的静态词条）。
    //
    // 为什么不枚举标签名：本轮实测漏了 `a` / `p` / `code` / `td` 四种标签
    // （`全部卷` 在 `<a>` 里、`不限` 在 `<td>` 里、接入说明在 `<p>`/`<code>` 里）
    // —— 每次补一类就再漏一类。改用 `*` 是**安全的**：`textOf()` 只取**直属文本节点**，
    // 翻译某个元素永远不会碰它的子元素，所以对容器、叶子都一样正确。
    Array.prototype.forEach.call(document.querySelectorAll('*'), function (n) {
      if (n.hasAttribute('data-i18n')) { return; }
      if (SKIP_TAGS.indexOf(n.tagName) !== -1) { return; }
      // 双向可逆 + 与业务 JS 共存：记录「上次由本函数写入的文本」。
      //  - 当前文本 ≠ 上次写入 ⇒ 是业务 JS 改了（如上传按钮「暂停」↔「继续」、分页「上一页/下一页」）
      //    ⇒ 以新文本为基准重新采集，避免把旧文案还原回去；
      //  - 当前文本 = 上次写入 ⇒ 是我们自己写的，直接用缓存的另一侧，**不得**把它当新基准
      //    （否则切 en 时会把中文缓存覆盖成英文 ⇒ 切回中文丢字，实测 files 34→24）。
      var cur = textOf(n);
      if (!cur.trim()) { return; }   // 复合节点（自身无文字）不参与，避免误写子元素
      // 说明文字常带换行/多空格缩进（HTML 排版），归一后再查表，否则永远命中不了。
      var norm = cur.replace(/\s+/g, ' ').trim();
      if (norm !== cur.trim()) { cur = norm; }
      var last = n.dataset.i18nLast;
      if (last === undefined || cur !== last) {
        n.dataset.zh = cur;
        n.dataset.en = lookup(cur) || '';
        n.dataset.i18nLast = cur;
      }
      var target = en ? (n.dataset.en || n.dataset.zh) : n.dataset.zh;
      if (target != null && target !== cur) {
        setText(n, target);
        n.dataset.i18nLast = target;
      }
    });
  }


  /**
   * 属性文案（`aria-label` / `title` / `placeholder`）+ 主题/密度按钮的状态文案。
   *
   * 为什么必须单独处理：这些字符串**不是文本节点**，`applyTexts` 完全看不到它们 ⇒
   * 英文模式下「无障碍名称 / 悬停提示 / 输入提示」全是中文（实测 63 条）。
   * 对屏幕阅读器用户来说，`aria-label` 才是他们"看到的"内容 —— 不翻译等于没做 i18n。
   *
   * 可逆性与 `applyTexts` 同款：用 `data-i18n-<attr>-last` 记录上次自己写入的值，
   * 业务 JS 改了（如 `title` 显示实时计数）就重采基准，否则用缓存的另一侧。
   */
  var ATTRS = ['aria-label', 'title', 'placeholder'];

  function applyAttrs() {
    var en = lang() === 'en';
    ATTRS.forEach(function (attr) {
      // dataset 的键必须是合法标识符 —— `aria-label` 里面的 `-` 会让 `dataset.zharia-label`
      // 抛 SyntaxError（实测直接把整个 applyAttrs 打断）。这里统一改成驼峰：
      //   `aria-label` → `ariaLabel` ⇒ `zhAriaLabel` / `enAriaLabel` / `i18nAriaLabelLast`
      var camel = attr.replace(/-([a-z])/g, function (_, c) { return c.toUpperCase(); });
      var zhKey = 'zh' + camel.charAt(0).toUpperCase() + camel.slice(1);
      var enKey = 'en' + camel.charAt(0).toUpperCase() + camel.slice(1);
      var lastKey = 'i18n' + camel.charAt(0).toUpperCase() + camel.slice(1) + 'Last';
      Array.prototype.forEach.call(document.querySelectorAll('[' + attr + ']'), function (n) {
        // `data-i18n-skip`：**用户数据**（文件名/路径/任务名）放进 title/aria-label 时绝不翻译 ——
        // 否则一个叫「版本」的文件夹在英文模式下会被改成「Versions」，等于改了数据。
        if (n.hasAttribute('data-i18n-skip')) { return; }
        var cur = n.getAttribute(attr) || '';
        if (!cur.trim()) { return; }
        var last = n.dataset[lastKey];
        if (last === undefined || cur !== last) {
          n.dataset[zhKey] = cur;
          n.dataset[enKey] = lookup(cur) || '';
          n.dataset[lastKey] = cur;
        }
        var target = en ? (n.dataset[enKey] || n.dataset[zhKey]) : n.dataset[zhKey];
        if (target != null && target !== cur) {
          n.setAttribute(attr, target);
          n.dataset[lastKey] = target;
        }
      });
    });
    syncToggleLabels();
  }

  /** 主题/密度切换按钮的 `aria-label` 说明「按下去会变成什么」，随当前状态更新。 */
  function syncToggleLabels() {
    var en = lang() === 'en';
    var theme = document.documentElement.getAttribute('data-theme') === 'dark' ? 'dark' : 'light';
    var dense = document.documentElement.getAttribute('data-density') === 'compact';
    var set = function (id, zhText, enText) {
      var n = document.getElementById(id);
      if (!n) { return; }
      n.setAttribute('aria-label', en ? enText : zhText);
    };
    set('v2-theme-toggle',
      theme === 'dark' ? '切换到亮色主题' : '切换到暗色主题',
      theme === 'dark' ? 'Switch to light theme' : 'Switch to dark theme');
    set('v2-density-toggle',
      dense ? '切换到舒适密度' : '切换到紧凑密度',
      dense ? 'Switch to comfortable density' : 'Switch to compact density');
    // 状态也要能被读屏读到：主题按钮此前**没有** `aria-pressed`（密度有）——
    // 同一对切换按钮两种语义，读屏用户不知道当前是亮还是暗。
    var tb = document.getElementById('v2-theme-toggle');
    if (tb) { tb.setAttribute('aria-pressed', theme === 'dark' ? 'true' : 'false'); }
  }

  /** 节点自身的文本（**只取直属文本节点**）。
   *
   * 绝不能回退到 `textContent`：那会把子元素文本（数字、文件名、按钮文字）一起算进来，
   * 于是「文件数 0 Saved files」这种复合节点会被当成一个新词条、或把整段写坏
   * （实测：KPI 按钮翻成半中半英）。没有直属文本 ⇒ 返回空串 ⇒ 不参与翻译。 */
  function textOf(n) {
    var out = '';
    Array.prototype.forEach.call(n.childNodes, function (c) {
      if (c.nodeType === 3) { out += c.nodeValue; }
    });
    return out;
  }

  /** 只改文本节点：保留所有子元素（箭头、复选框、pill）。 */
  function setText(n, text) {
    var done = false;
    Array.prototype.forEach.call(n.childNodes, function (c) {
      if (done || c.nodeType !== 3) { return; }
      if (!String(c.nodeValue).trim()) { return; }
      c.nodeValue = text;
      done = true;
    });
    if (!done) { n.insertBefore(document.createTextNode(text), n.firstChild); }
  }

  function lang() {
    var v = null;
    try { v = localStorage.getItem(KEY); } catch (e) { v = null; }
    return DICT[v] ? v : 'zh';
  }

  function t(key) {
    var d = DICT[lang()];
    return (d && d[key] != null) ? d[key] : key;
  }

  /**
   * pagingText 生成「第 X / Y 页 · 共 N 项」。
   *
   * 为什么放在 i18n 里而不是视图里（2026-12-05）：这句文案由**多段 + 多个数字**组成，
   * 在视图里写会被拆成 `'第 '` / `' 页 · 共 '` / `' 项'` 这类碎片字面量 —— 既无法整句查表，
   * 也无法翻译（中英语序不同）。让 i18n 拥有这句话，视图只传数字。
   */
  function pagingText(page, pages, total) {
    if (!isFinite(page) || page < 1) { page = 1; }
    if (!isFinite(pages) || pages < 1) { pages = 1; }
    if (!isFinite(total) || total < 0) { total = 0; }
    if (lang() === 'en') {
      return 'Page ' + page + ' / ' + pages + ' · ' + total + ' items';
    }
    return '第 ' + page + ' / ' + pages + ' 页 · 共 ' + total + ' 项';
  }

  function routeOf() {
    var raw = String(window.location.hash || '').replace(/^#\/?/, '');
    var first = raw.split('/')[0];
    return DICT[lang()]['title.' + first] ? first : 'files';
  }

  function apply() {
    var d = DICT[lang()];
    Array.prototype.forEach.call(document.querySelectorAll('[data-i18n]'), function (n) {
      var k = n.getAttribute('data-i18n');
      if (d[k] != null) { n.textContent = d[k]; }
    });
    Array.prototype.forEach.call(document.querySelectorAll('[data-i18n-ph]'), function (n) {
      var k = n.getAttribute('data-i18n-ph');
      if (d[k] != null) { n.setAttribute('placeholder', d[k]); }
    });
    var title = document.getElementById('v2-title');
    if (title) { title.textContent = t('title.' + routeOf()); }
    var sub = document.getElementById('v2-subtitle');
    // 视图已用 `v2:subtitle` 写入**真实计数**时不得覆盖（否则切一次语言就把真实数字换成静态说明）。
    // 动态文案本身走 applyTexts 的模板（`/ # 个可恢复文件` / `/ # 个任务 · # 进行中`）。
    if (sub && !sub.dataset.dynamic && d['subtitle.' + routeOf()]) {
      sub.textContent = d['subtitle.' + routeOf()];
    }
    var sel = document.getElementById('v2-set-lang');
    if (sel) { sel.value = lang(); }
    document.documentElement.setAttribute('lang', lang() === 'en' ? 'en' : 'zh-CN');
    // 标签页标题：`shell.js` 用 `TITLES[route][0]`（中文常量）拼出来，切语言不会变。
    // 这里用同一份 `title.<route>` 词条覆盖，避免「页面全英文、标签页仍是中文」。
    document.title = t('title.' + routeOf()) + ' · sproxy v2';
    applyTexts();
    applyAttrs();
  }

  // 动态渲染的内容（概览 KPI、下一步建议、列表空态…）在 `apply()` 之后才出现，
  // 若不重跑就会**中英混杂**。用 MutationObserver + 去抖重放 applyTexts ——
  // 已翻译过的节点因 `target === cur` 会跳过，不会自激循环。
  var reapplyTimer = null;
  function scheduleApply() {
    if (reapplyTimer) { return; }
    reapplyTimer = setTimeout(function () { reapplyTimer = null; applyTexts(); applyAttrs(); }, 60);
  }
  var ATTR_WATCH = ['aria-label', 'title', 'placeholder'];
  function watchMutations() {
    if (typeof MutationObserver === 'undefined' || !document.body) { return; }
    // 只监听 childList 是不够的：大量视图是**改已有节点的文本/属性**（而非插入新节点），
    // 例如 `ok.textContent = '确定'`、`btn.setAttribute('title', …)`、`sel.value = 'en'`
    // 后浏览器同步的 option 文案 —— 只监听 childList 会漏掉这些（实测确认框按钮、动态 option）。
    var mo = new MutationObserver(function () { scheduleApply(); });
    mo.observe(document.body, {
      childList: true,
      subtree: true,
      characterData: true,
      attributes: true,
      attributeFilter: ATTR_WATCH.concat(['value'])
    });
  }

  function setLang(v) {
    try { localStorage.setItem(KEY, DICT[v] ? v : 'zh'); } catch (e) { /* 忽略 */ }
    apply();
    window.dispatchEvent(new CustomEvent('v2:lang', { detail: { lang: lang() } }));
  }

  if (typeof window !== 'undefined') {
    // `text(s)` 供**运行时拼接文案**的模块用（如 error-text 的 `text + ' —— ' + hint`）：
    // 整串查不到，但两段各自都有词条 ⇒ 让调用方分段翻译再拼。
    window.v2i18n = { t: t, tp: tp, text: lookup, lang: lang, setLang: setLang, apply: apply, applyAttrs: applyAttrs,
    pagingText: pagingText };
    window.addEventListener('hashchange', function () {
      var title = document.getElementById('v2-title');
      if (title) { title.textContent = t('title.' + routeOf()); }
    });
    document.addEventListener('DOMContentLoaded', function () {
      apply();
      watchMutations();
      var sel = document.getElementById('v2-set-lang');
      if (sel) { sel.addEventListener('change', function () { setLang(sel.value); }); }
    });
    if (document.readyState !== 'loading') {
      apply();
      var sel2 = document.getElementById('v2-set-lang');
      if (sel2) { sel2.addEventListener('change', function () { setLang(sel2.value); }); }
    }
  }

  if (typeof module !== 'undefined' && module.exports) {
    module.exports = { t: t, tp: tp, fill: fill, lang: lang, setLang: setLang, DICT: DICT, ZH2EN: ZH2EN, text: lookup };
  }
})();

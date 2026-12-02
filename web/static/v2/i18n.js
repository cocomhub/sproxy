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
      'group.workspace': '工作区', 'group.system': '系统',
      search: '搜索文件名（/ 聚焦）', searchBtn: '搜索', clear: '清除',
      upload: '上传', mkdir: '新建目录', deleteSel: '删除所选', renameSel: '重命名所选',
      archiveSel: '打包下载', refresh: '刷新', volRefresh: '清缓存',
      'cs.overview': '概览', 'cs.tasks': '云端任务', 'cs.issues': '待处理事项',
      'cs.audit': '审计', 'cs.config': '配置', 'cs.notify': '通知', 'cs.verify': '巡检',
      'cs.access': '接入', 'cs.volumes': '卷', 'cs.mesh': 'Mesh', 'cs.hub': 'Hub', 'cs.shares': '分享',
      'cs.cache': '缓存池',
      'title.files': '文件', 'title.transfer': '传输', 'title.trash': '回收站', 'title.console': '控制台',
      'subtitle.files': '/ 全部卷', 'subtitle.transfer': '/ 云端任务与任务组',
      'subtitle.trash': '/ 可恢复已删除文件', 'subtitle.console': '/ 概览',
      'dlg.cancel': '取消', 'dlg.ok': '确定', 'dlg.create': '创建', 'dlg.save': '保存', 'dlg.delete': '删除',
      'dlg.mkdir.title': '新建目录', 'dlg.mkdir.msg': '在当前目录下创建；名称不能包含 / \ : * ? " < > |',
      'dlg.rename.title': '重命名', 'dlg.rename.current': '当前：',
      'dlg.delSel.title': '删除所选？', 'dlg.delSel.msg': '文件会移入回收站（可恢复）；目录将直接删除并连同内容。',
      'toast.paused': '已暂停', 'toast.resume': '继续', 'toast.uploading': '上传中 ',
      'toast.uploaded': '已上传 ', 'toast.exists': '已存在，跳过 ',
      'toast.uploadFailed': '上传失败：', 'toast.deleted': '已删除 ', 'toast.renamed': '已重命名',
      'toast.renameFailed': '重命名失败：', 'toast.mkdirFailed': '新建目录失败：',
      'toast.network': '网络错误',
      'dlg.delFile.title': '删除文件？', 'dlg.delDir.title': '删除目录？',
      'dlg.delFile.msg': '文件将从存储中删除：',
      'dlg.delDir.msg': '目录及其内容将被删除：',
      'toast.batchRenameFailed': '批量重命名失败：', 'toast.batchDeleteFailed': '批量删除失败：'
    },
    en: {
      files: 'Files', transfer: 'Transfer', trash: 'Trash', console: 'Console',
      density: 'Density', cmdk: '⌘K', settings: 'Settings', legacy: 'Legacy',
      'group.workspace': 'Workspace', 'group.system': 'System',
      search: 'Search files (/ to focus)', searchBtn: 'Search', clear: 'Clear',
      upload: 'Upload', mkdir: 'New folder', deleteSel: 'Delete selected', renameSel: 'Rename selected',
      archiveSel: 'Download archive', refresh: 'Refresh', volRefresh: 'Clear cache',
      'cs.overview': 'Overview', 'cs.tasks': 'Cloud tasks', 'cs.issues': 'Issues',
      'cs.audit': 'Audit', 'cs.config': 'Config', 'cs.notify': 'Notify', 'cs.verify': 'Verify',
      'cs.access': 'Access', 'cs.volumes': 'Volumes', 'cs.mesh': 'Mesh', 'cs.hub': 'Hub', 'cs.shares': 'Shares',
      'cs.cache': 'Cache pools',
      'title.files': 'Files', 'title.transfer': 'Transfer', 'title.trash': 'Trash', 'title.console': 'Console',
      'subtitle.files': '/ All volumes', 'subtitle.transfer': '/ Cloud tasks and groups',
      'subtitle.trash': '/ Recoverable deleted files', 'subtitle.console': '/ Overview',
      'dlg.cancel': 'Cancel', 'dlg.ok': 'OK', 'dlg.create': 'Create', 'dlg.save': 'Save', 'dlg.delete': 'Delete',
      'dlg.mkdir.title': 'New folder', 'dlg.mkdir.msg': 'Created under current folder; name must not contain / \ : * ? " < > |',
      'dlg.rename.title': 'Rename', 'dlg.rename.current': 'Current: ',
      'dlg.delSel.title': 'Delete selected items?', 'dlg.delSel.msg': 'Files move to trash (recoverable); folders are deleted with their contents.',
      'toast.paused': 'Paused', 'toast.resume': 'Resume', 'toast.uploading': 'Uploading ',
      'toast.uploaded': 'Uploaded ', 'toast.exists': 'Already exists, skipped ',
      'toast.uploadFailed': 'Upload failed: ', 'toast.deleted': 'Deleted ', 'toast.renamed': 'Renamed',
      'toast.renameFailed': 'Rename failed: ', 'toast.mkdirFailed': 'Create folder failed: ',
      'toast.network': 'network error',
      'dlg.delFile.title': 'Delete file?', 'dlg.delDir.title': 'Delete folder?',
      'dlg.delFile.msg': 'File will be removed from storage: ',
      'dlg.delDir.msg': 'Folder and its contents will be deleted: ',
      'toast.batchRenameFailed': 'Batch rename failed: ', 'toast.batchDeleteFailed': 'Batch delete failed: '
    }
  };

  var ZH2EN = {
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
    "失败": "Failed",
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
    "local_only（待补传）": "local_only (pending upload)",
    "unverified（待核对）": "unverified",
    "查询": "Query",
    "上一页": "Previous",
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
    "日志级别": "Log level",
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
    "保存并校验": "Save and verify",
    "退出登录": "Sign out",
    "AccessKey 或用户名": "AccessKey or username",
    "动态码": "One-time code",
    "登录": "Sign in",
    "注册新账号": "Register new account",
    "用户名 / AccessKey（可选）": "Username / AccessKey (optional)",
    "生成密钥与二维码": "Generate key and QR code",
    "保存隧道开关": "Save tunnel switch",
    "软删（进回收站，可恢复）": "Soft delete (to trash, recoverable)",
    "直接删除（不可恢复）": "Delete permanently (unrecoverable)",
    "松开即上传": "Drop to upload",
    "快捷键": "Shortcuts",
    "命令面板": "Command palette",
    "跳到 文件 / 传输 / 回收站 / 控制台": "Jump to Files / Transfer / Trash / Console",
    "列表下一行 / 上一行": "Next / previous row",
    "选中/取消选中当前行": "Toggle current row selection",
    "打开当前行（目录进入 / 文件预览）": "Open current row (enter dir / preview file)",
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
    "当前凭据无权限查看审计 —— 请用管理员凭据登录。": "This credential cannot view audit — sign in with an admin credential.",
    "只读展示 + 刷新卷状态": "Read-only view + refresh volume state",
    "仅提交变更字段": "Only changed fields are submitted",
    "核对项": "Checked items",
    "远程卷本地缓存：池/盘水位、条目统计、待补传积压": "Remote volume local cache: pool/disk levels, entry stats, pending upload backlog",
    "未配置 cache_pools 时该能力不可用（静态配置，改动需重启）。": "Unavailable without cache_pools (static config; restart required).",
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
  function lookup(text) {
    var t = text.trim();
    if (ZH2EN[t] != null) { return ZH2EN[t]; }
    var nums = t.match(/[0-9]+(?:\.[0-9]+)?/g) || [];
    var key = t.replace(/[0-9]+(?:\.[0-9]+)?/g, '#');
    var tr = ZH2EN[key];
    if (tr == null) { return ''; }
    var i = 0;
    return tr.replace(/#/g, function () {
      var v = nums[i] != null ? nums[i] : '#';
      i += 1;
      return v;
    });
  }

  function applyTexts() {
    var en = lang() === 'en';
    Array.prototype.forEach.call(document.querySelectorAll(
      // 覆盖面按**标签名**取，天然包含隐藏容器内的节点（设置面板/帮助/命令面板/抽屉/预览）
      // —— 它们首次打开时就已经是当前语言，而不是「打开后才翻译」。
      // 注：不必额外列 `.help-sheet *` 这类容器后代选择器（上面已覆盖 button/label/span/div/b…）；
      // 变异实测「删掉容器后代选择器」e2e 仍绿 ⇒ 那行是冗余的，故不写。
      'th, .card-title, .empty b, button, label, option, h2, h3, summary, .pill, .page-title, .page-sub,' +
      ' .next-step b, .muted, .hint, .empty div, .k, .ct-k, b, strong, span, div'
    ), function (n) {
      if (n.hasAttribute('data-i18n')) { return; }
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
    applyTexts();
  }

  // 动态渲染的内容（概览 KPI、下一步建议、列表空态…）在 `apply()` 之后才出现，
  // 若不重跑就会**中英混杂**。用 MutationObserver + 去抖重放 applyTexts ——
  // 已翻译过的节点因 `target === cur` 会跳过，不会自激循环。
  var reapplyTimer = null;
  function scheduleApply() {
    if (reapplyTimer) { return; }
    reapplyTimer = setTimeout(function () { reapplyTimer = null; applyTexts(); }, 60);
  }
  function watchMutations() {
    if (typeof MutationObserver === 'undefined' || !document.body) { return; }
    var mo = new MutationObserver(function () { scheduleApply(); });
    mo.observe(document.body, { childList: true, subtree: true });
  }

  function setLang(v) {
    try { localStorage.setItem(KEY, DICT[v] ? v : 'zh'); } catch (e) { /* 忽略 */ }
    apply();
    window.dispatchEvent(new CustomEvent('v2:lang', { detail: { lang: lang() } }));
  }

  if (typeof window !== 'undefined') {
    window.v2i18n = { t: t, lang: lang, setLang: setLang, apply: apply };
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
    module.exports = { t: t, lang: lang, DICT: DICT, ZH2EN: ZH2EN };
  }
})();

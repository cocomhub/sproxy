/* SPDX-License-Identifier: Apache-2.0 */
/* global module */
/*
 * app-render.js —— app 层纯渲染模块（与 DOM/网络完全隔离，可 node:test 直测）。
 *
 * 隔离原则（全部 app 层共同遵守）：
 *   1. 纯函数生成 HTML 字符串 / 格式化 / 映射，不碰 DOM、不读模块状态、不碰全局；
 *   2. app.js 只做 DOM 写入（innerHTML / textContent）与网络/流程，凡此处有的函数
 *      一律走本模块（appRender.*），不再内联重写；
 *   3. 本文件 UMD：浏览器挂全局 appRender，Node module.exports 可 require。
 *      顶层无任何副作用（不引用 document/window/localStorage）。
 */
(function (root, factory) {
  if (typeof module === 'object' && module.exports) {
    module.exports = factory();
  } else {
    root.appRender = factory();
  }
})(typeof self !== 'undefined' ? self : this, function () {
  'use strict';

  // buildIntegrityBadge 构造云任务完整性标记 HTML（kind in {cloud_task, ...}）。
  // integrity_status ∈ {"", "verified", "damaged", "unverified"}：
  // damaged → 黄色「完整性异常」；unverified（超内存配额跳过校验）→ 灰色「未校验」；
  // verified/缺省 → 空串（正常）。服务端固定枚举，字符串字面量防注入。
  function buildIntegrityBadge(kind, item) {
    const integrityRaw = (item && item.meta && item.meta.raw) || {};
    const st = integrityRaw.integrity_status;
    if (kind === 'cloud_task' && st === 'damaged') {
      return '<span style="font-size:11px;color:var(--text-warning);margin-left:6px;font-weight:600;">完整性异常</span>';
    }
    if (kind === 'cloud_task' && st === 'unverified') {
      return '<span style="font-size:11px;color:var(--text-muted);margin-left:6px;">未校验</span>';
    }
    return '';
  }

  // ---- 基础工具（纯） ----

  function escHtml(s) {
    return String(s == null ? '' : s).replaceAll('&', '&amp;').replaceAll('<', '&lt;').replaceAll('>', '&gt;').replaceAll('"', '&quot;');
  }

  // 统一大小格式化：既有 formatSize 与 formatBytes 两份不同实现，合并为一个（GB 档）。
  // <1KB → "N B"；<1MB → KB；<1GB → MB；否则 GB；null/undefined → "-"。
  function formatSize(n) {
    if (n == null) return '-';
    if (n < 1024) return n + ' B';
    if (n < 1048576) return (n / 1024).toFixed(1) + ' KB';
    if (n < 1073741824) return (n / 1048576).toFixed(1) + ' MB';
    return (n / 1073741824).toFixed(2) + ' GB';
  }

  // parseSizeText 人类可读容量 → 字节（"100GiB"/"2GB"/纯数字字节）。非法/空抛错。
  // 单位支持 B / K·KB·KiB / M·MB·MiB / G·GB·GiB / T·TB·TiB（与 Go sizex.ParseSize 对齐——
  // 裸 K/M/G/T 后缀同义 KB/MB/GB/TB，1000·based；Ki/Mi/Gi/Ti 为 1024·based；建卷容量单位
  // 下拉 MB/GB/TB/MiB/GiB/TiB 提交的 `100GiB` 形态在此解析）。空串 → 0（容量留空 = 不限）。
  function parseSizeText(text) {
    const t = String(text).trim();
    if (t === '') return 0;
    const m = /^([\d.]+)\s*(B|K|M|G|T|KB|MB|GB|TB|Ki|Mi|Gi|Ti|KiB|MiB|GiB|TiB)?$/i.exec(t);
    if (!m) throw new Error('无法解析大小: ' + t);
    const n = Number.parseFloat(m[1]);
    const unit = (m[2] || '').toUpperCase();
    const mult = {
      '': 1, B: 1,
      K: 1000, KB: 1000, M: 1000 * 1000, MB: 1000 * 1000,
      G: 1000 * 1000 * 1000, GB: 1000 * 1000 * 1000, T: 1000 * 1000 * 1000 * 1000,
      TB: 1000 * 1000 * 1000 * 1000,
      KI: 1024, KIB: 1024, MI: 1024 * 1024, MIB: 1024 * 1024,
      GI: 1024 * 1024 * 1024, GIB: 1024 * 1024 * 1024, TI: 1024 * 1024 * 1024 * 1024,
      TIB: 1024 * 1024 * 1024 * 1024,
    }[unit];
    return Math.round(n * (mult || 1));
  }

  // stripCloudId：把云项展示 id（'cloud-task-<id>' / 'cloud-group-<id>'）还原为服务端真实 id。
  // 云行按钮 data-id 携带展示 id（含前缀）；凡要调 sc.cloud.* API 或拼 '.__cloud__/<id>/' 路径，
  // 必须先剥前缀，否则后端 404/组 not found。非云 id 原样返回。双实现同源同行为：
  // app.js（浏览器全局，脚本顺序在其后加载并定义覆盖本镜像）用于浏览器运行时；
  // 本镜像服务 node 测试环境（无 app.js），测试直接验证本体。
  function stripCloudId(id) {
    return String(id).replace(/^cloud-(task|group)-/, '');
  }

  function getChecksumPrefix(cs) {
    if (!cs) return '-';
    return cs.substring(0, 16) + '…';
  }

  function bytesToHex(bytes) {
    if (!bytes) return '';
    let out = '';
    for (let i = 0; i < bytes.length; i++) out += bytes[i].toString(16).padStart(2, '0');
    return out;
  }

  // 文件列表响应归一：服务端可能是数组或 {files:[...]}（多处重复），统一取数组。
  function normalizeList(data, key) {
    const k = key || 'files';
    if (Array.isArray(data)) return data;
    if (data && Array.isArray(data[k])) return data[k];
    return [];
  }

  // zipNames(urls, filenames) → [{url, filename}]；filenames 可能短于 urls（缺省用 ''）。
  function zipNames(urls, filenames) {
    return (urls || []).map(function (url, idx) {
      return { url: url, filename: (filenames && filenames[idx]) || '' };
    });
  }

  // parseCloudLines(text)：多行文本 → [{url, preset}]（Tab 分割，多余 Tab 忽略）。
  // 空行过滤；单行无 Tab → {url, preset:''}。纯函数。
  function parseCloudLines(text) {
    if (typeof text !== 'string' || !text.trim()) return [];
    const out = [];
    for (const line of text.split('\n')) {
      const t = line.trim();
      if (!t) continue;
      const parts = t.split('\t');
      out.push({ url: parts[0].trim(), preset: parts.length > 1 ? parts[1].trim() : '' });
    }
    return out;
  }

  // previewKind(name)：扩展名 → 'image' | 'text' | 'download'（previewFile 的归类逻辑）。
  const IMAGE_EXT = ['jpg', 'jpeg', 'png', 'gif', 'webp', 'svg', 'bmp', 'ico'];
  const TEXT_EXT = ['txt', 'md', 'json', 'yaml', 'yml', 'xml', 'csv', 'log', 'sh', 'bat', 'go', 'js', 'py', 'css', 'html', 'conf', 'ini', 'cfg'];
  // isTransferTargetVolume(v)：转存目标卷候选判定（U3 统一卷模型）。
  // 服务端 `checkTransferVolumePreflight` 现要求目标是**已装配的任意存储卷**（本地卷亦可
  // ——见 docs/archive/2026-10-28-unified-volume-model.md U3），仅拒绝：
  //   - secrets：密钥管理卷（secret 名禁路径分隔符），非通用转存目标 → 400。
  // 前端据此过滤候选，避免「选中即 400」（文案明确但仍是用户可见故障）。
  function isTransferTargetVolume(v) {
    if (!v || !v.name) return false;
    const t = String(v.type || '').toLowerCase();
    return t !== 'secrets';
  }

  // 视频扩展名集合（文件行「▶ 播放」入口判定，标准 <video> Range 播放）——唯一实现点。
  // 口径：**Chrome/Edge/Firefox 主力的原生可播集**（H.264/AAC MP4 系 + WebM 系），给 ▶ 后
  // 多数主流浏览器直接能播。部分支持/不确定的容器（ogv/3gp/mpg 部分浏览器可播；mkv/ts/avi
  // 各浏览器能力不一）**同样给 ▶**——播放不保证（不支持的浏览器 <video> 报错但不崩页面），
  // 宁可多给入口让用户试，不因「某浏览器不支持」藏掉可用文件。**全浏览器不可播**的容器
  // （rmvb/wmv/flv/asf/f4v，无浏览器原生解码器）不给 ▶（黑屏无意义，只给下载）。
  // 与服务端 `pkg/media.IsVideoName`（「是视频文件」集，含不可播容器）的关系：本表是
  // 「尝试可播子集」——rmvb/wmv/flv 可 ffprobe 校验但浏览器播不了 ⇒ 此处不给 ▶ 入口。
  const VIDEO_EXT = ['mp4', 'm4v', 'mov', 'webm', 'mkv', 'ts', 'avi', 'ogv', '3gp', '3g2', 'mpg', 'mpeg', 'vob', 'mod', 'dat'];
  // isVideoName(name)：文件名是否视频（扩展名 ∈ VIDEO_EXT，大小写不敏感）。
  function isVideoName(name) {
    if (typeof name !== 'string' || !name) return false;
    const dot = name.lastIndexOf('.');
    if (dot < 0) return false;
    return VIDEO_EXT.indexOf(name.slice(dot + 1).toLowerCase()) >= 0;
  }
  function previewKind(name) {
    if (typeof name !== 'string' || !name) return 'download';
    const dot = name.lastIndexOf('.');
    if (dot < 0) return 'download';
    const ext = name.slice(dot + 1).toLowerCase();
    if (IMAGE_EXT.indexOf(ext) >= 0) return 'image';
    if (TEXT_EXT.indexOf(ext) >= 0) return 'text';
    return 'download';
  }

  // ---- 文件列表渲染（纯 HTML 字符串） ----
  function buildFileTableHtml(files, subdir) {
    let html = '<table id="file-table"><thead><tr><th class="check-col"><input type="checkbox" id="select-all-checkbox"></th><th>文件名</th><th>大小</th><th>Checksum (SHA-256)</th><th>操作</th></tr></thead><tbody>';
    for (const fi of files || []) {
      const fullName = subdir ? subdir + '/' + fi.name : fi.name;
      html += buildFileRowHtml(fi, fullName);
    }
    html += '</tbody></table>';
    return html;
  }

  function buildFileRowHtml(fi, fullName) {
    if (fi.is_dir) {
      return '<tr style="cursor:pointer;background:var(--bg-dir);" class="dir-row" data-subdir="' + escHtml(fullName) + '"><td class="check-col"></td><td><strong>' + escHtml(fi.name) + '/</strong></td>' +
        '<td>-</td><td>-</td><td>' +
        '<button class="btn btn-sm btn-secondary dir-enter-btn" data-subdir="' + escHtml(fullName) + '">进入</button>' +
        '<button class="btn btn-sm btn-primary dir-archive-btn" data-subdir="' + escHtml(fullName) + '">打包下载</button>' +
        '<button class="btn btn-sm btn-danger dir-delete-btn" data-subdir="' + escHtml(fullName) + '">删除</button></td></tr>';
    }
    const cs = fi.checksum || '';
    const csDisplay = cs ? '<span class="checksum-cell" data-checksum="' + escHtml(cs) + '" title="' + escHtml(cs) + '">' + escHtml(getChecksumPrefix(cs)) + '<span class="copy-icon">📋</span></span>' : '-';
    // meta 徽标：文件行显示 extra 键数（有 KV 时）。
    const metaBadge = (!fi.is_dir && fi.extra && Object.keys(fi.extra).length > 0)
      ? ' <span class="meta-badge" title="' + escHtml(JSON.stringify(fi.extra)) + '">📄 ' + Object.keys(fi.extra).length + '</span>'
      : '';
    // 卷徽标按 category 细化：wrapper（加密/封装卷）加 vol-badge-wrapper 类 + 🔒 图标；
    // 其余卷保持既有 vol-badge 形态（零回归）。wrapper 徽标按 category 渲染而非 volume：
    // 外部卷目录视图条目 volume 可能为空，此时仍输出 vol-badge-wrapper（卷名缺失回退
    // 「加密卷」文案，不吞掉 🔒 标识）。
    const volCat = fi.volume_category === 'wrapper';
    const volName = fi.volume || (volCat ? '加密卷' : '');
    const volBadge = (fi.volume || volCat) ? ' <span class="vol-badge' + (volCat ? ' vol-badge-wrapper' : '') + '" title="卷 ' + escHtml(volName) + '">' + (volCat ? '🔒 ' : '') + escHtml(volName) + '</span>' : '';
    // 视频行「▶ 播放」入口：only 非目录视频文件（扩展名 ∈ VIDEO_EXT）。data-volume 为空
    // 时不发送（视频页走服务端 auto 路由）——与 videoPlayerUrl 空 volume 省略一致。
    const playBtn = !fi.is_dir && isVideoName(fi.name)
      ? '<button class="btn btn-sm btn-secondary file-video-play-btn" data-video-play data-filename="' + escHtml(fullName) + '" data-volume="' + escHtml(fi.volume || '') + '">▶ 播放</button>'
      : '';
    return '<tr><td class="check-col"><input type="checkbox" class="file-select" data-filename="' + escHtml(fullName) + '" data-volume="' + escHtml(fi.volume || '') + '" data-checksum="' + escHtml(cs) + '"></td><td class="overflow-dots" title="' + escHtml(fullName) + '">' + escHtml(fi.name) + volBadge + metaBadge + '</td>' +
      '<td class="size-cell">' + formatSize(fi.size) + '</td>' +
      '<td>' + csDisplay + '</td>' +
      '<td class="file-actions">' +
      '<button class="btn btn-primary btn-sm file-download-btn" data-filename="' + escHtml(fullName) + '" data-volume="' + escHtml(fi.volume || '') + '" data-checksum="' + escHtml(cs) + '">下载</button>' +
      playBtn +
      '<button class="btn btn-sm btn-secondary file-preview-btn" data-filename="' + escHtml(fullName) + '" data-volume="' + escHtml(fi.volume || '') + '">预览</button>' +
      '<button class="btn btn-danger btn-sm file-delete-btn" data-filename="' + escHtml(fullName) + '" data-volume="' + escHtml(fi.volume || '') + '" data-checksum="' + escHtml(cs) + '">删除</button>' +
      '<button class="btn btn-warning btn-sm file-rename-btn" data-filename="' + escHtml(fullName) + '" data-volume="' + escHtml(fi.volume || '') + '" data-checksum="' + escHtml(cs) + '">重命名</button>' +
      '<button class="btn btn-sm btn-share file-share-btn" data-filename="' + escHtml(fullName) + '" data-volume="' + escHtml(fi.volume || '') + '" data-checksum="' + escHtml(cs) + '">分享</button>' +
      '<button class="btn btn-sm btn-secondary file-meta-btn" data-filename="' + escHtml(fullName) + '" data-volume="' + escHtml(fi.volume || '') + '">元数据</button>' +
      '</td></tr>';
  }

  // shareVolumeFor 决定分享请求要带的卷名（纯函数，R10 单测见 app-render.test.js）：
  //   ① 文件行自身的卷（`fi.volume`，多卷聚合/外部卷列表最准确）；
  //   ② 否则「过滤卷」当前选中值（用户在卷视图内手动输入文件名时）；
  //   ③ 皆空 ⇒ ""（不发送 volume，服务端自动定位：本地卷优先，未命中再扫外部卷）。
  // 为什么行卷优先：过滤卷「全部卷」时行卷仍能定位到真实文件；多卷同名 rel 时避免歧义。
  function shareVolumeFor(rowVolume, currentVolume) {
    if (rowVolume) return rowVolume;
    if (currentVolume) return currentVolume;
    return '';
  }

  // 参数化版（不再读模块状态 _hasMore/_currentOffset——两个量由调用方传入）。
  function buildLoadMoreHtml(total, offset, hasMore) {
    if (!hasMore) return '';
    const remaining = Math.max(0, (total || 0) - (offset || 0));
    return '<div id="load-more-container" style="text-align:center;padding:12px;">' +
      '<button class="btn btn-primary">加载更多 (' + remaining + ')</button></div>';
  }

  // 已加载全部 的尾行文案（loadMore 收尾复用）。
  function buildAllLoadedHtml(total) {
    return '<div style="text-align:center;padding:12px;color:var(--text-muted);">已加载全部 ' + (total || 0) + ' 个文件</div>';
  }

  // ---- hub / config / stats ----

  // RTT 边色分档（roadmap 11.1-⑦ WebUI 拓扑）：<100ms 绿 / <500ms 黄 / ≥500ms 红；
  // 负值/无采样 → 灰（虚线 + N/A，不假报健康）。
  function topologyEdgeColor(rttMs) {
    if (rttMs == null || rttMs < 0) return 'var(--border-color)';
    if (rttMs < 100) return '#27ae60';
    if (rttMs < 500) return '#f39c12';
    return '#e74c3c';
  }

  // topologySvg：Hub 中心 + 叶子节点的 SVG 拓扑图（边色 = RTT 分档）。
  // 返回 '' 当无节点（由表格/空态提示兜底，不白屏）。节点数 > 200 时不渲染
  // （大拓扑降级为表格——本期标注上限，超限提示不卡死渲染）。
  function topologySvg(nodes) {
    if (!nodes || nodes.length === 0) return '';
    if (nodes.length > 200) {
      return '<div class="empty-msg" style="font-size:12px;padding:6px;">节点数超过 200，拓扑图已降级为表格视图</div>';
    }
    var W = 640, H = 220, cx = W / 2, cy = H / 2;
    var parts = ['<svg viewBox="0 0 ' + W + ' ' + H + '" style="width:100%;height:auto;background:var(--bg-container);border:1px solid var(--border-color);border-radius:6px;" role="img" aria-label="Hub 节点拓扑">'];
    // 中心 hub 节点。
    parts.push('<circle cx="' + cx + '" cy="' + cy + '" r="16" fill="#2980b9" stroke="var(--border-color)"/>');
    parts.push('<text x="' + cx + '" y="' + (cy + 5) + '" text-anchor="middle" fill="#fff" font-size="11">hub</text>');
    for (var i = 0; i < nodes.length; i++) {
      var n = nodes[i];
      var angle = (2 * Math.PI * i) / nodes.length - Math.PI / 2;
      var nx = cx + Math.cos(angle) * 90;
      var ny = cy + Math.sin(angle) * 90;
      var color = topologyEdgeColor(n.rtt_ms);
      var dash = (n.rtt_ms == null || n.rtt_ms < 0) ? ' stroke-dasharray="4 4"' : '';
      var rttLabel = (n.rtt_ms == null || n.rtt_ms < 0) ? 'N/A' : n.rtt_ms + 'ms';
      parts.push('<line x1="' + cx + '" y1="' + cy + '" x2="' + nx + '" y2="' + ny + '" stroke="' + color + '" stroke-width="2"' + dash + '/>');
      parts.push('<circle cx="' + nx + '" cy="' + ny + '" r="10" fill="' + (n.quality === 'degraded' ? '#e67e22' : n.quality === 'stale' ? '#95a5a6' : '#27ae60') + '" stroke="var(--border-color)"/>');
      parts.push('<text x="' + nx + '" y="' + (ny + 5) + '" text-anchor="middle" fill="var(--text-primary)" font-size="9" class="topology-node">' + escHtml(n.id) + '</text>');
      parts.push('<title>' + escHtml(n.id) + ' RTT ' + rttLabel + '</title>');
    }
    parts.push('</svg>');
    parts.push('<div style="display:flex;gap:16px;flex-wrap:wrap;font-size:12px;color:var(--text-secondary);margin-top:6px;">');
    parts.push('<span><span style="color:#27ae60">●</span> &lt;100ms</span>');
    parts.push('<span><span style="color:#f39c12">●</span> &lt;500ms</span>');
    parts.push('<span><span style="color:#e74c3c">●</span> ≥500ms</span>');
    parts.push('<span><span style="color:var(--border-color)">- -</span> 未知 RTT</span>');
    parts.push('</div>');
    return parts.join('');
  }

  function hubTableHtml(nodes, stats) {
    var html = '';
    if (stats) {
      html += '<div style="margin-bottom:12px;padding:8px 12px;background:var(--stats-summary);border-radius:4px;font-size:13px;">';
      html += '已连接节点: <strong>' + (stats.nodes_connected ?? 0) + '</strong></div>';
    }
    if (!nodes || nodes.length === 0) {
      html += '<div class="empty-msg">暂无已连接节点</div>';
      return html;
    }
    html += '<table style="width:100%;border-collapse:collapse;font-size:13px;">';
    html += '<thead><tr style="background:var(--bg-hover);">';
    html += '<th style="padding:6px 8px;text-align:left;border-bottom:1px solid var(--border-color);">节点 ID</th>';
    html += '<th style="padding:6px 8px;text-align:left;border-bottom:1px solid var(--border-color);">地址</th>';
    html += '<th style="padding:6px 8px;text-align:left;border-bottom:1px solid var(--border-color);">连接时间</th>';
    html += '<th style="padding:6px 8px;text-align:center;border-bottom:1px solid var(--border-color);">操作</th>';
    html += '</tr></thead><tbody>';
    for (var i = 0; i < nodes.length; i++) {
      var n = nodes[i];
      var connected = n.connected ? new Date(n.connected).toLocaleString() : '-';
      html += '<tr>';
      html += '<td style="padding:6px 8px;border-bottom:1px solid var(--border-color);font-family:monospace;font-size:12px;">' + escHtml(n.id) + '</td>';
      html += '<td style="padding:6px 8px;border-bottom:1px solid var(--border-color);">' + escHtml(n.addr || '-') + '</td>';
      html += '<td style="padding:6px 8px;border-bottom:1px solid var(--border-color);font-size:12px;">' + connected + '</td>';
      html += '<td style="padding:6px 8px;border-bottom:1px solid var(--border-color);text-align:center;">';
      html += '<button class="btn btn-danger btn-sm hub-remove-btn" data-node-id="' + escHtml(n.id) + '">移除</button>';
      html += '</td></tr>';
    }
    html += '</tbody></table>';
    return html;
  }

  function configTableHtml(cfg) {
    var html = '<table style="width:100%;border-collapse:collapse;font-size:14px;">';
    html += '<tr><th colspan="2" style="text-align:left;padding:8px 0;border-bottom:1px solid var(--border-color);color:var(--text-secondary)">运行时配置</th></tr>';
    function row(label, value) {
      return '<tr><td style="padding:5px 0;color:var(--text-secondary)">' + label + '</td><td style="text-align:right">' + (value ?? '-') + '</td></tr>';
    }
    html += row('日志级别', cfg.log_level);
    html += row('日志格式', cfg.log_format);
    html += row('AccessKey 认证', cfg.access_keys_set ? '✅ 已设置' : '❌ 未设置');
    html += row('速率限制', cfg.rate_limit_requests + ' req / ' + (cfg.rate_limit_window || '-'));
    html += row('存储上限', cfg.max_storage_bytes > 0 ? formatSize(cfg.max_storage_bytes) : '不限');
    html += row('分块大小', formatSize(cfg.chunk_size));
    html += row('上传会话 TTL', cfg.upload_session_ttl || '-');
    html += row('版本管理', cfg.versioning_enabled ? '✅ 启用' : '❌ 关闭');
    html += row('云端并发', cfg.cloud_max_concurrent);
    html += row('地址', cfg.addr);
    html += row('存储根', cfg.storage_root);
    html += row('TLS', cfg.tls_enabled ? '✅ 启用' : '❌ 关闭');
    html += row('Hub 中继', cfg.hub_enabled ? '✅ 启用' : '❌ 关闭');
    html += '</table>';

    // 配置编辑区
    html += '<div style="margin-top:16px;padding-top:12px;border-top:1px solid var(--border-color);">';
    html += '<div style="font-size:13px;font-weight:600;color:var(--text-secondary);margin-bottom:8px;">快速编辑</div>';
    html += '<div style="display:flex;align-items:center;gap:8px;margin-bottom:8px;flex-wrap:wrap;">';
    html += '<span style="font-size:13px;color:var(--text-secondary);">日志级别:</span>';
    html += '<select id="cfg-log-level" style="padding:4px 8px;border:1px solid var(--border-input);border-radius:4px;font-size:13px;">';
    var levels = ['debug', 'info', 'warn', 'error'];
    for (var i = 0; i < levels.length; i++) {
      html += '<option value="' + levels[i] + '"' + (cfg.log_level === levels[i] ? ' selected' : '') + '>' + levels[i] + '</option>';
    }
    html += '</select>';
    html += '<button class="btn btn-sm btn-primary" id="cfg-update-log-level">更新</button></div>';
    html += '<div style="display:flex;align-items:center;gap:8px;margin-bottom:8px;flex-wrap:wrap;">';
    html += '<span style="font-size:13px;color:var(--text-secondary);">日志格式:</span>';
    html += '<select id="cfg-log-format" style="padding:4px 8px;border:1px solid var(--border-input);border-radius:4px;font-size:13px;">';
    html += '<option value="text"' + (cfg.log_format === 'text' ? ' selected' : '') + '>text</option>';
    html += '<option value="json"' + (cfg.log_format === 'json' ? ' selected' : '') + '>json</option>';
    html += '</select>';
    html += '<button class="btn btn-sm btn-primary" id="cfg-update-log-format">更新</button></div>';
    html += '<div style="display:flex;align-items:center;gap:8px;margin-bottom:8px;flex-wrap:wrap;">';
    html += '<span style="font-size:13px;color:var(--text-secondary);">速率限制:</span>';
    html += '<input type="number" id="cfg-rate-limit" value="' + (cfg.rate_limit_requests ?? 10) + '" style="width:60px;padding:4px 8px;border:1px solid var(--border-input);border-radius:4px;font-size:13px;">';
    html += '<span style="font-size:12px;color:var(--text-muted);">req / </span>';
    html += '<input type="text" id="cfg-rate-window" value="' + (cfg.rate_limit_window || '1s') + '" style="width:60px;padding:4px 8px;border:1px solid var(--border-input);border-radius:4px;font-size:13px;">';
    html += '<button class="btn btn-sm btn-primary" id="cfg-update-rate-limit">更新</button></div>';
    html += '<div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap;">';
    html += '<span style="font-size:13px;color:var(--text-secondary);">存储上限:</span>';
    html += '<input type="number" id="cfg-max-storage" value="' + (cfg.max_storage_bytes ?? 0) + '" style="width:140px;padding:4px 8px;border:1px solid var(--border-input);border-radius:4px;font-size:13px;" min="0">';
    html += '<span style="font-size:12px;color:var(--text-muted);">字节（0=不限）</span>';
    html += '<button class="btn btn-sm btn-primary" id="cfg-update-storage">更新</button></div>';
    html += '</div>';
    return html;
  }

  function statsTableHtml(du, rc, s) {
    return '<table style="width:100%;border-collapse:collapse;font-size:14px;">' +
      '<tr><th colspan="2" style="text-align:left;padding:8px 0;border-bottom:1px solid var(--border-color);color:var(--text-secondary)">磁盘使用</th></tr>' +
      '<tr><td style="padding:5px 0;color:var(--text-secondary)">目录</td><td style="text-align:right">' + ((du && du.storage_root) || '-') + '</td></tr>' +
      '<tr><td style="padding:5px 0;color:var(--text-secondary)">文件数</td><td style="text-align:right">' + ((du && du.total_files) ?? 0) + '</td></tr>' +
      '<tr><td style="padding:5px 0;color:var(--text-secondary)">总大小</td><td style="text-align:right">' + formatSize(du && du.total_size) + '</td></tr>' +
      '<tr><th colspan="2" style="text-align:left;padding:8px 0;border-bottom:1px solid var(--border-color);color:var(--text-secondary);padding-top:14px">请求统计（自启动）</th></tr>' +
      '<tr><td style="padding:5px 0;color:var(--text-secondary)">总请求数</td><td style="text-align:right">' + ((rc && rc.total) ?? 0) + '</td></tr>' +
      '<tr><td style="padding:5px 0;color:var(--text-secondary)">2xx</td><td style="text-align:right">' + ((rc && rc['2xx']) ?? 0) + '</td></tr>' +
      '<tr><td style="padding:5px 0;color:var(--text-secondary)">4xx</td><td style="text-align:right">' + ((rc && rc['4xx']) ?? 0) + '</td></tr>' +
      '<tr><td style="padding:5px 0;color:var(--text-secondary)">5xx</td><td style="text-align:right">' + ((rc && rc['5xx']) ?? 0) + '</td></tr>' +
      '<tr><td style="padding:5px 0;color:var(--text-secondary)">活跃连接</td><td style="text-align:right">' + ((s && s.active_connections) ?? 0) + '</td></tr>' +
      '<tr><th colspan="2" style="text-align:left;padding:8px 0;border-bottom:1px solid var(--border-color);color:var(--text-secondary);padding-top:14px">传输统计（自启动）</th></tr>' +
      '<tr><td style="padding:5px 0;color:var(--text-secondary)">上传文件数</td><td style="text-align:right">' + ((s && s.files_uploaded) ?? 0) + '</td></tr>' +
      '<tr><td style="padding:5px 0;color:var(--text-secondary)">上传字节数</td><td style="text-align:right">' + formatSize(s && s.bytes_uploaded) + '</td></tr>' +
      '<tr><td style="padding:5px 0;color:var(--text-secondary)">下载文件数</td><td style="text-align:right">' + ((s && s.files_downloaded) ?? 0) + '</td></tr>' +
      '<tr><td style="padding:5px 0;color:var(--text-secondary)">下载字节数</td><td style="text-align:right">' + formatSize(s && s.bytes_downloaded) + '</td></tr>' +
      '<tr><td style="padding:5px 0;color:var(--text-secondary)">删除文件数</td><td style="text-align:right">' + ((s && s.files_deleted) ?? 0) + '</td></tr></table>';
  }

  // ---- 审计面板（纯渲染） ----
  // auditTableHtml(events) → 审计事件表格 HTML。所有字段过 escHtml 防 XSS
  // （actor/mesh/detail 是重点——可被 AK/SK 或 mesh 名污染）；空数组渲染占位。
  // 时间列用 new Date(ts).toLocaleString()（RFC3339Nano 串 → locale 可读时间）。
  function auditTableHtml(events) {
    const list = Array.isArray(events) ? events : [];
    if (list.length === 0) {
      return '<div class="empty-msg">暂无审计记录</div>';
    }
    const cell = 'padding:6px 8px;border-bottom:1px solid var(--border-color);';
    let html = '<table style="width:100%;border-collapse:collapse;font-size:13px;"><thead><tr style="background:var(--bg-hover);">';
    html += '<th style="' + cell + 'text-align:left;">时间</th>';
    html += '<th style="' + cell + 'text-align:left;">操作</th>';
    html += '<th style="' + cell + 'text-align:left;">主体</th>';
    html += '<th style="' + cell + 'text-align:left;">mesh</th>';
    html += '<th style="' + cell + 'text-align:left;">卷</th>';
    html += '<th style="' + cell + 'text-align:left;">对象</th>';
    html += '<th style="' + cell + 'text-align:left;">结果</th>';
    html += '<th style="' + cell + 'text-align:left;">详情</th></tr></thead><tbody>';
    for (let i = 0; i < list.length; i++) {
      const ev = list[i] || {};
      const timeText = ev.ts ? new Date(ev.ts).toLocaleString() : '-';
      html += '<tr>';
      html += '<td style="' + cell + 'white-space:nowrap;">' + escHtml(timeText) + '</td>';
      html += '<td style="' + cell + '">' + escHtml(ev.action || '-') + '</td>';
      html += '<td style="' + cell + '">' + escHtml(ev.actor || '-') + '</td>';
      html += '<td style="' + cell + '">' + escHtml(ev.mesh || '-') + '</td>';
      // 卷维度（评审 R13）：服务端 Entry.Volume → 读面 JSON volume；缺省渲染占位符
      // （旧条目/非卷域事件为空是**正常语义**，不是缺字段）。
      html += '<td style="' + cell + '">' + escHtml(ev.volume || '-') + '</td>';
      html += '<td style="' + cell + '">' + escHtml(ev.object || '-') + '</td>';
      html += '<td style="' + cell + '">' + escHtml(ev.result || '-') + '</td>';
      html += '<td style="' + cell + '">' + escHtml(ev.detail || '-') + '</td>';
      html += '</tr>';
    }
    html += '</tbody></table>';
    return html;
  }

  // ---- 云端任务 / 组 ----
  function statusText(status) {
    switch (status) {
      case 'pending': return '⏳ 等待中';
      case 'downloading': return '⬇ 下载中';
      case 'completed': return '✅ 已完成';
      case 'failed': return '❌ 失败';
      case 'cancelled': return '🚫 已取消';
      default: return status;
    }
  }

  function buildProgressBar(downloaded, total) {
    const pct = total > 0 ? Math.min(100, Math.round(downloaded * 100 / total)) : 0;
    return '<div style="margin-top:4px;height:6px;background:var(--progress-bg);border-radius:3px;overflow:hidden;min-width:80px;">' +
      '<div style="height:100%;width:' + pct + '%;background:var(--progress-bar);border-radius:3px;transition:width 0.5s;"></div>' +
      '</div><div style="font-size:11px;color:var(--text-secondary);margin-top:1px;">' + formatSize(downloaded) + ' / ' + formatSize(total) + ' (' + pct + '%)</div>';
  }

  // 同步任务状态徽章文案（sync_task 频道专用）：复用 statusText 的 pending/completed/failed/
  // cancelled 语义，新增 syncing→🔄 同步中。未知/空回落原值。
  function syncStatusText(status) {
    switch (status) {
      case 'pending': return '⏳ 等待中';
      case 'syncing': return '🔄 同步中';
      case 'completed': return '✅ 已完成';
      case 'failed': return '❌ 失败';
      case 'cancelled': return '🚫 已取消';
      default: return status;
    }
  }

  // buildSyncRowMeta：从 sync_task TransferItem 提取展示元信息（纯函数，供单测与渲染）。
  // 字段来源：item 顶层（filename/src/dst/direction/loaded/total）优先，meta.sync 快照兜底。
  // 进度优先级：字节进度（bytes_done/bytes_total → item.loaded/total）> 文件进度（files_done/files_total）。
  function buildSyncRowMeta(item) {
    const meta = (item && item.meta && item.meta.sync) || {};
    const src = (item && item.src) || meta.src || '';
    const dst = (item && item.dst) || meta.dst || '';
    const direction = (item && item.direction) || meta.direction || '';
    const loaded = Number(item && item.loaded) > 0 ? Number(item && item.loaded) : 0;
    const total = Number(item && item.total) > 0 ? Number(item && item.total) : 0;
    const filesDone = Number(meta.files_done) > 0 ? Number(meta.files_done) : 0;
    const filesTotal = Number(meta.files_total) > 0 ? Number(meta.files_total) : 0;
    const bytesPct = total > 0 ? Math.min(100, Math.round(loaded * 100 / total)) : 0;
    const filesPct = filesTotal > 0 ? Math.min(100, Math.round(filesDone * 100 / filesTotal)) : 0;
    const hasBytes = total > 0;
    const hasFiles = filesTotal > 0;
    let progressText = '';
    if (hasBytes) {
      progressText = formatSize(loaded) + ' / ' + formatSize(total) + ' (' + bytesPct + '%)';
    } else if (hasFiles) {
      // 文件进度格式对齐云组 completed/total（无空格斜杠）。
      progressText = filesDone + '/' + filesTotal + ' 个文件 (' + filesPct + '%)';
    }
    return {
      title: (item && item.filename) || src || '同步任务',
      direction: direction,
      src: src,
      dst: dst,
      loaded: loaded,
      total: total,
      filesDone: filesDone,
      filesTotal: filesTotal,
      bytesPct: bytesPct,
      filesPct: filesPct,
      hasBytes: hasBytes,
      hasFiles: hasFiles,
      progressText: progressText,
    };
  }

  // 诊断云行可见性（R1 起不直接调用：云行统一走 _rowActions kind 分派 → _cloudTaskActions/
  // _cloudGroupActions，data-id 携带展示 id）。保留导出避免破坏既有调用方与测试引用。
  // 4（W2 遗留）：入参含 cleanup_status/transfer_url（raw 归一透传）——否则 legacy 路径
  // meta.raw 恒 {}，cleaned 分支永不生效、转存 URL 永不展示，回到"已清理显示下载"误导。
  function cloudTaskActions(id, filename, status, checksum, raw) {
    return _cloudTaskActions({ id: id, filename: filename, status: status, checksum: checksum || '', meta: { raw: raw || {} } });
  }

  function buildCloudTaskTableHtml(tasks) {
    let html = '<div style="font-size:13px;color:var(--text-warning);margin-bottom:6px;">(legacy 表格视图，已由传输页统一渲染管取代)</div><table style="width:100%;border-collapse:collapse;font-size:13px;"><thead><tr>' +
      '<th style="text-align:left;padding:4px 8px;border-bottom:1px solid var(--border-color);">文件名</th>' +
      '<th style="text-align:left;padding:4px 8px;border-bottom:1px solid var(--border-color);">状态</th>' +
      '<th style="text-align:left;padding:4px 8px;border-bottom:1px solid var(--border-color);">大小</th>' +
      '<th style="text-align:left;padding:4px 8px;border-bottom:1px solid var(--border-color);">操作</th></tr></thead><tbody>';
    for (const t of tasks || []) {
      const statusLabel = statusText(t.status);
      const progressHtml = t.status === 'downloading' && t.total_size > 0 ? buildProgressBar(t.downloaded, t.total_size) : '';
      html += '<tr><td style="padding:6px 8px;border-bottom:1px solid var(--border-color);max-width:180px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;" title="' + escHtml(t.filename || '') + '">' + escHtml(t.filename || '-') + '</td>' +
        '<td style="padding:6px 8px;border-bottom:1px solid var(--border-color);">' + statusLabel + progressHtml + '</td>' +
        '<td style="padding:6px 8px;border-bottom:1px solid var(--border-color);white-space:nowrap;">' + (t.total_size > 0 ? formatSize(t.total_size) : '-') + '</td>' +
        '<td style="padding:6px 8px;border-bottom:1px solid var(--border-color);white-space:nowrap;">' +
        _cloudTaskActions({ id: t.id, kind: 'cloud_task', filename: t.filename, status: t.status, checksum: t.checksum, meta: { raw: t } }) + '</td></tr>';
    }
    html += '</tbody></table>';
    return html;
  }

  function cloudGroupActions(id, status) { return _cloudGroupActions({ id: id, kind: 'cloud_group', status: status }); }

  function buildCloudGroupTableHtml(groups) {
    let html = '<div style="font-size:13px;color:var(--text-warning);margin-bottom:6px;">(legacy 表格视图，已由传输页统一渲染管取代)</div><table style="width:100%;border-collapse:collapse;font-size:13px;"><thead><tr>' +
      '<th style="text-align:left;padding:4px 8px;border-bottom:1px solid var(--border-color);">名称</th>' +
      '<th style="text-align:left;padding:4px 8px;border-bottom:1px solid var(--border-color);">状态</th>' +
      '<th style="text-align:left;padding:4px 8px;border-bottom:1px solid var(--border-color);">进度</th>' +
      '<th style="text-align:left;padding:4px 8px;border-bottom:1px solid var(--border-color);">操作</th>' +
      '<th style="text-align:left;padding:4px 8px;border-bottom:1px solid var(--border-color);"></th></tr></thead><tbody>';
    for (const g of groups || []) {
      const statusLabel = statusText(g.status);
      const progressText = (g.completed || 0) + '/' + (g.total_tasks || 0);
      html += '<tr><td style="padding:6px 8px;border-bottom:1px solid var(--border-color);max-width:180px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;" title="' + escHtml(g.name || g.id) + '">' + escHtml(g.name || g.id) + '</td>' +
        '<td style="padding:6px 8px;border-bottom:1px solid var(--border-color);">' + statusLabel + '</td>' +
        '<td style="padding:6px 8px;border-bottom:1px solid var(--border-color);">' + progressText + '</td>' +
        '<td style="padding:6px 8px;border-bottom:1px solid var(--border-color);white-space:nowrap;">' +
        _cloudGroupActions({ id: g.id, kind: 'cloud_group', status: g.status }) + '</td>' +
        '<td style="padding:6px 8px;border-bottom:1px solid var(--border-color);"></td></tr>';
    }
    html += '</tbody></table>';
    return html;
  }

  // ---- 版本 ----
  // meta extra 弹窗：KV 展示区 + JSON 编辑区（纯函数，R10 单测见 app-render.test.js）。
  // 读区 = 人类可视化（时间转本地时区、URL 解码为可见字符）；编辑区 = 原始 JSON 文本
  // （用户裁定 2026-10-28：meta 存 UTC/原始，读区展示转换，编辑区保留原始可修复）。
  function buildMetaReadHtml(extra) {
    const keys = Object.keys(extra || {});
    if (keys.length === 0) return '<div style="padding:12px;color:var(--text-muted);font-size:13px;">暂无元数据（可在下方 JSON 输入添加）</div>';
    const rows = keys.map(function (k) {
      const v = extra[k];
      let vs = (typeof v === 'string') ? v : JSON.stringify(v);
      vs = humanizeMetaValue(k, vs); // 人类可视化：时间键转本地时区、URL 解码可见
      return '<div style="display:flex;gap:8px;padding:3px 0;font-size:13px;">' +
        '<span style="font-weight:600;min-width:120px;font-family:monospace;">' + escHtml(k) + '</span>' +
        '<span style="word-break:break-all;">' + escHtml(vs) + '</span></div>';
    }).join('');
    return '<div style="padding:8px 0;border-bottom:1px solid var(--border-color);margin-bottom:8px;">' + rows + '</div>';
  }

  // humanizeMetaValue 人类可视化单值：UTC RFC3339 时间键 → 本地时区；URL 键 → 解码可见字符。
  // 只影响**读区展示**；编辑区 textarea 仍是原始 JSON（可修复）。
  function humanizeMetaValue(k, s) {
    if (k === 'transferred_at' || k === 'created_at' || k === 'updated_at') {
      const t = new Date(s);
      if (!isNaN(t.getTime())) {
        const p = function (n) { return String(n).padStart(2, '0'); };
        return t.getFullYear() + '-' + p(t.getMonth() + 1) + '-' + p(t.getDate()) + ' ' +
          p(t.getHours()) + ':' + p(t.getMinutes()) + ':' + p(t.getSeconds()) + ' ' + t.toString().match(/\(([^)]+)\)/)?.[1] || '';
      }
    }
    if (k === 'source_url' || k === 'share_url' || k === 'resolved_url') {
      try { return decodeURIComponent(s); } catch (e) { /* 非 URL 编码：原样 */ }
    }
    return s;
  }

  // meta extra 弹窗的完整 HTML（读区 + 编辑 textarea + 保存/删除按钮）。
  function buildMetaModalHtml(filename, extra) {
    return '<div style="margin-bottom:8px;font-size:13px;color:var(--text-secondary);">文件: <strong>' + escHtml(filename) + '</strong></div>' +
      '<div id="meta-read-area">' + buildMetaReadHtml(extra) + '</div>' +
      '<div style="margin:10px 0 4px;font-size:12px;color:var(--text-secondary);">编辑（JSON，保存=合并新增；空=删除键可再点「删除键」）</div>' +
      '<textarea id="meta-edit-json" rows="6" style="width:100%;box-sizing:border-box;font-family:monospace;font-size:13px;padding:8px;border:1px solid var(--border-input);border-radius:4px;" aria-label="meta JSON 编辑">' +
      escHtml(JSON.stringify(extra || {}, null, 2)) + '</textarea>' +
      '<div style="display:flex;gap:8px;margin-top:8px;">' +
      '<button type="button" id="meta-save-btn" class="btn btn-primary">保存（合并）</button>' +
      '<button type="button" id="meta-replace-btn" class="btn btn-warning">整表替换</button>' +
      '<button type="button" id="meta-delete-key-btn" class="btn btn-danger">删除键</button>' +
      '<button type="button" id="meta-close-btn" class="btn btn-secondary">关闭</button></div>';
  }

  function buildVersionTableHtml(versions, filename) {
    var html = '<div style="margin-bottom:8px;font-size:13px;color:var(--text-secondary);">文件: <strong>' + escHtml(filename) + '</strong>，共 ' + (versions ? versions.length : 0) + ' 个版本</div>';
    html += '<table style="width:100%;border-collapse:collapse;font-size:13px;"><thead><tr>' +
      '<th style="text-align:left;padding:4px 8px;border-bottom:1px solid var(--border-color);">版本 ID</th>' +
      '<th style="text-align:left;padding:4px 8px;border-bottom:1px solid var(--border-color);">时间</th>' +
      '<th style="text-align:left;padding:4px 8px;border-bottom:1px solid var(--border-color);">大小</th>' +
      '<th style="text-align:right;padding:4px 8px;border-bottom:1px solid var(--border-color);">操作</th></tr></thead><tbody>';
    for (var i = 0; i < (versions ? versions.length : 0); i++) {
      var v = versions[i];
      var versionTime = v.created_at || '-';
      html += '<tr><td style="padding:6px 8px;border-bottom:1px solid var(--border-color);font-family:monospace;font-size:12px;">' + escHtml(String(v.version_id || '-')) + '</td>' +
        '<td style="padding:6px 8px;border-bottom:1px solid var(--border-color);white-space:nowrap;">' + escHtml(versionTime) + '</td>' +
        '<td style="padding:6px 8px;border-bottom:1px solid var(--border-color);white-space:nowrap;">' + formatSize(v.size) + '</td>' +
        '<td style="padding:6px 8px;border-bottom:1px solid var(--border-color);text-align:right;white-space:nowrap;">' +
        '<button class="btn btn-primary btn-sm version-restore-btn" data-filename="' + escHtml(filename) + '" data-version-id="' + escHtml(v.version_id) + '" style="margin-right:4px;">恢复</button>' +
        '<button class="btn btn-danger btn-sm version-delete-btn" data-filename="' + escHtml(filename) + '" data-version-id="' + escHtml(v.version_id) + '">删除</button></td></tr>';
    }
    html += '</tbody></table>';
    return html;
  }

  // 上传进度文案（与 upload.js progressText 同语义——upload.js 已在本文件之下本地实现，
  // 重复不是缺陷。唯一依赖 formatSize 的跨文件调用点：upload.js 顶部进度回调）。
  // 本函数仅供单元测试（可测入口）与 upload 逻辑复用，避免直接调用依赖 DOM 的整体模块。
  function uploadProgressText(label, loaded, total, totalChunks, chunkIndex) {
    const sized = label || '上传中…';
    const pct = total > 0 ? Math.round(loaded / total * 100) : 0;
    const sizeTxt = formatSize(loaded) + '/' + formatSize(total);
    let text;
    if (totalChunks && totalChunks > 1) {
      const idx = (chunkIndex || chunkIndex === 0 ? chunkIndex : 0) + 1;
      text = sized + ' ' + pct + '%（' + sizeTxt + '，分块 ' + Math.min(totalChunks, idx) + '/' + totalChunks + '）';
    } else {
      text = sized + ' ' + pct + '%（' + sizeTxt + '）';
    }
    return { pct: pct, text: text };
  }

  // ---- 传输渲染（纯函数，只读 TransferItem 数组 → HTML 字符串） ----

  // 频道条定义（spec 字面值，顺序不可打乱）。id 全小写下划线；label 为 UI 标签。
  // cloud_damaged（受损）频道：仅 integrity_status="damaged" 的云任务（B5-M1 完整性筛选，
  // 对齐后端 ListTasks("damaged")；客户端过滤已加载的全量云任务列表）。
  const TRANSFER_CHANNELS = [
    { id: 'all', label: '全部' },
    { id: 'uploading', label: '上传中' },
    { id: 'downloading', label: '下载中' },
    { id: 'cloud_tasks', label: '云任务' },
    { id: 'cloud_damaged', label: '受损' },
    { id: 'cloud_groups', label: '云组' },
    { id: 'sync', label: '同步' },
    { id: 'completed', label: '已完成' },
  ];

  // 频道谓词：predicate(item) → boolean（供 filterTransferItems 分发）。
  // 语义与 spec 分节 1 一致：uploading 仅 upload 类（hashing/uploading/paused/failed/cancelled）；
  // downloading 仅 download 类（含 archive）；cloud_tasks/cloud_groups 按 kind 全量透传；
  // cloud_damaged 仅 integrity_status="damaged" 的云任务（B5-M1）；completed 按 status==='completed'
  // 全 kind 命中。
  const _channelPredicates = {
    all: function () { return true; },
    uploading: function (it) { return it.kind === 'upload' && ['hashing', 'uploading', 'paused', 'failed', 'cancelled'].indexOf(it.status) >= 0; },
    downloading: function (it) { return it.kind === 'download' && ['downloading', 'paused', 'failed', 'cancelled'].indexOf(it.status) >= 0; },
    cloud_tasks: function (it) { return it.kind === 'cloud_task'; },
    cloud_damaged: function (it) { return it.kind === 'cloud_task' && !!(it.meta && it.meta.raw) && it.meta.raw.integrity_status === 'damaged'; },
    cloud_groups: function (it) { return it.kind === 'cloud_group'; },
    sync: function (it) { return it.kind === 'sync_task' && ['pending', 'syncing', 'completed', 'failed', 'cancelled'].indexOf(it.status) >= 0; },
    completed: function (it) { return it.status === 'completed'; },
  };

  // filterTransferItems(items, channel)：按频道筛选，顺序保留；
  // channel 缺省（null/undefined）→ all；未知/空字符串频道 fail-closed 返回 []。
  function filterTransferItems(items, channel) {
    const list = Array.isArray(items) ? items : [];
    if (channel == null) channel = 'all';
    const pred = _channelPredicates[channel];
    if (!pred) return [];
    return list.filter(pred);
  }

  const KIND_LABEL = { upload: '上传', download: '下载', cloud_task: '云任务', cloud_group: '云组', sync_task: '同步' };
  const KIND_ICON = { upload: '⬆', download: '⬇', cloud_task: '☁', cloud_group: '🗂', sync_task: '🔄' };
  function _kindIcon(kind) { return KIND_ICON[kind] || '📄'; }
  function _kindLabel(kind) { return KIND_LABEL[kind] || kind || '项'; }

  // 主标题回退：filename || name || id || '-'（云组类用 name）。
  function _rowTitle(it) { return it.filename || it.name || it.id || '-'; }

  // 已缓存块计数（meta.chunksBitmap 置位合计）。无 bitmap → 0。
  function _cachedChunksOf(meta) {
    const b = meta && meta.chunksBitmap;
    if (!Array.isArray(b)) return 0;
    let n = 0;
    for (let i = 0; i < b.length; i++) if (b[i]) n++;
    return n;
  }

  // 云任务操作按钮组（复用既有事件委托类名，data-* 携带展示 id/data-filename/data-checksum）。
  // 状态机：completed → 下载到本地 + 删除；failed/cancelled → 恢复 + 删除；pending/downloading
  // → 取消。展示 id = 'cloud-task-' + 服务端真实 id；委托侧经 app.js stripCloudId 剥前缀后
  // 调 sc.cloud.*（真实 id 形如 cloud-<8hex>-<seq>）。
  // cloudLocation 返回任务**内容的落点**描述（纯函数，node:test 可直测）：
  //   - 转存目标：`<卷>:<路径>`（卷内容，**删除任务不会删除**）；
  //   - 只有 cloud 桶：显式说明是服务端临时目录（删除任务/到期即清理）；
  //   - 产物已按保留策略清理：明确"已清理"（记录仍可查）。
  // 返回 { kind: 'transfer'|'bucket'|'removed', text, volume, path }。
  function cloudLocation(raw) {
    const t = raw || {};
    const tr = t.transfer || null;
    const volume = tr && tr.volume ? String(tr.volume) : '';
    const path = tr && tr.path ? String(tr.path) : '';
    if (t.artifacts_removed) {
      if (volume && path) {
        return { kind: 'transfer', text: volume + ':' + path, volume: volume, path: path };
      }
      return { kind: 'removed', text: '产物已清理（记录保留）', volume: '', path: '' };
    }
    if (volume && path) {
      return { kind: 'transfer', text: volume + ':' + path, volume: volume, path: path };
    }
    return { kind: 'bucket', text: 'cloud 桶临时目录（未转存；删除任务即丢失）', volume: '', path: '' };
  }

  // cloudLocationHtml 渲染落点标签：转存 ⇒ 「转存至 <卷>:<路径>」+ 复制；纯桶 ⇒ 灰色提示。
  // 用户实测（2026-12-01）：「下载完成但找不到文件」——落点必须在行上直接可见。
  function cloudLocationHtml(raw) {
    const loc = cloudLocation(raw);
    if (loc.kind === 'transfer') {
      return '<span class="cloud-loc cloud-loc-transfer" title="卷内副本；删除任务不会删除它">转存至 ' +
        escHtml(loc.text) + '</span>' +
        '<button class="btn btn-sm btn-secondary cloud-loc-copy" data-loc="' + escHtml(loc.text) +
        '" style="margin-left:4px;">复制路径</button>';
    }
    if (loc.kind === 'removed') {
      return '<span class="cloud-loc cloud-loc-removed" title="按保留策略清理">' + escHtml(loc.text) + '</span>';
    }
    return '<span class="cloud-loc cloud-loc-bucket" title="未配置转存；内容只在服务端 cloud 桶">' +
      escHtml(loc.text) + '</span>';
  }

  function _cloudTaskActions(it) {
    const st = it.status;
    const raw = (it.meta && it.meta.raw) || {};
    const id = it.id;
    const filename = it.filename || raw.filename || '';
    const checksum = raw.checksum || it.checksum || '';
    let a = '';
    // 审计入口：任务快照随行携带 audit 行（SnapshotTask 自动带）才显示「审计」按钮；
    // 无 audit 行（旧后端/无审计任务）不显示，避免空按钮误导。data-id = 展示 id
    // （cloud-task-<id>），委托侧经 stripCloudId 还原后到 _cloudTasks 取 audit 渲染。
    const auditRows = raw.audit;
    if (Array.isArray(auditRows) && auditRows.length > 0) {
      a += '<button class="btn btn-sm btn-secondary cloud-audit-btn" data-id="' + escHtml(id) + '" style="margin-right:4px;">审计</button>';
    }
    if (st === 'completed') {
      // W2：cloud 桶可能已被服务端清理（save=false + CleanupStatus=cleaned）——此时
      // 「下载到本地」会 404；若任务已转存（transfer_url），展示「转存产物」入口
      // （经 ResolveURL 取用）。cleanup_status=cleaned 时隐藏下载（桶已删）。
      // 语义固化（review 4/3）：服务端只写 cleaned（删成功）与 failed（删失败）两值；
      // 「非 cleaned」一律保留下载——failed=删失败=文件仍在盘可下载；''/pending/skipped
      // = 未清理/无需清理=文件存在。若后端将来新增状态，须在此处同步映射（禁止静默
      // 只匹配单值后漏分支重演 404 误导）。
      const cleaned = raw.cleanup_status === 'cleaned' || raw.artifacts_removed === true;
      const transferURL = raw.transfer_url || '';
      if (!cleaned) {
        a += '<button class="btn btn-primary btn-sm cloud-download-btn" data-id="' + escHtml(id) + '" data-filename="' + escHtml(filename) + '" data-checksum="' + escHtml(checksum) + '" style="margin-right:4px;">下载到本地</button>';
      } else if (raw.artifacts_removed === true) {
        a += '<span style="font-size:11px;color:var(--text-muted);margin-right:4px;">产物已清理</span>';
      } else {
        a += '<span style="font-size:11px;color:var(--text-muted);margin-right:4px;">已清理(save=false)</span>';
      }
      // **落点必须清晰可见**（2026-12-01）：转存 ⇒ 卷:路径 + 复制；纯桶 ⇒ 明确说明是临时目录。
      a += cloudLocationHtml(raw) + ' ';
      if (transferURL && !cloudLocation(raw).volume) {
        // 兼容：只有 transfer_url、没有结构化 transfer（旧记录）。P1：clipboard 非 HTTPS 源会拒绝
        // —— 事件委托侧 await + 失败回退提示。
        a += '<span title="' + escHtml(transferURL) + '" style="font-size:11px;color:var(--text-secondary);margin-right:4px;cursor:pointer;" class="cloud-transfer-url-text" data-url="' + escHtml(transferURL) + '">转存:' + escHtml(transferURL) + '</span>';
      }
      // B5-M3：completed+damaged 可经后端 ResumeTask 重下自愈（manager_lifecycle.go 放行
      // damaged）——UI 暴露「重下」，复用 cloud-resume-btn 事件委托（对齐 failed/cancelled
      // 恢复路径）。
      if (raw.integrity_status === 'damaged') {
        a += '<button class="btn btn-sm btn-secondary cloud-resume-btn" data-id="' + escHtml(id) + '" style="margin-right:4px;">重下</button>';
      }
      a += '<button class="btn btn-danger btn-sm cloud-remove-btn" data-id="' + escHtml(id) + '">删除</button>';
    } else if (st === 'failed' || st === 'cancelled') {
      a += '<button class="btn btn-sm btn-secondary cloud-resume-btn" data-id="' + escHtml(id) + '" style="margin-right:4px;">恢复</button>';
      a += '<button class="btn btn-danger btn-sm cloud-remove-btn" data-id="' + escHtml(id) + '">删除</button>';
    } else {
      // pending / downloading：取消（下载中取消语义正确）。
      a += '<button class="btn btn-warning btn-sm cloud-cancel-btn" data-id="' + escHtml(id) + '">取消</button>';
    }
    return a;
  }

  // 云组操作按钮组：completed → 打包；failed/cancelled → 恢复；pending/downloading → 取消；
  // 任意状态都提供删除 + 展开/收起。展开行 id 为 group-detail-<displayID>（由 buildTransferRowHtml
  // 输出），API 调用侧剥 'cloud-group-' 前缀；展示 id 保留前缀以避撞 localStorage 项 id。
  function _cloudGroupActions(it) {
    const st = it.status;
    const id = it.id;
    let a = '';
    if (st === 'completed') {
      a += '<button class="btn btn-primary btn-sm group-archive-btn" data-id="' + escHtml(id) + '" style="margin-right:4px;">打包</button>';
    }
    if (st === 'failed' || st === 'cancelled') {
      a += '<button class="btn btn-sm btn-secondary group-resume-btn" data-id="' + escHtml(id) + '" style="margin-right:4px;">恢复</button>';
    }
    if (st === 'pending' || st === 'downloading') {
      a += '<button class="btn btn-warning btn-sm group-cancel-btn" data-id="' + escHtml(id) + '" style="margin-right:4px;">取消</button>';
    }
    a += '<button class="btn btn-danger btn-sm group-delete-btn" data-id="' + escHtml(id) + '">删除</button>';
    a += '<button class="btn btn-small group-toggle-btn" data-id="' + escHtml(id) + '" aria-expanded="false">展开</button>';
    return a;
  }

  // 同步任务操作按钮组：进行中（pending/syncing）取消 + 刷新；终态（completed/failed/cancelled）
  // 删除 + 刷新。data-id 即服务端任务 id（sync 任务不入 localStorage，无展示前缀——与
  // cloud-task-/cloud-group- 不同，事件委托侧无需剥前缀）。
  function _syncTaskActions(it) {
    const st = it.status;
    const id = it.id;
    let a = '';
    if (st === 'pending' || st === 'syncing') {
      a += '<button class="btn btn-warning btn-sm sync-cancel-btn" data-id="' + escHtml(id) + '" style="margin-right:4px;">取消</button>';
    } else if (st === 'completed' || st === 'failed' || st === 'cancelled') {
      a += '<button class="btn btn-danger btn-sm sync-delete-btn" data-id="' + escHtml(id) + '" style="margin-right:4px;">删除</button>';
    }
    a += '<button class="btn btn-sm btn-secondary sync-refresh-btn" data-id="' + escHtml(id) + '">刷新</button>';
    return a;
  }

  // 操作按钮组（data-* 携带：item-id + 状态，按钮类名沿用 .btn/.btn-sm + transfer-* 语义类）。
  // 状态机：
  //   hashing/uploading/downloading/pending → 暂停 + 取消
  //   paused → 恢复 + 取消（upload/download 类恢复，云行暂停仅取消）
  //   failed/cancelled（upload/download 类）→ 恢复 + 删除记录
  //   completed → 完成专属（打开目录/重新下载）+ 删除记录
  //   cloud_* → 云专享按钮组（kind 分派 _cloudTaskActions / _cloudGroupActions），非通用 transfer-*
  function _rowActions(it) {
    const idHtml = ' data-item-id="' + escHtml(it.id) + '"';
    const st = it.status;
    const kind = it.kind;
    let a = '';
    if (kind === 'cloud_task') { a = _cloudTaskActions(it); return a.length ? a : idHtml; }
    if (kind === 'cloud_group') { a = _cloudGroupActions(it); return a.length ? a : idHtml; }
    if (kind === 'sync_task') { a = _syncTaskActions(it); return a.length ? a : idHtml; }
    if (st === 'completed') {
      if (kind === 'upload') {
        a += '<button class="btn btn-sm btn-primary transfer-open-dir-btn" data-item-id="' + escHtml(it.id) + '">打开存储目录</button>';
      } else if (kind === 'download') {
        a += '<button class="btn btn-sm btn-primary transfer-redownload-btn" data-item-id="' + escHtml(it.id) + '">重新下载</button>';
      }
      a += '<button class="btn btn-danger btn-sm transfer-delete-btn" data-item-id="' + escHtml(it.id) + '">删除记录</button>';
    } else if (st === 'paused') {
      // 暂停（可恢复）：恢复 + 取消。
      if (kind === 'upload' || kind === 'download') {
        a += '<button class="btn btn-sm btn-secondary transfer-resume-btn" data-item-id="' + escHtml(it.id) + '">恢复</button>';
      }
      a += '<button class="btn btn-warning btn-sm transfer-cancel-btn" data-item-id="' + escHtml(it.id) + '">取消</button>';
    } else if (st === 'failed' || st === 'cancelled') {
      // 终态失败/取消：upload/download 可恢复；一律可删记录（failed 仍给取消已无意义——删除记录）
      if ((st === 'failed' || st === 'cancelled') && (kind === 'upload' || kind === 'download')) {
        a += '<button class="btn btn-sm btn-secondary transfer-resume-btn" data-item-id="' + escHtml(it.id) + '">恢复</button>';
      }
      a += '<button class="btn btn-danger btn-sm transfer-delete-btn" data-item-id="' + escHtml(it.id) + '">删除记录</button>';
    } else if (kind === 'cloud_task' || kind === 'cloud_group') {
      // 云类非终态：取消（终态 completed/failed/cancelled 已在上两支覆盖）
      a += '<button class="btn btn-warning btn-sm transfer-cancel-btn" data-item-id="' + escHtml(it.id) + '">取消</button>';
      a += '<button class="btn btn-danger btn-sm transfer-delete-btn" data-item-id="' + escHtml(it.id) + '">删除</button>';
    } else {
      // 进行中（upload/download）：暂停 + 取消。
      a += '<button class="btn btn-sm btn-secondary transfer-pause-btn" data-item-id="' + escHtml(it.id) + '">暂停</button>';
      a += '<button class="btn btn-warning btn-sm transfer-cancel-btn" data-item-id="' + escHtml(it.id) + '">取消</button>';
    }
    return a.length ? a : idHtml; // 未知状态兜底至少可寻址
  }

  // 同步任务**载体文案**（W1/W2）：把快照的 carrierKind/transport/carriers 归一为一行可读文本。
  //
  // 字段命名说明：行对象的 `kind` 已是「传输面板条目类型」（固定 'sync_task'），故服务端快照的
  // 载体类型放在 `carrierKind`（由 app.js 的归一化函数搬运），避免语义碰撞。
  // 展示口径：先给声明（mesh/<transport> 或 direct），再给**实际用量**（直连×N/中继×M，可同时出现）。
  function syncCarrierText(it) {
    if (!it) return '';
    const parts = [];
    const ck = it.carrierKind;
    if (ck === 'mesh') {
      parts.push('mesh/' + (it.transport ? String(it.transport) : 'auto'));
    } else if (ck === 'direct') {
      parts.push('direct');
    }
    const c = it.carriers || {};
    const webrtc = Number(c.webrtc || 0);
    const relay = Number(c.relay || 0);
    if (webrtc > 0 || relay > 0) {
      const used = [];
      if (webrtc > 0) used.push('直连×' + webrtc);
      if (relay > 0) used.push('中继×' + relay);
      parts.push(used.join('/'));
    }
    return parts.join(' · ');
  }

  // _syncCarrierHtml 是行内小字徽标（无载体信息时返回 ''）。
  function _syncCarrierHtml(it) {
    const text = syncCarrierText(it);
    if (!text) return '';
    return '<span style="font-size:11px;color:var(--text-muted);margin-left:8px;">' + escHtml(text) + '</span>';
  }

  // 联邦节点表（B7）：渲染 GET /api/hub/federation/nodes 的结果。
  // 语义：空/非法数据返回 ''（不出现空卡，由调用方兜底）；节点按「路由表直连 + 联邦候选」
  // 两类区分（connected 非零 = 直连，零值 = 候选发现）；connected 转本地时间字符串。
  function federationNodesHtml(nodes) {
    if (!nodes || !Array.isArray(nodes) || nodes.length === 0) return '';
    var rows = '';
    for (var i = 0; i < nodes.length; i++) {
      var n = nodes[i] || {};
      var connected = n.connected ? new Date(n.connected).toLocaleString() : '发现（联邦候选）';
      rows += '<tr><td style="padding:6px 8px;border-bottom:1px solid var(--border-color);font-family:monospace;font-size:12px;">' + escHtml(n.id || '-') + '</td>';
      rows += '<td style="padding:6px 8px;border-bottom:1px solid var(--border-color);">' + escHtml(n.addr || '-') + '</td>';
      rows += '<td style="padding:6px 8px;border-bottom:1px solid var(--border-color);">' + escHtml(n.mesh || '默认') + '</td>';
      rows += '<td style="padding:6px 8px;border-bottom:1px solid var(--border-color);font-size:12px;">' + escHtml(connected) + '</td></tr>';
    }
    return '<div style="margin-bottom:12px;">' +
      '<div style="font-weight:600;margin-bottom:6px;">联邦节点（跨 hub 发现）</div>' +
      '<table style="width:100%;border-collapse:collapse;font-size:13px;">' +
      '<thead><tr style="background:var(--bg-hover);">' +
      '<th style="padding:6px 8px;text-align:left;border-bottom:1px solid var(--border-color);">节点 ID</th>' +
      '<th style="padding:6px 8px;text-align:left;border-bottom:1px solid var(--border-color);">地址</th>' +
      '<th style="padding:6px 8px;text-align:left;border-bottom:1px solid var(--border-color);">mesh</th>' +
      '<th style="padding:6px 8px;text-align:left;border-bottom:1px solid var(--border-color);">状态</th>' +
      '</tr></thead><tbody>' + rows + '</tbody></table></div>';
  }

  // 联邦服务表（B7）：渲染 GET /api/hub/federation/services 的结果。
  // 语义：空/非法数据返回 ''（不出现空卡）；服务经 escHtml 转义防注入。
  function federationServicesHtml(svcs) {
    if (!svcs || !Array.isArray(svcs) || svcs.length === 0) return '';
    var rows = '';
    for (var i = 0; i < svcs.length; i++) {
      var s = svcs[i] || {};
      rows += '<tr><td style="padding:6px 8px;border-bottom:1px solid var(--border-color);font-family:monospace;font-size:12px;">' + escHtml(s.node || '-') + '</td>';
      rows += '<td style="padding:6px 8px;border-bottom:1px solid var(--border-color);font-family:monospace;font-size:12px;">' + escHtml(s.name || '-') + '</td>';
      rows += '<td style="padding:6px 8px;border-bottom:1px solid var(--border-color);">' + escHtml(s.addr || '-') + '</td>';
      rows += '<td style="padding:6px 8px;border-bottom:1px solid var(--border-color);">' + escHtml(s.mesh || '默认') + '</td></tr>';
    }
    return '<div style="margin-bottom:12px;">' +
      '<div style="font-weight:600;margin-bottom:6px;">联邦服务（跨 hub 宣告）</div>' +
      '<table style="width:100%;border-collapse:collapse;font-size:13px;">' +
      '<thead><tr style="background:var(--bg-hover);">' +
      '<th style="padding:6px 8px;text-align:left;border-bottom:1px solid var(--border-color);">节点</th>' +
      '<th style="padding:6px 8px;text-align:left;border-bottom:1px solid var(--border-color);">服务</th>' +
      '<th style="padding:6px 8px;text-align:left;border-bottom:1px solid var(--border-color);">地址</th>' +
      '<th style="padding:6px 8px;text-align:left;border-bottom:1px solid var(--border-color);">mesh</th>' +
      '</tr></thead><tbody>' + rows + '</tbody></table></div>';
  }

  // 跨节点（mesh）状态卡（W2）：渲染 GET /api/mesh/status 的结果。
  //
  // 语义：未启用任何面/角色时返回 ''（不出现空卡）；`node.running === false` 必须显式标注
  // 「未运行」——配置启用但启动失败是最需要被看见的状态。
  function meshStatusHtml(st) {
    if (!st || (!st.remote_read && !st.remote_write && !st.node)) return '';
    const rows = [];
    function face(label, f) {
      if (!f) return;
      rows.push('<tr><td style="padding:6px 8px;">' + escHtml(label) +
        '</td><td style="padding:6px 8px;">' + escHtml(f.addr || '-') +
        '</td><td style="padding:6px 8px;">pin ' + Number(f.pinned || 0) + '</td></tr>');
    }
    face('只读面', st.remote_read);
    face('写面', st.remote_write);
    if (st.node) {
      let state = st.node.running ? '运行中' : '未运行';
      if (st.node.webrtc) state += ' · WebRTC 直连';
      const svc = (st.node.services && st.node.services.length) ? ' · ' + st.node.services.join('/') : '';
      rows.push('<tr><td style="padding:6px 8px;">节点角色</td><td style="padding:6px 8px;">' +
        escHtml(st.node.node_id || '-') + '</td><td style="padding:6px 8px;">' + escHtml(state + svc) + '</td></tr>');
    }
    return '<div style="margin-bottom:12px;padding:12px;background:var(--bg-container);border:1px solid var(--border-color);border-radius:6px;">' +
      '<div style="font-weight:600;margin-bottom:6px;">跨节点（mesh）</div>' +
      '<div style="font-size:12px;color:var(--text-secondary);margin-bottom:8px;">hub: ' +
      escHtml(st.hub_url || '本机') + ' · 信令: ' + (st.signaling_enabled ? '已启用' : '未启用') + '</div>' +
      '<table style="width:100%;border-collapse:collapse;font-size:13px;">' + rows.join('') + '</table></div>';
  }

  // sync 进度：进行中（pending/syncing）显示字节进度条（bytes_total>0）或文件计数进度串。
  function _syncProgressHtml(it) {
    const st = it.status;
    if (st !== 'syncing' && st !== 'pending') return '';
    const meta = buildSyncRowMeta(it);
    if (meta.hasBytes) return buildProgressBar(meta.loaded, meta.total);
    if (meta.hasFiles) return '<span style="font-size:12px;color:var(--text-secondary);white-space:nowrap;">' + meta.progressText + '</span>';
    return '';
  }

  // 进度条/百分比（复用 buildProgressBar 当 total>0 与进行中状态；否则 ''）。
  function _progressHtml(it) {
    const st = it.status;
    if (it.kind === 'sync_task') return _syncProgressHtml(it);
    const total = it.total > 0 ? it.total : 0;
    if (total <= 0) return '';
    if (st === 'uploading' || st === 'downloading' || st === 'pending' || st === 'hashing') {
      return buildProgressBar(it.loaded, total);
    }
    return '';
  }

  // 统一行：kind 图标 + filename + 状态徽章(statusText) + 进度条/百分比 + 操作按钮组。
  // 上传含「已缓存 X/Y 块」；下载含「重新下载」（completed）；completed 折叠由 list 处理。
  // 云组：主标题用 name；追加可展开/收起的子任务详情行（id 为 group-detail-<displayID>，由
  // _cloudGroupActions 的「展开」按钮触发 toggleGroupTasks）。展示 id 保留前缀，API 侧剥前缀。
  function buildTransferRowHtml(item) {
    item = item || {};
    const kind = item.kind || '';
    const title = _rowTitle(item);
    const titleHtml = kind === 'cloud_group' ? (item.name || item.id || '-') : title;
    const badgeText = kind === 'sync_task' ? syncStatusText(item.status) : statusText(item.status);
    // 审查 M-1：状态文本来自服务端，转义防注入（纵深防御；sync 行至少转义）。
    let badge = '<span style="font-size:12px;font-weight:600;margin-left:8px;padding:1px 8px;border-radius:10px;background:var(--bg-hover);color:var(--text-secondary);white-space:nowrap;">' + escHtml(badgeText) + '</span>';
    // 云任务完整性标记（任务 7）：服务端 IntegrityStatus ∈ {"", "verified", "damaged", "unverified"}
    // （pkg/cloud/manager.go）。damaged → 双色「完整性异常」（--text-warning）；unverified
    // （超内存配额跳过校验）→ 灰色「未校验」；verified/缺省 → 无标记。纯函数便于单测。
    badge += buildIntegrityBadge(kind, item);
    // B5-M2：failed 云任务内联透传 task.error（must-pass 完整性阻断等原因即时可见，
    // 不必点开审计弹窗）。raw.error 来自服务端 CloudTask.Error，escHtml 防注入；
    // 超长省略号 + title 全显。
    const rawMeta = (item.meta && item.meta.raw) || {};
    const errText = kind === 'cloud_task' && item.status === 'failed' ? (rawMeta.error || '') : '';
    const errHtml = errText
      ? '<span style="font-size:11px;color:var(--text-danger);margin-left:8px;max-width:220px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;vertical-align:middle;" title="' + escHtml(errText) + '">' + escHtml(errText) + '</span>'
      : '';
    const cached = _cachedChunksOf(item.meta);
    const totalChunks = item.meta && item.meta.totalChunks ? item.meta.totalChunks : 0;
    const cachedHtml = cached > 0 ? '<span style="font-size:11px;color:var(--text-muted);margin-left:8px;">已缓存 ' + cached + '/' + totalChunks + ' 块</span>' : '';
    // 同步任务附加载体信息（W2）：声明 + 实际用量（直连×N/中继×M）。
    const carrierHtml = kind === 'sync_task' ? _syncCarrierHtml(item) : '';
    const actions = _rowActions(item);
    const detail = kind === 'cloud_group'
      ? '<div id="group-detail-' + escHtml(item.id) + '" style="display:none;padding:0 12px 12px 44px;background:var(--bg-page);"><div class="group-task-list" style="padding:8px;font-size:13px;">加载中...</div></div>'
      : '';
    return '<div class="transfer-row" data-item-id="' + escHtml(item.id) + '" style="display:flex;align-items:center;gap:10px;padding:10px 12px;border-bottom:1px solid var(--border-color);background:var(--bg-container);">' +
      '<span style="font-size:16px;">' + _kindIcon(kind) + '</span>' +
      '<span style="flex:1;min-width:0;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;" title="' + escHtml(title) + '">' + escHtml(titleHtml) + badge + errHtml + cachedHtml + carrierHtml + '</span>' +
      '<span style="white-space:nowrap;">' + _progressHtml(item) + '</span>' +
      '<span class="transfer-actions" style="white-space:nowrap;">' + actions + '</span>' +
      '</div>' + detail;
  }

  // 已完成折叠分组行（summary）：组标签 + 计数；detail id 为 group-detail-<kind>。
  function _groupSummaryHtml(kind, count, detailId) {
    return '<details style="border-bottom:1px solid var(--border-color);"><summary style="cursor:pointer;padding:10px 12px;background:var(--bg-container);color:var(--text-secondary);font-size:13px;">' +
      '✅ 已完成' + _kindLabel(kind) + ' (' + count + ')' +
      '<span style="float:right;font-size:11px;">点击展开</span></summary>' +
      '<div class="group-detail" id="' + detailId + '" style="background:var(--bg-page);">';
  }

  function _completedGroupsHtml(completedItems) {
    const orderedKinds = ['upload', 'download', 'cloud_task', 'cloud_group', 'sync_task'];
    const grouped = {};
    for (const it of completedItems || []) {
      const k = it.kind || 'other';
      (grouped[k] = grouped[k] || []).push(it);
    }
    let html = '';
    const rendered = {};
    for (const k of orderedKinds) {
      const group = grouped[k] || [];
      rendered[k] = true;
      if (group.length === 0) continue;
      html += _groupSummaryHtml(k, group.length, 'group-detail-' + k);
      html += group.map(buildTransferRowHtml).join('');
      html += '</div></details>';
    }
    // **兜底：白名单外的 kind（含缺省 'other'）必须照样成组渲染**。
    // 历史缺陷（2026-12-06）：只遍历上面 5 个 kind ⇒ 任何新 kind / 缺 kind 的已完成项
    // **在界面上完全消失**（既不在运行区、也不在已完成分组里）——用户会以为任务丢了。
    // 这里按 kind 名排序兜底渲染，保证「已完成项一个都不少」。
    const leftovers = Object.keys(grouped).filter(function (k) { return !rendered[k] && grouped[k].length > 0; });
    leftovers.sort();
    for (const k of leftovers) {
      html += _groupSummaryHtml(k, grouped[k].length, 'group-detail-' + k);
      html += grouped[k].map(buildTransferRowHtml).join('');
      html += '</div></details>';
    }
    return html;
  }

  // buildTransferListHtml(items, channel)：过滤 + 已完成按 kind 分组折叠 + 空文案。
  // 无完成项时整个列表平铺（避免空 details 占行）；有完成项时完成后置并折叠。
  function buildTransferListHtml(items, channel) {
    const filtered = filterTransferItems(items, channel);
    if (filtered.length === 0) return '<div class="empty-msg">暂无传输记录</div>';
    const completed = filtered.filter(function (it) { return it.status === 'completed'; });
    if (completed.length === 0 || channel === 'cloud_damaged') {
      // cloud_damaged 频道元素全是「受损」完成项——折叠反而不达筛选目的（需展开才见），
      // 平铺展示以便一键重下（B5-M1）。
      return filtered.map(buildTransferRowHtml).join('');
    }
    const running = filtered.filter(function (it) { return it.status !== 'completed'; });
    return running.map(buildTransferRowHtml).join('') + _completedGroupsHtml(completed);
  }

  // ---- 卷仪表（/api/volumes → 每卷容量/用量进度条） ----
  function volumesTableHtml(vols) {
    if (!vols || vols.length === 0) {
      return '<div class="empty-msg">暂无可见卷</div>';
    }
    let html = '<table style="width:100%;border-collapse:collapse;font-size:14px;">';
    html += '<thead><tr style="background:var(--bg-hover);">';
    html += '<th style="padding:6px 8px;text-align:left;border-bottom:1px solid var(--border-color);">卷</th>';
    html += '<th style="padding:6px 8px;text-align:left;border-bottom:1px solid var(--border-color);">模式</th>';
    html += '<th style="padding:6px 8px;text-align:left;border-bottom:1px solid var(--border-color);">容量</th>';
    html += '<th style="padding:6px 8px;text-align:left;border-bottom:1px solid var(--border-color);">用量</th>';
    html += '<th style="padding:6px 8px;text-align:center;border-bottom:1px solid var(--border-color);">允许</th>';
    html += '<th style="padding:6px 8px;text-align:center;border-bottom:1px solid var(--border-color);">操作</th>';
    html += '</tr></thead><tbody>';
    for (const v of vols || []) {
      const capTxt = v.capacity > 0 ? formatSize(v.capacity) : '不限';
      const bar = (v.capacity > 0 && v.usage >= 0)
        ? buildProgressBar(v.usage, v.capacity)
        : '<div style="font-size:12px;color:var(--text-muted);margin-top:2px;">' + formatSize(v.usage || 0) + '（不限容量）</div>';
      html += '<tr>';
      html += '<td style="padding:6px 8px;border-bottom:1px solid var(--border-color);font-weight:600;">' + escHtml(v.name) + '</td>';
      html += '<td style="padding:6px 8px;border-bottom:1px solid var(--border-color);font-size:12px;color:var(--text-secondary);">' + escHtml(v.mode || '-') + '</td>';
      html += '<td style="padding:6px 8px;border-bottom:1px solid var(--border-color);">' + capTxt + '</td>';
      html += '<td style="padding:6px 8px;border-bottom:1px solid var(--border-color);min-width:180px;">' + bar + '</td>';
      html += '<td style="padding:6px 8px;border-bottom:1px solid var(--border-color);text-align:center;">' + (v.allowed ? '✅' : '❌') + '</td>';
      // 「重建索引」：secretdata 等外部卷内存索引只在挂载时扫描一次，卷被外部改动后
      // 幽灵条目不收敛——按钮触发 POST /api/volumes/refresh（S5；本地卷幂等成功）。
      html += '<td style="padding:6px 8px;border-bottom:1px solid var(--border-color);text-align:center;">' +
        '<button type="button" class="btn btn-sm btn-secondary vol-refresh-btn" data-vol="' + escHtml(v.name) + '" title="重建卷内存索引（外部改动收敛；本地卷无索引则幂等）">重建索引</button></td>';
      html += '</tr>';
    }
    html += '</tbody></table>';
    return html;
  }

  // ---- 云端下载「三行为」表单 ----
  // cloudDownloadFormHtml({volumes, current}) → HTML 字符串。渲染云端下载预览中的
  // 下载行为配置区：转存目标卷下拉（name="transfer-volume"，空选项 = 不转存）+
  // 转存路径输入（name="transfer-path"，可选）+ 「保留服务端副本(save)」「下载到本地
  // (download-local)」复选框。volumes 为卷名字符串数组（或 {name} 对象数组）；
  // current 为预选卷名（高亮）。纯函数，不碰 DOM；值一律 escHtml 转义、
  // 样式走 var(--…) 禁内联亮色 hex（暗色兼容）。
  function cloudDownloadFormHtml(opts) {
    const o = opts || {};
    const vols = Array.isArray(o.volumes) ? o.volumes : [];
    const current = o.current == null ? '' : String(o.current);
    let html = '<div class="cloud-behavior-form" style="margin:12px 0;padding:10px 12px;border:1px solid var(--border-color);border-radius:6px;background:var(--bg-container);">';
    // 候选过滤（B-M1）：服务端 checkTransferVolumePreflight 只接受「已装配的外部卷」且拒绝
    // secrets 密钥卷——本地卷/默认卷与密钥卷选中即 400（用户可见故障）。对象条目按 type 过滤；
    // 纯字符串条目（无 type 信息）保持原样（不下判）。
    html += '<div style="font-size:12px;color:var(--text-secondary);margin-bottom:8px;">下载行为配置（留空 = 保持默认：不转存、保留服务端副本）</div>';
    // 转存目标卷下拉
    html += '<div style="display:flex;align-items:center;gap:8px;margin-bottom:8px;flex-wrap:wrap;">';
    html += '<label for="transfer-volume" style="flex-shrink:0;font-size:13px;color:var(--text-primary);">转存目标卷:</label>';
    html += '<select id="transfer-volume" name="transfer-volume" style="flex:1;min-width:160px;padding:4px 6px;border:1px solid var(--border-input);border-radius:3px;font-size:13px;background:var(--bg-container);color:var(--text-primary);">';
    html += '<option value="">不转存</option>';
    for (const v of vols) {
      const name = (typeof v === 'string') ? v : (v && v.name);
      if (!name) continue;
      if (typeof v !== 'string' && !isTransferTargetVolume(v)) continue;
      const sel = (name === current) ? ' selected' : '';
      html += '<option value="' + escHtml(name) + '"' + sel + '>' + escHtml(name) + '</option>';
    }
    html += '</select>';
    html += '</div>';
    // 转存路径输入
    html += '<div style="display:flex;align-items:center;gap:8px;margin-bottom:8px;flex-wrap:wrap;">';
    html += '<label for="transfer-path" style="flex-shrink:0;font-size:13px;color:var(--text-primary);">转存路径:</label>';
    html += '<input type="text" id="transfer-path" name="transfer-path" placeholder="可选，留空自动派生" style="flex:1;min-width:180px;padding:4px 6px;border:1px solid var(--border-input);border-radius:3px;font-size:13px;font-family:monospace;background:var(--bg-container);color:var(--text-primary);">';
    html += '</div>';
    // meta-extra：转存产物的自定义元数据（JSON 对象；留空不发送 = 零回归）。
    html += '<div style="display:flex;align-items:center;gap:8px;margin-bottom:8px;flex-wrap:wrap;">';
    html += '<label for="meta-extra" style="flex-shrink:0;font-size:13px;color:var(--text-primary);">自定义元数据(JSON):</label>';
    html += '<input type="text" id="meta-extra" name="meta-extra" placeholder="转存产物自定义元数据(JSON对象，留空不发)" style="flex:1;min-width:220px;padding:4px 6px;border:1px solid var(--border-input);border-radius:3px;font-size:13px;font-family:monospace;background:var(--bg-container);color:var(--text-primary);">';
    html += '</div>';
    // 三行为复选框（save 默认勾选 = 保留服务端副本，与后端 save 缺省 true 零回归一致）
    // + integrity-must-pass（默认不勾 = 完整性校验失败默认放行标记，对齐客户端 must-pass 行为）
    html += '<div style="display:flex;gap:16px;flex-wrap:wrap;">';
    html += '<label style="display:flex;align-items:center;gap:6px;font-size:13px;color:var(--text-primary);cursor:pointer;"><input type="checkbox" name="save" checked>保留服务端副本</label>';
    html += '<label style="display:flex;align-items:center;gap:6px;font-size:13px;color:var(--text-primary);cursor:pointer;"><input type="checkbox" name="download-local">下载到本地</label>';
    html += '<label style="display:flex;align-items:center;gap:6px;font-size:13px;color:var(--text-primary);cursor:pointer;"><input type="checkbox" name="integrity-must-pass">强制完整性校验</label>';
    html += '</div>';
    html += '</div>';
    return html;
  }

  // ---- 批量操作结果 ----
  // batchOpSummary(results, actionLabel) → {ok, message}。
  //
  // 服务端 /api/batch/delete 与 /api/batch/rename 回包为
  // {results:[{filename,success,message}]}（**无顶层 success 字段**，见 pkg/server/response.go
  // BatchResponse）。历史缺陷：app.js 曾以 data.success 判定 → 恒为 undefined 假值 →
  // 成功也弹「失败」且不刷新列表。统一在此归一：
  //   - ok 要求 results 非空**且**逐条 success（空 results 视为失败——响应异常）；
  //   - 全成功 message：'<label>完成（N 个）'；
  //   - 有失败 message：'<label>：X 成功 / Y 失败'，附首条失败 message（若有）。
  // 纯函数：不碰 DOM/全局，可 node:test 直测。
  function batchOpSummary(results, actionLabel) {
    const list = Array.isArray(results) ? results : [];
    const label = actionLabel == null ? '' : String(actionLabel);
    if (list.length === 0) {
      return { ok: false, message: label + '：服务器未返回结果' };
    }
    const failed = list.filter(function (r) { return !(r && r.success); });
    const okCount = list.length - failed.length;
    if (failed.length === 0) {
      return { ok: true, message: label + '完成（' + okCount + ' 个）' };
    }
    let message = label + '：' + okCount + ' 成功 / ' + failed.length + ' 失败';
    const firstMsg = failed[0] && failed[0].message;
    if (firstMsg) message += '（' + firstMsg + '）';
    return { ok: false, message: message };
  }

  return {
    escHtml, formatSize, parseSizeText, getChecksumPrefix, bytesToHex, normalizeList, zipNames,
    stripCloudId, isVideoName, isTransferTargetVolume,
    uploadProgressText,
    parseCloudLines, previewKind, buildFileTableHtml, buildFileRowHtml, shareVolumeFor,
    buildMetaReadHtml, humanizeMetaValue, buildMetaModalHtml,
    buildLoadMoreHtml, buildAllLoadedHtml, hubTableHtml, configTableHtml, statsTableHtml,
    auditTableHtml, volumesTableHtml, topologyEdgeColor, topologySvg,
    federationNodesHtml, federationServicesHtml,
    statusText, buildIntegrityBadge, buildProgressBar, cloudTaskActions, buildCloudTaskTableHtml,
    cloudLocation, cloudLocationHtml,
    cloudGroupActions, buildCloudGroupTableHtml, buildVersionTableHtml,
    syncStatusText, buildSyncRowMeta, syncCarrierText, meshStatusHtml,
    TRANSFER_CHANNELS, filterTransferItems, buildTransferRowHtml, buildTransferListHtml,
    batchOpSummary, cloudDownloadFormHtml,
  };
});

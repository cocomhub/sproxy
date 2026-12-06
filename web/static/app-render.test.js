/* SPDX-License-Identifier: Apache-2.0 */
/* global module */
/*
 * app-render.test.js —— app-render.js 纯渲染模块全场景单元测试。
 *
 * 运行：node --test web/static/app-render.test.js（已并入 make web-test）。
 * 覆盖：基础工具 / 列表 / loadMore / hub / config / stats / 云端 / 版本 全纯函数。
 */
'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const path = require('node:path');

const r = require(path.join(__dirname, 'app-render.js'));

// ---- 基础工具 ----
test('formatSize 各档位', () => {
  assert.strictEqual(r.formatSize(0), '0 B');
  assert.strictEqual(r.formatSize(1023), '1023 B');
  assert.strictEqual(r.formatSize(1024), '1.0 KB');
  assert.strictEqual(r.formatSize(1048576), '1.0 MB');
  assert.strictEqual(r.formatSize(1073741824), '1.00 GB');
  assert.strictEqual(r.formatSize(null), '-');
  assert.strictEqual(r.formatSize(undefined), '-');
});

test('escHtml 转义', () => {
  assert.strictEqual(r.escHtml('a&b<c>"d'), 'a&amp;b&lt;c&gt;&quot;d');
  assert.strictEqual(r.escHtml(null), '');
  assert.strictEqual(r.escHtml(undefined), '');
});

test('uploadProgressText 可测入口：进度文案与 upload.js progressText 语义一致', () => {
  // 分块阶段（totalChunks>1 且带 chunkIndex → 分块 i/N）
  assert.deepStrictEqual(r.uploadProgressText('上传中…', 12, 100, 4, 1), { pct: 12, text: '上传中… 12%（12 B/100 B，分块 2/4）' });
  // 计算阶段（无分块）
  assert.deepStrictEqual(r.uploadProgressText('计算 SHA-256…', 5, 10), { pct: 50, text: '计算 SHA-256… 50%（5 B/10 B）' });
  // 边界：total=0 → pct 0；chunkIndex 缺省 → 分块 1/N
  assert.deepStrictEqual(r.uploadProgressText('上传中…', 0, 0, 3), { pct: 0, text: '上传中… 0%（0 B/0 B，分块 1/3）' });
  assert.deepStrictEqual(r.uploadProgressText('下载中…', 7, 8, 2, 0), { pct: 88, text: '下载中… 88%（7 B/8 B，分块 1/2）' });
});

test('getChecksumPrefix + bytesToHex', () => {
  assert.strictEqual(r.getChecksumPrefix(''), '-');
  assert.strictEqual(r.getChecksumPrefix('abc'), 'abc…');
  assert.strictEqual(r.getChecksumPrefix('a'.repeat(20)), 'a'.repeat(16) + '…');
  assert.strictEqual(r.bytesToHex(new Uint8Array([0, 15, 255])), '000fff');
  assert.strictEqual(r.bytesToHex(null), '');
});

test('normalizeList：数组 / {files} / 其它 / 空', () => {
  assert.deepStrictEqual(r.normalizeList([1, 2]), [1, 2]);
  assert.deepStrictEqual(r.normalizeList({ files: [3] }), [3]);
  assert.deepStrictEqual(r.normalizeList({ groups: [4] }), []);
  assert.deepStrictEqual(r.normalizeList({ groups: [4] }, 'groups'), [4]);
  assert.deepStrictEqual(r.normalizeList(null), []);
  assert.deepStrictEqual(r.normalizeList(undefined), []);
  assert.deepStrictEqual(r.normalizeList({}), []);
});

test('zipNames：等长 / 短 filenames / 空', () => {
  assert.deepStrictEqual(r.zipNames(['a', 'b'], ['x', 'y']), [{ url: 'a', filename: 'x' }, { url: 'b', filename: 'y' }]);
  assert.deepStrictEqual(r.zipNames(['a', 'b'], ['x']), [{ url: 'a', filename: 'x' }, { url: 'b', filename: '' }]);
  assert.deepStrictEqual(r.zipNames([], []), []);
  assert.deepStrictEqual(r.zipNames(null, null), []);
});

test('parseCloudLines：Tab 拆分 / 空行过滤 / 空白 / 非字符串', () => {
  assert.deepStrictEqual(r.parseCloudLines('a\tb\n\n c \t preset  '), [{ url: 'a', preset: 'b' }, { url: 'c', preset: 'preset' }]);
  assert.deepStrictEqual(r.parseCloudLines('   '), []);
  assert.deepStrictEqual(r.parseCloudLines(''), []);
  assert.deepStrictEqual(r.parseCloudLines(null), []);
  assert.deepStrictEqual(r.parseCloudLines(42), []);
});

test('previewKind 归类', () => {
  assert.strictEqual(r.previewKind('a.jpg'), 'image');
  assert.strictEqual(r.previewKind('dir/x.PNG'), 'image');
  assert.strictEqual(r.previewKind('a.txt'), 'text');
  assert.strictEqual(r.previewKind('a.go'), 'text');
  assert.strictEqual(r.previewKind('a.bin'), 'download');
  assert.strictEqual(r.previewKind('noext'), 'download');
  assert.strictEqual(r.previewKind(''), 'download');
  assert.strictEqual(r.previewKind(null), 'download');
});

// ---- 视频播放入口判定（VIDEO_EXT 口径：主流浏览器可播/可尝试子集） ----
test('isVideoName 主流浏览器可播/可尝试集合（大小写不敏感）', () => {
  for (const name of ['a.mp4', 'a.MKV', 'a.webm', 'a.AVI', 'a.mov', 'a.ts', 'a.M4V', 'a.ogv', 'a.3gp', 'a.mpg', 'a.mpeg', 'a.vob', 'a.mod', 'a.dat', 'a.3g2']) {
    assert.strictEqual(r.isVideoName(name), true, name + ' 应给 ▶（主流可播或可尝试）');
  }
  // 全浏览器不原生播放（无解码器）→ 不给 ▶ 入口（黑屏无意义，只给下载）
  for (const name of ['a.rmvb', 'a.wmv', 'a.flv', 'a.asf', 'a.f4v']) {
    assert.strictEqual(r.isVideoName(name), false, name + ' 全浏览器不可播 → 不给 ▶');
  }
  // 非视频 / 无扩展名
  for (const name of ['a.txt', 'a.png', 'noext', '', null]) {
    assert.strictEqual(r.isVideoName(name), false, String(name));
  }
});

test('buildFileRowHtml 视频行有 ▶ 播放按钮、全不可播容器无（rmvb/wmv/flv 只给下载）', () => {
  assert.ok(r.buildFileRowHtml({ name: 'a.mp4', size: 10 }, 'a.mp4').includes('file-video-play-btn'));
  assert.ok(r.buildFileRowHtml({ name: 'MOVIE.MKV', size: 10 }, 'MOVIE.MKV').includes('file-video-play-btn'));
  assert.ok(r.buildFileRowHtml({ name: 'a.ogv', size: 10 }, 'a.ogv').includes('file-video-play-btn'),
    'ogv Chrome/Firefox 可播 → 给 ▶');
  assert.ok(!r.buildFileRowHtml({ name: 'a.rmvb', size: 10 }, 'a.rmvb').includes('file-video-play-btn'),
    'rmvb 全浏览器不可播 → 无 ▶ 入口');
  assert.ok(!r.buildFileRowHtml({ name: 'd.mp4', is_dir: true }, 'd.mp4').includes('file-video-play-btn'),
    '目录不给 ▶ 入口');
});

// ---- 文件列表排版（HTML 片段断言 + XSS 转义） ----
test('buildFileRowHtml 文件行含转义 + checksum 前缀', () => {
  const html = r.buildFileRowHtml({ name: 'a<b.txt', size: 2048, checksum: 'c'.repeat(20), is_dir: false }, 'a<b.txt');
  assert.ok(html.includes('a&lt;b.txt'));
  assert.ok(html.includes('2.0 KB'));
  assert.ok(html.includes('data-checksum="' + 'c'.repeat(20) + '"'));
  assert.ok(html.includes('cccccccccccccccc…'));
  assert.ok(!html.includes('<script'));
});

test('buildFileRowHtml 目录行', () => {
  const html = r.buildFileRowHtml({ name: 'd', is_dir: true }, 'd');
  assert.ok(html.includes('d/'));
  assert.ok(html.includes('dir-enter-btn'));
});

test('buildFileRowHtml 文件行卷 badge：有 volume 显示、无 volume 不显示', () => {
  const withVol = r.buildFileRowHtml({ name: 'a.txt', size: 10, volume: 'disk2' }, 'a.txt');
  assert.ok(withVol.includes('vol-badge'));
  assert.ok(withVol.includes('>disk2<'), 'badge 应显示卷名');
  const withoutVol = r.buildFileRowHtml({ name: 'a.txt', size: 10 }, 'a.txt');
  assert.ok(!withoutVol.includes('vol-badge'), '无 volume 字段不显示 badge');
  // XSS：卷名转义
  const xssVol = r.buildFileRowHtml({ name: 'a.txt', size: 10, volume: '<img>' }, 'a.txt');
  assert.ok(!xssVol.includes('<img>'));
  assert.ok(xssVol.includes('&lt;img&gt;'));
});

test('volBadge wrapper 按 category 渲染：volume 缺失/空仍输出 vol-badge-wrapper（过滤视图真实场景）', () => {
  // 常规：volume 非空 + wrapper → vol-badge-wrapper 类 + 🔒 卷名。
  const html = r.buildFileRowHtml({ name: 'a.mp4', is_dir: false, size: 10, volume: 'vault', volume_category: 'wrapper' });
  assert.match(html, /vol-badge-wrapper/);
  assert.ok(html.includes('>🔒 vault<'), 'wrapper 徽标应显示 🔒 + 卷名');
  // 过滤视图真实场景：外部卷目录视图条目 volume 空但 volume_category 在 → 徽标按
  // category 渲染而非 volume，仍输出 vol-badge-wrapper（≤ 早期数据 / 防御路径）。
  const noVol = r.buildFileRowHtml({ name: 'a.mp4', is_dir: false, size: 10, volume_category: 'wrapper' });
  assert.match(noVol, /vol-badge-wrapper/);
  const emptyVol = r.buildFileRowHtml({ name: 'a.mp4', is_dir: false, size: 10, volume: '', volume_category: 'wrapper' });
  assert.match(emptyVol, /vol-badge-wrapper/);
  // 非 wrapper 且无 volume → 仍无 badge（零回归）。
  const plain = r.buildFileRowHtml({ name: 'a.mp4', is_dir: false, size: 10 });
  assert.ok(!plain.includes('vol-badge'), '无 volume 且非 wrapper 不显示 badge');
});

test('buildFileTableHtml 空 / 多行', () => {
  assert.ok(r.buildFileTableHtml([], 'x').includes('</tbody></table>'));
  const html = r.buildFileTableHtml([{ name: 'f1', size: 10, is_dir: false }, { name: 'd2', is_dir: true }], 'sub');
  assert.ok(html.indexOf('f1') < html.indexOf('d2'));
  assert.ok(html.includes('data-subdir="sub/d2"'));
});

test('buildLoadMoreHtml 参数化 + buildAllLoadedHtml', () => {
  assert.strictEqual(r.buildLoadMoreHtml(5, 3, false), '');
  const m = r.buildLoadMoreHtml(5, 3, true);
  assert.ok(m.includes('加载更多 (2)'));
  assert.ok(m.includes('load-more-container'));
  assert.ok(r.buildAllLoadedHtml(5).includes('已加载全部 5 个文件'));
});

// ---- hub / config / stats ----
test('hubTableHtml 空节点 + 单节点', () => {
  assert.ok(r.hubTableHtml([], null).includes('暂无已连接节点'));
  const html = r.hubTableHtml([{ id: 'n1', addr: '1.2.3.4', connected: '2026-01-01T00:00:00Z' }], { nodes_connected: 1 });
  assert.ok(html.includes('已连接节点: <strong>1</strong>'));
  assert.ok(html.includes('n1'));
  assert.ok(html.includes('hub-remove-btn'));
  assert.ok(!html.includes('<b>'), 'node id 应转义');
});

// ---- 拓扑（11.1-⑦）----
test('topologyEdgeColor：RTT 分档边界（<100 绿 / <500 黄 / ≥500 红；未知灰）', () => {
  assert.strictEqual(r.topologyEdgeColor(0), '#27ae60');
  assert.strictEqual(r.topologyEdgeColor(99), '#27ae60');
  assert.strictEqual(r.topologyEdgeColor(100), '#f39c12');
  assert.strictEqual(r.topologyEdgeColor(499), '#f39c12');
  assert.strictEqual(r.topologyEdgeColor(500), '#e74c3c');
  assert.strictEqual(r.topologyEdgeColor(5000), '#e74c3c');
  assert.strictEqual(r.topologyEdgeColor(-1), 'var(--border-color)');
  assert.strictEqual(r.topologyEdgeColor(null), 'var(--border-color)');
  assert.strictEqual(r.topologyEdgeColor(undefined), 'var(--border-color)');
});

test('topologySvg：无节点返回空串（不渲染空图）', () => {
  assert.strictEqual(r.topologySvg(null), '');
  assert.strictEqual(r.topologySvg([]), '');
});

test('topologySvg：渲染 3 节点 + 边色/虚线 + 图例 + 节点 id 转义', () => {
  const nodes = [
    { id: 'node-a', rtt_ms: 50, quality: 'healthy' },
    { id: 'node-b', rtt_ms: 250, quality: 'degraded' },
    { id: 'node-c', rtt_ms: -1, quality: 'stale' },
  ];
  const svg = r.topologySvg(nodes);
  assert.ok(svg.includes('<svg'), '应输出 svg');
  assert.ok(svg.includes('hub'), '应含中心 hub 节点');
  // 3 条边 + 3 个叶子节点圆 + 3 个节点文本。
  assert.strictEqual((svg.match(/<line /g) || []).length, 3, '应有 3 条边');
  assert.strictEqual((svg.match(/<circle /g) || []).length, 4, '中心 + 3 叶子共 4 圆');
  assert.ok(svg.includes('#27ae60'), 'RTT<100 边应绿');
  assert.ok(svg.includes('#f39c12'), 'RTT<500 边应黄');
  assert.ok(svg.includes('stroke-dasharray'), '未知 RTT 边应虚线');
  assert.ok(svg.includes('N/A'), '未知 RTT 应标注 N/A');
  assert.ok(svg.includes('node-a') && svg.includes('node-b') && svg.includes('node-c'), '应含全部节点');
  assert.ok(!svg.includes('<img'), '节点 id 必须转义');
  assert.ok(svg.includes('<span style="color:#27ae60">●'), '应含 RTT 图例');
});

test('topologySvg：>200 节点降级为提示不渲染 svg', () => {
  const many = Array.from({ length: 201 }, (_, i) => ({ id: 'n' + i, rtt_ms: i }));
  const svg = r.topologySvg(many);
  assert.ok(!svg.includes('<svg'), '超限不应渲染 svg');
  assert.ok(svg.includes('超过 200'), '应显示降级提示');
});

test('configTableHtml 全字段 + 编辑面板', () => {
  const html = r.configTableHtml({ log_level: 'info', log_format: 'json', access_keys_set: true, rate_limit_requests: 10, rate_limit_window: '1s', max_storage_bytes: 0, chunk_size: 4194304, upload_session_ttl: '24h', versioning_enabled: false, cloud_max_concurrent: 3, addr: ':1', storage_root: '/u', tls_enabled: false, hub_enabled: false });
  assert.ok(html.includes('运行时配置'));
  assert.ok(html.includes('cfg-log-level'));
  assert.ok(html.includes('cfg-update-log-level'));
  assert.ok(html.includes('4.0 MB'));
  assert.ok(!html.includes('4194304'));
});

test('statsTableHtml 各统计', () => {
  const html = r.statsTableHtml({ storage_root: '/d', total_files: 3, total_size: 1024 }, { total: 10, '2xx': 8, '4xx': 1, '5xx': 1 }, { active_connections: 2, files_uploaded: 3, bytes_uploaded: 1024, files_downloaded: 1, bytes_downloaded: 512, files_deleted: 1 });
  assert.ok(html.includes('/d'));
  assert.ok(html.includes('>3<'));
  assert.ok(html.includes('1.0 KB'));
});

test('volumesTableHtml 空列表 + 多卷仪表', () => {
  assert.ok(r.volumesTableHtml([]).includes('暂无可见卷'));
  assert.ok(r.volumesTableHtml(null).includes('暂无可见卷'));
  const html = r.volumesTableHtml([
    { name: 'main', mode: 'deny', capacity: 0, usage: 10, allowed: true },
    { name: 'disk2', mode: 'allow', capacity: 2048, usage: 1024, allowed: false },
  ]);
  assert.ok(html.includes('main'));
  assert.ok(html.includes('disk2'));
  assert.ok(html.includes('不限'));
  assert.ok(html.includes('1.0 KB'));
  // XSS：卷名转义
  const xss = r.volumesTableHtml([{ name: '<svg onload=1>', mode: 'x', capacity: 0, usage: 0, allowed: true }]);
  assert.ok(!xss.includes('<svg'));
  assert.ok(xss.includes('&lt;svg onload=1&gt;'));
});

// ---- 云端下载三行为表单 ----
test('cloudDownloadFormHtml includes transfer volume selector + three behaviors', () => {
  const html = r.cloudDownloadFormHtml({ volumes: ['local', 'vault'], current: 'vault' });
  assert.match(html, /name="transfer-volume"/);
  assert.match(html, /name="save"/);
  assert.match(html, /name="download-local"/);
  // integrity_must_pass 复选框默认不勾（无 checked 属性），样式走 var(--…)（暗色兼容）。
  assert.match(html, /name="integrity-must-pass"/);
  assert.ok(!/name="integrity-must-pass"\s+checked/.test(html), 'integrity-must-pass 默认不勾选');
  assert.match(html, /var\(--text-primary\)/);
  assert.match(html, /var\(--bg-container\)/);
  assert.match(html, /vault/);
});

test('cloudDownloadFormHtml 过滤服务端必然拒绝的转存候选（U3：仅 secrets）', () => {
  const html = r.cloudDownloadFormHtml({ volumes: [
    { name: 'main', type: 'local' },
    { name: '', type: '' },
    { name: 'mykeys', type: 'secrets' },
    { name: 'bd', type: 'baidupcs' },
    { name: 'vault', type: 'secretdata' }
  ], current: '' });
  assert.ok(html.includes('bd'), '外部卷应保留');
  assert.ok(html.includes('vault'), '封装卷（secretdata）可选作转存目标');
  assert.ok(html.includes('>main<'), '本地卷现可选作转存目标（U3 统一卷模型）');
  assert.ok(!html.includes('mykeys'), 'secrets 密钥卷应被过滤（服务端 400）');
});

test('isTransferTargetVolume 判定口径', () => {
  assert.ok(r.isTransferTargetVolume({ name: 'bd', type: 'baidupcs' }));
  assert.ok(r.isTransferTargetVolume({ name: 'v', type: 'secretdata' }));
  assert.ok(r.isTransferTargetVolume({ name: 'm', type: 'local' }));
  assert.ok(r.isTransferTargetVolume({ name: 'x', type: '' }));
  assert.ok(!r.isTransferTargetVolume({ name: 'k', type: 'secrets' }));
  assert.ok(!r.isTransferTargetVolume(null));
});

// ---- 审计面板 ----
test('auditTableHtml 空事件 → 空占位', () => {
  const html = r.auditTableHtml([]);
  assert.ok(html.includes('暂无审计记录'));
  assert.ok(!html.includes('<table'));
});

test('auditTableHtml 事件行 + 时间格式化', () => {
  const html = r.auditTableHtml([{ action: 'delete', actor: 'ak-1', mesh: 'mesh-a', object_type: 'file', object: 'dir/a.txt', result: 'success', detail: 'to=b.txt', ts: '2026-09-01T12:00:00Z' }]);
  assert.ok(html.includes('delete'));
  assert.ok(html.includes('ak-1'));
  assert.ok(html.includes('mesh-a'));
  assert.ok(html.includes('>卷<'), '表头应含「卷」列');
  assert.ok(html.includes('vault-a') === false, '未给 volume 时不应凭空出现卷名');
  assert.ok(html.includes('dir/a.txt'));
  assert.ok(html.includes('to=b.txt'));
  // 时间列按 locale 格式化（toLocaleString），非原始 ISO 串。
  assert.ok(!html.includes('2026-09-01T12:00:00Z'), '时间应经 toLocaleString 而非原样 ISO');
});

test('auditTableHtml 所有字段过 escHtml 防 XSS（actor/mesh/detail 重点）', () => {
  const html = r.auditTableHtml([{
    action: '<img>', actor: '<script>actor</script>', mesh: '<b>mesh</b>', volume: '<em>vol</em>',
    object_type: '<i>obj</i>', object: '"onmouseover=&', result: '<u>r</u>', detail: '<svg onload=1>', ts: 'x',
  }]);
  assert.ok(!html.includes('<img>'));
  assert.ok(!html.includes('<script>'));
  assert.ok(!html.includes('<svg'));
  assert.ok(html.includes('&lt;script&gt;actor&lt;/script&gt;'), 'actor 应转义');
  assert.ok(html.includes('&lt;b&gt;mesh&lt;/b&gt;'), 'mesh 应转义');
  assert.ok(html.includes('&lt;em&gt;vol&lt;/em&gt;'), 'volume 应转义');
  assert.ok(html.includes('&lt;svg onload=1&gt;'), 'detail 应转义');
  assert.ok(html.includes('&quot;onmouseover=&amp;'));
  assert.ok(!html.includes('<b>mesh</b>'), 'mesh 原始标签不应出现');
});

test('auditTableHtml 缺字段兜底（-）', () => {
  const html = r.auditTableHtml([{}]);
  assert.ok(html.includes('delete') === false, '空事件对象无 action');
  // 无 action/actor 等字段应渲染占位符而非 undefined。
  assert.ok(!html.includes('undefined'));
});

// ---- 云端 / 版本 ----
test('statusText 全状态 + 未知', () => {
  assert.strictEqual(r.statusText('pending'), '⏳ 等待中');
  assert.strictEqual(r.statusText('downloading'), '⬇ 下载中');
  assert.strictEqual(r.statusText('completed'), '✅ 已完成');
  assert.strictEqual(r.statusText('failed'), '❌ 失败');
  assert.strictEqual(r.statusText('cancelled'), '🚫 已取消');
  assert.strictEqual(r.statusText('other'), 'other');
});

test('buildProgressBar 封顶 100% + 0 与 5%', () => {
  const h = r.buildProgressBar(150, 100);
  assert.ok(h.includes('width:100%'));
  assert.ok(r.buildProgressBar(0, 0).includes('width:0%'));
  assert.ok(r.buildProgressBar(10, 200).includes('width:5%'));
});

test('cloudTaskActions 各状态', () => {
  assert.ok(r.cloudTaskActions('t1', 'f', 'completed', '').includes('cloud-download-btn'));
  assert.ok(r.cloudTaskActions('t1', 'f', 'failed', '').includes('cloud-resume-btn'));
  assert.ok(r.cloudTaskActions('t1', 'f', 'pending', '').includes('cloud-cancel-btn'));
  assert.ok(!r.cloudTaskActions('t1', 'f', 'completed', '').includes('cloud-cancel-btn'));
});

// review 4（W2 遗留）：legacy cloudTaskActions 曾硬编码 meta.raw={} → cleaned 分支永不生效、
// 转存 URL 永不展示（回到「已清理显示下载」误导）。raw 透传后必须真值断言。
test('cloudTaskActions cleaned + transfer_url（raw 透传）→ 隐藏下载 + 展示转存', () => {
  const raw = { checksum: 'c1', cleanup_status: 'cleaned', transfer_url: 'secretdata://vault/pikpak/c.bin' };
  const html = r.cloudTaskActions('t1', 'f', 'completed', 'c1', raw);
  assert.ok(!html.includes('cloud-download-btn'), 'cleaned 不应有下载按钮（404 误导）');
  assert.ok(html.includes('已清理'), '应展示已清理标记');
  assert.ok(html.includes('secretdata://vault/pikpak/c.bin'), '应展示转存产物 URL');
  assert.ok(!html.includes('navigator.clipboard.writeText(this.title)'), '不应再内联 onclick 复制（改走委托 data-url + await/catch）');
  assert.ok(html.includes('data-url'), '复制应走 data-url 委托（P1 修复）');
});

test('buildCloudTaskTableHtml / buildCloudGroupTableHtml / buildVersionTableHtml', () => {
  const t = r.buildCloudTaskTableHtml([{ id: 't', filename: 'a.bin', status: 'completed', total_size: 100, checksum: 'c' }]);
  assert.ok(t.includes('a.bin'));
  assert.ok(t.includes('✅ 已完成'));
  const g = r.buildCloudGroupTableHtml([{ id: 'g1', name: 'grp', status: 'completed', completed: 1, total_tasks: 2 }]);
  assert.ok(g.includes('grp'));
  assert.ok(g.includes('1/2'));
  // XSS：id 走 escHtml（修复点）
  const gx = r.buildCloudGroupTableHtml([{ id: '<b>x</b>', name: 'n', status: 'x', completed: 0, total_tasks: 0 }]);
  assert.ok(!gx.includes('<b>x</b>'));
  const v = r.buildVersionTableHtml([{ version_id: 1, created_at: 't', size: 5 }], 'f.txt');
  assert.ok(v.includes('共 1 个版本'));
  assert.ok(v.includes('version-restore-btn'));
  assert.ok(v.includes('5 B'));
});

test('buildVersionTableHtml 空数组', () => {
  assert.ok(r.buildVersionTableHtml([], 'f.txt').includes('共 0 个版本'));
});
// ---- 批量操作结果（batchOpSummary）----
// 服务端 /api/batch/{delete,rename} 返回 {results:[{filename,success,message}]}（无顶层
// success）——四态覆盖：全成功 / 部分失败 / 全失败 / 空 results。
test('batchOpSummary 全成功', () => {
  const s = r.batchOpSummary([{ filename: 'a', success: true }, { filename: 'b', success: true }], '删除');
  assert.strictEqual(s.ok, true);
  assert.strictEqual(s.message, '删除完成（2 个）');
});

test('batchOpSummary 部分失败', () => {
  const s = r.batchOpSummary([
    { filename: 'a', success: true },
    { filename: 'b', success: false, message: '目标已存在' },
  ], '重命名');
  assert.strictEqual(s.ok, false);
  assert.strictEqual(s.message, '重命名：1 成功 / 1 失败（目标已存在）');
});

test('batchOpSummary 全失败', () => {
  const s = r.batchOpSummary([
    { filename: 'a', success: false, message: '校验失败' },
    { filename: 'b', success: false, message: '校验失败' },
  ], '删除');
  assert.strictEqual(s.ok, false);
  // 只附首条失败 message
  assert.strictEqual(s.message, '删除：0 成功 / 2 失败（校验失败）');
});

test('batchOpSummary 空 results / 非数组 / 失败项无 message', () => {
  const empty = r.batchOpSummary([], '删除');
  assert.strictEqual(empty.ok, false);
  assert.strictEqual(empty.message, '删除：服务器未返回结果');
  assert.strictEqual(r.batchOpSummary(null, '删除').ok, false);
  assert.strictEqual(r.batchOpSummary(undefined, '重命名').ok, false);
  // 失败项无 message → 不拼空括号
  const noMsg = r.batchOpSummary([{ filename: 'a', success: false }], '删除');
  assert.strictEqual(noMsg.message, '删除：0 成功 / 1 失败');
});

// ---- 跨节点状态卡与同步载体文案（W1/W2）----

test('meshStatusHtml：渲染两面 + 节点角色 + hub/信令，并标注未运行', () => {
  const st = {
    remote_read: { enabled: true, addr: '127.0.0.1:19000', pinned: 2 },
    remote_write: { enabled: true, addr: '127.0.0.1:19001', pinned: 1 },
    node: { running: false, node_id: 'node-b', webrtc: true, services: ['volread', 'volwrite'] },
    hub_url: 'https://hub.example.com:18083',
    signaling_enabled: true,
  };
  const html = r.meshStatusHtml(st);
  assert.ok(html.includes('跨节点（mesh）'), '应含标题');
  assert.ok(html.includes('127.0.0.1:19000') && html.includes('pin 2'), '只读面地址与 pin 数');
  assert.ok(html.includes('127.0.0.1:19001') && html.includes('pin 1'), '写面地址与 pin 数');
  assert.ok(html.includes('node-b'), '节点 ID');
  assert.ok(html.includes('未运行'), 'running=false 必须显式标注未运行');
  assert.ok(html.includes('WebRTC 直连'), 'webrtc 标记');
  assert.ok(html.includes('volread/volwrite'), '宣告服务');
  assert.ok(html.includes('https://hub.example.com:18083'), 'hub');
  assert.ok(html.includes('已启用'), '信令状态');
});

test('meshStatusHtml：未启用任何面/角色返回空串（不出现空卡）', () => {
  assert.equal(r.meshStatusHtml(null), '');
  assert.equal(r.meshStatusHtml({}), '');
  assert.equal(r.meshStatusHtml({ signaling_enabled: true }), '');
});

test('meshStatusHtml：转义注入内容', () => {
  const html = r.meshStatusHtml({ node: { running: true, node_id: '<img src=x onerror=1>' } });
  assert.ok(!html.includes('<img'), 'node_id 必须被转义');
});

// ---- Hub 联邦视图（roadmap 11.8-B7）----

test('federationNodesHtml：渲染直连 + 联邦候选节点，状态列区分连接/发现', () => {
  const nodes = [
    { id: 'node-a', addr: '192.168.1.1:9000', mesh: '', connected: '2026-09-26T00:00:00Z' },
    // 联邦候选（omitzero）：connected 字段缺失，服务端不上报连接时间。
    { id: 'node-b', addr: '192.168.1.2:9000', mesh: 'prod' },
  ];
  const html = r.federationNodesHtml(nodes);
  assert.ok(html.includes('联邦节点（跨 hub 发现）'), '应含标题');
  assert.ok(html.includes('node-a') && html.includes('192.168.1.1:9000'), '直连节点 id/addr');
  assert.ok(html.includes('默认'), '空 mesh 显示为默认');
  assert.ok(html.includes('prod'), '命名 mesh');
  assert.ok(html.includes('联邦候选'), '无 connected 标注联邦候选');
  assert.ok(html.includes('node-b'), '候选节点也渲染');
});

test('federationNodesHtml：空/非法输入返回空串（不出现空卡）', () => {
  assert.equal(r.federationNodesHtml(null), '');
  assert.equal(r.federationNodesHtml(undefined), '');
  assert.equal(r.federationNodesHtml({}), '');
  assert.equal(r.federationNodesHtml([]), '');
});

test('federationNodesHtml：转义注入内容', () => {
  const html = r.federationNodesHtml([{ id: '<img src=x onerror=1>', addr: 'a', mesh: '' }]);
  assert.ok(!html.includes('<img'), '节点 id 必须被转义（不得出现可执行的 <img 标签）');
});

test('federationServicesHtml：渲染节点宣告服务', () => {
  const svcs = [
    { node: 'node-a', name: 'sg-ssh', addr: 't:22', mesh: 'prod' },
    { node: 'node-b', name: 'volread', addr: '127.0.0.1:19000', mesh: '' },
  ];
  const html = r.federationServicesHtml(svcs);
  assert.ok(html.includes('联邦服务（跨 hub 宣告）'), '应含标题');
  assert.ok(html.includes('sg-ssh') && html.includes('t:22'), '服务名/地址');
  assert.ok(html.includes('volread') && html.includes('127.0.0.1:19000'), '第二个服务');
  assert.ok(html.includes('prod') && html.includes('默认'), 'mesh 列');
});

test('federationServicesHtml：空/非法输入返回空串', () => {
  assert.equal(r.federationServicesHtml(null), '');
  assert.equal(r.federationServicesHtml(undefined), '');
  assert.equal(r.federationServicesHtml({}), '');
  assert.equal(r.federationServicesHtml([]), '');
});

test('federationServicesHtml：转义注入内容', () => {
  const html = r.federationServicesHtml([{ node: '<img src=x onerror=1>', name: 's', addr: 'a', mesh: '' }]);
  assert.ok(!html.includes('<img'), '节点必须被转义');
});

test('syncCarrierText：声明 + 实际用量（直连/中继可同时出现）', () => {
  assert.equal(r.syncCarrierText({ carrierKind: 'mesh', transport: 'webrtc' }), 'mesh/webrtc');
  assert.equal(r.syncCarrierText({ carrierKind: 'mesh' }), 'mesh/auto', '未声明 transport 时按 auto');
  assert.equal(r.syncCarrierText({ carrierKind: 'direct' }), 'direct');
  assert.equal(
    r.syncCarrierText({ carrierKind: 'mesh', transport: 'auto', carriers: { webrtc: 2, relay: 1 } }),
    'mesh/auto · 直连×2/中继×1'
  );
  assert.equal(r.syncCarrierText({ carrierKind: 'mesh', transport: 'auto', carriers: { relay: 3 } }), 'mesh/auto · 中继×3');
  assert.equal(r.syncCarrierText({}), '', '无载体信息时不显示');
  assert.equal(r.syncCarrierText(null), '');
});

test('buildTransferRowHtml：同步行显示载体信息（无载体信息的行不受影响）', () => {
  const withCarrier = r.buildTransferRowHtml({
    id: 'sync-1', kind: 'sync_task', filename: 'data', status: 'completed',
    carrierKind: 'mesh', transport: 'webrtc', carriers: { webrtc: 1 },
  });
  assert.ok(withCarrier.includes('mesh/webrtc · 直连×1'), '同步行应含载体文案');

  const plain = r.buildTransferRowHtml({ id: 'sync-2', kind: 'sync_task', filename: 'data', status: 'completed' });
  assert.ok(!plain.includes('mesh/'), '无载体信息时不得出现载体文案');

  const uploadRow = r.buildTransferRowHtml({ id: 'u1', kind: 'upload', filename: 'a.txt', status: 'uploading', total: 10, loaded: 5 });
  assert.ok(!uploadRow.includes('直连×'), '非同步行不受影响');
});

test('buildIntegrityBadge：damaged 黄色 / unverified 灰色 / verified 与缺省 空', () => {
  const mk = (st) => ({ kind: 'cloud_task', meta: { raw: { integrity_status: st } } });
  assert.match(r.buildIntegrityBadge('cloud_task', mk('damaged')), /完整性异常/);
  assert.match(r.buildIntegrityBadge('cloud_task', mk('unverified')), /未校验/);
  assert.equal(r.buildIntegrityBadge('cloud_task', mk('verified')), '');
  assert.equal(r.buildIntegrityBadge('cloud_task', mk('')), '');
  assert.equal(r.buildIntegrityBadge('cloud_task', null), '');
  assert.equal(r.buildIntegrityBadge('cloud_task', {}), '');
  // 非云任务类型无标记
  assert.equal(r.buildIntegrityBadge('sync_task', mk('damaged')), '');
});

// 分享按钮必须带**文件行自身所在卷**（data-volume）：外部卷/加密卷分享依赖它定位源文件
// （服务端 resolveShareSource 的 volume 参数）；缺了会退化成「服务端自动定位」。
test('buildFileRowHtml 分享按钮带 data-volume（行卷优先）', () => {
  const withVol = r.buildFileRowHtml({ name: 'a.txt', size: 10, volume: 'vault' }, 'a.txt');
  assert.ok(withVol.includes('file-share-btn'), '分享按钮存在');
  assert.ok(withVol.includes('data-volume="vault"'), 'data-volume 应取行卷');
  const withoutVol = r.buildFileRowHtml({ name: 'a.txt', size: 10 }, 'a.txt');
  assert.ok(withoutVol.includes('data-volume=""'), '无行卷时为空串（服务端自动定位）');
});

// 下载/预览/删除/重命名按钮同样必须带**文件行自身所在卷**（data-volume）：外部/加密卷上
// 这些操作依赖行卷做 ?volume= 定位（用户裁定 2026-10-27：行卷优先，回落当前过滤卷）。
test('buildFileRowHtml 下载/预览/删除/重命名按钮带 data-volume（行卷优先）', () => {
  const withVol = r.buildFileRowHtml({ name: 'a.txt', size: 10, volume: 'disk2' }, 'a.txt');
  assert.ok(withVol.includes('file-download-btn'), '下载按钮存在');
  assert.ok(withVol.includes('file-preview-btn'), '预览按钮存在');
  assert.ok(withVol.includes('file-delete-btn'), '删除按钮存在');
  assert.ok(withVol.includes('file-rename-btn'), '重命名按钮存在');
  assert.ok(withVol.includes('data-volume="disk2"'), '行操作 data-volume 应取行卷');
  // 行卷 + 过滤卷同名时以行卷为准（多卷聚合列表下最准确）。
  const noVol = r.buildFileRowHtml({ name: 'a.txt', size: 10 }, 'a.txt');
  assert.ok(noVol.includes('data-volume=""'), '无行卷时为空串（回落过滤卷/auto）');
});

test('shareVolumeFor：行卷优先 → 过滤卷 → 空（自动定位）', () => {
  assert.equal(r.shareVolumeFor('vault', 'default'), 'vault', '行卷优先（多卷同名不漏定位）');
  assert.equal(r.shareVolumeFor('', 'vault'), 'vault', '无行卷时用过滤卷');
  assert.equal(r.shareVolumeFor('', ''), '', '皆空 ⇒ 不发送 volume');
  assert.equal(r.shareVolumeFor(undefined, undefined), '', 'undefined 也归一为空串');
});

// ---- meta extra（2026-10-26 读闭环）：徽标 + 弹窗渲染 ----

// 文件行的 meta 徽标：有 extra 时显示键数，无/空时不显示。
// 变异：把 metaBadge 条件改成恒显示 → 无 extra 用例红。
test('buildFileRowHtml meta 徽标：有 extra 显示键数，无则不显示', () => {
  const withExtra = r.buildFileRowHtml({ name: 'a.txt', size: 10, extra: { code: 'X', maker: 'Y' } }, 'a.txt');
  assert.ok(withExtra.includes('meta-badge'), '有 extra 应渲染 meta-badge');
  assert.ok(withExtra.includes('📄 2'), '徽标应显示键数 2');
  const noExtra = r.buildFileRowHtml({ name: 'b.txt', size: 10 }, 'b.txt');
  assert.ok(!noExtra.includes('meta-badge'), '无 extra 不应渲染徽标');
  const emptyExtra = r.buildFileRowHtml({ name: 'c.txt', size: 10, extra: {} }, 'c.txt');
  assert.ok(!emptyExtra.includes('meta-badge'), '空 extra 不应渲染徽标');
});

// 每行必须有「元数据」按钮（UI 入口）。
test('buildFileRowHtml 含元数据按钮', () => {
  const html = r.buildFileRowHtml({ name: 'a.txt', size: 10 }, 'a.txt');
  assert.ok(html.includes('file-meta-btn'), '元数据按钮存在');
  assert.ok(html.includes('data-filename="a.txt"'), '按钮带文件名');
});

// 空 extra → 「暂无元数据」占位；非空 → 逐键渲染 key 与 value。
test('buildMetaReadHtml：空占位 + 逐键渲染', () => {
  assert.match(r.buildMetaReadHtml({}), /暂无元数据/);
  assert.match(r.buildMetaReadHtml(null), /暂无元数据/);
  const html = r.buildMetaReadHtml({ code: 'ABC-001', maker: 'STUDIO X' });
  assert.ok(html.includes('code') && html.includes('ABC-001'));
  assert.ok(html.includes('maker') && html.includes('STUDIO X'));
});

// 弹窗 HTML：包含读区、编辑 textarea（预填当前 extra JSON）、三个模式按钮。
test('buildMetaModalHtml：读区 + 编辑区 + 三模式按钮', () => {
  const html = r.buildMetaModalHtml('dir/a.mp4', { code: 'X' });
  assert.ok(html.includes('meta-read-area'), '读区');
  assert.ok(html.includes('id="meta-edit-json"'), '编辑 textarea');
  // textarea 预填当前 extra（JSON 经 escHtml 转义为 HTML 实体形态）。
  assert.ok(html.includes('code'), 'textarea 应含键 code');
  assert.ok(html.includes('meta-save-btn'), '合并保存按钮');
  assert.ok(html.includes('meta-replace-btn'), '整表替换按钮');
  assert.ok(html.includes('meta-delete-key-btn'), '删除键按钮');
  assert.ok(html.includes('dir/a.mp4'), '显示目标文件名');
});

// HTML 转义：extra 值含 <script> 必须被转义（防 XSS）。
test('buildMetaReadHtml 转义恶意值', () => {
  const html = r.buildMetaReadHtml({ x_tag: '<script>alert(1)</script>' });
  assert.ok(!html.includes('<script>'), '不得输出未转义的 script 标签');
  assert.ok(html.includes('&lt;script&gt;'), '应转义为实体');
});

// 「重建索引」按钮（S5）：卷面板每行应有 vol-refresh-btn（data-vol 转义）。
test('volumesTableHtml 每卷行含「重建索引」按钮（S5）', () => {
  const html = r.volumesTableHtml([{ name: 'vault', mode: 'allow', capacity: 0, usage: 10, allowed: true }]);
  assert.ok(html.includes('vol-refresh-btn'), '应有 vol-refresh-btn');
  assert.ok(html.includes('data-vol="vault"'), 'data-vol 应取卷名');
  assert.ok(html.includes('重建索引'), '按钮文案');
});

test('volumesTableHtml 重建索引按钮 HTML 转义卷名', () => {
  const html = r.volumesTableHtml([{ name: 'a"b', mode: 'deny', capacity: 0, usage: 0, allowed: false }]);
  assert.ok(html.includes('data-vol="a&quot;b"'), '卷名应转义（防注入）');
});

// cloudDownloadFormHtml 含 meta-extra 输入（转存产物自定义元数据），且无内联亮色 hex。
test('cloudDownloadFormHtml 含 meta-extra 输入框', () => {
  const html = r.cloudDownloadFormHtml({ volumes: [{ name: 'v1', type: 'secretdata' }] });
  assert.ok(html.includes('name="meta-extra"'), '应含 name="meta-extra" 输入');
  assert.ok(html.includes('cloud-behavior-form'), '应含行为表单容器');
  assert.ok(!/#[0-9a-fA-F]{6}/.test(html), '不应内联亮色 hex（暗色兼容）');
});

// humanizeMetaValue：读区人类可视化（时间键转本地时区、URL 解码可见字符）——
// 编辑区 textarea 仍是原始 JSON（可修复），此函数只作用读区展示。
test('humanizeMetaValue 时间转本地 + URL 解码可见', () => {
  // 时间键（UTC RFC3339）→ 本地时区可读
  const t = r.humanizeMetaValue('transferred_at', '2026-10-28T03:00:55Z');
  assert.ok(t.includes('2026'), '应含年份');
  assert.ok(t.includes(':'), '应含时分秒');
  assert.ok(!t.includes('Z'), '不应再显示 UTC Z');
  // URL 键百分号编码 → 可见字符
  const u = r.humanizeMetaValue('source_url', 'https://example.com/s/abc?spx_target=%E4%B8%AD%E6%96%87.mp4');
  assert.ok(u.includes('中文.mp4'), '应解码为可见中文');
  assert.ok(!u.includes('%E4'), '不应残留编码');
  // 普通键原样
  assert.strictEqual(r.humanizeMetaValue('checksum', 'abc123'), 'abc123');
  // 非法时间原样（不崩）
  assert.strictEqual(r.humanizeMetaValue('transferred_at', 'not-a-time'), 'not-a-time');
});

// buildMetaReadHtml 读区渲染用 humanize（source_url 显示解码后内容）。
test('buildMetaReadHtml 读区展示解码 URL', () => {
  const html = r.buildMetaReadHtml({ source_url: 'https://example.com/s/a?spx_target=%E4%B8%AD%E6%96%87.mp4' });
  assert.ok(html.includes('中文.mp4'), '读区应显示解码可见字符');
  assert.ok(!html.includes('%E4%B8%AD'), '读区不应残留编码');
});

// cloudLocation / cloudLocationHtml：用户实测「下载完成但找不到文件」（2026-12-01）——
// 落点必须在行上直接可见，且区分「卷内副本（删任务不删）」与「cloud 桶临时目录」。
test('cloudLocation 三种落点：转存/临时桶/已清理', () => {
  assert.deepStrictEqual(r.cloudLocation({ transfer: { volume: 'baidu', path: 'jav/a.mp4' } }),
    { kind: 'transfer', text: 'baidu:jav/a.mp4', volume: 'baidu', path: 'jav/a.mp4' });
  assert.strictEqual(r.cloudLocation({}).kind, 'bucket');
  assert.strictEqual(r.cloudLocation({ artifacts_removed: true }).kind, 'removed');
  // 已清理但仍有转存 ⇒ 内容在卷里（应显示为 transfer，而不是"已清理"）
  assert.strictEqual(r.cloudLocation({ artifacts_removed: true, transfer: { volume: 'v', path: 'p' } }).kind, 'transfer');
});

test('cloudLocationHtml 给出可复制路径；纯桶明确警示临时性', () => {
  const t = r.cloudLocationHtml({ transfer: { volume: 'v', path: 'p/a.bin' } });
  assert.match(t, /转存至 v:p\/a\.bin/);
  assert.match(t, /cloud-loc-copy/);
  const b = r.cloudLocationHtml({});
  assert.match(b, /cloud-loc-bucket/);
  assert.match(b, /cloud 桶临时目录/);
  const rem = r.cloudLocationHtml({ artifacts_removed: true });
  assert.match(rem, /cloud-loc-removed/);
});

test('cloudTaskActions completed + artifacts_removed ⇒ 不提供下载，仍显示落点', () => {
  const html = r.cloudTaskActions('cloud-1', 'a.bin', 'completed', 'sum', {
    artifacts_removed: true, transfer: { volume: 'baidu', path: 'jav/a.bin' },
  });
  assert.ok(!html.includes('cloud-download-btn'), '产物已清理时不得提供下载（会 410）');
  assert.match(html, /转存至 baidu:jav\/a\.bin/);
  const noTransfer = r.cloudTaskActions('cloud-2', 'b.bin', 'completed', 'sum', { artifacts_removed: true });
  assert.ok(!noTransfer.includes('cloud-download-btn'));
  assert.match(noTransfer, /cloud 桶临时目录|产物已清理/);
});

// ---- 已完成分组：白名单外 kind 不得被丢弃（2026-12-06 缺陷） ----
test('buildTransferListHtml 已完成项按 kind 分组，白名单外 kind 也渲染', () => {
  const items = [
    { id: 'u1', kind: 'upload', filename: 'a.bin', status: 'completed' },
    { id: 'o1', filename: 'no-kind.bin', status: 'completed' },          // 缺 kind ⇒ 'other'
    { id: 'x1', kind: 'brand_new_kind', filename: 'new.bin', status: 'completed' },
  ];
  const html = r.buildTransferListHtml(items, 'all');
  // 白名单内（upload）照常成组
  assert.ok(html.includes('group-detail-upload'), 'upload 组必须渲染');
  // **历史缺陷**：缺 kind 与未知 kind 的已完成项此前**完全不出现**在列表里
  assert.ok(html.includes('no-kind.bin'), '缺 kind 的已完成项必须可见（曾被静默丢弃）');
  assert.ok(html.includes('new.bin'), '未知 kind 的已完成项必须可见（曾被静默丢弃）');
  assert.ok(html.includes('group-detail-other'), "缺 kind 应归入 other 组");
  assert.ok(html.includes('group-detail-brand_new_kind'), '未知 kind 应自成一组');
});

test('buildTransferListHtml 只有未知 kind 时也必须有分组（不能整块消失）', () => {
  const html = r.buildTransferListHtml([{ id: 'o', filename: 'only.bin', status: 'completed' }], 'all');
  assert.ok(html.includes('only.bin'));
  assert.ok(html.includes('✅ 已完成'), '应出现「已完成」分组标题');
});

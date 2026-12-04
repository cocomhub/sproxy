// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// issues.test.js node --test 单测（「待处理事项」渲染纯函数 + 请求构造）。

'use strict';
const test = require('node:test');
const assert = require('node:assert');
const m = require('./issues.js');

test('issueStatusLabel 状态标签与颜色（needs_human 必须最醒目）', () => {
  assert.strictEqual(m.issueStatusLabel('needs_human'), '需人工接入');
  assert.strictEqual(m.issueStatusLabel('open'), '待处理');
  assert.strictEqual(m.issueStatusLabel('resolved'), '已解决');
  assert.notStrictEqual(m.issueStatusColor('needs_human'), m.issueStatusColor('open'));
});

test('issuesStatsHtml 空状态给出明确提示', () => {
  assert.ok(m.issuesStatsHtml({}).includes('暂无待处理事项'));
  assert.ok(m.issuesStatsHtml(null).includes('暂无待处理事项'));
});

test('issuesStatsHtml 展示各状态计数', () => {
  const html = m.issuesStatsHtml({ needs_human: 2, open: 1, resolved: 3 });
  assert.ok(html.includes('需人工接入'));
  assert.ok(html.includes('>2<'));
  assert.ok(html.includes('>1<'));
});

test('issuesListHtml 空列表提示', () => {
  assert.ok(m.issuesListHtml({ items: [] }).includes('未发现待处理事项'));
});

test('issuesListHtml 渲染关键列 + 人工解决按钮 + 详细原因', () => {
  const html = m.issuesListHtml({
    items: [{
      id: 'dir_meta_ambiguous:abc', kind: 'dir_meta_ambiguous', volume: 'baidu',
      path: 'ACME [OypE/abc]', status: 'needs_human', retryable: false, attempts: 0,
      detail: '容器内有 2 个 dir-meta；建议：人工仲裁后经 GC 清理旧 blob',
      last_error: '删除旧目录 meta 失败',
    }],
  });
  assert.ok(html.includes('dir_meta_ambiguous'));
  assert.ok(html.includes('baidu'));
  assert.ok(html.includes('需人工决策'));
  assert.ok(html.includes('人工仲裁'));          // 详细失败原因必须可见
  assert.ok(html.includes('删除旧目录 meta 失败')); // 最近失败也要可见
  assert.ok(html.includes('issues-resolve-btn'));
  assert.ok(html.includes('data-id="dir_meta_ambiguous:abc"'));
});

test('issuesListHtml 可重试项标注重试次数', () => {
  const html = m.issuesListHtml({
    items: [{ id: 'x', kind: 'container_not_indexed', volume: 'v', path: 'p', status: 'open', retryable: true, attempts: 2, detail: 'd' }],
  });
  assert.ok(html.includes('可自动重试'));
  assert.ok(html.includes('已试 2 次'));
});

test('issuesListHtml 转义（防注入）', () => {
  const html = m.issuesListHtml({ items: [{ id: 'a"b', kind: 'k', volume: '<v>', path: 'p', status: 'open', detail: '<script>' }] });
  assert.ok(!html.includes('<script>'));
  assert.ok(html.includes('&lt;script&gt;'));
  assert.ok(html.includes('&quot;'));
});

test('issuesFiltersHtml 含筛选控件与两个动作按钮', () => {
  const html = m.issuesFiltersHtml({ status: 'needs_human', volume: 'baidu', unresolved: true });
  assert.ok(html.includes('id="issues-status"'));
  assert.ok(html.includes('id="issues-volume"'));
  assert.ok(html.includes('value="baidu"'));
  assert.ok(html.includes('checked'));
  assert.ok(html.includes('id="issues-scan-btn"'));
  assert.ok(html.includes('selected'));
});

test('issuesPanelHtml 组合汇总+筛选+列表', () => {
  const html = m.issuesPanelHtml({ stats: { needs_human: 1 }, items: [] }, {});
  assert.ok(html.includes('需人工接入'));
  assert.ok(html.includes('未发现待处理事项'));
  assert.ok(html.includes('issues-refresh-btn'));
});

test('issuesDetailHtml 含 ID/原因/解决说明', () => {
  const html = m.issuesDetailHtml({ id: 'i1', status: 'resolved', kind: 'k', volume: 'v', path: 'p', detail: 'd', resolution: '人工已处置' });
  assert.ok(html.includes('i1'));
  assert.ok(html.includes('人工已处置'));
  assert.ok(!m.issuesDetailHtml(null).includes('i1'));
});

test('issuesResolveQuery 对 id/note 做 URL 编码（note 含空格中文不得破坏请求）', () => {
  const q = m.issuesResolveQuery('a b', '已确认保留 Version 较大者并经 GC 删除旧 blob');
  assert.ok(q.startsWith('/api/issues/resolve?id='));
  assert.ok(!q.includes(' '));
  assert.ok(q.includes('note='));
  assert.ok(q.includes('%20') || q.includes('+'));
});

test('issuesListQuery 组装筛选参数（空则不带头）', () => {
  assert.strictEqual(m.issuesListQuery({}), '/api/issues');
  assert.strictEqual(m.issuesListQuery({ status: 'needs_human', volume: 'baidu', unresolved: true }),
    '/api/issues?status=needs_human&volume=baidu&unresolved=1');
  assert.strictEqual(m.issuesListQuery({ kind: 'dir_meta_ambiguous' }), '/api/issues?kind=dir_meta_ambiguous');
});

test('issuesCloudRetryPayload 用卷+路径精确定位（云端下载重试，2026-11-22）', () => {
  assert.deepStrictEqual(m.issuesCloudRetryPayload('baidu', 'jav/x/1.mp4'), {
    transfer_volume: 'baidu', transfer_path: 'jav/x/1.mp4', force: true,
  });
  // 缺字段也要给出稳定结构（服务端会 400 并给出明确错误，不静默成功）。
  assert.deepStrictEqual(m.issuesCloudRetryPayload(null, null), {
    transfer_volume: '', transfer_path: '', force: true,
  });
});

test('issuesBatchRetryPayloads 只取可定位的云端下载失败项', () => {
  const got = m.issuesBatchRetryPayloads([
    { id: '1', kind: 'cloud_download_failed', volume: 'baidu', path: 'jav/a.mp4' },
    { id: '2', kind: 'upload_failed', volume: 'baidu', path: 'jav/b.mp4' },      // 类型不符
    { id: '3', kind: 'cloud_download_failed', volume: '', path: 'jav/c.mp4' },   // 缺卷
  ]);
  assert.strictEqual(got.length, 1);
  assert.deepStrictEqual(got[0], { transfer_volume: 'baidu', transfer_path: 'jav/a.mp4', force: true });
});

test('issueKindLabel/issueKindOptions 类型中文标签（未知原样）', () => {
  assert.strictEqual(m.issueKindLabel('cloud_download_failed'), '云端下载失败');
  assert.strictEqual(m.issueKindLabel('upload_failed'), '上传/转存失败');
  assert.strictEqual(m.issueKindLabel('brand_new_kind'), 'brand_new_kind'); // 不吞信息
  const opts = m.issueKindOptions();
  assert.ok(opts.includes('cloud_download_failed'));
  assert.ok(opts.includes('blob_pending_verify'));
});

test('issuesRowDetailHtml 展示时间线/重试计划/解决说明', () => {
  const html = m.issuesRowDetailHtml({
    id: 'i1', first_seen: '2026-11-20T01:00:00Z', last_seen: '2026-11-22T01:00:00Z',
    occurrences: 3, attempts: 2, next_retry_at: '2026-11-22T02:00:00Z', retryable: true,
    last_error: 'boom', resolved_at: '', resolution: '', detail: '人工需要重传',
  });
  assert.ok(html.includes('首次发现') && html.includes('2026-11-20T01:00:00Z'));
  assert.ok(html.includes('3'));                        // 出现次数
  assert.ok(html.includes('下次 2026-11-22T02:00:00Z'));
  assert.ok(html.includes('可自动重试') && html.includes('是'));
  assert.ok(html.includes('boom'));
  assert.ok(html.includes('人工需要重传'));
  assert.strictEqual(m.issuesRowDetailHtml(null), '');
});

test('issuesCSVField/issuesExportCSV 按 RFC4180 转义', () => {
  assert.strictEqual(m.issuesCSVField('a,b'), '"a,b"');
  assert.strictEqual(m.issuesCSVField('he said "hi"'), '"he said ""hi"""');
  assert.strictEqual(m.issuesCSVField('line1\nline2'), '"line1\nline2"');
  assert.strictEqual(m.issuesCSVField(undefined), '');
  const csv = m.issuesExportCSV([
    { id: 'i1', kind: 'cloud_download_failed', status: 'needs_human', volume: 'baidu',
      path: 'jav/a,b.mp4', attempts: 3, occurrences: 5, retryable: false, last_error: 'x' },
  ]);
  const lines = csv.trim().split('\n');
  assert.ok(lines[0].startsWith('id,kind,kind_label,status'));
  assert.ok(lines[1].includes('"jav/a,b.mp4"'));       // 逗号转义
  assert.ok(lines[1].includes('云端下载失败'));         // 中文类型标签
  assert.ok(lines[1].includes(',no,'));                 // retryable
  assert.strictEqual(m.issuesExportCSV([]).trim().split('\n').length, 1);
});

// blob_read_failed（2026-12-04）：读取时发现存储数据不可解密 ⇒ 必须有自己的中文标签，
// 否则 UI 显示原始 kind 字符串（用户无法理解「文件永久不可读」）。
test('issueKindLabel: blob_read_failed 有可读标签', () => {
  const label = m.issueKindLabel('blob_read_failed');
  assert.notStrictEqual(label, 'blob_read_failed', '缺少中文标签 ⇒ UI 会显示原始 kind');
  assert.ok(label.includes('不可读'), '标签必须说明后果（文件不可读）：' + label);
  assert.ok(m.issueKindOptions().includes('blob_read_failed'), '未进入筛选下拉 ⇒ 无法按类型筛选');
});

// volume_meta_undecryptable（2026-12-04）：卷级「整卷不可读」必须有自己的中文标签，
// 否则运维只看到一个原始 kind，无法立刻判断是密钥/密文问题（应优先于文件级事项处置）。
test('issueKindLabel: volume_meta_undecryptable 有可读标签', () => {
  const label = m.issueKindLabel('volume_meta_undecryptable');
  assert.notStrictEqual(label, 'volume_meta_undecryptable');
  assert.ok(label.includes('卷'), '标签必须点明是卷级问题：' + label);
  assert.ok(m.issueKindOptions().includes('volume_meta_undecryptable'));
});

// dir_container_duplicate（2026-12-04）：影子容器里的数据**未挂载**，标签必须说清后果，
// 否则运维只看到一个 kind，不会去核对落选容器里是否有未挂载内容。
test('issueKindLabel: dir_container_duplicate 有可读标签', () => {
  const label = m.issueKindLabel('dir_container_duplicate');
  assert.notStrictEqual(label, 'dir_container_duplicate');
  assert.ok(label.includes('未挂载'), '标签必须点明数据未挂载：' + label);
  assert.ok(m.issueKindOptions().includes('dir_container_duplicate'));
});

// blob_chunk_missing（2026-12-04）：分块缺失的文件**不可读**，标签必须点明「需重传」。
test('issueKindLabel: blob_chunk_missing 有可读标签', () => {
  const label = m.issueKindLabel('blob_chunk_missing');
  assert.notStrictEqual(label, 'blob_chunk_missing');
  assert.ok(label.includes('重传'), '标签必须给出处置（需重传）：' + label);
  assert.ok(m.issueKindOptions().includes('blob_chunk_missing'));
});

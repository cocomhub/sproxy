// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// 云端任务表格渲染（单一实现）：传输页与控制台「云端任务」分区共用。
// 只做 DOM 行渲染；操作以回调交给调用方（取消/重试/删除）。
'use strict';

(function () {
  if (typeof window === 'undefined') {
    // node 单测入口：导出不依赖 DOM 的纯函数（function 声明提升，故此处可用）。
    if (typeof module !== 'undefined' && module.exports) {
      module.exports = {
        statusClass: statusClass,
        destructiveHint: destructiveHint
      };
    }
    return;
  }
  var fmt = window.sharedFormat;
  var ctLabel = function (s) { return (window.ctStatusLabel ? window.ctStatusLabel(s) : (s || '—')); };
  var ctPct = function (t) { return (window.ctProgressPercent ? window.ctProgressPercent(t) : null); };

  function statusClass(s) {
    if (s === 'completed') { return 'pill-ok'; }
    if (s === 'failed') { return 'pill-bad'; }
    if (s === 'cancelled') { return 'pill-mute'; }
    return 'pill-info';
  }

  /** 完整性徽标：verified（通过）/ damaged（损坏）/ 空（未校验）。 */
  function integrityBadge(t) {
    var st = t && t.integrity_status;
    if (!st) { return null; }
    var span = document.createElement('span');
    span.className = 'pill ' + (st === 'verified' ? 'pill-ok' : (st === 'damaged' ? 'pill-bad' : 'pill-mute'));
    span.style.marginLeft = '6px';
    span.textContent = st === 'verified' ? '完整' : (st === 'damaged' ? '损坏' : st);
    span.setAttribute('data-integrity', st);
    return span;
  }

  /**
   * 断点徽标：cancelled/failed 且服务端记录了 PartialSize ⇒ 显示「断点 X（可续传）」。
   *
   * 为什么重要：取消/失败后的任务**保留 .partial 断点**（2026-11-26 语义：取消=中断），
   * 续传会从断点继续；此前 UI 只显示「失败」+ 一个笼统「重试」，用户无法判断重试是**续传**
   * 还是**从零重下**（后者在慢源上代价是几小时）。
   */
  /**
   * artifactsBadge 任务行上的「产物已清理」徽标（2026-12-11 实测缺口）。
   *
   * 为什么需要：产物按保留策略清理后记录仍在、状态仍显示「已完成」——列表里看不出内容已没，
   * 用户会点「预览/下载」（服务端 plan 已只保留「换链接重下」，但行上没有解释）。
   * 文案与提示复用 `cloud-tasks.js` 的唯一来源（`ctArtifactsLabel` / `ctArtifactsTitle`）。
   */
  function artifactsBadge(t) {
    if (!t || !t.artifacts_removed) { return null; }
    var span = document.createElement('span');
    span.className = 'pill pill-warn';
    span.textContent = (typeof window !== 'undefined' && window.ctArtifactsLabel) || '产物已清理';
    var tip = (typeof window !== 'undefined' && window.ctArtifactsTitle) || '';
    if (tip) { span.title = tip; }
    return span;
  }

  function resumeBadge(t) {
    var d = t && t.diagnostics;
    if (!d || !d.partial_size || d.partial_size <= 0) { return null; }
    if (t.status !== 'cancelled' && t.status !== 'failed') { return null; }
    var span = document.createElement('span');
    span.className = 'pill pill-info';
    span.style.marginLeft = '6px';
    span.setAttribute('data-resume', '1');
    span.title = '已保留断点，重试将从断点继续（不重下已完成块）';
    span.textContent = '断点 ' + (fmt ? fmt.formatSize(d.partial_size) : d.partial_size);
    return span;
  }

  /**
   * inflightGuard 写操作在途保护（唯一实现 `v2/inflight.js`）。
   *
   * 为什么需要（2026-12-07，人工使用体验）：任务行的 plan 动作（取消 / 重试 / 删除 / 换源…）
   * 点下去**按钮不禁用、也没有任何进行中提示** ⇒ 慢网络下连点会重复提交：第二次通常失败（已取消/
   * 已不存在）⇒ toast 报「操作失败」，但第一次其实成功了（假失败）。
   * 本层是传输页与控制台共用的渲染层 ⇒ 一处接线，两个页面的所有任务按钮都受保护。
   */
  // **必须透传 opts**：本地 2 参包装会把 `{ label: '处理中…' }` 静默丢掉，
  // 于是按钮只变灰、文案不变（实测：卷「刷新」按钮忙碌时仍显示「刷新」，
  // 用户以为没反应 ⇒ 连点 ⇒ 重复全量重扫）。这里直接委托唯一实现。
  // inflightGuard：唯一实现 `v2/inflight.js`；缺库容错统一在 `v2/dom.js`（本文件不再各写一份）。
  var inflightGuard = (typeof window !== 'undefined' && window.v2dom) ? window.v2dom.inflightGuard
    : (typeof require === 'function' ? require('./dom.js').inflightGuard : function (btn, fn) { return fn(); });

  function actionBtn(text, handler) {
    var b = document.createElement('button');
    b.type = 'button'; b.className = 'btn btn-sm btn-ghost'; b.textContent = text;
    // 读类动作（详情/预览）不返回 Promise ⇒ guard 不改变行为；写类动作会自动禁用并忽略重复点击。
    b.addEventListener('click', inflightGuard(b, handler));
    return b;
  }

  /**
   * @param {HTMLElement} tbody
   * @param {Array} tasks
   * @param {{onAction?:function(string, object)}} [opts]
   */
  function render(tbody, tasks, opts) {
    if (!tbody) { return; }
    var o = opts || {};
    tbody.textContent = '';
    (Array.isArray(tasks) ? tasks : []).forEach(function (t) {
      var tr = document.createElement('tr');
      // 行标识：键盘行导航（j/k/x）按 `tr[data-task-id]` 定位（与文件页 `tr[data-name]` 同一套语义）。
      if (t && t.id) { tr.setAttribute('data-task-id', String(t.id)); }
      if (o.selectable) {
        var pickTd = document.createElement('td');
        var cb = document.createElement('input');
        cb.type = 'checkbox'; cb.className = 'cb';
        cb.setAttribute('aria-label', '选择任务 ' + (t.filename || t.id));
        cb.checked = !!(o.isSelected && o.isSelected(t));
        cb.addEventListener('change', function () {
          if (o.onToggle) { o.onToggle(t, cb.checked); }
        });
        var hit = document.createElement('label');
        hit.className = 'cb-hit';
        hit.appendChild(cb);
        pickTd.appendChild(hit);
        tr.appendChild(pickTd);
      }
      var nameTd = document.createElement('td');
      // `clip`：任务名回落到 URL 时可能极长（带查询串）⇒ 必须换行，否则把状态/进度列挤出屏幕。
      nameTd.className = 'clip mono name';
      nameTd.setAttribute('data-label', '任务');
      var shownName = t.filename || t.url || t.id;
      nameTd.textContent = shownName;
      // 长任务名（尤其是回落到 URL 时）在窄屏会折行/被裁 ⇒ 悬停必须能看到完整来源
      // （名字与 URL 都有时两行都给，否则只看得到其中一个）。
      nameTd.title = (t.filename && t.url) ? (t.filename + String.fromCharCode(10) + t.url) : shownName;
      nameTd.setAttribute('data-i18n-skip', ''); // 任务名/URL 是数据
      tr.appendChild(nameTd);

      var stTd = document.createElement('td');
      stTd.setAttribute('data-label', '状态');
      var pill = document.createElement('span');
      pill.className = 'pill ' + statusClass(t.status);
      pill.textContent = ctLabel(t.status);
      stTd.appendChild(pill);
      var badge = integrityBadge(t);
      if (badge) { stTd.appendChild(badge); }
      var rb = resumeBadge(t);
      if (rb) { stTd.appendChild(rb); }
      var ab = artifactsBadge(t);
      if (ab) { stTd.appendChild(ab); }
      tr.appendChild(stTd);

      var pgTd = document.createElement('td');
      pgTd.setAttribute('data-label', '进度');
      var p = ctPct(t);
      var bar = document.createElement('div');
      bar.className = 'bar' + (t.status === 'failed' ? ' bad' : '') + (p == null ? ' unknown' : '');
      var fill = document.createElement('i');
      fill.style.width = (p == null ? 0 : p) + '%';
      bar.appendChild(fill);
      var txt = document.createElement('div');
      txt.className = 'muted'; txt.style.fontSize = '11px';
      txt.textContent = p == null ? '—' : (p + '%');
      pgTd.appendChild(bar); pgTd.appendChild(txt);
      tr.appendChild(pgTd);

      var szTd = document.createElement('td');
      szTd.className = 'r num';
      szTd.setAttribute('data-label', '大小');
      // 服务端语义：`TotalSize<=0` = **大小未知**（还没拿到响应头/分片信息），不是「空文件」。
      // 直接走 formatSize 会显示「0 B」，用户会以为文件是空的（排序/区间过滤也按未知处理）。
      szTd.textContent = (t.total_size > 0) ? (fmt ? fmt.formatSize(t.total_size) : '—') : '未知';
      tr.appendChild(szTd);

      var upTd = document.createElement('td');
      upTd.className = 'num muted';
      upTd.setAttribute('data-label', '更新');
      upTd.textContent = t.updated_at && fmt ? fmt.formatTime(Date.parse(t.updated_at)) : '—';
      tr.appendChild(upTd);

      var actTd = document.createElement('td');
      actTd.className = 'r actions';
      var fire = function (kind) {
        // **必须透传 Promise**：guard 只在拿到 thenable 时才禁用按钮并短路重复触发。
        if (o.onAction) { return o.onAction(kind, t); }
        return undefined;
      };
      if (o.onDetail) {
        // `data-task-detail`：键盘行导航的 Enter 用它定位「详情」按钮（与文件页 Enter=打开当前行同语义）。
        var det = actionBtn('详情', function () { o.onDetail(t); });
        det.setAttribute('data-task-detail', '1');
        actTd.appendChild(det);
      }
      if (o.onPreview && t.status === 'completed') {
        actTd.appendChild(actionBtn('预览', function () { o.onPreview(t); }));
      }
      // **服务端 action plan 优先**：可用性判据（有无可续断点 / 有无备选源 / 产物是否完整）
      // 只有服务端知道；此前前端硬编码「重试」会把必然失败或无意义的动作也渲染出来。
      //
      // 注意：plan 只替代「重试/取消」这类**状态相关**动作，**不能**吞掉通用动作
      // （详情/预览/删除）—— 控制台的「详情」就依赖 onDetail，早期版本在这里提前 return
      // 直接把详情按钮弄没了（e2e「任务详情未渲染」抓到的真实回归）。
      var hasPlan = Array.isArray(t.actions) && t.actions.length > 0;
      if (hasPlan) {
        t.actions.forEach(function (plan) {
          if (!plan || !plan.action) { return; }
          var b = document.createElement('button');
          b.type = 'button';
          b.className = 'btn btn-sm ' + (plan.disabled ? 'btn-ghost' : '');
          b.textContent = plan.label || plan.action;
          b.setAttribute('data-plan-action', plan.action);
          if (plan.disabled) {
            b.disabled = true;
            b.title = plan.reason || '当前不可用';
          } else if (plan.hint) {
            b.title = plan.hint;
          }
          b.addEventListener('click', inflightGuard(b, function () { return fire(plan.action); }));
          actTd.appendChild(b);
        });
      }
      if (!hasPlan && (t.status === 'pending' || t.status === 'downloading')) {
        actTd.appendChild(actionBtn('取消', function () { return fire('cancel'); }));
      }
      if (!hasPlan && t.status === 'failed') {
        actTd.appendChild(actionBtn('重试', function () { return fire('retry'); }));
      }
      if (t.status === 'completed' || t.status === 'cancelled' || t.status === 'failed') {
        actTd.appendChild(actionBtn('删除', function () { return fire('delete'); }));
      }
      tr.appendChild(actTd);
      tbody.appendChild(tr);
    });
  }

  /**
   * 服务端 action plan 里出现的动作集合（除 cancel/delete 外都走统一端点）。
   * `needs_url` 的动作需要用户补一个 URL（换链接重试）。
   */
  var PLAN_ACTIONS = ['retry_download', 'retry_transfer', 'retry_transfer_overwrite',
    'rotate_source', 'discard_partial', 'retry_from_url'];

  /**
   * 破坏性任务动作：执行前必须**用户显式确认**。
   *
   * `retry_transfer_overwrite` 是服务端 plan 里唯一的破坏性动作（目标已存在时覆盖写入，
   * 无备份）—— 批量动作已把它排除（`console.js: pickRetryAction` 跳过），但**单条**
   * 此前是点一下就执行：误点即毁掉线上已有文件，且不可撤销。此处统一加确认
   * （传输页与控制台共用本层 ⇒ 一处生效，不靠各页自己记得）。
   */
  var DESTRUCTIVE = ['retry_transfer_overwrite'];

  /** 覆盖确认的可读描述（用于对话框文案，e2e 断言也用它）。 */
  function destructiveHint(kind) {
    if (kind === 'retry_transfer_overwrite') {
      return '将覆盖目标位置已存在的文件（无备份、不可撤销）';
    }
    return '';
  }

  /** 可注入的确认实现（默认确认框）；测试/嵌入方可替换为 window.v2confirm。 */
  function confirmDestructive(kind, task, then) {
    var msg = [destructiveHint(kind), '', '任务：' + ((task && (task.filename || task.id)) || '')].join(String.fromCharCode(10));
    if (typeof window.v2confirm === 'function') {
      // **返回**包装 Promise：调用方可据此串联/等待；对话框开关由 `then` 的返回值决定。
      return window.v2confirm({ title: '确认覆盖写入？', message: msg, okText: '覆盖写入', danger: true }, then);
    }
    if (typeof window.confirm === 'function' && window.confirm(msg)) { return then(); }
  }

  /** 统一执行任务动作（取消 / 服务端 plan 动作 / 重试 / 删除），供传输页与控制台复用。 */
  function perform(kind, task, api, done, extraURL) {
    if (DESTRUCTIVE.indexOf(kind) >= 0) {
      // 确认后才真正执行（取消/删除不是本层判据的一部分，保持原语义）。
      if (!extraURL && !(task && task.__confirmed)) {
        // **回调返回 Promise**：`v2confirm` 见到 Promise 才保持对话框打开、Ok 变「处理中…」
        // 并阻止二次提交（否则覆盖写入/删除点一次看不到任何反馈，很容易再点一次）。
        confirmDestructive(kind, task, function () {
          return perform(kind, Object.assign({}, task, { __confirmed: true }), api, done);
        });
        return Promise.resolve();
      }
    }
    var path, opts;
    if (PLAN_ACTIONS.indexOf(kind) >= 0) {
      var body = { action: kind };
      if (kind === 'retry_from_url') {
        if (!extraURL) {
          if (done) { done(false, new Error('换链接重试需要提供新的下载链接')); }
          return Promise.resolve();
        }
        body.url = extraURL;
      }
      return api.json('POST', '/api/cloud/tasks/' + encodeURIComponent(task.id) + '/actions', {
        body: new TextEncoder().encode(JSON.stringify(body)),
        contentType: 'application/json'
      }).then(function () { if (done) { done(true, kind); } })
        .catch(function (e) { if (done) { done(false, e); } });
    }
    if (kind === 'cancel') {
      path = '/api/cloud/tasks/' + encodeURIComponent(task.id) + '/cancel';
      opts = {};
    } else if (kind === 'retry') {
      path = '/api/cloud/tasks/retry';
      opts = {
        body: new TextEncoder().encode(JSON.stringify({ task_id: task.id, force: true })),
        contentType: 'application/json'
      };
    } else if (kind === 'delete') {
      path = '/api/cloud/tasks/' + encodeURIComponent(task.id);
      opts = undefined;
    } else {
      return Promise.resolve();
    }
    var method = kind === 'delete' ? 'DELETE' : 'POST';
    return api.json(method, path, opts).then(function () { if (done) { done(true, kind); } })
      .catch(function (e) { if (done) { done(false, e); } });
  }

  window.v2cloudTable = {
    render: render, statusClass: statusClass, perform: perform,
    DESTRUCTIVE: DESTRUCTIVE, destructiveHint: destructiveHint,
    integrityBadge: integrityBadge, resumeBadge: resumeBadge, artifactsBadge: artifactsBadge,
    PLAN_ACTIONS: PLAN_ACTIONS
  };
})();

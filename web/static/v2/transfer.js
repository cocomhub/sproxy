// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// v2 传输页（P2a）：云端任务列表/筛选/操作/自动刷新。
// 展示逻辑复用 cloud-tasks.js 的 ctStatusLabel/ctProgressPercent/ctSummary 等纯函数。
'use strict';

(function () {
  if (typeof document === 'undefined') { return; }
  var api = window.v2api, fmt = window.sharedFormat;
  var ct = window.ctStatusLabel ? window : null; // cloud-tasks.js 以全局函数暴露
  if (!api || !fmt) { return; }

  var PAGE_TASKS = 100;
  var PAGE_GROUPS = 50;
  var state = {
    tasks: [], groups: [], syncs: [], filter: '', timer: null, auto: true, loading: false,
    // 分页元信息（服务端返回 total；此前固定 limit 且忽略 total ⇒ 静默截断 + 假计数）
    taskMeta: { loaded: 0, total: -1, hasTotal: false, hasMore: false },
    groupMeta: { loaded: 0, total: -1, hasTotal: false, hasMore: false }
  };
  var pg = window.v2paging;

  /** DOM 小工具：唯一实现在 v2/dom.js（`el` 在 22 个视图里各写过一份）。 */
  var el = (typeof window !== 'undefined' && window.v2dom) ? window.v2dom.el : function (id) { return document.getElementById(id); };

  /** 广播侧栏徽标（nav-badges.js 监听；未加载时静默）。 */

  /** 「最新请求胜出」令牌（唯一实现见 v2/latest.js；未装配时退化为不丢弃）。 */
  function latestToken(channel) {
    return (typeof window !== 'undefined' && window.v2latest)
      ? window.v2latest.track(channel)
      : { stale: function () { return false; } };
  }

  function badge(route, count) {
    try {
      document.dispatchEvent(new CustomEvent('v2:badge', { detail: { route: route, count: count } }));
    } catch (e) { /* 忽略 */ }
  }

  function statusClass(s) {
    if (s === 'completed') { return 'pill-ok'; }
    if (s === 'failed') { return 'pill-bad'; }
    if (s === 'cancelled') { return 'pill-mute'; }
    return 'pill-info';
  }
  function label(s) { return ct ? ct.ctStatusLabel(s) : (s || '—'); }
  /** 任务进度百分比（语义不同于 v2dom.pct 的 used/total —— 故不叫 pct，避免误用）。 */
  function progressPct(t) {
    var p = ct ? ct.ctProgressPercent(t) : null;
    return p == null ? null : p;
  }
  function summarize(list) {
    if (ct && ct.ctSummarize) { return ct.ctSummarize(list); }
    var out = { total: 0, running: 0, failed: 0, completed: 0 };
    list.forEach(function (t) {
      out.total += 1;
      if (t.status === 'failed') { out.failed += 1; }
      else if (t.status === 'completed') { out.completed += 1; }
      else if (t.status !== 'cancelled') { out.running += 1; }
    });
    return out;
  }
  function matchFilter(t) {
    if (!state.filter) { return true; }
    if (state.filter === 'running') { return t.status === 'pending' || t.status === 'downloading'; }
    if (state.filter === 'failed') { return t.status === 'failed'; }
    if (state.filter === 'completed') { return t.status === 'completed'; }
    return true;
  }

  /**
   * 服务端/网络错误 → 用户可读文案 + 技术口径 + 是否值得重试。
   *
   * 此前横幅直接把 `err.message` 拼进去 ⇒ 用户看到「同步任务加载失败：sync not configured」
   * 这类中英混杂、且语义错误（"未配置"不是"失败"）的提示。统一走 `v2errorText.classify`：
   * 用户语言进正文，原文进 title（排障线索不丢），并按 kind 决定是否给重试。
   */
  // 错误映射：**唯一实现**在 v2/error-text.js（window.v2err），此处只做别名。
  var errInfo = (typeof window !== 'undefined' && window.v2err) ? window.v2err.info : function () { throw new Error('v2err not loaded: error-text.js must load before view scripts'); };

  function setState(kind, text, tech) {
    var box = el('v2-tf-state');
    if (!box) { return; }
    if (!kind) { box.hidden = true; box.textContent = ''; box.removeAttribute('title'); return; }
    // 委托 v2/banner.js（唯一实现）：拿到 aria-live 播报 + 统一的 kind 语义 + 「重试」按钮。
    if (window.v2banner) {
      window.v2banner.show(box, text, {
        kind: kind, tech: tech,
        retry: kind === 'error' ? function () { load(false); } : null
      });
      return;
    }
    box.hidden = false;
    box.className = 'banner' + ((kind === 'error' || kind === 'warn') ? ' banner-warn' : '');
    box.textContent = text;
    if (tech) { box.title = tech; } else { box.removeAttribute('title'); }
  }

  function actionBtn(text, handler) {
    var b = document.createElement('button');
    b.type = 'button'; b.className = 'btn btn-sm btn-ghost'; b.textContent = text;
    b.addEventListener('click', handler);
    return b;
  }

  /**
   * 破坏性动作的显式确认（与云端任务动作、文件页删除同一实现 `v2confirm`）。
   *
   * 未装配 confirm（脚本缺失）时**直接执行**：确认是体验保障，不应让功能不可用
   * （既有 `v2confirm` 调用点同此语义）。
   */
  /**
   * confirmDo 统一包装破坏性确认。
   *
   * **必须返回 Promise**：`v2confirm` 见到 Promise 才保持对话框打开、把 Ok 变「处理中…」并阻止二次提交。
   * 此前这里丢弃了返回值，且下面三个调用点的回调也不返回 ⇒ 点「删除」框秒关，请求在途时毫无反馈
   * （与 #1837/#1842 同一契约，只是多了一层 `confirmDo` 间接）。
   *
   * @returns {Promise|undefined}
   */
  function confirmDo(title, message, okText, fn) {
    if (typeof window.v2confirm !== 'function') { return Promise.resolve(fn()); }
    return window.v2confirm({ title: title, message: message, okText: okText, danger: true }, fn);
  }

  function run(promise, okMsg) {
    return promise.then(function () { if (window.v2toast) { window.v2toast('ok', okMsg); } load(); })
      .catch(function (e) { if (window.v2toast) { window.v2toast('bad', errInfo(e, '操作').text); } });
  }

  function render() {
    var body = el('v2-tf-body');
    if (!body) { return; }
    var rows = state.tasks.filter(matchFilter);
    window.v2cloudTable.render(body, rows, {
      onAction: function (kind, t) { return taskAction(kind, t); },
      onPreview: function (t) {
        if (window.v2preview && window.v2preview.openCloudTask) {
          window.v2preview.openCloudTask(t.id, t.filename);
        }
      }
    });
    var empty = el('v2-tf-empty');
    if (empty) { empty.hidden = rows.length > 0; }
    var s = summarize(state.tasks);
    var set = function (id, v) { var n = el(id); if (n) { n.textContent = String(v); } };
    /**
     * setChip 写筛选 chip 的计数，并给**整个 chip**一个可读的 `aria-label`。
     *
     * 为什么（2026-12-07，人工使用体验 / 无障碍）：chip 的内容是「全部 12+」——
     * 读屏把数字当成按钮名的一部分念出来，用户听不出这是"任务数"还是"页码"，也不知道 `+` 是什么。
     * `aria-label` 写整句（`全部：12+ 个任务`），`title` 给出 `+` 的含义（未全部加载）。
     *
     * @param {string} chipId chip 元素 id（不是数字 span 的 id）
     * @param {string} numId 数字 span 的 id
     * @param {number} n 计数
     * @param {string} name 筛选名（全部 / 进行中 / 失败 / 已完成）
     */
    var setChip = function (chipId, numId, n, name) {
      var num = el(numId);
      var text = mark(n);
      if (num) { num.textContent = text; }
      var chip = el(chipId);
      if (!chip) { return; }
      var I = (typeof window !== 'undefined') ? window.v2i18n : null;
      var tpl = '{{name}}：{{n}} 个任务';
      chip.setAttribute('aria-label', (I && I.tp) ? I.tp(tpl, { name: name, n: text }) : tpl);
      if (partial) { chip.title = '数字后带 + 表示只统计了已加载的任务（还有更多未加载）'; }
      else { chip.removeAttribute('title'); }
    };
    // 计数基于**已加载**子集：未全部加载时必须标注，否则就是新的假数据。
    // 标注口径统一在 v2/count.js（`+` 与 title 说明都由它给）。
    var partial = pg.partial(state.taskMeta);
    var mark = function (n) { return partial ? (n + '+') : String(n); };
    setChip('v2-tf-all-chip', 'v2-tf-all', s.total, '全部');
    setChip('v2-tf-running-chip', 'v2-tf-running', s.running, '进行中');
    setChip('v2-tf-failed-chip', 'v2-tf-failed', s.failed, '失败');
    setChip('v2-tf-completed-chip', 'v2-tf-completed', s.completed, '已完成');
    renderTaskMore();
    // 侧栏徽标 = 进行中数量（0 也显示，避免"徽标消失=未知"）。
    badge('transfer', s.running);
    try {
      document.dispatchEvent(new CustomEvent('v2:subtitle', {
        detail: { route: 'transfer', text: '/ ' + s.total + ' 个任务 · ' + s.running + ' 进行中' }
      }));
    } catch (e) { /* 忽略 */ }
  }

  /** 动作中文名（服务端 plan 的 label 优先；这里只兜底少数固定动作）。 */
  function actionName(kind, t) {
    if (Array.isArray(t && t.actions)) {
      for (var i = 0; i < t.actions.length; i += 1) {
        if (t.actions[i] && t.actions[i].action === kind) { return t.actions[i].label || kind; }
      }
    }
    var m = { 'delete': '删除', 'retry': '重试', 'cancel': '取消' };
    return m[kind] || kind;
  }

  function taskAction(kind, t) {
    // `retry_from_url`（换链接重试）需要用户补 URL —— 这是服务端 plan 里 needs_url 的唯一动作。
    // 用 v2 对话框而不是 window.prompt：原生弹窗阻塞渲染进程、无样式，且**无法做输入校验**
    // （非 http(s) 的输入只能等服务端 400，用户看不出哪里错）。
    if (kind === 'retry_from_url') {
      if (!window.v2confirm) { return; }
      // **回调形态**（与 createSecret 同一纪律）：Promise 形态会在点确定的瞬间关框，
      // 于是「请求已发出但框已消失、无任何反馈」⇒ 用户再点一次 ⇒ 重复提交（同一任务重试两次）。
      // 回调返回 Promise 时对话框保持打开、按钮禁用，失败原因显示在框里（可直接改链接重试）。
      return window.v2confirm.open({
        title: '换链接重试',
        message: '输入新的下载链接（同名文件；断点可能不适用）',
        label: '下载链接',
        okText: '重试',
        mode: 'input',
        // 本地即时校验：只放行 http(s)（与服务端 SSRF 白名单同一门槛的**子集**，
        // 内网地址是否允许由服务端按 allow_private 判定，前端不猜）。
        validate: function (v) {
          if (!/^https?:\/\//i.test(v)) { return '链接必须以 http:// 或 https:// 开头'; }
          return '';
        }
      }, function (url) {
        return runAction(kind, t, url);
      });
    }
    return runAction(kind, t, '');
  }

  /**
   * 提交任务动作并给出反馈（提示走 toast，失败带服务端原因）。
   *
   * **返回 Promise**：`perform` 内部把失败 catch 掉了（只回调 done(false,e)），
   * 所以这里要把失败重新抛出去 —— 否则确认框会以为成功而关掉，用户看不到原因。
   */
  function runAction(kind, t, extraURL) {
    return new Promise(function (resolve, reject) {
      window.v2cloudTable.perform(kind, t, api, function (ok, e) {
        if (ok) {
          if (window.v2toast) { window.v2toast('ok', '已执行：' + actionName(kind, t)); }
          load();
          resolve();
          return;
        }
        if (window.v2toast) {
          window.v2toast('bad', errInfo(e, actionName(kind, t) || '操作').text, errInfo(e).tech);
        }
        reject(e instanceof Error ? e : new Error(String(e && e.message ? e.message : e)));
      }, extraURL);
    });
  }

  function renderGroups() {
    var body = el('v2-grp-body');
    if (!body) { return; }
    renderGroupMore();
    body.textContent = '';
    state.groups.forEach(function (g) {
      var tr = document.createElement('tr');
      var nameTd = document.createElement('td');
      nameTd.textContent = g.name || g.id;
      nameTd.className = 'mono';
      tr.appendChild(nameTd);

      var stTd = document.createElement('td');
      var pill = document.createElement('span');
      pill.className = 'pill ' + statusClass(g.status);
      pill.textContent = label(g.status);
      stTd.appendChild(pill);
      tr.appendChild(stTd);

      var pgTd = document.createElement('td');
      var total = Number(g.total_tasks) || 0;
      var done = Number(g.completed) || 0;
      var p = total ? Math.round(done / total * 100) : 0;
      var bar = document.createElement('div'); bar.className = 'bar';
      var fill = document.createElement('i'); fill.style.width = p + '%';
      bar.appendChild(fill);
      var txt = document.createElement('div');
      txt.className = 'muted'; txt.style.fontSize = '11px';
      txt.textContent = done + ' / ' + total + ' · ' + p + '%';
      pgTd.appendChild(bar); pgTd.appendChild(txt);
      tr.appendChild(pgTd);

      var failTd = document.createElement('td');
      failTd.className = 'r num';
      failTd.textContent = String(g.failed || 0);
      tr.appendChild(failTd);

      var upTd = document.createElement('td');
      upTd.className = 'num muted';
      upTd.textContent = g.updated_at ? fmt.formatTime(Date.parse(g.updated_at)) : '—';
      tr.appendChild(upTd);

      var actTd = document.createElement('td');
      actTd.className = 'r actions';
      if (g.status === 'downloading' || g.status === 'pending') {
        actTd.appendChild(actionBtn('取消', function () {
          run(api.json('POST', '/api/cloud/groups/' + encodeURIComponent(g.id) + '/cancel', {}), '已取消组');
        }));
      }
      if (g.status === 'failed' || g.status === 'cancelled') {
        actTd.appendChild(actionBtn('整组重试', function () {
          run(api.json('POST', '/api/cloud/groups/' + encodeURIComponent(g.id) + '/resume', {
            body: new TextEncoder().encode(JSON.stringify({ force: true })),
            contentType: 'application/json'
          }), '已提交整组重试');
        }));
      }
      var prog = window.v2chain ? window.v2chain.groupProgress(g) : null;
      if (g.failed) {
        actTd.appendChild(actionBtn('重试失败项', function () {
          run(api.json('POST', '/api/cloud/tasks/retry', {
            body: new TextEncoder().encode(JSON.stringify({ group_id: g.id, force: true })),
            contentType: 'application/json'
          }), '已提交重试失败项');
        }));
      }
      if (g.status !== 'downloading' && g.status !== 'pending') {
        actTd.appendChild(actionBtn('打包已完成', function () { archiveGroup(g, false); }));
        // 「打包全部」始终可见：未全部完成时服务端 require_all 会 409 并列出未完成项
        // （让用户明确知道「全有」不满足，而不是按钮凭空消失）。
        if (prog && prog.total > 0) {
          actTd.appendChild(actionBtn('打包全部', function () { archiveGroup(g, true); }));
        }
      }
      if (g.status !== 'downloading' && g.status !== 'pending') {
        actTd.appendChild(actionBtn('删除', function () {
          // 破坏性动作显式确认（此前直接删组：误点一次即丢失组内任务的组织关系）。
          confirmDo('删除任务组？', '组内任务不会被删除，但组本身与链式关系将移除。', '删除',
            function () { return run(api.json('DELETE', '/api/cloud/groups/' + encodeURIComponent(g.id)), '已删除组'); });
        }));
      }
      tr.appendChild(actTd);
      body.appendChild(tr);
    });
    var empty = el('v2-grp-empty');
    if (empty) { empty.hidden = state.groups.length > 0; }
  }

  /** 组归档：requireAll=true 时服务端「全有或全无」（有未完成项 ⇒ 409 并列出）。 */
  function archiveGroup(g, requireAll) {
    var name = window.v2chain ? window.v2chain.defaultArchiveName() : 'archive.tar.gz';
    if (g.name) { name = String(g.name).replace(/[^\w.-]+/g, '-') + '.tar.gz'; }
    var payload = { archive_name: name };
    if (requireAll) { payload.require_all = true; }
    api.json('POST', '/api/cloud/groups/' + encodeURIComponent(g.id) + '/archive', {
      body: new TextEncoder().encode(JSON.stringify(payload)),
      contentType: 'application/json'
    }).then(function (res) {
      if (window.v2toast) { window.v2toast('ok', '已打包 ' + ((res && res.file) || name)); }
      loadGroups();
    }).catch(function (e) {
      if (window.v2toast) { window.v2toast('bad', errInfo(e, '打包').text); }
    });
  }

  // chainRun 启动一个链式下载的收尾编排：轮询组到终态 → 全部完成则按 config 归档。
  var chainRuns = Object.create(null);

  function chainRun(cfg) {
    if (!cfg || !cfg.groupID) { return; }
    var gid = cfg.groupID;
    if (chainRuns[gid]) { return; }
    chainRuns[gid] = { cfg: cfg, timer: null };
    var tick = function () {
      // 路由 + 页面可见 + 用户开关（poll-gate）：后台标签页每 3s 拉组进度毫无意义。
      if (!shouldPollNow('#/transfer')) { return; }
      api.json('GET', '/api/cloud/groups/' + encodeURIComponent(gid))
        .then(function (g) {
          var prog = window.v2chain ? window.v2chain.groupProgress(g) : { ready: false };
          if (prog.ready) {
            stopChain(gid);
            if (cfg.autoArchive) { archiveGroup(g, true); }
            if (window.v2toast) { window.v2toast('ok', '链式下载完成：全部 ' + prog.total + ' 项就绪'); }
          } else if (g && (g.status === 'failed' || g.status === 'cancelled')) {
            stopChain(gid);
            if (window.v2toast) {
              window.v2toast('warn', '链式下载未全部完成（失败 ' + (prog.failed || 0) + ' 项），请重试失败项或打包已完成');
            }
          }
          loadGroups();
        })
        .catch(function () { /* 网络抖动：下个周期再试 */ });
    };
    chainRuns[gid].timer = setInterval(tick, 3000);
    tick();
  }

  function stopChain(gid) {
    var r = chainRuns[gid];
    if (r && r.timer) { clearInterval(r.timer); }
    delete chainRuns[gid];
  }

  window.v2chainRun = chainRun;

  function loadGroups(append) {
    setGroupState('', '');
    var before = append ? state.groups.length : 0;
    var tok = latestToken('transfer:groups');
    api.json('GET', pg.pageURL('/api/cloud/groups', before, PAGE_GROUPS))
      .then(function (body) {
      if (tok.stale()) { return; }
        var page = (body && (body.groups || body.items)) || [];
        state.groups = append ? state.groups.concat(page) : page;
        var meta = pg.pageMeta({ groups: page, total: body ? body.total : undefined }, 'groups', before);
        if (!meta.hasTotal) { meta.hasMore = pg.inferHasMore(meta.pageCount, PAGE_GROUPS); }
        state.groupMeta = meta;
        renderGroups();   // 内部按 rows 数量恢复空态可见性（失败态掩盖会被这里重置）
      })
      .catch(function (e) {
        var info = errInfo(e, '任务组加载');
        setGroupState('error', info.text, info.tech);
        // 失败 ≠ 没有：隐藏空态（否则「任务组加载失败」与「暂无任务组」两个矛盾结论并存，
        // 实测 transfer 页 500 时就是这样）。
        if (typeof window !== 'undefined' && window.v2dom) { window.v2dom.emptyGate('v2-grp-empty').unknown(); }
      });
  }

  /** 任务组「已加载 / 共 N」+ 加载更多。 */
  function renderGroupMore() {
    var wrap = el('v2-grp-more-wrap');
    var label = el('v2-grp-loaded');
    var meta = state.groupMeta || {};
    if (wrap) { wrap.hidden = !meta.hasMore; }
    if (label) { label.textContent = pg.loadedText(meta); }
  }

  function setGroupState(kind, text, tech) {
    var box = el('v2-grp-state');
    if (!box) { return; }
    if (!kind) { box.hidden = true; box.textContent = ''; if (box.removeAttribute) { box.removeAttribute('title'); } return; }
    // 同上：委托唯一实现（此前这里是手写渲染 ⇒ 读屏不播报、也没有重试入口）。
    if (window.v2banner) {
      window.v2banner.show(box, text, {
        kind: kind, tech: tech,
        retry: kind === 'error' ? function () { loadGroups(false); } : null
      });
      return;
    }
    box.hidden = false;
    box.className = 'banner' + ((kind === 'error' || kind === 'warn') ? ' banner-warn' : '');
    box.textContent = text;
    if (tech) { box.title = tech; }
  }

  function openGroupDialog() {
    var d = el('v2-grp-backdrop');
    if (d) { d.hidden = false; el('v2-grp-name').focus(); }
  }
  function closeGroupDialog() {
    var d = el('v2-grp-backdrop');
    if (d) { d.hidden = true; }
  }
  function submitGroup() {
    var name = el('v2-grp-name').value.trim();
    var urls = el('v2-grp-urls').value.split(String.fromCharCode(10)).map(function (x) { return x.trim(); }).filter(Boolean);
    if (!name) { if (window.v2toast) { window.v2toast('warn', '组名不能为空'); } return; }
    if (!urls.length) { if (window.v2toast) { window.v2toast('warn', '至少一个下载链接'); } return; }
    api.json('POST', '/api/cloud/groups', {
      body: new TextEncoder().encode(JSON.stringify({ name: name, urls: urls })),
      contentType: 'application/json'
    }).then(function () {
      closeGroupDialog();
      el('v2-grp-urls').value = '';
      if (window.v2toast) { window.v2toast('ok', '已创建任务组：' + name); }
      loadGroups();
    }).catch(function (e) {
      if (window.v2toast) { window.v2toast('bad', errInfo(e, '创建').text); }
    });
  }

  /** 载体文本：kind（+transport），终态再附实际载体计数。 */
  function carrierText(t) {
    var parts = [];
    if (t.kind) { parts.push(t.kind); }
    if (t.transport) { parts.push(t.transport); }
    if (t.carriers && typeof t.carriers === 'object') {
      var segs = Object.keys(t.carriers).map(function (k) { return k + '×' + t.carriers[k]; });
      if (segs.length) { parts.push(segs.join(' ')); }
    }
    return parts.length ? parts.join(' · ') : '—';
  }

  function syncStatusLabel(s) {
    var m = { pending: '排队中', running: '同步中', syncing: '同步中', completed: '已完成', failed: '失败', cancelled: '已取消' };
    return m[s] || s || '—';
  }

  function renderSyncs() {
    var body = el('v2-sync-body');
    if (!body) { return; }
    body.textContent = '';
    state.syncs.forEach(function (t) {
      var tr = document.createElement('tr');
      var idTd = document.createElement('td');
      idTd.className = 'mono';
      idTd.textContent = t.id;
      tr.appendChild(idTd);

      var dirTd = document.createElement('td');
      dirTd.textContent = t.direction || '—';
      tr.appendChild(dirTd);

      var pathTd = document.createElement('td');
      pathTd.className = 'mono';
      pathTd.style.fontSize = '11.5px';
      pathTd.textContent = (t.src || '') + ' → ' + (t.remote || '') + ':' + (t.dst || '');
      tr.appendChild(pathTd);

      var stTd = document.createElement('td');
      var pill = document.createElement('span');
      pill.className = 'pill ' + statusClass(t.status === 'running' ? 'downloading' : t.status);
      pill.textContent = syncStatusLabel(t.status);
      stTd.appendChild(pill);
      tr.appendChild(stTd);

      // 载体可见性（W1）：kind / transport / 终态 carriers 计数（服务端快照字段）。
      var carTd = document.createElement('td');
      carTd.className = 'muted';
      carTd.style.fontSize = '11.5px';
      carTd.textContent = carrierText(t);
      carTd.setAttribute('data-carrier', t.kind || '');
      tr.appendChild(carTd);

      var pgTd = document.createElement('td');
      pgTd.className = 'num muted';
      pgTd.style.fontSize = '11.5px';
      pgTd.textContent = (t.files_done || 0) + ' / ' + (t.files_total || 0) + ' 文件';
      tr.appendChild(pgTd);

      var actTd = document.createElement('td');
      actTd.className = 'r actions';
      if (t.status === 'running' || t.status === 'pending' || t.status === 'syncing') {
        actTd.appendChild(actionBtn('取消', function () {
          run(api.json('POST', '/api/sync/tasks/' + encodeURIComponent(t.id) + '/cancel', {}), '已取消同步');
        }));
      }
      actTd.appendChild(actionBtn('删除', function () {
        // 破坏性动作显式确认（同步任务的冲突记录会一并清理，不可恢复）。
        confirmDo('删除同步任务？', '任务与已记录的冲突项将一并删除，不可恢复。', '删除',
          function () { return run(api.json('DELETE', '/api/sync/tasks/' + encodeURIComponent(t.id)), '已删除同步任务'); });
      }));
      tr.appendChild(actTd);
      body.appendChild(tr);
    });
    var empty = el('v2-sync-empty');
    if (empty) { empty.hidden = state.syncs.length > 0; }
  }

  /**
   * 同步冲突（`GET /api/sync/conflicts`）：merge3 自动合并失败的文件，必须人工裁决。
   *
   * v1 有这张表（`采用我方 / 采用对方`），v2 此前**整块缺失** —— 冲突一旦产生，v2 用户
   * 完全看不到「同步为什么没生效」，也无从裁决。
   *
   * 后端未装配冲突索引时返回 400（`syncConflictsNotConfigured`）⇒ 显示明确说明，
   * **不能**当成「没有冲突」（那是假信息）。
   */
  function renderConflicts(list) {
    var body = el('v2-cf-body');
    if (!body) { return; }
    body.textContent = '';
    list.forEach(function (c) {
      var tr = document.createElement('tr');
      var pathTd = document.createElement('td');
      pathTd.className = 'mono';
      pathTd.style.fontSize = '11.5px';
      pathTd.textContent = c.path || '—';
      if (c.base_sha) { pathTd.title = 'base ' + String(c.base_sha).slice(0, 12); }
      tr.appendChild(pathTd);

      var hunkTd = document.createElement('td');
      hunkTd.className = 'r num';
      hunkTd.textContent = String(typeof c.hunk_count === 'number' ? c.hunk_count : 0);
      tr.appendChild(hunkTd);

      var oursTd = document.createElement('td');
      oursTd.className = 'muted';
      oursTd.style.fontSize = '11.5px';
      oursTd.textContent = Array.isArray(c.ours) && c.ours.length ? c.ours.join(' ⏎ ') : '—';
      tr.appendChild(oursTd);

      var theirsTd = document.createElement('td');
      theirsTd.className = 'muted';
      theirsTd.style.fontSize = '11.5px';
      theirsTd.textContent = Array.isArray(c.theirs) && c.theirs.length ? c.theirs.join(' ⏎ ') : '—';
      tr.appendChild(theirsTd);

      var actTd = document.createElement('td');
      actTd.className = 'r actions';
      ['ours', 'theirs'].forEach(function (choice) {
        var btn = document.createElement('button');
        btn.type = 'button';
        btn.className = 'btn btn-sm' + (choice === 'ours' ? ' btn-primary' : ' btn-ghost');
        btn.textContent = choice === 'ours' ? '采用我方' : '采用对方';
        btn.setAttribute('data-conflict-choice', choice);
        btn.addEventListener('click', function () {
          confirmDo('解决冲突？',
            '采用' + (choice === 'ours' ? '我方' : '对方') + '版本覆盖：' + (c.path || ''),
            '采用', function () {
              return run(api.json('POST', '/api/sync/conflicts/' + encodeURIComponent(c.id) + '/resolve', {
                body: new TextEncoder().encode(JSON.stringify({ choice: choice })),
                contentType: 'application/json'
              }), '冲突 ' + c.id + ' 已解决');   // run() 成功后统一 load() 会连带刷新冲突列表
            });
        });
        actTd.appendChild(btn);
      });
      tr.appendChild(actTd);
      body.appendChild(tr);
    });
    var empty = el('v2-cf-empty');
    if (empty) { empty.hidden = list.length > 0; }
  }

  function setConflictState(kind, text, tech) {
    var box = el('v2-cf-state');
    if (!box) { return; }
    if (window.v2banner) { window.v2banner.show(box, text, { kind: kind, tech: tech }); return; }
    box.hidden = !text;
    box.textContent = text || '';
  }

  function loadConflicts() {
    if (!el('v2-cf-body')) { return Promise.resolve(); }
    setConflictState('', '');
    var tok = latestToken('transfer:conflicts');
    return api.json('GET', '/api/sync/conflicts')
      .then(function (body) {
             if (tok.stale()) { return; }
             renderConflicts((body && body.conflicts) || []); })
      .catch(function (e) {
        renderConflicts([]);
        // 未装配 / 读取失败 ≠ 「没有冲突」。
        if (typeof window !== 'undefined' && window.v2dom) { window.v2dom.emptyGate('v2-cf-empty').unknown(); }
        var info = errInfo(e, '同步冲突读取');
        setConflictState('error', info.text, info.tech);
      });
  }

  function loadSyncs() {
    if (!el('v2-sync-body')) { return; }
    setSyncState('', '');
    var tok = latestToken('transfer:syncs');
    api.json('GET', '/api/sync/tasks')
      .then(function (body) {
      if (tok.stale()) { return; }
        state.syncs = (body && (body.tasks || body.items)) || [];
        renderSyncs();
      })
      .catch(function (e) {
        var info = errInfo(e, '同步任务加载');
        setSyncState('error', info.text, info.tech);
        // 失败 ≠ 没有（同上）：否则上一次成功时的「暂无同步任务」会残留。
        var sDom = (typeof window !== 'undefined') ? window.v2dom : null;
        if (sDom) { sDom.emptyGate('v2-sync-empty').unknown(); }
      });
  }

  function setSyncState(kind, text, tech) {
    var box = el('v2-sync-state');
    if (!box) { return; }
    if (!kind) { box.hidden = true; box.textContent = ''; box.removeAttribute('title'); return; }
    if (window.v2banner) {
      window.v2banner.show(box, text, {
        kind: kind, tech: tech,
        retry: kind === 'error' ? function () { loadSyncs(); } : null
      });
      return;
    }
    box.hidden = false;
    box.className = 'banner' + ((kind === 'error' || kind === 'warn') ? ' banner-warn' : '');
    box.textContent = text;
    if (tech) { box.title = tech; } else { box.removeAttribute('title'); }
  }

  function openSyncDialog() { var d = el('v2-sync-backdrop'); if (d) { d.hidden = false; el('v2-sync-remote').focus(); } }
  function closeSyncDialog() { var d = el('v2-sync-backdrop'); if (d) { d.hidden = true; } }

  function submitSync() {
    var body = {
      direction: el('v2-sync-dir').value,
      remote: el('v2-sync-remote').value.trim(),
      src: el('v2-sync-src').value.trim(),
      dst: el('v2-sync-dst').value.trim(),
      recursive: el('v2-sync-recursive').checked,
      conflict_policy: el('v2-sync-conflict').value,
      delete_policy: el('v2-sync-delete').value
    };
    if (!body.remote) { if (window.v2toast) { window.v2toast('warn', '请填写远端节点'); } return; }
    api.json('POST', '/api/sync/tasks', {
      body: new TextEncoder().encode(JSON.stringify(body)),
      contentType: 'application/json'
    }).then(function () {
      closeSyncDialog();
      if (window.v2toast) { window.v2toast('ok', '已创建同步任务'); }
      loadSyncs();
    }).catch(function (e) {
      if (window.v2toast) { window.v2toast('bad', errInfo(e, '创建').text); }
    });
  }

  /** 拉云任务（append=true 表示「加载更多」，累加到既有列表）。 */
  function load(append) {
    if (state.loading) { return; }
    state.loading = true;
    setState('', '');
    var before = append ? state.tasks.length : 0;
    // 状态筛选下推到服务端：**本地过滤只能看到已加载的子集**，计数会低估（假数据）。
    var statusQ = statusFilterQuery();
    var base = statusQ ? ('/api/cloud/tasks?status=' + encodeURIComponent(statusQ)) : '/api/cloud/tasks';
    var tok = latestToken('transfer:tasks');
    api.json('GET', pg.pageURL(base, before, PAGE_TASKS))
      .then(function (body) {
      if (tok.stale()) { return; }
        var page = (body && (body.tasks || body.items)) || [];
        state.tasks = append ? state.tasks.concat(page) : page;
        var meta = pg.pageMeta({ tasks: page, total: body ? body.total : undefined }, 'tasks', before);
        if (!meta.hasTotal) { meta.hasMore = pg.inferHasMore(meta.pageCount, PAGE_TASKS); }
        state.taskMeta = meta;
        render();
      })
      .catch(function (e) {
        var info = errInfo(e, '云端任务加载');
        setState('error', info.text, info.tech);
        // 失败 ≠ 没有：隐藏空态，否则「云端任务加载失败」与「暂无云端任务」两个矛盾结论并存
        //（与任务组/冲突两处同一处理，此前这两处漏了）。
        var tDom = (typeof window !== 'undefined') ? window.v2dom : null;
        if (tDom) { tDom.emptyGate('v2-tf-empty').unknown(); }
      })
      .then(function () { state.loading = false; });
    loadGroups(append);
    if (!append) { loadSyncs(); loadConflicts(); }
  }

  /** 状态筛选映射到服务端 status 参数（空 = 全部；running 是「非终态」合集，需本地再筛）。 */
  function statusFilterQuery() {
    if (state.filter === 'failed' || state.filter === 'completed') { return state.filter; }
    return '';
  }

  /** 渲染「已加载 X / 共 Y」+ 加载更多按钮。 */
  function renderTaskMore() {
    var wrap = el('v2-tf-more-wrap');
    var label = el('v2-tf-loaded');
    var meta = state.taskMeta || {};
    if (wrap) { wrap.hidden = !meta.hasMore; }
    if (label) { label.textContent = pg.loadedText(meta); }
  }

  function setAuto(on) {
    state.auto = on;
    var pill = el('v2-tf-auto');
    if (pill) {
      pill.className = on ? 'pill pill-ok' : 'pill pill-mute';
      pill.setAttribute('aria-pressed', String(on));
      pill.innerHTML = (on ? '<span class="dot"></span>' : '') + (on ? '自动刷新 5s' : '自动刷新已关闭');
    }
    if (state.timer) { clearInterval(state.timer); state.timer = null; }
    // 轮询判据走 poll-gate（纯函数）：路由 + **页面可见** + 用户开关。
    // 此前只看路由 ⇒ 切到别的标签页仍每 5s 打一次 /api/cloud/tasks（白耗服务端 QPS 与电量）。
    if (on) { state.timer = setInterval(function () { if (shouldPollNow()) { load(); } }, 5000); }
  }

  /** shouldPollNow 封装 poll-gate 的三条判据（自动刷新与链式 tick 共用）。 */
  function shouldPollNow(prefix) {
    var gate = window.v2pollGate;
    if (!gate) { return isActive(); }
    return gate.shouldPoll({
      prefix: prefix || '#/transfer',
      hash: window.location.hash || '',
      hidden: document.hidden === true,
      enabled: state.auto !== false
    });
  }

  function isActive() { return (window.location.hash || '').indexOf('#/transfer') === 0; }

  // 从隐藏恢复可见 ⇒ 立刻补一次（否则用户切回来最长等 5s 才看到新数据）。
  var wasHidden = false;
  document.addEventListener('visibilitychange', function () {
    var gate = window.v2pollGate;
    var nowHidden = document.hidden === true;
    if (gate && wasHidden && !nowHidden &&
        gate.shouldRefreshOnVisible({
          prefix: '#/transfer', hash: window.location.hash || '',
          hidden: false, wasHidden: true, enabled: state.auto !== false
        })) {
      load();
    }
    wasHidden = nowHidden;
  });

  function init() {
    // 页面卸载时清掉轮询定时器（chain 运行器 + 自动刷新），避免后台空转。
    window.addEventListener('beforeunload', function () {
      Object.keys(chainRuns).forEach(function (gid) { stopChain(gid); });
      if (state.timer) { clearInterval(state.timer); state.timer = null; }
    });
    Array.prototype.forEach.call(document.querySelectorAll('[data-tf]'), function (c) {
      c.addEventListener('click', function () {
        Array.prototype.forEach.call(document.querySelectorAll('[data-tf]'), function (x) { x.setAttribute('aria-pressed', 'false'); });
        c.setAttribute('aria-pressed', 'true');
        state.filter = c.getAttribute('data-tf');
        // 筛选条件变化必须**重新拉第一页**（状态已下推服务端，本地只对已加载子集过滤）。
        load();
      });
    });
    var refresh = el('v2-tf-refresh');
    if (refresh) { refresh.addEventListener('click', function () { load(); }); }
    var moreTasks = el('v2-tf-more');
    if (moreTasks) { moreTasks.addEventListener('click', function () { load(true); }); }
    var moreGroups = el('v2-grp-more');
    if (moreGroups) { moreGroups.addEventListener('click', function () { loadGroups(true); }); }
    var sr = el('v2-sync-refresh');
    if (sr) { sr.addEventListener('click', loadSyncs); }
    var sc = el('v2-sync-create');
    if (sc) { sc.addEventListener('click', openSyncDialog); }
    var sx = el('v2-sync-cancel');
    if (sx) { sx.addEventListener('click', closeSyncDialog); }
    var sok = el('v2-sync-ok');
    if (sok) { sok.addEventListener('click', submitSync); }
    var sb = el('v2-sync-backdrop');
    if (sb) { sb.addEventListener('click', function (e) { if (e.target === sb) { closeSyncDialog(); } }); }
    // Esc 只在**对话框打开时**生效（此前无条件调用：在别处按 Esc 也会走一遍关闭逻辑，
    // 焦点/事件语义含糊；对齐 settings 的同一修法）。
    document.addEventListener('keydown', function (e) {
      if (e.key !== 'Escape') { return; }
      var b = el('v2-sync-backdrop');
      if (b && !b.hidden) { closeSyncDialog(); }
    });

    var gr = el('v2-grp-refresh');
    if (gr) { gr.addEventListener('click', loadGroups); }
    var cfr = el('v2-cf-refresh');
    if (cfr) { cfr.addEventListener('click', loadConflicts); }
    var gc = el('v2-grp-create');
    if (gc) { gc.addEventListener('click', openGroupDialog); }
    var gx = el('v2-grp-cancel');
    if (gx) { gx.addEventListener('click', closeGroupDialog); }
    var gok = el('v2-grp-ok');
    if (gok) { gok.addEventListener('click', submitGroup); }
    var gb = el('v2-grp-backdrop');
    if (gb) { gb.addEventListener('click', function (e) { if (e.target === gb) { closeGroupDialog(); } }); }
    document.addEventListener('keydown', function (e) {
      if (e.key !== 'Escape') { return; }
      var b = el('v2-grp-backdrop');
      if (b && !b.hidden) { closeGroupDialog(); }
    });
    var auto = el('v2-tf-auto');
    if (auto) {
      var toggleAuto = function () { setAuto(!state.auto); };
      auto.addEventListener('click', toggleAuto);
      // `role="button"` 只是声明：Enter / Space 必须自己接（否则键盘用户按不动）。
      auto.addEventListener('keydown', function (ev) {
        if (ev.key === 'Enter' || ev.key === ' ') { ev.preventDefault(); toggleAuto(); }
      });
    }
    window.addEventListener('hashchange', function () { if (isActive()) { load(); } });
    if (isActive()) { load(); }
    setAuto(true);
  }

  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', init);
  } else {
    init();
  }
})();

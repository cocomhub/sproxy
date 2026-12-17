// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// 控制台「卷详情」抽屉：GET /api/volumes/{name}/detail + PUT /api/volumes/{name}/settings/{section}。
//
// 设计要点（docs/designs/2026-11-26-secretdata-block-policy-rules.md §9）：
//   - **分区由后端 settings[] 驱动**：前端不含任何卷型专有分支——后续卷型新增配置只实现后端
//     能力，抽屉自动渲染；未识别的分区退化为只读 JSON（可见、不静默丢弃）。
//   - 唯一有专用渲染器的分区是 block_policy（规则表），因为它需要可编辑表格与本地校验；
//     校验判据复用 volume-settings.js 的纯函数（与后端同一套常量）。
'use strict';

(function () {

  // 错误文案/技术原文：**唯一实现**在 v2/error-text.js（window.v2err）。
  // 此处只做别名，禁止再复制一份实现（历史上曾 16 份重复，改判据需改 16 处）。
  var errText = (typeof window !== 'undefined' && window.v2err) ? window.v2err.text : function (e, op) {
    return (op ? op + '失败：' : '操作失败：') + ((e && e.message) || e || '');
  };
  var errTech = (typeof window !== 'undefined' && window.v2err) ? window.v2err.tech : function (e) { return (e && e.message) || ''; };

  var api = typeof window === 'undefined' ? null : window.v2api;
  var fmt = typeof window === 'undefined' ? null : window.sharedFormat;
  /**
   * 错误文案唯一入口（`v2/error-text.js`）：用户语言 + 技术原文，避免各视图自行拼
   * `'XX失败：' + e.message`（那会把服务端面向开发者的英文原文直接显示给用户）。
   * 未加载时降级为原文拼接（不静默吞错）。
   */



  var el = (typeof window !== 'undefined' && window.v2dom) ? window.v2dom.el : function () { return null; };
  function settings() { return typeof window === 'undefined' ? null : window.v2volumeSettings; }

  /** 「最新请求胜出」令牌（唯一实现见 v2/latest.js；未装配时退化为不丢弃）。 */
  function latestToken(channel) {
    return (typeof window !== 'undefined' && window.v2latest)
      ? window.v2latest.track(channel)
      : { stale: function () { return false; } };
  }

  /** 当前界面语言是否为英文；服务端下发标签（VolumeSettings.Labels/label_en）是数据，按语言选择。 */
  function isEn() {
    return typeof window !== 'undefined' && window.v2i18n && typeof window.v2i18n.lang === 'function' &&
      String(window.v2i18n.lang() || '').toLowerCase().indexOf('en') === 0;
  }

  /** pickLocalized 选择服务端下发的中英字段，缺省回落中文（协议 label_en/description_en 可选）。 */
  function pickLocalized(zh, en) {
    return (isEn() && en) ? String(en) : String(zh == null ? '' : zh);
  }

  /** sectionLabel 返回设置分区标题（Label / LabelEN）。 */
  function sectionLabel(sec) {
    if (!sec) { return ''; }
    return pickLocalized(sec.label || sec.key || '', sec.label_en || '');
  }

  /** sectionDescription 返回设置分区说明（Description / DescriptionEN）。 */
  function sectionDescription(sec, fallbackZh) {
    if (!sec) { return fallbackZh || ''; }
    return pickLocalized(sec.description || fallbackZh || '', sec.description_en || '');
  }

  // dirty：块规则是否被改过（关闭抽屉前要拦一下，否则**静默丢弃**用户刚敲的规则）。
  var state = { name: '', sections: [], rows: [], dirty: false, releaseTrap: null };

  /**
   * inflightGuard 写操作在途保护（唯一实现 `v2/inflight.js`）。
   *
   * 为什么需要（2026-12-07，人工使用体验）：「保存规则」/「保存缓存」是**幂等但昂贵**的整块覆盖写，
   * 慢网络下连点会发出多个 PUT（后到的可能覆盖前者，也可能撞版本冲突），且用户看不到"正在保存"。
   */
  // **必须透传 opts**：本地 2 参包装会把 `{ label: '处理中…' }` 静默丢掉，
  // 于是按钮只变灰、文案不变（实测：卷「刷新」按钮忙碌时仍显示「刷新」，
  // 用户以为没反应 ⇒ 连点 ⇒ 重复全量重扫）。这里直接委托唯一实现。
  // inflightGuard：唯一实现 `v2/inflight.js`；缺库容错统一在 `v2/dom.js`（本文件不再各写一份）。
  var inflightGuard = (typeof window !== 'undefined' && window.v2dom) ? window.v2dom.inflightGuard
    : (typeof require === 'function' ? require('./dom.js').inflightGuard : function (btn, fn) { return fn(); });

  /** 状态横幅：唯一实现 `v2/banner.js`（`bind` 固定目标 ⇒ 参数顺序只有一种）。 */
  var banner = (typeof window !== 'undefined' && window.v2banner) ?
    window.v2banner.bind('v2-vd-state') : function () {};

  function openDrawer(name) {
    state.name = name;
    state.dirty = false;   // 重新打开 = 重新拉取，旧修改已不再相关
    var t = el('v2-vd-title'); if (t) { t.textContent = '卷详情 · ' + name; }
    var d = el('v2-vdrawer'); var b = el('v2-vd-backdrop');
    // 关闭态带 `inert`（同 files-inspector）：先解除，否则 trap/focus 无效。
    if (d) { d.classList.add('show'); d.removeAttribute('inert'); d.setAttribute('aria-hidden', 'false'); d.setAttribute('aria-modal', 'true'); }
    if (b) { b.hidden = false; }
    // 同上（见 files-inspector）：抽屉是模态视觉但此前不陷阱、不归还焦点。
    if (d && window.v2focusTrap && window.v2focusTrap.trap) {
      if (state.releaseTrap) { state.releaseTrap(); }
      state.releaseTrap = window.v2focusTrap.trap(d);
      var closeBtn = el('v2-vd-close');
      if (closeBtn) { closeBtn.focus(); }
    }
  }

  /** markDirty 记录「块规则有未保存修改」。 */
  function markDirty() { state.dirty = true; }

  /**
   * closeDrawer 关闭抽屉（`force=true` 跳过未保存检查）。
   *
   * 为什么需要检查（2026-12-07，人工使用体验）：规则编辑是**内存态**，用户敲了几条规则后
   * 按 Esc / 点遮罩，抽屉直接关掉、修改**静默丢失**（既没保存也没提示）。
   */
  function closeDrawer(force) {
    if (!force && state.dirty && window.v2confirm) {
      // 危险确认：默认焦点在「取消」（#1947），误按回车不会丢修改。
      window.v2confirm({
        title: '放弃未保存的修改？',
        message: '块规则尚未保存，关闭抽屉会丢失这些修改。',
        okText: '放弃修改', danger: true
      }, function () {
        state.dirty = false;
        return closeDrawer(true);
      });
      return;
    }
    state.dirty = false;
    if (state.releaseTrap) { state.releaseTrap(); state.releaseTrap = null; }
    var d = el('v2-vdrawer'); var b = el('v2-vd-backdrop');
    if (d) {
      d.classList.remove('show'); d.setAttribute('aria-hidden', 'true'); d.removeAttribute('aria-modal');
      d.setAttribute('inert', '');   // release 之后再 inert（否则焦点丢到 body）
    }
    if (b) { b.hidden = true; }
  }

  /** 打开某卷详情（先开抽屉再拉数据，避免点击无反馈）。 */
  function openDetail(name) {
    if (!api) { return Promise.resolve(); }
    openDrawer(name);
    banner('');
    var info = el('v2-vd-info'); if (info) { info.textContent = '加载中…'; }
    return api.json('GET', '/api/volumes/' + encodeURIComponent(name) + '/detail')
      .then(function (body) { renderDetail(body || {}); })
      .catch(function (e) {
        // 失败 ≠ 暂无可调配置（2026-12-11 实测）：此前 `renderDetail({})` 会写出
        // 「此卷暂无可调配置 / 该卷类型未声明设置分区」，与错误横幅同时出现 —— 两处在说
        // 不同的事，而且后者是**编造的**（真因是读不到）。同时概览 kv 会编造「容量 不限」。
        clearDetail();
        banner(errText(e, '读取卷详情'), 'warn', errTech(e));
      });
  }

  /**
   * clearDetail 清空详情（失败时用）：概览 kv、分区卡片与空态全部收起。
   *
   * 与 `renderDetail({})` 的区别：后者会把「没读到」渲染成「没有可调配置」。
   */
  function clearDetail() {
    state.sections = [];
    var info = el('v2-vd-info');
    if (info) { info.textContent = ''; }
    var box = el('v2-vd-sections');
    if (box) { box.textContent = ''; }
    var empty = el('v2-vd-empty');
    if (empty) { empty.hidden = true; }
  }

  function renderDetail(body) {
    var vol = body.volume || {};
    var info = el('v2-vd-info');
    if (info) {
      info.textContent = '';
      var size = fmt ? fmt.formatSize : function (n) { return String(n) + ' B'; };
      [
        ['名称', vol.name || state.name],
        ['类型', vol.type || '—'],
        ['模式', vol.mode || '—'],
        ['容量', Number(vol.capacity) > 0 ? size(vol.capacity) : '不限'],
        ['已用', size(Number(vol.usage) || 0)],
        // 状态是机器枚举（healthy/degraded/unknown…）⇒ 复用卷控制台的唯一映射（v2volumes.stateLabel），
        // 不另写一份；未加载时原样（不猜）。
        ['状态', (window.v2volumes && window.v2volumes.stateLabel) ? window.v2volumes.stateLabel(vol.state) : (vol.state || '—')]
      ].forEach(function (p) {
        var dt = document.createElement('dt'); dt.textContent = p[0];
        var dd = document.createElement('dd'); dd.textContent = p[1];
        info.appendChild(dt); info.appendChild(dd);
      });
    }
    state.sections = Array.isArray(body.settings) ? body.settings : [];
    renderSections();
  }

  function renderSections() {
    var box = el('v2-vd-sections');
    var empty = el('v2-vd-empty');
    if (!box) { return; }
    box.textContent = '';
    if (empty) { empty.hidden = state.sections.length > 0; }
    state.sections.forEach(function (sec) {
      if (sec && sec.key === 'block_policy') { renderBlockPolicy(sec, box); return; }
      if (sec && sec.key === 'cache') { renderCacheSection(sec, box); return; }
      box.appendChild(readOnlyCard(sec || {}));
    });
  }

  /** 未识别分区：只读 JSON 卡片（后续卷型新增分区时至少可见）。 */
  function readOnlyCard(sec) {
    var card = document.createElement('div');
    card.className = 'card';
    card.style.marginTop = '12px';
    var h = document.createElement('div');
    h.className = 'card-title';
    h.textContent = sectionLabel(sec) || '设置';
    card.appendChild(h);
    var pre = document.createElement('pre');
    pre.className = 'json';
    pre.textContent = JSON.stringify(sec.value || {}, null, 2);
    card.appendChild(pre);
    return card;
  }

  function renderBlockPolicy(sec, box) {
    var S = settings();
    var card = document.createElement('div');
    card.className = 'card';
    card.style.marginTop = '12px';

    var title = document.createElement('div');
    title.className = 'card-title';
    title.textContent = (sectionLabel(sec) || '分块规则') + '（v' + ((sec.value && sec.value.version) || 0) + '）';
    card.appendChild(title);

    var note = document.createElement('div');
    note.className = 'muted';
    note.style.fontSize = '11.5px';
    note.textContent = '按「路径正则 + 体积区间」选择块级模式：single = 整文件单块（1 个底层 blob，需给 max_size）；' +
      'random = 卷默认变长分块。规则只影响新写入的文件，不会重写已存在文件。';
    card.appendChild(note);

    var srcLine = document.createElement('div');
    srcLine.className = 'muted';
    srcLine.style.fontSize = '11.5px';
    srcLine.id = 'v2-vd-rule-source';
    card.appendChild(srcLine);

    if (sec.read_only) {
      var ro = document.createElement('div');
      ro.className = 'banner banner-info';
      ro.textContent = '该卷未装配设置持久化后端（state_store），规则只读。';
      card.appendChild(ro);
    }

    var table = document.createElement('table');
    table.className = 'table';
    // 表头用 DOM API 构造（不拼 HTML 字符串）：内容恒为静态文案，但避免 innerHTML 用法。
    var thead = document.createElement('thead');
    var headRow = document.createElement('tr');
    [['路径正则', '36%'], ['min_size', '13%'], ['max_size', '13%'],
      ['模式', '11%'], ['优先级', '9%'], ['', '']].forEach(function (h) {
      var th = document.createElement('th');
      th.textContent = h[0];
      if (h[1]) { th.style.width = h[1]; }
      headRow.appendChild(th);
    });
    thead.appendChild(headRow);
    table.appendChild(thead);
    var tbody = document.createElement('tbody');
    // 稳定 id：e2e / 排障需要定位规则行（此前匿名 tbody，只能靠 nth 结构猜）。
    tbody.id = 'v2-vd-rule-body';
    table.appendChild(tbody);
    card.appendChild(table);

    // fromEffective：**运行期为空时展示基线**（否则仅配 extra.block_rules 的卷在抽屉里是空表，
    // 用户看不到实际生效的规则；随手保存会静默压制基线 —— 审查 Important）。
    var eff = S ? S.fromEffective(sec.value) : { source: '', rows: [], fromBaseline: false, baselineCount: 0 };
    state.eff = eff;
    srcLine.textContent = sourceLabel(eff);
    state.rows = S ? S.sortRules(eff.rows) : eff.rows;
    fillRuleRows(tbody, !!sec.read_only);

    var bar = document.createElement('div');
    bar.className = 'toolbar';
    bar.style.marginTop = '8px';

    var add = document.createElement('button');
    add.type = 'button';
    add.className = 'btn btn-ghost btn-sm';
    add.id = 'v2-vd-add';
    add.textContent = '新增规则';
    add.disabled = !!sec.read_only;
    add.addEventListener('click', function () {
      if (!S) { return; }
      state.rows = S.addRule(state.rows);
      markDirty();
      fillRuleRows(tbody, !!sec.read_only);
    });
    bar.appendChild(add);

    var save = document.createElement('button');
    save.type = 'button';
    save.className = 'btn btn-primary btn-sm';
    save.id = 'v2-vd-save';
    save.textContent = '保存';
    save.disabled = !!sec.read_only;
    save.addEventListener('click', inflightGuard(save, function () { return saveBlockPolicy(sec); }));
    bar.appendChild(save);
    card.appendChild(bar);

    var errs = document.createElement('div');
    errs.className = 'banner banner-warn';
    errs.id = 'v2-vd-rule-errors';
    errs.hidden = true;
    // 保存表单的错误块：`role="alert"` + assertive 保证读屏立即播报（否则键盘/读屏用户提交后
    // 完全不知道失败原因 —— 它默认 hidden，只在失败时填入文本）。
    errs.setAttribute('role', 'alert');
    errs.setAttribute('aria-live', 'assertive');
    errs.setAttribute('aria-atomic', 'true');
    card.appendChild(errs);

    box.appendChild(card);
  }

  // ---- 「本地缓存」分区（卷级开关 + 池统计 + 清空）----
  //
  // 分区由后端 settings[] 驱动（key=cache，value 为 cacheSettingsView）；纯格式化在
  // cache-pools.js（window.cachePools）。统计来自 GET /api/cache/volumes/{name}（未启用缓存
  // 的卷返回 404 —— 必须显式提示，不能伪装成 0 条目）。
  //
  // 清空语义（POST /api/cache/purge）：force=false 且存在 awaiting_upload ⇒ 409 + pending；
  // UI 用二次确认（v2confirm）后才发 force=true。**不新增 PATCH 路由**：开关走通用
  // PUT /api/volumes/{name}/settings/cache。

  function pools() { return typeof window === 'undefined' ? null : window.cachePools; }
  var enc = (typeof window !== 'undefined' && window.v2dom) ? window.v2dom.enc : function (x) { return encodeURIComponent(String(x == null ? '' : x)); };

  /** 缓存分区横幅：唯一实现 `v2/banner.js`（bind 固定目标）。 */
  var cacheBanner = (typeof window !== 'undefined' && window.v2banner)
    ? window.v2banner.bind('v2-vd-cache-state') : function () {};

  function renderCacheSection(sec, box) {
    var C = pools();
    var v = sec.value && typeof sec.value === 'object' ? sec.value : {};
    var base = v.baseline && typeof v.baseline === 'object' ? v.baseline : {};
    state.cacheStats = null;

    var card = document.createElement('div');
    card.className = 'card';
    card.style.marginTop = '12px';

    var title = document.createElement('div');
    title.className = 'card-title';
    title.textContent = sectionLabel(sec) || '本地缓存';
    card.appendChild(title);

    var note = document.createElement('div');
    note.className = 'muted';
    note.style.fontSize = '11.5px';
    note.textContent = sectionDescription(sec,
      '远程卷内容的本地缓存开关。关闭后立即停止命中与回填（读写纯透传），已缓存内容保留在本地。');
    card.appendChild(note);

    var src = document.createElement('div');
    src.className = 'muted';
    src.style.fontSize = '11.5px';
    src.id = 'v2-vd-cache-source';
    var poolSrcText = v.pool_source === 'runtime' ? '运行期覆盖' : '配置默认';
    src.textContent = '缓存池：' + (v.pool || '—') + '（' + poolSrcText + '） · 生效来源：' +
      (C ? C.cacheSourceLabel(v.effective_source) : (v.effective_source || '—')) +
      ' · 基线：' + (C ? C.cacheBaselineText(base) : '—');
    card.appendChild(src);

    if (sec.read_only) {
      var ro = document.createElement('div');
      ro.className = 'banner banner-info';
      ro.textContent = '该卷未装配设置持久化后端（state_store），开关只读。';
      card.appendChild(ro);
    }

    // 缓存池绑定（运行期切换立即生效；选「跟随配置默认」清除运行期覆盖回到 extra.cache.pool）。
    var poolLine = document.createElement('label');
    poolLine.style.display = 'flex';
    poolLine.style.alignItems = 'center';
    poolLine.style.gap = '8px';
    poolLine.style.marginTop = '8px';
    var poolText = document.createElement('span');
    poolText.textContent = '缓存池';
    poolLine.appendChild(poolText);
    var poolSel = document.createElement('select');
    poolSel.id = 'v2-vd-cache-pool';
    poolSel.setAttribute('aria-label', '缓存池');
    poolSel.disabled = !!sec.read_only;
    var follow = document.createElement('option');
    follow.value = '';
    follow.textContent = '跟随配置默认' + (base.pool ? '（' + base.pool + '）' : '');
    poolSel.appendChild(follow);
    var curPool = v.pool_source === 'runtime' ? (v.pool || '') : '';
    if (curPool) {
      var curOp = document.createElement('option');
      curOp.value = curPool; curOp.textContent = curPool;
      poolSel.appendChild(curOp);
    }
    poolSel.value = curPool;
    poolSel.setAttribute('data-initial', curPool);
    poolLine.appendChild(poolSel);
    card.appendChild(poolLine);
    loadCachePoolOptions(poolSel, curPool);

    var line = document.createElement('label');
    line.style.display = 'flex';
    line.style.alignItems = 'center';
    line.style.gap = '8px';
    line.style.marginTop = '8px';
    var cb = document.createElement('input');
    cb.type = 'checkbox';
    cb.id = 'v2-vd-cache-enabled';
    cb.checked = !!v.enabled;
    cb.disabled = !!sec.read_only;
    line.appendChild(cb);
    var cbText = document.createElement('span');
    cbText.textContent = '启用本地缓存';
    line.appendChild(cbText);
    card.appendChild(line);

    var stats = document.createElement('div');
    stats.id = 'v2-vd-cache-stats';
    stats.className = 'muted';
    stats.style.fontSize = '12px';
    stats.style.marginTop = '6px';
    stats.textContent = '统计读取中…';
    card.appendChild(stats);

    var hint = document.createElement('div');
    hint.className = 'muted';
    hint.style.fontSize = '11px';
    hint.textContent = '命中率见服务端 /metrics（sproxy_remote_cache_hits_total / misses_total）。';
    card.appendChild(hint);

    var bar = document.createElement('div');
    bar.className = 'toolbar';
    bar.style.marginTop = '8px';

    var save = document.createElement('button');
    save.type = 'button';
    save.className = 'btn btn-primary btn-sm';
    save.id = 'v2-vd-cache-save';
    save.textContent = '保存开关';
    save.disabled = !!sec.read_only;
    save.addEventListener('click', inflightGuard(save, function () { return saveCache(cb); }));
    bar.appendChild(save);

    var purge = document.createElement('button');
    purge.type = 'button';
    purge.className = 'btn btn-danger btn-sm';
    purge.id = 'v2-vd-cache-purge';
    purge.textContent = '清空缓存';
    purge.disabled = purgeBusy;
    purge.addEventListener('click', purgeCache);
    bar.appendChild(purge);
    card.appendChild(bar);

    var errs = document.createElement('div');
    errs.className = 'banner banner-warn';
    errs.id = 'v2-vd-cache-state';
    errs.hidden = true;
    // 同保存表单：缓存操作失败必须被读屏立即播报。
    errs.setAttribute('role', 'alert');
    errs.setAttribute('aria-live', 'assertive');
    errs.setAttribute('aria-atomic', 'true');
    card.appendChild(errs);

    box.appendChild(card);
    loadCacheStats(state.name);
  }

  /** 读取单卷缓存统计（404 = 未启用缓存，显式提示；其它错误展示原因）。 */
  function loadCacheStats(name) {
    var statsEl = el('v2-vd-cache-stats');
    if (!api || !name) { return Promise.resolve(); }
    return api.request('GET', '/api/cache/volumes/' + enc(name)).then(function (resp) {
      return resp.text().then(function (txt) {
        var body = {};
        if (txt) { try { body = JSON.parse(txt); } catch (e) { body = {}; } }
        if (resp.status === 404) {
          state.cacheStats = null;
          if (statsEl) { statsEl.textContent = '该卷当前未启用缓存（统计不可用）'; }
          return;
        }
        if (!resp.ok) {
          state.cacheStats = null;
          if (statsEl) { statsEl.textContent = '统计读取失败：' + (body.message || ('HTTP ' + resp.status)); }
          return;
        }
        state.cacheStats = body;
        var C = pools();
        if (statsEl) { statsEl.textContent = C ? C.formatCacheVolumeStats(body) : ''; }
      });
    }).catch(function (e) {
      state.cacheStats = null;
      if (statsEl) { statsEl.textContent = '统计读取失败：' + (e && e.message ? e.message : e); }
    });
  }

  /** loadCachePoolOptions 异步填充分区内的缓存池下拉（仅追加，不覆盖当前选择）。 */
  function loadCachePoolOptions(sel, keep) {
    if (!api || !sel) { return Promise.resolve(); }
    var tok = latestToken('cache:pools');
    return api.json('GET', '/api/cache/pools').then(function (r) {
      if (tok.stale() || !sel.isConnected) { return; }
      var seen = {};
      Array.prototype.forEach.call(sel.options, function (o) { seen[o.value] = true; });
      ((r && r.pools) || []).forEach(function (p) {
        if (!p || !p.name || seen[p.name]) { return; }
        var op = document.createElement('option');
        op.value = p.name; op.textContent = p.name;
        sel.appendChild(op);
      });
      if (keep) { sel.value = keep; }
    }).catch(function () { /* 读不到池列表时仍可清除覆盖 */ });
  }

  /** 保存卷级缓存设置（enabled + 运行期池绑定；persist_private 仍属装配期配置）。 */
  function saveCache(checkbox) {
    if (!api) { return Promise.resolve(); }
    var poolSel = el('v2-vd-cache-pool');
    var payloadObj = { enabled: !!checkbox.checked };
    // 只有用户真的改了池下拉才提交 pool（仅切开关时保持旧 payload 形态并避免无意义覆盖）。
    if (poolSel && String(poolSel.value || '') !== String(poolSel.getAttribute('data-initial') || '')) {
      payloadObj.pool = String(poolSel.value || '');
    }
    var payload = new TextEncoder().encode(JSON.stringify(payloadObj));
    return api.json('PUT', '/api/volumes/' + enc(state.name) + '/settings/cache', {
      body: payload, contentType: 'application/json'
    }).then(function () {
      cacheBanner('');
      if (window.v2toast) { window.v2toast('ok', '缓存设置已保存'); }
      return openDetail(state.name);
    }).catch(function (e) {
      var msg = (e && e.message) || String(e);
      if (/版本冲突/.test(msg)) {
        cacheBanner('缓存设置已被他人修改，已重新加载最新版本，请确认后再次保存', 'warn');
        return openDetail(state.name);
      }
      cacheBanner(errText(e, '保存'), 'warn', errTech(e));
    });
  }

  /** 清空请求进行中：禁用按钮并阻断重复入口（防连点弹出多个确认框）。 */
  var purgeBusy = false;

  function setPurgeBusy(busy) {
    purgeBusy = !!busy;
    var btn = el('v2-vd-cache-purge');
    if (btn) { btn.disabled = purgeBusy; }
  }

  /** 清空缓存：先普通清空；**仅当** 409 且 pending>0（awaiting_upload）时二次确认后 force=true。 */
  function purgeCache() {
    var C = pools();
    if (purgeBusy || !window.v2confirm) { return; }
    var msg = C ? C.cachePurgeConfirmMessage(state.name, state.cacheStats)
      : ('清空卷 ' + state.name + ' 的本地缓存？远端数据不受影响。');
    window.v2confirm({ title: '清空本地缓存', message: msg, okText: '清空', danger: true },
      function () { postPurge(false); });
  }

  function postPurge(force) {
    if (!api) { return Promise.resolve(); }
    setPurgeBusy(true);
    var payload = { volume: state.name };
    if (force) { payload.force = true; }
    return api.request('POST', '/api/cache/purge', {
      body: new TextEncoder().encode(JSON.stringify(payload)),
      contentType: 'application/json'
    }).then(function (resp) {
      return resp.text().then(function (txt) {
        var body = {};
        if (txt) { try { body = JSON.parse(txt); } catch (e) { body = {}; } }
        // 409 是**多义**状态：只有 awaiting_upload 待补传（pending>0）才允许强制丢弃；
        // ErrRebuilding / ErrPoolClosed 的 409 没有 pending，此时弹「强制丢弃 N 条」会误导且
        // force=true 仍会被拒——必须显示后端 message 并结束。
        if (resp.status === 409 && !force && Number(body.pending) > 0) {
          var C = pools();
          var pending = Number(body.pending);
          var msg = C ? C.cachePurgeForceConfirmMessage(state.name, pending)
            : ('强制丢弃 ' + pending + ' 条尚未补传远端的本地副本？不可恢复。');
          // 二次确认期间由 modal 遮罩阻断页面点击；先释放 busy，确保用户取消后按钮可用。
          setPurgeBusy(false);
          if (window.v2confirm) {
            window.v2confirm({ title: '存在待补传副本', message: msg, okText: '强制丢弃', danger: true },
              function () { postPurge(true); });
          }
          return;
        }
        setPurgeBusy(false);
        if (!resp.ok) {
          // 非 2xx：服务端 message 常是**已中文化的可读原因**（如「池正在重建」）——
          // 走统一映射（中文直接展示，英文进 title），不要自己拼前缀。
          var perr = new Error(body.message || ('HTTP ' + resp.status));
          cacheBanner(errText(perr, '清空缓存'), 'warn', errTech(perr));
          return;
        }
        var C2 = pools();
        var bytes = C2 ? C2.formatCacheBytes(body.bytes) : String(body.bytes || 0);
        cacheBanner('');
        if (window.v2toast) { window.v2toast('ok', '已清空 ' + (body.removed || 0) + ' 条（' + bytes + '）'); }
        return loadCacheStats(state.name);
      });
    }).catch(function (e) {
      setPurgeBusy(false);
      cacheBanner(errText(e, '清空缓存'), 'warn', errTech(e));
    });
  }

  /** sourceLabel 把 effective_source 翻译成可读文案（排障入口：先看这一行）。 */
  function sourceLabel(eff) {
    var n = eff.baselineCount || 0;
    switch (eff.source) {
      case 'runtime': return '当前生效：运行期规则（已覆盖配置文件基线）';
      case 'baseline': return '当前生效：配置文件基线（extra.block_rules，共 ' + n + ' 条；编辑并保存后将生成运行期规则并覆盖基线）';
      case 'volume_default': return '当前生效：卷默认分块策略（未配置任何规则）';
      default: return '';
    }
  }

  function fillRuleRows(tbody, readOnly) {
    var S = settings();
    var fmtSize = function (n) {
      var num = Number(n) || 0;
      return num > 0 && S ? S.formatSize(num) : '';
    };
    tbody.textContent = '';
    if (state.rows.length === 0) {
      var tr0 = document.createElement('tr');
      var td0 = document.createElement('td');
      td0.colSpan = 6;
      td0.className = 'muted';
      td0.textContent = '暂无规则（未命中任何规则的文件使用卷默认分块策略）';
      tr0.appendChild(td0);
      tbody.appendChild(tr0);
      return;
    }
    state.rows.forEach(function (row, i) {
      var tr = document.createElement('tr');
      tr.appendChild(cell(input('text', row.path_regex, readOnly, function (v) { row.path_regex = v; markDirty(); }, '路径匹配（正则）'), 'mono'));
      tr.appendChild(cell(input('text', fmtSize(row.min_size), readOnly, function (v) { row.min_size = v; markDirty(); }, '最小大小'), 'r'));
      tr.appendChild(cell(input('text', fmtSize(row.max_size), readOnly, function (v) { row.max_size = v; markDirty(); }, '最大大小'), 'r'));
      tr.appendChild(modeCell(row, readOnly));
      tr.appendChild(cell(input('number', String(row.priority || 0), readOnly, function (v) { row.priority = Number(v) || 0; markDirty(); }, '优先级')));
      var act = document.createElement('td');
      act.className = 'r';
      if (!readOnly) {
        var del = document.createElement('button');
        del.type = 'button';
        del.className = 'btn btn-ghost btn-sm';
        del.textContent = '删除';
        // 规则表每行一个「删除」⇒ 用**行内容**（路径正则）作可辨识名称。
        // 不用「第 N 条」：中英语序不同（英 Delete rule N），拼接片段没法翻译。
        del.setAttribute('aria-label', '删除规则 ' + String(row.path_regex || '').trim());
        del.addEventListener('click', function () {
          if (!settings()) { return; }
          state.rows = settings().removeRule(state.rows, i);
          markDirty();
          fillRuleRows(tbody, readOnly);
        });
        act.appendChild(del);
      }
      tr.appendChild(act);
      tbody.appendChild(tr);
    });
  }

  function modeCell(row, readOnly) {
    var td = document.createElement('td');
    var sel = document.createElement('select');
    sel.setAttribute('aria-label', '分块模式');
    ['single', 'random'].forEach(function (m) {
      var o = document.createElement('option');
      o.value = m;
      o.textContent = m;
      if (row.mode === m) { o.selected = true; }
      sel.appendChild(o);
    });
    sel.disabled = !!readOnly;
    sel.addEventListener('change', function () { row.mode = sel.value; markDirty(); });
    td.appendChild(sel);
    return td;
  }

  function cell(node, cls) {
    var td = document.createElement('td');
    if (cls) { td.className = cls; }
    td.appendChild(node);
    return td;
  }

  function input(type, value, readOnly, onChange, label) {
    var n = document.createElement('input');
    n.type = type;
    n.value = value === null || value === undefined ? '' : String(value);
    n.disabled = !!readOnly;
    // 规则表每行有 4 个无标签输入框 ⇒ 读屏用户不知道在填哪一列；用列名作可访问名称。
    if (label) { n.setAttribute('aria-label', label); }
    n.addEventListener('input', function () { onChange(n.value); });
    return n;
  }

  function saveBlockPolicy(sec) {
    var S = settings();
    if (!S || !api) { return Promise.resolve(); }
    // 从基线编辑后保存 = 用运行期规则**覆盖**基线（基线中未列出的规则会失效）⇒ 必须显式提示，
    // 否则用户以为在「修改基线」（审查 Important）。
    var warn = S.saveWarning(state.eff);
    var box0 = el('v2-vd-rule-errors');
    if (warn) {
      if (box0) { box0.hidden = false; box0.textContent = warn; }
      // **刻意保留原生 confirm**（v2 里唯一的例外）：这条警告是**提示性**的（规则可从配置文件恢复，
      // 且内联面板 #v2-vd-rule-errors 已完整显示同一段文案），不是「不可逆数据的最后一道闸」。
      // 换成页面内模态会把「保存」从**同步阻断**变成异步：max_size 等字段的取值挂在 input 事件、
      // 校验读 state.rows，二者在异步等待期间会被重渲染/重读打乱（实测把规则编辑 e2e 打红）。
      // 破坏性动作（删除/覆盖写/清盘）已全部走 v2confirm —— 这里不做无收益的改造。
      if (!window.confirm(warn + ' 继续保存？')) { return Promise.resolve(); }
    }
    var check = S.validateRules(state.rows, { hardMax: S.HARD_MAX_SINGLE_BYTES });
    var box = el('v2-vd-rule-errors');
    if (!check.ok) {
      if (box) {
        box.hidden = false;
        box.textContent = check.errors.map(function (e) {
          return (e.index >= 0 ? '第 ' + (e.index + 1) + ' 条：' : '') + e.msg;
        }).join('；');
      }
      return Promise.resolve();
    }
    if (box) { box.hidden = true; }
    var payload = new TextEncoder().encode(JSON.stringify(S.toPayload(S.sortRules(state.rows))));
    return api.json('PUT', '/api/volumes/' + encodeURIComponent(state.name) +
      '/settings/' + encodeURIComponent(sec.key), { body: payload, contentType: 'application/json' })
      .then(function () {
        state.dirty = false;
        if (window.v2toast) { window.v2toast('ok', '分块规则已保存'); }
        return openDetail(state.name);
      })
      .catch(function (e) {
        var msg = (e && e.message) || String(e);
        // v2api 抛出的 Error 只带服务端 message（不带 HTTP 状态码）⇒ 按哨兵文案识别冲突，
        // 不靠 /409/ 正则（那永远不成立）。冲突后立即重读，让用户看到最新版本再改。
        if (/版本冲突/.test(msg)) {
          banner('规则已被他人修改，已重新加载最新版本，请确认后再次保存', 'warn');
          return openDetail(state.name);
        }
        banner('保存失败：' + msg, 'warn');
      });
  }

  /** Esc 关闭抽屉（仅当抽屉打开时接管，避免影响命令面板/预览等其它 Esc 语义）。 */
  function onKeydown(e) {
    if (e.key !== 'Escape') { return; }
    // 抽屉内的确认框（v2confirm）也在 document 级监听 Esc ⇒ 一次按键会触发两个监听器，
    // **执行顺序 = 注册顺序**，且 confirm 的监听器在首次使用确认框时才懒注册。两道守卫分别
    // 覆盖一种顺序，缺一不可：
    //   ① `defaultPrevented`：confirm 先执行（用户此前在控制台用过确认框 ⇒ 其监听器先注册），
    //      它已 `preventDefault()` 并关闭确认框；此时抽屉不得再关（isOpen 已为 false，②失效）。
    //   ② `isOpen()`：抽屉先执行（进「卷」分区前从未用过确认框 ⇒ 抽屉监听器先注册），
    //      确认框仍开着 ⇒ 把 Esc 让给它（它随后自行 preventDefault + close）。
    if (e.defaultPrevented) { return; }
    if (window.v2confirm && window.v2confirm.isOpen && window.v2confirm.isOpen()) { return; }
    var d = el('v2-vdrawer');
    if (!d || !d.classList.contains('show')) { return; }
    e.preventDefault();
    closeDrawer();
  }

  function init() {
    var c = el('v2-vd-close');
    if (c) { c.addEventListener('click', closeDrawer); }
    var b = el('v2-vd-backdrop');
    if (b) { b.addEventListener('click', closeDrawer); }
    if (typeof document !== 'undefined') { document.addEventListener('keydown', onKeydown); }
  }

  var mod = {
    init: init, open: openDetail, close: closeDrawer,
    renderDetail: renderDetail, renderSections: renderSections,
    renderBlockPolicy: renderBlockPolicy, fillRuleRows: fillRuleRows,
    saveBlockPolicy: saveBlockPolicy,
    renderCacheSection: renderCacheSection, loadCacheStats: loadCacheStats,
    saveCache: saveCache, purgeCache: purgeCache, postPurge: postPurge
  };
  if (typeof window !== 'undefined') { window.v2volumeDrawer = mod; }
})();

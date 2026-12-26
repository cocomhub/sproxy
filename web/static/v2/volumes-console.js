// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// 控制台卷分区：系统卷（GET /api/volumes）+ 用户卷（GET /api/volumes/user）。
// 只读展示 + 单卷/全部刷新（POST /api/volumes/refresh）；建/删卷仍走 API/CLI（见边界说明）。
'use strict';

(function () {

  // 错误文案/技术原文：**唯一实现**在 v2/error-text.js（window.v2err）。
  // 此处只做别名，禁止再复制一份实现（历史上曾 16 份重复，改判据需改 16 处）。
  var errText = (typeof window !== 'undefined' && window.v2err) ? window.v2err.text : function (e, op) {
    return (op ? op + '失败：' : '操作失败：') + ((e && e.message) || e || '');
  };
  var errTech = (typeof window !== 'undefined' && window.v2err) ? window.v2err.tech : function (e) { return (e && e.message) || ''; };
  /** 写操作在途保护（唯一实现 v2/inflight.js）。 */

  /** 「最新请求胜出」令牌（唯一实现见 v2/latest.js；未装配时退化为不丢弃）。 */
  function latestToken(channel) {
    return (typeof window !== 'undefined' && window.v2latest)
      ? window.v2latest.track(channel)
      : { stale: function () { return false; } };
  }

  // **必须透传 opts**：本地 2 参包装会把 `{ label: '处理中…' }` 静默丢掉，
  // 于是按钮只变灰、文案不变（实测：卷「刷新」按钮忙碌时仍显示「刷新」，
  // 用户以为没反应 ⇒ 连点 ⇒ 重复全量重扫）。这里直接委托唯一实现。
  // inflightGuard：唯一实现 `v2/inflight.js`；缺库容错统一在 `v2/dom.js`（本文件不再各写一份）。
  var inflightGuard = (typeof window !== 'undefined' && window.v2dom) ? window.v2dom.inflightGuard
    : (typeof require === 'function' ? require('./dom.js').inflightGuard : function (btn, fn) { return fn(); });

  var api = typeof window === 'undefined' ? null : window.v2api;
  var fmt = typeof window === 'undefined' ? null : window.sharedFormat;
  /**
   * 错误文案唯一入口（`v2/error-text.js`）：用户语言 + 技术原文，避免各视图自行拼
   * `'XX失败：' + e.message`（那会把服务端面向开发者的英文原文直接显示给用户）。
   * 未加载时降级为原文拼接（不静默吞错）。
   */



  /** DOM 小工具：唯一实现在 v2/dom.js（`el` 在 22 个视图里各写过一份）。 */
  var el = (typeof window !== 'undefined' && window.v2dom) ? window.v2dom.el : function (id) { return document.getElementById(id); };

  /** 状态横幅：渲染实现统一在 v2/banner.js（`window.v2banner.show`）。 */
  function banner(text, kind, tech, boxId) {
    // 第 4 参既可是 boxId（string，历史用法），也可是 opts（object，如 `{retry}`）。
    var boxArg = boxId;
    var opts = (boxArg && typeof boxArg === 'object') ? boxArg : {};
    var id = (typeof boxArg === 'string' && boxArg) ? boxArg : 'v2-vl-state';
    window.v2banner.writeById(id, text, kind, tech, { retry: opts.retry });
  }

  var pct = (typeof window !== 'undefined' && window.v2dom) ? window.v2dom.pct : function (u, t2) { return t2 > 0 ? Math.min(100, Math.round((u / t2) * 100)) : null; };

  function normalizeVolumes(body) {
    var list = body && Array.isArray(body.volumes) ? body.volumes : [];
    return list.filter(Boolean).map(function (v) {
      return {
        name: v.name || '', type: v.type || 'local', mode: v.mode || '',
        capacity: Number(v.capacity) || 0, usage: Number(v.usage) || 0,
        // usage_known=false ⇒ 没有任何权威来源报出用量 ⇒ **未知 ≠ 0**（读面契约）。
        usageKnown: v.usage_known !== false,
        // 缺 `state` ⇒ **unknown**：不得默认 healthy（未知 ≠ 健康；服务端恒下发该字段，
        // 缺字段只可能来自旧服务端/中间层 —— 猜成 healthy 等于替它撒谎）。
        state: v.state || 'unknown'
      };
    });
  }

  function normalizeUserVolumes(body) {
    var list = body && Array.isArray(body.volumes) ? body.volumes : [];
    return list.filter(function (v) { return v && v.name; }).map(function (v) {
      return {
        name: v.name, type: v.type || '', capacity: Number(v.capacity) || 0,
        usage: Number(v.usage) || 0,
        // state/reason 是运行时装配状态（服务端 #1699 起提供）：**必须透传**，
        // 否则「装配失败」的卷在列表里与正常卷无异（归一化丢字段是本仓的老坑）。
        // 同理：缺 `state` ⇒ unknown（`active` 是「可用」结论，不能凭空给）。
        state: v.state || 'unknown',
        reason: v.reason || ''
      };
    });
  }

  // pendingCreates 是**本页**正在进行后台创建的卷（服务端扫描完成前不入库，故不会出现在
  // GET /api/volumes/user）：列表里用 `state=scanning` 临时行显示，轮询到完成后移除并刷新。
  var pendingCreates = [];
  // scanPollTimer 是「列表存在服务端 scanning 卷（启动恢复中）」时的自动刷新定时器：
  // 启动时恢复后台扫描，完成后需自动变为可用（用户无需手工点刷新）。
  var scanPollTimer = null;
  // 轮询退避：首次 3s，随后倍增封顶 30s（避免长扫描每 3s 无限请求）；不在 scanning 后重置。
  var scanPollDelay = 3000;
  var scanPollMaxDelay = 30000;
  var scanPollWasScanning = false;
  var scanPollVisibleHandler = null;

  /** nextScanPollDelay 返回下一次轮询等待时长（倍增封顶 30s；纯函数供单测）。 */
  function nextScanPollDelay(cur) {
    return Math.min(cur * 2, scanPollMaxDelay);
  }

  /** scheduleScanningPoll 根据服务端返回的用户卷列表安排下一次扫描状态刷新（3s 起退避封顶 30s；页面隐藏时暂定，恢复可见立即刷新）。 */
  function scheduleScanningPoll(vols, reschedule) {
    if (typeof window === 'undefined') { return; }
    if (scanPollTimer) { clearTimeout(scanPollTimer); scanPollTimer = null; }
    if (typeof document !== 'undefined' && document.removeEventListener && scanPollVisibleHandler) {
      document.removeEventListener('visibilitychange', scanPollVisibleHandler);
      scanPollVisibleHandler = null;
    }
    var scanning = (vols || []).some(function (v) { return v && v.state === 'scanning'; });
    scanPollWasScanning = scanning;
    if (!scanning) { scanPollDelay = 3000; return; }
    var delay = scanPollDelay;
    scanPollDelay = nextScanPollDelay(scanPollDelay);
    scanPollTimer = setTimeout(function () {
      scanPollTimer = null;
      if (typeof reschedule !== 'function') { return; }
      if (typeof document !== 'undefined' && document.hidden && document.addEventListener) {
        scanPollVisibleHandler = function () {
          if (typeof document !== 'undefined' && document.hidden) { return; }
          if (document.removeEventListener) { document.removeEventListener('visibilitychange', scanPollVisibleHandler); }
          scanPollVisibleHandler = null;
          reschedule();
        };
        document.addEventListener('visibilitychange', scanPollVisibleHandler);
        return;
      }
      reschedule();
    }, delay);
  }

  /** mergePendingVolumes 把后台扫描中的卷并入列表（同名已在列表时不重复追加）。 */
  function mergePendingVolumes(vols, pending) {
    var out = (vols || []).slice();
    var seen = {};
    out.forEach(function (v) { if (v && v.name) { seen[v.name] = true; } });
    (pending || []).forEach(function (p) {
      if (!p || !p.name || seen[p.name]) { return; }
      out.push({ name: p.name, type: p.type || '', capacity: Number(p.capacity) || 0, usage: 0, state: 'scanning', reason: '' });
    });
    return out;
  }

  /** appendUsageCell 渲染「已用」单元格（用量 + 比例条）；未知由调用方单独处理。 */
  function appendUsageCell(tr, v) {
    var usage = document.createElement('td');
    var p = pct(v.usage, v.capacity);
    var bar = document.createElement('div');
    bar.className = 'bar' + (p != null && p >= 90 ? ' bad' : '') + (p == null ? ' unknown' : '');
    var fill = document.createElement('i');
    fill.style.width = (p == null ? 0 : p) + '%';
    bar.appendChild(fill);
    var txt = document.createElement('div');
    txt.className = 'muted'; txt.style.fontSize = '11px';
    txt.textContent = fmt.formatUsage(v.usage, v.capacity, v.usageKnown !== false);
    usage.appendChild(bar); usage.appendChild(txt);
    tr.appendChild(usage);
  }

  // VOLUME_STATE_LABELS 把服务端枚举翻成中文（v2 界面不展示英文机器值）。
  // 未登记的取值**原样返回**（新增分档立刻可见，不吞）。
  var VOLUME_STATE_LABELS = {
    'healthy': '健康', 'degraded': '降级', 'unknown': '未知',
    'active': '可用', 'disabled': '不可用',
    'scanning': '扫描中…'
  };

  function stateLabel(state) {
    if (!state) { return '—'; }
    var zh = VOLUME_STATE_LABELS[state];
    return zh ? T(zh) : String(state);
  }

  // statePill 渲染状态徽标：healthy/active 绿，degraded/disabled 黄，unknown 中性（灰）。
  function statePill(state) {
    var span = document.createElement('span');
    var kind = 'pill-warn';
    if (state === 'healthy' || state === 'active') { kind = 'pill-ok'; }
    else if (state === 'unknown' || !state) { kind = 'pill-mute'; }
    span.className = 'pill ' + kind;
    span.textContent = stateLabel(state);
    return span;
  }

  // T 走 i18n 词典（无 v2i18n 时原样返回中文，便于 node 单测）。
  function T(k) { return (typeof window !== 'undefined' && window.v2i18n && window.v2i18n.t) ? window.v2i18n.t(k) : k; }
  function TPV(tpl, params) {
    var I = (typeof window !== 'undefined') ? window.v2i18n : null;
    if (I && I.tp) { return I.tp(tpl, params || {}); }
    return String(tpl).replace(/\{\{(\w+)\}\}/g, function (_, k) {
      return (params && params[k] != null) ? String(params[k]) : '';
    });
  }

  function render(vols) {
    var tbody = el('v2-vl-body');
    if (!tbody) { return; }
    tbody.textContent = '';
    vols.forEach(function (v) {
      var tr = document.createElement('tr');
      // 窄屏（≤760px）表格会卡片化：值前面要贴列名，否则用户只看到一串值不知道是什么。
      var name = document.createElement('td'); name.className = 'mono'; name.textContent = v.name;
      name.setAttribute('data-label', '名称');
      tr.appendChild(name);
      var type = document.createElement('td'); type.textContent = v.type;
      type.setAttribute('data-label', '类型');
      tr.appendChild(type);
      var mode = document.createElement('td'); mode.className = 'muted'; mode.textContent = v.mode || '—';
      mode.setAttribute('data-label', '模式');
      tr.appendChild(mode);
      var cap = document.createElement('td'); cap.className = 'r num';
      cap.textContent = fmt.formatCapacity(v.capacity);
      cap.setAttribute('data-label', '容量');
      tr.appendChild(cap);

      var usage = document.createElement('td');
      usage.setAttribute('data-label', '用量');
      if (!v.usageKnown) {
        // 未知用量：只给「未知」，不画 0% 的条（画出来会让人以为卷是空的）。
        // 文案与概览卷表**同一实现**（fmt.formatUsage）；这里额外用 title 说明原因。
        usage.className = 'muted';
        usage.textContent = fmt.formatUsage(v.usage, v.capacity, false);
        usage.title = '该卷暂无用量来源';
        tr.appendChild(usage);
      } else {
        appendUsageCell(tr, v);
      }

      var st = document.createElement('td'); st.appendChild(statePill(v.state));
      st.setAttribute('data-label', '状态');
      tr.appendChild(st);
      var act = document.createElement('td'); act.className = 'r actions';
      var det = document.createElement('button');
      det.type = 'button'; det.className = 'btn btn-ghost btn-sm'; det.textContent = '详情';
      // 表格里每行都有「详情/删除」⇒ 只读文本时读屏听到一串同名按钮，必须带对象名。
      det.setAttribute('aria-label', '详情 ' + v.name);
      det.setAttribute('data-volume', v.name);
      det.setAttribute('data-action', 'detail');
      det.addEventListener('click', function () { openDetail(v.name); });
      act.appendChild(det);
      var btn = document.createElement('button');
      btn.type = 'button'; btn.className = 'btn btn-ghost btn-sm'; btn.textContent = '刷新';
      btn.setAttribute('data-action', 'refresh');
      btn.setAttribute('aria-label', '刷新 ' + v.name);
      // 在途保护：大卷重建可能几分钟，连点会重复触发全量重扫。
      btn.addEventListener('click', inflightGuard(btn, function () { return refresh(v.name); }, { label: '刷新中…' }));
      act.appendChild(btn);
      tr.appendChild(act);
      tbody.appendChild(tr);
    });
    var empty = el('v2-vl-empty');
    if (empty) { empty.hidden = vols.length > 0; }
  }

  function renderUserVolumes(vols) {
    var tbody = el('v2-vl-user-body');
    if (!tbody) { return; }
    tbody.textContent = '';
    vols.forEach(function (v) {
      var tr = document.createElement('tr');
      [v.name, v.type].forEach(function (text, i) {
        var td = document.createElement('td');
        td.textContent = text || '—';
        td.setAttribute('data-label', i === 0 ? '名称' : '类型');
        if (i === 0) {
          td.className = 'mono';
          // 扫描中：服务端扫描完成前卷不进入数据面（防不完整视图），这里给临时行提示。
          if (v.state === 'scanning') {
            var pillS = document.createElement('span');
            pillS.className = 'pill pill-warn';
            pillS.textContent = T('扫描中…');
            pillS.style.marginLeft = '6px';
            td.appendChild(pillS);
            var noteS = document.createElement('div');
            noteS.className = 'muted';
            noteS.style.fontSize = '11px';
            noteS.textContent = T('正在扫描卷目录（完成后自动可用）');
            td.appendChild(noteS);
          }
          // 装配失败的卷（`state=disabled`）：徽标 + 建议放名称格；原文放 title。
          // 只列记录会让用户以为卷可用（2026-12-05 生产实测：vault 与 baidu 争 mydisk:s）。
          if (v.state === 'disabled') {
            var pill = document.createElement('span');
            pill.className = 'pill pill-warn';
            pill.textContent = '不可用';
            pill.style.marginLeft = '6px';
            td.appendChild(pill);
            var tip = (typeof volHints !== 'undefined' && volHints && typeof volHints.disabledVolumeTip === 'function')
              ? volHints.disabledVolumeTip(v.reason) : '';
            var note = document.createElement('div');
            note.className = 'muted';
            note.style.fontSize = '11px';
            note.style.color = 'var(--warn, #d29922)';
            note.textContent = tip || String(v.reason || '');
            note.title = String(v.reason || '');
            td.appendChild(note);
          }
        }
        tr.appendChild(td);
      });
      var cap = document.createElement('td'); cap.className = 'r num';
      cap.textContent = fmt.formatCapacity(v.capacity);
      tr.appendChild(cap);
      var usage = document.createElement('td'); usage.className = 'r num';
      usage.textContent = fmt.formatSize(v.usage);
      tr.appendChild(usage);
      var act = document.createElement('td'); act.className = 'r actions';
      var detU = document.createElement('button');
      detU.type = 'button'; detU.className = 'btn btn-ghost btn-sm'; detU.textContent = '详情';
      detU.setAttribute('aria-label', '详情 ' + v.name);
      detU.setAttribute('data-volume', v.name);
      detU.setAttribute('data-action', 'detail');
      if (v.state === 'disabled') {
        // 装配失败的卷没有运行时实例 ⇒ `GET /api/volumes/{name}/detail` 必然 404。
        // 与其让用户点出一个错误，不如禁用按钮并说明原因（删除仍可用 —— 那是修复路径）。
        detU.disabled = true;
        detU.title = '该卷未装配（不可用），暂无详情；可删除后重新创建';
      } else if (v.state === 'scanning') {
        detU.disabled = true;
        detU.title = '卷正在扫描中，完成后可用';
      } else {
        detU.addEventListener('click', function () { openDetail(v.name); });
      }
      act.appendChild(detU);
      var del = document.createElement('button');
      del.type = 'button'; del.className = 'btn btn-ghost btn-sm'; del.textContent = '删除';
      del.setAttribute('aria-label', '删除 ' + v.name);
      if (v.state === 'scanning') {
        del.disabled = true;
        del.title = '卷正在扫描中，暂不可删除';
      } else {
        del.addEventListener('click', function () { deleteUserVolume(v.name); });
      }
      act.appendChild(del);
      tr.appendChild(act);
      tbody.appendChild(tr);
    });
    var hint = el('v2-vl-user-empty');
    if (hint) { hint.hidden = vols.length > 0; }
  }

  /** 打开卷详情抽屉（实现见 volume-drawer.js：分区由后端 settings[] 驱动）。 */
  function openDetail(name) {
    if (window.v2volumeDrawer) { return window.v2volumeDrawer.open(name); }
    return Promise.resolve();
  }

  function load() {
    if (!api) { return Promise.resolve(); }
    banner('');
    var d = (typeof window !== 'undefined') ? window.v2dom : null;
    if (d && d.loadingState) { d.loadingState('v2-vl-body', 'v2-vl-empty', 7); }
    var tok = latestToken('volumes');
    return api.json('GET', '/api/volumes')
      .then(function (body) {
             if (tok.stale()) { return; }
             render(normalizeVolumes(body)); })
      .catch(function (e) {
        render([]);
        // 失败 ≠ 没有卷：隐藏空态（否则用户会以为卷都没了）。
        if (typeof window !== 'undefined' && window.v2dom) { window.v2dom.emptyGate('v2-vl-empty').unknown(); }
        // 带「重试」：网络抖动后不必切走再切回。
        banner(errText(e, '卷列表读取'), 'warn', errTech(e), { retry: function () { return load(); } });
      });
  }

  /**
   * 渲染「我的配额」（`GET /api/quota` 联邦视图）。
   *
   * 语义必须保真（与 v1 `quota-format.js` 和后端契约一致）：
   *   - `has_quota=false` ⇒ 该卷**无每用户权威** ⇒ 显示「未知」，**绝不当 0**；
   *   - `partial=true` ⇒ 汇总不完整 ⇒ 数值标 `≥`（下界），不当精确值；
   *   - `unlimited=true` 或 `capacity<=0` ⇒ 「不限」，不计算百分比。
   * 这三条都是「未知 ≠ 0」的实例，v2 此前完全没有配额视图。
   */
  /** quotaKindLabel 把后端卷分类可读名（storage / wrapper）翻成用户语言。 */
  function quotaKindLabel(kind) {
    if (!kind) { return '—'; }
    if (kind === 'storage') { return '存储卷'; }
    if (kind === 'wrapper') { return '封装卷'; }
    return kind;
  }

  function renderQuota(body) {
    var tbody = el('v2-qt-body');
    if (!tbody) { return; }
    tbody.textContent = '';
    var list = (body && Array.isArray(body.volumes)) ? body.volumes : [];
    var partial = !!(body && body.partial);
    var fmtS = (typeof window !== 'undefined' && window.sharedFormat) ? window.sharedFormat.formatSize : String;
    list.forEach(function (v) {
      var tr = document.createElement('tr');
      var name = document.createElement('td'); name.className = 'mono'; name.textContent = v.volume || '—';
      tr.appendChild(name);
      var kind = document.createElement('td'); kind.className = 'muted';
      // kind 是后端 `volume.Kind` 的**可读名**（storage / wrapper）。此前后端误用
      // `string(uint8 枚举)` ⇒ 这里是控制字符（），整列渲染成空白 —— 现按可读名
      // 显示为「存储卷 / 封装卷」；未知值原样显示（不编造）。
      kind.textContent = quotaKindLabel(v.kind);
      tr.appendChild(kind);
      var cell = document.createElement('td'); cell.className = 'num';
      var pct = document.createElement('td'); pct.className = 'r num muted';
      if (v.has_quota === false) {
        cell.textContent = '未知';
        cell.title = '该卷没有针对当前账号的配额权威（未装配配额层或未登记）';
        pct.textContent = '—';
      } else {
        var used = (v.used == null ? 0 : v.used);
        var lead = partial ? '≥ ' : '';
        if (v.capacity == null || v.capacity <= 0) {
          cell.textContent = lead + fmtS(used) + ' / 不限';
          pct.textContent = '—';
        } else {
          cell.textContent = lead + fmtS(used) + ' / ' + fmtS(v.capacity);
          var p = Math.round((used / v.capacity) * 100);
          pct.textContent = (partial ? '≥' : '') + p + '%';
          if (p >= 90) { pct.className = 'r num bad'; }
        }
      }
      tr.appendChild(cell); tr.appendChild(pct);
      tbody.appendChild(tr);
    });
    renderQuotaWait(body && body.wait);
    var empty = el('v2-qt-empty');
    if (empty) { empty.hidden = list.length > 0; }
    if (partial) {
      banner('当前配额汇总不完整（部分卷无权威数据），带「≥」的值为下界。', 'warn', '', 'v2-qt-state');
    }
  }

  /**
   * 渲染等待队列（后端 `/api/quota` 的 `wait` 块）。
   *
   * 保真语义（`docs/api.md`「配额与等待」）：
   *   - `wait.volumes === 0` ⇒ 该账号可访问卷**未启用等待队列** ⇒ **没有观测面**；
   *     必须明确说明「无排队观测」，**绝不能**把缺省 0 当成「一次都没排队」；
   *   - 有观测面时如实展示：当前等待 / 历史峰值 / 已获取 / 超时 / 取消 / 队列满 / 超容量 / 累计等待。
   *
   * 背景：后端一直返回该块（S4 等待可观测），v2 此前整块丢弃 ⇒ 用户排到队也不知道**为什么**、
   * 排了多久、是不是被背压拒过。
   */
  function renderQuotaWait(wait) {
    var box = el('v2-qt-wait');
    if (!box) { return; }
    var w = (wait && typeof wait === 'object') ? wait : null;
    if (!w || !w.volumes) {
      // 无观测面：说明事实，不填 0（0 会被读成「零等待」）。
      box.textContent = '无排队观测：该账号可访问的卷未启用等待队列。';
      box.hidden = false;
      return;
    }
    var n = function (v) { return (v == null) ? '—' : String(v); };
    // **每项一个 span**：i18n 的 `lookup()` 按「单段文案 + `#` 数字模板」翻译，
    // 把 9 项拼成一整串会整体查不到（英文模式必然残留中文）。
    // 分隔符 ` · ` 用纯文本节点（无中文 ⇒ 不参与翻译）。
    var parts = [
      '等待队列（' + n(w.volumes) + ' 个卷）',
      '当前等待：' + n(w.waiting),
      '历史峰值：' + n(w.max_waiting),
      '累计获取：' + n(w.acquired),
      '超时：' + n(w.timed_out),
      '已取消：' + n(w.canceled),
      '队列满拒绝：' + n(w.queue_full),
      '超容量拒绝：' + n(w.too_large),
      '累计等待：' + formatWaitMs(w.total_wait_ms)
    ];
    box.textContent = '';
    parts.forEach(function (text, i) {
      if (i > 0) { box.appendChild(document.createTextNode(' · ')); }
      var sp = document.createElement('span');
      sp.textContent = text;
      box.appendChild(sp);
    });
    box.hidden = false;
  }

  /** formatWaitMs 把毫秒等待时长转成可读文案（未知 ⇒ —）。 */
  function formatWaitMs(ms) {
    if (ms == null) { return '—'; }
    var n = Number(ms);
    if (!isFinite(n) || n < 0) { return '—'; }
    if (n < 1000) { return Math.round(n) + ' 毫秒'; }
    var sec = n / 1000;
    if (sec < 60) { return (Math.round(sec * 10) / 10) + ' 秒'; }
    var min = sec / 60;
    if (min < 60) { return (Math.round(min * 10) / 10) + ' 分钟'; }
    return (Math.round((min / 60) * 10) / 10) + ' 小时';
  }

  function loadQuota() {
    if (!api) { return Promise.resolve(); }
    var tok = latestToken('volumes:quota');
    return api.json('GET', '/api/quota')
      .then(function (body) {
             if (tok.stale()) { return; }
             renderQuota(body); })
      .catch(function (e) {
        renderQuota({ volumes: [] });
        var wbox = el('v2-qt-wait');
        if (wbox) { wbox.hidden = true; wbox.textContent = ''; }
        if (typeof window !== 'undefined' && window.v2dom) { window.v2dom.emptyGate('v2-qt-empty').unknown(); }
        banner(errText(e, '配额读取'), 'warn', errTech(e), 'v2-qt-state');
      });
  }

  function loadUser() {
    if (!api) { return Promise.resolve(); }
    var tok = latestToken('volumes:user');
    return api.json('GET', '/api/volumes/user')
      .then(function (body) {
             if (tok.stale()) { return; }
             var serverVols = normalizeUserVolumes(body);
             scheduleScanningPoll(serverVols, loadUser);
             renderUserVolumes(mergePendingVolumes(serverVols, pendingCreates)); })
      .catch(function (e) {
        renderUserVolumes([]);
        // 失败 ≠ 没有：隐藏空态并就地报错（此前静默 `renderUserVolumes([])` ⇒
        // 用户只看到「没有用户卷」，以为卷真的都没了）。
        if (typeof window !== 'undefined' && window.v2dom) { window.v2dom.emptyGate('v2-vl-user-empty').unknown(); }
        banner(errText(e, '用户卷读取'), 'warn', errTech(e));
        // 之前列表有 scanning 卷时，瞬时读取失败后继续按退避重试（否则轮询静默停止）。
        if (scanPollWasScanning) { scheduleScanningPoll([{ state: 'scanning' }], loadUser); }
      });
  }

  /**
   * refresh 重建卷索引。
   *
   * 单卷：走 **异步 + 状态轮询**（大卷全量重扫实测 > 5 分钟，同步请求会被客户端超时误判为
   * 「刷新失败」，而且期间用户看不到任何反馈 —— 于是再点一次，又是一轮全量重扫）。
   * 全部卷：服务端异步只支持单卷（`async=true` 且必须带 volume），保持同步并靠按钮 busy 提示。
   *
   * 返回 Promise：按钮的在途保护（禁用 + 「刷新中…」）依赖它。
   */
  function refresh(name) {
    if (!name) {
      return api.json('POST', '/api/volumes/refresh').then(function () {
        if (window.v2toast) { window.v2toast('ok', '已刷新全部卷'); }
        load();
      }).catch(function (e) { banner(errText(e, '刷新'), 'warn', errTech(e)); });
    }
    return api.request('POST', '/api/volumes/refresh?volume=' + encodeURIComponent(name) + '&async=true')
      .then(function (resp) {
        return resp.text().then(function (txt) {
          var body = {};
          try { body = txt ? JSON.parse(txt) : {}; } catch (e) { body = {}; }
          if (window.v2toast) {
            window.v2toast('ok', (body && body.message) || '已开始后台重建卷索引（完成后自动刷新）');
          }
          var R = (typeof window !== 'undefined') ? window.v2refresh : null;
          if (!R || !R.poll) { load(); return; }
          // 轮询到 running=false（本地卷毫秒级 ⇒ 第一次查询就结束，只多一次 GET）。
          return R.poll(name, body && body.message).then(function () { load(); });
        });
      })
      .catch(function (e) { banner(errText(e, '刷新'), 'warn', errTech(e)); });
  }

  function normalizeSecrets(body) {
    var list = body && Array.isArray(body.secrets) ? body.secrets : [];
    return list.filter(function (n) { return typeof n === 'string' && n; });
  }

  function renderSecrets(names) {
    var tbody = el('v2-sec-body');
    if (!tbody) { return; }
    tbody.textContent = '';
    names.forEach(function (name) {
      var tr = document.createElement('tr');
      var n = document.createElement('td'); n.className = 'mono'; n.textContent = name;
      tr.appendChild(n);
      var act = document.createElement('td'); act.className = 'r actions';
      var del = document.createElement('button');
      del.type = 'button'; del.className = 'btn btn-ghost btn-sm'; del.textContent = '删除';
      del.setAttribute('aria-label', '删除 ' + name);
      del.addEventListener('click', function () { deleteSecret(name); });
      act.appendChild(del);
      tr.appendChild(act);
      tbody.appendChild(tr);
    });
    var empty = el('v2-sec-empty');
    if (empty) { empty.hidden = names.length > 0; }
  }

  /** Secret 卷分区横幅：渲染实现统一在 v2/banner.js。 */
  // 密钥分区横幅：唯一实现 `v2/banner.js`（bind 固定目标）。
  var secBanner = (typeof window !== 'undefined' && window.v2banner)
    ? window.v2banner.bind('v2-sec-state') : function () {};

  function loadSecrets() {
    if (!api) { return Promise.resolve(); }
    secBanner('');
    var tok = latestToken('volumes:secrets');
    return api.json('GET', '/api/secrets')
      .then(function (body) {
             if (tok.stale()) { return; }
             renderSecrets(normalizeSecrets(body)); })
      .catch(function (e) {
        renderSecrets([]);
        // 同上：失败不能显示成「没有 secret」。
        if (typeof window !== 'undefined' && window.v2dom) { window.v2dom.emptyGate('v2-sec-empty').unknown(); }
        secBanner(errText(e, 'Secret 卷读取'), 'warn', errTech(e));
      });
  }

  // Secret 名称规则与服务端一致（字母/数字/-/_，见 /api/secrets 校验）；
  // 前端先挡一次是为了**即时反馈**（原生 prompt 做不到，只能等服务端 400）。
  var SECRET_NAME_RE = /^[A-Za-z0-9_-]{1,64}$/;

  function createSecret(opts) {
    var o = (opts && typeof opts === 'object') ? opts : {};
    if (!window.v2confirm) { return; }
    // **用回调形态**（不是 v2confirm.input().then(...)）：只有回调形态能在提交期间
    // 保持框可见 + 禁用按钮，并把失败原因显示**在框里**（输入不丢，改个名就能重试）。
    // Promise 形态会在点确定的瞬间关框 —— 用户看到「什么都没发生」很自然地再点一次，
    // 于是重复创建（同名 secret 第二次才报错，反而更像随机失败）。
    window.v2confirm.open({
      title: '新建 Secret',
      message: '名称用于卷配置引用；密钥由服务端随机生成',
      label: 'Secret 名称（字母/数字/-/_）',
      okText: '创建',
      mode: 'input',
      validate: function (v) {
        if (!SECRET_NAME_RE.test(v)) { return '只能包含字母、数字、- 和 _，长度 1–64'; }
        return '';
      }
    }, function (name) {
      return api.json('POST', '/api/secrets', {
        body: new TextEncoder().encode(JSON.stringify({ name: name, mode: 'random', origin: 'webui' })),
        contentType: 'application/json'
      }).then(function (res) {
        if (res && res.value) {
          // **一次性展示**：密钥只在这里出现一次，用只读对话框（可全选复制），
          // 不用 window.prompt —— 后者在部分浏览器里不能选中文本，用户无法复制。
          window.v2confirm.show({
            title: '密钥只显示一次',
            message: '请立即备份（关闭后无法再次查看）',
            label: '密钥',
            value: res.value,
            okText: '我已备份'
          });
        }
        if (window.v2toast) { window.v2toast('ok', '已创建 secret ' + (res.name || name)); }
        loadSecrets();
        if (typeof o.onCreated === 'function') { o.onCreated(res, name); }
      }).catch(function (e) {
        // 抛回对话框：让它留在原地显示服务端原因（同名已存在是常见情况）。
        secBanner(errText(e, '创建'), 'warn', errTech(e));
        throw e;
      });
    });
  }

  function deleteSecret(name) {
    if (!window.v2confirm) { return; }
    var tok = latestToken('volumes-user');
    // 先检查是否有用户卷引用该默认 secret；引用中阻止删除（避免卷静默不可解锁）。
    return api.json('GET', '/api/volumes/user').then(function (res) {
      if (tok.stale()) { return; }
      var refs = secretRefVolumes((res && res.volumes) || [], name);
      if (refs.length) {
        var msg = TPV('密钥正被以下卷引用，无法删除：{{names}}（请先修改或删除这些卷）', { names: refs.join('、') });
        secBanner(msg, 'warn');
        if (window.v2toast) { window.v2toast('warn', msg); }
        return;
      }
      window.v2confirm({
        title: '删除 Secret？', message: '删除 secret ' + name + ' 后不可恢复；引用它的卷将无法解锁。',
        okText: '删除', danger: true
      }, function () {
        return api.json('DELETE', '/api/secrets/' + encodeURIComponent(name))
        .then(function () {
          if (window.v2toast) { window.v2toast('ok', '已删除 ' + name); }
          loadSecrets();
        })
        .catch(function (e) { secBanner(errText(e, '删除'), 'warn', errTech(e)); });
      });
    }).catch(function (e) {
      secBanner(errText(e, '检查密钥引用'), 'warn', errTech(e));
    });
  }

  function deleteUserVolume(name) {
    if (!window.v2confirm) { return; }
    window.v2confirm({
      // 文案必须准确：服务端语义是「只移除元数据/句柄，不删远端数据；封装卷解除源封印」。
      // 旧文案「会一并移除卷内文件，不可恢复」与事实相反（2026-12-05 修正）。
      title: '删除用户卷？',
      message: (typeof volHints !== 'undefined' && volHints && typeof volHints.deleteUserVolumeConfirmMessage === 'function')
        ? volHints.deleteUserVolumeConfirmMessage(name)
        : ('删除用户卷 ' + name + '？（只移除配置与访问入口，不删远端数据）'),
      okText: '删除', danger: true
    }, function () {
    return api.json('DELETE', '/api/volumes/user?name=' + encodeURIComponent(name))
      .then(function () {
        if (window.v2toast) { window.v2toast('ok', '已删除卷 ' + name); }
        // 卷集合变了：广播给其它视图（文件页的卷过滤/上传目标下拉只 init 时拉一次，
        // 不广播就会“创建成功但在文件页选不到”，实测 2026-12-14）。
        document.dispatchEvent(new CustomEvent('v2:volumes'));
        load(); loadUser();
      })
      .catch(function (e) { banner(errText(e, '删除卷'), 'warn', errTech(e)); });
    });
  }

  function buildVolumeDialog(types) {
    var wrap = document.createElement('div');
    wrap.className = 'modal-backdrop';
    var opts = types.map(function (t) {
      return '<option value="' + t + '">' + t + '</option>';
    }).join('');
    wrap.innerHTML = '<div class="modal" role="dialog" aria-modal="true" aria-labelledby="v2-vc-title">' +
      '<h3 id="v2-vc-title">创建用户卷</h3>' +
      // 校验/失败必须落在**框内**：此前写页面级 banner，而模态遮罩把这层横幅挡住
      // ⇒ 用户点「创建」后看不到任何反馈（2026-12-13 实测：非法名称 → 400，框内一片安静）。
      '<p id="v2-vc-err" class="muted" role="alert" aria-live="assertive" hidden></p>' +
      '<label class="field">名称<input id="v2-vc-name" autocomplete="off" placeholder="alnum/-/_" aria-describedby="v2-vc-err"></label>' +
      '<label class="field">类型<select id="v2-vc-type">' + opts + '</select></label>' +
      // 类型专属字段由 GET /api/backends 的 schema 动态渲染（不再写死 4 种类型；
      // 否则 secretdata/secrets/ftp 在 v2 根本选不到 —— 2026-12-14 实测）。
      '<div id="v2-vc-fields"></div>' +
      '<div id="v2-vc-target-preview" class="muted" style="font-size:12px;margin:-2px 0 8px" hidden></div>' +
      '<label class="field" id="v2-vc-cache-field">本地缓存池（可选）' +
      '<select id="v2-vc-cache-pool" aria-describedby="v2-vc-err">' +
      '<option value="">不使用本地缓存</option></select></label>' +
      '<datalist id="v2-vc-volumes"></datalist>' +
      '<datalist id="v2-vc-secrets"></datalist>' +
      '<label class="field">容量（字节，0 = 不限）<input id="v2-vc-cap" inputmode="numeric" value="0" aria-describedby="v2-vc-err"></label>' +
      '<label class="field">额外配置（每行 key=value）<textarea id="v2-vc-extra" rows="4" ' +
      'placeholder="url=https://example.com/dav"></textarea></label>' +
      '<div class="modal-actions"><button type="button" class="btn" data-vc="cancel">取消</button>' +
      '<button type="button" class="btn btn-primary" data-vc="ok">创建</button></div></div>';
    document.body.appendChild(wrap);
    return wrap;
  }

  /**
   * labelFor 取字段标签：英文界面优先 `label_en`（服务端 schema 一并下发），缺省回落 `label`。
   * 服务端 schema 的中文 label 是数据，不经过词条翻译 ⇒ 没有 label_en 时英文界面会留中文。
   */
  function labelFor(f, lang) {
    if (!f) { return ''; }
    if (String(lang || '').toLowerCase().indexOf('en') === 0 && f.label_en) { return String(f.label_en); }
    return String(f.label || f.key || '');
  }

  /**
   * 字段提示（placeholder/title）：schema 只给 label+required，没有格式说明 —— 空输入框让新人
   * 无从下手（2026-12-15 空配置实测：secretdata 只显示「底层卷 *」「密钥引用 *」）。按 key 复用。
   */
  var FIELD_HINTS = {
    target: '卷名，或 卷名/新子目录（如 default/enc）',
    secret_url: '从下拉选择密钥，或填 secrets://default-secrets/【名称】',
    bduss: '百度网盘 BDUSS（与 BaiduPCS-Go 路径至少填一个）',
    baidu_root: '网盘根路径，如 /来自：本地电脑/sp（空 = /）',
    binary_path: 'BaiduPCS-Go 可执行文件路径（空 = PATH 查找）',
    local_root: '本地中间态目录（空 = 默认）',
    url: '远端地址，如 https://example.com/dav',
    root: '远端根目录（可空）',
    endpoint: 'S3 服务地址',
    bucket: '桶名',
    access_key: '访问密钥 ID',
    secret_key: '访问密钥 Secret',
    region: '区域（可空）'
  };

  /** fieldHint 返回字段提示（未知 key ⇒ 空串，不编造）。 */
  function fieldHint(key) { return FIELD_HINTS[key] || ''; }

  /** 后端的 schema 字段表（/api/backends 的 backends[]，按 type 命中；未知类型 ⇒ 空）。 */
  function fieldsForType(backends, type) {
    var list = Array.isArray(backends) ? backends : [];
    for (var i = 0; i < list.length; i++) {
      if (list[i] && list[i].type === type) { return Array.isArray(list[i].fields) ? list[i].fields : []; }
    }
    return [];
  }

  /**
   * 按 schema 收集 extra（纯函数，Node 可测）：
   * - 空值 ⇒ 非必填忽略；必填 ⇒ 记入 missing。
   * - bool ⇒ 布尔；number ⇒ 数值（非法保留原文交给服务端报错）；其它 ⇒ 字符串。
   * @param {Array} fields schema 字段
   * @param {function(string):string} read 取值回调
   * @returns {{extra: Object, missing: string[]}}
   */
  function collectSchemaExtra(fields, read) {
    var extra = {};
    var missing = [];
    (Array.isArray(fields) ? fields : []).forEach(function (f) {
      if (!f || !f.key) { return; }
      var raw = typeof read === 'function' ? read(f.key) : '';
      var v = (raw == null ? '' : String(raw)).trim();
      if (!v) {
        if (f.required) { missing.push(f.key); }
        return;
      }
      if (f.type === 'bool') { extra[f.key] = v === 'true'; }
      else if (f.type === 'number') { var n = Number(v); extra[f.key] = isFinite(n) ? n : v; }
      else { extra[f.key] = v; }
    });
    return { extra: extra, missing: missing };
  }

  /**
   * resolvePresetTarget 计算建卷预设目标的最终值：
   * 前缀形态（如 `default/`）随卷名补全为 `default/<名称>`；普通形态原样返回。
   */
  function resolvePresetTarget(target, name) {
    var t = String(target == null ? '' : target);
    if (!t) { return ''; }
    if (t.slice(-1) !== '/') { return t; }
    return t + String(name == null ? '' : name).trim();
  }

/** targetPreviewParts 解析 `<卷>/<子目录>` 目标（仅提示用；非法/空返回 null）。 */
function targetPreviewParts(target) {
  var t = String(target == null ? '' : target).trim();
  if (!t) { return null; }
  var i = t.indexOf('/');
  if (i <= 0 || i === t.length - 1) { return null; }
  var base = t.slice(0, i);
  var sub = t.slice(i + 1).replace(/^\/+|\/+$/g, '');
  if (!base || !sub) { return null; }
  return { base: base, sub: sub };
}

/** targetPreviewText 给出建卷目标语义预览（独立子目录、不会显示该卷既有文件）。 */
function targetPreviewText(target) {
  var p = targetPreviewParts(target);
  if (!p) { return ''; }
  return TPV('将在「{{vol}}」卷下新建子目录 {{path}}', { vol: p.base, path: p.sub }) + ' · ' +
    TPV('该子目录独立存储，不会显示该卷已有文件。', {});
}

/** secretRefVolumes 返回引用了默认 secrets 桶中某密钥的用户卷名（owner 视图内）。 */
function secretRefVolumes(volumes, name) {
  var target = 'secrets://default-secrets/' + String(name == null ? '' : name);
  var out = [];
  (volumes || []).forEach(function (v) {
    if (!v || !v.name || !v.extra || typeof v.extra.secret_url !== 'string') { return; }
    if (v.extra.secret_url.trim() === target) { out.push(v.name); }
  });
  return out;
}

  /** isCacheBindableType 报告该卷类型是否可绑定本地缓存池（本地卷/封装与密钥卷不装饰缓存）。 */
  function isCacheBindableType(type) {
    var t = String(type || '');
    if (!t) { return false; }
    return t !== 'local' && t !== 'secretdata' && t !== 'secrets' && t !== 'enclosure';
  }

  /**
   * withCachePoolExtra 把「本地缓存池」下拉写入嵌套 extra.cache.pool。
   * 高级 key=value 是扁平解析（`cache.pool=x` 不会成为嵌套对象），因此必须由这里合并；
   * 保留其它既有 extra.cache 字段（若高级配置以对象形式已有 cache）。
   */
  function withCachePoolExtra(extra, pool) {
    var out = {};
    Object.keys(extra || {}).forEach(function (k) { out[k] = extra[k]; });
    var name = String(pool || '').trim();
    if (!name) { return out; }
    var cache = (out.cache && typeof out.cache === 'object' && !Array.isArray(out.cache)) ? out.cache : {};
    var next = {};
    Object.keys(cache).forEach(function (k) { next[k] = cache[k]; });
    next.pool = name;
    out.cache = next;
    return out;
  }

  /** 解析 "key=value" 行（忽略空行/# 注释；全部按字符串提交，数字/布尔由服务端解析）。 */
  /**
   * parseCapacityInput 解析「容量（字节）」输入。
   *
   * 为什么必须显式校验（2026-12-07，人工使用体验）：此前是 `Number(raw) || 0` —— 用户想填 `1G`
   * （或其它非字节写法/带负数）时得到 **0 = 不限**：**配额本意被静默反转成无限**，用户还以为限住了；
   * 负数也被 `Math.max(0, …)` 静默吃掉。
   *
   * 规则：空串 ⇒ 0（不限，合法）；非负十进制整数 ⇒ 原值；其它（小数/单位/负数/非数字）⇒ 报错。
   *
   * @param {string} raw
   * @returns {{ok: boolean, value: number, error: string}}
   */
  function parseCapacityInput(raw) {
    var s = String(raw == null ? '' : raw).trim();
    if (!s) { return { ok: true, value: 0, error: '' }; }
    if (!/^[0-9]+$/.test(s)) {
      return { ok: false, value: 0, error: '容量必须是非负整数（单位：字节）；留空或 0 表示不限' };
    }
    var n = Number(s);
    if (!isFinite(n) || n > Number.MAX_SAFE_INTEGER) {
      return { ok: false, value: 0, error: '容量数值过大（超出可安全表示的整数范围）' };
    }
    return { ok: true, value: n, error: '' };
  }

  function parseKV(text) {
    var out = {};
    String(text || '').split(new RegExp('\r?\n')).forEach(function (line) {
      var t = line.trim();
      if (!t || t.charAt(0) === '#') { return; }
      var i = t.indexOf('=');
      if (i <= 0) { return; }
      out[t.slice(0, i).trim()] = t.slice(i + 1).trim();
    });
    return out;
  }

  function createUserVolume(opts) {
    var o = (opts && typeof opts === 'object') ? opts : {};
    // 静态兜底列表（含 v2 旧版写死的 4 种 + 服务端已注册的其余类型）；拿到 /api/backends 后
    // 以服务端为准**整体替换**（新卷型不需要改前端，与 v1 的 schema 驱动一致）。
    var types = ['webdav', 'baidupcs', 's3', 'sftp', 'ftp', 'secretdata', 'secrets'];
    var wrap = buildVolumeDialog(types);
    var langHandler = null;
    var close = function () {
      wrap.remove();
      document.removeEventListener('keydown', onEsc);
      if (typeof window !== 'undefined' && langHandler) { window.removeEventListener('v2:lang', langHandler); }
    };
    // Esc 关闭（动态创建的模态也要有；此前只有取消按钮）。
    var onEsc = function (e) { if (e.key === 'Escape') { e.preventDefault(); close(); } };
    document.addEventListener('keydown', onEsc);
    wrap.addEventListener('click', function (e) { if (e.target === wrap) { close(); } });
    wrap.querySelector('[data-vc=cancel]').addEventListener('click', close);
    var typeSel = wrap.querySelector('#v2-vc-type');
    if (typeSel && o.type && types.indexOf(o.type) >= 0) { typeSel.value = o.type; }
    var fieldsBox = wrap.querySelector('#v2-vc-fields');
    var schemas = null;
    // renderFields 按当前类型重建 schema 控件（失败/未加载 ⇒ 清空，保持高级 textarea 可用）。
    var renderFields = function () {
      if (!fieldsBox) { return; }
      fieldsBox.textContent = '';
      fieldsForType(schemas, typeSel ? typeSel.value : '').forEach(function (f) {
        if (!f || !f.key) { return; }
        var lab = document.createElement('label');
        lab.className = 'field';
        var langNow = (typeof window !== 'undefined' && window.v2i18n && window.v2i18n.lang) ? window.v2i18n.lang() : 'zh';
        var fLabel = labelFor(f, langNow);
        lab.textContent = fLabel + (f.required ? ' *' : '');
        var ctl;
        if (f.type === 'bool') {
          ctl = document.createElement('select');
          ctl.setAttribute('aria-label', fLabel);
          [{ v: '', t: '—' }, { v: 'true', t: 'true' }, { v: 'false', t: 'false' }].forEach(function (o) {
            var op = document.createElement('option');
            op.value = o.v; op.textContent = o.t; ctl.appendChild(op);
          });
        } else {
          ctl = document.createElement('input');
          ctl.setAttribute('aria-label', fLabel);
          ctl.autocomplete = 'off';
          if (f.type === 'number') { ctl.type = 'number'; }
          // volume-select：datalist 提供可选卷名（仍可手输 `卷名/子目录` 嵌套形态）。
          if (f.type === 'volume-select') { ctl.setAttribute('list', 'v2-vc-volumes'); }
        }
        ctl.id = 'v2-vc-f-' + f.key;
        // 动态控件必须有可访问名（placeholder 不算；form_labels 门禁）。
        ctl.setAttribute('aria-label', f.label || f.key);
        var hint = fieldHint(f.key);
        if (hint) { ctl.placeholder = hint; ctl.title = hint; }
        // secret_url：用已有密钥生成候选（`secrets://default-secrets/<名>`），免手写协议串。
        if (f.key === 'secret_url') { ctl.setAttribute('list', 'v2-vc-secrets'); }
        ctl.setAttribute('data-vc-key', f.key);
        ctl.setAttribute('data-vc-type', f.type || 'text');
        if (f.required) { ctl.setAttribute('data-vc-required', '1'); }
        ctl.setAttribute('aria-describedby', 'v2-vc-err');
        lab.appendChild(ctl);
        fieldsBox.appendChild(lab);
      });
    };
    // 先渲染当前（兜底）类型的字段（此时 schema 未到 ⇒ 空）；拉到 schema 后重渲染。
    // 最新请求胜出：对话框可反复打开，慢响应不得覆盖新对话框的 schema/卷候选。
    var backendsTok = latestToken('volumes:backends');
    var volsTok = latestToken('volumes:create:vols');
    api.json('GET', '/api/backends').then(function (r) {
      if (backendsTok.stale()) { return; }
      schemas = (r && r.backends) || [];
      var names = schemas.map(function (b) { return b && b.type; }).filter(Boolean);
      if (names.length && typeSel) {
        var keep = typeSel.value;
        while (typeSel.options.length) { typeSel.remove(0); }
        names.forEach(function (n) {
          var op = document.createElement('option'); op.value = n; op.textContent = n; typeSel.appendChild(op);
        });
        if (names.indexOf(keep) >= 0) { typeSel.value = keep; }
      }
      renderFields();
    }).catch(function () { if (!backendsTok.stale()) { renderFields(); } });
    var poolsTok = latestToken('volumes:create:pools');
    api.json('GET', '/api/cache/pools').then(function (r) {
      if (poolsTok.stale()) { return; }
      var sel = wrap.querySelector('#v2-vc-cache-pool');
      if (!sel) { return; }
      ((r && r.pools) || []).forEach(function (p) {
        if (!p || !p.name) { return; }
        var op = document.createElement('option');
        op.value = p.name; op.textContent = p.name; sel.appendChild(op);
      });
    }).catch(function () { /* 拿不到池列表仍可不选缓存池 */ });
    var secretsTok = latestToken('volumes:create:secrets');
    api.json('GET', '/api/secrets').then(function (r) {
      if (secretsTok.stale()) { return; }
      var dl = wrap.querySelector('#v2-vc-secrets');
      if (!dl) { return; }
      ((r && r.secrets) || []).forEach(function (name) {
        if (!name) { return; }
        var op = document.createElement('option');
        op.value = 'secrets://default-secrets/' + name;
        dl.appendChild(op);
      });
    }).catch(function () { /* 拿不到密钥列表不影响手输 */ });
    api.json('GET', '/api/volumes').then(function (r) {
      if (volsTok.stale()) { return; }
      var dl = wrap.querySelector('#v2-vc-volumes');
      if (!dl) { return; }
      ((r && r.volumes) || []).forEach(function (v) {
        if (!v || !v.name) { return; }
        var op = document.createElement('option'); op.value = v.name; dl.appendChild(op);
      });
    }).catch(function () { /* 拿不到卷列表不影响手输 */ });
    var syncCachePoolVisibility = function () {
      var f = wrap.querySelector('#v2-vc-cache-field');
      if (!f) { return; }
      var bindable = isCacheBindableType(typeSel ? typeSel.value : '');
      f.hidden = !bindable;
      if (!bindable) {
        var sel = wrap.querySelector('#v2-vc-cache-pool');
        if (sel) { sel.value = ''; }
      }
    };
    // 首次引导预设目标支持「前缀」形态（如 default/）：随卷名自动补全为 default/<名称>，
    // 用户手工修改目标后不再覆盖（targetAuto=false）。
    var targetAuto = !!(o.type && typeof o.target === 'string' && o.target.slice(-1) === '/');
    var presetTarget = function () {
      if (!o.type || !o.target || !typeSel || typeSel.value !== o.type || !fieldsBox) { return; }
      var targetCtl = fieldsBox.querySelector('[data-vc-key="target"]');
      if (!targetCtl) { return; }
      if (targetAuto) {
        var nameCtl = wrap.querySelector('#v2-vc-name');
        var nm = nameCtl ? String(nameCtl.value || '').trim() : '';
        targetCtl.value = resolvePresetTarget(o.target, nm);
        targetCtl.addEventListener('input', function () { targetAuto = false; });
      } else if (!targetCtl.value) {
        targetCtl.value = o.target;
      }
    };
    var syncTargetPreview = function () {
      var box = wrap.querySelector('#v2-vc-target-preview');
      if (!box) { return; }
      var tc = fieldsBox ? fieldsBox.querySelector('[data-vc-key="target"]') : null;
      var txt = tc ? targetPreviewText(tc.value) : '';
      box.textContent = txt;
      box.hidden = !txt;
    };
    var origRenderFields = renderFields;
    renderFields = function () {
      origRenderFields();
      syncCachePoolVisibility();
      presetTarget();
      syncTargetPreview();
      var tc = fieldsBox ? fieldsBox.querySelector('[data-vc-key="target"]') : null;
      if (tc) { tc.addEventListener('input', syncTargetPreview); }
    };
    var nameInputPreset = wrap.querySelector('#v2-vc-name');
    if (nameInputPreset && targetAuto) {
      nameInputPreset.addEventListener('input', function () {
        if (!targetAuto || !fieldsBox) { return; }
        var targetCtl = fieldsBox.querySelector('[data-vc-key="target"]');
        if (targetCtl) { targetCtl.value = resolvePresetTarget(o.target, nameInputPreset.value); syncTargetPreview(); }
      });
    }
    if (typeSel) { typeSel.addEventListener('change', renderFields); }
    // 语言切换时重渲染字段标签（label_en / 中文 label 切换）；close 时移除监听。
    langHandler = function () { renderFields(); };
    if (typeof window !== 'undefined' && window.addEventListener) { window.addEventListener('v2:lang', langHandler); }
    /** showErr 把错误写进框内并标注字段（空 msg ⇒ 清除）。 */
    var showErr = function (msg, field) {
      var box = wrap.querySelector('#v2-vc-err');
      if (box) { box.textContent = msg || ''; box.hidden = !msg; }
      Array.prototype.forEach.call(wrap.querySelectorAll('[aria-invalid]'), function (n) { n.removeAttribute('aria-invalid'); });
      if (msg && field) { var f = wrap.querySelector(field); if (f) { f.setAttribute('aria-invalid', 'true'); f.focus(); } }
    };
    var okBtn = wrap.querySelector('[data-vc=ok]');
    okBtn.addEventListener('click', function () {
      if (okBtn.disabled) { return; } // 防二次提交
      var name = (wrap.querySelector('#v2-vc-name').value || '').trim();
      var type = typeSel ? typeSel.value : '';
      // 容量必须显式校验：`Number(raw) || 0` 会把「1G / -5 / 12.5」静默变成 0 = **不限**。
      var capParsed = parseCapacityInput(wrap.querySelector('#v2-vc-cap').value);
      if (!name) { showErr('卷名称必填', '#v2-vc-name'); return; }
      if (!capParsed.ok) { showErr(capParsed.error, '#v2-vc-cap'); return; }
      // schema 必填字段先在前端拦一次（即时反馈 + 定位字段）；高级 key=value 仍可补/覆盖。
      var picked = collectSchemaExtra(fieldsForType(schemas, type), function (k) {
        var n = wrap.querySelector('[data-vc-key="' + k + '"]');
        return n ? n.value : '';
      });
      if (picked.missing.length) {
        showErr('请填写必填字段：' + picked.missing.join('、'), '[data-vc-key="' + picked.missing[0] + '"]');
        return;
      }
      var extra = {};
      Object.keys(picked.extra).forEach(function (k) { extra[k] = picked.extra[k]; });
      var kv = parseKV(wrap.querySelector('#v2-vc-extra').value);
      Object.keys(kv).forEach(function (k) { extra[k] = kv[k]; });
      var poolSel = wrap.querySelector('#v2-vc-cache-pool');
      if (isCacheBindableType(type)) {
        extra = withCachePoolExtra(extra, poolSel ? poolSel.value : '');
      }
      showErr('');
      var cap = capParsed.value;
      // **不要先关框**：关掉后用户看不到结果，很自然地再点「新建卷」→ 重复提交。
      // 现在按钮禁用 + 文案「创建中…」，失败**留在框里**（输入不丢，可改后重试）。
      okBtn.disabled = true;
      var label = okBtn.textContent;
      okBtn.textContent = '创建中…';
      var finishCreated = function () {
        close();
        if (window.v2toast) { window.v2toast('ok', '已创建卷 ' + name); }
        // 同上：让文件页立即刷新卷下拉（新建卷后马上上传是这个流程的必经一步）。
        document.dispatchEvent(new CustomEvent('v2:volumes'));
        load(); loadUser();
        if (typeof o.onCreated === 'function') { o.onCreated({ name: name, type: type }); }
      };
      api.json('POST', '/api/volumes/user?async=true', {
        body: new TextEncoder().encode(JSON.stringify({
          name: name, type: type, capacity: cap, extra: extra
        })),
        contentType: 'application/json'
      }).then(function (res) {
        if (res && res.running) {
          // 后台扫描中（卷尚未进入数据面）：关框 + 列表加临时「扫描中」行 + 轮询状态。
          close();
          pendingCreates.push({ name: name, type: type, capacity: cap });
          if (window.v2toast) {
            window.v2toast('ok', TPV('已开始后台创建卷 {{name}}（正在扫描，完成后自动刷新）', { name: name }));
          }
          loadUser();
          var R = (typeof window !== 'undefined') ? window.v2refresh : null;
          if (!R || !R.pollVolumeCreate) { return; }
          return R.pollVolumeCreate(name).then(function (st) {
            pendingCreates = pendingCreates.filter(function (p) { return p.name !== name; });
            if (st && st.error) {
              banner(errText({ message: st.error }, '创建卷'), 'warn', st.error);
              loadUser();
              return;
            }
            document.dispatchEvent(new CustomEvent('v2:volumes'));
            load(); loadUser();
            if (typeof o.onCreated === 'function') { o.onCreated({ name: name, type: type }); }
          }).catch(function (e) {
            pendingCreates = pendingCreates.filter(function (p) { return p.name !== name; });
            banner(errText(e, '创建卷'), 'warn', errTech(e));
            loadUser();
          });
        }
        if (res && res.error) {
          okBtn.disabled = false;
          okBtn.textContent = label;
          showErr(errText({ message: res.error }, '创建卷'));
          return;
        }
        // 兼容同步响应（旧服务端 / 测试 mock）：立即完成。
        finishCreated();
      }).catch(function (e) {
        okBtn.disabled = false;
        okBtn.textContent = label;
        showErr(errText(e, '创建卷'));
      });
    });
    var n = wrap.querySelector('#v2-vc-name');
    if (n) { n.focus(); }
  }

  var inited = false;

  function init() {
    if (inited) { load(); loadUser(); loadSecrets(); loadQuota(); return; }
    inited = true;
    var r = el('v2-vl-refresh');
    if (r) {
      r.addEventListener('click', inflightGuard(r, function () { return refresh(''); }, { label: '刷新中…' }));
    }
    var ur = el('v2-vl-user-refresh'); if (ur) { ur.addEventListener('click', loadUser); }
    var sr = el('v2-sec-refresh'); if (sr) { sr.addEventListener('click', loadSecrets); }
    var sc = el('v2-sec-create'); if (sc) { sc.addEventListener('click', function () { createSecret(); }); }
    var vc = el('v2-vl-create'); if (vc) { vc.addEventListener('click', function () { createUserVolume(); }); }
    var qr = el('v2-qt-refresh'); if (qr) { qr.addEventListener('click', loadQuota); }
    // 卷详情抽屉的关闭按钮/遮罩/Esc 绑定在 volume-drawer.js 的 init 里。**必须真的调用**——
    // 此前只声明未接线，抽屉打开后 ✕/遮罩/Esc 全无反应（审查 Important），只能刷新页面。
    if (window.v2volumeDrawer && window.v2volumeDrawer.init) { window.v2volumeDrawer.init(); }
    if (el('v2-vl-body')) { load(); loadUser(); loadSecrets(); loadQuota(); }
  }

  if (typeof window !== 'undefined') { window.v2volumes = { init: init, load: load, stateLabel: stateLabel, loadUser: loadUser, loadQuota: loadQuota, openDetail: openDetail, openCreateSecret: createSecret, openCreateVolume: createUserVolume, normalizeVolumes: normalizeVolumes, normalizeUserVolumes: normalizeUserVolumes }; }
  if (typeof module !== 'undefined' && module.exports) {
    module.exports = { normalizeVolumes: normalizeVolumes, normalizeUserVolumes: normalizeUserVolumes, mergePendingVolumes: mergePendingVolumes, scheduleScanningPoll: scheduleScanningPoll, nextScanPollDelay: nextScanPollDelay, normalizeSecrets: normalizeSecrets, parseKV: parseKV, parseCapacityInput: parseCapacityInput, fieldsForType: fieldsForType, collectSchemaExtra: collectSchemaExtra, stateLabel: stateLabel, fieldHint: fieldHint, labelFor: labelFor, isCacheBindableType: isCacheBindableType, withCachePoolExtra: withCachePoolExtra, resolvePresetTarget: resolvePresetTarget, targetPreviewParts: targetPreviewParts, targetPreviewText: targetPreviewText, secretRefVolumes: secretRefVolumes };
  }
})();

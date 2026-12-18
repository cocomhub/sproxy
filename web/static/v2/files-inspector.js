// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// v2 文件检查器（P1c）：概览 / Meta / 版本 / 分享。只读优先，分享可创建。
'use strict';

(function () {
  /**
   * 回填判据与编辑态跟踪：**唯一实现**在 v2/dirty-guard.js（三处消费方同一判据）。
   * 未加载时退化为「只判空」的保守实现（不阻塞功能）。
   */
  function prefillAllowed(isDirty, opts) {
    var d = (typeof window !== 'undefined') ? window.v2dirty : null;
    if (!d) { return !(opts && opts.value); }
    return d.allowPrefill(isDirty, opts);
  }

  var metaEdits = (typeof window !== 'undefined' && window.v2dirty)
    ? window.v2dirty.track()
    : { mark: function () {}, reset: function () {}, dirty: function () { return false; } };

  if (typeof document === 'undefined') {
    // node 单测入口：导出不依赖 DOM 的纯函数（function 声明提升，故此处可用）。
    if (typeof module !== 'undefined' && module.exports) {
      module.exports = { prefillAllowed: prefillAllowed };
    }
    return;
  }

  // 错误文案/技术原文：**唯一实现**在 v2/error-text.js（window.v2err）。
  // 此处只做别名，禁止再复制一份实现（历史上曾 16 份重复，改判据需改 16 处）。
  var errText = (typeof window !== 'undefined' && window.v2err) ? window.v2err.text : function (e, op) {
    return (op ? op + '失败：' : '操作失败：') + ((e && e.message) || e || '');
  };
  var errTech = (typeof window !== 'undefined' && window.v2err) ? window.v2err.tech : function (e) { return (e && e.message) || ''; };

  var api = window.v2api, f = window.v2files;
  if (!api || !f) { return; }

  var state = { name: '', file: null, tab: 'info', loaded: {}, metaPrefilled: false, releaseTrap: null };

  // 「最新请求胜出」统一走 `v2/latest.js`（唯一实现）。
  //
  // 曾在这里自己写了一份代际计数器（gen/nextGen/isCurrent）—— 那是**重复实现**：
  // `latest.js` 早就有同语义的 `track(通道)`（含单测），且它把「按通道隔离」的坑
  // 写进了注释（传输页并发三个请求，全局计数会把先发的打成 stale）。
  // 现在按逻辑通道取令牌：files-inspector:meta / :ver / :share。
  var LATEST = (typeof window !== 'undefined' && window.v2latest) ? window.v2latest : null;

  /** 取通道令牌；`v2latest` 未装配时退化为「总是 current」（不阻塞功能）。 */
  function latestToken(channel) {
    return LATEST ? LATEST.track('files-inspector:' + channel) : { stale: function () { return false; } };
  }
  /**
   * 错误文案唯一入口（`v2/error-text.js`）：用户语言 + 技术原文，避免各视图自行拼
   * `'XX失败：' + e.message`（那会把服务端面向开发者的英文原文直接显示给用户）。
   * 未加载时降级为原文拼接（不静默吞错）。
   */



  // inflightGuard：唯一实现 `v2/inflight.js`；缺库容错统一在 `v2/dom.js`（本文件不再各写一份）。
  var inflightGuard = (typeof window !== 'undefined' && window.v2dom) ? window.v2dom.inflightGuard
    : (typeof require === 'function' ? require('./dom.js').inflightGuard : function (btn, fn) { return fn(); });

  /** DOM 小工具：唯一实现在 v2/dom.js（`el` 在 22 个视图里各写过一份）。 */
  var el = (typeof window !== 'undefined' && window.v2dom) ? window.v2dom.el : function (id) { return document.getElementById(id); };
  var enc = (typeof window !== 'undefined' && window.v2dom) ? window.v2dom.enc : function (x) { return encodeURIComponent(String(x == null ? '' : x)); };
  function view() { return window.v2filesView; }
  function relPath() {
    var sub = view() ? view().subdir() : '';
    var search = !!(view() && view().search && view().search());
    return f.resolveRel(sub, state.name, search);
  }

  var TAB_KEYS = ['info', 'meta', 'ver', 'share'];

  /**
   * showTab 切换页签。
   *
   * `focusTab`（2026-12-10）：页签是 ARIA tablist ⇒ **只有当前页签 tabindex=0**（roving tabindex），
   * 方向键切换时必须把焦点一起搬过去 —— 否则焦点留在旧页签上，读屏读到的仍是旧状态。
   */
  function showTab(tab, focusTab, quiet) {
    state.tab = tab;
    Array.prototype.forEach.call(document.querySelectorAll('[data-drtab]'), function (b) {
      var on = b.getAttribute('data-drtab') === tab;
      b.setAttribute('aria-selected', String(on));
      b.setAttribute('tabindex', on ? '0' : '-1');
      if (on && focusTab) { b.focus(); }
    });
    Array.prototype.forEach.call(document.querySelectorAll('[data-drpane]'), function (p) {
      p.hidden = p.getAttribute('data-drpane') !== tab;
    });
    if (tab === 'meta' && !state.loaded.meta) { loadMeta(); }
    if (tab === 'ver' && !state.loaded.ver) { loadVersions(); }
    if (tab === 'share' && !state.loaded.share) { loadShares(); }
    // 页签切换同样是整块替换：`aria-selected` 变了、面板内容换了，但不播报时
    // 键盘用户按 ←/→ 只能靠视觉发现（实测 2026-12-12 无播报）。
    var tabBtn = document.querySelector('[data-drtab="' + tab + '"]');
    var tabLabel = tabBtn ? (tabBtn.textContent || '').replace(/\s+/g, ' ').trim() : tab;
    if (!quiet) { announcePane('已切换到 {{tab}}', { tab: tabLabel }); }
  }

  function kv(dl, rows) {
    dl.textContent = '';
    rows.forEach(function (r) {
      var dt = document.createElement('dt');
      dt.textContent = r[0];
      var dd = document.createElement('dd');
      dd.textContent = r[1] == null || r[1] === '' ? '—' : String(r[1]);
      if (r[2]) { dd.className = r[2]; }
      dl.appendChild(dt);
      dl.appendChild(dd);
    });
  }

  function renderInfo() {
    var file = state.file || {};
    kv(el('v2-dr-info'), [
      ['路径', relPath(), 'mono'],
      ['类型', file.isDir ? '目录' : '文件'],
      ['卷', file.volume || '—'],
      ['大小', file.isDir ? '—' : f.formatSize(file.size), 'num'],
      ['修改时间', f.formatTime(file.modTime), 'num'],
      ['校验', file.checksum || '—', 'mono']
    ]);
  }

  /** 检查器内的状态条：渲染实现统一在 v2/banner.js（kind=error 视同 warn）。 */
  /**
   * @param {string} id 横幅容器
   * @param {string} kind 'error' | 'warn' | 'ok'
   * @param {string} text 用户语言文案
   * @param {string} [tech] 技术原文（挂 title）
   * @param {HTMLElement} [field] 关联的输入（错误时设 aria-invalid + aria-describedby）
   */
  function setPane(id, kind, text, tech, field) {
    // 唯一实现 `v2/banner.js`（`bind` 固定目标；`fieldId` 让错误可被读屏关联到输入）。
    if (!window.v2banner) { return; }
    if (!bannerTo[id]) { bannerTo[id] = window.v2banner.bind(id); }
    bannerTo[id](text, kind === 'error' ? 'warn' : kind, tech, { fieldId: field || null });
  }
  // bannerTo 缓存「同一 pane 的写入函数」，避免每次重建闭包。
  var bannerTo = Object.create(null);

  /** fmt：时间/大小格式化唯一实现（`web/static/shared/format.js`）。 */
  var fmt = (typeof window !== 'undefined' && window.sharedFormat) ? window.sharedFormat : null;

  /** announcePane 播报（整句模板 + 命名占位符；v2i18n/v2dom 未就绪时静默跳过）。 */
  function announcePane(tpl, params) {
    var dom = (typeof window !== 'undefined') ? window.v2dom : null;
    if (!dom || !dom.announce) { return; }
    var I = (typeof window !== 'undefined') ? window.v2i18n : null;
    dom.announce((I && I.tp) ? I.tp(tpl, params) : tpl);
  }

  function clearPane(id) {
    var box = el(id);
    if (box) { box.hidden = true; box.textContent = ''; }
  }

  /**
   * syncMetaSave 让「保存」按钮反映**有没有改动**。
   *
   * 缺陷（2026-12-12 实测）：按钮恒可点。对**没有 extra 的文件**，Meta 编辑器初始就是空的，
   * 直接点「保存」得到的是「extra 不能为空」—— 用户什么都没动，却被当成「把内容清空了」。
   * 现在：未改动 ⇒ 禁用（`title` 说明原因，禁用态自解释）；改动后清空才由校验报「不能为空」。
   */
  function syncMetaSave() {
    var save = el('v2-meta-save');
    if (!save) { return; }
    var dirty = metaEdits.dirty();
    save.disabled = !dirty;
    if (dirty) {
      save.removeAttribute('title');
    } else {
      save.setAttribute('title', '没有需要保存的修改');
    }
  }

  /** 保存 extra：mode merge/replace/delete；删除模式只取键名。 */
  function saveMeta() {
    var editor = el('v2-meta-edit');
    var modeSel = el('v2-meta-mode');
    var mode = modeSel ? modeSel.value : 'merge';
    var text = (editor && editor.value || '').trim();
    if (!text) { setPane('v2-meta-state', 'error', 'extra 不能为空', '', editor); return; }
    var parsed;
    try {
      parsed = JSON.parse(text);
    } catch (e) {
      // `editor` 元素是可选获取的（见上方 var editor）⇒ 错误可被读屏关联到该输入。
      setPane('v2-meta-state', 'error', 'JSON 非法：' + e.message, '', editor);
      return;
    }
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
      setPane('v2-meta-state', 'error', 'extra 必须是 JSON 对象', '', editor);
      return;
    }
    var payload = { extra: parsed };
    if (mode === 'delete') {
      var keys = {};
      Object.keys(parsed).forEach(function (k) { keys[k] = null; });
      payload.extra = keys;
    }
    if (mode !== 'merge') { payload.mode = mode; }
    clearPane('v2-meta-state');
    api.json('PUT', '/api/files/meta?filename=' + enc(relPath()), {
      body: new TextEncoder().encode(JSON.stringify(payload)),
      contentType: 'application/json'
    }).then(function () {
      if (window.v2toast) { window.v2toast('ok', 'meta 已保存（' + mode + '）'); }
      state.loaded.meta = false;
      metaEdits.reset();
      state.metaPrefilled = false;
      var ed = el('v2-meta-edit'); if (ed) { ed.value = ''; }
      syncMetaSave();
      loadMeta();
    }).catch(function (e) { setPane('v2-meta-state', 'error', errText(e, '保存'), errTech(e), editor); });
  }

  function loadMeta() {
    state.loaded.meta = true;
    var tok = latestToken('meta');
    var pre = el('v2-meta-json');
    pre.textContent = '加载中…';
    clearPane('v2-meta-state');
    api.json('GET', '/api/files/meta?filename=' + enc(relPath()))
      .then(function (body) {
        if (tok.stale()) { return; }   // 同通道有更新的请求 ⇒ 丢弃这次结果
        var extra = body && body.extra ? body.extra : body;
        pre.textContent = JSON.stringify(extra, null, 2);
        var editor = el('v2-meta-edit');
        // **迟到响应不得改写用户正在编辑的内容**（2026-12-04）：此前判据只有
        // `!editor.value` —— 用户清空重输的瞬间、或测试 Fill 与迟到渲染交错时，会把默认
        // `{}` 写进半输入态（CI 实测 `JSON 非法：Unexpected non-whitespace character after
        // JSON at position 2`，即 `{}` 与已输入文本拼接）。判据补上「用户没动过」。
        if (prefillAllowed(metaEdits.dirty(), {
          value: editor && editor.value, prefilled: state.metaPrefilled
        })) {
          state.metaPrefilled = true;
          try { editor.value = JSON.stringify(extra || {}, null, 2); } catch (e) { editor.value = '{}'; }
        }
        syncMetaSave();   // 回填/失败后都要重算「保存」是否可用（基线 = 编辑器当前内容）
      })
      .catch(function (err) {
        if (tok.stale()) { return; }
        pre.textContent = '—';
        setPane('v2-meta-state', 'error', errText(err, 'Meta 加载'), errTech(err));
        syncMetaSave();
      });
  }

  // versionsNotice 是纯函数：服务端标注 truncated 时给出提示（否则空串）。
  // 文案不带数字（v2 i18n 整串查表；具体条数由列表本身呈现）。
  function versionsNotice(body) {
    return body && body.truncated === true ? '仅显示最近一批历史版本（更早的未列出）' : '';
  }

  function loadVersions() {
    state.loaded.ver = true;
    var tok = latestToken('ver');
    var box = el('v2-ver-list');
    box.textContent = '加载中…';
    api.json('GET', '/api/versions?filename=' + enc(relPath()))
      .then(function (body) {
        if (tok.stale()) { return; }
        var list = (body && (body.versions || body.items)) || [];
        box.textContent = '';
        if (!list.length) { box.textContent = '暂无历史版本（需服务端开启 versioning）。'; box.className = 'muted'; return; }
        box.className = '';
        // **结果是否完整**（读面契约）：列表被 `limit` 截断时明确提示还有更早的版本，
        // 否则用户会以为「历史只有这些」，从而不敢删旧版本 / 找不到要回滚的那一版。
        var notice = versionsNotice(body);
        if (notice) {
          var tip = document.createElement('div');
          tip.className = 'muted';
          tip.setAttribute('data-v2', 'ver-truncated');
          tip.textContent = notice;
          box.appendChild(tip);
        }
        list.forEach(function (v) {
          var id = v.version_id || v.id || v.version;
          var row = document.createElement('div');
          row.className = 'ver-row';
          var meta = document.createElement('div');
          meta.className = 'mono';
          meta.textContent = 'v' + id + ' · ' + f.formatTime(v.mod_time || v.created_at) + ' · ' + f.formatSize(v.size);
          var acts = document.createElement('div');
          var restore = document.createElement('button');
          restore.className = 'btn btn-sm';
          restore.type = 'button';
          restore.textContent = '恢复';
          restore.setAttribute('aria-label', '恢复版本 v' + id);
          restore.addEventListener('click', inflightGuard(restore, function () {
            return api.json('POST', '/api/versions/restore?filename=' + enc(relPath()) + '&version_id=' + enc(id), {})
              .then(function () { if (window.v2toast) { window.v2toast('ok', '已恢复 v' + id); } state.loaded.ver = false; loadVersions(); })
              .catch(function (e) { if (window.v2toast) { window.v2toast('bad', errText(e, '恢复'), errTech(e)); } });
          }));
          var del = document.createElement('button');
          del.className = 'btn btn-sm btn-ghost';
          del.type = 'button';
          del.textContent = '删除';
          del.setAttribute('aria-label', '删除版本 v' + id);
          del.addEventListener('click', inflightGuard(del, function () {
            // **破坏性动作必须显式确认**（版本历史删除不可恢复）。
            // 此前这里直接发请求：同类的「撤销分享」在分享控制台有确认，在检查器里却没有 ——
            // 同类动作两套行为，用户很容易在检查器里误删版本。
            var go = function () {
              return api.json('DELETE', '/api/versions?filename=' + enc(relPath()) + '&version_id=' + enc(id))
                .then(function () { if (window.v2toast) { window.v2toast('ok', '已删除 v' + id); } state.loaded.ver = false; loadVersions(); })
                .catch(function (e) { if (window.v2toast) { window.v2toast('bad', errText(e, '删除'), errTech(e)); } });
            };
            if (!window.v2confirm) { return go(); }
            // 返回 Promise：按钮在**对话框打开期间到请求结束**一直禁用（防连点重复删）。
            return window.v2confirm({
              title: '删除该版本？',
              message: 'v' + id + ' 的历史副本将被永久删除，当前文件不受影响。',
              okText: '删除', danger: true
            }, function () { return go(); });
          }));
          acts.appendChild(restore);
          acts.appendChild(del);
          row.appendChild(meta);
          row.appendChild(acts);
          box.appendChild(row);
        });
      })
      .catch(function (err) {
        if (tok.stale()) { return; }
        box.textContent = errText(err, '版本加载');
        box.title = errTech(err);
        box.className = 'muted';
      });
  }

  function loadShares() {
    state.loaded.share = true;
    var tok = latestToken('share');
    var box = el('v2-share-list');
    box.textContent = '加载中…';
    api.json('GET', '/api/shares')
      .then(function (body) {
        if (tok.stale()) { return; }
        var list = (body && (body.shares || body.items)) || [];
        var mine = list.filter(function (s) { return s && s.filename === relPath(); });
        box.textContent = '';
        if (!mine.length) { box.textContent = '暂无分享链接。'; box.className = 'muted'; return; }
        box.className = '';
        mine.forEach(function (s) {
          var row = document.createElement('div');
          row.className = 'ver-row';
          var link = location.origin + '/s/' + (s.token || s.id || '');
          var a = document.createElement('a');
          a.href = link; a.textContent = link; a.className = 'mono';
          var meta = document.createElement('div');
          meta.className = 'muted';
          meta.style.fontSize = '11.5px';
          var dl = (s.downloads || 0) + (s.max_downloads > 0 ? '/' + s.max_downloads : '');
          // 没有过期时间 = **永久有效**。此前的 `'—'` 与「未知」无法区分（用户以为链接信息缺失）。
          var exp = s.expire_at || s.expires_at;
          // 服务端给的是 RFC3339；直接显示对用户是「2026-12-19T21:28:55+08:00」这种机器格式，
          // 与列表/审计里的时间口径也不一致 ⇒ 走 `formatTime`（当年只显示 MM-DD HH:mm）。
          var expText = '永久';
          if (exp) {
            var expMs = Date.parse(exp);
            expText = (fmt && !isNaN(expMs)) ? fmt.formatTime(expMs) : String(exp);
          }
          meta.textContent = '有效期 ' + (expText || '永久') + ' · 下载 ' + dl +
            (s.one_time ? ' · 一次性' : '') + (s.expired ? ' · 已失效' : '');
          var copy = document.createElement('button');
          copy.className = 'btn btn-sm btn-ghost';
          copy.type = 'button';
          copy.textContent = '复制';
          copy.addEventListener('click', function () {
            // 复制唯一实现（v2/copy.js）：含「不支持 / 被拒」分支；
            // 此前这里在失败时只把链接原文 toast 出来，用户不知道能做什么。
            if (window.v2copy) { window.v2copy.text(link, { okMsg: '链接已复制' }); return; }
            if (window.v2toast) { window.v2toast('warn', link); }
          });
          var revoke = document.createElement('button');
          revoke.className = 'btn btn-sm btn-ghost';
          revoke.type = 'button';
          revoke.textContent = '撤销';
          revoke.addEventListener('click', inflightGuard(revoke, function () {
            // 与分享控制台 `revoke()` 同一语义：撤销即链接立即失效，必须显式确认。
            var go = function () {
              return api.json('DELETE', '/api/shares/' + enc(s.token || s.id))
                .then(function () { if (window.v2toast) { window.v2toast('ok', '已撤销分享'); } state.loaded.share = false; loadShares(); })
                .catch(function (e) { if (window.v2toast) { window.v2toast('bad', errText(e, '撤销'), errTech(e)); } });
            };
            if (!window.v2confirm) { return go(); }
            return window.v2confirm({
              title: '撤销分享？',
              message: '该分享链接将立即失效，已拿到链接的人无法再访问。',
              okText: '撤销', danger: true
            }, function () { return go(); });
          }));
          if (s.readonly) {
            var ro = document.createElement('span');
            ro.className = 'pill pill-mute';
            ro.textContent = '只读';
            meta.appendChild(document.createTextNode(' '));
            meta.appendChild(ro);
          }
          row.setAttribute('data-share-token', String(s.token || s.id || ''));
          if (s.watermark) {
            var wm = document.createElement('span');
            wm.className = 'pill pill-info';
            wm.textContent = '水印';
            meta.appendChild(document.createTextNode(' '));
            meta.appendChild(wm);
          }
          row.appendChild(a);
          row.appendChild(meta);
          row.appendChild(copy);
          row.appendChild(revoke);
          box.appendChild(row);
        });
        // 创建成功后的键盘闭环：把焦点送到**新链接的「复制」按钮**（此前焦点仍留在「创建分享」上，
        // 键盘用户要 Tab 过整段表单+列表才能复制刚创建的链接）。
        if (state.newShareToken) {
          var tk = String(state.newShareToken);
          state.newShareToken = null;
          // token 由服务端生成（十六进制），直接拼进属性选择器即可；仍做一次白名单校验，
          // 万一将来格式变化就跳过聚焦（不抛错、不影响列表渲染）。
          var rowEl = /^[A-Za-z0-9_-]+$/.test(tk)
            ? box.querySelector('[data-share-token="' + tk + '"]')
            : null;
          var copyBtn = rowEl ? rowEl.querySelector('button') : null;
          if (copyBtn) { copyBtn.focus(); }
        }
      })
      .catch(function (err) {
        box.textContent = errText(err, '分享列表加载');
        box.title = errTech(err);
        box.className = 'muted';
      });
  }

  /**
   * parseShareMax 解析「下载上限」输入（0 = 不限）。
   *
   * 为什么（2026-12-07，人工使用体验）：此前 `Number(raw) || 0` —— 填 `abc` / `-1` / `1e3` 都得到
   * **0 = 不限下载次数**：用户以为限了 N 次，实际是无限（分享出去后无法收回下载次数）。
   * 空串是**显式选择不限**（表单默认 `0`），仍然合法。
   *
   * @param {string} raw
   * @returns {{ok: boolean, value: number, error: string}}
   */
  function parseShareMax(raw) {
    var s = String(raw == null ? '' : raw).trim();
    if (!s) { return { ok: true, value: 0, error: '' }; }
    if (!/^[0-9]+$/.test(s)) {
      return { ok: false, value: 0, error: '下载上限只能是整数（0 表示不限次数）' };
    }
    var n = Number(s);
    if (!Number.isSafeInteger(n)) { return { ok: false, value: 0, error: '下载上限数值过大' }; }
    return { ok: true, value: n, error: '' };
  }

  function createShare() {
    var ttlDays = Number(el('v2-share-ttl').value) || 0;
    // 下载上限必须显式校验：`Number(raw) || 0` 会把「abc / -1 / 1e3」静默变成 0 = **不限次数**。
    var maxParsed = parseShareMax((el('v2-share-max') || {}).value);
    var out0 = el('v2-share-result');
    if (!maxParsed.ok) {
      if (out0) { out0.textContent = maxParsed.error; }
      if (window.v2toast) { window.v2toast('warn', maxParsed.error); }
      return Promise.resolve();
    }
    var maxDl = maxParsed.value;
    var one = el('v2-share-one').checked;
    var pw = ((el('v2-share-password') || {}).value || '').trim();
    var body = { filename: relPath() };
    // **口径修正**：服务端接受「纯数字 = 天数」，但显式传 Go duration 更无歧义（旧实现只认 duration，
    // 传数字会被当成解析失败——现在两边都支持，这里仍用显式单位）。
    if (ttlDays) { body.ttl = ttlDays + 'd'; }
    if (maxDl) { body.max_downloads = maxDl; }
    if (one) { body.one_time = true; }
    if (pw) { body.password = pw; }
    var wm = ((el('v2-share-watermark') || {}).value || '').trim();
    if (wm) { body.watermark = wm; }
    return api.json('POST', '/api/shares', {
      body: new TextEncoder().encode(JSON.stringify(body)),
      contentType: 'application/json'
    }).then(function (resp) {
      var token = (resp && (resp.token || (resp.share && resp.share.token))) || '';
      var out = el('v2-share-result');
      if (!token) { out.textContent = '已创建，但响应中没有 token'; return; }
      // 不再往 `#v2-share-result` 里塞同一条链接：`loadShares()` 渲染的列表项**就是**这条链接，
      // 而且带「复制 / 撤销」。此前创建后同一 URL 在面板里出现两遍，其中没有按钮的那一遍
      // 反而更显眼（用户只能手动选文本）。
      out.textContent = '';
      state.newShareToken = token;
      if (window.v2toast) { window.v2toast('ok', '已创建分享'); }
      announcePane('已创建分享，链接已加入下方列表');
      state.loaded.share = false;
      loadShares();
    }).catch(function (e) {
      if (window.v2toast) { window.v2toast('bad', errText(e, '创建分享'), errTech(e)); }
    });
  }

  function open(name) {
    state.name = name;
    state.file = view() ? view().file(name) : null;
    state.loaded = {};
    // 切换文件：清空 meta 编辑框，防止把上一个文件的 extra 写进新文件。
    var ed = el('v2-meta-edit');
    if (ed) { ed.value = ''; }
    metaEdits.reset(); // 换文件 = 换编辑目标，上一份的「已改动」不得继承
    syncMetaSave();
    state.metaPrefilled = false;
    var drawer = el('v2-drawer');
    if (!drawer) { return; }
    // 标题栏超长名字走 ellipsis ⇒ 必须同时给 title，否则用户无法知道完整文件名
    // （实测：100 字符文件名被裁到 353px，且没有任何查看全名的途径）。
    var titleEl = el('v2-dr-title');
    titleEl.textContent = name;
    titleEl.title = name;
    titleEl.setAttribute('data-i18n-skip', ''); // 文件名是数据
    renderInfo();
    showTab('info', false, true);   // 打开时只播「详情已打开」，不重复播页签名
    clearPane('v2-meta-state');
    drawer.classList.add('show');
    // 关闭态带 `inert`（见 index.html）：**先解除**，否则下面的 trap/focus 全被忽略。
    // 为什么需要（2026-12-11 实测）：`aria-hidden` 只影响读屏，**不移出 Tab 序列** ——
    // 抽屉关着时按 Tab 仍会走进屏幕右侧（x≈1797）的不可见按钮，焦点「消失」。
    drawer.removeAttribute('inert');
    drawer.setAttribute('aria-hidden', 'false');
    // `aria-modal` 只在**打开时**声明：静态写在 HTML 上会让 focus-trap 的 auto()
    // 在页面加载时就把抽屉当可见模态（离屏仍有布局盒）并锁住 body 滚动 —— 实测导致
    // 「关闭模态后滚动没解锁 / body 初始 overflow 变成 hidden」。
    drawer.setAttribute('aria-modal', 'true');
    el('v2-dr-backdrop').hidden = false;
    // 抽屉视觉上是模态（遮罩挡住背景），但此前**没有焦点陷阱也没有焦点归还**：
    //   · 打开后焦点仍留在背后的行按钮上，Tab 会走到遮罩后面的页面（WCAG 2.4.3）；
    //   · 关闭后焦点落回 <body>（键盘/读屏用户失去位置）。
    // trap() 同时解决两件事：Tab 在抽屉内循环 + release 时把焦点还给触发者；并锁背景滚动。
    if (window.v2focusTrap && window.v2focusTrap.trap) {
      if (state.releaseTrap) { state.releaseTrap(); }
      state.releaseTrap = window.v2focusTrap.trap(drawer);
      var firstClose = el('v2-dr-close');
      if (firstClose) { firstClose.focus(); }
    }
    document.body.classList.add('dr-open');
    // 「整块内容替换」必须播报：抽屉打开时焦点被移到关闭按钮，但读屏只说「关闭 按钮」，
    // 用户并不知道打开了**哪个文件**的详情（实测 2026-12-12 无任何播报）。
    announcePane('文件详情已打开：{{name}}', { name: name });
  }

  /**
   * close 关闭检查器抽屉（`force=true` 跳过未保存检查）。
   *
   * 为什么需要检查（2026-12-07，人工使用体验）：Meta 编辑框是**内存态**，用户改完没点保存就按 Esc /
   * 点遮罩 / 点关闭 ⇒ 修改**静默丢失**（`metaEdits` 此前只用来防止异步回填覆盖输入，
   * 没有用于「离开前提示」）。
   */
  function close(force) {
    var drawer = el('v2-drawer');
    if (!drawer) { return; }
    if (!force && metaEdits.dirty() && window.v2confirm) {
      // danger ⇒ 默认焦点在「取消」（#1947），误按回车不会丢修改。
      window.v2confirm({
        title: '放弃未保存的 Meta 修改？',
        message: 'Meta 编辑器里有未保存的修改，关闭抽屉会丢失这些改动。',
        okText: '放弃修改', danger: true
      }, function () {
        metaEdits.reset();
        close(true);
      });
      return;
    }
    metaEdits.reset();
    syncMetaSave();
    if (state.releaseTrap) { state.releaseTrap(); state.releaseTrap = null; }
    drawer.classList.remove('show');
    drawer.setAttribute('aria-hidden', 'true');
    drawer.removeAttribute('aria-modal');
    // 顺序要紧：先 release（焦点已还给触发者）再 inert；反过来会把焦点丢到 body。
    drawer.setAttribute('inert', '');
    el('v2-dr-backdrop').hidden = true;
    document.body.classList.remove('dr-open');
  }

  function init() {
    var tabs = Array.prototype.slice.call(document.querySelectorAll('[data-drtab]'));
    tabs.forEach(function (b) {
      b.addEventListener('click', function () { showTab(b.getAttribute('data-drtab')); });
    });
    // 页签键盘：←/→ 循环切换、Home/End 跳到首/末（ARIA APG tabs 约定）。
    var list = document.querySelector('.dr-tabs');
    if (list) {
      list.addEventListener('keydown', function (ev) {
        var i = TAB_KEYS.indexOf(state.tab);
        var next = -1;
        if (ev.key === 'ArrowRight') { next = (i + 1) % TAB_KEYS.length; }
        else if (ev.key === 'ArrowLeft') { next = (i - 1 + TAB_KEYS.length) % TAB_KEYS.length; }
        else if (ev.key === 'Home') { next = 0; }
        else if (ev.key === 'End') { next = TAB_KEYS.length - 1; }
        if (next < 0) { return; }
        ev.preventDefault();
        showTab(TAB_KEYS[next], true);
      });
    }
    el('v2-dr-close').addEventListener('click', close);
    el('v2-dr-backdrop').addEventListener('click', close);
    el('v2-meta-reload').addEventListener('click', function () {
      // 显式重新加载 = 用户要最新值 ⇒ 允许再预填一次。
      state.loaded.meta = false;
      state.metaPrefilled = false;
      loadMeta();
    });
    var save = el('v2-meta-save');
    if (save) { save.addEventListener('click', saveMeta); }
    // 用户一动手就置 dirty：此后任何迟到的 loadMeta 都不得覆盖输入（见 v2dirty.allowPrefill）。
    var metaEd = el('v2-meta-edit');
    if (metaEd) {
      metaEd.addEventListener('input', function () { metaEdits.mark(); syncMetaSave(); });
    }
    syncMetaSave();   // 初始态：没有改动 ⇒ 保存禁用（此前对空文件点保存会报「extra 不能为空」）
    // 「创建分享」= **创建实体 + 真实副作用**（每次点击生成一条可访问链接）：连点会建出多条分享，
    // 用户只能逐条撤销。按钮在途期间禁用并显示「创建中…」。
    el('v2-share-create').addEventListener('click',
      inflightGuard(el('v2-share-create'), createShare, { label: '创建中…' }));
    document.addEventListener('keydown', function (e) {
      if (e.key !== 'Escape' || e.defaultPrevented) { return; }
      // 确认框开着时把 Esc 让给它（它随后自行 preventDefault + close）。
      if (window.v2confirm && window.v2confirm.isOpen && window.v2confirm.isOpen()) { return; }
      close();
    });
  }

  /**
   * 离开文件视图时关闭详情抽屉（2026-12-13 浏览器实测）。
   *
   * 缺陷：在文件页打开「详情」后点左栏切到回收站/控制台 —— 抽屉**仍然开着**（遮罩+面板
   * 盖在新页面上），焦点还被放到它的关闭按钮上；用户看到的是上一个路由的文件详情。
   *
   * 取舍：导航是用户的显式动作 ⇒ 直接关闭（不弹「放弃未保存修改？」打断导航），
   * 但有未保存的 Meta 修改时**必须告知**（toast），不能静默丢弃。
   */
  function onRouteAway() {
    var drawer = el('v2-drawer');
    if (!drawer || drawer.getAttribute('aria-hidden') !== 'false') { return; }
    // 文件视图内（子目录/搜索/排序）保留详情：同一实体的上下文还在。
    if (String((typeof location !== 'undefined' && location.hash) || '').indexOf('#/files') === 0) { return; }
    var lost = metaEdits.dirty();
    close(true);
    if (lost && window.v2toast) {
      window.v2toast('warn', '已关闭文件详情；未保存的 Meta 修改已丢弃');
    }
    // close 的 releaseTrap 会把焦点还给**已隐藏**的行内按钮 ⇒ 落到 body。
    // 用壳层同一兜底（页面标题），不要第二套焦点策略。
    var dom = (typeof window !== 'undefined') ? window.v2dom : null;
    var title = el('v2-title');
    if (dom && dom.focusRegion && title) { dom.focusRegion(title); }
  }

  // 路由变化监听走唯一实现（`v2dom.onRouteAway`）：每处各自 addEventListener('hashchange')
  // 会让「算不算换了路由」的判定漂移（2026-12-13 收敛）。
  var dAway = (typeof window !== 'undefined') ? window.v2dom : null;
  if (dAway && dAway.onRouteAway) { dAway.onRouteAway(onRouteAway); }

  window.v2inspector = { open: open, close: close, parseShareMax: parseShareMax };

  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', init);
  } else {
    init();
  }
})();

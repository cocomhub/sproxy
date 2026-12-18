// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// 通用对话框（确认 / 单行输入 / 只读展示）：v2 里唯一的模态实现。
//
// 为什么需要：`window.prompt` / `window.confirm` / `window.alert` 是**同步阻塞**的原生弹窗，
// 三个问题在 v2 上都是实打实的：
//   1. 阻断整个渲染进程（连 toast/进度都停）；
//   2. 无样式、无 CSP 友好性、无法复用既有 `modal-backdrop` 视觉（v2 里唯一"不像同一个产品"
//      的地方——实测就是这三处原生弹窗）；
//   3. 无法做输入校验（URL/名称的合法性只能靠服务端 400），也无法给出"为什么不行"的提示。
//
// 用法（都返回 Promise，取消则 resolve(null)）：
//   v2confirm.open({title, message})                  → true | null
//   v2confirm.input({title, message, value, validate}) → string | null
//   v2confirm.show({title, message, value})            → 只读展示（复制用）
// 兼容旧签名 `v2confirm(opts, cb)`：确认时调 cb()（既有调用点不动）。
'use strict';

(function () {
  if (typeof window === 'undefined') {
    // node 单测入口：导出不依赖 DOM 的纯函数（function 声明提升，故此处可用）。
    if (typeof module !== 'undefined' && module.exports) {
      module.exports = { depOf: depOf, mapErr: mapErr };
    }
    return;
  }

  /**
   * 工具层依赖（唯一入口 `v2util`）；未装配时回落到同名全局，再不行降级。
   * 这样单测可以在不加载整个工具层的情况下跑。
   */
  function depOf(name) {
    var u = (typeof window !== 'undefined' && window && window.v2util) ? window.v2util : null;
    if (u) { return u.dep(name); }
    var legacy = { err: 'v2err', focusTrap: 'v2focusTrap' }[name];
    return (legacy && typeof window !== 'undefined' && window) ? (window[legacy] || null) : null;
  }

  /** 错误 → 用户语言（经工具层 err；无则原文）。名字不用 errText：那是视图层别名约定。 */
  function mapErr(e) {
    var er = depOf('err');
    if (er && er.text) { return er.text(e); }
    return (e && e.message) || String(e);
  }

  var box = null;
  var state = { mode: 'confirm', onOk: null, resolve: null, validate: null, release: null };
  /** 异步确认进行中（防二次提交；见 submit 注释）。 */
  var busy = false;
  /**
   * seq 是「打开代际」：每次 open() 自增。异步确认的回调里若又打开了**跟进对话框**
   * （典型：创建 Secret 成功后在回调里 `v2confirm.show()` 展示一次性密钥），旧确认的
   * 完成回调不得再 close —— 否则刚弹出的展示框会被立刻隐藏（2026-12-15 真机实测：
   * 「密钥只显示一次」框从未真正可见，一次性密钥等于丢失）。
   */
  var seq = 0;

  function build() {
    if (box) { return; }
    box = document.createElement('div');
    box.id = 'v2-confirm';
    box.className = 'modal-backdrop';
    box.hidden = true;
    box.setAttribute('aria-hidden', 'true');
    box.innerHTML =
      '<div class="modal" role="dialog" aria-modal="true" aria-labelledby="v2-confirm-title">' +
      '<h3 id="v2-confirm-title"></h3>' +
      '<p id="v2-confirm-msg"></p>' +
      '<label class="field" id="v2-confirm-field"><span id="v2-confirm-label"></span>' +
      '<input id="v2-confirm-input" autocomplete="off"></label>' +
      '<p id="v2-confirm-err" class="muted" role="alert" aria-live="assertive" hidden></p>' +
      '<div class="modal-actions">' +
      '<button type="button" class="btn" data-act="copy" id="v2-confirm-copy" hidden></button>' +
      '<button type="button" class="btn" data-act="cancel"></button>' +
      '<button type="button" class="btn" data-act="ok"></button>' +
      '</div></div>';
    document.body.appendChild(box);

    box.addEventListener('click', function (e) {
      var act = e.target && e.target.getAttribute && e.target.getAttribute('data-act');
      if (act === 'ok') { submit(); return; }
      if (act === 'copy') { copyValue(); return; }
      // busy 期间不可取消：请求已发出，关框只会让用户以为"取消了但实际生效"。
      if (busy) { return; }
      if (act === 'cancel' || e.target === box) { close(null); }
    });
    // 路由离开 ⇒ 关闭确认框（视作取消）：否则框会盖在新页面上、Enter 还会触发旧动作。
    // L1 工具取依赖必须经装配器（不能直连 `window.v2dom`）。
    var D = (typeof window !== 'undefined' && window.v2util && window.v2util.dep) ? window.v2util.dep('dom') : null;
    if (D && D.onRouteAway) {
      D.onRouteAway(function () {
        if (!box.hidden && !busy) { close(null); }
      });
    }
    document.addEventListener('keydown', function (e) {
      if (box.hidden) { return; }
      if (e.key === 'Escape') {
        e.preventDefault();
        if (!busy) { close(null); }
        return;
      }
      // Enter 的语义必须是「执行**当前聚焦的按钮**」：
      // 此前无条件 `submit()` ⇒ 即使焦点在「取消」上（破坏性确认的默认落点），
      // 一次回车照样把东西删了（2026-12-07 实测：焦点在取消仍发出了 DELETE）。
      // 焦点在取消 ⇒ 交回按钮原生点击（= 取消）；焦点在确定/输入框 ⇒ 正常的提交。
      if (e.key === 'Enter' && !e.shiftKey) {
        var cancelEl = box.querySelector('[data-act=cancel]');
        if (cancelEl && document.activeElement === cancelEl) { return; }
        // 焦点在「复制」上时让原生 click 处理（否则回车会把只读展示框直接关掉）。
        var copyEl = box.querySelector('[data-act=copy]');
        if (copyEl && !copyEl.hidden && document.activeElement === copyEl) { return; }
        e.preventDefault();
        submit();
      }
    });
  }

  /** 对话框内查找（作用域是模态，不是整页 —— 故不叫 el）。 */
  function boxEl(id) { return box.querySelector('#' + id); }

  /** 复制只读展示值（一次性密钥/配置片段）：clipboard 失败时回落选中复制。 */
  function copyValue() {
    var input = boxEl('v2-confirm-input');
    if (!input) { return; }
    var text = input.value || '';
    // 剪贴板唯一实现 v2copy（含「不支持 / 被拒」分支与 toast 文案）；L1 工具经 v2util.dep 取。
    var copyTool = (typeof window !== 'undefined' && window.v2util && window.v2util.dep) ? window.v2util.dep('copy') : null;
    if (copyTool && copyTool.text) {
      copyTool.text(text, { okMsg: T('dlg.copied') });
      return;
    }
    // 未装配 v2copy：退回手动选中（不裸调 clipboard API）。
    try { input.focus(); input.select(); } catch (e) { /* 忽略 */ }
  }

  /** 校验失败时显示原因并保持打开（不静默丢输入）。 */
  function showErr(msg) {
    var err = boxEl('v2-confirm-err');
    if (!err) { return; }
    err.textContent = msg || '';
    err.hidden = !msg;
    // 把错误与**输入框**关联（WCAG 3.3.1）：`role="alert"` 只让读屏播报文本，
    // 不告诉用户是哪个字段错了；`aria-invalid` + `aria-describedby` 才能让「这个输入框无效、
    // 原因见错误块」被读屏正确朗读（焦点仍在输入框上时尤其重要）。
    var input = boxEl('v2-confirm-input');
    if (!input || !input.setAttribute) { return; }
    if (msg) {
      input.setAttribute('aria-invalid', 'true');
      input.setAttribute('aria-describedby', 'v2-confirm-err');
    } else {
      input.removeAttribute('aria-invalid');
      input.removeAttribute('aria-describedby');
    }
  }

  /**
   * 确认。**支持异步 onOk**（2026-11-30）：
   *
   * 此前 `close()` 先关框再同步调 `onOk()` ⇒ 若回调里发写请求，用户看到的是「框已关、什么都没发生」，
   * 于是很自然地**再点一次**（重复提交）；而框里的输入值此刻已经丢了（`state` 被重置）。
   *
   * 现在：`onOk` 返回 Promise 时 —— 按钮禁用 + 文案变「处理中…」+ 保持框可见（防止二次提交），
   * 成功后才关闭；失败则**留在框里**并显示服务端原因（用户可直接改输入重试）。
   */
  function setBusy(on, text) {
    busy = !!on;
    if (!box) { return; }
    var ok = box.querySelector('[data-act=ok]');
    var cancel = box.querySelector('[data-act=cancel]');
    if (ok) {
      ok.disabled = busy;
      var label = ok.getAttribute('data-label');
      if (!label) { label = ok.textContent; ok.setAttribute('data-label', label); }
      ok.textContent = busy ? (text || '处理中…') : label;
    }
    if (cancel) { cancel.disabled = busy; }
  }

  function submit() {
    if (busy) { return; }
    var input = boxEl('v2-confirm-input');
    if (state.mode === 'show') { close(true); return; }
    var value = true;
    if (state.mode === 'input') {
      var v = String(input.value || '').trim();
      if (!v) { showErr('不能为空'); input.focus(); return; }
      if (typeof state.validate === 'function') {
        var bad = state.validate(v);
        if (bad) { showErr(bad); input.focus(); return; }
      }
      value = v;
    }
    var cb = state.onOk;
    if (typeof cb !== 'function') { close(value); return; }
    // 先进入 busy 再调用回调：回调常常**同步**发出请求并立刻返回 Promise，
    // 若先调用后置 busy，则 Playwright 等自动化会在同一个 tick 里连点（实测抓不到 disabled 状态）。
    // 回调若同步返回非 Promise，下面立即复位并关闭。
    setBusy(true);
    showErr('');
    var out;
    try { out = cb(value); } catch (e) {
      setBusy(false);
      showErr(String((e && e.message) || e));
      return;
    }
    var gen = state.gen;
    if (!out || typeof out.then !== 'function') {
      setBusy(false);
      close(value);
      return;
    }
    // 异步：保持框可见，直到回调结束（防二次提交 + 保留输入）。
    out.then(function () {
      if (state.gen !== gen) { return; } // 回调里打开了跟进对话框（如一次性密钥展示）⇒ 不要关它
      setBusy(false);
      close(value);
    }, function (e) {
      if (state.gen !== gen) { return; }
      setBusy(false);
      showErr(mapErr(e));
    });
  }

  function close(value) {
    if (!box) { return; }
    box.hidden = true;
    box.setAttribute('aria-hidden', 'true');
    showErr('');
    var res = state.resolve;
    var release = state.release;
    state = { mode: 'confirm', onOk: null, resolve: null, validate: null, release: null };
    // 焦点陷阱释放（恢复打开前的焦点）：否则键盘用户关闭后落回 <body>，读屏失去上下文。
    if (typeof release === 'function') { release(); }
    // 注意：`cb`（onOk）已在 submit() 里调用过（可能是异步的），这里不能再调一次。
    if (typeof res === 'function') { res(value === true ? true : value); }
  }

  /**
   * 打开对话框。
   * @param {object} opts {title, message, okText, cancelText, danger, mode, value, label, validate}
   * @param {function()} [cb] 兼容旧签名：确认时调用
   * @returns {Promise<true|string|null>}
   */
  function open(opts, cb) {
    build();
    var o = opts || {};
    var mode = o.mode || (o.danger || !o.value ? 'confirm' : 'input');
    state.gen = ++seq;
    state.mode = mode === 'show' ? 'show' : (mode === 'input' ? 'input' : 'confirm');
    state.onOk = typeof cb === 'function' ? cb : null;
    state.validate = o.validate || null;

    boxEl('v2-confirm-title').textContent = TP(o.title || '确认操作？');
    boxEl('v2-confirm-msg').textContent = TP(o.message || '');
    showErr('');
    var field = boxEl('v2-confirm-field');
    var input = boxEl('v2-confirm-input');
    field.hidden = state.mode === 'confirm';
    boxEl('v2-confirm-label').textContent = o.label || '';
    input.value = o.value || '';
    input.readOnly = state.mode === 'show';
    // 打开时重置 busy（上一次异步确认可能留下禁用/「处理中…」）。
    busy = false;
    var ok = box.querySelector('[data-act=ok]');
    ok.disabled = false;
    ok.removeAttribute('data-label');
    // 默认按钮文案走 i18n（`o.okText` 是调用方传的真实动作词，交给 applyTexts 处理）。
    ok.textContent = o.okText || (state.mode === 'show' ? T('dlg.close') : T('dlg.ok'));
    var cancelBtn = box.querySelector('[data-act=cancel]');
    cancelBtn.disabled = false;
    ok.className = 'btn ' + (o.danger ? 'btn-danger' : 'btn-primary');
    box.querySelector('[data-act=cancel]').textContent = o.cancelText || T('dlg.cancel');
    // 只读展示没有"取消"语义（只有一个关闭按钮）；一次性密钥/片段提供「复制」。
    box.querySelector('[data-act=cancel]').hidden = state.mode === 'show';
    var copyBtn = box.querySelector('[data-act=copy]');
    if (copyBtn) {
      copyBtn.hidden = !(state.mode === 'show' && !!o.value);
      copyBtn.textContent = copyBtn.hidden ? '' : T('dlg.copy');
    }
    box.hidden = false;
    box.setAttribute('aria-hidden', 'false');
    // 焦点陷阱：aria-modal="true" 只是声明，不强制 —— Tab 必须留在模态内（WCAG 2.4.3）。
    var ft = depOf('focusTrap');
    if (ft && ft.trap) { state.release = ft.trap(box); }
    // 焦点落点（2026-12-07，人工使用体验 / 防误删）：
    // **破坏性确认默认聚焦「取消」** —— 聚焦「确定」时一个回车就直接删了；
    // 普通确认仍聚焦「确定」（用户本来就是来确认的）。
    if (state.mode === 'confirm') {
      if (o.danger) { cancelBtn.focus(); } else { ok.focus(); }
    } else {
      input.focus();
      if (o.value) { input.select(); }
    }

    return new Promise(function (resolve) { state.resolve = resolve; });
  }

  /** 词条查询（`v2i18n` 可能尚未加载 ⇒ 回落中文原文）。 */
  function T(key) {
    return (typeof window !== 'undefined' && window.v2i18n) ? window.v2i18n.t(key) : key;
  }

  /** 前缀感知翻译（`文件将从存储中删除：<文件名>` 这类「固定前缀 + 变量尾」）。 */
  function TP(text) {
    return (typeof window !== 'undefined' && window.v2i18n && window.v2i18n.tp) ? window.v2i18n.tp(text) : text;
  }

  /** 兼容旧签名：`v2confirm(opts, cb)`。 */
  function v2confirm(opts, cb) { return open(opts, cb); }

  v2confirm.open = open;
  v2confirm.isOpen = function () { return !!(box && !box.hidden); };
  /** 单行输入：resolve 输入值或 null（取消）。 */
  v2confirm.input = function (opts) {
    var o = opts || {};
    o.mode = 'input';
    return open(o);
  };
  /** 只读展示（密钥等一次性内容）：resolve 后由调用方自行清理。 */
  v2confirm.show = function (opts) {
    var o = opts || {};
    o.mode = 'show';
    return open(o);
  };

  window.v2confirm = v2confirm;
})();

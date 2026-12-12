// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// 模态焦点陷阱 + 焦点恢复（唯一实现）。
//
// 为什么需要（2026-11-27）：v2 的模态（`#v2-confirm`、文件操作对话框）都带
// `role="dialog" aria-modal="true"`，但**没有焦点陷阱也没有焦点恢复**：
//   - 键盘用户按 Tab 会把焦点移到模态**背后**的页面（aria-modal 只是声明，不强制）；
//   - 关闭后焦点落回 `<body>`（读屏用户失去上下文，要重新从头 Tab）。
// 这两点是 WCAG 2.4.3（焦点顺序）/ 2.1.2（键盘陷阱反向要求：模态内应可控）的基本项。
//
// 设计要点：
//   - `trap(el)` 返回 `release()`；release 时**恢复**到打开前的 activeElement（若仍在文档里）；
//   - Tab/Shift+Tab 在模态内的可聚焦元素之间循环（首/尾回绕）；
//   - 只在**可聚焦且可见**的元素间循环（`disabled`/`hidden`/`display:none` 排除）——否则
//     焦点会跑到看不见的按钮上（比不陷阱更糟）。
'use strict';

(function (root, factory) {
  if (typeof module === 'object' && module.exports) {
    module.exports = factory();
  } else {
    root.v2focusTrap = factory();
  }
})(typeof self !== 'undefined' ? self : this, function () {
  /** focusableSelector 是"可聚焦元素"的 CSS 选择器（不含 tabindex="-1"）。 */
  var FOCUSABLE = [
    'a[href]', 'button:not([disabled])', 'input:not([disabled]):not([type=hidden])',
    'select:not([disabled])', 'textarea:not([disabled])', '[tabindex]:not([tabindex="-1"])'
  ].join(',');

  /**
   * focusables 返回容器内**当前可见**的可聚焦元素（文档顺序）。
   * @param {HTMLElement} el
   * @returns {HTMLElement[]}
   */
  function focusables(el) {
    if (!el || !el.querySelectorAll) { return []; }
    var all = Array.prototype.slice.call(el.querySelectorAll(FOCUSABLE));
    return all.filter(function (n) {
      if (n.hidden) { return false; }
      // `tabindex="-1"` = **只可编程聚焦、不进 Tab 序列**（例如命令面板的 option 行：
      // 焦点应留在 combobox 输入框，靠 ↑↓ + aria-activedescendant 移动高亮）。
      // 此前只对 `[tabindex]` 选择器排除了 -1，而 `<button tabindex="-1">` 仍被
      // `button:not([disabled])` 选中 ⇒ 陷阱把 Tab 送进 21 条命令（实测 2026-12-12）。
      if (n.getAttribute && n.getAttribute('tabindex') === '-1') { return false; }
      if (n.getAttribute && n.getAttribute('aria-hidden') === 'true') { return false; }
      // 用 offsetParent 判断可见性（display:none 及其祖先为 none ⇒ null）；
      // position:fixed 的元素 offsetParent 也是 null ⇒ 额外用 getClientRects 兜底。
      if (n.offsetParent === null && n.getClientRects && n.getClientRects().length === 0) { return false; }
      return true;
    });
  }

  /**
   * nextIndex 计算循环焦点索引（纯函数，便于单测）。
   *
   * @param {number} cur 当前索引（-1 = 焦点不在容器内）
   * @param {number} count 可聚焦元素个数
   * @param {boolean} shift 是否 Shift+Tab（反向）
   * @returns {number} 目标索引（count<=0 时返回 -1）
   */
  function nextIndex(cur, count, shift) {
    if (count <= 0) { return -1; }
    if (cur < 0) { return shift ? count - 1 : 0; }
    var n = shift ? cur - 1 : cur + 1;
    if (n < 0) { return count - 1; }
    if (n >= count) { return 0; }
    return n;
  }

  // ── 背景滚动锁（引用计数）──
  //
  // 为什么（2026-12-05 扫描）：全仓**没有一处**设 `body.style.overflow`。模态/抽屉打开时背景
  // 仍可滚动 —— 触控板在模态内滚动会滚走背后的页面（模态内容不动，用户以为卡住），关闭后
  // 页面位置也错乱。
  //
  // 为什么放这里而不是每个 open() 里写：`auto()` 已按 `aria-modal="true"` 给**所有**模态
  // 自动挂 trap（7+ 个静态模态），在 trap/release 里成对加锁 ⇒ 一处实现覆盖全部。
  // 为什么用**计数**而不是布尔：嵌套（抽屉里再开确认框）时，先关内层不能解锁外层。
  // 状态**按 document 分桶**（WeakMap）：生产只有一个 document，但测试会用多个替身，
  // 共用一份全局计数会互相干扰（实测：第二个用例拿不到 hidden，因为上例的计数还没归零）。
  var scrollStates = typeof WeakMap === 'function' ? new WeakMap() : null;

  /**
   * lockScroll 锁背景滚动（按 document 引用计数 +1）。
   * @param {Document} d
   */
  function lockScroll(d) {
    if (!scrollStates || !d || !d.body || !d.body.style) { return; }
    var st = scrollStates.get(d);
    if (!st) {
      st = { count: 0, saved: d.body.style.overflow };
      scrollStates.set(d, st);
    }
    if (st.count === 0) {
      st.saved = d.body.style.overflow;
      d.body.style.overflow = 'hidden';
    }
    st.count += 1;
  }

  /**
   * unlockScroll 解锁背景滚动（引用计数 -1；归零时恢复原值并丢弃状态）。
   * @param {Document} d
   */
  function unlockScroll(d) {
    if (!scrollStates || !d) { return; }
    var st = scrollStates.get(d);
    if (!st || st.count <= 0) { return; }
    st.count -= 1;
    if (st.count > 0) { return; }
    if (d.body && d.body.style) { d.body.style.overflow = st.saved || ''; }
    scrollStates.delete(d);
  }

  /**
   * trap 在容器内建立焦点陷阱，返回 release()。
   *
   * @param {HTMLElement} el 模态容器（其内部可聚焦元素参与循环）
   * @param {Document} [doc] 便于测试注入
   * @param {HTMLElement} [restoreTo] 释放时把焦点还给谁（缺省 = 建立陷阱时的 activeElement）
   * @returns {function()} 释放（移除监听 + 恢复焦点）
   */
  function trap(el, doc, restoreTo) {
    var d = doc || (typeof document !== 'undefined' ? document : null);
    if (!el || !d) { return function () {}; }
    var previous = restoreTo || d.activeElement;
    lockScroll(d);
    var released = false;

    // ★ 必须监听**文档级** keydown，而不是容器级 `el`。
    //
    // 为什么：容器级监听只在「焦点已在容器内」时触发。浏览器原生 Tab 从**最后一个**
    // 可聚焦元素继续往后走时会跳到容器**外面**的第一个可聚焦元素 —— 那一刻焦点已不在
    // 容器内，容器级监听收不到事件 ⇒ 陷阱失效，焦点逃到背景页面。
    // 实测（修前）：设置面板内连按 Tab，第 13 次落到 `BODY`，第 14/15 次落到背景导航 `.nav`。
    //
    // 文档级 + `el.contains(d.activeElement)` 判断，才能真正做到「在容器内循环」。
    var onKey = function (e) {
      if (e.key !== 'Tab') { return; }
      if (!el.contains(d.activeElement)) { return; }   // 焦点不在本模态内 ⇒ 不干预
      var list = focusables(el);
      if (!list.length) {
        // 容器内没有可聚焦元素：把焦点留在容器上（避免逃到背后的页面）。
        e.preventDefault();
        return;
      }
      var cur = list.indexOf(d.activeElement);
      var idx = nextIndex(cur, list.length, e.shiftKey);
      if (idx < 0) { return; }
      e.preventDefault();
      list[idx].focus();
    };

    d.addEventListener('keydown', onKey, true);
    return function release() {
      if (released) { return; }   // 幂等：重复 release 不得把计数减成负数（会提前解锁别的模态）
      released = true;
      unlockScroll(d);
      d.removeEventListener('keydown', onKey, true);
      // 恢复到打开前的焦点（元素可能已被移除 ⇒ 检查 isConnected）。
      if (previous && previous.focus && previous.isConnected !== false) {
        try { previous.focus(); } catch (err) { /* 元素已不可聚焦：忽略 */ }
      }
    };
  }

  /**
   * markRestore 把**当前焦点元素**记为 overlay 的焦点归还目标（声明式，配合 auto()）。
   *
   * 为什么需要：开关由 JS 驱动的浮层，其触发器不是固定按钮（预览由文件链接触发、
   * 帮助由快捷键触发）⇒ 无法在 HTML 上写死 `data-modal-restore` 选择器。
   * 这里给当时聚焦的元素打一个临时标记，再把选择器写进 overlay —— `auto()` 装陷阱时
   * 读到它，关闭时就能把焦点还给**触发者**（WCAG 2.4.3）。
   *
   * 调用时机必须在「让 overlay 变可见」**之前**（否则 activeElement 已是层内元素）。
   *
   * @param {HTMLElement} overlay
   * @param {Document} [doc]
   */
  function markRestore(overlay, doc) {
    var d = doc || (typeof document !== 'undefined' ? document : null);
    if (!overlay || !d) { return; }
    var prev = d.querySelector('[data-restore-marker]');
    if (prev) { prev.removeAttribute('data-restore-marker'); }
    var a = d.activeElement;
    if (a && a !== d.body && a.setAttribute) {
      a.setAttribute('data-restore-marker', '');
      overlay.setAttribute('data-modal-restore', '[data-restore-marker]');
    }
  }

  /**
   * clearRestore 清理 markRestore 留下的标记与声明（在 overlay 已隐藏之后调用）。
   *
   * @param {HTMLElement} overlay
   * @param {Document} [doc]
   */
  function clearRestore(overlay, doc) {
    var d = doc || (typeof document !== 'undefined' ? document : null);
    if (overlay) { overlay.removeAttribute('data-modal-restore'); }
    if (!d) { return; }
    var prev = d.querySelector('[data-restore-marker]');
    if (prev) { prev.removeAttribute('data-restore-marker'); }
  }

  /**
   * auto 为**所有** `[aria-modal="true"]` 容器自动挂/卸焦点陷阱。
   *
   * 为什么需要它：`aria-modal="true"` 只是**声明**，浏览器不会强制。修前实测只有
   * `confirm.js` 与 `files-actions.js` 两个动态对话框真的调了 `trap()`，
   * 而 `settings` / `preview` / `cmdk` / `help` / `sync` / `grp` / `chain` **7 个静态
   * 模态一个都没挂** ⇒ Tab 一按就逃到背景页面（WCAG 2.4.3 失败）。
   *
   * 逐个 open() 里手写 trap 会再漏（已经有 7 个漏了）；改为**按声明自动挂**：
   * 监听 `hidden` / `style` 属性变化，容器变可见就挂、变隐藏就卸。
   *
   * @returns {function()} 停止监听
   */
  function auto(doc) {
    var d = doc || (typeof document !== 'undefined' ? document : null);
    if (!d || typeof MutationObserver === 'undefined') { return function () {}; }
    var active = Object.create(null);   // id/序号 → release()

    var keyOf = function (el, i) {
      return el.id || ('anon' + i);
    };
    // 可见性判定**不能用** `offsetParent`：`position: fixed` 的元素 offsetParent 恒为 null
    // （实测 `#v2-settings` 明明可见，offsetParent 仍是 null ⇒ auto() 永远认为它隐藏，
    //  陷阱从不挂上）。用 getClientRects()：有布局盒才算可见，与定位方式无关。
    var isVisible = function (el) {
      if (!el || el.hidden) { return false; }
      if (el.getClientRects && el.getClientRects().length === 0) { return false; }
      var cs = d.defaultView ? d.defaultView.getComputedStyle(el) : null;
      return !cs || (cs.display !== 'none' && cs.visibility !== 'hidden');
    };
    // 声明式依赖：容器上可写
    //   data-modal-backdrop="<selector>"  ⇒ 与容器**同生同灭**的遮罩层
    //   data-modal-restore="<selector>"   ⇒ 关闭时焦点归还的元素
    //
    // 为什么用声明而不是每个 open() 里手写（2026-12-03 交互审计实测）：
    //   · `#v2-settings-back` / `#v2-help-back` 两个遮罩**从来没被显示过**
    //     （`hidden` 恒真）⇒ `aria-modal` 声明了「模态」，背景却仍可点、可 Tab 进去；
    //   · 设置面板关闭后焦点留在**已隐藏的** `#v2-set-ak` 上（键盘用户失去位置）——
    //     因为 `open()` 先 `ak.focus()` 再让观察器装陷阱，`previous` 自然就是那个输入框。
    // 写成声明后，7 个 `aria-modal` 容器**默认**就遵守同一套开/关契约，不靠逐个记。
    var resolve = function (el, attr) {
      var sel = el.getAttribute && el.getAttribute(attr);
      if (!sel) { return null; }
      try { return d.querySelector(sel); } catch (err) { return null; }
    };
    // 用 Map 记录 element → release（不再按 id/序号）：属性可以被**移除**
    // （如抽屉打开时写 aria-modal、关闭时 delete），按当前 `[aria-modal=true]` 取集合
    // 永远看不到它 ⇒ 陷阱与**滚动锁**不会被释放（实测：关抽屉后 body 仍 overflow:hidden）。
    var trapped = (typeof Map === 'function') ? new Map() : null;
    var sync = function () {
      var boxes = Array.prototype.slice.call(d.querySelectorAll('[aria-modal="true"]'));
      var present = boxes;
      if (trapped) {
        // ① 先释放：已不再声明 modal（属性被移除）或已不可见的
        Array.from(trapped.keys()).forEach(function (el) {
          // 两种关闭方式都要释放：
          //   ① 移除 `aria-modal`（抽屉：打开时写、关闭时删）；
          //   ② 用 `hidden`/`display:none` 隐藏（设置面板等静态模态）。
          // **释放必须延后到下一个任务**：release() 会把焦点还给触发元素 ⇒ 可能再产生
          // style/scroll mutation ⇒ 观察器重入 sync ⇒ 抖动循环（实测整页卡死、CI 10 分钟超时）。
          // 关闭判定：属性被移除（抽屉）或**祖先隐藏导致无布局盒**（静态模态把 backdrop
          // 设为 hidden）。用 isVisible（含祖先）而不是只看 el.hidden —— 模态的 aria-modal
          // 元素是 `.modal`，隐藏的是它的 backdrop 祖先。
          var gone = present.indexOf(el) < 0 || !isVisible(el);
          if (!gone) { return; }
          var rel = trapped.get(el);
          // **先删再释放**：release 会把焦点还给触发元素，可能再产生 mutation 并重入 sync；
          // 先删掉这条记录 ⇒ 重入时什么也找不到，不会形成释放/重挂的抖动循环。
          // 同步释放（不延后）：关闭后的下一帧测试/用户就可能读 `body.overflow`，
          // 延后会表现为「关了但还锁着」（实测 e2e 三连红）。
          trapped['delete'](el);
          if (rel) { rel(); }
        });
      }
      boxes.forEach(function (el, i) {
        // `data-focus-trap="manual"`：该容器自己管理陷阱（抽屉在 open() 里显式 trap()，
        // 并在关闭时先 release 再把焦点还给触发者）。auto() 若再挂一层，关闭时两层
        // release 会**互相覆盖**恢复目标 ⇒ 焦点落到已隐藏的关闭按钮上（实测）。
        if (el.getAttribute && el.getAttribute('data-focus-trap') === 'manual') { return; }
        var visible = isVisible(el);
        var back = resolve(el, 'data-modal-backdrop');
        // **只在值变化时写**：`hidden` 在我们的观察列表里，重复赋同值仍会产生 mutation
        // 记录 ⇒ 观察器 → sync → 再赋值 …… 主线程被微任务打满、页面 load 永远不触发
        // （实测：本轮首版就这样把整个页面卡死，Playwright 的 Goto 直接超时）。
        if (back && back.hidden === visible) { back.hidden = !visible; }
        if (!visible) { return; }
        if (trapped) {
          if (!trapped.has(el)) { trapped.set(el, trap(el, d, resolve(el, 'data-modal-restore'))); }
          return;
        }
        // 无 Map（极老环境）时的退化路径：按 id/序号键控。
        var k = keyOf(el, i);
        if (!active[k]) { active[k] = trap(el, d, resolve(el, 'data-modal-restore')); }
      });
    };

    var mo = new MutationObserver(sync);
    mo.observe(d.body, {
      subtree: true,
      attributes: true,
      // `aria-modal` 也观察：模态可以被**动态声明/移除**（抽屉开合就是这样），
      // 不观察就会漏掉「属性被删掉 ⇒ 该释放陷阱与滚动锁」的事件。
      attributeFilter: ['hidden', 'style', 'class', 'aria-modal']
    });
    sync();
    return function stop() {
      mo.disconnect();
      Object.keys(active).forEach(function (k) { active[k](); });
      active = Object.create(null);
      if (trapped) {
        Array.from(trapped.keys()).forEach(function (el) { trapped.get(el)(); });
        trapped.clear();
      }
    };
  }

  return { trap: trap, markRestore: markRestore, clearRestore: clearRestore,
    focusables: focusables, nextIndex: nextIndex, FOCUSABLE: FOCUSABLE, auto: auto,
    lockScroll: lockScroll, unlockScroll: unlockScroll };
});

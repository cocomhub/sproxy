// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// v2 凭据流程共享核心（`v2credflow`）：保存并校验、TOTP 登录、注册结果一次性展示、
// 身份变更广播的唯一实现。设置面板（settings.js）与首次引导（onboarding.js）共用，
// 不再各自复制一份注册/登录/回滚逻辑。
'use strict';

(function () {
  if (typeof window === 'undefined') {
    // node 单测入口：导出不依赖 DOM 的纯函数（function 声明提升，故此处可用）。
    if (typeof module !== 'undefined' && module.exports) {
      module.exports = { isLoopbackError: isLoopbackError };
    }
    return;
  }

  var api = window.v2api;
  var creds = window.sharedCreds;
  var errText = (typeof window !== 'undefined' && window.v2err) ? window.v2err.text : function (e, op) {
    return (op ? op + '失败：' : '操作失败：') + ((e && e.message) || e || '');
  };
  var errTech = (typeof window !== 'undefined' && window.v2err) ? window.v2err.tech : function (e) { return (e && e.message) || ''; };
  var T = function (text) {
    return (typeof window !== 'undefined' && window.v2i18n && window.v2i18n.t) ? window.v2i18n.t(text) : text;
  };
  var toast = (typeof window !== 'undefined' && window.v2toast) ? window.v2toast : function () {};

  /** 身份变化后统一广播 + 刷新文件页（登录/注册/退出后必须重新拉卷与文件）。 */
  function afterIdentityChange() {
    document.dispatchEvent(new CustomEvent('v2:identity'));
    document.dispatchEvent(new CustomEvent('v2:volumes'));
    if (window.v2filesView && window.v2filesView.load) { window.v2filesView.load(); }
  }

  /**
   * 保存并校验 SproxySig 凭据（简单 AK/SK 模式）。
   * 返回 Promise<boolean>：true = 已写入并通过校验；false = 校验失败（已回滚）或输入非法。
   */
  function saveCreds(ak, sk, id, hooks) {
    var h = hooks || {};
    var ban = (typeof h.banner === 'function') ? h.banner : function () {};
    if (!api || !creds) {
      ban('凭据模块未装配，无法保存。', 'warn');
      return Promise.resolve(false);
    }
    ak = String(ak || '').trim();
    sk = String(sk || '').trim();
    id = String(id || '').trim();
    if (!ak || !sk) { ban('AccessKey 与 Secret 都必须填写。', 'warn'); return Promise.resolve(false); }
    // v2 SproxySig 的 skey-id 是**必传段**（服务端会用 401 拒绝缺席）：历史上本字段标为
    // “可选”，手动 AK/SK 登录因此必然失败且报错只有 “unauthorized”（2026-12-14 实测）。
    // TOTP 登录会自动回填（session_skey_id），只有手动录入才需要用户提供。
    if (!id) {
      ban('Key ID 必填：v2 签名要求 SK 条目 ID（注册响应里的 skey_id；TOTP 登录会自动回填）。', 'warn');
      return Promise.resolve(false);
    }
    var prev = null;
    try { prev = creds.loadCreds(window.sessionStorage); } catch (e) { prev = null; }
    try {
      sessionStorage.setItem(creds.KEYS.ak, ak);
      sessionStorage.setItem(creds.KEYS.sk, sk);
      sessionStorage.setItem(creds.KEYS.id, id);
      sessionStorage.setItem('sproxy_last_ak', ak);
    } catch (e) {
      ban('浏览器拒绝写入会话存储：' + e.message, 'warn');
      return Promise.resolve(false);
    }
    ban('正在校验凭据…');
    return api.json('GET', '/api/files?limit=1')
      .then(function () {
        ban('');
        toast('ok', '凭据已保存并通过校验');
        afterIdentityChange();
        if (typeof h.onSuccess === 'function') { h.onSuccess(); }
        return true;
      })
      .catch(function (e) {
        // 校验失败回滚，避免留下错误凭据导致全站 401。
        try {
          if (prev) {
            sessionStorage.setItem(creds.KEYS.ak, prev.ak);
            sessionStorage.setItem(creds.KEYS.sk, prev.sk);
            sessionStorage.setItem(creds.KEYS.id, prev.entryID);
          } else {
            sessionStorage.removeItem(creds.KEYS.ak);
            sessionStorage.removeItem(creds.KEYS.sk);
            sessionStorage.removeItem(creds.KEYS.id);
          }
        } catch (ignore) { /* 忽略 */ }
        ban('凭据校验失败，已回滚：' + (e.message || e), 'warn');
        if (typeof h.onError === 'function') { h.onError(e); }
        return false;
      });
  }

  /** TOTP 动态码登录；返回 Promise<登录结果|null>。 */
  function totpLogin(ak, code, hooks) {
    var h = hooks || {};
    var ban = (typeof h.banner === 'function') ? h.banner : function () {};
    ak = String(ak || '').trim();
    code = String(code || '').trim();
    if (!ak || !code) { ban('请输入 AccessKey/用户名与动态码。', 'warn'); return Promise.resolve(null); }
    if (typeof window.loginTOTPByCore !== 'function') { ban('登录模块未加载，请刷新页面重试。', 'warn'); return Promise.resolve(null); }
    ban('登录中…');
    return window.loginTOTPByCore({}, ak, code, 'web')
      .then(function (res) {
        ban('');
        toast('ok', '登录成功（会话到期 ' + (res.sessionExpiresAt || '-') + '）');
        afterIdentityChange();
        if (typeof h.onSuccess === 'function') { h.onSuccess(res); }
        return res;
      })
      .catch(function (e) {
        ban(errText(e, '登录'), 'warn', errTech(e));
        if (typeof h.onError === 'function') { h.onError(e); }
        return null;
      });
  }

  /** 首次注册仅限回环的 403：返回 true（调用方据此展示可执行指引而非裸错误）。 */
  function isLoopbackError(e) {
    return !!(e && e.status === 403 && /回环|loopback/i.test(e.message || ''));
  }

  /** 创建一次性凭据字段（标签 + 等宽文本 + 复制按钮），不拼 innerHTML（防注入）。 */
  function appendCopyField(box, label, text) {
    var p = document.createElement('div');
    p.className = 'muted';
    p.style.cssText = 'font-size:12px;margin:8px 0 2px';
    p.textContent = label;
    box.appendChild(p);
    var pre = document.createElement('code');
    pre.style.cssText = 'display:block;padding:8px;background:var(--surface-2);border:1px solid var(--border);' +
      'border-radius:6px;font-size:12px;word-break:break-all';
    pre.textContent = text || '—';
    var copyBtn = document.createElement('button');
    copyBtn.type = 'button';
    copyBtn.className = 'btn btn-ghost btn-sm';
    copyBtn.style.cssText = 'margin:4px 0 8px';
    copyBtn.textContent = T('dlg.copy');
    copyBtn.addEventListener('click', function () {
      if (!window.v2copy) { return; }
      window.v2copy.text(text || '', { okMsg: T('dlg.copied') });
    });
    box.appendChild(pre);
    box.appendChild(copyBtn);
  }

  /**
   * 渲染注册结果到指定容器：
   * - 简单 AK/SK 模式：展示一次性 AK/Secret/Key ID（可复制），并调用 hooks.onSimple(data)；
   * - TOTP 模式：展示 Base32/otpauth/二维码，调用 hooks.onTotp(data) 供调用方回填表单。
   * 中文文案保持与既有设置面板一致（词条已在 i18n 词典中）。
   */
  function renderRegisterResult(box, data, hooks) {
    if (!box) { return; }
    var h = hooks || {};
    var d = data || {};
    box.textContent = '';
    if (d.admin) {
      var adm = document.createElement('div');
      adm.className = 'banner';
      adm.textContent = '你是首个注册用户，将成为管理员';
      box.appendChild(adm);
    }
    appendCopyField(box, 'AccessKey（请妥善保存）', d.ak);
    if (d.sk) {
      appendCopyField(box, 'Secret（只显示这一次，请立即备份）', d.sk);
      appendCopyField(box, 'Key ID（登录必填）', d.skey_id);
      var simpleTip = document.createElement('div');
      simpleTip.className = 'muted';
      simpleTip.style.cssText = 'font-size:12px;margin-top:10px';
      simpleTip.textContent = h.silent
        ? (h.saved ? '已自动保存并校验通过；关闭后重新登录需填写 Secret 与 Key ID。'
          : '简单 AK/SK 模式（服务端未开启 force_totp）：正在自动保存到本浏览器并校验…')
        : '简单 AK/SK 模式（服务端未开启 force_totp）：正在自动保存到本浏览器并校验…';
      box.appendChild(simpleTip);
      var saved = null;
      if (!h.silent && typeof h.onSimple === 'function') {
        saved = h.onSimple(d);
        if (saved && typeof saved.then === 'function') {
          saved.then(function (ok) {
            if (ok !== false) { simpleTip.textContent = '已自动保存并校验通过；关闭后重新登录需填写 Secret 与 Key ID。'; }
          });
        }
      }
      return saved || null;
    }
    appendCopyField(box, 'TOTP 密钥（Base32，录入 Authenticator）', d.base32_secret);
    var qr = document.createElement('div');
    qr.id = h.qrId || 'v2-reg-qr';
    qr.style.cssText = 'margin-top:10px;display:flex;justify-content:center';
    box.appendChild(qr);
    if (d.otpauth_uri && window.sproxyQR && window.sproxyQR.renderToSVG) {
      qr.innerHTML = window.sproxyQR.renderToSVG(d.otpauth_uri);
    }
    appendCopyField(box, 'otpauth 链接', d.otpauth_uri);
    var tip = document.createElement('div');
    tip.className = 'muted';
    tip.style.cssText = 'font-size:12px;margin-top:10px';
    tip.textContent = '注册完成：用上方密钥在身份验证器添加账号，再用动态码登录。密钥只显示这一次。';
    box.appendChild(tip);
    if (!h.silent && typeof h.onTotp === 'function') { h.onTotp(d); }
    return null;
  }

  window.v2credflow = {
    afterIdentityChange: afterIdentityChange,
    saveCreds: saveCreds,
    totpLogin: totpLogin,
    isLoopbackError: isLoopbackError,
    renderRegisterResult: renderRegisterResult
  };
})();

// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Web 注册/登录页（login.js）——TOTP 注册与动态码登录流程。
//
// 依赖（浏览器脚本序，见 index.html；Node 单测经 require 注入）：
//   sclient/crypto.js（sclientCrypto：deriveTOTPWrapKey / aesGcmDecrypt / importAesGcmKey / bytesToHex）
//   sclient/transport.js（sclientTransport：coreRequest / configure）
//   qrcode.js（sproxyQR：renderToMatrix / renderToSVG）
//   app.js（showToast / accessKey / accessKeySecret / accessKeyID / saveAccessKeys）
//
// global（调用点运行期解引用，加载序安全；Node 测试经 globalThis 注入桩）：
//   sclientCrypto（sclient/crypto.js）——TOTP wrap key 派生与 AES-GCM 解密
//   sclientTransport（sclient/transport.js）——公开端点请求 + configure 同步凭据
//   showToast（app.js）
//   accessKey / accessKeySecret / accessKeyID（app.js 顶层 let）
//   applyWebLoginKeys（app.js）——登录成功后统一刷新页面凭据态（输入框/顶层变量/transport）
//   refreshList（app.js）——登录成功后刷新文件列表
//   sproxyQR（qrcode.js）——客户端 QR 渲染（renderToSVG / renderToMatrix）
//
// 端点契约（公开路由，无需签名）：
//   POST /api/credentials/register  body {owner}        → {ak, owner, admin, otpauth_uri, base32_secret}
//   POST /api/credentials/nonce     body 空             → {nonce, expires_at}
//   POST /api/credentials/login     body {ak,nonce,code,login_type} → {ak, session_skey_id, session_expires_at,
//                                                                     wrapped_session_secret:{kind,wrap_key_id,nonce,ciphertext}}
//
// 登录成功回填（简报步骤 1/3）：
//   sessionStorage：sproxy_access_key / sproxy_access_key_secret / sproxy_access_key_id（三键）+ sproxy_last_ak
//   sclientTransport.configure({ accessKey, accessKeySecret, accessKeyID }) —— 同步传输层精确匹配 SK 条目。
//   app.js 侧输入框与顶层变量经 applyWebLoginKeys（app.js 提供）统一刷新。
'use strict';

// ---- 基础工具 ----
// base64 → Uint8Array（浏览器 atob；Node 用 Buffer 兼容）。
function b64ToBytes(b64) {
  if (typeof Buffer !== 'undefined' && typeof Buffer.from === 'function') {
    return new Uint8Array(Buffer.from(b64, 'base64'));
  }
  return Uint8Array.from(atob(b64), function (c) { return c.codePointAt(0); });
}

// 供 module.exports 引用的 bytesToHex 委托（浏览器直接引用 sclientCrypto）。
function sclientCryptoBytesToHex(u8) {
  if (typeof sclientCrypto !== 'undefined' && sclientCrypto.bytesToHex) return sclientCrypto.bytesToHex(u8);
  throw new Error('sclientCrypto 不可用');
}

var htmlEsc = (typeof window !== 'undefined' && window.sharedHtml)
  ? window.sharedHtml.esc : require('./shared/html.js').esc;

// Node 单测导出（浏览器中这些函数本身是脚本级全局，无需该分支）。
if (typeof module === 'object' && module.exports) {
  module.exports = {
    registerTOTPByCore,
    requestTOTPNonceByCore,
    loginTOTPByCore,
    renderRegisterResultHtml,
    renderLoopbackHelpHtml,
    renderQRInto,
    b64ToBytes,
    bytesToHex: sclientCryptoBytesToHex,
    isOwnerLike,
  };
}

// ---- 公开端点请求（无需签名；transport 可能已配置凭据，公开路由忽略 Authorization） ----
function resolveCrypto() {
  return (typeof sclientCrypto !== 'undefined') ? sclientCrypto : require('./sclient/crypto.js');
}

function resolveTransport() {
  return (typeof sclientTransport !== 'undefined') ? sclientTransport : null;
}

// 请求辅助：POST JSON 到公开凭据端点，解析响应；非 2xx 抛带 status 的错误。
async function credentialRequest(core, method, path, bodyObj) {
  const coreFn = core || resolveTransport()?.coreRequest;
  if (!coreFn) throw new Error('sclientTransport 不可用（未注入 coreRequest）');
  const bodyBytes = new TextEncoder().encode(JSON.stringify(bodyObj || {}));
  const res = await coreFn(method, path, { bodyBytes, headers: { 'Content-Type': 'application/json' } });
  const text = new TextDecoder().decode(res?.body ? res.body : new Uint8Array(0));
  let data = {};
  try { data = text ? JSON.parse(text) : {}; } catch (e) { data = {}; }
  if (res?.status && (res.status < 200 || res.status >= 300)) {
    const err = new Error(data?.error || ('HTTP ' + res.status));
    err.status = res.status;
    throw err;
  }
  return data;
}

// ---- TOTP 注册 ----
async function registerTOTPByCore(ctx, owner) {
  const core = ctx?.core || null;
  return credentialRequest(core, 'POST', '/api/credentials/register', { owner: owner || '' });
}

// ---- 申请登录 nonce ----
async function requestTOTPNonceByCore(ctx) {
  const core = ctx?.core || null;
  return credentialRequest(core, 'POST', '/api/credentials/nonce', {});
}

// ---- TOTP 动态码登录：nonce → login → 解密 session SK → 回填 ----
async function loginTOTPByCore(ctx, ak, code, loginType) {
  const core = ctx?.core || null;
  const cryptoLib = resolveCrypto();
  if (!ak || !code) throw new Error('请输入 AccessKey 与动态码');

  // 1) 申请一次性 nonce
  const nonceResp = await requestTOTPNonceByCore({ core });
  const nonce = nonceResp.nonce;
  if (!nonce) throw new Error('nonce 响应缺少 nonce 字段');

  // 2) 登录（login_type=web/cli；服务端按类型控 session TTL）
  const body = { nonce, code, login_type: loginType || 'web' };
  if (isOwnerLike(ak)) {
    body.owner = ak;
  } else {
    body.ak = ak;
  }
  const loginResp = await credentialRequest(core, 'POST', '/api/credentials/login', body);
  const wrapped = loginResp.wrapped_session_secret;
  if (wrapped?.kind !== 'totp_wrap') throw new Error('登录响应缺少 totp_wrap 信封');

  // 3) 解密 session SK：wrapKey = HKDF(sha256(code), "sproxy-accesskey-wrap/v1\0sproxy-totp/v1#nonce", ak)
  const resolvedAk = loginResp.ak || ak;
  if (!resolvedAk) throw new Error('登录响应缺少 ak（owner 反查失败）');
  // 3) 解密 session SK：wrapKey = HKDF(sha256(code), "sproxy-accesskey-wrap/v1\0sproxy-totp/v1#nonce", resolvedAk)
  const wrapKey = await cryptoLib.deriveTOTPWrapKey(code, resolvedAk, nonce);
  const aesKey = await cryptoLib.importAesGcmKey(cryptoLib.bytesToHex(wrapKey));
  const plain = await cryptoLib.aesGcmDecrypt(
    aesKey,
    b64ToBytes(wrapped.nonce),
    b64ToBytes(wrapped.ciphertext)
  );
  const sessionSKHex = cryptoLib.bytesToHex(plain);

  const result = {
    ak: resolvedAk,
    sessionSKHex,
    sessionSkeyID: loginResp.session_skey_id || '',
    sessionExpiresAt: loginResp.session_expires_at || '',
  };

  // 4) 回填 sessionStorage 三键 + sproxy_last_ak（Node 测试注入 sessionStorage 桩）
  persistLoginSession(result);

  // 5) 同步 transport（accessKeyID = session skey id 精确匹配；refreshList 等后续请求生效）
  try {
    const tr = resolveTransport();
    if (tr && typeof tr.configure === 'function') {
      tr.configure({ accessKey: result.ak, accessKeySecret: result.sessionSKHex, accessKeyID: result.sessionSkeyID, mode: undefined, tunnelDefault: undefined });
    }
  } catch (e) { /* ignore */ }

  // 6) 通知 app.js 刷新页面凭据态（存在时；Node 测试注入桩或忽略）
  if (typeof applyWebLoginKeys === 'function') {
    try { applyWebLoginKeys(result.ak, result.sessionSKHex, result.sessionSkeyID); } catch (e) { /* ignore */ }
  }

  return result;
}

// persistLoginSession(result) → 回填 sessionStorage 三键 + sproxy_last_ak（隐私模式等失败忽略）。
function persistLoginSession(result) {
  try {
    const st = (typeof sessionStorage !== 'undefined') ? sessionStorage : null;
    if (st) {
      st.setItem('sproxy_access_key', result.ak);
      st.setItem('sproxy_access_key_secret', result.sessionSKHex);
      st.setItem('sproxy_access_key_id', result.sessionSkeyID);
      st.setItem('sproxy_last_ak', result.ak);
    }
  } catch (e) { /* 隐私模式等：跳过持久化，不阻断流程 */ }
}

// isOwnerLike 判定登录标识是 owner 用户名还是 AK：ak- 前缀 → AK；否则视为 owner。
function isOwnerLike(id) {
  return typeof id === 'string' && !id.startsWith('ak-');
}

// ---- 注册结果渲染（纯函数，供表单提交后写入结果区） ----
// 输出：base32_secret 文本 + otpauth_uri 链接 + admin 提示 + QR 挂载点（id="qr-register"）。
function renderRegisterResultHtml(data) {
  const d = data || {};
  let html = '';
  // **简单 AK/SK 模式**（服务端 `registration.force_totp=false`，默认）：register 返回
  // `{ak, sk, skey_id}`，**没有** base32_secret/otpauth_uri。此前一律按 TOTP 渲染 ⇒
  // 页面显示空的「TOTP 密钥 —」并宣称“用上方密钥…动态码登录”，而**只返回一次的 SK 被丢弃**
  // ⇒ 新用户的账号当场变成不可登录的死凭据（2026-12-14 空配置实测）。现在按响应分流。
  if (d.sk) {
    html += '<div class="login-result-block">';
    html += registerFieldHtml('AccessKey（请妥善保存）', d.ak);
    if (d.admin) {
      html += '<p style="margin:8px 0 4px;font-size:13px;color:var(--btn-success-hover);">您是首个注册用户，将成为管理员</p>';
    }
    html += registerFieldHtml('Secret（只显示这一次，请立即备份）', d.sk);
    html += registerFieldHtml('Key ID（登录必填）', d.skey_id);
    html += '<p style="margin:8px 0 0;font-size:12px;color:var(--text-muted);">简单 AK/SK 模式（服务端未开启 force_totp）：凭据已自动保存到本浏览器；关闭后重新登录需填写上面的 Secret 与 Key ID。</p>';
    html += '</div>';
    return html;
  }
  html += '<div class="login-result-block">';
  html += registerFieldHtml('AccessKey（请妥善保存）', d.ak);
  if (d.admin) {
    html += '<p style="margin:8px 0 4px;font-size:13px;color:var(--btn-success-hover);">您是首个注册用户，将成为管理员</p>';
  }
  html += registerFieldHtml('TOTP 密钥（Base32，请录入 Authenticator）', d.base32_secret);
  if (d.otpauth_uri) {
    html += '<p style="margin:8px 0 4px;font-size:13px;color:var(--text-secondary);">otpauth 链接</p>';
    // 防御性 scheme 校验：仅 otpauth:// 渲染为可点击链接；其它（异常/被篡改数据）输出纯文本防钓鱼/XSS。
    if (String(d.otpauth_uri).slice(0, 11) === 'otpauth://') {
      html += '<a href="' + htmlEsc(d.otpauth_uri) + '" target="_blank" rel="noopener" style="font-size:13px;word-break:break-all;">' + htmlEsc(d.otpauth_uri) + '</a>';
    } else {
      html += '<span style="font-size:13px;word-break:break-all;">' + htmlEsc(d.otpauth_uri) + '</span>';
    }
  }
  html += '<div id="qr-register" style="margin-top:8px;"></div>';
  html += '<p style="margin:8px 0 0;font-size:12px;color:var(--text-muted);">注册完成，请使用上方密钥在身份验证器中添加账号，然后切到「登录」标签用动态码登录。</p>';
  html += '</div>';
  return html;
}

// registerFieldHtml 渲染「标签 + 单行可复制代码块」（空值显示 —，避免空白让人以为渲染失败）。
function registerFieldHtml(label, value) {
  return '<p style="margin:8px 0 4px;font-size:13px;color:var(--text-secondary);">' + htmlEsc(label) + '</p>' +
    '<code style="display:block;padding:8px;background:var(--bg-hover);border-radius:4px;font-size:13px;word-break:break-all;">' + htmlEsc(value || '—') + '</code>';
}

// loopbackRegisterOrigin 返回“服务器本机”上的同步地址（127.0.0.1 + 当前端口）。
// 浏览器在远程主机上，location.host 是远程地址；首注册回环要求只能在本机做。
function loopbackRegisterOrigin(loc) {
  var l = loc || (typeof location !== 'undefined' ? location : null);
  var proto = (l && l.protocol) ? l.protocol : 'https:';
  var port = (l && l.port) ? l.port : '';
  return proto + '//127.0.0.1' + (port ? ':' + port : '');
}

// renderLoopbackHelpHtml 首次注册被回环门禁拒绝时的**可执行指引**（纯函数，Node 可测）。
//
// 背景（2026-12-15 空配置实测）：远程浏览器首注册只能看到“首个 admin 注册仅限回环”——既没说
// 什么是回环、也没说要怎么做，新人直接卡死。这里给出两条路径（本机浏览器 / 本机 curl）和
// 后续如何把凭据填回表单。
function renderLoopbackHelpHtml(owner, loc) {
  const base = loopbackRegisterOrigin(loc);
  const uiUrl = base + '/ui/';
  const payload = JSON.stringify({ owner: String(owner || '') });
  // shell 单引号转义（payload 里可能有单引号），避免复制粘贴后命令被截断。
  const shPayload = payload.replace(/'/g, "'\\''");
  const cmd = "curl -sk -X POST " + base + '/api/credentials/register -H \'Content-Type: application/json\' -d \'' + shPayload + "'";
  let html = '<div class="login-result-block">';
  html += '<p style="margin:4px 0;font-size:13px;color:var(--text-secondary);">首次注册必须在 <b>运行 sproxy 的机器本机</b>完成（安全限制：防止远程抢占管理员）。</p>';
  html += '<p style="margin:8px 0 4px;font-size:13px;">① 在该机器上打开管理页注册：</p>';
  html += '<code style="display:block;padding:8px;background:var(--bg-hover);border-radius:4px;font-size:13px;word-break:break-all;">' + htmlEsc(uiUrl) + '</code>';
  html += '<p style="margin:8px 0 4px;font-size:13px;">② 或在该机器上执行：</p>';
  html += '<code style="display:block;padding:8px;background:var(--bg-hover);border-radius:4px;font-size:12px;word-break:break-all;white-space:pre-wrap;">' + htmlEsc(cmd) + '</code>';
  html += '<p style="margin:8px 0 0;font-size:12px;color:var(--text-muted);">返回的 ak / sk / skey_id 分别填入 AccessKey / Secret / Key ID，再点「保存」。若服务监听其它端口，请替换 127.0.0.1 后的端口。</p>';
  html += '</div>';
  return html;
}

// ---- DOM 集成（浏览器；Node require 时 document 未定义则跳过绑定） ----
if (typeof document !== 'undefined') {
  document.addEventListener('DOMContentLoaded', function () {
    var loginBtn = document.getElementById('login-btn');
    if (loginBtn) loginBtn.addEventListener('click', function () { openLoginModal(); });
    var closeBtn = document.getElementById('login-close-btn');
    if (closeBtn) closeBtn.addEventListener('click', function () { closeLoginModal(); });
    var loginTab = document.getElementById('login-tab');
    if (loginTab) loginTab.addEventListener('click', function () { switchLoginTab('login'); });
    var registerTab = document.getElementById('register-tab');
    if (registerTab) registerTab.addEventListener('click', function () { switchLoginTab('register'); });
    var doLoginBtn = document.getElementById('do-login-btn');
    if (doLoginBtn) doLoginBtn.addEventListener('click', function () { void doLogin(); });
    // FF1：登录表单 Enter 提交（键盘可访问性）——onsubmit 返回 false 已阻默认刷新，
    // 这里再显式 preventDefault + 调 doLogin（按钮与表单共用同一入口，避免重复触发）。
    var loginForm = document.getElementById('login-form');
    if (loginForm) loginForm.addEventListener('submit', function (e) {
      e.preventDefault();
      void doLogin();
    });
    var doRegisterBtn = document.getElementById('do-register-btn');
    if (doRegisterBtn) doRegisterBtn.addEventListener('click', function () { void doRegister(); });
  });
}

function openLoginModal() {
  var modal = document.getElementById('login-modal');
  if (!modal) return;
  modal.style.display = 'flex';
  switchLoginTab('login');
  // 最近 AK 记忆（S3）：sproxy_last_ak 预填 AK 输入框
  try {
    var last = sessionStorage.getItem('sproxy_last_ak');
    var akInput = document.getElementById('login-ak');
    if (last && akInput && !akInput.value) akInput.value = last;
  } catch (e) { /* ignore */ }
}

function closeLoginModal() {
  var modal = document.getElementById('login-modal');
  if (modal) modal.style.display = 'none';
}

// applyTabStyle(el, active) → tab 激活态样式（激活高亮/文字色，未激活透明下划线/次级文字色）。
function applyTabStyle(el, active) {
  if (!el) return;
  el.style.borderBottomColor = active ? 'var(--tab-active)' : 'transparent';
  el.style.color = active ? 'var(--text-primary)' : 'var(--text-secondary)';
}

function switchLoginTab(tab) {
  var loginPanel = document.getElementById('login-panel');
  var registerPanel = document.getElementById('register-panel');
  var loginTab = document.getElementById('login-tab');
  var registerTab = document.getElementById('register-tab');
  if (loginPanel) loginPanel.style.display = tab === 'login' ? 'block' : 'none';
  if (registerPanel) registerPanel.style.display = tab === 'register' ? 'block' : 'none';
  applyTabStyle(loginTab, tab === 'login');
  applyTabStyle(registerTab, tab === 'register');
}

// 渲染二维码（委托 sproxyQR.renderToMatrix → 内联 SVG）。
function renderQRInto(el, otpauthUri) {
  if (!el) return;
  try {
    if (typeof sproxyQR !== 'undefined' && sproxyQR.renderToSVG) {
      el.innerHTML = sproxyQR.renderToSVG(otpauthUri);
      return;
    }
    if (typeof sproxyQR !== 'undefined' && sproxyQR.renderToMatrix) {
      const m = sproxyQR.renderToMatrix(otpauthUri);
      // 退路：像素网格
      let h = '<div style="display:grid;grid-template-columns:repeat(' + m.length + ',4px);gap:0;">';
      for (const row of m) {
        for (const cell of row) h += '<div style="width:4px;height:4px;background:' + (cell ? '#000' : '#fff') + ';"></div>';
      }
      h += '</div>';
      el.innerHTML = h;
    }
  } catch (e) { /* QR 渲染失败不阻断注册结果展示 */ }
}

async function doRegister() {
  var ownerInput = document.getElementById('register-owner');
  var resultEl = document.getElementById('register-result');
  var btn = document.getElementById('do-register-btn');
  if (!ownerInput || !resultEl) return;
  var owner = ownerInput.value.trim();
  if (!owner) { showToast('请输入注册用户名（owner）', 'warning'); return; }
  if (btn) { btn.disabled = true; btn.textContent = '注册中...'; }
  try {
    var data = await registerTOTPByCore({}, owner);
    resultEl.innerHTML = renderRegisterResultHtml(data);
    // 简单 AK/SK 模式：**立即落盘到本浏览器**（SK 只返回一次，不自动保存就永久丢失）。
    if (data && data.sk) {
      if (typeof applyWebLoginKeys === 'function') {
        applyWebLoginKeys(data.ak, data.sk, data.skey_id || '');
        showToast('注册成功：凭据已保存并生效（请备份 Secret 与 Key ID）', 'success');
        // **不自动关闭弹窗**：上方是一次性 Secret/Key ID 的唯一展示处，关掉就抄不到了
        //（有效凭据已保存，用户可随时关闭后继续）。
        if (typeof refreshAfterAuth === 'function') void refreshAfterAuth();
        else if (typeof refreshList === 'function') void refreshList();
      } else {
        // 无 app.js 的兜底：留在弹窗里让用户手动抄录（不关闭，避免丢失一次性 Secret）。
        showToast('注册成功：请手动保存 Secret 与 Key ID（刷新后无法再次查看）', 'warning');
        switchLoginTab('register');
      }
      return;
    }
    renderQRInto(document.getElementById('qr-register'), data.otpauth_uri || '');
    switchLoginTab('register');
    if (data.admin) {
      showToast('注册成功：您是首个注册用户，将成为管理员', 'success');
    } else {
      showToast('注册成功，请用密钥添加 TOTP 账号', 'success');
    }
  } catch (e) {
    if (e && e.status === 403 && /回环|loopback/i.test(e.message || '')) {
      resultEl.innerHTML = renderLoopbackHelpHtml(owner, typeof location !== 'undefined' ? location : null);
      showToast('首次注册仅限服务器本机完成（见下方指引）', 'warning');
    } else {
      resultEl.innerHTML = '<div class="empty-msg" style="color:var(--text-danger);">注册失败: ' + htmlEsc(e.message) + '</div>';
    }
  } finally {
    if (btn) { btn.disabled = false; btn.textContent = '注册'; }
  }
}

async function doLogin() {
  var ownerInput = document.getElementById('login-owner');
  var akInput = document.getElementById('login-ak');
  var codeInput = document.getElementById('login-code');
  var resultEl = document.getElementById('login-result');
  var btn = document.getElementById('do-login-btn');
  if (!akInput || !codeInput || !resultEl) return;
  var owner = ownerInput ? ownerInput.value.trim() : '';
  var ak = akInput.value.trim();
  var code = codeInput.value.trim();
  if ((!ak && !owner) || !code) { showToast('请输入用户名/AccessKey 与动态码', 'warning'); return; }
  var loginId = owner || ak;
  if (btn) { btn.disabled = true; btn.textContent = '登录中...'; }
  try {
    var res = await loginTOTPByCore({}, loginId, code, 'web');
    resultEl.innerHTML = '<div style="padding:8px 0;font-size:13px;color:var(--btn-success-hover);">登录成功，会话已建立（expires ' + htmlEsc(res.sessionExpiresAt || '-') + '）</div>';
    closeLoginModal();
    showToast('登录成功，凭据已生效', 'success');
    // 凭据生效后必须**同时**刷新卷下拉与列表（缺陷修复，2026-10-21）：下拉只在
    // DOMContentLoaded 初始化一次，登录前那次 /api/volumes 是 401 ⇒ 运行时创建的卷
    // （如 secretdata vault）不会出现在「过滤卷」里。refreshAfterAuth 内部先刷新两个
    // 卷下拉再刷新列表；旧版页面（无该函数）回落到仅刷新列表。
    if (typeof refreshAfterAuth === 'function') void refreshAfterAuth();
    else if (typeof refreshList === 'function') void refreshList();
  } catch (e) {
    resultEl.innerHTML = '<div class="empty-msg" style="color:var(--text-danger);">登录失败: ' + htmlEsc(e.message) + '</div>';
  } finally {
    if (btn) { btn.disabled = false; btn.textContent = '登录'; }
  }
}

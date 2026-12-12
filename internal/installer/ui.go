package installer

const indexHTML = `<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Atrium 部署控制台</title>
<link rel="stylesheet" href="/style.css">
</head>
<body>
<header class="top">
  <div class="brand">
    <span class="mark">A</span>
    <div>
      <h1>Atrium 部署控制台</h1>
      <p id="meta" class="muted">正在读取环境信息…</p>
    </div>
  </div>
  <div class="status"><span id="dot" class="dot idle"></span><span id="statusText">空闲</span></div>
</header>

<main>
  <nav class="steps" aria-label="部署步骤">
    <div class="step active" data-step="1"><b>1</b><span>环境检查</span></div>
    <div class="step" data-step="2"><b>2</b><span>安装选项</span></div>
    <div class="step" data-step="3"><b>3</b><span>执行部署</span></div>
    <div class="step" data-step="4"><b>4</b><span>完成</span></div>
  </nav>

  <section id="panel-check" class="panel">
    <div class="panel-head">
      <div>
        <h2>环境检查</h2>
        <p class="muted">确认主机具备部署条件。检查只读取本机状态，不修改任何内容。</p>
      </div>
      <button id="recheck" class="btn ghost">重新检查</button>
    </div>
    <div id="checks" class="checks"><div class="skeleton">正在检查 Docker、Compose、OpenSSL、目录与端口…</div></div>
    <div class="actions">
      <button id="toForm" class="btn primary" disabled>下一步：安装选项</button>
    </div>
  </section>

  <section id="panel-form" class="panel hidden">
    <div class="panel-head">
      <div>
        <h2>安装选项</h2>
        <p class="muted">部署脚本会生成密钥、准备数据库、创建租户与管理员。所有选择都可以在部署后通过管理控制台调整。</p>
      </div>
      <button id="backToCheck" class="btn ghost">返回检查</button>
    </div>

    <div id="formErrors" class="errors hidden"></div>
    <div id="existingNotice" class="notice hidden"></div>

    <fieldset class="field">
      <legend>部署方式</legend>
      <div class="modes">
        <label class="mode">
          <input type="radio" name="mode" value="core" checked>
          <span class="mode-body"><strong>标准部署</strong><small>账号服务器与 PostgreSQL，含管理控制台与自助服务。</small></span>
        </label>
        <label class="mode">
          <input type="radio" name="mode" value="matrix">
          <span class="mode-body"><strong>接入 Matrix</strong><small>增加同步服务，把组织账号映射到 Matrix 用户、房间与权限。</small></span>
        </label>
        <label class="mode" id="archiveMode">
          <input type="radio" name="mode" value="archive">
          <span class="mode-body"><strong>Matrix 与归档</strong><small>在接入 Matrix 的基础上增加组织归档参与者，提供合规检索。Windows 原生部署不包含此项。</small></span>
        </label>
      </div>
    </fieldset>

    <div id="windowsFields" class="hidden">
      <div class="grid">
        <label class="field" id="dataDirField">
          <span>数据目录</span>
          <input id="data_dir" name="data_dir" autocomplete="off" spellcheck="false" placeholder="/var/lib/atrium">
          <small class="hint">配置、证书、签名密钥与日志都保存在这里；安装界面会创建 atrium 系统用户并限制访问权限。</small>
        </label>
      </div>

      <fieldset class="field" id="databaseSimple">
        <legend>PostgreSQL</legend>
        <div class="grid">
          <label class="field">
            <span>地址</span>
            <input id="db_host" name="db_host" value="127.0.0.1" autocomplete="off" spellcheck="false">
          </label>
          <label class="field">
            <span>端口</span>
            <input id="db_port" name="db_port" type="number" min="1" max="65535" value="5432" autocomplete="off">
          </label>
          <label class="field">
            <span>管理员账号</span>
            <input id="db_user" name="db_user" value="postgres" autocomplete="username" spellcheck="false">
          </label>
          <label class="field">
            <span>管理员口令</span>
            <input id="db_password" name="db_password" type="password" autocomplete="current-password">
          </label>
        </div>
        <small class="hint">需要 PostgreSQL 12 及以上。安装程序会自动创建名为 atrium 的数据库；账号需要具备创建数据库的权限。</small>
      </fieldset>

      <label class="field hidden" id="databaseAdvanced">
        <span>PostgreSQL 连接串</span>
        <input id="database_url" name="database_url" autocomplete="off" spellcheck="false" placeholder="postgres://atrium:口令@127.0.0.1:5432/atrium?sslmode=disable">
        <small class="hint">高级模式：自行指定数据库名、SSL 与其他连接参数；不会自动创建数据库。</small>
      </label>

      <div class="actions">
        <button id="testDatabase" class="btn ghost" type="button">测试连接</button>
        <span id="dbResult" class="muted"></span>
      </div>

      <label class="inline"><input id="database_advanced" type="checkbox"> 高级数据库配置</label>
    </div>

    <div class="grid">
      <label class="field">
        <span>站点域名</span>
        <input id="domain" name="domain" autocomplete="off" spellcheck="false" placeholder="id.example.com" required>
        <small class="hint">用于签发者与访问地址，不要填写协议或路径。</small>
      </label>
      <label class="field" id="matrixServerField">
        <span>Matrix 服务器名称</span>
        <input id="matrix_server_name" name="matrix_server_name" autocomplete="off" spellcheck="false" placeholder="matrix.id.example.com">
        <small class="hint">留空时使用 matrix.站点域名。</small>
      </label>
    </div>

    <fieldset class="field">
      <legend>HTTPS 证书</legend>
      <label class="inline"><input type="radio" name="tls_mode" value="self_signed" checked> 生成自签名证书（试用与内网）</label>
      <label class="inline"><input type="radio" name="tls_mode" value="upload"> 使用已有证书（证书与私钥 PEM）</label>
      <label class="inline" id="pfxOption"><input type="radio" name="tls_mode" value="pfx"> 使用 Windows 证书（PFX）</label>
      <div id="pfxFiles" class="grid hidden">
        <label class="field">
          <span>PFX 文件</span>
          <input id="tls_pfx_file" type="file" accept=".pfx,.p12">
          <small class="hint">包含证书链与私钥的 PKCS#12 文件。</small>
        </label>
        <label class="field">
          <span>PFX 口令</span>
          <input id="tls_pfx_password" type="password" autocomplete="off">
          <small class="hint">没有口令时留空。</small>
        </label>
      </div>
      <div id="tlsFiles" class="grid hidden">
        <label class="field">
          <span>证书文件</span>
          <input id="tls_cert_file" type="file" accept=".pem,.crt,.cer">
          <small class="hint">包含完整证书链的 PEM 文本。</small>
        </label>
        <label class="field">
          <span>私钥文件</span>
          <input id="tls_key_file" type="file" accept=".pem,.key">
          <small class="hint">未加密的 PEM 私钥。</small>
        </label>
      </div>
    </fieldset>

    <fieldset class="field">
      <legend>管理员</legend>
      <div class="grid">
        <label class="field">
          <span>租户标识</span>
          <input id="tenant_slug" name="tenant_slug" value="default" autocomplete="off" spellcheck="false" required>
        </label>
        <label class="field">
          <span>租户名称</span>
          <input id="tenant_name" name="tenant_name" value="默认租户" autocomplete="off">
        </label>
        <label class="field">
          <span>管理员账号</span>
          <input id="admin_username" name="admin_username" value="admin" autocomplete="off" spellcheck="false" required>
        </label>
        <label class="field">
          <span>管理员邮箱</span>
          <input id="admin_email" name="admin_email" type="email" autocomplete="off" required>
        </label>
        <label class="field">
          <span>管理员初始口令</span>
          <input id="admin_password" name="admin_password" type="password" autocomplete="new-password" minlength="12" placeholder="留空则自动生成">
          <small class="hint">至少 12 位，且包含大写字母、小写字母、数字、符号中的 3 类；留空时系统生成 16 位以上口令。</small>
        </label>
      </div>
    </fieldset>

    <fieldset id="matrixFields" class="field hidden">
      <legend>Matrix 集成</legend>
      <div class="grid">
        <label class="field">
          <span>应用服务令牌</span>
          <input id="matrix_as_token" name="matrix_as_token" autocomplete="off" spellcheck="false">
        </label>
        <label class="field">
          <span>消息服务令牌</span>
          <input id="matrix_hs_token" name="matrix_hs_token" autocomplete="off" spellcheck="false">
        </label>
        <label class="field">
          <span>OIDC 回调地址</span>
          <input id="matrix_redirect_uri" name="matrix_redirect_uri" autocomplete="off" spellcheck="false" placeholder="https://matrix.example.com/oidc/callback">
        </label>
        <label class="field">
          <span>后通道登出地址（可选）</span>
          <input id="matrix_backchannel_uri" name="matrix_backchannel_uri" autocomplete="off" spellcheck="false">
        </label>
        <label class="field">
          <span>消息服务管理员令牌（可选）</span>
          <input id="matrix_admin_token" name="matrix_admin_token" autocomplete="off" spellcheck="false">
        </label>
        <label class="field" id="matrixHomeserverField">
          <span>消息服务地址</span>
          <input id="matrix_homeserver_url" name="matrix_homeserver_url" autocomplete="off" spellcheck="false" placeholder="http://127.0.0.1:8008">
        </label>
        <label class="field" id="matrixAdminURLField">
          <span>消息服务管理地址</span>
          <input id="matrix_admin_url" name="matrix_admin_url" autocomplete="off" spellcheck="false" placeholder="http://127.0.0.1:8008">
        </label>
      </div>
      <p class="hint">两个服务令牌必须不同；部署完成后会生成可直接注册的应用服务文件。</p>
    </fieldset>

    <fieldset id="archiveFields" class="field hidden">
      <legend>组织归档</legend>
      <div class="grid">
        <label class="field">
          <span>归档账号标识</span>
          <input id="archive_mxid" name="archive_mxid" autocomplete="off" spellcheck="false" placeholder="@archiver:matrix.example.com">
        </label>
        <label class="field">
          <span>归档用户标识</span>
          <input id="archive_user_id" name="archive_user_id" autocomplete="off" spellcheck="false" placeholder="@archiver:matrix.example.com">
        </label>
        <label class="field">
          <span>归档访问令牌</span>
          <input id="archive_access_token" name="archive_access_token" autocomplete="off" spellcheck="false">
        </label>
      </div>
      <p class="hint">归档参与者以普通成员身份加入加密房间，密钥由组织运维流程保管。</p>
    </fieldset>

    <div class="actions">
      <button id="startDeploy" class="btn primary">开始部署</button>
      <span class="muted">执行部署并启动服务，通常需要数分钟。</span>
    </div>
  </section>

  <section id="panel-run" class="panel hidden">
    <div class="panel-head">
      <div>
        <h2 id="runTitle">正在部署</h2>
        <p id="runStep" class="muted">准备配置…</p>
      </div>
      <button id="cancelDeploy" class="btn danger">取消部署</button>
    </div>
    <div class="bar"><div id="barFill" class="bar-fill"></div></div>
    <pre id="log" class="log" aria-live="polite"></pre>
    <div class="actions">
      <button id="retryDeploy" class="btn ghost hidden">返回修改</button>
    </div>
  </section>

  <section id="panel-done" class="panel hidden">
    <div class="panel-head">
      <div>
        <h2>部署完成</h2>
        <p class="muted">凭据只显示一次，请立即保存到密码管理器。</p>
      </div>
      <span class="badge ok">已完成</span>
    </div>
    <div id="result" class="result"></div>
    <div class="actions">
      <a id="openConsole" class="btn primary" href="#" target="_blank" rel="noopener">打开管理控制台</a>
      <a id="downloadBootstrap" class="btn ghost" href="/api/bootstrap">下载 bootstrap.json</a>
      <button id="again" class="btn ghost">再次部署</button>
    </div>
    <div id="nextSteps" class="next"></div>
  </section>
</main>

<footer class="foot">本界面只监听回环地址，所有操作在本机执行。关闭页面不会中断部署。</footer>
<script src="/app.js"></script>
</body>
</html>
`

const styleCSS = `:root {
  color-scheme: light dark;
  --bg: #f6f4ef;
  --surface: #fffdf8;
  --surface-alt: #f0ece4;
  --text: #211f1a;
  --muted: #6b665c;
  --border: #dcd6c9;
  --accent: #3b6ef5;
  --accent-strong: #2a55c7;
  --ok: #1f8f5f;
  --warn: #a96a12;
  --fail: #c0392b;
  --shadow: 0 18px 40px rgba(33, 31, 26, 0.08);
  --mono: ui-monospace, SFMono-Regular, Menlo, Consolas, "Liberation Mono", monospace;
}
@media (prefers-color-scheme: dark) {
  :root {
    --bg: #14161a;
    --surface: #1c1f24;
    --surface-alt: #23272e;
    --text: #ece8df;
    --muted: #a6a093;
    --border: #343941;
    --accent: #7aa2ff;
    --accent-strong: #a5c0ff;
    --ok: #57c98c;
    --warn: #e0a94e;
    --fail: #ff7d6e;
    --shadow: 0 18px 40px rgba(0, 0, 0, 0.35);
  }
}
* { box-sizing: border-box; }
body {
  margin: 0;
  min-height: 100vh;
  background: radial-gradient(1200px 600px at 10% -10%, color-mix(in oklab, var(--accent) 12%, transparent), transparent), var(--bg);
  color: var(--text);
  font: 15px/1.55 "Segoe UI", "Noto Sans SC", system-ui, -apple-system, sans-serif;
}
h1, h2, h3 { margin: 0; font-weight: 650; letter-spacing: -0.01em; }
h1 { font-size: 20px; }
h2 { font-size: 24px; }
p { margin: 0; }
.muted { color: var(--muted); }
.hidden { display: none !important; }
.top {
  display: flex; align-items: center; justify-content: space-between; gap: 20px;
  max-width: 1080px; margin: 0 auto; padding: 28px 24px 12px;
}
.brand { display: flex; align-items: center; gap: 14px; }
.mark {
  display: grid; place-items: center; width: 44px; height: 44px; border-radius: 13px;
  background: linear-gradient(145deg, var(--accent), var(--accent-strong)); color: #fff;
  font: 700 22px/1 "Georgia", serif; box-shadow: var(--shadow);
}
.brand p { margin-top: 3px; font-size: 13px; }
.status { display: flex; align-items: center; gap: 8px; font-size: 13px; color: var(--muted); }
.dot { width: 9px; height: 9px; border-radius: 50%; background: var(--muted); }
.dot.running { background: var(--accent); animation: pulse 1.4s ease-in-out infinite; }
.dot.ok { background: var(--ok); }
.dot.fail { background: var(--fail); }
@keyframes pulse { 50% { opacity: 0.35; } }
main { max-width: 1080px; margin: 0 auto; padding: 8px 24px 48px; }
.steps { display: flex; gap: 10px; margin: 14px 0 22px; flex-wrap: wrap; }
.step {
  display: flex; align-items: center; gap: 9px; padding: 8px 14px; border-radius: 999px;
  border: 1px solid var(--border); color: var(--muted); background: var(--surface); font-size: 13px;
}
.step b { display: grid; place-items: center; width: 20px; height: 20px; border-radius: 50%; background: var(--surface-alt); font-size: 11px; }
.step.active { color: var(--text); border-color: var(--accent); }
.step.active b { background: var(--accent); color: #fff; }
.step.done { color: var(--ok); border-color: color-mix(in oklab, var(--ok) 40%, var(--border)); }
.step.done b { background: var(--ok); color: #fff; }
.panel {
  background: var(--surface); border: 1px solid var(--border); border-radius: 20px;
  padding: 26px; box-shadow: var(--shadow);
}
.panel-head { display: flex; align-items: flex-start; justify-content: space-between; gap: 18px; margin-bottom: 20px; }
.panel-head p { margin-top: 6px; max-width: 680px; }
.checks { display: grid; gap: 10px; }
.check {
  display: grid; grid-template-columns: 28px 1fr auto; gap: 12px; align-items: start;
  padding: 13px 15px; border: 1px solid var(--border); border-radius: 13px; background: var(--surface-alt);
}
.check-icon { font: 700 15px/28px var(--mono); text-align: center; border-radius: 9px; color: #fff; }
.check.ok .check-icon { background: var(--ok); }
.check.warn .check-icon { background: var(--warn); }
.check.fail .check-icon { background: var(--fail); }
.check-label { font-weight: 600; }
.check-detail { margin-top: 2px; font-size: 13px; color: var(--muted); overflow-wrap: anywhere; }
.tag { font-size: 11px; padding: 3px 8px; border-radius: 999px; background: color-mix(in oklab, var(--muted) 16%, transparent); color: var(--muted); white-space: nowrap; }
.tag.required { color: var(--fail); background: color-mix(in oklab, var(--fail) 14%, transparent); }
.skeleton { padding: 24px; border: 1px dashed var(--border); border-radius: 13px; color: var(--muted); }
.actions { display: flex; align-items: center; gap: 12px; margin-top: 22px; flex-wrap: wrap; }
.btn {
  appearance: none; border: 1px solid transparent; border-radius: 11px; padding: 10px 18px;
  font: inherit; font-weight: 600; cursor: pointer; text-decoration: none; display: inline-flex; align-items: center; gap: 8px;
  transition: transform 0.08s ease, background 0.15s ease;
}
.btn:active { transform: translateY(1px); }
.btn.primary { background: var(--accent); color: #fff; }
.btn.primary:hover { background: var(--accent-strong); }
.btn.ghost { background: transparent; border-color: var(--border); color: var(--text); }
.btn.ghost:hover { background: var(--surface-alt); }
.btn.danger { background: transparent; border-color: color-mix(in oklab, var(--fail) 55%, var(--border)); color: var(--fail); }
.btn:disabled { opacity: 0.5; cursor: not-allowed; }
.field { border: 0; padding: 0; margin: 0 0 22px; min-width: 0; }
.field legend { font-weight: 650; padding: 0; margin-bottom: 10px; }
.field > span { display: block; font-weight: 600; font-size: 13px; margin-bottom: 6px; }
.grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(250px, 1fr)); gap: 16px; }
input[type="text"], input[type="email"], input[type="password"], input[type="url"], input:not([type]), select {
  width: 100%; padding: 10px 12px; border-radius: 10px; border: 1px solid var(--border);
  background: var(--surface-alt); color: var(--text); font: inherit;
}
input:focus { outline: 2px solid color-mix(in oklab, var(--accent) 45%, transparent); outline-offset: 1px; border-color: var(--accent); }
input.invalid { border-color: var(--fail); }
.hint { display: block; margin-top: 6px; font-size: 12px; color: var(--muted); }
.wide { grid-column: 1 / -1; }
.field .btn { margin-top: 10px; }
.db-ok { color: var(--ok); margin-left: 10px; font-size: 13px; }
.db-fail { color: var(--fail); margin-left: 10px; font-size: 13px; }
.modes { display: grid; grid-template-columns: repeat(auto-fit, minmax(220px, 1fr)); gap: 12px; }
.mode {
  display: flex; gap: 10px; padding: 14px; border: 1px solid var(--border); border-radius: 13px;
  background: var(--surface-alt); cursor: pointer; align-items: flex-start;
}
.mode:has(input:checked) { border-color: var(--accent); box-shadow: inset 0 0 0 1px var(--accent); }
.mode-body { display: grid; gap: 3px; }
.mode-body small { color: var(--muted); font-size: 12px; line-height: 1.45; }
.inline { display: flex; align-items: center; gap: 8px; margin: 8px 0; font-size: 14px; }
.notice, .errors {
  border-radius: 12px; padding: 12px 14px; margin-bottom: 16px; font-size: 13px;
  border: 1px solid color-mix(in oklab, var(--warn) 45%, var(--border));
  background: color-mix(in oklab, var(--warn) 10%, transparent);
}
.errors { border-color: color-mix(in oklab, var(--fail) 45%, var(--border)); background: color-mix(in oklab, var(--fail) 9%, transparent); }
.errors ul { margin: 6px 0 0; padding-left: 20px; }
.bar { height: 6px; border-radius: 999px; background: var(--surface-alt); overflow: hidden; }
.bar-fill { width: 34%; height: 100%; background: linear-gradient(90deg, var(--accent), var(--accent-strong)); border-radius: 999px; animation: slide 1.6s ease-in-out infinite; }
@keyframes slide { 0% { transform: translateX(-60%); } 100% { transform: translateX(220%); } }
.log {
  margin: 18px 0 0; padding: 16px; min-height: 240px; max-height: 380px; overflow: auto;
  border-radius: 14px; background: #0f1115; color: #d7dde7; font: 12px/1.6 var(--mono);
  border: 1px solid #262b33; white-space: pre-wrap; overflow-wrap: anywhere;
}
.log .line { display: block; }
.result { display: grid; gap: 14px; }
.result-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(230px, 1fr)); gap: 12px; }
.result-item { padding: 13px 15px; border: 1px solid var(--border); border-radius: 12px; background: var(--surface-alt); }
.result-item .label { font-size: 12px; color: var(--muted); margin-bottom: 4px; }
.result-item .value { font: 600 14px/1.45 var(--mono); overflow-wrap: anywhere; }
.copy { margin-top: 8px; padding: 0; border: 0; background: none; color: var(--accent); font: inherit; font-size: 12px; cursor: pointer; }
.badge { font-size: 12px; padding: 5px 10px; border-radius: 999px; }
.badge.ok { color: var(--ok); background: color-mix(in oklab, var(--ok) 14%, transparent); }
.next { margin-top: 20px; padding: 16px 18px; border-radius: 13px; background: var(--surface-alt); border: 1px solid var(--border); }
.next h3 { font-size: 14px; margin-bottom: 8px; }
.next ul { margin: 0; padding-left: 20px; display: grid; gap: 6px; font-size: 13px; color: var(--muted); }
.foot { max-width: 1080px; margin: 0 auto; padding: 0 24px 40px; color: var(--muted); font-size: 12px; }
@media (max-width: 640px) {
  .top { padding: 18px 16px 8px; }
  main { padding: 8px 16px 32px; }
  .panel { padding: 18px; border-radius: 16px; }
  .panel-head { flex-direction: column; }
}
`

const appJS = `(function () {
  "use strict";

  var state = { token: "", answers: {}, target: "docker", platform: "", jobState: "idle", logNext: 0, timer: null, tlsCert: "", tlsKey: "", pfxBase64: "", busy: false };

  function el(id) { return document.getElementById(id); }
  function all(selector) { return Array.prototype.slice.call(document.querySelectorAll(selector)); }
  function show(node) { node.classList.remove("hidden"); }
  function hide(node) { node.classList.add("hidden"); }

  function api(path, options) {
    options = options || {};
    options.headers = options.headers || {};
    if (state.token) { options.headers["X-Installer-Token"] = state.token; }
    return fetch(path, options);
  }

  function text(tag, className, content) {
    var node = document.createElement(tag);
    if (className) { node.className = className; }
    if (content !== undefined) { node.textContent = content; }
    return node;
  }

  function setStep(step) {
    all(".step").forEach(function (node) {
      var index = Number(node.getAttribute("data-step"));
      node.classList.toggle("active", index === step);
      node.classList.toggle("done", index < step);
    });
  }

  function setPanel(name) {
    ["check", "form", "run", "done"].forEach(function (key) {
      var panel = el("panel-" + key);
      if (key === name) { show(panel); } else { hide(panel); }
    });
    var steps = { check: 1, form: 2, run: 3, done: 4 };
    setStep(steps[name] || 1);
  }

  function setStatus(kind, label) {
    var dot = el("dot");
    dot.className = "dot" + (kind ? " " + kind : "");
    el("statusText").textContent = label;
  }

  async function loadState() {
    var response = await fetch("/api/state", { cache: "no-store" });
    if (!response.ok) { throw new Error("读取安装状态失败"); }
    var data = await response.json();
    state.token = data.token;
    state.answers = data.answers;
    state.target = data.target || "docker";
    state.platform = data.platform || "";
    var targetLabels = { windows: "Windows 服务", systemd: "systemd 服务", docker: "Docker Compose", setup: "首次安装" };
    var targetLabel = targetLabels[state.target] || state.target;
    el("meta").textContent = (data.deploy_dir || data.bundle_dir) + " · " + targetLabel + " · " + (data.existing ? "检测到现有配置" : "全新安装");
    if (data.existing) {
      var notice = el("existingNotice");
      notice.textContent = "检测到现有部署：将沿用数据库口令与签名密钥，只更新站点与集成参数。数据库数据会保留。";
      show(notice);
    }
    fillForm(data.answers);
    await checkEnvironment();
    await resumeJob();
  }

  function fillForm(answers) {
    var mode = answers.mode || "core";
    var radio = document.querySelector('input[name="mode"][value="' + mode + '"]');
    if (radio) { radio.checked = true; }
    el("domain").value = answers.domain || "";
    el("matrix_server_name").value = answers.matrix_server_name || "";
    el("data_dir").value = answers.data_dir || "";
    fillDatabase(answers.database_url || "");
    el("matrix_homeserver_url").value = answers.matrix_homeserver_url || "";
    el("matrix_admin_url").value = answers.matrix_admin_url || "";
    el("tenant_slug").value = answers.tenant_slug || "default";
    el("tenant_name").value = answers.tenant_name || "";
    el("admin_username").value = answers.admin_username || "admin";
    el("admin_email").value = answers.admin_email || "";
    el("matrix_as_token").value = answers.matrix_as_token || "";
    el("matrix_hs_token").value = answers.matrix_hs_token || "";
    el("matrix_redirect_uri").value = answers.matrix_redirect_uri || "";
    el("matrix_backchannel_uri").value = answers.matrix_backchannel_uri || "";
    el("matrix_admin_token").value = answers.matrix_admin_token || "";
    el("archive_mxid").value = answers.archive_mxid || "";
    el("archive_user_id").value = answers.archive_user_id || "";
    el("archive_access_token").value = answers.archive_access_token || "";
    updateVisibility();
  }

  function fillDatabase(value) {
    el("database_url").value = value;
    if (!value) { return; }
    try {
      var parsed = new URL(value);
      if (parsed.protocol !== "postgres:" && parsed.protocol !== "postgresql:") { return; }
      el("db_host").value = parsed.hostname;
      el("db_port").value = parsed.port || "5432";
      el("db_user").value = decodeURIComponent(parsed.username || "postgres");
      el("db_password").value = decodeURIComponent(parsed.password || "");
      var plain = parsed.pathname === "/atrium" && (!parsed.search || parsed.search === "?sslmode=disable");
      el("database_advanced").checked = !plain;
    } catch (error) {
      el("database_advanced").checked = true;
    }
  }

  function currentDatabaseURL() {
    if (el("database_advanced").checked) {
      return answerValue("database_url");
    }
    var host = answerValue("db_host") || "127.0.0.1";
    var port = answerValue("db_port") || "5432";
    var user = answerValue("db_user");
    var password = el("db_password").value;
    if (!user || !password) { return ""; }
    return "postgres://" + encodeURIComponent(user) + ":" + encodeURIComponent(password) +
      "@" + host + ":" + port + "/atrium?sslmode=disable";
  }

  function databaseAutoCreate() {
    return !el("database_advanced").checked;
  }

  function selectedMode() {
    var checked = document.querySelector('input[name="mode"]:checked');
    return checked ? checked.value : "core";
  }

  function updateVisibility() {
    var windows = state.platform === "windows";
    var native = windows || state.target === "systemd" || state.target === "setup";
    var setup = state.target === "setup";
    var mode = selectedMode();
    el("windowsFields").classList.toggle("hidden", !native);
    el("dataDirField").classList.toggle("hidden", setup);
    el("archiveMode").classList.toggle("hidden", windows);
    if (windows && mode === "archive") {
      document.querySelector('input[name="mode"][value="matrix"]').checked = true;
      mode = "matrix";
    }
    el("matrixFields").classList.toggle("hidden", mode === "core");
    el("archiveFields").classList.toggle("hidden", mode !== "archive");
    el("matrixServerField").classList.toggle("hidden", mode === "core");
    el("pfxOption").classList.toggle("hidden", !windows);
    var tls = document.querySelector('input[name="tls_mode"]:checked');
    var tlsValue = tls ? tls.value : "self_signed";
    el("tlsFiles").classList.toggle("hidden", tlsValue !== "upload");
    el("pfxFiles").classList.toggle("hidden", tlsValue !== "pfx");
    el("matrixHomeserverField").classList.toggle("hidden", state.target === "docker" || mode === "core");
    el("matrixAdminURLField").classList.toggle("hidden", state.target === "docker" || mode === "core");
    var databaseAdvanced = el("database_advanced").checked;
    el("databaseSimple").classList.toggle("hidden", databaseAdvanced);
    el("databaseAdvanced").classList.toggle("hidden", !databaseAdvanced);
  }

  function renderChecks(report) {
    var container = el("checks");
    container.textContent = "";
    report.checks.forEach(function (check) {
      var row = text("div", "check " + check.status);
      row.appendChild(text("span", "check-icon", check.status === "ok" ? "✓" : check.status === "warn" ? "!" : "×"));
      var body = text("div");
      body.appendChild(text("div", "check-label", check.label));
      body.appendChild(text("div", "check-detail", check.detail));
      row.appendChild(body);
      row.appendChild(text("span", "tag" + (check.required ? " required" : ""), check.required ? "必需" : "参考"));
      container.appendChild(row);
    });
    var ok = report.ok;
    el("toForm").disabled = !ok;
    if (ok) {
      setStatus("ok", "环境就绪");
    } else {
      setStatus("fail", "环境未就绪");
    }
  }

  async function checkEnvironment() {
    el("checks").innerHTML = '<div class="skeleton">正在检查 Docker、Compose、OpenSSL、目录与端口…</div>';
    el("recheck").disabled = true;
    try {
      var response = await api("/api/preflight", { method: "POST", headers: { "Content-Type": "application/json" }, body: "{}" });
      var data = await response.json();
      if (!response.ok) { throw new Error(data.error || "环境检查失败"); }
      renderChecks(data.report);
      if (state.jobState !== "running") {
        setStatus(data.report.ok ? "ok" : "fail", data.report.ok ? "环境就绪" : "需要处理");
      }
    } catch (error) {
      el("checks").textContent = "";
      var failure = text("div", "check fail");
      failure.appendChild(text("span", "check-icon", "×"));
      failure.appendChild(text("div", "check-detail", String(error)));
      el("checks").appendChild(failure);
      setStatus("fail", "检查失败");
    } finally {
      el("recheck").disabled = false;
    }
  }

  function showErrors(errors) {
    var box = el("formErrors");
    box.textContent = "";
    all(".invalid").forEach(function (node) { node.classList.remove("invalid"); });
    if (!errors || !errors.length) { hide(box); return; }
    var list = document.createElement("ul");
    errors.forEach(function (error) {
      list.appendChild(text("li", "", (error.field ? error.field + "：" : "") + error.message));
      var target = document.querySelector('[name="' + error.field + '"]');
      if (target && target.classList.contains("invalid") === false && target.type !== "radio") {
        target.classList.add("invalid");
      }
    });
    box.appendChild(text("div", "", "请修正以下问题："));
    box.appendChild(list);
    show(box);
    box.scrollIntoView({ behavior: "smooth", block: "center" });
  }

  function answerValue(id) {
    var node = el(id);
    return node ? node.value.trim() : "";
  }

  function collectAnswers() {
    var answers = {
      mode: selectedMode(),
      domain: answerValue("domain"),
      matrix_server_name: answerValue("matrix_server_name"),
      tls_mode: (document.querySelector('input[name="tls_mode"]:checked') || {}).value || "self_signed",
      tls_cert_pem: "",
      tls_key_pem: "",
      tenant_slug: answerValue("tenant_slug"),
      tenant_name: answerValue("tenant_name"),
      admin_username: answerValue("admin_username"),
      admin_email: answerValue("admin_email"),
      admin_password: el("admin_password").value,
      target: state.target,
      data_dir: answerValue("data_dir"),
      database_url: currentDatabaseURL(),
      database_create: databaseAutoCreate(),
      tls_pfx_base64: "",
      tls_pfx_password: el("tls_pfx_password").value,
      matrix_homeserver_url: answerValue("matrix_homeserver_url"),
      matrix_admin_url: answerValue("matrix_admin_url"),
      matrix_as_token: answerValue("matrix_as_token"),
      matrix_hs_token: answerValue("matrix_hs_token"),
      matrix_redirect_uri: answerValue("matrix_redirect_uri"),
      matrix_backchannel_uri: answerValue("matrix_backchannel_uri"),
      matrix_admin_token: answerValue("matrix_admin_token"),
      archive_mxid: answerValue("archive_mxid"),
      archive_user_id: answerValue("archive_user_id"),
      archive_access_token: answerValue("archive_access_token")
    };
    if (answers.tls_mode === "upload") {
      answers.tls_cert_pem = state.tlsCert;
      answers.tls_key_pem = state.tlsKey;
    }
    if (answers.tls_mode === "pfx") {
      answers.tls_pfx_base64 = state.pfxBase64;
    }
    return answers;
  }

  async function startDeploy() {
    if (state.busy) { return; }
    var answers = collectAnswers();
    if (state.target !== "docker" && !answers.database_url) {
      showErrors([{ field: el("database_advanced").checked ? "database_url" : "db_password", message: "请填写数据库管理员账号与口令" }]);
      setPanel("form");
      return;
    }
    if (!window.confirm("开始部署会写入配置、执行数据库迁移并启动服务，可能持续数分钟。确认继续？")) { return; }
    state.busy = true;
    el("startDeploy").disabled = true;
    try {
      var response = await api("/api/deploy", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(answers)
      });
      var data = await response.json().catch(function () { return {}; });
      if (!response.ok) {
        if (data.errors) { showErrors(data.errors); } else { showErrors([{ field: "", message: data.error || "部署请求被拒绝" }]); }
        return;
      }
      hide(el("formErrors"));
      beginRun();
    } catch (error) {
      showErrors([{ field: "", message: String(error) }]);
    } finally {
      state.busy = false;
      el("startDeploy").disabled = false;
    }
  }

  function beginRun() {
    state.jobState = "running";
    state.logNext = 0;
    el("log").textContent = "";
    el("runTitle").textContent = "正在部署";
    el("runStep").textContent = "准备配置…";
    el("cancelDeploy").classList.remove("hidden");
    el("cancelDeploy").disabled = false;
    el("cancelDeploy").textContent = "取消部署";
    el("retryDeploy").classList.add("hidden");
    setStatus("running", "部署中");
    setPanel("run");
    pollJob();
    if (state.timer) { clearInterval(state.timer); }
    state.timer = setInterval(pollJob, 800);
  }

  async function resumeJob() {
    var response = await fetch("/api/job?from=0", { cache: "no-store" });
    if (!response.ok) { return; }
    var view = await response.json();
    if (view.state === "running") {
      beginRunFrom(view);
    } else if (view.state === "succeeded") {
      await showResult();
    } else if (view.state === "failed" || view.state === "canceled") {
      beginRunFrom(view);
      finishRun(view);
    }
  }

  function beginRunFrom(view) {
    state.jobState = "running";
    state.logNext = 0;
    el("log").textContent = "";
    setPanel("run");
    setStatus("running", "部署中");
    appendLines(view.lines || []);
    state.logNext = view.next;
    if (view.step) { el("runStep").textContent = view.step; }
    if (state.timer) { clearInterval(state.timer); }
    state.timer = setInterval(pollJob, 800);
  }

  async function pollJob() {
    try {
      var response = await fetch("/api/job?from=" + state.logNext, { cache: "no-store" });
      if (!response.ok) { return; }
      var view = await response.json();
      if (view.step) { el("runStep").textContent = view.step; }
      if (view.lines && view.lines.length) { appendLines(view.lines); }
      if (typeof view.next === "number") { state.logNext = view.next; }
      if (view.state === "succeeded") {
        stopPolling();
        await showResult();
      } else if (view.state === "failed" || view.state === "canceled") {
        finishRun(view);
      }
    } catch (error) {
      // 暂时性网络错误，继续保持轮询。
    }
  }

  function stopPolling() {
    if (state.timer) { clearInterval(state.timer); state.timer = null; }
  }

  function appendLines(lines) {
    var log = el("log");
    var pinned = log.scrollTop + log.clientHeight >= log.scrollHeight - 40;
    lines.forEach(function (line) {
      log.appendChild(text("span", "line", line));
    });
    if (pinned) { log.scrollTop = log.scrollHeight; }
  }

  function finishRun(view) {
    stopPolling();
    state.jobState = view.state;
    var failed = view.state === "failed";
    el("runTitle").textContent = failed ? "部署失败" : "部署已取消";
    el("runStep").textContent = view.error || (failed ? "请查看日志并修正后重试。" : "已按请求停止。");
    setStatus(failed ? "fail" : "idle", failed ? "部署失败" : "已取消");
    el("cancelDeploy").classList.add("hidden");
    el("retryDeploy").classList.remove("hidden");
  }

  async function showResult() {
    stopPolling();
    state.jobState = "succeeded";
    setStatus("ok", "部署完成");
    var response = await fetch("/api/result", { cache: "no-store" });
    if (!response.ok) { return; }
    var result = await response.json();
    renderResult(result);
    setPanel("done");
  }

  function resultItem(label, value, secret) {
    var item = text("div", "result-item");
    item.appendChild(text("div", "label", label));
    item.appendChild(text("div", "value", value || "—"));
    if (value) {
      var button = text("button", "copy", "复制");
      button.type = "button";
      button.addEventListener("click", function () {
        navigator.clipboard.writeText(value).then(function () {
          button.textContent = "已复制";
          setTimeout(function () { button.textContent = "复制"; }, 1500);
        });
      });
      item.appendChild(button);
    }
    return item;
  }

  function renderResult(result) {
    var container = el("result");
    container.textContent = "";
    var grid = text("div", "result-grid");
    grid.appendChild(resultItem("签发者", result.issuer));
    grid.appendChild(resultItem("租户标识", result.tenant_slug));
    grid.appendChild(resultItem("管理员账号", result.admin_username));
    if (result.admin_password) {
      grid.appendChild(resultItem("管理员初始口令", result.admin_password, true));
    } else {
      grid.appendChild(resultItem("管理员初始口令", "已存在，本次未重置"));
    }
    if (result.client_id) {
      grid.appendChild(resultItem("OIDC 客户端", result.client_id));
    }
    if (result.client_secret) {
      grid.appendChild(resultItem("客户端密钥", result.client_secret, true));
    }
    if (result.archive_api_token) {
      grid.appendChild(resultItem("归档接口令牌", result.archive_api_token, true));
    }
    container.appendChild(grid);
    var noticeText = "管理员口令来自安装选项。";
    if (!result.admin_password) {
      noticeText = "管理员已存在，本次未重置口令。";
    } else if (result.password_was_generated) {
      noticeText = "管理员口令由系统生成，只显示这一次。";
    }
    var notice = text("p", "muted", noticeText);
    container.appendChild(notice);

    el("openConsole").href = result.console_url || "#";
    var steps = el("nextSteps");
    steps.textContent = "";
    steps.appendChild(text("h3", "", "下一步"));
    var list = document.createElement("ul");
    (result.next_steps || []).forEach(function (item) { list.appendChild(text("li", "", item)); });
    steps.appendChild(list);
  }

  async function cancelDeploy() {
    if (!window.confirm("取消会停止正在执行的部署脚本；已写入的配置会保留。确认取消？")) { return; }
    el("cancelDeploy").disabled = true;
    el("cancelDeploy").textContent = "正在取消…";
    await api("/api/cancel", { method: "POST", headers: { "Content-Type": "application/json" }, body: "{}" });
  }

  function bind() {
    all('input[name="mode"]').forEach(function (node) { node.addEventListener("change", updateVisibility); });
    all('input[name="tls_mode"]').forEach(function (node) { node.addEventListener("change", updateVisibility); });
    el("database_advanced").addEventListener("change", updateVisibility);
    el("recheck").addEventListener("click", checkEnvironment);
    el("toForm").addEventListener("click", function () { setPanel("form"); });
    el("backToCheck").addEventListener("click", function () { setPanel("check"); });
    el("startDeploy").addEventListener("click", startDeploy);
    el("cancelDeploy").addEventListener("click", cancelDeploy);
    el("retryDeploy").addEventListener("click", function () { setPanel("form"); });
    el("again").addEventListener("click", function () { window.location.reload(); });
    el("domain").addEventListener("input", function () {
      var domain = el("domain").value.trim();
      var email = el("admin_email");
      if (email.value === "" || email.value === "admin@localhost") {
        email.value = domain ? "admin@" + domain : "";
      }
      if (!el("matrix_server_name").value) {
        el("matrix_server_name").placeholder = domain ? "matrix." + domain : "matrix.id.example.com";
      }
    });
    el("tls_cert_file").addEventListener("change", async function () {
      var file = this.files && this.files[0];
      if (!file) { state.tlsCert = ""; return; }
      state.tlsCert = await file.text();
    });
    el("tls_key_file").addEventListener("change", async function () {
      var file = this.files && this.files[0];
      if (!file) { state.tlsKey = ""; return; }
      state.tlsKey = await file.text();
    });
    el("tls_pfx_file").addEventListener("change", async function () {
      var file = this.files && this.files[0];
      if (!file) { state.pfxBase64 = ""; return; }
      var buffer = await file.arrayBuffer();
      var bytes = new Uint8Array(buffer);
      var binary = "";
      for (var index = 0; index < bytes.length; index++) { binary += String.fromCharCode(bytes[index]); }
      state.pfxBase64 = btoa(binary);
    });
    el("testDatabase").addEventListener("click", async function () {
      var result = el("dbResult");
      var databaseURL = currentDatabaseURL();
      if (!databaseURL) {
        result.textContent = el("database_advanced").checked ? "请填写 PostgreSQL 连接串" : "请填写管理员账号与口令";
        result.className = "db-fail";
        return;
      }
      result.textContent = "正在连接…";
      result.className = "muted";
      try {
        var response = await api("/api/database/test", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ database_url: databaseURL, database_create: databaseAutoCreate() })
        });
        var data = await response.json();
        if (!response.ok) { throw new Error(data.error || "连接失败"); }
        result.textContent = "连接成功，PostgreSQL " + data.version;
        result.className = "db-ok";
      } catch (error) {
        result.textContent = String(error.message || error);
        result.className = "db-fail";
      }
    });
  }

  document.addEventListener("DOMContentLoaded", function () {
    bind();
    loadState().catch(function (error) {
      el("meta").textContent = "读取状态失败";
      setStatus("fail", "不可用");
      el("checks").textContent = "";
      el("checks").appendChild(text("div", "check fail", String(error)));
    });
  });
})();
`

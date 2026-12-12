package httpapi

import "html/template"

const pageCSS = `
:root { color-scheme: light dark; --fg: #14161a; --muted: #5b6270; --line: #d7dbe2; --bg: #f7f8fa; --accent: #1f5eff; }
@media (prefers-color-scheme: dark) {
  :root { --fg: #e6e8ec; --muted: #9aa1ad; --line: #2a2f39; --bg: #101216; --accent: #6f95ff; }
}
* { box-sizing: border-box; }
body { margin: 0; background: var(--bg); color: var(--fg); font: 15px/1.55 system-ui, -apple-system, "Segoe UI", sans-serif; }
main { max-width: 460px; margin: 8vh auto; padding: 28px; border: 1px solid var(--line); border-radius: 14px; background: var(--bg); }
h1 { font-size: 20px; margin: 0 0 4px; }
p.muted { color: var(--muted); margin: 0 0 20px; }
label { display: block; font-size: 13px; color: var(--muted); margin: 14px 0 6px; }
input[type=text], input[type=password] { width: 100%; padding: 10px 12px; border: 1px solid var(--line); border-radius: 8px; background: transparent; color: var(--fg); font: inherit; }
button { margin-top: 18px; width: 100%; background: var(--brand, var(--accent)); padding: 11px 14px; border: 0; border-radius: 8px; background: var(--accent); color: #fff; font: inherit; cursor: pointer; }
button.secondary { background: transparent; color: var(--accent); border: 1px solid var(--line); }
code { display: block; word-break: break-all; padding: 10px; border: 1px dashed var(--line); border-radius: 8px; font-size: 13px; }
.alert { padding: 10px 12px; border-radius: 8px; border: 1px solid #d9534f; color: #d9534f; margin-bottom: 16px; }
.alert.info { border-color: var(--line); color: var(--muted); }
.row { display: flex; gap: 10px; }
.row > * { flex: 1; }
`

var pages = template.Must(template.New("pages").Funcs(template.FuncMap{}).Parse(`
{{define "head"}}<!doctype html>
<html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.Title}}</title><style>` + pageCSS + `</style></head>
<body><main{{if .BrandColor}} style="--brand:{{.BrandColor}}"{{end}}>{{end}}
{{define "foot"}}</main></body></html>{{end}}

{{define "login"}}{{template "head" .}}
{{if .LogoData}}<img src="{{.LogoData}}" alt="{{.BrandName}}" style="max-width:180px;max-height:56px;display:block;margin-bottom:14px">{{end}}
<h1>登录 {{.BrandName}}</h1>
<p class="muted">{{.ClientName}}</p>
{{if .Error}}<div class="alert">{{.Error}}</div>{{end}}
<form method="post" action="/login">
  <input type="hidden" name="rid" value="{{.RID}}">
  <input type="hidden" name="csrf" value="{{.CSRF}}">
  <label for="username">账号</label>
  <input id="username" type="text" name="username" value="{{.Username}}" autocomplete="username" required autofocus>
  <label for="password">密码</label>
  <input id="password" type="password" name="password" autocomplete="current-password" required>
  {{if .MFAChallenge}}
  <label for="otp">动态验证码或恢复码</label>
  <input id="otp" type="text" name="otp" inputmode="numeric" autocomplete="one-time-code" required>
  {{end}}
  <button type="submit">继续</button>
</form>
<p class="muted"><a href="/forgot-password">忘记密码</a> · <a href="/register">创建账号</a> · <a href="/self-service/">自助服务</a></p>
{{if .UpstreamEnabled}}<p><a class="button secondary" href="/upstream/login?rid={{.RID}}">使用{{.UpstreamName}}登录</a></p>{{end}}
{{if .SupportEmail}}<p class="muted">需要帮助：{{.SupportEmail}}</p>{{end}}
{{if .PasskeyAvailable}}
<button type="button" class="secondary" id="passkey">使用通行密钥登录</button>
<script nonce="{{.Nonce}}">
const RID = "{{.RID}}";
function b64urlToBuf(value) {
  const padded = value.replace(/-/g, '+').replace(/_/g, '/');
  const binary = atob(padded + '='.repeat((4 - padded.length % 4) % 4));
  const bytes = new Uint8Array(binary.length);
  for (let i = 0; i < binary.length; i++) bytes[i] = binary.charCodeAt(i);
  return bytes.buffer;
}
function bufToB64url(buffer) {
  const bytes = new Uint8Array(buffer);
  let binary = '';
  for (const byte of bytes) binary += String.fromCharCode(byte);
  return btoa(binary).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
}
document.getElementById('passkey').addEventListener('click', async () => {
  const begin = await fetch('/login/webauthn/begin', { method: 'POST', body: new URLSearchParams({ rid: RID }) });
  const { ceremony, options } = await begin.json();
  const publicKey = options.publicKey;
  publicKey.challenge = b64urlToBuf(publicKey.challenge);
  if (publicKey.allowCredentials) {
    for (const descriptor of publicKey.allowCredentials) descriptor.id = b64urlToBuf(descriptor.id);
  }
  const assertion = await navigator.credentials.get({ publicKey });
  const payload = {
    id: assertion.id,
    rawId: bufToB64url(assertion.rawId),
    type: assertion.type,
    response: {
      clientDataJSON: bufToB64url(assertion.response.clientDataJSON),
      authenticatorData: bufToB64url(assertion.response.authenticatorData),
      signature: bufToB64url(assertion.response.signature),
      userHandle: assertion.response.userHandle ? bufToB64url(assertion.response.userHandle) : null
    },
    clientExtensionResults: assertion.getClientExtensionResults()
  };
  const finish = await fetch('/login/webauthn/finish?ceremony=' + encodeURIComponent(ceremony), {
    method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(payload)
  });
  const result = await finish.json();
  if (result.redirect) window.location.href = result.redirect;
  else document.querySelector('.alert')?.remove();
});
</script>
{{end}}
{{template "foot" .}}
{{end}}

{{define "enroll"}}{{template "head" .}}
<h1>绑定动态验证码</h1>
<p class="muted">该账号启用了多因素认证，需要先完成绑定。</p>
{{if .Error}}<div class="alert">{{.Error}}</div>{{end}}
<p>在验证器应用中添加以下密钥：</p>
<code>{{.Secret}}</code>
<p class="muted">otpauth 地址：</p>
<code>{{.OTPAuthURI}}</code>
<form method="post" action="/login/enroll">
  <input type="hidden" name="rid" value="{{.RID}}">
  <input type="hidden" name="csrf" value="{{.CSRF}}">
  <label for="code">验证器当前验证码</label>
  <input id="code" type="text" name="code" inputmode="numeric" autocomplete="one-time-code" required>
  <button type="submit">完成绑定并登录</button>
</form>
{{template "foot" .}}
{{end}}

{{define "message"}}{{template "head" .}}
<h1>{{.Title}}</h1>
<p class="muted">{{.Message}}</p>
{{if .Link}}<p><a href="{{.Link}}">{{.LinkText}}</a></p>{{end}}
{{template "foot" .}}
{{end}}
`))

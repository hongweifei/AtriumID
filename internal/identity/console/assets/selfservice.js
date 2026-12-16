(function () {
  "use strict";

  const status = document.getElementById("status");
  function setStatus(message, tone) {
    if (!status) return;
    status.textContent = message;
    status.classList.remove("hidden", "alert");
    status.classList.add(tone === "error" ? "alert" : "notice");
  }
  function clearStatus() {
    if (!status) return;
    status.classList.add("hidden");
    status.textContent = "";
  }
  const csrfMeta = document.querySelector('meta[name="atrium-csrf"]');
  function csrfToken() {
    return csrfMeta ? csrfMeta.getAttribute("content") : "";
  }
  async function request(url, options) {
    const settings = Object.assign({}, options || {});
    const headers = Object.assign({ "X-CSRF-Token": csrfToken() }, settings.headers || {});
    const requestOptions = Object.assign({ credentials: "same-origin" }, settings, { headers: headers });
    if (requestOptions.body instanceof FormData) {
      // Go's ParseForm does not read multipart bodies. The self-service forms
      // contain no files, so encode them as application/x-www-form-urlencoded
      // for the handlers that read PostFormValue.
      const encoded = new URLSearchParams();
      requestOptions.body.forEach(function (value, key) {
        encoded.append(key, value);
      });
      requestOptions.body = encoded;
    }
    const response = await fetch(url, requestOptions);
    const body = await response.json().catch(function () { return {}; });
    if (!response.ok) {
      throw new Error(body.detail || body.error || window.AtriumT("请求失败"));
    }
    return body;
  }
  function formData(fields) {
    const data = new FormData();
    Object.keys(fields).forEach(function (key) { data.set(key, fields[key] || ""); });
    return data;
  }
  function base64urlToBuffer(value) {
    const padded = value.replace(/-/g, "+").replace(/_/g, "/");
    const binary = atob(padded + "=".repeat((4 - padded.length % 4) % 4));
    const bytes = new Uint8Array(binary.length);
    for (let index = 0; index < binary.length; index++) bytes[index] = binary.charCodeAt(index);
    return bytes.buffer;
  }
  function bufferToBase64url(buffer) {
    const bytes = new Uint8Array(buffer);
    let binary = "";
    for (const byte of bytes) binary += String.fromCharCode(byte);
    return btoa(binary).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
  }

  const passwordForm = document.getElementById("password-form");
  if (passwordForm) {
    passwordForm.addEventListener("submit", async function (event) {
      event.preventDefault();
      clearStatus();
      const data = new FormData(passwordForm);
      try {
        await request("/self-service/password", { method: "POST", body: data });
        passwordForm.reset();
        setStatus(window.AtriumT("密码已修改，其他设备上的会话已下线。"));
      } catch (error) {
        setStatus(error.message, "error");
      }
    });
  }

  const totpPassword = document.getElementById("totp-password");
  const totpPanel = document.getElementById("totp-panel");
  const totpSecret = document.getElementById("totp-secret");
  const totpURI = document.getElementById("totp-uri");
  const totpBegin = document.getElementById("totp-begin");
  if (totpBegin) {
    totpBegin.addEventListener("click", async function () {
      clearStatus();
      try {
        const body = await request("/self-service/mfa/totp/begin", {
          method: "POST",
          body: formData({ password: totpPassword ? totpPassword.value : "" })
        });
        if (totpPanel) totpPanel.classList.remove("hidden");
        if (totpSecret) totpSecret.textContent = body.secret;
        if (totpURI) totpURI.textContent = body.otpauth_uri;
        setStatus(window.AtriumT("密钥已生成，请在验证器中添加后输入当前验证码。"));
      } catch (error) {
        setStatus(error.message, "error");
      }
    });
  }

  const totpConfirm = document.getElementById("totp-confirm");
  if (totpConfirm) {
    totpConfirm.addEventListener("click", async function () {
      clearStatus();
      try {
        await request("/self-service/mfa/totp/confirm", {
          method: "POST",
          body: formData({ code: (document.getElementById("totp-code") || {}).value || "" })
        });
        setStatus(window.AtriumT("动态验证码已绑定。"));
        window.setTimeout(function () { window.location.reload(); }, 700);
      } catch (error) {
        setStatus(error.message, "error");
      }
    });
  }

  const totpDelete = document.getElementById("totp-delete");
  if (totpDelete) {
    totpDelete.addEventListener("click", async function () {
      if (!window.confirm(window.AtriumT("确认解绑动态验证码？"))) return;
      clearStatus();
      try {
        await request("/self-service/mfa/totp/delete", {
          method: "POST",
          body: formData({
            password: totpPassword ? totpPassword.value : "",
            otp: (document.getElementById("totp-current-code") || {}).value || ""
          })
        });
        setStatus(window.AtriumT("动态验证码已解绑。"));
        window.setTimeout(function () { window.location.reload(); }, 700);
      } catch (error) {
        setStatus(error.message, "error");
      }
    });
  }

  const passkeyRegister = document.getElementById("passkey-register");
  if (passkeyRegister) {
    passkeyRegister.addEventListener("click", async function () {
      clearStatus();
      if (!window.PublicKeyCredential) {
        setStatus(window.AtriumT("当前浏览器不支持通行密钥。"), "error");
        return;
      }
      try {
        const started = await request("/self-service/mfa/webauthn/begin", { method: "POST" });
        const publicKey = started.options.publicKey;
        publicKey.challenge = base64urlToBuffer(publicKey.challenge);
        publicKey.user.id = base64urlToBuffer(publicKey.user.id);
        const credential = await navigator.credentials.create({ publicKey });
        const payload = {
          id: credential.id,
          rawId: bufferToBase64url(credential.rawId),
          type: credential.type,
          response: {
            clientDataJSON: bufferToBase64url(credential.response.clientDataJSON),
            attestationObject: bufferToBase64url(credential.response.attestationObject),
            transports: credential.response.getTransports ? credential.response.getTransports() : []
          },
          clientExtensionResults: credential.getExtensionResults ? credential.getExtensionResults() : credential.getClientExtensionResults()
        };
        await request("/self-service/mfa/webauthn/finish?ceremony=" + encodeURIComponent(started.ceremony) + "&name=" + encodeURIComponent(window.AtriumT("通行密钥")), {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify(payload)
        });
        setStatus(window.AtriumT("通行密钥已注册。"));
        window.setTimeout(function () { window.location.reload(); }, 700);
      } catch (error) {
        setStatus(error.message, "error");
      }
    });
  }

  document.querySelectorAll(".passkey-remove").forEach(function (button) {
    button.addEventListener("click", async function () {
      const password = window.prompt(window.AtriumT("输入当前密码以删除此通行密钥"));
      if (!password) return;
      clearStatus();
      try {
        await request("/self-service/mfa/webauthn/" + encodeURIComponent(button.dataset.id) + "/delete", {
          method: "POST",
          body: formData({ password: password })
        });
        setStatus(window.AtriumT("通行密钥已删除。"));
        window.setTimeout(function () { window.location.reload(); }, 500);
      } catch (error) {
        setStatus(error.message, "error");
      }
    });
  });

  const recoveryGenerate = document.getElementById("recovery-generate");
  const recoveryDownload = document.getElementById("recovery-download");
  let recoveryCodes = [];
  if (recoveryDownload) {
    recoveryDownload.addEventListener("click", function () {
      if (!recoveryCodes.length) return;
      const blob = new Blob([recoveryCodes.join("\n") + "\n"], { type: "text/plain;charset=utf-8" });
      const link = document.createElement("a");
      const href = URL.createObjectURL(blob);
      link.href = href;
      link.download = "atrium-recovery-codes.txt";
      document.body.appendChild(link);
      link.click();
      link.remove();
      window.setTimeout(function () { URL.revokeObjectURL(href); }, 0);
    });
  }
  if (recoveryGenerate) {
    recoveryGenerate.addEventListener("click", async function () {
      const password = (document.getElementById("recovery-password") || {}).value || "";
      clearStatus();
      try {
        const body = await request("/self-service/mfa/recovery-codes", {
          method: "POST",
          body: formData({ password: password })
        });
        recoveryCodes = body.codes || [];
        const codes = document.getElementById("recovery-codes");
        if (codes) {
          codes.textContent = recoveryCodes.join("\n");
          codes.classList.remove("hidden");
        }
        if (recoveryDownload) recoveryDownload.disabled = recoveryCodes.length === 0;
        setStatus(window.AtriumT("新的恢复码已生成，只显示这一次。"));
      } catch (error) {
        setStatus(error.message, "error");
      }
    });
  }

  async function loadHistory() {
    const body = document.getElementById("login-history");
    if (!body) return;
    try {
      const data = await request("/self-service/login-history");
      body.textContent = "";
      (data.entries || []).forEach(function (entry) {
        const row = document.createElement("tr");
        const time = document.createElement("td");
        time.className = "muted";
        time.textContent = entry.occurred_at ? new Date(entry.occurred_at).toLocaleString() : "—";
        const action = document.createElement("td");
        action.textContent = entry.action_name || entry.action;
        const outcome = document.createElement("td");
        const badge = document.createElement("span");
        badge.className = "badge " + (entry.outcome === "success" ? "success" : "danger");
        badge.textContent = entry.outcome_name || entry.outcome;
        outcome.appendChild(badge);
        const source = document.createElement("td");
        source.className = "mono";
        source.textContent = entry.source_ip || "—";
        row.append(time, action, outcome, source);
        body.appendChild(row);
      });
      if (!body.children.length) {
        const row = document.createElement("tr");
        const cell = document.createElement("td");
        cell.colSpan = 4;
        cell.className = "empty";
        cell.textContent = window.AtriumT("没有登录记录");
        row.appendChild(cell);
        body.appendChild(row);
      }
    } catch (error) {
      body.textContent = "";
      const row = document.createElement("tr");
      const cell = document.createElement("td");
      cell.colSpan = 4;
      cell.className = "empty";
      cell.textContent = error.message;
      row.appendChild(cell);
      body.appendChild(row);
    }
  }
  const historyRefresh = document.getElementById("history-refresh");
  if (historyRefresh) historyRefresh.addEventListener("click", loadHistory);
  loadHistory();
})();

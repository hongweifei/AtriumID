(function () {
  "use strict";
  function toBuffer(value) {
    const padded = value.replace(/-/g, "+").replace(/_/g, "/");
    const binary = atob(padded + "=".repeat((4 - padded.length % 4) % 4));
    const bytes = new Uint8Array(binary.length);
    for (let index = 0; index < binary.length; index++) bytes[index] = binary.charCodeAt(index);
    return bytes.buffer;
  }
  function toBase64(value) {
    const bytes = new Uint8Array(value);
    let binary = "";
    for (const byte of bytes) binary += String.fromCharCode(byte);
    return btoa(binary).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
  }
  const button = document.getElementById("passkey");
  if (!button || !window.PublicKeyCredential) return;
  button.addEventListener("click", async function () {
    const begin = await fetch("/login/webauthn/begin", { method: "POST", body: new URLSearchParams({ rid: button.dataset.rid }) });
    const started = await begin.json();
    if (!begin.ok) {
      window.alert(started.detail || window.AtriumT("无法开始通行密钥登录"));
      return;
    }
    const publicKey = started.options.publicKey;
    publicKey.challenge = toBuffer(publicKey.challenge);
    if (publicKey.allowCredentials) {
      for (const descriptor of publicKey.allowCredentials) descriptor.id = toBuffer(descriptor.id);
    }
    const assertion = await navigator.credentials.get({ publicKey });
    const payload = {
      id: assertion.id, rawId: toBase64(assertion.rawId), type: assertion.type,
      response: {
        clientDataJSON: toBase64(assertion.response.clientDataJSON),
        authenticatorData: toBase64(assertion.response.authenticatorData),
        signature: toBase64(assertion.response.signature),
        userHandle: assertion.response.userHandle ? toBase64(assertion.response.userHandle) : null
      },
      clientExtensionResults: assertion.getClientExtensionResults()
    };
    const finish = await fetch("/login/webauthn/finish?ceremony=" + encodeURIComponent(started.ceremony), {
      method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(payload)
    });
    const result = await finish.json();
    if (result.redirect) window.location.href = result.redirect;
    else window.alert(result.detail || window.AtriumT("通行密钥登录失败"));
  });
})();

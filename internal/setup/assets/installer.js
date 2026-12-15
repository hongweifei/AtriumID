(function () {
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
    if (!response.ok) { throw new Error(AtriumT("读取安装状态失败")); }
    var data = await response.json();
    state.token = data.token;
    state.answers = data.answers;
    state.target = data.target || "docker";
    state.platform = data.platform || "";
    var targetLabels = { windows: AtriumT("Windows 服务"), systemd: AtriumT("systemd 服务"), docker: "Docker Compose", setup: AtriumT("首次安装") };
    var targetLabel = targetLabels[state.target] || state.target;
    el("meta").textContent = (data.deploy_dir || data.bundle_dir) + " · " + targetLabel + " · " + (data.existing ? AtriumT("检测到现有配置") : AtriumT("全新安装"));
    if (data.existing) {
      var notice = el("existingNotice");
      notice.textContent = AtriumT("检测到现有部署：将沿用数据库口令与签名密钥，只更新站点与集成参数。数据库数据会保留。");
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
    el("database_auth_token").value = answers.database_auth_token || "";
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
      if (parsed.protocol !== "postgres:" && parsed.protocol !== "postgresql:") {
        el("database_advanced").checked = true;
        return;
      }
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
    el("databaseAuthTokenField").classList.toggle("hidden", !databaseAdvanced);
  }

  function checkState(check) {
    return check.status === "ok" || check.status === "warn" || check.status === "fail" ? check.status : "fail";
  }

  function renderSummary(ok, checks) {
    var summary = el("checkSummary");
    if (ok) {
      summary.textContent = "";
      hide(summary);
      return;
    }
    var failed = checks.filter(function (check) { return check.required && checkState(check) !== "ok"; });
    var details = failed.map(function (check) {
      return AtriumT(check.label) + "：" + AtriumT(check.detail);
    }).join("；");
    summary.textContent = details
      ? AtriumT("以下必需检查未通过：%s", details)
      : AtriumT("环境未通过检查，请处理后重新检查。");
    show(summary);
  }

  function renderChecks(report) {
    var container = el("checks");
    container.textContent = "";
    var checks = report.checks || [];
    checks.forEach(function (check) {
      var status = checkState(check);
      var row = text("div", "check " + status);
      row.appendChild(text("span", "check-icon", status === "ok" ? "✓" : status === "warn" ? "!" : "×"));
      var body = text("div");
      body.appendChild(text("div", "check-label", AtriumT(check.label)));
      body.appendChild(text("div", "check-detail", AtriumT(check.detail)));
      row.appendChild(body);
      row.appendChild(text("span", "tag" + (check.required ? " required" : ""), check.required ? AtriumT("必需") : AtriumT("参考")));
      container.appendChild(row);
    });
    var ok = report.ok === true;
    el("toForm").disabled = !ok;
    renderSummary(ok, checks);
    if (ok) {
      setStatus("ok", AtriumT("环境就绪"));
    } else {
      setStatus("fail", AtriumT("环境未就绪"));
    }
  }

  async function checkEnvironment() {
    var skeleton = state.target === "setup" || state.target === "windows" || state.target === "systemd"
      ? AtriumT("正在检查系统命令、目录与端口…")
      : AtriumT("正在检查 Docker、Compose、OpenSSL、目录与端口…");
    el("checks").innerHTML = '<div class="skeleton">' + skeleton + '</div>';
    el("checkSummary").classList.add("hidden");
    el("recheck").disabled = true;
    try {
      var response = await api("/api/preflight", { method: "POST", headers: { "Content-Type": "application/json" }, body: "{}" });
      var data = await response.json();
      if (!response.ok) { throw new Error(AtriumT(data.error) || AtriumT("环境检查失败")); }
      renderChecks(data.report);
      if (state.jobState !== "running") {
        setStatus(data.report.ok ? "ok" : "fail", data.report.ok ? AtriumT("环境就绪") : AtriumT("需要处理"));
      }
    } catch (error) {
      el("checks").textContent = "";
      var failure = text("div", "check fail");
      failure.appendChild(text("span", "check-icon", "×"));
      var body = text("div");
      body.appendChild(text("div", "check-label", AtriumT("环境检查失败")));
      body.appendChild(text("div", "check-detail", String(error)));
      failure.appendChild(body);
      el("checks").appendChild(failure);
      el("toForm").disabled = true;
      var summary = el("checkSummary");
      summary.textContent = String(error);
      show(summary);
      setStatus("fail", AtriumT("检查失败"));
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
      list.appendChild(text("li", "", (error.field ? error.field + "：" : "") + AtriumT(error.message)));
      var target = document.querySelector('[name="' + error.field + '"]');
      if (target && target.classList.contains("invalid") === false && target.type !== "radio") {
        target.classList.add("invalid");
      }
    });
    box.appendChild(text("div", "", AtriumT("请修正以下问题：")));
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
      database_auth_token: el("database_auth_token").value.trim(),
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
      showErrors([{ field: el("database_advanced").checked ? "database_url" : "db_password", message: AtriumT("请填写数据库管理员账号与口令") }]);
      setPanel("form");
      return;
    }
    if (!window.confirm(AtriumT("开始部署会写入配置、初始化数据库结构并启动服务，可能持续数分钟。确认继续？"))) { return; }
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
        if (data.errors) { showErrors(data.errors); } else { showErrors([{ field: "", message: AtriumT(data.error) || AtriumT("部署请求被拒绝") }]); }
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
    el("runTitle").textContent = AtriumT("正在部署");
    el("runStep").textContent = AtriumT("准备配置…");
    el("cancelDeploy").classList.remove("hidden");
    el("cancelDeploy").disabled = false;
    el("cancelDeploy").textContent = AtriumT("取消部署");
    el("retryDeploy").classList.add("hidden");
    setStatus("running", AtriumT("部署中"));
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
    setStatus("running", AtriumT("部署中"));
    appendLines(view.lines || []);
    state.logNext = view.next;
    if (view.step) { el("runStep").textContent = AtriumT(view.step); }
    if (state.timer) { clearInterval(state.timer); }
    state.timer = setInterval(pollJob, 800);
  }

  async function pollJob() {
    try {
      var response = await fetch("/api/job?from=" + state.logNext, { cache: "no-store" });
      if (!response.ok) { return; }
      var view = await response.json();
      if (view.step) { el("runStep").textContent = AtriumT(view.step); }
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
    el("runTitle").textContent = failed ? AtriumT("部署失败") : AtriumT("部署已取消");
    el("runStep").textContent = AtriumT(view.error) || (failed ? AtriumT("请查看日志并修正后重试。") : AtriumT("已按请求停止。"));
    setStatus(failed ? "fail" : "idle", failed ? AtriumT("部署失败") : AtriumT("已取消"));
    el("cancelDeploy").classList.add("hidden");
    el("retryDeploy").classList.remove("hidden");
  }

  async function showResult() {
    stopPolling();
    state.jobState = "succeeded";
    setStatus("ok", AtriumT("部署完成"));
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
      var button = text("button", "copy", AtriumT("复制"));
      button.type = "button";
      button.addEventListener("click", function () {
        navigator.clipboard.writeText(value).then(function () {
          button.textContent = AtriumT("已复制");
          setTimeout(function () { button.textContent = AtriumT("复制"); }, 1500);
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
    grid.appendChild(resultItem(AtriumT("签发者"), result.issuer));
    grid.appendChild(resultItem(AtriumT("租户标识"), result.tenant_slug));
    grid.appendChild(resultItem(AtriumT("管理员账号"), result.admin_username));
    if (result.admin_password) {
      grid.appendChild(resultItem(AtriumT("管理员初始口令"), result.admin_password, true));
    } else {
      grid.appendChild(resultItem(AtriumT("管理员初始口令"), AtriumT("已存在，本次未重置")));
    }
    if (result.client_id) {
      grid.appendChild(resultItem(AtriumT("OIDC 客户端"), result.client_id));
    }
    if (result.client_secret) {
      grid.appendChild(resultItem(AtriumT("客户端密钥"), result.client_secret, true));
    }
    if (result.archive_api_token) {
      grid.appendChild(resultItem(AtriumT("归档接口令牌"), result.archive_api_token, true));
    }
    container.appendChild(grid);
    var noticeText = AtriumT("管理员口令来自安装选项。");
    if (!result.admin_password) {
      noticeText = AtriumT("管理员已存在，本次未重置口令。");
    } else if (result.password_was_generated) {
      noticeText = AtriumT("管理员口令由系统生成，只显示这一次。");
    }
    var notice = text("p", "muted", noticeText);
    container.appendChild(notice);

    el("openConsole").href = result.console_url || "#";
    var steps = el("nextSteps");
    steps.textContent = "";
    steps.appendChild(text("h3", "", AtriumT("下一步")));
    var list = document.createElement("ul");
    (result.next_steps || []).forEach(function (item) { list.appendChild(text("li", "", AtriumT(item))); });
    steps.appendChild(list);
  }

  async function cancelDeploy() {
    if (!window.confirm(AtriumT("取消会停止正在执行的部署脚本；已写入的配置会保留。确认取消？"))) { return; }
    el("cancelDeploy").disabled = true;
    el("cancelDeploy").textContent = AtriumT("正在取消…");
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
        result.textContent = el("database_advanced").checked ? AtriumT("请填写数据库连接串") : AtriumT("请填写管理员账号与口令");
        result.className = "db-fail";
        return;
      }
      result.textContent = AtriumT("正在连接…");
      result.className = "muted";
      try {
        var response = await api("/api/database/test", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({
            database_url: databaseURL,
            database_auth_token: el("database_auth_token").value.trim(),
            database_create: databaseAutoCreate()
          })
        });
        var data = await response.json();
        if (!response.ok) { throw new Error(data.error || AtriumT("连接失败")); }
        result.textContent = AtriumT("连接成功：") + data.version;
        result.className = "db-ok";
      } catch (error) {
        result.textContent = String(error.message || error);
        result.className = "db-fail";
      }
    });
  }

  document.addEventListener("DOMContentLoaded", function () {
    document.querySelectorAll(".lang-switch a[href*=\"lang=\"]").forEach(function (link) {
      var target = new URL(link.getAttribute("href"), window.location.href);
      var language = target.searchParams.get("lang");
      var current = new URL(window.location.href);
      if (!language) { return; }
      current.searchParams.set("lang", language);
      link.setAttribute("href", current.toString());
    });
    bind();
    loadState().catch(function (error) {
      el("meta").textContent = AtriumT("读取状态失败");
      setStatus("fail", AtriumT("不可用"));
      el("checks").textContent = "";
      el("checks").appendChild(text("div", "check fail", String(error)));
    });
  });
})();

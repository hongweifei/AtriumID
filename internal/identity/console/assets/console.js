(function () {
  "use strict";

  const translate = window.AtriumT || function (source) { return source; };

  function isTyping(target) {
    if (!target) return false;
    const tag = target.tagName;
    return tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT" || target.isContentEditable;
  }

  /* ---------------------------------------------------------------- drawer */

  const sidebar = document.getElementById("sidebar");
  const scrim = document.getElementById("sidebarScrim");
  const menuToggle = document.getElementById("menuToggle");
  let drawerOpen = false;

  function setDrawer(open, returnFocus) {
    if (!sidebar || !menuToggle) return;
    drawerOpen = open;
    sidebar.classList.toggle("open", open);
    menuToggle.setAttribute("aria-expanded", open ? "true" : "false");
    menuToggle.setAttribute("aria-label", translate(open ? "关闭导航" : "打开导航"));
    document.body.classList.toggle("nav-open", open);
    document.documentElement.classList.toggle("nav-open", open);
    if (scrim) scrim.hidden = !open;
    if (!open && returnFocus) menuToggle.focus();
  }

  if (sidebar && menuToggle) {
    menuToggle.addEventListener("click", function () {
      setDrawer(!drawerOpen, false);
      if (drawerOpen) {
        const first = sidebar.querySelector(".nav-link");
        if (first) first.focus();
      }
    });
  }
  if (scrim) {
    scrim.addEventListener("click", function () { setDrawer(false, true); });
  }
  window.addEventListener("resize", function () {
    if (drawerOpen && window.innerWidth > 1024) setDrawer(false, false);
  });

  /* ----------------------------------------------------------------- theme */

  const themeToggle = document.getElementById("themeToggle");
  const themeModes = ["auto", "light", "dark"];
  const themeLabels = {
    auto: "主题：跟随系统",
    light: "主题：浅色",
    dark: "主题：深色"
  };
  const themeKey = "atrium.theme";

  function applyTheme(mode, persist) {
    document.documentElement.setAttribute("data-theme", mode);
    if (themeToggle) {
      themeToggle.setAttribute("aria-label", translate(themeLabels[mode]));
      themeToggle.setAttribute("title", translate(themeLabels[mode]));
    }
    if (persist) {
      try { window.localStorage.setItem(themeKey, mode); } catch (error) { /* storage is optional */ }
    }
  }

  let themeMode = "auto";
  try {
    const stored = window.localStorage.getItem(themeKey);
    if (stored && themeModes.indexOf(stored) !== -1) themeMode = stored;
  } catch (error) { /* storage is optional */ }
  applyTheme(themeMode, false);

  if (themeToggle) {
    themeToggle.addEventListener("click", function () {
      themeMode = themeModes[(themeModes.indexOf(themeMode) + 1) % themeModes.length];
      applyTheme(themeMode, true);
    });
  }

  /* -------------------------------------------------------------- popovers */

  const popovers = Array.prototype.slice.call(document.querySelectorAll("details.popover"));
  function closePopovers(returnFocus) {
    popovers.forEach(function (popover) {
      if (!popover.open) return;
      popover.open = false;
      if (returnFocus) {
        const summary = popover.querySelector("summary");
        if (summary) summary.focus();
      }
    });
  }
  popovers.forEach(function (popover) {
    popover.addEventListener("toggle", function () {
      if (!popover.open) return;
      popovers.forEach(function (other) { if (other !== popover) other.open = false; });
    });
  });
  document.addEventListener("click", function (event) {
    popovers.forEach(function (popover) {
      if (popover.open && !popover.contains(event.target)) popover.open = false;
    });
  });

  /* --------------------------------------------------------- hash details */

  function openHashedDetails() {
    const hash = window.location.hash;
    if (!hash || hash.length < 2) return;
    let id = hash.slice(1);
    try { id = decodeURIComponent(id); } catch (error) { /* keep the raw fragment */ }
    const target = id ? document.getElementById(id) : null;
    if (target && target.tagName === "DETAILS") target.open = true;
  }
  window.addEventListener("hashchange", openHashedDetails);
  openHashedDetails();

  /* ------------------------------------------------------------------ toast */

  const toastRegion = document.getElementById("toastRegion");
  function toast(message) {
    if (!toastRegion) return;
    const item = document.createElement("div");
    item.className = "toast";
    item.setAttribute("role", "status");
    item.textContent = message;
    toastRegion.appendChild(item);
    window.setTimeout(function () {
      item.classList.add("toast-out");
      window.setTimeout(function () { item.remove(); }, 220);
    }, 2400);
  }

  document.querySelectorAll("[data-dismiss]").forEach(function (button) {
    button.addEventListener("click", function () {
      const flash = button.closest(".notice, .alert");
      if (flash) flash.remove();
    });
  });

  /* ------------------------------------------------------------------ copy */

  function legacyCopy(text) {
    const area = document.createElement("textarea");
    area.value = text;
    area.setAttribute("readonly", "");
    area.className = "sr-only";
    document.body.appendChild(area);
    area.select();
    let copied = false;
    try { copied = document.execCommand("copy"); } catch (error) { copied = false; }
    area.remove();
    return copied;
  }

  document.querySelectorAll("[data-copy]").forEach(function (button) {
    button.addEventListener("click", async function () {
      const target = document.querySelector(button.getAttribute("data-copy"));
      if (!target) return;
      const text = target.tagName === "INPUT" || target.tagName === "TEXTAREA" ? target.value : target.textContent.trim();
      let copied = false;
      if (window.navigator.clipboard) {
        try {
          await window.navigator.clipboard.writeText(text);
          copied = true;
        } catch (error) { copied = false; }
      }
      if (!copied) copied = legacyCopy(text);
      toast(translate(copied ? "已复制" : "复制失败，请手动选择文本"));
    });
  });

  /* ---------------------------------------------------------------- dialogs */

  const confirmDialog = document.getElementById("confirmDialog");
  const confirmMessage = document.getElementById("confirmDialogMessage");
  const confirmField = document.getElementById("confirmInputField");
  const confirmInput = document.getElementById("confirmInput");
  const confirmInputLabel = document.getElementById("confirmInputLabel");
  const confirmHint = document.getElementById("confirmHint");
  const confirmAccept = document.getElementById("confirmAccept");
  let confirmResult = null;

  function openConfirm(options) {
    const typed = typeof options.typed === "string" && options.typed !== "" ? options.typed : null;
    if (!confirmDialog || !confirmInput || !confirmAccept || !confirmMessage) {
      return Promise.resolve(false);
    }
    if (confirmDialog.open) return Promise.resolve(false);
    const returnFocus = document.activeElement;
    confirmResult = null;
    confirmMessage.textContent = options.message;
    const needsInput = typed !== null;
    if (confirmField) confirmField.hidden = !needsInput;
    if (confirmHint) {
      confirmHint.hidden = typed === null;
      confirmHint.textContent = typed === null ? "" : translate("输入 %s 以确认：", typed);
    }
    if (confirmInputLabel) confirmInputLabel.textContent = translate("输入内容");
    confirmInput.type = "text";
    confirmInput.autocomplete = "off";
    confirmInput.value = "";
    confirmAccept.disabled = typed !== null;

    function refresh() {
      if (typed === null) return;
      confirmAccept.disabled = confirmInput.value !== typed;
    }
    confirmInput.addEventListener("input", refresh);

    function settle(value) {
      confirmResult = value;
      confirmDialog.close(value ? "confirm" : "cancel");
    }

    function accept() {
      if (typed !== null && confirmInput.value !== typed) return;
      settle(true);
    }

    function onAcceptClick() { accept(); }
    function onInputKeydown(event) {
      if (event.key !== "Enter") return;
      event.preventDefault();
      accept();
    }
    function onClose() {
      confirmInput.removeEventListener("input", refresh);
      confirmInput.removeEventListener("keydown", onInputKeydown);
      confirmAccept.removeEventListener("click", onAcceptClick);
      const confirmed = confirmResult === true;
      confirmResult = null;
      if (returnFocus && returnFocus.focus) returnFocus.focus();
      resolve(confirmed);
    }

    let resolve = function () {};
    const promise = new Promise(function (done) { resolve = done; });
    confirmAccept.addEventListener("click", onAcceptClick);
    confirmInput.addEventListener("keydown", onInputKeydown);
    confirmDialog.addEventListener("close", onClose, { once: true });
    confirmDialog.returnValue = "";
    confirmDialog.showModal();
    if (needsInput) confirmInput.focus();
    else confirmAccept.focus();
    return promise;
  }

  /* ------------------------------------------------------- form enhancement */

  const formStoragePrefix = "atrium.form.";
  const formStorageIndex = formStoragePrefix + "index";
  const dirtyInitial = new Map();
  const dirtyForms = new Set();
  let unloadGuardBound = false;
  let jsonErrorSequence = 0;

  function storageArea() {
    try { return window.sessionStorage; } catch (error) { return null; }
  }

  function formSnapshotKey(form) {
    const method = (form.getAttribute("method") || "get").toUpperCase();
    let action = form.getAttribute("action") || window.location.pathname;
    if (action.length > 300) action = action.slice(0, 300);
    return formStoragePrefix + method + " " + action;
  }

  function clearFormSnapshots(storage) {
    try {
      const keys = [];
      for (let index = 0; index < storage.length; index += 1) {
        const key = storage.key(index);
        if (key && key.indexOf(formStoragePrefix) === 0) keys.push(key);
      }
      keys.forEach(function (key) { storage.removeItem(key); });
    } catch (error) { /* storage is optional */ }
  }

  function rememberSnapshotKey(storage, key) {
    try {
      let keys = [];
      const raw = storage.getItem(formStorageIndex);
      if (raw) {
        const parsed = JSON.parse(raw);
        if (Array.isArray(parsed)) keys = parsed.filter(function (item) { return typeof item === "string"; });
      }
      keys = keys.filter(function (item) { return item !== key; });
      keys.push(key);
      while (keys.length > 8) storage.removeItem(keys.shift());
      storage.setItem(formStorageIndex, JSON.stringify(keys));
    } catch (error) { /* storage is optional */ }
  }

  function storeFormSnapshot(form) {
    const storage = storageArea();
    if (!storage) return;
    const omit = new Set(["csrf"]);
    Array.prototype.forEach.call(form.elements, function (field) {
      if (!field.name) return;
      if (field.hasAttribute("data-no-restore") || field.name === "csrf") {
        omit.add(field.name);
        return;
      }
      if (field.tagName === "INPUT" && (field.type === "password" || field.type === "file")) omit.add(field.name);
    });
    let data;
    try { data = new FormData(form); } catch (error) { return; }
    const fields = [];
    let total = 0;
    for (const entry of data.entries()) {
      const name = entry[0];
      const value = entry[1];
      if (omit.has(name) || typeof value !== "string") continue;
      const clipped = value.length > 2000 ? value.slice(0, 2000) : value;
      total += name.length + clipped.length;
      if (total > 16000 || fields.length >= 120) break;
      fields.push([name, clipped]);
    }
    if (fields.length === 0) return;
    const key = formSnapshotKey(form);
    try {
      storage.setItem(key, JSON.stringify({ at: Date.now(), fields: fields }));
      rememberSnapshotKey(storage, key);
    } catch (error) { /* storage is optional */ }
  }

  function restoreFormSnapshot(form) {
    const storage = storageArea();
    if (!storage) return;
    let snapshot;
    try {
      const raw = storage.getItem(formSnapshotKey(form));
      if (!raw) return;
      snapshot = JSON.parse(raw);
    } catch (error) { return; }
    if (!snapshot || !Array.isArray(snapshot.fields)) return;
    const grouped = new Map();
    snapshot.fields.forEach(function (pair) {
      if (!Array.isArray(pair) || pair.length !== 2 || typeof pair[0] !== "string" || typeof pair[1] !== "string") return;
      if (pair[0] === "csrf") return;
      if (!grouped.has(pair[0])) grouped.set(pair[0], []);
      grouped.get(pair[0]).push(pair[1]);
    });
    grouped.forEach(function (values, name) {
      const controls = Array.prototype.filter.call(form.elements, function (field) { return field.name === name; });
      if (controls.length === 0) return;
      if (controls.every(function (field) { return field.disabled || field.hasAttribute("data-no-restore"); })) return;
      controls.forEach(function (field) {
        if (field.disabled || field.hasAttribute("data-no-restore")) return;
        if (field.tagName === "INPUT") {
          if (field.type === "password" || field.type === "file") return;
          if (field.type === "checkbox" || field.type === "radio") {
            field.checked = values.indexOf(field.value) !== -1;
            return;
          }
          field.value = values[values.length - 1];
          return;
        }
        if (field.tagName === "SELECT") {
          if (field.multiple) {
            Array.prototype.forEach.call(field.options, function (option) {
              option.selected = values.indexOf(option.value) !== -1;
            });
          } else if (Array.prototype.some.call(field.options, function (option) { return option.value === values[values.length - 1]; })) {
            field.value = values[values.length - 1];
          }
          return;
        }
        if (field.tagName === "TEXTAREA") field.value = values[values.length - 1];
      });
    });
  }

  function formState(form) {
    const state = [];
    Array.prototype.forEach.call(form.elements, function (field) {
      if (!field.name) return;
      if (field.tagName === "INPUT" && (field.type === "file" || field.type === "submit" || field.type === "button" || field.type === "reset")) return;
      if (field.type === "checkbox" || field.type === "radio") {
        state.push([field.name, field.checked ? field.value : null]);
      } else if (field.tagName === "SELECT" && field.multiple) {
        state.push([field.name, Array.prototype.map.call(field.selectedOptions, function (option) { return option.value; })]);
      } else {
        state.push([field.name, field.value]);
      }
    });
    return JSON.stringify(state);
  }

  function bindUnloadGuard() {
    if (unloadGuardBound) return;
    unloadGuardBound = true;
    window.addEventListener("beforeunload", function (event) {
      if (dirtyForms.size === 0) return;
      event.preventDefault();
      event.returnValue = "";
    });
  }

  function refreshDirty(form) {
    if (!dirtyInitial.has(form)) return;
    if (formState(form) === dirtyInitial.get(form)) {
      dirtyForms.delete(form);
      delete form.dataset.dirty;
      return;
    }
    dirtyForms.add(form);
    form.dataset.dirty = "1";
    bindUnloadGuard();
  }

  function resetDirty(form) {
    dirtyForms.delete(form);
    delete form.dataset.dirty;
    dirtyInitial.delete(form);
  }

  function initDirtyGuards() {
    document.querySelectorAll("form[data-dirty-guard]").forEach(function (form) {
      dirtyInitial.set(form, formState(form));
      form.addEventListener("input", function () { refreshDirty(form); });
      form.addEventListener("change", function () { refreshDirty(form); });
    });
  }

  function setPending(form, submitter) {
    form.dataset.submitting = "1";
    form.setAttribute("aria-busy", "true");
    const pending = translate("正在提交…");
    const buttons = form.querySelectorAll('button[type="submit"], button:not([type]), input[type="submit"]');
    Array.prototype.forEach.call(buttons, function (button) {
      const keepValue = button === submitter && button.name;
      if (keepValue) {
        button.setAttribute("aria-disabled", "true");
      } else {
        button.disabled = true;
      }
      button.setAttribute("aria-busy", "true");
      button.classList.add("is-pending");
      if (button.tagName === "INPUT") {
        if (!keepValue) button.value = pending;
        button.setAttribute("aria-label", pending);
        return;
      }
      if (button.querySelector(".btn-pending-label")) return;
      const label = document.createElement("span");
      label.className = "btn-pending-label";
      label.textContent = pending;
      button.appendChild(label);
    });
  }

  function initRevealButtons() {
    document.querySelectorAll("button[data-reveal]").forEach(function (button) {
      if (!button.hasAttribute("type")) button.setAttribute("type", "button");
      const input = document.querySelector(button.getAttribute("data-reveal"));
      if (!(input instanceof HTMLInputElement)) return;
      function paint() {
        const revealed = input.type === "text";
        const label = translate(revealed ? "隐藏内容" : "显示内容");
        button.setAttribute("aria-pressed", revealed ? "true" : "false");
        button.setAttribute("aria-label", label);
        button.setAttribute("title", label);
        const text = button.querySelector("[data-reveal-label]");
        if (text) text.textContent = label;
      }
      paint();
      button.addEventListener("click", function () {
        input.type = input.type === "text" ? "password" : "text";
        paint();
      });
    });
  }

  function namedControl(scope, name) {
    if (scope && scope.elements && typeof scope.elements.namedItem === "function") {
      const item = scope.elements.namedItem(name);
      if (item) return item;
    }
    const controls = scope && scope.querySelectorAll ? scope.querySelectorAll("input, select, textarea") : [];
    for (let index = 0; index < controls.length; index += 1) {
      if (controls[index].name === name) return controls[index];
    }
    return null;
  }

  function conditionState(element, attribute) {
    const expression = element.getAttribute(attribute) || "";
    const separator = expression.indexOf("=");
    if (separator <= 0) return null;
    const name = expression.slice(0, separator);
    const expected = expression.slice(separator + 1);
    const scope = element.closest("form") || document;
    const control = namedControl(scope, name);
    const actual = control && typeof control.value !== "undefined" ? String(control.value) : "";
    return actual === expected;
  }

  function evaluateConditional(element) {
    const matches = conditionState(element, "data-show-when");
    if (matches === null) return;
    element.hidden = !matches;
  }

  function evaluateRequired(element) {
    const matches = conditionState(element, "data-required-when");
    if (matches === null) return;
    if (matches) {
      element.setAttribute("required", "");
      element.setAttribute("aria-required", "true");
      return;
    }
    element.removeAttribute("required");
    element.removeAttribute("aria-required");
  }

  function initConditionals() {
    const conditional = Array.prototype.slice.call(document.querySelectorAll("[data-show-when]"));
    const required = Array.prototype.slice.call(document.querySelectorAll("[data-required-when]"));
    if (conditional.length === 0 && required.length === 0) return;
    const update = function () {
      conditional.forEach(evaluateConditional);
      required.forEach(evaluateRequired);
    };
    update();
    document.addEventListener("input", update);
    document.addEventListener("change", update);
  }

  function initChecklistFilters() {
    document.querySelectorAll("input[data-filter-list]").forEach(function (input) {
      if (input.dataset.filterReady === "1") return;
      input.dataset.filterReady = "1";
      let container = null;
      try { container = document.querySelector(input.getAttribute("data-filter-list")); } catch (error) { /* invalid selector */ }
      if (!container) {
        console.warn("data-filter-list requires a valid container selector");
        return;
      }
      const empty = Array.prototype.slice.call(container.children).filter(function (row) {
        return row.classList.contains("empty") || row.hasAttribute("data-filter-empty");
      })[0] || null;
      const rows = Array.prototype.slice.call(container.children).filter(function (row) {
        return row !== empty && (row.matches("label") || row.querySelector('input[type="checkbox"], input[type="radio"]'));
      });
      let emptyNote = empty;
      if (!emptyNote) {
        emptyNote = document.createElement("p");
        emptyNote.className = "empty checklist-empty";
        emptyNote.setAttribute("data-filter-empty", "1");
        emptyNote.textContent = translate("没有匹配的记录");
        container.appendChild(emptyNote);
      }
      function render() {
        const query = input.value.trim().toLowerCase();
        let visible = 0;
        rows.forEach(function (row) {
          const groups = row.querySelectorAll("fieldset.perm-group");
          if (groups.length > 0) {
            let shown = 0;
            Array.prototype.forEach.call(groups, function (group) {
              let any = false;
              Array.prototype.forEach.call(group.querySelectorAll("label"), function (label) {
                const matches = query === "" || (label.textContent || "").toLowerCase().indexOf(query) !== -1;
                label.hidden = !matches;
                if (matches) any = true;
              });
              group.hidden = !any;
              if (any) shown += 1;
            });
            row.hidden = shown === 0;
            if (shown > 0) visible += 1;
            return;
          }
          const matches = query === "" || (row.textContent || "").toLowerCase().indexOf(query) !== -1;
          row.hidden = !matches;
          if (matches) visible += 1;
        });
        emptyNote.hidden = visible !== 0;
      }
      input.addEventListener("input", render);
      render();
    });
  }

  function fieldErrorElement(field) {
    const container = field.closest(".field") || field.parentElement;
    if (!container) return null;
    let error = container.querySelector(".field-error");
    if (!error) {
      error = document.createElement("p");
      error.className = "field-error";
      error.hidden = true;
      jsonErrorSequence += 1;
      error.id = "field-error-" + jsonErrorSequence;
      container.appendChild(error);
    }
    if (!error.id) {
      jsonErrorSequence += 1;
      error.id = "field-error-" + jsonErrorSequence;
    }
    return error;
  }

  function setFieldError(field, error, message) {
    if (!error) return;
    error.textContent = message;
    error.hidden = message === "";
    field.setCustomValidity(message);
    if (message) {
      field.setAttribute("aria-invalid", "true");
      const ids = (field.getAttribute("aria-describedby") || "").split(/\s+/).filter(Boolean);
      if (ids.indexOf(error.id) === -1) ids.push(error.id);
      field.setAttribute("aria-describedby", ids.join(" "));
      return;
    }
    field.removeAttribute("aria-invalid");
    const ids = (field.getAttribute("aria-describedby") || "").split(/\s+/).filter(function (id) { return id && id !== error.id; });
    if (ids.length > 0) field.setAttribute("aria-describedby", ids.join(" "));
    else field.removeAttribute("aria-describedby");
  }

  function validateJsonField(field) {
    const raw = String(field.value || "").trim();
    const error = fieldErrorElement(field);
    if (raw === "") {
      setFieldError(field, error, "");
      return true;
    }
    try {
      JSON.parse(raw);
      setFieldError(field, error, "");
      return true;
    } catch (parseError) {
      setFieldError(field, error, translate("请输入有效的 JSON。"));
      return false;
    }
  }

  function validateJsonForm(form) {
    let valid = true;
    form.querySelectorAll("[data-validate-json]").forEach(function (field) {
      if (!validateJsonField(field)) valid = false;
    });
    return valid;
  }

  function initJsonValidation() {
    document.querySelectorAll("[data-validate-json]").forEach(function (field) {
      field.addEventListener("input", function () { validateJsonField(field); });
      field.addEventListener("blur", function () { validateJsonField(field); });
    });
  }

  function initFormEnhancements() {
    const storage = storageArea();
    const errorPage = document.body.hasAttribute("data-form-error");
    const forms = Array.prototype.slice.call(document.querySelectorAll("form"));
    if (storage) {
      if (errorPage) forms.forEach(restoreFormSnapshot);
      else clearFormSnapshots(storage);
    }
    if (errorPage) {
      document.querySelectorAll("details:not(.popover)").forEach(function (details) {
        if (details.querySelector("form")) details.open = true;
      });
    }
    initRevealButtons();
    initConditionals();
    initChecklistFilters();
    initJsonValidation();
    initDirtyGuards();
    const alert = document.querySelector('[role="alert"]');
    if (alert && !alert.hidden) {
      alert.setAttribute("tabindex", "-1");
      alert.focus();
    }
  }

  document.addEventListener("submit", function (event) {
    const form = event.target;
    if (!(form instanceof HTMLFormElement)) return;
    if ((form.getAttribute("method") || "").toLowerCase() === "dialog") return;
    if (form.dataset.submitting === "1") {
      event.preventDefault();
      return;
    }
    if (!validateJsonForm(form)) {
      event.preventDefault();
      const invalid = form.querySelector('[aria-invalid="true"]');
      if (invalid && invalid.reportValidity) invalid.reportValidity();
      return;
    }
    if (form.dataset.atriumConfirmed === "1") {
      delete form.dataset.atriumConfirmed;
      resetDirty(form);
      storeFormSnapshot(form);
      setPending(form, event.submitter);
      return;
    }
    const message = form.getAttribute("data-confirm");
    if (!message) {
      resetDirty(form);
      storeFormSnapshot(form);
      setPending(form, event.submitter);
      return;
    }
    const typed = form.getAttribute("data-confirm-typed") || "";
    const submitter = event.submitter;
    event.preventDefault();
    openConfirm({ message: message, typed: typed }).then(function (confirmed) {
      if (!confirmed) {
        if (submitter && submitter.focus) submitter.focus();
        return;
      }
      form.dataset.atriumConfirmed = "1";
      if (submitter) form.requestSubmit(submitter);
      else form.requestSubmit();
    });
  });

  initFormEnhancements();

  /* ---------------------------------------------------------- command palette */

  const palette = document.getElementById("commandPalette");
  const paletteInput = document.getElementById("commandInput");
  const paletteList = document.getElementById("commandList");
  const paletteEmpty = document.getElementById("commandEmpty");
  const paletteTrigger = document.getElementById("commandTrigger");
  const paletteClose = document.getElementById("commandClose");
  let paletteReturnFocus = null;
  let paletteBuilt = false;
  let paletteEntityItems = [];
  let paletteActive = -1;
  let paletteSearchTimer = null;
  let paletteSearchToken = 0;
  let paletteSearching = false;

  if (paletteEmpty) paletteEmpty.textContent = translate("没有匹配的结果");

  function buildPalette() {
    if (!paletteList || paletteBuilt) return;
    document.querySelectorAll("#sidebar .nav-link").forEach(function (link) {
      const item = document.createElement("a");
      item.className = "command-item";
      item.href = link.getAttribute("href");
      item.setAttribute("role", "option");
      item.setAttribute("aria-selected", "false");
      item.tabIndex = -1;
      const icon = link.querySelector("svg");
      if (icon) item.appendChild(icon.cloneNode(true));
      const label = link.querySelector("span");
      const text = (label ? label.textContent : link.textContent).trim();
      const span = document.createElement("span");
      span.textContent = text;
      item.appendChild(span);
      item.dataset.label = text.toLowerCase();
      paletteList.appendChild(item);
    });
    paletteBuilt = true;
  }

  function paletteItemNodes() {
    if (!paletteList) return [];
    return Array.prototype.slice.call(paletteList.querySelectorAll(".command-item"));
  }

  function visiblePaletteItems() {
    return paletteItemNodes().filter(function (item) { return !item.hidden; });
  }

  function setPaletteActive(index) {
    const visible = visiblePaletteItems();
    paletteItemNodes().forEach(function (item) {
      item.classList.remove("active");
      item.setAttribute("aria-selected", "false");
    });
    if (visible.length === 0) {
      paletteActive = -1;
      return;
    }
    paletteActive = Math.max(0, Math.min(index, visible.length - 1));
    const active = visible[paletteActive];
    active.classList.add("active");
    active.setAttribute("aria-selected", "true");
    active.scrollIntoView({ block: "nearest" });
  }

  function filterPalette() {
    if (!paletteInput) return;
    const query = paletteInput.value.trim().toLowerCase();
    paletteItemNodes().forEach(function (item) {
      if (item.dataset.entity === "1") {
        item.hidden = false;
        return;
      }
      item.hidden = query !== "" && item.dataset.label.indexOf(query) === -1;
    });
    const visible = visiblePaletteItems();
    if (paletteEmpty) {
      paletteEmpty.hidden = visible.length !== 0 || (paletteSearching && query !== "");
    }
    setPaletteActive(0);
  }

  const paletteKindLabels = {
    user: "用户",
    client: "OIDC 客户端",
    role: "角色",
    space: "协作空间",
    org_unit: "组织单元",
    group: "用户组"
  };

  function resetPaletteEntities() {
    paletteEntityItems.forEach(function (item) {
      if (item.parentNode) item.parentNode.removeChild(item);
    });
    paletteEntityItems = [];
  }

  function stopPaletteSearch() {
    paletteSearchToken += 1;
    paletteSearching = false;
    if (paletteSearchTimer) {
      clearTimeout(paletteSearchTimer);
      paletteSearchTimer = null;
    }
    if (paletteList) paletteList.removeAttribute("aria-busy");
  }

  function renderPaletteEntities(results) {
    resetPaletteEntities();
    if (!paletteList || results.length === 0) return;
    const fragment = document.createDocumentFragment();
    results.forEach(function (result) {
      if (!result || !result.href) return;
      const item = document.createElement("a");
      item.className = "command-item";
      item.href = result.href;
      item.setAttribute("role", "option");
      item.setAttribute("aria-selected", "false");
      item.tabIndex = -1;
      item.dataset.entity = "1";
      const kind = document.createElement("span");
      kind.className = "badge neutral";
      kind.textContent = translate(paletteKindLabels[result.kind] || result.kind);
      const label = document.createElement("span");
      label.textContent = result.label;
      item.appendChild(kind);
      item.appendChild(label);
      if (result.meta) {
        const meta = document.createElement("span");
        meta.className = "muted-block";
        meta.textContent = result.meta;
        item.appendChild(meta);
      }
      fragment.appendChild(item);
      paletteEntityItems.push(item);
    });
    const firstNav = paletteList.querySelector(".command-item:not([data-entity])");
    paletteList.insertBefore(fragment, firstNav || null);
  }

  function applyPaletteSearch(query) {
    const token = paletteSearchToken;
    fetch("/console/search?q=" + encodeURIComponent(query), {
      headers: { Accept: "application/json" },
      credentials: "same-origin"
    }).then(function (response) {
      if (!response.ok) throw new Error("search failed");
      return response.json();
    }).then(function (payload) {
      if (token !== paletteSearchToken) return;
      if (!paletteInput || paletteInput.value.trim() !== query) return;
      paletteSearching = false;
      if (paletteList) paletteList.removeAttribute("aria-busy");
      const results = payload && Array.isArray(payload.results) ? payload.results : [];
      renderPaletteEntities(results);
      filterPalette();
    }).catch(function () {
      if (token !== paletteSearchToken) return;
      paletteSearching = false;
      if (paletteList) paletteList.removeAttribute("aria-busy");
      filterPalette();
    });
  }

  function paletteSearchInput() {
    if (!paletteInput) return;
    const query = paletteInput.value.trim();
    stopPaletteSearch();
    resetPaletteEntities();
    if (query.length < 2) {
      filterPalette();
      return;
    }
    paletteSearching = true;
    if (paletteList) paletteList.setAttribute("aria-busy", "true");
    paletteSearchTimer = setTimeout(function () {
      paletteSearchTimer = null;
      applyPaletteSearch(query);
    }, 150);
    filterPalette();
  }

  function openPalette(trigger) {
    if (!palette || !paletteInput) return;
    if (document.querySelector("dialog[open]")) return;
    buildPalette();
    paletteReturnFocus = trigger || document.activeElement;
    paletteInput.value = "";
    stopPaletteSearch();
    resetPaletteEntities();
    filterPalette();
    if (typeof palette.showModal === "function") palette.showModal();
    else palette.setAttribute("open", "");
    paletteInput.focus();
  }

  function closePalette() {
    if (!palette || !palette.open) return;
    palette.close();
  }

  if (paletteTrigger) {
    paletteTrigger.addEventListener("click", function () { openPalette(paletteTrigger); });
  }
  if (paletteClose) {
    paletteClose.addEventListener("click", closePalette);
  }
  if (paletteInput) {
    paletteInput.addEventListener("input", paletteSearchInput);
    paletteInput.addEventListener("keydown", function (event) {
      if (event.key === "ArrowDown") {
        event.preventDefault();
        setPaletteActive(paletteActive + 1);
      } else if (event.key === "ArrowUp") {
        event.preventDefault();
        setPaletteActive(paletteActive - 1);
      } else if (event.key === "Enter") {
        event.preventDefault();
        const visible = visiblePaletteItems();
        if (visible.length === 0) return;
        const active = visible[Math.max(0, paletteActive)];
        if (active && active.href) {
          palette.close();
          window.location.assign(active.href);
        }
      }
    });
  }
  if (palette) {
    palette.addEventListener("close", function () {
      stopPaletteSearch();
      resetPaletteEntities();
      if (paletteReturnFocus && paletteReturnFocus.focus) paletteReturnFocus.focus();
    });
    palette.addEventListener("keydown", function (event) {
      if (event.key !== "Tab") return;
      const focusable = [paletteInput, paletteClose].filter(function (element) {
        return element && !element.disabled && !element.hidden;
      });
      if (focusable.length === 0) return;
      event.preventDefault();
      const current = focusable.indexOf(document.activeElement);
      const next = (current + (event.shiftKey ? focusable.length - 1 : 1)) % focusable.length;
      focusable[next].focus();
    });
  }

  /* ---------------------------------------------------------------- tables */

  function tableControl(attribute, table) {
    const selector = "[" + attribute + "]";
    const controls = document.querySelectorAll(selector);
    for (let index = 0; index < controls.length; index += 1) {
      if (controls[index].getAttribute(attribute) === "#" + table.id) return controls[index];
    }
    return null;
  }

  function initTables() {
    document.querySelectorAll("table[data-table]").forEach(function (table) {
      if (table.dataset.tableReady === "1") return;
      const id = table.id;
      if (!id) {
        console.warn("data-table requires an id");
        return;
      }
      const tbody = table.tBodies && table.tBodies[0];
      if (!tbody) return;
      table.dataset.tableReady = "1";

      const originalRows = Array.prototype.slice.call(tbody.rows);
      const originalEmptyRow = originalRows.filter(function (row) { return row.classList.contains("empty") || row.querySelector(".empty"); })[0] || null;
      const dataRows = originalRows.filter(function (row) { return row !== originalEmptyRow; });
      const pageSize = Math.max(1, parseInt(table.getAttribute("data-page-size") || "20", 10) || 20);
      const filter = tableControl("data-table-filter", table);
      const statusFilter = tableControl("data-table-status", table);
      const columnCount = table.tHead && table.tHead.rows[0] ? table.tHead.rows[0].cells.length : 1;
      let restingEmptyRow = originalEmptyRow;
      let noMatchRow = null;
      let page = 1;
      let pager = null;
      let pagerStatus = null;
      let previous = null;
      let next = null;

      function emptyRowMarkup() {
        const row = document.createElement("tr");
        const cell = document.createElement("td");
        cell.className = "empty";
        cell.colSpan = Math.max(1, columnCount);
        cell.textContent = translate("没有匹配的记录");
        row.appendChild(cell);
        return row;
      }

      if (!restingEmptyRow) {
        restingEmptyRow = emptyRowMarkup();
        tbody.appendChild(restingEmptyRow);
      }

      function ensureNoMatchRow() {
        if (noMatchRow) return;
        noMatchRow = emptyRowMarkup();
        noMatchRow.setAttribute("data-table-no-match", "1");
        tbody.appendChild(noMatchRow);
      }

      function ensurePager() {
        if (pager) return;
        pager = document.createElement("div");
        pager.className = "table-pager";
        pager.hidden = true;
        pager.setAttribute("aria-controls", id);
        pager.setAttribute("role", "navigation");
        pager.setAttribute("aria-label", translate("表格分页"));
        pagerStatus = document.createElement("span");
        pagerStatus.className = "table-pager-status";
        pagerStatus.setAttribute("aria-live", "polite");
        previous = document.createElement("button");
        previous.type = "button";
        previous.className = "btn small secondary";
        previous.textContent = translate("上一页");
        previous.setAttribute("aria-label", translate("上一页"));
        next = document.createElement("button");
        next.type = "button";
        next.className = "btn small secondary";
        next.textContent = translate("下一页");
        next.setAttribute("aria-label", translate("下一页"));
        pager.appendChild(pagerStatus);
        pager.appendChild(previous);
        pager.appendChild(next);
        previous.addEventListener("click", function () {
          if (page <= 1) return;
          page -= 1;
          render();
        });
        next.addEventListener("click", function () {
          page += 1;
          render();
        });
        const anchor = table.closest(".table-wrap") || table;
        if (anchor.parentNode) anchor.parentNode.insertBefore(pager, anchor.nextSibling);
      }

      function matches() {
        const query = filter ? filter.value.trim().toLowerCase() : "";
        const status = statusFilter ? statusFilter.value : "";
        return dataRows.filter(function (row) {
          if (status && status !== "all" && (row.getAttribute("data-status") || "") !== status) return false;
          if (!query) return true;
          const text = row.getAttribute("data-filter-text") || row.textContent || "";
          return text.toLowerCase().indexOf(query) !== -1;
        });
      }

      function render() {
        const matched = matches();
        const pages = Math.max(1, Math.ceil(matched.length / pageSize));
        if (page > pages) page = pages;
        const start = (page - 1) * pageSize;
        const end = Math.min(start + pageSize, matched.length);
        const visible = new Set(matched.slice(start, end));
        dataRows.forEach(function (row) { row.hidden = !visible.has(row); });
        if (dataRows.length === 0) {
          restingEmptyRow.hidden = false;
          if (noMatchRow) noMatchRow.hidden = true;
        } else {
          restingEmptyRow.hidden = true;
          if (matched.length === 0) {
            ensureNoMatchRow();
            noMatchRow.hidden = false;
          } else if (noMatchRow) {
            noMatchRow.hidden = true;
          }
        }
        if (matched.length > pageSize) {
          ensurePager();
          pager.hidden = false;
          pagerStatus.textContent = translate("显示 %s–%s，共 %s", start + 1, end, matched.length);
          previous.disabled = page <= 1;
          next.disabled = page >= pages;
          return;
        }
        if (pager) pager.hidden = true;
      }

      if (filter) filter.addEventListener("input", function () { page = 1; render(); });
      if (statusFilter) statusFilter.addEventListener("change", function () { page = 1; render(); });
      render();
    });
  }

  /* ------------------------------------------------------------------ tree */

  function treeLeaf(item, fallback) {
    const leaf = item.cloneNode(true);
    leaf.classList.add("tree-leaf");
    if (!leaf.textContent.trim()) leaf.textContent = fallback;
    return leaf;
  }

  function renderTreeChildren(children, list) {
    children.forEach(function (node, name) {
      const item = document.createElement("li");
      item.className = "tree-item";
      if (node.children.size === 0) {
        item.appendChild(treeLeaf(node.leaf, name));
        list.appendChild(item);
        return;
      }
      const branch = document.createElement("details");
      branch.className = "tree-branch";
      branch.open = true;
      const summary = document.createElement("summary");
      summary.className = "tree-summary";
      const label = document.createElement("span");
      label.className = "tree-label";
      label.textContent = name;
      summary.appendChild(label);
      branch.appendChild(summary);
      const nested = document.createElement("ul");
      nested.className = "tree-list";
      if (node.leaf) nested.appendChild(treeLeaf(node.leaf, name));
      renderTreeChildren(node.children, nested);
      branch.appendChild(nested);
      item.appendChild(branch);
      list.appendChild(item);
    });
  }

  function initTrees() {
    document.querySelectorAll("[data-tree]").forEach(function (container) {
      if (container.dataset.treeReady === "1") return;
      const items = Array.prototype.slice.call(container.querySelectorAll("[data-path]"));
      if (items.length === 0) {
        console.warn("data-tree is missing [data-path] items");
        return;
      }
      const root = { children: new Map(), leaf: null };
      const unpathed = [];
      let valid = 0;
      items.forEach(function (item) {
        const raw = (item.getAttribute("data-path") || "").trim();
        const segments = raw.split("/").filter(Boolean);
        if (segments.length === 0) {
          unpathed.push(item);
          return;
        }
        valid += 1;
        let node = root;
        segments.forEach(function (segment) {
          if (!node.children.has(segment)) {
            node.children.set(segment, { children: new Map(), leaf: null });
          }
          node = node.children.get(segment);
        });
        node.leaf = item;
      });
      if (valid === 0) {
        console.warn("data-tree items do not carry usable data-path values");
        return;
      }
      const list = document.createElement("ul");
      list.className = "tree-list";
      renderTreeChildren(root.children, list);
      unpathed.forEach(function (item) {
        const extra = document.createElement("li");
        extra.className = "tree-item";
        extra.appendChild(treeLeaf(item, item.textContent.trim() || "—"));
        list.appendChild(extra);
      });
      container.replaceChildren(list);
      container.dataset.treeReady = "1";
    });
  }

  /* -------------------------------------------------------------- scrollspy */

  function initScrollspies() {
    document.querySelectorAll("[data-scrollspy]").forEach(function (nav) {
      if (nav.dataset.scrollspyReady === "1") return;
      const links = Array.prototype.slice.call(nav.querySelectorAll('a[href^="#"]'));
      const targets = [];
      links.forEach(function (link) {
        const raw = link.getAttribute("href");
        if (!raw || raw.length < 2) return;
        let id = raw.slice(1);
        try { id = decodeURIComponent(id); } catch (error) { /* keep the raw fragment */ }
        const target = id ? document.getElementById(id) : null;
        if (target) targets.push({ link: link, target: target });
      });
      if (targets.length === 0) return;
      nav.dataset.scrollspyReady = "1";
      const reducedMotion = window.matchMedia("(prefers-reduced-motion: reduce)");
      let frame = 0;
      let current = null;

      function activate(entry) {
        if (!entry || entry === current) return;
        current = entry;
        targets.forEach(function (item) {
          const active = item === entry;
          item.link.classList.toggle("active", active);
          if (active) item.link.setAttribute("aria-current", "true");
          else item.link.removeAttribute("aria-current");
        });
      }

      function update() {
        frame = 0;
        let active = targets[0];
        targets.forEach(function (entry) {
          if (entry.target.getBoundingClientRect().top <= 96) active = entry;
        });
        const bottom = window.scrollY + window.innerHeight >= document.documentElement.scrollHeight - 4;
        if (bottom) active = targets[targets.length - 1];
        activate(active);
      }

      function schedule() {
        if (frame) return;
        frame = window.requestAnimationFrame(update);
      }

      targets.forEach(function (entry) {
        entry.link.addEventListener("click", function (event) {
          if (event.defaultPrevented || event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
          event.preventDefault();
          activate(entry);
          try { window.history.replaceState(null, "", "#" + entry.target.id); } catch (error) { /* ignore */ }
          const top = entry.target.getBoundingClientRect().top + window.scrollY - 76;
          window.scrollTo({ top: Math.max(0, top), behavior: reducedMotion.matches ? "auto" : "smooth" });
        });
      });

      window.addEventListener("scroll", schedule, { passive: true });
      window.addEventListener("resize", schedule);
      update();
    });
  }

  initTables();
  initTrees();
  initScrollspies();

  document.addEventListener("keydown", function (event) {
    if (event.key === "Escape") {
      if (palette && palette.open) {
        event.preventDefault();
        closePalette();
        return;
      }
      if (drawerOpen) {
        event.preventDefault();
        setDrawer(false, true);
        return;
      }
      closePopovers(true);
      return;
    }
    if (event.defaultPrevented || event.altKey) return;
    if (event.key.toLowerCase() === "k" && (event.metaKey || event.ctrlKey)) {
      event.preventDefault();
      if (palette && palette.open) closePalette();
      else if (!document.querySelector("dialog[open]")) openPalette();
      return;
    }
    if (event.key === "/" && !isTyping(event.target) && !(palette && palette.open) && !document.querySelector("dialog[open]")) {
      event.preventDefault();
      openPalette();
    }
  });
})();

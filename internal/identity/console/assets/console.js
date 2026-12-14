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
      const text = target.textContent.trim();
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

  document.addEventListener("submit", function (event) {
    const form = event.target;
    if (!(form instanceof HTMLFormElement)) return;
    if (form.dataset.atriumConfirmed === "1") {
      delete form.dataset.atriumConfirmed;
      return;
    }
    const message = form.getAttribute("data-confirm");
    if (!message) return;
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

  /* ---------------------------------------------------------- command palette */

  const palette = document.getElementById("commandPalette");
  const paletteInput = document.getElementById("commandInput");
  const paletteList = document.getElementById("commandList");
  const paletteEmpty = document.getElementById("commandEmpty");
  const paletteTrigger = document.getElementById("commandTrigger");
  const paletteClose = document.getElementById("commandClose");
  let paletteReturnFocus = null;
  let paletteItems = [];
  let paletteActive = -1;

  function buildPalette() {
    if (!paletteList || paletteItems.length > 0) return;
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
    paletteItems = Array.prototype.slice.call(paletteList.querySelectorAll(".command-item"));
  }

  function visiblePaletteItems() {
    return paletteItems.filter(function (item) { return !item.hidden; });
  }

  function setPaletteActive(index) {
    const visible = visiblePaletteItems();
    paletteItems.forEach(function (item) {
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
    paletteItems.forEach(function (item) {
      item.hidden = query !== "" && item.dataset.label.indexOf(query) === -1;
    });
    const visible = visiblePaletteItems();
    if (paletteEmpty) paletteEmpty.hidden = visible.length !== 0;
    setPaletteActive(0);
  }

  function openPalette(trigger) {
    if (!palette || !paletteInput) return;
    if (document.querySelector("dialog[open]")) return;
    buildPalette();
    paletteReturnFocus = trigger || document.activeElement;
    paletteInput.value = "";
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
    paletteInput.addEventListener("input", filterPalette);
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

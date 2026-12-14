(function () {
  "use strict";

  const sidebar = document.getElementById("sidebar");
  const toggle = document.getElementById("menuToggle");
  if (sidebar && toggle) {
    toggle.addEventListener("click", function () {
      sidebar.classList.toggle("open");
      toggle.setAttribute("aria-expanded", sidebar.classList.contains("open") ? "true" : "false");
    });
    document.addEventListener("click", function (event) {
      if (!sidebar.classList.contains("open")) return;
      if (sidebar.contains(event.target) || toggle.contains(event.target)) return;
      sidebar.classList.remove("open");
      toggle.setAttribute("aria-expanded", "false");
    });
  }

  document.addEventListener("submit", function (event) {
    const form = event.target;
    if (!(form instanceof HTMLFormElement)) return;
    const message = form.getAttribute("data-confirm");
    if (message) {
      const typed = form.getAttribute("data-confirm-typed");
      if (typed) {
        const answer = window.prompt(message + "\n\n" + window.AtriumT("输入客户端标识以确认：") + typed);
        if (answer !== typed) {
          event.preventDefault();
          return;
        }
      } else if (!window.confirm(message)) {
        event.preventDefault();
      }
    }
  });

  document.querySelectorAll("[data-copy]").forEach(function (button) {
    button.addEventListener("click", async function () {
      const target = document.querySelector(button.getAttribute("data-copy"));
      if (!target) return;
      try {
        await navigator.clipboard.writeText(target.textContent.trim());
        const previous = button.textContent;
        button.textContent = window.AtriumT("已复制");
        window.setTimeout(function () { button.textContent = previous; }, 1200);
      } catch (error) {
        window.prompt(window.AtriumT("复制此值"), target.textContent.trim());
      }
    });
  });
})();

(function () {
  var form = document.querySelector("form[data-bulk-form]");
  if (!form) return;
  var boxes = Array.prototype.slice.call(document.querySelectorAll('input[name="identity_ids"]'));
  var selectAll = document.querySelector("[data-select-all]");
  var bar = form.querySelector("[data-bulk-bar]");
  var count = form.querySelector("[data-bulk-count]");
  var template = count ? count.getAttribute("data-count-template") : "";

  function selected() {
    var total = 0;
    boxes.forEach(function (box) {
      if (box.checked) total += 1;
    });
    return total;
  }

  function sync() {
    var total = selected();
    if (bar) bar.hidden = total === 0;
    if (count && template) count.textContent = template.replace("%d", String(total));
    if (selectAll) {
      selectAll.checked = total > 0 && total === boxes.length;
      selectAll.indeterminate = total > 0 && total < boxes.length;
    }
  }

  boxes.forEach(function (box) {
    box.addEventListener("change", sync);
  });
  if (selectAll) {
    selectAll.addEventListener("change", function () {
      boxes.forEach(function (box) {
        box.checked = selectAll.checked;
      });
      sync();
    });
  }
  sync();
})();

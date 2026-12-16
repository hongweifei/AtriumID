(function () {
  var links = document.querySelectorAll(".lang-switch a");
  if (!links.length) return;
  var params = new URLSearchParams(window.location.search);
  Array.prototype.forEach.call(links, function (link) {
    var match = /[?&]lang=([^&]*)/.exec(link.getAttribute("href") || "");
    if (!match) return;
    params.set("lang", decodeURIComponent(match[1]));
    link.setAttribute("href", "?" + params.toString() + window.location.hash);
  });
})();

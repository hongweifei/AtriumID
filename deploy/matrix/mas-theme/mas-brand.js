/* Atrium DOM brand layer for the MAS React account app.
 * This is the single intentional exception to template-only branding: MAS
 * 1.31.0 serves the account UI from prebuilt frontend assets that we cannot
 * rebuild from this repository. It rewrites only visible text and visible
 * accessibility attributes, never React state, form values or protocol URLs.
 */
(function (globalObject) {
  "use strict";

  var mappingVersion = "2026-12-13-mas-1.31.0";
  var root = typeof document !== "undefined" ? document.getElementById("root") : null;
  var brandNode = typeof document !== "undefined" ? document.querySelector(".atrium-brand-name") : null;
  var brand = root ? (root.getAttribute("data-service-name") || "").trim() : "";
  if (!brand && brandNode) {
    brand = (brandNode.textContent || "").trim();
  }
  if (!brand) {
    brand = "Atrium";
  }

  var literalReplacements = [
    { find: "Matrix Authentication Service", replace: brand },
    { find: "Matrix ID", replace: "组织账号" },
  ];
  var wordReplacements = [
    { re: new RegExp("\\bMatrix\\b", "g"), replace: brand, excludeTrailingDot: true },
    { re: new RegExp("\\bHomeserver\\b", "g"), replace: "服务地址", excludeTrailingDot: false },
    { re: new RegExp("\\bhomeserver\\b", "g"), replace: "服务地址", excludeTrailingDot: false },
    { re: new RegExp("\\bHome [Ss]erver\\b", "g"), replace: "服务地址", excludeTrailingDot: false },
  ];
  var skipTags = {
    script: true,
    style: true,
    code: true,
    pre: true,
    kbd: true,
    samp: true,
    textarea: true,
  };
  var attributeKeys = ["placeholder", "title", "aria-label", "alt"];
  var attributeFilter = ["placeholder", "title", "aria-label", "alt"];
  var rawMatrixID = /^@[^\s:]+:[^\s]+$/;

  function replaceWords(value, item) {
    return value.replace(item.re, function (match, offset, whole) {
      if (item.excludeTrailingDot && whole.charAt(offset + match.length) === ".") {
        return match;
      }
      return item.replace;
    });
  }

  function rewriteBrandText(value) {
    if (!value) {
      return value;
    }
    var result = value;
    for (var i = 0; i < literalReplacements.length; i++) {
      var item = literalReplacements[i];
      result = result.split(item.find).join(item.replace);
    }
    for (var j = 0; j < wordReplacements.length; j++) {
      result = replaceWords(result, wordReplacements[j]);
    }
    return result;
  }

  function looksOpaque(value) {
    return (
      value.indexOf("://") !== -1 ||
      value.indexOf("/_matrix/") !== -1 ||
      (value.charAt(0) === "@" && value.indexOf(":") !== -1)
    );
  }

  // Visible-ID normalisation is DOM-only. It replaces an entire raw Matrix ID
  // text node (for example an account ID line or a register username hint) with
  // the organization-account label. Protocol attributes and scripts are never
  // touched.
  function rewriteVisibleText(value) {
    if (!value) {
      return value;
    }
    var trimmed = value.trim();
    if (rawMatrixID.test(trimmed)) {
      return value.replace(trimmed, "组织账号");
    }
    return rewriteBrandText(value);
  }

  function isSkippedTextNode(node) {
    var inTitle = false;
    var inHead = false;
    for (var parent = node.parentElement; parent; parent = parent.parentElement) {
      var tag = parent.tagName.toLowerCase();
      if (skipTags[tag]) {
        return true;
      }
      if (tag === "title") {
        inTitle = true;
      }
      if (tag === "head") {
        inHead = true;
      }
    }
    return inHead && !inTitle;
  }

  function rewriteTextNode(node) {
    if (!node || node.nodeType !== 3) {
      return;
    }
    var value = node.nodeValue;
    if (!value || !/\S/.test(value) || isSkippedTextNode(node)) {
      return;
    }
    var trimmed = value.trim();
    if (rawMatrixID.test(trimmed)) {
      node.nodeValue = value.replace(trimmed, "组织账号");
      return;
    }
    if (looksOpaque(trimmed)) {
      return;
    }
    var next = rewriteVisibleText(value);
    if (next !== value) {
      node.nodeValue = next;
    }
  }

  function rewriteAttribute(element, key) {
    var value = element.getAttribute(key);
    if (value === null) {
      return;
    }
    var next = rewriteBrandText(value);
    if (next !== value) {
      element.setAttribute(key, next);
    }
  }

  function rewriteElementAttributes(element) {
    if (!element || element.nodeType !== 1) {
      return;
    }
    for (var i = 0; i < attributeKeys.length; i++) {
      rewriteAttribute(element, attributeKeys[i]);
    }
  }

  function applyTree(treeRoot) {
    if (!treeRoot || typeof document === "undefined") {
      return;
    }
    if (treeRoot.nodeType === 1) {
      rewriteElementAttributes(treeRoot);
    } else if (treeRoot.nodeType === 3) {
      rewriteTextNode(treeRoot);
    }
    var walker = document.createTreeWalker(treeRoot, 5);
    var node = walker.nextNode();
    while (node) {
      if (node.nodeType === 1) {
        rewriteElementAttributes(node);
      } else if (node.nodeType === 3) {
        rewriteTextNode(node);
      }
      node = walker.nextNode();
    }
  }

  function start() {
    applyTree(document.documentElement);
    if (typeof MutationObserver === "undefined") {
      return;
    }
    var observer = new MutationObserver(function (mutations) {
      for (var i = 0; i < mutations.length; i++) {
        var mutation = mutations[i];
        if (mutation.type === "attributes") {
          rewriteElementAttributes(mutation.target);
        } else if (mutation.type === "characterData") {
          rewriteTextNode(mutation.target);
        } else if (mutation.type === "childList") {
          for (var j = 0; j < mutation.addedNodes.length; j++) {
            applyTree(mutation.addedNodes[j]);
          }
        }
      }
    });
    observer.observe(document.documentElement, {
      subtree: true,
      childList: true,
      characterData: true,
      attributes: true,
      attributeFilter: attributeFilter,
    });
  }

  var api = {
    version: mappingVersion,
    rewrite: rewriteBrandText,
    text: rewriteVisibleText,
    opaque: looksOpaque,
    apply: applyTree,
  };
  try {
    Object.defineProperty(globalObject, "__atriumMasBrand", {
      value: api,
      configurable: true,
    });
  } catch (error) {
    globalObject.__atriumMasBrand = api;
  }

  if (typeof document !== "undefined" && document.documentElement) {
    if (document.readyState === "loading") {
      document.addEventListener("DOMContentLoaded", start, { once: true });
    } else {
      start();
    }
  }
})(typeof window !== "undefined" ? window : globalThis);

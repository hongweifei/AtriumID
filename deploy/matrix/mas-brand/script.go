package main

import (
	"encoding/json"
	"strings"
)

type jsLiteralReplacement struct {
	Find    string `json:"find"`
	Replace string `json:"replace"`
}

type jsWordReplacement struct {
	Pattern            string `json:"pattern"`
	Replace            string `json:"replace"`
	ExcludeTrailingDot bool   `json:"excludeTrailingDot"`
}

type jsMapping struct {
	Version  string                 `json:"version"`
	Brand    string                 `json:"brand"`
	Literals []jsLiteralReplacement `json:"literals"`
	Words    []jsWordReplacement    `json:"words"`
}

func brandMappingForJS(brand string) jsMapping {
	mapping := jsMapping{
		Version:  brandMappingVersion,
		Brand:    brand,
		Literals: make([]jsLiteralReplacement, 0, len(brandLiteralReplacements)),
		Words:    make([]jsWordReplacement, 0, len(brandWordReplacements)),
	}
	for _, item := range brandLiteralReplacements {
		mapping.Literals = append(mapping.Literals, jsLiteralReplacement{
			Find:    item.Find,
			Replace: resolveReplacement(item.Replace, brand),
		})
	}
	for _, item := range brandWordReplacements {
		mapping.Words = append(mapping.Words, jsWordReplacement{
			Pattern:            item.Pattern,
			Replace:            resolveReplacement(item.Replace, brand),
			ExcludeTrailingDot: item.ExcludeTrailingDot,
		})
	}
	return mapping
}

func brandScript(cfg brandConfig) string {
	encoded, err := json.Marshal(brandMappingForJS(cfg.BrandName))
	if err != nil {
		// All fields are plain strings, so Marshal cannot fail; keep the
		// failure visible instead of serving a script with an empty mapping.
		panic("序列化品牌映射失败: " + err.Error())
	}
	return strings.Replace(brandScriptTemplate, "__MAPPING__", string(encoded), 1)
}

const brandScriptTemplate = `(function (globalObject) {
  "use strict";

  var mapping = __MAPPING__;
  var literalReplacements = mapping.literals;
  var wordReplacements = mapping.words.map(function (item) {
    return {
      re: new RegExp(item.pattern, "g"),
      replace: item.replace,
      excludeTrailingDot: item.excludeTrailingDot,
    };
  });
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
    if (!value || !/\S/.test(value) || isSkippedTextNode(node) || looksOpaque(value.trim())) {
      return;
    }
    var next = rewriteBrandText(value);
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

  function applyTree(root) {
    if (!root || typeof document === "undefined") {
      return;
    }
    if (root.nodeType === 1) {
      rewriteElementAttributes(root);
    } else if (root.nodeType === 3) {
      rewriteTextNode(root);
    }
    var walker = document.createTreeWalker(root, 5);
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
    version: mapping.version,
    rewrite: rewriteBrandText,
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
`

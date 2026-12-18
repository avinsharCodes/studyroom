(function () {
  // 1. Disable right-click context menu site-wide
  document.addEventListener("contextmenu", function (ev) {
    ev.preventDefault();
  });

  // 2. Prevent accidental drag-and-drop extraction of text/media and selection inside study stage
  document.addEventListener("dragstart", function (ev) {
    ev.preventDefault();
  });
  document.addEventListener("selectstart", function (ev) {
    if (ev.target && ev.target.closest && ev.target.closest("#doc-stage-wrap, #screen-video-wrap")) {
      ev.preventDefault();
    }
  });
  document.addEventListener("copy", function (ev) {
    if (ev.target && ev.target.closest && ev.target.closest("#doc-stage-wrap")) {
      ev.preventDefault();
    }
  });

  // 3. Block common DevTools / View-Source / Save shortcuts
  document.addEventListener("keydown", function (ev) {
    var key = (ev.key || "").toUpperCase();
    var ctrlOrMeta = ev.ctrlKey || ev.metaKey;
    if (key === "F12") {
      ev.preventDefault();
      return;
    }
    if (ctrlOrMeta && ev.shiftKey && (key === "I" || key === "J" || key === "C")) {
      ev.preventDefault();
      return;
    }
    if (ctrlOrMeta && (key === "U" || key === "S")) {
      ev.preventDefault();
    }
  });

  // 4. Turn off spellcheck/autocomplete/translation attributes on study/exam forms
  function hardenInputs(scope) {
    (scope || document).querySelectorAll("input, textarea, form").forEach(function (el) {
      el.setAttribute("spellcheck", "false");
      el.setAttribute("autocomplete", "off");
      el.setAttribute("translate", "no");
    });
  }

  // 5. Best-effort guard against extension-injected DOM overlays / scripts / iframes
  var extSelectorPrefixes = ["grammarly-", "monica-", "loom-", "quillbot-", "deepl-", "liner-"];
  function isExtensionNode(node) {
    if (!node || node.nodeType !== 1) return false;
    var tag = (node.tagName || "").toLowerCase();
    if (tag === "iframe" || tag === "script") {
      var src = node.getAttribute("src") || "";
      if (src.indexOf("extension://") !== -1 || src.indexOf("chrome-extension://") !== -1 || src.indexOf("moz-extension://") !== -1) {
        return true;
      }
      if (tag === "script" && !src && node.getAttribute("data-sr-inline") !== "1") {
        // Leave StudyRoom's inline scripts untouched, only target extension markers
      }
    }
    for (var i = 0; i < extSelectorPrefixes.length; i++) {
      if (tag.indexOf(extSelectorPrefixes[i]) === 0) return true;
    }
    var attrs = node.attributes;
    if (attrs) {
      for (var j = 0; j < attrs.length; j++) {
        var name = attrs[j].name.toLowerCase();
        var val = (attrs[j].value || "").toLowerCase();
        if (name.indexOf("data-gr-") === 0 || name.indexOf("data-grammarly") === 0 || val.indexOf("extension://") !== -1) {
          return true;
        }
      }
    }
    return false;
  }

  var warnedExtension = false;
  function startExtensionObserver() {
    if (!window.MutationObserver || !document.documentElement) return;
    var obs = new MutationObserver(function (mutations) {
      mutations.forEach(function (m) {
        m.addedNodes.forEach(function (n) {
          if (isExtensionNode(n)) {
            try { n.remove(); } catch (e) {}
            if (!warnedExtension && window.studyToast) {
              warnedExtension = true;
              window.studyToast("Browser extension injection blocked on this page.");
            }
          }
        });
      });
    });
    obs.observe(document.documentElement, { childList: true, subtree: true });
  }

  document.addEventListener("DOMContentLoaded", function () {
    hardenInputs(document);
    startExtensionObserver();
  });
  document.addEventListener("htmx:afterSwap", function (ev) {
    hardenInputs(ev.detail && ev.detail.target ? ev.detail.target : document);
  });
})();

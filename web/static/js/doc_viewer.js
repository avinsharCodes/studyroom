(function () {
  var state = {
    roomCode: "",
    docsKey: "",
    docs: [],
    kind: "",
    pdfDoc: null,
    mdPages: [],
    page: 1,
    totalPages: 1,
    zoom: 1.0,
    fitWidth: true,
    renderSeq: 0,
    activeTask: null
  };

  function el(id) { return document.getElementById(id); }

  function storageKey() {
    return "sr_doc_page_" + state.roomCode;
  }

  function savePage() {
    try { sessionStorage.setItem(storageKey(), String(state.page)); } catch (e) {}
  }

  function loadSavedPage() {
    try {
      var v = parseInt(sessionStorage.getItem(storageKey()) || "1", 10);
      return isNaN(v) || v < 1 ? 1 : v;
    } catch (e) { return 1; }
  }

  function updateControls() {
    var curEl = el("doc-page-input");
    var totEl = el("doc-total-pages");
    var zoomEl = el("doc-zoom-label");
    var prevBtn = el("doc-prev-btn");
    var nextBtn = el("doc-next-btn");
    if (curEl) curEl.value = String(state.page);
    if (totEl) totEl.textContent = String(state.totalPages);
    if (zoomEl) zoomEl.textContent = state.fitWidth ? "Fit" : Math.round(state.zoom * 100) + "%";
    if (prevBtn) prevBtn.disabled = state.page <= 1;
    if (nextBtn) nextBtn.disabled = state.page >= state.totalPages;
  }

  function themeColors() {
    var cs = getComputedStyle(document.documentElement);
    return {
      bg: cs.getPropertyValue("--surface").trim() || "#ffffff",
      text: cs.getPropertyValue("--text").trim() || "#0f172a",
      muted: cs.getPropertyValue("--text-muted").trim() || "#475569",
      accent: cs.getPropertyValue("--accent").trim() || "#254b85",
      codeBg: cs.getPropertyValue("--surface-2").trim() || "#e3e9f2",
      border: cs.getPropertyValue("--border").trim() || "#cdd6e4"
    };
  }

  function wrapCanvasText(ctx, text, maxWidth) {
    var lines = [];
    var current = "";
    for (var i = 0; i < text.length; i++) {
      var ch = text[i];
      var next = current + ch;
      if (ctx.measureText(next).width > maxWidth && current.length > 0) {
        // Break at last space for Latin words if available near the end
        var lastSpace = current.lastIndexOf(" ");
        if (lastSpace > current.length * 0.55 && ch !== " ") {
          lines.push(current.slice(0, lastSpace));
          current = current.slice(lastSpace + 1) + ch;
        } else {
          lines.push(current);
          current = ch === " " ? "" : ch;
        }
      } else {
        current = next;
      }
    }
    if (current.length > 0 || lines.length === 0) {
      lines.push(current);
    }
    return lines;
  }

  function paginateMarkdown(text) {
    var pageW = 820;
    var pageH = 1040;
    var padX = 44;
    var padY = 44;
    var maxW = pageW - padX * 2;
    var maxY = pageH - padY;

    var off = document.createElement("canvas");
    var ctx = off.getContext("2d");
    var rawLines = String(text || "").replace(/\r\n/g, "\n").split("\n");
    var pages = [[]];
    var y = padY;
    var inCode = false;

    function pushEntry(entry, height) {
      if (y + height > maxY && pages[pages.length - 1].length > 0) {
        pages.push([]);
        y = padY;
      }
      entry.y = y;
      pages[pages.length - 1].push(entry);
      y += height;
    }

    for (var i = 0; i < rawLines.length; i++) {
      var line = rawLines[i];
      var trimmed = line.trim();
      if (trimmed.indexOf("```") === 0) {
        inCode = !inCode;
        y += 6;
        continue;
      }
      if (inCode) {
        ctx.font = "14px ui-monospace, SFMono-Regular, Menlo, Consolas, monospace";
        var codeWrapped = wrapCanvasText(ctx, line, maxW - 16);
        for (var ci = 0; ci < codeWrapped.length; ci++) {
          pushEntry({ kind: "code", text: codeWrapped[ci], font: ctx.font, x: padX + 8 }, 20);
        }
        continue;
      }
      if (trimmed === "") {
        y += 12;
        continue;
      }
      var font = '16px -apple-system, BlinkMacSystemFont, "Segoe UI", "Noto Sans JP", sans-serif';
      var lineH = 25;
      var kind = "p";
      var indent = 0;
      var display = line;
      if (trimmed.indexOf("### ") === 0) {
        font = '700 18px -apple-system, BlinkMacSystemFont, "Segoe UI", "Noto Sans JP", sans-serif';
        lineH = 28;
        kind = "h";
        display = trimmed.slice(4);
      } else if (trimmed.indexOf("## ") === 0) {
        font = '700 21px -apple-system, BlinkMacSystemFont, "Segoe UI", "Noto Sans JP", sans-serif';
        lineH = 32;
        kind = "h";
        display = trimmed.slice(3);
      } else if (trimmed.indexOf("# ") === 0) {
        font = '700 25px -apple-system, BlinkMacSystemFont, "Segoe UI", "Noto Sans JP", sans-serif';
        lineH = 36;
        kind = "h";
        display = trimmed.slice(2);
      } else if (trimmed.indexOf("> ") === 0) {
        kind = "quote";
        indent = 16;
        display = trimmed.slice(2);
      } else if (/^[-*+]\s+/.test(trimmed)) {
        indent = 18;
        display = "• " + trimmed.replace(/^[-*+]\s+/, "");
      }
      display = display.replace(/\*\*(.*?)\*\*/g, "$1").replace(/`([^`]+)`/g, "$1");
      ctx.font = font;
      var wrapped = wrapCanvasText(ctx, display, maxW - indent);
      for (var wi = 0; wi < wrapped.length; wi++) {
        pushEntry({ kind: kind, text: wrapped[wi], font: font, x: padX + indent }, lineH);
      }
      if (kind === "h") y += 6;
    }

    return { pages: pages, width: pageW, height: pageH };
  }

  function containerScale(naturalW) {
    var wrap = el("doc-canvas-scroll");
    if (!state.fitWidth || !wrap || naturalW <= 0) {
      return state.zoom;
    }
    var avail = Math.max(260, wrap.clientWidth - 24);
    return Math.min(2.5, Math.max(0.4, avail / naturalW));
  }

  // Paint a readable message on #doc-canvas when a study file fails to load or render.
  function drawDocError(msg) {
    var canvas = el("doc-canvas");
    if (!canvas) return;
    var ctx = canvas.getContext("2d");
    var colors = themeColors();
    canvas.width = 640;
    canvas.height = 180;
    canvas.style.width = "100%";
    canvas.style.height = "auto";
    ctx.fillStyle = colors.bg;
    ctx.fillRect(0, 0, canvas.width, canvas.height);
    ctx.fillStyle = colors.text;
    ctx.font = '600 16px -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif';
    ctx.textAlign = "center";
    ctx.textBaseline = "middle";
    ctx.fillText(msg, canvas.width / 2, canvas.height / 2);
  }

  async function renderCurrentPage() {
    var canvas = el("doc-canvas");
    if (!canvas) return;
    var seq = ++state.renderSeq;
    var dpr = Math.min(2.5, window.devicePixelRatio || 1);
    var ctx = canvas.getContext("2d");

    if (state.kind === "pdf" && state.pdfDoc) {
      if (state.activeTask && state.activeTask.cancel) {
        try { state.activeTask.cancel(); } catch (e) {}
      }
      var pdfPage = await state.pdfDoc.getPage(state.page);
      if (seq !== state.renderSeq) return;
      var baseVP = pdfPage.getViewport({ scale: 1 });
      var scale = containerScale(baseVP.width);
      var vp = pdfPage.getViewport({ scale: scale * dpr });
      canvas.width = Math.floor(vp.width);
      canvas.height = Math.floor(vp.height);
      canvas.style.width = Math.floor(vp.width / dpr) + "px";
      canvas.style.height = Math.floor(vp.height / dpr) + "px";
      var task = pdfPage.render({ canvasContext: ctx, viewport: vp, background: "#ffffff" });
      state.activeTask = task;
      try {
        await task.promise;
      } catch (e) {
        if (e && e.name === "RenderingCancelledException") return;
        console.error("PDF page render failed:", e);
        var rMsg = "Failed rendering PDF page: " + (e && e.message ? e.message : "unknown error");
        drawDocError(rMsg);
        if (window.studyToast) window.studyToast(rMsg);
      }
      updateControls();
      return;
    }

    if (state.kind === "image" && state.docs[state.page - 1]) {
      var imgUrl = "/r/" + state.roomCode + "/docs/" + (state.page - 1);
      var resp = await fetch(imgUrl, { credentials: "same-origin" });
      if (!resp.ok || seq !== state.renderSeq) return;
      var blob = await resp.blob();
      var objUrl = URL.createObjectURL(blob);
      var img = new Image();
      img.onload = function () {
        if (seq !== state.renderSeq) {
          URL.revokeObjectURL(objUrl);
          return;
        }
        var scale = containerScale(img.naturalWidth);
        var cssW = Math.floor(img.naturalWidth * scale);
        var cssH = Math.floor(img.naturalHeight * scale);
        canvas.width = Math.floor(cssW * dpr);
        canvas.height = Math.floor(cssH * dpr);
        canvas.style.width = cssW + "px";
        canvas.style.height = cssH + "px";
        ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
        ctx.clearRect(0, 0, cssW, cssH);
        ctx.drawImage(img, 0, 0, cssW, cssH);
        URL.revokeObjectURL(objUrl);
        updateControls();
      };
      img.src = objUrl;
      return;
    }

    if (state.kind === "markdown" && state.mdPages.pages) {
      var pIdx = Math.min(state.page - 1, state.mdPages.pages.length - 1);
      var entries = state.mdPages.pages[pIdx] || [];
      var w = state.mdPages.width;
      var h = state.mdPages.height;
      var scale = containerScale(w);
      var cssW = Math.floor(w * scale);
      var cssH = Math.floor(h * scale);
      canvas.width = Math.floor(cssW * dpr);
      canvas.height = Math.floor(cssH * dpr);
      canvas.style.width = cssW + "px";
      canvas.style.height = cssH + "px";
      ctx.setTransform(scale * dpr, 0, 0, scale * dpr, 0, 0);

      var colors = themeColors();
      ctx.fillStyle = colors.bg;
      ctx.fillRect(0, 0, w, h);
      ctx.textBaseline = "top";
      for (var i = 0; i < entries.length; i++) {
        var it = entries[i];
        if (it.kind === "code") {
          ctx.fillStyle = colors.codeBg;
          ctx.fillRect(44, it.y - 2, w - 88, 22);
          ctx.fillStyle = colors.text;
        } else if (it.kind === "quote") {
          ctx.fillStyle = colors.accent;
          ctx.fillRect(44, it.y, 3, 20);
          ctx.fillStyle = colors.muted;
        } else if (it.kind === "h") {
          ctx.fillStyle = colors.accent;
        } else {
          ctx.fillStyle = colors.text;
        }
        ctx.font = it.font;
        ctx.fillText(it.text, it.x, it.y);
      }
      updateControls();
    }
  }

  function setPage(next) {
    var clamped = Math.max(1, Math.min(state.totalPages, next));
    if (clamped === state.page) return;
    state.page = clamped;
    savePage();
    renderCurrentPage();
  }

  function bindEventsOnce() {
    var wrap = el("doc-stage-wrap");
    if (!wrap || wrap.dataset.bound === "1") return;
    wrap.dataset.bound = "1";

    wrap.addEventListener("click", function (ev) {
      var btn = ev.target && ev.target.closest ? ev.target.closest("button") : null;
      if (!btn) return;
      if (btn.id === "doc-prev-btn") setPage(state.page - 1);
      else if (btn.id === "doc-next-btn") setPage(state.page + 1);
      else if (btn.id === "doc-zoom-out") {
        state.fitWidth = false;
        state.zoom = Math.max(0.5, state.zoom - 0.2);
        renderCurrentPage();
      } else if (btn.id === "doc-zoom-in") {
        state.fitWidth = false;
        state.zoom = Math.min(2.5, state.zoom + 0.2);
        renderCurrentPage();
      } else if (btn.id === "doc-zoom-fit") {
        state.fitWidth = true;
        renderCurrentPage();
      }
    });

    var inp = el("doc-page-input");
    if (inp) {
      inp.addEventListener("change", function () {
        var n = parseInt(inp.value, 10);
        if (!isNaN(n)) setPage(n);
      });
    }
  }

  window.initRoomDocViewer = async function () {
    var wrap = el("doc-stage-wrap");
    if (!wrap) return;
    bindEventsOnce();

    var roomCode = wrap.getAttribute("data-room-code") || "";
    var docsRaw = wrap.getAttribute("data-docs") || "[]";
    var canvas = el("doc-canvas");
    if (roomCode === state.roomCode && docsRaw === state.docsKey && state.totalPages > 0) {
      wrap.dataset.docKind = state.kind;
      if (canvas && canvas.dataset.rendered !== "1") {
        canvas.dataset.rendered = "1";
        updateControls();
        renderCurrentPage();
      }
      return;
    }

    var docs = [];
    try { docs = JSON.parse(docsRaw); } catch (e) { docs = []; }
    state.roomCode = roomCode;
    state.docsKey = docsRaw;
    state.docs = docs;
    state.pdfDoc = null;
    state.mdPages = [];
    if (!docs || docs.length === 0) return;

    state.kind = docs[0].kind;
    wrap.dataset.docKind = state.kind;
    var saved = loadSavedPage();

    if (state.kind === "pdf") {
      if (!window.pdfjsLib) {
        drawDocError("PDF viewer library failed to load.");
        return;
      }
      try {
        window.pdfjsLib.GlobalWorkerOptions.workerSrc = "/static/js/pdf.worker.min.js";
        var pdfResp = await fetch("/r/" + roomCode + "/docs/0", { credentials: "same-origin" });
        if (!pdfResp.ok) {
          throw new Error("PDF fetch failed (" + pdfResp.status + ")");
        }
        var pdfBytes = new Uint8Array(await pdfResp.arrayBuffer());
        var task = window.pdfjsLib.getDocument({
          data: pdfBytes,
          cMapUrl: "/static/pdfjs/cmaps/",
          cMapPacked: true,
          standardFontDataUrl: "/static/pdfjs/standard_fonts/",
          isEvalSupported: false
        });
        state.pdfDoc = await task.promise;
        state.totalPages = state.pdfDoc.numPages || 1;
      } catch (e) {
        console.error("PDF load failed:", e);
        var lMsg = "Failed loading PDF: " + (e && e.message ? e.message : "unknown error");
        drawDocError(lMsg);
        if (window.studyToast) window.studyToast(lMsg);
        return;
      }
    } else if (state.kind === "image") {
      state.totalPages = docs.length;
    } else if (state.kind === "markdown") {
      var resp = await fetch("/r/" + roomCode + "/docs/0", { credentials: "same-origin" });
      var text = resp.ok ? await resp.text() : "Failed to load Markdown document.";
      state.mdPages = paginateMarkdown(text);
      state.totalPages = Math.max(1, state.mdPages.pages.length);
    }

    state.page = Math.min(state.totalPages, saved);
    if (canvas) canvas.dataset.rendered = "1";
    updateControls();
    renderCurrentPage();
  };

  document.addEventListener("DOMContentLoaded", function () { window.initRoomDocViewer(); });
  document.addEventListener("htmx:afterSwap", function () { window.initRoomDocViewer(); });
  window.addEventListener("resize", function () {
    if (state.fitWidth && el("doc-canvas")) renderCurrentPage();
  });
  document.addEventListener("click", function (ev) {
    if (ev.target && ev.target.closest && ev.target.closest("#theme-toggle") && state.kind === "markdown") {
      setTimeout(renderCurrentPage, 30);
    }
  });

  // Read a human-readable error message from a failed fetch response.
  async function readErrMsg(resp, fallback) {
    var txt = "";
    try { txt = await resp.text(); } catch (_) {}
    if (!txt) return fallback;
    try {
      var parsed = JSON.parse(txt);
      if (parsed && parsed.error) return String(parsed.error);
    } catch (_) {}
    return txt.trim();
  }

  // Upload a single File directly to Vercel Blob using an HMAC ticket + client token.
  async function putToVercelBlob(item, file) {
    var tokResp = await fetch("/api/blob-upload", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ ticket: item.ticket })
    });
    if (!tokResp.ok) {
      throw new Error("blob-upload (" + tokResp.status + "): " + await readErrMsg(tokResp, "token error"));
    }
    var tokData = await tokResp.json();
    var encodedPath = item.pathname.split("/").map(encodeURIComponent).join("/");
    var putResp = await fetch("https://blob.vercel-storage.com/" + encodedPath, {
      method: "PUT",
      headers: {
        "Authorization": "Bearer " + tokData.clientToken,
        "x-api-version": "7",
        "x-content-type": item.contentType || file.type || "application/octet-stream"
      },
      body: file
    });
    if (!putResp.ok) {
      throw new Error("blob PUT (" + putResp.status + "): " + await readErrMsg(putResp, "direct upload failed"));
    }
    return putResp.json();
  }

  // Swap stage HTML after a direct fetch upload and re-bind viewer/HTMX handlers.
  function applyStageHTML(html, input) {
    var stageBody = document.getElementById("room-stage-body");
    if (stageBody) {
      stageBody.innerHTML = html;
      if (window.htmx) window.htmx.process(stageBody);
    }
    if (input) input.value = "";
    window.initRoomDocViewer();
    document.dispatchEvent(new CustomEvent("htmx:afterSwap"));
    if (window.studyToast) window.studyToast("Study file ready");
  }

  // Intercept room study file uploads: Go upload for local or <=3.5MB blob batches, browser-to-Blob for >3.5MB.
  document.addEventListener("submit", async function (ev) {
    var form = ev.target;
    if (!form || !form.matches || !form.matches("form[data-doc-form]")) return;
    if (form.dataset.localSubmit === "1") {
      delete form.dataset.localSubmit;
      return;
    }
    var input = form.querySelector("input[type='file']");
    if (!input || !input.files || input.files.length === 0) return;

    ev.preventDefault();
    ev.stopPropagation();

    var roomCode = form.getAttribute("data-room-code") || "";
    var maxMB = parseInt(form.getAttribute("data-max-mb") || "20", 10);
    var files = Array.prototype.slice.call(input.files);
    var totalBytes = 0;
    for (var i = 0; i < files.length; i++) {
      totalBytes += files[i].size;
      if (files[i].size > maxMB * 1024 * 1024) {
        if (window.studyToast) window.studyToast(files[i].name + " exceeds " + maxMB + " MB limit");
        input.value = "";
        return;
      }
    }

    try {
      var meta = files.map(function (f) { return { name: f.name, size: f.size }; });
      var tResp = await fetch("/r/" + roomCode + "/docs/ticket", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ files: meta })
      });
      if (!tResp.ok) {
        throw new Error("ticket (" + tResp.status + "): " + await readErrMsg(tResp, "upload validation failed"));
      }
      var plan = await tResp.json();
      if (plan.mode !== "blob") {
        form.dataset.localSubmit = "1";
        if (window.htmx) window.htmx.trigger(form, "submit");
        else form.submit();
        return;
      }

      if (window.studyToast) window.studyToast("Uploading " + files.length + " file(s)...");
      // Keep small batches under Vercel's 4.5MB serverless body limit via direct Go -> Blob PUT.
      if (totalBytes <= 3.5 * 1024 * 1024) {
        var fd = new FormData();
        for (var j = 0; j < files.length; j++) fd.append("files", files[j]);
        var upResp = await fetch("/r/" + roomCode + "/docs", {
          method: "POST",
          credentials: "same-origin",
          body: fd
        });
        if (!upResp.ok) {
          throw new Error("upload (" + upResp.status + "): " + await readErrMsg(upResp, "upload failed"));
        }
        applyStageHTML(await upResp.text(), input);
        return;
      }

      var committed = [];
      for (var k = 0; k < plan.items.length; k++) {
        var res = await putToVercelBlob(plan.items[k], files[k]);
        committed.push({
          url: res.url,
          name: plan.items[k].originalName,
          kind: plan.items[k].kind
        });
      }
      var cResp = await fetch("/r/" + roomCode + "/docs/commit", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ files: committed })
      });
      if (!cResp.ok) {
        throw new Error("commit (" + cResp.status + "): " + await readErrMsg(cResp, "failed activating uploaded file"));
      }
      applyStageHTML(await cResp.text(), input);
    } catch (err) {
      if (window.studyToast) window.studyToast(err.message || "Upload failed");
      input.value = "";
    }
  }, true);
})();

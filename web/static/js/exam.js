(function () {
  window.studyCopyText = function (text, label) {
    if (!navigator.clipboard) {
      return;
    }
    navigator.clipboard.writeText(text).then(function () {
      window.studyToast(label || "Copied to clipboard");
    });
  };

  window.studyToast = function (msg) {
    var region = document.getElementById("toast-region");
    if (!region) return;
    var el = document.createElement("div");
    el.className = "toast";
    el.textContent = msg;
    region.appendChild(el);
    setTimeout(function () {
      el.remove();
    }, 2400);
  };

  // Support direct Vercel Blob upload (<= 20 MB) on test audio form while keeping local multipart fallback.
  document.addEventListener("submit", async function (ev) {
    var form = ev.target;
    if (!form || !form.matches || !form.matches("form[data-audio-form]")) return;
    if (form.dataset.localSubmit === "1") {
      delete form.dataset.localSubmit;
      return;
    }
    var fileIn = form.querySelector("input[type='file']");
    if (!fileIn || !fileIn.files || !fileIn.files[0]) return;

    ev.preventDefault();
    ev.stopPropagation();

    var file = fileIn.files[0];
    if (file.size > 20 * 1024 * 1024) {
      window.studyToast("Audio exceeds 20 MB limit");
      return;
    }
    var testID = form.getAttribute("data-test-id") || "";
    var secSel = form.querySelector("[name='section_id']");
    try {
      var tResp = await fetch("/tests/" + testID + "/audio/ticket", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ name: file.name, size: file.size })
      });
      if (!tResp.ok) throw new Error(await tResp.text() || "audio validation failed");
      var plan = await tResp.json();
      if (plan.mode !== "blob") {
        form.dataset.localSubmit = "1";
        form.submit();
        return;
      }
      var tokResp = await fetch("/api/blob-upload", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ ticket: plan.ticket })
      });
      if (!tokResp.ok) throw new Error("blob-upload (" + tokResp.status + "): " + (await tokResp.text() || "token error"));
      var tokData = await tokResp.json();
      var encodedPath = plan.pathname.split("/").map(encodeURIComponent).join("/");
      var putResp = await fetch("https://blob.vercel-storage.com/" + encodedPath, {
        method: "PUT",
        headers: {
          "Authorization": "Bearer " + tokData.clientToken,
          "x-api-version": "7",
          "x-content-type": plan.contentType || "audio/mpeg"
        },
        body: file
      });
      if (!putResp.ok) throw new Error("blob audio upload failed");
      var putData = await putResp.json();
      var cResp = await fetch("/tests/" + testID + "/audio/commit", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ url: putData.url, section_id: secSel ? secSel.value : "" })
      });
      if (!cResp.ok) throw new Error(await cResp.text() || "audio commit failed");
      var out = await cResp.json();
      window.location.href = out.redirect || ("/tests/" + testID + "/edit?saved=1");
    } catch (err) {
      window.studyToast(err.message || "Audio upload failed");
    }
  }, true);

  // Enforce optional max_audio_plays on <audio data-max-plays="N"> (initial load + HTMX swaps)
  function bindAudioCaps(scope) {
    (scope || document).querySelectorAll("audio[data-max-plays]").forEach(function (audio) {
      if (audio.dataset.playsBound === "1") return;
      audio.dataset.playsBound = "1";
      var max = parseInt(audio.getAttribute("data-max-plays") || "0", 10);
      if (max <= 0) return;
      var plays = 0;
      var countedThisPlay = false;
      audio.addEventListener("play", function () {
        if (!countedThisPlay) {
          if (plays >= max) {
            audio.pause();
            window.studyToast("Audio replay limit reached (" + max + " max)");
            return;
          }
          plays++;
          countedThisPlay = true;
        }
      });
      audio.addEventListener("ended", function () {
        countedThisPlay = false;
        if (plays >= max) {
          audio.controls = false;
          var note = document.createElement("div");
          note.className = "muted";
          note.style.fontSize = "0.84rem";
          note.textContent = "Audio playback completed (" + max + "/" + max + " plays used).";
          audio.insertAdjacentElement("afterend", note);
        }
      });
    });
  }

  function bindMCQToggles(scope) {
    (scope || document).querySelectorAll("[data-mcq-toggle-for]").forEach(function (box) {
      var targetId = box.getAttribute("data-mcq-toggle-for");
      var sel = document.getElementById(targetId);
      if (!sel) return;
      function sync() {
        var v = sel.value || "";
        var isMCQ = v === "mcq_numbers" || v === "mcq_letters";
        box.style.display = isMCQ ? "" : "none";
        box.querySelectorAll("input, select").forEach(function (inp) {
          inp.disabled = !isMCQ;
        });
      }
      if (sel.dataset.mcqBound !== "1") {
        sel.dataset.mcqBound = "1";
        sel.addEventListener("change", sync);
      }
      sync();
    });
  }

  document.addEventListener("DOMContentLoaded", function () {
    bindAudioCaps(document);
    bindMCQToggles(document);
  });
  document.addEventListener("htmx:afterSwap", function (ev) {
    var tgt = ev.detail && ev.detail.target ? ev.detail.target : document;
    bindAudioCaps(tgt);
    bindMCQToggles(document);
  });

  // Solo simulator client-side section navigation, timer, flagging, keyboard shortcuts
  window.initSoloSimulator = function (opts) {
    var form = document.getElementById("solo-exam-form");
    if (!form) return;

    var allowJump = !!opts.allowSectionJump;
    var untimed = !!opts.untimed;
    var lockOnSelect = !!opts.lockOnSelect;
    var sectionEls = Array.from(form.querySelectorAll(".sim-section"));
    var qCards = Array.from(form.querySelectorAll(".sim-question"));
    var pills = Array.from(document.querySelectorAll(".q-pill"));
    var timerEl = document.getElementById("sim-timer");
    var secIdx = 0;
    var qIdx = 0;
    var secTimerId = null;

    function visibleQuestionIndices() {
      if (allowJump) {
        return qCards.map(function (_, idx) { return idx; });
      }
      var activeSec = sectionEls[secIdx];
      return qCards
        .map(function (el, idx) { return el.closest(".sim-section") === activeSec ? idx : -1; })
        .filter(function (idx) { return idx >= 0; });
    }

    function updatePills() {
      pills.forEach(function (pill, idx) {
        var card = qCards[idx];
        var qid = card.getAttribute("data-qid");
        var answered = false;
        var inputs = card.querySelectorAll("input[name='ans_" + qid + "']");
        inputs.forEach(function (inp) {
          if (inp.type === "radio") {
            if (inp.checked) answered = true;
          } else if (inp.value.trim() !== "") {
            answered = true;
          }
        });
        pill.classList.toggle("is-answered", answered);
        pill.classList.toggle("is-current", idx === qIdx);

        if (!allowJump) {
          var inSec = card.closest(".sim-section") === sectionEls[secIdx];
          pill.disabled = !inSec;
        }
      });
    }

    function showQuestion(targetIdx) {
      var vis = visibleQuestionIndices();
      if (vis.length === 0) return;
      if (vis.indexOf(targetIdx) === -1) {
        targetIdx = vis[0];
      }
      qIdx = targetIdx;
      sectionEls.forEach(function (sec, idx) {
        sec.style.display = allowJump || idx === secIdx ? "" : "none";
      });
      qCards.forEach(function (card, idx) {
        card.style.display = idx === qIdx ? "" : "none";
      });
      updatePills();
    }

    function startSectionCountdown() {
      if (secTimerId) clearInterval(secTimerId);
      if (untimed || !timerEl) {
        if (timerEl) timerEl.textContent = "Untimed";
        return;
      }
      var totalSec = 0;
      if (allowJump) {
        sectionEls.forEach(function (s) {
          totalSec += parseInt(s.getAttribute("data-duration") || "0", 10);
        });
      } else {
        totalSec = parseInt(sectionEls[secIdx].getAttribute("data-duration") || "0", 10);
      }
      if (totalSec <= 0) {
        timerEl.textContent = "Untimed";
        return;
      }
      var endMs = Date.now() + totalSec * 1000;
      function tick() {
        var rem = Math.max(0, Math.ceil((endMs - Date.now()) / 1000));
        var mins = Math.floor(rem / 60);
        var secs = rem % 60;
        timerEl.textContent = String(mins).padStart(2, "0") + ":" + String(secs).padStart(2, "0");
        if (rem <= 0) {
          clearInterval(secTimerId);
          if (!allowJump && secIdx + 1 < sectionEls.length) {
            secIdx++;
            showQuestion(visibleQuestionIndices()[0]);
            startSectionCountdown();
            window.studyToast("Section time ended — moved to next section");
          } else {
            form.submit();
          }
        }
      }
      tick();
      secTimerId = setInterval(tick, 500);
    }

    pills.forEach(function (pill, idx) {
      pill.addEventListener("click", function () { showQuestion(idx); });
    });

    form.addEventListener("change", function (ev) {
      if (lockOnSelect && ev.target && ev.target.type === "radio") {
        var card = ev.target.closest(".sim-question");
        if (card && card.dataset.locked !== "1") {
          lockQuestionCard(card, ev.target.name, ev.target.value);
        }
      }
      updatePills();
    });
    form.addEventListener("input", updatePills);

    function lockQuestionCard(card, fieldName, val) {
      card.dataset.locked = "1";
      var hidden = document.createElement("input");
      hidden.type = "hidden";
      hidden.name = fieldName;
      hidden.value = val;
      card.appendChild(hidden);
      card.querySelectorAll("input[name='" + fieldName + "']").forEach(function (inp) {
        if (inp !== hidden) {
          if (inp.type === "radio") inp.disabled = true;
          else inp.readOnly = true;
        }
      });
      var badge = document.createElement("span");
      badge.className = "badge badge-warn";
      badge.textContent = "Locked";
      var head = card.querySelector("[data-q-head]");
      if (head) head.appendChild(badge);
    }

    form.querySelectorAll("[data-lock-text-btn]").forEach(function (btn) {
      btn.addEventListener("click", function () {
        var card = btn.closest(".sim-question");
        if (!card || card.dataset.locked === "1") return;
        var inp = card.querySelector("input[type='text'], input[type='number']");
        if (!inp || inp.value.trim() === "") {
          window.studyToast("Enter an answer before locking");
          return;
        }
        lockQuestionCard(card, inp.name, inp.value.trim());
        btn.disabled = true;
        updatePills();
      });
    });

    document.querySelectorAll("[data-nav='prev']").forEach(function (btn) {
      btn.addEventListener("click", function () {
        var vis = visibleQuestionIndices();
        var pos = vis.indexOf(qIdx);
        if (pos > 0) showQuestion(vis[pos - 1]);
      });
    });

    document.querySelectorAll("[data-nav='next']").forEach(function (btn) {
      btn.addEventListener("click", function () {
        var vis = visibleQuestionIndices();
        var pos = vis.indexOf(qIdx);
        if (pos >= 0 && pos + 1 < vis.length) {
          showQuestion(vis[pos + 1]);
        } else if (!allowJump && secIdx + 1 < sectionEls.length) {
          secIdx++;
          showQuestion(visibleQuestionIndices()[0]);
          startSectionCountdown();
        }
      });
    });

    document.querySelectorAll("[data-flag-btn]").forEach(function (btn) {
      btn.addEventListener("click", function () {
        pills[qIdx].classList.toggle("is-flagged");
      });
    });

    document.addEventListener("keydown", function (e) {
      if (e.target && (e.target.tagName === "INPUT" && e.target.type !== "radio" || e.target.tagName === "TEXTAREA")) {
        return;
      }
      if (e.key >= "1" && e.key <= "9") {
        var card = qCards[qIdx];
        if (card.dataset.locked === "1") return;
        var radios = card.querySelectorAll("input[type='radio']");
        var n = parseInt(e.key, 10) - 1;
        if (radios[n] && !radios[n].disabled) {
          radios[n].checked = true;
          if (lockOnSelect) {
            lockQuestionCard(card, radios[n].name, radios[n].value);
          }
          updatePills();
        }
      } else if (e.key === "n" || e.key === "N") {
        var nb = document.querySelector("[data-nav='next']");
        if (nb) nb.click();
      } else if (e.key === "p" || e.key === "P") {
        var pb = document.querySelector("[data-nav='prev']");
        if (pb) pb.click();
      }
    });

    showQuestion(0);
    startSectionCountdown();
  };
})();

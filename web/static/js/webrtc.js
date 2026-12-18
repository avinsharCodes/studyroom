(function () {
  var root = document.getElementById("room-app");
  if (!root) return;

  var roomCode = root.getAttribute("data-room-code");
  var selfID = root.getAttribute("data-viewer-id");
  var iceConfigRaw = root.getAttribute("data-ice-servers") || "[]";
  var iceServers = [];
  try { iceServers = JSON.parse(iceConfigRaw); } catch (e) {}

  var ws = null;
  var localStream = null;
  var peers = {}; // targetID -> RTCPeerConnection
  var viewerPeer = null; // viewer -> presenter RTCPeerConnection

  var videoEl = document.getElementById("screen-video");
  var wrapEl = document.getElementById("screen-video-wrap");
  var placeholderEl = document.getElementById("screen-placeholder");
  var statusBadge = document.getElementById("ws-status");

  function syncStageMode() {
    if (!wrapEl) return;
    var hasDocs = !!document.getElementById("doc-stage-wrap");
    var hasVideo = !!(localStream || (videoEl && videoEl.style.display !== "none"));
    wrapEl.style.display = hasDocs && !hasVideo ? "none" : "";
  }

  function syncShareButtons() {
    var startBtn = document.getElementById("btn-share-start");
    var stopBtn = document.getElementById("btn-share-stop");
    if (startBtn) startBtn.style.display = localStream ? "none" : "inline-flex";
    if (stopBtn) stopBtn.style.display = localStream ? "inline-flex" : "none";
  }

  function refreshTarget(target) {
    if (!window.htmx) return;
    if (target === "waiting") {
      var el = document.getElementById("waiting-list-box");
      if (el) htmx.ajax("GET", "/r/" + roomCode + "/partials/waiting", { target: "#waiting-list-box", swap: "innerHTML" });
    } else if (target === "participants") {
      var el = document.getElementById("participants-bar");
      if (el) htmx.ajax("GET", "/r/" + roomCode + "/partials/participants", { target: "#participants-bar", swap: "innerHTML" });
    } else if (target === "stage") {
      var el = document.getElementById("room-stage-body");
      if (el) htmx.ajax("GET", "/r/" + roomCode + "/partials/stage", { target: "#room-stage-body", swap: "innerHTML" });
    } else if (target === "sheet") {
      var el = document.getElementById("answer-sheet-pane");
      if (el) htmx.ajax("GET", "/r/" + roomCode + "/partials/sheet", { target: "#answer-sheet-pane", swap: "innerHTML" });
    } else if (target === "history") {
      var el = document.getElementById("round-history-box");
      if (el) htmx.ajax("GET", "/r/" + roomCode + "/partials/history", { target: "#round-history-box", swap: "innerHTML" });
    }
  }

  function sendWS(obj) {
    if (ws && ws.readyState === WebSocket.OPEN) {
      ws.send(JSON.stringify(obj));
    }
  }

  function showStream(stream) {
    if (!videoEl) return;
    videoEl.srcObject = stream;
    videoEl.style.display = "block";
    if (placeholderEl) placeholderEl.style.display = "none";
    syncStageMode();
  }

  function clearStream() {
    if (videoEl) {
      videoEl.srcObject = null;
      videoEl.style.display = "none";
    }
    if (placeholderEl) placeholderEl.style.display = "block";
    syncStageMode();
  }

  function closePresenterPeers() {
    Object.keys(peers).forEach(function (id) {
      try { peers[id].close(); } catch (e) {}
    });
    peers = {};
  }

  function closeViewerPeer() {
    if (viewerPeer) {
      try { viewerPeer.close(); } catch (e) {}
      viewerPeer = null;
    }
    if (!localStream) clearStream();
  }

  async function offerToViewer(viewerID) {
    if (!localStream || viewerID === selfID) return;
    if (peers[viewerID]) {
      try { peers[viewerID].close(); } catch (e) {}
    }
    var pc = new RTCPeerConnection({ iceServers: iceServers });
    peers[viewerID] = pc;
    localStream.getTracks().forEach(function (track) {
      pc.addTrack(track, localStream);
    });
    pc.onicecandidate = function (ev) {
      if (ev.candidate) {
        sendWS({ type: "rtc_ice", target_id: viewerID, payload: ev.candidate });
      }
    };
    var offer = await pc.createOffer();
    await pc.setLocalDescription(offer);
    sendWS({ type: "rtc_offer", target_id: viewerID, payload: pc.localDescription });
  }

  async function handleOffer(fromID, sdpPayload) {
    closeViewerPeer();
    var pc = new RTCPeerConnection({ iceServers: iceServers });
    viewerPeer = pc;
    pc.ontrack = function (ev) {
      if (ev.streams && ev.streams[0]) {
        showStream(ev.streams[0]);
      }
    };
    pc.onicecandidate = function (ev) {
      if (ev.candidate) {
        sendWS({ type: "rtc_ice", target_id: fromID, payload: ev.candidate });
      }
    };
    await pc.setRemoteDescription(new RTCSessionDescription(sdpPayload));
    var answer = await pc.createAnswer();
    await pc.setLocalDescription(answer);
    sendWS({ type: "rtc_answer", target_id: fromID, payload: pc.localDescription });
  }

  var hasOpened = false;
  var pingTimer = null;
  var expiredTriggered = false;

  function connectWS() {
    var proto = window.location.protocol === "https:" ? "wss:" : "ws:";
    ws = new WebSocket(proto + "//" + window.location.host + "/ws/rooms/" + roomCode);
    ws.onopen = function () {
      if (statusBadge) statusBadge.textContent = "Live Sync";
      if (pingTimer) clearInterval(pingTimer);
      pingTimer = setInterval(function () {
        sendWS({ type: "ping" });
      }, 20000);
      if (hasOpened) {
        ["participants", "stage", "sheet"].forEach(refreshTarget);
      }
      hasOpened = true;
    };
    ws.onclose = function (ev) {
      if (pingTimer) {
        clearInterval(pingTimer);
        pingTimer = null;
      }
      if (ev.code === 4003 || ev.code === 4004) {
        window.location.reload();
        return;
      }
      if (statusBadge) statusBadge.textContent = "Reconnecting...";
      setTimeout(connectWS, 1500 + Math.floor(Math.random() * 800));
    };
    ws.onmessage = async function (ev) {
      var msg;
      try { msg = JSON.parse(ev.data); } catch (e) { return; }
      if (msg.type === "sync" && Array.isArray(msg.targets)) {
        msg.targets.forEach(refreshTarget);
      } else if (msg.type === "presence") {
        refreshTarget("participants");
      } else if (msg.type === "kicked" || msg.type === "room_closed") {
        window.location.reload();
      } else if (msg.type === "rtc_viewer_joined") {
        await offerToViewer(msg.from_id);
      } else if (msg.type === "rtc_offer") {
        await handleOffer(msg.from_id, msg.payload);
      } else if (msg.type === "rtc_answer") {
        var pc = peers[msg.from_id];
        if (pc) await pc.setRemoteDescription(new RTCSessionDescription(msg.payload));
      } else if (msg.type === "rtc_ice") {
        var targetPC = peers[msg.from_id] || viewerPeer;
        if (targetPC && msg.payload) {
          try { await targetPC.addIceCandidate(new RTCIceCandidate(msg.payload)); } catch (e) {}
        }
      } else if (msg.type === "rtc_share_stop") {
        if (msg.from_id === selfID && localStream) {
          stopShare(true);
        } else {
          closeViewerPeer();
        }
      }
    };
  }

  async function startShare() {
    if (!navigator.mediaDevices || !navigator.mediaDevices.getDisplayMedia) {
      window.studyToast("Screen sharing requires HTTPS or localhost in this browser.");
      return;
    }
    try {
      localStream = await navigator.mediaDevices.getDisplayMedia({ video: true, audio: true });
      showStream(localStream);
      syncShareButtons();
      localStream.getVideoTracks()[0].addEventListener("ended", function () { stopShare(false); });
      sendWS({ type: "rtc_share_start" });
    } catch (err) {
      window.studyToast("Screen share cancelled.");
    }
  }

  function stopShare(silent) {
    if (localStream) {
      localStream.getTracks().forEach(function (t) { t.stop(); });
      localStream = null;
    }
    closePresenterPeers();
    clearStream();
    syncShareButtons();
    if (!silent) {
      sendWS({ type: "rtc_share_stop" });
    }
  }

  root.addEventListener("click", function (ev) {
    var btn = ev.target && ev.target.closest ? ev.target.closest("button") : null;
    if (!btn) return;
    if (btn.id === "btn-share-start") {
      startShare();
    } else if (btn.id === "btn-share-stop") {
      stopShare(false);
    } else if (btn.id === "btn-screen-fullscreen") {
      var vw = document.getElementById("screen-video-wrap");
      if (document.fullscreenElement) {
        document.exitFullscreen();
      } else if (vw && vw.requestFullscreen) {
        vw.requestFullscreen();
      }
    } else if (btn.id === "btn-screen-zoom") {
      var vw2 = document.getElementById("screen-video-wrap");
      if (vw2) vw2.classList.toggle("is-zoomed");
    }
  });

  document.addEventListener("htmx:afterSwap", function (ev) {
    // Sync dynamic answer-sheet width & revealed class after HTMX swaps
    var pane = document.getElementById("answer-sheet-pane");
    if (pane) {
      var meta = pane.querySelector(".sheet-meta");
      if (meta) {
        var cols = meta.getAttribute("data-opt-cols");
        if (cols) pane.style.setProperty("--opt-cols", cols);
        pane.classList.toggle("is-revealed", meta.getAttribute("data-revealed") === "true");
      }
    }
    // If user was demoted from presenter while sharing, stop local screen capture cleanly.
    if (localStream && !document.getElementById("btn-share-start") && !document.getElementById("btn-share-stop")) {
      stopShare(true);
    } else {
      syncShareButtons();
    }
    syncStageMode();
    refreshHeaderTimer();
  });

  function fmtTimer(sec) {
    var m = Math.floor(sec / 60);
    var s = sec % 60;
    return String(m).padStart(2, "0") + ":" + String(s).padStart(2, "0");
  }

  function refreshHeaderTimer() {
    var timerEl = document.getElementById("room-timer");
    if (!timerEl) return;
    var endsMs = parseInt(timerEl.getAttribute("data-ends-ms") || "0", 10);
    if (endsMs && endsMs > 0) {
      var rem = Math.max(0, Math.ceil((endsMs - Date.now()) / 1000));
      timerEl.textContent = fmtTimer(rem);
      if (rem === 0 && !expiredTriggered) {
        expiredTriggered = true;
        setTimeout(function () {
          refreshTarget("stage");
          refreshTarget("sheet");
        }, 600);
      } else if (rem > 0) {
        expiredTriggered = false;
      }
      return;
    }
    expiredTriggered = false;
    var pendSec = parseInt(timerEl.getAttribute("data-pending-sec") || "0", 10);
    if (pendSec && pendSec > 0) {
      timerEl.textContent = "Ready " + fmtTimer(pendSec);
      return;
    }
    timerEl.textContent = "No Timer";
  }

  // Room header countdown timer
  refreshHeaderTimer();
  setInterval(refreshHeaderTimer, 500);

  syncStageMode();
  connectWS();
})();

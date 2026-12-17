# StudyRoom

A self-contained, subject-agnostic web application for **live group study sessions and timed exam simulation**, built with **Go + HTMX + pure-Go SQLite + WebRTC screen sharing**.

Share any textbook, PDF, or browser tab in real time while study partners submit answers privately—or generate and share structured multi-section practice tests with AI.

---

## Features

- **Live Screen Share + Blind Answer Sheet (Screen Mode)**
  - Peer-to-peer WebRTC screen sharing (`getDisplayMedia`) with fullscreen and fit/fill controls, plus host presenter handoff.
  - Configurable answer sheets: custom starting question number, question count (`1–200`), dynamic MCQ option counts (`2–26`, numeric `1..N` or letters `A..Z`), `True/False`, `Numeric`, `Short Text`, and on-the-fly `+ Append Question`.
  - **Blind privacy enforced on the server:** nobody sees others' answers until the host clicks **Lock & Reveal All Answers**.
  - **Optional Answer Key:** enter answers upfront, enter/batch-paste official answers **at the end** (e.g., from the back of a PDF), toggle individual grades live, or skip grading to compare peer responses side-by-side.
  - **Strict Lock-on-Select Mode:** optional exam setting where selecting/locking an answer for a question prevents changing it afterward.
  - Fixed shared stage on desktop while the answer sheet scrolls independently.

- **Exam Simulator & AI-Ready Test Format (Test Mode)**
  - **Open JSON Schema (`v1.0`):** supports multi-section timed exams, section-locked or free-jump timing, reading passages, audio clips (`.mp3`, `.wav`, `.m4a`, `.ogg` up to 25 MB), numeric tolerance, case-insensitive text matching, and explanations.
  - **AI Prompt Builder & Paste Validator:** customize a prompt for ChatGPT, Claude, or Gemini, paste the returned JSON (markdown ```` ```json ```` fences stripped automatically), validate, preview, and get a shareable `/t/{id}` link.
  - **Solo & Group Runs:** take any test solo with keyboard shortcuts (`1–9` choices, `N`/`P` navigation, question flagging) or launch it inside a Study Room with synchronized section timers.

- **Private Room Guard & UI Polish**
  - Room invite code + rate-limited Room PIN + Host Waiting Room (`Admit`, `Deny`, `Kick`, optional `Auto-admit`, and `End Room`).
  - **Light & Dark Themes:** persistent theme toggle in the header.
  - Right-click context menu disabled, `Content-Security-Policy` headers, and DOM injection hardening.

---

## Tech Stack

- **Backend:** Go (`1.27+`), standard `net/http` & `html/template`, `github.com/coder/websocket`
- **Database:** Pure-Go SQLite via `modernc.org/sqlite` (`CGO_ENABLED=0` — no `gcc` required)
- **Frontend:** Embedded `HTMX 2.x`, custom CSS, vanilla JS for WebRTC signaling (`webrtc.js`), simulator controls (`exam.js`), and page hardening (`hardening.js`)

---

## Quick Start

```bash
# Run unit, integration, and end-to-end tests
CGO_ENABLED=0 go test ./...

# Build a single self-contained binary
CGO_ENABLED=0 go build -o bin/studyroom ./cmd/studyroom

# Start the server (defaults to http://localhost:8080)
./bin/studyroom
```

---

## Configuration (Environment Variables)

| Variable | Default | Description |
|---|---|---|
| `STUDYROOM_ADDR` | `:8080` | HTTP listen address |
| `STUDYROOM_DB_PATH` | `data/studyroom.db` | SQLite database file path |
| `STUDYROOM_UPLOAD_DIR` | `data/uploads` | Directory for uploaded audio files |
| `STUDYROOM_TRUST_PROXY` | *(unset)* | Set to `1` to trust `X-Forwarded-For` behind a reverse proxy |
| `STUDYROOM_STUN_SERVERS` | `stun:stun.l.google.com:19302` | Comma-separated STUN URLs for WebRTC |
| `TURN_URL` | *(unset)* | Optional TURN relay URL for restrictive NATs |
| `TURN_USER` | *(unset)* | Optional TURN username |
| `TURN_PASS` | *(unset)* | Optional TURN credential |

---

## AI Test JSON Schema (`v1.0`)

```json
{
  "schema_version": "1.0",
  "title": "Sample Timed Practice Test",
  "subject": "General",
  "description": "Multi-section timed practice",
  "config": {
    "allow_section_jump": false,
    "shuffle_questions": false,
    "show_explanations_on_finish": true,
    "lock_on_select": false
  },
  "sections": [
    {
      "id": "sec-1",
      "title": "Section 1",
      "duration_seconds": 600,
      "audio_url": "",
      "questions": [
        {
          "id": "q1",
          "type": "mcq",
          "prompt": "Which option is correct?",
          "options": ["Option 1", "Option 2", "Option 3", "Option 4"],
          "correct_answer": "2",
          "points": 1,
          "explanation": "Option 2 is correct."
        }
      ]
    }
  ]
}
```

---

## Project Structure

```text
studyroom/
├── cmd/studyroom/main.go         # Application entrypoint & graceful shutdown
├── internal/
│   ├── config/                   # Environment configuration
│   ├── db/                       # Pure-Go SQLite connection & idempotent migrations
│   ├── models/                   # TestDefinition v1.0 validator, grading, room sheet models
│   ├── presets/                  # Seeded sample templates & AI prompt builder
│   ├── realtime/                 # Per-room WebSocket hub, timers & WebRTC signaling
│   ├── server/                   # HTTP handlers, cookies, rate limiter, tests
│   └── store/                    # SQLite persistence & blind-answer filtering
└── web/
    ├── embed.go                  # Embedded templates & static assets
    ├── templates/                # Go HTML templates & HTMX partials
    └── static/                   # CSS, vendored htmx.min.js, webrtc.js, exam.js, hardening.js
```

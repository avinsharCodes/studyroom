package realtime_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"studyroom/internal/db"
	"studyroom/internal/models"
	"studyroom/internal/realtime"
	"studyroom/internal/store"
)

func setupHubAndRoom(t *testing.T) (*realtime.Hub, *store.TestStore, *store.RoomStore, store.RoomRecord, store.ParticipantRecord, store.ParticipantRecord) {
	t.Helper()
	conn, err := db.Open(filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	ts := store.NewTestStore(conn)
	rs := store.NewRoomStore(conn)
	hub := realtime.NewHub(rs, ts)

	ctx := context.Background()
	room, host, err := rs.CreateRoom(ctx, store.CreateRoomInput{
		Title:           "WS Room",
		Mode:            "screen",
		PIN:             "1234",
		HostName:        "Host",
		HostTokenHash:   models.HashSecret("ht"),
		HostSessionHash: models.HashSecret("hs"),
		Sheet:           models.BuildDefaultSheet(1, 3, string(models.StyleMCQNumbers), 4, 0, true, false, nil),
	})
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	guest, err := rs.CreateOrRefreshParticipant(ctx, room.Code, "Guest", "admitted", models.HashSecret("gs"))
	if err != nil {
		t.Fatalf("CreateOrRefreshParticipant: %v", err)
	}
	return hub, ts, rs, room, host, guest
}

func dialTestWS(t *testing.T, hub *realtime.Hub, roomCode, pid, role string) (*websocket.Conn, context.CancelFunc) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		hub.ServeParticipant(r.Context(), roomCode, pid, role, c)
	}))
	t.Cleanup(func() {
		srv.CloseClientConnections()
		srv.Close()
	})

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	c, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		cancel()
		t.Fatalf("websocket.Dial: %v", err)
	}
	t.Cleanup(func() {
		_ = c.CloseNow()
		cancel()
	})
	return c, cancel
}

func readNonPresence(t *testing.T, ws *websocket.Conn) realtime.OutboundMessage {
	t.Helper()
	for i := 0; i < 5; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		_, raw, err := ws.Read(ctx)
		cancel()
		if err != nil {
			t.Fatalf("read failed: %v", err)
		}
		var msg realtime.OutboundMessage
		if err := json.Unmarshal(raw, &msg); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if msg.Type != "presence" {
			return msg
		}
	}
	t.Fatal("only received presence frames")
	return realtime.OutboundMessage{}
}

func TestHub_BroadcastSyncAndKickClosesConnection(t *testing.T) {
	hub, _, _, room, host, guest := setupHubAndRoom(t)
	hostWS, _ := dialTestWS(t, hub, room.Code, host.ID, "host")
	guestWS, _ := dialTestWS(t, hub, room.Code, guest.ID, "member")

	// Give registration goroutine a moment
	time.Sleep(30 * time.Millisecond)

	hub.BroadcastSync(room.Code, "sheet", "participants")

	for name, ws := range map[string]*websocket.Conn{"host": hostWS, "guest": guestWS} {
		msg := readNonPresence(t, ws)
		if msg.Type != "sync" || len(msg.Targets) != 2 {
			t.Fatalf("%s unexpected message: %#v", name, msg)
		}
	}

	hub.KickParticipant(room.Code, guest.ID, "removed by host")
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	_, kickRaw, err := guestWS.Read(ctx)
	cancel()
	if err == nil {
		var kmsg realtime.OutboundMessage
		if uerr := json.Unmarshal(kickRaw, &kmsg); uerr != nil || kmsg.Type != "kicked" {
			t.Fatalf("expected kicked message or closed error, got %q err=%v", string(kickRaw), uerr)
		}
		ctx2, cancel2 := context.WithTimeout(context.Background(), time.Second)
		_, _, err = guestWS.Read(ctx2)
		cancel2()
	}
	if err == nil {
		t.Fatal("expected guestWS read to fail after KickParticipant")
	}
}

func TestHub_RelaysRTCOfferOnlyFromAuthorizedPresenter(t *testing.T) {
	hub, _, _, room, host, guest := setupHubAndRoom(t)
	hostWS, _ := dialTestWS(t, hub, room.Code, host.ID, "host")
	guestWS, _ := dialTestWS(t, hub, room.Code, guest.ID, "member")
	time.Sleep(30 * time.Millisecond)

	// Guest (not presenter) sends rtc_offer -> must be ignored, not forwarded to host!
	unauthorized := `{"type":"rtc_offer","target_id":"` + host.ID + `","payload":{"sdp":"fake"}}`
	if err := guestWS.Write(context.Background(), websocket.MessageText, []byte(unauthorized)); err != nil {
		t.Fatalf("guest write: %v", err)
	}
	// Send a sync marker so we can verify the very next non-presence frame on hostWS is "sync", not "rtc_offer".
	time.Sleep(25 * time.Millisecond)
	hub.BroadcastSync(room.Code, "marker")
	hostMsg := readNonPresence(t, hostWS)
	if hostMsg.Type != "sync" {
		t.Fatalf("expected unauthorized rtc_offer to be dropped and next frame to be sync, got %#v", hostMsg)
	}

	// Host (authorized presenter) sends rtc_offer -> forwarded to guest with from_id = host.ID.
	authorized := `{"type":"rtc_offer","target_id":"` + guest.ID + `","payload":{"sdp":"real-offer"}}`
	if err := hostWS.Write(context.Background(), websocket.MessageText, []byte(authorized)); err != nil {
		t.Fatalf("host write: %v", err)
	}

	// Drain the marker sync frame from guestWS first, then read the relayed rtc_offer.
	readCtx1, cancel1 := context.WithTimeout(context.Background(), time.Second)
	_, _, err := guestWS.Read(readCtx1)
	cancel1()
	if err != nil {
		t.Fatalf("guest read marker: %v", err)
	}

	readCtx, readCancel := context.WithTimeout(context.Background(), time.Second)
	_, raw, err := guestWS.Read(readCtx)
	readCancel()
	if err != nil {
		t.Fatalf("guest read rtc_offer: %v", err)
	}
	var msg realtime.OutboundMessage
	if err := json.Unmarshal(raw, &msg); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if msg.Type != "rtc_offer" || msg.FromID != host.ID {
		t.Fatalf("expected rtc_offer from %s, got %#v", host.ID, msg)
	}
}

func TestHub_SectionTimerExpiresAndAdvancesAtomically(t *testing.T) {
	hub, ts, rs, room, host, _ := setupHubAndRoom(t)
	hostWS, _ := dialTestWS(t, hub, room.Code, host.ID, "host")
	time.Sleep(30 * time.Millisecond)

	def := models.TestDefinition{
		SchemaVersion: "1.0",
		Title:         "Timed Exam",
		Sections: []models.TestSection{
			{ID: "s1", Title: "Sec 1", DurationSeconds: 1, Questions: []models.TestQuestion{{ID: "q1", Type: models.QuestionTypeMCQ, Prompt: "Q1", Options: []string{"a", "b"}, CorrectAnswer: models.StringOrList{"1"}}}},
			{ID: "s2", Title: "Sec 2", DurationSeconds: 60, Questions: []models.TestQuestion{{ID: "q2", Type: models.QuestionTypeMCQ, Prompt: "Q2", Options: []string{"a", "b"}, CorrectAnswer: models.StringOrList{"2"}}}},
		},
	}
	rec, err := ts.Create(context.Background(), "", def, models.HashSecret("e"), false)
	if err != nil {
		t.Fatalf("Create test: %v", err)
	}
	if err := rs.StartTestRound(context.Background(), room.Code, rec.ID, 1); err != nil {
		t.Fatalf("StartTestRound: %v", err)
	}

	hub.StartSectionTimer(room.Code, room.RoundNumber, 0, time.Now().UTC().Add(50*time.Millisecond))

	readCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	_, raw, err := hostWS.Read(readCtx)
	cancel()
	if err != nil {
		t.Fatalf("expected sync broadcast after timer expiry: %v", err)
	}
	var msg realtime.OutboundMessage
	if err := json.Unmarshal(raw, &msg); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if msg.Type != "sync" {
		t.Fatalf("expected sync event, got %#v", msg)
	}

	updated, err := rs.GetRoom(context.Background(), room.Code)
	if err != nil {
		t.Fatalf("GetRoom: %v", err)
	}
	if updated.ActiveSectionIndex != 1 {
		t.Fatalf("expected room advanced to section 1, got %d", updated.ActiveSectionIndex)
	}
}

// TestHubPresence verifies the hub tracks online participant IDs on connect and disconnect.
func TestHubPresence(t *testing.T) {
	hub, _, _, room, host, guest := setupHubAndRoom(t)
	hostWS, _ := dialTestWS(t, hub, room.Code, host.ID, "host")
	guestWS, _ := dialTestWS(t, hub, room.Code, guest.ID, "member")
	time.Sleep(30 * time.Millisecond)

	online := hub.ConnectedParticipantIDs(room.Code)
	if !online[host.ID] || !online[guest.ID] {
		t.Fatalf("expected both host and guest online, got %#v", online)
	}

	// Host should receive a participants sync notification when guest disconnects.
	_ = guestWS.CloseNow()
	time.Sleep(40 * time.Millisecond)

	onlineAfter := hub.ConnectedParticipantIDs(room.Code)
	if !onlineAfter[host.ID] || onlineAfter[guest.ID] {
		t.Fatalf("expected only host online after guest disconnect, got %#v", onlineAfter)
	}

	sawParticipantsSync := false
	for i := 0; i < 4; i++ {
		rctx, rcancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		_, raw, err := hostWS.Read(rctx)
		rcancel()
		if err != nil {
			break
		}
		var msg realtime.OutboundMessage
		if json.Unmarshal(raw, &msg) == nil && (msg.Type == "presence" || msg.Type == "sync") {
			sawParticipantsSync = true
		}
	}
	if !sawParticipantsSync {
		t.Fatal("expected hostWS to receive participants sync on connect/disconnect")
	}
}

package realtime

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"studyroom/internal/models"
	"studyroom/internal/store"
)

type OutboundMessage struct {
	Type    string          `json:"type"`
	Targets []string        `json:"targets,omitempty"`
	FromID  string          `json:"from_id,omitempty"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

type inboundMessage struct {
	Type     string          `json:"type"`
	TargetID string          `json:"target_id,omitempty"`
	Payload  json.RawMessage `json:"payload,omitempty"`
}

type client struct {
	participantID string
	role          string
	conn          *websocket.Conn
	send          chan []byte
	closed        chan struct{}
	closeOnce     sync.Once
}

func (c *client) enqueue(data []byte) {
	select {
	case <-c.closed:
	case c.send <- data:
	default:
		// Drop slow-client frame rather than stalling room broadcasts.
	}
}

func (c *client) shutdown(code websocket.StatusCode, reason string) {
	c.closeOnce.Do(func() {
		close(c.closed)
		go func() {
			_ = c.conn.Close(code, reason)
		}()
	})
}

type roomState struct {
	clients       map[*client]struct{}
	sharingActive bool
	presenterID   string
	timer         *time.Timer
	emptySince    time.Time
}

type Hub struct {
	roomsStore *store.RoomStore
	testsStore *store.TestStore
	mu         sync.Mutex
	rooms      map[string]*roomState
}

func NewHub(rooms *store.RoomStore, tests *store.TestStore) *Hub {
	return &Hub{
		roomsStore: rooms,
		testsStore: tests,
		rooms:      make(map[string]*roomState),
	}
}

func (h *Hub) getOrCreateRoomLocked(code string) *roomState {
	code = strings.ToUpper(code)
	rs, ok := h.rooms[code]
	if !ok {
		rs = &roomState{
			clients: make(map[*client]struct{}),
		}
		h.rooms[code] = rs
	}
	return rs
}

// ServeParticipant registers a verified WebSocket connection and pumps messages until closed.
func (h *Hub) ServeParticipant(ctx context.Context, roomCode, participantID, role string, conn *websocket.Conn) {
	code := strings.ToUpper(roomCode)
	cl := &client{
		participantID: participantID,
		role:          role,
		conn:          conn,
		send:          make(chan []byte, 32),
		closed:        make(chan struct{}),
	}

	var notifyPresenterID string
	var firstSocketForParticipant bool
	h.mu.Lock()
	rs := h.getOrCreateRoomLocked(code)
	alreadyHere := false
	for other := range rs.clients {
		if other.participantID == participantID {
			alreadyHere = true
			break
		}
	}
	firstSocketForParticipant = !alreadyHere
	rs.clients[cl] = struct{}{}
	rs.emptySince = time.Time{}
	if rs.sharingActive && rs.presenterID != "" && rs.presenterID != participantID {
		notifyPresenterID = rs.presenterID
	}
	h.mu.Unlock()

	if firstSocketForParticipant {
		h.broadcastAll(code, participantID, OutboundMessage{Type: "presence", FromID: participantID})
	}
	if notifyPresenterID != "" {
		h.sendToParticipant(code, notifyPresenterID, OutboundMessage{
			Type:   "rtc_viewer_joined",
			FromID: participantID,
		})
	}

	defer func() {
		var wasPresenter bool
		var lastSocketForParticipant bool
		h.mu.Lock()
		if st, ok := h.rooms[code]; ok {
			delete(st.clients, cl)
			stillConnected := false
			for other := range st.clients {
				if other.participantID == participantID {
					stillConnected = true
					break
				}
			}
			lastSocketForParticipant = !stillConnected
			if st.sharingActive && st.presenterID == participantID && !stillConnected {
				st.sharingActive = false
				wasPresenter = true
			}
			if len(st.clients) == 0 {
				st.emptySince = time.Now().UTC()
			}
		}
		h.mu.Unlock()
		cl.shutdown(websocket.StatusNormalClosure, "")
		if wasPresenter {
			h.broadcastAll(code, participantID, OutboundMessage{Type: "rtc_share_stop", FromID: participantID})
		}
		if lastSocketForParticipant {
			h.broadcastAll(code, participantID, OutboundMessage{Type: "presence", FromID: participantID})
		}
	}()

	go func() {
		for {
			select {
			case <-cl.closed:
				return
			case <-ctx.Done():
				cl.shutdown(websocket.StatusNormalClosure, "")
				return
			case msg := <-cl.send:
				wctx, cancel := context.WithTimeout(ctx, 5*time.Second)
				err := conn.Write(wctx, websocket.MessageText, msg)
				cancel()
				if err != nil {
					cl.shutdown(websocket.StatusGoingAway, "write error")
					return
				}
			}
		}
	}()

	for {
		_, raw, err := conn.Read(ctx)
		if err != nil {
			return
		}
		h.handleClientMessage(ctx, code, participantID, raw)
	}
}

func (h *Hub) handleClientMessage(ctx context.Context, roomCode, senderID string, raw []byte) {
	var in inboundMessage
	if err := json.Unmarshal(raw, &in); err != nil {
		return
	}

	switch in.Type {
	case "rtc_share_start":
		room, err := h.roomsStore.GetRoom(ctx, roomCode)
		if err != nil || room.PresenterParticipantID != senderID {
			return
		}
		var viewers []string
		h.mu.Lock()
		rs := h.getOrCreateRoomLocked(roomCode)
		rs.sharingActive = true
		rs.presenterID = senderID
		seen := make(map[string]struct{})
		for cl := range rs.clients {
			if cl.participantID != senderID {
				if _, ok := seen[cl.participantID]; !ok {
					seen[cl.participantID] = struct{}{}
					viewers = append(viewers, cl.participantID)
				}
			}
		}
		h.mu.Unlock()

		h.broadcastAll(roomCode, senderID, OutboundMessage{Type: "rtc_share_start", FromID: senderID})
		for _, vid := range viewers {
			h.sendToParticipant(roomCode, senderID, OutboundMessage{Type: "rtc_viewer_joined", FromID: vid})
		}

	case "rtc_share_stop":
		room, err := h.roomsStore.GetRoom(ctx, roomCode)
		if err != nil || room.PresenterParticipantID != senderID {
			return
		}
		h.mu.Lock()
		if rs, ok := h.rooms[roomCode]; ok && rs.presenterID == senderID {
			rs.sharingActive = false
		}
		h.mu.Unlock()
		h.broadcastAll(roomCode, senderID, OutboundMessage{Type: "rtc_share_stop", FromID: senderID})

	case "rtc_offer":
		room, err := h.roomsStore.GetRoom(ctx, roomCode)
		if err != nil || room.PresenterParticipantID != senderID || in.TargetID == "" {
			return
		}
		h.sendToParticipant(roomCode, in.TargetID, OutboundMessage{
			Type:    "rtc_offer",
			FromID:  senderID,
			Payload: in.Payload,
		})

	case "rtc_answer":
		if in.TargetID == "" {
			return
		}
		room, err := h.roomsStore.GetRoom(ctx, roomCode)
		if err != nil || room.PresenterParticipantID != in.TargetID {
			return
		}
		h.sendToParticipant(roomCode, in.TargetID, OutboundMessage{
			Type:    "rtc_answer",
			FromID:  senderID,
			Payload: in.Payload,
		})

	case "rtc_ice":
		if in.TargetID == "" {
			return
		}
		room, err := h.roomsStore.GetRoom(ctx, roomCode)
		if err != nil || (room.PresenterParticipantID != senderID && room.PresenterParticipantID != in.TargetID) {
			return
		}
		h.sendToParticipant(roomCode, in.TargetID, OutboundMessage{
			Type:    "rtc_ice",
			FromID:  senderID,
			Payload: in.Payload,
		})
	}
}

func (h *Hub) ConnectedParticipantIDs(roomCode string) map[string]bool {
	code := strings.ToUpper(strings.TrimSpace(roomCode))
	out := make(map[string]bool)
	h.mu.Lock()
	defer h.mu.Unlock()
	if rs, ok := h.rooms[code]; ok {
		for cl := range rs.clients {
			out[cl.participantID] = true
		}
	}
	return out
}

func (h *Hub) BroadcastSync(roomCode string, targets ...string) {
	if len(targets) == 0 {
		return
	}
	h.broadcastAll(strings.ToUpper(roomCode), "", OutboundMessage{
		Type:    "sync",
		Targets: targets,
	})
}

func (h *Hub) NotifyWaitingUpdate(roomCode string) {
	code := strings.ToUpper(roomCode)
	data, err := json.Marshal(OutboundMessage{
		Type:    "sync",
		Targets: []string{"waiting"},
	})
	if err != nil {
		return
	}
	h.mu.Lock()
	rs := h.rooms[code]
	var hosts []*client
	if rs != nil {
		for cl := range rs.clients {
			if cl.role == "host" {
				hosts = append(hosts, cl)
			}
		}
	}
	h.mu.Unlock()
	for _, cl := range hosts {
		cl.enqueue(data)
	}
}

func (h *Hub) StopPresenterShare(roomCode, oldPresenterID string) {
	code := strings.ToUpper(roomCode)
	h.mu.Lock()
	rs := h.rooms[code]
	wasActive := rs != nil && rs.sharingActive
	if rs != nil {
		rs.sharingActive = false
		rs.presenterID = ""
	}
	h.mu.Unlock()
	if wasActive {
		h.broadcastAll(code, "", OutboundMessage{Type: "rtc_share_stop", FromID: oldPresenterID})
	}
}

func (h *Hub) KickParticipant(roomCode, participantID, reason string) {
	code := strings.ToUpper(roomCode)
	payload, _ := json.Marshal(reason)
	msgBytes, _ := json.Marshal(OutboundMessage{Type: "kicked", Payload: payload})

	h.mu.Lock()
	rs := h.rooms[code]
	var targets []*client
	var wasSharing bool
	if rs != nil {
		for cl := range rs.clients {
			if cl.participantID == participantID {
				targets = append(targets, cl)
				delete(rs.clients, cl)
			}
		}
		if rs.sharingActive && rs.presenterID == participantID {
			rs.sharingActive = false
			wasSharing = true
		}
	}
	h.mu.Unlock()

	if wasSharing {
		h.broadcastAll(code, participantID, OutboundMessage{Type: "rtc_share_stop", FromID: participantID})
	}

	for _, cl := range targets {
		wctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		_ = cl.conn.Write(wctx, websocket.MessageText, msgBytes)
		cancel()
		cl.closeOnce.Do(func() {
			close(cl.closed)
			_ = cl.conn.CloseNow()
		})
	}
}

func (h *Hub) CloseRoom(roomCode string) {
	code := strings.ToUpper(roomCode)
	msgBytes, _ := json.Marshal(OutboundMessage{Type: "room_closed"})

	h.mu.Lock()
	rs := h.rooms[code]
	var targets []*client
	if rs != nil {
		if rs.timer != nil {
			rs.timer.Stop()
			rs.timer = nil
		}
		rs.sharingActive = false
		for cl := range rs.clients {
			targets = append(targets, cl)
		}
		delete(h.rooms, code)
	}
	h.mu.Unlock()

	for _, cl := range targets {
		wctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		_ = cl.conn.Write(wctx, websocket.MessageText, msgBytes)
		cancel()
		cl.closeOnce.Do(func() {
			close(cl.closed)
			_ = cl.conn.CloseNow()
		})
	}
}

func (h *Hub) StartSectionTimer(roomCode string, round, sectionIndex int, deadline time.Time) {
	code := strings.ToUpper(roomCode)
	delay := time.Until(deadline)
	if delay < 10*time.Millisecond {
		delay = 10 * time.Millisecond
	}

	h.mu.Lock()
	rs := h.getOrCreateRoomLocked(code)
	if rs.timer != nil {
		rs.timer.Stop()
	}
	rs.timer = time.AfterFunc(delay, func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		room, err := h.roomsStore.GetRoom(ctx, code)
		if err != nil || room.Phase != "active" || room.RoundNumber != round {
			return
		}
		if room.Mode == "screen" {
			// Screen mode timer expiry automatically reveals answers if host didn't reveal yet.
			if err := h.roomsStore.RevealRound(ctx, code, nil); err == nil {
				h.BroadcastSync(code, "stage", "sheet", "participants")
			}
			return
		}
		if room.ActiveTestID == "" {
			return
		}
		rec, err := h.testsStore.GetByID(ctx, room.ActiveTestID)
		if err != nil {
			return
		}
		var defPtr *models.TestDefinition = &rec.Definition
		if rec.Definition.Config.AllowSectionJump {
			if err := h.roomsStore.RevealRound(ctx, code, defPtr); err == nil {
				h.BroadcastSync(code, "stage", "sheet", "participants")
			}
			return
		}
		var nextDur int
		if sectionIndex+1 < len(rec.Definition.Sections) {
			nextDur = rec.Definition.Sections[sectionIndex+1].DurationSeconds
		}
		newPhase, newSec, ok, err := h.roomsStore.AdvanceSectionIfMatch(ctx, code, round, sectionIndex, len(rec.Definition.Sections), nextDur, defPtr)
		if err != nil || !ok {
			return
		}
		if newPhase == "active" && nextDur > 0 {
			h.StartSectionTimer(code, round, newSec, time.Now().UTC().Add(time.Duration(nextDur)*time.Second))
		}
		h.BroadcastSync(code, "stage", "sheet", "participants")
	})
	h.mu.Unlock()
}

func (h *Hub) CancelTimer(roomCode string) {
	code := strings.ToUpper(roomCode)
	h.mu.Lock()
	if rs, ok := h.rooms[code]; ok && rs.timer != nil {
		rs.timer.Stop()
		rs.timer = nil
	}
	h.mu.Unlock()
}

func (h *Hub) broadcastAll(roomCode, excludeID string, msg OutboundMessage) {
	data, err := json.Marshal(msg)
	if err != nil {
		return
	}
	h.mu.Lock()
	rs := h.rooms[roomCode]
	var list []*client
	if rs != nil {
		for cl := range rs.clients {
			if excludeID == "" || cl.participantID != excludeID {
				list = append(list, cl)
			}
		}
	}
	h.mu.Unlock()

	for _, cl := range list {
		cl.enqueue(data)
	}
}

func (h *Hub) sendToParticipant(roomCode, targetID string, msg OutboundMessage) {
	data, err := json.Marshal(msg)
	if err != nil {
		return
	}
	h.mu.Lock()
	rs := h.rooms[roomCode]
	var list []*client
	if rs != nil {
		for cl := range rs.clients {
			if cl.participantID == targetID {
				list = append(list, cl)
			}
		}
	}
	h.mu.Unlock()

	for _, cl := range list {
		cl.enqueue(data)
	}
}

// EmptySince returns when the last connected client left the room, if tracked.
func (h *Hub) EmptySince(roomCode string) (time.Time, bool) {
	code := strings.ToUpper(roomCode)
	h.mu.Lock()
	defer h.mu.Unlock()
	rs, ok := h.rooms[code]
	if !ok || rs.emptySince.IsZero() || len(rs.clients) > 0 {
		return time.Time{}, false
	}
	return rs.emptySince, true
}

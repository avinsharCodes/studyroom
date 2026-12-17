package server

import (
	"errors"
	"net/http"

	"github.com/coder/websocket"

	"studyroom/internal/store"
)

func (s *Server) handleRoomWS(w http.ResponseWriter, r *http.Request) {
	code := r.PathValue("code")
	room, err := s.rooms.GetRoom(r.Context(), code)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	if room.IsClosed {
		http.Error(w, "room is closed", http.StatusGone)
		return
	}
	p, ok := s.resolveRoomParticipant(r, room)
	if !ok || p.Status != "admitted" {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}

	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		InsecureSkipVerify: true,
	})
	if err != nil {
		return
	}
	s.hub.ServeParticipant(r.Context(), room.Code, p.ID, p.Role, conn)
}

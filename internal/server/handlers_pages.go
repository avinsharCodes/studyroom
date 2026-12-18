package server

import (
	"net/http"
)

func (s *Server) handleHome(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	s.maybeLazyClean(r.Context())
	pubTests, _ := s.tests.ListPublic(r.Context(), "")
	myTests, _ := s.tests.ListByIDs(r.Context(), GetMyTestIDs(r))

	s.renderPage(w, http.StatusOK, "home.html", map[string]any{
		"Title":       "Group Study & Exam Simulator",
		"ActiveNav":   "home",
		"PublicTests": pubTests,
		"MyTests":     myTests,
	})
}

package web

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"net/http"

	"github.com/lucabravi/telegram-downloader/internal/links"
	"github.com/lucabravi/telegram-downloader/internal/store"
)

type linkItem struct {
	Address string       `json:"address"`
	Source  store.Source `json:"source"`
	Error   string       `json:"error"`
	At      int64        `json:"at"`
}

type episodeItem struct {
	Key    string `json:"key"`
	Season int    `json:"season"`
	Number string `json:"number"`
}

type followItem struct {
	ID      string       `json:"id"`
	Address string       `json:"address"`
	Source  store.Source `json:"source"`
	Name    string       `json:"name"`
	Dir     string       `json:"dir"`
	Seen    int          `json:"seen"`
	Error   string       `json:"error,omitempty"`
	Checked int64        `json:"checked"`
}

// unreadable risponde che un sito non ha dato ciò che serve.
func unreadable(w http.ResponseWriter, err error) {
	writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": "Collegamento non riuscito: " + err.Error() + "."})
}

func (s *server) resolve(w http.ResponseWriter, r *http.Request) {
	var request struct{ Address string }
	if !readJSON(w, r, &request) {
		return
	}
	plan, err := s.Links.Resolve(r.Context(), request.Address)
	if err != nil {
		unreadable(w, err)
		return
	}
	_, err = s.Store.Follow(r.Context(), plan.ID)
	followed := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		writeError(w, err)
		return
	}
	dirs, _, err := s.Root.List(".")
	if err != nil {
		writeError(w, err)
		return
	}
	episodes := []episodeItem{}
	for _, e := range plan.Episodes {
		episodes = append(episodes, episodeItem{e.Key, e.Season, e.Number})
	}
	if dirs == nil {
		dirs = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": s.Links.Hold(plan, links.Target{}), "name": plan.Name, "source": plan.Source, "movie": plan.Movie,
		"base": plan.Base, "folders": dirs, "followed": followed, "episodes": episodes})
}

func (s *server) add(w http.ResponseWriter, r *http.Request) {
	var request struct {
		ID, Dir string
		Keys    []string
		Follow  bool
	}
	if !readJSON(w, r, &request) {
		return
	}
	if len(request.Keys) == 0 && !request.Follow {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Scegli almeno un episodio."})
		return
	}
	if request.Dir != "" {
		dir, err := s.Root.Enter(".", "/"+request.Dir)
		if err != nil {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "Non si può: " + err.Error() + "."})
			return
		}
		request.Dir = dir
	}
	plan, target, err := s.Links.Take(request.ID, 0)
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "La scelta è scaduta: leggi di nuovo il collegamento."})
		return
	}
	target.Dir, target.Multipart = plan.Base, true
	if request.Dir != "" {
		target.Dir = request.Dir
	}
	s.Links.Start(plan, request.Keys, target, request.Follow && !plan.Movie)
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) forget(w http.ResponseWriter, r *http.Request) {
	var request struct{ Address string }
	if !readJSON(w, r, &request) {
		return
	}
	if err := s.Store.DeleteLink(r.Context(), request.Address); err != nil {
		writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) follows(w http.ResponseWriter, r *http.Request) {
	found, err := s.Store.Follows(r.Context())
	if err != nil {
		writeError(w, err)
		return
	}
	items := []followItem{}
	for _, f := range found {
		items = append(items, followItem{f.ID, f.Address, f.Source, f.Name, f.Dir, len(f.Seen), f.Error, f.CheckedAt.Unix()})
	}
	writeJSON(w, http.StatusOK, items)
}

func (s *server) checkFollow(w http.ResponseWriter, r *http.Request) {
	var request struct{ ID string }
	if !readJSON(w, r, &request) {
		return
	}
	switch err := s.Links.Check(context.WithoutCancel(r.Context()), request.ID); {
	case errors.Is(err, sql.ErrNoRows):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "La serie non è più seguita."})
	case err != nil:
		log.Printf("Serie seguita %s: %v", request.ID, err)
		unreadable(w, err)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *server) removeFollow(w http.ResponseWriter, r *http.Request) {
	var request struct{ ID string }
	if !readJSON(w, r, &request) {
		return
	}
	if _, err := s.Store.Unfollow(r.Context(), request.ID); err != nil {
		writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

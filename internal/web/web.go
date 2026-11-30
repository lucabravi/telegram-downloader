// Package web è la pagina di controllo.
package web

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"html/template"
	"io/fs"
	"log"
	"net/http"
	"slices"
	"strconv"
	"time"

	rhapsoui "github.com/lucabravi/rhapso-ui"

	"github.com/lucabravi/telegram-downloader/internal/folders"
	"github.com/lucabravi/telegram-downloader/internal/links"
	"github.com/lucabravi/telegram-downloader/internal/queue"
	"github.com/lucabravi/telegram-downloader/internal/store"
)

//go:embed templates static
var files embed.FS

const pageSize = 50

// Queue è ciò che serve della coda.
type Queue interface {
	Snapshot() (active, waiting []queue.Item)
	Stop(ctx context.Context, id int64) error
	Retry(ctx context.Context, id int64) error
	Delete(ctx context.Context, id int64) error
	Rename(ctx context.Context, dir, name string) (string, error)
}

// Options sono le parti che compongono l'app.
type Options struct {
	Store   *store.Store
	Root    folders.Root
	Queue   Queue
	Links   *links.Links
	Online  func() bool
	Workers int
	Manga   *rhapsoui.MangaSettings
	Apps    []rhapsoui.App
}

type server struct{ Options }

// NewHandler prepara le pagine e le API.
func NewHandler(options Options) (http.Handler, error) {
	s := &server{options}
	static, err := fs.Sub(files, "static")
	if err != nil {
		return nil, err
	}
	staticFiles := http.StripPrefix("/static/", http.FileServerFS(static))
	mux := http.NewServeMux()
	for path, page := range map[string]struct{ name, title string }{
		"/{$}":     {"activity", "Telegram Downloader"},
		"/add":     {"add", "Aggiungi · Telegram Downloader"},
		"/history": {"history", "Cronologia · Telegram Downloader"},
	} {
		parsed, err := template.ParseFS(files, "templates/base.html", "templates/"+page.name+".html")
		if err != nil {
			return nil, err
		}
		var out bytes.Buffer
		if err := parsed.ExecuteTemplate(&out, "base.html", map[string]any{"Title": page.title, "Page": page.name, "Head": rhapsoui.Head}); err != nil {
			return nil, err
		}
		body := out.Bytes()
		mux.HandleFunc("GET "+path, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-cache")
			w.Write(body)
		})
	}
	mux.Handle("GET "+rhapsoui.Prefix, rhapsoui.NewHandler(rhapsoui.Options{
		AppID: "telegram", Apps: options.Apps, Settings: options.Manga.Get, SettingsURL: "/api/settings",
	}))
	mux.Handle("PATCH /api/settings", options.Manga)
	mux.HandleFunc("GET /static/{file}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		staticFiles.ServeHTTP(w, r)
	})
	mux.HandleFunc("GET /api/status", s.status)
	mux.HandleFunc("GET /api/history", s.history)
	mux.HandleFunc("GET /api/folders", s.folders)
	mux.HandleFunc("POST /api/downloads/{id}/stop", s.change(func(ctx context.Context, id int64) error { return s.Queue.Stop(ctx, id) }))
	mux.HandleFunc("POST /api/downloads/{id}/retry", s.change(func(ctx context.Context, id int64) error { return s.Queue.Retry(ctx, id) }))
	mux.HandleFunc("POST /api/downloads/{id}/delete", s.change(func(ctx context.Context, id int64) error { return s.Queue.Delete(ctx, id) }))
	mux.HandleFunc("POST /api/folders/rename", s.rename)
	mux.HandleFunc("POST /api/links/resolve", s.resolve)
	mux.HandleFunc("POST /api/links/add", s.add)
	mux.HandleFunc("POST /api/links/forget", s.forget)
	mux.HandleFunc("GET /api/follows", s.follows)
	mux.HandleFunc("POST /api/follows/check", s.checkFollow)
	mux.HandleFunc("POST /api/follows/remove", s.removeFollow)
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		if err := s.Store.Ping(r.Context()); err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "telegram": s.Online()})
	})
	// Rifiuta le richieste inviate da altri siti.
	protection := http.NewCrossOriginProtection()
	protection.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "La richiesta arriva da un altro sito."})
	}))
	return protection.Handler(mux), nil
}

type item struct {
	ID       int64        `json:"id"`
	Source   store.Source `json:"source"`
	Path     string       `json:"path"`
	State    store.State  `json:"state"`
	Size     int64        `json:"size"`
	Error    string       `json:"error,omitempty"`
	Added    int64        `json:"added"`
	Started  int64        `json:"started,omitempty"`
	Finished int64        `json:"finished,omitempty"`
}

type activeItem struct {
	item
	Received int64   `json:"received"`
	Percent  float64 `json:"percent"`
	Speed    int64   `json:"speed"`
	Average  int64   `json:"average"`
	Attempts int     `json:"attempts,omitempty"`
	Retrying bool    `json:"retrying,omitempty"`
}

type historyItem struct {
	item
	Missing bool `json:"missing,omitempty"` // il file non è più al suo posto
}

type folderItem struct {
	Path   string `json:"path"`
	Count  int    `json:"count"`
	Failed int    `json:"failed"`
	Bytes  int64  `json:"bytes"`
	Last   int64  `json:"last"`
}

func itemOf(d store.Download) item {
	result := item{ID: d.ID, Source: d.Source, Path: d.Path, State: d.State, Size: d.Size, Error: d.Error, Added: d.AddedAt.Unix()}
	if !d.StartedAt.IsZero() {
		result.Started = d.StartedAt.Unix()
	}
	if !d.FinishedAt.IsZero() {
		result.Finished = d.FinishedAt.Unix()
	}
	return result
}

func (s *server) status(w http.ResponseWriter, r *http.Request) {
	active, waiting := s.Queue.Snapshot()
	response := struct {
		Online  bool           `json:"online"`
		Workers int            `json:"workers"`
		Speed   int64          `json:"speed"`
		Active  []activeItem   `json:"active"`
		Waiting []item         `json:"waiting"`
		Disk    *folders.Usage `json:"disk"`
		Day     map[string]any `json:"day"`
		Links   []linkItem     `json:"links"`
	}{Online: s.Online(), Workers: s.Workers, Active: []activeItem{}, Waiting: []item{}, Links: []linkItem{}}
	for _, a := range active {
		shown := activeItem{item: itemOf(a.Download), Received: a.Received, Percent: a.Percent, Speed: a.Speed, Average: a.Average, Attempts: a.Attempts, Retrying: !a.RetryAt.IsZero()}
		shown.Size, shown.Error = a.Total, a.LastErr
		response.Active = append(response.Active, shown)
		response.Speed += a.Speed
	}
	for _, a := range waiting {
		response.Waiting = append(response.Waiting, itemOf(a.Download))
	}
	if usage, err := s.Root.Usage(); err == nil {
		response.Disk = &usage
	}
	completed, failed, size, err := s.Store.Totals(r.Context(), time.Now().Add(-24*time.Hour))
	if err != nil {
		writeError(w, err)
		return
	}
	failures, err := s.Store.Links(r.Context())
	if err != nil {
		writeError(w, err)
		return
	}
	for _, l := range failures {
		response.Links = append(response.Links, linkItem{l.Address, l.Source, l.Error, l.At.Unix()})
	}
	response.Day = map[string]any{"completed": completed, "failed": failed, "bytes": size}
	writeJSON(w, http.StatusOK, response)
}

func (s *server) history(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	filter := filterOf(r)
	page, _ := strconv.Atoi(query.Get("page"))
	page = min(max(1, page), 1_000_000)
	filter.Limit, filter.Offset = pageSize, (page-1)*pageSize
	if query.Has("folder") {
		folder := query.Get("folder")
		filter.Folder = &folder
	}
	found, total, err := s.Store.History(r.Context(), filter)
	if err != nil {
		writeError(w, err)
		return
	}
	items := []historyItem{}
	for _, d := range found {
		shown := historyItem{item: itemOf(d)}
		shown.Missing = d.State == store.Completed && !s.Root.Exists(d.Path)
		items = append(items, shown)
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "total": total, "page": page, "pages": max(1, (total+pageSize-1)/pageSize)})
}

func (s *server) folders(w http.ResponseWriter, r *http.Request) {
	found, err := s.Store.Folders(r.Context(), filterOf(r))
	if err != nil {
		writeError(w, err)
		return
	}
	items := []folderItem{}
	for _, f := range found {
		items = append(items, folderItem{Path: f.Path, Count: f.Count, Failed: f.Failed, Bytes: f.Bytes, Last: f.Last.Unix()})
	}
	auto, err := s.Store.AutoFolders(r.Context())
	if err != nil {
		writeError(w, err)
		return
	}
	auto = slices.DeleteFunc(auto, func(path string) bool { return !s.Root.Exists(path) })
	writeJSON(w, http.StatusOK, map[string]any{"folders": items, "auto": auto})
}

func (s *server) rename(w http.ResponseWriter, r *http.Request) {
	var request struct{ Path, Name string }
	if !readJSON(w, r, &request) {
		return
	}
	path, err := s.Queue.Rename(context.WithoutCancel(r.Context()), request.Path, request.Name)
	if errors.Is(err, queue.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "La cartella non c'è più."})
		return
	}
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"path": path})
}

func filterOf(r *http.Request) store.Filter {
	query := r.URL.Query()
	return store.Filter{State: store.State(query.Get("state")), Source: store.Source(query.Get("source")), Query: query.Get("q")}
}

func (s *server) change(do func(context.Context, int64) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err == nil {
			// Il browser può chiudersi: la modifica va comunque completata.
			err = do(context.WithoutCancel(r.Context()), id)
		} else {
			err = queue.ErrNotFound
		}
		if err != nil {
			writeError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func readJSON(w http.ResponseWriter, r *http.Request, target any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(target); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Richiesta non valida."})
		return false
	}
	return true
}

func writeError(w http.ResponseWriter, err error) {
	code, message := http.StatusInternalServerError, "Operazione non riuscita."
	switch {
	case errors.Is(err, queue.ErrNotFound):
		code, message = http.StatusNotFound, "Download non trovato."
	case errors.Is(err, queue.ErrNotActive), errors.Is(err, queue.ErrNotEnded), errors.Is(err, queue.ErrNotStopped), errors.Is(err, queue.ErrNotAuto),
		errors.Is(err, queue.ErrBusy), errors.Is(err, queue.ErrName), errors.Is(err, queue.ErrTaken), errors.Is(err, queue.ErrExists), errors.Is(err, queue.ErrQueued):
		code, message = http.StatusConflict, "Non si può: "+err.Error()+"."
	case errors.Is(err, context.Canceled):
		return
	default:
		log.Printf("Pagina di controllo: %v", err)
	}
	writeJSON(w, code, map[string]string{"error": message})
}

func writeJSON(w http.ResponseWriter, code int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(value)
}

package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	rhapsoui "github.com/lucabravi/rhapso-ui"

	"github.com/lucabravi/telegram-downloader/internal/folders"
	"github.com/lucabravi/telegram-downloader/internal/links"
	"github.com/lucabravi/telegram-downloader/internal/queue"
	"github.com/lucabravi/telegram-downloader/internal/store"
)

type fakeQueue struct{ stopped, retried int64 }

func (f *fakeQueue) Snapshot() (active, waiting []queue.Item) {
	return []queue.Item{{Download: store.Download{ID: 1, Path: "a", Payload: store.Payload{URL: "https://segreto"}}, Received: 5, Total: 10, Percent: 50, Speed: 7, LastErr: "boh"}}, nil
}
func (f *fakeQueue) Stop(_ context.Context, id int64) error { f.stopped = id; return nil }
func (f *fakeQueue) Delete(context.Context, int64) error    { return queue.ErrNotStopped }
func (f *fakeQueue) Rename(_ context.Context, dir, name string) (string, error) {
	if name == "" {
		return "", queue.ErrName
	}
	return name, nil
}
func (f *fakeQueue) Retry(_ context.Context, id int64) error {
	if f.retried = id; id == 404 {
		return queue.ErrNotFound
	}
	return queue.ErrNotEnded
}

func TestPagesAndAPI(t *testing.T) {
	root, err := folders.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	data, err := store.Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer data.Close()
	d := store.Download{Source: store.Telegram, Path: "A/<b>.mkv"}
	if err := data.Add(t.Context(), &d); err != nil {
		t.Fatal(err)
	}
	d.State, d.FinishedAt, d.Size = store.Completed, time.Now(), 9
	if err := data.Save(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	q := &fakeQueue{}
	handler, err := NewHandler(Options{Store: data, Root: root, Queue: q, Links: links.New(t.Context(), data, root, nil, nil), Online: func() bool { return true }, Workers: 3, Manga: rhapsoui.NewMangaSettings("")})
	if err != nil {
		t.Fatal(err)
	}
	body := ""
	call := func(method, path string, code int, headers ...string) string {
		t.Helper()
		request := httptest.NewRequest(method, path, strings.NewReader(body))
		for i := 0; i+1 < len(headers); i += 2 {
			request.Header.Set(headers[i], headers[i+1])
		}
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		if recorder.Code != code {
			t.Fatalf("%s %s: %d %s", method, path, recorder.Code, recorder.Body)
		}
		return recorder.Body.String()
	}
	for _, path := range []string{"/", "/add", "/history", "/static/add.js", "/static/app.js", "/static/activity.js", "/static/history.js", "/static/app.css", "/rhapso-ui/boot.js", "/health"} {
		call(http.MethodGet, path, 200)
	}
	call(http.MethodGet, "/altro", 404)
	if page := call(http.MethodGet, "/history", 200); !strings.Contains(page, `href="/history" class="active"`) || !strings.Contains(page, "/static/history.js") {
		t.Fatal(page)
	}
	status := call(http.MethodGet, "/api/status", 200)
	for _, part := range []string{`"online":true`, `"speed":7`, `"percent":50`, `"error":"boh"`, `"waiting":[]`, `"completed":1`} {
		if !strings.Contains(status, part) {
			t.Fatalf("manca %s in %s", part, status)
		}
	}
	if strings.Contains(status, "segreto") {
		t.Fatal("gli indirizzi dei file non vanno mostrati")
	}
	var list struct{ Total int }
	for query, want := range map[string]int{"": 1, "?state=failed": 0, "?source=telegram&q=b": 1, "?page=-3": 1, "?page=99": 1, "?folder=A": 1, "?folder=": 0} {
		if err := json.Unmarshal([]byte(call(http.MethodGet, "/api/history"+query, 200)), &list); err != nil || list.Total != want {
			t.Errorf("%s: %d %v", query, list.Total, err)
		}
	}
	if folders := call(http.MethodGet, "/api/folders?q=b", 200); !strings.Contains(folders, `"path":"A","count":1,"failed":0,"bytes":9`) {
		t.Fatal(folders)
	}
	if list := call(http.MethodGet, "/api/history", 200); !strings.Contains(list, `"missing":true`) {
		t.Fatal(list)
	}
	call(http.MethodPost, "/api/downloads/12/stop", 204)
	call(http.MethodPost, "/api/downloads/12/retry", 409)
	call(http.MethodPost, "/api/downloads/12/delete", 409)
	call(http.MethodPost, "/api/downloads/404/retry", 404)
	call(http.MethodPost, "/api/downloads/x/stop", 404)
	call(http.MethodPost, "/api/downloads/13/stop", 403, "Sec-Fetch-Site", "cross-site")
	call(http.MethodPost, "/api/folders/rename", 400)
	body = `{"path":"A","name":""}`
	call(http.MethodPost, "/api/folders/rename", 409)
	body = `{"path":"A","name":"B"}`
	if got := call(http.MethodPost, "/api/folders/rename", 200); !strings.Contains(got, `"path":"B"`) {
		t.Fatal(got)
	}
	if err := data.AddLink(t.Context(), store.Link{Address: "https://x/1", Source: store.AnimeUnity, Error: "giù"}); err != nil {
		t.Fatal(err)
	}
	if got := call(http.MethodGet, "/api/status", 200); !strings.Contains(got, `"links":[{"address":"https://x/1"`) {
		t.Fatal(got)
	}
	body = `{"address":"https://x/1"}`
	call(http.MethodPost, "/api/links/resolve", 422)
	call(http.MethodPost, "/api/links/forget", 204)
	if got := call(http.MethodGet, "/api/status", 200); !strings.Contains(got, `"links":[]`) {
		t.Fatal(got)
	}
	body = `{"id":"x"}`
	call(http.MethodPost, "/api/links/add", 400)
	call(http.MethodPost, "/api/follows/check", 404)
	body = `{"id":"x","keys":["E1"],"dir":"../fuori"}`
	call(http.MethodPost, "/api/links/add", 409)
	if err := data.AddFollow(t.Context(), store.Follow{ID: "x", Name: "Serie", Dir: "anime", Seen: []string{"E1"}}); err != nil {
		t.Fatal(err)
	}
	if got := call(http.MethodGet, "/api/follows", 200); !strings.Contains(got, `"name":"Serie"`) || !strings.Contains(got, `"seen":1`) {
		t.Fatal(got)
	}
	call(http.MethodPost, "/api/follows/remove", 204)
	if got := call(http.MethodGet, "/api/follows", 200); got != "[]\n" {
		t.Fatal(got)
	}
	if q.stopped != 12 {
		t.Fatal(q.stopped)
	}
}

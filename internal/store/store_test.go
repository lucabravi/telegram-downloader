package store

import (
	"database/sql"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestOldDatabaseIsUpgraded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "con spazio.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE chat (id INTEGER NOT NULL, current_dir VARCHAR, autofolder BOOLEAN, autoname BOOLEAN,
		last_message_id INTEGER, last_message_date DATETIME, PRIMARY KEY (id));
		INSERT INTO chat VALUES (7, 'Anime', 1, NULL, 3, '2026-01-01 10:00:00.000000')`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	chat, err := s.Chat(t.Context(), 7, 4)
	if err != nil || chat != (Chat{ID: 7, Dir: "Anime", AutoFolder: true, Multipart: true, AutoDest: true}) {
		t.Fatalf("%+v %v", chat, err)
	}
	chat.Multipart, chat.AutoDest = false, false
	if err := s.SaveChat(t.Context(), chat); err != nil {
		t.Fatal(err)
	}
	if again, _ := s.Chat(t.Context(), 7, 5); again != chat {
		t.Fatalf("%+v", again)
	}
}

func TestDownloadsResumeAndHistory(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := t.Context()
	var all []Download
	for _, path := range []string{"a_1.mkv", "a%2.mkv", "b.mkv"} {
		d := Download{ChatID: 1, MessageID: len(all) + 1, Source: Telegram, Path: path, Payload: Payload{EpisodeNumber: path}}
		if err := s.Add(ctx, &d); err != nil {
			t.Fatal(err)
		}
		all = append(all, d)
	}
	all[0].State, all[0].StartedAt = Running, time.Now()
	all[1].State, all[1].Size, all[1].FinishedAt = Completed, 50, time.Now()
	for _, d := range all[:2] {
		if err := s.Save(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	resumed, err := s.Resume(ctx)
	if err != nil || len(resumed) != 2 || resumed[0].Payload.EpisodeNumber != "a_1.mkv" || !resumed[0].StartedAt.IsZero() {
		t.Fatalf("%+v %v", resumed, err)
	}
	if known, err := s.Known(ctx, 1, 2); !known || err != nil {
		t.Fatal(known, err)
	}
	if known, err := s.Known(ctx, 2, 2); known || err != nil {
		t.Fatal(known, err)
	}
	for query, want := range map[string]int{"": 1, "%2": 1, "a_": 0} {
		if _, total, err := s.History(ctx, Filter{Query: query, Limit: 5}); err != nil || total != want {
			t.Errorf("%q: %d %v", query, total, err)
		}
	}
	if completed, failed, bytes, err := s.Totals(ctx, time.Now().Add(-time.Hour)); completed != 1 || failed != 0 || bytes != 50 || err != nil {
		t.Fatal(completed, failed, bytes, err)
	}
}

func TestFolders(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := t.Context()
	for i, path := range []string{"x.mkv", "Anime/A/1.mkv", "Anime/A/2.mkv", "Anime/3.mkv", "Anime/È l'ora/4.mkv"} {
		d := Download{Source: Telegram, Path: path}
		if err := s.Add(ctx, &d); err != nil {
			t.Fatal(err)
		}
		d.State, d.Size, d.FinishedAt = Completed, 10, time.Unix(int64(100+i), 0)
		if i == 2 {
			d.State = Failed
		}
		if err := s.Save(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	found, err := s.Folders(ctx, Filter{})
	want := []Folder{
		{Path: "", Count: 1, Bytes: 10, Last: time.Unix(100, 0)},
		{Path: "Anime", Count: 1, Bytes: 10, Last: time.Unix(103, 0)},
		{Path: "Anime/A", Count: 2, Failed: 1, Bytes: 10, Last: time.Unix(102, 0)},
		{Path: "Anime/È l'ora", Count: 1, Bytes: 10, Last: time.Unix(104, 0)},
	}
	if err != nil || !slices.Equal(found, want) {
		t.Fatalf("%+v %v", found, err)
	}
	for folder, count := range map[string]int{"": 1, "Anime": 1, "Anime/A": 2, "Anime/È l'ora": 1, "A": 0} {
		if _, total, err := s.History(ctx, Filter{Folder: &folder, Limit: 9}); err != nil || total != count {
			t.Errorf("%q: %d %v", folder, total, err)
		}
	}
}

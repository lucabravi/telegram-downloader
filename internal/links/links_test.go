package links

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/lucabravi/telegram-downloader/internal/folders"
	"github.com/lucabravi/telegram-downloader/internal/queue"
	"github.com/lucabravi/telegram-downloader/internal/source"
	"github.com/lucabravi/telegram-downloader/internal/store"
)

type fakeQueue struct {
	paths []string
	chats []int64
}

func (q *fakeQueue) Add(_ context.Context, d store.Download) (store.Download, error) {
	if slices.Contains(q.paths, d.Path) {
		return d, queue.ErrQueued
	}
	q.paths, q.chats = append(q.paths, d.Path), append(q.chats, d.ChatID)
	return d, nil
}

const address = "https://animeunity.so/anime/12-nome"

func setup(t *testing.T) (*Links, *fakeQueue, *store.Store) {
	root, err := folders.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	data, err := store.Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { data.Close() })
	q := &fakeQueue{}
	return New(t.Context(), data, root, q, func(store.Follow, Result) {}), q, data
}

func anime(numbers ...string) Plan {
	plan := Plan{ID: "animeunity/12", Address: address, Source: store.AnimeUnity, Name: "Nome", Base: AnimeFolder}
	for i, n := range numbers {
		plan.Episodes = append(plan.Episodes, Episode{Key: "E" + n, Season: 1, Number: n, Payload: store.Payload{EpisodeID: int64(i + 1)}})
	}
	return plan
}

func TestAddAndErrors(t *testing.T) {
	l, q, data := setup(t)
	ctx := t.Context()
	l.read = func(context.Context, string) (Plan, error) { return Plan{}, errors.New("sito giù") }
	if _, err := l.Resolve(ctx, "vedi "+address+" S01"); err == nil {
		t.Fatal("atteso un errore")
	}
	if found, _ := data.Links(ctx); len(found) != 1 || found[0].Address != address || found[0].Error != "sito giù" {
		t.Fatal(found)
	}
	if _, err := l.Resolve(ctx, "https://example.com"); !errors.Is(err, ErrUnknown) {
		t.Fatal(err)
	}
	l.read = func(context.Context, string) (Plan, error) { return anime("1", "2", "3"), nil }
	plan, err := l.Resolve(ctx, address)
	if found, _ := data.Links(ctx); err != nil || len(found) != 0 {
		t.Fatal(found, err)
	}
	l.video = func(_ context.Context, _ string, e source.Episode) (source.Video, error) {
		if e.Number == "2" {
			return source.Video{}, errors.New("manca")
		}
		return source.Video{URL: "u", Filename: "Nome S02E0" + e.Number + ".mp4", Season: 2}, nil
	}
	result, err := l.Add(ctx, plan, plan.Keys(), Target{Dir: "anime"})
	if err != nil || result.Queued != 2 || !slices.Equal(result.Skipped, []string{"2"}) || !slices.Equal(result.Handled, []string{"E1", "E3"}) {
		t.Fatalf("%+v %v", result, err)
	}
	if want := []string{"anime/Nome/Season 02/Nome S02E01.mp4", "anime/Nome/Season 02/Nome S02E03.mp4"}; !slices.Equal(q.paths, want) {
		t.Fatal(q.paths)
	}
	if found, _ := data.Links(ctx); len(found) != 1 || !strings.Contains(found[0].Error, "senza collegamento diretto: 2") {
		t.Fatal(found)
	}
	if _, err := l.Add(ctx, plan, []string{"E9"}, Target{Dir: "anime"}); !errors.Is(err, ErrNone) {
		t.Fatal(err)
	}
}

func TestFollow(t *testing.T) {
	l, q, data := setup(t)
	ctx := t.Context()
	published, ready := []string{"1", "2"}, false
	l.read = func(context.Context, string) (Plan, error) { return anime(published...), nil }
	l.video = func(_ context.Context, _ string, e source.Episode) (source.Video, error) {
		if e.Number == "4" && !ready {
			return source.Video{}, errors.New("non ancora")
		}
		return source.Video{Filename: e.Number + ".mp4", Season: 1}, nil
	}
	told := 0
	l.followed = func(f store.Follow, r Result) { told += r.Queued }
	if err := l.Follow(ctx, Plan{Movie: true}, Target{}); !errors.Is(err, ErrMovie) {
		t.Fatal(err)
	}
	if err := l.Follow(ctx, anime(published...), Target{ChatID: 5, Dir: "anime"}); err != nil {
		t.Fatal(err)
	}
	check := func(queued int) {
		t.Helper()
		if err := l.Check(ctx, "animeunity/12"); err != nil || len(q.paths) != queued || told != queued {
			t.Fatal(q.paths, told, err)
		}
	}
	check(0)
	published = []string{"1", "2", "3", "4"}
	check(1)
	check(1)
	ready = true
	if err := data.RenameFolder(ctx, "anime", "cartoni"); err != nil {
		t.Fatal(err)
	}
	check(2)
	check(2)
	if want := []string{"anime/Nome/Season 01/3.mp4", "cartoni/Nome/Season 01/4.mp4"}; !slices.Equal(q.paths, want) || q.chats[0] != 5 {
		t.Fatal(q.paths, q.chats)
	}
	// Seguirla di nuovo non fa perdere ciò che è già visto.
	published = append(published, "5")
	if err := l.Follow(ctx, anime("1"), Target{Dir: "anime"}); err != nil {
		t.Fatal(err)
	}
	check(3)
	l.read = func(context.Context, string) (Plan, error) { return Plan{}, errors.New("giù") }
	if err := l.Check(ctx, "animeunity/12"); err == nil {
		t.Fatal("atteso un errore")
	}
	if f, err := data.Follow(ctx, "animeunity/12"); err != nil || f.Error != "giù" || len(f.Seen) != 5 {
		t.Fatalf("%+v %v", f, err)
	}
}

func TestSelect(t *testing.T) {
	plan := Plan{}
	for _, e := range []Episode{{Key: "S1E1", Season: 1, Number: "1"}, {Key: "S1E2", Season: 1, Number: "2"}, {Key: "S2E1", Season: 2, Number: "1"}, {Key: "S2E2.5", Season: 2, Number: "2.5"}, {Key: "S3E3", Season: 3, Number: "3"}} {
		plan.Episodes = append(plan.Episodes, e)
	}
	for text, want := range map[string]string{
		"": "", "bella serie e simpatica": "", "tutto": "S1E1 S1E2 S2E1 S2E2.5 S3E3", "s02": "S2E1 S2E2.5", "S01-S02": "S1E1 S1E2 S2E1 S2E2.5",
		"S02E02-E03": "S2E2.5", "E1": "S1E1 S2E1", "S01E02, S3": "S1E2 S3E3", "S1E1-2": "S1E1 S1E2", "S9": "",
	} {
		keys, written := Select(plan, text)
		if got := strings.Join(keys, " "); got != want {
			t.Errorf("%q: %q", text, got)
		}
		if wantWritten := text != "" && text != "bella serie e simpatica"; written != wantWritten {
			t.Errorf("%q: %v", text, written)
		}
	}
}

func TestHold(t *testing.T) {
	l, _, _ := setup(t)
	id := l.Hold(anime("1"), Target{ChatID: 5})
	if _, _, err := l.Take(id, 6); !errors.Is(err, ErrExpired) {
		t.Fatal(err)
	}
	if plan, _, err := l.Take(id, 5); err != nil || plan.Name != "Nome" {
		t.Fatal(err)
	}
	if _, _, err := l.Take(id, 5); !errors.Is(err, ErrExpired) {
		t.Fatal(err)
	}
}

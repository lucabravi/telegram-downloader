package queue

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/lucabravi/telegram-downloader/internal/fetch"
	"github.com/lucabravi/telegram-downloader/internal/folders"
	"github.com/lucabravi/telegram-downloader/internal/store"
)

type fixture struct {
	*Queue
	data   *store.Store
	root   folders.Root
	mu     sync.Mutex
	events []Event
}

var errTemporary = errors.New("temporaneo")

func newFixture(t *testing.T, workers, attempts int, attempt func(d store.Download, part string) Attempt) *fixture {
	t.Helper()
	root, err := folders.New(filepath.Join(t.TempDir(), "dati"))
	if err != nil {
		t.Fatal(err)
	}
	data, err := store.Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { data.Close() })
	f := &fixture{data: data, root: root}
	sources := map[store.Source]Source{store.Telegram: {Prepare: attempt, Attempts: attempts, Retryable: func(err error) bool { return errors.Is(err, errTemporary) }}}
	f.Queue = New(data, root, sources, workers, func(e Event) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.events = append(f.events, e)
	})
	f.delay = time.Millisecond
	return f
}

func (f *fixture) add(t *testing.T, path string) store.Download {
	t.Helper()
	d, err := f.Add(t.Context(), store.Download{ChatID: 1, Source: store.Telegram, Path: path})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func (f *fixture) start(t *testing.T) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { f.Run(ctx); close(done) }()
	stop = sync.OnceFunc(func() { cancel(); <-done })
	t.Cleanup(stop)
	return stop
}

func (f *fixture) state(t *testing.T, id int64, want store.State) store.Download {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(2 * time.Millisecond) {
		d, err := f.data.Get(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if d.State == want {
			return d
		}
		if time.Now().After(deadline) {
			t.Fatalf("stato %s, atteso %s (%s)", d.State, want, d.Error)
		}
	}
}

func write(text string) func(store.Download, string) Attempt {
	return func(_ store.Download, part string) Attempt {
		return func(_ context.Context, p *fetch.Progress) error {
			p.SetReceived(int64(len(text)))
			return os.WriteFile(part, []byte(text), 0o644)
		}
	}
}

func block(store.Download, string) Attempt {
	return func(ctx context.Context, _ *fetch.Progress) error { <-ctx.Done(); return ctx.Err() }
}

func TestCompletesAndRefusesDuplicates(t *testing.T) {
	f := newFixture(t, 2, 1, write("ciao"))
	d := f.add(t, "A/b.mkv")
	if _, err := f.Add(t.Context(), store.Download{Source: store.Telegram, Path: "A/b.mkv"}); !errors.Is(err, ErrQueued) {
		t.Fatal(err)
	}
	f.start(t)
	done := f.state(t, d.ID, store.Completed)
	if done.Size != 4 || done.FinishedAt.IsZero() || !f.root.Exists("A/b.mkv") || f.root.Exists("A/b.mkv.part") {
		t.Fatalf("%+v", done)
	}
	if _, err := f.Add(t.Context(), store.Download{Source: store.Telegram, Path: "A/b.mkv"}); !errors.Is(err, ErrExists) {
		t.Fatal(err)
	}
	if _, err := f.Add(t.Context(), store.Download{Source: "altro", Path: "x"}); err == nil {
		t.Fatal("atteso un errore")
	}
	escape := f.add(t, "../fuori")
	f.state(t, escape.ID, store.Failed)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.events[0].Kind != Started || f.events[1].Kind != Finished || f.events[1].Download.State != store.Completed {
		t.Fatalf("%+v", f.events)
	}
}

func TestRetries(t *testing.T) {
	calls := 0
	f := newFixture(t, 1, 0, func(_ store.Download, part string) Attempt {
		return func(ctx context.Context, p *fetch.Progress) error {
			if calls++; calls <= 10 {
				return errTemporary
			}
			return write("x")(store.Download{}, part)(ctx, p)
		}
	})
	d := f.add(t, "a")
	f.start(t)
	f.state(t, d.ID, store.Completed)
	if calls != 11 {
		t.Fatal(calls)
	}
}

func TestGivesUpAndRetriesOnRequest(t *testing.T) {
	calls, fail := 0, true
	f := newFixture(t, 1, 3, func(_ store.Download, part string) Attempt {
		return func(ctx context.Context, p *fetch.Progress) error {
			if calls++; fail {
				os.WriteFile(part, nil, 0o644)
				return errTemporary
			}
			return write("x")(store.Download{}, part)(ctx, p)
		}
	})
	d := f.add(t, "a")
	f.start(t)
	if failed := f.state(t, d.ID, store.Failed); failed.Error != "temporaneo" || calls != 3 || f.root.Exists("a.part") {
		t.Fatalf("%+v %d", failed, calls)
	}
	fail = false
	if err := f.Retry(t.Context(), d.ID); err != nil {
		t.Fatal(err)
	}
	if again := f.state(t, d.ID, store.Completed); again.Error != "" {
		t.Fatalf("%+v", again)
	}
	if err := f.Retry(t.Context(), d.ID); !errors.Is(err, ErrNotEnded) {
		t.Fatal(err)
	}
	if err := f.Retry(t.Context(), 99); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

func TestStop(t *testing.T) {
	f := newFixture(t, 1, 0, block)
	running, waiting := f.add(t, "a"), f.add(t, "b")
	f.start(t)
	f.state(t, running.ID, store.Running)
	if f.Pending(1) != 2 || f.Pending(2) != 0 {
		t.Fatal(f.Pending(1))
	}
	if err := f.Stop(t.Context(), waiting.ID); err != nil {
		t.Fatal(err)
	}
	f.state(t, waiting.ID, store.Stopped)
	if err := f.Stop(t.Context(), running.ID); err != nil {
		t.Fatal(err)
	}
	f.state(t, running.ID, store.Stopped)
	if err := f.Stop(t.Context(), running.ID); !errors.Is(err, ErrNotActive) {
		t.Fatal(err)
	}
	// Solo un download fermato si cancella.
	other := f.add(t, "c")
	f.state(t, other.ID, store.Running)
	if err := f.Delete(t.Context(), other.ID); !errors.Is(err, ErrNotStopped) {
		t.Fatal(err)
	}
	if err := f.Delete(t.Context(), waiting.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.Delete(t.Context(), waiting.ID); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

func TestResumesAfterRestart(t *testing.T) {
	f := newFixture(t, 1, 0, block)
	a, b := f.add(t, "a"), f.add(t, "b")
	stop := f.start(t)
	f.state(t, a.ID, store.Running)
	stop()
	f.state(t, a.ID, store.Running)
	again := New(f.data, f.root, map[store.Source]Source{store.Telegram: {Prepare: write("x"), Retryable: func(error) bool { return false }}}, 1, func(Event) {})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { again.Run(ctx); close(done) }()
	f.state(t, a.ID, store.Completed)
	f.state(t, b.ID, store.Completed)
	cancel()
	<-done
}

func TestSpeed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := &Queue{running: map[int64]*job{}}
		j := &job{since: time.Now()}
		q.running[1] = j
		for range 20 {
			time.Sleep(time.Second)
			j.progress.Add(1000)
			q.measure()
		}
		active, _ := q.Snapshot()
		if active[0].Speed != 1000 || active[0].Average != 1000 {
			t.Fatalf("%+v", active[0])
		}
	})
}

func TestStopRemovesNewFolders(t *testing.T) {
	f := newFixture(t, 2, 0, block)
	auto(t, f.store, "Serie", "Serie/S1")
	if _, err := f.root.Make("", "Mia"); err != nil {
		t.Fatal(err)
	}
	first, second, mine := f.add(t, "Serie/S1/a"), f.add(t, "Serie/S1/b"), f.add(t, "Mia/c")
	f.start(t)
	f.state(t, second.ID, store.Running)
	for _, d := range []store.Download{first, second, mine} {
		f.state(t, d.ID, store.Running)
		if err := f.Stop(t.Context(), d.ID); err != nil {
			t.Fatal(err)
		}
		f.state(t, d.ID, store.Stopped)
		if d.ID == first.ID && !f.root.Exists("Serie/S1") {
			t.Fatal("la cartella serve ancora")
		}
	}
	if !f.root.Exists("Mia") || f.root.Exists("Serie") {
		t.Fatal("cartelle sbagliate")
	}
}

func auto(t *testing.T, data *store.Store, paths ...string) {
	t.Helper()
	for _, dir := range paths {
		if err := data.AddAutoFolder(t.Context(), path.Dir(dir), path.Base(dir), dir); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRename(t *testing.T) {
	f := newFixture(t, 1, 0, block)
	auto(t, f.store, "anime/È uno", "anime/È uno/S1")
	for _, dir := range []string{"anime/È uno/S1", "anime/È uno due", "anime/Altra"} {
		if _, err := f.root.Make(path.Dir(dir), path.Base(dir)); err != nil {
			t.Fatal(err)
		}
	}
	waiting, near := f.add(t, "anime/È uno/S1/a"), f.add(t, "anime/È uno due/b")
	for name, want := range map[string]error{"..": ErrName, "Altra": ErrTaken, "": ErrName} {
		if _, err := f.Rename(t.Context(), "anime/È uno", name); !errors.Is(err, want) {
			t.Errorf("%q: %v", name, err)
		}
	}
	for _, dir := range []string{"anime", "anime/Altra", "../x"} {
		if _, err := f.Rename(t.Context(), dir, "Z"); !errors.Is(err, ErrNotAuto) {
			t.Errorf("%q: %v", dir, err)
		}
	}
	if got, err := f.Rename(t.Context(), "anime/È uno", "Nuovo: nome"); err != nil || got != "anime/Nuovo nome" {
		t.Fatal(got, err)
	}
	if !f.root.Exists("anime/Nuovo nome/S1") || f.root.Exists("anime/È uno") {
		t.Fatal("cartella non rinominata")
	}
	if got, err := f.store.AutoFolder(t.Context(), "anime", "È uno"); got != "anime/Nuovo nome" || err != nil {
		t.Fatal(got, err)
	}
	if got, err := f.store.AutoFolder(t.Context(), "anime/Nuovo nome", "S1"); got != "anime/Nuovo nome/S1" || err != nil {
		t.Fatal(got, err)
	}
	for id, want := range map[int64]string{waiting.ID: "anime/Nuovo nome/S1/a", near.ID: "anime/È uno due/b"} {
		if d, err := f.store.Get(t.Context(), id); err != nil || d.Path != want {
			t.Fatal(d.Path, err)
		}
	}
	f.start(t)
	f.state(t, waiting.ID, store.Running)
	if active, _ := f.Snapshot(); active[0].Path != "anime/Nuovo nome/S1/a" {
		t.Fatal(active[0].Path)
	}
	if _, err := f.Rename(t.Context(), "anime/Nuovo nome", "X"); !errors.Is(err, ErrBusy) {
		t.Fatal(err)
	}
}

func TestResumableKeepsPartOnShutdown(t *testing.T) {
	f := newFixture(t, 1, 0, block)
	var found []string
	source := f.sources[store.Telegram]
	source.Resumable = true
	source.Prepare = func(_ store.Download, part string) Attempt {
		return func(ctx context.Context, _ *fetch.Progress) error {
			old, _ := os.ReadFile(part)
			found = append(found, string(old))
			os.WriteFile(part, []byte("metà"), 0o644)
			<-ctx.Done()
			return ctx.Err()
		}
	}
	f.sources[store.Telegram] = source
	auto(t, f.store, "Serie")
	d, waiting := f.add(t, "Serie/a"), f.add(t, "Serie/b")
	part := func(d store.Download) string { return fmt.Sprintf("%s.%d.part", d.Path, d.ID) }
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error)
	go func() { done <- f.Run(ctx) }()
	f.state(t, d.ID, store.Running)
	for !f.root.Exists(part(d)) {
		time.Sleep(time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !f.root.Exists(part(d)) {
		t.Fatal("file parziale tolto allo spegnimento")
	}
	again := New(f.store, f.root, f.sources, 1, func(Event) {})
	// Fermato mentre aspetta, il suo file parziale va tolto.
	absolute, _ := f.root.Abs(part(waiting))
	os.WriteFile(absolute, []byte("x"), 0o644)
	ctx, cancel = context.WithCancel(t.Context())
	defer cancel()
	go func() { done <- again.Run(ctx) }()
	for {
		if active, _ := again.Snapshot(); len(active) == 1 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if err := again.Stop(t.Context(), waiting.ID); err != nil || f.root.Exists(part(waiting)) {
		t.Fatal("file parziale rimasto", err)
	}
	time.Sleep(50 * time.Millisecond)
	if err := again.Stop(t.Context(), d.ID); err != nil {
		t.Fatal(err)
	}
	f.state(t, d.ID, store.Stopped)
	cancel()
	<-done
	if !slices.Equal(found, []string{"", "metà"}) || f.root.Exists(part(d)) || f.root.Exists("Serie") {
		t.Fatalf("%q", found)
	}
}

func TestSpaceCountsOtherDownloads(t *testing.T) {
	f := newFixture(t, 3, 0, block)
	f.available = func() (int64, error) { return 100, nil }
	add := func(path string, size int64) store.Download {
		d, err := f.Add(t.Context(), store.Download{Source: store.Telegram, Path: path, Size: size})
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	first := add("a", 60)
	f.start(t)
	f.state(t, first.ID, store.Running)
	time.Sleep(50 * time.Millisecond)
	if got := f.state(t, add("b", 50).ID, store.Failed); got.Error != ErrSpace.Error() {
		t.Fatal(got.Error)
	}
	f.state(t, add("c", 40).ID, store.Running)
}

func TestSpaceUnknownSize(t *testing.T) {
	f := newFixture(t, 2, 0, func(_ store.Download, _ string) Attempt {
		return func(ctx context.Context, p *fetch.Progress) error {
			p.SetTotal(5 << 30)
			<-ctx.Done()
			return ctx.Err()
		}
	})
	var free atomic.Int64
	f.available = func() (int64, error) { return free.Load(), nil }
	free.Store(spaceMargin - 1)
	f.start(t)
	if got := f.state(t, f.add(t, "a").ID, store.Failed); got.Error != ErrSpace.Error() {
		t.Fatal(got.Error)
	}
	// La dimensione si scopre durante il download.
	free.Store(2 << 30)
	second := f.add(t, "b")
	if got := f.state(t, second.ID, store.Failed); got.Error != ErrSpace.Error() {
		t.Fatal(got.Error)
	}
	if err := f.Delete(t.Context(), second.ID); err != nil {
		t.Fatal(err)
	}
}

func TestNoSpaceKeepsPart(t *testing.T) {
	f := newFixture(t, 1, 0, block)
	source := f.sources[store.Telegram]
	source.Resumable = true
	f.sources[store.Telegram] = source
	f.available = func() (int64, error) { return 10, nil }
	d, err := f.Add(t.Context(), store.Download{Source: store.Telegram, Path: "a", Size: 100})
	if err != nil {
		t.Fatal(err)
	}
	final, _ := f.root.Abs("a")
	part := f.partOf(d, final)
	os.WriteFile(part, []byte("metà"), 0o644)
	f.start(t)
	f.state(t, d.ID, store.Failed)
	if _, err := os.Stat(part); err != nil {
		t.Fatal(err)
	}
	if err := f.Delete(t.Context(), d.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(part); err == nil {
		t.Fatal("file parziale rimasto")
	}
}

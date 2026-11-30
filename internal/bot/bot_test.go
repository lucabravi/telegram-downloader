package bot

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/lucabravi/telegram-downloader/internal/fetch"
	"github.com/lucabravi/telegram-downloader/internal/folders"
	"github.com/lucabravi/telegram-downloader/internal/links"
	"github.com/lucabravi/telegram-downloader/internal/queue"
	"github.com/lucabravi/telegram-downloader/internal/store"
)

type chat struct {
	mu       sync.Mutex
	last     int
	messages map[int]Outgoing
	order    []string
	flood    int
}

func (c *chat) Send(_ context.Context, _ int64, m Outgoing) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.flood > 0 {
		c.flood--
		return 0, FloodWait{3 * time.Second}
	}
	c.last++
	c.messages[c.last] = m
	c.order = append(c.order, "send "+m.HTML)
	return c.last, nil
}

func (c *chat) Edit(_ context.Context, _ int64, id int, m Outgoing) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.messages[id]; !ok {
		return errors.New("messaggio inesistente")
	}
	c.messages[id] = m
	c.order = append(c.order, "edit "+m.HTML)
	return nil
}

func (c *chat) Delete(_ context.Context, _ int64, id int) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.messages, id)
	return nil
}

func (c *chat) Answer(_ context.Context, _ int64, text string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.order = append(c.order, "answer "+text)
	return nil
}

func (c *chat) all() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return strings.Join(c.order, "\n")
}

type fixture struct {
	*Bot
	chat    *chat
	root    folders.Root
	data    *store.Store
	release chan error
	stop    func()
	done    chan struct{}
}

func newFixture(t *testing.T, allowRoot bool) *fixture {
	root, err := folders.New(filepath.Join(t.TempDir(), "dati"))
	if err != nil {
		t.Fatal(err)
	}
	data, err := store.Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{chat: &chat{messages: map[int]Outgoing{}}, root: root, data: data, release: make(chan error), done: make(chan struct{})}
	f.Bot = New(data, root, []string{"5", "@Nome"}, allowRoot)
	source := queue.Source{Attempts: 1, Retryable: func(error) bool { return false }, Prepare: func(_ store.Download, part string) queue.Attempt {
		return func(ctx context.Context, p *fetch.Progress) error {
			p.SetTotal(2048)
			p.SetReceived(1024)
			select {
			case err := <-f.release:
				if err != nil {
					return err
				}
				p.SetReceived(2048)
				return os.WriteFile(part, []byte("x"), 0o644)
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}}
	q := queue.New(data, root, map[store.Source]queue.Source{store.Telegram: source, store.AnimeUnity: source}, 1, f.Notify)
	ctx, cancel := context.WithCancel(context.Background())
	f.Attach(ctx, f.chat, q, links.New(ctx, data, root, q, f.Followed))
	var group sync.WaitGroup
	group.Go(func() { q.Run(ctx) })
	group.Go(f.Run)
	f.stop = func() { cancel(); group.Wait(); data.Close() }
	return f
}

func (f *fixture) receive(t *testing.T, m Message) {
	t.Helper()
	m.ChatID = 5
	f.HandleMessage(t.Context(), m)
	time.Sleep(4 * time.Second)
}

func want(t *testing.T, text string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if !strings.Contains(text, part) {
			t.Fatalf("manca %q in:\n%s", part, text)
		}
	}
}

func TestFolderThenFile(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t, false)
		defer f.stop()
		file := Message{ID: 10, File: &File{Name: "Film_uno & due.mkv", Size: 2048}}
		f.receive(t, file)
		want(t, f.chat.all(), "Qui non si può scaricare")
		f.receive(t, Message{ID: 11, Text: "/mkdir Serie: A"})
		want(t, f.chat.all(), "Creata la cartella <code>/Serie A</code>")
		f.receive(t, file)
		want(t, f.chat.all(), "Scegli una cartella")
		button := f.chat.messages[f.chat.last].Buttons[0][0]
		f.HandleCallback(t.Context(), Callback{ChatID: 5, Data: button.Data})
		time.Sleep(4 * time.Second)
		want(t, f.chat.all(), "Cartella: <code>/Serie A</code>", "answer Cartella cambiata")
		f.receive(t, file)
		f.receive(t, file) // consegnato due volte
		time.Sleep(10 * time.Second)
		want(t, f.chat.all(), "Download in corso\n<code>Serie A/Film_uno &amp; due.mkv</code>", "<b>In corso</b>", "1.00 KiB di 2.00 KiB (50.0%)")
		f.release <- nil
		time.Sleep(10 * time.Second)
		want(t, f.chat.all(), "edit ✅ Scaricato", "Riusciti: 1 · Non riusciti: 0 · Fermati: 0")
		for _, m := range f.chat.messages {
			if strings.Contains(m.HTML, "<b>In corso</b>") {
				t.Fatal("il messaggio di stato è rimasto")
			}
		}
		if !f.root.Exists("Serie A/Film_uno & due.mkv") || strings.Count(f.chat.all(), "send ⬇️")+strings.Count(f.chat.all(), "send ⏳") != 1 {
			t.Fatal(f.chat.all())
		}
	})
}

func TestStopRetryAndFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t, true)
		defer f.stop()
		f.chat.flood = 2
		f.receive(t, Message{ID: 10, Text: "Serie S02E05", File: &File{Name: "a.mkv"}})
		time.Sleep(10 * time.Second)
		f.HandleCallback(t.Context(), Callback{ChatID: 5, Data: "stop 1"}) // vecchio formato
		time.Sleep(10 * time.Second)
		want(t, f.chat.all(), "⏹ Fermato", "answer Download fermato", "Fermati: 1")
		f.HandleCallback(t.Context(), Callback{ChatID: 5, Data: "retry:1"})
		time.Sleep(5 * time.Second)
		f.release <- errors.New("rotto <qui>")
		time.Sleep(10 * time.Second)
		want(t, f.chat.all(), "answer Rimesso in coda", "⚠️ Non riuscito", "rotto &lt;qui&gt;", "Non riusciti: 1")
		f.HandleCallback(t.Context(), Callback{ChatID: 5, Data: "stop:77"})
		time.Sleep(time.Second)
		want(t, f.chat.all(), "answer Il download non è in corso né in coda")
	})
}

func TestOnlyAdmins(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t, true)
		defer f.stop()
		f.HandleMessage(t.Context(), Message{ChatID: 6, Username: "altro", Text: "/start"})
		f.HandleCallback(t.Context(), Callback{ChatID: 6, Data: "stop:1"})
		time.Sleep(time.Second)
		if f.chat.all() != "" {
			t.Fatal(f.chat.all())
		}
		f.HandleMessage(t.Context(), Message{ChatID: 7, Username: "nome", Text: "/help@ilbot"})
		time.Sleep(time.Second)
		want(t, f.chat.all(), "<b>Comandi</b>")
	})
}

func TestSettingsAndMissingFolder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t, true)
		defer f.stop()
		f.receive(t, Message{ID: 1, Text: "/autoname"})
		f.receive(t, Message{ID: 2, Text: "/autofolder"})
		f.receive(t, Message{ID: 3, Text: "S02E05", ForwardedFrom: "Gruppo/X", File: &File{Name: "a.mkv"}})
		time.Sleep(5 * time.Second)
		want(t, f.chat.all(), "Rinomina automatica: stato attivato", "<code>GruppoX/S02E005.mkv</code>")
		f.receive(t, Message{ID: 4, Text: "/cd GruppoX"})
		if err := os.RemoveAll(filepath.Join(f.root.Path(), "GruppoX")); err != nil {
			t.Fatal(err)
		}
		f.receive(t, Message{ID: 5, Text: "/ls"})
		want(t, f.chat.all(), "non esiste più")
		f.receive(t, Message{ID: 6, Text: "/ls"})
		want(t, f.chat.all(), "Percorso: <code>/</code>")
		f.receive(t, Message{ID: 7, Text: "/cd ../.."})
		want(t, f.chat.all(), "⚠️ Non si può uscire")
	})
}

func testPlan(id, name string, keys ...string) links.Plan {
	plan := links.Plan{ID: id, Address: "https://sito/" + id, Source: store.AnimeUnity, Name: name, Base: links.AnimeFolder}
	for _, key := range keys {
		e := links.Episode{Key: key, Filename: key + ".mp4"}
		fmt.Sscanf(key, "S%dE%s", &e.Season, &e.Number)
		plan.Episodes = append(plan.Episodes, e)
	}
	return plan
}

func TestSeries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t, false)
		defer f.stop()
		plan := testPlan("animeunity/1", "Nome: due", "S1E1", "S1E2", "S2E1")
		target := links.Target{ChatID: 5, Dir: "anime"}
		f.ask(Message{ChatID: 5}, plan, target)
		time.Sleep(4 * time.Second)
		f.chat.mu.Lock()
		buttons := f.chat.messages[f.chat.last].Buttons
		f.chat.mu.Unlock()
		if len(buttons) != 3 || buttons[1][1].Label != "Stagione 2" || len(buttons[1][1].Data) > 64 {
			t.Fatal(buttons)
		}
		press := func(data string) {
			f.HandleCallback(t.Context(), Callback{ChatID: 5, Data: data})
			time.Sleep(6 * time.Second)
		}
		press(buttons[1][1].Data)
		want(t, f.chat.all(), "answer Metto in coda…", "Episodi in coda: <b>1</b> (S02E1 – S02E1, stagioni: 1)")
		press(buttons[0][0].Data)
		want(t, f.chat.all(), "answer La scelta è scaduta")
		f.queueLink(t.Context(), Message{ChatID: 5}, plan, plan.Keys(), target)
		time.Sleep(8 * time.Second)
		want(t, f.chat.all(), "Episodi in coda: <b>2</b> (S01E1 – S01E2, stagioni: 1)\nGià presenti o in coda: 1", "altri 2 in coda")
		follow := ""
		f.chat.mu.Lock()
		for _, m := range f.chat.messages {
			if len(m.Buttons) > 0 && strings.HasPrefix(m.Buttons[0][0].Data, "follow:") {
				follow = m.Buttons[0][0].Data
			}
		}
		f.chat.mu.Unlock()
		press(follow)
		want(t, f.chat.all(), "answer Serie seguita", "Seguo <b>Nome: due</b>")
		f.receive(t, Message{ID: 9, Text: "/seguite"})
		want(t, f.chat.all(), "<b>Serie seguite</b>\n- Nome: due")
		press("unfollow:animeunity/1")
		press("unfollow:animeunity/1")
		want(t, f.chat.all(), "answer Non la seguo più", "answer Non era seguita")
		for range 3 {
			f.release <- nil
			time.Sleep(time.Second)
		}
		time.Sleep(10 * time.Second)
		want(t, f.chat.all(), "Riusciti: 3")
		if strings.Count(f.chat.all(), "Download conclusi") != 1 || !f.root.Exists("anime/Nome due/Season 01/S1E2.mp4") {
			t.Fatal(f.chat.all())
		}
	})
}

func TestNoChat(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t, false)
		defer f.stop()
		plan := testPlan("animeunity/1", "Nome", "S1E1")
		if _, err := f.links.Add(t.Context(), plan, plan.Keys(), links.Target{Dir: "anime"}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Second)
		f.release <- nil
		time.Sleep(10 * time.Second)
		if f.chat.all() != "" {
			t.Fatal(f.chat.all())
		}
	})
}

func TestAutoDestination(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t, true)
		defer f.stop()
		c, _ := f.data.Chat(t.Context(), 5, 1)
		for dir, want := range map[string]string{".": "series", "anime": "series", "series": "series", "series/Mie": "series/Mie", "series 2": "series"} {
			c.Dir = dir
			if _, err := f.root.Make(path.Dir(dir), path.Base(dir)); dir != "." && err != nil {
				t.Fatal(err)
			}
			if got, ok := f.typed(t.Context(), Message{ChatID: 5}, c, links.SeriesFolder); !ok || got != want {
				t.Errorf("%q: %q", dir, got)
			}
		}
		f.receive(t, Message{ID: 2, Text: "/autodest"})
		want(t, f.chat.all(), "Destinazione automatica: stato disattivato")
		c, _ = f.data.Chat(t.Context(), 5, 3)
		c.Dir = "anime"
		if got, ok := f.typed(t.Context(), Message{ChatID: 5}, c, links.SeriesFolder); !ok || got != "anime" {
			t.Error(got)
		}
		// Una cartella già presente non è del bot; una nuova sì, e se ne ricorda il nuovo nome.
		if got, err := f.links.AutoFolder(t.Context(), "series", "Mie"); got != "series/Mie" || err != nil {
			t.Fatal(got, err)
		}
		if got, err := f.links.AutoFolder(t.Context(), "series", "Nuova?"); got != "series/Nuova" || err != nil {
			t.Fatal(got, err)
		}
		if err := f.data.RenameFolder(t.Context(), "series/Nuova", "series/Altra"); err != nil {
			t.Fatal(err)
		}
		if got, err := f.links.AutoFolder(t.Context(), "series", "Nuova?"); got != "series/Altra" || err != nil {
			t.Fatal(got, err)
		}
		if found, err := f.data.AutoFolders(t.Context()); len(found) != 1 || err != nil {
			t.Fatal(found, err)
		}
	})
}

func TestNames(t *testing.T) {
	for _, test := range [][3]string{
		{"file.mkv", "Serie S2 Ep5", "S02E005.mkv"}, {"file.mkv", "S03E07", "S03E007.mkv"}, {"X S1 E9.mp4", "niente", "S01E009.mp4"},
		{"file", "E12", "S01E012.mp4"}, {"file.mkv", "S1 OVA3", "S01OVA003.mkv"}, {"film.avi", "bello", "film.avi"},
	} {
		if got := episodeName(test[0], test[1]); got != test[2] {
			t.Errorf("%v: %s", test, got)
		}
	}
	if got := fileName(Message{ID: 4, File: &File{Name: "../"}}, false); got != "file-4" {
		t.Error(got)
	}
	for n, text := range map[int64]string{5: "5 B", 1024: "1.00 KiB", 3 << 30: "3.00 GiB"} {
		if got := Bytes(n); got != text {
			t.Error(got)
		}
	}
	long := strings.Repeat(fmt.Sprintln(strings.Repeat("x", 99)), 100)
	if parts := splitText(long, 4000); len(parts) != 3 {
		t.Error(len(parts))
	}
}

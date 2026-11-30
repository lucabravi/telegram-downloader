// Package bot risponde ai messaggi di Telegram.
package bot

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"hash/fnv"
	"html"
	"log"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lucabravi/telegram-downloader/internal/folders"
	"github.com/lucabravi/telegram-downloader/internal/queue"
	"github.com/lucabravi/telegram-downloader/internal/source"
	"github.com/lucabravi/telegram-downloader/internal/store"
)

// File è il file allegato a un messaggio.
type File struct {
	Name string
	Size int64
}

// Message è un messaggio ricevuto.
type Message struct {
	ChatID        int64
	Username      string // della chat, senza @
	ID            int
	Text          string // testo o didascalia
	ForwardedFrom string // nome del gruppo o canale da cui è inoltrato
	File          *File
}

// Callback è un pulsante premuto.
type Callback struct {
	QueryID  int64
	ChatID   int64
	Username string
	Data     string
}

// Button è un pulsante sotto un messaggio.
type Button struct{ Label, Data string }

// Outgoing è un messaggio da inviare. HTML va già preparato con html.EscapeString.
type Outgoing struct {
	HTML    string
	ReplyTo int
	Buttons [][]Button
}

// Messenger invia i messaggi. Un'attesa imposta da Telegram va restituita come FloodWait.
type Messenger interface {
	Send(ctx context.Context, chatID int64, m Outgoing) (id int, err error)
	Edit(ctx context.Context, chatID int64, id int, m Outgoing) error
	Delete(ctx context.Context, chatID int64, id int) error
	Answer(ctx context.Context, queryID int64, text string) error
}

// Queue è ciò che serve della coda.
type Queue interface {
	Add(ctx context.Context, d store.Download) (store.Download, error)
	Stop(ctx context.Context, id int64) error
	Retry(ctx context.Context, id int64) error
	Snapshot() (active, waiting []queue.Item)
	Pending(chatID int64) int
}

// Bot collega i messaggi alla coda.
type Bot struct {
	messenger Messenger
	store     *store.Store
	root      folders.Root
	queue     Queue
	admins    []string
	allowRoot bool
	out       *outbox

	mu       sync.Mutex
	lastSent map[int64]int
	results  map[int64]*results
	notices  map[int64]string // testo mostrato, per non modificare a vuoto

	status map[int64]*statusMessage // usata solo dalla coda dei messaggi
	ctx    context.Context
	group  sync.WaitGroup
}

type results struct {
	completed, stopped int
	failed             []store.Download
}

type statusMessage struct {
	id   int
	text string
}

// New prepara il bot. admins contiene ID di chat o @nomi.
func New(data *store.Store, root folders.Root, admins []string, allowRoot bool) *Bot {
	return &Bot{
		store: data, root: root, admins: admins, allowRoot: allowRoot, out: newOutbox(),
		lastSent: map[int64]int{}, results: map[int64]*results{}, notices: map[int64]string{}, status: map[int64]*statusMessage{},
	}
}

// Attach collega Telegram e la coda. Va chiamata prima di ricevere messaggi.
func (b *Bot) Attach(ctx context.Context, messenger Messenger, q Queue) {
	b.messenger, b.queue, b.ctx = messenger, q, ctx
}

// Run invia i messaggi finché il contesto di Attach non finisce.
func (b *Bot) Run() {
	ctx := b.ctx
	b.group.Go(func() { b.out.run(ctx) })
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			if b.out.idle() {
				b.out.add("status", b.updateStatus)
			}
		case <-ctx.Done():
			b.group.Wait()
			return
		}
	}
}

func (b *Bot) allowed(chatID int64, username string) bool {
	return slices.ContainsFunc(b.admins, func(admin string) bool {
		return admin == strconv.FormatInt(chatID, 10) || (username != "" && strings.EqualFold(admin, "@"+username))
	})
}

// ---------- Invio ----------

func (b *Bot) send(ctx context.Context, chatID int64, m Outgoing) (int, error) {
	id, err := b.messenger.Send(ctx, chatID, m)
	if err == nil {
		b.mu.Lock()
		b.lastSent[chatID] = id
		b.mu.Unlock()
	}
	return id, err
}

func (b *Bot) reply(m Message, text string, buttons ...[]Button) {
	for _, part := range splitText(text, 4000) {
		b.out.add("", func(ctx context.Context) error {
			_, err := b.send(ctx, m.ChatID, Outgoing{HTML: part, ReplyTo: m.ID, Buttons: buttons})
			return err
		})
	}
}

func (b *Bot) fail(m Message, err error) {
	b.reply(m, "⚠️ "+html.EscapeString(sentence(err.Error())))
}

func sentence(text string) string {
	first, rest, _ := cutRune(text)
	return strings.ToUpper(first) + rest
}

func cutRune(text string) (first, rest string, ok bool) {
	for i := range text {
		if i > 0 {
			return text[:i], text[i:], true
		}
	}
	return text, "", text != ""
}

// splitText divide un testo lungo a fine riga.
func splitText(text string, limit int) []string {
	var parts []string
	current := ""
	for line := range strings.Lines(text) {
		if current != "" && len(current)+len(line) > limit {
			parts = append(parts, strings.TrimSpace(current))
			current = ""
		}
		current += line
	}
	return append(parts, strings.TrimSpace(current))
}

// ---------- Messaggi ----------

// HandleMessage gestisce un messaggio ricevuto.
func (b *Bot) HandleMessage(ctx context.Context, m Message) {
	if !b.allowed(m.ChatID, m.Username) {
		return
	}
	chat, err := b.store.Chat(ctx, m.ChatID, m.ID)
	if err != nil {
		log.Printf("Chat %d: %v", m.ChatID, err)
		return
	}
	if strings.HasPrefix(m.Text, "/") && m.File == nil {
		b.command(ctx, m, chat)
		return
	}
	if m.File != nil {
		b.addFile(ctx, m, chat)
		return
	}
	// La lettura di una serie può durare minuti: non deve bloccare gli altri messaggi.
	if address := source.FindAnimeUnity(m.Text); address != "" {
		b.group.Go(func() { b.addAnimeUnity(b.ctx, m, chat, address) })
	} else if address := source.FindStreamingCommunity(m.Text); address != "" {
		b.group.Go(func() { b.addStreamingCommunity(b.ctx, m, chat, address) })
	}
}

const help = `<b>Comandi</b>
/cd <i>cartella</i> · entra in una sottocartella
/cd · torna alla cartella principale
/mkdir <i>cartella</i> · crea una cartella
/ls · cartelle e file
/pwd · cartella corrente
/usage · spazio su disco
/autofolder · sottocartella con il nome del gruppo inoltrato
/autoname · rinomina i file in SxxEyyy
/autodest · film in movies, serie in series, AnimeUnity in anime
/multipart · scarica i collegamenti diretti in più parti

Invia un file, oppure un indirizzo di AnimeUnity (/anime/…) o StreamingCommunity (/titles/… o /watch/…), serie o film.`

func (b *Bot) command(ctx context.Context, m Message, chat store.Chat) {
	name, argument, _ := strings.Cut(m.Text, " ")
	name, _, _ = strings.Cut(strings.TrimPrefix(name, "/"), "@")
	argument = strings.Join(strings.Fields(argument), " ")
	toggle := func(value *bool, label string) {
		*value = !*value
		if err := b.store.SaveChat(ctx, chat); err != nil {
			b.fail(m, err)
			return
		}
		state := "disattivato"
		if *value {
			state = "attivato"
		}
		b.reply(m, label+" "+state+".")
	}
	switch strings.ToLower(name) {
	case "start":
		b.reply(m, "Inviami un file e lo scarico sul server. Per i comandi: /help")
	case "help":
		b.reply(m, help)
	case "usage":
		usage, err := b.root.Usage()
		if err != nil {
			b.fail(m, err)
			return
		}
		used := usage.Total - usage.Free
		b.reply(m, fmt.Sprintf("Spazio usato: <b>%s</b> di %s (%d%%)\nLibero: <b>%s</b>", Bytes(used), Bytes(usage.Total), used*100/max(1, usage.Total), Bytes(usage.Free)))
	case "cd":
		b.enter(ctx, m, chat, argument)
	case "mkdir":
		chat, ok := b.current(ctx, m, chat)
		if !ok {
			return
		}
		made, err := b.root.Make(chat.Dir, argument)
		if err != nil {
			b.fail(m, err)
			return
		}
		b.reply(m, "Creata la cartella "+folder(made)+".", []Button{{"Apri " + short(path.Base(made), 40), folderData(path.Base(made))}})
	case "ls":
		chat, ok := b.current(ctx, m, chat)
		if !ok {
			return
		}
		dirs, files, err := b.root.List(chat.Dir)
		if err != nil {
			b.fail(m, err)
			return
		}
		b.reply(m, "Percorso: "+folder(chat.Dir)+"\n\n"+listing("Cartelle", dirs)+"\n"+listing("File", files))
	case "pwd":
		if chat, ok := b.current(ctx, m, chat); ok {
			b.reply(m, "Cartella corrente: "+folder(chat.Dir))
		}
	case "autofolder":
		toggle(&chat.AutoFolder, "Sottocartella automatica: stato")
	case "autoname":
		toggle(&chat.AutoName, "Rinomina automatica: stato")
	case "autodest":
		toggle(&chat.AutoDest, "Destinazione automatica: stato")
	case "multipart":
		toggle(&chat.Multipart, "Download in più parti: stato")
	}
}

func listing(label string, names []string) string {
	text := fmt.Sprintf("<b>%s: %d</b>\n", label, len(names))
	for _, name := range names {
		text += "- " + html.EscapeString(name) + "\n"
	}
	return text
}

func folder(relative string) string {
	if relative == "." {
		return "<code>/</code>"
	}
	return "<code>/" + html.EscapeString(relative) + "</code>"
}

func short(text string, limit int) string {
	if runes := []rune(text); len(runes) > limit {
		return string(runes[:limit-1]) + "…"
	}
	return text
}

// current verifica che la cartella salvata ci sia ancora, altrimenti torna alla radice.
func (b *Bot) current(ctx context.Context, m Message, chat store.Chat) (store.Chat, bool) {
	if _, err := b.root.Enter(".", "/"+chat.Dir); err == nil {
		return chat, true
	}
	missing := chat.Dir
	chat.Dir = "."
	if err := b.store.SaveChat(ctx, chat); err != nil {
		b.fail(m, err)
		return chat, false
	}
	b.reply(m, "La cartella "+folder(missing)+" non esiste più: torno a quella principale. Scegline una con /cd o /mkdir e riprova.")
	return chat, false
}

func (b *Bot) enter(ctx context.Context, m Message, chat store.Chat, name string) bool {
	chat, ok := b.current(ctx, m, chat)
	if !ok && name != "" {
		return false
	}
	target, err := b.root.Enter(chat.Dir, name)
	if err == nil {
		chat.Dir = target
		err = b.store.SaveChat(ctx, chat)
	}
	if err != nil {
		b.fail(m, err)
		return false
	}
	b.reply(m, "Cartella: "+folder(chat.Dir)+"\nInvia qui i file da scaricare.")
	return true
}

// folderData identifica una cartella in un pulsante: Telegram accetta al massimo 64 byte.
func folderData(name string) string {
	sum := fnv.New64a()
	sum.Write([]byte(name))
	return fmt.Sprintf("cd:%x", sum.Sum64())
}

// HandleCallback gestisce un pulsante premuto.
func (b *Bot) HandleCallback(ctx context.Context, c Callback) {
	if !b.allowed(c.ChatID, c.Username) {
		return
	}
	answer := func(text string) {
		b.out.add("", func(ctx context.Context) error { return b.messenger.Answer(ctx, c.QueryID, text) })
	}
	action, argument, _ := strings.Cut(strings.Replace(c.Data, " ", ":", 1), ":")
	id, _ := strconv.ParseInt(argument, 10, 64)
	switch action {
	case "stop", "retry":
		do, done := b.queue.Stop, "Download fermato"
		if action == "retry" {
			do, done = b.queue.Retry, "Rimesso in coda"
		}
		if err := do(ctx, id); err != nil {
			done = sentence(err.Error())
		}
		answer(done)
	case "cd":
		chat, err := b.store.Chat(ctx, c.ChatID, 0)
		if err != nil {
			log.Printf("Chat %d: %v", c.ChatID, err)
			return
		}
		m := Message{ChatID: c.ChatID}
		name := ""
		if dirs, _, err := b.root.List(chat.Dir); err == nil {
			for _, dir := range dirs {
				if dir == argument || folderData(dir) == "cd:"+argument {
					name = dir
				}
			}
		}
		if name == "" {
			answer("Cartella non trovata")
			return
		}
		if b.enter(ctx, m, chat, name) {
			answer("Cartella cambiata")
		} else {
			answer("Cartella non disponibile")
		}
	}
}

// ---------- Download ----------

// destination è la cartella in cui salvare, false se va prima scelta.
func (b *Bot) destination(ctx context.Context, m Message, chat store.Chat, needFolder bool) (string, bool) {
	chat, ok := b.current(ctx, m, chat)
	if !ok {
		return "", false
	}
	if needFolder && chat.Dir == "." && !b.allowRoot && !chat.AutoFolder {
		dirs, _, err := b.root.List(".")
		if err != nil {
			b.fail(m, err)
			return "", false
		}
		if len(dirs) == 0 {
			b.reply(m, "Qui non si può scaricare: crea una cartella con /mkdir.")
			return "", false
		}
		var buttons [][]Button
		for group := range slices.Chunk(dirs[:min(len(dirs), 90)], 2) {
			var row []Button
			for _, dir := range group {
				row = append(row, Button{short(dir, 40), folderData(dir)})
			}
			buttons = append(buttons, row)
		}
		b.reply(m, "Scegli una cartella, o creane una con /mkdir, poi invia di nuovo il file.", buttons...)
		return "", false
	}
	if chat.AutoFolder && folders.Clean(m.ForwardedFrom) != "" {
		made, err := b.autoFolder(ctx, chat.Dir, m.ForwardedFrom)
		if err != nil {
			b.fail(m, err)
			return "", false
		}
		return made, true
	}
	return chat.Dir, true
}

// Cartelle dei collegamenti quando la destinazione è automatica.
const (
	moviesFolder = "movies"
	seriesFolder = "series"
	animeFolder  = "anime"
)

// typed è la destinazione di un collegamento: quella del suo tipo, o la cartella corrente se ne
// fa parte o se la destinazione automatica è disattivata.
func (b *Bot) typed(ctx context.Context, m Message, chat store.Chat, base string) (string, bool) {
	if chat.AutoDest && chat.Dir != base && !strings.HasPrefix(chat.Dir, base+"/") {
		return base, true
	}
	return b.destination(ctx, m, chat, false)
}

// autoFolder sceglie la sottocartella di parent per name, che può essere stata rinominata, e la
// registra se è nuova. La crea il download.
func (b *Bot) autoFolder(ctx context.Context, parent, name string) (string, error) {
	name = folders.Clean(name)
	if known, err := b.store.AutoFolder(ctx, parent, name); known != "" || err != nil {
		return known, err
	}
	dir := path.Join(parent, name)
	if b.root.Exists(dir) {
		return dir, nil
	}
	return dir, b.store.AddAutoFolder(ctx, parent, name, dir)
}

func (b *Bot) addFile(ctx context.Context, m Message, chat store.Chat) {
	if known, err := b.store.Known(ctx, m.ChatID, m.ID); err != nil || known {
		if err != nil {
			b.fail(m, err)
		}
		return
	}
	dir, ok := b.destination(ctx, m, chat, true)
	if !ok {
		return
	}
	target := path.Join(dir, fileName(m, chat.AutoName))
	d, err := b.queue.Add(ctx, store.Download{ChatID: m.ChatID, MessageID: m.ID, Source: store.Telegram, Path: target, Size: m.File.Size})
	if err != nil {
		b.fail(m, fmt.Errorf("%s: %w", target, err))
		return
	}
	b.refresh(d.ID)
}

// episode è un episodio da mettere in coda.
type episode struct {
	season  int
	number  string
	name    string
	payload store.Payload
}

func (b *Bot) addAnimeUnity(ctx context.Context, m Message, chat store.Chat, address string) {
	name, found, err := source.AnimeUnity(ctx, address)
	if err != nil {
		b.failSite(ctx, m, "AnimeUnity", err)
		return
	}
	var episodes []episode
	for _, e := range found {
		episodes = append(episodes, episode{max(1, e.Season), e.Number, e.Filename, store.Payload{
			Multipart: chat.Multipart, URL: e.URL, PageURL: address, EpisodeID: e.ID, EpisodeNumber: e.Number,
		}})
	}
	b.addSeries(ctx, m, chat, store.AnimeUnity, name, episodes)
}

func (b *Bot) addStreamingCommunity(ctx context.Context, m Message, chat store.Chat, address string) {
	title, err := source.StreamingCommunity(ctx, address)
	if err != nil {
		b.failSite(ctx, m, "StreamingCommunity", err)
		return
	}
	if title.Movie {
		b.addMovie(ctx, m, chat, title)
		return
	}
	var episodes []episode
	for _, e := range title.Episodes {
		filename := fmt.Sprintf("%s S%02dE%s [StreamingCommunity].mp4", title.Name, e.Season, e.Label())
		episodes = append(episodes, episode{e.Season, e.Number, filename, store.Payload{
			PageURL: e.PageURL, TitleID: e.TitleID, EpisodeID: e.ID, EpisodeNumber: e.Number,
		}})
	}
	b.addSeries(ctx, m, chat, store.StreamingCommunity, title.Name, episodes)
}

func (b *Bot) addMovie(ctx context.Context, m Message, chat store.Chat, title source.StreamingTitle) {
	dir, ok := b.typed(ctx, m, chat, moviesFolder)
	if !ok {
		return
	}
	name := title.Name
	if title.Year != "" {
		name += " (" + title.Year + ")"
	}
	name = folders.Clean(name)
	dir, err := b.autoFolder(ctx, dir, name)
	if err != nil {
		b.fail(m, err)
		return
	}
	film := title.Episodes[0]
	target := path.Join(dir, name+" [StreamingCommunity].mp4")
	_, err = b.queue.Add(ctx, store.Download{ChatID: m.ChatID, MessageID: m.ID, Source: store.StreamingCommunity, Path: target,
		Payload: store.Payload{PageURL: film.PageURL, TitleID: film.TitleID}})
	if err != nil {
		b.fail(m, err)
		return
	}
	b.reply(m, fmt.Sprintf("<b>%s</b>\nDestinazione: %s\nFilm in coda.", html.EscapeString(name), folder(path.Dir(target))))
}

func (b *Bot) failSite(ctx context.Context, m Message, site string, err error) {
	if ctx.Err() == nil {
		log.Printf("%s: %v", site, err)
		b.reply(m, "⚠️ "+site+": "+html.EscapeString(err.Error()))
	}
}

func (b *Bot) addSeries(ctx context.Context, m Message, chat store.Chat, from store.Source, name string, episodes []episode) {
	base := seriesFolder
	if from == store.AnimeUnity {
		base = animeFolder
	}
	dir, ok := b.typed(ctx, m, chat, base)
	if !ok {
		return
	}
	series := folders.Clean(name)
	if series == "" {
		series = string(from)
	}
	dir, err := b.autoFolder(ctx, dir, series)
	if err != nil {
		b.fail(m, err)
		return
	}
	seen, seasons := map[string]bool{}, map[int]bool{}
	var queued, present int
	var first, last string
	for _, e := range episodes {
		filename := folders.Clean(e.name)
		if filename == "" {
			filename = "episodio-" + e.number + ".mp4"
		}
		season, err := b.autoFolder(ctx, dir, fmt.Sprintf("Season %02d", e.season))
		if err != nil {
			b.fail(m, err)
			return
		}
		target := unique(path.Join(season, filename), seen)
		_, err = b.queue.Add(ctx, store.Download{ChatID: m.ChatID, MessageID: m.ID, Source: from, Path: target, Payload: e.payload})
		switch {
		case errors.Is(err, queue.ErrExists) || errors.Is(err, queue.ErrQueued):
			present++
			continue
		case err != nil:
			b.fail(m, err)
			return
		}
		queued++
		seasons[e.season] = true
		last = fmt.Sprintf("S%02dE%s", e.season, e.number)
		if first == "" {
			first = last
		}
	}
	text := fmt.Sprintf("<b>%s</b>\nDestinazione: %s\nEpisodi in coda: <b>%d</b>", html.EscapeString(name), folder(dir), queued)
	if queued > 0 {
		text += fmt.Sprintf(" (%s – %s, stagioni: %d)", html.EscapeString(first), html.EscapeString(last), len(seasons))
	}
	if present > 0 {
		text += fmt.Sprintf("\nGià presenti o in coda: %d", present)
	}
	b.reply(m, text)
}

// Notify riceve gli eventi della coda; non blocca.
func (b *Bot) Notify(e queue.Event) {
	d := e.Download
	b.refresh(d.ID)
	if e.Kind != queue.Finished {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	r := b.results[d.ChatID]
	if r == nil {
		r = &results{}
		b.results[d.ChatID] = r
	}
	switch d.State {
	case store.Completed:
		r.completed++
	case store.Stopped:
		r.stopped++
	default:
		r.failed = append(r.failed, d)
	}
	b.out.add(fmt.Sprintf("summary %d", d.ChatID), func(ctx context.Context) error { return b.summary(ctx, d.ChatID) })
}

// refresh aggiorna il messaggio di un file inviato in chat. Gli episodi delle serie non ne hanno uno.
func (b *Bot) refresh(id int64) {
	b.out.add(fmt.Sprintf("notice %d", id), func(ctx context.Context) error {
		d, err := b.store.Get(ctx, id)
		if errors.Is(err, sql.ErrNoRows) {
			return nil // cancellato dalla cronologia
		}
		if err != nil || d.Source != store.Telegram {
			return err
		}
		m := notice(d)
		b.mu.Lock()
		same := b.notices[id] == m.HTML
		b.mu.Unlock()
		if same {
			return nil
		}
		if d.NoticeID == 0 {
			var sent int
			if sent, err = b.send(ctx, d.ChatID, m); err == nil {
				err = b.store.SetNotice(ctx, id, sent)
			}
		} else {
			err = b.messenger.Edit(ctx, d.ChatID, d.NoticeID, m)
		}
		if err != nil {
			return err
		}
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.notices[id] = m.HTML; d.State == store.Completed {
			delete(b.notices, id)
		}
		return nil
	})
}

func notice(d store.Download) Outgoing {
	name := "<code>" + html.EscapeString(d.Path) + "</code>"
	m := Outgoing{ReplyTo: d.MessageID}
	stop := [][]Button{{{"Ferma", fmt.Sprintf("stop:%d", d.ID)}}}
	retry := [][]Button{{{"Riprova", fmt.Sprintf("retry:%d", d.ID)}}}
	switch d.State {
	case store.Queued:
		m.HTML, m.Buttons = "⏳ In coda\n"+name, stop
	case store.Running:
		m.HTML, m.Buttons = "⬇️ Download in corso\n"+name, stop
	case store.Completed:
		elapsed := d.FinishedAt.Sub(d.StartedAt)
		m.HTML = fmt.Sprintf("✅ Scaricato\n%s\n%s in %s (%s/s)", name, Bytes(d.Size), elapsed.Round(time.Second), Bytes(int64(float64(d.Size)/max(1, elapsed.Seconds()))))
	case store.Stopped:
		m.HTML, m.Buttons = "⏹ Fermato\n"+name, retry
	default:
		m.HTML, m.Buttons = "⚠️ Non riuscito\n"+name+"\n"+html.EscapeString(short(d.Error, 300)), retry
	}
	return m
}

// summary invia il riepilogo quando la chat non ha più nulla in coda.
func (b *Bot) summary(ctx context.Context, chatID int64) error {
	if b.queue.Pending(chatID) > 0 {
		return nil
	}
	b.mu.Lock()
	r := b.results[chatID]
	b.mu.Unlock()
	if r == nil {
		return nil
	}
	if err := b.dropStatus(ctx, chatID); err != nil {
		return err
	}
	text := fmt.Sprintf("Download conclusi.\nRiusciti: %d · Non riusciti: %d · Fermati: %d", r.completed, len(r.failed), r.stopped)
	for i, d := range r.failed {
		if i == 10 {
			text += fmt.Sprintf("\n… e altri %d", len(r.failed)-i)
			break
		}
		text += "\n⚠️ " + html.EscapeString(short(path.Base(d.Path), 100)+": "+short(d.Error, 150))
	}
	if _, err := b.send(ctx, chatID, Outgoing{HTML: text}); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.results[chatID] == r {
		delete(b.results, chatID)
	}
	return nil
}

// ---------- Messaggio di stato ----------

func (b *Bot) dropStatus(ctx context.Context, chatID int64) error {
	current := b.status[chatID]
	if current == nil {
		return nil
	}
	if err := b.messenger.Delete(ctx, chatID, current.id); err != nil {
		if _, flood := errors.AsType[FloodWait](err); flood {
			return err
		}
		log.Printf("Messaggio di stato non eliminato: %v", err)
	}
	delete(b.status, chatID)
	return nil
}

// updateStatus tiene in fondo a ogni chat un solo messaggio con i download in corso.
func (b *Bot) updateStatus(ctx context.Context) error {
	active, waiting := b.queue.Snapshot()
	chats := map[int64][]queue.Item{}
	for _, item := range active {
		chats[item.ChatID] = append(chats[item.ChatID], item)
	}
	queued := map[int64]int{}
	for _, item := range waiting {
		queued[item.ChatID]++
	}
	for chatID := range b.status {
		if len(chats[chatID]) == 0 {
			if err := b.dropStatus(ctx, chatID); err != nil {
				return err
			}
		}
	}
	for chatID, items := range chats {
		m := statusText(items, queued[chatID])
		b.mu.Lock()
		last := b.lastSent[chatID]
		b.mu.Unlock()
		current := b.status[chatID]
		if current != nil && current.id == last {
			if current.text == m.HTML {
				continue
			}
			if err := b.messenger.Edit(ctx, chatID, current.id, m); err != nil {
				return err
			}
			current.text = m.HTML
			continue
		}
		if err := b.dropStatus(ctx, chatID); err != nil {
			return err
		}
		id, err := b.send(ctx, chatID, m)
		if err != nil {
			return err
		}
		b.status[chatID] = &statusMessage{id, m.HTML}
	}
	return nil
}

func statusText(items []queue.Item, queued int) Outgoing {
	var text strings.Builder
	var buttons [][]Button
	text.WriteString("<b>In corso</b>")
	if queued > 0 {
		fmt.Fprintf(&text, " · altri %d in coda", queued)
	}
	for _, item := range items {
		fmt.Fprintf(&text, "\n\n<code>%s</code>\n%s", html.EscapeString(item.Path), Bytes(item.Received))
		if item.Total > 0 {
			fmt.Fprintf(&text, " di %s", Bytes(item.Total))
		}
		if item.Percent > 0 {
			fmt.Fprintf(&text, " (%.1f%%)", item.Percent)
		}
		if item.RetryAt.IsZero() {
			fmt.Fprintf(&text, "\n%s/s · media %s/s", Bytes(item.Speed), Bytes(item.Average))
		} else {
			fmt.Fprintf(&text, "\nNuovo tentativo tra poco (falliti: %d)\n%s", item.Attempts, html.EscapeString(short(item.LastErr, 180)))
		}
		buttons = append(buttons, []Button{{"Ferma " + short(path.Base(item.Path), 40), fmt.Sprintf("stop:%d", item.ID)}})
	}
	return Outgoing{HTML: text.String(), Buttons: buttons}
}

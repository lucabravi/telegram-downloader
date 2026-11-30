// Package links mette in coda film e serie a partire dal loro indirizzo, per il bot e per la
// pagina web, e controlla le serie seguite.
package links

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lucabravi/telegram-downloader/internal/folders"
	"github.com/lucabravi/telegram-downloader/internal/queue"
	"github.com/lucabravi/telegram-downloader/internal/source"
	"github.com/lucabravi/telegram-downloader/internal/store"
)

// Cartelle dei collegamenti quando la destinazione è automatica.
const (
	MoviesFolder = "movies"
	SeriesFolder = "series"
	AnimeFolder  = "anime"
)

var (
	// ErrUnknown segnala un indirizzo di un sito non gestito.
	ErrUnknown = errors.New("l'indirizzo non è di AnimeUnity né di StreamingCommunity")
	// ErrMovie segnala che un film non si può seguire.
	ErrMovie = errors.New("un film non si può seguire")
	// ErrExpired segnala una scelta scaduta o già fatta.
	ErrExpired = errors.New("la scelta è scaduta: invia di nuovo il collegamento")
	// ErrNone segnala che nessun episodio è stato scelto.
	ErrNone = errors.New("nessun episodio corrisponde")
)

// Plan è ciò che si può scaricare da un indirizzo. Un film ha un solo episodio.
type Plan struct {
	ID       string // uguale per tutti gli indirizzi dello stesso titolo
	Address  string
	Source   store.Source
	Name     string
	Movie    bool
	Base     string // cartella del suo tipo
	Episodes []Episode
}

// Episode è un episodio di un Plan. Key lo identifica nel tempo.
type Episode struct {
	Key      string
	Season   int
	Number   string
	Filename string // vuoto se si ricava con il collegamento diretto
	Payload  store.Payload
}

// Keys sono tutti gli episodi.
func (p Plan) Keys() []string {
	keys := make([]string, len(p.Episodes))
	for i, e := range p.Episodes {
		keys[i] = e.Key
	}
	return keys
}

// Seasons sono le stagioni, in ordine.
func (p Plan) Seasons() []int {
	var seasons []int
	for _, e := range p.Episodes {
		if len(seasons) == 0 || seasons[len(seasons)-1] != e.Season {
			seasons = append(seasons, e.Season)
		}
	}
	return seasons
}

// Target è dove e per chi scaricare. ChatID è 0 per la pagina web.
type Target struct {
	ChatID    int64
	MessageID int
	Dir       string
	Multipart bool
}

// Result è l'esito della messa in coda. Handled sono gli episodi in coda o già presenti.
type Result struct {
	Dir             string
	Queued, Present int
	Skipped         []string // episodi senza collegamento
	First, Last     string
	Seasons         int
	Handled         []string
}

// Queue è ciò che serve della coda.
type Queue interface {
	Add(ctx context.Context, d store.Download) (store.Download, error)
}

// Links legge gli indirizzi e mette in coda.
type Links struct {
	store    *store.Store
	root     folders.Root
	queue    Queue
	followed func(store.Follow, Result)

	// Sostituiti nei test.
	read  func(ctx context.Context, address string) (Plan, error)
	video func(ctx context.Context, pageURL string, e source.Episode) (source.Video, error)

	ctx   context.Context
	group sync.WaitGroup
	check sync.Mutex // un controllo delle serie alla volta

	mu   sync.Mutex
	held map[string]held
}

type held struct {
	plan   Plan
	target Target
	at     time.Time
}

// New prepara i collegamenti. followed riceve gli episodi nuovi delle serie seguite. Il contesto
// vale per i lavori in secondo piano.
func New(ctx context.Context, data *store.Store, root folders.Root, q Queue, followed func(store.Follow, Result)) *Links {
	return &Links{store: data, root: root, queue: q, followed: followed, read: read, video: source.AnimeUnityVideo, ctx: ctx, held: map[string]held{}}
}

// Find cerca nel testo un indirizzo gestito.
func Find(text string) (string, store.Source) {
	if address := source.FindAnimeUnity(text); address != "" {
		return address, store.AnimeUnity
	}
	if address := source.FindStreamingCommunity(text); address != "" {
		return address, store.StreamingCommunity
	}
	return "", ""
}

func read(ctx context.Context, address string) (Plan, error) {
	address, from := Find(address)
	switch from {
	case store.AnimeUnity:
		return animeUnity(ctx, address)
	case store.StreamingCommunity:
		return streamingCommunity(ctx, address)
	}
	return Plan{}, ErrUnknown
}

func animeUnity(ctx context.Context, address string) (Plan, error) {
	name, found, err := source.AnimeUnity(ctx, address)
	if err != nil {
		return Plan{}, err
	}
	plan := Plan{ID: "animeunity/" + source.AnimeUnityID(address), Address: address, Source: store.AnimeUnity, Name: name, Base: AnimeFolder}
	for _, e := range found {
		plan.Episodes = append(plan.Episodes, Episode{"E" + e.Number, e.Season, e.Number, "", store.Payload{
			PageURL: address, EpisodeID: e.ID, EpisodeNumber: e.Number,
		}})
	}
	return plan, nil
}

func streamingCommunity(ctx context.Context, address string) (Plan, error) {
	title, err := source.StreamingCommunity(ctx, address)
	if err != nil {
		return Plan{}, err
	}
	first := title.Episodes[0]
	plan := Plan{ID: fmt.Sprintf("streamingcommunity/%d", first.TitleID), Address: first.PageURL, Source: store.StreamingCommunity,
		Name: title.Name, Movie: title.Movie, Base: SeriesFolder}
	if title.Movie {
		plan.Base = MoviesFolder
		if title.Year != "" {
			plan.Name += " (" + title.Year + ")"
		}
		plan.Episodes = []Episode{{Key: "film", Filename: folders.Clean(plan.Name) + " [StreamingCommunity].mp4", Payload: store.Payload{PageURL: first.PageURL, TitleID: first.TitleID}}}
		return plan, nil
	}
	for _, e := range title.Episodes {
		filename := fmt.Sprintf("%s S%02dE%s [StreamingCommunity].mp4", title.Name, e.Season, e.Label())
		plan.Episodes = append(plan.Episodes, Episode{fmt.Sprintf("S%dE%s", e.Season, e.Number), e.Season, e.Number, filename, store.Payload{
			PageURL: e.PageURL, TitleID: e.TitleID, EpisodeID: e.ID, EpisodeNumber: e.Number,
		}})
	}
	return plan, nil
}

// Resolve legge un indirizzo. Un errore resta visibile nella pagina web finché la lettura non
// riesce.
func (l *Links) Resolve(ctx context.Context, text string) (Plan, error) {
	address, from := Find(text)
	if address == "" {
		return Plan{}, ErrUnknown
	}
	plan, err := l.read(ctx, address)
	if err != nil {
		l.report(ctx, address, from, err)
		return Plan{}, err
	}
	if err := l.store.DeleteLink(ctx, address); err != nil {
		return Plan{}, err
	}
	if from == store.StreamingCommunity {
		err = l.store.MoveFollow(ctx, plan.ID, plan.Address)
	}
	return plan, err
}

func (l *Links) report(ctx context.Context, address string, from store.Source, err error) {
	if ctx.Err() != nil {
		return
	}
	log.Printf("%s: %v", from, err)
	if err := l.store.AddLink(ctx, store.Link{Address: address, Source: from, Error: err.Error()}); err != nil {
		log.Printf("Errore del collegamento non registrato: %v", err)
	}
}

// Add mette in coda gli episodi scelti.
func (l *Links) Add(ctx context.Context, plan Plan, keys []string, target Target) (Result, error) {
	result, err := l.add(ctx, plan, keys, target)
	switch {
	case err != nil:
		if !errors.Is(err, ErrNone) {
			l.report(ctx, plan.Address, plan.Source, err)
		}
	case len(result.Skipped) > 0:
		l.report(ctx, plan.Address, plan.Source, fmt.Errorf("%s: episodi senza collegamento diretto: %s", plan.Name, strings.Join(result.Skipped, ", ")))
	}
	return result, err
}

func (l *Links) add(ctx context.Context, plan Plan, keys []string, target Target) (result Result, err error) {
	chosen := map[string]bool{}
	for _, key := range keys {
		chosen[key] = true
	}
	name := cmp.Or(folders.Clean(plan.Name), string(plan.Source))
	if result.Dir, err = l.AutoFolder(ctx, target.Dir, name); err != nil {
		return result, err
	}
	names, seasons, found := map[string]bool{}, map[int]bool{}, false
	for _, e := range plan.Episodes {
		if !chosen[e.Key] {
			continue
		}
		found = true
		e.Payload.Multipart = target.Multipart
		if e.Filename == "" {
			video, err := l.video(ctx, plan.Address, source.Episode{ID: e.Payload.EpisodeID, Number: e.Number, Season: e.Season})
			if ctx.Err() != nil {
				return result, ctx.Err()
			}
			if err != nil {
				log.Printf("%s: episodio %s saltato: %v", plan.Source, e.Number, err)
				result.Skipped = append(result.Skipped, e.Number)
				continue
			}
			e.Filename, e.Season, e.Payload.URL = video.Filename, video.Season, video.URL
		}
		dir := result.Dir
		if !plan.Movie {
			if dir, err = l.AutoFolder(ctx, dir, fmt.Sprintf("Season %02d", e.Season)); err != nil {
				return result, err
			}
		}
		filename := cmp.Or(folders.Clean(e.Filename), "episodio-"+folders.Clean(e.Number)+".mp4")
		_, err := l.queue.Add(ctx, store.Download{ChatID: target.ChatID, MessageID: target.MessageID, Source: plan.Source,
			Path: unique(path.Join(dir, filename), names), Payload: e.Payload})
		switch {
		case errors.Is(err, queue.ErrExists) || errors.Is(err, queue.ErrQueued):
			result.Present++
		case err != nil:
			return result, err
		default:
			result.Queued++
			seasons[e.Season] = true
			result.Last = fmt.Sprintf("S%02dE%s", e.Season, e.Number)
			result.First = cmp.Or(result.First, result.Last)
		}
		result.Handled = append(result.Handled, e.Key)
	}
	result.Seasons = len(seasons)
	if !found {
		return result, ErrNone
	}
	return result, nil
}

// AutoFolder sceglie la sottocartella di parent per name, che può essere stata rinominata, e la
// registra se è nuova. La crea il download.
func (l *Links) AutoFolder(ctx context.Context, parent, name string) (string, error) {
	name = folders.Clean(name)
	if known, err := l.store.AutoFolder(ctx, parent, name); known != "" || err != nil {
		return known, err
	}
	dir := path.Join(parent, name)
	if l.root.Exists(dir) {
		return dir, nil
	}
	return dir, l.store.AddAutoFolder(ctx, parent, name, dir)
}

// unique aggiunge _2, _3… ai nomi già usati.
func unique(name string, seen map[string]bool) string {
	extension := path.Ext(name)
	base, candidate := strings.TrimSuffix(name, extension), name
	for n := 2; seen[strings.ToLower(candidate)]; n++ {
		candidate = fmt.Sprintf("%s_%d%s", base, n, extension)
	}
	seen[strings.ToLower(candidate)] = true
	return candidate
}

// Start mette in coda senza far aspettare la pagina web: con molti episodi serve qualche minuto.
func (l *Links) Start(plan Plan, keys []string, target Target, follow bool) {
	l.group.Go(func() {
		if follow {
			if err := l.Follow(l.ctx, plan, target); err != nil {
				l.report(l.ctx, plan.Address, plan.Source, err)
			}
		}
		if len(keys) > 0 {
			l.Add(l.ctx, plan, keys, target)
		}
	})
}

// ---------- Scelte in sospeso ----------

const holdFor = 6 * time.Hour

// Hold conserva una scelta da fare e ne restituisce l'id.
func (l *Links) Hold(plan Plan, target Target) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	for id, h := range l.held {
		if time.Since(h.at) > holdFor {
			delete(l.held, id)
		}
	}
	id := rand.Text()[:16]
	l.held[id] = held{plan, target, time.Now()}
	return id
}

// Take restituisce e toglie una scelta di quella chat.
func (l *Links) Take(id string, chatID int64) (Plan, Target, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	h, ok := l.held[id]
	if !ok || h.target.ChatID != chatID || time.Since(h.at) > holdFor {
		return Plan{}, Target{}, ErrExpired
	}
	delete(l.held, id)
	return h.plan, h.target, nil
}

// ---------- Serie seguite ----------

const (
	checkEvery = 6 * time.Hour
	tick       = 10 * time.Minute
)

// Follow segue una serie: scarica gli episodi che usciranno, non quelli già usciti.
func (l *Links) Follow(ctx context.Context, plan Plan, target Target) error {
	if plan.Movie {
		return ErrMovie
	}
	return l.store.AddFollow(ctx, store.Follow{ID: plan.ID, Address: plan.Address, Source: plan.Source, Name: plan.Name,
		ChatID: target.ChatID, Dir: target.Dir, Multipart: target.Multipart, Seen: plan.Keys()})
}

// Run controlla le serie seguite finché il contesto non finisce.
func (l *Links) Run() {
	ticker := time.NewTicker(tick)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			l.checkDue()
		case <-l.ctx.Done():
			l.group.Wait()
			return
		}
	}
}

func (l *Links) checkDue() {
	follows, err := l.store.Follows(l.ctx)
	if err != nil {
		log.Printf("Serie seguite: %v", err)
		return
	}
	for _, f := range follows {
		if time.Since(f.CheckedAt) >= checkEvery && l.ctx.Err() == nil {
			if err := l.Check(l.ctx, f.ID); err != nil && l.ctx.Err() == nil {
				log.Printf("Serie seguita %s: %v", f.Name, err)
			}
		}
	}
}

// Check cerca gli episodi nuovi di una serie seguita. Gli episodi ancora senza collegamento si
// riprovano al controllo successivo.
func (l *Links) Check(ctx context.Context, id string) error {
	l.check.Lock()
	defer l.check.Unlock()
	f, err := l.store.Follow(ctx, id)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, key := range f.Seen {
		seen[key] = true
	}
	plan, err := l.read(ctx, f.Address)
	var result Result
	if err == nil {
		var fresh []string
		for _, key := range plan.Keys() {
			if !seen[key] {
				fresh = append(fresh, key)
			}
		}
		// Il nome resta quello con cui la serie è stata seguita: la cartella non deve cambiare.
		plan.Name = f.Name
		if len(fresh) > 0 {
			result, err = l.add(ctx, plan, fresh, Target{ChatID: f.ChatID, Dir: f.Dir, Multipart: f.Multipart})
		}
	}
	if ctx.Err() != nil {
		// Gli episodi già messi in coda risulteranno presenti al prossimo controllo.
		return ctx.Err()
	}
	f.Seen, f.Error = append(f.Seen, result.Handled...), ""
	if err != nil {
		f.Error = err.Error()
	}
	if saved := l.store.SaveCheck(ctx, f); saved != nil {
		return saved
	}
	if result.Queued > 0 {
		l.followed(f, result)
	}
	return err
}

var selector = regexp.MustCompile(`(?i)^(?:tutt[oie]|S(\d{1,4})(?:-S?(\d{1,4}))?|(?:S(\d{1,4}))?E(\d{1,5})(?:-E?(\d{1,5}))?)$`)

// Select interpreta nel testo scelte come «S02», «S01-S03», «S02E03-E07», «E5» o «tutto».
// Restituisce false se non ce ne sono.
func Select(plan Plan, text string) ([]string, bool) {
	chosen, any := map[string]bool{}, false
	for _, word := range strings.FieldsFunc(text, func(r rune) bool { return strings.ContainsRune(" \t\r\n,;", r) }) {
		match := selector.FindStringSubmatch(word)
		if match == nil {
			continue
		}
		any = true
		season := match[1] + match[3]
		fromSeason, toSeason := span(season, match[2])
		fromEpisode, toEpisode := span(match[4], match[5])
		for _, e := range plan.Episodes {
			number, err := strconv.ParseFloat(e.Number, 64)
			inSeason := season == "" || float64(e.Season) >= fromSeason && float64(e.Season) <= toSeason
			inEpisode := match[4] == "" || err == nil && number >= fromEpisode && number <= toEpisode
			if inSeason && inEpisode {
				chosen[e.Key] = true
			}
		}
	}
	var keys []string
	for _, key := range plan.Keys() {
		if chosen[key] {
			keys = append(keys, key)
		}
	}
	return keys, any
}

func span(first, last string) (from, to float64) {
	from, _ = strconv.ParseFloat(first, 64)
	if last == "" {
		return from, from
	}
	to, _ = strconv.ParseFloat(last, 64)
	return from, to
}

// Package queue esegue i download in coda. Lo stato è nel database: dopo un riavvio si riprende.
package queue

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/lucabravi/telegram-downloader/internal/fetch"
	"github.com/lucabravi/telegram-downloader/internal/folders"
	"github.com/lucabravi/telegram-downloader/internal/store"
)

const partSuffix = ".part"

// spaceMargin è lo spazio che deve restare mentre si scarica un file di dimensione ignota.
const spaceMargin = 1 << 30

// Errori di Add, Stop e Retry.
var (
	ErrExists     = errors.New("esiste già un file con lo stesso nome")
	ErrQueued     = errors.New("è già in coda")
	ErrNotFound   = errors.New("download non trovato")
	ErrNotActive  = errors.New("il download non è in corso né in coda")
	ErrNotEnded   = errors.New("si può ripetere solo un download fallito o fermato")
	ErrNotAuto    = errors.New("si può rinominare solo una cartella creata dal bot")
	ErrBusy       = errors.New("nella cartella c'è un download in corso")
	ErrName       = errors.New("il nome della cartella non è valido")
	ErrTaken      = errors.New("esiste già una cartella con quel nome")
	ErrSpace      = errors.New("spazio su disco insufficiente")
	ErrNotStopped = errors.New("il download non è fermato o fallito")
)

// Attempt è un tentativo di scaricare il file. Può essere ripetuto.
type Attempt func(ctx context.Context, progress *fetch.Progress) error

// Source scarica i file di una sorgente.
type Source struct {
	// Prepare restituisce il tentativo che scrive il file in part.
	Prepare func(d store.Download, part string) Attempt
	// Attempts è il numero massimo di tentativi, 0 per non smettere mai.
	Attempts  int
	Retryable func(error) bool
	// Resumable indica che il tentativo continua da quello che trova in part, anche dopo un riavvio.
	Resumable bool
}

// Kind distingue gli eventi.
type Kind int

const (
	Waiting  Kind = iota // messo in coda
	Started              // iniziato
	Finished             // concluso, nello stato indicato dal download
)

// Event segnala un cambiamento.
type Event struct {
	Kind     Kind
	Download store.Download
}

// Item è un download in corso o in coda, per mostrarlo.
type Item struct {
	store.Download
	Received int64
	Total    int64
	Percent  float64
	Speed    int64
	Average  int64
	Attempts int
	RetryAt  time.Time // zero se non sta aspettando di riprovare
	LastErr  string
}

type job struct {
	download store.Download
	progress fetch.Progress
	cancel   context.CancelFunc
	stopped  bool
	failure  error // motivo per cui la coda lo ha interrotto
	reserved bool  // il suo spazio è già stato assegnato
	present  int64 // byte che erano già sul disco

	previous int64
	base     int64 // byte già presenti quando è iniziato il tentativo
	since    time.Time
	speed    float64
	attempts int
	retryAt  time.Time
	lastErr  string
}

// Queue è la coda.
type Queue struct {
	store   *store.Store
	root    folders.Root
	sources map[store.Source]Source
	workers int
	notify  func(Event)
	delay   time.Duration
	// available è lo spazio libero sul disco.
	available func() (int64, error)

	mu      sync.Mutex
	ctx     context.Context
	waiting []store.Download
	running map[int64]*job
	group   sync.WaitGroup
}

// New crea la coda; notify viene chiamata a ogni cambiamento e non deve bloccare.
func New(data *store.Store, root folders.Root, sources map[store.Source]Source, workers int, notify func(Event)) *Queue {
	available := func() (int64, error) {
		usage, err := root.Usage()
		return usage.Free, err
	}
	return &Queue{store: data, root: root, sources: sources, workers: max(1, workers), notify: notify, delay: 5 * time.Second, available: available, running: map[int64]*job{}}
}

// Run riprende i download salvati e lavora finché il contesto non finisce. I download interrotti
// così riprendono al prossimo avvio.
func (q *Queue) Run(ctx context.Context) error {
	q.mu.Lock()
	saved, err := q.store.Resume(ctx)
	if err != nil {
		q.mu.Unlock()
		return err
	}
	// Quelli aggiunti prima di Run sono anche tra i salvati.
	q.waiting, q.ctx = saved, ctx
	q.fill()
	q.mu.Unlock()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			q.measure()
			q.watchSpace()
		case <-ctx.Done():
			q.group.Wait()
			return nil
		}
	}
}

// Add mette in coda un download.
func (q *Queue) Add(ctx context.Context, d store.Download) (store.Download, error) {
	if _, ok := q.sources[d.Source]; !ok {
		return d, fmt.Errorf("sorgente %q sconosciuta", d.Source)
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if err := q.free(d.Path); err != nil {
		return d, err
	}
	if err := q.store.Add(ctx, &d); err != nil {
		return d, err
	}
	q.waiting = append(q.waiting, d)
	q.fill()
	return d, nil
}

// Retry rimette in coda un download fallito o fermato.
func (q *Queue) Retry(ctx context.Context, id int64) error {
	q.mu.Lock()
	d, err := q.store.Get(ctx, id)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		err = ErrNotFound
	case err == nil && d.State != store.Failed && d.State != store.Stopped:
		err = ErrNotEnded
	case err == nil:
		err = q.free(d.Path)
	}
	if err == nil {
		d.State, d.Error, d.AddedAt, d.StartedAt, d.FinishedAt = store.Queued, "", time.Now(), time.Time{}, time.Time{}
		err = q.store.Save(ctx, d)
	}
	if err != nil {
		q.mu.Unlock()
		return err
	}
	q.waiting = append(q.waiting, d)
	q.notify(Event{Kind: Waiting, Download: d})
	q.fill()
	q.mu.Unlock()
	return nil
}

// Delete toglie dalla cronologia un download fermato o fallito, con il suo file parziale.
func (q *Queue) Delete(ctx context.Context, id int64) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	d, err := q.store.Get(ctx, id)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return ErrNotFound
	case err != nil:
		return err
	case d.State != store.Stopped && d.State != store.Failed:
		return ErrNotStopped
	}
	if final, err := q.root.Abs(d.Path); err == nil && q.sources[d.Source].Resumable && os.Remove(q.partOf(d, final)) == nil {
		q.removeFolders(d)
	}
	return q.store.Delete(ctx, id)
}

// Stop ferma un download in corso o lo toglie dalla coda.
func (q *Queue) Stop(ctx context.Context, id int64) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if job, ok := q.running[id]; ok {
		job.stopped = true
		job.cancel()
		return nil
	}
	index := slices.IndexFunc(q.waiting, func(d store.Download) bool { return d.ID == id })
	if index < 0 {
		return ErrNotActive
	}
	d := q.waiting[index]
	d.State, d.FinishedAt = store.Stopped, time.Now()
	if err := q.store.Save(ctx, d); err != nil {
		return err
	}
	q.waiting = slices.Delete(q.waiting, index, index+1)
	// Un download interrotto da un riavvio può avere già un file parziale.
	if final, err := q.root.Abs(d.Path); err == nil && q.sources[d.Source].Resumable {
		if err := os.Remove(q.partOf(d, final)); err == nil {
			q.removeFolders(d)
		}
	}
	q.notify(Event{Kind: Finished, Download: d})
	return nil
}

// Snapshot restituisce i download in corso, dal primo iniziato, e quelli in coda.
func (q *Queue) Snapshot() (active, waiting []Item) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, job := range q.running {
		item := Item{Download: job.download, Speed: int64(job.speed), Attempts: job.attempts, RetryAt: job.retryAt, LastErr: job.lastErr}
		item.Received, item.Total, item.Percent = job.progress.Read()
		if item.Total == 0 {
			item.Total = job.download.Size
		}
		if seconds := time.Since(job.since).Seconds(); seconds >= 1 && job.retryAt.IsZero() {
			item.Average = int64(float64(max(0, item.Received-job.base)) / seconds)
		}
		active = append(active, item)
	}
	slices.SortFunc(active, func(a, b Item) int {
		if order := a.StartedAt.Compare(b.StartedAt); order != 0 {
			return order
		}
		return int(a.ID - b.ID)
	})
	for _, d := range q.waiting {
		waiting = append(waiting, Item{Download: d, Total: d.Size})
	}
	return active, waiting
}

// Pending conta i download in corso o in coda di una chat.
func (q *Queue) Pending(chatID int64) (count int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, job := range q.running {
		if job.download.ChatID == chatID {
			count++
		}
	}
	for _, d := range q.waiting {
		if d.ChatID == chatID {
			count++
		}
	}
	return count
}

// free verifica che nessuno usi già il percorso.
func (q *Queue) free(path string) error {
	if q.root.Exists(path) {
		return ErrExists
	}
	if slices.ContainsFunc(q.waiting, func(d store.Download) bool { return d.Path == path }) {
		return ErrQueued
	}
	for _, job := range q.running {
		if job.download.Path == path {
			return ErrQueued
		}
	}
	return nil
}

// fill avvia i download finché ci sono posti liberi. Va chiamata con mu preso.
func (q *Queue) fill() {
	for q.ctx != nil && q.ctx.Err() == nil && len(q.waiting) > 0 && len(q.running) < q.workers {
		d := q.waiting[0]
		q.waiting = q.waiting[1:]
		ctx, cancel := context.WithCancel(q.ctx)
		d.State, d.StartedAt = store.Running, time.Now()
		j := &job{download: d, cancel: cancel, since: time.Now()}
		q.running[d.ID] = j
		if err := q.store.Save(ctx, d); err != nil {
			log.Printf("Stato di %s non salvato: %v", d.Path, err)
		}
		q.notify(Event{Kind: Started, Download: d})
		q.group.Go(func() { q.process(ctx, j) })
	}
}

func (q *Queue) process(ctx context.Context, j *job) {
	err := q.download(ctx, j)

	q.mu.Lock()
	defer q.mu.Unlock()
	j.cancel()
	delete(q.running, j.download.ID)
	d := j.download
	switch {
	case err == nil:
		d.State, d.Error = store.Completed, ""
		d.Size, _, _ = j.progress.Read()
	case j.stopped:
		d.State, d.Error = store.Stopped, ""
	case j.failure != nil:
		d.State, d.Error = store.Failed, j.failure.Error()
	case q.ctx.Err() != nil:
		return // resta da riprendere
	default:
		d.State, d.Error = store.Failed, err.Error()
	}
	d.FinishedAt = time.Now()
	log.Printf("Download %d (%s): %s %s", d.ID, d.Path, d.State, d.Error)
	if err := q.store.Save(context.WithoutCancel(q.ctx), d); err != nil {
		log.Printf("Stato di %s non salvato: %v", d.Path, err)
	}
	q.notify(Event{Kind: Finished, Download: d})
	q.fill()
}

func (q *Queue) download(ctx context.Context, j *job) error {
	d := j.download
	final, err := q.root.Abs(d.Path)
	if err != nil {
		return err
	}
	if q.root.Exists(d.Path) {
		return ErrExists
	}
	resumable, part := q.sources[d.Source].Resumable, q.partOf(d, final)
	if err := q.reserve(j, part); err != nil {
		// Un file parziale da riprendere resta: si continua quando c'è posto.
		if !resumable {
			os.Remove(part)
		}
		return err
	}
	if err := os.MkdirAll(filepath.Dir(final), 0o755); err != nil {
		return err
	}
	if !resumable {
		err = os.Remove(part)
	}
	if err == nil || errors.Is(err, fs.ErrNotExist) {
		err = q.attempts(ctx, j, part)
	}
	if err == nil && q.root.Exists(d.Path) {
		err = ErrExists
	}
	if err == nil {
		return os.Rename(part, final)
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	// Allo spegnimento il file parziale resta, per continuare al prossimo avvio.
	if resumable && !j.stopped && (q.ctx.Err() != nil || j.failure != nil) {
		return err
	}
	os.Remove(part)
	q.removeFolders(d)
	return err
}

// partOf è il file in cui si scarica. Chi si può riprendere ha un nome solo suo.
func (q *Queue) partOf(d store.Download, final string) string {
	if q.sources[d.Source].Resumable {
		return fmt.Sprintf("%s.%d%s", final, d.ID, partSuffix)
	}
	return final + partSuffix
}

// reserve verifica che il file stia sul disco insieme a ciò che manca agli altri in corso. Vale
// Se la dimensione non si conosce ancora basta che resti un margine.
func (q *Queue) reserve(j *job, part string) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.sources[j.download.Source].Resumable {
		if info, err := os.Stat(part); err == nil {
			j.present = info.Size()
			// La velocità non conta ciò che c'era già.
			j.base, j.previous = j.present, j.present
		}
	}
	free, err := q.available()
	if err != nil {
		return nil
	}
	needed := j.missing()
	for _, other := range q.running {
		if other.reserved {
			needed += other.missing()
		}
	}
	if needed > free || j.download.Size == 0 && free-needed < spaceMargin {
		return ErrSpace
	}
	j.reserved = true
	return nil
}

// missing è quanto resta da scrivere, per quel che se ne sa.
func (j *job) missing() int64 {
	received, total, _ := j.progress.Read()
	if j.download.Size > 0 {
		total = j.download.Size
	}
	return max(0, total-max(received, j.present))
}

// watchSpace interrompe i download di dimensione ignota all'avvio che non stanno più sul disco.
func (q *Queue) watchSpace() {
	q.mu.Lock()
	unknown := false
	for _, job := range q.running {
		unknown = unknown || job.download.Size == 0
	}
	q.mu.Unlock()
	if !unknown {
		return
	}
	free, err := q.available()
	if err != nil {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	needed := int64(0)
	for _, job := range q.running {
		if job.reserved && job.failure == nil && !job.stopped {
			needed += job.missing()
		}
	}
	for _, id := range slices.Sorted(maps.Keys(q.running)) {
		job := q.running[id]
		if job.download.Size > 0 || !job.reserved || job.failure != nil || job.stopped {
			continue
		}
		_, total, _ := job.progress.Read()
		if needed > free || total == 0 && free-needed < spaceMargin {
			needed -= job.missing()
			job.failure = ErrSpace
			job.cancel()
		}
	}
}

// removeFolders toglie le cartelle create dal bot che un download non riuscito lascia vuote, se
// non servono a un altro in corso. Va chiamata con q.mu.
func (q *Queue) removeFolders(d store.Download) {
	auto, err := q.store.AutoFolders(context.Background())
	if err != nil {
		log.Printf("Cartelle create dal bot non lette: %v", err)
		return
	}
	for dir := path.Dir(d.Path); slices.Contains(auto, dir) && !q.busy(dir, d.ID); dir = path.Dir(dir) {
		absolute, err := q.root.Abs(dir)
		if err != nil || os.Remove(absolute) != nil {
			return
		}
	}
}

// busy indica se nella cartella c'è un download in corso, oltre a except. Va chiamata con q.mu.
func (q *Queue) busy(dir string, except int64) bool {
	for id, job := range q.running {
		if id != except && strings.HasPrefix(job.download.Path, dir+"/") {
			return true
		}
	}
	return false
}

// Rename cambia nome a una cartella creata dal bot e ne restituisce il nuovo percorso. I prossimi
// download della stessa serie useranno quella.
func (q *Queue) Rename(ctx context.Context, dir, name string) (string, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	auto, err := q.store.AutoFolders(ctx)
	if err != nil {
		return "", err
	}
	if !slices.Contains(auto, dir) {
		return "", ErrNotAuto
	}
	if name = folders.Clean(name); name == "" || name == "." || name == ".." {
		return "", ErrName
	}
	to := path.Join(path.Dir(dir), name)
	if to == dir {
		return dir, nil
	}
	if q.busy(dir, 0) {
		return "", ErrBusy
	}
	from, err := q.root.Abs(dir)
	if err != nil {
		return "", err
	}
	target, err := q.root.Abs(to)
	if err != nil {
		return "", err
	}
	before, err := os.Stat(from)
	if errors.Is(err, fs.ErrNotExist) {
		return "", ErrNotFound
	} else if err != nil {
		return "", err
	}
	// Cambiando solo le maiuscole, su alcuni dischi è la stessa cartella.
	if existing, err := os.Stat(target); err == nil && !os.SameFile(before, existing) || slices.Contains(auto, to) {
		return "", ErrTaken
	}
	if err := os.Rename(from, target); err != nil {
		return "", err
	}
	if err := q.store.RenameFolder(ctx, dir, to); err != nil {
		if undo := os.Rename(target, from); undo != nil {
			log.Printf("Cartella %s non ripristinata: %v", dir, undo)
		}
		return "", err
	}
	for i := range q.waiting {
		if rest, ok := strings.CutPrefix(q.waiting[i].Path, dir+"/"); ok {
			q.waiting[i].Path = to + "/" + rest
		}
	}
	return to, nil
}

func (q *Queue) attempts(ctx context.Context, j *job, part string) error {
	source := q.sources[j.download.Source]
	attempt := source.Prepare(j.download, part)
	for count := 1; ; count++ {
		err := attempt(ctx, &j.progress)
		if err == nil {
			return nil
		}
		if ctx.Err() != nil || !source.Retryable(err) || count == source.Attempts {
			return err
		}
		log.Printf("Download %d (%s), tentativo %d: %v", j.download.ID, j.download.Path, count, err)
		q.mu.Lock()
		j.attempts, j.lastErr, j.retryAt, j.speed = count, err.Error(), time.Now().Add(q.delay), 0
		q.mu.Unlock()
		select {
		case <-time.After(q.delay):
		case <-ctx.Done():
			return ctx.Err()
		}
		q.mu.Lock()
		j.retryAt, j.since = time.Time{}, time.Now()
		j.base, _, _ = j.progress.Read()
		j.previous = j.base
		q.mu.Unlock()
	}
}

// measure aggiorna ogni secondo la velocità, smussata sugli ultimi secondi.
func (q *Queue) measure() {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, job := range q.running {
		received, _, _ := job.progress.Read()
		delta := float64(max(0, received-job.previous))
		if job.previous == 0 && job.speed == 0 {
			job.speed = delta
		} else {
			job.speed += (delta - job.speed) * 0.35
		}
		job.previous = received
	}
}

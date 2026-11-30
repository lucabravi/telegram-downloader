package fetch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lucabravi/telegram-downloader/internal/source"
)

const (
	minMultipart = 32 << 20
	partTarget   = 64 << 20
	maxParts     = 4
)

// idleTimeout è il tempo massimo senza ricevere nulla.
var idleTimeout = 30 * time.Second

// StatusError è una risposta HTTP diversa da quella attesa.
type StatusError struct {
	Code   int
	Status string
}

func (e StatusError) Error() string { return "il server ha risposto " + e.Status }

// Retryable indica se l'errore può risolversi riprovando.
func Retryable(err error) bool {
	var status StatusError
	if errors.As(err, &status) {
		return status.Code >= 500 || status.Code == 408 || status.Code == 425 || status.Code == 429
	}
	var disk *fs.PathError
	return !errors.As(err, &disk) && !errors.Is(err, context.Canceled)
}

// Expired indica una risposta tipica di un indirizzo scaduto.
func Expired(err error) bool {
	var status StatusError
	return errors.As(err, &status) && (status.Code == 401 || status.Code == 403 || status.Code == 410)
}

type segment struct{ next, end int64 } // end escluso

// Direct è un download da un collegamento diretto. Run si può ripetere: riprende da dove era
// arrivato se il server conferma che il file è lo stesso.
type Direct struct {
	Path string

	client    http.Client
	total     int64
	validator string
	segments  []segment
	stale     atomic.Bool
}

// Run scarica address in Path.
func (d *Direct) Run(ctx context.Context, address string, multipart bool, progress *Progress) error {
	response, cancel, err := d.get(ctx, address, "bytes=0-")
	if err != nil {
		return err
	}
	defer func() { cancel(); response.Body.Close() }()
	if response.StatusCode == http.StatusOK {
		return d.stream(response, progress)
	}
	total, err := rangeTotal(response.Header.Get("Content-Range"))
	if err != nil {
		return err
	}
	validator := response.Header.Get("ETag")
	if validator == "" || strings.HasPrefix(validator, "W/") {
		validator = response.Header.Get("Last-Modified")
	}
	if d.stale.Swap(false) || len(d.segments) == 0 || validator == "" || validator != d.validator || total != d.total {
		d.total, d.validator, d.segments = total, validator, split(total, multipart)
	}
	progress.SetTotal(total)
	progress.SetReceived(total - d.missing())

	file, err := os.OpenFile(d.Path, os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer file.Close()
	if err := file.Truncate(total); err != nil {
		return err
	}
	if len(d.segments) == 1 && d.segments[0].next == 0 {
		// La prima risposta va già bene così.
		err = d.copy(response.Body, file, &d.segments[0], progress)
	} else {
		cancel()
		err = d.fill(ctx, address, file, progress)
	}
	if err == nil {
		err = file.Close()
	}
	return err
}

// stream serve quando il server non accetta richieste parziali: si riparte sempre da capo.
func (d *Direct) stream(response *http.Response, progress *Progress) error {
	d.segments = nil
	progress.Reset()
	progress.SetTotal(max(0, response.ContentLength))
	file, err := os.Create(d.Path)
	if err != nil {
		return err
	}
	defer file.Close()
	written, err := io.Copy(file, counted{response.Body, progress})
	if err != nil {
		return err
	}
	if response.ContentLength > 0 && written != response.ContentLength {
		return io.ErrUnexpectedEOF
	}
	if written == 0 {
		return errors.New("il server ha inviato un file vuoto")
	}
	return file.Close()
}

// fill scarica le parti mancanti insieme.
func (d *Direct) fill(ctx context.Context, address string, file *os.File, progress *Progress) error {
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	waiting := make(chan *segment, len(d.segments))
	for i := range d.segments {
		if d.segments[i].next < d.segments[i].end {
			waiting <- &d.segments[i]
		}
	}
	workers := len(waiting)
	var active atomic.Int32
	active.Store(int32(workers))
	var group sync.WaitGroup
	for range workers {
		group.Go(func() {
			for {
				select {
				case part := <-waiting:
					err := d.part(ctx, address, file, part, progress)
					if err == nil {
						continue
					}
					// Troppe connessioni: la parte passa a chi è ancora collegato.
					if busy(err) && active.Add(-1) > 0 {
						waiting <- part
						return
					}
					stop(err)
					return
				default:
					return
				}
			}
		})
	}
	group.Wait()
	if err := context.Cause(ctx); err != nil {
		return err
	}
	if d.missing() > 0 {
		return io.ErrUnexpectedEOF
	}
	return nil
}

func (d *Direct) part(ctx context.Context, address string, file *os.File, part *segment, progress *Progress) error {
	response, cancel, err := d.get(ctx, address, fmt.Sprintf("bytes=%d-%d", part.next, part.end-1))
	if err != nil {
		return err
	}
	defer func() { cancel(); response.Body.Close() }()
	if total, err := rangeTotal(response.Header.Get("Content-Range")); response.StatusCode != http.StatusPartialContent || err != nil || total != d.total {
		d.stale.Store(true) // al prossimo tentativo si riparte da capo
		return errors.New("il server non rispetta le richieste parziali")
	}
	return d.copy(response.Body, file, part, progress)
}

func busy(err error) bool {
	var status StatusError
	return errors.As(err, &status) && (status.Code == http.StatusServiceUnavailable || status.Code == http.StatusTooManyRequests)
}

func (d *Direct) copy(body io.Reader, file *os.File, part *segment, progress *Progress) error {
	written, err := io.Copy(io.NewOffsetWriter(file, part.next), counted{io.LimitReader(body, part.end-part.next), progress})
	part.next += written
	if err == nil && part.next < part.end {
		err = io.ErrUnexpectedEOF
	}
	return err
}

func (d *Direct) missing() (bytes int64) {
	for _, part := range d.segments {
		bytes += part.end - part.next
	}
	return bytes
}

// get chiede una parte del file. La richiesta si annulla se per un po' non arriva nulla.
func (d *Direct) get(ctx context.Context, address, byteRange string) (*http.Response, context.CancelFunc, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	timer := time.AfterFunc(idleTimeout, func() { cancel(timeoutError{}) })
	finish := func() { timer.Stop(); cancel(nil) }
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		finish()
		return nil, nil, err
	}
	request.Header.Set("User-Agent", source.UserAgent)
	request.Header.Set("Accept", "*/*")
	request.Header.Set("Accept-Encoding", "identity")
	request.Header.Set("Range", byteRange)
	response, err := d.client.Do(request)
	if err != nil {
		if cause := context.Cause(ctx); cause != nil {
			err = cause
		}
		finish()
		return nil, nil, err
	}
	if response.StatusCode != http.StatusOK && response.StatusCode != http.StatusPartialContent {
		response.Body.Close()
		finish()
		return nil, nil, StatusError{response.StatusCode, response.Status}
	}
	response.Body = &watched{response.Body, timer, ctx}
	return response, finish, nil
}

type timeoutError struct{}

func (timeoutError) Error() string   { return "il server non risponde" }
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return true }

var _ net.Error = timeoutError{}

// watched rinvia il timeout a ogni lettura.
type watched struct {
	io.ReadCloser
	timer *time.Timer
	ctx   context.Context
}

func (w *watched) Read(buffer []byte) (int, error) {
	n, err := w.ReadCloser.Read(buffer)
	if n > 0 {
		w.timer.Reset(idleTimeout)
	}
	if err != nil && err != io.EOF {
		if cause := context.Cause(w.ctx); cause != nil {
			err = cause
		}
	}
	return n, err
}

type counted struct {
	io.Reader
	progress *Progress
}

func (c counted) Read(buffer []byte) (int, error) {
	n, err := c.Reader.Read(buffer)
	c.progress.Add(int64(n))
	return n, err
}

func split(total int64, multipart bool) []segment {
	parts := int64(1)
	if multipart && total >= minMultipart {
		parts = min(maxParts, max(2, (total+partTarget-1)/partTarget))
	}
	size := (total + parts - 1) / parts
	segments := make([]segment, 0, parts)
	for start := int64(0); start < total; start += size {
		segments = append(segments, segment{start, min(start+size, total)})
	}
	return segments
}

func rangeTotal(header string) (int64, error) {
	_, text, _ := strings.Cut(header, "/")
	total, err := strconv.ParseInt(text, 10, 64)
	if err != nil || total <= 0 {
		return 0, errors.New("dimensione del file non indicata")
	}
	return total, nil
}

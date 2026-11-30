package fetch

import (
	"bytes"
	"context"
	"errors"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lucabravi/telegram-downloader/internal/source"
)

func content(size int) []byte {
	data := make([]byte, size)
	random := rand.NewChaCha8([32]byte{1})
	random.Read(data)
	return data
}

func check(t *testing.T, path string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("contenuto diverso: %d byte, attesi %d, %v", len(got), len(want), err)
	}
}

// broken interrompe la risposta dopo limit byte.
type broken struct {
	http.ResponseWriter
	limit int
}

func (b *broken) Write(data []byte) (int, error) {
	if len(data) > b.limit {
		b.ResponseWriter.Write(data[:b.limit])
		panic(http.ErrAbortHandler)
	}
	b.limit -= len(data)
	return b.ResponseWriter.Write(data)
}

func TestDirectResumes(t *testing.T) {
	for _, multipart := range []bool{false, true} {
		data := content(minMultipart + 12345)
		var failures, sent atomic.Int64
		failures.Store(2)
		version := `"uno"`
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("ETag", version)
			counter := &countingWriter{w, &sent}
			if failures.Add(-1) >= 0 {
				http.ServeContent(&broken{counter, 5 << 20}, r, "", time.Time{}, bytes.NewReader(data))
				return
			}
			http.ServeContent(counter, r, "", time.Time{}, bytes.NewReader(data))
		}))
		path := filepath.Join(t.TempDir(), "file.part")
		direct, progress := &Direct{Path: path}, &Progress{}
		var err error
		for range 5 {
			if err = direct.Run(t.Context(), server.URL, multipart, progress); err == nil {
				break
			}
			if !Retryable(err) {
				t.Fatal(err)
			}
		}
		if err != nil {
			t.Fatal(err)
		}
		check(t, path, data)
		if received, total, percent := progress.Read(); received != int64(len(data)) || total != received || percent != 100 {
			t.Fatal(received, total, percent)
		}
		// Il file cambia: non si riprende, si riparte da capo.
		data, version = content(minMultipart + 12345)[1:], `"due"`
		failures.Store(0)
		direct.segments[0].next = 3
		if err := direct.Run(t.Context(), server.URL, multipart, progress); err != nil {
			t.Fatal(err)
		}
		check(t, path, data)
		server.Close()
	}
}

func TestDirectFewConnections(t *testing.T) {
	data := content(5 * minMultipart)
	var open, refused atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer open.Add(-1)
		if open.Add(1) > 2 {
			refused.Add(1)
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		time.Sleep(20 * time.Millisecond)
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "file.part")
	var err error
	for range 5 {
		if err = (&Direct{Path: path}).Run(t.Context(), server.URL, true, &Progress{}); err == nil {
			break
		}
	}
	if err != nil {
		t.Fatal(err, refused.Load())
	}
	check(t, path, data)
}

type countingWriter struct {
	http.ResponseWriter
	sent *atomic.Int64
}

func (c *countingWriter) Write(data []byte) (int, error) {
	n, err := c.ResponseWriter.Write(data)
	c.sent.Add(int64(n))
	return n, err
}

func TestDirectWithoutRanges(t *testing.T) {
	data := content(1 << 20)
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Content-Length", "1048576")
			w.Write(data[:1000])
			return
		}
		w.Write(data)
	}))
	defer server.Close()
	direct, progress := &Direct{Path: filepath.Join(t.TempDir(), "f")}, &Progress{}
	if err := direct.Run(t.Context(), server.URL, true, progress); err == nil || !Retryable(err) {
		t.Fatal(err)
	}
	if err := direct.Run(t.Context(), server.URL, true, progress); err != nil {
		t.Fatal(err)
	}
	check(t, direct.Path, data)
}

func TestErrors(t *testing.T) {
	idleTimeout = 100 * time.Millisecond
	defer func() { idleTimeout = 30 * time.Second }()
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/403":
			w.WriteHeader(403)
		case "/404":
			w.WriteHeader(404)
		case "/503":
			w.WriteHeader(503)
		default:
			w.Header().Set("Content-Length", "100")
			w.Write([]byte("x"))
			w.(http.Flusher).Flush()
			<-release
		}
	}))
	defer server.Close()
	defer close(release)
	run := func(ctx context.Context, path string) error {
		return (&Direct{Path: filepath.Join(t.TempDir(), "f")}).Run(ctx, server.URL+path, true, &Progress{})
	}
	for path, want := range map[string][2]bool{"/403": {false, true}, "/404": {false, false}, "/503": {true, false}, "/fermo": {true, false}} {
		err := run(t.Context(), path)
		if err == nil || Retryable(err) != want[0] || Expired(err) != want[1] {
			t.Errorf("%s: %v", path, err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	if err := run(ctx, "/fermo"); !errors.Is(err, context.DeadlineExceeded) {
		t.Error(err)
	}
	if err := (&Direct{Path: "/non/esiste"}).Run(t.Context(), server.URL+"/404", true, &Progress{}); Retryable(err) {
		t.Error(err)
	}
}

func TestHLS(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "ffmpeg")
	body := "#!/bin/sh\nfor o; do :; done\necho '  Duration: 00:00:10.00, start' >&2\nsleep 0.1\necho out_time_us=5000000\necho total_size=4\n"
	if err := os.WriteFile(script, []byte(body+"[ -n \"$FAIL\" ] && { echo 'boom '\"$*\" >&2; exit 1; }\nprintf 1234 > \"$o\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	FFmpeg = script
	defer func() { FFmpeg = "ffmpeg" }()
	output, progress := filepath.Join(dir, "out"), &Progress{}
	stream := source.Stream{PlaylistURL: "https://x/playlist?token=segreto", Referer: "https://x"}
	if err := HLS(t.Context(), stream, output, progress); err != nil {
		t.Fatal(err)
	}
	check(t, output, []byte("1234"))
	t.Setenv("FAIL", "1")
	err := HLS(t.Context(), stream, output, progress)
	if err == nil || !bytes.Contains([]byte(err.Error()), []byte("boom")) || bytes.Contains([]byte(err.Error()), []byte("segreto")) {
		t.Fatal(err)
	}
	if _, _, percent := progress.Read(); percent != 50 {
		t.Fatal(percent)
	}
	if err := os.WriteFile(script, []byte("#!/bin/sh\nexec sleep 20\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if err := HLS(ctx, stream, output, progress); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
}

package tgram

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/gotd/td/telegram/downloader"
	"github.com/gotd/td/tg"

	"github.com/lucabravi/telegram-downloader/internal/fetch"
)

// files risponde alle richieste di Telegram; dall'offset limit in poi fallisce.
type files struct {
	downloader.Client
	data  []byte
	limit int64

	mu    sync.Mutex
	asked []int64
}

func (f *files) UploadGetFile(_ context.Context, r *tg.UploadGetFileRequest) (tg.UploadFileClass, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, r.Offset)
	if r.Offset >= f.limit {
		return nil, errors.New("interrotto")
	}
	end := min(int64(len(f.data)), r.Offset+int64(r.Limit))
	return &tg.UploadFile{Type: &tg.StorageFileUnknown{}, Bytes: f.data[min(r.Offset, end):end]}, nil
}

func TestSaveResumes(t *testing.T) {
	defer func(previous int64) { segment = previous }(segment)
	segment = 1 << 20
	data := make([]byte, 3<<20+777)
	for i := range data {
		data[i] = byte(i / 1000)
	}
	size := int64(len(data))
	part := filepath.Join(t.TempDir(), "file.part")
	run := func(server *files, expected int64) (*fetch.Progress, error) {
		progress := &fetch.Progress{}
		return progress, save(t.Context(), part, size, expected, progress, func() *downloader.Builder {
			return downloader.NewDownloader().Download(server, &tg.InputDocumentFileLocation{})
		})
	}
	if _, err := run(&files{data: data, limit: 2<<20 + 1}, size); err == nil {
		t.Fatal("atteso un errore")
	}
	server := &files{data: data, limit: size}
	progress, err := run(server, size)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(part); !bytes.Equal(got, data) {
		t.Fatalf("contenuto diverso: %d byte", len(got))
	}
	if received, total, _ := progress.Read(); received != size || total != size {
		t.Fatal(received, total)
	}
	if first := slices.Min(server.asked); first < 1<<20 {
		t.Fatal("ripartito troppo indietro:", first)
	}
	// Se il file è cambiato si ricomincia.
	server = &files{data: data, limit: size}
	if _, err := run(server, size+1); err != nil || slices.Min(server.asked) != 0 {
		t.Fatal(err, server.asked)
	}
}

func TestResumeAt(t *testing.T) {
	defer func(previous int64) { segment = previous }(segment)
	segment = 10
	for size, want := range map[int64]int64{0: 0, 1: 0, 10: 0, 11: 10, 20: 10, 25: 20, 30: 20, 31: 0} {
		if got := resumeAt(size, 30); got != want {
			t.Errorf("%d: %d", size, got)
		}
	}
}

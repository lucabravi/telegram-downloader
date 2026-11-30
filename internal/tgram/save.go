package tgram

import (
	"context"
	"fmt"
	"os"

	"github.com/gotd/td/telegram/downloader"

	"github.com/lucabravi/telegram-downloader/internal/fetch"
)

// segment è la porzione che si completa prima di passare alla successiva. È un multiplo della
// dimensione delle richieste a Telegram.
var segment int64 = 64 << 20

// resumeAt dice da dove continuare un file parziale lungo size. Le parti di un segmento arrivano
// in ordine sparso, ma un segmento inizia solo quando quelli prima sono completi: l'ultimo toccato
// si rifà, quelli prima sono buoni.
func resumeAt(size, total int64) int64 {
	if size <= 0 || size > total {
		return 0
	}
	return (size - 1) / segment * segment
}

// save scarica in part un file di total byte, continuando da quello che c'è se il file è ancora
// grande quanto previsto quando è stato messo in coda.
func save(ctx context.Context, part string, total, expected int64, progress *fetch.Progress, build func() *downloader.Builder) error {
	file, err := os.OpenFile(part, os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	from := resumeAt(info.Size(), total)
	if total != expected {
		from = 0
	}
	if err := file.Truncate(from); err != nil {
		return err
	}
	progress.Reset()
	progress.SetTotal(total)
	progress.SetReceived(from)
	for from < total {
		end := min(from+segment, total)
		_, err := build().WithThreads(4).WithOffset(from).WithSize(end).
			WithProgress(func(done, _ int64) { progress.SetReceived(done) }).
			Parallel(ctx, file)
		if err != nil {
			return err
		}
		if info, err = file.Stat(); err != nil {
			return err
		}
		if info.Size() != end {
			return fmt.Errorf("ricevuti %d byte su %d", info.Size(), total)
		}
		// Sul disco prima di iniziare il prossimo: dopo un blocco si riparte da qui.
		if err := file.Sync(); err != nil {
			return err
		}
		from = end
	}
	progress.SetReceived(total)
	return file.Close()
}

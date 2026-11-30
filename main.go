// Telegram downloader: bot che scarica sul server file di Telegram e serie, con pagina di controllo.
package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	rhapsoui "github.com/lucabravi/rhapso-ui"

	"github.com/lucabravi/telegram-downloader/internal/bot"
	"github.com/lucabravi/telegram-downloader/internal/fetch"
	"github.com/lucabravi/telegram-downloader/internal/folders"
	"github.com/lucabravi/telegram-downloader/internal/links"
	"github.com/lucabravi/telegram-downloader/internal/queue"
	"github.com/lucabravi/telegram-downloader/internal/source"
	"github.com/lucabravi/telegram-downloader/internal/store"
	"github.com/lucabravi/telegram-downloader/internal/tgram"
	"github.com/lucabravi/telegram-downloader/internal/web"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func env(name, fallback string) string { return cmp.Or(os.Getenv(name), fallback) }

func number(name, fallback string) (int, error) {
	value, err := strconv.Atoi(env(name, fallback))
	if err != nil {
		return 0, fmt.Errorf("%s deve essere un numero", name)
	}
	return value, nil
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	for _, name := range []string{"TELEGRAM_API_ID", "TELEGRAM_API_HASH", "BOT_TOKEN"} {
		if os.Getenv(name) == "" {
			return fmt.Errorf("manca la variabile %s", name)
		}
	}
	appID, err := number("TELEGRAM_API_ID", "")
	if err != nil {
		return err
	}
	workers, err := number("DOWNLOAD_WORKERS", "3")
	if err != nil {
		return err
	}
	fetch.FFmpeg = env("FFMPEG_PATH", "ffmpeg")
	root, err := folders.New(env("DOWNLOAD_FOLDER", "/data"))
	if err != nil {
		return err
	}
	database := env("DATABASE_PATH", "/db/database_file.db")
	data, err := store.Open(database)
	if err != nil {
		return err
	}
	defer data.Close()

	chats := bot.New(data, root, strings.Fields(os.Getenv("ADMINS")), truthy(os.Getenv("ALLOW_ROOT_FOLDER")))
	client := tgram.New(tgram.Config{AppID: appID, AppHash: os.Getenv("TELEGRAM_API_HASH"), Token: os.Getenv("BOT_TOKEN"), Dir: filepath.Dir(database)}, chats)
	downloads := queue.New(data, root, map[store.Source]queue.Source{
		store.Telegram:           client.Source(),
		store.AnimeUnity:         {Prepare: prepareAnimeUnity, Retryable: retryableAnimeUnity},
		store.StreamingCommunity: {Prepare: prepareStreamingCommunity, Attempts: 3, Retryable: func(error) bool { return true }},
	}, workers, chats.Notify)
	// Il primo errore ferma tutto.
	work, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	titles := links.New(work, data, root, downloads, chats.Followed)
	handler, err := web.NewHandler(web.Options{
		Store: data, Root: root, Queue: downloads, Links: titles, Online: client.Online, Workers: workers,
		Manga: rhapsoui.NewMangaSettings(os.Getenv("MANGA_API_URL")),
		Apps:  rhapsoui.LoadApps(os.Getenv("SUITE_APPS")),
	})
	if err != nil {
		return err
	}
	server := &http.Server{Addr: ":" + env("WEB_PORT", "8080"), Handler: handler, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}

	chats.Attach(work, client, downloads, titles)
	var group sync.WaitGroup
	group.Go(func() {
		if err := downloads.Run(work); err != nil {
			cancel(err)
		}
	})
	group.Go(chats.Run)
	group.Go(titles.Run)
	group.Go(func() { client.Run(work) })
	group.Go(func() {
		if err := server.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
			cancel(err)
		}
	})
	log.Printf("In ascolto su %s, fino a %d download insieme", server.Addr, workers)
	<-work.Done()
	shutdown, done := context.WithTimeout(context.Background(), 5*time.Second)
	defer done()
	server.Shutdown(shutdown)
	group.Wait()
	if err := context.Cause(work); !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}

func truthy(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "true", "t", "yes", "y", "on":
		return true
	}
	return false
}

// urlMargin è l'anticipo con cui si rinnova un indirizzo che sta per scadere.
const urlMargin = time.Minute

// prepareAnimeUnity scarica da un collegamento diretto, rinnovandolo quando scade.
func prepareAnimeUnity(d store.Download, part string) queue.Attempt {
	direct := &fetch.Direct{Path: part}
	address, stale := d.Payload.URL, false
	return func(ctx context.Context, progress *fetch.Progress) error {
		if stale || source.ExpiresBefore(address, time.Now().Add(urlMargin)) {
			fresh, err := source.RefreshAnimeUnity(ctx, d.Payload.PageURL, d.Payload.EpisodeID)
			if err == nil {
				address = fresh
			} else if ctx.Err() != nil {
				return ctx.Err()
			} else {
				log.Printf("Download %d: indirizzo non rinnovato: %v", d.ID, err)
			}
		}
		err := direct.Run(ctx, address, d.Payload.Multipart, progress)
		stale = err != nil
		return err
	}
}

func retryableAnimeUnity(err error) bool { return fetch.Retryable(err) || fetch.Expired(err) }

// prepareStreamingCommunity chiede un flusso nuovo a ogni tentativo.
func prepareStreamingCommunity(d store.Download, part string) queue.Attempt {
	return func(ctx context.Context, progress *fetch.Progress) error {
		stream, err := source.StreamingCommunityStream(ctx, d.Payload.PageURL, d.Payload.TitleID, d.Payload.EpisodeID)
		if err != nil {
			return err
		}
		return fetch.HLS(ctx, stream, part, progress)
	}
}

package fetch

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/lucabravi/telegram-downloader/internal/source"
)

// FFmpeg è il programma usato per i flussi HLS.
var FFmpeg = "ffmpeg"

var (
	duration   = regexp.MustCompile(`Duration: (\d+):(\d\d):(\d\d)`)
	secret     = regexp.MustCompile(`(token|expires)=[^&\s'"]+`)
	outputDone = regexp.MustCompile(`^out_time_us=(\d+)`)
)

// HLS salva in output (MP4) un flusso con il suo audio predefinito.
func HLS(ctx context.Context, stream source.Stream, output string, progress *Progress) error {
	progress.Reset()
	arguments := []string{"-hide_banner", "-nostdin", "-y", "-loglevel", "info", "-nostats", "-progress", "pipe:1"}
	network := []string{"-user_agent", source.UserAgent, "-referer", stream.Referer, "-rw_timeout", "30000000", "-i"}
	arguments = append(append(arguments, network...), stream.PlaylistURL)
	audio, inputs := "0:a:0?", 1
	if stream.AudioURL != "" {
		arguments = append(append(arguments, network...), stream.AudioURL)
		audio, inputs = "1:a:0", 2
	}
	subtitles := []string{}
	if stream.Subtitles != "" {
		file, err := os.CreateTemp("", "sottotitoli-*.vtt")
		if err != nil {
			return err
		}
		defer os.Remove(file.Name())
		_, err = file.WriteString(stream.Subtitles)
		if err = errors.Join(err, file.Close()); err != nil {
			return err
		}
		arguments = append(arguments, "-f", "webvtt", "-i", file.Name())
		subtitles = []string{"-map", fmt.Sprintf("%d:s:0", inputs), "-c:s", "mov_text", "-metadata:s:s:0", "language=ita"}
		if stream.Language != "ita" {
			subtitles = append(subtitles, "-disposition:s:0", "default")
		}
	}
	arguments = append(arguments, "-map", "0:v:0", "-map", audio, "-c:v", "copy", "-c:a", "aac", "-b:a", "192k")
	arguments = append(arguments, subtitles...)
	if stream.Language != "" {
		arguments = append(arguments, "-metadata:s:a:0", "language="+stream.Language)
	}
	command := exec.CommandContext(ctx, FFmpeg, append(arguments, "-movflags", "+faststart", "-f", "mp4", output)...)
	command.Cancel = func() error { return command.Process.Signal(syscall.SIGTERM) }
	command.WaitDelay = 5 * time.Second
	stdout, err := command.StdoutPipe()
	if err != nil {
		return err
	}
	stderr, err := command.StderrPipe()
	if err != nil {
		return err
	}
	if err := command.Start(); err != nil {
		return fmt.Errorf("ffmpeg non disponibile: %w", err)
	}
	var (
		group  sync.WaitGroup
		mu     sync.Mutex
		length float64
		last   []string
	)
	group.Go(func() {
		eachLine(stderr, func(line string) {
			mu.Lock()
			defer mu.Unlock()
			if match := duration.FindStringSubmatch(line); match != nil && length == 0 {
				hours, _ := strconv.Atoi(match[1])
				minutes, _ := strconv.Atoi(match[2])
				seconds, _ := strconv.Atoi(match[3])
				length = float64(hours*3600 + minutes*60 + seconds)
			}
			// L'indirizzo contiene il token del flusso: non va mostrato.
			line = strings.ReplaceAll(line, stream.PlaylistURL, "(flusso)")
			line = secret.ReplaceAllString(line, "$1=…")
			if last = append(last, line); len(last) > 3 {
				last = last[1:]
			}
		})
	})
	group.Go(func() {
		eachLine(stdout, func(line string) {
			if size, ok := strings.CutPrefix(line, "total_size="); ok {
				if bytes, err := strconv.ParseInt(size, 10, 64); err == nil {
					progress.SetReceived(bytes)
				}
			} else if match := outputDone.FindStringSubmatch(line); match != nil {
				mu.Lock()
				defer mu.Unlock()
				if done, err := strconv.ParseFloat(match[1], 64); err == nil && length > 0 {
					progress.SetFraction(done / 1e6 / length)
				}
			}
		})
	})
	group.Wait()
	err = command.Wait()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return errors.New("ffmpeg: " + strings.Join(slices.DeleteFunc(append(last, err.Error()), func(s string) bool { return s == "" }), "; "))
	}
	info, err := os.Stat(output)
	if err != nil {
		return err
	}
	if info.Size() == 0 {
		return errors.New("ffmpeg ha creato un file vuoto")
	}
	progress.SetReceived(info.Size())
	progress.SetTotal(info.Size())
	return nil
}

func eachLine(reader io.Reader, handle func(string)) {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(nil, 1<<20)
	for scanner.Scan() {
		handle(strings.TrimSpace(scanner.Text()))
	}
	io.Copy(io.Discard, reader)
}

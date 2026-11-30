package bot

import (
	"fmt"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/lucabravi/telegram-downloader/internal/folders"
)

var (
	episodePattern = regexp.MustCompile(`Ep?(\d{1,4})\b`)
	ovaPattern     = regexp.MustCompile(`OVA?(\d{1,4})\b`)
	seasonPattern  = regexp.MustCompile(`S(\d{1,2})(?:\b|E)`)
)

type numbers struct {
	season, episode int // -1 se mancano
	ova             bool
}

func numbersIn(text string) numbers {
	n := numbers{season: -1, episode: -1}
	find := func(pattern *regexp.Regexp) int {
		if match := pattern.FindStringSubmatch(text); match != nil {
			value, _ := strconv.Atoi(match[1])
			return value
		}
		return -1
	}
	n.season, n.episode = find(seasonPattern), find(episodePattern)
	if ova := find(ovaPattern); ova >= 0 {
		n.ova = true
		if n.episode < 0 {
			n.episode = ova
		}
	}
	return n
}

// episodeName ricava SxxEyyy dalla didascalia o dal nome del file; altrimenti lascia il nome.
func episodeName(original, caption string) string {
	extension := path.Ext(original)
	if extension == "" {
		extension = ".mp4"
	}
	format := func(n numbers) string {
		kind := "E"
		if n.ova {
			kind = "OVA"
		}
		return fmt.Sprintf("S%02d%s%03d%s", n.season, kind, n.episode, extension)
	}
	inCaption, inName := numbersIn(caption), numbersIn(original)
	switch {
	case inCaption.season >= 0 && inCaption.episode >= 0:
		return format(inCaption)
	case inName.season >= 0 && inName.episode >= 0:
		return format(inName)
	case inCaption.episode >= 0:
		inCaption.season = 1
		return format(inCaption)
	}
	return original
}

// fileName è il nome con cui salvare un file ricevuto.
func fileName(m Message, auto bool) string {
	name := m.File.Name
	if auto {
		name = episodeName(name, m.Text)
	}
	if name = folders.Clean(name); name == "" || name == "." || name == ".." {
		name = fmt.Sprintf("file-%d", m.ID)
	}
	return name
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

// Bytes scrive una dimensione in forma leggibile.
func Bytes(n int64) string {
	value, unit := float64(n), "B"
	for _, next := range []string{"KiB", "MiB", "GiB", "TiB"} {
		if value < 1024 {
			break
		}
		value, unit = value/1024, next
	}
	if unit == "B" {
		return fmt.Sprintf("%d B", n)
	}
	return fmt.Sprintf("%.2f %s", value, unit)
}

package source

import (
	"context"
	"fmt"
	"log"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

var attribute = regexp.MustCompile(`([A-Z-]+)=("[^"]*"|[^,]*)`)

func attributes(line string) map[string]string {
	found := map[string]string{}
	for _, match := range attribute.FindAllStringSubmatch(line, -1) {
		found[match[1]] = strings.Trim(match[2], `"`)
	}
	return found
}

func italian(track map[string]string) bool {
	language := strings.ToLower(track["LANGUAGE"])
	return language == "ita" || language == "it" || strings.HasPrefix(language, "it-")
}

// tracks sceglie dal flusso il video migliore, l'audio italiano (o quello predefinito) e i
// sottotitoli italiani.
func (s Stream) tracks(ctx context.Context, c client) (Stream, error) {
	master, err := c.text(ctx, s.PlaylistURL, s.Referer)
	if err != nil {
		return s, fmt.Errorf("flusso non raggiungibile: %w", err)
	}
	base, err := url.Parse(s.PlaylistURL)
	if err != nil {
		return s, err
	}
	resolve := func(reference string) string {
		address, err := base.Parse(reference)
		if err != nil {
			return ""
		}
		return address.String()
	}
	var variant, audio, subtitles map[string]string
	var media []map[string]string
	var pending map[string]string
	bestHeight, bestBandwidth := -1, -1
	for line := range strings.Lines(master) {
		line = strings.TrimSpace(line)
		if text, ok := strings.CutPrefix(line, "#EXT-X-MEDIA:"); ok {
			media = append(media, attributes(text))
		} else if text, ok := strings.CutPrefix(line, "#EXT-X-STREAM-INF:"); ok {
			pending = attributes(text)
		} else if line != "" && !strings.HasPrefix(line, "#") && pending != nil {
			_, heightText, _ := strings.Cut(pending["RESOLUTION"], "x")
			height, _ := strconv.Atoi(heightText)
			bandwidth, _ := strconv.Atoi(pending["BANDWIDTH"])
			if height > bestHeight || height == bestHeight && bandwidth > bestBandwidth {
				bestHeight, bestBandwidth, variant = height, bandwidth, pending
				variant["URI"] = line
			}
			pending = nil
		}
	}
	if variant == nil {
		return s, nil // è già una singola traccia
	}
	for _, track := range media {
		switch {
		case track["TYPE"] == "AUDIO" && track["GROUP-ID"] == variant["AUDIO"]:
			if audio == nil || italian(track) && !italian(audio) || !italian(audio) && track["DEFAULT"] == "YES" && audio["DEFAULT"] != "YES" {
				audio = track
			}
		case track["TYPE"] == "SUBTITLES" && track["GROUP-ID"] == variant["SUBTITLES"] && italian(track) && track["FORCED"] != "YES" && subtitles == nil:
			subtitles = track
		}
	}
	s.PlaylistURL = resolve(variant["URI"])
	if audio != nil {
		s.Language = audio["LANGUAGE"]
		if audio["URI"] != "" {
			s.AudioURL = resolve(audio["URI"])
		}
	}
	if subtitles != nil && subtitles["URI"] != "" {
		// Senza sottotitoli il video va scaricato lo stesso.
		if s.Subtitles, err = c.subtitles(ctx, resolve(subtitles["URI"]), s.Referer); err != nil {
			if ctx.Err() != nil {
				return s, ctx.Err()
			}
			log.Printf("StreamingCommunity: sottotitoli non scaricati")
		}
	}
	return s, nil
}

// subtitles unisce in un solo WebVTT le parti di una traccia.
func (c client) subtitles(ctx context.Context, address, referer string) (string, error) {
	playlist, err := c.text(ctx, address, referer)
	if err != nil {
		return "", err
	}
	base, err := url.Parse(address)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	out.WriteString("WEBVTT\n\n")
	for line := range strings.Lines(playlist) {
		if line = strings.TrimSpace(line); line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		part, err := base.Parse(line)
		if err != nil {
			return "", err
		}
		text, err := c.text(ctx, part.String(), referer)
		if err != nil {
			return "", err
		}
		text = strings.ReplaceAll(strings.TrimPrefix(text, "\ufeff"), "\r\n", "\n")
		// L'intestazione finisce alla prima riga vuota.
		if _, cues, ok := strings.Cut(text, "\n\n"); ok && strings.HasPrefix(text, "WEBVTT") {
			out.WriteString(strings.TrimSpace(cues) + "\n\n")
		}
	}
	if !strings.Contains(out.String(), "-->") {
		return "", nil
	}
	return out.String(), nil
}

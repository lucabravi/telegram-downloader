package source

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var (
	streamingURL  = regexp.MustCompile(`(?i)https?://[a-z0-9.-]*streamingcommunity[a-z0-9.-]*/(?:[a-z]{2}/)?(?:titles/\d+(?:-[^\s/?#]+)?|watch/\d+)`)
	streamingPath = regexp.MustCompile(`(?i)^/(?:([a-z]{2})/)?(titles|watch)/(\d+)(?:-([^/]+))?/?$`)
	dataPage      = regexp.MustCompile(`(?is)<div\b[^>]*\bid=["']app["'][^>]*>`)
	dataPageValue = regexp.MustCompile(`(?is)\bdata-page=(?:"([^"]*)"|'([^']*)')`)
	iframeSource  = regexp.MustCompile(`(?is)<iframe\b[^>]*\bsrc\s*=\s*['"]([^'"]+)['"]`)
	embedVideo    = regexp.MustCompile(`(?is)window\.video\s*=\s*\{.*?\bid\s*:\s*['"]?(\d+)`)
	embedParams   = regexp.MustCompile(`(?is)\bparams\s*(?:=|:)\s*\{(.*?)\}`)
	embedToken    = regexp.MustCompile(`(?i)['"]?\btoken['"]?\s*:\s*['"]?([^,'"}\s]+)`)
	embedExpires  = regexp.MustCompile(`(?i)['"]?\bexpires['"]?\s*:\s*['"]?([^,'"}\s]+)`)
	embedPlaylist = regexp.MustCompile(`(?is)window\.masterPlaylist\s*=.*?\burl\s*:\s*['"](https://[^'"]+)['"]`)
)

// StreamingTitle è una serie o un film di StreamingCommunity. Un film ha un solo elemento, senza
// id di episodio.
type StreamingTitle struct {
	Name     string
	Movie    bool
	Year     string
	Episodes []StreamingEpisode
}

// StreamingEpisode è un episodio di StreamingCommunity; il flusso si ricava quando serve.
type StreamingEpisode struct {
	ID      int64
	TitleID int64
	Season  int
	Number  string
	PageURL string
}

// Label è il numero con due cifre, se intero.
func (e StreamingEpisode) Label() string {
	if value, err := strconv.ParseFloat(e.Number, 64); err == nil && value == float64(int64(value)) {
		return fmt.Sprintf("%02d", int64(value))
	}
	return e.Number
}

// Stream è il flusso HLS di un episodio. AudioURL è vuoto se l'audio è insieme al video.
type Stream struct {
	PlaylistURL, Referer string
	AudioURL, Language   string
	Subtitles            string // WebVTT in italiano, se c'è
}

// FindStreamingCommunity cerca nel testo un indirizzo di StreamingCommunity.
func FindStreamingCommunity(text string) string { return streamingURL.FindString(text) }

type streamingPage struct {
	Title struct {
		ID      flexible          `json:"id"`
		Slug    string            `json:"slug"`
		Name    string            `json:"name"`
		Seasons []streamingSeason `json:"seasons"`
		Count   flexible          `json:"seasons_count"`
		Type    string            `json:"type"`
		Release string            `json:"release_date"`
		Soon    bool              `json:"coming_soon"`
	} `json:"title"`
	Loaded *streamingSeason `json:"loadedSeason"`
}

type streamingSeason struct {
	Number       *flexible `json:"number"`
	SeasonNumber *flexible `json:"season_number"`
	Episodes     []struct {
		ID     flexible  `json:"id"`
		Number *flexible `json:"number"`
	} `json:"episodes"`
}

func (s *streamingSeason) number() (int, bool) {
	if s == nil {
		return 0, false
	}
	for _, value := range []*flexible{s.Number, s.SeasonNumber} {
		if value != nil {
			if number, err := strconv.Atoi(string(*value)); err == nil && number >= 0 {
				return number, true
			}
		}
	}
	return 0, false
}

// parseInertia legge i dati che le pagine dei due siti portano con sé.
func parseInertia(page string, props any) error {
	match := dataPageValue.FindStringSubmatch(dataPage.FindString(page))
	if match == nil {
		return errors.New("dati della pagina non trovati")
	}
	parsed := struct {
		Props any `json:"props"`
	}{props}
	if err := json.Unmarshal([]byte(html.UnescapeString(match[1]+match[2])), &parsed); err != nil {
		return fmt.Errorf("dati della pagina non validi: %w", err)
	}
	return nil
}

func fetchStreaming(ctx context.Context, c client, address, referer string) (page streamingPage, err error) {
	text, err := c.text(ctx, address, referer)
	if err != nil {
		return page, err
	}
	return page, parseInertia(text, &page)
}

// StreamingCommunity restituisce un film o una serie con gli episodi di tutte le stagioni.
func StreamingCommunity(ctx context.Context, raw string) (StreamingTitle, error) {
	address, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || !strings.Contains(strings.ToLower(address.Host), "streamingcommunity") {
		return StreamingTitle{}, errors.New("indirizzo di StreamingCommunity non valido")
	}
	match := streamingPath.FindStringSubmatch(address.Path)
	if match == nil {
		return StreamingTitle{}, errors.New("atteso un indirizzo /titles/... o /watch/<id>")
	}
	locale, id, slug := firstOf(match[1], "it"), match[3], match[4]
	c, referer := newClient(), ""
	if strings.EqualFold(match[2], "watch") {
		page, err := fetchStreaming(ctx, c, "https://"+address.Host+address.Path, "")
		if err != nil {
			return StreamingTitle{}, err
		}
		id, slug = firstOf(string(page.Title.ID), id), page.Title.Slug
		referer = "https://" + address.Host + address.Path
	}
	canonical := func(id, slug string) string {
		if slug != "" {
			id += "-" + slug
		}
		return "https://" + address.Host + "/" + locale + "/titles/" + id
	}
	page, err := fetchStreaming(ctx, c, canonical(id, slug), referer)
	if err != nil {
		return StreamingTitle{}, err
	}
	title := page.Title
	name := strings.TrimSpace(title.Name)
	if name == "" {
		return StreamingTitle{}, errors.New("nome del titolo non trovato")
	}
	id = firstOf(string(title.ID), id)
	pageURL := canonical(id, firstOf(title.Slug, slug))

	titleID, _ := strconv.ParseInt(id, 10, 64)
	if title.Type == "movie" {
		if title.Soon {
			return StreamingTitle{}, errors.New("film non ancora disponibile")
		}
		year, _, _ := strings.Cut(title.Release, "-")
		return StreamingTitle{Name: name, Movie: true, Year: year, Episodes: []StreamingEpisode{{TitleID: titleID, PageURL: pageURL}}}, nil
	}

	seasons := map[int]bool{}
	for _, season := range title.Seasons {
		if number, ok := season.number(); ok {
			seasons[number] = true
		}
	}
	loaded, hasLoaded := page.Loaded.number()
	if hasLoaded {
		seasons[loaded] = true
	}
	if len(seasons) == 0 {
		for number := 1; number <= int(title.Count.int()); number++ {
			seasons[number] = true
		}
	}
	var episodes []StreamingEpisode
	seen := map[int64]bool{}
	for _, number := range sortedKeys(seasons) {
		season := page.Loaded
		if !hasLoaded || number != loaded {
			other, err := fetchStreaming(ctx, c, fmt.Sprintf("%s/season-%d", pageURL, number), pageURL)
			if err != nil {
				return StreamingTitle{}, fmt.Errorf("stagione %d: %w", number, err)
			}
			season = other.Loaded
		}
		if season == nil {
			continue
		}
		for _, episode := range season.Episodes {
			episodeID := episode.ID.int()
			if episodeID == 0 || episode.Number == nil {
				log.Printf("StreamingCommunity: episodio senza id o numero saltato")
				continue
			}
			if !seen[episodeID] {
				seen[episodeID] = true
				episodes = append(episodes, StreamingEpisode{episodeID, titleID, number, string(*episode.Number), pageURL})
			}
		}
	}
	if len(episodes) == 0 {
		return StreamingTitle{}, errNoEpisodes
	}
	slices.SortStableFunc(episodes, func(a, b StreamingEpisode) int {
		if a.Season != b.Season {
			return a.Season - b.Season
		}
		return compareNumbers(a.Number, b.Number)
	})
	return StreamingTitle{Name: name, Episodes: episodes}, nil
}

func sortedKeys(set map[int]bool) []int {
	keys := make([]int, 0, len(set))
	for key := range set {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

// StreamingCommunityStream ricava il flusso di un episodio o, senza episodeID, di un film. L'indirizzo scade: va chiesto a ogni
// tentativo.
func StreamingCommunityStream(ctx context.Context, pageURL string, titleID, episodeID int64) (Stream, error) {
	address, err := url.Parse(pageURL)
	if err != nil {
		return Stream{}, err
	}
	locale := "it"
	if match := streamingPath.FindStringSubmatch(address.Path); match != nil && match[1] != "" {
		locale = match[1]
	}
	base := "https://" + address.Host
	c := newClient()
	referer, query := fmt.Sprintf("%s/%s/watch/%d", base, locale, titleID), fmt.Sprintf("/iframe/%d", titleID)
	if episodeID != 0 {
		referer += fmt.Sprintf("?e=%d", episodeID)
		query += fmt.Sprintf("?episode_id=%d&next_episode=1", episodeID)
	}
	page, err := c.text(ctx, base+"/"+locale+query, referer)
	if err != nil {
		if page, err = c.text(ctx, base+query, referer); err != nil {
			return Stream{}, fmt.Errorf("lettore non raggiungibile: %w", err)
		}
	}
	match := iframeSource.FindStringSubmatch(page)
	if match == nil {
		return Stream{}, errors.New("lettore non trovato")
	}
	embed, err := address.Parse(html.UnescapeString(match[1]))
	if err != nil {
		return Stream{}, err
	}
	content, err := c.text(ctx, embed.String(), base+"/")
	if err != nil {
		return Stream{}, fmt.Errorf("lettore non raggiungibile: %w", err)
	}
	stream, err := parseEmbed(content, embed)
	if err != nil {
		return Stream{}, err
	}
	return stream.tracks(ctx, c)
}

func parseEmbed(content string, embed *url.URL) (Stream, error) {
	video, params := embedVideo.FindStringSubmatch(content), embedParams.FindStringSubmatch(content)
	if video == nil || params == nil {
		return Stream{}, errors.New("dati del flusso non trovati")
	}
	token, expires := embedToken.FindStringSubmatch(params[1]), embedExpires.FindStringSubmatch(params[1])
	if token == nil || expires == nil {
		return Stream{}, errors.New("token del flusso non trovato")
	}
	query := embed.Query()
	playlist := url.Values{"token": {token[1]}, "expires": {expires[1]}, "lang": {firstOf(query.Get("lang"), "it")}}
	if slices.Contains([]string{"1", "true", "yes"}, strings.ToLower(query.Get("canPlayFHD"))) {
		playlist.Set("h", "1")
	}
	if !slices.Contains([]string{"", "0", "false", "no"}, strings.ToLower(query.Get("scz"))) {
		playlist.Set("scz", "1")
	}
	// L'indirizzo del flusso cambia dominio: vale quello scritto nel lettore.
	address := &url.URL{Scheme: "https", Host: embed.Host, Path: "/playlist/" + video[1]}
	if match := embedPlaylist.FindStringSubmatch(content); match != nil {
		if address, _ = url.Parse(html.UnescapeString(match[1])); address == nil {
			return Stream{}, errors.New("indirizzo del flusso non valido")
		}
	}
	existing := address.Query()
	maps.Copy(existing, playlist)
	address.RawQuery = existing.Encode()
	return Stream{PlaylistURL: address.String(), Referer: embed.String()}, nil
}

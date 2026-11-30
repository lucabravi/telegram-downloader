package source

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/lucabravi/telegram-downloader/internal/folders"
)

var (
	animeUnityURL  = regexp.MustCompile(`(?i)https?://(?:www\.)?animeunity\.[^/\s]+/anime/\d+-[^\s/?#]+(?:/\d+)?`)
	animeUnityPath = regexp.MustCompile(`^/anime/(\d+)-([^/?#]+)(?:/(\d+))?`)
	downloadURL    = regexp.MustCompile(`(?i)window\.downloadUrl\s*=\s*['"](https?://[^'"]+)['"]`)
	fileSeason     = regexp.MustCompile(`(?i)\bS0*(\d{1,2})E\d{1,4}\b`)
	titleSeason    = regexp.MustCompile(`(?i)(?:season|stagione)\s*0*(\d{1,2})`)
	trailingSeason = regexp.MustCompile(`(?i)^(.*?)(?:\s+|[-:|~]\s*)(?:season|stagione)\s*0*(\d{1,2})\s*$`)
	whitespace     = regexp.MustCompile(`\s+`)
	errNoEpisodes  = errors.New("nessun episodio trovato")
)

// Episode è un episodio di AnimeUnity; il collegamento diretto si ricava quando serve.
type Episode struct {
	ID     int64 // del video: ogni lingua di un episodio ne ha uno
	Number string
	Season int
}

// Video è il collegamento diretto di un episodio. La stagione è quella scritta nel nome del file,
// altrimenti quella dell'episodio.
type Video struct {
	URL, Filename string
	Season        int
}

// FindAnimeUnity cerca nel testo un indirizzo di AnimeUnity.
func FindAnimeUnity(text string) string {
	return strings.TrimRight(animeUnityURL.FindString(text), ").,;")
}

// AnimeUnity restituisce il nome della serie, senza la stagione, e i suoi episodi. La lingua è
// quella del video indicato nell'indirizzo, altrimenti quella proposta dal sito.
func AnimeUnity(ctx context.Context, pageURL string) (string, []Episode, error) {
	site, err := parseAnimeUnity(pageURL)
	if err != nil {
		return "", nil, err
	}
	c := newClient()
	page, err := site.read(ctx, c, site.video)
	if err != nil {
		return "", nil, err
	}
	name := firstOf(page.Anime.Title, strings.ReplaceAll(site.slug, "-", " "))
	series, season := SplitSeason(name)
	if season == 0 {
		season = seasonOf(name)
	}
	infos, err := site.episodes(ctx, c)
	if err != nil {
		return "", nil, err
	}
	var episodes []Episode
	for _, raw := range infos {
		if video := raw.video(page.Video.Language); video != 0 {
			episodes = append(episodes, Episode{video, firstOf(string(raw.Number), "?"), max(1, season)})
		}
	}
	if len(episodes) == 0 {
		return "", nil, errNoEpisodes
	}
	return series, episodes, nil
}

// AnimeUnityVideo ricava il collegamento diretto di un episodio.
func AnimeUnityVideo(ctx context.Context, pageURL string, episode Episode) (Video, error) {
	address, err := RefreshAnimeUnity(ctx, pageURL, episode.ID)
	if err != nil {
		return Video{}, err
	}
	filename := animeUnityFilename(address, episode.Number)
	season := seasonOf(filename)
	if season == 0 {
		season = episode.Season
	}
	return Video{address, filename, season}, nil
}

// AnimeUnityID è l'id della serie in un indirizzo, vuoto se l'indirizzo non è valido.
func AnimeUnityID(pageURL string) string {
	site, _ := parseAnimeUnity(pageURL)
	return site.id
}

// RefreshAnimeUnity ricava un nuovo indirizzo per un video: quelli diretti scadono.
func RefreshAnimeUnity(ctx context.Context, pageURL string, video int64) (string, error) {
	site, err := parseAnimeUnity(pageURL)
	if err != nil {
		return "", err
	}
	return site.download(ctx, newClient(), video)
}

type animeUnitySite struct {
	base, id, slug string
	video          int64
}

type animeUnityPage struct {
	Anime struct {
		Title string `json:"title"`
	} `json:"anime"`
	Video struct {
		Language string `json:"language"`
	} `json:"video"`
	EmbedURL string `json:"embedUrl"`
}

type animeUnityEpisode struct {
	Number flexible `json:"number"`
	Videos []struct {
		ID       flexible `json:"id"`
		Language string   `json:"language"`
		Hidden   bool     `json:"is_hidden"`
	} `json:"videos"`
}

func (e animeUnityEpisode) video(language string) int64 {
	for _, video := range e.Videos {
		if !video.Hidden && (language == "" || video.Language == language) {
			return video.ID.int()
		}
	}
	return 0
}

func parseAnimeUnity(raw string) (animeUnitySite, error) {
	address, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || !strings.Contains(strings.ToLower(address.Host), "animeunity") {
		return animeUnitySite{}, errors.New("indirizzo di AnimeUnity non valido")
	}
	match := animeUnityPath.FindStringSubmatch(address.Path)
	if match == nil {
		return animeUnitySite{}, errors.New("atteso un indirizzo /anime/<id>-<nome>")
	}
	return animeUnitySite{"https://" + address.Host, match[1], match[2], flexible(match[3]).int()}, nil
}

// read legge la pagina della serie, aperta su un video se è indicato.
func (s animeUnitySite) read(ctx context.Context, c client, video int64) (page animeUnityPage, err error) {
	address := s.base + "/anime/" + s.id + "-" + s.slug
	if video != 0 {
		address += fmt.Sprintf("/%d", video)
	}
	text, err := c.text(ctx, address, s.base+"/")
	if err != nil {
		return page, err
	}
	return page, parseInertia(text, &page)
}

func (s animeUnitySite) episodes(ctx context.Context, c client) ([]animeUnityEpisode, error) {
	var all []animeUnityEpisode
	for start, total := 1, 1; start <= total; {
		var batch struct {
			Episodes []animeUnityEpisode `json:"episodes"`
			Total    int                 `json:"total"`
			Size     int                 `json:"tab_size"`
		}
		if err := c.json(ctx, fmt.Sprintf("%s/api/anime/%s/episodes?start=%d", s.base, s.id, start), &batch); err != nil {
			return nil, err
		}
		if len(batch.Episodes) == 0 {
			break
		}
		all = append(all, batch.Episodes...)
		total = batch.Total
		start += max(batch.Size, len(batch.Episodes))
	}
	if len(all) == 0 {
		return nil, errNoEpisodes
	}
	slices.SortStableFunc(all, func(a, b animeUnityEpisode) int { return compareNumbers(string(a.Number), string(b.Number)) })
	return all, nil
}

func (s animeUnitySite) download(ctx context.Context, c client, video int64) (string, error) {
	page, err := s.read(ctx, c, video)
	if err != nil {
		return "", err
	}
	if page.EmbedURL == "" {
		return "", errors.New("lettore non trovato")
	}
	player, err := c.text(ctx, page.EmbedURL, s.base+"/")
	if err != nil {
		return "", err
	}
	match := downloadURL.FindStringSubmatch(player)
	if match == nil {
		return "", errors.New("collegamento diretto non trovato")
	}
	return match[1], nil
}

// animeUnityFilename è il nome indicato nell'indirizzo, con l'origine.
func animeUnityFilename(address, number string) string {
	name := ""
	if parsed, err := url.Parse(address); err == nil {
		name = parsed.Query().Get("filename")
	}
	name = firstOf(folders.Clean(firstOf(name, "episode-"+number+".mp4")), "episode.mp4")
	const tag = "[AnimeUnity]"
	extension := path.Ext(name)
	base := strings.TrimSuffix(name, extension)
	if strings.Contains(name, tag) || base == "" {
		return name
	}
	return base + " " + tag + extension
}

// SplitSeason separa «Nome Season 2» in nome e stagione, 0 se non c'è.
func SplitSeason(title string) (string, int) {
	title = strings.Trim(whitespace.ReplaceAllString(title, " "), " -|~")
	match := trailingSeason.FindStringSubmatch(title)
	if match == nil {
		return title, 0
	}
	season, _ := strconv.Atoi(match[2])
	if base := strings.Trim(match[1], " -|~"); base != "" {
		return base, season
	}
	return title, season
}

func seasonOf(text string) int {
	for _, pattern := range []*regexp.Regexp{fileSeason, titleSeason} {
		if match := pattern.FindStringSubmatch(text); match != nil {
			season, _ := strconv.Atoi(match[1])
			return season
		}
	}
	return 0
}

func sameNumber(a, b string) bool {
	x, errX := strconv.ParseFloat(a, 64)
	y, errY := strconv.ParseFloat(b, 64)
	if errX == nil && errY == nil {
		return x == y
	}
	return strings.TrimSpace(a) == strings.TrimSpace(b)
}

func firstOf(values ...string) string {
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			return value
		}
	}
	return ""
}

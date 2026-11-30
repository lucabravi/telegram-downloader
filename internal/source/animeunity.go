package source

import (
	"context"
	"errors"
	"fmt"
	"html"
	"log"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/lucabravi/telegram-downloader/internal/folders"
)

var (
	animeUnityURL   = regexp.MustCompile(`(?i)https?://(?:www\.)?animeunity\.[^/\s]+/anime/\d+-[^\s/?#]+`)
	animeUnityPath  = regexp.MustCompile(`^/anime/(\d+-[^/?#]+)`)
	downloadURL     = regexp.MustCompile(`(?i)window\.downloadUrl\s*=\s*['"](https?://[^'"]+)['"]`)
	titleTag        = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
	ogTitle         = regexp.MustCompile(`(?i)<meta[^>]+property=["']og:title["'][^>]+content=["']([^"']+)["']`)
	fileSeason      = regexp.MustCompile(`(?i)\bS0*(\d{1,2})E\d{1,4}\b`)
	titleSeason     = regexp.MustCompile(`(?i)(?:season|stagione)\s*0*(\d{1,2})`)
	trailingSeason  = regexp.MustCompile(`(?i)^(.*?)(?:\s+|[-:|~]\s*)(?:season|stagione)\s*0*(\d{1,2})\s*$`)
	whitespace      = regexp.MustCompile(`\s+`)
	errNoEpisodes   = errors.New("nessun episodio trovato")
	animeUnityBatch = 120
)

// Episode è un episodio da scaricare da AnimeUnity.
type Episode struct {
	ID       int64
	Number   string
	Filename string
	URL      string
	Season   int
}

// FindAnimeUnity cerca nel testo un indirizzo di AnimeUnity.
func FindAnimeUnity(text string) string {
	return strings.TrimRight(animeUnityURL.FindString(text), ").,;")
}

// AnimeUnity restituisce il nome della serie, senza la stagione, e i suoi episodi.
func AnimeUnity(ctx context.Context, pageURL string) (string, []Episode, error) {
	site, err := parseAnimeUnity(pageURL)
	if err != nil {
		return "", nil, err
	}
	c := newClient()
	page, err := c.text(ctx, site.page, "")
	if err != nil {
		log.Printf("AnimeUnity: titolo della pagina non letto: %v", err)
	}
	info, err := site.info(ctx, c)
	if err != nil {
		return "", nil, err
	}
	name := firstOf(animeUnityTitle(page), info.Title, info.TitleEng)
	if name == "" {
		_, slug, _ := strings.Cut(site.slug, "-")
		name = strings.ReplaceAll(slug, "-", " ")
	}
	series, season := SplitSeason(name)
	if season == 0 {
		season = seasonOf(name)
	}
	infos, err := site.episodes(ctx, c, info)
	if err != nil {
		return "", nil, err
	}
	var episodes []Episode
	for _, raw := range infos {
		if raw.ID.int() == 0 {
			continue
		}
		number := firstOf(string(raw.Number), "?")
		address, err := site.download(ctx, c, raw)
		if err != nil {
			if ctx.Err() != nil {
				return "", nil, ctx.Err()
			}
			log.Printf("AnimeUnity: episodio %s saltato: %v", number, err)
			continue
		}
		candidate := firstOf(raw.FileName, raw.Link, "episode-"+number+".mp4")
		found := seasonOf(candidate)
		if found == 0 {
			found = season
		}
		episodes = append(episodes, Episode{raw.ID.int(), number, animeUnityFilename(address, candidate, number), address, found})
	}
	if len(episodes) == 0 {
		return "", nil, errors.New("nessun episodio ha un collegamento diretto")
	}
	return series, episodes, nil
}

// RefreshAnimeUnity ricava un nuovo indirizzo per un episodio: quelli diretti scadono.
func RefreshAnimeUnity(ctx context.Context, pageURL string, id int64, number string) (string, int64, error) {
	site, err := parseAnimeUnity(pageURL)
	if err != nil {
		return "", 0, err
	}
	c := newClient()
	info, err := site.info(ctx, c)
	if err != nil {
		return "", 0, err
	}
	infos, err := site.episodes(ctx, c, info)
	if err != nil {
		return "", 0, err
	}
	index := slices.IndexFunc(infos, func(e animeUnityEpisode) bool { return id != 0 && e.ID.int() == id })
	if index < 0 && number != "" {
		index = slices.IndexFunc(infos, func(e animeUnityEpisode) bool { return sameNumber(string(e.Number), number) })
	}
	if index < 0 {
		return "", 0, fmt.Errorf("episodio %s non più presente", number)
	}
	address, err := site.download(ctx, c, infos[index])
	return address, infos[index].ID.int(), err
}

type animeUnitySite struct{ base, slug, page string }

type animeUnityInfo struct {
	Title    string   `json:"title"`
	TitleEng string   `json:"title_eng"`
	Count    flexible `json:"episodes_count"`
}

type animeUnityEpisode struct {
	ID       flexible `json:"id"`
	Number   flexible `json:"number"`
	FileName string   `json:"file_name"`
	Link     string   `json:"link"`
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
	base := "https://" + address.Host
	return animeUnitySite{base, match[1], base + "/anime/" + match[1]}, nil
}

func (s animeUnitySite) info(ctx context.Context, c client) (info animeUnityInfo, err error) {
	err = c.json(ctx, s.base+"/info_api/"+s.slug, &info)
	return
}

func (s animeUnitySite) episodes(ctx context.Context, c client, info animeUnityInfo) ([]animeUnityEpisode, error) {
	count := int(info.Count.int())
	if count <= 0 {
		return nil, errNoEpisodes
	}
	var all []animeUnityEpisode
	for start := 0; start <= count; start += animeUnityBatch {
		var batch struct {
			Episodes []animeUnityEpisode `json:"episodes"`
		}
		address := fmt.Sprintf("%s/info_api/%s/0?start_range=%d&end_range=%d", s.base, s.slug, start, min(start+animeUnityBatch-1, count+1))
		if err := c.json(ctx, address, &batch); err != nil {
			return nil, err
		}
		all = append(all, batch.Episodes...)
	}
	if len(all) == 0 {
		return nil, errNoEpisodes
	}
	slices.SortStableFunc(all, func(a, b animeUnityEpisode) int { return compareNumbers(string(a.Number), string(b.Number)) })
	return all, nil
}

func (s animeUnitySite) download(ctx context.Context, c client, episode animeUnityEpisode) (string, error) {
	embed, err := c.text(ctx, s.base+"/embed-url/"+string(episode.ID), "")
	if err != nil {
		return "", err
	}
	embed = strings.TrimSpace(embed)
	if strings.HasPrefix(embed, "//") {
		embed = "https:" + embed
	}
	if strings.HasPrefix(strings.ToLower(embed), "http") {
		if page, err := c.text(ctx, embed, ""); err == nil {
			if match := downloadURL.FindStringSubmatch(page); match != nil {
				return match[1], nil
			}
		}
	}
	if strings.HasPrefix(strings.ToLower(episode.Link), "http") {
		return episode.Link, nil
	}
	return "", errors.New("collegamento diretto non trovato")
}

func animeUnityTitle(page string) string {
	if match := titleTag.FindStringSubmatch(page); match != nil {
		title := strings.TrimSpace(html.UnescapeString(whitespace.ReplaceAllString(match[1], " ")))
		if _, after, ok := strings.Cut(title, "AnimeUnity ~"); ok {
			title, _, _ = strings.Cut(after, "Streaming")
			title = strings.Trim(title, " ~-|")
		} else {
			title = strings.Trim(strings.NewReplacer("AnimeUnity", "", "~", "").Replace(title), " -|")
		}
		if title != "" {
			return title
		}
	}
	if match := ogTitle.FindStringSubmatch(page); match != nil {
		return strings.TrimSpace(html.UnescapeString(match[1]))
	}
	return ""
}

// animeUnityFilename usa il nome indicato nell'indirizzo, altrimenti quello del sito.
func animeUnityFilename(address, candidate, number string) string {
	name := ""
	if parsed, err := url.Parse(address); err == nil {
		name = parsed.Query().Get("filename")
	}
	if name == "" && strings.Contains(candidate, ".") {
		name = candidate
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

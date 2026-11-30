package source

import (
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
)

type pages map[string]string

func (p pages) RoundTrip(r *http.Request) (*http.Response, error) {
	body, ok := p[r.URL.String()]
	code := http.StatusOK
	if !ok {
		code = http.StatusNotFound
	}
	return &http.Response{StatusCode: code, Status: http.StatusText(code), Body: io.NopCloser(strings.NewReader(body)), Request: r, Header: http.Header{}}, nil
}

func use(t *testing.T, p pages) {
	transport = p
	t.Cleanup(func() { transport = nil })
}

func inertia(props string) string {
	return `<body><div class="x" id="app" data-page="` + html.EscapeString(`{"props":`+props+`}`) + `"></div>`
}

func TestFindURLs(t *testing.T) {
	for text, want := range map[string]string{
		"guarda https://www.animeunity.so/anime/12-nome-bello/345?x=1.": "https://www.animeunity.so/anime/12-nome-bello",
		"(https://animeunity.so/anime/12-nome)":                         "https://animeunity.so/anime/12-nome",
		"https://example.com/anime/12-nome":                             "",
	} {
		if got := FindAnimeUnity(text); got != want {
			t.Errorf("%q: %q", text, got)
		}
	}
	for text, want := range map[string]string{
		"vedi https://streamingcommunityz.taxi/it/titles/115-rick-and-morty?x=1.": "https://streamingcommunityz.taxi/it/titles/115-rick-and-morty",
		"https://streamingcommunityz.taxi/it/watch/115":                           "https://streamingcommunityz.taxi/it/watch/115",
		"https://example.com/it/titles/1-x":                                       "",
	} {
		if got := FindStreamingCommunity(text); got != want {
			t.Errorf("%q: %q", text, got)
		}
	}
}

func TestAnimeUnity(t *testing.T) {
	const base = "https://www.animeunity.so"
	use(t, pages{
		base + "/anime/12-nome":                                `<title>AnimeUnity ~ Nome &amp; Co Season 2 Streaming e Download</title>`,
		base + "/info_api/12-nome":                             `{"title":"x","episodes_count":"3"}`,
		base + "/info_api/12-nome/0?start_range=0&end_range=4": `{"episodes":[{"id":9,"number":"10"},{"id":"8","number":9.5,"link":"https://cdn/b.mp4"},{"id":7,"number":"1","file_name":"N_S03E01.mp4"}]}`,
		base + "/embed-url/9":                                  "//player/9\n",
		"https://player/9":                                     `window.downloadUrl = 'https://cdn/a.mp4?filename=Nome%3A+10.mp4&expires=5'`,
		base + "/embed-url/8":                                  "niente",
		base + "/embed-url/7":                                  "niente",
	})
	name, episodes, err := AnimeUnity(t.Context(), base+"/anime/12-nome/99")
	if err != nil || name != "Nome & Co" {
		t.Fatal(name, err)
	}
	want := []Episode{
		{8, "9.5", "", "https://cdn/b.mp4", 2},
		{9, "10", "Nome 10 [AnimeUnity].mp4", "https://cdn/a.mp4?filename=Nome%3A+10.mp4&expires=5", 2},
	}
	want[0].Filename = "httpscdnb [AnimeUnity].mp4"
	if !slices.Equal(episodes, want) {
		t.Fatalf("%+v", episodes)
	}
	address, id, err := RefreshAnimeUnity(t.Context(), base+"/anime/12-nome", 1111, "9.50")
	if err != nil || id != 8 || address != "https://cdn/b.mp4" {
		t.Fatal(address, id, err)
	}
	if _, _, err := RefreshAnimeUnity(t.Context(), base+"/anime/12-nome", 1111, "77"); err == nil {
		t.Fatal("atteso un errore")
	}
}

func TestSplitSeason(t *testing.T) {
	for title, want := range map[string]string{"Kamisama Kiss Season 2": "Kamisama Kiss|2", "Nome - Stagione 03": "Nome|3", "Nome": "Nome|0", "Season 2 of X": "Season 2 of X|0"} {
		name, season := SplitSeason(title)
		if got := fmt.Sprintf("%s|%d", name, season); got != want {
			t.Errorf("%q: %q", title, got)
		}
	}
}

func TestStreamingCommunity(t *testing.T) {
	const base = "https://streamingcommunityz.taxi"
	title := `"title":{"id":115,"name":"Rick & Morty","slug":"rick","seasons":[{"number":1},{"number":2}]}`
	use(t, pages{
		base + "/it/watch/115":                                    inertia(`{` + title + `}`),
		base + "/it/titles/115-rick":                              inertia(`{` + title + `,"loadedSeason":{"number":1,"episodes":[{"id":102,"number":10},{"id":101,"number":"2"},{"id":5,"number":null}]}}`),
		base + "/it/titles/115-rick/season-2":                     inertia(`{` + title + `,"loadedSeason":{"number":2,"episodes":[{"id":201,"number":1}]}}`),
		base + "/it/iframe/115?episode_id=101&next_episode=1":     `<iframe class="x" src="https://vixcloud.co/embed/72?scz=1&amp;lang=en&canPlayFHD=1"></iframe>`,
		"https://vixcloud.co/embed/72?scz=1&lang=en&canPlayFHD=1": `<script>window.video = {name: 'x', id: '72'}; const params = {'token': 'abc', 'expires': 199};</script>`,
	})
	name, episodes, err := StreamingCommunity(t.Context(), base+"/it/watch/115")
	if err != nil || name != "Rick & Morty" {
		t.Fatal(name, err)
	}
	if got := fmt.Sprint(episodes); got != "[{101 115 1 2 "+base+"/it/titles/115-rick} {102 115 1 10 "+base+"/it/titles/115-rick} {201 115 2 1 "+base+"/it/titles/115-rick}]" {
		t.Fatal(got)
	}
	stream, err := StreamingCommunityStream(t.Context(), episodes[0].PageURL, 115, 101)
	if err != nil {
		t.Fatal(err)
	}
	playlist, _ := url.Parse(stream.PlaylistURL)
	if playlist.Path != "/playlist/72" || playlist.RawQuery != "expires=199&h=1&lang=en&scz=1&token=abc" || !strings.HasPrefix(stream.Referer, "https://vixcloud.co/embed/72") {
		t.Fatal(stream)
	}
}

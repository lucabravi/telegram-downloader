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
		"guarda https://www.animeunity.so/anime/12-nome-bello/345?x=1.": "https://www.animeunity.so/anime/12-nome-bello/345",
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
	const base = "https://animeunity.cv"
	embed := func(id int) string {
		return fmt.Sprintf(`{"anime":{"title":"Nome & Co Season 2"},"video":{"language":"ita"},"embedUrl":"https://player/%d"}`, id)
	}
	use(t, pages{
		base + "/anime/12-nome/71":                inertia(embed(71)),
		base + "/anime/12-nome/81":                inertia(embed(81)),
		base + "/anime/12-nome/91":                inertia(embed(91)),
		base + "/api/anime/12/episodes?start=1":   `{"total":121,"tab_size":120,"episodes":[{"number":"10","videos":[{"id":90,"language":"jpn"},{"id":91,"language":"ita"}]},{"number":9.5,"videos":[{"id":"81","language":"ita"}]}]}`,
		base + "/api/anime/12/episodes?start=121": `{"total":121,"tab_size":120,"episodes":[{"number":"1","videos":[{"id":71,"language":"ita"}]},{"number":"2","videos":[{"id":60,"language":"jpn"}]},{"number":"3","videos":[{"id":61,"language":"ita","is_hidden":true}]}]}`,
		"https://player/71":                       "niente",
		"https://player/81":                       `window.downloadUrl = 'https://cdn/b.mp4?filename=N.S03E09.mp4'`,
		"https://player/91":                       `window.downloadUrl = 'https://cdn/a.mp4?filename=Nome%3A+10.mp4&expires=5'`,
	})
	name, episodes, err := AnimeUnity(t.Context(), base+"/anime/12-nome/91")
	if err != nil || name != "Nome & Co" {
		t.Fatal(name, err)
	}
	if want := []Episode{{71, "1", 2}, {81, "9.5", 2}, {91, "10", 2}}; !slices.Equal(episodes, want) {
		t.Fatalf("%+v", episodes)
	}
	for i, want := range map[int]Video{
		1: {"https://cdn/b.mp4?filename=N.S03E09.mp4", "N.S03E09 [AnimeUnity].mp4", 3},
		2: {"https://cdn/a.mp4?filename=Nome%3A+10.mp4&expires=5", "Nome 10 [AnimeUnity].mp4", 2},
	} {
		if got, err := AnimeUnityVideo(t.Context(), base+"/anime/12-nome/91", episodes[i]); err != nil || got != want {
			t.Fatalf("%+v %v", got, err)
		}
	}
	if _, err := AnimeUnityVideo(t.Context(), base+"/anime/12-nome/91", episodes[0]); err == nil {
		t.Fatal("atteso un errore")
	}
	if address, err := RefreshAnimeUnity(t.Context(), base+"/anime/12-nome", 81); err != nil || address != "https://cdn/b.mp4?filename=N.S03E09.mp4" {
		t.Fatal(address, err)
	}
	if _, err := RefreshAnimeUnity(t.Context(), base+"/anime/12-nome", 77); err == nil {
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
		base + "/it/watch/115":                                                    inertia(`{` + title + `}`),
		base + "/it/titles/115-rick":                                              inertia(`{` + title + `,"loadedSeason":{"number":1,"episodes":[{"id":102,"number":10},{"id":101,"number":"2"},{"id":5,"number":null}]}}`),
		base + "/it/titles/115-rick/season-2":                                     inertia(`{` + title + `,"loadedSeason":{"number":2,"episodes":[{"id":201,"number":1}]}}`),
		base + "/it/iframe/115?episode_id=101&next_episode=1":                     `<iframe class="x" src="https://vixcloud.co/embed/72?scz=1&amp;lang=en&canPlayFHD=1"></iframe>`,
		"https://vixcloud.co/embed/72?scz=1&lang=en&canPlayFHD=1":                 `<script>window.video = {name: 'x', id: '72'}; const params = {'token': 'abc', 'expires': 199};</script>`,
		"https://vixcloud.co/playlist/72?expires=199&h=1&lang=en&scz=1&token=abc": "#EXTM3U\n#EXTINF:4,\nuno.ts\n",
	})
	found, err := StreamingCommunity(t.Context(), base+"/it/watch/115")
	if err != nil || found.Name != "Rick & Morty" || found.Movie {
		t.Fatal(found, err)
	}
	episodes := found.Episodes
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

func TestStreamingCommunityMovie(t *testing.T) {
	const base = "https://streamingcommunityz.taxi"
	use(t, pages{
		base + "/it/titles/44-film":           inertia(`{"title":{"id":44,"name":"Film","slug":"film","type":"movie","release_date":"2015-02-05","seasons":[],"seasons_count":0},"loadedSeason":null}`),
		base + "/it/iframe/44":                `<iframe src="https://vixcloud.co/embed/9?lang=it"></iframe>`,
		"https://vixcloud.co/embed/9?lang=it": `<script>window.video = {id: '9'}; window.masterPlaylist = {params: {'token': 'abc', 'expires': 199}, url: 'https://vixcloud.cc/playlist/9?b=1'}</script>`,
		"https://vixcloud.cc/playlist/9?b=1&expires=199&lang=it&token=abc": `#EXTM3U
#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="a",NAME="English, HD",DEFAULT=YES,LANGUAGE="eng",URI="/audio/eng"
#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="a",NAME="Italiano",DEFAULT=NO,LANGUAGE="ita",URI="/audio/ita"
#EXT-X-MEDIA:TYPE=SUBTITLES,GROUP-ID="s",FORCED=YES,LANGUAGE="ita",URI="/sub/forced"
#EXT-X-MEDIA:TYPE=SUBTITLES,GROUP-ID="s",FORCED=NO,LANGUAGE="eng",URI="/sub/eng"
#EXT-X-MEDIA:TYPE=SUBTITLES,GROUP-ID="s",FORCED=NO,LANGUAGE="ita",URI="/sub/ita"
#EXT-X-STREAM-INF:BANDWIDTH=1000,RESOLUTION=640x360,AUDIO="a",SUBTITLES="s"
/video/360
#EXT-X-STREAM-INF:BANDWIDTH=4000,RESOLUTION=1280x720,AUDIO="a",SUBTITLES="s"
/video/720
`,
		"https://vixcloud.cc/sub/ita":     "#EXTM3U\n#EXTINF:9,\nuno.vtt\n#EXTINF:9,\ndue.vtt\n",
		"https://vixcloud.cc/sub/uno.vtt": "\ufeffWEBVTT\r\nX: y\r\n\r\n00:01.000 --> 00:02.000\r\nCiao\r\n",
		"https://vixcloud.cc/sub/due.vtt": "WEBVTT\n\n00:05.000 --> 00:06.000\nFine\n",
	})
	found, err := StreamingCommunity(t.Context(), base+"/it/titles/44-film")
	if err != nil || !found.Movie || found.Year != "2015" || len(found.Episodes) != 1 {
		t.Fatal(found, err)
	}
	stream, err := StreamingCommunityStream(t.Context(), found.Episodes[0].PageURL, 44, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := Stream{
		PlaylistURL: "https://vixcloud.cc/video/720", Referer: "https://vixcloud.co/embed/9?lang=it", AudioURL: "https://vixcloud.cc/audio/ita", Language: "ita",
		Subtitles: "WEBVTT\n\n00:01.000 --> 00:02.000\nCiao\n\n00:05.000 --> 00:06.000\nFine\n\n",
	}
	if stream != want {
		t.Fatalf("%+v", stream)
	}
}

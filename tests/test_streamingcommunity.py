import html
import json
from urllib.parse import urlparse

from conftest import load_bot_modules


def _inertia_page(props):
    payload = html.escape(json.dumps({"props": props}), quote=True)
    return f'<div id="app" data-page="{payload}"></div>'


class _Response:
    def __init__(self, text, payload=None, status_code=200):
        self.text = text
        self._payload = payload
        self.status_code = status_code

    @property
    def ok(self):
        return 200 <= self.status_code < 400

    def raise_for_status(self):
        if not self.ok:
            raise RuntimeError(f"HTTP {self.status_code}")

    def json(self):
        if self._payload is not None:
            return self._payload
        return json.loads(self.text)


def test_extract_streamingcommunity_url_accepts_title_and_watch_links():
    provider = load_bot_modules("download.streamingcommunity")["download.streamingcommunity"]

    assert provider.extract_streamingcommunity_url(
        "send https://streamingcommunityz.taxi/it/titles/115-rick-and-morty?x=1."
    ) == "https://streamingcommunityz.taxi/it/titles/115-rick-and-morty?x=1"
    assert provider.extract_streamingcommunity_url(
        "https://streamingcommunityz.taxi/it/watch/115"
    ) == "https://streamingcommunityz.taxi/it/watch/115"


def test_parse_inertia_page_decodes_the_app_payload():
    provider = load_bot_modules("download.streamingcommunity")["download.streamingcommunity"]

    html_page = _inertia_page({"title": {"id": 115}})

    assert provider.parse_inertia_page(html_page)["props"]["title"]["id"] == 115


def test_resolve_title_collects_all_seasons(monkeypatch):
    provider = load_bot_modules("download.streamingcommunity")["download.streamingcommunity"]

    title_props = {
        "id": 115,
        "name": "Rick and Morty",
        "slug": "rick-and-morty",
        "seasons_count": 2,
        "seasons": [
            {"number": 1, "episodes_count": 2},
            {"number": 2, "episodes_count": 1},
        ],
    }
    pages = {
        "/it/titles/115-rick-and-morty": _inertia_page({
            "title": title_props,
            "loadedSeason": {
                "number": 1,
                "episodes": [
                    {"id": 101, "number": 1, "name": "Pilot"},
                    {"id": 102, "number": 2, "name": "Lawnmower Dog"},
                ],
            },
        }),
        "/it/titles/115-rick-and-morty/season-2": _inertia_page({
            "title": title_props,
            "loadedSeason": {
                "number": 2,
                "episodes": [
                    {"id": 201, "number": 1, "name": "A Rickle in Time"},
                ],
            },
        }),
    }

    class FakeSession:
        def __init__(self):
            self.headers = {}

        def get(self, url, **_kwargs):
            path = urlparse(url).path
            return _Response(pages[path])

    monkeypatch.setattr(provider.requests, "Session", FakeSession)

    name, episodes = provider.resolve_streamingcommunity_downloads(
        "https://streamingcommunityz.taxi/it/titles/115-rick-and-morty"
    )

    assert name == "Rick and Morty"
    assert [(ep.season_number, ep.episode_number, ep.episode_id) for ep in episodes] == [
        (1, "1", 101),
        (1, "2", 102),
        (2, "1", 201),
    ]
    assert {ep.title_url for ep in episodes} == {
        "https://streamingcommunityz.taxi/it/titles/115-rick-and-morty"
    }


def test_resolve_episode_builds_a_fresh_vixcloud_playlist(monkeypatch):
    provider = load_bot_modules("download.streamingcommunity")["download.streamingcommunity"]

    class IframeSession:
        def __init__(self):
            self.headers = {}

        def get(self, url, **kwargs):
            assert url.endswith("/it/iframe/115")
            assert kwargs["params"] == {"episode_id": "101", "next_episode": "1"}
            return _Response(
                '<html><iframe src="https://vixcloud.co/embed/729411?scz=1&lang=it"></iframe></html>'
            )

    class EmbedSession:
        def get(self, url, **_kwargs):
            assert url.startswith("https://vixcloud.co/embed/729411")
            return _Response(
                "<script>window.video = {id: '729411'}; "
                "const params = {token: 'fresh-token', expires: 1999999999};</script>"
            )

    monkeypatch.setattr(provider.requests, "Session", IframeSession)
    monkeypatch.setattr(provider, "_get_embed_session", lambda: EmbedSession())

    stream = provider.resolve_streamingcommunity_episode(
        "https://streamingcommunityz.taxi/it/titles/115-rick-and-morty",
        title_id=115,
        episode_id=101,
    )

    assert stream.playlist_url == (
        "https://vixcloud.co/playlist/729411?token=fresh-token&"
        "expires=1999999999&scz=1&lang=it"
    )
    assert stream.referer == "https://vixcloud.co/embed/729411?scz=1&lang=it"

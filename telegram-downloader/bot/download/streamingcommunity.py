import html
import json
import logging
import re
from dataclasses import dataclass
from html.parser import HTMLParser
from urllib.parse import parse_qs, urlencode, urljoin, urlparse

import requests


logger = logging.getLogger(__name__)

STREAMINGCOMMUNITY_URL_PATTERN = re.compile(
    r"https?://[a-z0-9.-]*streamingcommunity[a-z0-9.-]*/"
    r"(?:[a-z]{2}/)?(?:titles/\d+(?:-[^\s/?#]+)?|watch/\d+)"
    r"(?:\?[^\s<>\"]*)?(?:#[^\s<>\"]*)?",
    re.IGNORECASE,
)
STREAMINGCOMMUNITY_URL_FILTER = STREAMINGCOMMUNITY_URL_PATTERN

VIDEO_ID_PATTERN = re.compile(
    r"window\.video\s*=\s*\{.*?\bid\s*:\s*['\"]?(\d+)",
    re.IGNORECASE | re.DOTALL,
)
PARAMS_OBJECT_PATTERN = re.compile(
    r"\bparams\s*(?:=|:)\s*\{(?P<body>.*?)\}",
    re.IGNORECASE | re.DOTALL,
)
IFRAME_PATTERN = re.compile(
    r"<iframe\b[^>]*\bsrc\s*=\s*['\"](?P<src>[^'\"]+)['\"]",
    re.IGNORECASE | re.DOTALL,
)
REQUEST_TIMEOUT = 20
DEFAULT_HEADERS = {
    "Accept": "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8",
    "Accept-Language": "it-IT,it;q=0.9,en;q=0.8",
    "User-Agent": (
        "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) "
        "AppleWebKit/537.36 (KHTML, like Gecko) "
        "Chrome/123.0.0.0 Safari/537.36"
    ),
}


class StreamingCommunityError(RuntimeError):
    """A source or metadata error that can be shown to the Telegram user."""


@dataclass(frozen=True)
class StreamingCommunityEpisode:
    episode_id: int
    season_number: int
    episode_number: str
    episode_name: str
    title_id: int
    title_url: str


@dataclass(frozen=True)
class ResolvedStreamingCommunityStream:
    playlist_url: str
    referer: str


class _AppPageParser(HTMLParser):
    def __init__(self):
        super().__init__(convert_charrefs=True)
        self.data_page: str | None = None

    def handle_starttag(self, tag, attrs):
        if tag.lower() != "div" or self.data_page is not None:
            return
        attributes = dict(attrs)
        if attributes.get("id") == "app":
            self.data_page = attributes.get("data-page")


def parse_inertia_page(page_html: str) -> dict:
    parser = _AppPageParser()
    parser.feed(page_html or "")
    if not parser.data_page:
        raise StreamingCommunityError("StreamingCommunity: payload della pagina non trovato")
    try:
        return json.loads(html.unescape(parser.data_page))
    except (TypeError, json.JSONDecodeError) as exc:
        raise StreamingCommunityError(
            "StreamingCommunity: payload della pagina non valido"
        ) from exc


def extract_streamingcommunity_url(text: str | None) -> str | None:
    if not text:
        return None
    match = STREAMINGCOMMUNITY_URL_PATTERN.search(text)
    if not match:
        return None
    return match.group(0).rstrip(".,;:!?)]}")


def _new_session():
    session = requests.Session()
    session.headers.update(DEFAULT_HEADERS)
    return session


def _fetch_page(session, url: str, referer: str | None = None) -> dict:
    headers = {"Referer": referer} if referer else {}
    try:
        response = session.get(url, headers=headers, timeout=REQUEST_TIMEOUT)
        response.raise_for_status()
        return parse_inertia_page(response.text)
    except StreamingCommunityError:
        raise
    except Exception as exc:
        raise StreamingCommunityError(
            f"StreamingCommunity: impossibile leggere la pagina ({exc})"
        ) from exc


def _path_locale(path: str) -> str:
    pieces = [piece for piece in path.split("/") if piece]
    if pieces and re.fullmatch(r"[a-z]{2}", pieces[0], re.IGNORECASE):
        return pieces[0]
    return "it"


def _parse_title_or_watch_url(url: str) -> tuple[str, int, str | None, str]:
    parsed = urlparse(url.strip())
    if parsed.scheme not in {"http", "https"} or not parsed.netloc:
        raise StreamingCommunityError("StreamingCommunity: URL non valido")
    if "streamingcommunity" not in parsed.netloc.lower():
        raise StreamingCommunityError("StreamingCommunity: dominio non riconosciuto")

    pieces = [piece for piece in parsed.path.split("/") if piece]
    if pieces and re.fullmatch(r"[a-z]{2}", pieces[0], re.IGNORECASE):
        pieces = pieces[1:]
    if len(pieces) != 2 or pieces[0] not in {"titles", "watch"}:
        raise StreamingCommunityError(
            "StreamingCommunity: atteso un URL /titles/... oppure /watch/<id>"
        )

    match = re.fullmatch(r"(\d+)(?:-(.+))?", pieces[1])
    if not match:
        raise StreamingCommunityError("StreamingCommunity: id titolo non valido")
    return parsed.netloc, int(match.group(1)), match.group(2), _path_locale(parsed.path)


def _canonical_title_url(host: str, locale: str, title_id: int, slug: str | None) -> str:
    suffix = f"-{slug}" if slug else ""
    return f"https://{host}/{locale}/titles/{title_id}{suffix}"


def _as_int(value) -> int | None:
    try:
        return int(value)
    except (TypeError, ValueError):
        return None


def _season_number(value) -> int | None:
    if isinstance(value, dict):
        value = (
            value.get("number")
            or value.get("season_number")
            or value.get("season")
        )
    return _as_int(value)


def _season_numbers(title_props: dict, loaded_season: dict | None) -> list[int]:
    numbers: set[int] = set()
    seasons = title_props.get("seasons")
    if isinstance(seasons, list):
        for season in seasons:
            number = _season_number(season)
            if number is not None and number >= 0:
                numbers.add(number)

    loaded_number = _season_number(loaded_season)
    if loaded_number is not None and loaded_number >= 0:
        numbers.add(loaded_number)

    if not numbers:
        count = _as_int(title_props.get("seasons_count")) or 0
        numbers.update(range(1, count + 1))
    return sorted(numbers)


def _episode_records(
    loaded_season: dict | None,
    season_number: int,
    title_id: int,
    title_url: str,
) -> list[StreamingCommunityEpisode]:
    if not isinstance(loaded_season, dict):
        return []
    episodes = loaded_season.get("episodes")
    if not isinstance(episodes, list):
        return []

    result = []
    for raw in episodes:
        if not isinstance(raw, dict):
            continue
        episode_id = _as_int(raw.get("id") or raw.get("episode_id"))
        number = raw.get("number")
        if episode_id is None or number is None:
            logger.warning("StreamingCommunity: episodio senza id o numero saltato")
            continue
        result.append(StreamingCommunityEpisode(
            episode_id=episode_id,
            season_number=season_number,
            episode_number=str(number),
            episode_name=str(raw.get("name") or "").strip(),
            title_id=title_id,
            title_url=title_url,
        ))
    return sorted(result, key=lambda ep: _episode_sort_key(ep.episode_number))


def _episode_sort_key(value: str) -> tuple[int, float, str]:
    try:
        return 0, float(value), value
    except (TypeError, ValueError):
        return 1, 0.0, str(value)


def _title_page_for_url(session, url: str, host: str, title_id: int, slug: str | None, locale: str):
    parsed_path = urlparse(url).path
    is_watch = "/watch/" in parsed_path
    if is_watch:
        watch_page = _fetch_page(session, url)
        watch_title = watch_page.get("props", {}).get("title") or {}
        title_id = _as_int(watch_title.get("id")) or title_id
        slug = watch_title.get("slug") or slug

    title_page_url = _canonical_title_url(host, locale, title_id, slug)
    title_page = _fetch_page(session, title_page_url, referer=url if is_watch else None)
    title_props = title_page.get("props", {}).get("title") or {}
    title_id = _as_int(title_props.get("id")) or title_id
    slug = title_props.get("slug") or slug
    title_name = str(title_props.get("name") or "").strip()
    if not title_name:
        raise StreamingCommunityError("StreamingCommunity: nome del titolo non trovato")
    title_page_url = _canonical_title_url(host, locale, title_id, slug)
    return title_page_url, title_id, title_name, title_props, title_page


def resolve_streamingcommunity_downloads(
    url: str,
) -> tuple[str, list[StreamingCommunityEpisode]]:
    host, title_id, slug, locale = _parse_title_or_watch_url(url)
    session = _new_session()
    title_url, title_id, title_name, title_props, title_page = _title_page_for_url(
        session, url, host, title_id, slug, locale
    )
    loaded = title_page.get("props", {}).get("loadedSeason")
    seasons = _season_numbers(title_props, loaded)
    if not seasons:
        raise StreamingCommunityError("StreamingCommunity: nessuna stagione trovata")

    episodes: list[StreamingCommunityEpisode] = []
    loaded_number = _season_number(loaded)
    for season_number in seasons:
        season_payload = title_page if season_number == loaded_number else _fetch_page(
            session,
            f"{title_url}/season-{season_number}",
            referer=title_url,
        )
        loaded_season = season_payload.get("props", {}).get("loadedSeason")
        episodes.extend(_episode_records(
            loaded_season,
            season_number,
            title_id,
            title_url,
        ))

    unique: dict[int, StreamingCommunityEpisode] = {}
    for episode in episodes:
        unique.setdefault(episode.episode_id, episode)
    episodes = sorted(
        unique.values(),
        key=lambda ep: (ep.season_number, _episode_sort_key(ep.episode_number)),
    )
    if not episodes:
        raise StreamingCommunityError("StreamingCommunity: nessun episodio trovato")
    return title_name, episodes


def _extract_iframe_url(page_html: str, base_url: str) -> str:
    match = IFRAME_PATTERN.search(page_html or "")
    if not match:
        raise StreamingCommunityError("StreamingCommunity: iframe episodio non trovato")
    return urljoin(base_url, html.unescape(match.group("src")))


def _get_embed_session():
    try:
        import cloudscraper
        return cloudscraper.create_scraper(
            browser={"browser": "chrome", "platform": "linux", "desktop": True}
        )
    except ImportError:
        logger.warning("cloudscraper non installato, uso requests per l'embed VixCloud")
        return _new_session()


def _js_value(body: str, key: str) -> str | None:
    match = re.search(
        rf"['\"]?{re.escape(key)}['\"]?\s*:\s*['\"]?([^,'\"}}\s]+)",
        body,
        re.IGNORECASE,
    )
    return match.group(1) if match else None


def _parse_embed_stream(embed_html: str, embed_url: str) -> ResolvedStreamingCommunityStream:
    video_match = VIDEO_ID_PATTERN.search(embed_html or "")
    params_match = PARAMS_OBJECT_PATTERN.search(embed_html or "")
    if not video_match or not params_match:
        raise StreamingCommunityError(
            "StreamingCommunity: metadati dello stream non trovati nell'embed"
        )
    token = _js_value(params_match.group("body"), "token")
    expires = _js_value(params_match.group("body"), "expires")
    if not token or not expires:
        raise StreamingCommunityError("StreamingCommunity: token dello stream non trovato")

    query = parse_qs(urlparse(embed_url).query)
    playlist_params = {"token": token, "expires": expires}
    if query.get("canPlayFHD", [""])[0].lower() in {"1", "true", "yes"}:
        playlist_params["h"] = "1"
    if query.get("scz", [""])[0].lower() not in {"", "0", "false", "no"}:
        playlist_params["scz"] = "1"
    playlist_params["lang"] = query.get("lang", ["it"])[0]
    playlist_url = (
        f"https://vixcloud.co/playlist/{video_match.group(1)}?"
        f"{urlencode(playlist_params)}"
    )
    return ResolvedStreamingCommunityStream(
        playlist_url=playlist_url,
        referer=embed_url,
    )


def resolve_streamingcommunity_episode(
    title_url: str,
    title_id: int,
    episode_id: int,
) -> ResolvedStreamingCommunityStream:
    parsed = urlparse(title_url)
    locale = _path_locale(parsed.path)
    host = parsed.netloc
    session = _new_session()
    params = {"episode_id": str(episode_id), "next_episode": "1"}
    iframe_url = f"https://{host}/{locale}/iframe/{title_id}"
    referer = f"https://{host}/{locale}/watch/{title_id}?e={episode_id}"
    response = None
    last_error = None
    for candidate in (iframe_url, f"https://{host}/iframe/{title_id}"):
        try:
            response = session.get(
                candidate,
                params=params,
                headers={"Referer": referer},
                timeout=REQUEST_TIMEOUT,
            )
            if response.ok:
                break
            last_error = f"HTTP {response.status_code}"
        except Exception as exc:
            last_error = str(exc)
    if response is None or not response.ok:
        raise StreamingCommunityError(
            f"StreamingCommunity: iframe non raggiungibile ({last_error or 'nessuna risposta'})"
        )

    embed_url = _extract_iframe_url(response.text, f"https://{host}/")
    embed_session = _get_embed_session()
    try:
        embed_response = embed_session.get(
            embed_url,
            headers={"Referer": f"https://{host}/", "User-Agent": DEFAULT_HEADERS["User-Agent"]},
            timeout=REQUEST_TIMEOUT,
        )
        embed_response.raise_for_status()
    except Exception as exc:
        raise StreamingCommunityError(
            f"StreamingCommunity: embed VixCloud non raggiungibile ({exc})"
        ) from exc
    return _parse_embed_stream(embed_response.text, embed_url)

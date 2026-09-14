import asyncio
from types import SimpleNamespace

from conftest import load_download_modules


def _make_download(download_type):
    return download_type.Download(
        id=1,
        filename="Rick S01E01 [StreamingCommunity].mp4",
        filepath="Rick and Morty/Season 01/Rick S01E01 [StreamingCommunity].mp4",
        from_message=SimpleNamespace(chat=SimpleNamespace(id=123)),
        added=0.0,
        source="streamingcommunity",
        source_url=None,
        streamingcommunity_title_url=(
            "https://streamingcommunityz.taxi/it/titles/115-rick-and-morty"
        ),
        streamingcommunity_title_id=115,
        streamingcommunity_episode_id=101,
        streamingcommunity_season_number=1,
        streamingcommunity_episode_number="1",
    )


def test_streamingcommunity_retry_resolves_a_fresh_playlist(monkeypatch, tmp_path):
    modules = load_download_modules()
    manager = modules["manager"]
    download_type = modules["type"]
    download = _make_download(download_type)
    resolved = []
    attempts = []

    def fake_resolve(title_url, title_id, episode_id):
        resolved.append((title_url, title_id, episode_id))
        return SimpleNamespace(
            playlist_url=f"https://vixcloud.co/playlist/{len(resolved)}",
            referer="https://vixcloud.co/embed/episode",
        )

    def fake_download_hls(playlist_url, file_path, referer, current, should_stop):
        attempts.append((playlist_url, file_path, referer, current))
        if len(attempts) == 1:
            return SimpleNamespace(status="error", error="temporary source failure")
        return SimpleNamespace(status="completed", error=None)

    async def fake_to_thread(function, *args, **kwargs):
        return function(*args, **kwargs)

    monkeypatch.setattr(manager, "resolve_streamingcommunity_episode", fake_resolve)
    monkeypatch.setattr(manager, "download_hls", fake_download_hls)
    monkeypatch.setattr(manager.asyncio, "to_thread", fake_to_thread)
    monkeypatch.setattr(manager, "_wait_for_retry_or_stop", lambda *_args: _completed_wait())
    monkeypatch.setattr(manager, "_direct_url_is_expiring_soon", lambda _url: False)

    result = asyncio.run(
        manager._run_streamingcommunity_download_with_retries(
            download, str(tmp_path / "episode.mp4")
        )
    )

    assert result.status == "completed"
    assert len(resolved) == 2
    assert [item[0] for item in attempts] == [
        "https://vixcloud.co/playlist/1",
        "https://vixcloud.co/playlist/2",
    ]
    assert download.retry_attempts == 1


async def _completed_wait():
    return True

# StreamingCommunity Provider Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [x]`) syntax for tracking.

**Goal:** Add complete StreamingCommunity title downloads to the existing Telegram queue without changing AnimeUnity or the subtitle downloader.

**Architecture:** A provider module parses title/watch pages and resolves each episode to a fresh VixCloud HLS playlist. A focused `ffmpeg` runner downloads the selected video/audio streams through a temporary path; the existing manager owns queueing, cancellation, retries and Telegram status messages.

**Tech Stack:** Python 3.14, Pyrogram, requests, cloudscraper, subprocess/ffmpeg, pytest, Docker Alpine.

**Spec:** `docs/superpowers/specs/2026-09-14-streamingcommunity-provider.md`

## Global Constraints

- Do not modify the NUC or `/opt/netplex-media`.
- Keep `telegram-sub-downloader` unchanged.
- Keep AnimeUnity behavior unchanged.
- Accept both `/it/titles/<id>-<slug>` and `/it/watch/<id>` as complete-title requests.
- Never replace a final media file with a partial download.
- Use a maximum of three StreamingCommunity attempts per episode.

---

### Task 1: Establish the provider contract with failing tests

**Files:**
- Create: `tests/test_streamingcommunity.py`
- Modify: `tests/conftest.py`

**Interfaces:**
- Tests will load `bot.download.streamingcommunity` through the existing isolated-module loader.
- The provider will expose `extract_streamingcommunity_url`, `parse_inertia_page`, `resolve_streamingcommunity_downloads`, and `resolve_streamingcommunity_episode`.

- [x] **Step 1: Write failing URL and page-parser tests**

```python
def test_extract_streamingcommunity_url_accepts_title_and_watch_links():
    assert extract_streamingcommunity_url(
        "send https://streamingcommunityz.taxi/it/titles/115-rick-and-morty?x=1."
    ) == "https://streamingcommunityz.taxi/it/titles/115-rick-and-morty?x=1"
    assert extract_streamingcommunity_url(
        "https://streamingcommunityz.taxi/it/watch/115"
    ) == "https://streamingcommunityz.taxi/it/watch/115"


def test_parse_inertia_page_decodes_the_app_payload():
    html = '<div id="app" data-page="{&quot;props&quot;:{&quot;title&quot;:{&quot;id&quot;:115}}}"></div>'
    assert parse_inertia_page(html)["props"]["title"]["id"] == 115
```

- [x] **Step 2: Run the focused tests and verify the expected missing-symbol failure**

Run: `python3 -m pytest tests/test_streamingcommunity.py -q`

Expected: FAIL because `bot.download.streamingcommunity` and its public functions do not exist yet.

- [x] **Step 3: Add the module loader entry without adding production behavior**

Add `download.streamingcommunity` to `available_modules` and load it before `download.type` in `tests/conftest.py`.

- [x] **Step 4: Run the focused tests again and record the still-red provider failure**

Run: `python3 -m pytest tests/test_streamingcommunity.py -q`

Expected: FAIL with an import or missing-function error from the unimplemented provider.

### Task 2: Implement metadata discovery

**Files:**
- Modify: `telegram-downloader/bot/download/streamingcommunity.py`
- Test: `tests/test_streamingcommunity.py`

**Interfaces:**
- `extract_streamingcommunity_url(text: str | None) -> str | None`
- `parse_inertia_page(html: str) -> dict`
- `resolve_streamingcommunity_downloads(url: str) -> tuple[str, list[StreamingCommunityEpisode]]`
- `StreamingCommunityEpisode` fields: `episode_id: int`, `season_number: int`, `episode_number: str`, `episode_name: str`, `title_id: int`, `title_url: str`

- [x] **Step 1: Add a failing mocked discovery test**

Provide fake title and season responses containing `props.title`, `props.loadedSeason`, and two seasons. Assert that the returned name is `Rick and Morty`, that both seasons are returned, and that episode ids/numbers are normalized.

- [x] **Step 2: Run the test to verify it fails**

Run: `python3 -m pytest tests/test_streamingcommunity.py::test_resolve_title_collects_all_seasons -q`

Expected: FAIL because discovery is not implemented.

- [x] **Step 3: Implement URL extraction and Inertia parsing**

Use `urllib.parse` for canonical URLs, `html.unescape` and `html.parser.HTMLParser` to read the `#app` `data-page` attribute, and raise `StreamingCommunityError` for missing or malformed payloads.

- [x] **Step 4: Implement title/watch canonicalization and season traversal**

For a watch URL, read `props.title.id` and `props.title.slug` from the watch payload, then fetch the canonical title page. Read the source season list when present; otherwise use `seasons_count` and the loaded season. Fetch `/it/titles/<id>-<slug>/season-<number>` for seasons not already loaded, preserve season 00, and sort episodes numerically.

- [x] **Step 5: Run the focused discovery tests**

Run: `python3 -m pytest tests/test_streamingcommunity.py -q`

Expected: URL, parser and mocked discovery tests PASS.

- [x] **Step 6: Commit the provider metadata contract**

```bash
git add tests/conftest.py tests/test_streamingcommunity.py telegram-downloader/bot/download/streamingcommunity.py
git commit -m "feat: add StreamingCommunity metadata resolver"
```

### Task 3: Add fresh episode stream resolution and the HLS runner

**Files:**
- Create: `telegram-downloader/bot/download/hls.py`
- Modify: `telegram-downloader/bot/download/streamingcommunity.py`
- Create: `tests/test_hls.py`
- Modify: `tests/test_streamingcommunity.py`

**Interfaces:**
- `ResolvedStreamingCommunityStream` fields: `playlist_url: str`, `referer: str`
- `resolve_streamingcommunity_episode(title_url: str, title_id: int, episode_id: int) -> ResolvedStreamingCommunityStream`
- `build_ffmpeg_command(ffmpeg_path: str, playlist_url: str, output_path: str, referer: str) -> list[str]`
- `download_hls(playlist_url: str, output_path: str, referer: str, download: Download, should_stop: Callable[[], bool]) -> HlsDownloadResult`
- `HlsDownloadResult` fields: `status: str`, `error: str | None`

- [x] **Step 1: Write failing resolver and command tests**

Assert that a mocked iframe page and VixCloud script produce a playlist URL containing `token`, `expires`, `scz` and `lang`, and that the ffmpeg argv contains `-headers`, `-i`, `-map 0:v:0`, optional audio mapping, a temporary output path and `-progress pipe:1` without invoking a shell.

- [x] **Step 2: Run the tests to verify they fail**

Run: `python3 -m pytest tests/test_streamingcommunity.py::test_resolve_episode_builds_fresh_playlist tests/test_hls.py -q`

Expected: FAIL because the resolver and HLS runner do not exist.

- [x] **Step 3: Implement iframe/VixCloud parsing**

Fetch `/it/iframe/<title_id>?episode_id=<episode_id>&next_episode=1`, parse its iframe `src`, fetch the embed page through a lazily-created `cloudscraper` session, parse `window.video.id` and `params.token`/`params.expires`, then build the VixCloud `/playlist/<video_id>` URL with the embed query's `scz`, `lang` and optional FHD flag.

- [x] **Step 4: Implement the isolated ffmpeg process runner**

Build an argument list only. Start `subprocess.Popen` with stdout/stderr pipes, parse `total_size` and `speed` progress lines into the existing `Download` object, poll `should_stop`, terminate/kill when requested, write to `<output>.streamingcommunity.part`, delete it on error, and atomically `os.replace` it after return code zero and a positive file size.

- [x] **Step 5: Add cleanup and stop tests**

Use a fake process that creates the temporary file. Assert successful rename, partial-file removal on non-zero exit, and a stop result when `should_stop()` becomes true.

- [x] **Step 6: Run focused HLS/resolver tests**

Run: `python3 -m pytest tests/test_streamingcommunity.py tests/test_hls.py -q`

Expected: all focused tests PASS.

- [x] **Step 7: Commit the stream resolver and runner**

```bash
git add telegram-downloader/bot/download/streamingcommunity.py telegram-downloader/bot/download/hls.py tests/test_streamingcommunity.py tests/test_hls.py
git commit -m "feat: resolve and download StreamingCommunity HLS streams"
```

### Task 4: Connect the provider to the Telegram queue

**Files:**
- Modify: `telegram-downloader/bot/download/type.py`
- Modify: `telegram-downloader/bot/download/handler.py`
- Modify: `telegram-downloader/bot/download/manager.py`
- Modify: `telegram-downloader/bot/__main__.py`
- Create: `tests/test_manager_streamingcommunity.py`
- Modify: `tests/test_app_general.py`

**Interfaces:**
- `Download` gains `streamingcommunity_title_url`, `streamingcommunity_title_id`, `streamingcommunity_episode_id`, `streamingcommunity_season_number`, and `streamingcommunity_episode_number` fields.
- `add_streamingcommunity_url(_, msg, chat)` queues one `Download(source="streamingcommunity")` per missing episode.
- `manager._run_streamingcommunity_download_with_retries(download, file_path)` resolves fresh streams and invokes `download_hls` for up to three attempts.

- [x] **Step 1: Write failing queue and retry tests**

Test that a source record routes to the StreamingCommunity runner, that a second attempt calls the resolver again, and that a successful attempt finalizes without using the direct URL downloader. Test filename and `Season 00` formatting through the handler helpers.

- [x] **Step 2: Run the tests to verify they fail**

Run: `python3 -m pytest tests/test_manager_streamingcommunity.py tests/test_app_general.py -q`

Expected: FAIL because the new fields, handler and manager branch are absent.

- [x] **Step 3: Add provider fields and handler registration**

Add the fields with `None` defaults, add the compiled StreamingCommunity URL filter, register a dedicated message handler, and keep the existing AnimeUnity handler untouched.

- [x] **Step 4: Implement episode queue creation**

Resolve metadata in a worker thread, create a sanitized series directory, use `Season NN`, generate `<series> S<season>E<episode> [StreamingCommunity].mp4`, skip existing files, and reply with queued/skipped counts.

- [x] **Step 5: Implement manager retry and stop routing**

Before each attempt call `resolve_streamingcommunity_episode` in `asyncio.to_thread`, run `download_hls` in `asyncio.to_thread`, reset progress fields between attempts, use the existing five-second wait/stop helper, and finalize as completed, stopped or failed. Do not call AnimeUnity refresh functions for this source.

- [x] **Step 6: Run focused queue tests**

Run: `python3 -m pytest tests/test_manager_streamingcommunity.py tests/test_app_general.py -q`

Expected: all queue tests PASS.

- [x] **Step 7: Commit queue integration**

```bash
git add telegram-downloader/bot/__main__.py telegram-downloader/bot/download/type.py telegram-downloader/bot/download/handler.py telegram-downloader/bot/download/manager.py tests/test_manager_streamingcommunity.py tests/test_app_general.py
git commit -m "feat: queue StreamingCommunity title downloads"
```

### Task 5: Package and document the runtime

**Files:**
- Modify: `telegram-downloader/requirements.txt`
- Modify: `Dockerfile`
- Modify: `README.md`

**Interfaces:**
- The image must expose `ffmpeg` on `PATH` and install `cloudscraper`.

- [x] **Step 1: Add a packaging smoke test expectation**

Record the verification command `docker build -t telegram-downloader:streamingcommunity .` and the runtime check `docker run --rm telegram-downloader:streamingcommunity ffmpeg -version`.

- [x] **Step 2: Update dependencies and Docker packages**

Add `cloudscraper` to runtime requirements and install Alpine's `ffmpeg` package in the existing build layer while retaining compiler cleanup.

- [x] **Step 3: Document the new URL behavior**

Update the README to say that title and watch URLs queue all available seasons and that the Docker image includes the ffmpeg prerequisite.

- [x] **Step 4: Build the image and run the executable check**

Run: `docker build -t telegram-downloader:streamingcommunity .`

Run: `docker run --rm telegram-downloader:streamingcommunity ffmpeg -version`

Expected: build exit code 0 and an ffmpeg version line.

- [x] **Step 5: Commit packaging changes**

```bash
git add Dockerfile README.md telegram-downloader/requirements.txt
git commit -m "build: package ffmpeg for StreamingCommunity downloads"
```

### Task 6: Full verification, live smoke test and Mac M4 deployment

**Files:**
- Modify: none unless verification exposes a defect.

- [x] **Step 1: Run the complete test suite**

Run: `python3 -m pytest -q`

Expected: zero failures.

- [x] **Step 2: Run a non-destructive live resolver check**

Resolve the public Rick and Morty title URL and one episode into a temporary directory outside `/opt/netplex-media`; verify the resulting file is positive-sized and then remove only that temporary test file.

- [x] **Step 3: Review the diff and repository status**

Run: `git diff origin/main...HEAD --check` and `git status --short`.

Expected: no whitespace errors and only intended project files changed.

- [x] **Step 4: Build/deploy on the Mac M4 without touching the NUC/NAS**

Transfer the committed source to `/opt/compose/telegram-downloader` on `macm4` only, build the image there, recreate only the `telegram-downloader` service, and preserve its existing external `netplex_media` volume, network and environment values.

- [x] **Step 5: Verify the deployed container**

Run on `macm4`: `docker ps --filter name=telegram-downloader`, `docker logs --tail 80 telegram-downloader`, and `docker run --rm telegram-downloader:streamingcommunity ffmpeg -version` if the image is tagged locally.

- [x] **Step 6: Commit any final verification-only fixes and report exact status**

Do not claim deployment or tests succeeded until the commands above return exit code 0 and the container is running.

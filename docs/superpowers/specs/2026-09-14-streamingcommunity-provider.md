# StreamingCommunity Provider Specification

## Goal

Extend `telegram-downloader` so an administrator can send a StreamingCommunity title or watch URL and queue the complete series for download into the existing media tree.

## Scope

- Accept `https://.../it/titles/<id>-<slug>` and `https://.../it/watch/<id>` URLs.
- Treat both forms as a request for the complete title: every published season, including season 00 when the source exposes it.
- Read title and episode metadata from the source's Inertia page payloads.
- Resolve each episode on demand through the source iframe and VixCloud embed page.
- Download the HLS video and first/default audio track with `ffmpeg` into a temporary file, then atomically move it to the final path.
- Use the existing Telegram queue, status message, stop button, administrator checks, virtual filesystem and duplicate-file behavior.
- Refresh signed stream URLs on every attempt and make at most three attempts for a StreamingCommunity episode.

## Non-goals

- No changes to `telegram-sub-downloader`.
- No web panel, search endpoint, watchlist or domain-recovery system.
- No subtitle sidecar or subtitle selection in this iteration.
- No changes to AnimeUnity download behavior.

## Data flow

1. The message handler extracts and canonicalizes the submitted URL.
2. The provider fetches the title page, follows each season page, and returns normalized episode records.
3. The handler creates `Download` records with stable title URL, title id, season and episode ids. It does not store an expiring VixCloud URL in the queue.
4. The manager resolves a fresh HLS playlist immediately before each attempt.
5. `ffmpeg` writes `<final>.streamingcommunity.part`; only a zero-error process may rename it to the final media path.
6. A stop request terminates `ffmpeg` and removes the partial file.

## Output

The provider creates:

```text
<current-folder>/<Series Name>/Season 01/<Series Name> S01E01 [StreamingCommunity].mp4
```

The existing path sanitizer and duplicate checks remain authoritative.

## Failure behavior

- Missing title, season or episode metadata is reported in the original Telegram reply and no partial queue is created for that request.
- A transient resolver or `ffmpeg` error is retried with a fresh stream resolution after the existing five-second retry delay.
- After three failed attempts the episode is finalized as failed with the last concise error.
- A user stop is finalized as stopped and is never retried.
- The final file is never exposed while it is incomplete.

## Container requirements

- Add `ffmpeg` to the Alpine image.
- Add `cloudscraper` for the VixCloud embed page, where a normal request can receive a challenge page.
- Keep the runtime command and existing persistent `/db` and `/data` mounts unchanged.

## Acceptance criteria

- Unit tests prove URL extraction, Inertia parsing, title/watch canonicalization, season and episode normalization, HLS command construction, cleanup and retry behavior.
- Existing tests remain green.
- The Docker image builds successfully and contains an executable `ffmpeg`.
- A non-destructive live smoke test resolves one public episode and produces a temporary media file outside the NAS library; the temporary file is removed after verification.

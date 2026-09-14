import logging
import os
import shutil
import subprocess
import threading
import time
from dataclasses import dataclass
from typing import Callable


logger = logging.getLogger(__name__)

PART_SUFFIX = ".streamingcommunity.part"
FFMPEG_DEFAULT = "ffmpeg"
USER_AGENT = (
    "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) "
    "AppleWebKit/537.36 (KHTML, like Gecko) "
    "Chrome/123.0.0.0 Safari/537.36"
)


@dataclass(frozen=True)
class HlsDownloadResult:
    status: str
    error: str | None = None


def _partial_path(output_path: str) -> str:
    return f"{output_path}{PART_SUFFIX}"


def build_ffmpeg_command(
    ffmpeg_path: str,
    playlist_url: str,
    output_path: str,
    referer: str,
) -> list[str]:
    """Build an argv list for one HLS video with its default audio track."""
    headers = f"User-Agent: {USER_AGENT}\r\nReferer: {referer}\r\n"
    return [
        ffmpeg_path,
        "-hide_banner",
        "-nostdin",
        "-y",
        "-loglevel",
        "error",
        "-headers",
        headers,
        "-rw_timeout",
        "30000000",
        "-i",
        playlist_url,
        "-map",
        "0:v:0",
        "-map",
        "0:a:0?",
        "-c:v",
        "copy",
        "-c:a",
        "aac",
        "-b:a",
        "192k",
        "-movflags",
        "+faststart",
        "-progress",
        "pipe:1",
        "-nostats",
        "-f",
        "mp4",
        _partial_path(output_path),
    ]


def _configured_ffmpeg() -> str | None:
    configured = os.getenv("FFMPEG_PATH", FFMPEG_DEFAULT)
    if os.path.isabs(configured):
        return configured if os.access(configured, os.X_OK) else None
    return shutil.which(configured)


def _update_download_progress(download, received: int, speed_text: str | None = None):
    now = time.time()
    previous_time = download.last_call or download.started or now
    previous_received = download.last_received
    delta_time = max(now - previous_time, 1e-6)
    delta_bytes = max(received - previous_received, 0)
    download.last_received = received
    download.last_total = 0
    download.last_percent = 0
    download.last_speed = delta_bytes / delta_time
    download.last_avg_speed = received / max(now - (download.started or now), 1e-6)
    download.last_call = now
    download.last_update = now
    if speed_text:
        logger.debug("HLS progress id=%s size=%s speed=%s", download.id, received, speed_text)


def _drain_output(stream, stderr_lines: list[str], download):
    try:
        for raw_line in iter(stream.readline, ""):
            line = raw_line.strip()
            if not line:
                continue
            if line.startswith("total_size="):
                try:
                    _update_download_progress(download, int(line.split("=", 1)[1]))
                except (TypeError, ValueError):
                    pass
            elif line.startswith("speed="):
                _update_download_progress(download, download.last_received, line.split("=", 1)[1])
            if stderr_lines is not None and len(stderr_lines) < 20:
                stderr_lines.append(line)
    except Exception as exc:
        logger.debug("Unable to drain ffmpeg output: %s", exc)


def _terminate_process(process):
    try:
        process.terminate()
        process.wait(timeout=5)
    except subprocess.TimeoutExpired:
        process.kill()
        process.wait()
    except Exception:
        try:
            process.kill()
        except Exception:
            pass


def _cleanup_partial(path: str):
    try:
        os.remove(path)
    except OSError:
        pass


def download_hls(
    playlist_url: str,
    output_path: str,
    referer: str,
    download,
    should_stop: Callable[[], bool],
) -> HlsDownloadResult:
    """Download one HLS playlist without exposing a partial final file."""
    ffmpeg_path = _configured_ffmpeg()
    if not ffmpeg_path:
        return HlsDownloadResult(status="error", error="ffmpeg non disponibile nel container")

    os.makedirs(os.path.dirname(os.path.abspath(output_path)), exist_ok=True)
    partial_path = _partial_path(output_path)
    _cleanup_partial(partial_path)

    command = build_ffmpeg_command(ffmpeg_path, playlist_url, output_path, referer)
    logger.info("Starting HLS download id=%s -> %s", download.id, output_path)
    try:
        process = subprocess.Popen(
            command,
            stdin=subprocess.DEVNULL,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
            bufsize=1,
        )
    except OSError as exc:
        _cleanup_partial(partial_path)
        return HlsDownloadResult(status="error", error=f"impossibile avviare ffmpeg: {exc}")

    stderr_lines: list[str] = []
    stdout_thread = threading.Thread(
        target=_drain_output,
        args=(process.stdout, [], download),
        daemon=True,
    )
    stderr_thread = threading.Thread(
        target=_drain_output,
        args=(process.stderr, stderr_lines, download),
        daemon=True,
    )
    stdout_thread.start()
    stderr_thread.start()

    stopped = False
    while process.poll() is None:
        if should_stop():
            stopped = True
            _terminate_process(process)
            break
        time.sleep(0.1)

    return_code = process.wait()
    stdout_thread.join(timeout=2)
    stderr_thread.join(timeout=2)

    if stopped:
        _cleanup_partial(partial_path)
        return HlsDownloadResult(status="stopped")

    if return_code != 0:
        _cleanup_partial(partial_path)
        error = "; ".join(stderr_lines[-3:]) or f"ffmpeg terminato con codice {return_code}"
        return HlsDownloadResult(status="error", error=error)

    try:
        if os.path.getsize(partial_path) <= 0:
            raise OSError("output ffmpeg vuoto")
        os.replace(partial_path, output_path)
        final_size = os.path.getsize(output_path)
    except OSError as exc:
        _cleanup_partial(partial_path)
        _cleanup_partial(output_path)
        return HlsDownloadResult(status="error", error=f"output HLS non valido: {exc}")

    now = time.time()
    download.last_call = now
    download.last_update = now
    download.last_received = final_size
    download.last_total = final_size
    download.size = final_size
    download.last_percent = 100
    logger.info("Completed HLS download id=%s size=%s", download.id, final_size)
    return HlsDownloadResult(status="completed")

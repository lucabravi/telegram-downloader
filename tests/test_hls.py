import io
from pathlib import Path
from types import SimpleNamespace

from conftest import load_bot_modules


def _download():
    return SimpleNamespace(
        id=1,
        started=0.0,
        last_call=0.0,
        last_update=0.0,
        last_received=0,
        last_total=0,
        last_speed=0,
        last_avg_speed=0,
        last_percent=0,
    )


def test_build_ffmpeg_command_uses_hls_input_and_atomic_partial_output():
    hls = load_bot_modules("download.hls")["download.hls"]

    command = hls.build_ffmpeg_command(
        "/usr/bin/ffmpeg",
        "https://vixcloud.co/playlist/123?token=secret&expires=999",
        "/data/Rick/Season 01/Rick S01E01.mp4",
        "https://vixcloud.co/embed/123",
    )

    assert command[0] == "/usr/bin/ffmpeg"
    assert command[command.index("-i") + 1].startswith("https://vixcloud.co/playlist/123")
    assert command[command.index("-map") + 1] == "0:v:0"
    assert "0:a:0?" in command
    assert command[command.index("-f") + 1] == "mp4"
    assert command[-1] == "/data/Rick/Season 01/Rick S01E01.mp4.streamingcommunity.part"
    assert "-progress" in command
    assert "pipe:1" in command


class _FakeProcess:
    def __init__(self, exit_code):
        self.stdout = io.StringIO("total_size=128\nspeed=1.0x\nprogress=end\n")
        self.stderr = io.StringIO("")
        self.exit_code = exit_code
        self.poll_count = 0
        self.returncode = None
        self.terminated = False

    def poll(self):
        self.poll_count += 1
        if self.poll_count > 1 and self.returncode is None:
            self.returncode = self.exit_code
        return self.returncode

    def wait(self, timeout=None):
        if self.returncode is None:
            self.returncode = self.exit_code
        return self.returncode

    def terminate(self):
        self.terminated = True
        self.returncode = -15

    def kill(self):
        self.returncode = -9


def test_download_hls_renames_only_a_complete_output(monkeypatch, tmp_path):
    hls = load_bot_modules("download.hls")["download.hls"]
    final_path = tmp_path / "episode.mp4"
    process = _FakeProcess(exit_code=0)

    def fake_popen(command, **_kwargs):
        Path(command[-1]).write_bytes(b"complete media")
        return process

    monkeypatch.setattr(hls.shutil, "which", lambda _name: "/usr/bin/ffmpeg")
    monkeypatch.setattr(hls.subprocess, "Popen", fake_popen)

    result = hls.download_hls(
        "https://vixcloud.co/playlist/123",
        str(final_path),
        "https://vixcloud.co/embed/123",
        _download(),
        lambda: False,
    )

    assert result.status == "completed"
    assert final_path.read_bytes() == b"complete media"
    assert not Path(f"{final_path}.streamingcommunity.part").exists()


def test_download_hls_removes_partial_output_when_stopped(monkeypatch, tmp_path):
    hls = load_bot_modules("download.hls")["download.hls"]
    final_path = tmp_path / "episode.mp4"
    process = _FakeProcess(exit_code=0)
    partial_path = Path(f"{final_path}.streamingcommunity.part")

    def fake_popen(command, **_kwargs):
        partial_path.write_bytes(b"partial")
        process.poll_count = 0
        process.returncode = None
        return process

    monkeypatch.setattr(hls.shutil, "which", lambda _name: "/usr/bin/ffmpeg")
    monkeypatch.setattr(hls.subprocess, "Popen", fake_popen)

    result = hls.download_hls(
        "https://vixcloud.co/playlist/123",
        str(final_path),
        "https://vixcloud.co/embed/123",
        _download(),
        lambda: True,
    )

    assert result.status == "stopped"
    assert not final_path.exists()
    assert not partial_path.exists()
    assert process.terminated is True

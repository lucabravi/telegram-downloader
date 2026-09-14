from dataclasses import dataclass
import asyncio
from pyrogram.types import Message

@dataclass
class Download:
    id: int
    filename: str
    filepath: str
    from_message: Message
    added: float
    source: str = "telegram"
    source_url: str | None = None
    multipart_enabled: bool = True
    animeunity_anime_url: str | None = None
    animeunity_host: str | None = None
    animeunity_episode_id: int | None = None
    animeunity_episode_number: str | None = None
    streamingcommunity_title_url: str | None = None
    streamingcommunity_title_id: int | None = None
    streamingcommunity_episode_id: int | None = None
    streamingcommunity_season_number: int | None = None
    streamingcommunity_episode_number: str | None = None
    progress_message: Message | None = None
    progress_message_future: asyncio.Future | None = None
    started: float = 0
    last_update: float = 0
    last_call: float = 0
    size: int = 0
    last_received: int = 0
    last_total: int = 0
    last_speed: float = 0
    last_avg_speed: float = 0
    last_percent: float = 0
    retry_attempts: int = 0
    retrying: bool = False
    retry_warning_sent: bool = False
    next_retry_at: float = 0
    last_error: str | None = None
    finalized: bool = False

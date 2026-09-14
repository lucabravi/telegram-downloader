[Pyrogram Framework]: <https://github.com/pyrogram/pyrogram>
[My Telegram]: <https://my.telegram.org>
[BotFather]: <https://t.me/BotFather>


# Telegram downloader

This is a *simple* bot to download telegram files directly to your own server
without needing to keep telegram open or using telegram-cli, this uses Telegram's
MTProto protocol to download files up to 4GB using the [Pyrogram Framework].

## Setup

To setup this bot on your own server you'll need a Telegram API ID/Hash, it can be
created at [My Telegram] website, do this before continue

If you want to run this bot on a docker server follow [Environment variables](#Environment%20variables)
guide and then [Docker run](#Docker%20run) guide.

## Install dependencies

To install all needed dependencies use pip:

```bash
python3 -m pip install -r ./telegram-downloader/requirements.txt
```

If you have any issue, try to install build-essentials in your system, the `psutil`
lib sometimes needs to be builded locally.

## Environment variables

Observation: *This bot supports dot files (`.env`)*

Now that you've your own ID/Hash it has be passed to `TELEGRAM_API_ID` and
`TELEGRAM_API_HASH` environment variables, you also need to set the bot token(create
one [here][BotFather]) as `BOT_TOKEN`

The default download folder is `/data`, if you want to set another location define that
as `DOWNLOAD_FOLDER`

You also need to set the bot administrator list using `ADMINS`, use spaces to separate
everyone.

The SQLite database is stored at `/db/database_file.db`, so make sure `/db` is a writable
volume when using Docker.

## How it works

- Commands are restricted to users listed in `ADMINS`.
- A virtual filesystem is rooted at `DOWNLOAD_FOLDER` to prevent escaping the download root.
- Downloads are queued and processed up to the configured concurrency.
- Each download updates a single “origin” message on start/finish.
- A single status message per chat summarizes all active downloads.
- AnimeUnity series URLs are supported: send an AnimeUnity `/anime/<id>-<slug>` URL to queue episode downloads into automatic `Anime/Season XX` subfolders.
- StreamingCommunity title and watch URLs are supported: send a `/it/titles/...` or `/it/watch/<id>` URL to queue all available seasons into `Season XX` subfolders.
- The Docker image includes FFmpeg for StreamingCommunity HLS downloads.

## Rate limiting

Telegram rate limits are handled by a shared limiter:
- Local throttling at ~3 messages/second.
- FloodWaits are honored without blocking downloads.
- “Must-send” replies are queued and delivered later if needed.

## Logging

- Download status is printed to console when it updates.

## Running

To run this bot it has to be started as a module, to this use `-m` flag:

```bash
cd telegram-downloader
python3 -m bot
```

When you wanna stop the bot, press CTRL+\\

## Docker run

This bot is so simple that you only need to set some environment variables and mount a
folder inside the container to keep your downloads, for this, use this command replacing
values with your own:

```bash
# Build a docker image to your own server (Dockerfile in repo root)
docker build -t telegram-downloader -f Dockerfile ./telegram-downloader

# Now run this
docker run -d \
    -v /home/$USER/TelegramDB:/db \
    -v /home/$USER/Telegram:/data \
    -e TELEGRAM_API_ID=123456 \
    -e TELEGRAM_API_HASH="yourTelegramAPIHash" \
    -e BOT_TOKEN="yourBotToken" \
    -e ADMINS="@yourTelegramUsername" \
    telegram-downloader
```

## Docker compose run

With docker compose it is even easier to run this bot, just enter you env variables on docker-compose.yml and run

```bash
docker compose build && docker compose up
```

To start the service in deatched mode

```bash
docker compose build && docker compose up -d
```


To stop the service
```bash
docker compose down
```

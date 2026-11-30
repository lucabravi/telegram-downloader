# AGENTS

Bot Telegram in Go che scarica file e serie, con pagina di controllo.

- `main.go`: configurazione, avvio e arresto; qui si collegano le sorgenti alla coda.
- `internal/store`: database SQLite. La tabella `chat` è quella della vecchia versione in Python.
- `internal/folders`: percorsi dentro la cartella dei download. Nessun percorso va usato senza passare da qui.
- `internal/source`: lettura delle pagine di AnimeUnity e StreamingCommunity.
- `internal/links`: dagli indirizzi alla coda, per bot e pagina web; scelta degli episodi e serie seguite.
- `internal/fetch`: scaricamento diretto e HLS con FFmpeg.
- `internal/queue`: coda, tentativi e ripresa.
- `internal/tgram`: collegamento a Telegram con gotd/td.
- `internal/bot`: comandi e messaggi.
- `internal/web`: pagine e API. Lo stile comune viene da `rhapso-ui`.

Note
- I test non usano la rete né credenziali vere: `GOWORK=off go test -race ./...`.
- Un secondo processo con lo stesso `BOT_TOKEN` riceve gli stessi messaggi: non avviarlo accanto a quello in produzione.
- `rhapso-ui` è privato e questo repo è pubblico: `vendor/` resta fuori da git.
- Non salvare mai in git `.env` o `docker-compose.yml`.

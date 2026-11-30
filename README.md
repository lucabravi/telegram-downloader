# Telegram downloader

Bot Telegram, scritto in Go, che salva sul server i file ricevuti e le serie di AnimeUnity e StreamingCommunity. Una pagina web mostra i download in corso, la coda e lo storico, per data o per cartella.

## Come funziona

- Solo gli utenti elencati in `ADMINS` possono usare il bot.
- Ogni chat ha la sua cartella, che non può uscire da `DOWNLOAD_FOLDER`.
- Un indirizzo `/anime/<id>-<nome>` di AnimeUnity mette in coda gli episodi in `Nome/Season XX`, nella lingua del video indicato; uno `/it/titles/...` o `/it/watch/<id>` di StreamingCommunity mette in coda tutte le stagioni, oppure il film.
- Per una serie il bot chiede quali stagioni scaricare; dopo l'indirizzo si può scrivere `S02`, `S01-S03`, `S02E03-E07`, `E5` o `tutto`. Dalla pagina Aggiungi si scelgono anche i singoli episodi.
- Una serie si può seguire, con `/segui` o dalla pagina Aggiungi: ogni 6 ore si cercano gli episodi nuovi. Quelli già usciti non si scaricano.
- Da StreamingCommunity si prendono il video migliore, l'audio italiano se è separato e i sottotitoli italiani, che restano una traccia del file.
- I collegamenti non riusciti restano in Attività, da riprovare o cancellare.
- Con `/autodest` (attivo se non lo si spegne) i collegamenti vanno in `movies`, `series` o `anime`, salvo che la chat sia già in una loro sottocartella.
- Le cartelle create dal bot si possono rinominare dalla Cronologia: i download successivi usano il nuovo nome.
- La coda è nel database: dopo un riavvio i download riprendono. I file Telegram continuano da dove erano arrivati, rifacendo al massimo 64 MiB; gli altri ricominciano.
- Un file Telegram parte solo se sta sul disco insieme a ciò che manca agli altri in corso.
- Un file arriva al suo posto solo quando è completo; prima ha l'estensione `.part`.
- I messaggi ricevuti mentre il bot era spento vengono recuperati.
- La pagina web non ha accesso protetto: va tenuta su una rete fidata.

Lo storico comincia dal primo avvio della versione in Go: prima i download non venivano registrati.

## Variabili d'ambiente

| Nome | Predefinito | Uso |
| --- | --- | --- |
| `TELEGRAM_API_ID`, `TELEGRAM_API_HASH` | obbligatorie | da <https://my.telegram.org> |
| `BOT_TOKEN` | obbligatoria | da [BotFather](https://t.me/BotFather) |
| `ADMINS` | nessuno | amministratori, separati da spazi |
| `DOWNLOAD_FOLDER` | `/data` | cartella dei download |
| `DATABASE_PATH` | `/db/database_file.db` | database; accanto ci sono i file della sessione Telegram |
| `ALLOW_ROOT_FOLDER` | `False` | consente di scaricare nella cartella principale |
| `DOWNLOAD_WORKERS` | `3` | download contemporanei |
| `WEB_PORT` | `8080` | porta della pagina web |
| `FFMPEG_PATH` | `ffmpeg` | programma FFmpeg |
| `MANGA_API_URL` | nessuno | indirizzo interno di RhapsoManga, per l'aspetto condiviso |
| `SUITE_APPS` | nessuno | app della barra laterale, in JSON |

## Avvio

La grafica è nel repo privato `rhapso-ui`; `vendor/` va preparata prima della build e non va pubblicata.

```bash
GOWORK=off GOPRIVATE=github.com/lucabravi go mod vendor
cp .env.example .env
cp docker-compose.example.yml docker-compose.yml
docker compose up -d --build
```

## Test

```bash
GOWORK=off go vet ./... && GOWORK=off go test -race ./...
```

// Package store conserva in SQLite le preferenze delle chat e i download.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// La tabella chat è quella della versione Python: i nomi delle colonne non vanno cambiati.
const schema = `
CREATE TABLE IF NOT EXISTS chat (
    id INTEGER NOT NULL PRIMARY KEY,
    current_dir VARCHAR,
    autofolder BOOLEAN,
    autoname BOOLEAN,
    multipart BOOLEAN DEFAULT 1,
    last_message_id INTEGER,
    last_message_date DATETIME
);

CREATE TABLE IF NOT EXISTS download (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    chat_id INTEGER NOT NULL,
    message_id INTEGER NOT NULL DEFAULT 0,
    notice_id INTEGER NOT NULL DEFAULT 0,
    source TEXT NOT NULL,
    path TEXT NOT NULL,
    payload TEXT NOT NULL DEFAULT '{}',
    state TEXT NOT NULL,
    size INTEGER NOT NULL DEFAULT 0,
    error TEXT NOT NULL DEFAULT '',
    added_at INTEGER NOT NULL,
    started_at INTEGER NOT NULL DEFAULT 0,
    finished_at INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS folder (
    path TEXT NOT NULL PRIMARY KEY,
    parent TEXT NOT NULL,
    name TEXT NOT NULL,
    UNIQUE (parent, name)
);
CREATE TABLE IF NOT EXISTS link (
    address TEXT NOT NULL PRIMARY KEY,
    source TEXT NOT NULL,
    error TEXT NOT NULL,
    at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS follow (
    id TEXT NOT NULL PRIMARY KEY,
    address TEXT NOT NULL,
    source TEXT NOT NULL,
    name TEXT NOT NULL,
    chat_id INTEGER NOT NULL DEFAULT 0,
    dir TEXT NOT NULL,
    multipart BOOLEAN NOT NULL DEFAULT 1,
    seen TEXT NOT NULL DEFAULT '[]',
    error TEXT NOT NULL DEFAULT '',
    checked_at INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS download_state ON download(state, id);
CREATE INDEX IF NOT EXISTS download_message ON download(chat_id, message_id);
`

// State è lo stato di un download.
type State string

const (
	Queued    State = "queued"
	Running   State = "running"
	Completed State = "completed"
	Failed    State = "failed"
	Stopped   State = "stopped"
)

// Source indica da dove arriva il file.
type Source string

const (
	Telegram           Source = "telegram"
	AnimeUnity         Source = "animeunity"
	StreamingCommunity Source = "streamingcommunity"
)

// Payload sono i dati che servono per riprendere il download dopo un riavvio.
type Payload struct {
	Multipart     bool   `json:"multipart,omitempty"`
	URL           string `json:"url,omitempty"`
	PageURL       string `json:"page_url,omitempty"`
	TitleID       int64  `json:"title_id,omitempty"`
	EpisodeID     int64  `json:"episode_id,omitempty"`
	EpisodeNumber string `json:"episode_number,omitempty"`
}

// Download è una riga della coda o della cronologia. NoticeID è il messaggio del bot da aggiornare.
type Download struct {
	ID         int64
	ChatID     int64
	MessageID  int
	NoticeID   int
	Source     Source
	Path       string
	Payload    Payload
	State      State
	Size       int64
	Error      string
	AddedAt    time.Time
	StartedAt  time.Time
	FinishedAt time.Time
}

// Chat sono le preferenze di una chat.
type Chat struct {
	ID         int64
	Dir        string
	AutoFolder bool
	AutoName   bool
	Multipart  bool
	AutoDest   bool // i collegamenti vanno nella cartella del loro tipo
}

// Store è il database.
type Store struct{ db *sql.DB }

// Open apre il database, creando o aggiornando le tabelle.
func Open(path string) (*Store, error) {
	dsn := (&url.URL{Scheme: "file", Opaque: url.PathEscape(path), RawQuery: "_pragma=busy_timeout(10000)"}).String()
	db, err := sql.Open("sqlite", strings.ReplaceAll(dsn, "%2F", "/"))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("database %s: %w", path, err)
	}
	// I database più vecchi non hanno queste colonne.
	for _, name := range []string{"multipart", "autodest"} {
		var columns int
		err = db.QueryRow(`SELECT count(*) FROM pragma_table_info('chat') WHERE name = ?`, name).Scan(&columns)
		if err == nil && columns == 0 {
			_, err = db.Exec(`ALTER TABLE chat ADD COLUMN ` + name + ` BOOLEAN DEFAULT 1`)
		}
		if err != nil {
			db.Close()
			return nil, err
		}
	}
	return &Store{db}, nil
}

// Close chiude il database.
func (s *Store) Close() error { return s.db.Close() }

// Ping verifica che il database risponda.
func (s *Store) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }

// Chat registra il messaggio e restituisce le preferenze della chat, creandole se mancano.
func (s *Store) Chat(ctx context.Context, id int64, messageID int) (Chat, error) {
	_, err := s.db.ExecContext(ctx, `INSERT INTO chat (id, current_dir, autofolder, autoname, multipart, last_message_id, last_message_date)
		VALUES (?, '.', 0, 0, 1, ?, ?)
		ON CONFLICT(id) DO UPDATE SET last_message_id = excluded.last_message_id, last_message_date = excluded.last_message_date`,
		id, messageID, time.Now().Format("2006-01-02 15:04:05.000000"))
	if err != nil {
		return Chat{}, err
	}
	chat := Chat{ID: id}
	err = s.db.QueryRowContext(ctx, `SELECT COALESCE(NULLIF(current_dir, ''), '.'), COALESCE(autofolder, 0), COALESCE(autoname, 0), COALESCE(multipart, 1), COALESCE(autodest, 1)
		FROM chat WHERE id = ?`, id).Scan(&chat.Dir, &chat.AutoFolder, &chat.AutoName, &chat.Multipart, &chat.AutoDest)
	return chat, err
}

// SaveChat salva le preferenze della chat.
func (s *Store) SaveChat(ctx context.Context, chat Chat) error {
	_, err := s.db.ExecContext(ctx, `UPDATE chat SET current_dir = ?, autofolder = ?, autoname = ?, multipart = ?, autodest = ? WHERE id = ?`,
		chat.Dir, chat.AutoFolder, chat.AutoName, chat.Multipart, chat.AutoDest, chat.ID)
	return err
}

// Add mette in coda un download e ne assegna l'ID.
func (s *Store) Add(ctx context.Context, d *Download) error {
	payload, err := json.Marshal(d.Payload)
	if err != nil {
		return err
	}
	d.State, d.AddedAt = Queued, time.Now()
	result, err := s.db.ExecContext(ctx, `INSERT INTO download (chat_id, message_id, notice_id, source, path, payload, state, size, added_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		d.ChatID, d.MessageID, d.NoticeID, d.Source, d.Path, string(payload), d.State, d.Size, d.AddedAt.Unix())
	if err != nil {
		return err
	}
	d.ID, err = result.LastInsertId()
	return err
}

// Save salva lo stato di un download, compreso l'indirizzo aggiornato. NoticeID ha SetNotice.
func (s *Store) Save(ctx context.Context, d Download) error {
	payload, err := json.Marshal(d.Payload)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `UPDATE download SET payload = ?, state = ?, size = ?, error = ?, added_at = ?, started_at = ?, finished_at = ? WHERE id = ?`,
		string(payload), d.State, d.Size, d.Error, d.AddedAt.Unix(), unix(d.StartedAt), unix(d.FinishedAt), d.ID)
	return err
}

// Delete toglie un download.
func (s *Store) Delete(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM download WHERE id = ?`, id)
	return err
}

// SetNotice collega al download il messaggio del bot.
func (s *Store) SetNotice(ctx context.Context, id int64, noticeID int) error {
	_, err := s.db.ExecContext(ctx, `UPDATE download SET notice_id = ? WHERE id = ?`, noticeID, id)
	return err
}

const columns = `SELECT id, chat_id, message_id, notice_id, source, path, payload, state, size, error, added_at, started_at, finished_at FROM download `

// Get restituisce un download, sql.ErrNoRows se non c'è.
func (s *Store) Get(ctx context.Context, id int64) (Download, error) {
	found, err := s.list(ctx, columns+`WHERE id = ?`, id)
	if err == nil && len(found) == 0 {
		err = sql.ErrNoRows
	}
	if err != nil {
		return Download{}, err
	}
	return found[0], nil
}

// Resume rimette in coda i download interrotti e restituisce la coda.
func (s *Store) Resume(ctx context.Context) ([]Download, error) {
	if _, err := s.db.ExecContext(ctx, `UPDATE download SET state = 'queued', started_at = 0 WHERE state = 'running'`); err != nil {
		return nil, err
	}
	return s.list(ctx, columns+`WHERE state = 'queued' ORDER BY id`)
}

// Known indica se il file di quel messaggio è già stato preso in carico: Telegram può consegnare
// due volte lo stesso messaggio dopo una riconnessione.
func (s *Store) Known(ctx context.Context, chatID int64, messageID int) (bool, error) {
	var found int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM download WHERE chat_id = ? AND message_id = ? AND source = ? LIMIT 1`, chatID, messageID, Telegram).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// Filter sceglie le righe della cronologia.
type Filter struct {
	State  State
	Source Source
	Query  string
	Folder *string // solo i file di questa cartella, escluse le sottocartelle; "" è la principale
	Limit  int
	Offset int
}

// folderOf è la cartella di un percorso: la parte fino all'ultima barra, barra compresa.
const folderOf = `rtrim(path, replace(path, '/', ''))`

func (f Filter) where() (string, []any) {
	where, args := ` WHERE state IN ('completed', 'failed', 'stopped')`, []any{}
	if f.State != "" {
		where, args = where+` AND state = ?`, append(args, f.State)
	}
	if f.Source != "" {
		where, args = where+` AND source = ?`, append(args, f.Source)
	}
	if f.Query != "" {
		escaped := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(f.Query)
		where, args = where+` AND path LIKE ? ESCAPE '\'`, append(args, "%"+escaped+"%")
	}
	if f.Folder != nil {
		folder := *f.Folder
		if folder != "" {
			folder += "/"
		}
		where, args = where+` AND `+folderOf+` = ?`, append(args, folder)
	}
	return where, args
}

// History restituisce i download conclusi, dal più recente, e quanti sono in tutto.
func (s *Store) History(ctx context.Context, f Filter) ([]Download, int, error) {
	where, args := f.where()
	var total int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM download`+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	found, err := s.list(ctx, columns+where+` ORDER BY finished_at DESC, id DESC LIMIT ? OFFSET ?`, append(args, f.Limit, f.Offset)...)
	return found, total, err
}

// Folder riassume i download conclusi di una cartella, escluse le sottocartelle.
type Folder struct {
	Path   string
	Count  int
	Failed int
	Bytes  int64
	Last   time.Time
}

// Folders restituisce le cartelle dei download conclusi.
func (s *Store) Folders(ctx context.Context, f Filter) ([]Folder, error) {
	where, args := f.where()
	rows, err := s.db.QueryContext(ctx, `SELECT `+folderOf+` AS folder, count(*), sum(state = 'failed'),
		COALESCE(sum(CASE WHEN state = 'completed' THEN size END), 0), max(finished_at) FROM download`+where+` GROUP BY folder ORDER BY folder`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	found := []Folder{}
	for rows.Next() {
		var folder Folder
		var last int64
		if err := rows.Scan(&folder.Path, &folder.Count, &folder.Failed, &folder.Bytes, &last); err != nil {
			return nil, err
		}
		folder.Path, folder.Last = strings.TrimSuffix(folder.Path, "/"), moment(last)
		found = append(found, folder)
	}
	return found, rows.Err()
}

// Totals conta i download conclusi e i byte scaricati da since in poi.
func (s *Store) Totals(ctx context.Context, since time.Time) (completed, failed int, bytes int64, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT COALESCE(sum(state = 'completed'), 0), COALESCE(sum(state = 'failed'), 0),
		COALESCE(sum(CASE WHEN state = 'completed' THEN size END), 0) FROM download WHERE finished_at >= ?`, since.Unix()).Scan(&completed, &failed, &bytes)
	return
}

// AutoFolder restituisce la cartella che il bot usa per name dentro parent: il nome può essere
// stato cambiato dopo. Restituisce "" se il bot non ne ha ancora una.
func (s *Store) AutoFolder(ctx context.Context, parent, name string) (path string, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT path FROM folder WHERE parent = ? AND name = ?`, parent, name).Scan(&path)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return path, err
}

// AddAutoFolder registra una cartella creata dal bot.
func (s *Store) AddAutoFolder(ctx context.Context, parent, name, path string) error {
	_, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO folder (path, parent, name) VALUES (?, ?, ?)`, path, parent, name)
	return err
}

// AutoFolders elenca le cartelle create dal bot.
func (s *Store) AutoFolders(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT path FROM folder ORDER BY path`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	found := []string{}
	for rows.Next() {
		var path string
		if err := rows.Scan(&path); err != nil {
			return nil, err
		}
		found = append(found, path)
	}
	return found, rows.Err()
}

// RenameFolder sposta tutto ciò che sta in una cartella: download, preferenze e sottocartelle.
func (s *Store) RenameFolder(ctx context.Context, from, to string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, column := range [][2]string{{"download", "path"}, {"chat", "current_dir"}, {"folder", "path"}, {"folder", "parent"}, {"follow", "dir"}} {
		query := strings.NewReplacer("{t}", column[0], "{c}", column[1]).Replace(
			`UPDATE {t} SET {c} = ?1 || substr({c}, length(?2) + 1) WHERE {c} = ?2 OR substr({c}, 1, length(?2) + 1) = ?2 || '/'`)
		if _, err := tx.ExecContext(ctx, query, to, from); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) list(ctx context.Context, query string, args ...any) ([]Download, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	found := []Download{}
	for rows.Next() {
		var d Download
		var payload string
		var added, started, finished int64
		if err := rows.Scan(&d.ID, &d.ChatID, &d.MessageID, &d.NoticeID, &d.Source, &d.Path, &payload, &d.State, &d.Size, &d.Error, &added, &started, &finished); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(payload), &d.Payload); err != nil {
			return nil, fmt.Errorf("download %d: %w", d.ID, err)
		}
		d.AddedAt, d.StartedAt, d.FinishedAt = moment(added), moment(started), moment(finished)
		found = append(found, d)
	}
	return found, rows.Err()
}

func unix(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}

func moment(seconds int64) time.Time {
	if seconds == 0 {
		return time.Time{}
	}
	return time.Unix(seconds, 0)
}

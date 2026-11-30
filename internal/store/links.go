package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"
)

// Link è un collegamento che non si è riusciti a leggere.
type Link struct {
	Address string
	Source  Source
	Error   string
	At      time.Time
}

// AddLink registra l'errore di un collegamento, al posto di quello precedente.
func (s *Store) AddLink(ctx context.Context, l Link) error {
	_, err := s.db.ExecContext(ctx, `INSERT OR REPLACE INTO link (address, source, error, at) VALUES (?, ?, ?, ?)`, l.Address, l.Source, l.Error, time.Now().Unix())
	return err
}

// DeleteLink toglie l'errore di un collegamento.
func (s *Store) DeleteLink(ctx context.Context, address string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM link WHERE address = ?`, address)
	return err
}

// Links elenca i collegamenti con errori, dal più recente.
func (s *Store) Links(ctx context.Context) ([]Link, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT address, source, error, at FROM link ORDER BY at DESC, address`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	found := []Link{}
	for rows.Next() {
		var l Link
		var at int64
		if err := rows.Scan(&l.Address, &l.Source, &l.Error, &at); err != nil {
			return nil, err
		}
		l.At = moment(at)
		found = append(found, l)
	}
	return found, rows.Err()
}

// Follow è una serie seguita. Seen sono gli episodi da non scaricare più; ChatID è 0 se è stata
// aggiunta dalla pagina web.
type Follow struct {
	ID        string
	Address   string
	Source    Source
	Name      string
	ChatID    int64
	Dir       string
	Multipart bool
	Seen      []string
	Error     string
	CheckedAt time.Time
}

// AddFollow segue una serie. Se è già seguita ne conserva gli episodi visti.
func (s *Store) AddFollow(ctx context.Context, f Follow) error {
	seen, err := json.Marshal(f.Seen)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO follow (id, address, source, name, chat_id, dir, multipart, seen, checked_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET address = excluded.address, name = excluded.name, chat_id = excluded.chat_id, dir = excluded.dir,
		multipart = excluded.multipart, error = ''`,
		f.ID, f.Address, f.Source, f.Name, f.ChatID, f.Dir, f.Multipart, string(seen), time.Now().Unix())
	return err
}

// MoveFollow aggiorna l'indirizzo di una serie seguita: i siti cambiano dominio.
func (s *Store) MoveFollow(ctx context.Context, id, address string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE follow SET address = ?, error = '' WHERE id = ? AND address <> ?`, address, id, address)
	return err
}

// SaveCheck salva l'esito di un controllo.
func (s *Store) SaveCheck(ctx context.Context, f Follow) error {
	seen, err := json.Marshal(f.Seen)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `UPDATE follow SET seen = ?, error = ?, checked_at = ? WHERE id = ?`, string(seen), f.Error, time.Now().Unix(), f.ID)
	return err
}

// Unfollow smette di seguire una serie; restituisce false se non era seguita.
func (s *Store) Unfollow(ctx context.Context, id string) (bool, error) {
	result, err := s.db.ExecContext(ctx, `DELETE FROM follow WHERE id = ?`, id)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	return count > 0, err
}

// Follow restituisce una serie seguita, sql.ErrNoRows se non c'è.
func (s *Store) Follow(ctx context.Context, id string) (Follow, error) {
	found, err := s.follows(ctx, `WHERE id = ?`, id)
	if err == nil && len(found) == 0 {
		err = sql.ErrNoRows
	}
	if err != nil {
		return Follow{}, err
	}
	return found[0], nil
}

// Follows elenca le serie seguite.
func (s *Store) Follows(ctx context.Context) ([]Follow, error) {
	return s.follows(ctx, `ORDER BY name COLLATE NOCASE, id`)
}

func (s *Store) follows(ctx context.Context, rest string, args ...any) ([]Follow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, address, source, name, chat_id, dir, multipart, seen, error, checked_at FROM follow `+rest, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	found := []Follow{}
	for rows.Next() {
		var f Follow
		var seen string
		var checked int64
		if err := rows.Scan(&f.ID, &f.Address, &f.Source, &f.Name, &f.ChatID, &f.Dir, &f.Multipart, &seen, &f.Error, &checked); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(seen), &f.Seen); err != nil {
			return nil, fmt.Errorf("serie seguita %s: %w", f.ID, err)
		}
		f.CheckedAt = moment(checked)
		found = append(found, f)
	}
	return found, rows.Err()
}

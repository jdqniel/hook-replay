// Package store persists captured webhooks and the responses they received in
// a SQLite database.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite" // pure-Go driver, no CGO
)

// ErrNotFound is returned when no row matches.
var ErrNotFound = errors.New("not found")

const schemaVersion = 1

// AUTOINCREMENT keeps ids from being reused after a clear, so "#12" always
// means the same webhook.
const schema = `
CREATE TABLE requests (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	received_at  INTEGER NOT NULL, -- unix milliseconds
	method       TEXT NOT NULL,
	host         TEXT NOT NULL,
	path         TEXT NOT NULL, -- as sent, still percent-encoded
	query        TEXT NOT NULL,
	headers      TEXT NOT NULL,
	body         BLOB NOT NULL,
	content_type TEXT NOT NULL,
	tag          TEXT NOT NULL
);
CREATE TABLE attempts (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	request_id  INTEGER NOT NULL REFERENCES requests(id) ON DELETE CASCADE,
	kind        TEXT NOT NULL,
	created_at  INTEGER NOT NULL,
	target_url  TEXT NOT NULL,
	status      INTEGER NOT NULL, -- 0 when no response arrived
	headers     TEXT NOT NULL,
	body        BLOB NOT NULL,
	duration_ms INTEGER NOT NULL,
	error       TEXT NOT NULL
);
CREATE INDEX attempts_request ON attempts(request_id, id);
`

// Request is a captured webhook.
type Request struct {
	ID          int64
	ReceivedAt  time.Time
	Method      string
	Host        string
	Path        string // percent-encoded, as received
	Query       string // raw, without "?"
	Headers     http.Header
	Body        []byte
	ContentType string
	Tag         string
}

// URI returns the path and query as they appeared on the request line.
func (r *Request) URI() string {
	if r.Query == "" {
		return r.Path
	}
	return r.Path + "?" + r.Query
}

// Kind says what caused an Attempt.
type Kind string

// Attempt kinds.
const (
	Forward Kind = "forward" // live, while the webhook was being captured
	Replay  Kind = "replay"
)

// Attempt is one delivery of a captured webhook to a target.
type Attempt struct {
	ID        int64
	RequestID int64
	Kind      Kind
	CreatedAt time.Time
	TargetURL string
	Status    int // 0 when no response arrived; Error says why
	Headers   http.Header
	Body      []byte
	Duration  time.Duration
	Error     string
}

// Summary is a Request without its headers and body.
type Summary struct {
	ID          int64     `json:"id"`
	ReceivedAt  time.Time `json:"received_at"`
	Method      string    `json:"method"`
	Path        string    `json:"path"`
	Query       string    `json:"query,omitempty"`
	ContentType string    `json:"content_type,omitempty"`
	Tag         string    `json:"tag,omitempty"`
	Size        int64     `json:"size"`
	Attempts    int       `json:"attempts"`
	LastStatus  int       `json:"last_status,omitempty"`
}

// Filter narrows List. Zero values match everything.
type Filter struct {
	Limit  int
	Tag    string
	Method string
	Path   string // substring
}

// Store is safe for concurrent use.
type Store struct {
	db *sql.DB
}

// Open opens the database at path, creating it if needed.
func Open(path string) (*Store, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o700); err != nil {
		return nil, err
	}
	// Webhooks carry signatures and personal data: create the file private
	// before SQLite does. The WAL files inherit its mode.
	f, err := os.OpenFile(abs, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}

	db, err := sql.Open("sqlite", dsn(abs))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return s, nil
}

func dsn(abs string) string {
	p := filepath.ToSlash(abs)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p // Windows drive letter
	}
	q := url.Values{
		"_pragma": {"busy_timeout(5000)", "journal_mode(WAL)", "foreign_keys(1)"},
		"_txlock": {"immediate"},
	}
	return (&url.URL{Scheme: "file", Path: p, RawQuery: q.Encode()}).String()
}

func (s *Store) migrate() error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var version int
	if err := tx.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	switch {
	case version == schemaVersion:
		return nil
	case version > schemaVersion:
		return errors.New("database was created by a newer hook-replay")
	}
	if _, err := tx.Exec(schema); err != nil {
		return err
	}
	if _, err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", schemaVersion)); err != nil {
		return err
	}
	return tx.Commit()
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// AddRequest saves r and sets its ID.
func (s *Store) AddRequest(ctx context.Context, r *Request) error {
	headers, err := json.Marshal(r.Headers)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO requests (received_at, method, host, path, query, headers, body, content_type, tag)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.ReceivedAt.UnixMilli(), r.Method, r.Host, r.Path, r.Query, string(headers), blob(r.Body), r.ContentType, r.Tag)
	if err != nil {
		return err
	}
	r.ID, err = res.LastInsertId()
	return err
}

// AddAttempt saves a and sets its ID.
func (s *Store) AddAttempt(ctx context.Context, a *Attempt) error {
	headers, err := json.Marshal(a.Headers)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO attempts (request_id, kind, created_at, target_url, status, headers, body, duration_ms, error)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		a.RequestID, string(a.Kind), a.CreatedAt.UnixMilli(), a.TargetURL, a.Status, string(headers), blob(a.Body), a.Duration.Milliseconds(), a.Error)
	if err != nil {
		return err
	}
	a.ID, err = res.LastInsertId()
	return err
}

// blob keeps an empty body from being stored as NULL.
func blob(b []byte) []byte {
	if b == nil {
		return []byte{}
	}
	return b
}

const requestColumns = `id, received_at, method, host, path, query, headers, body, content_type, tag`

// Request returns the webhook with the given id.
func (s *Store) Request(ctx context.Context, id int64) (*Request, error) {
	return scanRequest(s.db.QueryRowContext(ctx, `SELECT `+requestColumns+` FROM requests WHERE id = ?`, id))
}

// LastRequest returns the most recently captured webhook.
func (s *Store) LastRequest(ctx context.Context) (*Request, error) {
	return scanRequest(s.db.QueryRowContext(ctx, `SELECT `+requestColumns+` FROM requests ORDER BY id DESC LIMIT 1`))
}

func scanRequest(row *sql.Row) (*Request, error) {
	var (
		r       Request
		at      int64
		headers string
	)
	err := row.Scan(&r.ID, &at, &r.Method, &r.Host, &r.Path, &r.Query, &headers, &r.Body, &r.ContentType, &r.Tag)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	r.ReceivedAt = time.UnixMilli(at)
	if err := json.Unmarshal([]byte(headers), &r.Headers); err != nil {
		return nil, fmt.Errorf("headers of #%d: %w", r.ID, err)
	}
	return &r, nil
}

const attemptColumns = `id, request_id, kind, created_at, target_url, status, headers, body, duration_ms, error`

// LastAttempt returns the latest delivery of a webhook, failed or not.
func (s *Store) LastAttempt(ctx context.Context, requestID int64) (*Attempt, error) {
	return scanAttempt(s.db.QueryRowContext(ctx,
		`SELECT `+attemptColumns+` FROM attempts WHERE request_id = ? ORDER BY id DESC LIMIT 1`, requestID))
}

// OriginalResponse returns the first delivery that got a response: the live
// forward when there was one, otherwise the first successful replay.
func (s *Store) OriginalResponse(ctx context.Context, requestID int64) (*Attempt, error) {
	return scanAttempt(s.db.QueryRowContext(ctx,
		`SELECT `+attemptColumns+` FROM attempts WHERE request_id = ? AND status > 0 ORDER BY id LIMIT 1`, requestID))
}

func scanAttempt(row *sql.Row) (*Attempt, error) {
	var (
		a       Attempt
		at, ms  int64
		headers string
	)
	err := row.Scan(&a.ID, &a.RequestID, &a.Kind, &at, &a.TargetURL, &a.Status, &headers, &a.Body, &ms, &a.Error)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	a.CreatedAt = time.UnixMilli(at)
	a.Duration = time.Duration(ms) * time.Millisecond
	if err := json.Unmarshal([]byte(headers), &a.Headers); err != nil {
		return nil, fmt.Errorf("response headers of #%d: %w", a.RequestID, err)
	}
	return &a, nil
}

// List returns matching webhooks, newest first.
func (s *Store) List(ctx context.Context, f Filter) ([]Summary, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, received_at, method, path, query, content_type, tag, length(body),
			(SELECT count(*) FROM attempts WHERE request_id = r.id),
			coalesce((SELECT status FROM attempts WHERE request_id = r.id ORDER BY id DESC LIMIT 1), 0)
		FROM requests r
		WHERE (?1 = '' OR tag = ?1)
			AND (?2 = '' OR method = upper(?2))
			AND (?3 = '' OR instr(path, ?3) > 0)
		ORDER BY id DESC LIMIT ?4`, f.Tag, f.Method, f.Path, f.Limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	list := []Summary{}
	for rows.Next() {
		var (
			m  Summary
			at int64
		)
		if err := rows.Scan(&m.ID, &at, &m.Method, &m.Path, &m.Query, &m.ContentType, &m.Tag, &m.Size, &m.Attempts, &m.LastStatus); err != nil {
			return nil, err
		}
		m.ReceivedAt = time.UnixMilli(at)
		list = append(list, m)
	}
	return list, rows.Err()
}

// CountBefore returns how many webhooks were received before t.
func (s *Store) CountBefore(ctx context.Context, t time.Time) (int64, error) {
	var n int64
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM requests WHERE received_at < ?`, t.UnixMilli()).Scan(&n)
	return n, err
}

// DeleteBefore deletes webhooks received before t, with their attempts.
func (s *Store) DeleteBefore(ctx context.Context, t time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM requests WHERE received_at < ?`, t.UnixMilli())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

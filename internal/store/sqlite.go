package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/fingergohappy/siligod/internal/protocol"
	_ "modernc.org/sqlite"
)

// ErrNotFound is returned when a requested entity does not exist in storage.
var ErrNotFound = errors.New("not found")

// Store persists monotonic event logs, sessions, timeline items, approvals, questions, media, and push tokens.
type Store struct {
	db   *sql.DB
	path string
}

// Open initializes (or opens) a SQLite database in WAL mode using the pure-Go modernc.org/sqlite driver.
func Open(path string) (*Store, error) {
	if path != ":memory:" {
		if dir := filepath.Dir(path); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, fmt.Errorf("create db directory: %w", err)
			}
		}
	}

	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	// Single connection eliminates SQLITE_BUSY write contention and guarantees clean concurrency under -race.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	pragmas := []string{
		"PRAGMA journal_mode=WAL;",
		"PRAGMA synchronous=NORMAL;",
		"PRAGMA busy_timeout=5000;",
		"PRAGMA foreign_keys=ON;",
	}
	for _, p := range pragmas {
		if _, err := db.Exec(p); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("exec %s: %w", p, err)
		}
	}

	s := &Store{db: db, path: path}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// Path returns the filesystem path (or ":memory:") used to open the SQLite database.
func (s *Store) Path() string {
	if s == nil {
		return ""
	}
	return s.path
}

// Close releases the underlying SQLite database handle.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// JournalMode returns the active SQLite journal_mode pragma (for diagnostics/tests).
func (s *Store) JournalMode(ctx context.Context) (string, error) {
	var mode string
	if err := s.db.QueryRowContext(ctx, "PRAGMA journal_mode;").Scan(&mode); err != nil {
		return "", err
	}
	return mode, nil
}

func (s *Store) migrate() error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS events (
			seq INTEGER PRIMARY KEY AUTOINCREMENT,
			ts TEXT NOT NULL,
			type TEXT NOT NULL,
			session_id TEXT NOT NULL DEFAULT '',
			payload_json TEXT NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS sessions (
			id TEXT PRIMARY KEY,
			data_json TEXT NOT NULL,
			updated_at TEXT NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS timeline_items (
			id TEXT PRIMARY KEY,
			session_id TEXT NOT NULL,
			seq_order INTEGER NOT NULL,
			ts TEXT NOT NULL,
			data_json TEXT NOT NULL
		);`,
		`CREATE INDEX IF NOT EXISTS idx_timeline_session_order ON timeline_items(session_id, seq_order);`,
		`CREATE TABLE IF NOT EXISTS approvals (
			perm_id TEXT PRIMARY KEY,
			session_id TEXT NOT NULL,
			status TEXT NOT NULL,
			data_json TEXT NOT NULL,
			updated_at TEXT NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS questions (
			ask_id TEXT PRIMARY KEY,
			session_id TEXT NOT NULL,
			status TEXT NOT NULL,
			data_json TEXT NOT NULL,
			updated_at TEXT NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS devices (
			device_id TEXT PRIMARY KEY,
			data_json TEXT NOT NULL,
			updated_at TEXT NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS media (
			id TEXT PRIMARY KEY,
			session_id TEXT NOT NULL,
			direction TEXT NOT NULL,
			storage_path TEXT NOT NULL,
			data_json TEXT NOT NULL,
			created_at TEXT NOT NULL
		);`,
		`CREATE INDEX IF NOT EXISTS idx_media_session ON media(session_id);`,
		`CREATE TABLE IF NOT EXISTS meta (
			key TEXT PRIMARY KEY,
			value TEXT NOT NULL
		);`,
	}
	for _, stmt := range stmts {
		if _, err := s.db.Exec(stmt); err != nil {
			return fmt.Errorf("migrate schema: %w", err)
		}
	}
	return nil
}

// AppendEvent persists a durable event with a monotonically increasing seq assigned by SQLite.
func (s *Store) AppendEvent(ctx context.Context, evType, sessionID string, payload any) (protocol.EventEnvelope, error) {
	var raw []byte
	var err error
	if payload == nil {
		raw = []byte("{}")
	} else if existing, ok := payload.(json.RawMessage); ok {
		raw = existing
	} else {
		raw, err = json.Marshal(payload)
		if err != nil {
			return protocol.EventEnvelope{}, fmt.Errorf("marshal event payload: %w", err)
		}
	}

	ts := time.Now().UTC().Format(time.RFC3339)
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO events (ts, type, session_id, payload_json) VALUES (?, ?, ?, ?)`,
		ts, evType, sessionID, string(raw),
	)
	if err != nil {
		return protocol.EventEnvelope{}, fmt.Errorf("insert event: %w", err)
	}
	seq, err := res.LastInsertId()
	if err != nil {
		return protocol.EventEnvelope{}, fmt.Errorf("event last insert id: %w", err)
	}
	return protocol.EventEnvelope{
		Seq:       seq,
		TS:        ts,
		Type:      evType,
		SessionID: sessionID,
		Payload:   json.RawMessage(raw),
	}, nil
}

// SeqBounds returns the minimum retained sequence number and the latest sequence number.
func (s *Store) SeqBounds(ctx context.Context) (minRetainedSeq int64, latestSeq int64, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT COALESCE(MIN(seq), 0), COALESCE(MAX(seq), 0) FROM events`).
		Scan(&minRetainedSeq, &latestSeq)
	return minRetainedSeq, latestSeq, err
}

// EventsSince returns persisted events strictly newer than afterSeq up to limit.
func (s *Store) EventsSince(ctx context.Context, afterSeq int64, limit int) (
	events []protocol.EventEnvelope,
	latestSeq int64,
	minRetainedSeq int64,
	hasMore bool,
	resyncRequired bool,
	err error,
) {
	if limit <= 0 {
		limit = 200
	}
	if limit > 1000 {
		limit = 1000
	}
	events = []protocol.EventEnvelope{}

	minRetainedSeq, latestSeq, err = s.SeqBounds(ctx)
	if err != nil {
		return events, 0, 0, false, false, err
	}
	if latestSeq == 0 {
		if afterSeq > 0 {
			return events, 0, 0, false, true, nil
		}
		return events, 0, 0, false, false, nil
	}
	if afterSeq > latestSeq {
		return events, latestSeq, minRetainedSeq, false, true, nil
	}
	if minRetainedSeq > 1 && afterSeq > 0 && afterSeq < minRetainedSeq-1 {
		return events, latestSeq, minRetainedSeq, false, true, nil
	}

	rows, err := s.db.QueryContext(ctx,
		`SELECT seq, ts, type, session_id, payload_json FROM events WHERE seq > ? ORDER BY seq ASC LIMIT ?`,
		afterSeq, limit+1,
	)
	if err != nil {
		return events, latestSeq, minRetainedSeq, false, false, err
	}
	defer rows.Close()

	for rows.Next() {
		var ev protocol.EventEnvelope
		var payloadStr string
		if err := rows.Scan(&ev.Seq, &ev.TS, &ev.Type, &ev.SessionID, &payloadStr); err != nil {
			return events, latestSeq, minRetainedSeq, false, false, err
		}
		ev.Payload = json.RawMessage(payloadStr)
		events = append(events, ev)
	}
	if err := rows.Err(); err != nil {
		return events, latestSeq, minRetainedSeq, false, false, err
	}
	if len(events) > limit {
		hasMore = true
		events = events[:limit]
	}
	return events, latestSeq, minRetainedSeq, hasMore, false, nil
}

// PruneEvents deletes the oldest events so that at most keepLast rows remain.
func (s *Store) PruneEvents(ctx context.Context, keepLast int) (int64, error) {
	if keepLast <= 0 {
		return 0, nil
	}
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM events WHERE seq NOT IN (SELECT seq FROM events ORDER BY seq DESC LIMIT ?)`,
		keepLast,
	)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// UpsertSession inserts or updates a session snapshot.
func (s *Store) UpsertSession(ctx context.Context, sess protocol.AgentSession) error {
	if sess.Queue == nil {
		sess.Queue = []protocol.QueuedPrompt{}
	}
	if sess.Quotas == nil {
		sess.Quotas = []protocol.QuotaWindow{}
	}
	raw, err := json.Marshal(sess)
	if err != nil {
		return err
	}
	updatedAt := sess.UpdatedAt
	if updatedAt == "" {
		updatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO sessions (id, data_json, updated_at) VALUES (?, ?, ?)
		 ON CONFLICT(id) DO UPDATE SET data_json=excluded.data_json, updated_at=excluded.updated_at`,
		sess.ID, string(raw), updatedAt,
	)
	return err
}

// GetSession retrieves one session by ID.
func (s *Store) GetSession(ctx context.Context, id string) (protocol.AgentSession, error) {
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT data_json FROM sessions WHERE id = ?`, id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return protocol.AgentSession{}, ErrNotFound
	}
	if err != nil {
		return protocol.AgentSession{}, err
	}
	var sess protocol.AgentSession
	if err := json.Unmarshal([]byte(raw), &sess); err != nil {
		return protocol.AgentSession{}, err
	}
	if sess.Queue == nil {
		sess.Queue = []protocol.QueuedPrompt{}
	}
	if sess.Quotas == nil {
		sess.Quotas = []protocol.QuotaWindow{}
	}
	return sess, nil
}

// ListSessions returns all persisted sessions ordered by updated_at descending.
func (s *Store) ListSessions(ctx context.Context) ([]protocol.AgentSession, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT data_json FROM sessions ORDER BY updated_at DESC, id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []protocol.AgentSession{}
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var sess protocol.AgentSession
		if err := json.Unmarshal([]byte(raw), &sess); err != nil {
			return nil, err
		}
		if sess.Queue == nil {
			sess.Queue = []protocol.QueuedPrompt{}
		}
		if sess.Quotas == nil {
			sess.Quotas = []protocol.QuotaWindow{}
		}
		out = append(out, sess)
	}
	return out, rows.Err()
}

// DeleteSession removes a session and its associated timeline, approvals, and questions.
func (s *Store) DeleteSession(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE id = ?`, id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	_, _ = s.db.ExecContext(ctx, `DELETE FROM timeline_items WHERE session_id = ?`, id)
	_, _ = s.db.ExecContext(ctx, `DELETE FROM approvals WHERE session_id = ?`, id)
	_, _ = s.db.ExecContext(ctx, `DELETE FROM questions WHERE session_id = ?`, id)
	_, _ = s.db.ExecContext(ctx, `DELETE FROM media WHERE session_id = ?`, id)
	return nil
}

// AppendTimelineItem inserts (or updates) a timeline item for a session preserving insertion order.
func (s *Store) AppendTimelineItem(ctx context.Context, sessionID string, item protocol.TimelineItem) error {
	if item.TS == "" {
		item.TS = time.Now().UTC().Format(time.RFC3339)
	}
	raw, err := json.Marshal(item)
	if err != nil {
		return err
	}

	var existingOrder int64
	err = s.db.QueryRowContext(ctx, `SELECT seq_order FROM timeline_items WHERE id = ?`, item.ID).Scan(&existingOrder)
	if err == nil {
		_, err = s.db.ExecContext(ctx,
			`UPDATE timeline_items SET ts = ?, data_json = ? WHERE id = ?`,
			item.TS, string(raw), item.ID,
		)
		return err
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}

	var nextOrder int64
	if err := s.db.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(seq_order), 0) + 1 FROM timeline_items WHERE session_id = ?`,
		sessionID,
	).Scan(&nextOrder); err != nil {
		return err
	}

	_, err = s.db.ExecContext(ctx,
		`INSERT INTO timeline_items (id, session_id, seq_order, ts, data_json) VALUES (?, ?, ?, ?, ?)`,
		item.ID, sessionID, nextOrder, item.TS, string(raw),
	)
	return err
}

// PrependTimelineItems inserts historical items strictly older than any existing items
// for sessionID, preserving their chronological slice order and ignoring already-existing IDs.
func (s *Store) PrependTimelineItems(ctx context.Context, sessionID string, items []protocol.TimelineItem) error {
	if len(items) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var minOrder int64
	if err := tx.QueryRowContext(ctx,
		`SELECT COALESCE(MIN(seq_order), 1) FROM timeline_items WHERE session_id = ?`,
		sessionID,
	).Scan(&minOrder); err != nil {
		return err
	}

	startOrder := minOrder - int64(len(items))
	for i, item := range items {
		if item.TS == "" {
			item.TS = time.Now().UTC().Format(time.RFC3339)
		}
		raw, err := json.Marshal(item)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT OR IGNORE INTO timeline_items (id, session_id, seq_order, ts, data_json) VALUES (?, ?, ?, ?, ?)`,
			item.ID, sessionID, startOrder+int64(i), item.TS, string(raw),
		); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ReplaceHistoryTimelineItems atomically replaces any previous "hist-%" backfill rows
// for sessionID while preserving all live items, inserting the fresh historical items
// strictly before the earliest live item in chronological order.
func (s *Store) ReplaceHistoryTimelineItems(ctx context.Context, sessionID string, items []protocol.TimelineItem) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx,
		`DELETE FROM timeline_items WHERE session_id = ? AND id LIKE 'hist-%'`,
		sessionID,
	); err != nil {
		return err
	}

	if len(items) == 0 {
		return tx.Commit()
	}

	var minOrder int64
	if err := tx.QueryRowContext(ctx,
		`SELECT COALESCE(MIN(seq_order), 1) FROM timeline_items WHERE session_id = ?`,
		sessionID,
	).Scan(&minOrder); err != nil {
		return err
	}

	startOrder := minOrder - int64(len(items))
	for i, item := range items {
		if item.TS == "" {
			item.TS = time.Now().UTC().Format(time.RFC3339)
		}
		raw, err := json.Marshal(item)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT OR IGNORE INTO timeline_items (id, session_id, seq_order, ts, data_json) VALUES (?, ?, ?, ?, ?)`,
			item.ID, sessionID, startOrder+int64(i), item.TS, string(raw),
		); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ListTimelineItems returns up to limit timeline items in chronological ascending order.
// When beforeID is non-empty, only items strictly older than beforeID are returned.
func (s *Store) ListTimelineItems(ctx context.Context, sessionID, beforeID string, limit int) ([]protocol.TimelineItem, bool, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 500 {
		limit = 500
	}

	var rows *sql.Rows
	var err error
	if beforeID != "" {
		var anchor int64
		err = s.db.QueryRowContext(ctx,
			`SELECT seq_order FROM timeline_items WHERE session_id = ? AND id = ?`,
			sessionID, beforeID,
		).Scan(&anchor)
		if errors.Is(err, sql.ErrNoRows) {
			return []protocol.TimelineItem{}, false, nil
		}
		if err != nil {
			return nil, false, err
		}
		rows, err = s.db.QueryContext(ctx,
			`SELECT data_json FROM timeline_items WHERE session_id = ? AND seq_order < ? ORDER BY seq_order DESC LIMIT ?`,
			sessionID, anchor, limit+1,
		)
	} else {
		rows, err = s.db.QueryContext(ctx,
			`SELECT data_json FROM timeline_items WHERE session_id = ? ORDER BY seq_order DESC LIMIT ?`,
			sessionID, limit+1,
		)
	}
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()

	items := []protocol.TimelineItem{}
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, false, err
		}
		var item protocol.TimelineItem
		if err := json.Unmarshal([]byte(raw), &item); err != nil {
			return nil, false, err
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}

	hasMore := false
	if len(items) > limit {
		hasMore = true
		items = items[:limit]
	}
	slices.Reverse(items)
	return items, hasMore, nil
}

// UpsertApproval inserts or updates a PendingApproval record.
func (s *Store) UpsertApproval(ctx context.Context, ap protocol.PendingApproval) error {
	raw, err := json.Marshal(ap)
	if err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO approvals (perm_id, session_id, status, data_json, updated_at) VALUES (?, ?, ?, ?, ?)
		 ON CONFLICT(perm_id) DO UPDATE SET status=excluded.status, data_json=excluded.data_json, updated_at=excluded.updated_at`,
		ap.PermID, ap.SessionID, string(ap.Status), string(raw), now,
	)
	return err
}

// GetApproval fetches one approval by permID.
func (s *Store) GetApproval(ctx context.Context, permID string) (protocol.PendingApproval, error) {
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT data_json FROM approvals WHERE perm_id = ?`, permID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return protocol.PendingApproval{}, ErrNotFound
	}
	if err != nil {
		return protocol.PendingApproval{}, err
	}
	var ap protocol.PendingApproval
	if err := json.Unmarshal([]byte(raw), &ap); err != nil {
		return protocol.PendingApproval{}, err
	}
	return ap, nil
}

// ListPendingApprovals returns all approvals currently in pending status.
func (s *Store) ListPendingApprovals(ctx context.Context) ([]protocol.PendingApproval, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT data_json FROM approvals WHERE status = ? ORDER BY updated_at DESC`, string(protocol.ApprovalPending))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []protocol.PendingApproval{}
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var ap protocol.PendingApproval
		if err := json.Unmarshal([]byte(raw), &ap); err != nil {
			return nil, err
		}
		out = append(out, ap)
	}
	return out, rows.Err()
}

// UpsertQuestion inserts or updates a PendingQuestion record.
func (s *Store) UpsertQuestion(ctx context.Context, q protocol.PendingQuestion) error {
	raw, err := json.Marshal(q)
	if err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO questions (ask_id, session_id, status, data_json, updated_at) VALUES (?, ?, ?, ?, ?)
		 ON CONFLICT(ask_id) DO UPDATE SET status=excluded.status, data_json=excluded.data_json, updated_at=excluded.updated_at`,
		q.AskID, q.SessionID, string(q.Status), string(raw), now,
	)
	return err
}

// GetQuestion fetches one question by askID.
func (s *Store) GetQuestion(ctx context.Context, askID string) (protocol.PendingQuestion, error) {
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT data_json FROM questions WHERE ask_id = ?`, askID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return protocol.PendingQuestion{}, ErrNotFound
	}
	if err != nil {
		return protocol.PendingQuestion{}, err
	}
	var q protocol.PendingQuestion
	if err := json.Unmarshal([]byte(raw), &q); err != nil {
		return protocol.PendingQuestion{}, err
	}
	return q, nil
}

// ListPendingQuestions returns all questions currently in pending status.
func (s *Store) ListPendingQuestions(ctx context.Context) ([]protocol.PendingQuestion, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT data_json FROM questions WHERE status = ? ORDER BY updated_at DESC`, string(protocol.QuestionPending))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []protocol.PendingQuestion{}
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var q protocol.PendingQuestion
		if err := json.Unmarshal([]byte(raw), &q); err != nil {
			return nil, err
		}
		out = append(out, q)
	}
	return out, rows.Err()
}

// UpsertDevice registers or updates an iOS device push token record.
func (s *Store) UpsertDevice(ctx context.Context, dev protocol.APNsDeviceRegistration) (protocol.APNsDeviceRegistration, error) {
	if dev.UpdatedAt == "" {
		dev.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	raw, err := json.Marshal(dev)
	if err != nil {
		return protocol.APNsDeviceRegistration{}, err
	}
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO devices (device_id, data_json, updated_at) VALUES (?, ?, ?)
		 ON CONFLICT(device_id) DO UPDATE SET data_json=excluded.data_json, updated_at=excluded.updated_at`,
		dev.DeviceID, string(raw), dev.UpdatedAt,
	)
	return dev, err
}

// ListDevices returns all registered push devices.
func (s *Store) ListDevices(ctx context.Context) ([]protocol.APNsDeviceRegistration, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT data_json FROM devices ORDER BY updated_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []protocol.APNsDeviceRegistration{}
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var dev protocol.APNsDeviceRegistration
		if err := json.Unmarshal([]byte(raw), &dev); err != nil {
			return nil, err
		}
		out = append(out, dev)
	}
	return out, rows.Err()
}

// GetDevice retrieves a single registered push device by ID.
func (s *Store) GetDevice(ctx context.Context, deviceID string) (protocol.APNsDeviceRegistration, bool, error) {
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT data_json FROM devices WHERE device_id = ?`, deviceID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return protocol.APNsDeviceRegistration{}, false, nil
	}
	if err != nil {
		return protocol.APNsDeviceRegistration{}, false, err
	}
	var dev protocol.APNsDeviceRegistration
	if err := json.Unmarshal([]byte(raw), &dev); err != nil {
		return protocol.APNsDeviceRegistration{}, false, err
	}
	return dev, true, nil
}

// ClearDeviceToken clears a specific stale push token ("apns" or "liveactivity") on a device record
// only if its stored value still matches expectedToken (or expectedToken is empty).
func (s *Store) ClearDeviceToken(ctx context.Context, deviceID, kind, expectedToken string) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	var raw string
	err = tx.QueryRowContext(ctx, `SELECT data_json FROM devices WHERE device_id = ?`, deviceID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var dev protocol.APNsDeviceRegistration
	if err := json.Unmarshal([]byte(raw), &dev); err != nil {
		return false, err
	}

	changed := false
	switch kind {
	case "apns":
		if dev.APNsToken != "" && (expectedToken == "" || dev.APNsToken == expectedToken) {
			dev.APNsToken = ""
			changed = true
		}
	case "liveactivity":
		if dev.LiveActivityToken != "" && (expectedToken == "" || dev.LiveActivityToken == expectedToken) {
			dev.LiveActivityToken = ""
			changed = true
		}
	default:
		return false, nil
	}
	if !changed {
		return false, nil
	}

	dev.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	updatedRaw, err := json.Marshal(dev)
	if err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE devices SET data_json = ?, updated_at = ? WHERE device_id = ?`,
		string(updatedRaw), dev.UpdatedAt, deviceID,
	); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

// UpsertMedia persists metadata and disk path for an uploaded or agent-sent attachment.
func (s *Store) UpsertMedia(ctx context.Context, sessionID, direction, storagePath string, att protocol.Attachment) error {
	if att.CreatedAt == "" {
		att.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	raw, err := json.Marshal(att)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO media (id, session_id, direction, storage_path, data_json, created_at) VALUES (?, ?, ?, ?, ?, ?)
		 ON CONFLICT(id) DO UPDATE SET storage_path=excluded.storage_path, data_json=excluded.data_json`,
		att.ID, sessionID, direction, storagePath, string(raw), att.CreatedAt,
	)
	return err
}

// GetMedia looks up an attachment's metadata, on-disk storage path, and owning session ID.
func (s *Store) GetMedia(ctx context.Context, mediaID string) (protocol.Attachment, string, string, error) {
	var raw, storagePath, sessionID string
	err := s.db.QueryRowContext(ctx,
		`SELECT data_json, storage_path, session_id FROM media WHERE id = ?`,
		mediaID,
	).Scan(&raw, &storagePath, &sessionID)
	if errors.Is(err, sql.ErrNoRows) {
		return protocol.Attachment{}, "", "", ErrNotFound
	}
	if err != nil {
		return protocol.Attachment{}, "", "", err
	}
	var att protocol.Attachment
	if err := json.Unmarshal([]byte(raw), &att); err != nil {
		return protocol.Attachment{}, "", "", err
	}
	return att, storagePath, sessionID, nil
}

// GetMeta retrieves a persisted key-value metadata string, returning ("", nil) when absent.
func (s *Store) GetMeta(ctx context.Context, key string) (string, error) {
	var val string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, key).Scan(&val)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return val, err
}

// SetMeta inserts or updates a persisted key-value metadata string.
func (s *Store) SetMeta(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO meta (key, value) VALUES (?, ?)
		 ON CONFLICT(key) DO UPDATE SET value=excluded.value`,
		key, value,
	)
	return err
}

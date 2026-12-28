package app

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"time"
)

// OpenStore uses BEGIN IMMEDIATE for writes. Pin a connection for a read
// snapshot without blocking the gateway's log writer behind a reporting query.
// All reads in the callback must use the supplied connection.
func withReadSnapshot(ctx context.Context, db *sql.DB, read func(configDB) error) (err error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	// Don't interrupt transaction control even if the browser disconnects.
	control := context.WithoutCancel(ctx)
	if _, err = conn.ExecContext(control, "BEGIN DEFERRED"); err != nil {
		return err
	}
	defer func() {
		if _, endErr := conn.ExecContext(control, "ROLLBACK"); endErr != nil {
			// Never return a connection with an open snapshot to the pool.
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
			err = errors.Join(err, endErr)
		}
	}()
	return read(conn)
}

// A deferred transaction starts seeing its snapshot at the first read.
type requestSnapshot struct {
	configDB
	live map[string]struct{}
}

func (s *Store) withRequestSnapshot(ctx context.Context, read func(requestSnapshot) error) error {
	return withReadSnapshot(ctx, s.db, func(db configDB) error {
		// Only the first indexed read and ID copy synchronize with reservation
		// and EndRequest. Never hold this lock during aggregation or paging.
		s.inflightMu.RLock()
		var exists bool
		err := db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM request_logs)").Scan(&exists)
		live := maps.Clone(s.inflight)
		s.inflightMu.RUnlock()
		if err != nil {
			return err
		}
		return read(requestSnapshot{configDB: db, live: live})
	})
}

// The original admin API includes the upper bound. New links explicitly
// request [from, to) so adjacent ranges never count the same event twice.
func parseEndExclusive(values url.Values) (bool, error) {
	return parseReportFlag(values, "end_exclusive", "invalid_time_range")
}

func parseReportFlag(values url.Values, name, code string) (bool, error) {
	v, ok := values[name]
	if !ok {
		return false, nil
	}
	if len(v) != 1 || (v[0] != "true" && v[0] != "false") {
		return false, &APIError{Status: http.StatusBadRequest, Type: "invalid_request_error", Code: code, Message: name + " must be true or false"}
	}
	return v[0] == "true", nil
}

// Request start times are stored as integer milliseconds. For both >= and <
// the first representable instant at or after the bound is its ceiling.
func ceilUnixMilli(t time.Time) int64 {
	ms := t.UnixMilli()
	if t.Nanosecond()%int(time.Millisecond) != 0 {
		ms++
	}
	return ms
}

// Read a collection and its related rows on one connection. In particular,
// no list waits for another pooled connection while holding its own cursor.
func readCollection[T any](ctx context.Context, pool *sql.DB, load func(configDB) ([]T, error)) ([]T, error) {
	var items []T
	err := withReadSnapshot(ctx, pool, func(db configDB) error {
		var err error
		items, err = load(db)
		return err
	})
	if err != nil {
		return nil, err
	}
	return items, nil
}

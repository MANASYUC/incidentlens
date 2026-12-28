package alerts

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Store reads alerts for the API, which never learns the addresses.
type Store struct{ pool *pgxpool.Pool }

// NewStore returns a Store.
func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

// Address says where alerts go, as far as it can be told.
type Address struct {
	Kind string `json:"kind"`
	Host string `json:"host"`
}

// Alert is one message to one address.
type Alert struct {
	AlertID    int64      `json:"alert_id"`
	Kind       string     `json:"kind"`
	IncidentID *int64     `json:"incident_id"`
	State      string     `json:"state"`
	Attempts   int        `json:"attempts"`
	Error      *string    `json:"error"`
	CreatedAt  time.Time  `json:"created_at"`
	SentAt     *time.Time `json:"sent_at"`
	Target     Address    `json:"target"`
}

// Targets lists the addresses in use.
func (s *Store) Targets(ctx context.Context) ([]Address, error) {
	rows, err := s.pool.Query(ctx, `SELECT kind, host FROM alert_targets WHERE active ORDER BY kind, host, target_id`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Address])
}

// List returns the newest alerts, of one incident or of all (0).
func (s *Store) List(ctx context.Context, incident int64, limit int) ([]Alert, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT a.alert_id, a.kind, a.incident_id, a.state, a.attempts, a.error, a.created_at, a.sent_at, t.kind, t.host
		FROM alerts a JOIN alert_targets t USING (target_id)
		WHERE $1 = 0 OR a.incident_id = $1 ORDER BY a.alert_id DESC LIMIT $2`, incident, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Alert, error) {
		var a Alert
		return a, row.Scan(&a.AlertID, &a.Kind, &a.IncidentID, &a.State, &a.Attempts, &a.Error, &a.CreatedAt, &a.SentAt, &a.Target.Kind, &a.Target.Host)
	})
}

// CountLastDay counts the alerts of the last 24 hours by state.
func (s *Store) CountLastDay(ctx context.Context) (pending, sent, failed int, err error) {
	err = s.pool.QueryRow(ctx, `
		SELECT count(*) FILTER (WHERE state = 'pending'), count(*) FILTER (WHERE state = 'sent'), count(*) FILTER (WHERE state = 'failed')
		FROM alerts WHERE created_at > now() - interval '24 hours'`).Scan(&pending, &sent, &failed)
	return pending, sent, failed, err
}

// SendTest queues a test message for every address in use and returns how
// many addresses there are. One that has a test on its way, or had one within
// the last ten seconds, does not get another.
func (s *Store) SendTest(ctx context.Context) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `
		WITH queued AS (
		    INSERT INTO alerts (target_id, kind)
		    SELECT target_id, 'test' FROM alert_targets t
		    WHERE active AND NOT EXISTS (SELECT 1 FROM alerts a WHERE a.target_id = t.target_id AND a.kind = 'test'
		                                 AND (a.state = 'pending' OR a.created_at > now() - interval '10 seconds'))
		)
		SELECT count(*) FROM alert_targets WHERE active`).Scan(&n)
	return n, err
}

package dialog

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Directory states of one virtual shard.
const (
	StateReady  = "ready"
	StateMoving = "moving"
)

// Entry is the routing decision for one virtual shard.
type Entry struct {
	Node   string // node that currently owns the data
	Target string // non-empty while a move is in progress
	State  string
}

// Directory is the shard map: virtual shard -> physical node. It is the
// control plane of the sharded store and lives in a small PostgreSQL table so
// that a resharding switch is one atomic UPDATE, visible to every instance.
//
// The map is cached in memory and refreshed periodically: routing must not add
// a database round-trip to every message. The refresh interval bounds the skew
// between instances during a move — the resharding tool waits for it before
// copying (see reshard.go).
type Directory struct {
	control *pgxpool.Pool
	virtual int
	refresh time.Duration
	log     *log.Logger

	mu      sync.RWMutex
	entries []Entry

	cancel context.CancelFunc
	done   chan struct{}
}

const directorySchema = `
CREATE TABLE IF NOT EXISTS dialog_shard_map (
    virtual_shard INT         PRIMARY KEY,
    node          TEXT        NOT NULL,
    target_node   TEXT,
    state         TEXT        NOT NULL DEFAULT 'ready',
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS dialog_reshard_log (
    id            BIGSERIAL   PRIMARY KEY,
    virtual_shard INT         NOT NULL,
    from_node     TEXT        NOT NULL,
    to_node       TEXT        NOT NULL,
    rows_moved    BIGINT      NOT NULL DEFAULT 0,
    status        TEXT        NOT NULL,
    started_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    finished_at   TIMESTAMPTZ
);
`

// NewDirectory connects to the control database and loads the shard map.
// When the map is empty it is seeded round-robin over nodes, so a fresh
// deployment is balanced without any manual step.
func NewDirectory(ctx context.Context, controlURL string, virtual int, nodes []string, refresh time.Duration) (*Directory, error) {
	if virtual <= 0 {
		return nil, errors.New("virtual shards must be positive")
	}
	if len(nodes) == 0 {
		return nil, errors.New("at least one dialog shard is required")
	}
	if refresh <= 0 {
		refresh = 3 * time.Second
	}

	pool, err := pgxpool.New(ctx, controlURL)
	if err != nil {
		return nil, fmt.Errorf("control pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("control ping: %w", err)
	}
	if _, err := pool.Exec(ctx, directorySchema); err != nil {
		pool.Close()
		return nil, fmt.Errorf("control schema: %w", err)
	}

	d := &Directory{
		control: pool,
		virtual: virtual,
		refresh: refresh,
		log:     log.Default(),
	}
	if err := d.ensureMap(ctx, nodes); err != nil {
		pool.Close()
		return nil, err
	}
	if err := d.Refresh(ctx); err != nil {
		pool.Close()
		return nil, err
	}

	cctx, cancel := context.WithCancel(context.Background())
	d.cancel = cancel
	d.done = make(chan struct{})
	go d.refreshLoop(cctx)
	return d, nil
}

// ensureMap seeds an empty map by distributing virtual shards over the known
// nodes. Existing entries are never overwritten: that would move data on disk
// without copying it.
func (d *Directory) ensureMap(ctx context.Context, nodes []string) error {
	var count int
	if err := d.control.QueryRow(ctx, `SELECT count(*) FROM dialog_shard_map`).Scan(&count); err != nil {
		return fmt.Errorf("count shard map: %w", err)
	}
	if count > 0 {
		return nil
	}

	batch := &pgx.Batch{}
	for v := 0; v < d.virtual; v++ {
		batch.Queue(`INSERT INTO dialog_shard_map (virtual_shard, node, state)
		             VALUES ($1, $2, 'ready')
		             ON CONFLICT (virtual_shard) DO NOTHING`,
			v, nodes[v%len(nodes)])
	}
	if err := d.control.SendBatch(ctx, batch).Close(); err != nil {
		return fmt.Errorf("seed shard map: %w", err)
	}
	d.log.Printf("dialog: seeded %d virtual shards over %d nodes", d.virtual, len(nodes))
	return nil
}

// Refresh reloads the whole map (1024 rows — cheap enough to poll).
func (d *Directory) Refresh(ctx context.Context) error {
	rows, err := d.control.Query(ctx,
		`SELECT virtual_shard, node, COALESCE(target_node, ''), state FROM dialog_shard_map ORDER BY virtual_shard`)
	if err != nil {
		return fmt.Errorf("load shard map: %w", err)
	}
	defer rows.Close()

	entries := make([]Entry, d.virtual)
	seen := make([]bool, d.virtual)
	for rows.Next() {
		var v int
		var e Entry
		if err := rows.Scan(&v, &e.Node, &e.Target, &e.State); err != nil {
			return err
		}
		if v < 0 || v >= d.virtual {
			return fmt.Errorf("shard map has out-of-range virtual shard %d", v)
		}
		entries[v] = e
		seen[v] = true
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for v, ok := range seen {
		if !ok {
			return fmt.Errorf("shard map has no entry for virtual shard %d", v)
		}
	}

	d.mu.Lock()
	d.entries = entries
	d.mu.Unlock()
	return nil
}

func (d *Directory) refreshLoop(ctx context.Context) {
	defer close(d.done)
	ticker := time.NewTicker(d.refresh)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := d.Refresh(ctx); err != nil && ctx.Err() == nil {
				d.log.Printf("dialog: refresh shard map: %v", err)
			}
		}
	}
}

// Locate returns the routing entry for a virtual shard.
func (d *Directory) Locate(v int) (Entry, bool) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if v < 0 || v >= len(d.entries) {
		return Entry{}, false
	}
	return d.entries[v], true
}

// LocatePair is the routing decision for a dialog.
func (d *Directory) LocatePair(p Pair) (Entry, int, bool) {
	v := p.VirtualShard(d.virtual)
	e, ok := d.Locate(v)
	return e, v, ok
}

// VirtualShards returns the size of the virtual shard space.
func (d *Directory) VirtualShards() int { return d.virtual }

// SetMoving marks a virtual shard as being moved: the application starts
// writing to both the source and the target node.
func (d *Directory) SetMoving(ctx context.Context, v int, to string) error {
	tag, err := d.control.Exec(ctx,
		`UPDATE dialog_shard_map SET target_node = $2, state = 'moving', updated_at = now()
		  WHERE virtual_shard = $1 AND state = 'ready'`, v, to)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("virtual shard %d is not ready to move", v)
	}
	return d.Refresh(ctx)
}

// Commit points the virtual shard at the target node. The UPDATE is atomic:
// every instance either sees the old node or the new one, never a mix.
func (d *Directory) Commit(ctx context.Context, v int, to string) error {
	tag, err := d.control.Exec(ctx,
		`UPDATE dialog_shard_map SET node = $2, target_node = NULL, state = 'ready', updated_at = now()
		  WHERE virtual_shard = $1 AND state = 'moving' AND target_node = $2`, v, to)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("virtual shard %d is not moving to %s", v, to)
	}
	return d.Refresh(ctx)
}

// ResetToReady clears a stale move marker without switching nodes. Used by the
// resharding tool when the copy failed and the source still owns the data.
func (d *Directory) ResetToReady(ctx context.Context, v int) error {
	_, err := d.control.Exec(ctx,
		`UPDATE dialog_shard_map SET target_node = NULL, state = 'ready', updated_at = now()
		  WHERE virtual_shard = $1`, v)
	if err != nil {
		return err
	}
	return d.Refresh(ctx)
}

// Moving returns virtual shards with an unfinished move.
func (d *Directory) Moving(ctx context.Context) ([]int, error) {
	rows, err := d.control.Query(ctx,
		`SELECT virtual_shard FROM dialog_shard_map WHERE state = 'moving' ORDER BY virtual_shard`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int
	for rows.Next() {
		var v int
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// LogMove records the outcome of a move for the report and for audit.
func (d *Directory) LogMove(ctx context.Context, v int, from, to string, rows int64, status string) error {
	_, err := d.control.Exec(ctx,
		`INSERT INTO dialog_reshard_log (virtual_shard, from_node, to_node, rows_moved, status, finished_at)
		 VALUES ($1, $2, $3, $4, $5, now())`, v, from, to, rows, status)
	return err
}

// Map returns a snapshot of the map for diagnostics.
func (d *Directory) Map() []Entry {
	d.mu.RLock()
	defer d.mu.RUnlock()
	out := make([]Entry, len(d.entries))
	copy(out, d.entries)
	return out
}

// Close stops the refresh loop and closes the control pool.
func (d *Directory) Close() {
	if d.cancel != nil {
		d.cancel()
		<-d.done
	}
	if d.control != nil {
		d.control.Close()
	}
}

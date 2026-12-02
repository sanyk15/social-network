package dialog

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// MoveOptions controls one resharding move.
type MoveOptions struct {
	Batch      int           // rows per copy batch
	Settle     time.Duration // wait for every instance to see the map change
	KeepSource bool          // keep the old rows for inspection instead of deleting them
	DryRun     bool          // report counts without changing anything
	Log        func(format string, args ...any)
}

func (o *MoveOptions) normalize() {
	if o.Batch <= 0 {
		o.Batch = 5000
	}
	if o.Settle <= 0 {
		// The directory is polled every DIALOG_SHARD_REFRESH (default 3s);
		// waiting two intervals guarantees that every instance has seen the
		// moving marker (and later the switch) before we rely on it.
		o.Settle = 6 * time.Second
	}
	if o.Log == nil {
		o.Log = func(string, ...any) {}
	}
}

// MoveResult is the outcome of moving one virtual shard.
type MoveResult struct {
	VirtualShard int    `json:"virtual_shard"`
	From         string `json:"from"`
	To           string `json:"to"`
	Rows         int64  `json:"rows"`
	Status       string `json:"status"`
}

// MoveVirtualShard moves one virtual shard between physical nodes without
// stopping writes.
//
// The sequence is the one described in the package comment:
//
//  1. mark the shard "moving" — every application instance starts writing new
//     messages to both the source and the target (dual-write);
//  2. wait one refresh interval so no instance keeps writing only to the
//     source;
//  3. copy the existing rows in batches (idempotent, ON CONFLICT DO NOTHING);
//  4. switch the directory entry atomically — reads and writes now go to the
//     target only;
//  5. wait again, then run a catch-up copy for messages that were written
//     between steps 3 and 4;
//  6. delete the rows from the source and clear the moving marker.
//
// A crash between any two steps is recoverable: the shard stays "moving" in
// the directory, and re-running the tool resumes from the current state. Until
// the switch in step 4 the source holds the complete data, so reads are always
// correct.
func MoveVirtualShard(ctx context.Context, dir *Directory, st *Store, v int, to string, opts MoveOptions) (MoveResult, error) {
	opts.normalize()
	res := MoveResult{VirtualShard: v, To: to}

	e, ok := dir.Locate(v)
	if !ok {
		return res, fmt.Errorf("virtual shard %d is not in the map", v)
	}
	res.From = e.Node

	if e.Node == to {
		res.Status = "already-on-target"
		return res, nil
	}
	if e.State == StateMoving && e.Target != to {
		return res, fmt.Errorf("virtual shard %d is already moving to %s", v, e.Target)
	}

	if opts.DryRun {
		n, err := st.CountVirtualShard(ctx, e.Node, v)
		res.Rows = n
		res.Status = "dry-run"
		return res, err
	}

	// Resume an interrupted move, or start a new one.
	if e.State != StateMoving {
		if err := dir.SetMoving(ctx, v, to); err != nil {
			return res, err
		}
		opts.Log("shard %d: %s -> %s: marked moving", v, e.Node, to)
	}
	time.Sleep(opts.Settle)
	opts.Log("shard %d: dual-write active, copying", v)

	if err := copyUntilCaughtUp(ctx, st, e.Node, to, v, opts); err != nil {
		return res, err
	}

	// Switch reads and writes to the target.
	if err := dir.Commit(ctx, v, to); err != nil {
		return res, err
	}
	res.Status = "moved"
	opts.Log("shard %d: directory switched to %s", v, to)
	time.Sleep(opts.Settle)

	// Catch-up for writes that happened between the copy and the switch.
	var last int64
	for attempt := 0; attempt < 3; attempt++ {
		n, err := st.CopyVirtualShard(ctx, e.Node, to, v, opts.Batch)
		if err != nil {
			return res, err
		}
		last = n
		if n == 0 {
			break
		}
	}
	res.Rows = last

	src, err := st.CountVirtualShard(ctx, e.Node, v)
	if err != nil {
		return res, err
	}
	dst, err := st.CountVirtualShard(ctx, to, v)
	if err != nil {
		return res, err
	}
	if dst < src {
		return res, fmt.Errorf("shard %d: target has %d rows, source still has %d", v, dst, src)
	}
	res.Rows = dst

	if !opts.KeepSource {
		if _, err := st.DeleteVirtualShard(ctx, e.Node, v); err != nil {
			return res, fmt.Errorf("cleanup source %s: %w", e.Node, err)
		}
	}
	if err := dir.LogMove(ctx, v, e.Node, to, dst, "ok"); err != nil {
		return res, err
	}
	opts.Log("shard %d: done, %d rows on %s", v, dst, to)
	return res, nil
}

// copyUntilCaughtUp copies rows until the target has at least as many rows of
// the virtual shard as the source. Writes keep arriving during the copy, so one
// pass is usually not enough.
func copyUntilCaughtUp(ctx context.Context, st *Store, from, to string, v int, opts MoveOptions) error {
	for attempt := 0; attempt < 10; attempt++ {
		if _, err := st.CopyVirtualShard(ctx, from, to, v, opts.Batch); err != nil {
			return err
		}
		src, err := st.CountVirtualShard(ctx, from, v)
		if err != nil {
			return err
		}
		dst, err := st.CountVirtualShard(ctx, to, v)
		if err != nil {
			return err
		}
		if dst >= src {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
	return fmt.Errorf("shard %d: copy did not converge", v)
}

// ParseShardRange parses "0-15,42,100-103" into a list of virtual shard ids.
func ParseShardRange(raw string, max int) ([]int, error) {
	if raw == "" {
		return nil, fmt.Errorf("empty shard range")
	}
	var out []int
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		lo, hi, ok := splitRange(part)
		if !ok {
			return nil, fmt.Errorf("bad shard %q", part)
		}
		if lo < 0 || hi < lo || hi >= max {
			return nil, fmt.Errorf("shard range %q is outside 0..%d", part, max-1)
		}
		for v := lo; v <= hi; v++ {
			out = append(out, v)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("empty shard range")
	}
	return out, nil
}

func splitRange(part string) (lo, hi int, ok bool) {
	if before, after, found := strings.Cut(part, "-"); found {
		a, err1 := strconv.Atoi(strings.TrimSpace(before))
		b, err2 := strconv.Atoi(strings.TrimSpace(after))
		if err1 != nil || err2 != nil {
			return 0, 0, false
		}
		return a, b, true
	}
	n, err := strconv.Atoi(part)
	if err != nil {
		return 0, 0, false
	}
	return n, n, true
}

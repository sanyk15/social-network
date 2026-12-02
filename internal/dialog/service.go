package dialog

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync/atomic"
	"unicode/utf8"
)

// Config tunes the dialog service.
type Config struct {
	Virtual int   // size of the virtual shard space
	MaxText int   // maximum message length in runes
	NodeID  int64 // low bits of generated message ids, unique per app instance
}

type Service struct {
	dir   *Directory
	store *Store
	ids   *IDGenerator
	cfg   Config
	log   *log.Logger

	sent      atomic.Uint64
	dualWrite atomic.Uint64
	read      atomic.Uint64
	dualErr   atomic.Uint64
}

func NewService(dir *Directory, store *Store, cfg Config) *Service {
	if cfg.Virtual <= 0 {
		cfg.Virtual = dir.VirtualShards()
	}
	if cfg.MaxText <= 0 {
		cfg.MaxText = 4096
	}
	return &Service{dir: dir, store: store, ids: NewIDGenerator(cfg.NodeID), cfg: cfg, log: log.Default()}
}

// Send stores one message in the dialog of the two users.
//
// Routing is one directory lookup: both participants hash to the same virtual
// shard, so the write touches exactly one node — except while that shard is
// being moved, when the message is also written to the target node. The
// dual-write is best effort: the resharding tool copies from the source
// afterwards, so a failed target write cannot lose the message.
func (s *Service) Send(ctx context.Context, from, to int64, text string) error {
	text = strings.TrimSpace(text)
	if text == "" || utf8.RuneCountInString(text) > s.cfg.MaxText {
		return ErrBadText
	}

	p := NewPair(from, to)
	e, v, ok := s.dir.LocatePair(p)
	if !ok {
		return fmt.Errorf("%w: virtual shard %d", ErrShardNotFound, p.VirtualShard(s.cfg.Virtual))
	}

	m := StoredMessage{
		ID:           s.ids.Next(),
		DialogKey:    int64(p.Hash()),
		VirtualShard: v,
		Lo:           p.Lo,
		Hi:           p.Hi,
		From:         from,
		To:           to,
		Text:         text,
	}

	if err := s.store.Insert(ctx, e.Node, m); err != nil {
		return err
	}
	s.sent.Add(1)

	if e.State == StateMoving && e.Target != "" && e.Target != e.Node {
		if err := s.store.Insert(ctx, e.Target, m); err != nil {
			s.dualErr.Add(1)
			s.log.Printf("dialog: dual-write of message %d to %s failed: %v", m.ID, e.Target, err)
		} else {
			s.dualWrite.Add(1)
		}
	}
	return nil
}

// List returns the dialog between two users. While a shard is moving, reads
// stay on the source node, which is complete until the directory switches.
func (s *Service) List(ctx context.Context, a, b int64, limit, offset int) ([]Message, error) {
	p := NewPair(a, b)
	e, _, ok := s.dir.LocatePair(p)
	if !ok {
		return nil, fmt.Errorf("%w: no route for dialog %s", ErrShardNotFound, p)
	}
	msgs, err := s.store.List(ctx, e.Node, p, limit, offset)
	if err != nil {
		return nil, err
	}
	s.read.Add(1)
	return msgs, nil
}

// Stats is the counter set exposed for the demo.
type Stats struct {
	MessagesSent    uint64 `json:"messages_sent"`
	DialogReads     uint64 `json:"dialog_reads"`
	DualWrites      uint64 `json:"dual_writes"`
	DualWriteErrors uint64 `json:"dual_write_errors"`
	VirtualShards   int    `json:"virtual_shards"`
	PhysicalShards  int    `json:"physical_shards"`
}

func (s *Service) Stats() Stats {
	return Stats{
		MessagesSent:    s.sent.Load(),
		DialogReads:     s.read.Load(),
		DualWrites:      s.dualWrite.Load(),
		DualWriteErrors: s.dualErr.Load(),
		VirtualShards:   s.dir.VirtualShards(),
		PhysicalShards:  len(s.store.Nodes()),
	}
}

// ShardStatus describes one node in the shard map.
type ShardStatus struct {
	Node          string `json:"node"`
	VirtualShards int    `json:"virtual_shards"`
	Messages      int64  `json:"messages"`
}

// StatusSnapshot is the admin view of the sharded topology.
type StatusSnapshot struct {
	VirtualShards  int           `json:"virtual_shards"`
	PhysicalShards []ShardStatus `json:"physical_shards"`
	Moving         []int         `json:"moving_virtual_shards"`
}

// Status aggregates the directory and the per-node message counts.
func (s *Service) Status(ctx context.Context) (StatusSnapshot, error) {
	counts, err := s.store.CountAll(ctx)
	if err != nil {
		return StatusSnapshot{}, err
	}

	perNode := make(map[string]int, len(counts))
	entries := s.dir.Map()
	for v := range entries {
		perNode[entries[v].Node]++
	}

	out := StatusSnapshot{VirtualShards: s.dir.VirtualShards()}
	for _, name := range s.store.Nodes() {
		out.PhysicalShards = append(out.PhysicalShards, ShardStatus{
			Node:          name,
			VirtualShards: perNode[name],
			Messages:      counts[name],
		})
	}

	moving, err := s.dir.Moving(ctx)
	if err != nil {
		return out, err
	}
	out.Moving = moving
	return out, nil
}

// Directory exposes the map for the resharding command.
func (s *Service) Directory() *Directory { return s.dir }

// Store exposes the shard pools for the resharding command.
func (s *Service) Store() *Store { return s.store }

// ErrBadText is returned for an empty or oversized message.
var ErrBadText = errors.New("invalid message text")

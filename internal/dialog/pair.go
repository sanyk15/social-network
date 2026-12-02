// Package dialog implements the dialog subsystem with sharded storage.
//
// # Sharding key
//
// A dialog is identified by the unordered pair of participants. The canonical
// key is (min(userA,userB), max(userA,userB)); its hash selects a virtual shard.
// Every message of a dialog therefore lives on exactly one physical node:
//
//	send  A -> B : one INSERT on one shard
//	list  A <-> B: one SELECT on the same shard
//
// This is what makes the scheme efficient: no fan-out on write and no
// scatter-gather on read. It also spreads a hyperactive user ("Lady Gaga"):
// their messages belong to many different dialogs, so they land on many
// different shards in proportion to the number of dialogs, not all on the
// shard that holds the user.
//
// # Resharding
//
// The number of virtual shards is fixed (DIALOG_VIRTUAL_SHARDS, default 1024);
// only the mapping from a virtual shard to a physical node changes. Moving a
// virtual shard therefore never changes a key: it is a matter of copying rows
// and switching the directory entry, which is what makes online resharding
// possible (see reshard.go).
package dialog

import (
	"encoding/binary"
	"strconv"

	"github.com/cespare/xxhash/v2"
)

// Message is one message of a dialog, in the shape of the course specification.
type Message struct {
	From int64  `json:"from"`
	To   int64  `json:"to"`
	Text string `json:"text"`
}

// Pair is the canonical, unordered key of a dialog: Lo < Hi.
type Pair struct {
	Lo int64
	Hi int64
}

// NewPair orders two user ids so that (a,b) and (b,a) produce the same key.
func NewPair(a, b int64) Pair {
	if a <= b {
		return Pair{Lo: a, Hi: b}
	}
	return Pair{Lo: b, Hi: a}
}

// Hash is the stable routing hash of the pair. It never changes for a given
// dialog, which is what keeps existing data addressable across restarts and
// resharding. xxhash is used instead of FNV because sequential ids (1:2, 1:3,
// ...) would otherwise cluster in the lower bits.
func (p Pair) Hash() uint64 {
	var buf [16]byte
	binary.BigEndian.PutUint64(buf[0:8], uint64(p.Lo))
	binary.BigEndian.PutUint64(buf[8:16], uint64(p.Hi))
	return xxhash.Sum64(buf[:])
}

// VirtualShard maps the pair onto the fixed virtual shard space.
func (p Pair) VirtualShard(virtual int) int {
	if virtual <= 0 {
		virtual = 1
	}
	return int(p.Hash() % uint64(virtual))
}

func (p Pair) String() string {
	return strconv.FormatInt(p.Lo, 10) + ":" + strconv.FormatInt(p.Hi, 10)
}

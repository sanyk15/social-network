package dialog

import (
	"context"
	"errors"
	"sort"
	"testing"
)

func TestPairIsUnordered(t *testing.T) {
	a := NewPair(10, 20)
	b := NewPair(20, 10)
	if a != b {
		t.Fatalf("pair is ordered: %v != %v", a, b)
	}
	if a.Lo != 10 || a.Hi != 20 {
		t.Fatalf("pair is not canonical: %+v", a)
	}
	if a.Hash() != b.Hash() {
		t.Fatal("hash depends on the direction of the dialog")
	}
}

func TestSelfPair(t *testing.T) {
	p := NewPair(7, 7)
	if p.Lo != 7 || p.Hi != 7 {
		t.Fatalf("self pair = %+v", p)
	}
	if v := p.VirtualShard(1024); v < 0 || v >= 1024 {
		t.Fatalf("virtual shard out of range: %d", v)
	}
}

// TestVirtualShardDistribution is the property the sharding scheme relies on:
// sequential user ids must not cluster into a few virtual shards. A bad hash
// (for example FNV over "1:2", "1:3", ...) would.
func TestVirtualShardDistribution(t *testing.T) {
	const virtual = 1024
	const pairs = 100_000

	counts := make([]int, virtual)
	for i := 0; i < pairs; i++ {
		p := NewPair(1, int64(i+2))
		counts[p.VirtualShard(virtual)]++
	}

	used := 0
	minCount, maxCount := pairs, 0
	for _, c := range counts {
		if c > 0 {
			used++
		}
		if c < minCount {
			minCount = c
		}
		if c > maxCount {
			maxCount = c
		}
	}

	// All virtual shards in use and no shard more than ~3x the average.
	expected := float64(pairs) / float64(virtual)
	if used < virtual*95/100 {
		t.Fatalf("only %d of %d virtual shards are used", used, virtual)
	}
	if float64(maxCount) > expected*3 {
		t.Fatalf("distribution is skewed: max=%d expected~%.0f", maxCount, expected)
	}
	if minCount == 0 {
		t.Fatalf("at least one virtual shard is empty")
	}
}

// TestVirtualShardStable pins the routing hash: an id that changes across
// releases would silently orphan existing data.
func TestVirtualShardStable(t *testing.T) {
	cases := []struct {
		a, b int64
		want int
	}{
		{1, 2, 591},
		{1, 3, 369},
		{1000001, 1000002, 896},
	}
	for _, c := range cases {
		got := NewPair(c.a, c.b).VirtualShard(1024)
		if got != c.want {
			t.Errorf("pair(%d,%d) -> shard %d, want %d", c.a, c.b, got, c.want)
		}
	}
}

func TestIDGeneratorUniqueAndOrdered(t *testing.T) {
	g := NewIDGenerator(1)
	const n = 10_000
	ids := make([]int64, n)
	for i := range ids {
		ids[i] = g.Next()
	}

	sorted := make([]int64, n)
	copy(sorted, ids)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })

	for i := 1; i < n; i++ {
		if sorted[i] == sorted[i-1] {
			t.Fatalf("duplicate id %d", sorted[i])
		}
		if sorted[i] < sorted[i-1] {
			t.Fatalf("ids are not monotonic at %d", i)
		}
	}
}

func TestIDGeneratorNodesDiffer(t *testing.T) {
	a := NewIDGenerator(1)
	b := NewIDGenerator(2)
	// Node bits are part of the id, so two instances never collide even in the
	// same millisecond.
	seen := map[int64]bool{}
	for i := 0; i < 1000; i++ {
		seen[a.Next()] = true
		seen[b.Next()] = true
	}
	if len(seen) != 2000 {
		t.Fatalf("ids from two node ids collided: %d unique of 2000", len(seen))
	}
}

func TestParseShardRange(t *testing.T) {
	got, err := ParseShardRange("0-2,5,7-8", 1024)
	if err != nil {
		t.Fatalf("ParseShardRange: %v", err)
	}
	want := []int{0, 1, 2, 5, 7, 8}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}

	for _, bad := range []string{"", "x", "5-1", "0-1024", "-1"} {
		if _, err := ParseShardRange(bad, 1024); err == nil {
			t.Errorf("ParseShardRange(%q) should fail", bad)
		}
	}
}

func TestDirectoryWithoutMap(t *testing.T) {
	// Locate must not panic before the map is loaded.
	d := &Directory{virtual: 4}
	if _, ok := d.Locate(0); ok {
		t.Fatal("empty directory reported an entry")
	}
	if _, ok := d.Locate(99); ok {
		t.Fatal("out-of-range lookup reported an entry")
	}
}

func TestSendRejectsBadTextBeforeRouting(t *testing.T) {
	// A text that fails validation must be rejected before the directory or the
	// shards are touched, so a nil service is fine here.
	s := &Service{cfg: Config{MaxText: 8}}
	for _, text := range []string{"", "   ", "123456789"} {
		if err := s.Send(context.Background(), 1, 2, text); !errors.Is(err, ErrBadText) {
			t.Errorf("Send(%q) = %v, want ErrBadText", text, err)
		}
	}
}

func TestMoveRequiresKnownShard(t *testing.T) {
	d := &Directory{virtual: 4}
	var st *Store
	if _, err := MoveVirtualShard(context.Background(), d, st, 0, "node-b", MoveOptions{DryRun: true}); err == nil {
		t.Fatal("expected an error for an unknown virtual shard")
	}
}

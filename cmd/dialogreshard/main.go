// Command dialogreshard moves virtual shards between physical dialog nodes
// without stopping writes.
//
// The node set is taken from DIALOG_SHARD_URLS, so a new physical shard must be
// added there (and to docker-compose) before it can receive data. The shard map
// lives in DIALOG_CONTROL_URL.
//
//	# rebalance: move virtual shards 0-63 from shard-1 to a new shard-4
//	dialogreshard -from pg-dialog-1:5432 -to pg-dialog-4:5432 -shards 0-63
//
//	# drain a node completely
//	dialogreshard -from pg-dialog-1:5432 -to pg-dialog-4:5432 -all
//
//	# resume moves interrupted by a crash
//	dialogreshard -resume
//
//	# inspect the current distribution
//	dialogreshard -status
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"time"

	"social-network/internal/config"
	"social-network/internal/dialog"
)

func main() {
	from := flag.String("from", "", "source node (host:port)")
	to := flag.String("to", "", "target node (host:port)")
	shards := flag.String("shards", "", "virtual shards to move, e.g. 0-63,100,200-255")
	all := flag.Bool("all", false, "move every virtual shard that currently lives on -from")
	resume := flag.Bool("resume", false, "continue interrupted moves (from the directory's target_node)")
	status := flag.Bool("status", false, "print the current distribution and exit")
	batch := flag.Int("batch", 5000, "rows per copy batch")
	settle := flag.Duration("settle", 6*time.Second, "wait for instances to pick up the map change")
	keepSource := flag.Bool("keep-source", false, "keep old rows on the source node")
	dryRun := flag.Bool("dry-run", false, "count rows without moving anything")
	flag.Parse()

	cfg := config.Load()
	if len(cfg.DialogShardURLs) == 0 {
		log.Fatal("DIALOG_SHARD_URLS is empty")
	}

	ctx := context.Background()
	st, err := dialog.NewStore(ctx, cfg.DialogShardURLs, cfg.DBMaxConns)
	if err != nil {
		log.Fatalf("dialog shards: %v", err)
	}
	defer st.Close()

	dir, err := dialog.NewDirectory(ctx, cfg.DialogControlURL, cfg.DialogVirtualShards,
		st.Nodes(), cfg.DialogShardRefresh)
	if err != nil {
		log.Fatalf("dialog directory: %v", err)
	}
	defer dir.Close()

	if *status {
		printStatus(ctx, dir, st)
		return
	}

	opts := dialog.MoveOptions{
		Batch:      *batch,
		Settle:     *settle,
		KeepSource: *keepSource,
		DryRun:     *dryRun,
		Log:        log.Printf,
	}

	var targets []int
	switch {
	case *resume:
		moving, err := dir.Moving(ctx)
		if err != nil {
			log.Fatalf("list moving shards: %v", err)
		}
		if len(moving) == 0 {
			fmt.Println("nothing to resume")
			return
		}
		for _, v := range moving {
			e, _ := dir.Locate(v)
			targets = append(targets, v)
			log.Printf("resuming virtual shard %d: %s -> %s", v, e.Node, e.Target)
		}
	case *shards != "":
		if *from == "" || *to == "" {
			log.Fatal("-from and -to are required with -shards")
		}
		targets, err = dialog.ParseShardRange(*shards, cfg.DialogVirtualShards)
		if err != nil {
			log.Fatalf("shards: %v", err)
		}
	case *all:
		if *from == "" || *to == "" {
			log.Fatal("-from and -to are required with -all")
		}
		targets = shardsOnNode(dir, *from)
	default:
		flag.Usage()
		os.Exit(2)
	}

	if len(targets) == 0 {
		fmt.Println("nothing to move")
		return
	}

	var moved, failed int
	var rows int64
	for _, v := range targets {
		e, _ := dir.Locate(v)
		target := *to
		if *resume {
			target = e.Target
		}
		if !*resume && *shards != "" && e.Node != *from {
			log.Printf("skip shard %d: it lives on %s, not %s", v, e.Node, *from)
			continue
		}
		if target == "" {
			log.Printf("skip shard %d: no target recorded", v)
			failed++
			continue
		}

		res, err := dialog.MoveVirtualShard(ctx, dir, st, v, target, opts)
		if err != nil {
			log.Printf("shard %d FAILED: %v", v, err)
			failed++
			continue
		}
		moved++
		rows += res.Rows
		fmt.Printf("shard %3d  %-22s -> %-22s  %7d rows  %s\n",
			res.VirtualShard, res.From, res.To, res.Rows, res.Status)
	}

	fmt.Printf("\nmoved %d shard(s), %d rows; failed %d\n", moved, rows, failed)
	if failed > 0 {
		os.Exit(1)
	}
}

func shardsOnNode(dir *dialog.Directory, node string) []int {
	var out []int
	for v, e := range dir.Map() {
		if e.Node == node && e.State == dialog.StateReady {
			out = append(out, v)
		}
	}
	return out
}

func printStatus(ctx context.Context, dir *dialog.Directory, st *dialog.Store) {
	counts, err := st.CountAll(ctx)
	if err != nil {
		log.Fatalf("counts: %v", err)
	}
	perNode := map[string]int{}
	entries := dir.Map()
	for v := range entries {
		perNode[entries[v].Node]++
	}
	fmt.Printf("virtual shards: %d\n\n", dir.VirtualShards())
	fmt.Printf("%-24s %10s %14s\n", "node", "vshards", "messages")
	for _, n := range st.Nodes() {
		fmt.Printf("%-24s %10d %14d\n", n, perNode[n], counts[n])
	}
	moving, err := dir.Moving(ctx)
	if err != nil {
		log.Fatalf("moving: %v", err)
	}
	if len(moving) > 0 {
		fmt.Printf("\nmoving: %v\n", moving)
	}
}

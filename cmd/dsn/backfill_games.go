package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/outzabast/dynastysportsnetwork/internal/collector"
	"github.com/outzabast/dynastysportsnetwork/internal/extract"
	"github.com/outzabast/dynastysportsnetwork/internal/store"
)

// runBackfillGames records the CFP games a playoff mod (AIO Dynasty) keeps
// outside the primary SeasonGame table, which extraction used to miss, for
// one season's postseason and offseason saves still in the archive. Saves
// are replayed oldest first, so each game keeps the scoring summary from its
// own week. Nothing else about those snapshots is rewritten.
func runBackfillGames(args []string) error {
	var c config
	fs := flag.NewFlagSet("backfill-games", flag.ExitOnError)
	c.bind(fs)
	year := fs.Int("season", 0, "season to backfill, as a calendar year (required)")
	dynasty := fs.Int("dynasty", 0, "dynasty id (default: the most recently played)")
	fs.Parse(args)
	if *year == 0 {
		return fmt.Errorf("backfill-games needs -season")
	}
	ctx := context.Background()
	st, err := store.Open(ctx, c.DB)
	if err != nil {
		return err
	}
	defer st.Close()
	if *dynasty == 0 {
		if err := st.DB.QueryRow(ctx, `SELECT dynasty_id FROM snapshot ORDER BY id DESC LIMIT 1`).Scan(dynasty); err != nil {
			return err
		}
	}

	rows, err := st.DB.Query(ctx, `SELECT s.id, s.archive_path, s.save_name FROM snapshot s JOIN branch b ON b.id = s.branch_id
		WHERE s.dynasty_id = $1 AND s.year = $2 AND b.status = 'active' AND s.archive_pruned_at IS NULL
		AND (s.week_type <> 'RegularSeason' OR s.stage = 'OffSeason') AND s.stage <> 'PreSeason'
		ORDER BY s.id`, *dynasty, *year)
	if err != nil {
		return err
	}
	type item struct {
		id            int
		archive, name string
	}
	var items []item
	for rows.Next() {
		var it item
		if err := rows.Scan(&it.id, &it.archive, &it.name); err != nil {
			return err
		}
		items = append(items, it)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	fmt.Printf("dynasty %d, %d: %d postseason/offseason snapshot(s) with an archived save\n", *dynasty, *year, len(items))

	for _, it := range items {
		archive := filepath.FromSlash(strings.ReplaceAll(it.archive, `\`, "/"))
		if _, err := os.Stat(archive); err != nil {
			fmt.Printf("snapshot %d: archive missing, skipped\n", it.id)
			continue
		}
		tmp := filepath.Join(c.DataDir, "inbox", it.name+".copy")
		os.MkdirAll(filepath.Dir(tmp), 0o755)
		if err := collector.Unarchive(archive, tmp); err != nil {
			return fmt.Errorf("snapshot %d: %w", it.id, err)
		}
		snap, err := extract.Extract(tmp, c.SchemaDir)
		os.Remove(tmp)
		if err != nil {
			return fmt.Errorf("snapshot %d: extract: %w", it.id, err)
		}
		if snap.Season.Year != *year {
			fmt.Printf("snapshot %d: save is %d, skipped\n", it.id, snap.Season.Year)
			continue
		}
		r, err := st.BackfillGames(ctx, it.id, snap)
		if err != nil {
			return fmt.Errorf("snapshot %d: %w", it.id, err)
		}
		fmt.Printf("snapshot %d (%s %d wk %d): %d games, %d plays, %d lines (%d without an identity), %d history rows, %d placeholders dropped\n",
			it.id, snap.Season.WeekType, snap.Season.Year, snap.Season.Week, r.Games, r.Plays, r.Lines, r.Skipped, r.History, r.Dropped)
	}
	fmt.Println("done; restart `dsn serve` to clear its caches")
	return nil
}

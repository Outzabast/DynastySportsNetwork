package store

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/outzabast/dynastysportsnetwork/internal/extract"
)

// BackfillGamesResult counts what BackfillGames wrote.
type BackfillGamesResult struct {
	Games, Lines, Plays, History int
	Dropped                      int64
	Skipped                      int // lines whose player has no identity at the snapshot
}

// BackfillGames records the games of an already-ingested snapshot that live
// outside the primary SeasonGame table (the AIO Dynasty mod's CFP games),
// which extraction used to miss. Only those games, their scoring plays and
// their player lines are written; players map to people through the
// identity aliases valid at the snapshot, as in BackfillRosterSpots. Team
// history then re-marks CFP results from the recorded games. On the newest
// snapshot of its season it also drops the unplayed placeholder games that
// save no longer has. Run snapshots oldest first.
func (s *Store) BackfillGames(ctx context.Context, snapshotID int, snap *extract.Snapshot) (BackfillGamesResult, error) {
	var res BackfillGamesResult
	var branch, season int
	if err := s.DB.QueryRow(ctx, `SELECT branch_id, season_index FROM snapshot WHERE id = $1`, snapshotID).Scan(&branch, &season); err != nil {
		return res, fmt.Errorf("snapshot %d: %w", snapshotID, err)
	}
	if season != snap.Season.SeasonIndex {
		return res, fmt.Errorf("snapshot %d is season %d but the save is season %d", snapshotID, season, snap.Season.SeasonIndex)
	}
	byRow, ambiguous, err := s.aliasesAt(ctx, branch, snapshotID)
	if err != nil {
		return res, err
	}
	person := func(row int) (uuid.UUID, bool) {
		id, ok := byRow[row]
		return id, ok && !ambiguous[row]
	}

	var games []extract.Game
	rows := map[int]bool{}
	for _, g := range snap.Games {
		if g.SeasonIndex == season && extract.IsExtraGameRow(g.Row) {
			games = append(games, g)
			rows[g.Row] = true
			res.Plays += len(g.ScoringPlays)
		}
	}
	var lines []extract.PlayerGameStat
	for _, l := range snap.PlayerGameStats {
		if !rows[l.GameRow] {
			continue
		}
		if _, ok := person(l.PlayerRow); !ok {
			res.Skipped++
			continue
		}
		lines = append(lines, l)
	}
	res.Games, res.Lines = len(games), len(lines)

	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return res, err
	}
	defer tx.Rollback(ctx)
	if err := writeGames(ctx, tx, branch, snapshotID, games, person); err != nil {
		return res, err
	}
	if err := writeGameLines(ctx, tx, branch, season, snapshotID, lines, person); err != nil {
		return res, err
	}

	var newest int
	if err := tx.QueryRow(ctx, `SELECT max(id) FROM snapshot WHERE branch_id = $1 AND season_index = $2`, branch, season).Scan(&newest); err != nil {
		return res, err
	}
	if newest == snapshotID {
		before, err := countGames(ctx, tx, branch, season)
		if err != nil {
			return res, err
		}
		if err := dropVanishedGames(ctx, tx, branch, season, snap.Games); err != nil {
			return res, err
		}
		after, err := countGames(ctx, tx, branch, season)
		if err != nil {
			return res, err
		}
		res.Dropped = before - after
	}

	cfp, err := playoffGames(ctx, tx, branch)
	if err != nil {
		return res, err
	}
	offset := snap.Season.Year - snap.Season.SeasonIndex
	for _, h := range snap.TeamHistory {
		post := markPlayoffs(h, cfp, offset)
		if reflect.DeepEqual(post, h.Postseason) {
			continue
		}
		b, _ := json.Marshal(post)
		tag, err := tx.Exec(ctx, `UPDATE team_history SET postseason = $1 WHERE branch_id = $2 AND team_id = $3 AND year = $4`, b, branch, h.TeamID, h.Year)
		if err != nil {
			return res, err
		}
		res.History += int(tag.RowsAffected())
	}
	return res, tx.Commit(ctx)
}

func countGames(ctx context.Context, tx pgx.Tx, branch, season int) (int64, error) {
	var n int64
	err := tx.QueryRow(ctx, `SELECT count(*) FROM game WHERE branch_id = $1 AND season_index = $2`, branch, season).Scan(&n)
	return n, err
}

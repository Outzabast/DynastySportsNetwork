package extract

import (
	"slices"
	"strings"

	"github.com/leaguelines/cfb-dynasty/dynasty"
)

// Game types, as stored on Game.GameType.
const (
	GameConference       = "conference"
	GameNonConference    = "nonconference"
	GameConfChampionship = "conf_championship"
	GameBowl             = "bowl"
	GamePlayoff          = "playoff"
	GameNationalChamp    = "national_championship"
)

// rows resolves an array-store reference to its member records.
func (x *extractor) rows(ref *dynasty.RecordReference) []dynasty.Record {
	var out []dynasty.Record
	for _, m := range x.arrayRefs(ref) {
		t, ok := x.f.GetTableByID(m.TableID)
		if !ok || t == nil || t.ReadRecords() != nil {
			continue
		}
		if r, ok := x.row(t, int(m.RowNumber)); ok {
			out = append(out, r)
		}
	}
	return out
}

func isIndependent(conf string) bool {
	return conf == "" || strings.Contains(strings.ToLower(conf), "independ")
}

// conferences reads each conference's divisions and title game. Teams get a
// division only when their conference is actually split (two or more).
func (x *extractor) conferences(snap *Snapshot) {
	ct := x.table("Conference")
	if ct == nil {
		return
	}
	teamIdx := map[int]int{}
	for i, t := range snap.Teams {
		teamIdx[t.ID] = i
	}
	for _, r := range ct.Records {
		name := strF(r, "Name")
		if name == "" {
			continue // unused conference slot
		}
		c := Conference{Name: name}
		if strF(r, "ChampionshipGameType") != "NONE" {
			c.ChampGame = strF(r, "ConfChampGameName")
		}
		for _, d := range x.rows(refF(r, "Divisions")) {
			div := Division{Name: strF(d, "Name")}
			for _, m := range x.arrayRefs(refF(d, "Teams")) {
				if id, ok := x.teamIDByRow[int(m.RowNumber)]; ok {
					div.TeamIDs = append(div.TeamIDs, id)
				}
			}
			if len(div.TeamIDs) > 0 {
				c.Divisions = append(c.Divisions, div)
			}
		}
		if len(c.Divisions) > 1 {
			for _, d := range c.Divisions {
				for _, id := range d.TeamIDs {
					if i, ok := teamIdx[id]; ok {
						snap.Teams[i].Division = d.Name
					}
				}
			}
		}
		snap.Conferences = append(snap.Conferences, c)
	}
}

// seasonConferences pins each team's conference and division to the season
// the save is labeled with. Realignment applies in the offseason while the
// save still carries the finished season's label, so by then the live Team
// and Conference rows show next season's lineup (a team promoted to the SEC
// would turn its CUSA title game into an "SEC Championship"). Each team's
// season-by-season history keeps the conference it played that year in, so
// when that differs from the live one, history wins and the conference
// structure is rebuilt from it. In-season saves are left as they are.
func (x *extractor) seasonConferences(snap *Snapshot) {
	type confDiv struct{ conf, div string }
	played := map[int]confDiv{}
	for _, h := range snap.TeamHistory {
		if h.Year == snap.Season.Year && h.Conference != "" {
			played[h.TeamID] = confDiv{h.Conference, h.Division}
		}
	}
	realigned := false
	for _, t := range snap.Teams {
		if h, ok := played[t.ID]; ok && h.conf != t.Conference {
			realigned = true
			break
		}
	}
	if !realigned {
		return
	}
	for i := range snap.Teams {
		if h, ok := played[snap.Teams[i].ID]; ok {
			snap.Teams[i].Conference = h.conf
		}
	}
	// Rebuild each conference's divisions from the teams that played in it,
	// keeping the save's division order where the names still exist.
	for ci := range snap.Conferences {
		c := &snap.Conferences[ci]
		var order []string
		members := map[string][]int{}
		for _, d := range c.Divisions {
			order = append(order, d.Name)
		}
		for _, t := range snap.Teams {
			if t.Conference != c.Name {
				continue
			}
			div := played[t.ID].div
			if _, ok := members[div]; !ok && !slices.Contains(order, div) {
				order = append(order, div)
			}
			members[div] = append(members[div], t.ID)
		}
		c.Divisions = nil
		for _, name := range order {
			if len(members[name]) > 0 {
				c.Divisions = append(c.Divisions, Division{Name: name, TeamIDs: members[name]})
			}
		}
		split := len(c.Divisions) > 1
		for i := range snap.Teams {
			if snap.Teams[i].Conference == c.Name {
				snap.Teams[i].Division = ""
				if split {
					snap.Teams[i].Division = played[snap.Teams[i].ID].div
				}
			}
		}
	}
}

// bowlInfo names the bowl a game references and whether it is a CFP game.
func (x *extractor) bowlInfo(ref *dynasty.RecordReference) (name string, playoff, ok bool) {
	if ref == nil {
		return "", false, false
	}
	t, found := x.f.GetTableByID(ref.TableID)
	if !found || t == nil || t.ReadRecords() != nil {
		return "", false, false
	}
	r, found := x.row(t, int(ref.RowNumber))
	if !found {
		return "", false, false
	}
	return strF(r, "Name"), boolF(r, "IsPlayoffBowl"), true
}

// playoffName names a CFP game by its round. The stock game's CFP bowls are
// already named for the round ("CFP Quarterfinal"); a mod that hosts rounds
// at named bowls (the Rose Bowl, the Fenway Bowl) gets the round first and
// the host bowl after it, so every CFP game still reads as one.
func playoffName(bowl, weekType string) string {
	if strings.HasPrefix(bowl, "CFP") || strings.Contains(bowl, "National Championship") {
		return bowl
	}
	round, ok := cfpRounds[weekType]
	if !ok {
		round = "CFP"
	}
	if bowl == "" {
		return round
	}
	return round + " (" + bowl + ")"
}

// cfpRounds maps a postseason week to its CFP round.
var cfpRounds = map[string]string{
	"BowlSeason1":          "CFP First Round",
	"BowlSeason2":          "CFP Quarterfinal",
	"BowlSeason3":          "CFP Semifinal",
	"NationalChampionship": "National Championship",
}

// gameType classifies one game. confOf maps team id to its conference.
func gameType(weekType string, week, confChampWeek int, home, away int, confOf map[int]string, bowl string, hasBowl, playoff bool) string {
	switch {
	case hasBowl && playoff && (weekType == "NationalChampionship" || strings.Contains(bowl, "National Championship")):
		return GameNationalChamp
	case hasBowl && playoff:
		return GamePlayoff
	case hasBowl:
		return GameBowl
	case weekType != "RegularSeason":
		return ""
	}
	hc, ac := confOf[home], confOf[away]
	if hc == "" || hc != ac || isIndependent(hc) {
		return GameNonConference
	}
	if confChampWeek > 0 && week >= confChampWeek {
		return GameConfChampionship
	}
	return GameConference
}

// teamHistory reads each team's season-by-season record from the save.
// Postseason entries resolve through the bowl list: the game stores ordinary
// bowls in the same slots as CFP rounds, so the bowl itself decides.
func (x *extractor) teamHistory(snap *Snapshot) {
	tt := x.table("Team")
	if tt == nil {
		return
	}
	type bowl struct {
		name    string
		playoff bool
	}
	bowls := map[int]bowl{}
	if bt := x.table("BowlGame"); bt != nil {
		for _, r := range bt.Records {
			if n := strF(r, "Name"); n != "" {
				bowls[intF(r, "PresentationId")] = bowl{n, boolF(r, "IsPlayoffBowl")}
			}
		}
	}
	// New Year's Six bowls host CFP quarterfinals and semifinals in some
	// seasons; they live in their own table.
	if pt := x.table("PlayoffBowlsInfo"); pt != nil {
		for _, r := range pt.Records {
			if n := strF(r, "Name"); n != "" {
				bowls[intF(r, "PresentationId")] = bowl{n, true}
			}
		}
	}
	// The four slots are postseason weeks; ordinary bowls share them with
	// CFP rounds, so the bowl decides whether it was a playoff game.
	slots := [][3]string{
		{"FirstRoundCFPBowlGameResult", "FirstRoundCFPBowlPresentationId", "CFP First Round"},
		{"QuarterFinalsBowlGameResult", "QuarterFinalsBowlPresentationId", "CFP Quarterfinal"},
		{"SemiFinalsBowlGameResult", "SemiFinalsBowlPresentationId", "CFP Semifinal"},
		{"NationalBowlGameResult", "NationalBowlPresentationId", "National Championship"},
	}
	// The postseason week each slot is played in (SeasonGame.SeasonWeek).
	postseasonWeeks := [4]int{17, 18, 19, 20}
	for _, r := range tt.Records {
		id, ok := x.teamIDByRow[r.Index]
		if !ok {
			continue
		}
		for _, h := range x.rows(refF(r, "TeamSeriesHistory")) {
			y := TeamHistoryYear{
				TeamID: id, Year: intF(h, "Year"), CoachName: strF(h, "CoachName"),
				Conference: strF(h, "ConferenceName"), Division: strF(h, "DivisionName"),
				Wins: intF(h, "Wins"), Losses: intF(h, "Losses"), Ties: intF(h, "Ties"),
				ConfWins: intF(h, "ConferenceWins"), ConfLosses: intF(h, "ConferenceLosses"),
				FinalRank: intF(h, "FinalMediaRank"), ConfStanding: intF(h, "FinalConferenceStanding"),
			}
			if e := strF(h, "ConfChampionshipConferenceEnum"); e != "" && e != "None" && e != "Invalid_" {
				y.ConfChamp = true
			}
			if y.Year == 0 || (y.Wins+y.Losses+y.Ties == 0 && y.CoachName == "") {
				continue
			}
			for i, s := range slots {
				res := strF(h, s[0])
				if res != "Win" && res != "Loss" {
					continue
				}
				b := bowls[intF(h, s[1])]
				p := PostseasonResult{Bowl: b.name, Playoff: b.playoff, Won: res == "Win", Week: postseasonWeeks[i]}
				if p.Playoff {
					p.Round = s[2]
				}
				if p.Bowl == "" {
					p.Bowl = "Bowl game"
				}
				y.Postseason = append(y.Postseason, p)
			}
			snap.TeamHistory = append(snap.TeamHistory, y)
		}
	}
}

// weeklyAwardSeasons maps PlayerAward rows to the season they were won in.
// The PlayerAward table keeps two seasons of weekly awards with nothing on
// the row to tell them apart; Awards.WeeklyAwards lists this season's and
// Awards.LastSeasonWeeklyAwards last season's.
func (x *extractor) weeklyAwardSeasons(season int) map[int]int {
	out := map[int]int{}
	aw := x.table("Awards")
	pa := x.table("PlayerAward")
	if aw == nil || pa == nil || len(aw.Records) == 0 {
		return out
	}
	lists := []struct {
		field  string
		season int
	}{{"LastSeasonWeeklyAwards", season - 1}, {"WeeklyAwards", season}}
	for _, l := range lists {
		for _, ref := range x.arrayRefs(refF(aw.Records[0], l.field)) {
			if ref.TableID == pa.Header.TableID {
				out[int(ref.RowNumber)] = l.season
			}
		}
	}
	return out
}

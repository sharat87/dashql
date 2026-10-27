package server

import (
	"context"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Code names the things it uses by a literal tag — db`Title`,
// connection`Title` — precisely so that a regexp is enough to know what a
// script or dashboard uses without running it. The link tables
// ({script,dashboard}_{databases,connections}) record that, synced from the
// code on every save; they drive the pages' counts, the delete guards and the
// rewrite of the tag when a title changes. All four tables have the same
// shape, so the sync and the rename are written once, over these two types.

// codeRef is a kind of thing code names by tag.
type codeRef struct {
	tag    string         // db / connection
	re     *regexp.Regexp // matches tag`Title`
	table  string         // databases / connections — has id, team_id, title
	suffix string         // the link table is {owner.name}_{suffix}
	col    string         // the link's column naming the referenced row
}

var (
	databaseRef = codeRef{
		tag: "db", re: regexp.MustCompile("\\bdb`([^`$]+)`"),
		table: "databases", suffix: "databases", col: "database_id",
	}
	connectionRef = codeRef{
		tag: "connection", re: regexp.MustCompile("\\bconnection`([^`$]+)`"),
		table: "connections", suffix: "connections", col: "connection_id",
	}
	codeRefs = []codeRef{databaseRef, connectionRef}
)

// codeOwner is a table whose rows hold code: it has id, team_id and code.
type codeOwner struct {
	table string // scripts / dashboards
	name  string // script / dashboard — the link tables' prefix
}

var (
	scriptCode    = codeOwner{table: "scripts", name: "script"}
	dashboardCode = codeOwner{table: "dashboards", name: "dashboard"}
	codeOwners    = []codeOwner{scriptCode, dashboardCode}
)

func (o codeOwner) linkTable(ref codeRef) string { return o.name + "_" + ref.suffix }
func (o codeOwner) linkCol() string              { return o.name + "_id" }

// titles returns the titles a piece of code names with this tag, trimmed,
// deduped, in the order they first appear.
func (ref codeRef) titles(code string) []string {
	var out []string
	seen := map[string]bool{}
	for _, m := range ref.re.FindAllStringSubmatch(code, -1) {
		title := strings.TrimSpace(m[1])
		if title == "" || seen[title] {
			continue
		}
		seen[title] = true
		out = append(out, title)
	}
	return out
}

// syncCodeLinks rewrites a code row's link rows — databases and connections —
// from its code. A title that is not one of the user's is skipped: it is a
// runtime error when the code runs, not a reason to refuse a save.
func syncCodeLinks(ctx context.Context, q pgxQueryer, owner codeOwner, teamID, ownerID int64, code string) error {
	for _, ref := range codeRefs {
		link := owner.linkTable(ref)
		if _, err := q.Exec(ctx, `DELETE FROM `+link+` WHERE `+owner.linkCol()+` = $1`, ownerID); err != nil {
			return err
		}
		titles := ref.titles(code)
		if len(titles) == 0 {
			continue
		}
		if _, err := q.Exec(ctx,
			`INSERT INTO `+link+` (`+owner.linkCol()+`, `+ref.col+`)
			 SELECT $1, id FROM `+ref.table+` WHERE team_id = $2 AND title = ANY($3)
			 ON CONFLICT DO NOTHING`, ownerID, teamID, titles); err != nil {
			return err
		}
	}
	return nil
}

// saveCode is what follows the write of a script's or dashboard's row, in
// the same transaction: its links re-derived from the code, and a version
// recorded if the code changed.
func saveCode(ctx context.Context, tx pgx.Tx, owner codeOwner, teamID, ownerID int64, code string) error {
	if err := syncCodeLinks(ctx, tx, owner, teamID, ownerID, code); err != nil {
		return err
	}
	return recordCodeVersion(ctx, tx, owner.name, ownerID, code)
}

// renameInCode rewrites tag`Old` to tag`New` in every script and dashboard of
// this user that uses the row. It runs inside the same transaction as the
// title change, so a rename is atomic across the config and the code.
func renameInCode(ctx context.Context, q pgxQueryer, ref codeRef, teamID, id int64, oldTitle, newTitle string) error {
	oldTag, newTag := ref.tag+"`"+oldTitle+"`", ref.tag+"`"+newTitle+"`"
	for _, owner := range codeOwners {
		if _, err := q.Exec(ctx, `
			UPDATE `+owner.table+` c SET code = replace(c.code, $1, $2)
			FROM `+owner.linkTable(ref)+` l
			WHERE l.`+owner.linkCol()+` = c.id AND l.`+ref.col+` = $3 AND c.team_id = $4
			  AND position($1 in c.code) > 0`,
			oldTag, newTag, id, teamID); err != nil {
			return err
		}
	}
	// Code that already named the new title, for a row that did not
	// exist under it, is linked now.
	return linkNamedCode(ctx, q, ref, teamID, id, newTitle)
}

// linkNamedCode links row id to every script and dashboard of the user whose
// code names it — for a row created, or renamed, after the code was saved.
// Code may name a database or connection before it exists (a script saves;
// a dashboard saves when the only thing wrong is a missing connection), and
// syncCodeLinks only links what exists at save time, so without this the
// counts and the delete guard would miss it.
func linkNamedCode(ctx context.Context, q pgxQueryer, ref codeRef, teamID, id int64, title string) error {
	for _, owner := range codeOwners {
		rows, err := q.Query(ctx,
			`SELECT id, code FROM `+owner.table+` WHERE team_id = $1 AND position($2 in code) > 0`,
			teamID, ref.tag+"`")
		if err != nil {
			return err
		}
		var ids []int64
		for rows.Next() {
			var ownerID int64
			var code string
			if err := rows.Scan(&ownerID, &code); err != nil {
				rows.Close()
				return err
			}
			if slices.Contains(ref.titles(code), title) {
				ids = append(ids, ownerID)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, ownerID := range ids {
			if _, err := q.Exec(ctx,
				`INSERT INTO `+owner.linkTable(ref)+` (`+owner.linkCol()+`, `+ref.col+`) VALUES ($1, $2)
				 ON CONFLICT DO NOTHING`, ownerID, id); err != nil {
				return err
			}
		}
	}
	return nil
}

// renameDatabaseInCode rewrites db`Old` to db`New` for a renamed database.
func renameDatabaseInCode(ctx context.Context, q pgxQueryer, teamID, databaseID int64, oldTitle, newTitle string) error {
	return renameInCode(ctx, q, databaseRef, teamID, databaseID, oldTitle, newTitle)
}

// renameConnectionInCode rewrites connection`Old` to connection`New` for a
// renamed connection.
func renameConnectionInCode(ctx context.Context, q pgxQueryer, teamID, connectionID int64, oldTitle, newTitle string) error {
	return renameInCode(ctx, q, connectionRef, teamID, connectionID, oldTitle, newTitle)
}

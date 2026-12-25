package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// backupVersion is the version of the export's format. Raise it when old files can no longer be read.
const backupVersion = 1

// Backup holds everything that an export saves. Hashes of keys, codes, visitors and addresses stay out.
type Backup struct {
	Version    int       `json:"version"`
	ExportedAt time.Time `json:"exportedAt"`
	BackupSums
	Sites          []BackupSite `json:"sites"`
	DailyTotals    []BackupDay  `json:"dailyTotals"`
	DailyBreakdown []BackupView `json:"dailyBreakdown"`
}

// BackupSums is what the lists must add up to. A list that lost its end, or is missing, is still valid JSON, so
// only these numbers show it.
type BackupSums struct {
	Rows    ListNumbers `json:"rows"`
	Views   ListNumbers `json:"views"`
	Uniques ListNumbers `json:"uniques"` // the breakdown has none
}

// ListNumbers is one number for each list.
type ListNumbers struct {
	Sites          int64 `json:"sites"`
	DailyTotals    int64 `json:"dailyTotals"`
	DailyBreakdown int64 `json:"dailyBreakdown"`
}

// BackupSite is a site with its settings. Counted totals and starting counts stay apart.
type BackupSite struct {
	SiteID          string    `json:"siteId"`
	Origin          string    `json:"origin"`
	State           string    `json:"state"`
	OwnSite         bool      `json:"ownSite"`
	RefreshSeconds  int       `json:"refreshSeconds"`
	WindowMinutes   int       `json:"windowMinutes"`
	AnalyticsPublic bool      `json:"analyticsPublic"`
	CreatedAt       time.Time `json:"createdAt"`
	TotalViews      int64     `json:"totalViews"`
	UniqueVisitors  int64     `json:"uniqueVisitors"`
	StartingViews   int64     `json:"startingViews"`
	StartingUniques int64     `json:"startingUniques"`
}

// BackupDay is one day of a site.
type BackupDay struct {
	SiteID         string `json:"siteId"`
	Day            string `json:"day"` // YYYY-MM-DD
	TotalViews     int64  `json:"totalViews"`
	UniqueVisitors int64  `json:"uniqueVisitors"`
}

// BackupView is one entry of a day's lists, like the views from one country.
type BackupView struct {
	SiteID     string `json:"siteId"`
	Day        string `json:"day"`
	Dimension  string `json:"dimension"`
	Name       string `json:"name"`
	TotalViews int64  `json:"totalViews"`
}

// Export reads all counts as they were at one moment, so that the numbers belong together. Visits go on.
func (s *Store) Export(ctx context.Context) (Backup, error) {
	var backup Backup
	oneMoment := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
	err := pgx.BeginTxFunc(ctx, s.pool, oneMoment, func(tx pgx.Tx) (err error) {
		backup, err = readBackup(ctx, tx)
		return err
	})
	if err != nil {
		return Backup{}, fmt.Errorf("export: %w", err)
	}
	return backup, nil
}

// readBackup reads the lists and adds them up.
func readBackup(ctx context.Context, tx pgx.Tx) (Backup, error) {
	b := Backup{Version: backupVersion, ExportedAt: time.Now().UTC()}
	var err error
	b.Sites, err = readList[BackupSite](ctx, tx, `
		SELECT site_id, origin, state, own_site, refresh_seconds, window_minutes, analytics_public, created_at,
		       total_views, unique_visitors, starting_views, starting_uniques
		FROM sites ORDER BY site_id COLLATE "C"`)
	if err != nil {
		return Backup{}, fmt.Errorf("read sites: %w", err)
	}
	for i := range b.Sites {
		b.Sites[i].CreatedAt = b.Sites[i].CreatedAt.UTC()
	}
	b.DailyTotals, err = readList[BackupDay](ctx, tx, `
		SELECT site_id, to_char(day, 'YYYY-MM-DD'), total_views, unique_visitors
		FROM daily_totals ORDER BY site_id COLLATE "C", day`)
	if err != nil {
		return Backup{}, fmt.Errorf("read daily totals: %w", err)
	}
	b.DailyBreakdown, err = readList[BackupView](ctx, tx, `
		SELECT site_id, to_char(day, 'YYYY-MM-DD'), dimension, name, total_views
		FROM daily_breakdown ORDER BY site_id COLLATE "C", day, dimension COLLATE "C", name COLLATE "C"`)
	if err != nil {
		return Backup{}, fmt.Errorf("read daily breakdown: %w", err)
	}
	b.BackupSums = b.addUp()
	return b, nil
}

// readList runs a query whose columns are in the order of T's fields.
func readList[T any](ctx context.Context, tx pgx.Tx, sql string) ([]T, error) {
	rows, err := tx.Query(ctx, sql)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[T])
}

// addUp counts the rows of each list and adds up their numbers.
func (b Backup) addUp() BackupSums {
	var sums BackupSums
	sums.Rows = ListNumbers{int64(len(b.Sites)), int64(len(b.DailyTotals)), int64(len(b.DailyBreakdown))}
	for _, site := range b.Sites {
		sums.Views.Sites += site.TotalViews
		sums.Uniques.Sites += site.UniqueVisitors
	}
	for _, day := range b.DailyTotals {
		sums.Views.DailyTotals += day.TotalViews
		sums.Uniques.DailyTotals += day.UniqueVisitors
	}
	for _, view := range b.DailyBreakdown {
		sums.Views.DailyBreakdown += view.TotalViews
	}
	return sums
}

// ErrNotEmpty means that the database has sites, which a restore would mix with older numbers.
var ErrNotEmpty = errors.New("the database already has sites; restore into an empty one")

// Check finds an export that is not complete. It does not judge the numbers: an odd export is better than none.
func (b Backup) Check() error {
	if b.Version != backupVersion {
		return fmt.Errorf("the export has version %d, but only version %d can be read", b.Version, backupVersion)
	}
	if b.Sites == nil || b.DailyTotals == nil || b.DailyBreakdown == nil {
		return errors.New("a list is missing in the export")
	}
	if b.BackupSums != b.addUp() {
		return errors.New("the lists do not add up to the numbers that the export announces")
	}
	return nil
}

// Import saves an export in a database without sites. After an error nothing is saved.
func (s *Store) Import(ctx context.Context, b Backup) error {
	if err := b.Check(); err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// Nobody can add a site until the end, not even a second import.
		if _, err := tx.Exec(ctx, `LOCK TABLE sites IN SHARE ROW EXCLUSIVE MODE`); err != nil {
			return fmt.Errorf("lock sites: %w", err)
		}
		var hasSites bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM sites)`).Scan(&hasSites); err != nil {
			return fmt.Errorf("look for sites: %w", err)
		}
		if hasSites {
			return ErrNotEmpty
		}

		err := writeList(ctx, tx, "sites", []string{
			"site_id", "origin", "state", "own_site", "refresh_seconds", "window_minutes", "analytics_public", "created_at",
			"total_views", "unique_visitors", "starting_views", "starting_uniques",
		}, b.Sites, func(s BackupSite) []any {
			return []any{
				s.SiteID, s.Origin, s.State, s.OwnSite, s.RefreshSeconds, s.WindowMinutes, s.AnalyticsPublic, s.CreatedAt,
				s.TotalViews, s.UniqueVisitors, s.StartingViews, s.StartingUniques,
			}
		})
		if err != nil {
			return err
		}
		err = writeList(ctx, tx, "daily_totals", []string{"site_id", "day", "total_views", "unique_visitors"},
			b.DailyTotals, func(d BackupDay) []any {
				return []any{d.SiteID, d.Day, d.TotalViews, d.UniqueVisitors}
			})
		if err != nil {
			return err
		}
		err = writeList(ctx, tx, "daily_breakdown", []string{"site_id", "day", "dimension", "name", "total_views"},
			b.DailyBreakdown, func(v BackupView) []any {
				return []any{v.SiteID, v.Day, v.Dimension, v.Name, v.TotalViews}
			})
		if err != nil {
			return err
		}

		saved, err := readBackup(ctx, tx)
		if err != nil {
			return err
		}
		if saved.BackupSums != b.BackupSums {
			return errors.New("the saved numbers differ from the export, so nothing was kept")
		}
		return nil
	})
}

// writeList adds every row of a list to a table.
func writeList[T any](ctx context.Context, tx pgx.Tx, table string, columns []string, list []T, values func(T) []any) error {
	_, err := tx.CopyFrom(ctx, pgx.Identifier{table}, columns, pgx.CopyFromSlice(len(list), func(i int) ([]any, error) {
		return values(list[i]), nil
	}))
	if err != nil {
		return fmt.Errorf("write %s: %w", table, err)
	}
	return nil
}

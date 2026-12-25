package visits

import "time"

// Limit is how often one network address may do something in a period, which starts with its first request.
type Limit struct {
	Name   string // the limit_type in the database, also used in logs
	Max    int
	Period time.Duration
}

// These limits cover all sites together.
var (
	VisitsPerMinute = Limit{Name: "visits_minute", Max: 30, Period: time.Minute}
	ReadsPerMinute  = Limit{Name: "reads_minute", Max: 60, Period: time.Minute}
	StatsPerMinute  = Limit{Name: "stats_minute", Max: 5, Period: time.Minute}
)

// MaxViewsPerDay caps what one address adds to one site on a day in India. The day ends at midnight there and not
// after a fixed time, so this is no Limit.
const (
	MaxViewsPerDay  = 500
	ViewsPerDayName = "views_day" // like the names above
)

// NewVisitorsPerWindow caps the unique visitors that one address adds to one site. Without it, a script could
// look like many people by changing its browser name.
func NewVisitorsPerWindow(windowMinutes int) Limit {
	return Limit{Name: "uniques_window", Max: 20, Period: time.Duration(windowMinutes) * time.Minute}
}

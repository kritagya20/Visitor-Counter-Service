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
)

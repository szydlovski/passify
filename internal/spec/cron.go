package spec

import (
	"time"

	"github.com/robfig/cron/v3"
)

var cronParser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.Descriptor)

// Schedule says when a cron job runs next.
type Schedule interface{ Next(time.Time) time.Time }

// ParseSchedule reads a five-field cron expression or a descriptor
// (@hourly, @daily, @every 10m).
func ParseSchedule(expr string) (Schedule, error) {
	return cronParser.Parse(expr)
}

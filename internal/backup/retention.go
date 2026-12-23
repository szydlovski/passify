package backup

import (
	"fmt"
	"time"
)

// Target is one place a backup is copied to, and how long copies stay there.
//
// Every backup of the last KeepDays days stays. After that, the last backup
// of each of KeepWeeks weeks and of each of KeepMonths months.
type Target struct {
	Storage    string `json:"storage"` // a storage location's id
	KeepDays   int    `json:"keepDays"`
	KeepWeeks  int    `json:"keepWeeks,omitempty"`
	KeepMonths int    `json:"keepMonths,omitempty"`
}

func (t *Target) normalize() {
	if t.KeepDays < 1 {
		t.KeepDays = 14
	}
	t.KeepDays = min(t.KeepDays, 3650)
	t.KeepWeeks = min(max(t.KeepWeeks, 0), 520)
	t.KeepMonths = min(max(t.KeepMonths, 0), 120)
}

// alwaysKeep is how many of the newest copies stay whatever their age, so a
// long outage never empties a target.
const alwaysKeep = 3

// expired picks which backups of one item may go: times are when each was
// made, newest first. Weeks and months are counted by the backups that
// exist, not by the calendar, so a gap costs nothing.
func (t Target) expired(times []time.Time, now time.Time) []bool {
	out := make([]bool, len(times))
	cutoff := now.AddDate(0, 0, -t.KeepDays)
	weeks, months := map[string]bool{}, map[string]bool{}
	for i, at := range times {
		at = at.In(now.Location())
		keep := i < alwaysKeep || at.After(cutoff)
		y, w := at.ISOWeek()
		if k := fmt.Sprintf("%d-%d", y, w); !weeks[k] && len(weeks) < t.KeepWeeks {
			weeks[k], keep = true, true
		}
		if k := at.Format("2006-01"); !months[k] && len(months) < t.KeepMonths {
			months[k], keep = true, true
		}
		out[i] = !keep
	}
	return out
}

// longest is the rule in days alone, for versions that know nothing else: it
// keeps more rather than less.
func (t Target) longest() int {
	return max(t.KeepDays, 7*t.KeepWeeks, 31*t.KeepMonths)
}

// inactiveAfter is when an item that is no longer backed up (its service is
// gone, renamed or its policy changed) stops taking room on this server.
const inactiveAfter = 30 * 24 * time.Hour

// localExpired is the same choice for this server's own copies: the newest
// keep of each item, and of one that is no longer backed up the last copy
// only, or none when a target has it.
func localExpired(times []time.Time, keep int, elsewhere bool, now time.Time) []bool {
	if len(times) > 0 && now.Sub(times[0]) > inactiveAfter {
		keep = 1
		if elsewhere {
			keep = 0
		}
	}
	out := make([]bool, len(times))
	for i := range times {
		out[i] = i >= keep
	}
	return out
}

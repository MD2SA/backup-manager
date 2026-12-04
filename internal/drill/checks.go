package drill

import (
	"fmt"
	"sort"
	"strings"
)

// maxRowDropRatio is how much a table may shrink between two passing drills
// before the drill fails. A backup that suddenly loses most of its rows is a
// strong signal that the dump captured an empty or broken database.
const maxRowDropRatio = 0.5

// Check is one assertion evaluated against a restored database.
type Check struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail,omitempty"`
}

const (
	CheckPassed = "passed"
	CheckFailed = "failed"
)

// Evaluate compares the restored table row counts with the previous passing
// drill. It always produces a baseline check; when a previous drill exists it
// also verifies that no table disappeared and that no table lost most of its
// rows.
func Evaluate(tables map[string]int64, previous map[string]int64) []Check {
	checks := make([]Check, 0, 3)

	if len(tables) == 0 {
		checks = append(checks, Check{
			Name:   "tables_present",
			Status: CheckFailed,
			Detail: "the restored database has no user tables",
		})
		return checks
	}
	checks = append(checks, Check{
		Name:   "tables_present",
		Status: CheckPassed,
		Detail: fmt.Sprintf("%d user tables restored", len(tables)),
	})

	if len(previous) == 0 {
		checks = append(checks, Check{
			Name:   "baseline_recorded",
			Status: CheckPassed,
			Detail: "no previous passing drill for this profile; row counts recorded as the baseline",
		})
		return checks
	}

	missing := make([]string, 0)
	for name := range previous {
		if _, ok := tables[name]; !ok {
			missing = append(missing, name)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		checks = append(checks, Check{
			Name:   "expected_tables",
			Status: CheckFailed,
			Detail: "tables missing from the restore: " + strings.Join(missing, ", "),
		})
	} else {
		checks = append(checks, Check{
			Name:   "expected_tables",
			Status: CheckPassed,
			Detail: fmt.Sprintf("all %d tables from the previous drill are present", len(previous)),
		})
	}

	shrunk := make([]string, 0)
	names := make([]string, 0, len(tables))
	for name := range tables {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		before, ok := previous[name]
		if !ok || before == 0 {
			continue
		}
		after := tables[name]
		if float64(after) < float64(before)*(1-maxRowDropRatio) {
			shrunk = append(shrunk, fmt.Sprintf("%s (%d -> %d)", name, before, after))
		}
	}
	if len(shrunk) > 0 {
		checks = append(checks, Check{
			Name:   "row_counts",
			Status: CheckFailed,
			Detail: "tables lost more than half of their rows: " + strings.Join(shrunk, ", "),
		})
	} else {
		checks = append(checks, Check{
			Name:   "row_counts",
			Status: CheckPassed,
			Detail: "no table lost more than half of its rows compared with the previous drill",
		})
	}

	return checks
}

// AllPassed reports whether every check passed.
func AllPassed(checks []Check) bool {
	for _, check := range checks {
		if check.Status != CheckPassed {
			return false
		}
	}
	return len(checks) > 0
}

// RowCount totals all table row counts.
func RowCount(tables map[string]int64) int64 {
	var total int64
	for _, rows := range tables {
		total += rows
	}
	return total
}

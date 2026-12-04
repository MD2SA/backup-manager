package drill

import "testing"

func TestEvaluateRejectsEmptyDatabase(t *testing.T) {
	checks := Evaluate(map[string]int64{}, nil)
	if len(checks) != 1 || checks[0].Status != CheckFailed {
		t.Fatalf("expected one failed check, got %+v", checks)
	}
}

func TestEvaluateRecordsBaselineOnFirstDrill(t *testing.T) {
	checks := Evaluate(map[string]int64{"public.users": 10}, nil)
	if !AllPassed(checks) {
		t.Fatalf("first drill should pass: %+v", checks)
	}
	found := false
	for _, check := range checks {
		if check.Name == "baseline_recorded" {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing baseline check: %+v", checks)
	}
}

func TestEvaluateFailsOnMissingTable(t *testing.T) {
	checks := Evaluate(
		map[string]int64{"public.users": 10},
		map[string]int64{"public.users": 10, "public.orders": 5},
	)
	if AllPassed(checks) {
		t.Fatalf("missing table should fail: %+v", checks)
	}
}

func TestEvaluateFailsWhenRowsDropMoreThanHalf(t *testing.T) {
	checks := Evaluate(
		map[string]int64{"public.users": 40},
		map[string]int64{"public.users": 100},
	)
	if AllPassed(checks) {
		t.Fatalf("row drop should fail: %+v", checks)
	}
}

func TestEvaluateAllowsModerateRowDrop(t *testing.T) {
	checks := Evaluate(
		map[string]int64{"public.users": 60},
		map[string]int64{"public.users": 100},
	)
	if !AllPassed(checks) {
		t.Fatalf("moderate drop should pass: %+v", checks)
	}
}

func TestEvaluateAllowsGrowth(t *testing.T) {
	checks := Evaluate(
		map[string]int64{"public.users": 150},
		map[string]int64{"public.users": 100},
	)
	if !AllPassed(checks) {
		t.Fatalf("growth should pass: %+v", checks)
	}
}

func TestEvaluateIgnoresNewTables(t *testing.T) {
	checks := Evaluate(
		map[string]int64{"public.users": 100, "public.audit": 10},
		map[string]int64{"public.users": 100},
	)
	if !AllPassed(checks) {
		t.Fatalf("new tables should not fail: %+v", checks)
	}
}

func TestRowCount(t *testing.T) {
	if got := RowCount(map[string]int64{"a": 2, "b": 3}); got != 5 {
		t.Fatalf("RowCount = %d, want 5", got)
	}
}

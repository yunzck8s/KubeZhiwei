package service

import (
	"testing"
	"time"
)

func TestCronLoadScheduleLocationDefaults(t *testing.T) {
	loc, err := LoadScheduleLocation("")
	if err != nil {
		t.Fatalf("empty tz should default to Asia/Shanghai: %v", err)
	}
	if loc.String() != DefaultScheduleTimezone {
		t.Fatalf("got %s, want %s", loc.String(), DefaultScheduleTimezone)
	}
	if _, err := LoadScheduleLocation("Invalid/Zone_XYZ"); err == nil {
		t.Fatal("expected error for invalid timezone")
	}
}

func TestCronParseAndValidation(t *testing.T) {
	validExprs := []string{
		"* * * * *",
		"0 9 * * *",
		"*/15 8-18 * * 1-5",
		"0,30 9-17/2 1,15 * *",
		"5/20 * * * *",
		"0 9 * * 0",
		"0 9 * * 7",
		"0 9 * * 5-7",
		"0 9 * * 0,7",
		"0 0 1 jan,dec mon-fri",
		"CRON_TZ=UTC 0 9 * * *",
		"CRON_TZ=America/New_York 30 8 * * 1-5",
	}
	for _, expr := range validExprs {
		if _, err := ParseCron(expr); err != nil {
			t.Errorf("ParseCron(%q) unexpected error: %v", expr, err)
		}
	}

	invalidExprs := []string{
		"",
		"   ",
		"* * * *",
		"* * * * * *",
		"*/0 * * * *",
		"1-5/0 * * * *",
		"10-5 * * * *",
		"60 * * * *",
		"* 24 * * *",
		"* * 0 * *",
		"* * 32 * *",
		"* * * 0 *",
		"* * * 13 *",
		"* * * * 8",
		"CRON_TZ= * * * * *",
		"CRON_TZ=Bad/Zone * * * * *",
		"0, * * * *",
		"abc * * * *",
	}
	for _, expr := range invalidExprs {
		if _, err := ParseCron(expr); err == nil {
			t.Errorf("ParseCron(%q) expected error, got nil", expr)
		}
	}
}

func TestCronSunday0And7AndVixieDOMDOW(t *testing.T) {
	sh, _ := LoadScheduleLocation("Asia/Shanghai")

	// Sunday 0 and Sunday 7 must behave identically
	c0, err := ParseCron("0 9 * * 0")
	if err != nil {
		t.Fatal(err)
	}
	c7, err := ParseCron("0 9 * * 7")
	if err != nil {
		t.Fatal(err)
	}
	cRange, err := ParseCron("0 9 * * 5-7")
	if err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 11, 20, 8, 0, 0, 0, sh) // Friday
	n0 := c0.NextRun(from, sh)
	n7 := c7.NextRun(from, sh)
	wantSun := time.Date(2026, 11, 22, 9, 0, 0, 0, sh)
	if !n0.Equal(wantSun) || !n7.Equal(wantSun) {
		t.Fatalf("Sunday 0/7 mismatch: n0=%v n7=%v want=%v", n0, n7, wantSun)
	}
	// Friday..Sunday 5-7 should match Fri, Sat, Sun
	runs := cRange.NextRuns(from, sh, 3)
	if len(runs) != 3 || runs[0].Day() != 20 || runs[1].Day() != 21 || runs[2].Day() != 22 {
		t.Fatalf("5-7 range mismatch: %v", runs)
	}

	// Vixie DOM/DOW OR semantics: 15th OR Friday
	cOr, err := ParseCron("0 9 15 * 5")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 11, 14, 0, 0, 0, 0, sh) // Saturday
	orRuns := cOr.NextRuns(start, sh, 2)
	// Nov 15 (Sun, DOM=15) then Nov 20 (Fri, DOW=5)
	if len(orRuns) != 2 ||
		!orRuns[0].Equal(time.Date(2026, 11, 15, 9, 0, 0, 0, sh)) ||
		!orRuns[1].Equal(time.Date(2026, 11, 20, 9, 0, 0, 0, sh)) {
		t.Fatalf("Vixie DOM/DOW OR mismatch: %v", orRuns)
	}
}

func TestCronNextRunsLeapYearTZAndDST(t *testing.T) {
	sh, _ := LoadScheduleLocation("Asia/Shanghai")

	// Non-nil empty slice on count <= 0 or impossible Feb 31
	cFeb31, err := ParseCron("0 0 31 2 *")
	if err != nil {
		t.Fatal(err)
	}
	febRuns := cFeb31.NextRuns(time.Date(2026, 1, 1, 0, 0, 0, 0, sh), sh, 3)
	if febRuns == nil || len(febRuns) != 0 {
		t.Fatalf("expected non-nil empty slice for Feb 31, got %#v", febRuns)
	}
	if empty := cFeb31.NextRuns(time.Now(), sh, 0); empty == nil || len(empty) != 0 {
		t.Fatalf("expected non-nil empty slice for count=0, got %#v", empty)
	}

	// Leap day Feb 29
	cLeap, err := ParseCron("0 0 29 2 *")
	if err != nil {
		t.Fatal(err)
	}
	leapNext := cLeap.NextRun(time.Date(2025, 1, 1, 0, 0, 0, 0, sh), sh)
	if !leapNext.Equal(time.Date(2028, 2, 29, 0, 0, 0, 0, sh)) {
		t.Fatalf("leap day mismatch: got %v", leapNext)
	}

	// CRON_TZ overrides provided loc
	cTZ, err := ParseCron("CRON_TZ=UTC 0 9 * * *")
	if err != nil {
		t.Fatal(err)
	}
	tzNext := cTZ.NextRun(time.Date(2026, 11, 23, 10, 0, 0, 0, sh), sh) // 02:00 UTC
	wantUTC := time.Date(2026, 11, 23, 9, 0, 0, 0, time.UTC)
	if !tzNext.Equal(wantUTC) {
		t.Fatalf("CRON_TZ override failed: got %v, want %v", tzNext.UTC(), wantUTC)
	}

	// DST Spring-forward (2026-03-08 02:00 doesn't exist in America/New_York)
	ny, err := LoadScheduleLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	cSpring, err := ParseCron("30 2 * * *")
	if err != nil {
		t.Fatal(err)
	}
	beforeSpring := time.Date(2026, 3, 8, 1, 0, 0, 0, ny)
	springNext := cSpring.NextRun(beforeSpring, ny)
	// Skips March 8 (no 02:30) -> March 9 02:30 EDT
	wantSpring := time.Date(2026, 3, 9, 2, 30, 0, 0, ny)
	if !springNext.Equal(wantSpring) {
		t.Fatalf("DST spring-forward mismatch: got %v, want %v", springNext, wantSpring)
	}

	// DST Fall-back (2026-11-01 01:xx occurs twice): */30 must progress monotonically
	cFall, err := ParseCron("*/30 * * * *")
	if err != nil {
		t.Fatal(err)
	}
	beforeFall := time.Date(2026, 11, 1, 0, 50, 0, 0, ny)
	fallRuns := cFall.NextRuns(beforeFall, ny, 6)
	if len(fallRuns) != 6 {
		t.Fatalf("expected 6 runs across fall-back, got %d", len(fallRuns))
	}
	for i := 1; i < len(fallRuns); i++ {
		if !fallRuns[i].After(fallRuns[i-1]) {
			t.Fatalf("fall-back runs not strictly monotonic: %v", fallRuns)
		}
		if diff := fallRuns[i].Sub(fallRuns[i-1]); diff != 30*time.Minute {
			t.Fatalf("expected 30m step across fall-back, got %v (%v -> %v)", diff, fallRuns[i-1], fallRuns[i])
		}
	}
}

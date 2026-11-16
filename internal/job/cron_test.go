package job

import (
	"testing"
	"time"
)

func at(y int, mon time.Month, d, hh, mm int) time.Time {
	return time.Date(y, mon, d, hh, mm, 0, 0, time.UTC)
}

func TestParseCronNeedsFiveFields(t *testing.T) {
	for _, spec := range []string{"", "* * * *", "* * * * * *", "0 9 * * mon *"} {
		if _, err := ParseCron(spec); err == nil {
			t.Errorf("%q parsed; a cron expression is five fields", spec)
		}
	}
}

func TestParseCronRejectsWhatCannotBeScheduled(t *testing.T) {
	bad := map[string]string{
		"60 * * * *":  "minute out of range",
		"* 24 * * *":  "hour out of range",
		"* * 32 * *":  "day out of range",
		"* * * 13 *":  "month out of range",
		"* * * * 8":   "weekday out of range",
		"*/0 * * * *": "a step of zero",
		"5-1 * * * *": "a range that runs backwards",
		"abc * * * *": "not a number or name",
		"* * * * xyz": "not a weekday",
	}
	for spec, why := range bad {
		if _, err := ParseCron(spec); err == nil {
			t.Errorf("%q parsed; want a refusal for %s", spec, why)
		}
	}
}

func TestNextFiresTheMinuteAfter(t *testing.T) {
	cases := []struct {
		spec string
		from time.Time
		want time.Time
	}{
		{"* * * * *", at(2026, 11, 3, 9, 0), at(2026, 11, 3, 9, 1)},
		// A match is strictly after the given instant: a job created at 09:00 on the
		// dot does not fire on its own creation.
		{"0 9 * * *", at(2026, 11, 3, 9, 0), at(2026, 11, 4, 9, 0)},
		{"0 9 * * *", at(2026, 11, 3, 8, 59), at(2026, 11, 3, 9, 0)},
		{"*/15 * * * *", at(2026, 11, 3, 9, 16), at(2026, 11, 3, 9, 30)},
		// A bare number with a step runs to the top of the field, which is what cron
		// means by "5/15" and what makes it different from "5".
		{"5/15 * * * *", at(2026, 11, 3, 9, 0), at(2026, 11, 3, 9, 5)},
		{"5/15 * * * *", at(2026, 11, 3, 9, 6), at(2026, 11, 3, 9, 20)},
		{"0 0 1 1 *", at(2026, 6, 15, 12, 0), at(2027, 1, 1, 0, 0)},
		{"0 12 * jan-mar *", at(2026, 4, 1, 0, 0), at(2027, 1, 1, 12, 0)},
		{"0 0 * * mon-fri", at(2026, 10, 31, 12, 0), at(2026, 11, 2, 0, 0)},
		{"30 2 * * 7", at(2026, 11, 3, 0, 0), at(2026, 11, 8, 2, 30)},
		// A name is read from its first three letters, which is the cron convention.
		{"0 0 * january *", at(2026, 6, 1, 0, 0), at(2027, 1, 1, 0, 0)},
		// A list of ranges in one field.
		{"0,30 8-10 * * *", at(2026, 11, 3, 9, 31), at(2026, 11, 3, 10, 0)},
	}
	for _, c := range cases {
		s, err := ParseCron(c.spec)
		if err != nil {
			t.Fatalf("%q: %v", c.spec, err)
		}
		got, ok := s.Next(c.from)
		if !ok {
			t.Fatalf("%q from %v found nothing", c.spec, c.from)
		}
		if !got.Equal(c.want) {
			t.Errorf("%q from %v: want %v, got %v", c.spec, c.from, c.want, got)
		}
	}
}

// TestSundayIsBothZeroAndSeven pins the two conventions a weekday field accepts.
func TestSundayIsBothZeroAndSeven(t *testing.T) {
	from := at(2026, 11, 3, 0, 0)
	zero, _ := ParseCron("0 0 * * 0")
	seven, _ := ParseCron("0 0 * * 7")
	a, _ := zero.Next(from)
	b, _ := seven.Next(from)
	if !a.Equal(b) {
		t.Fatalf("weekday 0 and 7 disagree: %v vs %v", a, b)
	}
	if a.Weekday() != time.Sunday {
		t.Fatalf("want a Sunday, got %v", a)
	}
}

// TestDayFieldsOrRatherThanAnd is the cron convention that surprises people, so it
// is pinned here: restricting both the day of month and the day of week fires on
// either, not on the intersection.
func TestDayFieldsOrRatherThanAnd(t *testing.T) {
	s, err := ParseCron("0 12 3 * 5")
	if err != nil {
		t.Fatal(err)
	}
	// 2026-11-03 is a Tuesday, and 2026-11-06 is the Friday after it.
	onThird, _ := s.Next(at(2026, 11, 2, 0, 0))
	if want := at(2026, 11, 3, 12, 0); !onThird.Equal(want) {
		t.Fatalf("the 3rd should fire on its own: want %v got %v", want, onThird)
	}
	onFriday, _ := s.Next(at(2026, 11, 4, 13, 0))
	if want := at(2026, 11, 6, 12, 0); !onFriday.Equal(want) {
		t.Fatalf("a Friday should fire on its own: want %v got %v", want, onFriday)
	}
	// The other half of the rule: with the weekday left open, the day of month
	// decides alone.
	monthly, _ := ParseCron("0 12 3 * *")
	got, _ := monthly.Next(at(2026, 11, 4, 0, 0))
	if want := at(2026, 12, 3, 12, 0); !got.Equal(want) {
		t.Fatalf("want %v, got %v", want, got)
	}
}

func TestNextReportsAnImpossibleExpression(t *testing.T) {
	s, err := ParseCron("0 0 30 2 *")
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := s.Next(at(2026, 1, 1, 0, 0)); ok {
		t.Fatalf("february the 30th fired: %v", got)
	}
	// A leap day is not impossible, it is four years away at worst.
	leap, err := ParseCron("0 0 29 2 *")
	if err != nil {
		t.Fatal(err)
	}
	got, ok := leap.Next(at(2026, 3, 1, 0, 0))
	if !ok {
		t.Fatal("february the 29th found nothing within four years")
	}
	if got.Year() != 2028 || got.Month() != time.February || got.Day() != 29 {
		t.Fatalf("want 2028-02-29, got %v", got)
	}
}

func TestStringIsWhatWasParsed(t *testing.T) {
	// Fields are re-joined with single spaces, so a schedule that was written across a
	// line break still stores something readable back.
	s, err := ParseCron("  0\t9   *  *    *  ")
	if err != nil {
		t.Fatal(err)
	}
	if s.String() != "0 9 * * *" {
		t.Fatalf("got %q", s.String())
	}
}

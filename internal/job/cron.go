// Package job runs prompts on a schedule. A job is durable: its next firing time
// is stored rather than remembered, so a restart reschedules instead of dropping
// what the user asked for.
package job

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Schedule is a parsed five-field cron expression:
//
//	minute hour day-of-month month day-of-week
//
// Each field takes "*" (every value), a number, a range ("8-17"), a step ("*/15",
// "0-30/6") or a comma separated list of those. Month and weekday names (jan, mon)
// are accepted where the numbers are.
//
// Day matching follows cron's rule: when both the day-of-month and the day-of-week
// are restricted, a day matches if either does; when one of them is "*", the other
// decides alone. An expression that restricts both therefore fires more often than
// "the 3rd and on Mondays" would suggest in prose, which is why the convention is
// documented here rather than hidden.
type Schedule struct {
	minute [60]bool
	hour   [24]bool
	dom    [31]bool
	month  [12]bool
	dow    [7]bool
	// domStar/dowStar record which of the two day fields were left open, because
	// that is what switches the rule above between OR and AND.
	domStar bool
	dowStar bool
	text    string
}

// ParseCron reads a five-field expression.
func ParseCron(spec string) (*Schedule, error) {
	fields := strings.Fields(spec)
	if len(fields) != 5 {
		return nil, fmt.Errorf("cron needs 5 fields (minute hour day-of-month month day-of-week), got %d", len(fields))
	}
	s := &Schedule{text: strings.Join(fields, " ")}
	parts := []struct {
		name  string
		text  string
		min   int
		max   int
		set   func(int)
		star  *bool
		names map[string]int
	}{
		{"minute", fields[0], 0, 59, func(v int) { s.minute[v] = true }, nil, nil},
		{"hour", fields[1], 0, 23, func(v int) { s.hour[v] = true }, nil, nil},
		{"day-of-month", fields[2], 1, 31, func(v int) { s.dom[v-1] = true }, &s.domStar, nil},
		{"month", fields[3], 1, 12, func(v int) { s.month[v-1] = true }, nil, monthNames},
		{"day-of-week", fields[4], 0, 7, func(v int) { s.dow[v%7] = true }, &s.dowStar, dayNames},
	}
	for _, p := range parts {
		if err := s.setField(p.name, p.text, p.min, p.max, p.set, p.star, p.names); err != nil {
			return nil, err
		}
	}
	return s, nil
}

var monthNames = map[string]int{"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6,
	"jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12}

var dayNames = map[string]int{"sun": 0, "mon": 1, "tue": 2, "wed": 3, "thu": 4, "fri": 5, "sat": 6}

func (s *Schedule) setField(name, text string, min, max int, set func(int), star *bool, names map[string]int) error {
	if text == "*" {
		if star != nil {
			*star = true
		}
		for v := min; v <= max; v++ {
			set(v)
		}
		return nil
	}
	if star != nil {
		*star = false
	}
	for _, item := range strings.Split(text, ",") {
		// A step is only ever a suffix: "*/5", "1-10/2", "5/15" (which cron reads as
		// "5 through the top of the range, every 5th").
		base, stepStr := item, ""
		if i := strings.Index(item, "/"); i >= 0 {
			base, stepStr = item[:i], item[i+1:]
		}
		step := 1
		if stepStr != "" {
			n, err := strconv.Atoi(stepStr)
			if err != nil || n <= 0 {
				return fmt.Errorf("cron %s: bad step %q", name, stepStr)
			}
			step = n
		}
		lo, hi := min, max
		if base != "*" && base != "" {
			if i := strings.Index(base, "-"); i >= 0 {
				var err error
				if lo, err = s.value(name, base[:i], min, max, names); err != nil {
					return err
				}
				if hi, err = s.value(name, base[i+1:], min, max, names); err != nil {
					return err
				}
			} else {
				v, err := s.value(name, base, min, max, names)
				if err != nil {
					return err
				}
				// A bare value is that value alone, unless a step follows it: cron
				// reads "5/15" as "from the 5th to the top, every 15th", which is not
				// the same set as "5" and not the same set as "*/15".
				lo = v
				if stepStr != "" {
					hi = max
				} else {
					hi = v
				}
			}
		}
		if hi < lo {
			return fmt.Errorf("cron %s: %q runs backwards", name, item)
		}
		for v := lo; v <= hi; v += step {
			set(v)
		}
	}
	return nil
}

// value resolves one number or name, accepting the two conventions that weekday 7
// and the 1-based month/day fields need.
func (s *Schedule) value(name, text string, min, max int, names map[string]int) (int, error) {
	if names != nil && len(text) >= 3 {
		if v, ok := names[strings.ToLower(text[:3])]; ok {
			return v, nil
		}
	}
	n, err := strconv.Atoi(text)
	if err != nil {
		return 0, fmt.Errorf("cron %s: %q is not a number or name", name, text)
	}
	// Both 0 and 7 mean Sunday; a range that ends at 7 must not be rejected.
	if n < min || n > max {
		return 0, fmt.Errorf("cron %s: %d out of range %d-%d", name, n, min, max)
	}
	return n, nil
}

func (s *Schedule) matchesDay(t time.Time) bool {
	mon := s.month[int(t.Month())-1]
	dayOK := s.dom[t.Day()-1]
	dowOK := s.dow[int(t.Weekday())]
	switch {
	case s.domStar && s.dowStar:
		return mon
	case s.domStar:
		return mon && dowOK
	case s.dowStar:
		return mon && dayOK
	default:
		return mon && (dayOK || dowOK)
	}
}

// Next returns the first minute after t that matches. The zero time and a false
// report that nothing matches within about four years, which is how an impossible
// expression such as "0 0 30 2 *" is refused rather than silently never firing.
func (s *Schedule) Next(t time.Time) (time.Time, bool) {
	c := t.Truncate(time.Minute).Add(time.Minute)
	for day := 0; day < 366*4+1; day++ {
		if s.matchesDay(c) {
			for m := c.Hour()*60 + c.Minute(); m < 24*60; m++ {
				if s.hour[m/60] && s.minute[m%60] {
					return time.Date(c.Year(), c.Month(), c.Day(), m/60, m%60, 0, 0, c.Location()), true
				}
			}
		}
		c = time.Date(c.Year(), c.Month(), c.Day()+1, 0, 0, 0, 0, c.Location())
	}
	return time.Time{}, false
}

// String is the normalized expression.
func (s *Schedule) String() string { return s.text }

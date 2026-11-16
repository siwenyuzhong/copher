package id

import (
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// The timestamp is the leading component and pagination walks these strings in
// order, so decoding it back to a clock reading is what makes the ids "roughly
// time-ordered" rather than merely random.
func TestNewLeadsWithADecodableTimestamp(t *testing.T) {
	before := time.Now().UnixMilli()
	id := New("ses")
	if !strings.HasPrefix(id, "ses_") {
		t.Fatalf("New(%q) = %q, want the prefix kept", "ses", id)
	}
	body := strings.TrimPrefix(id, "ses_")
	if len(body) <= 12 {
		t.Fatalf("New(%q) = %q, want a timestamp ahead of the random tail", "ses", id)
	}
	ts, rand := body[:len(body)-12], body[len(body)-12:]
	if _, err := strconv.ParseUint(rand, 16, 48); err != nil {
		t.Fatalf("random tail %q is not hex: %v", rand, err)
	}
	for _, r := range ts {
		if !strings.ContainsRune(alphabet, r) {
			t.Fatalf("timestamp %q holds %q, which is not in the id alphabet", ts, r)
		}
	}
	ms, err := strconv.ParseInt(ts, 36, 64)
	if err != nil {
		t.Fatalf("timestamp %q does not decode: %v", ts, err)
	}
	after := time.Now().UnixMilli()
	if ms < before || ms > after {
		t.Fatalf("timestamp decoded to %d, outside [%d, %d]", ms, before, after)
	}
}

// Two ids taken a millisecond apart have to keep the order the clock had, because
// the store sorts by them. Same-millisecond ids are unordered by design, so the
// assertion is on the prefixes.
func TestNewOrdersIDsTheWayTheClockOrderedThem(t *testing.T) {
	first := New("ses")
	time.Sleep(3 * time.Millisecond)
	second := New("ses")
	if first >= second {
		t.Fatalf("ids out of clock order: %q then %q", first, second)
	}
}

func TestNewAndShortDoNotCollide(t *testing.T) {
	const n = 512
	var wg sync.WaitGroup
	const workers = 8
	seen := make(map[string]bool, n)
	var mu sync.Mutex
	fails := make(chan string, n)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < n/workers; i++ {
				id := New("msg") + "|" + Short("req")
				mu.Lock()
				dup := seen[id]
				seen[id] = true
				mu.Unlock()
				if dup {
					fails <- id
				}
			}
		}()
	}
	wg.Wait()
	close(fails)
	for id := range fails {
		t.Fatalf("concurrent generation repeated %q", id)
	}
}

func TestShortIsRandomBytesOnly(t *testing.T) {
	s := Short("req")
	if !strings.HasPrefix(s, "req_") {
		t.Fatalf("Short = %q", s)
	}
	tail := strings.TrimPrefix(s, "req_")
	if len(tail) != 16 {
		t.Fatalf("Short tail %q has %d characters, want 16 hex bytes with no timestamp to read the minute off", tail, len(tail))
	}
	if _, err := strconv.ParseUint(tail, 16, 64); err != nil {
		t.Fatalf("Short tail %q is not hex: %v", tail, err)
	}
}

func TestCursorRoundTripsWhateverTheIDHolds(t *testing.T) {
	for _, tc := range []struct {
		nano int64
		id   string
	}{
		{1730000000000000000, "ses_m3k9x0a1b2c3d4e5"},
		{0, ""},
		{-1, "x"},
		{1, "a|b"},
	} {
		n, got, ok := ParseCursor(Cursor(tc.nano, tc.id))
		if !ok || n != tc.nano || got != tc.id {
			t.Fatalf("round trip of (%d, %q) gave (%d, %q, %v)", tc.nano, tc.id, n, got, ok)
		}
	}
}

// A cursor comes from the wire, where anything can be put in it. The only useful
// failure is "no cursor", which restarts the page instead of querying with a zero
// timestamp and an empty id.
func TestParseCursorRejectsWhatIsNotACursor(t *testing.T) {
	for _, bad := range []string{"", "|", "|ses_1", "ses_1", "nan|ses_1", "12 ses|ses_1", " 12|ses_1", "12x|ses_1"} {
		if n, id, ok := ParseCursor(bad); ok {
			t.Fatalf("ParseCursor(%q) accepted %d, %q", bad, n, id)
		}
	}
}

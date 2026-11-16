package shell

// ring is a byte buffer that forgets its beginning once it is full and still names
// every byte by the offset it had when it was written. A reader that fell behind
// learns how much it missed instead of silently getting a short answer.
type ring struct {
	buf   []byte
	base  int64 // absolute offset of buf[0]
	total int64 // absolute offset of the next byte
	max   int
}

func (r *ring) append(p []byte) {
	r.buf = append(r.buf, p...)
	r.total += int64(len(p))
	if over := len(r.buf) - r.max; r.max > 0 && over > 0 {
		copy(r.buf, r.buf[over:])
		r.buf = r.buf[:len(r.buf)-over]
		r.base += int64(over)
	}
}

// read returns the bytes from cursor, at most max of them. A partial read leaves
// the cursor behind, so the next poll continues where this one stopped.
func (r *ring) read(cursor int64, max int) (text string, next, dropped int64) {
	if cursor < r.base {
		dropped = r.base - cursor
		cursor = r.base
	}
	end := r.total
	if max > 0 && end-cursor > int64(max) {
		end = cursor + int64(max)
	}
	lo, hi := cursor-r.base, end-r.base
	if lo < 0 {
		lo = 0
	}
	if hi > int64(len(r.buf)) {
		hi = int64(len(r.buf))
	}
	return string(r.buf[lo:hi]), end, dropped
}

// since returns everything from cursor to the end, plus what the ring already
// forgot.
func (r *ring) since(cursor int64) (text string, dropped int64) {
	if cursor < r.base {
		dropped = r.base - cursor
		cursor = r.base
	}
	return string(r.buf[cursor-r.base:]), dropped
}

// cut drops everything from the absolute offset onward, which is how a marker the
// shell was asked to print disappears from what a reader sees.
func (r *ring) cut(abs int64) bool {
	if abs < r.base || abs > r.total {
		return false
	}
	n := int(abs - r.base)
	if n > 0 && r.buf[n-1] == '\n' {
		n-- // the newline that opens the cut line is not content either
		abs--
	}
	r.buf = r.buf[:n]
	r.total = abs
	return true
}

// tail returns the last n bytes, which is all a search needs to carry across one
// chunk boundary.
func (r *ring) tail(n int) []byte {
	if len(r.buf) <= n {
		return r.buf
	}
	return r.buf[len(r.buf)-n:]
}

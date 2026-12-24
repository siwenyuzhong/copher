package main

import (
	"bytes"
	"io"
	"strconv"
	"sync"
)

// imeCursorWriter is the output wrapper installed with tea.WithOutput.
//
// Bubble Tea's standard renderer ends every alt-screen frame with
// ansi.CursorPosition(0, len(newLines)) — ESC[<rows>;H — so the terminal's
// cursor always sits on the final row of the frame. This app reserves that
// final row as a blank IME line, and macOS Terminal.app anchors its Chinese
// composition/preedit window to the terminal cursor: with the cursor on the
// last row, candidate words popped up at the very bottom of the screen, far
// from the composer.
//
// Rewriting that one CUP to the composer's real caret row and column keeps
// Bubble Tea's line-diffing renderer intact while putting the IME window right
// on the input field. The caret coordinate is supplied by the model on each
// View(), so it follows cursor movement, wrapped lines and tab switches.
type imeCursorWriter struct {
	out io.Writer

	mu   sync.Mutex
	pos  imeCursorPos // desired cursor position for the next frame
	rows int          // frame height of the last flushed frame
}

// The methods below make the wrapper still look like the tty it wraps.
// Bubble Tea type-asserts its output to term.File (io.ReadWriteCloser + Fd)
// to decide whether it can query the terminal size; without them p.ttyOutput
// stays nil, checkResize never sends a WindowSizeMsg and the first frame is
// the only one ever drawn. Read and Close are never called by the renderer,
// but term.File demands them.

func (w *imeCursorWriter) Fd() uintptr {
	if f, ok := w.out.(interface{ Fd() uintptr }); ok {
		return f.Fd()
	}
	return ^uintptr(0)
}

func (w *imeCursorWriter) Read(p []byte) (int, error) {
	if r, ok := w.out.(io.Reader); ok {
		return r.Read(p)
	}
	return 0, io.EOF
}

func (w *imeCursorWriter) Close() error {
	if c, ok := w.out.(io.Closer); ok {
		return c.Close()
	}
	return nil
}

type imeCursorPos struct {
	row int // 1-based screen row
	col int // 1-based screen column
}

func newIMECursorWriter(out io.Writer) *imeCursorWriter {
	return &imeCursorWriter{out: out}
}

// setCursor records where the next rendered frame should leave the cursor.
func (w *imeCursorWriter) setCursor(row, col int) {
	w.mu.Lock()
	w.pos = imeCursorPos{row: row, col: col}
	w.mu.Unlock()
}

// Write rewrites Bubble Tea's trailing frame-end CUP to the composer caret.
// The frame's own content is otherwise passed through byte for byte.
func (w *imeCursorWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	pos := w.pos
	frameRows := countFrameLines(p)
	if pos.row > 0 && pos.col > 0 {
		// Only the frame-end CUP is rewritten: Bubble Tea emits
		// ansi.CursorPosition(0, len(newLines)) at the very end of a flush.
		if rewritten, ok := rewriteFrameTail(p, w.rows, pos); ok {
			w.rows = frameRows
			_, err := w.out.Write(rewritten)
			return len(p), err
		}
	}
	w.rows = frameRows
	return w.out.Write(p)
}

// rewriteFrameTail replaces the trailing ESC[<rows>;1H with the composer caret
// position. It only touches a CUP at the very end of the buffer and only when
// its row matches the previous frame's height (or one less, when the renderer
// drops a line), so cursor moves inside the frame are left alone.
func rewriteFrameTail(p []byte, prevRows int, pos imeCursorPos) ([]byte, bool) {
	// Only a CUP at the very end of the buffer is the renderer's frame-end
	// cursor; any content after it must be left alone.
	i := bytes.LastIndex(p, []byte("\x1b["))
	if i < 0 {
		return nil, false
	}
	end := i + 2
	for end < len(p) && p[end] != 'H' {
		c := p[end]
		if (c < '0' || c > '9') && c != ';' {
			return nil, false
		}
		end++
	}
	if end >= len(p) || p[end] != 'H' {
		return nil, false
	}
	rowStr, colStr, ok := cut2(string(p[i+2:end]), ';')
	if !ok || colStr != "1" {
		return nil, false
	}
	n, err := strconv.Atoi(rowStr)
	if err != nil || n <= 0 {
		return nil, false
	}
	// Bubble Tea paints len(newLines) rows separated by \r\n, so the last
	// row is reached after countFrameLines(p[:i]) newlines. It emits
	// ansi.CursorPosition(0, len(newLines)) = ESC[<len(newLines)>;1H.
	// Allow the previous frame's height as well, since skipped rows can
	// leave one fewer newline in the buffer.
	frameRows := countFrameLines(p[:i]) + 1
	if n != frameRows && n != prevRows && n != prevRows+1 {
		return nil, false
	}
	// ansi.CursorPosition takes 1-based row and 0-based column, while
	// imeCursorPos stores 1-based screen coordinates.
	replacement := []byte("\x1b[" + strconv.Itoa(pos.row) + ";" + strconv.Itoa(pos.col) + "H")
	out := make([]byte, 0, len(p)-(end+1-i)+len(replacement))
	out = append(out, p[:i]...)
	out = append(out, replacement...)
	out = append(out, p[end+1:]...)
	return out, true
}

func cut2(s string, sep byte) (string, string, bool) {
	for i := 0; i < len(s); i++ {
		if s[i] == sep {
			return s[:i], s[i+1:], true
		}
	}
	return "", "", false
}

// countFrameLines counts the rows of the frame that was just written. Bubble
// Tea joins rows with \r\n, so every newline starts a new row.
func countFrameLines(p []byte) int {
	return bytes.Count(p, []byte("\n"))
}

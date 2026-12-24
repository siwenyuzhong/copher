package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestIMECursorWriterRewritesFrameTail(t *testing.T) {
	var got bytes.Buffer
	w := newIMECursorWriter(&got)
	w.setCursor(30, 12)

	frame := "\x1b[Hline1\r\nline2\r\n" + "\x1b[3;1H"
	if _, err := w.Write([]byte(frame)); err != nil {
		t.Fatal(err)
	}
	want := "\x1b[Hline1\r\nline2\r\n" + "\x1b[30;12H"
	if got.String() != want {
		t.Fatalf("frame tail not rewritten:\ngot  %q\nwant %q", got.String(), want)
	}
}

func TestIMECursorWriterOnlyRewritesTrailingCUP(t *testing.T) {
	var got bytes.Buffer
	w := newIMECursorWriter(&got)
	w.setCursor(30, 12)

	// A CUP in the middle of the frame is part of the content and must survive.
	frame := "\x1b[2;1H" + "content\r\n" + "\x1b[3;1H" + "tail"
	if _, err := w.Write([]byte(frame)); err != nil {
		t.Fatal(err)
	}
	want := frame
	if got.String() != want {
		t.Fatalf("wrong CUP rewritten:\ngot  %q\nwant %q", got.String(), want)
	}
}

func TestIMECursorWriterNoPositionLeavesFrameAlone(t *testing.T) {
	var got bytes.Buffer
	w := newIMECursorWriter(&got)
	frame := "row1\r\nrow2\r\n" + "\x1b[3;1H"
	if _, err := w.Write([]byte(frame)); err != nil {
		t.Fatal(err)
	}
	if got.String() != frame {
		t.Fatalf("frame changed without a caret position: %q", got.String())
	}
}

func TestCaretScreenPosTracksComposer(t *testing.T) {
	m := overlayModel(t)
	m.textarea.SetWidth(100)
	m.textarea.SetValue("hello")
	m.textarea.CursorEnd()
	m.composerFieldTop = 25
	m.height = 44
	m.width = 120
	pos := m.caretScreenPos()
	if pos.row != barRows+25 {
		t.Fatalf("caret row = %d, want %d", pos.row, barRows+25)
	}
	if pos.col != 1+4+5 {
		t.Fatalf("caret col = %d, want %d", pos.col, 1+4+5)
	}

	// A second logical line continues on the next field row with the 3-cell prefix.
	m.textarea.SetValue("hello\nworld")
	m.textarea.CursorDown()
	m.textarea.CursorEnd()
	pos = m.caretScreenPos()
	if pos.row != barRows+25+1 || pos.col != 1+3+5 {
		t.Fatalf("caret on second line = %+v, want row %d col %d", pos, barRows+26, 9)
	}
}

func TestTabbedViewPublishesCaretPosition(t *testing.T) {
	var got bytes.Buffer
	w := newIMECursorWriter(&got)
	m := overlayModel(t)
	r := &tabbedModel{
		tabs:      []*tabHandle{{m: m}},
		width:     m.width,
		height:    m.height,
		ready:     true,
		imeCursor: w,
	}
	view := r.View()
	if !strings.Contains(view, ">_") {
		t.Fatalf("tabbed view missing composer: %q", view)
	}
	if w.pos.row <= barRows || w.pos.col < 5 {
		t.Fatalf("caret position not published: %+v", w.pos)
	}
}

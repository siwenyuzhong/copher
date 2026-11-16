package main

import (
	"context"
	"reflect"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"copher/internal/session"
)

// A notice in the hint row is supposed to cost the interface one extra repaint: the
// one that lets it expire out of the row. That repaint is scheduled by a timer, and
// the defer in Update used to schedule it for every message while a notice was on
// screen — including the timer's own message, which also brought a second one from
// the case that answered it. Measured against the event loop, one notice and one
// keystroke produced 2, 4, 8 … 512 messages per half second, each of them a full
// Update and View. The loop stopped keeping up with the keyboard, which is the lag
// the report described, and every session switch refilled the window the chains
// multiply inside.

// TestNoticeKeepsOneExpiryTimerInFlight drives the model the way bubbletea's event
// loop does — a message in, its commands out, and whatever they produce fed back
// in — and counts how many repaints the interface ends up owing for one notice.
func TestNoticeKeepsOneExpiryTimerInFlight(t *testing.T) {
	tick, ttl := statusTickEvery, noticeAfter
	statusTickEvery, noticeAfter = time.Millisecond, 6*time.Second
	t.Cleanup(func() { statusTickEvery, noticeAfter = tick, ttl })

	m := appModel(t)
	// The textarea's cursor blinks on a 530ms timer, and a Tick command blocks for
	// its whole duration. Left at the default, one blink per cycle would burn six
	// seconds of real time over the loop below and the notice would expire mid-test.
	m.textarea.Cursor.BlinkSpeed = time.Millisecond
	m.note("switched to session: 上一次会话")

	var queued []tea.Msg
	step := func(msg tea.Msg) {
		_, c := m.Update(msg)
		expandCmd(c, &queued)
	}

	step(keyRune('x')) // the keystroke that comes right after the notice
	for cycle := 0; cycle < 12; cycle++ {
		batch := queued
		queued = nil
		var ticks int
		for _, msg := range batch {
			if _, ok := msg.(statusTickMsg); ok {
				ticks++
			}
			step(msg)
		}
		if ticks > 1 {
			t.Fatalf("cycle %d: %d expiry repaints scheduled from one notice, want 1 (before the fix this doubled: %d, %d, %d…)",
				cycle, ticks, ticks, ticks*2, ticks*4)
		}
		// The notice is still on screen the whole time, so the chain continues —
		// exactly one timer per cycle, never more.
		if ticks == 0 {
			t.Fatalf("cycle %d: a visible notice stopped repainting, so it would stay on screen forever", cycle)
		}
	}

	// Ordinary use for a moment: typing, a scroll, a mode switch, a session switch.
	for i := 0; i < 30; i++ {
		step(keyRune('/'))
	}
	step(wheelMsg(1))
	step(keyMsg(tea.KeyShiftTab))
	m.switchToSession(scratchSession(t, m, "另一会话"), "另一会话")
	if got := pendingTicks(queued); got > 1 {
		t.Fatalf("%d expiry repaints queued after ordinary use with one notice, want at most 1", got)
	}

	// Once the notice is gone, nothing keeps arming at all.
	m.status.at = time.Now().Add(-noticeAfter - time.Second)
	queued = nil
	step(statusTickMsg{})
	if len(queued) != 0 {
		t.Fatalf("an expired notice scheduled %v, want nothing", queued)
	}
}

// TestANoticeArmsItsTimerOnce checks the same rule by counting what the messages
// schedule: thirty of them with a notice on screen must bring one repaint, not
// thirty. The textarea's cursor blink is scheduled too, so only the notice's own
// timer is counted.
func TestANoticeArmsItsTimerOnce(t *testing.T) {
	m := appModel(t)
	m.textarea.Cursor.BlinkSpeed = time.Millisecond // as above: don't wait on blinks
	m.note("权限模式：plan")

	var queued []tea.Msg
	for i := 0; i < 30; i++ {
		_, c := m.Update(keyRune('a' + rune(i%26)))
		expandCmd(c, &queued)
	}
	if got := pendingTicks(queued); got != 1 {
		t.Fatalf("%d expiry repaints scheduled by 30 messages with one notice, want the first only", got)
	}

	// The timer that is in flight is the one that re-arms, and only while fresh.
	m.statusArmed = false
	if c := m.armStatusTick(); c == nil {
		t.Fatal("a fresh notice armed no expiry repaint")
	}
	if c := m.armStatusTick(); c != nil {
		t.Fatal("a second timer was armed while one was already in flight")
	}
	m.status.at = time.Now().Add(-noticeAfter - time.Second)
	m.statusArmed = false
	if c := m.armStatusTick(); c != nil {
		t.Fatal("an expired notice armed another repaint")
	}
}

// expandCmd runs a command and collects the messages it produces, following the
// batches and sequences the event loop would execute rather than show to the model.
func expandCmd(c tea.Cmd, out *[]tea.Msg) {
	if c == nil {
		return
	}
	msg := c()
	if msg == nil {
		return
	}
	if v := reflect.ValueOf(msg); v.Kind() == reflect.Slice {
		all := v.Len() > 0
		for i := 0; i < v.Len() && all; i++ {
			_, isCmd := v.Index(i).Interface().(tea.Cmd)
			all = all && isCmd
		}
		if all {
			for i := 0; i < v.Len(); i++ {
				expandCmd(v.Index(i).Interface().(tea.Cmd), out)
			}
			return
		}
	}
	*out = append(*out, msg)
}

func pendingTicks(msgs []tea.Msg) int {
	n := 0
	for _, msg := range msgs {
		if _, ok := msg.(statusTickMsg); ok {
			n++
		}
	}
	return n
}

// scratchSession makes another session in the same store: switching to one is the
// gesture the report was about.
func scratchSession(t *testing.T, m *fullModel, title string) string {
	t.Helper()
	meta, err := m.app.Sessions.Create(context.Background(), session.CreateInput{
		Agent: m.app.Cfg.DefaultAgent, Model: m.app.Cfg.Model, Title: title,
	})
	if err != nil {
		t.Fatal(err)
	}
	return meta.ID
}

// wheelMsg is a scroll on the transcript, up for a positive direction.
func wheelMsg(dir int) tea.Msg {
	button := tea.MouseButtonWheelUp
	if dir < 0 {
		button = tea.MouseButtonWheelDown
	}
	return tea.MouseMsg{Button: button, Action: tea.MouseActionPress}
}

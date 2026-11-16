package store

import (
	"context"
	"testing"
	"time"

	"copher/internal/core"
)

// The file preview needs one answer about a session: did this conversation write the path
// down? That is the boundary between a viewer for a transcript and a way to read any file
// on the machine, and it has to be answered from the stored record rather than from what
// the URL claims.
func TestSessionNamesPathLooksInsideTheRecord(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	for _, id := range []string{"ses_named", "ses_empty"} {
		if err := st.CreateSession(ctx, core.Session{
			ID: id, ProjectID: "prj_test", Location: "/tmp", Status: core.StatusIdle,
			CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	texts := map[string]string{
		"msg_1": "I read /Users/me/repo/internal/shell/remote.go and it is fine",
		"msg_2": `the file is C:\Users\me\notes.txt`,
	}
	seq := uint64(0)
	for id, text := range texts {
		seq++
		err := st.AppendEvent(ctx, "ses_named", core.Event{
			Seq: seq, Type: core.EvMessageUpdated, Time: now,
			Data: core.Message{
				ID: id, SessionID: "ses_named", Role: "assistant", CreatedAt: now,
				Parts: []*core.Part{{ID: id + "_p", Type: "text", Text: text}},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	for _, tc := range []struct {
		name, session, needle string
		want                  bool
	}{
		{"the exact path", "ses_named", "/Users/me/repo/internal/shell/remote.go", true},
		{"a prefix of it", "ses_named", "/Users/me/repo/internal/shell/", true},
		{"a word from the prose", "ses_named", "it is fine", true},
		// The record is JSON, so a backslash is stored doubled. Only searching the plain
		// text would refuse a file the transcript names.
		{"an escaped path", "ses_named", `C:\Users\me\notes.txt`, true},
		{"a path from another conversation", "ses_named", "/Users/me/other/x.go", false},
		{"a session with nothing in it", "ses_empty", "/Users/me/repo/internal/shell/remote.go", false},
		{"no needle at all", "ses_named", "", false},
		{"no session at all", "", "/Users/me/repo/internal/shell/remote.go", false},
	} {
		got, err := st.SessionNamesPath(ctx, tc.session, tc.needle)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got != tc.want {
			t.Errorf("%s: SessionNamesPath(%q) = %v, want %v", tc.name, tc.needle, got, tc.want)
		}
	}
}

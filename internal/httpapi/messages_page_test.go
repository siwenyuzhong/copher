package httpapi_test

import (
	"context"
	"net/http"
	"testing"

	"copher/internal/core"
)

type messagesBody struct {
	Messages []core.Message `json:"messages"`
	HasMore  bool           `json:"hasMore"`
}

// Opening a long session used to download its entire transcript: two thousand
// messages, more than ten megabytes, before the first frame was drawn. The route
// now serves a tail window, and the client walks backwards with `before`. What is
// still owed to the reader is that walking backwards reaches every message exactly
// once, in order, and that `hasMore` turns false on the last page.
func TestSessionMessagesPagesBackwards(t *testing.T) {
	a := newJobAPI(t, nil)
	s := createSessionAs(a, a.owner)
	actor, err := a.app.Sessions.Get(context.Background(), s.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	for i := 0; i < 25; i++ {
		actor.AppendMessage(&core.Message{
			ID:    "m" + string(rune('a'+i)),
			Role:  core.RoleAssistant,
			Parts: []*core.Part{{ID: "p", Type: "text", Text: "x"}},
		})
	}

	// The tail window is the newest messages, in transcript order.
	var tail messagesBody
	a.must(http.MethodGet, "/api/sessions/"+s.ID+"/messages?limit=10", a.owner, nil, &tail)
	if len(tail.Messages) != 10 {
		t.Fatalf("tail returned %d messages, want 10", len(tail.Messages))
	}
	if tail.Messages[len(tail.Messages)-1].ID != "my" {
		t.Fatalf("tail ends at %q, want the newest message my", tail.Messages[len(tail.Messages)-1].ID)
	}
	if !tail.HasMore {
		t.Fatal("hasMore = false on the first page of 25, want true")
	}

	// Walk back page by page and collect what the reader would end up holding.
	got := append([]core.Message{}, tail.Messages...)
	cursor := tail.Messages[0].ID
	for i := 0; i < 10; i++ {
		var page messagesBody
		a.must(http.MethodGet, "/api/sessions/"+s.ID+"/messages?limit=10&before="+cursor, a.owner, nil, &page)
		got = append(append([]core.Message{}, page.Messages...), got...)
		if len(page.Messages) == 0 {
			t.Fatalf("page before %q came back empty while hasMore was true", cursor)
		}
		if !page.HasMore {
			break
		}
		cursor = page.Messages[0].ID
	}
	if len(got) != 25 {
		t.Fatalf("walking back collected %d messages, want all 25", len(got))
	}
	for i, m := range got {
		want := "m" + string(rune('a'+i))
		if m.ID != want {
			t.Fatalf("message %d = %q, want %q", i, m.ID, want)
		}
	}

	// Without a limit the whole transcript is still served: the CLI and older
	// clients read this route that way.
	var all messagesBody
	a.must(http.MethodGet, "/api/sessions/"+s.ID+"/messages", a.owner, nil, &all)
	if len(all.Messages) != 25 {
		t.Fatalf("unpaged read returned %d messages, want 25", len(all.Messages))
	}
	if all.HasMore {
		t.Fatal("an unpaged read reported hasMore")
	}
}

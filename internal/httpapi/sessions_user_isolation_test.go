package httpapi_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"copher/internal/core"
)

// 任务历史（会话）按登录账号隔离：一个账号只列出自己创建的会话与无主的历史
// 会话，admin 看全部。与定时任务（jobs）同一套规则，见 jobs_user_isolation_test。
func TestSessionsAreIsolatedByAccount(t *testing.T) {
	a := newJobAPI(t, nil)
	c := a.srv.Client()
	base := a.srv.URL

	register := func(name string) string {
		t.Helper()
		code, out := postJSON(t, c, base+"/api/auth/register",
			map[string]string{"username": name, "password": "password-123"})
		if code != http.StatusOK {
			t.Fatalf("register %s -> %d: %v", name, code, out)
		}
		token, _ := out["token"].(string)
		if token == "" {
			t.Fatalf("register %s returned no token: %v", name, out)
		}
		return token
	}

	alice := register("alice")
	bob := register("bob")
	admin := register("admin")

	// Each account creates one session; the owner rides the credential.
	create := func(token, title string) core.Session {
		t.Helper()
		var sess core.Session
		res, data := (&api{t: t, base: base, http: c}).do(http.MethodPost, "/api/sessions", token, map[string]any{"title": title})
		if res.StatusCode < 200 || res.StatusCode >= 300 {
			t.Fatalf("create session -> %d: %s", res.StatusCode, data)
		}
		if err := jsonUnmarshal(data, &sess); err != nil {
			t.Fatalf("decode session: %v (%s)", err, data)
		}
		if sess.UserID == "" {
			t.Fatalf("session %s carries no owner", sess.ID)
		}
		return sess
	}
	aliceSess := create(alice, "alice's session")
	bobSess := create(bob, "bob's session")

	list := func(token string) []core.Session {
		t.Helper()
		code, out := getJSON(t, c, base+"/api/sessions?limit=100", token)
		if code != http.StatusOK {
			t.Fatalf("list -> %d", code)
		}
		raw, _ := out["sessions"].([]any)
		var out2 []core.Session
		for _, r := range raw {
			b, _ := json.Marshal(r)
			var sess core.Session
			_ = jsonUnmarshal(b, &sess)
			out2 = append(out2, sess)
		}
		return out2
	}

	aliceList := list(alice)
	if len(aliceList) != 1 || aliceList[0].ID != aliceSess.ID {
		t.Fatalf("alice sees %d sessions (%+v), want only her own", len(aliceList), aliceList)
	}
	bobList := list(bob)
	if len(bobList) != 1 || bobList[0].ID != bobSess.ID {
		t.Fatalf("bob sees %d sessions (%+v), want only his own", len(bobList), bobList)
	}
	adminList := list(admin)
	if len(adminList) < 2 {
		t.Fatalf("admin sees %d sessions, want both", len(adminList))
	}

	// An ownerless session (created by the master token) stays visible to everyone.
	var orphan core.Session
	res, data := (&api{t: t, base: base, http: c}).do(http.MethodPost, "/api/sessions", a.owner, map[string]any{"title": "orphan"})
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		t.Fatalf("create orphan -> %d: %s", res.StatusCode, data)
	}
	_ = jsonUnmarshal(data, &orphan)
	if orphan.UserID != "" {
		t.Fatalf("a master-token session should have no owner, got %q", orphan.UserID)
	}
	aliceList = list(alice)
	if len(aliceList) != 2 {
		t.Fatalf("alice sees %d sessions with an ownerless one present, want 2", len(aliceList))
	}
}

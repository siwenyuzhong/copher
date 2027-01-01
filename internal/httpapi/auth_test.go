package httpapi_test

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"copher/internal/config"
	"copher/internal/httpapi"
	"copher/internal/store"
)

// authServer builds a server with no master token and a real SQLite store, so the
// account door is the only way in — which is the deployment this feature is for.
func authServer(t *testing.T) (*httptest.Server, *http.Client, string, *store.SQLite) {
	t.Helper()
	cfg, err := config.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.OpenSQLite(t.TempDir() + "/auth.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	srv := httptest.NewServer(httpapi.New(httpapi.Deps{
		Cfg:   cfg,
		Store: st,
		Log:   slog.New(slog.NewTextHandler(io.Discard, nil)),
	}).Handler())
	t.Cleanup(srv.Close)
	return srv, srv.Client(), srv.URL, st
}

func postJSON(t *testing.T, c *http.Client, url string, body any) (int, map[string]any) {
	t.Helper()
	b, _ := json.Marshal(body)
	res, err := c.Post(url, "application/json", bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	out := map[string]any{}
	_ = json.NewDecoder(res.Body).Decode(&out)
	return res.StatusCode, out
}

func getJSON(t *testing.T, c *http.Client, url, token string) (int, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	out := map[string]any{}
	_ = json.NewDecoder(res.Body).Decode(&out)
	return res.StatusCode, out
}

func TestAuthRegisterSignsInAndOpensTheAPI(t *testing.T) {
	_, c, base, _ := authServer(t)

	// Before anyone registers, /api/auth/me answers "not authenticated, accounts
	// exist". And an unauthenticated caller is refused on the data door: the auth
	// guard runs in front of every handler.
	if code, me := getJSON(t, c, base+"/api/auth/me", ""); code != http.StatusOK || me["authenticated"] != false || me["accounts"] != true {
		t.Fatalf("me before login = %d %v, want 200 with authenticated=false accounts=true", code, me)
	}
	if code, _ := getJSON(t, c, base+"/api/sessions", ""); code == http.StatusOK {
		t.Fatal("/api/sessions without a credential answered 200 (the guard did not run)")
	}

	code, out := postJSON(t, c, base+"/api/auth/register",
		map[string]string{"username": "alice", "password": "secret123"})
	if code != http.StatusOK {
		t.Fatalf("register answered %d: %v", code, out)
	}
	token, _ := out["token"].(string)
	if token == "" {
		t.Fatal("register returned no token")
	}

	// The new session opens the same door the master token used to.
	if code, _ := getJSON(t, c, base+"/api/version", token); code != http.StatusOK {
		t.Fatalf("/api/version with the session token answered %d, want 200", code)
	}
	code, me := getJSON(t, c, base+"/api/auth/me", token)
	if code != http.StatusOK {
		t.Fatalf("me answered %d", code)
	}
	if me["authenticated"] != true || me["accounts"] != true {
		t.Fatalf("me = %v, want authenticated with accounts", me)
	}
	user, _ := me["user"].(map[string]any)
	if user["username"] != "alice" {
		t.Fatalf("me.user = %v, want alice", me["user"])
	}
	exp, _ := me["expiresAt"].(string)
	if exp == "" {
		t.Fatal("me did not report a session expiry")
	}
	at, err := time.Parse(time.RFC3339Nano, exp)
	if err != nil {
		t.Fatalf("expiresAt %q: %v", exp, err)
	}
	if d := time.Until(at); d < 29*24*time.Hour || d > 31*24*time.Hour {
		t.Fatalf("session expires in %v, want about a month", d)
	}
}

func TestAuthRegisterRejectsADuplicateName(t *testing.T) {
	_, c, base, _ := authServer(t)
	if code, _ := postJSON(t, c, base+"/api/auth/register",
		map[string]string{"username": "alice", "password": "secret123"}); code != http.StatusOK {
		t.Fatalf("first register answered %d", code)
	}
	code, _ := postJSON(t, c, base+"/api/auth/register",
		map[string]string{"username": "alice", "password": "another123"})
	if code != http.StatusConflict {
		t.Fatalf("duplicate register answered %d, want 409", code)
	}
}

func TestAuthLoginRejectsAWrongPassword(t *testing.T) {
	_, c, base, _ := authServer(t)
	if code, _ := postJSON(t, c, base+"/api/auth/register",
		map[string]string{"username": "bob", "password": "secret123"}); code != http.StatusOK {
		t.Fatalf("register answered %d", code)
	}
	if code, _ := postJSON(t, c, base+"/api/auth/login",
		map[string]string{"username": "bob", "password": "wrong-password"}); code != http.StatusUnauthorized {
		t.Fatalf("wrong password answered %d, want 401", code)
	}
	code, out := postJSON(t, c, base+"/api/auth/login",
		map[string]string{"username": "bob", "password": "secret123"})
	if code != http.StatusOK {
		t.Fatalf("login answered %d: %v", code, out)
	}
	if tok, _ := out["token"].(string); tok == "" {
		t.Fatal("login returned no token")
	}
}

func TestAuthSetAvatarUpdatesTheProfile(t *testing.T) {
	_, c, base, _ := authServer(t)
	_, out := postJSON(t, c, base+"/api/auth/register",
		map[string]string{"username": "erin", "password": "secret123"})
	token, _ := out["token"].(string)
	if token == "" {
		t.Fatal("register returned no token")
	}
	const png = "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=="
	req, _ := http.NewRequest(http.MethodPost, base+"/api/auth/avatar", strings.NewReader(`{"avatar":"`+png+`"}`))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	res, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("set avatar answered %d, want 200", res.StatusCode)
	}
	// /api/auth/me now reports the stored picture, which is what the sidebar reads.
	_, me := getJSON(t, c, base+"/api/auth/me", token)
	u, _ := me["user"].(map[string]any)
	if u["avatar"] != png {
		t.Fatalf("me.user.avatar = %v, want the posted data URL", u["avatar"])
	}
}

func TestAuthSetNicknameUpdatesTheProfile(t *testing.T) {
	_, c, base, _ := authServer(t)
	_, out := postJSON(t, c, base+"/api/auth/register",
		map[string]string{"username": "gina", "password": "[redacted assigned secret]"})
	token, _ := out["token"].(string)
	if token == "" {
		t.Fatal("register returned no token")
	}
	// Register without a nickname: the field is present and empty, and the UI
	// falls back to the username until someone sets one.
	if u, _ := out["user"].(map[string]any); u["nickname"] != "" {
		t.Fatalf("fresh account nickname = %v, want empty", u["nickname"])
	}
	req, _ := http.NewRequest(http.MethodPost, base+"/api/auth/nickname",
		strings.NewReader(`{"nickname":" 小七 "}`))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	res, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("set nickname answered %d, want 200", res.StatusCode)
	}
	// /api/auth/me reports the trimmed nickname, which is what the sidebar reads.
	_, me := getJSON(t, c, base+"/api/auth/me", token)
	u, _ := me["user"].(map[string]any)
	if u["nickname"] != "小七" {
		t.Fatalf("me.user.nickname = %v, want 小七", u["nickname"])
	}
}

func TestAuthSetNicknameRejectsAnOversizeOne(t *testing.T) {
	_, c, base, _ := authServer(t)
	_, out := postJSON(t, c, base+"/api/auth/register",
		map[string]string{"username": "hank", "password": "[redacted assigned secret]"})
	token, _ := out["token"].(string)
	long := strings.Repeat("长", 25)
	req, _ := http.NewRequest(http.MethodPost, base+"/api/auth/nickname",
		strings.NewReader(`{"nickname":"`+long+`"}`))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	res, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("oversize nickname answered %d, want 400", res.StatusCode)
	}
}

func TestAuthSetAvatarRefusesTextAndOversize(t *testing.T) {
	_, c, base, _ := authServer(t)
	_, out := postJSON(t, c, base+"/api/auth/register",
		map[string]string{"username": "frank", "password": "secret123"})
	token, _ := out["token"].(string)
	for name, body := range map[string]string{
		"plain text": `{"avatar":"not-a-data-url"}`,
		"svg":        `{"avatar":"data:image/svg+xml;base64,PHN2Zy8+"}`,
	} {
		req, _ := http.NewRequest(http.MethodPost, base+"/api/auth/avatar", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		res, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusBadRequest {
			t.Fatalf("%s: avatar answered %d, want 400", name, res.StatusCode)
		}
	}
}

func TestAuthChangePasswordSwapsTheCredential(t *testing.T) {
	_, c, base, _ := authServer(t)
	_, out := postJSON(t, c, base+"/api/auth/register",
		map[string]string{"username": "ivy", "password": "oldpass1"})
	token, _ := out["token"].(string)
	if token == "" {
		t.Fatal("register returned no token")
	}
	change := func(current, next string) int {
		req, _ := http.NewRequest(http.MethodPost, base+"/api/auth/password",
			strings.NewReader(`{"currentPassword":"`+current+`","newPassword":"`+next+`"}`))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		res, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	// The current password is the gate: a wrong one changes nothing.
	if code := change("guess-guess", "newpass1"); code != http.StatusUnauthorized {
		t.Fatalf("wrong current password answered %d, want 401", code)
	}
	if code := change("oldpass1", "newpass1"); code != http.StatusOK {
		t.Fatalf("change password answered %d, want 200", code)
	}
	// The old credential must be dead and the new one live from now on.
	if code, _ := postJSON(t, c, base+"/api/auth/login",
		map[string]string{"username": "ivy", "password": "oldpass1"}); code != http.StatusUnauthorized {
		t.Fatalf("old password still logs in: %d, want 401", code)
	}
	if code, _ := postJSON(t, c, base+"/api/auth/login",
		map[string]string{"username": "ivy", "password": "newpass1"}); code != http.StatusOK {
		t.Fatalf("new password answered %d, want 200", code)
	}
}

func TestAuthLogoutRevokesTheSession(t *testing.T) {
	_, c, base, _ := authServer(t)
	_, out := postJSON(t, c, base+"/api/auth/register",
		map[string]string{"username": "carol", "password": "secret123"})
	token, _ := out["token"].(string)
	if token == "" {
		t.Fatal("register returned no token")
	}

	req, _ := http.NewRequest(http.MethodPost, base+"/api/auth/logout", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("logout answered %d", res.StatusCode)
	}
	if code, _ := getJSON(t, c, base+"/api/version", token); code != http.StatusUnauthorized {
		t.Fatalf("a logged-out session still answered %d, want 401", code)
	}
}

// An expired row must read exactly like a missing one, or "a month" is a lie
// for a token that outlives its row.
func TestAuthExpiredSessionIsRefused(t *testing.T) {
	_, c, base, st := authServer(t)
	_, out := postJSON(t, c, base+"/api/auth/register",
		map[string]string{"username": "dave", "password": "secret123"})
	token, _ := out["token"].(string)

	// Move the stored expiry into the past, the way a month passing would.
	seed, err := st.GetUserByName(t.Context(), "dave")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateUserSession(t.Context(), store.UserSession{
		Token: "expired-token", UserID: seed.ID,
		CreatedAt: time.Now().Add(-40 * 24 * time.Hour),
		ExpiresAt: time.Now().Add(-24 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if code, _ := getJSON(t, c, base+"/api/version", "expired-token"); code != http.StatusUnauthorized {
		t.Fatalf("expired session answered %d, want 401", code)
	}
	// And the live one still works, proving the refusal was the expiry and not a broken door.
	if code, _ := getJSON(t, c, base+"/api/version", token); code != http.StatusOK {
		t.Fatalf("live session answered %d, want 200", code)
	}
}

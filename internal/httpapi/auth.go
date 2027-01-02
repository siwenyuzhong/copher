package httpapi

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"copher/internal/store"
)

// authSessionTTL is how long a login stays valid. One month, fixed: the expiry
// is written once when the session is minted and no later request moves it.
const authSessionTTL = 30 * 24 * time.Hour

// Context keys. The logged-in account rides beside the request rather than in
// scope: a session is an owner's login, not a scoped tenant key.
type (
	authUserContextKey    struct{}
	authTokenContextKey   struct{}
	authExpiresContextKey struct{}
)

func userFromRequest(r *http.Request) (store.User, bool) {
	u, ok := r.Context().Value(authUserContextKey{}).(store.User)
	return u, ok
}

func sessionTokenFromRequest(r *http.Request) string {
	t, _ := r.Context().Value(authTokenContextKey{}).(string)
	return t
}

func expiresAtOf(r *http.Request) time.Time {
	t, _ := r.Context().Value(authExpiresContextKey{}).(time.Time)
	return t
}

// register creates one account and signs it in. The first login on a fresh
// install is a registration, so this call returns the account and a session in
// one round trip: the UI never has to log in a second time to be usable.
func (s *Server) register(w http.ResponseWriter, r *http.Request) {
	if s.d.Store == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "accounts are not available on this server"})
		return
	}
	var in struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Avatar   string `json:"avatar"`
	}
	if !s.decode(w, r, &in) {
		return
	}
	username := strings.TrimSpace(in.Username)
	if err := validUsername(username); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if err := validPassword(in.Password); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	now := time.Now()
	u := store.User{
		ID:           newID(),
		Username:     username,
		PasswordHash: hashPassword(in.Password),
		Avatar:       strings.TrimSpace(in.Avatar),
		CreatedAt:    now,
	}
	if err := s.d.Store.CreateUser(r.Context(), u); err != nil {
		if errors.Is(err, store.ErrUserExists) {
			writeJSON(w, http.StatusConflict, map[string]any{"error": "username already exists"})
			return
		}
		s.fail(w, err)
		return
	}
	s.issueSession(w, r, u, in.Password, now)
}

// login exchanges a name and password for a one-month session token.
func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	if s.d.Store == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "accounts are not available on this server"})
		return
	}
	var in struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if !s.decode(w, r, &in) {
		return
	}
	u, err := s.d.Store.GetUserByName(r.Context(), strings.TrimSpace(in.Username))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			// Same answer as a wrong password: the response must not reveal which
			// names exist.
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid username or password"})
			return
		}
		s.fail(w, err)
		return
	}
	if !checkPassword(u.PasswordHash, in.Password) {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid username or password"})
		return
	}
	s.issueSession(w, r, u, in.Password, time.Now())
}

// setAvatar replaces the logged-in account's avatar. The body carries one field
// — a data URL from the settings picker, or an empty string to fall back to the
// letter badge. A data URL is checked for shape and size here rather than in the
// browser: this is the boundary that writes the row.
func (s *Server) setAvatar(w http.ResponseWriter, r *http.Request) {
	u, ok := userFromRequest(r)
	if !ok {
		// A master token has no account to update; say so instead of pretending.
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "this session has no account; sign in with a username to set an avatar"})
		return
	}
	var in struct {
		Avatar string `json:"avatar"`
	}
	if !s.decode(w, r, &in) {
		return
	}
	avatar := strings.TrimSpace(in.Avatar)
	if err := validAvatar(avatar); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	updated, err := s.d.Store.UpdateUserAvatar(r.Context(), u.ID, avatar)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"user": updated})
}

// setNickname changes the logged-in account's display name. The body carries
// one field: the nickname, or an empty string to fall back to the username.
// It is checked here rather than in the browser because this is the boundary
// that writes the row.
func (s *Server) setNickname(w http.ResponseWriter, r *http.Request) {
	u, ok := userFromRequest(r)
	if !ok {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "this session has no account; sign in with a username to set a nickname"})
		return
	}
	var in struct {
		Nickname string `json:"nickname"`
	}
	if !s.decode(w, r, &in) {
		return
	}
	nickname := strings.TrimSpace(in.Nickname)
	if err := validNickname(nickname); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	updated, err := s.d.Store.UpdateUserNickname(r.Context(), u.ID, nickname)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"user": updated})
}

// changePassword replaces the logged-in account's password. The body carries
// the current password — checked here, because this is the boundary that
// writes the row — and the new one. Other open sessions stay signed in: the
// person is changing what gets typed at the login screen, not signing out.
//
// The account behind the request's credential has no password hash on it
// (UserForSession never selects one), so the row is read again by username
// before the current password can be compared.
func (s *Server) changePassword(w http.ResponseWriter, r *http.Request) {
	u, ok := userFromRequest(r)
	if !ok {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "this session has no account; sign in with a username to change its password"})
		return
	}
	var in struct {
		CurrentPassword string `json:"currentPassword"`
		NewPassword     string `json:"newPassword"`
	}
	if !s.decode(w, r, &in) {
		return
	}
	stored, err := s.d.Store.GetUserByName(r.Context(), u.Username)
	if err != nil {
		s.fail(w, err)
		return
	}
	// 旧会话（升级前登录、没有缓存登录密码）只能靠已认证会话本身证明身份；
	// 有缓存密码的会话仍校验旧密码，挡掉拿到会话却不知道原密码的人。
	token := sessionTokenFromRequest(r)
	cached := ""
	if token != "" && s.d.Store != nil {
		if _, sess, err := s.d.Store.UserForSession(r.Context(), token); err == nil {
			cached = sess.CurrentPassword
		}
	}
	if cached != "" {
		if !checkPassword(stored.PasswordHash, in.CurrentPassword) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "current password is incorrect"})
			return
		}
	}
	if err := validPassword(in.NewPassword); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if cached != "" && in.NewPassword == cached {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "new password must differ from the current one"})
		return
	}
	if err := s.d.Store.UpdateUserPassword(r.Context(), u.ID, hashPassword(in.NewPassword)); err != nil {
		s.fail(w, err)
		return
	}
	if token != "" {
		_ = s.d.Store.UpdateUserSessionPassword(r.Context(), token, in.NewPassword)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// logout deletes the session that authenticated this request.
func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if s.d.Store != nil {
		if token := sessionTokenFromRequest(r); token != "" {
			if err := s.d.Store.DeleteUserSession(r.Context(), token); err != nil {
				s.fail(w, err)
				return
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// me describes the logged-in account. It is called before a session is known to
// exist, so it reads the credential itself rather than relying on the auth
// middleware: /api/auth/me is exempt so the gate can ask "who am I" without
// being refused first. Answers with the profile, as the anonymous owner of a
// master token, and whether this server has accounts at all.
func (s *Server) me(w http.ResponseWriter, r *http.Request) {
	if u, sess, ok := s.userSessionFromCredential(r); ok {
		writeJSON(w, http.StatusOK, map[string]any{
			"authenticated":   true,
			"accounts":        true,
			"user":            u,
			"expiresAt":       sess.ExpiresAt,
			"currentPassword": sess.CurrentPassword,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"authenticated": false,
		"accounts":      s.d.Store != nil,
	})
}

// userFromCredential reads the same three places the auth middleware reads and
// resolves a live session once. Shared by me and the middleware so a token that
// works in one works in the other.
func (s *Server) userSessionFromCredential(r *http.Request) (store.User, store.UserSession, bool) {
	got := ""
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		got = strings.TrimSpace(strings.TrimPrefix(h, "Bearer "))
	} else if h := r.Header.Get("X-Copher-Token"); h != "" {
		got = strings.TrimSpace(h)
	} else {
		got = r.URL.Query().Get("token")
	}
	if got == "" || s.d.Store == nil {
		return store.User{}, store.UserSession{}, false
	}
	u, sess, err := s.d.Store.UserForSession(r.Context(), got)
	if err != nil {
		return store.User{}, store.UserSession{}, false
	}
	return u, sess, true
}

func (s *Server) userFromCredential(r *http.Request) (store.User, time.Time, bool) {
	u, sess, ok := s.userSessionFromCredential(r)
	return u, sess.ExpiresAt, ok
}

func (s *Server) issueSession(w http.ResponseWriter, r *http.Request, u store.User, password string, now time.Time) {
	sess := store.UserSession{
		Token:           newSessionToken(),
		UserID:          u.ID,
		CreatedAt:       now,
		ExpiresAt:       now.Add(authSessionTTL),
		CurrentPassword: password,
	}
	if err := s.d.Store.CreateUserSession(r.Context(), sess); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"token":     sess.Token,
		"user":      u,
		"expiresAt": sess.ExpiresAt,
	})
}

// userForSession resolves a token to a live account. An expired or unknown
// token is false and the caller falls back to the master-token/key checks, so
// a month-old session reads exactly like a missing one.
func (s *Server) userForSession(ctx context.Context, token string) (store.User, time.Time, bool) {
	if s.d.Store == nil || token == "" {
		return store.User{}, time.Time{}, false
	}
	u, sess, err := s.d.Store.UserForSession(ctx, token)
	if err != nil {
		return store.User{}, time.Time{}, false
	}
	return u, sess.ExpiresAt, true
}

// withUserAuth attaches the resolved session to the request so handlers behind
// the middleware can read it.
func withUserAuth(r *http.Request, u store.User, token string, expires time.Time) *http.Request {
	ctx := context.WithValue(r.Context(), authUserContextKey{}, u)
	ctx = context.WithValue(ctx, authTokenContextKey{}, token)
	ctx = context.WithValue(ctx, authExpiresContextKey{}, expires)
	return r.WithContext(ctx)
}

// ------------------------------------------------------------ helpers

func newID() string {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func newSessionToken() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func validUsername(s string) error {
	if len(s) < 2 || len(s) > 32 {
		return errors.New("username must be 2-32 characters")
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9',
			r == '_', r == '-', r == '.', r == '@':
		case r == ' ', r == '\t', r == '\n', r == '\r':
			return errors.New("username must not contain spaces")
		case r < 0x20:
			return errors.New("username contains a control character")
		}
		// 非 ASCII 字母（中文名等）放行：没有空白和控制字符就已经可用。
	}
	return nil
}

// validNickname accepts an empty string (uses the username fallback) or a
// short display name. Control characters and leading/trailing spaces are
// refused: a nickname is rendered in the sidebar and avatar menu, never as
// markup, but a newline in it would still break the row.
func validNickname(s string) error {
	if s == "" {
		return nil
	}
	if utf8.RuneCountInString(s) > 24 {
		return errors.New("nickname must be at most 24 characters")
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return errors.New("nickname contains a control character")
		}
	}
	return nil
}

// validAvatar accepts either "no avatar" (empty) or a small raster data URL.
// The browser draws the picture into a canvas before uploading, so a data URL
// here is already shrunk; the limit exists so a hand-written request cannot
// paste a megabyte of text into the row. Vector (image/svg+xml) is refused
// because the field is rendered into an <img src>, and an SVG is a document.
func validAvatar(s string) error {
	if s == "" {
		return nil
	}
	const maxAvatarBytes = 256 * 1024
	if len(s) > maxAvatarBytes {
		return errors.New("avatar is too large (max 256 KB)")
	}
	if !strings.HasPrefix(s, "data:image/") {
		return errors.New("avatar must be a data:image/... URL or empty")
	}
	for _, ok := range []string{"data:image/png;", "data:image/jpeg;", "data:image/webp;", "data:image/gif;"} {
		if strings.HasPrefix(s, ok) {
			return nil
		}
	}
	return errors.New("avatar must be a png, jpeg, webp or gif data URL")
}

func validPassword(s string) error {
	if len(s) < 6 {
		return errors.New("password must be at least 6 characters")
	}
	if len(s) > 256 {
		return errors.New("password is too long")
	}
	return nil
}

// hashPassword is a salted SHA-256, stdlib-only on purpose: this is a local
// single-machine tool whose threat model is "the browser on this machine holds
// a token", not a public multi-tenant service. Swap to bcrypt or argon2 before
// exposing accounts to the internet.
func hashPassword(pw string) string {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		panic(err)
	}
	sum := sha256.Sum256(append(salt, []byte(pw)...))
	return base64.RawURLEncoding.EncodeToString(salt) + ":" + base64.RawURLEncoding.EncodeToString(sum[:])
}

func checkPassword(stored, pw string) bool {
	parts := strings.SplitN(stored, ":", 2)
	if len(parts) != 2 {
		return false
	}
	salt, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return false
	}
	sum := sha256.Sum256(append(salt, []byte(pw)...))
	want, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(sum[:], want) == 1
}

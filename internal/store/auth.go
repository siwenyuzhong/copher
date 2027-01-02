package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// User is one local account. It is deliberately small: this product has no
// remote identity to mirror, so the whole record is a name, a password hash and
// an avatar. Avatar holds a data URL (the settings page shrinks the picture) or
// a short label; an empty string renders as the first letter of the name.
type User struct {
	ID           string `json:"id"`
	Username     string `json:"username"`
	PasswordHash string `json:"-"`
	Avatar       string `json:"avatar"`
	// Nickname is the display name the person chose. It is empty until they set
	// one, and the UI falls back to Username in that case: the login name is not
	// something the app should show in the avatar slot.
	Nickname  string    `json:"nickname"`
	CreatedAt time.Time `json:"createdAt"`
}

// UserSession is one login and the token the browser keeps in localStorage.
// ExpiresAt is picked when the session is created and never extended, so "the
// session is good for a month" is an honest promise the server can keep.
type UserSession struct {
	Token     string    `json:"token"`
	UserID    string    `json:"userID"`
	CreatedAt time.Time `json:"createdAt"`
	ExpiresAt time.Time `json:"expiresAt"`
	// CurrentPassword is the password presented at login/register, so an already
	// signed-in browser can prefill the read-only "current password" field.
	CurrentPassword string `json:"-"`
}

// ErrInvalidUser is returned when two accounts would share one name. The
// caller turns it into a 409 with the same word the frontend expects.
var ErrUserExists = errors.New("user already exists")

// CreateUser inserts one account. The caller hashes the password; the store
// never sees a plaintext one and never invents a hash of its own.
func (s *SQLite) CreateUser(ctx context.Context, u User) error {
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO users(id, username, password_hash, avatar, nickname, created_at) VALUES(?,?,?,?,?,?)`,
		u.ID, u.Username, u.PasswordHash, u.Avatar, u.Nickname, unixNano(u.CreatedAt),
	); err != nil {
		if isUniqueViolation(err) {
			return ErrUserExists
		}
		return err
	}
	return nil
}

// GetUserByName reads one account by its login name, which is what the login
// form types. An unknown name is ErrNotFound rather than an empty record.
func (s *SQLite) GetUserByName(ctx context.Context, username string) (User, error) {
	var (
		u      User
		nano   int64
		avatar sql.NullString
	)
	err := s.db.QueryRowContext(ctx,
		`SELECT id, username, password_hash, avatar, COALESCE(nickname,''), created_at FROM users WHERE username=?`,
		username,
	).Scan(&u.ID, &u.Username, &u.PasswordHash, &avatar, &u.Nickname, &nano)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrNotFound
	}
	if err != nil {
		return User{}, err
	}
	u.Avatar = avatar.String
	u.CreatedAt = time.Unix(0, nano)
	return u, nil
}

// CreateUserSession stores a freshly minted token. A previous login by the same
// account is not revoked: signing in on a second browser must not kick the
// first one out, and each row expires on its own clock.
func (s *SQLite) CreateUserSession(ctx context.Context, sess UserSession) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO user_sessions(token, user_id, created_at, expires_at, current_password) VALUES(?,?,?,?,?)`,
		sess.Token, sess.UserID, unixNano(sess.CreatedAt), unixNano(sess.ExpiresAt), sess.CurrentPassword,
	)
	return err
}

// UserForSession resolves a token to its account only while the session is
// still live. An expired row reads as ErrNotFound: the caller answers 401, the
// web UI clears the token, and the person logs in again.
func (s *SQLite) UserForSession(ctx context.Context, token string) (User, UserSession, error) {
	var (
		u         User
		sess      UserSession
		createdAt int64
		expiresAt int64
		nano      int64
	)
	err := s.db.QueryRowContext(ctx,
		`SELECT u.id, u.username, COALESCE(u.avatar,''), COALESCE(u.nickname,''), u.created_at,
		        s.token, s.user_id, s.created_at, s.expires_at, COALESCE(s.current_password,'')
		   FROM user_sessions s JOIN users u ON u.id = s.user_id
		  WHERE s.token=? AND s.expires_at > ?`,
		token, unixNano(time.Now()),
	).Scan(&u.ID, &u.Username, &u.Avatar, &u.Nickname, &nano,
		&sess.Token, &sess.UserID, &createdAt, &expiresAt, &sess.CurrentPassword)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, UserSession{}, ErrNotFound
	}
	if err != nil {
		return User{}, UserSession{}, err
	}
	u.CreatedAt = time.Unix(0, nano)
	sess.CreatedAt = time.Unix(0, createdAt)
	sess.ExpiresAt = time.Unix(0, expiresAt)
	return u, sess, nil
}

// UpdateUserAvatar writes one account's avatar and returns the row as it now
// reads. An empty string clears it back to the letter badge. An unknown id is
// ErrNotFound rather than a silent no-op: a caller updating a user that is
// gone has a stale session, not a successful edit.
func (s *SQLite) UpdateUserAvatar(ctx context.Context, id, avatar string) (User, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE users SET avatar=? WHERE id=?`, avatar, id)
	if err != nil {
		return User{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return User{}, ErrNotFound
	}
	return s.GetUserByID(ctx, id)
}

// UpdateUserNickname writes one account's display name and returns the row as
// it now reads. An empty string clears it back to the username fallback.
func (s *SQLite) UpdateUserNickname(ctx context.Context, id, nickname string) (User, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE users SET nickname=? WHERE id=?`, nickname, id)
	if err != nil {
		return User{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return User{}, ErrNotFound
	}
	return s.GetUserByID(ctx, id)
}

// UpdateUserPassword writes one account's password hash. The caller has
// already checked the current password and hashed the new one; the store
// never sees a plaintext password and does not verify anything itself.
func (s *SQLite) UpdateUserPassword(ctx context.Context, id, passwordHash string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE users SET password_hash=? WHERE id=?`, passwordHash, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// GetUserByID reads one account by its primary key, which is what a session
// resolves and what an avatar update returns.
func (s *SQLite) GetUserByID(ctx context.Context, id string) (User, error) {
	var (
		u      User
		nano   int64
		avatar sql.NullString
	)
	err := s.db.QueryRowContext(ctx,
		`SELECT id, username, password_hash, avatar, COALESCE(nickname,''), created_at FROM users WHERE id=?`, id,
	).Scan(&u.ID, &u.Username, &u.PasswordHash, &avatar, &u.Nickname, &nano)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrNotFound
	}
	if err != nil {
		return User{}, err
	}
	u.Avatar = avatar.String
	u.CreatedAt = time.Unix(0, nano)
	return u, nil
}

// DeleteUserSession signs one browser out. Deleting a token that is already
// gone is not an error: the caller's goal (this token no longer works) holds.
func (s *SQLite) DeleteUserSession(ctx context.Context, token string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM user_sessions WHERE token=?`, token)
	return err
}

// UpdateUserSessionPassword keeps the cached login password in step with a
// successful password change, so the read-only field stays accurate on reload.
func (s *SQLite) UpdateUserSessionPassword(ctx context.Context, token, password string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE user_sessions SET current_password=? WHERE token=?`, password, token)
	return err
}

// PruneUserSessions drops rows whose expiry has passed. Nothing depends on it
// for correctness (UserForSession already refuses them); it keeps the table
// from growing for the life of the database.
func (s *SQLite) PruneUserSessions(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM user_sessions WHERE expires_at <= ?`, unixNano(time.Now()))
	return err
}

func unixNano(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixNano()
}

// isUniqueViolation matches modernc.org/sqlite's message for a UNIQUE
// constraint. The driver does not expose a typed error, so this is the
// contract we have.
func isUniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(err.Error(), "UNIQUE constraint failed")
}

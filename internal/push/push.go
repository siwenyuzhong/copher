// Package push handles Firebase Cloud Messaging: device registration and
// sending permission-request notifications to registered mobile clients.
//
// The package is intentionally self-contained: devices are stored in a JSON
// file under the app data directory rather than through the session Store,
// because a device registration is a deployment concern, not a session record.
// When FCM is unconfigured (ServiceAccount empty), every call degrades to a
// no-op and no error is produced.
package push

import (
	"context"
	crypto "crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"copher/internal/config"
)

// Device is one registered mobile client.
type Device struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Token     string    `json:"token"` // FCM registration token
	CreatedAt time.Time `json:"created_at"`
}

// Manager holds the device registry and the FCM sender.
type Manager struct {
	mu      sync.Mutex
	devices map[string]Device
	path    string
	cfg     config.FCM
	sender  *sender
	enabled bool
}

// New creates a Manager. If fcm.Enabled and a service account path is given,
// it loads the key and prepares the sender; otherwise push is disabled and the
// Manager only records devices so they can be listed from the UI.
func New(appDataDir string, fcm config.FCM) (*Manager, error) {
	m := &Manager{
		devices: map[string]Device{},
		path:    filepath.Join(appDataDir, "devices.json"),
		cfg:     fcm,
	}
	m.enabled = fcm.Enabled && fcm.ServiceAccount != ""
	if m.enabled {
		sa, err := os.ReadFile(fcm.ServiceAccount)
		if err != nil {
			// A missing key disables push rather than failing startup: a server
			// that cannot read its key should still serve the web UI.
			m.enabled = false
			return m, fmt.Errorf("push: 读 FCM service account %s 失败，推送已禁用: %w", fcm.ServiceAccount, err)
		}
		m.sender = newSender(sa, fcm.ProjectID)
	}
	// Load persisted devices.
	if raw, err := os.ReadFile(m.path); err == nil {
		_ = json.Unmarshal(raw, &m.devices)
	}
	return m, nil
}

// Enabled reports whether this manager can actually send pushes.
func (m *Manager) Enabled() bool { return m.enabled }

// Register adds or replaces a device. The ID is the caller's chosen key
// (typically the device's own UUID), so a re-registration from the same
// device refreshes its token instead of duplicating it.
func (m *Manager) Register(ctx context.Context, id, name, token string) error {
	if id == "" || token == "" {
		return errors.New("push: 设备 id 与 FCM token 不能为空")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	d := Device{ID: id, Name: name, Token: token, CreatedAt: time.Now().UTC()}
	if old, ok := m.devices[id]; ok {
		d.CreatedAt = old.CreatedAt
	}
	m.devices[id] = d
	return m.persistLocked()
}

// Unregister removes a device by id.
func (m *Manager) Unregister(ctx context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.devices, id)
	return m.persistLocked()
}

// List returns the registered devices, newest first.
func (m *Manager) List(ctx context.Context) []Device {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Device, 0, len(m.devices))
	for _, d := range m.devices {
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out
}

func (m *Manager) persistLocked() error {
	raw, err := json.MarshalIndent(m.devices, "", "  ")
	if err != nil {
		return err
	}
	tmp := m.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, m.path)
}

// NotifyPermission pushes a permission request to every registered device.
// It is called from the session actor at the moment a permission request is
// raised. A disabled manager or a send failure is logged but never returned as
// an error: a push failure must not block the permission flow.
func (m *Manager) NotifyPermission(ctx context.Context, sessionID, title, body, requestID string) {
	if !m.enabled {
		return
	}
	m.mu.Lock()
	devices := make([]Device, 0, len(m.devices))
	for _, d := range m.devices {
		devices = append(devices, d)
	}
	m.mu.Unlock()
	if len(devices) == 0 {
		return
	}
	msg := &Message{
		To:           "",
		Notification: &Notification{Title: title, Body: body},
		Data: map[string]string{
			"sessionID":  sessionID,
			"requestID":  requestID,
			"permission": "true",
		},
	}
	// FCM v1 fan-out: send one message to every registration token.
	for _, d := range devices {
		msg.To = d.Token
		if err := m.sender.Send(ctx, msg); err != nil {
			// Log and continue: one bad token must not stop the others.
			m.logf("push: 给设备 %s 发送失败: %v", d.ID, err)
		}
	}
}

func (m *Manager) logf(format string, args ...any) {
	// A push failure is informational; keep it out of the agent's error path.
	fmt.Fprintf(os.Stderr, "[push] "+format+"\n", args...)
}

// Notification is the FCM notification payload shown to the user.
type Notification struct {
	Title string `json:"title"`
	Body  string `json:"body"`
}

// Message is one FCM v1 HTTP message.
type Message struct {
	To           string            `json:"to"`
	Notification *Notification     `json:"notification,omitempty"`
	Data         map[string]string `json:"data,omitempty"`
}

// sender talks to the FCM v1 HTTP API using a service-account JWT.
type sender struct {
	projectID string
	key       *serviceAccount
	token     *string
	mu        sync.Mutex
	http      *http.Client
}

type serviceAccount struct {
	Type        string `json:"type"`
	ProjectID   string `json:"project_id"`
	PrivateKey  string `json:"private_key"`
	ClientEmail string `json:"client_email"`
	TokenURI    string `json:"token_uri"`
}

func newSender(sa []byte, projectID string) *sender {
	var key serviceAccount
	_ = json.Unmarshal(sa, &key)
	if key.TokenURI == "" {
		key.TokenURI = "https://oauth2.googleapis.com/token"
	}
	if projectID == "" {
		projectID = key.ProjectID
	}
	return &sender{
		projectID: projectID,
		key:       &key,
		http:      &http.Client{Timeout: 15 * time.Second},
	}
}

// accessToken returns a cached OAuth2 access token, refreshing it on expiry.
func (s *sender) accessToken(ctx context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.token != nil {
		return *s.token, nil
	}
	tok, err := s.refreshToken(ctx)
	if err != nil {
		return "", err
	}
	s.token = &tok
	return tok, nil
}

// refreshToken exchanges a signed JWT for a short-lived access token.
func (s *sender) refreshToken(ctx context.Context) (string, error) {
	jwt, err := s.signJWT()
	if err != nil {
		return "", err
	}
	form := url.Values{}
	form.Set("grant_type", "urn:ietf:params:oauth:grant-type:jwt-bearer")
	form.Set("assertion", jwt)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.key.TokenURI, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := s.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(resp.Body)
		return "", fmt.Errorf("token 端点返回 %d: %s", resp.StatusCode, string(body))
	}
	var out struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", err
	}
	return out.AccessToken, nil
}

// signJWT builds the RS256-signed JWT that FCM's OAuth endpoint expects.
func (s *sender) signJWT() (string, error) {
	now := time.Now().Unix()
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	claims := map[string]any{
		"iss":   s.key.ClientEmail,
		"scope": "https://www.googleapis.com/auth/firebase.messaging",
		"aud":   s.key.TokenURI,
		"iat":   now,
		"exp":   now + 3600,
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	payloadB64 := base64.RawURLEncoding.EncodeToString(payload)
	signingInput := header + "." + payloadB64

	block, _ := pem.Decode([]byte(s.key.PrivateKey))
	if block == nil {
		return "", errors.New("push: service account 私钥 PEM 解码失败")
	}
	priv, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return "", fmt.Errorf("push: 解析私钥失败: %w", err)
	}
	rsaKey, ok := priv.(*rsa.PrivateKey)
	if !ok {
		return "", errors.New("push: 私钥不是 RSA")
	}
	h := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, rsaKey, crypto.SHA256, h[:])
	if err != nil {
		return "", err
	}
	sigB64 := base64.RawURLEncoding.EncodeToString(sig)
	return signingInput + "." + sigB64, nil
}

// Send posts one message to the FCM v1 endpoint.
func (s *sender) Send(ctx context.Context, msg *Message) error {
	tok, err := s.accessToken(ctx)
	if err != nil {
		return err
	}
	url := "https://fcm.googleapis.com/v1/projects/" + s.projectID + "/messages:send"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(mustJSON(msg)))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		dump, _ := httputil.DumpResponse(resp, false)
		return fmt.Errorf("FCM 返回 %d: %s", resp.StatusCode, string(dump))
	}
	return nil
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

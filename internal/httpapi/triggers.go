package httpapi

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"copher/internal/core"
)

// TriggerIngestor is the event intake behind /api/triggers: the HTTP layer hands
// it a bare event and gets back the finished record, decisions included. Naming
// only these two methods keeps httpapi from importing the routing machinery — and
// lets a test answer with a fake that has opinions of its own.
type TriggerIngestor interface {
	Ingest(ctx context.Context, t core.Trigger) (core.Trigger, error)
	List(ctx context.Context, source string, limit int) ([]core.Trigger, error)
}

// The trigger endpoints are the event door seen from outside: what arrived, what
// was made of it, and which source the router answered for.
//
// They are registered only when Deps.Triggers exists; see routes() for why a
// server without a judge model should not take events at all.

func (s *Server) registerTriggers(m *http.ServeMux) {
	m.HandleFunc("POST /api/triggers", s.createTrigger)
	m.HandleFunc("GET /api/triggers", s.listTriggers)
}

// maxTriggerText bounds one event's text. The event becomes a session prompt, and
// a webhook that posts the encyclopedia should fill the record and the transcript,
// not become either. 32KB is a generous log tail and still a rounding error on
// the body limit.
const maxTriggerText = 32 << 10

func (s *Server) createTrigger(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Source string            `json:"source"`
		Text   string            `json:"text"`
		Thread string            `json:"thread"`
		Meta   map[string]string `json:"meta"`
		Dedup  string            `json:"dedup"`
	}
	// The body is read as bytes first because the signature is computed over them:
	// decoding into a struct and re-marshalling would sign a different document than
	// the sender did, and every webhook sender on the other side of that difference
	// would be told it is lying.
	raw, ok := s.rawBody(w, r)
	if !ok {
		return
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		s.bad(w, "invalid JSON: "+err.Error())
		return
	}
	// The source is the policy key and a sticky-route equality check, so it is
	// held to the same charset configuration pins its policy keys to: a source
	// that cannot be written in config could be ingested but never gated.
	if !core.TriggerSourceValid(in.Source) {
		s.bad(w, "source must match [A-Za-z0-9._-]{1,64}")
		return
	}
	if !s.triggerQuota(w, in.Source) {
		return
	}
	if !s.verifyTriggerSignature(w, in.Source, r.Header.Get("X-Copher-Signature"), raw) {
		return
	}
	if strings.TrimSpace(in.Text) == "" {
		s.bad(w, "text is required")
		return
	}
	if len(in.Text) > maxTriggerText {
		s.bad(w, "text is over 32KB")
		return
	}
	// The sender's own name for the event, whichever way it offered it: a body field
	// is what a hand-written client has, and the header is what a sender with a
	// delivery id already decided for it calls it.
	dedup := strings.TrimSpace(in.Dedup)
	if dedup == "" {
		dedup = strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	}
	if len(dedup) > maxTriggerDedup {
		s.bad(w, "dedup is over 256 characters")
		return
	}
	// Ingest answers with a recorded outcome rather than an error for a judge or
	// session failure — the row is the answer, with status and reason in it. Only
	// a record that could not be written comes back as an error, and that is a 500.
	//
	// A posting whose dedup key is already recorded gets the standing row back with
	// 200, which is the whole of idempotency seen from outside: the same answer for
	// the same event, whichever of the retries asked first.
	t, err := s.d.Triggers.Ingest(r.Context(), core.Trigger{
		Source: in.Source,
		Thread: in.Thread,
		Text:   in.Text,
		Meta:   in.Meta,
		Dedup:  dedup,
	})
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, t)
}

// maxTriggerDedup bounds the sender's key. It is an index column, not a prompt, so
// the limit is about the row rather than about the model: 256 covers a delivery uuid
// and a fingerprint with room, and nothing a sane sender writes.
const maxTriggerDedup = 256

// listTriggers reads the event log newest first. An empty source lists every
// source's events; this endpoint is how an operator checks that a webhook landed
// and what the filter made of it.
func (s *Server) listTriggers(w http.ResponseWriter, r *http.Request) {
	source := r.URL.Query().Get("source")
	if source != "" && !core.TriggerSourceValid(source) {
		s.bad(w, "source must match [A-Za-z0-9._-]{1,64}")
		return
	}
	limit := queryInt(r, "limit", 50)
	if limit > 200 {
		limit = 200
	}
	ts, err := s.d.Triggers.List(r.Context(), source, limit)
	if err != nil {
		s.fail(w, err)
		return
	}
	if ts == nil {
		ts = []core.Trigger{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"triggers": ts})
}

// rawBody reads a request body once, bounded by the same limit the ordinary decode
// path applies. It exists because an event has to be answered from the bytes as they
// arrived: the signature is computed over them, and a body read twice is a body whose
// second read is empty.
func (s *Server) rawBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	limit := s.d.Cfg.Server.BodySize
	if limit <= 0 {
		limit = 16 << 20
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil {
		s.bad(w, "reading the request body: "+err.Error())
		return nil, false
	}
	if int64(len(raw)) > limit {
		s.bad(w, "request body is over the configured limit")
		return nil, false
	}
	return raw, true
}

// triggerQuota spends one of this source's events-per-minute. The budget is per
// source rather than per tenant because a source is the thing that misbehaves: an
// alerting system firing on every log line is one webhook URL, and the tenant it
// belongs to is whatever the server's project happens to be. The limiters are the
// ones the tenant budget already keeps, keyed apart so that a trigger does not spend
// an operator's page of clicks.
func (s *Server) triggerQuota(w http.ResponseWriter, source string) bool {
	rpm := s.d.Cfg.Triggers.RatePerMinute
	if rpm <= 0 {
		return true
	}
	if !s.buckets.get(float64(rpm), "trigger:"+source).Allow() {
		w.Header().Set("Retry-After", "5")
		writeJSON(w, http.StatusTooManyRequests, map[string]any{
			"error": fmt.Sprintf("source %q is over its budget of %d events per minute", source, rpm),
		})
		return false
	}
	return true
}

// verifyTriggerSignature checks the sender against the key configured for its source.
//
// A source with no key is unchecked, which is what the configuration says rather than
// what it deserves: pinning a source to allow without a key is warned about at
// startup, and after that the request is only as trusted as the token that carried it.
//
// A source whose key is listed but did not unlock is refused. That is the one case the
// startup degradation must not reach: an unreadable secret has to mean no events, not
// no requirement, because a lock that fails open is a suggestion.
func (s *Server) verifyTriggerSignature(w http.ResponseWriter, source, header string, raw []byte) bool {
	key, listed := s.d.Cfg.Triggers.Secrets[source]
	if !listed {
		return true
	}
	key = strings.TrimSpace(key)
	if key == "" {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"error": fmt.Sprintf("the signing key for source %q is configured but this machine could not unlock it, "+
				"so its events cannot be verified; run `copher secrets status` and re-key if the two disagree", source),
		})
		return false
	}
	want := hmacSHA256([]byte(key), raw)
	got, ok := parseSignature(header)
	if !ok || subtle.ConstantTimeCompare(want, got) != 1 {
		writeJSON(w, http.StatusUnauthorized, map[string]any{
			"error": "X-Copher-Signature must be sha256=<hex> over the request body, keyed with triggers.secrets." + source,
		})
		return false
	}
	return true
}

// hmacSHA256 is the digest a sender is asked to produce: the key is the configured
// secret, the message is the body nobody touched on the way here.
func hmacSHA256(key, msg []byte) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write(msg)
	return mac.Sum(nil)
}

// parseSignature takes the header's value in either shape a sender writes: the
// `algo=<hex>` form that says which digest was used, or the bare digest. Only sha256
// is accepted from the first, because a sender that offered sha1 would otherwise be
// telling this server which algorithm weakens the check.
func parseSignature(v string) ([]byte, bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return nil, false
	}
	if i := strings.Index(v, "="); i >= 0 {
		if !strings.EqualFold(strings.TrimSpace(v[:i]), "sha256") {
			return nil, false
		}
		v = strings.TrimSpace(v[i+1:])
	}
	// hex.DecodeString rejects an odd length but accepts uppercase, so nothing else is
	// needed to read what GitHub, GitLab and a hand-written curl all send.
	sum, err := hex.DecodeString(v)
	if err != nil || len(sum) != sha256.Size {
		return nil, false
	}
	return sum, true
}

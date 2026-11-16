package core

import "time"

// Trigger statuses. An event is kept from the moment it lands, so every step
// between "received" and an outcome is a record somebody can query after the fact.
const (
	TriggerReceived = "received"
	TriggerActed    = "acted"
	TriggerIgnored  = "ignored"
	TriggerError    = "error"
)

// Trigger policies, the per-source filter a trigger event passes before anybody
// decides anything about its content. A source missing from the policy map is
// treated as candidate: the safe default is to ask the model, not to act.
const (
	TriggerPolicyAllow     = "allow"
	TriggerPolicyCandidate = "candidate"
	TriggerPolicyIgnore    = "ignore"
)

// TriggerPolicyValid reports whether s names one of the three policies.
func TriggerPolicyValid(s string) bool {
	return s == TriggerPolicyAllow || s == TriggerPolicyCandidate || s == TriggerPolicyIgnore
}

// TriggerSourceValid reports whether s is a usable source identifier: the charset
// a policy key, a route payload and a LIKE-free equality query all agree on. It
// is deliberately narrow — a source comes from a request body, and everything
// that later reads one back (config maps, list filters) assumes these bytes.
func TriggerSourceValid(s string) bool {
	if len(s) < 1 || len(s) > 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '.' || c == '_' || c == '-':
		default:
			return false
		}
	}
	return true
}

// Trigger is one external event and the durable trace of what copher made of it.
// It is the webhook, alert or CI-callback entry point: the text arrives, a policy
// and possibly a small model decide whether it deserves a turn, and if it does
// the record keeps the conversation it was routed into.
type Trigger struct {
	ID     string `json:"id"`     // id.New("trg")
	Source string `json:"source"` // event source identifier, the policy key
	// Thread groups events that belong to one running discussion (one alert,
	// one build). Same source+thread lands in the same recent session.
	Thread string            `json:"thread,omitempty"`
	Text   string            `json:"text"`
	Meta   map[string]string `json:"meta,omitempty"`
	// Dedup is the sender's own id for the event — a delivery attempt number, an
	// alert fingerprint. Two postings that name the same one are one event that
	// arrived twice, so the second is answered with the first's record and starts no
	// second session. Empty, which is what a source that never says gets, means "no
	// opinion": every posting is a new event, as it was before the field existed.
	// See store.InsertTriggerIfAbsent for how the promise is kept under concurrency.
	Dedup string `json:"dedup,omitempty"`
	// SessionID is the conversation the event was delivered to, once it was.
	SessionID string `json:"sessionID,omitempty"`
	Status    string `json:"status"` // TriggerReceived | TriggerActed | TriggerIgnored | TriggerError
	// Reason explains the status: the judge's one-line answer, the policy that
	// swallowed the event, or the error that stopped it.
	Reason    string    `json:"reason,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
}

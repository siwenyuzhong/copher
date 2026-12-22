package agent

// Outcome attribution is the second half of the RSI measurement layer: which
// skills a turn loaded, and what that turn's ending says about them. Usage
// counting (skills.Catalog.RecordUsage) says a skill was opened; this says
// whether opening it helped. The signal is deliberately coarse — one turn, one
// direction — because a precise-looking number built from prose would be a
// guess wearing a decimal point.

// recordSkillLoad notes that session sid's current turn loaded skill name. The
// list resets when the turn ends, so one long session attributes each turn to
// what that turn actually read, not to its whole history.
func (e *Engine) recordSkillLoad(sid, name string) {
	e.skillLoadsMu.Lock()
	defer e.skillLoadsMu.Unlock()
	if e.skillLoads == nil {
		e.skillLoads = map[string][]string{}
	}
	for _, have := range e.skillLoads[sid] {
		if have == name {
			return
		}
	}
	e.skillLoads[sid] = append(e.skillLoads[sid], name)
}

// takeSkillLoads drains the session's loaded-skill list and clears it. The
// drain is the turn boundary: whatever remains after it belongs to the next
// turn.
func (e *Engine) takeSkillLoads(sid string) []string {
	e.skillLoadsMu.Lock()
	defer e.skillLoadsMu.Unlock()
	loads := e.skillLoads[sid]
	delete(e.skillLoads, sid)
	return loads
}

// attributeSkillOutcome drains the session's loaded-skill list and writes the
// turn's ending back to each skill: a failed turn adds one harmful mark to what
// it loaded, a clean turn lets one mark heal. Best-effort — a catalog that is
// nil (no skills configured) or a write that fails costs nothing but a missing
// data point.
func (e *Engine) attributeSkillOutcome(sid string, success bool) {
	if e.skills == nil {
		return
	}
	for _, name := range e.takeSkillLoads(sid) {
		e.skills.RecordOutcome(name, success)
	}
}

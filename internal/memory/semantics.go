package memory

import (
	"fmt"
	"strings"
	"unicode"
)

// This file adds two cheap, model-free upgrades to the lexical memory layer:
//   - synonym expansion, so a query phrased differently still finds a note;
//   - conflict detection, so contradictory notes are surfaced instead of silently
//     both being trusted.
//
// Both stay deliberately closed-vocabulary and dependency-free: a memory store that
// needed a model or a downloaded thesaurus to answer would be unavailable exactly
// where durable notes matter most (no key, no network).

// synonyms groups terms that mean the same thing in this domain. Each group is a
// set: a query term is expanded to every other member of its group. Groups are kept
// small and general — the point is to bridge common paraphrases (deploy/release,
// 上传/上载, 报错/错误), not to be a dictionary.
var synonyms = [][]string{
	{"deploy", "deployment", "release", "ship", "部署", "发布"},
	{"key", "secret", "credential", "token", "密钥", "凭据", "凭证"},
	{"error", "fail", "failure", "broken", "报错", "错误", "失败"},
	{"upload", "上载", "上传"},
	{"local", "本地"}, {"remote", "远端", "远程"},
	{"slow", "慢", "缓慢"}, {"fast", "快", "迅速"},
	{"disable", "off", "关闭", "停用"}, {"enable", "on", "启用", "开启"},
	{"config", "configure", "configuration", "配置"},
	{"test", "testing", "测试"}, {"build", "编译", "构建"},
	{"cache", "缓存"}, {"password", "密码"}, {"database", "db", "数据库"},
}

// synonymGroups indexes each known term to the group it belongs to, so expansion
// is a constant-time lookup instead of a scan over all groups.
var synonymGroups map[string][]string

func init() {
	synonymGroups = make(map[string][]string)
	for _, group := range synonyms {
		for _, term := range group {
			synonymGroups[term] = group
		}
	}
}

// expandSynonyms adds synonym terms to a query's terms and CJK bigrams. Only terms
// already in the closed vocabulary expand; unknown terms are left as-is. The caller
// folds all of them into the same haystack-match loop, so a synonym hit contributes
// the same weight as a literal hit — enough to pull a paraphrased note into the
// result set without outranking an exact match (which also gets the phrase bonus).
func expandSynonyms(terms []string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(t string) {
		if t == "" || seen[t] {
			return
		}
		seen[t] = true
		out = append(out, t)
	}
	for _, t := range terms {
		add(t)
		for _, syn := range synonymGroups[t] {
			add(syn)
		}
	}
	return out
}

// isNegated reports whether a clause asserts the opposite of another. It is a
// linguistic heuristic, deliberately narrow: opposite polarity words from a small
// closed set, plus explicit negation markers. Narrow beats clever here — a false
// conflict warning is worse than a missed one, because warnings sit in every prompt.
func isNegated(word string) bool {
	switch strings.ToLower(word) {
	case "no", "not", "never", "disable", "disabled", "off", "false",
		"enable", "enabled", "on", "true", "yes",
		"不", "没", "无", "关闭", "启用", "开启", "停用", "是", "非":
		return true
	}
	return false
}

// conflictPair is one detected contradiction between two notes.
type conflictPair struct {
	a, b Memory
}

// DetectConflicts scans notes for pairs that describe the same subject with
// opposite polarity — e.g. "enable feature X" next to "disable feature X", or a
// "是/否" pair about the same thing. It returns at most maxPairs pairs and never
// mutates notes. The test is intentionally conservative: both notes must share a
// distinctive non-negation token and carry a negation from opposing sets.
func DetectConflicts(notes []Memory, maxPairs int) []conflictPair {
	if maxPairs <= 0 {
		maxPairs = 5
	}
	var out []conflictPair
	for i := 0; i < len(notes); i++ {
		for j := i + 1; j < len(notes); j++ {
			a, b := notes[i], notes[j]
			if a.Scope != b.Scope {
				continue
			}
			wa, wb := words(a.Text), words(b.Text)
			na, nb := polarWords(a.Text, wa), polarWords(b.Text, wb)
			if len(na) == 0 || len(nb) == 0 {
				continue
			}
			// They must agree on some subject word, otherwise they are about
			// unrelated things that happen to both mention "on"/"off".
			if !sharesSubject(wa, wb) {
				continue
			}
			if opposingPolarity(na, nb) {
				out = append(out, conflictPair{a: a, b: b})
				if len(out) >= maxPairs {
					return out
				}
			}
		}
	}
	return out
}

// words tokenizes a note into lowercase CJK runs and latin words.
func words(text string) []string {
	text = strings.ToLower(text)
	var out []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			out = append(out, string(cur))
			cur = nil
		}
	}
	for _, r := range text {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			cur = append(cur, r)
		} else {
			flush()
		}
	}
	flush()
	return out
}

// polarWords finds polarity in both latin words and CJK runs. Chinese has no word
// boundaries, so "上传功能已启用" is one token in words(); we must detect the
// embedded 启用 by scanning the note text for known polarity substrings.
func polarWords(text string, ws []string) []string {
	out := map[string]bool{}
	lower := strings.ToLower(text)
	all := make([]string, 0, len(ws)+len(polarityTerms))
	all = append(all, ws...)
	all = append(all, polarityTerms...)
	for _, w := range all {
		if !isNegated(w) {
			continue
		}
		if isCJKTerm(w) {
			// CJK has no boundaries: detect the substring inside a run.
			if strings.Contains(lower, w) {
				out[w] = true
			}
		} else if containsWord(ws, w) {
			// Latin polarity must be a whole word, so "no" does not match "nothing".
			out[w] = true
		}
	}
	res := make([]string, 0, len(out))
	for w := range out {
		res = append(res, w)
	}
	return res
}

// polarityTerms are the substrings worth scanning for in free text.
var polarityTerms = []string{"启用", "开启", "关闭", "停用", "不", "没", "无", "是", "非", "enable", "enabled", "disable", "disabled", "true", "false", "never", "not", "no", "yes"}

func containsWord(ws []string, w string) bool {
	for _, x := range ws {
		if x == w {
			return true
		}
	}
	return false
}

func isCJKTerm(w string) bool {
	for _, r := range w {
		if r >= 0x2E80 && r <= 0x9FFF {
			return true
		}
	}
	return false
}

// "on"/"off" are deliberately absent from these polarity sets: in prose they are
// far more often prepositions ("tests run on CI") than assertions, and treating
// them as polarity produced false conflicts. They remain in isNegated only so they
// cannot be mistaken for subject words. enable/disable and their CJK equivalents
// are strong, unambiguous signals and carry the detection.
var positiveWords = map[string]bool{"enable": true, "enabled": true, "true": true, "yes": true, "启用": true, "开启": true, "是": true}
var negativeWords = map[string]bool{"no": true, "not": true, "never": true, "disable": true, "disabled": true, "false": true, "不": true, "没": true, "无": true, "关闭": true, "停用": true, "非": true}

func opposingPolarity(a, b []string) bool {
	posA, negA := false, false
	for _, w := range a {
		if positiveWords[w] {
			posA = true
		}
		if negativeWords[w] {
			negA = true
		}
	}
	posB, negB := false, false
	for _, w := range b {
		if positiveWords[w] {
			posB = true
		}
		if negativeWords[w] {
			negB = true
		}
	}
	return posA && negB || negA && posB
}

// sharesSubject reports whether two notes are about the same thing: a shared
// latin word, a shared CJK run, or a shared CJK bigram. CJK text arrives as one
// run from words(), so bigram overlap is what identifies a common subject between
// "上传功能已启用" and "上传功能已关闭".
func sharesSubject(a, b []string) bool {
	set := map[string]bool{}
	var bigramsA []string
	for _, w := range a {
		if isNegated(w) {
			continue
		}
		if !isCJKTerm(w) {
			if len([]rune(w)) >= 2 {
				set[w] = true
			}
			continue
		}
		bigramsA = append(bigramsA, cjkBigrams([]string{w})...)
	}
	for _, w := range b {
		if isNegated(w) {
			continue
		}
		if !isCJKTerm(w) {
			if len([]rune(w)) >= 2 && set[w] {
				return true
			}
			continue
		}
		for _, bg := range cjkBigrams([]string{w}) {
			for _, other := range bigramsA {
				if bg == other {
					return true
				}
			}
		}
	}
	return false
}

// renderConflicts renders a short warning block for detected contradictions. It is
// injected into <project_memory> so the reader knows to verify before trusting
// either note. Returns "" when there are none, so a clean project pays nothing.
func renderConflicts(notes []Memory) string {
	pairs := DetectConflicts(notes, 5)
	if len(pairs) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n<memory_conflicts>\n")
	b.WriteString("Some notes contradict each other; verify against the repository before relying on either side.\n")
	for _, p := range pairs {
		fmt.Fprintf(&b, "- %q conflicts with %q\n", p.a.Text, p.b.Text)
	}
	b.WriteString("</memory_conflicts>\n")
	return b.String()
}

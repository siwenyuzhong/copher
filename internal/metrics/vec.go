package metrics

import (
	"sort"
	"strconv"
	"strings"
	"sync"
)

// counter is a Prometheus counter with a fixed set of label names. The series live in
// a map keyed by the encoded label values and are summed under a mutex: the set of
// possible combinations is bounded by the tool, agent and model names, and a scrape
// that renders one consistent snapshot is worth the lock.
type counter struct {
	name   string
	help   string
	labels []string
	mu     sync.Mutex
	series map[string]*sample
}

type sample struct {
	labels []string
	value  float64
}

func newCounter(name, help string, labels ...string) *counter {
	return &counter{name: name, help: help, labels: labels, series: make(map[string]*sample)}
}

// add increments the series named by labelValues, which are given in the order the
// label names were declared.
func (c *counter) add(delta float64, labelValues ...string) {
	key := encode(labelValues)
	c.mu.Lock()
	s, ok := c.series[key]
	if !ok {
		s = &sample{labels: append([]string(nil), labelValues...)}
		c.series[key] = s
	}
	s.value += delta
	c.mu.Unlock()
}

func (c *counter) write(b *strings.Builder) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.series) == 0 {
		return
	}
	b.WriteString("# HELP " + c.name + " " + c.help + "\n")
	b.WriteString("# TYPE " + c.name + " counter\n")
	for _, key := range c.sortedKeys() {
		s := c.series[key]
		b.WriteString(c.name)
		writeLabels(b, zip(c.labels, s.labels))
		b.WriteString(" " + format(s.value) + "\n")
	}
}

func (c *counter) sortedKeys() []string {
	keys := make([]string, 0, len(c.series))
	for k := range c.series {
		keys = append(keys, k)
	}
	// Sorted, because a scrape that reorders its series every minute makes a diff
	// of two scrapes useless.
	sort.Strings(keys)
	return keys
}

// histogram is a Prometheus histogram with exactly one label. Two is where the
// bucket arrays start being allocated per combination of labels and nobody has
// checked what that costs.
type histogram struct {
	name   string
	help   string
	label  string
	bounds []float64
	mu     sync.Mutex
	series map[string]*bucket
}

type bucket struct {
	label string
	// counts is one entry per boundary, cumulative: how many observations landed at
	// or below that boundary. Prometheus renders _bucket with le= as-is.
	counts []uint64
	sum    float64
	n      uint64
}

func newHistogram(name, help, label string, bounds []float64) *histogram {
	return &histogram{
		name: name, help: help, label: label, bounds: bounds,
		series: make(map[string]*bucket),
	}
}

// add records one observation in seconds.
func (h *histogram) add(seconds float64, labelValue string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	b, ok := h.series[labelValue]
	if !ok {
		b = &bucket{label: labelValue, counts: make([]uint64, len(h.bounds))}
		h.series[labelValue] = b
	}
	for i, bound := range h.bounds {
		if seconds <= bound {
			b.counts[i]++
		}
	}
	b.sum += seconds
	b.n++
}

func (h *histogram) write(b *strings.Builder) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.series) == 0 {
		return
	}
	b.WriteString("# HELP " + h.name + " " + h.help + "\n")
	b.WriteString("# TYPE " + h.name + " histogram\n")
	keys := make([]string, 0, len(h.series))
	for k := range h.series {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		s := h.series[k]
		for i, bound := range h.bounds {
			h.line(b, s.label, "_bucket", "le", format(bound), s.counts[i])
		}
		// +Inf is the count, so a reader can subtract any bucket to get the tail.
		h.line(b, s.label, "_bucket", "le", "+Inf", s.n)
		h.value(b, s.label, "_sum", s.sum)
		h.value(b, s.label, "_count", float64(s.n))
	}
}

func (h *histogram) line(b *strings.Builder, labelValue, suffix, extraName, extraValue string, count uint64) {
	b.WriteString(h.name + suffix)
	b.WriteString("{")
	b.WriteString(h.label + "=" + quote(labelValue))
	b.WriteString("," + extraName + "=" + quote(extraValue))
	b.WriteString("} " + strconv.FormatUint(count, 10) + "\n")
}

func (h *histogram) value(b *strings.Builder, labelValue, suffix string, v float64) {
	b.WriteString(h.name + suffix + "{" + h.label + "=" + quote(labelValue) + "} " + format(v) + "\n")
}

// encode joins label values with a byte that cannot appear in the names, agent
// references and outcomes this package labels by.
func encode(labelValues []string) string {
	return strings.Join(labelValues, "\x1f")
}

func zip(names, values []string) [][2]string {
	out := make([][2]string, 0, len(names))
	for i, n := range names {
		v := ""
		if i < len(values) {
			v = values[i]
		}
		out = append(out, [2]string{n, v})
	}
	return out
}

func writeLabels(b *strings.Builder, labels [][2]string) {
	b.WriteString("{")
	for i, l := range labels {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(l[0] + "=" + quote(l[1]))
	}
	b.WriteString("}")
}

// quote escapes a label value the way the exposition format requires. A tool name
// with a quote in it would otherwise corrupt every line after it.
func quote(s string) string {
	if !strings.ContainsAny(s, "\\\"\n") {
		return `"` + s + `"`
	}
	var b strings.Builder
	b.WriteString(`"`)
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\n':
			b.WriteString(`\n`)
		default:
			b.WriteByte(s[i])
		}
	}
	b.WriteString(`"`)
	return b.String()
}

// format renders a value without exponent notation, which a dashboard reading a
// cost total would otherwise display as 1e-06.
func format(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64)
}

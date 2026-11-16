package skills

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// A skill is the model's map of the house, and TestEveryBundledSkillIsValid already refuses
// a bundle that names a tool this binary does not have. The endpoints are the same promise
// written in prose, and they rot the ordinary way: a route is renamed, the document still
// tells the next turn to knock on a door that was never built. So every path watch-task
// names has to appear in the server's own route table.

var (
	// A named path, with or without the verb in front of it.
	skillRoute = regexp.MustCompile(`(/api/[a-zA-Z0-9_/{}.]+|/healthz)`)
	// What the server registered, read out of its source.
	registered = regexp.MustCompile(`HandleFunc\("(?:GET|POST|PATCH|DELETE|PUT) ([^"]+)"`)
)

// canonicalRoute drops a placeholder's name and a query string: `{child}` and `{id}` are the
// same door, so a document that spells the segment differently is not describing a second
// route, and `?limit=20` is the reader's business.
func canonicalRoute(p string) string {
	if i := strings.IndexAny(p, "?#"); i >= 0 {
		p = p[:i]
	}
	p = routePlaceholder.ReplaceAllString(p, "{}")
	return strings.TrimSuffix(p, "/")
}

var routePlaceholder = regexp.MustCompile(`\{[^}]*\}`)

func TestWatchTaskNamesOnlyRealRoutes(t *testing.T) {
	cfg, _ := skillEnv(t)
	cat, err := Load(cfg)
	if err != nil {
		t.Fatal(err)
	}
	body, ok := cat.Load("watch-task")
	if !ok {
		t.Fatal("watch-task must ship in the bundle")
	}

	files, err := filepath.Glob(filepath.Join("..", "httpapi", "*.go"))
	if err != nil || len(files) == 0 {
		t.Fatalf("looking for the route table: %v", err)
	}
	have := map[string]bool{}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range registered.FindAllStringSubmatch(string(raw), -1) {
			have[canonicalRoute(m[1])] = true
		}
	}
	if len(have) < 40 {
		t.Fatalf("the route table was not read, got %d patterns", len(have))
	}

	seen := 0
	for _, m := range skillRoute.FindAllStringSubmatch(body, -1) {
		seen++
		if !have[canonicalRoute(m[1])] {
			t.Errorf("watch-task reads %s, which this server does not register", m[1])
		}
	}
	// A check that reads nothing passes as happily as one that reads everything, and the
	// skill's whole value is the routes it spells out.
	if seen < 8 {
		t.Fatalf("watch-task names only %d paths: the check read nothing", seen)
	}
}

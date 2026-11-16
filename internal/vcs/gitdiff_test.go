package vcs

import (
	"strings"
	"testing"
)

func TestUnifiedToPatch(t *testing.T) {
	const update = `diff --git a/hello.txt b/hello.txt
index 1234567..89abcde 100644
--- a/hello.txt
+++ b/hello.txt
@@ -1,3 +1,3 @@
 one
-two
+three
 four
`
	const add = `diff --git a/new.txt b/new.txt
new file mode 100644
index 0000000..45b3d3b
--- /dev/null
+++ b/new.txt
@@ -0,0 +1,2 @@
+alpha
+beta
`
	const del = `diff --git a/old.txt b/old.txt
deleted file mode 100644
index 45b3d3b..0000000
--- a/old.txt
+++ /dev/null
@@ -1,2 +0,0 @@
-alpha
-beta
`
	const twoHunks = `diff --git a/x.go b/x.go
index 1111111..2222222 100644
--- a/x.go
+++ b/x.go
@@ -1,3 +1,3 @@
 a
-b
+B
@@ -10,3 +10,3 @@
 c
-d
+D
`
	const quoted = `diff --git a/"caf\303\251.txt" b/"caf\303\251.txt"
index 1111111..2222222 100644
--- a/"caf\303\251.txt"
+++ b/"caf\303\251.txt"
@@ -1 +1 @@
-latte
+espresso
`
	const binary = `diff --git a/logo.png b/logo.png
index 1111111..2222222 100644
Binary files a/logo.png and b/logo.png differ
`
	const modeOnly = `diff --git a/s.sh b/s.sh
old mode 100644
new mode 100755
index 1111111..2222222
`
	const rename = `diff --git a/old.txt b/new.txt
similarity index 90%
rename from old.txt
rename to new.txt
index 1111111..2222222 100644
--- a/old.txt
+++ b/new.txt
@@ -1 +1 @@
-a
+b
`
	const noNewline = `diff --git a/tail.txt b/tail.txt
new file mode 100644
index 0000000..3333333
--- /dev/null
+++ b/tail.txt
@@ -0,0 +1 @@
+last
\ No newline at end of file
`
	tests := []struct {
		name      string
		diff      string
		from      string
		want      string
		wantNotes []string
		wantErr   string
	}{
		{
			name: "one hunk becomes one update section",
			diff: update,
			want: "*** Begin Patch\n*** Update File: hello.txt\n@@ -1,3 +1,3 @@\n one\n-two\n+three\n four\n*** End Patch\n",
		},
		{
			name: "a created file is an add section",
			diff: add,
			want: "*** Begin Patch\n*** Add File: new.txt\n+alpha\n+beta\n*** End Patch\n",
		},
		{
			name: "a removed file is a delete with no body",
			diff: del,
			want: "*** Begin Patch\n*** Delete File: old.txt\n*** End Patch\n",
		},
		{
			// Both @@ lines survive: the parser reads one as the end of the hunk
			// before it, so dropping them would demand a file where B is followed by
			// c three lines further down.
			name: "two hunks stay two hunks",
			diff: twoHunks,
			want: "*** Begin Patch\n*** Update File: x.go\n@@ -1,3 +1,3 @@\n a\n-b\n+B\n@@ -10,3 +10,3 @@\n c\n-d\n+D\n*** End Patch\n",
		},
		{
			name: "a quoted name is read back as the name",
			diff: quoted,
			want: "*** Begin Patch\n*** Update File: café.txt\n@@ -1 +1 @@\n-latte\n+espresso\n*** End Patch\n",
		},
		{
			// The session works in a directory of its own inside the repository, and
			// the patch is applied from there.
			name: "paths are named from the directory the patch lands in",
			diff: update,
			from: "pkg",
			want: "*** Begin Patch\n*** Update File: ../hello.txt\n@@ -1,3 +1,3 @@\n one\n-two\n+three\n four\n*** End Patch\n",
		},
		{
			name:      "a binary is reported, not silently dropped",
			diff:      binary,
			want:      "",
			wantNotes: []string{noteBinary + ": logo.png"},
		},
		{
			name:      "a permission alone is nothing to write",
			diff:      modeOnly,
			want:      "",
			wantNotes: []string{noteMode + ": s.sh"},
		},
		{
			name:      "a new file without a final newline cannot be carried exactly",
			diff:      noNewline,
			want:      "*** Begin Patch\n*** Add File: tail.txt\n+last\n\\ No newline at end of file\n*** End Patch\n",
			wantNotes: []string{noteNoNewline + ": tail.txt"},
		},
		{
			name:    "a rename is refused rather than guessed at",
			diff:    rename,
			wantErr: "rename",
		},
		{
			name: "no change is no patch",
			diff: "",
			want: "",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, notes, err := UnifiedToPatch(tc.diff, tc.from)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want one naming %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("UnifiedToPatch: %v", err)
			}
			if got != tc.want {
				t.Fatalf("patch\n%s\nwant\n%s", got, tc.want)
			}
			if len(notes) != len(tc.wantNotes) {
				t.Fatalf("notes = %q, want %q", notes, tc.wantNotes)
			}
			for i, n := range tc.wantNotes {
				if notes[i] != n {
					t.Fatalf("note %d = %q, want %q", i, notes[i], n)
				}
			}
		})
	}
}

// The empty-file rule is what keeps a session that touched nothing from coming back
// with a patch that would rewrite every file it merely opened.
func TestUnifiedToPatchEmptyNewFileIsReportedNotApplied(t *testing.T) {
	const empty = `diff --git a/nothing.txt b/nothing.txt
new file mode 100644
index 0000000..e69de29
--- /dev/null
+++ b/nothing.txt
`
	got, notes, err := UnifiedToPatch(empty, "")
	if err != nil {
		t.Fatal(err)
	}
	if got != "" {
		t.Fatalf("an empty file became a patch that writes one newline: %q", got)
	}
	if len(notes) != 1 || !strings.Contains(notes[0], noteEmptyFile) {
		t.Fatalf("notes = %q", notes)
	}
}

func TestNamed(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"b/a.txt", "a.txt"},
		{"a/a.txt", "a.txt"},
		{"/dev/null", ""},
		{"", ""},
		{`"a b.txt"`, "a b.txt"},
		{"plain.txt", "plain.txt"},
	} {
		if got := named(tc.in); got != tc.want {
			t.Errorf("named(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

package skills

import (
	"embed"
	"io/fs"
)

// builtinFS carries the skills every copher ships with: procedures that hold for any
// repository, so a fresh install has them before anybody writes a file. They are the
// lowest layer of the catalog — a skill of the same name in a directory somebody can
// write shadows the compiled-in one.
//
//go:embed all:builtin/skills
var builtinFS embed.FS

// builtinSource returns the embedded layer. A failure here would mean the directive
// and the path drifted apart at build time, so the caller drops the layer and the
// named skills simply go missing rather than panicking.
func builtinSource() (source, error) {
	sub, err := fs.Sub(builtinFS, "builtin/skills")
	if err != nil {
		return source{}, err
	}
	return source{fsys: sub, display: "builtin:skills", builtin: true}, nil
}

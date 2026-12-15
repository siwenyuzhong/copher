// Command docscheck verifies code-derived numbers embedded in docs against the
// current source. It exits non-zero on drift so CI can catch stale figures.
package main

import (
	"fmt"
	"os"

	"copher/internal/docsmetrics"
)

func main() {
	root, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	computed, err := docsmetrics.Compute(root)
	if err != nil {
		fmt.Fprintln(os.Stderr, "compute:", err)
		os.Exit(1)
	}
	docs := docsmetrics.Docs(root)
	problems := docsmetrics.Verify(root, computed, docs)
	if len(problems) > 0 {
		for _, p := range problems {
			fmt.Fprintln(os.Stderr, "docs drift:", p)
		}
		os.Exit(1)
	}
	fmt.Printf("docscheck: %d metrics verified across %d docs\n", len(computed), len(docs))
}

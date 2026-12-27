// Package conformance is the document plane's shared behaviour suite: one
// table of assertions every document.Port implementation must satisfy,
// runnable against any of them.
//
// It exists as a package rather than a test file because the suite is the
// contract. An implementation that cannot run it — a future port over object
// storage, a database, another server — has not been shown to be
// interchangeable with the ones that can, and "interchangeable" is the whole
// claim the document package makes. This mirrors testing/fstest in the
// standard library: the specification ships as something you can execute.
package conformance

import (
	"testing"

	"github.com/stretchr/testify/require"
	tsvsheet "github.com/tsvsheet/go-tsvsheet"

	"github.com/tsvsheet/tsvsheet.api/document"
)

// Seed is the document every behaviour starts from.
const Seed = "1\t2\n3\t=A1+B1\n"

// seedPath is where the seed is.
const seedPath = "a.tsvt"

// Factory builds a Port over a namespace seeded with the given documents. A
// factory returns a port with no shared state between calls, so one behaviour
// does not observe another's writes.
type Factory func(t *testing.T, files map[string]string) document.Port

// Seeded is the fixture set every behaviour starts from.
func Seeded() map[string]string { return map[string]string{seedPath: Seed} }

// Run checks each behaviour of the document plane against the ports of a factory. A
// test of a new port calls Run, and adds what only that port can do.
func Run(t *testing.T, open Factory) {
	t.Helper()
	for _, b := range append(readBehaviours(), writeBehaviours()...) {
		t.Run(b.name, func(t *testing.T) { b.check(t, open(t, b.files)) })
	}
}

// behaviour is one row of the table: what the namespace holds, and what a port over
// it must do.
type behaviour struct {
	files map[string]string
	check func(*testing.T, document.Port)
	name  string
}

// source is the text of a document or of a batch.
type source string

// revisionOf content-addresses source through the engine.
func revisionOf(t *testing.T, src source) tsvsheet.RevisionHex {
	t.Helper()
	doc, err := tsvsheet.ParseDocument([]byte(src))
	require.NoError(t, err)
	return tsvsheet.Revision(doc)
}

// editsOf parses one batch.
func editsOf(t *testing.T, src source) tsvsheet.Edits {
	t.Helper()
	batch, err := tsvsheet.ParseEdits([]byte(src))
	require.NoError(t, err)
	return batch
}

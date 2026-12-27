// The read half of the conformance table: reading a document, and applying a batch to
// what was read.
package conformance

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	tsvsheet "github.com/tsvsheet/go-tsvsheet"

	"github.com/tsvsheet/tsvsheet.api/document"
)

// readBehaviours is the read half of the table.
func readBehaviours() []behaviour {
	return []behaviour{
		{name: "get", files: Seeded(), check: getServesCanonicalSourceAndRevision},
		{name: "canonicalize", files: map[string]string{seedPath: "1\t2"}, check: getCanonicalizes},
		{name: "missing", files: Seeded(), check: getMissing},
		{name: "apply", files: Seeded(), check: applyAdvancesTheDocument},
		{name: "apply-stale", files: Seeded(), check: applyStaleRevisionRefuses},
		{name: "apply-base-conflict", files: Seeded(), check: applyConflictingInBandBaseRefuses},
		{name: "apply-refused-op", files: Seeded(), check: applyRefusedOp},
		{name: "apply-missing", files: Seeded(), check: applyMissingDocument},
		{name: "cancelled", files: Seeded(), check: cancelledContextIsHonoured},
		{name: "refused-paths", files: Seeded(), check: refusedPathsAreMissing},
		{name: "not-a-sheet", files: mixed(), check: onlySheetsAreServed},
		{name: "names", files: Seeded(), check: eachNameIsItsOwnDocument},
	}
}

func getServesCanonicalSourceAndRevision(t *testing.T, port document.Port) {
	t.Helper()
	snap, err := port.Get(context.Background(), seedPath)
	require.NoError(t, err)
	assert.Equal(t, Seed, string(snap.Text))
	assert.Equal(t, revisionOf(t, Seed), snap.Rev)
}

// getCanonicalizes: a stored document missing its trailing newline is served canonical, and
// the revision addresses the canonical bytes rather than the raw file.
func getCanonicalizes(t *testing.T, port document.Port) {
	t.Helper()
	snap, err := port.Get(context.Background(), seedPath)
	require.NoError(t, err)
	assert.Equal(t, "1\t2\n", string(snap.Text))
	assert.Equal(t, revisionOf(t, "1\t2\n"), snap.Rev)
}

func getMissing(t *testing.T, port document.Port) {
	t.Helper()
	_, err := port.Get(context.Background(), "absent.tsvt")
	require.Error(t, err)
	assert.ErrorIs(t, err, document.ErrMissing)
}

func applyAdvancesTheDocument(t *testing.T, port document.Port) {
	t.Helper()
	applied, err := port.Apply(
		context.Background(),
		seedPath,
		editsOf(t, "setCell\tB1\t9\n"),
		revisionOf(t, Seed),
	)
	require.NoError(t, err)
	assert.Equal(t, revisionOf(t, Seed), applied.Old.Rev)
	assert.Equal(t, revisionOf(t, "1\t9\n3\t=A1+B1\n"), applied.New.Rev)
	snap, err := port.Get(context.Background(), seedPath)
	require.NoError(t, err)
	assert.Equal(t, "1\t9\n3\t=A1+B1\n", string(snap.Text))
}

func applyStaleRevisionRefuses(t *testing.T, port document.Port) {
	t.Helper()
	_, err := port.Apply(context.Background(), seedPath, editsOf(t, "setCell\tB1\t9\n"), revisionOf(t, "other\n"))
	require.Error(t, err)
	assert.ErrorIs(t, err, document.ErrPrecondition)
	snap, getErr := port.Get(context.Background(), seedPath)
	require.NoError(t, getErr)
	assert.Equal(t, Seed, string(snap.Text), "a refused batch leaves the document untouched")
}

func applyConflictingInBandBaseRefuses(t *testing.T, port document.Port) {
	t.Helper()
	batch := editsOf(t, source("#.base\t"+string(revisionOf(t, "other\n"))+"\nsetCell\tB1\t9\n"))
	_, err := port.Apply(context.Background(), seedPath, batch, revisionOf(t, Seed))
	require.Error(t, err)
	assert.ErrorIs(t, err, tsvsheet.ErrEditsBase)
}

func applyRefusedOp(t *testing.T, port document.Port) {
	t.Helper()
	// A comment-marker cell would delete its row on the next read, so the
	// engine refuses it — through either adapter, as the same sentinel.
	batch := editsOf(t, "setCell\tA1\t#.note\n")
	_, err := port.Apply(context.Background(), seedPath, batch, revisionOf(t, Seed))
	require.Error(t, err)
	assert.ErrorIs(t, err, tsvsheet.ErrEditsApply)
}

func applyMissingDocument(t *testing.T, port document.Port) {
	t.Helper()
	_, err := port.Apply(context.Background(), "absent.tsvt", editsOf(t, "setCell\tA1\t1\n"), revisionOf(t, Seed))
	require.Error(t, err)
	assert.ErrorIs(t, err, document.ErrMissing)
}

// cancelledContextIsHonoured: a port may read on after its context ends, or report
// that the document is unavailable. A wrong document is the fault.
func cancelledContextIsHonoured(t *testing.T, port document.Port) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	snap, err := port.Get(ctx, seedPath)
	if err != nil {
		assert.ErrorIs(t, err, document.ErrUnavailable)
		return
	}
	assert.Equal(t, Seed, string(snap.Text))
}

// refusedPaths are names that no port serves. A port that cleans such a name serves
// another document than the one that the caller named.
func refusedPaths() []document.DocPath {
	return []document.DocPath{"../escape.tsvt", "./a.tsvt", "/a.tsvt", "x/../a.tsvt", "a!b.tsvt", "..", ".", ""}
}

// refusedPathsAreMissing: a refused path reads as missing, and the specific cause
// travels with the refusal.
func refusedPathsAreMissing(t *testing.T, port document.Port) {
	t.Helper()
	for _, refused := range refusedPaths() {
		_, err := port.Get(context.Background(), refused)
		require.ErrorIs(t, err, document.ErrMissing, refused)
		assert.ErrorIs(t, err, document.ErrPath, refused)
	}
}

// mixed is a namespace that holds more than sheets.
func mixed() map[string]string {
	return map[string]string{seedPath: Seed, ".env": "SECRET=hunter2\n", "notes.txt": "hello\n"}
}

// onlySheetsAreServed checks the extension rule: a port is pointed at a directory, and
// without the rule every file under it would be readable and writable through the same
// requests. An operator who points one at a project would serve its dotfiles.
func onlySheetsAreServed(t *testing.T, port document.Port) {
	t.Helper()
	for _, refused := range []document.DocPath{".env", "notes.txt", "a.tsv", "a.TSVT", ".tsvt", "a.tsvt.bak"} {
		_, err := port.Get(context.Background(), refused)
		require.ErrorIs(t, err, document.ErrMissing, refused)
		_, _, err = port.Put(context.Background(), refused, []byte("PWNED\n"), document.ExpectAbsent())
		require.ErrorIs(t, err, document.ErrMissing, refused)
	}
}

// eachNameIsItsOwnDocument: a character that has a meaning in a URL is only a
// character of the name.
func eachNameIsItsOwnDocument(t *testing.T, port document.Port) {
	t.Helper()
	names := []document.DocPath{
		"a b.tsvt",
		"100%.tsvt",
		"a%20b.tsvt",
		"a?b.tsvt",
		"a#b.tsvt",
		"a+b.tsvt",
		"é.tsvt",
		"sub/a;b.tsvt",
	}
	for _, name := range names {
		_, created, err := port.Put(context.Background(), name, []byte(name), document.ExpectAbsent())
		require.NoError(t, err, name)
		assert.True(t, bool(created), name)
	}
	for _, name := range names {
		snap, err := port.Get(context.Background(), name)
		require.NoError(t, err, name)
		assert.Equal(t, string(name)+"\n", string(snap.Text))
	}
}

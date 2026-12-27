// The write half of the conformance table: creating, replacing, deleting, and
// the preconditions each requires. Split from the read half only for size —
// both run against every Factory.
package conformance

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tsvsheet/tsvsheet.api/document"
)

// writeBehaviours is the write half of the table.
func writeBehaviours() []behaviour {
	return []behaviour{
		{name: "put-create", files: Seeded(), check: putCreates},
		{name: "put-exists", files: Seeded(), check: putCreateOverExistingRefuses},
		{name: "put-replace", files: Seeded(), check: putReplaces},
		{name: "put-stale", files: Seeded(), check: putStaleRevisionRefuses},
		{name: "put-syntax", files: Seeded(), check: putUnparsableBodyRefuses},
		{name: "delete", files: Seeded(), check: deleteRemoves},
		{name: "delete-stale", files: Seeded(), check: deleteStaleRevisionRefuses},
		{name: "delete-missing", files: Seeded(), check: deleteMissingRefuses},
		{name: "no-mutate", files: Seeded(), check: refusedPathsCannotBeAppliedToOrDeleted},
		{name: "zero-expect", files: Seeded(), check: zeroPreconditionIsRefused},
		{name: "nil-body", files: Seeded(), check: nilBodyIsAnEmptyDocument},
		{name: "no-write", files: Seeded(), check: refusedPathsCannotBeWritten},
		{name: "simultaneous", files: Seeded(), check: oneOfTheSimultaneousWritersWins},
	}
}

func putCreates(t *testing.T, port document.Port) {
	t.Helper()
	snap, created, err := port.Put(context.Background(), "new.tsvt", []byte("7\t8"), document.ExpectAbsent())
	require.NoError(t, err)
	assert.True(t, bool(created))
	assert.Equal(t, revisionOf(t, "7\t8\n"), snap.Rev, "the stored form is canonical")
	assert.Equal(t, "7\t8\n", string(snap.Text))
}

func putCreateOverExistingRefuses(t *testing.T, port document.Port) {
	t.Helper()
	_, _, err := port.Put(context.Background(), seedPath, []byte("9\n"), document.ExpectAbsent())
	require.Error(t, err)
	assert.ErrorIs(t, err, document.ErrExists)
}

func putReplaces(t *testing.T, port document.Port) {
	t.Helper()
	snap, created, err := port.Put(
		context.Background(), seedPath, []byte("9\n"), document.ExpectRev(revisionOf(t, Seed)),
	)
	require.NoError(t, err)
	assert.False(t, bool(created))
	assert.Equal(t, revisionOf(t, "9\n"), snap.Rev)
}

func putStaleRevisionRefuses(t *testing.T, port document.Port) {
	t.Helper()
	_, _, err := port.Put(
		context.Background(), seedPath, []byte("9\n"), document.ExpectRev(revisionOf(t, "other\n")),
	)
	require.Error(t, err)
	assert.ErrorIs(t, err, document.ErrPrecondition)
}

func putUnparsableBodyRefuses(t *testing.T, port document.Port) {
	t.Helper()
	_, _, err := port.Put(context.Background(), "bad.tsvt", []byte("=(\n"), document.ExpectAbsent())
	require.Error(t, err)
	assert.ErrorIs(t, err, document.ErrSyntax)
}

func deleteRemoves(t *testing.T, port document.Port) {
	t.Helper()
	require.NoError(t, port.Delete(context.Background(), seedPath, revisionOf(t, Seed)))
	_, err := port.Get(context.Background(), seedPath)
	assert.ErrorIs(t, err, document.ErrMissing)
}

func deleteStaleRevisionRefuses(t *testing.T, port document.Port) {
	t.Helper()
	err := port.Delete(context.Background(), seedPath, revisionOf(t, "other\n"))
	require.Error(t, err)
	assert.ErrorIs(t, err, document.ErrPrecondition)
	_, getErr := port.Get(context.Background(), seedPath)
	assert.NoError(t, getErr, "a refused delete leaves the document in place")
}

func deleteMissingRefuses(t *testing.T, port document.Port) {
	t.Helper()
	err := port.Delete(context.Background(), "absent.tsvt", revisionOf(t, Seed))
	require.Error(t, err)
	assert.ErrorIs(t, err, document.ErrMissing)
}

func refusedPathsCannotBeAppliedToOrDeleted(t *testing.T, port document.Port) {
	t.Helper()
	_, err := port.Apply(context.Background(), "./a.tsvt", editsOf(t, "setCell\tA1\tx\n"), revisionOf(t, Seed))
	assert.ErrorIs(t, err, document.ErrMissing)
	assert.ErrorIs(t, port.Delete(context.Background(), "./a.tsvt", revisionOf(t, Seed)), document.ErrMissing)
	snap, getErr := port.Get(context.Background(), seedPath)
	require.NoError(t, getErr)
	assert.Equal(t, Seed, string(snap.Text))
}

// zeroPreconditionIsRefused checks that a write with no stated
// expectation is refused rather than performed: an unconditioned write is
// the silent overwrite the plane exists to prevent.
func zeroPreconditionIsRefused(t *testing.T, port document.Port) {
	t.Helper()
	_, _, err := port.Put(context.Background(), seedPath, []byte("9\n"), document.Expect{})
	require.Error(t, err)
	assert.ErrorIs(t, err, document.ErrPrecondition)
	snap, getErr := port.Get(context.Background(), seedPath)
	require.NoError(t, getErr)
	assert.Equal(t, Seed, string(snap.Text))
}

// nilBodyIsAnEmptyDocument checks that the natural spelling of an
// empty document behaves the same through both adapters.
func nilBodyIsAnEmptyDocument(t *testing.T, port document.Port) {
	t.Helper()
	snap, created, err := port.Put(context.Background(), "empty.tsvt", nil, document.ExpectAbsent())
	require.NoError(t, err)
	assert.True(t, bool(created))
	assert.Empty(t, string(snap.Text))
}

// refusedPathsCannotBeWritten: a create-only write to an aliased path leaves the
// document behind the alias as it is.
func refusedPathsCannotBeWritten(t *testing.T, port document.Port) {
	t.Helper()
	for _, refused := range refusedPaths() {
		_, _, err := port.Put(context.Background(), refused, []byte("HIJACKED\n"), document.ExpectAbsent())
		require.ErrorIs(t, err, document.ErrMissing, refused)
	}
	snap, err := port.Get(context.Background(), seedPath)
	require.NoError(t, err)
	assert.Equal(t, Seed, string(snap.Text), "the aliased document is untouched")
}

// oneOfTheSimultaneousWritersWins: of the writers that read one revision, one gets its
// change in, and each other one gets a refusal.
func oneOfTheSimultaneousWritersWins(t *testing.T, port document.Port) {
	t.Helper()
	const writers = 8
	batch, expect := editsOf(t, "duplicateRow\t1\n"), revisionOf(t, Seed)
	results := make(chan error, writers)
	for range writers {
		go func() {
			_, err := port.Apply(context.Background(), seedPath, batch, expect)
			results <- err
		}()
	}
	won := 0
	for range writers {
		if err := <-results; err != nil {
			require.ErrorIs(t, err, document.ErrPrecondition)
			continue
		}
		won++
	}
	assert.Equal(t, 1, won)
}

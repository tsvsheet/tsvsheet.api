// White-box failure-path tests: a tree that fails one operation stands in for a
// filesystem that does.
package store

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	tsvsheet "github.com/tsvsheet/go-tsvsheet"

	"github.com/tsvsheet/tsvsheet.api/document"
)

// seeded returns a store whose root holds a.tsvt with "1\n".
func seeded(t *testing.T) (*Store, string) {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.tsvt"), []byte("1\n"), 0o600))
	st, err := Open(RootDir(dir), tsvsheet.DefaultLimits())
	require.NoError(t, err)
	return st, dir
}

// oldRev is the revision of the document that seeded makes.
func oldRev(t *testing.T) tsvsheet.RevisionHex {
	t.Helper()
	doc, err := tsvsheet.ParseDocument([]byte("1\n"))
	require.NoError(t, err)
	return tsvsheet.Revision(doc)
}

// edit is a batch that changes that document.
func edit(t *testing.T) tsvsheet.Edits {
	t.Helper()
	batch, err := tsvsheet.ParseEdits([]byte("setCell\tA1\t2\n"))
	require.NoError(t, err)
	return batch
}

func TestWriteFailureLeavesDocumentIntact(t *testing.T) {
	st, dir := seeded(t)
	st.root = faultyTree{tree: st.root, openFile: errors.New("disk full")}
	_, err := st.Apply(t.Context(), "a.tsvt", edit(t), oldRev(t))
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrWrite)
	saved, readErr := os.ReadFile(filepath.Join(dir, "a.tsvt"))
	require.NoError(t, readErr)
	assert.Equal(t, "1\n", string(saved))
}

func TestRenameFailureRemovesStagingAndLeavesDocument(t *testing.T) {
	st, dir := seeded(t)
	st.root = faultyTree{tree: st.root, rename: errors.New("cross-device")}
	_, _, err := st.Put(t.Context(), "a.tsvt", []byte("2\n"), document.ExpectRev(oldRev(t)))
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrWrite)
	saved, readErr := os.ReadFile(filepath.Join(dir, "a.tsvt"))
	require.NoError(t, readErr)
	assert.Equal(t, "1\n", string(saved))
	entries, readDirErr := os.ReadDir(dir)
	require.NoError(t, readDirErr)
	assert.Len(t, entries, 1, "no staging file survives a failed rename")
}

func TestRemoveFailureSurfacesAsWriteError(t *testing.T) {
	st, _ := seeded(t)
	st.root = faultyTree{tree: st.root, remove: errors.New("busy")}
	err := st.Delete(t.Context(), "a.tsvt", oldRev(t))
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrWrite)
}

func TestPathThroughAFileIsMissingBothWays(t *testing.T) {
	// "sub" is a file, so nothing resolves at sub/x.tsvt: the read is a missing
	// document, and so is the write — a client-named path that cannot exist is
	// not a server fault.
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "sub"), []byte("a file"), 0o600))
	st, err := Open(RootDir(dir), tsvsheet.DefaultLimits())
	require.NoError(t, err)
	_, getErr := st.Get(t.Context(), "sub/x.tsvt")
	require.Error(t, getErr)
	assert.ErrorIs(t, getErr, document.ErrMissing)
	_, _, putErr := st.Put(t.Context(), "sub/x.tsvt", []byte("1\n"), document.ExpectAbsent())
	require.Error(t, putErr)
	assert.ErrorIs(t, putErr, document.ErrMissing)
}

// TestEscapingSymlinkIsMissingNotAServerFault pins that a client-named path
// os.Root refuses reads as "not found": the content is withheld either way,
// but a 500 would blame the server and disclose that the escaping name exists.
func TestEscapingSymlinkIsMissingNotAServerFault(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "secret.tsvt")
	require.NoError(t, os.WriteFile(outside, []byte("secret\n"), 0o600))
	dir := t.TempDir()
	require.NoError(t, os.Symlink(outside, filepath.Join(dir, "link.tsvt")))
	st, err := Open(RootDir(dir), tsvsheet.DefaultLimits())
	require.NoError(t, err)
	_, getErr := st.Get(t.Context(), "link.tsvt")
	require.Error(t, getErr)
	assert.ErrorIs(t, getErr, document.ErrMissing)
	assert.NotContains(t, errText(getErr), "secret")
}

func TestInvalidNameIsMissing(t *testing.T) {
	st, _ := seeded(t)
	_, err := st.Get(t.Context(), DocPath("a.tsvt\x00.png"))
	require.Error(t, err)
	assert.ErrorIs(t, err, document.ErrMissing)
}

func TestErrTextOfNilIsEmpty(t *testing.T) { assert.Empty(t, errText(nil)) }

func TestMkdirFailureSurfacesAsWriteError(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(RootDir(dir), tsvsheet.DefaultLimits())
	require.NoError(t, err)
	st.root = faultyTree{tree: st.root, mkdir: errors.New("read-only fs")}
	_, _, putErr := st.Put(t.Context(), "sub/x.tsvt", []byte("1\n"), document.ExpectAbsent())
	require.Error(t, putErr)
	assert.ErrorIs(t, putErr, ErrWrite)
}

func TestReadFailureSurfacesAsReadError(t *testing.T) {
	st, _ := seeded(t)
	st.root = faultyTree{tree: st.root, read: errors.New("bad sector")}
	_, getErr := st.Get(t.Context(), "a.tsvt")
	require.ErrorIs(t, getErr, ErrRead)
}

// TestDirectoryIsNotADocument: a directory with the name of a document reads as
// missing, and a write neither replaces it nor blames the server.
func TestDirectoryIsNotADocument(t *testing.T) {
	st, dir := seeded(t)
	require.NoError(t, os.Mkdir(filepath.Join(dir, "d.tsvt"), 0o700))
	_, getErr := st.Get(t.Context(), "d.tsvt")
	require.ErrorIs(t, getErr, document.ErrMissing)
	_, _, putErr := st.Put(t.Context(), "d.tsvt", []byte("1\n"), document.ExpectAbsent())
	require.ErrorIs(t, putErr, document.ErrMissing)
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Len(t, entries, 2, "no staged file is left")
}

// TestPipeIsNotADocument: a read of a pipe would wait for a writer, and a rename would
// replace the pipe.
func TestPipeIsNotADocument(t *testing.T) {
	st, dir := seeded(t)
	st.root = pipeTree{tree: st.root}
	_, getErr := st.Get(t.Context(), "a.tsvt")
	require.ErrorIs(t, getErr, document.ErrMissing)
	_, _, putErr := st.Put(t.Context(), "a.tsvt", []byte("2\n"), document.ExpectAbsent())
	require.ErrorIs(t, putErr, document.ErrMissing)
	saved, err := os.ReadFile(filepath.Join(dir, "a.tsvt"))
	require.NoError(t, err)
	assert.Equal(t, "1\n", string(saved), "nothing replaced it")
}

// pipeTree reports each file as a pipe.
type pipeTree struct{ tree }

func (pipeTree) Stat(string) (os.FileInfo, error) {
	return fstest.MapFS{"p": {Mode: os.ModeNamedPipe}}.Stat("p")
}

// TestNamesTheFilesystemRefusesAreMissing covers a write as well as a read: neither
// is a fault of the server.
func TestNamesTheFilesystemRefusesAreMissing(t *testing.T) {
	st, dir := seeded(t)
	for _, name := range []DocPath{DocPath(strings.Repeat("n", 300) + ".tsvt"), "a\x00b.tsvt"} {
		_, getErr := st.Get(t.Context(), name)
		require.ErrorIs(t, getErr, document.ErrMissing)
		_, _, putErr := st.Put(t.Context(), name, []byte("1\n"), document.ExpectAbsent())
		require.ErrorIs(t, putErr, document.ErrMissing)
	}
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Len(t, entries, 1, "no staged file is left")
}

// TestWriteKeepsThePermissions: an edit changes the text of a file and nothing else.
func TestWriteKeepsThePermissions(t *testing.T) {
	st, dir := seeded(t)
	file := filepath.Join(dir, "a.tsvt")
	require.NoError(t, os.Chmod(file, 0o664))
	_, err := st.Apply(t.Context(), "a.tsvt", edit(t), oldRev(t))
	require.NoError(t, err)
	info, err := os.Stat(file)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o664), info.Mode().Perm())

	_, _, err = st.Put(t.Context(), "new.tsvt", []byte("1\n"), document.ExpectAbsent())
	require.NoError(t, err)
	info, err = os.Stat(filepath.Join(dir, "new.tsvt"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm(), "a new document is private")
}

// TestWriteFollowsALink: the target of a link changes, and the link stays a link.
func TestWriteFollowsALink(t *testing.T) {
	st, dir := seeded(t)
	require.NoError(t, os.Mkdir(filepath.Join(dir, "sub"), 0o700))
	require.NoError(t, os.Symlink("sub/mid.tsvt", filepath.Join(dir, "link.tsvt")))
	require.NoError(t, os.Symlink("../a.tsvt", filepath.Join(dir, "sub", "mid.tsvt")))
	_, err := st.Apply(t.Context(), "link.tsvt", edit(t), oldRev(t))
	require.NoError(t, err)
	saved, err := os.ReadFile(filepath.Join(dir, "a.tsvt"))
	require.NoError(t, err)
	assert.Equal(t, "2\n", string(saved))
	for _, link := range []string{"link.tsvt", "sub/mid.tsvt"} {
		info, statErr := os.Lstat(filepath.Join(dir, link))
		require.NoError(t, statErr)
		assert.Equal(t, os.ModeSymlink, info.Mode().Type(), link)
	}
}

// TestWriteRefusesALinkThatLeavesTheRoot: a link with no target yet must not create
// a file outside of the root, or a copy of its path inside.
func TestWriteRefusesALinkThatLeavesTheRoot(t *testing.T) {
	outside := t.TempDir()
	st, dir := seeded(t)
	require.NoError(t, os.Symlink(filepath.Join(outside, "x.tsvt"), filepath.Join(dir, "absolute.tsvt")))
	require.NoError(t, os.Symlink("../up.tsvt", filepath.Join(dir, "relative.tsvt")))
	require.NoError(t, os.Symlink("loop.tsvt", filepath.Join(dir, "loop.tsvt")))
	for _, name := range []DocPath{"absolute.tsvt", "relative.tsvt", "loop.tsvt"} {
		_, _, err := st.Put(t.Context(), name, []byte("1\n"), document.ExpectAbsent())
		require.Error(t, err, name)
		assert.NoFileExists(t, filepath.Join(dir, "..", "up.tsvt"))
	}
	left, err := os.ReadDir(outside)
	require.NoError(t, err)
	assert.Empty(t, left)
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Len(t, entries, 4, "the document and the three links")
}

// TestStagedFileIsBesideItsDocument: a rename works only in one filesystem, and a
// directory below the root can be another one.
func TestStagedFileIsBesideItsDocument(t *testing.T) {
	st, _ := seeded(t)
	var from string
	st.root = renameLog{tree: st.root, from: &from}
	_, _, err := st.Put(t.Context(), "sub/x.tsvt", []byte("1\n"), document.ExpectAbsent())
	require.NoError(t, err)
	assert.Equal(t, "sub", filepath.Dir(from))
}

// renameLog keeps the first name of the last rename.
type renameLog struct {
	tree
	from *string
}

func (r renameLog) Rename(from, to string) error {
	*r.from = from
	return r.tree.Rename(from, to)
}

// TestTornWriteLeavesTheDocument: a write that fails after the open leaves the
// document, and no staged file.
func TestTornWriteLeavesTheDocument(t *testing.T) {
	st, dir := seeded(t)
	st.root = faultyTree{tree: st.root, isReadOnly: true}
	_, err := st.Apply(t.Context(), "a.tsvt", edit(t), oldRev(t))
	require.ErrorIs(t, err, ErrWrite)
	saved, err := os.ReadFile(filepath.Join(dir, "a.tsvt"))
	require.NoError(t, err)
	assert.Equal(t, "1\n", string(saved))
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Len(t, entries, 1, "no staged file is left")
}

// faultyTree is a tree in which each operation with an error fails with that error.
type faultyTree struct {
	tree
	openFile   error
	read       error
	rename     error
	remove     error
	mkdir      error
	isReadOnly bool
}

func (f faultyTree) OpenFile(name string, flag int, perm os.FileMode) (*os.File, error) {
	if f.openFile != nil {
		return nil, f.openFile
	}
	file, err := f.tree.OpenFile(name, flag, perm)
	if err != nil || !f.isReadOnly {
		return file, err
	}
	return f.Open(name)
}

func (f faultyTree) ReadFile(name string) ([]byte, error) {
	if f.read != nil {
		return nil, f.read
	}
	return f.tree.ReadFile(name)
}

func (f faultyTree) Rename(from, to string) error {
	if f.rename != nil {
		return f.rename
	}
	return f.tree.Rename(from, to)
}

func (f faultyTree) Remove(name string) error {
	if f.remove != nil {
		return f.remove
	}
	return f.tree.Remove(name)
}

func (f faultyTree) MkdirAll(name string, perm os.FileMode) error {
	if f.mkdir != nil {
		return f.mkdir
	}
	return f.tree.MkdirAll(name, perm)
}

// TestPutOverUnparsableExistingIsErrParseNotTheRequests names ErrParse's
// contract: it is always about the STORED bytes — corruption or an out-of-band
// edit, never something a request did. The request body here is valid, so the
// refusal must be ErrParse about the file and never document.ErrSyntax about
// the body.
func TestPutOverUnparsableExistingIsErrParseNotTheRequests(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "bad.tsvt"), []byte("=(\n"), 0o600))
	st, err := Open(RootDir(dir), tsvsheet.DefaultLimits())
	require.NoError(t, err)
	_, _, putErr := st.Put(t.Context(), "bad.tsvt", []byte("1\n"), document.ExpectAbsent())
	require.Error(t, putErr)
	assert.ErrorIs(t, putErr, ErrParse)
	assert.NotErrorIs(t, putErr, document.ErrSyntax, "a valid request body is never what ErrParse names")
}

// TestRefusedNamesCarryTheirSyscallCause pins the two OS refusals this file
// classifies as "not found": an escape and a name the kernel rejects. Both are
// asserted through the syscall errors themselves, since neither is expressible
// as a sentinel this package declares.
func TestRefusedNamesCarryTheirSyscallCause(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "sub"), []byte("a file"), 0o600))
	st, err := Open(RootDir(dir), tsvsheet.DefaultLimits())
	require.NoError(t, err)

	_, notDir := st.Get(t.Context(), "sub/x.tsvt")
	require.Error(t, notDir)
	assert.ErrorIs(t, notDir, syscall.ENOTDIR, "a path through a file is ENOTDIR underneath")
	assert.ErrorIs(t, notDir, document.ErrMissing, "and reads as missing to a caller")

	_, invalid := st.Get(t.Context(), DocPath("a\x00b.tsvt"))
	require.Error(t, invalid)
	assert.ErrorIs(t, invalid, syscall.EINVAL, "a NUL in a name is EINVAL underneath")
	assert.ErrorIs(t, invalid, document.ErrMissing)
}

// TestParseStored_MapsBothRefusals pins the stored-parse mapping directly —
// the TOCTOU half of the budget contract (a file that grew between the
// pre-flight and the read still refuses as the sentinel) and the corrupt
// half (a scan-refused document is ErrParse naming the path).
func TestParseStored_MapsBothRefusals(t *testing.T) {
	t.Parallel()

	tight := tsvsheet.DefaultLimits()
	tight.ResidentCells = 1
	_, err := parseStored([]byte("1\t2\n3\t4\n"), tight, "grew.tsvt")
	require.ErrorIs(t, err, tsvsheet.ErrDocTooLarge, "grown-past-the-vet bytes refuse as the sentinel")

	long := append(bytes.Repeat([]byte{'a'}, (1<<20)+2), '\n')
	_, err = parseStored(long, tsvsheet.DefaultLimits(), "corrupt.tsvt")
	require.ErrorIs(t, err, ErrParse)
	assert.Contains(t, err.Error(), "corrupt.tsvt")

	doc, err := parseStored([]byte("ok\n"), tsvsheet.DefaultLimits(), "ok.tsvt")
	require.NoError(t, err)
	assert.Equal(t, []byte("ok\n"), doc.Text())
}

// TestStore_ScanRefusedFileFallsToTheReadPath pins vetFile's fall-through: a
// stored file the census scanner itself refuses (a line past the ceiling) is
// not the pre-flight's to report — the read path answers ErrParse, its
// single voice for corrupt stores.
func TestStore_ScanRefusedFileFallsToTheReadPath(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	long := append(bytes.Repeat([]byte{'a'}, (1<<20)+2), '\n')
	require.NoError(t, os.WriteFile(filepath.Join(dir, "longline.tsvt"), long, 0o600))
	st, err := Open(RootDir(dir), tsvsheet.DefaultLimits())
	require.NoError(t, err)
	_, err = st.Get(context.Background(), "longline.tsvt")
	require.ErrorIs(t, err, ErrParse)
}

// openLog keeps each file that it opens for reading.
type openLog struct {
	tree
	opened *[]*os.File
}

func (l openLog) Open(name string) (*os.File, error) {
	file, err := l.tree.Open(name)
	*l.opened = append(*l.opened, file)
	return file, err
}

// TestAReadClosesWhatItOpens: a server that kept one file for each read would run out.
func TestAReadClosesWhatItOpens(t *testing.T) {
	st, _ := seeded(t)
	var opened []*os.File
	st.root = openLog{tree: st.root, opened: &opened}
	_, err := st.Get(t.Context(), "a.tsvt")
	require.NoError(t, err)
	require.NotEmpty(t, opened)
	for _, file := range opened {
		assert.ErrorIs(t, file.Close(), os.ErrClosed)
	}
}

// TestADocumentOfExactlyTheBudgetIsServed: the budget is the largest document that is
// served, and not the smallest that is refused.
func TestADocumentOfExactlyTheBudgetIsServed(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "two.tsvt"), []byte("1\t2\n"), 0o600))
	limits := tsvsheet.DefaultLimits()
	limits.ResidentCells = 2
	st, err := Open(RootDir(dir), limits)
	require.NoError(t, err)
	_, err = st.Get(t.Context(), "two.tsvt")
	assert.NoError(t, err)
}

// TestANewDirectoryIsForItsOwnerOnly: the documents in it are, and a name says a lot.
func TestANewDirectoryIsForItsOwnerOnly(t *testing.T) {
	st, dir := seeded(t)
	_, _, err := st.Put(t.Context(), "sub/b.tsvt", []byte("1\n"), document.ExpectAbsent())
	require.NoError(t, err)
	info, err := os.Stat(filepath.Join(dir, "sub"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), info.Mode().Perm())
}

// The filesystem mechanics behind the embedded port: reading and parsing a
// stored document, checking a write's precondition, and landing bytes
// atomically inside the confined root.
package store

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"

	tsvsheet "github.com/tsvsheet/go-tsvsheet"

	"github.com/tsvsheet/tsvsheet.api/document"
)

// load reads and parses the document at p under the held lock.
func (s *Store) load(p DocPath) (tsvsheet.Document, Snapshot, error) {
	if err := document.Validate(p); err != nil {
		return tsvsheet.Document{}, Snapshot{}, err
	}
	raw, err := s.read(p)
	if err != nil {
		return tsvsheet.Document{}, Snapshot{}, err
	}
	doc, err := parseStored(raw, s.limits, p)
	if err != nil {
		return tsvsheet.Document{}, Snapshot{}, err
	}
	return doc, snapshotOf(doc), nil
}

// read returns the bytes of the document at p, which must be in the budget.
func (s *Store) read(p DocPath) ([]byte, error) {
	if mode, ok := s.modeOf(p); ok && !mode.IsRegular() {
		// A directory or a pipe with the name of a document is not a document.
		return nil, document.ErrMissing.With(nil, "path", string(p))
	}
	if err := s.vetFile(p); err != nil {
		return nil, err
	}
	raw, err := s.root.ReadFile(string(p))
	if errors.Is(err, fs.ErrNotExist) || isRefusedPath(err) {
		// A path os.Root refuses — an escaping symlink, a name the OS will not
		// open — is a client-named path that resolves to nothing servable, so
		// it is "not found", not a server fault. Reporting it as 500 would both
		// blame the server and disclose that the escaping name exists.
		return nil, document.ErrMissing.With(err, "path", string(p))
	}
	if err != nil {
		return nil, ErrRead.With(err, "path", string(p))
	}
	return raw, nil
}

// modeOf returns the mode of the file at p, if there is one.
func (s *Store) modeOf(p DocPath) (fs.FileMode, bool) {
	info, err := s.root.Stat(string(p))
	if err != nil {
		return 0, false
	}
	return info.Mode(), true
}

// parseStored maps the bounded parse's outcomes for a stored document: an
// over-budget refusal passes through as the sentinel the API maps to its own
// documented status (the pre-flight vets the file first, but the bytes just
// read are what parse — a file that grew in between still refuses here);
// any other failure is a corrupt store, ErrParse naming the path.
func parseStored(raw []byte, limits tsvsheet.Limits, p DocPath) (tsvsheet.Document, error) {
	doc, err := tsvsheet.ParseDocumentWith(raw, limits)
	if errors.Is(err, tsvsheet.ErrDocTooLarge) {
		return tsvsheet.Document{}, err
	}
	if err != nil {
		return tsvsheet.Document{}, ErrParse.With(err, "path", string(p))
	}
	return doc, nil
}

// vetFile census-vets the stored file through ReadAt BEFORE buffering it
// (spec 018): an over-budget document refuses in O(index) memory instead of
// holding a whole-file transient just to say no —
// TestStore_RefusesOverBudgetDocuments discriminates this by the
// path-naming refusal only the pre-flight builds. Stat/open failures fall
// through to the read path so its own error mapping (missing, refused,
// unreadable) stays the single voice.
func (s *Store) vetFile(p DocPath) error {
	f, err := s.root.Open(string(p))
	if err != nil {
		return nil // the read path reports open failures with its own mapping
	}
	defer func() { _ = f.Close() }()
	var size int64
	if info, statErr := f.Stat(); statErr == nil {
		size = info.Size() // a failed stat leaves size 0: a trivially in-budget census, deferring to the read path
	}
	census, err := tsvsheet.Census(tsvsheet.ByteSource{ReadAt: f, Size: size})
	if err != nil {
		return nil // a scan refusal re-surfaces from the parse with ErrParse context
	}
	if census.Cells > s.limits.EffectiveResidentCells() {
		return tsvsheet.ErrDocTooLarge.With(nil,
			"cells", census.Cells, "budget", s.limits.EffectiveResidentCells(), "path", string(p))
	}
	return nil
}

// check verifies a Put precondition under the held lock, reporting whether the
// write will create the document.
func (s *Store) check(p DocPath, expect Expect) (Created, error) {
	_, current, err := s.load(p)
	missing := errors.Is(err, document.ErrMissing)
	if err != nil && !missing {
		return false, err
	}
	want, isAbsent := expect.Revision()
	if isAbsent {
		if !missing {
			return false, document.ErrExists.With(nil, "path", string(p))
		}
		return true, nil
	}
	if missing {
		return false, err
	}
	if current.Rev != want {
		return false, document.ErrPrecondition.With(nil, "expect", string(want), "at", string(current.Rev))
	}
	return false, nil
}

// write lands data at p atomically. It stages the data in a new file of the same
// directory, flushes the file to the disk, and renames it over the target, so an
// interrupted write leaves the document as it was. The document keeps its
// permissions, and a symbolic link stays a link: the write goes to its target.
func (s *Store) write(p DocPath, data []byte) error {
	target, err := s.target(p)
	if err != nil {
		return err
	}
	if err = s.ensureDir(target); err != nil {
		return err
	}
	perm, err := s.permOf(target)
	if err != nil {
		return err
	}
	staged := path.Join(path.Dir(string(target)), stagedPrefix+s.suffix())
	if err = s.stage(staged, data, perm); err != nil {
		return s.abandon(staged, err, p)
	}
	if err = s.root.Rename(staged, string(target)); err != nil {
		return s.abandon(staged, err, p)
	}
	return nil
}

// abandon removes a staged file and returns the error of the write. A name that the
// filesystem refuses is a missing document, as it is for a read.
func (s *Store) abandon(staged string, cause error, p DocPath) error {
	_ = s.root.Remove(staged)
	if isRefusedPath(cause) {
		return document.ErrMissing.With(cause, "path", string(p))
	}
	return ErrWrite.With(cause, "path", string(p))
}

// stage writes data to a new file with the given permissions, and flushes it.
func (s *Store) stage(name string, data []byte, perm fs.FileMode) error {
	file, err := s.root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, filePerm)
	if err != nil {
		return err
	}
	_, err = file.Write(data)
	return errors.Join(err, file.Chmod(perm), file.Sync(), file.Close())
}

// permOf returns the permissions of a document, or those of a new one. A directory or
// a pipe with the name of a document is refused, so a write does not replace it.
func (s *Store) permOf(p DocPath) (fs.FileMode, error) {
	mode, ok := s.modeOf(p)
	switch {
	case !ok:
		return filePerm, nil // nothing to keep; the write reports any fault
	case !mode.IsRegular():
		return 0, document.ErrMissing.With(nil, "path", string(p))
	default:
		return mode.Perm(), nil
	}
}

// target follows the symbolic links of the last path element.
func (s *Store) target(p DocPath) (DocPath, error) {
	for range maxLinks {
		link, ok := s.linkOf(p)
		if !ok {
			return p, nil
		}
		if filepath.IsAbs(link) {
			break // an absolute link leaves the root
		}
		p = DocPath(path.Join(path.Dir(string(p)), filepath.ToSlash(link)))
	}
	return "", document.ErrMissing.With(nil, "path", string(p))
}

// linkOf returns what the symbolic link at p names, if p is one.
func (s *Store) linkOf(p DocPath) (string, bool) {
	link, err := s.root.Readlink(string(p))
	return link, err == nil
}

// ensureDir creates the document's parent directory when it has one.
//
// A directory the filesystem will not create is a client-named path that
// resolves to nothing writable — the same judgement load makes for reads.
// Reporting it as a server fault would blame the server and echo raw syscall
// text back to whoever named the path. See
// TestConformanceARefusedWritePathIsMissingNotAServerFault.
func (s *Store) ensureDir(p DocPath) error {
	dir := path.Dir(string(p))
	if dir == "." {
		return nil
	}
	err := s.root.MkdirAll(dir, dirPerm)
	switch {
	case err == nil:
		return nil
	case isRefusedPath(err):
		return document.ErrMissing.With(document.ErrPath, "path", string(p))
	default:
		return ErrWrite.With(err, "path", string(p))
	}
}

// snapshotOf canonicalizes a parsed document into its served state.
func snapshotOf(doc tsvsheet.Document) Snapshot {
	return Snapshot{Doc: doc, Text: doc.Text(), Rev: tsvsheet.Revision(doc)}
}

// isRefusedPath reports whether the error is os.Root's refusal to resolve a
// name (an escape), the OS refusing the name outright (an invalid byte), or a
// name with no place to exist because a component is not a directory. See
// TestEscapingSymlinkIsMissingNotAServerFault and TestInvalidNameIsMissing
// assert these, since none is expressible as an exported sentinel.
func isRefusedPath(err error) bool {
	return errors.Is(err, fs.ErrInvalid) || errors.Is(err, syscall.EINVAL) ||
		errors.Is(
			err,
			syscall.ENOTDIR,
		) || errors.Is(err, syscall.ENAMETOOLONG) || errors.Is(err, syscall.EISDIR) || errors.Is(err, fs.ErrExist) ||
		strings.Contains(errText(err), escapeMarker)
}

// escapeMarker is what os.Root reports when a symlink leaves the root; the
// package exports no sentinel for it.
const escapeMarker = "escapes from parent"

// errText is err's message, or "" for no error.
func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// tree is the confined directory of a store. The production tree is an [os.Root].
type tree interface {
	Open(name string) (*os.File, error)
	OpenFile(name string, flag int, perm fs.FileMode) (*os.File, error)
	ReadFile(name string) ([]byte, error)
	Readlink(name string) (string, error)
	Stat(name string) (fs.FileInfo, error)
	Rename(from, to string) error
	Remove(name string) error
	MkdirAll(name string, perm fs.FileMode) error
}

// filePerm is the mode of a new document, and dirPerm of a new directory.
// stagedPrefix starts the name of a staged file. maxLinks bounds a chain of
// symbolic links.
const (
	filePerm     = 0o600
	dirPerm      = 0o700
	stagedPrefix = ".tsvsheet-staged-"
	maxLinks     = 8
)

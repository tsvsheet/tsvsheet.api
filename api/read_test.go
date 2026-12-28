package api

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	tsvsheet "github.com/tsvsheet/go-tsvsheet"

	"github.com/tsvsheet/tsvsheet.api/document"
	"github.com/tsvsheet/tsvsheet.api/store"
)

func TestGetServesCanonicalSourceWithETag(t *testing.T) {
	h := newHandler(t, map[string]string{"a.tsvt": "1\t=A1+1\n"}, DocumentPlaneOnly)
	rec := do(h, http.MethodGet, "/a.tsvt", "", nil)
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "1\t=A1+1\n", rec.Body.String())
	assert.Equal(t, TypeDoc, rec.Header().Get("Content-Type"))
	assert.Equal(t, etag(t, "1\t=A1+1\n"), rec.Header().Get("ETag"))
}

func TestGetExplicitDocAccept(t *testing.T) {
	h := newHandler(t, map[string]string{"a.tsvt": "1\n"}, DocumentPlaneOnly)
	rec := do(h, http.MethodGet, "/a.tsvt", "", map[string]string{"Accept": TypeDoc})
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "1\n", rec.Body.String())
}

func TestGetMissingIsProblem404(t *testing.T) {
	h := newHandler(t, nil, DocumentPlaneOnly)
	rec := do(h, http.MethodGet, "/absent.tsvt", "", nil)
	assert.Equal(t, http.StatusNotFound, rec.Code)
	assert.Equal(t, TypeProblem, rec.Header().Get("Content-Type"))
	assert.Contains(t, rec.Body.String(), "not-found")
}

func TestGetValuesAcceptWithoutComputeIs406(t *testing.T) {
	// The hard rule: a document-plane server must never serve source bytes to
	// a values Accept — an importer would ingest formulas as literal text.
	h := newHandler(t, map[string]string{"a.tsvt": "=1+1\n"}, DocumentPlaneOnly)
	for _, accept := range []string{TypeSheet, "text/tab-separated-values", "text/csv"} {
		rec := do(h, http.MethodGet, "/a.tsvt", "", map[string]string{"Accept": accept})
		assert.Equal(t, http.StatusNotAcceptable, rec.Code, accept)
	}
}

func TestGetUnservableAcceptIs406(t *testing.T) {
	h := newHandler(t, map[string]string{"a.tsvt": "1\n"}, DocumentPlaneOnly)
	rec := do(h, http.MethodGet, "/a.tsvt", "", map[string]string{"Accept": "application/json"})
	assert.Equal(t, http.StatusNotAcceptable, rec.Code)
}

func TestHeadServesETagOnly(t *testing.T) {
	h := newHandler(t, map[string]string{"a.tsvt": "1\n"}, DocumentPlaneOnly)
	rec := do(h, http.MethodHead, "/a.tsvt", "", nil)
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, etag(t, "1\n"), rec.Header().Get("ETag"))
	assert.Empty(t, rec.Body.String())
}

func TestCapabilitiesHeaderOnEveryResponse(t *testing.T) {
	h := newHandler(t, map[string]string{"a.tsvt": "1\n"}, WithComputePlane)
	rec := do(h, http.MethodGet, "/a.tsvt", "", nil)
	assert.Equal(t, "edits, events, compute", rec.Header().Get("Tsvsheet-Capabilities"))
	doc := newHandler(t, nil, DocumentPlaneOnly)
	rec = do(doc, http.MethodOptions, "/a.tsvt", "", nil)
	assert.Equal(t, "edits, events", rec.Header().Get("Tsvsheet-Capabilities"))
	assert.Contains(t, rec.Header().Get("Allow"), http.MethodPost)
}

// TestDirectoryIsNotADocument: a directory with the name of a document is a 404, and
// the response does not name a path of the server.
func TestDirectoryIsNotADocument(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(dir, "d.tsvt"), 0o700))
	st, err := store.Open(store.RootDir(dir), tsvsheet.DefaultLimits())
	require.NoError(t, err)
	rec := do(NewHandler(Config{Port: st}), http.MethodGet, "/d.tsvt", "", nil)
	assert.Equal(t, http.StatusNotFound, rec.Code)
	assert.NotContains(t, rec.Body.String(), dir)
}

func TestEscapingSymlinkIs404(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "secret.tsvt")
	require.NoError(t, os.WriteFile(outside, []byte("secret\n"), 0o600))
	dir := t.TempDir()
	require.NoError(t, os.Symlink(outside, filepath.Join(dir, "link.tsvt")))
	st, err := store.Open(store.RootDir(dir), tsvsheet.DefaultLimits())
	require.NoError(t, err)
	h := NewHandler(Config{
		Port: st, Limits: tsvsheet.DefaultLimits(), ComputeEnabled: DocumentPlaneOnly, Clock: fixedClock,
	})
	rec := do(h, http.MethodGet, "/link.tsvt", "", nil)
	assert.Equal(t, http.StatusNotFound, rec.Code)
	assert.NotContains(t, rec.Body.String(), "secret")
}

// TestPinnedRevisionEmitsTheMissingSentinel pins the error this package emits
// for a revision that is not the head: a caller matching document.ErrMissing
// gets the same answer whether the document is absent or the pin is stale.
func TestPinnedRevisionEmitsTheMissingSentinel(t *testing.T) {
	handler := newHandler(t, map[string]string{"a.tsvt": "1\n"}, DocumentPlaneOnly)
	_, err := handler.(Handler).pinned(context.Background(), "a.tsvt", "not-the-head")
	require.Error(t, err)
	assert.ErrorIs(t, err, document.ErrMissing)
}

// TestConditionalReadIsNotModified covers each form of If-None-Match, for the source
// and for a rendering.
func TestConditionalReadIsNotModified(t *testing.T) {
	h := newHandler(t, map[string]string{"a.tsvt": "1\n"}, WithComputePlane)
	for _, accept := range []string{TypeDoc, TypeCSV} {
		tag := do(h, http.MethodGet, "/a.tsvt", "", map[string]string{"Accept": accept}).Header().Get("ETag")
		for _, held := range []string{tag, "W/" + tag, `"x", ` + tag, "*"} {
			rec := do(h, http.MethodGet, "/a.tsvt", "", map[string]string{"Accept": accept, "If-None-Match": held})
			assert.Equal(t, http.StatusNotModified, rec.Code, held)
			assert.Empty(t, rec.Body.String())
			assert.Equal(t, tag, rec.Header().Get("ETag"))
			assert.Equal(t, "Accept", rec.Header().Get("Vary"))
		}
		rec := do(h, http.MethodGet, "/a.tsvt", "", map[string]string{"Accept": accept, "If-None-Match": `"x"`})
		assert.Equal(t, http.StatusOK, rec.Code)
	}
}

// TestVolatileReadIsNeverCurrent: a volatile rendering has no tag, so "*" cannot name it.
func TestVolatileReadIsNeverCurrent(t *testing.T) {
	h := newHandler(t, map[string]string{"a.tsvt": "=now()|volatile\n"}, WithComputePlane)
	rec := do(h, http.MethodGet, "/a.tsvt", "", map[string]string{"Accept": TypeCSV, "If-None-Match": "*"})
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.NotEmpty(t, rec.Body.String())
}

// TestANewValueIsNotCurrent: a clock function changes the body of one revision, so the
// tag of the first body must not match the second.
func TestANewValueIsNotCurrent(t *testing.T) {
	h := newHandler(t, map[string]string{"a.tsvt": "=now()\n"}, WithComputePlane).(Handler)
	now := fixedClock()
	h.config.Clock = func() time.Time { return now }
	first := do(h, http.MethodGet, "/a.tsvt!A1", "", nil)
	header := map[string]string{"If-None-Match": first.Header().Get("ETag")}
	assert.Equal(t, http.StatusNotModified, do(h, http.MethodGet, "/a.tsvt!A1", "", header).Code)
	now = now.Add(time.Hour)
	second := do(h, http.MethodGet, "/a.tsvt!A1", "", header)
	assert.Equal(t, http.StatusOK, second.Code)
	assert.NotEqual(t, first.Body.String(), second.Body.String())
}

// TestAcceptChoosesTheRepresentation is the negotiation table. The import row is the
// header that the IMPORT* functions send.
func TestAcceptChoosesTheRepresentation(t *testing.T) {
	const imported = ", " + TypeTSV + ";q=0.9, " + TypeCSV + ";q=0.8"
	h := newHandler(t, map[string]string{"a.tsvt": "1\t=char(10)\n2\t\n"}, WithComputePlane)
	for _, row := range []struct{ target, accept, served string }{
		{"/a.tsvt", "", TypeDoc},
		{"/a.tsvt", "*/*", TypeDoc},
		{"/a.tsvt", "application/*", TypeDoc},
		{"/a.tsvt", "text/html, */*;q=0.1", TypeDoc},
		{"/a.tsvt", "text/*", TypeCSV},
		{"/a.tsvt", TypeSheet + imported, TypeCSV},
		{"/a.tsvt", TypeSheet, ""},
		{"/a.tsvt", TypeDoc + ";q=0", ""},
		{"/a.tsvt", "image/png", ""},
		{"/a.tsvt!A1", "", TypeCell},
		{"/a.tsvt!A1", "application/*", TypeCell},
		{"/a.tsvt!A1", "text/*", TypeTSV},
		{"/a.tsvt!A1", "text/csv, */*", TypeCSV},
		{"/a.tsvt!A1", TypeCell + ";Q=0.0, " + TypeTSV, TypeTSV},
		{"/a.tsvt!A1", TypeRow, ""},
		{"/a.tsvt!A1", TypeCell + imported, TypeCell},
		{"/a.tsvt!B1", TypeCell + imported, TypeCSV},
		{"/a.tsvt!B1", "", TypeCSV},
		{"/a.tsvt!B1", "application/*", ""},
		{"/a.tsvt!B1", TypeCell, ""},
	} {
		rec := do(h, http.MethodGet, row.target, "", map[string]string{"Accept": row.accept})
		if row.served == "" {
			assert.Equal(t, http.StatusNotAcceptable, rec.Code, row)
			continue
		}
		assert.Equal(t, http.StatusOK, rec.Code, row)
		assert.Equal(t, row.served, rec.Header().Get("Content-Type"), row)
	}
}

// TestAValueWithALineBreakKeepsItsCell: such a value has a form in CSV only, and the
// refusal for another type says so.
func TestAValueWithALineBreakKeepsItsCell(t *testing.T) {
	h := newHandler(t, map[string]string{"a.tsvt": "=\"x\"&char(10)&\"y\"\n"}, WithComputePlane)
	rec := do(h, http.MethodGet, "/a.tsvt!A1", "", map[string]string{"Accept": TypeCSV})
	assert.Equal(t, "\"x\ny\"\n", rec.Body.String())
	rec = do(h, http.MethodGet, "/a.tsvt!A1", "", map[string]string{"Accept": TypeCell})
	assert.Contains(t, rec.Body.String(), "text/csv")
	assert.Contains(t, rec.Body.String(), "A1")
}

// TestCSVKeepsAnEmptyRow: a CSV reader skips an empty line, and the rows after it
// would move up.
func TestCSVKeepsAnEmptyRow(t *testing.T) {
	assert.Equal(t, "1\n\"\"\n\"\"\n,\n2\n", string(gridCSV(tsvsheet.Grid{{"1"}, {""}, {}, {"", ""}, {"2"}})))
}

// TestAnEmptyReferenceIsNotTheDocument: the mark alone names no cell, so it must not
// serve the source.
func TestAnEmptyReferenceIsNotTheDocument(t *testing.T) {
	h := newHandler(t, map[string]string{"a.tsvt": "1\n"}, WithComputePlane)
	assert.Equal(t, http.StatusNotFound, do(h, http.MethodGet, "/a.tsvt!", "", nil).Code)
	rec := do(h, http.MethodDelete, "/a.tsvt!", "", map[string]string{"If-Match": etag(t, "1\n")})
	assert.Equal(t, http.StatusMethodNotAllowed, rec.Code)
}

// TestTheTagNamesTheMediaType: two types can have the same bytes, and a cache must not
// serve one for the other.
func TestTheTagNamesTheMediaType(t *testing.T) {
	h := newHandler(t, map[string]string{"a.tsvt": "1\n"}, WithComputePlane)
	sheet := do(h, http.MethodGet, "/a.tsvt", "", map[string]string{"Accept": TypeSheet})
	plain := do(h, http.MethodGet, "/a.tsvt", "", map[string]string{"Accept": TypeTSV})
	require.Equal(t, sheet.Body.String(), plain.Body.String())
	assert.NotEqual(t, sheet.Header().Get("ETag"), plain.Header().Get("ETag"))
}

func TestACacheAsksAgain(t *testing.T) {
	h := newHandler(t, map[string]string{"a.tsvt": "1\t=A1+1\n"}, WithComputePlane)
	for accept, want := range map[string]string{TypeDoc: "no-cache", TypeSheet: "no-cache", TypeStream: "no-store"} {
		rec := do(h, http.MethodHead, "/a.tsvt", "", map[string]string{"Accept": accept})
		require.Equal(t, http.StatusOK, rec.Code, accept)
		assert.Equal(t, want, rec.Header().Get("Cache-Control"), accept)
	}
}

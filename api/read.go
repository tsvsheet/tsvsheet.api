// The read half of the HTTP surface: every representation a GET can serve —
// the change feed, a computed reference, a computed grid, or the source
// document — and the caching headers that keep them distinguishable.
package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"slices"
	"strings"
	"time"

	tsvsheet "github.com/tsvsheet/go-tsvsheet"

	"github.com/tsvsheet/tsvsheet.api/document"
)

// get serves every GET representation: the change feed, a computed reference,
// a computed grid, or the source document.
func (handler Handler) get(w http.ResponseWriter, r *http.Request, doc document.DocPath, ref refText) {
	accept := parseAccept(acceptHeader(r.Header.Get("Accept")))
	if accept.has(TypeStream) {
		handler.feed(w, r, doc)
		return
	}
	snap, err := handler.pinned(r.Context(), doc, r.URL.Query().Get("rev"))
	if err != nil {
		handler.writeError(w, err)
		return
	}
	if ref != "" {
		handler.computedRef(w, r, snap, ref, accept)
		return
	}
	handler.document(w, r, snap, accept)
}

// pinned loads the document, honouring a ?rev= pin: this server keeps no
// history, so only the head revision is addressable.
func (handler Handler) pinned(ctx context.Context, doc document.DocPath, rev string) (document.Snapshot, error) {
	snap, err := handler.config.Port.Get(ctx, doc)
	if err != nil {
		return document.Snapshot{}, err
	}
	if rev != "" && rev != string(snap.Rev) {
		return document.Snapshot{}, document.ErrMissing.With(nil, "rev", rev)
	}
	return snap, nil
}

// document serves the source or the whole computed grid per the Accept set.
// The hard rule lives here: a values Accept (the §9 grid types) is never
// answered with source bytes — without the compute plane it is 406.
func (handler Handler) document(w http.ResponseWriter, r *http.Request, snap document.Snapshot, accept acceptSet) {
	asksValues := accept.hasAny(TypeSheet, TypeTSV, TypeCSV, "text/*")
	switch {
	case accept.has(TypeDoc) || (accept.wildcard() && !asksValues):
		handler.body(w, r, TypeDoc, snap, snap.Text)
	case !asksValues || handler.config.ComputeEnabled == DocumentPlaneOnly:
		writeProblem(w, http.StatusNotAcceptable, problemNotAcceptable, "no servable representation")
	default:
		handler.values(
			w,
			r,
			snap,
			handler.computedGrid(snap, handler.config.Clock()),
			offer{vendor: TypeSheet, accept: accept},
		)
	}
}

// computedRef serves one computed reference read in its §9 shape type.
func (handler Handler) computedRef(
	w http.ResponseWriter,
	r *http.Request,
	snap document.Snapshot,
	ref refText,
	accept acceptSet,
) {
	if handler.config.ComputeEnabled == DocumentPlaneOnly {
		writeProblem(w, http.StatusNotAcceptable, problemNotAcceptable, "this deployment has no compute plane")
		return
	}
	span, err := parseRef(ref)
	if err != nil {
		handler.writeError(w, err)
		return
	}
	grid := spanOf(handler.computedGrid(snap, handler.config.Clock()), span)
	handler.values(w, r, snap, grid, offer{vendor: span.shapeOf().typeOf(), accept: accept})
}

// offer is a negotiation about computed values: the vendor type that names their
// shape, and the types that the client takes.
type offer struct {
	vendor mediaType
	accept acceptSet
}

// values serves computed values as the vendor type, as TSV or as CSV. A value that
// holds a TAB or a line break has no form in TSV, where it would read as more cells.
// Such values are served as CSV, or refused if the client does not take CSV.
func (handler Handler) values(
	w http.ResponseWriter,
	r *http.Request,
	snap document.Snapshot,
	grid tsvsheet.Grid,
	asked offer,
) {
	var text bytes.Buffer
	offers := []mediaType{asked.vendor, TypeTSV, TypeCSV}
	unwritable := tsvsheet.WriteTSV(&text, grid)
	detail := problemDetail("the values are served as " + string(asked.vendor) + ", " + TypeTSV + " or " + TypeCSV)
	if unwritable != nil {
		offers = offers[2:]
		detail = problemDetail("the values have only the form " + TypeCSV + ": " + unwritable.Error())
	}
	served, ok := asked.accept.choose(offers)
	switch {
	case !ok:
		writeProblem(w, http.StatusNotAcceptable, problemNotAcceptable, detail)
	case served == TypeCSV:
		handler.body(w, r, served, snap, gridCSV(grid))
	default:
		handler.body(w, r, served, snap, text.Bytes())
	}
}

// mediaType is a response representation's media type.
type mediaType string

// setValidator writes the caching headers for one representation.
//
// One URL serves the source and several computed renderings, so `Vary: Accept`
// is mandatory: without it a shared cache keyed on the URL alone could hand a
// values client the source body, defeating in one hop the source/computed rule
// the handler enforces in-process. The source keeps the document revision as
// its tag, the value mutations are conditioned on, while the tag of a computed
// rendering is the digest of its media type and its body —
// TestRepresentationsCarryDistinctValidators asserts that they differ and all carry
// Vary. The revision alone is no tag for a computed body: a clock function without
// volatile() gives a new body at each read of one revision. A sheet with volatile()
// asks for a new computation at each read, so its body has no tag and is not stored.
func setValidator(w http.ResponseWriter, snap document.Snapshot, served mediaType, text []byte) {
	w.Header().Set("Vary", "Accept")
	if served == TypeDoc {
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("ETag", quote(snap.Rev))
		return
	}
	if snap.Doc.Sheet().IsVolatile() {
		w.Header().Set("Cache-Control", "no-store")
		return
	}
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("ETag", representationTag(served, text))
}

// representationTag is the strong validator for one body as one media type: distinct
// per representation, so a cache has no way to substitute one for another.
func representationTag(served mediaType, text []byte) string {
	sum := sha256.Sum256(slices.Concat([]byte(served), []byte{0}, text))
	return `"` + hex.EncodeToString(sum[:]) + `"`
}

// computedGrid evaluates a snapshot at an instant, bounded by the
// operator's limits.
//
// The limits are not decoration: an adversarial pass found this path running
// on engine defaults while the edit path honoured the configured cap, so one
// operator setting meant two different ceilings depending on which request
// arrived. See TestComputeHonoursTheConfiguredLimits.
func (handler Handler) computedGrid(snap document.Snapshot, at time.Time) tsvsheet.Grid {
	return snap.Doc.Sheet().ComputeWith(tsvsheet.ComputeOptions{
		At:     at,
		Limits: handler.config.Limits,
	})
}

// entityTag is an ETag header value, with its quotes.
type entityTag string

// isCurrent reports whether the client has the representation: If-None-Match names
// its tag, or any tag. A representation without a tag is not one that a client has.
func isCurrent(r *http.Request, tag entityTag) bool {
	if tag == "" {
		return false
	}
	for held := range strings.SplitSeq(strings.Join(r.Header.Values("If-None-Match"), ","), ",") {
		held = strings.TrimPrefix(strings.TrimSpace(held), "W/")
		if held == "*" || held == string(tag) {
			return true
		}
	}
	return false
}

// body writes one full representation (HEAD elides the body), or 304 if the client
// has it.
func (handler Handler) body(
	w http.ResponseWriter,
	r *http.Request,
	served mediaType,
	snap document.Snapshot,
	text []byte,
) {
	setValidator(w, snap, served, text)
	if isCurrent(r, entityTag(w.Header().Get("ETag"))) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", string(served))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(text)
	}
}

package api

import (
	"slices"
	"strconv"
	"strings"
)

// The +tsv media-type family the API speaks. TypeDoc and TypeEdits are the
// document plane's own; the §9 vendor types (TypeSheet through TypeRange) mean
// computed values, in the shapes the language's IMPORT* builtins request —
// TestComputedRangeRowColumnShapes and TestGetValuesAcceptWithoutComputeIs406
// assert the shapes and the source-versus-values refusal.
const (
	TypeDoc     = "application/vnd.tsvsheet.doc+tsv"
	TypeEdits   = "application/vnd.tsvsheet.edits+tsv"
	TypeCells   = "application/vnd.tsvsheet.cells+tsv"
	TypeSheet   = "application/vnd.tsvsheet+tsv"
	TypeCell    = "application/vnd.tsvsheet.cell+tsv"
	TypeRow     = "application/vnd.tsvsheet.row+tsv"
	TypeColumn  = "application/vnd.tsvsheet.column+tsv"
	TypeRange   = "application/vnd.tsvsheet.range+tsv"
	TypeTSV     = "text/tab-separated-values"
	TypeCSV     = "text/csv"
	TypeStream  = "text/event-stream"
	TypeProblem = "application/problem+json"
)

// acceptHeader is a raw Accept header value.
type acceptHeader string

// mediaExpr is one media-type expression within a header.
type mediaExpr string

// acceptSet is the ordered base media types of one Accept header, parameters
// stripped, lowercased.
type acceptSet []string

// parseAccept reads an Accept header into its base types. A type with the quality 0 is
// one that the client refuses, so it is not in the set. Other parameters are dropped:
// the API negotiates by the fixed precedence that its planes define, not by client
// weighting.
func parseAccept(header acceptHeader) acceptSet {
	if strings.TrimSpace(string(header)) == "" {
		return acceptSet{"*/*"}
	}
	var set acceptSet
	for _, part := range strings.Split(string(header), ",") {
		base := mediaBase(mediaExpr(part))
		if base != "" && !isRefused(mediaExpr(part)) {
			set = append(set, base)
		}
	}
	return set
}

// isRefused reports whether an expression has the quality 0.
func isRefused(expr mediaExpr) bool {
	for param := range strings.SplitSeq(string(expr), ";") {
		name, value, _ := strings.Cut(strings.TrimSpace(param), "=")
		weight, err := strconv.ParseFloat(value, 64)
		if strings.EqualFold(name, "q") && err == nil && weight == 0 {
			return true
		}
	}
	return false
}

// has reports whether the set names the exact base type.
func (a acceptSet) has(base string) bool { return slices.Contains(a, base) }

// hasAny reports whether the set names any of the base types.
func (a acceptSet) hasAny(bases ...string) bool { return slices.ContainsFunc(bases, a.has) }

// wildcard reports whether the set takes any application type. An empty header does:
// parseAccept reads it as */*.
func (a acceptSet) wildcard() bool { return a.hasAny("*/*", "application/*") }

// covers reports whether a wildcard of the set takes a type.
func (a acceptSet) covers(served mediaType) bool {
	tree, _, _ := strings.Cut(string(served), "/")
	return a.hasAny("*/*", tree+"/*")
}

// choose returns the first offer that the set names, else the first offer that a
// wildcard of the set takes.
func (a acceptSet) choose(offers []mediaType) (mediaType, bool) {
	for _, offer := range offers {
		if a.has(string(offer)) {
			return offer, true
		}
	}
	at := slices.IndexFunc(offers, a.covers)
	if at < 0 {
		return "", false
	}
	return offers[at], true
}

// mediaBase strips parameters and normalizes one media-type expression.
func mediaBase(expr mediaExpr) string {
	base, _, _ := strings.Cut(string(expr), ";")
	return strings.ToLower(strings.TrimSpace(base))
}

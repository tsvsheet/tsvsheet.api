package api

import (
	"bytes"
	"encoding/csv"
	"strings"

	tsvsheet "github.com/tsvsheet/go-tsvsheet"

	"github.com/tsvsheet/tsvsheet.api/document"
)

// refSpan is a parsed reference suffix (`!B7`, `!A1:C10`) resolved to a
// rectangle of 0-based coordinates.
type refSpan struct {
	from tsvsheet.Address
	to   tsvsheet.Address
}

// refText is a reference suffix as written in a URL.
type refText string

// parseRef reads a reference suffix, with or without its mark: one address, or two
// joined by ":".
func parseRef(ref refText) (refSpan, error) {
	fromText, toText, isRange := strings.Cut(strings.TrimPrefix(string(ref), "!"), ":")
	from, err := tsvsheet.ParseAddress(tsvsheet.AddressText(fromText))
	if err != nil {
		return refSpan{}, document.ErrPath.With(err, "ref", string(ref))
	}
	if !isRange {
		return refSpan{from: from, to: from}, nil
	}
	to, err := tsvsheet.ParseAddress(tsvsheet.AddressText(toText))
	if err != nil {
		return refSpan{}, document.ErrPath.With(err, "ref", string(ref))
	}
	return refSpan{from: from, to: to}, nil
}

// shape classifies the rectangle for §9's one-type-per-shape rule.
type shape int

// The four §9 result shapes.
const (
	shapeCell shape = iota
	shapeRow
	shapeColumn
	shapeRange
)

// shapeOf classifies the span. It asks only which corners are level, so a reversed
// reference has the shape its rectangle has.
func (s refSpan) shapeOf() shape {
	oneRow, oneCol := s.from.Row == s.to.Row, s.from.Col == s.to.Col
	switch {
	case oneRow && oneCol:
		return shapeCell
	case oneRow:
		return shapeRow
	case oneCol:
		return shapeColumn
	default:
		return shapeRange
	}
}

// typeOf is the vendor media type serving the shape.
func (s shape) typeOf() mediaType {
	switch s {
	case shapeCell:
		return TypeCell
	case shapeRow:
		return TypeRow
	case shapeColumn:
		return TypeColumn
	case shapeRange:
	}
	return TypeRange
}

// gridIndex is a 0-based row or column coordinate.
type gridIndex int

// valueAt reads one computed value, empty for a coordinate beyond the grid.
func valueAt(grid tsvsheet.Grid, row, col gridIndex) string {
	if int(row) < len(grid) && int(col) < len(grid[row]) {
		return grid[row][col]
	}
	return ""
}

// spanOf returns the values of a span as a grid. The span is clipped to the grid
// first (see clipped), so the body a request can ask for is bounded by the document,
// not by the addresses the client wrote.
func spanOf(grid tsvsheet.Grid, span refSpan) tsvsheet.Grid {
	span = clipped(span, grid)
	values := make(tsvsheet.Grid, 0, span.to.Row-span.from.Row+1)
	for row := span.from.Row; row <= span.to.Row; row++ {
		cells := make([]string, 0, span.to.Col-span.from.Col+1)
		for col := span.from.Col; col <= span.to.Col; col++ {
			cells = append(cells, valueAt(grid, gridIndex(row), gridIndex(col)))
		}
		values = append(values, cells)
	}
	return values
}

// clipped normalizes a span and bounds its far corner by the grid's own
// extent, so a reference naming a far address renders the empty tail once
// rather than materializing every addressable cell between. A span that starts
// beyond the grid keeps its origin, so a single out-of-extent cell still
// renders as one empty value.
//
// Normalizing first is what keeps a reversed reference (C1:A1) from producing
// a negative extent — which is not merely an odd result but a panic in the
// allocation that follows.
func clipped(span refSpan, grid tsvsheet.Grid) refSpan {
	span = normalized(span)
	span.to.Row = min(span.to.Row, max(span.from.Row, len(grid)-1))
	span.to.Col = min(span.to.Col, max(span.from.Col, widestRow(grid)-1))
	return span
}

// normalized orders a span's corners, so from is the top-left whichever way
// the reference was written. A1:C3 and C3:A1 name the same rectangle, as they
// do in the language.
func normalized(span refSpan) refSpan {
	return refSpan{
		from: tsvsheet.Address{Row: min(span.from.Row, span.to.Row), Col: min(span.from.Col, span.to.Col)},
		to:   tsvsheet.Address{Row: max(span.from.Row, span.to.Row), Col: max(span.from.Col, span.to.Col)},
	}
}

// widestRow is the column count of the grid's widest row.
func widestRow(grid tsvsheet.Grid) int {
	widest := 0
	for _, row := range grid {
		widest = max(widest, len(row))
	}
	return widest
}

// gridCSV serializes a grid as RFC 4180 CSV. A row of one empty value is written as
// "", because a CSV reader skips an empty line.
func gridCSV(grid tsvsheet.Grid) []byte {
	var b bytes.Buffer
	writer := csv.NewWriter(&b)
	for _, row := range grid {
		if len(row) == 0 || (len(row) == 1 && row[0] == "") {
			writer.Flush()
			_, _ = b.WriteString("\"\"\n")
			continue
		}
		_ = writer.Write(row)
	}
	writer.Flush()
	return b.Bytes()
}

// cellsDelta renders the computed cells that differ between two grids as the
// cells+tsv format: one `address<TAB>value` line per changed cell, in grid
// order. A cell present only in the old grid appears with its new (empty)
// value. It returns an error for a value that has no form in TSV.
func cellsDelta(old, next tsvsheet.Grid) (string, error) {
	var delta tsvsheet.Grid
	for row := range max(len(old), len(next)) {
		for col := range max(rowWidth(old, gridIndex(row)), rowWidth(next, gridIndex(row))) {
			before, after := valueAt(old, gridIndex(row), gridIndex(col)), valueAt(next, gridIndex(row), gridIndex(col))
			if before != after {
				delta = append(delta, []string{string(addressText(gridIndex(row), gridIndex(col))), after})
			}
		}
	}
	var b strings.Builder
	err := tsvsheet.WriteTSV(&b, delta)
	return b.String(), err
}

// rowWidth is the number of cells in the grid's row (0 beyond the grid).
func rowWidth(grid tsvsheet.Grid, row gridIndex) int {
	if int(row) < len(grid) {
		return len(grid[row])
	}
	return 0
}

// addressText renders 0-based coordinates in A1 notation through the engine's
// own Address form.
func addressText(row, col gridIndex) tsvsheet.AddressText {
	return tsvsheet.AddressText(tsvsheet.Address{Row: int(row), Col: int(col)}.String())
}

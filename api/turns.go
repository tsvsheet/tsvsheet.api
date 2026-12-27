package api

import (
	"sync"

	"github.com/tsvsheet/tsvsheet.api/document"
)

// turns gives each document one writer at a time. A turn covers the change of the
// document, the record of its result, and its feed events. Without it, two writers
// could put their events on the feed in the opposite order of their changes, and two
// copies of one request could both apply.
//
// Pointer receivers are necessary: the value holds a mutex.
type turns struct {
	open map[document.DocPath]*turn
	mu   sync.Mutex
}

// turn is the lock of one document, and the number of requests that hold it or wait
// for it. The holder fills the channel. A turn with no request leaves the map.
type turn struct {
	held  chan struct{}
	users int
}

// newTurns returns an empty set.
func newTurns() *turns { return &turns{open: map[document.DocPath]*turn{}} }

// take waits for the turn of a document. The caller must call the result.
func (t *turns) take(doc document.DocPath) func() {
	t.mu.Lock()
	mine, ok := t.open[doc]
	if !ok {
		mine = &turn{held: make(chan struct{}, 1)}
		t.open[doc] = mine
	}
	mine.users++
	t.mu.Unlock()
	mine.held <- struct{}{}
	return func() {
		<-mine.held
		t.mu.Lock()
		defer t.mu.Unlock()
		mine.users--
		if mine.users == 0 {
			delete(t.open, doc)
		}
	}
}

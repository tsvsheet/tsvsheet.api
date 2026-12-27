package api

import (
	"crypto/rand"
	"strconv"
	"strings"
	"sync"

	"github.com/tsvsheet/tsvsheet.api/document"
)

// feedEvent is one change-feed message: a journal sequence, an event name,
// and its payload (an edits document or a cells delta — the same TSV formats
// everything else uses).
type feedEvent struct {
	name string
	data string
	id   eventID
}

// eventID is a position in one journal: the name of the journal, and a sequence
// number that starts at 1. Each journal has a random name, so a position from
// before a restart is not a position in the new journal.
type eventID struct {
	journal journalName
	seq     int64
}

// journalName names one journal.
type journalName string

// String returns the text form of a position, which is empty for no position.
func (id eventID) String() string {
	if id == (eventID{}) {
		return ""
	}
	return string(id.journal) + "-" + strconv.FormatInt(id.seq, 10)
}

// resumePoint is a Last-Event-ID header value.
type resumePoint string

// parseEventID reads the text form of a position. Text that is not a position gives
// one that no journal holds.
func parseEventID(text resumePoint) eventID {
	journal, number, _ := strings.Cut(string(text), "-")
	seq, err := strconv.ParseInt(number, 10, 64)
	if err != nil {
		return eventID{journal: journalName(journal), seq: -1}
	}
	return eventID{journal: journalName(journal), seq: seq}
}

// ringCap bounds how many events a document's in-memory journal retains for
// Last-Event-ID replay; a reconnect beyond the window is answered with a
// reset event instead.
const ringCap = 256

// ringBytes bounds the same journal by payload size. A count alone is not a
// bound: an event carries the request body it came from, so 256 batches at the
// body limit would pin a gigabyte per document and hand all of it to the next
// subscriber. The oldest events are dropped until the retained payload fits,
// and a client whose resume point went with them gets a reset.
const ringBytes journalBytes = 1 << 20

// journalBytes is a retained-payload total.
type journalBytes int

// subCap bounds a subscriber's buffer; a subscriber that does not drain is
// dropped (its channel closed) and recovers by reconnecting with replay —
// TestHubDropsSaturatedSubscriber asserts the drop and that later broadcasts
// survive it.
const subCap = 16

// docFeed is one document's live feed state.
type docFeed struct {
	subs    map[chan feedEvent]struct{}
	journal journalName
	ring    []feedEvent
	seq     int64
	bytes   journalBytes
}

// trimJournal returns the journal reduced to within both bounds, with the
// payload total it now carries. The newest event is retained however large, so
// a live subscriber still sees the change that just happened. See
// TestHubRetainsTheNewestEvent and TestHubJournalIsBoundedByBytes.
func trimJournal(ring []feedEvent, bytes journalBytes) ([]feedEvent, journalBytes) {
	for len(ring) > 1 && (len(ring) > ringCap || bytes > ringBytes) {
		bytes -= journalBytes(len(ring[0].data))
		ring = ring[1:]
	}
	return ring, bytes
}

// hub fans applied changes out to event-stream subscribers, retaining a
// bounded per-document replay window.
//
// Pointer receivers are necessary: the hub owns a mutex and shared maps that
// may not be copied.
type hub struct {
	docs map[document.DocPath]*docFeed
	name func() string // names a journal
	mu   sync.Mutex
}

// newHub builds an empty hub.
func newHub() *hub { return &hub{docs: map[document.DocPath]*docFeed{}, name: rand.Text} }

// feedOf returns doc's feed state, creating it, under the held lock.
func (h *hub) feedOf(doc document.DocPath) *docFeed {
	feed, ok := h.docs[doc]
	if !ok {
		feed = &docFeed{journal: journalName(h.name()), subs: map[chan feedEvent]struct{}{}}
		h.docs[doc] = feed
	}
	return feed
}

// broadcast appends one event to doc's journal and fans it out. A subscriber
// whose buffer is full is closed and dropped — it reconnects with replay.
func (h *hub) broadcast(doc document.DocPath, name, data string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.feedOf(doc).publish(name, data)
}

// end sends the deleted event, and drops the journal: a later document with the same
// name has its own history.
func (h *hub) end(doc document.DocPath) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.feedOf(doc).publish(eventDeleted, "")
	delete(h.docs, doc)
}

// publish appends one event under the held lock, and sends it to each subscriber.
func (feed *docFeed) publish(name, data string) {
	feed.seq++
	event := feedEvent{id: eventID{journal: feed.journal, seq: feed.seq}, name: name, data: data}
	feed.ring, feed.bytes = trimJournal(append(feed.ring, event), feed.bytes+journalBytes(len(event.data)))
	for ch := range feed.subs {
		select {
		case ch <- event:
		default:
			close(ch)
			delete(feed.subs, ch)
		}
	}
}

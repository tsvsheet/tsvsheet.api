// Replay over the change feed: what a reconnecting subscriber is owed from the
// journal, and what it is told when its resume point is gone.
package api

import "github.com/tsvsheet/tsvsheet.api/document"

// subscribe registers a subscriber that resumes after a position. No position means
// a fresh subscriber, which gets only what happens next: the retained events are a
// history that it did not ask for.
func (h *hub) subscribe(doc document.DocPath, last resumePoint) subscription {
	h.mu.Lock()
	defer h.mu.Unlock()
	feed := h.feedOf(doc)
	ch := make(chan feedEvent, subCap)
	feed.subs[ch] = struct{}{}
	sub := subscription{live: ch, cancel: func() { h.unsubscribe(doc, ch) }}
	if last == "" {
		return sub
	}
	at := parseEventID(last)
	// The journal holds the positions floor+1 to seq. A position outside of floor to
	// seq, or of another journal, has no next event here: the client must read again.
	floor := feed.seq - int64(len(feed.ring))
	if at.journal != feed.journal || at.seq < floor || at.seq > feed.seq {
		sub.isReset = true
		return sub
	}
	sub.replay = append(sub.replay, feed.ring[at.seq-floor:]...)
	return sub
}

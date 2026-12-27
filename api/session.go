// A subscriber's session over the change feed, as the handler sees it: the
// replay it is owed on connect and the live events that follow.
package api

import "github.com/tsvsheet/tsvsheet.api/document"

// subscription is one subscriber's view: events to replay first, the live
// channel, whether the requested horizon was already gone (reset), and the
// release to call when done.
type subscription struct {
	live    chan feedEvent
	cancel  func()
	replay  []feedEvent
	isReset bool
}

// unsubscribe removes a subscriber, and the feed with it when the feed has no other
// subscriber and no event. For a deleted document there is nothing to remove, or a
// newer feed that does not hold the subscriber.
func (h *hub) unsubscribe(doc document.DocPath, ch chan feedEvent) {
	h.mu.Lock()
	defer h.mu.Unlock()
	feed, ok := h.docs[doc]
	if !ok {
		return
	}
	delete(feed.subs, ch)
	if len(feed.subs) == 0 && len(feed.ring) == 0 {
		delete(h.docs, doc)
	}
}

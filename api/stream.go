// Server-Sent Events framing: turning one journal event into one SSE frame,
// and forwarding a live subscription until it ends.
package api

import (
	"fmt"
	"net/http"
	"strings"

	tsvsheet "github.com/tsvsheet/go-tsvsheet"

	"github.com/tsvsheet/tsvsheet.api/document"
)

// feed streams the events of a document until the client goes away or the document
// is deleted. The document must exist. A HEAD request gets the headers only.
func (handler Handler) feed(w http.ResponseWriter, r *http.Request, doc document.DocPath) {
	head, sub, err := handler.join(r, doc)
	if err != nil {
		handler.writeError(w, err)
		return
	}
	defer sub.cancel()
	w.Header().Set("Content-Type", TypeStream)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Vary", "Accept")
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	flush := flusherOf(w)
	if sub.isReset {
		writeEvent(w, feedEvent{name: eventReset, data: metaRev + "\t" + string(head)})
	}
	for _, event := range sub.replay {
		writeEvent(w, event)
	}
	flush()
	streamLive(w, r, sub.live, flush)
}

// join subscribes to the feed and reads the current revision in one turn, so no
// change falls between the two.
func (handler Handler) join(r *http.Request, doc document.DocPath) (tsvsheet.RevisionHex, subscription, error) {
	defer handler.turns.take(doc)()
	snap, err := handler.config.Port.Get(r.Context(), doc)
	if err != nil {
		return "", subscription{}, err
	}
	return snap.Rev, handler.hub.subscribe(doc, resumePoint(r.Header.Get("Last-Event-ID"))), nil
}

// streamLive forwards live events until the subscription closes or the
// client disconnects. A deleted event ends the stream.
func streamLive(w http.ResponseWriter, r *http.Request, live <-chan feedEvent, flush func()) {
	for {
		select {
		case <-r.Context().Done():
			return
		case event, isOpen := <-live:
			if !forwardEvent(w, event, streamOpen(isOpen), flush) {
				return
			}
		}
	}
}

// streamOpen reports whether the live channel was still open at receipt.
type streamOpen bool

// forwardEvent writes one live event, reporting whether the stream continues:
// a closed channel or a deleted document ends it.
func forwardEvent(w http.ResponseWriter, event feedEvent, isOpen streamOpen, flush func()) bool {
	if !isOpen {
		return false
	}
	writeEvent(w, event)
	flush()
	return event.name != eventDeleted
}

// writeEvent emits one SSE frame; multi-line payloads become repeated data
// lines, as the SSE format defines.
func writeEvent(w http.ResponseWriter, event feedEvent) {
	if id := event.id.String(); id != "" {
		_, _ = fmt.Fprintf(w, "id: %s\n", id)
	}
	_, _ = fmt.Fprintf(w, "event: %s\n", event.name)
	for _, line := range splitDataLines(feedData(event.data)) {
		_, _ = fmt.Fprintf(w, "data: %s\n", line)
	}
	_, _ = fmt.Fprint(w, "\n")
}

// feedData is one event payload.
type feedData string

// splitDataLines splits a payload for SSE data framing, dropping a trailing
// newline's empty tail. A CR also ends a line in SSE. Only a comment line of a batch can
// hold a single CR, so it becomes a space: the payload cannot write lines of its own.
func splitDataLines(data feedData) []string {
	text := strings.NewReplacer("\r\n", "\n", "\r", " ").Replace(string(data))
	text = strings.TrimSuffix(text, "\n")
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}

// flusherOf returns the writer's flush, or a no-op when the writer cannot
// stream.
func flusherOf(w http.ResponseWriter) func() {
	if f, ok := w.(http.Flusher); ok {
		return f.Flush
	}
	return func() {}
}

// The feed's event names and metadata keys.
const (
	eventChanged  = "changed"
	eventComputed = "computed"
	eventReset    = "reset"
	eventDeleted  = "deleted"
	metaBase      = "#.base"
	metaRev       = "#.rev"
)

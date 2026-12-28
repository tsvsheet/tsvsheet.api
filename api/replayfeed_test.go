package api

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFeedReplaysFromLastEventID(t *testing.T) {
	h := newHandler(t, map[string]string{"a.tsvt": "1\n"}, DocumentPlaneOnly)
	server := httptest.NewServer(h)
	defer server.Close()

	first := openSSE(t, server.URL, "")
	post := func(ifMatch, cell string) {
		req, err := http.NewRequest(http.MethodPost, server.URL+"/a.tsvt", strings.NewReader("setCell\tA1\t"+cell+"\n"))
		require.NoError(t, err)
		req.Header.Set("Content-Type", TypeEdits)
		req.Header.Set("If-Match", ifMatch)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		require.Equal(t, http.StatusNoContent, resp.StatusCode)
		_ = resp.Body.Close()
	}
	post(etag(t, "1\n"), "2")
	one := first.next(t)
	require.Equal(t, "changed", one["event"])
	firstID := one["id"]
	post(etag(t, "2\n"), "3")
	_ = first.next(t)
	first.close()

	// Reconnecting after the first event replays the second.
	second := openSSE(t, server.URL, firstID)
	defer second.close()
	replayed := second.next(t)
	assert.Equal(t, "changed", replayed["event"])
	assert.Contains(t, replayed["data"], "setCell\tA1\t3")
}

func TestFeedResetWhenHorizonGone(t *testing.T) {
	h := newHandler(t, map[string]string{"a.tsvt": "1\n"}, DocumentPlaneOnly)
	server := httptest.NewServer(h)
	defer server.Close()
	// An ID far below the retained window (which is empty) forces a reset.
	session := openSSE(t, server.URL, "999")
	defer session.close()
	event := session.next(t)
	assert.Equal(t, "reset", event["event"])
	assert.Contains(t, event["data"], "#.rev\t"+revision(t, "1\n"))
}

func TestPutBroadcastsReset(t *testing.T) {
	h := newHandler(t, map[string]string{"a.tsvt": "1\n"}, DocumentPlaneOnly)
	server := httptest.NewServer(h)
	defer server.Close()
	session := openSSE(t, server.URL, "")
	defer session.close()

	req, err := http.NewRequest(http.MethodPut, server.URL+"/a.tsvt", strings.NewReader("9\n"))
	require.NoError(t, err)
	req.Header.Set("Content-Type", TypeDoc)
	req.Header.Set("If-Match", etag(t, "1\n"))
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	_ = resp.Body.Close()

	event := session.next(t)
	assert.Equal(t, "reset", event["event"])
	assert.Contains(t, event["data"], "#.rev\t"+revision(t, "9\n"))
}

func TestDeleteBroadcastsDeletedAndEndsStream(t *testing.T) {
	h := newHandler(t, map[string]string{"a.tsvt": "1\n"}, DocumentPlaneOnly)
	server := httptest.NewServer(h)
	defer server.Close()
	session := openSSE(t, server.URL, "")
	defer session.close()

	req, err := http.NewRequest(http.MethodDelete, server.URL+"/a.tsvt", nil)
	require.NoError(t, err)
	req.Header.Set("If-Match", etag(t, "1\n"))
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	require.Equal(t, http.StatusNoContent, resp.StatusCode)
	_ = resp.Body.Close()

	event := session.next(t)
	assert.Equal(t, "deleted", event["event"])
	rest, err := io.ReadAll(session.resp.Body)
	require.NoError(t, err)
	assert.Empty(t, string(rest))
}

func TestHubRingOverflowForcesReset(t *testing.T) {
	h := newHub()
	for i := range ringCap + 10 {
		h.broadcast("doc", eventChanged, "n"+strconv.Itoa(i))
	}
	// A resume point below the retained window resets.
	sub := h.subscribe("doc", at(h, 1))
	defer sub.cancel()
	assert.True(t, sub.isReset)
	// A resume point inside the window replays exactly the tail.
	tail := h.subscribe("doc", at(h, ringCap+5))
	defer tail.cancel()
	assert.False(t, tail.isReset)
	assert.Len(t, tail.replay, 5)
}

// TestHubFreshSubscriberGetsNoBacklog pins that a subscriber with no resume
// point receives only what happens next: it has just fetched the document, so
// replaying the retained journal would hand it history it already has.
func TestHubFreshSubscriberGetsNoBacklog(t *testing.T) {
	h := newHub()
	for i := range 5 {
		h.broadcast("doc", eventChanged, "n"+strconv.Itoa(i))
	}
	sub := h.subscribe("doc", "")
	defer sub.cancel()
	assert.Empty(t, sub.replay)
	assert.False(t, sub.isReset)
}

// TestHubJournalIsBoundedByBytes pins the size bound: an event carries the
// request body it came from, so a count-only bound would let a few large
// batches pin the journal and flood the next subscriber.
func TestHubJournalIsBoundedByBytes(t *testing.T) {
	h := newHub()
	big := strings.Repeat("x", int(ringBytes)/2)
	for range 10 {
		h.broadcast("doc", eventChanged, big)
	}
	h.mu.Lock()
	retained, events := h.docs["doc"].bytes, len(h.docs["doc"].ring)
	h.mu.Unlock()
	assert.LessOrEqual(t, int(retained), int(ringBytes), "the journal stays within its byte bound")
	assert.Less(t, events, 10, "the oldest events were dropped")
}

func TestHubRetainsTheNewestEvent(t *testing.T) {
	h := newHub()
	h.broadcast("doc", eventChanged, strings.Repeat("x", int(ringBytes)*2))
	h.mu.Lock()
	events := len(h.docs["doc"].ring)
	h.mu.Unlock()
	assert.Equal(t, 1, events, "an oversize event is still the one a live subscriber needs")
}

func TestHubResumeBeyondSequenceForcesReset(t *testing.T) {
	h := newHub()
	h.broadcast("doc", eventChanged, "x")
	sub := h.subscribe("doc", at(h, 99))
	defer sub.cancel()
	assert.True(t, sub.isReset)
}

func TestHubDropsSaturatedSubscriber(t *testing.T) {
	h := newHub()
	sub := h.subscribe("doc", "")
	for i := range subCap + 1 {
		h.broadcast("doc", eventChanged, "n"+strconv.Itoa(i))
	}
	// The channel was closed on saturation: draining ends with a closed read.
	seen := 0
	for range sub.live {
		seen++
	}
	assert.Equal(t, subCap, seen)
	// Later broadcasts don't panic, before and after a cancel, which is a no-op.
	h.broadcast("doc", eventChanged, "between")
	sub.cancel()
	h.broadcast("doc", eventChanged, "after")
}

// at is a position in the journal of "doc", as a client sends it.
func at(h *hub, seq int64) resumePoint {
	return resumePoint(eventID{journal: h.docs["doc"].journal, seq: seq}.String())
}

// TestHubResumeAtTheEdges covers the first and the last position that a journal can
// serve, and the ones next to them.
func TestHubResumeAtTheEdges(t *testing.T) {
	h := newHub()
	for i := range ringCap + 10 {
		h.broadcast("doc", eventChanged, "n"+strconv.Itoa(i))
	}
	for seq, want := range map[int64]int{9: -1, 10: ringCap, 11: ringCap - 1, ringCap + 10: 0, ringCap + 11: -1, -1: -1} {
		sub := h.subscribe("doc", at(h, seq))
		assert.Equal(t, want < 0, sub.isReset, seq)
		assert.Len(t, sub.replay, max(want, 0), seq)
	}
}

// TestHubResumeFromAnotherJournalForcesReset: after a restart, or for a document that
// was deleted and made again, the same number names another change.
func TestHubResumeFromAnotherJournalForcesReset(t *testing.T) {
	before, after := newHub(), newHub()
	for _, h := range []*hub{before, after} {
		h.broadcast("doc", eventChanged, "one")
		h.broadcast("doc", eventChanged, "two")
	}
	for _, last := range []resumePoint{at(before, 1), "1", "x", "-", "-1", "x-y"} {
		sub := after.subscribe("doc", last)
		assert.True(t, sub.isReset, last)
		assert.Empty(t, sub.replay, last)
	}
	first := at(after, 1)
	after.end("doc")
	after.broadcast("doc", eventChanged, "other")
	assert.True(t, after.subscribe("doc", first).isReset)
}

// TestHubForgetsAnIdleFeed: a feed with no event and no subscriber costs nothing.
func TestHubForgetsAnIdleFeed(t *testing.T) {
	h := newHub()
	one, two := h.subscribe("doc", ""), h.subscribe("doc", "")
	one.cancel()
	assert.Len(t, h.docs, 1, "the second subscriber still holds the feed")
	two.cancel()
	assert.Empty(t, h.docs)

	h.broadcast("doc", eventChanged, "x")
	h.subscribe("doc", "").cancel()
	assert.Len(t, h.docs, 1, "the journal still serves a reconnect")
}

// TestHubCancelLeavesTheNextFeedAlone: a late cancel for a deleted document does not
// remove the feed of a new document with the same name.
func TestHubCancelLeavesTheNextFeedAlone(t *testing.T) {
	h := newHub()
	old := h.subscribe("doc", "")
	h.end("doc")
	next := h.subscribe("doc", "")
	old.cancel()
	h.broadcast("doc", eventChanged, "x")
	assert.Equal(t, "x", (<-next.live).data)
}

// plainWriter is a ResponseWriter with no Flush support.
type plainWriter struct{}

func (plainWriter) Header() http.Header         { return http.Header{} }
func (plainWriter) Write(b []byte) (int, error) { return len(b), nil }
func (plainWriter) WriteHeader(int)             {}
func TestFlusherOfPlainWriterIsNoOp(t *testing.T) {
	t.Parallel()
	flusherOf(plainWriter{})()
}

func TestStreamLiveEndsOnClosedChannel(t *testing.T) {
	t.Parallel()
	ch := make(chan feedEvent)
	close(ch)
	streamLive(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/x", nil), ch, func() {})
}

func TestSplitDataLinesKeepsUnterminatedTail(t *testing.T) {
	assert.Equal(t, []string{"a", "b"}, splitDataLines(feedData("a\nb")))
	assert.Equal(t, []string{"a", "b"}, splitDataLines(feedData("a\nb\n")))
	assert.Equal(t, []string{"a", "b", "", "c"}, splitDataLines(feedData("a\r\nb\n\nc\r\n")))
	assert.Equal(t, []string{"a event: x"}, splitDataLines(feedData("a\revent: x")), "a CR cannot end a line")
	assert.Empty(t, splitDataLines(feedData("")))
}

func TestWriteEventOmitsZeroID(t *testing.T) {
	rec := httptest.NewRecorder()
	writeEvent(rec, feedEvent{name: eventReset, data: "x"})
	assert.False(t, strings.Contains(rec.Body.String(), "id:"))
}

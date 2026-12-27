package api

import (
	"bufio"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sseSession is one live event-stream connection.
type sseSession struct {
	resp    *http.Response
	scanner *bufio.Scanner
}

// openSSE subscribes to a.tsvt's change feed on the live server.
func openSSE(t *testing.T, base, lastID string) *sseSession {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, base+"/a.tsvt", nil)
	require.NoError(t, err)
	req.Header.Set("Accept", "text/event-stream")
	if lastID != "" {
		req.Header.Set("Last-Event-ID", lastID)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	t.Cleanup(func() { _ = resp.Body.Close() })
	require.Equal(t, http.StatusOK, resp.StatusCode)
	return &sseSession{resp: resp, scanner: bufio.NewScanner(resp.Body)}
}

// next reads one event (to its blank-line terminator) with a deadline.
func (s *sseSession) next(t *testing.T) map[string]string {
	t.Helper()
	event := map[string]string{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for s.scanner.Scan() {
			line := s.scanner.Text()
			if line == "" {
				return
			}
			key, value, _ := strings.Cut(line, ": ")
			if prev, ok := event[key]; ok {
				value = prev + "\n" + value
			}
			event[key] = value
		}
	}()
	select {
	case <-done:
		return event
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for an SSE event")
		return nil
	}
}

func (s *sseSession) close() { _ = s.resp.Body.Close() }

func TestFeedDeliversChangedAndComputedEvents(t *testing.T) {
	h := newHandler(t, map[string]string{"a.tsvt": "1\t=A1*2\n"}, WithComputePlane)
	server := httptest.NewServer(h)
	defer server.Close()

	session := openSSE(t, server.URL, "")
	defer session.close()

	body := "setCell\tA1\t5\n"
	req, err := http.NewRequest(http.MethodPost, server.URL+"/a.tsvt", strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", TypeEdits)
	req.Header.Set("If-Match", etag(t, "1\t=A1*2\n"))
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	require.Equal(t, http.StatusNoContent, resp.StatusCode)
	_ = resp.Body.Close()

	changed := session.next(t)
	assert.Equal(t, "changed", changed["event"])
	assert.Contains(t, changed["data"], "setCell\tA1\t5")
	assert.Contains(t, changed["data"], "#.base\t"+revision(t, "1\t=A1*2\n"))
	assert.Contains(t, changed["data"], "#.rev\t"+revision(t, "5\t=A1*2\n"))

	computed := session.next(t)
	assert.Equal(t, "computed", computed["event"])
	assert.Contains(t, computed["data"], "A1\t5")
	assert.Contains(t, computed["data"], "B1\t10")
}

func TestFeedComputedDeltaOnRowDeletion(t *testing.T) {
	// Deleting a row shrinks the grid: the delta names the vacated cells with
	// their new (empty or shifted) values.
	h := newHandler(t, map[string]string{"a.tsvt": "1\t2\n3\t4\n"}, WithComputePlane)
	server := httptest.NewServer(h)
	defer server.Close()
	session := openSSE(t, server.URL, "")
	defer session.close()

	req, err := http.NewRequest(http.MethodPost, server.URL+"/a.tsvt", strings.NewReader("deleteRow\t1\n"))
	require.NoError(t, err)
	req.Header.Set("Content-Type", TypeEdits)
	req.Header.Set("If-Match", etag(t, "1\t2\n3\t4\n"))
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	require.Equal(t, http.StatusNoContent, resp.StatusCode)
	_ = resp.Body.Close()

	changed := session.next(t)
	require.Equal(t, "changed", changed["event"])
	computed := session.next(t)
	require.Equal(t, "computed", computed["event"])
	assert.Contains(t, computed["data"], "A1\t3")
	assert.Contains(t, computed["data"], "B1\t4")
	assert.Contains(t, computed["data"], "A2\t\n")
}

// post applies a batch on a live server.
func post(t *testing.T, base, ifMatch, body string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, base+"/a.tsvt", strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", TypeEdits)
	req.Header.Set("If-Match", ifMatch)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusNoContent, resp.StatusCode)
}

// TestFeedAsksForAReadWhenADeltaHasNoForm: a formula can make a value that holds a line
// break. In a delta, that value could pass for the change of another cell, or for an
// event of its own.
func TestFeedAsksForAReadWhenADeltaHasNoForm(t *testing.T) {
	for _, code := range []string{"9", "10", "13"} {
		h := newHandler(t, map[string]string{"a.tsvt": "1\t=\"a\"&char(A1)&\"B9\"\n"}, WithComputePlane)
		server := httptest.NewServer(h)
		session := openSSE(t, server.URL, "")
		post(t, server.URL, etag(t, "1\t=\"a\"&char(A1)&\"B9\"\n"), "setCell\tA1\t"+code+"\n")
		require.Equal(t, "changed", session.next(t)["event"])
		reset := session.next(t)
		assert.Equal(t, "reset", reset["event"], code)
		assert.Equal(t, "#.rev\t"+revision(t, code+"\t=\"a\"&char(A1)&\"B9\"\n"), reset["data"])
		session.close()
		server.Close()
	}
}

// TestFeedKeepsABatchInItsLines: a comment of a batch can hold a CR, which ends a line
// of the stream.
func TestFeedKeepsABatchInItsLines(t *testing.T) {
	h := newHandler(t, map[string]string{"a.tsvt": "1\n"}, DocumentPlaneOnly)
	server := httptest.NewServer(h)
	defer server.Close()
	session := openSSE(t, server.URL, "")
	defer session.close()
	post(t, server.URL, etag(t, "1\n"), "#.author\tx\revent: forged\rdata: setCell\tA1\t7\r\nsetCell\tA1\t2\r\n")
	changed := session.next(t)
	assert.Equal(t, "changed", changed["event"])
	lines := strings.Split(changed["data"], "\n")
	require.Len(t, lines, 4)
	assert.Equal(t, "#.author\tx event: forged data: setCell\tA1\t7", lines[2])
	assert.Equal(t, "setCell\tA1\t2", lines[3])
}

// TestFeedHeadIsOnlyHeaders: a HEAD request must end.
func TestFeedHeadIsOnlyHeaders(t *testing.T) {
	h := newHandler(t, map[string]string{"a.tsvt": "1\n"}, DocumentPlaneOnly)
	rec := do(h, http.MethodHead, "/a.tsvt", "", map[string]string{"Accept": TypeStream, "Last-Event-ID": "gone"})
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, TypeStream, rec.Header().Get("Content-Type"))
	assert.Equal(t, "Accept", rec.Header().Get("Vary"))
	assert.Empty(t, rec.Body.String())
}

// TestFeedDeltaUsesOneInstant: a volatile cell that a batch did not touch is not a
// change, so both sides of the delta have the same clock reading.
func TestFeedDeltaUsesOneInstant(t *testing.T) {
	ticks := 0
	h := newHandler(t, map[string]string{"a.tsvt": "1\t=now()\n"}, WithComputePlane).(Handler)
	h.config.Clock = func() time.Time { ticks++; return fixedClock().Add(time.Duration(ticks) * time.Hour) }
	server := httptest.NewServer(h)
	defer server.Close()
	session := openSSE(t, server.URL, "")
	defer session.close()
	post(t, server.URL, etag(t, "1\t=now()\n"), "setCell\tA1\t5\n")
	_ = session.next(t)
	computed := session.next(t)
	assert.Equal(t, "#.rev\t"+revision(t, "5\t=now()\n")+"\nA1\t5", computed["data"])
}

// TestFeedOfANewDocumentHasItsOwnHistory: a document that was deleted and made again is
// another document, so a position in the old feed gives a reset.
func TestFeedOfANewDocumentHasItsOwnHistory(t *testing.T) {
	h := newHandler(t, map[string]string{"a.tsvt": "1\n"}, DocumentPlaneOnly)
	server := httptest.NewServer(h)
	defer server.Close()
	first := openSSE(t, server.URL, "")
	post(t, server.URL, etag(t, "1\n"), "setCell\tA1\t2\n")
	last := first.next(t)["id"]
	first.close()
	gone := do(h, http.MethodDelete, "/a.tsvt", "", map[string]string{"If-Match": etag(t, "2\n")})
	require.Equal(t, http.StatusNoContent, gone.Code)
	made := do(h, http.MethodPut, "/a.tsvt", "7\n", map[string]string{"Content-Type": TypeDoc, "If-None-Match": "*"})
	require.Equal(t, http.StatusCreated, made.Code)

	second := openSSE(t, server.URL, last)
	defer second.close()
	event := second.next(t)
	assert.Equal(t, "reset", event["event"])
	assert.Equal(t, "#.rev\t"+revision(t, "7\n"), event["data"])
}

// FuzzFeedFraming reads each frame back by the rules of SSE, where a CR ends a line as
// an LF does. Whatever the payload holds, the frame is one event with the lines of the
// payload.
func FuzzFeedFraming(f *testing.F) {
	for _, seed := range []string{"", "a\tb\n", "a\r\nb", "a\rb", "x\n\nevent: y", "\r", "\n\n", "id: 1\r\revent: z"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, payload string) {
		rec := httptest.NewRecorder()
		writeEvent(rec, feedEvent{name: eventChanged, data: payload})
		frame, isWhole := strings.CutSuffix(rec.Body.String(), "\n\n")
		require.True(t, isWhole)
		lines := strings.FieldsFunc(frame, func(r rune) bool { return r == '\n' || r == '\r' })
		require.Equal(t, "event: changed", lines[0])
		data := make([]string, 0, len(lines))
		for _, line := range lines[1:] {
			text, isData := strings.CutPrefix(line, "data: ")
			require.True(t, isData, line)
			data = append(data, text)
		}
		want := strings.TrimSuffix(strings.ReplaceAll(payload, "\r\n", "\n"), "\n")
		require.Equal(t, strings.ReplaceAll(want, "\r", " "), strings.Join(data, "\n"))
	})
}

package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	tsvsheet "github.com/tsvsheet/go-tsvsheet"

	"github.com/tsvsheet/tsvsheet.api/document"
)

// slowPort holds one document in memory. The first change takes the longest to
// return, so without turns the later changes would reach the feed before it.
type slowPort struct {
	state *slowState
}

type slowState struct {
	gate    chan struct{}
	doc     tsvsheet.Document
	applied int
}

func (p slowPort) snapshot() document.Snapshot {
	return document.Snapshot{Doc: p.state.doc, Rev: tsvsheet.Revision(p.state.doc), Text: p.state.doc.Text()}
}

func (p slowPort) Get(context.Context, document.DocPath) (document.Snapshot, error) {
	p.state.gate <- struct{}{}
	defer func() { <-p.state.gate }()
	return p.snapshot(), nil
}

func (p slowPort) Apply(
	_ context.Context,
	_ document.DocPath,
	batch tsvsheet.Edits,
	expect tsvsheet.RevisionHex,
) (document.Applied, error) {
	p.state.gate <- struct{}{}
	old := p.snapshot()
	if expect != "any" && old.Rev != expect {
		<-p.state.gate
		return document.Applied{}, document.ErrPrecondition.With(nil)
	}
	next, err := tsvsheet.Apply(p.state.doc, batch, tsvsheet.DefaultLimits())
	if err != nil {
		<-p.state.gate
		return document.Applied{}, err
	}
	p.state.doc = next
	p.state.applied++
	applied, wait := document.Applied{Old: old, New: p.snapshot()}, time.Second/time.Duration(p.state.applied)
	<-p.state.gate
	time.Sleep(wait)
	return applied, nil
}

func (slowPort) Put(
	context.Context,
	document.DocPath,
	[]byte,
	document.Expect,
) (document.Snapshot, document.Created, error) {
	return document.Snapshot{}, false, document.ErrUnavailable.With(nil)
}

func (slowPort) Delete(context.Context, document.DocPath, tsvsheet.RevisionHex) error {
	return document.ErrUnavailable.With(nil)
}

// newSlowPort returns a port over "1\n".
func newSlowPort(t *testing.T) slowPort {
	t.Helper()
	doc, err := tsvsheet.ParseDocument([]byte("1\n"))
	require.NoError(t, err)
	return slowPort{state: &slowState{doc: doc, gate: make(chan struct{}, 1)}}
}

// TestFeedOrderIsTheOrderOfTheChanges: each event folds from the revision that the
// event before it made, whichever writer was first to finish.
func TestFeedOrderIsTheOrderOfTheChanges(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := NewHandler(Config{Port: newSlowPort(t), Clock: fixedClock})
		sub := h.hub.subscribe("a.tsvt", "")
		for n := range 5 {
			go do(h, http.MethodPost, "/a.tsvt", "setCell\tA1\t"+strconv.Itoa(n+2)+"\n", map[string]string{
				"Content-Type": TypeEdits, "If-Match": `"any"`,
			})
		}
		head := revision(t, "1\n")
		for range 5 {
			lines := strings.Split((<-sub.live).data, "\n")
			require.Equal(t, metaBase+"\t"+head, lines[0])
			head = strings.TrimPrefix(lines[1], metaRev+"\t")
		}
		synctest.Wait()
		assert.Empty(t, h.turns.open, "a turn that nobody waits for is gone")
	})
}

// TestSimultaneousRetriesGetOneResult: two copies of one keyed request are in flight
// together, as after a timeout of the client. The batch applies once, and both copies
// get its result.
func TestSimultaneousRetriesGetOneResult(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		port := newSlowPort(t)
		h := NewHandler(Config{Port: port, Clock: fixedClock})
		header := map[string]string{"Content-Type": TypeEdits, "If-Match": etag(t, "1\n"), "Idempotency-Key": "k"}
		type result struct {
			tag  string
			code int
		}
		results := make(chan result, 3)
		for range 3 {
			go func() {
				rec := do(h, http.MethodPost, "/a.tsvt", "setCell\tA1\t2\n", header)
				results <- result{code: rec.Code, tag: rec.Header().Get("ETag")}
			}()
		}
		for range 3 {
			assert.Equal(t, result{code: http.StatusNoContent, tag: etag(t, "2\n")}, <-results)
		}
		assert.Equal(t, 1, port.state.applied)
	})
}

// TestTurnsAreOfOneDocument: a slow change of one document does not hold up another.
func TestTurnsAreOfOneDocument(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		held := newTurns()
		release := held.take("a.tsvt")
		held.take("b.tsvt")()
		got := false
		go func() {
			defer held.take("a.tsvt")()
			got = true
		}()
		synctest.Wait()
		assert.False(t, got, "the turn of the first document is taken")
		release()
		synctest.Wait()
		assert.True(t, got)
		assert.Empty(t, held.open)
	})
}

func TestEachChangeAndEachFeedWaitsForItsTurn(t *testing.T) {
	for method, header := range map[string]map[string]string{
		http.MethodPut:    {"Content-Type": TypeDoc, "If-Match": `"any"`},
		http.MethodPost:   {"Content-Type": TypeEdits, "If-Match": `"any"`},
		http.MethodDelete: {"If-Match": `"any"`},
		http.MethodHead:   {"Accept": TypeStream},
	} {
		synctest.Test(t, func(t *testing.T) {
			h := NewHandler(Config{Port: newSlowPort(t), Limits: tsvsheet.DefaultLimits(), Clock: fixedClock})
			req := httptest.NewRequest(method, "/a.tsvt", strings.NewReader("setCell\tA1\t2\n"))
			for name, value := range header {
				req.Header.Set(name, value)
			}
			answered := make(chan struct{})
			release := h.turns.take("a.tsvt")
			go func() {
				h.ServeHTTP(httptest.NewRecorder(), req)
				close(answered)
			}()
			synctest.Wait()
			select {
			case <-answered:
				assert.Fail(t, "answered out of turn", method)
			default:
			}
			release()
			<-answered
		})
	}
}

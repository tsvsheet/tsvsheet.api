// White-box tests for the feed hub's saturation behaviour, the SSE plumbing's
// degenerate writers, and the replay cache's bound — edges a black-box HTTP
// client cannot reach deterministically.
package api

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	tsvsheet "github.com/tsvsheet/go-tsvsheet"
)

// TestReplayCacheDropsTheOldest: a full cache forgets one result, and it is the one
// that a client is least likely to ask for again.
func TestReplayCacheDropsTheOldest(t *testing.T) {
	cache := newReplayCache()
	keyOf := func(n int) digest { return replayKey("doc", idempotencyKey(strconv.Itoa(n))) }
	for n := range replayCap + 1 {
		cache.add(keyOf(n), replayOutcome{rev: tsvsheet.RevisionHex(strconv.Itoa(n))})
	}
	_, held := cache.find(keyOf(0))
	assert.False(t, held, "the oldest result made room")
	for _, n := range []int{1, replayCap} {
		outcome, ok := cache.find(keyOf(n))
		assert.True(t, ok, n)
		assert.Equal(t, strconv.Itoa(n), string(outcome.rev))
	}
	assert.Len(t, cache.seen, replayCap)
	assert.Len(t, cache.order, replayCap)
}

func TestRememberWithoutKeyIsNoOp(t *testing.T) {
	handler := NewHandler(Config{})
	handler.remember(httptest.NewRequest(http.MethodPost, "/doc", nil), "doc", "r", []byte("body"))
	assert.Empty(t, handler.replay.seen)
}

func TestARetryGetsTheResultAndNothingElse(t *testing.T) {
	port := newSlowPort(t)
	h := NewHandler(Config{Port: port, Clock: fixedClock})
	header := map[string]string{"Content-Type": TypeEdits, "If-Match": `"any"`, "Idempotency-Key": "k"}
	for range 2 {
		rec := do(h, http.MethodPost, "/a.tsvt", "setCell\tA1\t2\n", header)
		assert.Equal(t, http.StatusNoContent, rec.Code)
		assert.Equal(t, etag(t, "2\n"), rec.Header().Get("ETag"))
		assert.Empty(t, rec.Body.String())
	}
	assert.Equal(t, 1, port.state.applied)
}

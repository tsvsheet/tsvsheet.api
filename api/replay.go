// Idempotency-Key replay: a retried batch returns its original result instead
// of re-applying or failing a now-stale precondition.
package api

import (
	"crypto/sha256"
	"net/http"
	"sync"

	tsvsheet "github.com/tsvsheet/go-tsvsheet"

	"github.com/tsvsheet/tsvsheet.api/document"
)

// digest is a SHA-256 sum.
type digest [sha256.Size]byte

// replayOutcome is what one Idempotency-Key produced: the revision it left
// behind and a digest of the batch it was used for.
type replayOutcome struct {
	rev  tsvsheet.RevisionHex
	body digest
}

// replayCache holds the results of the newest keyed batches. When it is full, the
// oldest result makes room: a retry after that is a new request, and its stale
// revision refuses it.
type replayCache struct {
	seen  map[digest]replayOutcome
	order []digest
	mu    sync.Mutex
}

// replayCap bounds the cache.
const replayCap = 1024

// newReplayCache builds an empty cache.
func newReplayCache() *replayCache { return &replayCache{seen: map[digest]replayOutcome{}} }

// find returns the result of a key.
func (c *replayCache) find(key digest) (replayOutcome, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	outcome, ok := c.seen[key]
	return outcome, ok
}

// add records the result of a key that the cache does not hold.
func (c *replayCache) add(key digest, outcome replayOutcome) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.order) == replayCap {
		delete(c.seen, c.order[0])
		c.order = c.order[1:]
	}
	c.order = append(c.order, key)
	c.seen[key] = outcome
}

// replayed answers a remembered key with its original outcome, or refuses the
// key when it was first used for a different batch. A replay must be a repeat
// of the same request: answering a *new* batch with an old result would drop
// the edit and report success the client could not detect —
// TestIdempotencyKeyRefusesADifferentBatch asserts the refusal.
func (handler Handler) replayed(w http.ResponseWriter, r *http.Request, doc document.DocPath, body []byte) bool {
	key := r.Header.Get("Idempotency-Key")
	if key == "" {
		return false
	}
	prior, ok := handler.replay.find(replayKey(doc, idempotencyKey(key)))
	if !ok {
		return false
	}
	if prior.body != sha256.Sum256(body) {
		writeProblem(
			w,
			http.StatusUnprocessableEntity,
			problemBadRequest,
			"idempotency key reused for a different batch",
		)
		return true
	}
	w.Header().Set("ETag", quote(prior.rev))
	w.WriteHeader(http.StatusNoContent)
	return true
}

// idempotencyKey is a client-supplied retry key.
type idempotencyKey string

// replayKey scopes a key to its document, so one client's key on one sheet
// does not answer a request against another —
// TestIdempotencyKeyIsScopedToItsDocument asserts it. The digest bounds what a
// long key costs.
func replayKey(doc document.DocPath, key idempotencyKey) digest {
	return sha256.Sum256([]byte(string(doc) + "\x00" + string(key)))
}

// remember records a successful application under its Idempotency-Key.
func (handler Handler) remember(r *http.Request, doc document.DocPath, rev tsvsheet.RevisionHex, body []byte) {
	key := r.Header.Get("Idempotency-Key")
	if key == "" {
		return
	}
	handler.replay.add(replayKey(doc, idempotencyKey(key)), replayOutcome{rev: rev, body: sha256.Sum256(body)})
}

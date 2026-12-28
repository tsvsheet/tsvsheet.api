package api

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAFeedThatEndsLeavesNoSubscriber(t *testing.T) {
	h := NewHandler(Config{Port: newSlowPort(t), Clock: fixedClock})
	rec := do(h, http.MethodHead, "/a.tsvt", "", map[string]string{"Accept": TypeStream})
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Empty(t, h.hub.docs, "a feed without a subscriber or a journal is gone")
}

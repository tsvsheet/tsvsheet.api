package server_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tsvsheet/tsvsheet.api/server"
)

func TestRequireLoopback(t *testing.T) {
	t.Parallel()
	for address, want := range map[server.Address]error{
		"127.0.0.1:0":    nil,
		"127.8.8.8:80":   nil,
		"[::1]:80":       nil,
		"localhost:80":   nil,
		"LOCALHOST:80":   nil,
		"no-port":        server.ErrAddress,
		"":               server.ErrAddress,
		":8787":          server.ErrExposed,
		"0.0.0.0:80":     server.ErrExposed,
		"[::]:80":        server.ErrExposed,
		"192.168.1.2:80": server.ErrExposed,
		"example.com:80": server.ErrExposed,
	} {
		require.ErrorIs(t, server.RequireLoopback(address), want, address)
	}
}

// TestRefusalsHaveTheirSentinels names the two errors, so a caller can tell a typing
// mistake from an address that other computers can reach.
func TestRefusalsHaveTheirSentinels(t *testing.T) {
	t.Parallel()
	assert.ErrorIs(t, server.RequireLoopback("no-port"), server.ErrAddress)
	assert.ErrorIs(t, server.RequireLoopback(":80"), server.ErrExposed)
}

// TestLoopbackOnlyChecksTheHostHeader: a page that points its own name at this computer
// sends that name.
func TestLoopbackOnlyChecksTheHostHeader(t *testing.T) {
	t.Parallel()
	served := 0
	h := server.LoopbackOnly(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { served++ }))
	for host, want := range map[string]int{
		"localhost":             http.StatusOK,
		"localhost:8787":        http.StatusOK,
		"127.0.0.1:8787":        http.StatusOK,
		"[::1]":                 http.StatusOK,
		"[::1]:8787":            http.StatusOK,
		"":                      http.StatusMisdirectedRequest,
		"evil.example":          http.StatusMisdirectedRequest,
		"evil.example:8787":     http.StatusMisdirectedRequest,
		"localhost.evil:8787":   http.StatusMisdirectedRequest,
		"127.0.0.1.evil.com:80": http.StatusMisdirectedRequest,
	} {
		before := served
		req := httptest.NewRequest(http.MethodGet, "/a.tsvt", nil)
		req.Host = host
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		assert.Equal(t, want, rec.Code, host)
		assert.Equal(t, want == http.StatusOK, served > before, host)
	}
}

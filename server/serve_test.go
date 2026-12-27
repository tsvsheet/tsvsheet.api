package server_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tsvsheet/tsvsheet.api/server"
)

// memory is a listener whose connections are pipes, so a test needs no port and runs
// on the clock of its bubble.
type memory struct {
	conns  chan net.Conn
	closed chan struct{}
	fault  chan error
}

func newMemory() memory {
	return memory{conns: make(chan net.Conn), closed: make(chan struct{}), fault: make(chan error, 1)}
}

func (m memory) Accept() (net.Conn, error) {
	select {
	case conn := <-m.conns:
		return conn, nil
	case err := <-m.fault:
		return nil, err
	case <-m.closed:
		return nil, net.ErrClosed
	}
}

func (m memory) Close() error   { close(m.closed); return nil }
func (m memory) Addr() net.Addr { return &net.TCPAddr{} }

// client returns a client that connects to the listener.
func (m memory) client() *http.Client {
	return &http.Client{Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			ours, theirs := net.Pipe()
			m.conns <- theirs
			return ours, nil
		},
	}}
}

// outcome is what a client got.
type outcome struct {
	err  error
	body string
}

// get asks for "/" in the background.
func (m memory) get() chan outcome {
	got := make(chan outcome, 1)
	go func() {
		resp, err := m.client().Get("http://localhost/")
		if err != nil {
			got <- outcome{err: err}
			return
		}
		body, err := io.ReadAll(resp.Body)
		got <- outcome{body: string(body), err: errors.Join(err, resp.Body.Close())}
	}()
	return got
}

// start serves a handler in the background.
func start(ctx context.Context, m memory, h http.HandlerFunc) chan error {
	done := make(chan error, 1)
	go func() { done <- server.Serve(ctx, m, h) }()
	return done
}

// TestStopLetsARequestFinish is V1: the client gets its answer, and the stop is clean.
func TestStopLetsARequestFinish(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, stop := context.WithCancel(t.Context())
		m := newMemory()
		done := start(ctx, m, func(w http.ResponseWriter, _ *http.Request) {
			time.Sleep(4 * time.Second)
			_, _ = io.WriteString(w, "done")
		})
		got := m.get()
		synctest.Wait()
		stop()
		answer := <-got
		require.NoError(t, answer.err)
		assert.Equal(t, "done", answer.body)
		require.NoError(t, <-done)
		_, open := <-m.closed
		assert.False(t, open, "V4: the listener is closed")
	})
}

// TestStopEndsAFeed is V2: a request that waits on its context ends at once.
func TestStopEndsAFeed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, stop := context.WithCancel(t.Context())
		m := newMemory()
		done := start(ctx, m, func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
		got := m.get()
		synctest.Wait()
		begun := time.Now()
		stop()
		require.NoError(t, <-done)
		require.NoError(t, (<-got).err)
		assert.Less(t, time.Since(begun), time.Second)
	})
}

// TestStopGivesUpOnAStuckRequest is the rest of V1: the wait has an end.
func TestStopGivesUpOnAStuckRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, stop := context.WithCancel(t.Context())
		m := newMemory()
		done := start(ctx, m, func(http.ResponseWriter, *http.Request) { time.Sleep(time.Minute) })
		got := m.get()
		synctest.Wait()
		begun := time.Now()
		stop()
		require.ErrorIs(t, <-done, context.DeadlineExceeded)
		assert.Equal(t, 5*time.Second, time.Since(begun))
		require.Error(t, (<-got).err, "the connection is closed")
		time.Sleep(time.Minute) // let the handler return
	})
}

// TestServeReturnsTheFaultOfTheListener is V3.
func TestServeReturnsTheFaultOfTheListener(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, fault := newMemory(), errors.New("no more files")
		m.fault <- fault
		require.ErrorIs(t, server.Serve(t.Context(), m, http.NotFoundHandler()), fault)
		_, open := <-m.closed
		assert.False(t, open, "V4: the listener is closed")
	})
}

// TestServeAfterTheStop: a context that ended before the start serves nothing.
func TestServeAfterTheStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, stop := context.WithCancel(t.Context())
		stop()
		m := newMemory()
		require.NoError(t, server.Serve(ctx, m, http.NotFoundHandler()))
	})
}

// TestSlowHeadersEndTheConnection: a client that sends no request gives its
// connection back.
func TestSlowHeadersEndTheConnection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, stop := context.WithCancel(t.Context())
		m := newMemory()
		done := start(ctx, m, func(http.ResponseWriter, *http.Request) {})
		ours, theirs := net.Pipe()
		m.conns <- theirs
		begun := time.Now()
		_, err := io.ReadAll(ours)
		require.NoError(t, err)
		assert.Equal(t, 10*time.Second, time.Since(begun))
		stop()
		require.NoError(t, <-done)
	})
}

package server

import (
	"context"
	"errors"
	"net"
	"net/http"
	"time"
)

const (
	// headerTimeout is the longest time that a client can take to send its headers.
	headerTimeout = 10 * time.Second
	// shutdownTimeout is the longest time that a stop waits for the open requests.
	shutdownTimeout = 5 * time.Second
)

// Serve answers requests from a listener until the context ends, and then stops.
//
// Contract:
//   - V1: a stop lets each open request finish, and returns nil. After 5 seconds it
//     closes the requests that are left, and returns an error.
//   - V2: the context of each request ends with ctx, so a change feed ends at once.
//   - V3: any other end returns the error of the listener.
//   - V4: Serve closes the listener.
func Serve(ctx context.Context, listener net.Listener, handler http.Handler) error {
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: headerTimeout,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	stopped := make(chan error, 1)
	release := context.AfterFunc(ctx, func() {
		limit, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
		defer cancel()
		err := srv.Shutdown(limit)
		if err != nil {
			_ = srv.Close()
		}
		stopped <- err
	})
	err := srv.Serve(listener)
	if release() || !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return <-stopped
}

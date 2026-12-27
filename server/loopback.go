// Package server serves a handler on this computer only. The sheet API has no TLS and
// no authentication, so the bind address and the Host header are its whole defence.
package server

import (
	"net"
	"net/http"
	"strings"
)

// Address is a bind address: a host and a port.
type Address string

// RequireLoopback returns an error for an address that other computers can reach
// (ErrExposed), or that is not a host and a port (ErrAddress).
func RequireLoopback(address Address) error {
	name, _, err := net.SplitHostPort(string(address))
	if err != nil {
		return ErrAddress.With(err, "addr", string(address))
	}
	if !host(name).isLoopback() {
		return ErrExposed.With(nil, "addr", string(address))
	}
	return nil
}

// host is a host name or an IP address, without a port.
type host string

// isLoopback reports whether the host is this computer.
func (h host) isLoopback() bool {
	return strings.EqualFold(string(h), "localhost") || net.ParseIP(string(h)).IsLoopback()
}

// LoopbackOnly refuses a request whose Host header does not name this computer, with
// the status 421. Put it in front of a server that has a loopback address. Do not use
// it behind a proxy that serves a public name.
//
// Why: a web page can point its own host name at 127.0.0.1. The browser then treats
// the server as part of that page, and the page can read and change each document.
// The Host header still holds the name of the page.
func LoopbackOnly(inner http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !hostOf(authority(r.Host)).isLoopback() {
			http.Error(w, "this server answers only to localhost", http.StatusMisdirectedRequest)
			return
		}
		inner.ServeHTTP(w, r)
	})
}

// authority is the value of a Host header: a host, with or without a port.
type authority string

// hostOf returns the host of an authority.
func hostOf(a authority) host {
	if name, _, err := net.SplitHostPort(string(a)); err == nil {
		return host(name)
	}
	return host(strings.TrimSuffix(strings.TrimPrefix(string(a), "["), "]"))
}

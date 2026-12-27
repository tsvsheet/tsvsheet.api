package server

import errs "github.com/gomatic/go-error"

const (
	// ErrAddress is a bind address that is not a host and a port.
	ErrAddress errs.Const = "invalid bind address"
	// ErrExposed is a bind address that other computers can reach.
	ErrExposed errs.Const = "refusing a non-loopback bind"
)

// Package cpython supplies the full CPython guest program for an explicitly isolated engine.
// It does not launch Python or provide a local execution fallback.
package cpython

import _ "embed"

// Source is the standalone Python 3.11+ guest program. Its nonce-free protocol is documented
// in README.md. The caller must launch it within a qualified isolation boundary, validate all
// frames, enforce resource limits externally, and keep supervisor credentials outside it.
//
//go:embed guest.py
var Source []byte

// Package httplimit holds the request body cap qooqd and qooq-watcher apply
// to their JSON endpoints, so the two daemons cannot drift apart.
//
// The cap is generous on purpose: the largest legitimate JSON body is a
// deploy spec with its env and mounts, or a manifest, which are kilobytes.
// It exists so an endless or enormous body is refused (413) instead of being
// decoded into memory. Streaming endpoints — image load and build in qooqd,
// source upload and webhooks in the watcher — have limits of their own and
// do not use this one.
package httplimit

import (
	"errors"
	"fmt"
	"net/http"
)

// MaxJSONBodyBytes is the largest request body a JSON endpoint reads.
const MaxJSONBodyBytes = 4 << 20 // 4 MiB

// Limit wraps r.Body so reading past MaxJSONBodyBytes fails with an error
// TooLarge recognises.
func Limit(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, MaxJSONBodyBytes)
}

// TooLarge reports whether err comes from reading past the cap.
func TooLarge(err error) bool {
	var mbe *http.MaxBytesError
	return errors.As(err, &mbe)
}

// ErrTooLarge is the message a 413 carries.
var ErrTooLarge = fmt.Errorf("request body is larger than %d bytes", MaxJSONBodyBytes)

// DecodeStatus is the status for a failed JSON decode: 413 when the body was
// over the cap, 400 otherwise.
func DecodeStatus(err error) int {
	if TooLarge(err) {
		return http.StatusRequestEntityTooLarge
	}
	return http.StatusBadRequest
}

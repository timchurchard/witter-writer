package server

import (
	"bytes"
	"errors"
	"io"
	"net/http"
)

func bytesReader(b []byte) io.ReadSeeker { return bytes.NewReader(b) }

// errTooLarge marks a request body over its limit; handlers answer 413.
var errTooLarge = errors.New("request body too large")

// bodyStatus is 413 for an over-limit body and 400 for any other bad body.
func bodyStatus(err error) int {
	var mb *http.MaxBytesError
	if errors.Is(err, errTooLarge) || errors.As(err, &mb) {
		return http.StatusRequestEntityTooLarge
	}
	return http.StatusBadRequest
}

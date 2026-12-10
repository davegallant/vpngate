package util

import (
	"errors"
	"time"

	"github.com/rs/zerolog/log"
)

// Retry calls fn up to attempts times, sleeping delay between failed
// attempts, and returns the last error. An error wrapped with Permanent
// is returned at once: retrying can't fix it.
func Retry(attempts int, delay time.Duration, fn func() error) error {
	var err error
	for i := 0; i < attempts; i++ {
		if err = fn(); err == nil || IsPermanent(err) {
			return err
		}
		// No point sleeping after the final attempt — hand the error
		// back immediately instead of waiting out one more delay.
		if i < attempts-1 {
			log.Error().Msgf("Retrying after %v. An error occurred: %s", delay, err)
			time.Sleep(delay)
		}
	}
	return err
}

// Permanent marks err as one that retrying can't fix (e.g. a 4xx
// response, or a body that doesn't parse), so Retry and reconnect loops
// give up on it straight away. It returns nil for a nil err.
func Permanent(err error) error {
	if err == nil {
		return nil
	}
	return &permanentError{err: err}
}

// IsPermanent reports whether err, or an error it wraps, was marked with
// Permanent.
func IsPermanent(err error) bool {
	var p *permanentError
	return errors.As(err, &p)
}

type permanentError struct{ err error }

func (p *permanentError) Error() string { return p.err.Error() }
func (p *permanentError) Unwrap() error { return p.err }

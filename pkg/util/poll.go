package util

import (
	"errors"
	"time"
)

// ErrTimeout is returned by Poll when timeout elapses first.
var ErrTimeout = errors.New("timed out")

// Poll calls check every interval until it reports done or returns an
// error, which Poll then returns. It returns ErrTimeout if timeout
// elapses first. check always runs at least once.
func Poll(timeout, interval time.Duration, check func() (done bool, err error)) error {
	deadline := time.Now().Add(timeout)
	for {
		done, err := check()
		if err != nil || done {
			return err
		}
		if time.Now().After(deadline) {
			return ErrTimeout
		}
		time.Sleep(interval)
	}
}

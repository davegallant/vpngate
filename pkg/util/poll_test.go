package util

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// TestPollDone returns nil once check reports done.
func TestPollDone(t *testing.T) {
	calls := 0
	err := Poll(time.Second, time.Millisecond, func() (bool, error) {
		calls++
		return calls == 3, nil
	})
	assert.NoError(t, err)
	assert.Equal(t, 3, calls)
}

// TestPollError stops at the first error check returns.
func TestPollError(t *testing.T) {
	want := errors.New("boom")
	err := Poll(time.Second, time.Millisecond, func() (bool, error) { return false, want })
	assert.Equal(t, want, err)
}

// TestPollTimeout returns ErrTimeout when check never finishes.
func TestPollTimeout(t *testing.T) {
	err := Poll(20*time.Millisecond, time.Millisecond, func() (bool, error) { return false, nil })
	assert.ErrorIs(t, err, ErrTimeout)
}

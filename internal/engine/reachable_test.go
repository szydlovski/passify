package engine

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"
)

// A docker command whose server stays out of reach is given up with the
// reason; a short gap doesn't end it.
func TestCommandEndsWithItsServer(t *testing.T) {
	every, patience := cliCheck, cliPatience
	cliCheck, cliPatience = 10*time.Millisecond, 100*time.Millisecond
	t.Cleanup(func() { cliCheck, cliPatience = every, patience })
	gone := errors.New("node2 is out of reach")
	ctx := context.WithValue(context.Background(), cliServerKey{}, func() error { return gone })
	start := time.Now()
	if err := run(ctx, io.Discard, "", nil, "sleep", "20"); !errors.Is(err, gone) {
		t.Errorf("error %v", err)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("took %s", took)
	}
	n := 0
	ctx = context.WithValue(context.Background(), cliServerKey{}, func() error {
		if n++; n%3 == 0 {
			return nil
		}
		return gone
	})
	if err := run(ctx, io.Discard, "", nil, "sleep", "0.4"); err != nil {
		t.Errorf("a blip ended it: %v", err)
	}
}

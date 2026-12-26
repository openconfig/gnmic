// SPDX-License-Identifier: Apache-2.0

package asciigraph_output

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/openconfig/gnmic/pkg/formatters"
)

func TestAsciigraphCloseCancelsLoop(t *testing.T) {
	a := &asciigraphOutput{
		cfg:     &cfg{RefreshTimer: time.Hour},
		eventCh: make(chan *formatters.EventMsg, 1),
		m:       new(sync.RWMutex),
		data:    map[string]*series{},
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.cancel = cancel
	done := make(chan struct{})
	go func() {
		a.graph(ctx)
		close(done)
	}()
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("graph loop still running after Close")
	}
}

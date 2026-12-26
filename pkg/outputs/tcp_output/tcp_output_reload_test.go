// SPDX-License-Identifier: Apache-2.0

package tcp_output

import (
	"bufio"
	"context"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/openconfig/gnmi/proto/gnmi"
	"github.com/openconfig/gnmic/pkg/outputs"
)

func tcpSample(val string) *gnmi.SubscribeResponse {
	return &gnmi.SubscribeResponse{
		Response: &gnmi.SubscribeResponse_Update{
			Update: &gnmi.Notification{
				Timestamp: 1700000000000000000,
				Update: []*gnmi.Update{{
					Path: &gnmi.Path{Elem: []*gnmi.PathElem{{Name: "system"}, {Name: "state"}}},
					Val:  &gnmi.TypedValue{Value: &gnmi.TypedValue_StringVal{StringVal: val}},
				}},
			},
		},
	}
}

func acceptOne(t *testing.T, ln net.Listener) <-chan string {
	t.Helper()
	ch := make(chan string, 4)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		r := bufio.NewReader(c)
		for {
			line, err := r.ReadString('\n')
			if line != "" {
				ch <- line
			}
			if err != nil {
				return
			}
		}
	}()
	return ch
}

func TestTCP_AddressUpdateDeliversToNewListener(t *testing.T) {
	ln1, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln1.Close()
	ln2, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln2.Close()

	got1 := acceptOne(t, ln1)
	got2 := acceptOne(t, ln2)

	o := &tcpOutput{}
	cfg := map[string]any{
		"address":         ln1.Addr().String(),
		"format":          "json",
		"buffer-size":     8,
		"num-workers":     1,
		"delimiter":       "\n",
		"target-template": "{{ .source }}",
	}
	if err := o.Init(context.Background(), "tcp-addr", cfg, outputs.WithConfigStore(newStore())); err != nil {
		t.Fatal(err)
	}
	defer o.Close()

	o.Write(context.Background(), tcpSample("before-addr"), outputs.Meta{"source": "r1", "subscription-name": "sub1"})
	select {
	case line := <-got1:
		if !strings.Contains(line, "before-addr") {
			t.Fatalf("ln1 = %q", line)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for first listener")
	}

	cfg["address"] = ln2.Addr().String()
	if err := o.Update(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	o.Write(context.Background(), tcpSample("after-addr"), outputs.Meta{"source": "r1", "subscription-name": "sub1"})
	select {
	case line := <-got2:
		if !strings.Contains(line, "after-addr") {
			t.Fatalf("ln2 = %q", line)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("address update did not deliver to the new listener")
	}
}

func TestTCP_RateUpdateStillDelivers(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	got := acceptOne(t, ln)

	o := &tcpOutput{}
	cfg := map[string]any{
		"address":         ln.Addr().String(),
		"format":          "json",
		"buffer-size":     8,
		"num-workers":     1,
		"rate":            "5ms",
		"delimiter":       "\n",
		"target-template": "{{ .source }}",
	}
	if err := o.Init(context.Background(), "tcp-rate", cfg, outputs.WithConfigStore(newStore())); err != nil {
		t.Fatal(err)
	}
	defer o.Close()

	o.Write(context.Background(), tcpSample("before-rate"), outputs.Meta{"source": "r1"})
	select {
	case <-got:
	case <-time.After(2 * time.Second):
		t.Fatal("no packet before rate update")
	}

	cfg["rate"] = "10ms"
	if err := o.Update(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	o.Write(context.Background(), tcpSample("after-rate"), outputs.Meta{"source": "r1"})
	select {
	case line := <-got:
		if !strings.Contains(line, "after-rate") {
			t.Fatalf("got %q", line)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("rate update stopped TCP delivery")
	}
}

func TestTCP_CloseUnblocksStuckWrite(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		time.Sleep(10 * time.Second)
	}()

	o := &tcpOutput{}
	cfg := map[string]any{
		"address":         ln.Addr().String(),
		"format":          "json",
		"buffer-size":     64,
		"num-workers":     1,
		"retry-interval":  "200ms",
		"target-template": "{{ .source }}",
	}
	if err := o.Init(context.Background(), "tcp-close", cfg, outputs.WithConfigStore(newStore())); err != nil {
		t.Fatal(err)
	}

	payload := strings.Repeat("x", 1<<20)
	for i := 0; i < 32; i++ {
		o.Write(context.Background(), tcpSample(payload), outputs.Meta{"source": "r1"})
	}

	done := make(chan struct{})
	go func() {
		_ = o.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Close blocked while the TCP peer was not reading")
	}
}

// SPDX-License-Identifier: Apache-2.0

package snmpoutput

import (
	"context"
	"testing"
	"time"

	"github.com/openconfig/gnmi/proto/gnmi"
	"github.com/openconfig/gnmic/pkg/outputs"
	"github.com/zestor-dev/zestor/store"
	"github.com/zestor-dev/zestor/store/gomap"
)

func TestSNMP_WriteDoesNotBlockWhenUnreachable(t *testing.T) {
	s := &snmpOutput{}
	if err := s.Init(context.Background(), "snmp-drop", snmpTestCfg(), outputs.WithConfigStore(gomap.NewMemStore(store.StoreOptions[any]{}))); err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	msg := &gnmi.SubscribeResponse{
		Response: &gnmi.SubscribeResponse_Update{
			Update: &gnmi.Notification{
				Timestamp: 1,
				Prefix:    &gnmi.Path{Target: "r1"},
				Update: []*gnmi.Update{{
					Path: &gnmi.Path{Elem: []*gnmi.PathElem{{Name: "system"}}},
					Val:  &gnmi.TypedValue{Value: &gnmi.TypedValue_StringVal{StringVal: "x"}},
				}},
			},
		},
	}
	done := make(chan struct{})
	go func() {
		for i := 0; i < initialEventsBufferSize+20; i++ {
			s.Write(context.Background(), msg, outputs.Meta{"source": "r1", "subscription-name": "sub1"})
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("SNMP Write blocked after the event buffer filled")
	}
}

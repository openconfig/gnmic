package utils

import (
	"testing"

	"github.com/AlekSi/pointer"
	"github.com/google/go-cmp/cmp"
	"github.com/openconfig/gnmi/proto/gnmi_ext"
	"github.com/openconfig/gnmic/pkg/api/types"
	"google.golang.org/protobuf/testing/protocmp"
)

func TestValidateSubscriptionConfig(t *testing.T) {
	tests := map[string]struct {
		sc      *types.SubscriptionConfig
		wantErr bool
	}{
		"paths": {
			sc: &types.SubscriptionConfig{Name: "sub", Paths: []string{"/"}},
		},
		"prefix only": {
			sc: &types.SubscriptionConfig{Name: "sub", Prefix: "/interfaces"},
		},
		"empty paths": {
			sc:      &types.SubscriptionConfig{Name: "sub", Paths: []string{}},
			wantErr: true,
		},
		"no paths": {
			sc:      &types.SubscriptionConfig{Name: "sub", StreamMode: "sample"},
			wantErr: true,
		},
		"paths and stream-subscriptions": {
			sc: &types.SubscriptionConfig{
				Name:                "sub",
				Paths:               []string{"/"},
				StreamSubscriptions: []*types.SubscriptionConfig{{Paths: []string{"/"}}},
			},
			wantErr: true,
		},
		"known mode": {
			sc: &types.SubscriptionConfig{Name: "sub", Paths: []string{"/"}, Mode: "once"},
		},
		"unknown mode": {
			sc:      &types.SubscriptionConfig{Name: "sub", Paths: []string{"/"}, Mode: "not-a-mode"},
			wantErr: true,
		},
		"once with stream-subscriptions": {
			sc: &types.SubscriptionConfig{
				Name:                "sub",
				Mode:                "once",
				StreamSubscriptions: []*types.SubscriptionConfig{{Paths: []string{"/"}}},
			},
			wantErr: true,
		},
		"known stream-mode": {
			sc: &types.SubscriptionConfig{Name: "sub", Paths: []string{"/"}, StreamMode: "on-change"},
		},
		"unknown stream-mode": {
			sc:      &types.SubscriptionConfig{Name: "sub", Paths: []string{"/"}, StreamMode: "not-a-mode"},
			wantErr: true,
		},
		"known encoding": {
			sc: &types.SubscriptionConfig{Name: "sub", Paths: []string{"/"}, Encoding: pointer.ToString("json_ietf")},
		},
		"numeric encoding": {
			sc: &types.SubscriptionConfig{Name: "sub", Paths: []string{"/"}, Encoding: pointer.ToString("2")},
		},
		"unknown encoding": {
			sc:      &types.SubscriptionConfig{Name: "sub", Paths: []string{"/"}, Encoding: pointer.ToString("not-an-encoding")},
			wantErr: true,
		},
		"stream-subscriptions": {
			sc: &types.SubscriptionConfig{
				Name:                "sub",
				StreamSubscriptions: []*types.SubscriptionConfig{{Paths: []string{"/"}, StreamMode: "sample"}},
			},
		},
		"stream-subscription without paths": {
			sc: &types.SubscriptionConfig{
				Name:                "sub",
				StreamSubscriptions: []*types.SubscriptionConfig{{StreamMode: "sample"}},
			},
			wantErr: true,
		},
		"stream-subscription with unknown stream-mode": {
			sc: &types.SubscriptionConfig{
				Name:                "sub",
				StreamSubscriptions: []*types.SubscriptionConfig{{Paths: []string{"/"}, StreamMode: "not-a-mode"}},
			},
			wantErr: true,
		},
		"stream-subscription with mode": {
			sc: &types.SubscriptionConfig{
				Name:                "sub",
				StreamSubscriptions: []*types.SubscriptionConfig{{Paths: []string{"/"}, Mode: "once"}},
			},
			wantErr: true,
		},
		"config-only": {
			sc: &types.SubscriptionConfig{Name: "sub", Paths: []string{"/"}, ConfigOnly: true},
		},
		"stream-subscriptions with config-only on the subscription": {
			sc: &types.SubscriptionConfig{
				Name:                "sub",
				ConfigOnly:          true,
				StreamSubscriptions: []*types.SubscriptionConfig{{Paths: []string{"/"}, StreamMode: "on-change"}},
			},
		},
		"stream-subscription with config-only": {
			sc: &types.SubscriptionConfig{
				Name:                "sub",
				StreamSubscriptions: []*types.SubscriptionConfig{{Paths: []string{"/"}, ConfigOnly: true}},
			},
			wantErr: true,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			want := tc.sc.String()
			err := ValidateSubscriptionConfig(tc.sc)
			if (err != nil) != tc.wantErr {
				t.Fatalf("ValidateSubscriptionConfig() error = %v, wantErr %v", err, tc.wantErr)
			}
			if got := tc.sc.String(); got != want {
				t.Errorf("ValidateSubscriptionConfig() modified the config:\n got: %s\nwant: %s", got, want)
			}
		})
	}
}

func TestSetSubscriptionDefaults(t *testing.T) {
	tests := map[string]struct {
		sc   *types.SubscriptionConfig
		want *types.SubscriptionConfig
	}{
		"mode and stream-mode": {
			sc: &types.SubscriptionConfig{Name: "sub", Paths: []string{"/"}},
			want: &types.SubscriptionConfig{
				Name:       "sub",
				Paths:      []string{"/"},
				Mode:       SubscriptionMode_STREAM,
				StreamMode: SubscriptionStreamMode_TARGET_DEFINED,
			},
		},
		"empty encoding": {
			sc: &types.SubscriptionConfig{Name: "sub", Paths: []string{"/"}, Encoding: pointer.ToString("")},
			want: &types.SubscriptionConfig{
				Name:       "sub",
				Paths:      []string{"/"},
				Mode:       SubscriptionMode_STREAM,
				StreamMode: SubscriptionStreamMode_TARGET_DEFINED,
				Encoding:   pointer.ToString(subscriptionDefaultEncoding),
			},
		},
		"no stream-mode for non stream modes": {
			sc:   &types.SubscriptionConfig{Name: "sub", Paths: []string{"/"}, Mode: "once"},
			want: &types.SubscriptionConfig{Name: "sub", Paths: []string{"/"}, Mode: "once"},
		},
		"stream-subscriptions": {
			sc: &types.SubscriptionConfig{
				Name:                "sub",
				StreamSubscriptions: []*types.SubscriptionConfig{{Paths: []string{"/"}}},
			},
			want: &types.SubscriptionConfig{
				Name: "sub",
				Mode: SubscriptionMode_STREAM,
				StreamSubscriptions: []*types.SubscriptionConfig{
					{Paths: []string{"/"}, StreamMode: SubscriptionStreamMode_TARGET_DEFINED},
				},
			},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			setSubscriptionDefaults(tc.sc)
			if diff := cmp.Diff(tc.want, tc.sc); diff != "" {
				t.Errorf("setSubscriptionDefaults() diff (-want +got):\n%s", diff)
			}
		})
	}
}

func TestCreateSubscribeRequestConfigOnly(t *testing.T) {
	configSubscriptionExt := &gnmi_ext.Extension{
		Ext: &gnmi_ext.Extension_ConfigSubscription{
			ConfigSubscription: &gnmi_ext.ConfigSubscription{
				Action: &gnmi_ext.ConfigSubscription_Start{
					Start: &gnmi_ext.ConfigSubscriptionStart{},
				},
			},
		},
	}
	tests := map[string]struct {
		sc   *types.SubscriptionConfig
		want []*gnmi_ext.Extension
	}{
		"disabled": {
			sc: &types.SubscriptionConfig{Name: "sub", Paths: []string{"/interfaces"}},
		},
		"stream on-change": {
			sc: &types.SubscriptionConfig{
				Name:       "sub",
				Paths:      []string{"/interfaces"},
				StreamMode: "on-change",
				ConfigOnly: true,
			},
			want: []*gnmi_ext.Extension{configSubscriptionExt},
		},
		"once": {
			sc: &types.SubscriptionConfig{
				Name:       "sub",
				Paths:      []string{"/interfaces"},
				Mode:       "once",
				ConfigOnly: true,
			},
			want: []*gnmi_ext.Extension{configSubscriptionExt},
		},
		"stream-subscriptions": {
			sc: &types.SubscriptionConfig{
				Name:       "sub",
				ConfigOnly: true,
				StreamSubscriptions: []*types.SubscriptionConfig{
					{Paths: []string{"/interfaces"}, StreamMode: "on-change"},
					{Paths: []string{"/system"}, StreamMode: "sample"},
				},
			},
			want: []*gnmi_ext.Extension{configSubscriptionExt},
		},
		"with depth": {
			sc: &types.SubscriptionConfig{
				Name:       "sub",
				Paths:      []string{"/interfaces"},
				Depth:      2,
				ConfigOnly: true,
			},
			want: []*gnmi_ext.Extension{
				{Ext: &gnmi_ext.Extension_Depth{Depth: &gnmi_ext.Depth{Level: 2}}},
				configSubscriptionExt,
			},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			req, err := CreateSubscribeRequest(tc.sc, nil, "json")
			if err != nil {
				t.Fatalf("CreateSubscribeRequest() error = %v", err)
			}
			if diff := cmp.Diff(tc.want, req.GetExtension(), protocmp.Transform()); diff != "" {
				t.Errorf("CreateSubscribeRequest() extensions diff (-want +got):\n%s", diff)
			}
		})
	}
}

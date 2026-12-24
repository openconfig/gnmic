// SPDX-License-Identifier: Apache-2.0

package types

import "testing"

func TestTargetConfig_EqualDeepCopyGRPCWindowFields(t *testing.T) {
	readBuf := 65535
	writeBuf := 32768
	connWindow := 1048576
	window := 524288
	staticConn := 2097152
	staticStream := 262144
	cfg := &TargetConfig{
		Name:                       "sw1",
		Address:                    "127.0.0.1:57400",
		GRPCReadBufferSize:         &readBuf,
		GRPCWriteBufferSize:        &writeBuf,
		GRPCConnWindowSize:         &connWindow,
		GRPCWindowSize:             &window,
		GRPCStaticConnWindowSize:   &staticConn,
		GRPCStaticStreamWindowSize: &staticStream,
	}

	copied := cfg.DeepCopy()
	if copied.GRPCReadBufferSize == cfg.GRPCReadBufferSize {
		t.Fatal("DeepCopy reused the gRPC read buffer pointer")
	}
	if !cfg.Equal(copied) {
		t.Fatal("DeepCopy with cloned gRPC window fields should compare equal")
	}
}

func TestTargetConfig_EqualDetectsGRPCWindowFieldChange(t *testing.T) {
	readBuf := 65535
	cfg := &TargetConfig{
		Name:               "sw1",
		Address:            "127.0.0.1:57400",
		GRPCReadBufferSize: &readBuf,
	}

	changed := cfg.DeepCopy()
	other := 1024
	changed.GRPCReadBufferSize = &other
	if cfg.Equal(changed) {
		t.Fatal("different gRPC read buffer values should not compare equal")
	}

	cleared := cfg.DeepCopy()
	cleared.GRPCReadBufferSize = nil
	if cfg.Equal(cleared) {
		t.Fatal("nil and set gRPC read buffer values should not compare equal")
	}
}

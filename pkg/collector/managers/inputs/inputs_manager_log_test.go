// © 2026 Nokia.
//
// SPDX-License-Identifier: Apache-2.0

package inputs_manager

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	collstore "github.com/openconfig/gnmic/pkg/collector/store"
	"github.com/openconfig/gnmic/pkg/config"
)

// The logs name the input that changed. They must not contain its config,
// which holds credentials.
func TestInputsManager_logsNoCredentials(t *testing.T) {
	for _, format := range []string{"text", "json"} {
		t.Run(format, func(t *testing.T) {
			mgr, st, cancel := newInputsTestManager(t)
			logFile := filepath.Join(t.TempDir(), "log")
			if _, err := st.Config.Set(context.Background(), "global-flags", "global-flags",
				config.GlobalFlags{Log: true, Debug: true, LogFile: logFile, LogFormat: format}); err != nil {
				t.Fatal(err)
			}
			startInputs(t, mgr, cancel)
			logged := func(s string) bool {
				b, err := os.ReadFile(logFile)
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(b), "s3cr3t") {
					t.Fatalf("credentials in the log: %s", b)
				}
				return strings.Contains(string(b), s)
			}
			setInput(t, st, "x1", map[string]any{"type": "mock", "password": "s3cr3t", "v": 1})
			waitForInputState(t, mgr, "x1", collstore.StateRunning)
			setInput(t, st, "x1", map[string]any{"type": "mock", "password": "s3cr3t", "v": 2})
			eventually(t, "update logged", func() bool { return logged("updated input") })
			// An object of the wrong type is reported without its value.
			if _, err := st.Config.Set(context.Background(), "inputs", "bad", "s3cr3t"); err != nil {
				t.Fatal(err)
			}
			eventually(t, "invalid config logged", func() bool { return logged("invalid input config") })
		})
	}
}

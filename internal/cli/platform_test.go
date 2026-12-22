package cli

import (
	"runtime"
	"testing"
)

func TestDefaultState(t *testing.T) {
	t.Setenv("SANDMAN_STATE", "/custom/state")
	if got := DefaultState(); got != "/custom/state" {
		t.Fatalf("DefaultState with SANDMAN_STATE = %q, want /custom/state", got)
	}

	t.Setenv("SANDMAN_STATE", "")
	got := DefaultState()
	if got == "" {
		t.Fatal("DefaultState fallback is empty")
	}
	if runtime.GOOS != "darwin" && got != linuxStateDir {
		t.Fatalf("DefaultState fallback on %s = %q, want %q", runtime.GOOS, got, linuxStateDir)
	}
}

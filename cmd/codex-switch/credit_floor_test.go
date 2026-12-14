package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestCreditFloorCommandAndDeploymentStatus(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CODEX_SWITCH_DATA_DIR", dir)

	var out bytes.Buffer
	previousStdout := stdout
	stdout = &out
	defer func() { stdout = previousStdout }()

	creditFloorCommand(nil)
	if !strings.Contains(out.String(), "Codex usage credit floor: 2,000") {
		t.Fatalf("default output = %q", out.String())
	}

	out.Reset()
	creditFloorCommand([]string{"off"})
	if !strings.Contains(out.String(), "Codex usage credit floor: 0") {
		t.Fatalf("off output = %q", out.String())
	}

	var status bytes.Buffer
	writeDeploymentStatus(&status, dir)
	if !strings.Contains(status.String(), "Codex usage credit floor: 0") {
		t.Fatalf("status = %q; want floor 0", status.String())
	}

	out.Reset()
	creditFloorCommand([]string{"500"})
	if !strings.Contains(out.String(), "Codex usage credit floor: 500") || !strings.Contains(out.String(), "below 250") {
		t.Fatalf("500 output = %q", out.String())
	}

	out.Reset()
	creditFloorCommand([]string{"default"})
	if !strings.Contains(out.String(), "Codex usage credit floor: 2,000") {
		t.Fatalf("default restore output = %q", out.String())
	}
}

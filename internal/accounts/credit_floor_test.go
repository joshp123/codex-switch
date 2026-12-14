package accounts

import (
	"os"
	"path/filepath"
	"testing"
)

func TestUsageCreditFloorReadWriteAndStopThreshold(t *testing.T) {
	dir := t.TempDir()

	floor, err := UsageCreditFloor(dir)
	if err != nil || floor != DefaultUsageCreditFloor {
		t.Fatalf("default floor = %d, %v; want %d, nil", floor, err, DefaultUsageCreditFloor)
	}
	if got := UsageCreditStopThreshold(floor); got != 1000 {
		t.Fatalf("default stop threshold = %d; want 1000", got)
	}

	zero := 0
	if err := SetUsageCreditFloor(dir, &zero); err != nil {
		t.Fatalf("set 0: %v", err)
	}
	floor, err = UsageCreditFloor(dir)
	if err != nil || floor != 0 {
		t.Fatalf("floor after set 0 = %d, %v; want 0, nil", floor, err)
	}
	if got := UsageCreditStopThreshold(floor); got != 0 {
		t.Fatalf("stop threshold at 0 = %d; want 0", got)
	}

	fiveHundred := 500
	if err := SetUsageCreditFloor(dir, &fiveHundred); err != nil {
		t.Fatalf("set 500: %v", err)
	}
	floor, err = UsageCreditFloor(dir)
	if err != nil || floor != 500 {
		t.Fatalf("floor after set 500 = %d, %v; want 500, nil", floor, err)
	}
	if got := UsageCreditStopThreshold(floor); got != 250 {
		t.Fatalf("stop threshold at 500 = %d; want 250", got)
	}

	if err := SetUsageCreditFloor(dir, nil); err != nil {
		t.Fatalf("restore default: %v", err)
	}
	floor, err = UsageCreditFloor(dir)
	if err != nil || floor != DefaultUsageCreditFloor {
		t.Fatalf("restored floor = %d, %v; want %d, nil", floor, err, DefaultUsageCreditFloor)
	}

	negative := -1
	if err := SetUsageCreditFloor(dir, &negative); err == nil {
		t.Fatal("negative floor succeeded; want error")
	}

	if err := os.WriteFile(filepath.Join(dir, usageCreditFloorFilename), []byte("bogus\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := UsageCreditFloor(dir); err == nil {
		t.Fatal("corrupt floor file succeeded; want error")
	}
}

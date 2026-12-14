package accounts

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// DefaultUsageCreditFloor is the default balance at or below which new work
// stops drawing a Codex account's usage credits.
const DefaultUsageCreditFloor = 2000

const usageCreditFloorFilename = "usage-credit-floor"

// UsageCreditFloor reports this installation's Codex usage credit floor: the
// balance at or below which new work stops drawing an account's usage credits.
// When unconfigured it returns DefaultUsageCreditFloor.
func UsageCreditFloor(directory string) (int, error) {
	data, err := os.ReadFile(filepath.Join(directory, usageCreditFloorFilename))
	if os.IsNotExist(err) {
		return DefaultUsageCreditFloor, nil
	}
	if err != nil {
		return DefaultUsageCreditFloor, err
	}
	value, parseErr := strconv.Atoi(strings.TrimSpace(string(data)))
	if parseErr != nil || value < 0 {
		return DefaultUsageCreditFloor, fmt.Errorf("usage credit floor must be a whole number of credits (0 or more)")
	}
	return value, nil
}

// SetUsageCreditFloor sets this installation's Codex usage credit floor without
// a restart. Passing nil restores DefaultUsageCreditFloor.
func SetUsageCreditFloor(directory string, floor *int) error {
	path := filepath.Join(directory, usageCreditFloorFilename)
	if floor == nil {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	if *floor < 0 {
		return fmt.Errorf("usage credit floor must be a whole number of credits (0 or more)")
	}
	return writeAtomicData(path, []byte(fmt.Sprintf("%d\n", *floor)))
}

// UsageCreditStopThreshold is the balance below which an account stops drawing
// usage credits until its weekly reset: half the floor (1,000 for the default
// 2,000 floor), or 0 (disabled) when the floor is 0 or 1.
func UsageCreditStopThreshold(floor int) int {
	if floor <= 1 {
		return 0
	}
	return floor / 2
}

// EffectiveUsageCreditFloor returns the floor governing this account's credit
// drawing, falling back to DefaultUsageCreditFloor when unset.
func (fact AccountRoutingFact) EffectiveUsageCreditFloor() int {
	if fact.UsageCreditFloor == nil {
		return DefaultUsageCreditFloor
	}
	return *fact.UsageCreditFloor
}

// formatWholeCredits formats a non-negative integer with comma thousands
// separators (e.g. 1000 -> "1,000").
func formatWholeCredits(credits int) string {
	text := strconv.Itoa(credits)
	if len(text) <= 3 {
		return text
	}
	var out strings.Builder
	head := len(text) % 3
	if head == 0 {
		head = 3
	}
	out.WriteString(text[:head])
	for index := head; index < len(text); index += 3 {
		out.WriteByte(',')
		out.WriteString(text[index : index+3])
	}
	return out.String()
}

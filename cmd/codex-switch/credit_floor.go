package main

import (
	"fmt"
	"log"
	"strconv"

	"github.com/joshp123/codex-switch/internal/accounts"
)

// creditFloorCommand reads or sets this installation's Codex usage credit
// floor; see accounts.UsageCreditFloor.
func creditFloorCommand(args []string) {
	const usage = "usage: codex-switch credit-floor [<credits> | off | default]"
	if len(args) == 0 {
		floor, err := accounts.UsageCreditFloor(dataDir())
		if err != nil {
			log.Fatal(err)
		}
		printCreditFloor(floor)
		return
	}
	if len(args) != 1 {
		log.Fatal(usage)
	}
	switch args[0] {
	case "default":
		if err := accounts.SetUsageCreditFloor(dataDir(), nil); err != nil {
			log.Fatal(err)
		}
		printCreditFloor(accounts.DefaultUsageCreditFloor)
	case "off":
		zero := 0
		if err := accounts.SetUsageCreditFloor(dataDir(), &zero); err != nil {
			log.Fatal(err)
		}
		printCreditFloor(0)
	default:
		value, err := strconv.Atoi(args[0])
		if err != nil || value < 0 {
			log.Fatal(usage)
		}
		if err := accounts.SetUsageCreditFloor(dataDir(), &value); err != nil {
			log.Fatal(err)
		}
		printCreditFloor(value)
	}
}

func printCreditFloor(floor int) {
	stopThreshold := accounts.UsageCreditStopThreshold(floor)
	if stopThreshold == 0 {
		fmt.Fprintf(stdout, "Codex usage credit floor: %s (new work draws credits down to %s; keep OpenAI automatic reload off).\n",
			groupedTokens(int64(floor)), groupedTokens(int64(floor)))
		return
	}
	fmt.Fprintf(stdout, "Codex usage credit floor: %s (new work stops at %s; balance below %s stops until weekly reset).\n",
		groupedTokens(int64(floor)), groupedTokens(int64(floor)), groupedTokens(int64(stopThreshold)))
}

package routing

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joshp123/codex-switch/internal/accounts"
	"github.com/joshp123/codex-switch/internal/store"
)

// The readings are the ones OpenAI gave on 9 December 2026: a Plus account
// with its week used up, reported not allowed and at its limit while OpenAI
// served its requests from usage credits, beside a free account that reports
// a 30-day window and does not offer the model.
func TestWorkDrawsUsageCreditsOfAnAccountOpenAIReportsAtItsLimit(t *testing.T) {
	database, err := store.OpenStoreDatabase(filepath.Join(t.TempDir(), "routing.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.CloseStoreDatabase()
	rememberTestAccounts(t, database, "free", "plus")

	now := time.Now()
	balance := 62427.76
	weekEnds := now.Add(12 * time.Hour)
	facts := capacityWaitFacts{
		{AccountKey: "free", DisplayName: "Codex 1", Credentials: accounts.Credentials{AccessToken: "test", AccountID: "free"},
			AccountState: accounts.AccountReady, SupportedModelSlugs: []string{"luna"}, RefreshedAt: now,
			AllowanceSample: accounts.AllowanceSample{Allowed: true, ObservedAt: now, Windows: []accounts.ReportedWindow{
				{DurationSeconds: 30 * 86400, ResetsAt: now.Add(30 * 24 * time.Hour)}}}},
		{AccountKey: "plus", DisplayName: "Codex 2", Credentials: accounts.Credentials{AccessToken: "test", AccountID: "plus"},
			AccountState: accounts.AccountLimited, SupportedModelSlugs: []string{"astra"}, RefreshedAt: now,
			AllowanceSample: accounts.AllowanceSample{LimitReached: true, ObservedAt: now, CreditBalance: &balance, Windows: []accounts.ReportedWindow{
				{DurationSeconds: 5 * 3600, ResetsAt: now.Add(5 * time.Hour)},
				{UsedPercent: 100, DurationSeconds: 7 * 86400, ResetsAt: weekEnds}}}},
	}
	router := CreateTaskRouter(database, facts)

	decision, err := router.RouteForTask("task", store.ModelTurnWorkKind, "astra")
	if err != nil || decision.AccountKey != "plus" {
		t.Fatalf("work went to %q (%v); want the account that holds usage credits", decision.AccountKey, err)
	}
	if want := "new task assigned to Codex 2, drawing its usage credits, 62,428 left"; decision.Assignment != want {
		t.Fatalf("assignment = %q; want %q", decision.Assignment, want)
	}

	// At the floor the account takes no new work, and says what OpenAI reports.
	balance = usageCreditFloor
	_, err = router.RouteForTask("task", store.ModelTurnWorkKind, "astra")
	if !errors.Is(err, ErrNoAvailableAccount) || !strings.Contains(err.Error(), "Codex 2 OpenAI reports its usage limit reached until ") {
		t.Fatalf("at the floor the next request got %v; want a wait on OpenAI's limit", err)
	}

	// Without usage credits, the same reading is a plain limit.
	facts[1].AllowanceSample.CreditBalance = nil
	if _, err = router.RouteForTask("other", store.ModelTurnWorkKind, "astra"); !errors.Is(err, ErrNoAvailableAccount) {
		t.Fatalf("an account at its limit without usage credits got %v; want a wait", err)
	}
}

func TestConfigurableUsageCreditFloorAllowsDrainingToZero(t *testing.T) {
	database, err := store.OpenStoreDatabase(filepath.Join(t.TempDir(), "routing.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.CloseStoreDatabase()
	rememberTestAccounts(t, database, "plus")

	now := time.Now()
	balance := 1990.4
	zeroFloor := 0
	weekEnds := now.Add(48 * time.Hour)
	facts := capacityWaitFacts{
		{
			AccountKey: "plus", DisplayName: "Codex 1",
			Credentials:               accounts.Credentials{AccessToken: "test", AccountID: "plus"},
			AccountState:              accounts.AccountLimited,
			SupportedModelSlugs:       []string{"astra"},
			RefreshedAt:               now,
			UsageCreditFloor:          &zeroFloor,
			CreditBalanceBlockedUntil: weekEnds, // ignored when floor is 0 (stop threshold disabled)
			AllowanceSample: accounts.AllowanceSample{
				LimitReached: true, ObservedAt: now, CreditBalance: &balance,
				Windows: []accounts.ReportedWindow{
					{DurationSeconds: 5 * 3600, ResetsAt: now.Add(5 * time.Hour)},
					{UsedPercent: 100, DurationSeconds: 7 * 86400, ResetsAt: weekEnds},
				},
			},
		},
	}
	router := CreateTaskRouter(database, facts)

	decision, err := router.RouteForTask("task", store.ModelTurnWorkKind, "astra")
	if err != nil || decision.AccountKey != "plus" {
		t.Fatalf("with floor 0 and balance 1990.4 got %q (%v); want plus", decision.AccountKey, err)
	}

	// Still draws down to 1 credit when floor is 0.
	balance = 1
	decision, err = router.RouteForTask("task-2", store.ModelTurnWorkKind, "astra")
	if err != nil || decision.AccountKey != "plus" {
		t.Fatalf("with floor 0 and balance 1 got %q (%v); want plus", decision.AccountKey, err)
	}

	// Stops at 0.
	balance = 0
	if _, err = router.RouteForTask("task-3", store.ModelTurnWorkKind, "astra"); !errors.Is(err, ErrNoAvailableAccount) {
		t.Fatalf("at balance 0 with floor 0 got %v; want wait", err)
	}

	// Custom non-zero floor (500) stops at 500 and respects low-balance block (< 250).
	customFloor := 500
	facts[0].UsageCreditFloor = &customFloor
	balance = 600
	if _, err = router.RouteForTask("task-4", store.ModelTurnWorkKind, "astra"); !errors.Is(err, ErrNoAvailableAccount) || !strings.Contains(err.Error(), "below 250") {
		t.Fatalf("with blocked balance and floor 500 got %v; want wait mentioning below 250", err)
	}
	facts[0].CreditBalanceBlockedUntil = time.Time{}
	decision, err = router.RouteForTask("task-5", store.ModelTurnWorkKind, "astra")
	if err != nil || decision.AccountKey != "plus" {
		t.Fatalf("with floor 500 and balance 600 got %q (%v); want plus", decision.AccountKey, err)
	}
	balance = 500
	if _, err = router.RouteForTask("task-6", store.ModelTurnWorkKind, "astra"); !errors.Is(err, ErrNoAvailableAccount) {
		t.Fatalf("at balance 500 with floor 500 got %v; want wait", err)
	}
}

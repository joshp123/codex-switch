package main

import (
	"bytes"
	"context"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	accountapi "github.com/joshp123/codex-switch/internal/accounts"
	"github.com/joshp123/codex-switch/internal/menupb"
	"github.com/joshp123/codex-switch/internal/routing"
	"github.com/joshp123/codex-switch/internal/store"
)

func TestSnapshotKeepsAccountThatRequiresSignIn(t *testing.T) {
	data := t.TempDir()
	writeAccountFixture(t, filepath.Join(data, "account-1"), "signed-out", "account@example.test", "")
	database, err := store.OpenStoreDatabase(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer database.CloseStoreDatabase()
	origin, _ := url.Parse("http://127.0.0.1:1")
	monitor := accountapi.NewMonitor(data, origin, "", http.DefaultClient, database)
	router := routing.CreateTaskRouter(database, monitor)
	if _, err := readServingMenuSnapshot(data, router, "astra"); err == nil {
		t.Fatal("published an empty pool before observing the installed account")
	}
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() { defer close(stopped); monitor.Run(ctx) }()
	defer func() { cancel(); <-stopped }()
	monitor.WaitForFirstRead()
	snapshot, err := readServingMenuSnapshot(data, router, "astra")
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Accounts) != 1 || snapshot.Accounts[0].Usable || snapshot.Accounts[0].State != menupb.AccountState_ACCOUNT_STATE_SIGN_IN_REQUIRED {
		t.Fatalf("signed-out account disappeared or became usable: %v", snapshot.Accounts)
	}
}

type staticSnapshotFacts []accountapi.AccountRoutingFact

func (f staticSnapshotFacts) ReadAccountRoutingFacts() ([]accountapi.AccountRoutingFact, error) {
	return f, nil
}
func (staticSnapshotFacts) RequestAccountRoutingFactsRefresh()                      {}
func (staticSnapshotFacts) ReportCodexWorkWaiting()                                 {}
func (staticSnapshotFacts) ResetCreditComesFirst() bool                             { return false }
func (staticSnapshotFacts) ExcludeUnsupportedAccountModel(store.AccountKey, string) {}
func (staticSnapshotFacts) RefreshAccountCredentialsAfterUnauthorized(store.AccountKey, accountapi.Credentials) error {
	return nil
}
func (staticSnapshotFacts) RecheckClaudeSubscription(store.AccountKey) bool { return false }

func TestSnapshotExcludesInactiveClaudeSubscriptionFromPool(t *testing.T) {
	data := t.TempDir()
	for _, item := range []struct{ folder, id, email string }{
		{"account-1", "acct-active", "active@example.test"},
		{"account-2", "acct-expired", "expired@example.test"},
	} {
		home := filepath.Join(data, item.folder)
		if err := os.MkdirAll(home, 0o700); err != nil {
			t.Fatal(err)
		}
		body := `{"provider":"claude","account_id":"` + item.id + `","organization_id":"org","email":"` + item.email + `","plan":"Ultra"}`
		if err := os.WriteFile(filepath.Join(home, "auth.json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	database, err := store.OpenStoreDatabase(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer database.CloseStoreDatabase()
	now := time.Now().UTC()
	facts := staticSnapshotFacts{
		{
			Provider: accountapi.ProviderClaude, AccountKey: "claude:active@example.test", DisplayName: "Claude 1",
			AccountState: accountapi.AccountReady, Credentials: accountapi.Credentials{AccountID: "acct-active|org", AccessToken: "t1"},
			AllowanceSample: accountapi.AllowanceSample{AccountID: "acct-active|org", Plan: "Ultra", Allowed: true, ObservedAt: now},
		},
		{
			Provider: accountapi.ProviderClaude, AccountKey: "claude:expired@example.test", DisplayName: "Claude 2",
			AccountState: accountapi.AccountReady, ClaudeSubscriptionInactive: true,
			Credentials:     accountapi.Credentials{AccountID: "acct-expired|org", AccessToken: "t2"},
			AllowanceSample: accountapi.AllowanceSample{AccountID: "acct-expired|org", Plan: "Free"},
		},
	}
	snapshot, err := readServingMenuSnapshot(data, routing.CreateTaskRouter(database, facts), "")
	if err != nil {
		t.Fatal(err)
	}
	active, expired := snapshot.Accounts[0], snapshot.Accounts[1]
	if !active.Usable || !active.OffersConfiguredModel || active.Plan != "Ultra" {
		t.Fatalf("active account unexpected: %+v", active)
	}
	if expired.Usable || expired.OffersConfiguredModel || expired.Plan != "Free" || expired.UnavailableReason != "no active Claude subscription" || expired.Allowance != nil {
		t.Fatalf("expired account unexpected: %+v", expired)
	}
	var out bytes.Buffer
	writeCurrentStatus(&out, snapshot)
	if !strings.Contains(out.String(), "1 of 2 accounts can take new work.") || !strings.Contains(out.String(), "Claude 2 · expired@example.test · Free · unavailable: no active Claude subscription") {
		t.Fatalf("unexpected status:\n%s", out.String())
	}
}

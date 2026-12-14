package accounts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/joshp123/codex-switch/internal/store"
)

var errWhamUsageUnauthorized = errors.New("wham/usage rejected account credentials")

// A provider that refuses another allowance read for now has still answered:
// this says nothing about the account or the build reading it.
var errUsageReadThrottled = errors.New("usage read throttled")

// observeAccount reads current credentials, allowance and, when readModelList
// is set, model availability, starting from the fact as it was when the read
// was scheduled. Failures are carried on the fact, and the monitor logs a
// change of state once: the provider, not a monitoring gap, decides limits.
func (monitor *Monitor) observeAccount(parent context.Context, account PoolAccount, savedLogin *savedLogin, fact AccountRoutingFact, readModelList bool) AccountRoutingFact {
	if fact.Credentials.AccountID != account.AccountID {
		fact = AccountRoutingFact{Credentials: Credentials{AccountID: account.AccountID}}
	}
	fact.AccountKey = account.Key
	fact.AccountStateCause = nil
	startedAt := time.Now()
	ctx, cancel := context.WithTimeout(parent, accountReadTimeout)
	defer cancel()
	credentials, err := savedLogin.Credentials(ctx)
	if err != nil {
		if requiresSignIn(err) || fact.AccountState == AccountSignInRequired {
			fact.AccountState = AccountSignInRequired
		} else {
			fact.AccountState = AccountCredentialsUnavailable
		}
		fact.AccountStateCause = err
		return fact
	}
	fact.Credentials = credentials

	sample, err := monitor.readAllowanceSample(ctx, account, credentials)
	if errors.Is(err, errWhamUsageUnauthorized) {
		credentials, err = savedLogin.RefreshAfterUnauthorized(ctx, credentials)
		if err == nil {
			fact.Credentials = credentials
			sample, err = monitor.readAllowanceSample(ctx, account, credentials)
		}
	}
	if err != nil {
		if requiresSignIn(err) || fact.AccountState == AccountSignInRequired {
			fact.AccountState = AccountSignInRequired
		} else if fact.AllowanceSample.ObservedAt.IsZero() {
			fact.AccountState = AccountUsageCheckFailed
		} else if fact.AllowanceSample.LimitReached || !fact.AllowanceSample.Allowed {
			fact.AccountState = AccountLimited
		} else {
			fact.AccountState = AccountReady
		}
		fact.AccountStateCause = err
	} else if sample.LimitReached || !sample.Allowed {
		fact.AccountState = AccountLimited
	} else {
		fact.AccountState = AccountReady
	}
	if err == nil {
		// The stop is saved beside the login, so a restart before the weekly
		// reset does not start the account drawing again.
		floor, floorErr := UsageCreditFloor(monitor.dataDirectory)
		if floorErr != nil {
			floor = DefaultUsageCreditFloor
		}
		stopThreshold := UsageCreditStopThreshold(floor)
		stopPath := filepath.Join(savedLogin.home, "usage-credits-stopped-until")
		if stopThreshold == 0 {
			fact.CreditBalanceBlockedUntil = time.Time{}
		} else {
			if fact.CreditBalanceBlockedUntil.IsZero() {
				if saved, readErr := os.ReadFile(stopPath); readErr == nil {
					fact.CreditBalanceBlockedUntil, _ = time.Parse(time.RFC3339, strings.TrimSpace(string(saved)))
				}
			}
			if balance := sample.CreditBalance; balance != nil && *balance < float64(stopThreshold) && !fact.CreditBalanceBlockedUntil.After(time.Now()) {
				if weekly, known := AnalyseAllowance(sample, AccountReady, time.Now(), Weekly); known {
					fact.CreditBalanceBlockedUntil = weekly.ResetsAt
					if writeErr := writeAtomicData(stopPath, []byte(weekly.ResetsAt.UTC().Format(time.RFC3339)+"\n")); writeErr != nil {
						log.Printf("%s: could not save that its usage credits are stopped: %v", account.DisplayName, writeErr)
					}
					log.Printf("%s draws no usage credits until its weekly reset at %s: usage credit balance %.0f is below %s", account.DisplayName, weekly.ResetsAt.UTC().Format(time.RFC3339), *balance, formatWholeCredits(stopThreshold))
				}
			}
		}
		fact.AllowanceSample = sample
		fact.RefreshedAt = startedAt
	}

	// Credit details are read by the monitor, never by T3. Failed reads remain
	// unavailable and are retried on the next account observation.
	if time.Since(fact.ResetCreditsReadAt) >= 5*time.Minute {
		var list struct {
			Credits []ResetCredit `json:"credits"`
		}
		if creditErr := resetRequest(ctx, monitor.httpClient, monitor.codexOrigin, credentials, http.MethodGet, "/backend-api/wham/rate-limit-reset-credits", nil, &list); creditErr != nil {
			log.Printf("%s: cannot read reset credits: %v", account.DisplayName, creditErr)
		} else {
			fact.ResetCredits = append([]ResetCredit{}, list.Credits...)
			fact.ResetCreditsReadAt = time.Now()
		}
	}

	if !readModelList {
		return fact
	}
	modelContext, cancelModels := context.WithTimeout(parent, accountReadTimeout)
	defer cancelModels()
	models, modelErr := monitor.readSupportedModelSlugs(modelContext, fact.Credentials)
	fact.ModelListCause = modelErr
	if modelErr == nil {
		fact.SupportedModelSlugs = models
	}
	return fact
}

// readAllowanceSample reads wham/usage and records each used allowance window
// with an explicit reset, so usage can tell which account owned it.
func (monitor *Monitor) readAllowanceSample(ctx context.Context, account PoolAccount, credentials Credentials) (AllowanceSample, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, monitor.usageURL, nil)
	if err != nil {
		return AllowanceSample{}, err
	}
	request.Header.Set("Authorization", "Bearer "+credentials.AccessToken)
	request.Header.Set("ChatGPT-Account-ID", credentials.AccountID)
	response, err := monitor.httpClient.Do(request)
	if err != nil {
		return AllowanceSample{}, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		statusError := fmt.Errorf("wham/usage returned HTTP %d for %s", response.StatusCode, account.DisplayName)
		if response.StatusCode == http.StatusUnauthorized {
			return AllowanceSample{}, fmt.Errorf("%w: %v", errWhamUsageUnauthorized, statusError)
		}
		if response.StatusCode == http.StatusTooManyRequests {
			return AllowanceSample{}, fmt.Errorf("%w: %v", errUsageReadThrottled, statusError)
		}
		return AllowanceSample{}, statusError
	}
	var usage usageResponse
	if err := json.NewDecoder(response.Body).Decode(&usage); err != nil {
		return AllowanceSample{}, err
	}
	sample, err := usage.Sample(credentials.AccountID, time.Now())
	if err != nil {
		return AllowanceSample{}, err
	}
	monitor.recordWeeklyAllowance(account.Key, sample)
	for _, window := range []*usageWindow{usage.RateLimit.Primary, usage.RateLimit.Secondary} {
		if window == nil || *window.UsedPercent <= 0 || window.ResetAt == nil || *window.ResetAt <= 0 {
			continue
		}
		if err := monitor.storeDatabase.RecordAccountAllowanceWindowIdentity(store.AccountAllowanceWindowIdentity{
			ProviderAccountID: store.ProviderAccountID(sample.AccountID),
			DurationSeconds:   *window.DurationSeconds,
			ResetsAt:          time.Unix(*window.ResetAt, 0).UTC(),
			ObservedAt:        sample.ObservedAt,
			UsedPercent:       *window.UsedPercent,
		}); err != nil {
			log.Printf("%s: could not record its allowance window: %v", account.DisplayName, err)
		}
	}
	return sample, nil
}

func (monitor *Monitor) recordWeeklyAllowance(accountKey store.AccountKey, sample AllowanceSample) {
	for _, window := range sample.Windows {
		if window.DurationSeconds != 7*86400 || window.ModelID != "" || window.ModelName != "" || window.ResetsAt.IsZero() {
			continue
		}
		if err := monitor.storeDatabase.RecordWeeklyAllowanceReading(store.WeeklyAllowanceReading{
			AccountKey: accountKey, ResetsAt: window.ResetsAt,
			UsedPercent: window.UsedPercent, ObservedAt: sample.ObservedAt,
		}); err != nil {
			log.Printf("%s: could not record weekly allowance: %v", accountKey, err)
		}
	}
}

// readSupportedModelSlugs reads the model catalogue Codex itself would see, so
// work for a model is never routed to an account that does not offer it.
func (monitor *Monitor) readSupportedModelSlugs(ctx context.Context, credentials Credentials) ([]string, error) {
	clientVersion, err := codexClientVersion(ctx, monitor.codexExecutable)
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, monitor.modelsURL, nil)
	if err != nil {
		return nil, err
	}
	query := request.URL.Query()
	query.Set("client_version", clientVersion)
	request.URL.RawQuery = query.Encode()
	request.Header.Set("Authorization", "Bearer "+credentials.AccessToken)
	request.Header.Set("ChatGPT-Account-ID", credentials.AccountID)
	response, err := monitor.httpClient.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("models returned HTTP %d", response.StatusCode)
	}
	var catalogue struct {
		Models []struct {
			Slug string `json:"slug"`
		} `json:"models"`
	}
	if err := json.NewDecoder(response.Body).Decode(&catalogue); err != nil {
		return nil, err
	}
	if catalogue.Models == nil {
		return nil, errors.New("models response omitted models")
	}
	slugs := make([]string, 0, len(catalogue.Models))
	for _, model := range catalogue.Models {
		if model.Slug == "" {
			return nil, errors.New("models response contains empty slug")
		}
		slugs = append(slugs, model.Slug)
	}
	return slugs, nil
}

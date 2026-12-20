package accounts

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/joshp123/codex-switch/internal/store"
)

const claudeUsageReadInterval = 5 * time.Minute

// SetClaudeUsageReadInterval changes how often each Claude account's usage is
// read, before Run starts.
func (monitor *Monitor) SetClaudeUsageReadInterval(interval time.Duration) {
	monitor.claudeUsageReadInterval = interval
}

// SetClaudeUpstreamOrigin changes the Claude origin before Run starts.
func (monitor *Monitor) SetClaudeUpstreamOrigin(origin *url.URL) { monitor.claudeOrigin = origin }

// SetClaudeTokenOrigin changes where Claude logins are refreshed, before Run starts.
func (monitor *Monitor) SetClaudeTokenOrigin(origin *url.URL) {
	monitor.claudeTokenURL = origin.ResolveReference(&url.URL{Path: "/v1/oauth/token"}).String()
}

type claudeAllowanceCache struct {
	Sample               AllowanceSample
	Restrictions         map[string]ClaudeRestriction
	ReadAfter            time.Time
	ProfileReadAt        time.Time `json:",omitempty"`
	ProfileReadAfter     time.Time `json:",omitempty"`
	SubscriptionInactive bool      `json:",omitempty"`
}

func (monitor *Monitor) observeClaudeAccount(parent context.Context, account PoolAccount, login *savedLogin, fact AccountRoutingFact) AccountRoutingFact {
	if fact.Credentials.AccountID != account.AccountID {
		fact = AccountRoutingFact{Credentials: Credentials{AccountID: account.AccountID}}
	}
	fact.AccountKey, fact.Provider = account.Key, ProviderClaude
	fact.AllowanceSample.AccountID = account.AccountID
	if fact.ClaudeProfileReadAt.IsZero() {
		fact.AllowanceSample.Plan = account.Plan
	}
	ctx, cancel := context.WithTimeout(parent, accountReadTimeout)
	defer cancel()
	credentials, err := login.Credentials(ctx)
	if err != nil {
		if cache, cacheErr := readClaudeAllowanceCache(login.home); cacheErr == nil && cache.ProfileReadAt.After(fact.ClaudeProfileReadAt) {
			applyClaudeSubscription(&fact, account.AccountID, cache.Sample.Plan, cache.SubscriptionInactive, cache.ProfileReadAt)
		}
		fact.AccountState, fact.AccountStateCause = AccountCredentialsUnavailable, err
		if requiresSignIn(err) {
			fact.AccountState = AccountSignInRequired
		}
		return fact
	}
	previouslySignedOut := fact.AccountState == AccountSignInRequired
	hadCredentials := fact.Credentials.AccessToken != ""
	credentialsChanged := fact.Credentials != credentials
	if fact.AccountState == AccountCredentialsUnavailable || (previouslySignedOut && credentialsChanged) {
		fact.AccountStateCause = nil
	}
	fact.Credentials = credentials
	if !previouslySignedOut || credentialsChanged {
		fact.AccountState = AccountReady
	}
	startedAt := time.Now()
	cache, usageDue, profileDue, err := monitor.reserveClaudeReads(login.home, startedAt)
	if err != nil {
		fact.AccountStateCause = err
		updateClaudeSharedState(&fact, time.Now())
		return fact
	}
	if cache.ProfileReadAt.After(fact.ClaudeProfileReadAt) {
		applyClaudeSubscription(&fact, account.AccountID, cache.Sample.Plan, cache.SubscriptionInactive, cache.ProfileReadAt)
	}
	if !fact.ClaudeSubscriptionInactive {
		fact.AllowanceSample = mergeClaudeAllowance(fact.AllowanceSample, cache.Sample)
		fact.ClaudeRestrictions = mergeClaudeRestrictions(fact.ClaudeRestrictions, cache.Restrictions)
	}
	if previouslySignedOut && credentialsChanged {
		profileDue, usageDue = true, true
	} else if hadCredentials && credentialsChanged && fact.ClaudeSubscriptionInactive {
		profileDue = true
	}
	if profileDue {
		profile, refreshedCredentials, profileRetryAt, profileErr := monitor.readClaudeProfileWithRefresh(ctx, login, credentials)
		if refreshedCredentials != credentials {
			credentials, fact.Credentials = refreshedCredentials, refreshedCredentials
		}
		if profileRetryAt.After(cache.ProfileReadAfter) {
			cache.ProfileReadAfter = profileRetryAt
		}
		if profileErr == nil {
			wasInactive := fact.ClaudeSubscriptionInactive
			applyClaudeSubscription(&fact, account.AccountID, claudePlanFromProfile(profile.Organization), profile.Organization.subscriptionInactive(), startedAt)
			if fact.ClaudeSubscriptionInactive {
				usageDue = false
			} else if wasInactive {
				usageDue = true
			}
		} else if requiresSignIn(profileErr) {
			fact.AccountState = AccountSignInRequired
			fact.AccountStateCause = profileErr
			usageDue = false
		}
	}
	if usageDue && !fact.ClaudeSubscriptionInactive && fact.AccountState != AccountSignInRequired {
		if fact.AllowanceSample.Plan != "" {
			account.Plan = fact.AllowanceSample.Plan
		}
		var sample AllowanceSample
		var retryAt time.Time
		sample, retryAt, err = monitor.readClaudeAllowance(ctx, account, credentials)
		if requiresSignIn(err) {
			credentials, err = login.RefreshAfterUnauthorized(ctx, credentials)
			if err == nil {
				fact.Credentials = credentials
				sample, retryAt, err = monitor.readClaudeAllowance(ctx, account, credentials)
			}
		}
		fact.AccountStateCause = err
		if err == nil {
			fact.AccountState = AccountReady
			fact.AllowanceSample = mergeClaudeAllowance(fact.AllowanceSample, sample)
			fact.RefreshedAt = startedAt
			clearClaudeRestrictionsFromSample(&fact, sample)
		} else if requiresSignIn(err) {
			fact.AccountState = AccountSignInRequired
		}
		if retryAt.After(cache.ReadAfter) {
			cache.ReadAfter = retryAt
		}
	}
	if profileDue || usageDue {
		cache.Sample, cache.Restrictions = fact.AllowanceSample, fact.ClaudeRestrictions
		cache.ProfileReadAt, cache.SubscriptionInactive = fact.ClaudeProfileReadAt, fact.ClaudeSubscriptionInactive
		if saveErr := monitor.saveClaudeAllowanceCache(login.home, cache); saveErr != nil {
			log.Printf("%s: could not save Claude allowance: %v", account.DisplayName, saveErr)
		}
	}
	updateClaudeSharedState(&fact, time.Now())
	return fact
}

// applyClaudeSubscription updates fact with a newer Claude profile observation.
func applyClaudeSubscription(fact *AccountRoutingFact, accountID, plan string, inactive bool, observedAt time.Time) {
	if fact.ClaudeProfileReadAt.After(observedAt) {
		return
	}
	if plan != "" {
		fact.AllowanceSample.Plan = plan
	}
	fact.ClaudeProfileReadAt = observedAt
	fact.ClaudeSubscriptionInactive = inactive
	if inactive {
		fact.AllowanceSample = AllowanceSample{AccountID: cmp.Or(accountID, fact.AllowanceSample.AccountID), Plan: fact.AllowanceSample.Plan}
		fact.ClaudeRestrictions = nil
		fact.AccountState = AccountReady
		fact.AccountStateCause = nil
		fact.RefreshedAt = observedAt
	}
}

// readClaudeProfile reads the account's current plan and subscription status.
func (monitor *Monitor) readClaudeProfile(ctx context.Context, credentials Credentials) (claudeProfileResponse, time.Time, error) {
	endpoint := monitor.claudeOrigin.ResolveReference(&url.URL{Path: "/api/oauth/profile"})
	return fetchClaudeProfile(ctx, monitor.httpClient, endpoint.String(), credentials.AccessToken, monitor.claudeCodeUserAgent())
}

func (monitor *Monitor) readClaudeProfileWithRefresh(ctx context.Context, login *savedLogin, credentials Credentials) (claudeProfileResponse, Credentials, time.Time, error) {
	profile, retryAt, err := monitor.readClaudeProfile(ctx, credentials)
	if requiresSignIn(err) {
		refreshed, refreshErr := login.RefreshAfterUnauthorized(ctx, credentials)
		if refreshErr != nil {
			return claudeProfileResponse{}, credentials, retryAt, refreshErr
		}
		credentials = refreshed
		profile, retryAt, err = monitor.readClaudeProfile(ctx, credentials)
	}
	return profile, credentials, retryAt, err
}

// RecheckClaudeSubscription reads the Claude account's profile immediately
// after Anthropic refuses a request with HTTP 403. It updates the account's
// live subscription state and reports whether Anthropic confirmed no active
// subscription.
func (monitor *Monitor) RecheckClaudeSubscription(accountKey store.AccountKey) bool {
	pool, err := ReadPool(monitor.dataDirectory)
	if err != nil {
		return false
	}
	index := slices.IndexFunc(pool, func(account PoolAccount) bool { return account.Key == accountKey })
	if index < 0 || pool[index].Provider != ProviderClaude {
		return false
	}
	account := pool[index]
	monitor.mutex.Lock()
	monitored := monitor.monitoredAccountLocked(account)
	login := monitored.savedLogin
	monitor.mutex.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), accountReadTimeout)
	defer cancel()
	initialCredentials, err := login.Credentials(ctx)
	if err != nil {
		return false
	}
	startedAt := time.Now()
	profile, credentials, retryAt, err := monitor.readClaudeProfileWithRefresh(ctx, login, initialCredentials)
	if err != nil {
		return false
	}
	monitor.mutex.Lock()
	previous := monitored.fact
	if previous.ClaudeProfileReadAt.After(startedAt) {
		inactive := previous.ClaudeSubscriptionInactive
		monitor.mutex.Unlock()
		return inactive
	}
	updated := previous
	updated.Provider = ProviderClaude
	updated.AccountKey = account.Key
	updated.DisplayName = account.DisplayName
	if updated.Credentials.AccountID == "" || (credentials != initialCredentials && previous.Credentials == initialCredentials) {
		updated.Credentials = credentials
	}
	applyClaudeSubscription(&updated, account.AccountID, claudePlanFromProfile(profile.Organization), profile.Organization.subscriptionInactive(), startedAt)
	updateClaudeSharedState(&updated, time.Now())
	availabilityChange := describeAccountAvailabilityChange(previous, updated, account.Email)
	monitored.fact = updated
	monitor.mutex.Unlock()
	if availabilityChange != "" {
		log.Print(availabilityChange)
	}
	nextProfileRead := startedAt.Add(monitor.claudeUsageReadInterval)
	if retryAt.After(nextProfileRead) {
		nextProfileRead = retryAt
	}
	if saveErr := monitor.saveClaudeAllowanceCache(login.home, claudeAllowanceCache{
		Sample:               updated.AllowanceSample,
		Restrictions:         updated.ClaudeRestrictions,
		ProfileReadAt:        startedAt,
		ProfileReadAfter:     nextProfileRead,
		SubscriptionInactive: updated.ClaudeSubscriptionInactive,
	}); saveErr != nil {
		log.Printf("%s: could not save Claude subscription state: %v", account.DisplayName, saveErr)
	}
	return updated.ClaudeSubscriptionInactive
}

func clearClaudeRestrictionsFromSample(fact *AccountRoutingFact, sample AllowanceSample) {
	fact.ClaudeRestrictions = mergeClaudeRestrictions(nil, fact.ClaudeRestrictions)
	for scope, restriction := range fact.ClaudeRestrictions {
		for _, window := range sample.Windows {
			if claudeWindowAtLimit(window) || !window.ObservedAt.After(restriction.ObservedAt) {
				continue
			}
			windowScope := claudeWindowRestrictionScope(window)
			scopeMatches := windowScope == scope || (scope != "" && ClaudeModelFamily(window.ModelName) == scope)
			if !scopeMatches {
				continue
			}
			if restriction.Claim != "" && claudeWindowClaim(window) != restriction.Claim {
				continue
			}
			fact.ClaudeRestrictions[scope] = ClaudeRestriction{ObservedAt: window.ObservedAt}
		}
	}
}

// readClaudeAllowance reads the account's usage as the newest Claude Code the
// proxy has served reads it.
func (monitor *Monitor) readClaudeAllowance(ctx context.Context, account PoolAccount, credentials Credentials) (AllowanceSample, time.Time, error) {
	endpoint := monitor.claudeOrigin.ResolveReference(&url.URL{Path: "/api/oauth/usage", RawQuery: "cedar_ember=1&skip_spend=1"})
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return AllowanceSample{}, time.Time{}, err
	}
	setClaudeOAuthHeaders(request, credentials.AccessToken)
	request.Header.Set("User-Agent", monitor.claudeCodeUserAgent())
	response, err := monitor.httpClient.Do(request)
	if err != nil {
		return AllowanceSample{}, time.Time{}, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		io.Copy(io.Discard, io.LimitReader(response.Body, maximumRefreshResponseBytes))
		err := fmt.Errorf("Claude usage returned HTTP %d", response.StatusCode)
		if response.StatusCode == http.StatusUnauthorized {
			err = signInRequired(err)
		}
		if response.StatusCode == http.StatusTooManyRequests {
			err = fmt.Errorf("%w: %v", errUsageReadThrottled, err)
		}
		return AllowanceSample{}, claudeRetryAfter(response.Header, time.Now()), err
	}
	var usage claudeUsageResponse
	if err := json.NewDecoder(io.LimitReader(response.Body, maximumRefreshResponseBytes)).Decode(&usage); err != nil {
		return AllowanceSample{}, time.Time{}, err
	}
	sample, err := usage.sample(account, time.Now())
	if err == nil {
		monitor.recordWeeklyAllowance(account.Key, sample)
	}
	return sample, time.Time{}, err
}

func setClaudeOAuthHeaders(request *http.Request, token string) {
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("anthropic-beta", "oauth-2025-04-20")
	request.Header.Set("anthropic-version", "2023-06-01")
	request.Header.Set("Accept", "application/json")
}

func (monitor *Monitor) reserveClaudeUsageRead(accountDirectory string, now time.Time) (claudeAllowanceCache, bool, error) {
	cache, usageDue, _, err := monitor.reserveClaudeReads(accountDirectory, now)
	return cache, usageDue, err
}

func (monitor *Monitor) reserveClaudeReads(accountDirectory string, now time.Time) (claudeAllowanceCache, bool, bool, error) {
	var cache claudeAllowanceCache
	var usageDue, profileDue bool
	err := monitor.withClaudeAllowanceCache(accountDirectory, func(existing claudeAllowanceCache) (claudeAllowanceCache, error) {
		cache = existing
		if !now.Before(existing.ReadAfter) {
			usageDue = true
			cache.ReadAfter = now.Add(monitor.claudeUsageReadInterval)
		}
		if !now.Before(existing.ProfileReadAfter) {
			profileDue = true
			cache.ProfileReadAfter = now.Add(monitor.claudeUsageReadInterval)
		}
		return cache, nil
	})
	return cache, usageDue, profileDue, err
}

func (monitor *Monitor) saveClaudeAllowanceCache(accountDirectory string, incoming claudeAllowanceCache) error {
	return monitor.withClaudeAllowanceCache(accountDirectory, func(existing claudeAllowanceCache) (claudeAllowanceCache, error) {
		if incoming.ProfileReadAt.After(existing.ProfileReadAt) {
			existing.ProfileReadAt = incoming.ProfileReadAt
			existing.SubscriptionInactive = incoming.SubscriptionInactive
			if incoming.Sample.Plan != "" {
				existing.Sample.Plan = incoming.Sample.Plan
			}
		}
		if existing.SubscriptionInactive {
			existing.Sample = AllowanceSample{AccountID: cmp.Or(incoming.Sample.AccountID, existing.Sample.AccountID), Plan: existing.Sample.Plan}
			existing.Restrictions = nil
		} else {
			existing.Sample = mergeClaudeAllowance(existing.Sample, incoming.Sample)
			existing.Restrictions = mergeClaudeRestrictions(existing.Restrictions, incoming.Restrictions)
		}
		if incoming.ReadAfter.After(existing.ReadAfter) {
			existing.ReadAfter = incoming.ReadAfter
		}
		if incoming.ProfileReadAfter.After(existing.ProfileReadAfter) {
			existing.ProfileReadAfter = incoming.ProfileReadAfter
		}
		return existing, nil
	})
}

func readClaudeAllowanceCache(directory string) (claudeAllowanceCache, error) {
	data, err := os.ReadFile(filepath.Join(directory, "claude-allowance.json"))
	if err != nil {
		return claudeAllowanceCache{}, err
	}
	var cache claudeAllowanceCache
	if err := json.Unmarshal(data, &cache); err != nil {
		return claudeAllowanceCache{}, err
	}
	return cache, nil
}

func (monitor *Monitor) withClaudeAllowanceCache(directory string, operation func(claudeAllowanceCache) (claudeAllowanceCache, error)) error {
	return withFileLock(filepath.Join(directory, "claude-allowance.lock"), func() error {
		path := filepath.Join(directory, "claude-allowance.json")
		var cache claudeAllowanceCache
		data, err := os.ReadFile(path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err == nil {
			if err := json.Unmarshal(data, &cache); err != nil {
				return err
			}
		}
		updated, err := operation(cache)
		if err != nil {
			return err
		}
		encoded, err := json.MarshalIndent(updated, "", "  ")
		if err != nil {
			return err
		}
		encoded = append(encoded, '\n')
		// Most calls only find the next read is not due yet; they leave the
		// file as it is.
		if bytes.Equal(encoded, data) {
			return nil
		}
		return writeAtomicData(path, encoded)
	})
}

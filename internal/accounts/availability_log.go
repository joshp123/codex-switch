package accounts

import (
	"fmt"
	"strings"
	"time"

	"github.com/joshp123/codex-switch/internal/logtime"
)

// describeAccountAvailabilityChange returns the proxy log line for an account
// whose availability changed since the previous refresh, or "" when nothing an
// operator needs to know has changed. Allowance percentages and repeated
// failures of the same kind do not count as changes; the first observation
// after the proxy starts always does, and so does a stored reset granted,
// spent or no longer listed.
func describeAccountAvailabilityChange(previous, current AccountRoutingFact, email string) string {
	firstObservation := previous.AccountKey == ""
	stateChanged := previous.AccountState != current.AccountState
	subscriptionChanged := previous.ClaudeSubscriptionInactive != current.ClaudeSubscriptionInactive
	planChanged := previous.AllowanceSample.Plan != current.AllowanceSample.Plan
	modelListChanged := (previous.SupportedModelSlugs == nil) != (current.SupportedModelSlugs == nil)
	allowanceReadChanged := allowanceReadFailing(previous) != allowanceReadFailing(current)
	modelListReadChanged := (previous.ModelListCause == nil) != (current.ModelListCause == nil)
	now := time.Now()
	reserveReason := ReserveStatus(current, now)
	reserveChanged := ReserveStatus(previous, now) != reserveReason
	storedResets := describeStoredResets(current, now)
	storedResetsChanged := describeStoredResets(previous, now) != storedResets
	if !firstObservation && !stateChanged && !subscriptionChanged && !planChanged && !modelListChanged && !allowanceReadChanged && !modelListReadChanged && !reserveChanged && !storedResetsChanged {
		return ""
	}
	identity := current.DisplayName
	details := []string{}
	for _, detail := range []string{email, current.AllowanceSample.Plan} {
		if detail != "" {
			details = append(details, detail)
		}
	}
	if len(details) > 0 {
		identity += " (" + strings.Join(details, ", ") + ")"
	}

	var state string
	switch current.AccountState {
	case AccountReady:
		state = "available"
	case AccountLimited:
		state = "OpenAI reports its usage limit reached"
		if current.Provider == ProviderClaude {
			state = "Claude reports its usage limit reached"
		}
	case AccountSignInRequired:
		// "signed out" already says that sign-in is required.
		reason := current.AccountStateCause
		if credentialError, ok := reason.(*credentialError); ok && credentialError.Cause != nil {
			reason = credentialError.Cause
		}
		state = fmt.Sprintf("signed out (%v); run: codex-switch login %q", reason, current.DisplayName)
		if current.Provider == ProviderClaude {
			state = fmt.Sprintf("signed out (%v); run: codex-switch login --claude %q", reason, current.DisplayName)
		}
	case AccountCredentialsUnavailable:
		state = fmt.Sprintf("cannot read its saved login: %v", current.AccountStateCause)
	case AccountUsageCheckFailed:
		state = fmt.Sprintf("available, but its allowance could not be read: %v", current.AccountStateCause)
	default:
		state = "state " + string(current.AccountState)
	}
	if current.Provider == ProviderClaude && current.ClaudeSubscriptionInactive && current.AccountState.Eligible() {
		state = "no active Claude subscription"
	} else if reserveReason != "" && current.AccountState.Eligible() {
		state = reserveReason
	}
	line := identity + ": " + state
	if allowanceReadFailing(current) {
		line += fmt.Sprintf(" (its allowance could not be read again, so routing uses the reading from %s: %v)",
			logtime.Format(current.AllowanceSample.ObservedAt), current.AccountStateCause)
	}
	if allowance := describeAllowanceWindows(current.AllowanceSample); allowance != "" {
		line += "; " + allowance
	}
	if storedResets != "" {
		line += "; " + storedResets
	}
	switch {
	case current.ModelListCause != nil && current.SupportedModelSlugs == nil:
		line += fmt.Sprintf("; its model list could not be read, so model requests skip it: %v", current.ModelListCause)
	case current.ModelListCause != nil:
		line += fmt.Sprintf("; its model list could not be read again, so routing uses the earlier list: %v", current.ModelListCause)
	}
	return line
}

// allowanceReadFailing reports an account whose latest allowance read failed
// while routing keeps using an earlier reading.
func allowanceReadFailing(fact AccountRoutingFact) bool {
	return fact.AccountStateCause != nil && !fact.AllowanceSample.ObservedAt.IsZero() &&
		(fact.AccountState == AccountReady || fact.AccountState == AccountLimited)
}

func describeAllowanceWindows(sample AllowanceSample) string {
	windows := make([]string, 0, len(sample.Windows))
	for _, window := range sample.Windows {
		label := AllowancePeriodLabel(window.DurationSeconds)
		if window.ModelName != "" {
			label += " (" + window.ModelName + ")"
		} else if window.ModelID != "" {
			label += " (" + window.ModelID + ")"
		}
		windows = append(windows, fmt.Sprintf("%s %.0f%% used, %.0f%% free, resets %s",
			label, window.UsedPercent, 100-window.UsedPercent,
			logtime.Format(window.ResetsAt)))
	}
	return strings.Join(windows, "; ")
}

// AllowancePeriodLabel names an allowance window the way the proxy log and the
// status command show it.
func AllowancePeriodLabel(seconds int64) string {
	switch seconds {
	case 5 * 3600:
		return "5-hour"
	case 7 * 86400:
		return "weekly"
	}
	if seconds >= 86400 && seconds%86400 == 0 {
		return fmt.Sprintf("%d days", seconds/86400)
	}
	if seconds >= 3600 && seconds%3600 == 0 {
		return fmt.Sprintf("%d hours", seconds/3600)
	}
	return (time.Duration(seconds) * time.Second).String()
}

package accounts

import "time"

type AccountState string

const (
	AccountReady                  AccountState = "ready"
	AccountUsageCheckPending      AccountState = "usage-check-pending"
	AccountSignInRequired         AccountState = "sign-in-required"
	AccountCredentialsUnavailable AccountState = "credentials-unavailable"
	AccountLimited                AccountState = "limited"
	AccountUsageCheckFailed       AccountState = "usage-check-failed"
)

func (s AccountState) Eligible() bool {
	return s == AccountReady || s == AccountUsageCheckPending || s == AccountUsageCheckFailed
}

type ReportedWindow struct {
	ObservedAt      time.Time
	LimitReached    bool
	ModelID         string
	ModelName       string
	UsedPercent     float64
	DurationSeconds int64
	ResetsAt        time.Time
}

type AllowanceSample struct {
	AccountID             string
	Plan                  string
	Allowed               bool
	LimitReached          bool
	ObservedAt            time.Time
	AvailableResetCredits *uint32
	// StoredResets are the resets Anthropic listed for a Claude account at
	// StoredResetsReadAt, which is zero until it has answered. A Codex
	// account's are its reset credits, on AccountRoutingFact.
	StoredResets       []StoredReset
	StoredResetsReadAt time.Time
	// NoResetsReason is Anthropic's reason for listing a Claude account no
	// resets, such as no_grant, or cli_version when it lists them only for a
	// newer Claude Code than the proxy read as. It is empty when Anthropic
	// lists the account's resets.
	NoResetsReason string
	// CreditBalance is the account's usage credit balance; nil when OpenAI
	// reports none.
	CreditBalance *float64
	Windows       []ReportedWindow
}

// IncludedAllowanceLeft reports whether a Codex account can work on the
// allowance its plan includes: OpenAI allows it, and no window shared by all
// models is used up. Once that allowance is used up OpenAI reports the
// account not allowed, although it still serves an account that holds usage
// credits, and draws them.
func IncludedAllowanceLeft(sample AllowanceSample, now time.Time) bool {
	_, weeklyKnown := AnalyseAllowance(sample, AccountReady, now, Weekly)
	return weeklyKnown && !includedAllowanceUsedUp(sample, now)
}

// usageCreditsMayBeDrawn reports whether routing may send work to a Codex
// account to draw its usage credits: it reports a weekly window, its included
// allowance is used up, and its balance is above the cutoff for new work.
func usageCreditsMayBeDrawn(sample AllowanceSample, now time.Time, floor int) bool {
	_, weeklyKnown := AnalyseAllowance(sample, AccountReady, now, Weekly)
	return weeklyKnown && sample.CreditBalance != nil && *sample.CreditBalance > float64(floor) && includedAllowanceUsedUp(sample, now)
}

// includedAllowanceUsedUp reports whether OpenAI reports a Codex account at
// its limit, or a window shared by all models used up.
func includedAllowanceUsedUp(sample AllowanceSample, now time.Time) bool {
	if !sample.Allowed || sample.LimitReached {
		return true
	}
	for _, window := range sample.Windows {
		if window.ModelID == "" && window.ModelName == "" && window.UsedPercent >= 100 && window.ResetsAt.After(now) {
			return true
		}
	}
	return false
}

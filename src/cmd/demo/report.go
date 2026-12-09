package main

import (
	"fmt"
	"io"
	"strings"
	"time"

	"draftea/wallet/internal/betting/app"
	"draftea/wallet/internal/money"
)

const (
	ruleWidth  = 76
	labelWidth = 20
	// Odds are shown with at least this many decimals: 2.50, 1.875.
	minOddsDecimals = 2
	oddsDecimals    = 4
	centsPerPeso    = 100
)

// report lays out a scenario as a title, sections of aligned fields, and a verdict, so the output
// reads the same way for every scenario. Write errors are dropped on purpose: the output is
// stdout, and a failed write there has nowhere better to be reported.
type report struct {
	out io.Writer
}

func (r report) printf(format string, args ...any) { _, _ = fmt.Fprintf(r.out, format, args...) }

func (r report) title(name, claim string) {
	rule := strings.Repeat("=", ruleWidth)
	r.printf("\n%s\n %s\n %s\n%s\n", rule, strings.ToUpper(strings.ReplaceAll(name, "-", " ")), claim, rule)
}

func (r report) section(name string) {
	r.printf("\n%s\n", name)
}

func (r report) field(label string, value any) {
	r.printf("  %-*s %v\n", labelWidth, label, value)
}

func (r report) bet(res app.Result) {
	outcome := "accepted, new bet"
	if res.Replayed {
		outcome = "replayed, the stored bet was returned"
	}
	r.field("outcome", outcome)
	r.field("bet", res.Bet.ID)
	r.field("stake", fmt.Sprintf("%s at %s, payout %s", mxn(res.Bet.Stake.Amount), odds(res.Bet.Odds), mxn(res.Bet.Payout.Amount)))
	r.field("key_day", res.Bet.KeyDay.Format(time.DateOnly))
	r.balance(res.Balance.Available, res.Balance.Reserved, res.Balance.Version)
}

func (r report) balance(available, reserved, version int64) {
	r.field("balance", fmt.Sprintf("available %s, reserved %s (version %d)", mxn(available), mxn(reserved), version))
}

func (r report) rejected(err error) {
	r.field("outcome", "rejected: "+describe(err))
	r.field("written", "nothing: no bet, no ledger entry, no event")
}

func (r report) pass(text string) {
	r.printf("\nPASS  %s\n", text)
}

func (r report) inspect(userID fmt.Stringer) {
	r.printf("\nInspect the rows:  make inspect USER_ID=%s\n", userID)
}

func mxn(minor int64) string {
	return fmt.Sprintf("%d.%02d %s", minor/centsPerPeso, minor%centsPerPeso, money.CurrencyMXN)
}

// odds prints scaled odds as a decimal without trailing zeros beyond two places: 25000 is 2.50.
func odds(o money.Odds) string {
	s := strings.TrimRight(fmt.Sprintf("%d.%0*d", o/money.OddsScale, oddsDecimals, o%money.OddsScale), "0")
	whole, decimals, _ := strings.Cut(s, ".")
	return whole + "." + decimals + strings.Repeat("0", max(0, minOddsDecimals-len(decimals)))
}

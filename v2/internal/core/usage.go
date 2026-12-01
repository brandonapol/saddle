package core

import (
	"cmp"
	"slices"
	"time"
)

// Price is dollars per million tokens, for a CLI that reports no cost:
// config's [providers.<name>.price].
type Price struct{ In, Out float64 }

// Usage is tokens and dollars: one row of the usage table (a minute of one
// task on one provider and model), or a sum of rows, where a field the rows
// did not share is zero.
type Usage struct {
	Minute   int64   `json:"minute,omitempty"` // Unix minutes
	Task     int64   `json:"task,omitempty"`
	Provider string  `json:"provider,omitempty"`
	Model    string  `json:"model,omitempty"`
	In       int64   `json:"tokens_in"`
	Out      int64   `json:"tokens_out"`
	Cost     float64 `json:"cost"`
	Estimate bool    `json:"estimate,omitempty"` // some of Cost was priced from config, not reported
}

// Priced gives u a cost. What the CLI reported stands. Tokens that came with
// no cost are priced from p and the figure is marked an estimate; with no
// price either, the cost stays zero.
func (u Usage) Priced(p Price) Usage {
	if u.Cost == 0 && p != (Price{}) && (u.In > 0 || u.Out > 0) {
		u.Cost = (float64(u.In)*p.In + float64(u.Out)*p.Out) / 1e6
		u.Estimate = true
	}
	return u
}

func (u *Usage) add(r Usage) {
	u.In, u.Out, u.Cost, u.Estimate = u.In+r.In, u.Out+r.Out, u.Cost+r.Cost, u.Estimate || r.Estimate
}

// Totals adds rows up per task and provider, ordered by task then provider.
// Each row is priced first with its provider's price.
func Totals(rows []Usage, prices map[string]Price) []Usage {
	type key struct {
		task     int64
		provider string
	}
	at := map[key]int{}
	out := []Usage{}
	for _, r := range rows {
		k := key{r.Task, r.Provider}
		i, ok := at[k]
		if !ok {
			i, at[k] = len(out), len(out)
			out = append(out, Usage{Task: r.Task, Provider: r.Provider})
		}
		out[i].add(r.Priced(prices[r.Provider]))
	}
	slices.SortFunc(out, func(a, b Usage) int {
		return cmp.Or(cmp.Compare(a.Task, b.Task), cmp.Compare(a.Provider, b.Provider))
	})
	return out
}

// Quota is what config says of one provider's quota period.
type Quota struct {
	Period time.Duration // its length: [providers.<name>] window; 0 means 5h
	Budget float64       // dollars of usage one period allows; 0 is unset
	Price  Price
}

// Window sums what a provider used in its current quota period, which is
// taken to be the Period that ends at now: no CLI says when its own began.
// share is the cost over the budget, and 0 when no budget is set. It is what
// the budget mode compares with [budget] share.
func Window(rows []Usage, provider string, q Quota, now time.Time) (sum Usage, share float64) {
	if q.Period <= 0 {
		q.Period = 5 * time.Hour
	}
	sum.Provider = provider
	from, to := now.Add(-q.Period).Unix(), now.Unix()
	for _, r := range rows {
		// A row covers its whole minute; it counts if any of that is inside.
		if r.Provider == provider && (r.Minute+1)*60 > from && r.Minute*60 <= to {
			sum.add(r.Priced(q.Price))
		}
	}
	if q.Budget > 0 {
		share = sum.Cost / q.Budget
	}
	return sum, share
}

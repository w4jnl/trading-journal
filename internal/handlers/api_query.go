package handlers

import (
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/w4jnl/trading-journal/internal/journal"
)

// The pages ignore a filter value they do not know: a stale bookmark still
// opens. An API caller must hear about it. A model that mistypes a date
// would otherwise review the whole log and report on the wrong trades.

// queryCheck collects the first thing wrong with a request's query.
type queryCheck struct {
	r   *http.Request
	err error
}

func (c *queryCheck) values(name string) []string {
	var out []string
	for _, v := range c.r.URL.Query()[name] {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func (c *queryCheck) fail(format string, args ...any) {
	if c.err == nil {
		c.err = badInput(format, args...)
	}
}

// oneOf requires every value of name to be one of allowed.
func (c *queryCheck) oneOf(name string, allowed ...string) {
	for _, v := range c.values(name) {
		if !slices.Contains(allowed, v) {
			c.fail("bad %s %q; expected %s", name, v, strings.Join(allowed, ", "))
		}
	}
}

// whole requires name to be a whole number of at least lo.
func (c *queryCheck) whole(name string, lo int64) {
	for _, v := range c.values(name) {
		if n, err := strconv.ParseInt(v, 10, 64); err != nil || n < lo {
			c.fail("bad %s %q; expected a whole number from %d", name, v, lo)
		}
	}
}

// days requires from and to to be dates in order; resolve turns the
// keywords (today, yesterday, last) into dates where they are allowed.
func (c *queryCheck) days(tz *time.Location, resolve func(string) string) {
	parse := func(name string) (t time.Time, ok bool) {
		for _, v := range c.values(name) {
			d, err := time.ParseInLocation("2006-01-02", resolve(v), tz)
			if err != nil {
				c.fail("bad %s %q; expected YYYY-MM-DD", name, v)
				return t, false
			}
			t, ok = d, true
		}
		return t, ok
	}
	from, okFrom := parse("from")
	to, okTo := parse("to")
	if okFrom && okTo && to.Before(from) {
		c.fail("to is before from")
	}
}

// accountFilters requires filter values the account resolver understands.
func (c *queryCheck) accountFilters() {
	c.whole("account_id", 1)
	for _, v := range c.values("filter") {
		if id, ok := strings.CutPrefix(v, "acc:"); ok {
			if _, err := strconv.ParseInt(id, 10, 64); err == nil {
				continue
			}
		} else if slug, ok := strings.CutPrefix(v, "type:"); ok && slug != "" {
			continue
		}
		c.fail("bad filter %q; expected acc:<id> or type:<slug>", v)
	}
}

// checkTradeQuery refuses what parseTradeFilters would drop.
func (h *Handlers) checkTradeQuery(r *http.Request) error {
	c := &queryCheck{r: r}
	tz := h.localTZ()
	c.accountFilters()
	c.oneOf("direction", "long", "short")
	c.oneOf("horizon", "scalp", "intraday", "swing", "long-term")
	c.oneOf("outcome", "win", "loss", "breakeven")
	c.oneOf("risk", "planned", "past-stop")
	c.oneOf("status", "open", "closed")
	c.days(tz, func(v string) string { return h.resolveDayKeyword(r.Context(), v, tz) })
	sorts := make([]string, 0, len(tradeSortColumns))
	for k := range tradeSortColumns {
		sorts = append(sorts, k)
	}
	slices.Sort(sorts)
	c.oneOf("sort", sorts...)
	c.oneOf("dir", "asc", "desc")
	c.whole("page", 1)
	return c.err
}

// checkJournalQuery refuses what parseJournalFilters would drop.
func checkJournalQuery(r *http.Request, tz *time.Location) error {
	c := &queryCheck{r: r}
	c.days(tz, func(v string) string { return v })
	c.oneOf("scope", "day", "week", "trade", "group")
	c.oneOf("tag", "good", "neutral", "bad", "untagged")
	for _, v := range c.values("strategy") {
		if id, err := strconv.ParseInt(v, 10, 64); v != "none" && (err != nil || id < 1) {
			c.fail("bad strategy %q; expected a strategy id or none", v)
		}
	}
	for _, v := range c.values("mistake") {
		if v != "none" && !journal.ValidLabel(journal.KindMistake, strings.ToLower(v)) {
			c.fail("unknown mistake %q; GET /api/v1/journal/labels lists them", v)
		}
	}
	for _, v := range c.values("emotion") {
		if !journal.ValidLabel(journal.KindEmotion, strings.ToLower(v)) {
			c.fail("unknown emotion %q; GET /api/v1/journal/labels lists them", v)
		}
	}
	c.whole("limit", 1)
	c.whole("offset", 0)
	return c.err
}

// Rounding at the API's edge: cents for money, four decimals for ratios, and
// eight for prices, which is finer than any tick and coarser than the noise.
func roundMoney(v float64) float64 { return roundTo(v, 1e2) }
func roundRatio(v float64) float64 { return roundTo(v, 1e4) }
func roundPrice(v float64) float64 { return roundTo(v, 1e8) }

func roundTo(v, scale float64) float64 {
	r := math.Round(v*scale) / scale
	if r == 0 {
		return 0 // never -0
	}
	return r
}

func roundPtr(p *float64, round func(float64) float64) *float64 {
	if p == nil {
		return nil
	}
	v := round(*p)
	return &v
}

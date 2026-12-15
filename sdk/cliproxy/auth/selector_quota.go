package auth

import (
	"context"
	"math"
	"strconv"
	"strings"
	"time"

	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

// QuotaAwareSelector ranks new bindings using passive upstream observations.
// Keep this off the scheduler fast path: its rotation bypasses Selector.Pick.
type QuotaAwareSelector struct {
	rotation RoundRobinSelector
}

func (s *QuotaAwareSelector) Pick(ctx context.Context, provider, model string, opts cliproxyexecutor.Options, auths []*Auth) (*Auth, error) {
	if isAntigravityPromptCacheKeepalive(provider, auths, opts) {
		return nil, unboundKeepaliveError()
	}
	now := time.Now()
	available, err := getSelectorAvailableAuths(ctx, auths, provider, model, now)
	if err != nil {
		return nil, err
	}
	available = preferCodexWebsocketAuths(ctx, provider, available)
	return s.rotation.pickAvailable(provider, model, quotaCandidates(available, model, now)), nil
}

type quotaRank struct {
	reset     int64
	used      float64
	exhausted bool
}

// Unknown observations stay in rotation so a cold account can acquire data.
// Exhaustion is advisory: only upstream cooldowns can make a route unavailable.
func quotaCandidates(available []*Auth, model string, now time.Time) []*Auth {
	if len(available) < 2 {
		return available
	}
	var best quotaRank
	ranks := make([]quotaRank, len(available))
	for i, a := range available {
		rank := rankQuota(a, model, now)
		ranks[i] = rank
		if rank.exhausted || rank.reset == 0 {
			continue
		}
		if best.reset == 0 || rank.reset < best.reset || (rank.reset == best.reset && rank.used < best.used) {
			best = rank
		}
	}
	// Preserve ID order for successorIndex, including unknowns between known ties.
	winners := make([]*Auth, 0, len(available))
	for i, rank := range ranks {
		if !rank.exhausted && (rank.reset == 0 || rank == best) {
			winners = append(winners, available[i])
		}
	}
	if len(winners) == 0 {
		return available
	}
	return winners
}

func rankQuota(a *Auth, model string, now time.Time) quotaRank {
	q := a.Quota
	if q.ObservedAt.IsZero() || q.ObservedAt.After(now) {
		return quotaRank{}
	}
	var rank quotaRank
	signals := q.Signals
	// Use the most constrained remaining fraction to break equal reset times.
	window := func(reset int64, raw string, scale float64, rejected bool) {
		if reset <= now.Unix() {
			return
		}
		used, err := strconv.ParseFloat(raw, 64)
		if rejected {
			rank.exhausted = true
			return
		}
		if err != nil || math.IsNaN(used) || math.IsInf(used, 0) || used < 0 {
			return
		}
		rank.exhausted = rank.exhausted || used >= scale
		rank.used = max(rank.used, used/scale)
		if rank.reset == 0 || reset < rank.reset {
			rank.reset = reset
		}
	}
	switch a.Provider {
	case "claude":
		for _, name := range []string{"5h", "7d"} {
			prefix := "Anthropic-Ratelimit-Unified-" + name + "-"
			reset, err := strconv.ParseInt(signals[prefix+"Reset"], 10, 64)
			if err != nil {
				continue
			}
			window(reset, signals[prefix+"Utilization"], 1, strings.EqualFold(signals[prefix+"Status"], "rejected"))
		}
	case "codex":
		codexWindows := func(prefix string) {
			var firstReset int64
			denied := strings.EqualFold(signals[prefix+"Limit-Reached"], "true") || strings.EqualFold(signals[prefix+"Allowed"], "false")
			for _, name := range []string{"Primary-", "Secondary-"} {
				key := prefix + name
				reset, err := strconv.ParseInt(signals[key+"Reset-At"], 10, 64)
				if err != nil {
					seconds, err := strconv.ParseInt(signals[key+"Reset-After-Seconds"], 10, 32)
					if err != nil || seconds <= 0 {
						continue
					}
					reset = q.ObservedAt.Unix() + seconds
				}
				if reset > 0 && (firstReset == 0 || reset < firstReset) {
					firstReset = reset
				}
				window(reset, signals[key+"Used-Percent"], 100, false)
			}
			// The denial describes the whole group, not each individual window.
			if denied && firstReset > now.Unix() {
				rank.exhausted = true
			}
		}
		codexWindows("X-Codex-")
		model = canonicalModelLookupKey(model)
		for key, name := range signals {
			if strings.HasPrefix(key, "X-Codex-") && strings.HasSuffix(key, "-Limit-Name") && strings.EqualFold(name, model) {
				codexWindows(strings.TrimSuffix(key, "Limit-Name"))
			}
		}
	}
	return rank
}

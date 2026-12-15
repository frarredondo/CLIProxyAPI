package auth

import (
	"context"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/logging"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

func TestQuotaAwareManager(t *testing.T) {
	const model = "claude-quota-test"
	ctx := WithSkipPersist(context.Background())
	for _, sticky := range []bool{false, true} {
		t.Run("affinity="+strconv.FormatBool(sticky), func(t *testing.T) {
			var selector Selector = &QuotaAwareSelector{}
			if sticky {
				affinity := NewSessionAffinitySelector(selector)
				defer affinity.Stop()
				selector = affinity
			}
			m := NewManager(nil, selector, nil)
			m.RegisterExecutor(schedulerTestExecutor{provider: "claude"})
			observe := func(id string, delay time.Duration) {
				c := logging.WithFreshResponseHeadersHolder(ctx)
				logging.SetResponseHeaders(c, http.Header{
					"Anthropic-Ratelimit-Unified-5h-Reset":       {strconv.FormatInt(time.Now().Add(delay).Unix(), 10)},
					"Anthropic-Ratelimit-Unified-5h-Utilization": {"0.5"},
				})
				m.MarkResult(c, Result{AuthID: id, Provider: "claude", Model: model, Success: true})
			}
			for _, id := range []string{"quota-a", "quota-b"} {
				if _, err := m.Register(ctx, &Auth{ID: id, Provider: "claude", Status: StatusActive}); err != nil {
					t.Fatal(err)
				}
				registry.GetGlobalRegistry().RegisterClient(id, "claude", []*registry.ModelInfo{{ID: model}})
				t.Cleanup(func() { registry.GetGlobalRegistry().UnregisterClient(id) })
			}
			pick := func(session, want string) {
				t.Helper()
				opts := cliproxyexecutor.Options{Headers: http.Header{"X-Claude-Code-Session-Id": {session}}}
				got, _, _, err := m.pickNextMixed(ctx, []string{"claude"}, model, opts, nil)
				if err != nil {
					t.Fatal(err)
				}
				if got.ID != want {
					t.Fatalf("session %s got %s, want %s", session, got.ID, want)
				}
			}
			observe("quota-a", time.Hour)
			observe("quota-b", 20*time.Minute)
			pick("first", "quota-b")
			pick("second", "quota-b")
			observe("quota-a", 5*time.Minute)
			if sticky {
				pick("first", "quota-b")
			}
			pick("third", "quota-a")
			m.MarkResult(ctx, Result{AuthID: "quota-a", Provider: "claude", Model: model, Error: &Error{HTTPStatus: 429, Message: "quota"}})
			pick("third", "quota-b")
		})
	}
}

func TestQuotaAwareRanking(t *testing.T) {
	now := time.Unix(1800000000, 0)
	a := &Auth{ID: "a", Provider: "claude"}
	b := &Auth{ID: "b", Provider: "claude"}
	pool := []*Auth{a, b}
	for _, tc := range []struct {
		name, reset, used, weekly string
		want                      string
	}{
		{"soonest", "1800000010", "0.9", "", "a"},
		{"capacity", "1800000020", "0.7", "", "b"},
		{"weekly first", "1800000030", "0.7", "0.8", "a"},
		{"over cap", "1800000010", "1.02", "", "b"},
		{"weekly spent", "1800000010", "0.2", "1", "b"},
		{"expired", "1799999999", "0.2", "", "ab"},
		{"invalid", "1800000010", "NaN", "", "ab"},
		{"equal", "1800000020", "0.5", "", "ab"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a.Quota = QuotaState{ObservedAt: now, Signals: map[string]string{
				"Anthropic-Ratelimit-Unified-5h-Reset": tc.reset, "Anthropic-Ratelimit-Unified-5h-Utilization": tc.used,
				"Anthropic-Ratelimit-Unified-7d-Reset": "1800000005", "Anthropic-Ratelimit-Unified-7d-Utilization": tc.weekly,
			}}
			b.Quota = QuotaState{ObservedAt: now, Signals: map[string]string{"Anthropic-Ratelimit-Unified-5h-Reset": "1800000020", "Anthropic-Ratelimit-Unified-5h-Utilization": "0.5"}}
			got := ""
			for _, a := range quotaCandidates(pool, "claude", now) {
				got += a.ID
			}
			if got != tc.want {
				t.Fatalf("got %q want %q", got, tc.want)
			}
		})
	}
}

func TestQuotaAwareCodex(t *testing.T) {
	now := time.Unix(1800000000, 0)
	a := &Auth{Provider: "codex", Quota: QuotaState{ObservedAt: now.Add(-time.Minute), Signals: map[string]string{
		"X-Codex-Primary-Reset-After-Seconds": "90", "X-Codex-Primary-Used-Percent": "30",
		"X-Codex-Secondary-Reset-At": "1800000090", "X-Codex-Secondary-Used-Percent": "50",
		"X-Codex-Special-Limit-Name": "GPT-Special", "X-Codex-Special-Primary-Reset-At": "1800000020", "X-Codex-Special-Primary-Used-Percent": "100",
	}}}
	if got := rankQuota(a, "gpt", now); got != (quotaRank{reset: 1800000030, used: 0.5}) {
		t.Fatal(got)
	}
	if !rankQuota(a, "gpt-special", now).exhausted {
		t.Fatal("ignored model limit")
	}
	for key, value := range map[string]string{"X-Codex-Limit-Reached": "true", "X-Codex-Allowed": "false"} {
		a.Quota.Signals[key] = value
		if !rankQuota(a, "gpt", now).exhausted {
			t.Fatalf("ignored %s", key)
		}
		if rankQuota(a, "gpt", now.Add(30*time.Second)).exhausted {
			t.Fatalf("%s survived the first reset", key)
		}
		delete(a.Quota.Signals, key)
	}
	if got := rankQuota(a, "gpt", now.Add(time.Hour)); got != (quotaRank{}) {
		t.Fatal(got)
	}
}

func TestQuotaAwareUnknownDoesNotCancelRanking(t *testing.T) {
	now := time.Now()
	a := &Auth{ID: "a", Provider: "claude"}
	b := &Auth{ID: "b", Provider: "claude"}
	c := &Auth{ID: "c", Provider: "codex"}
	a.Quota = QuotaState{ObservedAt: now.Add(-time.Hour), Signals: map[string]string{
		"Anthropic-Ratelimit-Unified-5h-Reset":       strconv.FormatInt(now.Add(time.Hour).Unix(), 10),
		"Anthropic-Ratelimit-Unified-5h-Utilization": "0.2",
	}}
	c.Quota = QuotaState{ObservedAt: now, Signals: map[string]string{"X-Codex-Primary-Reset-After-Seconds": "600", "X-Codex-Primary-Used-Percent": "50"}}
	s := &QuotaAwareSelector{}
	for _, want := range []string{"b", "c", "b", "c"} {
		got, err := s.Pick(context.Background(), "mixed", "model", cliproxyexecutor.Options{}, []*Auth{a, b, c})
		if err != nil || got.ID != want {
			t.Fatalf("got %v, %v want %s", got, err, want)
		}
	}
}

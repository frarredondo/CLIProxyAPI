package cliproxy

import (
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func TestQuotaAwareRoutingSelector(t *testing.T) {
	state := normalizedRoutingRuntimeState(&config.Config{Routing: config.RoutingConfig{Strategy: "quota-aware"}})
	s := newRoutingSelector(state)
	if _, ok := s.(*coreauth.QuotaAwareSelector); !ok {
		t.Fatalf("unexpected selector %T", s)
	}
}

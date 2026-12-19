package steps

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/Lipford-Dutch/onq/internal/config"
)

func TestNetworkRedirect(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://127.0.0.2/", http.StatusFound)
	}))
	defer srv.Close()
	step := &HTTP{MaxBody: 1024}
	for _, tc := range []struct {
		ctx     context.Context
		blocked string
	}{
		{(config.Config{Network: config.Network{DenyCIDRs: []netip.Prefix{netip.MustParsePrefix("127.0.0.2/32")}}}).WithNetwork(t.Context()), "127.0.0.2"},
		{(config.Config{Network: config.Network{AllowPrivate: new(false)}}).WithNetwork(t.Context()), "127.0.0.1"},
	} {
		_, err := step.Run(tc.ctx, map[string]any{"url": srv.URL})
		if err == nil || !strings.Contains(err.Error(), "network policy blocked "+tc.blocked) {
			t.Errorf("wanted %s blocked, got %v", tc.blocked, err)
		}
	}
}

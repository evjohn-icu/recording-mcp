package main

import (
	"strings"
	"testing"
)

func TestValidateListenAddress(t *testing.T) {
	for _, addr := range []string{"127.0.0.1:8788", "[::1]:8788", "localhost:8788"} {
		if err := validateListenAddress(addr, false); err != nil {
			t.Errorf("%q rejected: %v", addr, err)
		}
	}
	for _, addr := range []string{":8788", "0.0.0.0:8788", "[::]:8788", "192.0.2.1:8788", "example.com:8788"} {
		if err := validateListenAddress(addr, false); err == nil {
			t.Errorf("%q accepted without --container-bind", addr)
		}
	}
	for _, addr := range []string{"0.0.0.0:8788", "[::]:8788"} {
		if err := validateListenAddress(addr, true); err != nil {
			t.Errorf("%q rejected with --container-bind: %v", addr, err)
		}
	}
	// Container mode only permits the unspecified address, never an arbitrary
	// external interface.
	for _, addr := range []string{":8788", "192.0.2.1:8788", "example.com:8788"} {
		if err := validateListenAddress(addr, true); err == nil {
			t.Errorf("%q accepted with --container-bind", addr)
		}
	}
}

// TestValidateDailySearch pins that daily search only starts with a real
// semantic provider: the offline hash embedder and "off" must never claim RRF
// quality defaults.
func TestValidateDailySearch(t *testing.T) {
	if err := validateDailySearch(true, "openai"); err != nil {
		t.Fatalf("openai provider rejected: %v", err)
	}
	for _, provider := range []string{"hash", "off", ""} {
		err := validateDailySearch(true, provider)
		if err == nil {
			t.Fatalf("provider %q must be rejected with --daily-search", provider)
		}
		if !strings.Contains(err.Error(), "--daily-search") {
			t.Fatalf("error for %q must name the flag: %v", provider, err)
		}
	}
	for _, provider := range []string{"hash", "off", "openai", ""} {
		if err := validateDailySearch(false, provider); err != nil {
			t.Fatalf("provider %q must be accepted without --daily-search: %v", provider, err)
		}
	}
}

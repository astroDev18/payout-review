package config

import (
	"strings"
	"testing"
)

const goodToken = "operator-bridge-token-0123456789abcdef"

func partnersWith(t *testing.T, env map[string]string) (Config, error) {
	t.Helper()
	for _, name := range []string{"DEPLOYMENT", "OPERATOR_ADMIN", "OPERATOR_ADMIN_URL", "OPERATOR_ADMIN_TOKEN", "KYC_VENDOR", "HELPDESK"} {
		t.Setenv(name, env[name])
	}
	return PartnersFromEnv()
}

// Locally and in the demo every partner is simulated; a pilot starts safe (a person applies
// account actions, documents and messages off) and refuses every simulator.
func TestPartnerDefaultsAndPilotRefusals(t *testing.T) {
	cfg, err := partnersWith(t, nil)
	if err != nil || cfg.OperatorAdmin != "admin-simulator" || cfg.KYCVendor != "simulator" || cfg.Helpdesk != "simulator" {
		t.Fatalf("local defaults: %+v %v", cfg, err)
	}
	cfg, err = partnersWith(t, map[string]string{"DEPLOYMENT": "pilot"})
	if err != nil || cfg.OperatorAdmin != "manual" || cfg.KYCVendor != "off" || cfg.Helpdesk != "off" {
		t.Fatalf("pilot defaults: %+v %v", cfg, err)
	}
	for _, env := range []map[string]string{
		{"DEPLOYMENT": "pilot", "OPERATOR_ADMIN": "admin-simulator"},
		{"DEPLOYMENT": "pilot", "KYC_VENDOR": "simulator"},
		{"DEPLOYMENT": "pilot", "HELPDESK": "simulator"},
	} {
		if _, err := partnersWith(t, env); err == nil || !strings.Contains(err.Error(), "refused on a pilot") {
			t.Errorf("%v: %v", env, err)
		}
	}
	if _, err := partnersWith(t, map[string]string{"KYC_VENDOR": "jumio"}); err == nil {
		t.Error("a vendor with no adapter was accepted")
	}
}

// The admin bridge needs its URL and a strong token, and the token never crosses the internet
// in the clear.
func TestTheAdminBridgeSettings(t *testing.T) {
	ok := []string{"https://admin.operator.example/payout-review", "http://admin-bridge.internal:8080", "http://localhost:9000"}
	for _, url := range ok {
		if _, err := partnersWith(t, map[string]string{"DEPLOYMENT": "pilot", "OPERATOR_ADMIN": "http", "OPERATOR_ADMIN_URL": url, "OPERATOR_ADMIN_TOKEN": goodToken}); err != nil {
			t.Errorf("%s: %v", url, err)
		}
	}
	bad := []map[string]string{
		{"OPERATOR_ADMIN": "http", "OPERATOR_ADMIN_TOKEN": goodToken},
		{"OPERATOR_ADMIN": "http", "OPERATOR_ADMIN_URL": "http://admin.operator.example", "OPERATOR_ADMIN_TOKEN": goodToken},
		{"OPERATOR_ADMIN": "http", "OPERATOR_ADMIN_URL": "admin.operator.example", "OPERATOR_ADMIN_TOKEN": goodToken},
		{"OPERATOR_ADMIN": "http", "OPERATOR_ADMIN_URL": "https://admin.operator.example", "OPERATOR_ADMIN_TOKEN": "short"},
		{"OPERATOR_ADMIN": "simulator"},
	}
	for _, env := range bad {
		if _, err := partnersWith(t, env); err == nil {
			t.Errorf("accepted %v", env)
		}
	}
}

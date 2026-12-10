// Package config reads settings from the environment and refuses weak secrets at startup.
package config

import (
	"fmt"
	"net/url"
	"os"
	"strings"

	"payoutreview/internal/domain"
)

const minSecretLength = 32

type Config struct {
	DatabaseURL           string
	TokenSecret           []byte
	ProviderWebhookSecret []byte
	// Each processor adapter's signing keys, from PROCESSOR_KEYS_<ADAPTER> as comma-separated
	// values, newest first. An adapter without its own uses ProviderWebhookSecret.
	ProcessorKeys map[string][][]byte
	// Alert webhook keys (ALERT_WEBHOOK_KEYS, comma-separated, newest first); none means
	// ProviderWebhookSecret. Slack intake: SLACK_SIGNING_SECRETS likewise, SLACK_CHANNELS as JSON,
	// and SLACK_BOT_TOKEN to post outcomes back. Without a signing secret, Slack intake is off.
	AlertKeys     [][]byte
	SlackSecrets  [][]byte
	SlackChannels string
	SlackBotToken string
	Addr          string
	// DemoMode serves the /demo/ console, which mints tokens for anyone: local demos only.
	DemoMode         bool
	DemoGeneratorURL string
	// Pilot is an operator's deployment: the demo console, which mints tokens for anyone, can't
	// be turned on, and people sign in with a password and an authenticator code.
	Pilot bool
	// The partners we call. OPERATOR_ADMIN: admin-simulator, manual or http (with
	// OPERATOR_ADMIN_URL and OPERATOR_ADMIN_TOKEN). KYC_VENDOR and HELPDESK: simulator or off. A
	// pilot defaults to manual and off, and refuses every simulator: it acts on real accounts.
	OperatorAdmin      string
	OperatorAdminURL   string
	OperatorAdminToken string
	KYCVendor          string
	Helpdesk           string
}

func FromEnv() (Config, error) {
	cfg := Config{
		DatabaseURL:           os.Getenv("DATABASE_URL"),
		TokenSecret:           []byte(os.Getenv("TOKEN_SECRET")),
		ProviderWebhookSecret: []byte(os.Getenv("PROVIDER_WEBHOOK_SECRET")),
		Addr:                  os.Getenv("ADDR"),
		DemoMode:              os.Getenv("DEMO_MODE") == "1",
		Pilot:                 os.Getenv("DEPLOYMENT") == "pilot",
		DemoGeneratorURL:      os.Getenv("DEMO_GENERATOR_URL"),
		ProcessorKeys:         processorKeys(),
		AlertKeys:             keyList("ALERT_WEBHOOK_KEYS"),
		SlackSecrets:          keyList("SLACK_SIGNING_SECRETS"),
		SlackChannels:         os.Getenv("SLACK_CHANNELS"),
		SlackBotToken:         os.Getenv("SLACK_BOT_TOKEN"),
		OperatorAdmin:         os.Getenv("OPERATOR_ADMIN"),
		OperatorAdminURL:      os.Getenv("OPERATOR_ADMIN_URL"),
		OperatorAdminToken:    os.Getenv("OPERATOR_ADMIN_TOKEN"),
		KYCVendor:             os.Getenv("KYC_VENDOR"),
		Helpdesk:              os.Getenv("HELPDESK"),
	}
	if cfg.Addr == "" {
		cfg.Addr = ":8000"
	}
	if err := cfg.partners(); err != nil {
		return cfg, err
	}
	if cfg.DatabaseURL == "" {
		return cfg, fmt.Errorf("DATABASE_URL is required")
	}
	if cfg.Pilot && cfg.DemoMode {
		return cfg, fmt.Errorf("DEMO_MODE=1 is refused on a pilot (DEPLOYMENT=pilot): the demo console mints tokens for anyone")
	}
	for name, secret := range map[string][]byte{
		"TOKEN_SECRET":            cfg.TokenSecret,
		"PROVIDER_WEBHOOK_SECRET": cfg.ProviderWebhookSecret,
	} {
		if len(secret) < minSecretLength {
			return cfg, fmt.Errorf("%s must be at least %d characters", name, minSecretLength)
		}
	}
	for name, keys := range cfg.ProcessorKeys {
		for _, key := range keys {
			if len(key) < minSecretLength {
				return cfg, fmt.Errorf("each PROCESSOR_KEYS_%s key must be at least %d characters", strings.ToUpper(name), minSecretLength)
			}
		}
	}
	for _, key := range cfg.AlertKeys {
		if len(key) < minSecretLength {
			return cfg, fmt.Errorf("each ALERT_WEBHOOK_KEYS key must be at least %d characters", minSecretLength)
		}
	}
	// Slack's signing secrets are 32 characters, so they meet the same floor.
	for _, key := range cfg.SlackSecrets {
		if len(key) < minSecretLength {
			return cfg, fmt.Errorf("each SLACK_SIGNING_SECRETS value must be at least %d characters", minSecretLength)
		}
	}
	if len(cfg.SlackSecrets) > 0 && cfg.SlackChannels == "" {
		return cfg, fmt.Errorf("SLACK_CHANNELS is required with SLACK_SIGNING_SECRETS: which channels to read, and how")
	}
	return cfg, nil
}

// PartnersFromEnv reads only the partner settings, for commands such as reconcile that don't
// serve the API, with the same defaults and pilot refusals as FromEnv.
func PartnersFromEnv() (Config, error) {
	cfg := Config{
		Pilot:              os.Getenv("DEPLOYMENT") == "pilot",
		OperatorAdmin:      os.Getenv("OPERATOR_ADMIN"),
		OperatorAdminURL:   os.Getenv("OPERATOR_ADMIN_URL"),
		OperatorAdminToken: os.Getenv("OPERATOR_ADMIN_TOKEN"),
		KYCVendor:          os.Getenv("KYC_VENDOR"),
		Helpdesk:           os.Getenv("HELPDESK"),
	}
	return cfg, cfg.partners()
}

// partners fills in each partner's default and refuses a setting that can't work. The defaults
// are simulators locally and in the demo, and the safe choice on a pilot: a person applies account
// actions, and documents and messages are off until the operator's own vendor is connected.
func (cfg *Config) partners() error {
	if cfg.OperatorAdmin == "" {
		cfg.OperatorAdmin = "admin-simulator"
		if cfg.Pilot {
			cfg.OperatorAdmin = "manual"
		}
	}
	for _, setting := range []*string{&cfg.KYCVendor, &cfg.Helpdesk} {
		if *setting == "" {
			*setting = "simulator"
			if cfg.Pilot {
				*setting = "off"
			}
		}
	}
	switch cfg.OperatorAdmin {
	case "admin-simulator", "manual":
	case "http":
		if err := checkAdminURL(cfg.OperatorAdminURL); err != nil {
			return err
		}
		if len(cfg.OperatorAdminToken) < minSecretLength {
			return fmt.Errorf("OPERATOR_ADMIN_TOKEN must be at least %d characters", minSecretLength)
		}
	default:
		return fmt.Errorf("OPERATOR_ADMIN %q: use admin-simulator, manual or http", cfg.OperatorAdmin)
	}
	if cfg.KYCVendor != "simulator" && cfg.KYCVendor != "off" {
		return fmt.Errorf("KYC_VENDOR %q: use simulator or off (a real vendor's adapter is added per pilot)", cfg.KYCVendor)
	}
	if cfg.Helpdesk != "simulator" && cfg.Helpdesk != "off" {
		return fmt.Errorf("HELPDESK %q: use simulator or off (a real helpdesk's adapter is added per pilot)", cfg.Helpdesk)
	}
	if cfg.Pilot {
		for name, value := range map[string]string{"OPERATOR_ADMIN": cfg.OperatorAdmin, "KYC_VENDOR": cfg.KYCVendor, "HELPDESK": cfg.Helpdesk} {
			if strings.Contains(value, "simulator") {
				return fmt.Errorf("%s=%s is refused on a pilot (DEPLOYMENT=pilot): a simulator would stand in for the operator's real system", name, value)
			}
		}
	}
	return nil
}

// checkAdminURL accepts https, or plain http only to this machine or Fly's private network,
// which is encrypted: the bearer token must never cross the internet in the clear.
func checkAdminURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return fmt.Errorf("OPERATOR_ADMIN_URL %q: an absolute https URL is required with OPERATOR_ADMIN=http", raw)
	}
	host := u.Hostname()
	private := host == "localhost" || host == "127.0.0.1" || host == "::1" ||
		strings.HasSuffix(host, ".internal") || strings.HasSuffix(host, ".flycast")
	if u.Scheme == "http" && !private {
		return fmt.Errorf("OPERATOR_ADMIN_URL must use https outside this machine or Fly's private network")
	}
	return nil
}

// keyList reads a comma-separated list of keys, newest first.
func keyList(name string) [][]byte {
	var keys [][]byte
	for _, key := range strings.Split(os.Getenv(name), ",") {
		if key = strings.TrimSpace(key); key != "" {
			keys = append(keys, []byte(key))
		}
	}
	return keys
}

// processorKeys reads PROCESSOR_KEYS_GENERIC, PROCESSOR_KEYS_SIMULATOR and so on.
func processorKeys() map[string][][]byte {
	keys := map[string][][]byte{}
	for _, name := range domain.Processors {
		raw := os.Getenv("PROCESSOR_KEYS_" + strings.ToUpper(name))
		for _, key := range strings.Split(raw, ",") {
			if key = strings.TrimSpace(key); key != "" {
				keys[name] = append(keys[name], []byte(key))
			}
		}
	}
	return keys
}

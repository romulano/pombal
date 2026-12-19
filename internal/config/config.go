package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	Addr             string
	APIKey           string
	DatabaseURL      string
	Store            string // "postgres" | "memory"
	LogLevel         string
	Providers        []string
	PollInterval     time.Duration
	MaxWait          time.Duration
	BreakerThreshold int
	BreakerCooldown  time.Duration
	DropmailToken    string
	MailtmBaseURL    string
	MaildropEndpoint string
	DropmailBaseURL  string
	GuerrillaURL     string
}

var DefaultProviders = []string{"mailtm", "maildrop", "dropmail", "guerrilla"}

func Load() (Config, error) {
	c := Config{
		Addr:             env("POMBAL_ADDR", ":8080"),
		APIKey:           os.Getenv("POMBAL_API_KEY"),
		DatabaseURL:      os.Getenv("DATABASE_URL"),
		Store:            env("POMBAL_STORE", ""),
		LogLevel:         env("POMBAL_LOG_LEVEL", "info"),
		Providers:        list(env("POMBAL_PROVIDERS", strings.Join(DefaultProviders, ","))),
		DropmailToken:    os.Getenv("DROPMAIL_TOKEN"),
		MailtmBaseURL:    os.Getenv("MAILTM_BASE_URL"),
		MaildropEndpoint: os.Getenv("MAILDROP_ENDPOINT"),
		DropmailBaseURL:  os.Getenv("DROPMAIL_BASE_URL"),
		GuerrillaURL:     os.Getenv("GUERRILLA_ENDPOINT"),
	}
	var err error
	if c.PollInterval, err = duration("POMBAL_POLL_INTERVAL", 3*time.Second); err != nil {
		return c, err
	}
	if c.MaxWait, err = duration("POMBAL_MAX_WAIT", 5*time.Minute); err != nil {
		return c, err
	}
	if c.BreakerCooldown, err = duration("POMBAL_BREAKER_COOLDOWN", time.Minute); err != nil {
		return c, err
	}
	if c.BreakerThreshold, err = integer("POMBAL_BREAKER_THRESHOLD", 3); err != nil {
		return c, err
	}
	if c.Store == "" {
		if c.DatabaseURL != "" {
			c.Store = "postgres"
		} else {
			c.Store = "memory"
		}
	}
	if c.Store == "postgres" && c.DatabaseURL == "" {
		return c, fmt.Errorf("POMBAL_STORE=postgres requires DATABASE_URL")
	}
	if len(c.Providers) == 0 {
		return c, fmt.Errorf("POMBAL_PROVIDERS is empty")
	}
	return c, nil
}

func env(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func list(v string) []string {
	var out []string
	for _, p := range strings.Split(v, ",") {
		if p = strings.ToLower(strings.TrimSpace(p)); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func duration(key string, def time.Duration) (time.Duration, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", key, err)
	}
	return d, nil
}

func integer(key string, def int) (int, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", key, err)
	}
	return n, nil
}

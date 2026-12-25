package config

import (
	"log"
	"os"
	"time"

	"github.com/hash-walker/giki-wallet/internal/turnstile"
)

type Config struct {
	Database  DatabaseConfig
	Server    ServerConfig
	Jazzcash  JazzcashConfig
	Mailer    GraphSenderConfig
	Secrets   SecretsConfig
	Turnstile TurnstileConfig
}

type DatabaseConfig struct {
	DbURL             string
	MaxConns          int
	MinConns          int
	MaxConnLifetime   time.Duration
	MaxConnIdleTime   time.Duration
	HealthCheckPeriod time.Duration
}

type ServerConfig struct {
	Port                   string
	AppURL                 string
	AppTimezone            string
	RefreshTokenCookiePath string
}

type JazzcashConfig struct {
	MerchantID       string
	Password         string
	IntegritySalt    string
	MerchantMPIN     string
	CardCallbackURL  string
	BaseURL          string
	WalletPaymentURl string
	CardPaymentURL   string
	StatusInquiryURL string
}

type GraphSenderConfig struct {
	ClientID     string
	TenantID     string
	ClientSecret string
	SenderEmail  string
}

type SecretsConfig struct {
	JWTSecret    string
	LedgerSecret string
}

type TurnstileConfig struct {
	Secret           string
	AllowedHostnames string
}

func LoadConfig() *Config {
	cfg := &Config{
		Database: DatabaseConfig{
			DbURL: getRequiredEnv("DB_URL"),
		},
		Server: ServerConfig{
			Port:                   getEnvWithDefault("PORT", "8080"),
			AppURL:                 getEnvWithDefault("APP_URL", "http://localhost:3000"),
			AppTimezone:            getEnvWithDefault("APP_TIMEZONE", "Asia/Karachi"),
			RefreshTokenCookiePath: getEnvWithDefault("REFRESH_TOKEN_COOKIE_PATH", "/auth/refresh"),
		},
		Jazzcash: JazzcashConfig{
			MerchantID:       getRequiredEnv("JAZZCASH_MERCHANT_ID"),
			Password:         getRequiredEnv("JAZZCASH_PASSWORD"),
			IntegritySalt:    getRequiredEnv("JAZZCASH_INTEGRITY_SALT"),
			MerchantMPIN:     getRequiredEnv("JAZZCASH_MERCHANT_MPIN"),
			CardCallbackURL:  getRequiredEnv("JAZZCASH_RETURN_URL"),
			BaseURL:          getRequiredEnv("JAZZCASH_BASE_URL"),
			WalletPaymentURl: getRequiredEnv("JAZZCASH_WALLET_PAYMENT_URL"),
			CardPaymentURL:   getRequiredEnv("JAZZCASH_CARD_PAYMENT_URL"),
			StatusInquiryURL: getRequiredEnv("JAZZCASH_STATUS_INQUIRY_URL"),
		},

		Mailer: GraphSenderConfig{
			ClientID:     getRequiredEnv("MS_GRAPH_CLIENT_ID"),
			TenantID:     getRequiredEnv("MS_GRAPH_TENANT_ID"),
			ClientSecret: getRequiredEnv("MS_GRAPH_CLIENT_SECRET"),
			SenderEmail:  getRequiredEnv("MS_GRAPH_SENDER_EMAIL"),
		},
		Secrets: SecretsConfig{
			JWTSecret:    getRequiredEnv("TOKEN_SECRET"),
			LedgerSecret: getRequiredEnv("LEDGER_HASH_SECRET"),
		},
		Turnstile: loadTurnstileConfig(),
	}

	return cfg
}

func loadTurnstileConfig() TurnstileConfig {
	secret := os.Getenv("TURNSTILE_SECRET")
	hostnames := os.Getenv("TURNSTILE_HOSTNAMES")
	env := os.Getenv("ENV")
	if env == "" {
		env = "production"
	}
	if err := ValidateTurnstileSettings(env, secret, hostnames); err != nil {
		log.Fatal(err)
	}
	return TurnstileConfig{
		Secret:           secret,
		AllowedHostnames: hostnames,
	}
}

// ValidateTurnstileSettings checks Turnstile env values without reading process state.
func ValidateTurnstileSettings(env, secret, hostnames string) error {
	production := env == "production"
	if production {
		if secret == "" {
			return errString("Required environment variable TURNSTILE_SECRET is not set")
		}
		if turnstile.IsTestSecret(secret) {
			return errString("TURNSTILE_SECRET must not use a Cloudflare test secret in production")
		}
		if hostnames == "" {
			return errString("Required environment variable TURNSTILE_HOSTNAMES is not set")
		}
	}
	if hostnames != "" || production {
		if err := turnstile.ValidateHostnames(turnstile.ParseHostnames(hostnames), production); err != nil {
			return err
		}
	}
	return nil
}

type errString string

func (e errString) Error() string { return string(e) }

func getRequiredEnv(key string) string {
	value := os.Getenv(key)
	if value == "" {
		log.Fatalf("Required environment variable %s is not set", key)
	}
	return value
}

func getEnvWithDefault(key, defaultValue string) string {
	value := os.Getenv(key)
	if value == "" {
		return defaultValue
	}
	return value
}

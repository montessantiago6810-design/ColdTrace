package config

import (
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"
)

func env(m map[string]string) LookupFunc {
	return func(key string) (string, bool) {
		v, ok := m[key]
		return v, ok
	}
}

func TestLoadDefaults(t *testing.T) {
	cfg, err := Load(env(nil))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !reflect.DeepEqual(cfg, Defaults()) {
		t.Fatalf("got %+v, want defaults %+v", cfg, Defaults())
	}
	if !strings.HasPrefix(cfg.HTTPAddr, "127.0.0.1:") {
		t.Fatalf("default address must be loopback, got %q", cfg.HTTPAddr)
	}
}

func TestLoadOverrides(t *testing.T) {
	cfg, err := Load(env(map[string]string{
		"COLDTRACE_ENV":              "staging",
		"COLDTRACE_HTTP_ADDR":        ":9090",
		"COLDTRACE_LOG_LEVEL":        "debug",
		"COLDTRACE_LOG_FORMAT":       " TEXT ",
		"COLDTRACE_SHUTDOWN_TIMEOUT": "30s",
	}))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := Config{
		Env:             "staging",
		HTTPAddr:        ":9090",
		LogLevel:        slog.LevelDebug,
		LogFormat:       "text",
		ShutdownTimeout: 30 * time.Second,

		SessionMaxAge:      12 * time.Hour,
		SessionIdleTimeout: 2 * time.Hour,
		CookieSecure:       true, // staging

		IngestBatchSize:     500,
		IngestFlushInterval: 250 * time.Millisecond,

		EvalInterval:         5 * time.Second,
		EvalAllowedLateness:  5 * time.Minute,
		EvalIdleTimeout:      15 * time.Minute,
		EvalExpectedInterval: time.Minute,
		EvalBatch:            200,

		AlertInterval:      5 * time.Second,
		AlertBatch:         100,
		AlertEscalateAfter: []time.Duration{15 * time.Minute, time.Hour},
		Notify:             "log",
		NotifyMaxAttempts:  8,

		AIProvider:    "mock",
		AITimeout:     30 * time.Second,
		AIDailyDrafts: 50,

		RateLimitPerUser:       600,
		RateLimitWritesPerUser: 120,

		Telemetry: "none",
	}
	if !reflect.DeepEqual(cfg, want) {
		t.Fatalf("got %+v, want %+v", cfg, want)
	}
}

func TestLoadTreatsEmptyAsUnset(t *testing.T) {
	cfg, err := Load(env(map[string]string{"COLDTRACE_ENV": "  ", "COLDTRACE_HTTP_ADDR": ""}))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !reflect.DeepEqual(cfg, Defaults()) {
		t.Fatalf("got %+v, want defaults", cfg)
	}
}

func TestLoadReportsEveryInvalidVariable(t *testing.T) {
	_, err := Load(env(map[string]string{
		"COLDTRACE_ENV":              "prod",
		"COLDTRACE_HTTP_ADDR":        "8080",
		"COLDTRACE_LOG_LEVEL":        "loud",
		"COLDTRACE_LOG_FORMAT":       "xml",
		"COLDTRACE_SHUTDOWN_TIMEOUT": "-1s",
	}))
	if err == nil {
		t.Fatal("Load: expected an error")
	}
	for _, key := range []string{
		"COLDTRACE_ENV", "COLDTRACE_HTTP_ADDR", "COLDTRACE_LOG_LEVEL",
		"COLDTRACE_LOG_FORMAT", "COLDTRACE_SHUTDOWN_TIMEOUT",
	} {
		if !strings.Contains(err.Error(), key) {
			t.Errorf("error does not mention %s: %v", key, err)
		}
	}
}

func TestLoadRejectsUnparsableTimeout(t *testing.T) {
	for _, v := range []string{"ten seconds", "0s", "10m"} {
		if _, err := Load(env(map[string]string{"COLDTRACE_SHUTDOWN_TIMEOUT": v})); err == nil {
			t.Errorf("timeout %q: expected an error", v)
		}
	}
}

func TestLoadDatabaseURL(t *testing.T) {
	const dsn = "postgres://coldtrace:secret@127.0.0.1:5432/coldtrace?sslmode=disable"
	cfg, err := Load(env(map[string]string{"COLDTRACE_DATABASE_URL": dsn}))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.DatabaseURL != dsn {
		t.Fatalf("DatabaseURL = %q, want %q", cfg.DatabaseURL, dsn)
	}
	if err := cfg.RequireDatabase(); err != nil {
		t.Fatalf("RequireDatabase: %v", err)
	}
	if err := Defaults().RequireDatabase(); err == nil {
		t.Fatal("RequireDatabase without a URL: expected an error")
	}
}

func TestLoadRejectsInvalidDatabaseURLWithoutEchoingIt(t *testing.T) {
	for _, v := range []string{"mysql://u:hunter2@db/x", "postgres:///nohost", "hunter2"} {
		_, err := Load(env(map[string]string{"COLDTRACE_DATABASE_URL": v}))
		if err == nil {
			t.Errorf("%q: expected an error", v)
			continue
		}
		if strings.Contains(err.Error(), "hunter2") {
			t.Errorf("error leaks the value: %v", err)
		}
	}
}

func TestLoadSessionSettings(t *testing.T) {
	cfg, err := Load(env(map[string]string{
		"COLDTRACE_SESSION_MAX_AGE":      "8h",
		"COLDTRACE_SESSION_IDLE_TIMEOUT": "30m",
		"COLDTRACE_COOKIE_SECURE":        "true",
	}))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.SessionMaxAge != 8*time.Hour || cfg.SessionIdleTimeout != 30*time.Minute || !cfg.CookieSecure {
		t.Fatalf("got %+v", cfg)
	}
}

func TestLoadCookieSecureDefaultsByEnv(t *testing.T) {
	for name, want := range map[string]bool{"local": false, "test": false, "staging": true, "production": true} {
		cfg, err := Load(env(map[string]string{"COLDTRACE_ENV": name}))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if cfg.CookieSecure != want {
			t.Errorf("%s: CookieSecure = %v, want %v", name, cfg.CookieSecure, want)
		}
	}
}

func TestLoadMQTT(t *testing.T) {
	cfg, err := Load(env(map[string]string{
		"COLDTRACE_MQTT_URL":            "tcp://127.0.0.1:1883",
		"COLDTRACE_MQTT_ADMIN_USERNAME": "coldtrace-admin",
		"COLDTRACE_MQTT_ADMIN_PASSWORD": "s3cret value",
	}))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.MQTTURL != "tcp://127.0.0.1:1883" || cfg.MQTTAdminUsername != "coldtrace-admin" || cfg.MQTTAdminPassword != "s3cret value" {
		t.Fatalf("got %+v", cfg)
	}
}

func TestLoadRejectsBadSessionAndMQTTSettings(t *testing.T) {
	_, err := Load(env(map[string]string{
		"COLDTRACE_ENV":                  "production",
		"COLDTRACE_SESSION_MAX_AGE":      "1m",
		"COLDTRACE_SESSION_IDLE_TIMEOUT": "soon",
		"COLDTRACE_COOKIE_SECURE":        "false",
		"COLDTRACE_MQTT_URL":             "tcp://broker:1883",
	}))
	if err == nil {
		t.Fatal("Load accepted invalid settings")
	}
	for _, want := range []string{
		"COLDTRACE_SESSION_MAX_AGE", "COLDTRACE_SESSION_IDLE_TIMEOUT", "COLDTRACE_COOKIE_SECURE: cannot be false in production",
		"production needs TLS", "COLDTRACE_MQTT_ADMIN_USERNAME: required", "COLDTRACE_MQTT_ADMIN_PASSWORD: required",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
}

func TestLoadMQTTNeverEchoesCredentials(t *testing.T) {
	_, err := Load(env(map[string]string{
		"COLDTRACE_MQTT_URL":            "tcp://admin:hunter2-secret@broker:1883",
		"COLDTRACE_MQTT_ADMIN_USERNAME": "admin",
		"COLDTRACE_MQTT_ADMIN_PASSWORD": "x",
	}))
	if err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("err = %v; want an error without the password", err)
	}
}

func TestLoadIdleLongerThanMaxAge(t *testing.T) {
	_, err := Load(env(map[string]string{"COLDTRACE_SESSION_MAX_AGE": "1h", "COLDTRACE_SESSION_IDLE_TIMEOUT": "2h"}))
	if err == nil || !strings.Contains(err.Error(), "must not exceed") {
		t.Fatalf("err = %v", err)
	}
}

func TestLoadIngest(t *testing.T) {
	cfg, err := Load(env(map[string]string{}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.IngestBatchSize != 500 || cfg.IngestFlushInterval != 250*time.Millisecond || cfg.IngestMQTTPassword != "" {
		t.Fatalf("defaults %+v", cfg)
	}
	if err := cfg.RequireIngest(); err == nil {
		t.Fatal("RequireIngest without database, broker and password must fail")
	}

	cfg, err = Load(env(map[string]string{
		"COLDTRACE_DATABASE_URL":          "postgres://u:p@db:5432/coldtrace",
		"COLDTRACE_MQTT_URL":              "tcp://127.0.0.1:1883",
		"COLDTRACE_MQTT_ADMIN_USERNAME":   "coldtrace-admin",
		"COLDTRACE_MQTT_ADMIN_PASSWORD":   "s3cret value",
		"COLDTRACE_INGEST_MQTT_PASSWORD":  "ingest-password-16",
		"COLDTRACE_INGEST_BATCH_SIZE":     "2000",
		"COLDTRACE_INGEST_FLUSH_INTERVAL": "50ms",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.IngestBatchSize != 2000 || cfg.IngestFlushInterval != 50*time.Millisecond || cfg.RequireIngest() != nil {
		t.Fatalf("cfg %+v", cfg)
	}

	_, err = Load(env(map[string]string{
		"COLDTRACE_INGEST_MQTT_PASSWORD":  "short-secret",
		"COLDTRACE_INGEST_BATCH_SIZE":     "0",
		"COLDTRACE_INGEST_FLUSH_INTERVAL": "1h",
	}))
	for _, want := range []string{"COLDTRACE_INGEST_MQTT_PASSWORD", "COLDTRACE_INGEST_BATCH_SIZE", "COLDTRACE_INGEST_FLUSH_INTERVAL"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("error %v does not mention %s", err, want)
		}
	}
	if strings.Contains(err.Error(), "short-secret") {
		t.Error("the password must not be echoed")
	}
}

func TestLoadEval(t *testing.T) {
	cfg, err := Load(env(map[string]string{
		"COLDTRACE_EVAL_INTERVAL": "2s", "COLDTRACE_EVAL_ALLOWED_LATENESS": "10m",
		"COLDTRACE_EVAL_IDLE_TIMEOUT": "30m", "COLDTRACE_EVAL_EXPECTED_INTERVAL": "5m", "COLDTRACE_EVAL_BATCH": "50",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.EvalInterval != 2*time.Second || cfg.EvalAllowedLateness != 10*time.Minute || cfg.EvalIdleTimeout != 30*time.Minute ||
		cfg.EvalExpectedInterval != 5*time.Minute || cfg.EvalBatch != 50 {
		t.Fatalf("%+v", cfg)
	}
	for name, vars := range map[string]map[string]string{
		"interval too short":      {"COLDTRACE_EVAL_INTERVAL": "10ms"},
		"lateness not a duration": {"COLDTRACE_EVAL_ALLOWED_LATENESS": "five"},
		"idle below lateness":     {"COLDTRACE_EVAL_ALLOWED_LATENESS": "20m", "COLDTRACE_EVAL_IDLE_TIMEOUT": "10m"},
		"interval not minutes":    {"COLDTRACE_EVAL_EXPECTED_INTERVAL": "90s"},
		"batch zero":              {"COLDTRACE_EVAL_BATCH": "0"},
	} {
		if _, err := Load(env(vars)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestLoadAlerter(t *testing.T) {
	cfg, err := Load(env(map[string]string{
		"COLDTRACE_ALERT_INTERVAL":       "2s",
		"COLDTRACE_ALERT_BATCH":          "50",
		"COLDTRACE_ALERT_ESCALATE_AFTER": "10m, 45m",
		"COLDTRACE_NOTIFY":               "mailbox",
		"COLDTRACE_NOTIFY_MAILBOX_DIR":   "/tmp/coldtrace-mail",
		"COLDTRACE_NOTIFY_MAX_ATTEMPTS":  "3",
		"COLDTRACE_OTEL":                 "otlp",
	}))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.AlertInterval != 2*time.Second || cfg.AlertBatch != 50 || cfg.Notify != "mailbox" || cfg.NotifyMailboxDir != "/tmp/coldtrace-mail" ||
		cfg.NotifyMaxAttempts != 3 || cfg.Telemetry != "otlp" ||
		!reflect.DeepEqual(cfg.AlertEscalateAfter, []time.Duration{10 * time.Minute, 45 * time.Minute}) {
		t.Fatalf("got %+v", cfg)
	}

	cfg, err = Load(env(map[string]string{"COLDTRACE_ALERT_ESCALATE_AFTER": "off"}))
	if err != nil || cfg.AlertEscalateAfter != nil {
		t.Fatalf("off: %v, %v", cfg.AlertEscalateAfter, err)
	}

	_, err = Load(env(map[string]string{
		"COLDTRACE_ALERT_INTERVAL":       "1h",
		"COLDTRACE_ALERT_BATCH":          "0",
		"COLDTRACE_ALERT_ESCALATE_AFTER": "15m,soon",
		"COLDTRACE_NOTIFY":               "sms",
		"COLDTRACE_NOTIFY_MAX_ATTEMPTS":  "0",
		"COLDTRACE_OTEL":                 "stdout",
	}))
	if err == nil {
		t.Fatal("invalid alerter settings accepted")
	}
	for _, name := range []string{"COLDTRACE_ALERT_INTERVAL", "COLDTRACE_ALERT_BATCH", "COLDTRACE_ALERT_ESCALATE_AFTER", "COLDTRACE_NOTIFY",
		"COLDTRACE_NOTIFY_MAX_ATTEMPTS", "COLDTRACE_OTEL"} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("error does not mention %s: %v", name, err)
		}
	}
	if _, err := Load(env(map[string]string{"COLDTRACE_NOTIFY": "mailbox"})); err == nil || !strings.Contains(err.Error(), "COLDTRACE_NOTIFY_MAILBOX_DIR") {
		t.Fatalf("mailbox without a directory: %v", err)
	}
}

func TestLoadDatabaseTLSByEnv(t *testing.T) {
	cases := []struct {
		env, url string
		ok       bool
	}{
		{"local", "postgres://u:p@db.internal:5432/ct?sslmode=disable", true},
		{"test", "postgres://u:p@db.internal:5432/ct", true},
		{"staging", "postgres://u:p@db.internal:5432/ct?sslmode=require", true},
		{"staging", "postgresql://u:p@db.internal/ct?sslmode=verify-full&connect_timeout=5", true},
		{"production", "postgres://u:p@db.internal/ct?sslmode=verify-ca", true},
		// Loopback never leaves the machine.
		{"staging", "postgres://u:p@127.0.0.1:5432/ct?sslmode=disable", true},
		{"production", "postgres://u:p@localhost/ct", true},
		{"staging", "postgres://u:p@[::1]:5432/ct", true},
		// libpq's default (prefer) and the weaker modes may fall back to plain text.
		{"staging", "postgres://u:p@db.internal:5432/ct", false},
		{"staging", "postgres://u:p@db.internal:5432/ct?sslmode=prefer", false},
		{"production", "postgres://u:p@db.internal:5432/ct?sslmode=allow", false},
		{"production", "postgres://u:p@db.internal:5432/ct?sslmode=disable", false},
		{"staging", "postgres://u:p@localhost.example.com/ct", false},
	}
	for _, c := range cases {
		cfg, err := Load(env(map[string]string{"COLDTRACE_ENV": c.env, "COLDTRACE_DATABASE_URL": c.url}))
		if c.ok {
			if err != nil || cfg.DatabaseURL != c.url {
				t.Errorf("%s %s: err = %v, DatabaseURL = %q", c.env, c.url, err, cfg.DatabaseURL)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), "needs sslmode=require") {
			t.Errorf("%s %s: err = %v, want an sslmode error", c.env, c.url, err)
		}
		if err != nil && strings.Contains(err.Error(), "u:p@") {
			t.Errorf("%s: the error echoes the URL: %v", c.env, err)
		}
	}
}

func TestLoadAI(t *testing.T) {
	cfg, err := Load(env(map[string]string{
		"COLDTRACE_AI_PROVIDER": "hosted", "COLDTRACE_AI_BASE_URL": "https://models.example.test/v1",
		"COLDTRACE_AI_MODEL": "summary-model", "COLDTRACE_AI_API_KEY": "sk-test-key", "COLDTRACE_AI_TIMEOUT": "45s",
		"COLDTRACE_AI_DAILY_DRAFTS": "0",
	}))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.AIProvider != "hosted" || cfg.AIBaseURL != "https://models.example.test/v1" || cfg.AIModel != "summary-model" ||
		cfg.AIAPIKey != "sk-test-key" || cfg.AITimeout != 45*time.Second || cfg.AIDailyDrafts != 0 {
		t.Fatalf("got %+v", cfg)
	}
	cfg, err = Load(env(map[string]string{
		"COLDTRACE_AI_PROVIDER": "local", "COLDTRACE_AI_BASE_URL": "http://127.0.0.1:11434/v1", "COLDTRACE_AI_MODEL": "llama",
	}))
	if err != nil || cfg.AIAPIKey != "" {
		t.Fatalf("local without key: %+v, %v", cfg, err)
	}

	_, err = Load(env(map[string]string{
		"COLDTRACE_AI_PROVIDER": "hosted", "COLDTRACE_AI_BASE_URL": "http://models.example.test/v1",
		"COLDTRACE_AI_TIMEOUT": "10m", "COLDTRACE_AI_DAILY_DRAFTS": "-1",
	}))
	if err == nil {
		t.Fatal("bad AI settings accepted")
	}
	for _, want := range []string{"COLDTRACE_AI_MODEL: required", "COLDTRACE_AI_API_KEY: required", "needs https",
		"COLDTRACE_AI_TIMEOUT", "COLDTRACE_AI_DAILY_DRAFTS"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
	_, err = Load(env(map[string]string{"COLDTRACE_AI_PROVIDER": "openai"}))
	if err == nil {
		t.Fatal("unknown provider accepted")
	}
	_, err = Load(env(map[string]string{"COLDTRACE_AI_BASE_URL": "https://user:secret-pw@models.example.test/v1"}))
	if err == nil || strings.Contains(err.Error(), "secret-pw") {
		t.Fatalf("credentials in base URL: %v", err)
	}
}

func TestLoadRateLimits(t *testing.T) {
	cfg, err := Load(env(map[string]string{"COLDTRACE_RATE_LIMIT_PER_USER": "0", "COLDTRACE_RATE_LIMIT_WRITES_PER_USER": "30"}))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.RateLimitPerUser != 0 || cfg.RateLimitWritesPerUser != 30 {
		t.Fatalf("got %d/%d", cfg.RateLimitPerUser, cfg.RateLimitWritesPerUser)
	}
	for _, v := range []string{"-1", "100001", "ten"} {
		_, err := Load(env(map[string]string{"COLDTRACE_RATE_LIMIT_WRITES_PER_USER": v}))
		if err == nil || !strings.Contains(err.Error(), "COLDTRACE_RATE_LIMIT_WRITES_PER_USER") {
			t.Fatalf("%q: err %v", v, err)
		}
	}
}

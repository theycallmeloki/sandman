// Package logs captures timestamped JSONL job output, rotates files and
// reads bounded queries. Job eligibility for pruning belongs to retention.
package logs

import (
	"os"
	"strconv"
	"strings"
	"time"

	"sandman/internal/retention"
)

const (
	defaultLogRetention        = retention.DefaultLogRetention
	defaultLogMaxBytes         = 16 << 20
	defaultLogMaxBackups       = 3
	defaultLogQueryLimit       = 10000
	defaultLogQueryGlobalLimit = 1000
	defaultLogQueryMaxLimit    = 100000
	defaultLogQueryMaxBytes    = 8 << 20
	defaultLogQueryTimeout     = 10 * time.Second
	defaultLogQueryMaxJobs     = 256
)

type Config struct {
	Retention        time.Duration `json:"retention"`
	MaxBytes         int64         `json:"maxBytes"`
	MaxBackups       int           `json:"maxBackups"`
	QueryLimit       int           `json:"queryLimit"`
	QueryGlobalLimit int           `json:"queryGlobalLimit"`
	QueryMaxLimit    int           `json:"queryMaxLimit"`
	QueryMaxBytes    int64         `json:"queryMaxBytes"`
	QueryTimeout     time.Duration `json:"queryTimeout"`
	QueryMaxJobs     int           `json:"queryMaxJobs"`
}

func DefaultConfig() Config {
	return Config{
		Retention:        defaultLogRetention,
		MaxBytes:         defaultLogMaxBytes,
		MaxBackups:       defaultLogMaxBackups,
		QueryLimit:       defaultLogQueryLimit,
		QueryGlobalLimit: defaultLogQueryGlobalLimit,
		QueryMaxLimit:    defaultLogQueryMaxLimit,
		QueryMaxBytes:    defaultLogQueryMaxBytes,
		QueryTimeout:     defaultLogQueryTimeout,
		QueryMaxJobs:     defaultLogQueryMaxJobs,
	}
}

func envInt(name string, def int) int {
	if v := strings.TrimSpace(os.Getenv(name)); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			return n
		}
	}
	return def
}

func envInt64(name string, def int64) int64 {
	if v := strings.TrimSpace(os.Getenv(name)); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n >= 0 {
			return n
		}
	}
	return def
}

func envDuration(name string, def time.Duration) time.Duration {
	if v := strings.TrimSpace(os.Getenv(name)); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d >= 0 {
			return d
		}
	}
	return def
}

func FromEnv() Config {
	cfg := DefaultConfig()
	cfg.Retention = envDuration("SANDMAN_LOG_RETENTION", cfg.Retention)
	cfg.MaxBytes = envInt64("SANDMAN_LOG_MAX_BYTES", cfg.MaxBytes)
	cfg.MaxBackups = envInt("SANDMAN_LOG_MAX_BACKUPS", cfg.MaxBackups)
	cfg.QueryLimit = envInt("SANDMAN_LOG_QUERY_LIMIT", cfg.QueryLimit)
	cfg.QueryGlobalLimit = envInt("SANDMAN_LOG_QUERY_GLOBAL_LIMIT", cfg.QueryGlobalLimit)
	cfg.QueryMaxLimit = envInt("SANDMAN_LOG_QUERY_MAX_LIMIT", cfg.QueryMaxLimit)
	cfg.QueryMaxBytes = envInt64("SANDMAN_LOG_QUERY_MAX_BYTES", cfg.QueryMaxBytes)
	cfg.QueryTimeout = envDuration("SANDMAN_LOG_QUERY_TIMEOUT", cfg.QueryTimeout)
	cfg.QueryMaxJobs = envInt("SANDMAN_LOG_QUERY_MAX_JOBS", cfg.QueryMaxJobs)
	cfg.Normalize()
	return cfg
}

func (c *Config) Normalize() {
	def := DefaultConfig()
	if c.Retention < 0 {
		c.Retention = def.Retention
	}
	if c.MaxBytes < 0 {
		c.MaxBytes = def.MaxBytes
	}
	if c.MaxBackups < 0 {
		c.MaxBackups = def.MaxBackups
	}
	if c.QueryLimit <= 0 {
		c.QueryLimit = def.QueryLimit
	}
	if c.QueryGlobalLimit <= 0 {
		c.QueryGlobalLimit = def.QueryGlobalLimit
	}
	if c.QueryMaxLimit <= 0 {
		c.QueryMaxLimit = def.QueryMaxLimit
	}
	if c.QueryMaxLimit < c.QueryLimit {
		c.QueryLimit = c.QueryMaxLimit
	}
	if c.QueryMaxLimit < c.QueryGlobalLimit {
		c.QueryGlobalLimit = c.QueryMaxLimit
	}
	if c.QueryMaxBytes <= 0 {
		c.QueryMaxBytes = def.QueryMaxBytes
	}
	if c.QueryTimeout <= 0 {
		c.QueryTimeout = def.QueryTimeout
	}
	if c.QueryMaxJobs <= 0 {
		c.QueryMaxJobs = def.QueryMaxJobs
	}
}

package backup

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"sandman/client"
)

// Scheduled backup configuration validation and artifact-retention selection.
// These helpers are pure (no filesystem mutation) so the daemon scheduler,
// API, CLI, and tests share one strict contract.

const (
	// DefaultScheduleInterval is the default time between scheduled backups.
	DefaultScheduleInterval = 24 * time.Hour
	// DefaultScheduleRetentionCount bounds the default retained artifact count.
	DefaultScheduleRetentionCount = 7
	// DefaultScheduleRetentionAge bounds the default artifact age.
	DefaultScheduleRetentionAge = 30 * 24 * time.Hour
	// DefaultScheduleMaxTotalBytes is the default retained-artifact byte cap.
	DefaultScheduleMaxTotalBytes int64 = 10 << 30

	// MinScheduleInterval is the smallest accepted schedule interval.
	MinScheduleInterval = time.Millisecond
	// MaxScheduleRetentionCount is the largest accepted retained artifact count.
	MaxScheduleRetentionCount = 1000
	// MaxScheduleTotalBytes is the largest accepted retained-artifact byte cap.
	MaxScheduleTotalBytes int64 = 1 << 40

	// ScheduleArtifactPrefix and ScheduleArtifactSuffix identify managed
	// scheduled backup artifacts inside <state>/backups/.
	ScheduleArtifactPrefix = "sandman-backup-"
	ScheduleArtifactSuffix = ".tar.gz"
)

// DefaultScheduleConfig returns the disabled default schedule configuration.
func DefaultScheduleConfig() client.BackupScheduleConfig {
	return client.BackupScheduleConfig{
		Enabled:        false,
		Interval:       DefaultScheduleInterval.String(),
		RetentionCount: DefaultScheduleRetentionCount,
		RetentionAge:   DefaultScheduleRetentionAge.String(),
		MaxTotalBytes:  DefaultScheduleMaxTotalBytes,
		Verify:         true,
	}
}

// ScheduleConfigDurations parses and validates the duration fields of cfg.
func ScheduleConfigDurations(cfg client.BackupScheduleConfig) (interval, retentionAge time.Duration, err error) {
	interval, err = time.ParseDuration(cfg.Interval)
	if err != nil || interval < MinScheduleInterval {
		return 0, 0, fmt.Errorf("interval: want a positive duration of at least %s (got %q)", MinScheduleInterval, cfg.Interval)
	}
	retentionAge, err = time.ParseDuration(cfg.RetentionAge)
	if err != nil || retentionAge <= 0 {
		return 0, 0, fmt.Errorf("retentionAge: want a positive duration such as 720h (got %q)", cfg.RetentionAge)
	}
	return interval, retentionAge, nil
}

// ValidateScheduleConfig strictly validates every schedule option. Invalid
// values are rejected rather than clamped so an operator typo cannot silently
// weaken retention or disable verification.
func ValidateScheduleConfig(cfg client.BackupScheduleConfig) error {
	if _, _, err := ScheduleConfigDurations(cfg); err != nil {
		return err
	}
	if cfg.RetentionCount < 1 || cfg.RetentionCount > MaxScheduleRetentionCount {
		return fmt.Errorf("retentionCount: want an integer in 1..%d (got %d)", MaxScheduleRetentionCount, cfg.RetentionCount)
	}
	if cfg.MaxTotalBytes < 0 || cfg.MaxTotalBytes > MaxScheduleTotalBytes {
		return fmt.Errorf("maxTotalBytes: want 0..%d (got %d)", MaxScheduleTotalBytes, cfg.MaxTotalBytes)
	}
	return nil
}

// IsScheduleArtifactName reports whether name is a scheduler-owned backup
// archive basename. Path separators and traversal are always rejected so
// retention can never escape <state>/backups/.
func IsScheduleArtifactName(name string) bool {
	if name != strings.TrimSpace(name) || strings.ContainsAny(name, `/\`) || strings.Contains(name, "..") {
		return false
	}
	return strings.HasPrefix(name, ScheduleArtifactPrefix) &&
		strings.HasSuffix(name, ScheduleArtifactSuffix) &&
		len(name) > len(ScheduleArtifactPrefix)+len(ScheduleArtifactSuffix)
}

// ScheduleArtifact is one retained scheduled backup archive candidate.
type ScheduleArtifact struct {
	Name    string
	Size    int64
	ModTime time.Time
}

// SelectExpiredScheduleArtifacts returns the artifacts that retention should
// delete. Selection is deterministic (newest first, name as tie-break), only
// considers scheduler-named artifacts, always preserves the newest artifact,
// and enforces count, age, and total-byte limits. It never mutates files.
func SelectExpiredScheduleArtifacts(artifacts []ScheduleArtifact, now time.Time, cfg client.BackupScheduleConfig) ([]ScheduleArtifact, error) {
	if err := ValidateScheduleConfig(cfg); err != nil {
		return nil, err
	}
	_, maxAge, err := ScheduleConfigDurations(cfg)
	if err != nil {
		return nil, err
	}
	candidates := make([]ScheduleArtifact, 0, len(artifacts))
	for _, a := range artifacts {
		if !IsScheduleArtifactName(a.Name) {
			continue
		}
		candidates = append(candidates, a)
	}
	orderScheduleArtifacts(candidates)
	if len(candidates) <= 1 {
		return nil, nil
	}

	kept := make([]ScheduleArtifact, 0, len(candidates))
	removed := make([]ScheduleArtifact, 0)
	for i, a := range candidates {
		if i == 0 {
			kept = append(kept, a) // the newest artifact is always protected
			continue
		}
		if len(kept) >= cfg.RetentionCount {
			removed = append(removed, a)
			continue
		}
		if now.Sub(a.ModTime) > maxAge {
			removed = append(removed, a)
			continue
		}
		kept = append(kept, a)
	}
	if cfg.MaxTotalBytes > 0 {
		total := int64(0)
		for _, a := range kept {
			total += a.Size
		}
		for len(kept) > 1 && total > cfg.MaxTotalBytes {
			oldest := kept[len(kept)-1]
			kept = kept[:len(kept)-1]
			removed = append(removed, oldest)
			total -= oldest.Size
		}
	}
	return removed, nil
}

func orderScheduleArtifacts(candidates []ScheduleArtifact) {
	sort.Slice(candidates, func(i, j int) bool {
		if !candidates[i].ModTime.Equal(candidates[j].ModTime) {
			return candidates[i].ModTime.After(candidates[j].ModTime)
		}
		return candidates[i].Name > candidates[j].Name
	})
}

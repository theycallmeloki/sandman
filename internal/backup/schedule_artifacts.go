package backup

import (
	"log"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"sandman/client"
)

// CreateArchive stages an archive in the directory where it will be
// published. The caller must close it and clean up abandoned attempts.
func (s *ScheduleStore) CreateArchive() (*os.File, error) {
	if err := s.ensureDir(); err != nil {
		return nil, err
	}
	return os.CreateTemp(s.dir, ".tmp-backup-*")
}

func (s *ScheduleStore) nextArtifactName(now time.Time) (string, error) {
	stem := ScheduleArtifactPrefix + now.UTC().Format("20060102T150405.000000000Z")
	name := stem + ScheduleArtifactSuffix
	for i := 1; ; i++ {
		if _, err := os.Lstat(filepath.Join(s.dir, name)); os.IsNotExist(err) {
			return name, nil
		} else if err != nil {
			return "", err
		}
		name = stem + "-" + strconv.Itoa(i) + ScheduleArtifactSuffix
	}
}

// PublishArchive publishes a closed temporary archive after any required
// verification under the daemon's single-run guard. Pruning is best effort.
func (s *ScheduleStore) PublishArchive(temp string, now time.Time, cfg client.BackupScheduleConfig) (ScheduleArtifact, int, error) {
	name, err := s.nextArtifactName(now)
	if err != nil {
		return ScheduleArtifact{}, 0, err
	}
	final := filepath.Join(s.dir, name)
	if err := os.Rename(temp, final); err != nil {
		return ScheduleArtifact{}, 0, err
	}
	_ = os.Chmod(final, 0o600)
	a := ScheduleArtifact{Name: name}
	if info, err := os.Stat(final); err == nil {
		a.Size = info.Size()
		a.ModTime = info.ModTime().UTC()
	}
	return a, s.prune(cfg, now, name), nil
}

func (s *ScheduleStore) artifacts() ([]ScheduleArtifact, error) {
	entries, err := os.ReadDir(s.dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	arts := make([]ScheduleArtifact, 0, len(entries))
	for _, e := range entries {
		name := e.Name()
		if !IsScheduleArtifactName(name) {
			continue
		}
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		arts = append(arts, ScheduleArtifact{Name: name, Size: info.Size(), ModTime: info.ModTime().UTC()})
	}

	return arts, nil
}

func (s *ScheduleStore) prune(cfg client.BackupScheduleConfig, now time.Time, protect string) int {
	arts, err := s.artifacts()
	if err != nil {
		log.Printf("backup schedule retention: read dir: %v", err)
		return 0
	}
	expired, err := SelectExpiredScheduleArtifacts(arts, now.UTC(), cfg)
	if err != nil {
		log.Printf("backup schedule retention: %v", err)
		return 0
	}
	removed := 0
	for _, a := range expired {
		if a.Name == protect {
			continue // never delete the artifact produced by this run
		}
		if err := os.Remove(filepath.Join(s.dir, a.Name)); err != nil {
			if !os.IsNotExist(err) {
				log.Printf("backup schedule retention: remove %s: %v", a.Name, err)
			}
			continue
		}
		removed++
	}
	return removed
}

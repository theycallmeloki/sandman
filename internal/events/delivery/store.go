package delivery

import (
	"encoding/json"
	"fmt"
	"iter"
	"log"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"sandman/internal/events"
	"sandman/internal/statefile"
)

const (
	subscriptionDir = "subscriptions"
	recordDir       = "deliveries"
)

// Store holds the subscription and delivery indexes for one event log.
// Hold Mu when accessing live records or mutating the store. Dispatcher.Dispatch
// takes the lock internally and releases it around network I/O.
type Store struct {
	Mu            sync.Mutex
	processing    map[string]bool
	dir           string
	subscriptions map[string]*Subscription
	records       map[string]*Record
}

// Open restores the indexes from the subscriptions and deliveries directories.
func Open(dir string) (*Store, error) {
	s := &Store{
		dir:           dir,
		processing:    make(map[string]bool),
		subscriptions: make(map[string]*Subscription),
		records:       make(map[string]*Record),
	}
	err := loadRecords(filepath.Join(dir, subscriptionDir), "subscription", func(name string, rec *Subscription) error {
		if rec.SchemaVersion > events.SchemaVersion {
			return fmt.Errorf("unsupported schemaVersion %d", rec.SchemaVersion)
		}
		if rec.ID == "" {
			rec.ID = strings.TrimSuffix(name, ".json")
		}
		if rec.State == "" {
			rec.State = "active"
		}
		s.subscriptions[rec.ID] = rec
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = loadRecords(filepath.Join(dir, recordDir), "delivery", func(_ string, rec *Record) error {
		if rec.SchemaVersion > events.SchemaVersion {
			return fmt.Errorf("unsupported schemaVersion %d", rec.SchemaVersion)
		}
		if key := Key(rec.SubscriptionID, rec.EventID); key != "" {
			s.records[key] = rec
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s, nil
}

func loadRecords[T any](dir, kind string, add func(string, *T) error) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return fmt.Errorf("events %s: %w", filepath.Base(dir), err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("events %s: %w", filepath.Base(dir), err)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return fmt.Errorf("events %s: %w", filepath.Base(dir), err)
		}
		var rec T
		if err = json.Unmarshal(raw, &rec); err == nil {
			err = add(e.Name(), &rec)
		}
		if err != nil {
			return fmt.Errorf("events %s %s: %w", kind, e.Name(), err)
		}
	}
	return nil
}

func (s *Store) SubscriptionCount() int                          { return len(s.subscriptions) }
func (s *Store) Subscription(id string) *Subscription            { return s.subscriptions[id] }
func (s *Store) Record(key string) *Record                       { return s.records[key] }
func (s *Store) Subscriptions() iter.Seq2[string, *Subscription] { return maps.All(s.subscriptions) }
func (s *Store) Records() iter.Seq2[string, *Record]             { return maps.All(s.records) }

func Key(subID, eventID string) string {
	if subID == "" || eventID == "" {
		return ""
	}
	return subID + "|" + eventID
}

func eventDeliveryFileName(subID, eventID string) string {
	return subID + "__" + eventID + ".json"
}

// Keep live pointers stable for dispatcher code holding a record while
// publishing a staged change only after its file has been written.
func save[T any](path string, index map[string]*T, key string, rec *T) error {
	if err := statefile.WriteJSON(path, rec); err != nil {
		return err
	}
	if current := index[key]; current != nil {
		*current = *rec
	} else {
		index[key] = rec
	}
	return nil
}

func (s *Store) SaveSubscription(rec *Subscription) error {
	path := filepath.Join(s.dir, subscriptionDir, rec.ID+".json")
	return save(path, s.subscriptions, rec.ID, rec)
}

func (s *Store) SaveRecord(rec *Record) error {
	path := filepath.Join(s.dir, recordDir, eventDeliveryFileName(rec.SubscriptionID, rec.EventID))
	return save(path, s.records, Key(rec.SubscriptionID, rec.EventID), rec)
}

func (s *Store) RemoveSubscription(id string) error {
	err := os.Remove(filepath.Join(s.dir, subscriptionDir, id+".json"))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	delete(s.subscriptions, id)
	return nil
}

func (s *Store) UniqueID(base string) string {
	id := base
	for i := 2; ; i++ {
		if _, exists := s.subscriptions[id]; !exists && !s.hasDeliveries(id) {
			return id
		}
		// Keep total length within the schema's 64-char suffix bound.
		suffix := "-" + strconv.Itoa(i)
		trim := base
		if len(trim)+len(suffix) > 64 {
			trim = trim[:64-len(suffix)]
		}
		id = trim + suffix
	}
}

// hasDeliveries reports whether retained delivery history belongs
// to id. Deleted subscriptions keep their history, so recreating a same-named
// subscription must not inherit the old delivery/dedup state under the same id.
func (s *Store) hasDeliveries(id string) bool {
	for _, del := range s.records {
		if del.SubscriptionID == id {
			return true
		}
	}
	return false
}

// ExpireBefore returns snapshots of newly expired subscriptions for lifecycle
// notifications. The caller holds Mu until the scan completes.
func (s *Store) ExpireBefore(meta events.Meta, oldest int64, now time.Time) []*Subscription {
	var expired []*Subscription
	for _, sub := range s.subscriptions {
		if sub.State == "expired" || sub.State == "deleted" || sub.AcknowledgedCursor == "" {
			continue
		}
		if claims, err := events.DecodeCursor(sub.AcknowledgedCursor, meta); err == nil && claims.Seq < oldest-1 {
			if changed := s.expire(sub, "cursor_expired", now); changed != nil {
				expired = append(expired, changed)
			}
		}
	}
	return expired
}

func (s *Store) expire(sub *Subscription, reason string, now time.Time) *Subscription {
	next := *sub
	next.State = "expired"
	next.Reason = reason
	next.UpdatedAt = now.Format(time.RFC3339Nano)
	if err := s.SaveSubscription(&next); err != nil {
		log.Printf("events delivery: persist expiry: %v", err)
		return nil
	}
	return &next
}

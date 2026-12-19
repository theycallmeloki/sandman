package consistency

import (
	"sort"
	"strings"

	"sandman/client"
	"sandman/internal/publication"
	"sandman/internal/store"
)

func (c *checker) checkDeliveries() {
	// per-file identity and state
	for _, df := range c.selectedDeliveryFileList() {
		if c.checkDeadline() {
			break
		}
		subject := "delivery:" + df.FileKey
		c.addNode(subject)
		if df.Key == "" || df.Repo == "" || df.Branch == "" || df.CommitID == "" {
			c.violation("delivery.identity", subject, []string{df.Path},
				"delivery record has an empty identity field")
		} else {
			expected := publication.Key(df.Repo, df.Branch, df.CommitID)
			if df.Key != df.FileKey {
				c.violation("delivery.identity", subject, []string{df.Path},
					"delivery record key does not match its filename")
			}
			if df.FileKey != expected || df.Key != expected {
				c.violation("delivery.identity", subject, []string{df.Path},
					"delivery identity does not match repository/branch/commit key derivation")
			}
		}
		// state vocabulary
		if !validDeliveryState(df.State) {
			c.violationDetail("delivery.state", subject, []string{df.Path},
				"delivery state is not in the durable vocabulary", map[string]any{"field": "state"})
		}
		names := make([]string, 0, len(df.Subscribers))
		for name := range df.Subscribers {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			st := df.Subscribers[name].State
			if !validSubscriberState(st) {
				c.violationDetail("delivery.state", subject, []string{df.Path},
					"delivery subscriber state is not in the durable vocabulary", map[string]any{"field": "subscribers.state"})
			}
		}
		if df.Compacted {
			if df.State != publication.StateDelivered && df.State != publication.StateSuppressed {
				c.violationDetail("delivery.state", subject, []string{df.Path},
					"compacted delivery tombstone has a non-terminal state", map[string]any{"field": "state"})
			}
			if df.HasSubs {
				c.violationDetail("delivery.state", subject, []string{df.Path},
					"compacted delivery tombstone carries a subscriber ledger", map[string]any{"field": "subscribers"})
			}
			for _, name := range names {
				st := df.Subscribers[name].State
				if st == publication.SubscriberStatePending || st == publication.SubscriberStateFailed {
					c.violationDetail("delivery.state", subject, []string{df.Path},
						"compacted delivery tombstone carries a retryable subscriber", map[string]any{"field": "subscribers"})
				}
			}
		}
	}
	// resolved records: target and subscribers (live shadows compacted)
	keys := make([]string, 0, len(c.selectedDeliveryKeys))
	for k := range c.selectedDeliveryKeys {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if c.checkDeadline() {
			break
		}
		df := c.deliveryByKey[key]
		if df == nil {
			// find any selected file for this key (compacted only)
			for _, f := range c.selectedDeliveryFileList() {
				if f.FileKey == key {
					df = f
					break
				}
			}
		}
		if df == nil {
			continue
		}
		c.checkDeliveryTarget(df)
		c.checkDeliverySubscribers(df)
	}
}

func validDeliveryState(s string) bool {
	switch s {
	case publication.StatePending, publication.StateDelivering, publication.StateDelivered, publication.StateSuppressed:
		return true
	}
	return false
}

func validSubscriberState(s string) bool {
	switch s {
	case publication.SubscriberStatePending, publication.SubscriberStateDelivered,
		publication.SubscriberStateFailed, publication.SubscriberStateSkipped:
		return true
	}
	return false
}

func (c *checker) checkDeliveryTarget(df *deliveryFile) {
	subject := "delivery:" + df.FileKey
	if df.Repo == "" || df.CommitID == "" || !store.IsCommitID(df.CommitID) {
		return
	}
	target := "commit:" + df.Repo + "/" + df.CommitID
	repoExists := c.repoDirExists(df.Repo)
	rec := c.getCommit(df.Repo, df.CommitID)
	if df.State == publication.StatePending || df.State == publication.StateDelivering {
		if rec == nil {
			if !repoExists {
				c.violation("delivery.target", subject, []string{target},
					"pending delivery targets a repository that does not exist")
			} else {
				c.violation("delivery.target", subject, []string{target},
					"pending delivery target commit does not exist")
			}
			return
		}
		c.addEdge(subject, "delivery_commit", target)
		if !rec.Finished {
			c.finding("delivery.commit_open", SeverityWarning, subject, []string{target},
				"delivery target commit is open; publication is in flight and recoverable",
				"in_flight_publication", nil)
		}
		return
	}
	if df.State == publication.StateDelivered || df.State == publication.StateSuppressed {
		if rec == nil {
			if !repoExists {
				c.allowed("delivery.target", subject, []string{target},
					"terminal delivery references a repository removed by explicit deletion",
					"explicit_repo_or_branch_deletion")
			} else {
				c.allowed("delivery.target", subject, []string{target},
					"terminal delivery references a commit removed by explicit deletion",
					"explicit_commit_deletion")
			}
			return
		}
		c.addEdge(subject, "delivery_commit", target)
		if !rec.Finished {
			c.violation("delivery.target", subject, []string{target},
				"terminal delivery target commit is not finished")
		}
	}
}

func (c *checker) checkDeliverySubscribers(df *deliveryFile) {
	subject := "delivery:" + df.FileKey
	if df.Compacted && len(df.Subscribers) == 0 {
		c.allowed("delivery.subscribers", subject, []string{df.Path},
			"compacted terminal delivery omits its subscriber ledger", "retention_delivery_compaction")
		return
	}
	names := make([]string, 0, len(df.Subscribers))
	for name := range df.Subscribers {
		names = append(names, name)
	}
	sort.Strings(names)
	terminal := df.State == publication.StateDelivered || df.State == publication.StateSuppressed
	for _, name := range names {
		if !store.ValidName(name) {
			c.violationDetail("delivery.subscribers", subject, []string{df.Path},
				"delivery subscriber key is not a valid pipeline name", map[string]any{"field": "subscribers.key"})
		}
		sub := df.Subscribers[name]
		if sub.State == publication.SubscriberStateSkipped {
			continue
		}
		if sub.JobID != "" {
			if !c.jobPresent(sub.JobID) {
				if terminal {
					c.allowed("delivery.subscribers", subject, []string{"job:" + sub.JobID},
						"terminal delivery references a job removed by explicit deletion", "explicit_job_deletion")
				} else {
					c.violation("delivery.subscribers", subject, []string{"job:" + sub.JobID},
						"delivery subscriber job does not exist")
				}
				continue
			}
			c.addEdge(subject, "delivery_subscriber_job", "job:"+sub.JobID)
		} else if sub.State == publication.SubscriberStateDelivered {
			c.violationDetail("delivery.subscribers", subject, []string{df.Path},
				"delivered subscriber has no job id and no allowance applies",
				map[string]any{"subscriber": name})
		}
	}
}

var _ = strings.Join
var _ = client.QualityStatePassed

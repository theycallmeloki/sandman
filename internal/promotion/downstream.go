package promotion

import (
	"sort"

	"sandman/client"
	"sandman/internal/execution"
	"sandman/internal/store"
)

type watch struct {
	key         string
	repo        string
	branch      string
	sizeTrigger bool
}

func pipelineWatches(in *client.Input) []watch {
	leaves := execution.InputLeaves(in)
	out := []watch{}
	for _, leaf := range leaves {
		if leaf.Input.Repo == "" {
			continue
		}
		branch := client.InputBranch(leaf.Input)
		isSizeTrigger := leaf.Input.Trigger != nil && leaf.Input.Trigger.SizeBytes > 0
		if !isSizeTrigger {
			out = append(out, watch{
				key:         leaf.Key,
				repo:        leaf.Input.Repo,
				branch:      branch,
				sizeTrigger: false,
			})
			continue
		}
		watched := leaf.Input.Trigger.Branch
		if watched == "" {
			watched = branch
		}
		if watched == branch {
			// A directly configured size trigger watching this branch:
			// commits accumulate bytes and only create a job when a
			// threshold unit fires.
			out = append(out, watch{
				key:         leaf.Key,
				repo:        leaf.Input.Repo,
				branch:      watched,
				sizeTrigger: true,
			})
			continue
		}
		// Saved pipelines keep the trigger's accumulation branch as the
		// leaf's Branch and the watched branch in Trigger.Branch. The
		// accumulation branch is a normal subscription; the watched branch
		// only accumulates bytes.
		out = append(out,
			watch{key: leaf.Key, repo: leaf.Input.Repo, branch: branch, sizeTrigger: false},
			watch{key: leaf.Key, repo: leaf.Input.Repo, branch: watched, sizeTrigger: true},
		)
	}
	return out
}

func matchWatches(watches []watch, repo, branch string) []watch {
	out := []watch{}
	for _, w := range watches {
		if w.repo == repo && w.branch == branch {
			out = append(out, w)
		}
	}
	return out
}

func uniqueKeys(watches []watch) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, w := range watches {
		if w.key == "" || seen[w.key] {
			continue
		}
		seen[w.key] = true
		out = append(out, w.key)
	}
	sort.Strings(out)
	return out
}

func entryReason(info client.PipelineInfo, watches []watch) (bool, string) {
	if info.Stopped {
		return false, "pipeline is stopped"
	}
	if info.State == "failure" || info.State == "crashed" {
		return false, "pipeline is not running (state: " + info.State + ")"
	}
	if info.Service != nil {
		return false, "service pipeline does not trigger per commit"
	}
	hasNonSize := false
	for _, w := range watches {
		if !w.sizeTrigger {
			hasNonSize = true
			break
		}
	}
	if !hasNonSize {
		return false, "size-trigger input accumulates bytes and only creates a job when a threshold unit fires"
	}
	return true, ""
}

// TriggerDecision checks the watched inputs of a pipeline during rollback recomputation.
func TriggerDecision(info client.PipelineInfo, repo, branch string) (bool, string) {
	return entryReason(info, matchWatches(pipelineWatches(info.Input), repo, branch))
}

// Downstream computes direct and transitive impact from a pipeline snapshot.
func Downstream(infos []client.PipelineInfo, destRepo, destBranch, gateReason string) ([]client.PromotionDownstreamEntry, client.PromotionDownstreamSummary) {
	summary := client.PromotionDownstreamSummary{}
	byName := map[string]client.PipelineInfo{}
	for _, info := range infos {
		if info.Input != nil {
			byName[info.Name] = info
		}
	}
	type branchRef struct{ repo, branch string }
	type subscription struct {
		name  string
		input watch
	}
	consumers := map[branchRef][]subscription{}
	for name, info := range byName {
		for _, w := range pipelineWatches(info.Input) {
			ref := branchRef{w.repo, w.branch}
			consumers[ref] = append(consumers[ref], subscription{name, w})
		}
	}
	type entryState struct {
		role string
		hop  int
		branchRef
		watches []watch
	}
	entries := map[string]*entryState{}
	entryNames := []string{}
	// Walk one hop at a time. Sorted parents make the first shortest path
	// canonical. Merge watches from equally short paths before the next hop.
	frontier := []branchRef{{destRepo, destBranch}}
	for hop := 0; len(frontier) > 0; hop++ {
		var names []string
		for _, ref := range frontier {
			for _, sub := range consumers[ref] {
				st := entries[sub.name]
				if st == nil {
					st = &entryState{role: "downstream", hop: hop, branchRef: ref}
					if hop == 0 {
						st.role = "direct"
					}
					entries[sub.name] = st
					names = append(names, sub.name)
				}
				if st.hop == hop {
					st.watches = append(st.watches, sub.input)
				}
			}
		}
		sort.Strings(names)
		entryNames = append(entryNames, names...)
		frontier = nil
		for _, name := range names {
			branch := byName[name].OutputBranch
			if branch == "" {
				branch = store.DefaultBranch
			}
			frontier = append(frontier, branchRef{name, branch})
		}
	}
	out := make([]client.PromotionDownstreamEntry, 0, len(entries))
	for _, name := range entryNames {
		st := entries[name]
		info := byName[name]
		willTrigger := false
		reason := ""
		if gateReason != "" {
			reason = gateReason
		} else {
			willTrigger, reason = entryReason(info, st.watches)
		}
		inputKeys := []string{}
		if st.role == "direct" {
			inputKeys = uniqueKeys(st.watches)
		}
		estimated := 0
		if willTrigger {
			estimated = 1
		}
		out = append(out, client.PromotionDownstreamEntry{
			Pipeline:      name,
			Role:          st.role,
			Hop:           st.hop,
			Repo:          st.repo,
			Branch:        st.branch,
			State:         info.State,
			Stopped:       info.Stopped,
			WillTrigger:   willTrigger,
			Reason:        reason,
			InputKeys:     inputKeys,
			EstimatedJobs: estimated,
		})
		if st.role == "direct" {
			summary.Direct++
		} else {
			summary.Downstream++
		}
		if willTrigger {
			summary.WillTrigger++
			summary.EstimatedJobs++
		}
	}
	return out, summary
}

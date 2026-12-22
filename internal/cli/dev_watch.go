package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"sandman/client"
	"sandman/internal/project"
	"sandman/internal/templates"
	"sandman/internal/watch"
)

type devDataWatch struct {
	sample      templates.SampleData
	engine      *watch.Engine
	journalPath string
	fingerprint string
	dirty       bool
}

func runDevWatch(cmd *cobra.Command, opts DevOptions, r *devRun) error {
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	fatal := func(err error, cleanExit bool) error {
		if err == nil {
			return nil
		}
		if _, cerr := r.cleanup(cleanExit); cerr != nil {
			err = fmt.Errorf("%w; cleanup: %v", err, cerr)
		}
		err = fmt.Errorf("%w; logs: daemon=%s worker=%s dev=%s; inspect the logs, fix the cause, then re-run `sandman dev`",
			err, r.pre.daemonLog, r.pre.workerLog, r.pre.devLog)
		if opts.JSON {
			_ = writeDevEvent(cmd, &DevEvent{Event: "error", Message: err.Error()})
		}
		return failProduct(cmd, opts.JSON, ErrorCodeOperation, 1, 0, fmt.Errorf("dev: %w", err), false)
	}

	applied, err := r.apply()
	if err != nil {
		return fatal(fmt.Errorf("apply: %w", err), false)
	}
	bootstrap, err := devBootstrap(r.pre, r.client)
	if err != nil {
		return fatal(fmt.Errorf("bootstrap: %w", err), false)
	}
	job, err := devEnsurePrimaryJob(r.pre, r.client)
	if err != nil {
		return fatal(fmt.Errorf("start primary pipeline: %w", err), false)
	}
	engines, err := devBuildDataWatches(r, bootstrap)
	if err != nil {
		return fatal(err, false)
	}

	logs := r.logs()
	workerInfo := r.workerInfo()
	readyEv := &DevEvent{
		Event:           "ready",
		Project:         r.pre.project.Name,
		Directory:       r.pre.root,
		Context:         "dev",
		Address:         r.address(),
		DashboardURL:    r.dashboardURL(),
		StateDir:        r.pre.stateDir,
		Logs:            &logs,
		Worker:          &workerInfo,
		PrimaryPipeline: r.pre.primaryPipeline,
		SessionID:       r.sessionID,
		Warning:         r.pre.warning,
	}
	if opts.JSON {
		if err := writeDevEvent(cmd, readyEv); err != nil {
			return fatal(fmt.Errorf("write ready event: %w", err), false)
		}
	} else {
		renderDevBanner(cmd.OutOrStdout(), readyEv)
	}

	bootEv := &DevEvent{Event: "bootstrap", Bootstrap: &bootstrap}
	if opts.JSON {
		if err := writeDevEvent(cmd, bootEv); err != nil {
			return fatal(fmt.Errorf("write bootstrap event: %w", err), false)
		}
	} else {
		fmt.Fprintf(cmd.OutOrStdout(), "bootstrap: published=%d skipped=%d createdRepos=%d\n",
			len(bootstrap.Published), len(bootstrap.Skipped), len(bootstrap.CreatedRepos))
	}
	appliedSummary := devAppliedSummary(applied)
	appliedEv := &DevEvent{Event: "applied", Applied: appliedSummary}
	if opts.JSON {
		if err := writeDevEvent(cmd, appliedEv); err != nil {
			return fatal(fmt.Errorf("write applied event: %w", err), false)
		}
	} else {
		if applied.NoChanges {
			_, _ = fmt.Fprintln(cmd.OutOrStdout(), "applied: no changes")
		} else {
			fmt.Fprintf(cmd.OutOrStdout(), "applied: transaction %s createdRepos=%d createdPipelines=%d updatedPipelines=%d\n",
				applied.TransactionID, len(applied.CreatedRepos), len(applied.CreatedPipelines), len(applied.UpdatedPipelines))
		}
	}

	seenJobs := map[string]string{}
	if jobs, lerr := devListPrimaryJobs(r.client, r.pre.primaryPipeline); lerr == nil {
		for i := range jobs {
			seenJobs[jobs[i].ID] = jobs[i].State
		}
	}
	emitJob := func(j *client.Job) error {
		if j == nil {
			return nil
		}
		js := devJobSummary(j)
		seenJobs[j.ID] = j.State
		if opts.JSON {
			return writeDevEvent(cmd, &DevEvent{Event: "job", Job: &js})
		}
		line := fmt.Sprintf("job %s %s %s", j.ID, j.Pipeline, j.State)
		if j.OutputCommit != "" {
			line += " output=" + j.OutputCommit
		}
		if j.Reason != "" {
			line += " reason=" + j.Reason
		}
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), line)
		return nil
	}
	if err := emitJob(job); err != nil {
		return fatal(fmt.Errorf("write job event: %w", err), false)
	}

	projectFP, _ := devFileFingerprint(r.pre.projectFile)
	projectDirty := false
	dirty := false
	var lastChange time.Time

	lastJobPoll := time.Now()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()

	handleReload := func() error {
		p, rep := project.ParseFile(r.pre.projectFile)
		if !rep.Valid {
			for _, d := range rep.Diagnostics {
				if !opts.JSON {
					loc := r.pre.projectFile
					if d.Line > 0 {
						loc += fmt.Sprintf(":%d", d.Line)
					}
					if d.Path != "" {
						loc += ": " + d.Path
					}
					fmt.Fprintf(cmd.ErrOrStderr(), "sandman: dev: reload: %s: %s\n", loc, d.Message)
				}
			}
			msg := "project definition is invalid"
			if len(rep.Diagnostics) > 0 {
				msg = rep.Diagnostics[0].Message
			}
			reload := &DevReloadResult{Result: "invalid", Message: msg, Diagnostics: rep.Diagnostics}
			r.logf("reload invalid: %s", msg)
			if opts.JSON {
				return writeDevEvent(cmd, &DevEvent{Event: "reload", Reload: reload, Message: msg, Diagnostics: rep.Diagnostics})
			}
			fmt.Fprintf(cmd.OutOrStdout(), "reload: invalid: %s\n", msg)
			return nil
		}
		if r.pre.manifest != nil {
			if p.Name != r.pre.manifest.Project {
				reload := &DevReloadResult{Result: "invalid", Message: fmt.Sprintf("project name %q does not match template manifest project %q", p.Name, r.pre.manifest.Project)}
				r.logf("reload invalid: %s", reload.Message)
				if opts.JSON {
					return writeDevEvent(cmd, &DevEvent{Event: "reload", Reload: reload, Message: reload.Message})
				}
				fmt.Fprintf(cmd.OutOrStdout(), "reload: invalid: %s\n", reload.Message)
				return nil
			}
			if !projectHasPipeline(p, r.pre.primaryPipeline) {
				msg := fmt.Sprintf("primary pipeline %q is no longer declared", r.pre.primaryPipeline)
				reload := &DevReloadResult{Result: "invalid", Message: msg}
				r.logf("reload invalid: %s", msg)
				if opts.JSON {
					return writeDevEvent(cmd, &DevEvent{Event: "reload", Reload: reload, Message: msg})
				}
				fmt.Fprintf(cmd.OutOrStdout(), "reload: invalid: %s\n", msg)
				return nil
			}
		}
		res, aerr := project.ApplyLive(r.client, p, r.pre.projectFile)
		if aerr != nil {
			reload := &DevReloadResult{Result: "failed", Message: aerr.Error()}
			r.logf("reload apply failed: %v", aerr)
			if opts.JSON {
				return writeDevEvent(cmd, &DevEvent{Event: "reload", Reload: reload, Message: aerr.Error()})
			}
			fmt.Fprintf(cmd.OutOrStdout(), "reload: failed: %v\n", aerr)
			return nil
		}
		r.pre.project = p
		applied := devAppliedSummary(res)
		reload := &DevReloadResult{Result: "applied", Applied: applied}
		r.logf("reload applied project %s noChanges=%t transaction=%s", p.Name, res.NoChanges, res.TransactionID)
		if opts.JSON {
			if err := writeDevEvent(cmd, &DevEvent{Event: "reload", Reload: reload}); err != nil {
				return err
			}
		} else {
			if res.NoChanges {
				_, _ = fmt.Fprintln(cmd.OutOrStdout(), "reload: applied (no changes)")
			} else {
				fmt.Fprintf(cmd.OutOrStdout(), "reload: applied transaction %s createdPipelines=%d updatedPipelines=%d\n",
					res.TransactionID, len(res.CreatedPipelines), len(res.UpdatedPipelines))
			}
		}
		if j, jerr := devEnsurePrimaryJob(r.pre, r.client); jerr != nil {
			r.logf("reload job start failed: %v", jerr)
			fail := &DevReloadResult{Result: "failed", Message: "start primary pipeline: " + jerr.Error()}
			if opts.JSON {
				return writeDevEvent(cmd, &DevEvent{Event: "reload", Reload: fail, Message: fail.Message})
			}
			fmt.Fprintf(cmd.OutOrStdout(), "reload: failed: %s\n", fail.Message)
			return nil
		} else if j != nil {
			// The job poller emits new/transitioned jobs; seed if it was
			// started synchronously so the first event is not missed.
			seenJobs[j.ID] = ""
		}
		return nil
	}

	handleData := func(w *devDataWatch) error {
		var res watch.Result
		var serr error
		for attempt := range 3 {
			res, serr = w.engine.Sync()
			if serr == nil || (!errors.Is(serr, watch.ErrConflict) && !errors.Is(serr, watch.ErrRescan)) {
				break
			}
			time.Sleep(time.Duration(attempt+1) * 50 * time.Millisecond)
		}
		if serr != nil {
			r.logf("watch %s@%s failed: %v", w.sample.Repo, w.sample.Branch, serr)
			if opts.JSON {
				return writeDevEvent(cmd, &DevEvent{Event: "error", Message: serr.Error()})
			}
			fmt.Fprintf(cmd.ErrOrStderr(), "sandman: dev: watch %s@%s: %v\n", w.sample.Repo, w.sample.Branch, serr)
			return nil
		}
		if res.Published {
			r.logf("watch published %s@%s commit %s (%d change(s))", w.sample.Repo, w.sample.Branch, res.CommitID, len(res.Changes))
			if _, jerr := devEnsurePrimaryJob(r.pre, r.client); jerr != nil {
				r.logf("data publish ensure job failed: %v", jerr)
			}
		}
		return nil
	}

	for {
		select {
		case sig := <-sigCh:
			cleanupSum, cerr := r.cleanup(true)
			signalName := "SIGINT"
			code := 130
			if sig == syscall.SIGTERM {
				signalName = "SIGTERM"
				code = 143
			}
			stopped := &DevStoppedResult{Reason: "signal", Signal: signalName, ExitCode: code, Cleanup: cleanupSum}
			if opts.JSON {
				_ = writeDevEvent(cmd, &DevEvent{Event: "stopped", Stopped: stopped})
			} else if cerr == nil {
				fmt.Fprintf(cmd.OutOrStdout(), "stopped: %s; cleanup daemonStopped=%t workerStopped=%t stateRemoved=%t\n",
					signalName, cleanupSum.DaemonStopped, cleanupSum.WorkerStopped, cleanupSum.StateRemoved)
			}
			if cerr != nil {
				msg := fmt.Sprintf("cleanup failed: %v", cerr)
				if opts.JSON {
					_ = writeDevEvent(cmd, &DevEvent{Event: "error", Message: msg})
				}
				return failProduct(cmd, opts.JSON, ErrorCodeOperation, 1, 0, fmt.Errorf("dev: %s", msg), false)
			}
			return &productError{code: ErrorCodeOperation, exitCode: code, reported: true}
		case <-r.daemon.done:
			msg := fmt.Sprintf("daemon exited unexpectedly: %s", devLogTail(r.pre.daemonLog, 20, 2048))
			return fatal(errors.New(msg), false)
		case <-childDone(r.worker):
			msg := fmt.Sprintf("worker exited unexpectedly: %s", devLogTail(r.pre.workerLog, 20, 2048))
			return fatal(errors.New(msg), false)
		case <-ticker.C:
			if fp, ferr := devFileFingerprint(r.pre.projectFile); ferr == nil && fp != projectFP {
				projectFP = fp
				projectDirty = true
				dirty = true
				lastChange = time.Now()
			}
			for _, w := range engines {
				fp, ferr := devDirFingerprint(r.pre.root, w.sample.Dir)
				if ferr == nil && fp != w.fingerprint {
					w.fingerprint = fp
					w.dirty = true
					dirty = true
					lastChange = time.Now()
				}
			}
			if dirty && time.Since(lastChange) >= 300*time.Millisecond {
				if projectDirty {
					projectDirty = false
					if err := handleReload(); err != nil {
						return fatal(err, false)
					}
				}
				for _, w := range engines {
					if !w.dirty {
						continue
					}
					w.dirty = false
					if err := handleData(w); err != nil {
						return fatal(err, false)
					}
				}
				dirty = false
				for _, w := range engines {
					if w.dirty {
						dirty = true
					}
				}
			}
			if time.Since(lastJobPoll) >= 150*time.Millisecond {
				lastJobPoll = time.Now()
				jobs, lerr := devListPrimaryJobs(r.client, r.pre.primaryPipeline)
				if lerr == nil {
					sort.SliceStable(jobs, func(i, j int) bool {
						if jobs[i].Started != jobs[j].Started {
							return jobs[i].Started < jobs[j].Started
						}
						return jobs[i].ID < jobs[j].ID
					})
					for i := range jobs {
						j := jobs[i]
						if state, ok := seenJobs[j.ID]; !ok || state != j.State {
							if err := emitJob(&j); err != nil {
								return fatal(err, false)
							}
						}
					}
				}
			}
		}
	}
}

func devBuildDataWatches(r *devRun, bootstrap DevBootstrapSummary) ([]*devDataWatch, error) {
	if r.pre.manifest == nil || len(r.pre.manifest.SampleData) == 0 {
		return nil, nil
	}
	allowInitial := map[string]bool{}
	for _, e := range bootstrap.Published {
		allowInitial[devMarkerKey(e.Repo, e.Branch, e.Dir)] = true
	}
	for _, s := range bootstrap.Skipped {
		if s.Reason == "already bootstrapped" {
			allowInitial[devMarkerKey(s.Repo, s.Branch, s.Dir)] = true
		}
	}
	if err := os.MkdirAll(r.pre.watchDir, 0o700); err != nil {
		return nil, fmt.Errorf("create watch dir: %w", err)
	}
	var out []*devDataWatch
	for _, sd := range r.pre.manifest.SampleData {
		nameHash := sha256.Sum256([]byte(sd.Repo + "\x00" + sd.Branch + "\x00" + sd.Dir))
		journal := filepath.Join(r.pre.watchDir, sanitizeDevFilePart(sd.Repo)+"-"+sanitizeDevFilePart(sd.Branch)+"-"+hex.EncodeToString(nameHash[:4])+".json")
		eng, err := watch.New(watch.Config{
			Root:        filepath.Join(r.pre.root, filepath.FromSlash(sd.Dir)),
			Target:      watch.Target{Repo: sd.Repo, Branch: sd.Branch},
			JournalPath: journal,
			Ignore:      []string{".sandman", ".sandman/**", ".git", ".git/**"},
		}, watch.NewClientRemote(r.client))
		if err != nil {
			return nil, fmt.Errorf("watch %s: %w", sd.Dir, err)
		}
		w := &devDataWatch{sample: sd, engine: eng, journalPath: journal}
		fp, err := devDirFingerprint(r.pre.root, sd.Dir)
		if err != nil {
			return nil, err
		}
		w.fingerprint = fp
		if allowInitial[devMarkerKey(sd.Repo, sd.Branch, sd.Dir)] {
			if _, err := os.Stat(journal); err == nil {
				// Existing journal: no initial publish expected; leave the
				// engine to reconcile on the first detected change.
			} else {
				res, serr := eng.Sync()
				if serr != nil {
					return nil, fmt.Errorf("initialize watch journal for %s@%s: %w", sd.Repo, sd.Branch, serr)
				}
				if res.Published {
					return nil, fmt.Errorf("unexpected sample publish during watch initialization for %s@%s", sd.Repo, sd.Branch)
				}
			}
		}
		out = append(out, w)
	}
	return out, nil
}

func sanitizeDevFilePart(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "x"
	}
	return b.String()
}

func devFileFingerprint(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

func devWatchIgnoreName(name string) bool {
	if name == ".sandman-watch.json" {
		return true
	}
	if name == ".sandman" || name == ".git" {
		return true
	}
	if strings.HasSuffix(name, ".tmp") || strings.HasSuffix(name, ".part") ||
		strings.HasSuffix(name, ".incomplete") || strings.HasSuffix(name, "~") ||
		strings.HasSuffix(name, ".swp") || strings.HasSuffix(name, ".swx") {
		return true
	}
	if strings.HasPrefix(name, ".#") {
		return true
	}
	if strings.HasPrefix(name, "#") && strings.HasSuffix(name, "#") {
		return true
	}
	return false
}

func devDirFingerprint(root, dir string) (string, error) {
	base := filepath.Join(root, filepath.FromSlash(dir))
	h := sha256.New()
	err := filepath.WalkDir(base, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		name := d.Name()
		if d.IsDir() {
			if p != base && (name == ".sandman" || name == ".git") {
				return filepath.SkipDir
			}
			return nil
		}
		if devWatchIgnoreName(name) || d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(base, p)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		fmt.Fprintf(h, "%s\x00%x\n", filepath.ToSlash(rel), sum)
		return nil
	})
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

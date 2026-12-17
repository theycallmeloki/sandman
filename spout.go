// Spout pipelines: a pipeline with no input whose transform runs
// in the background; the daemon watches the container's output directory
// and commits each data-bearing cycle to the output branch (accumulating
// or replacing per the overwrite option), and the marker directory's
// files to a separate marker branch. The job settles when the container
// exits; a cancel kills it.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"sandman/client"
	"sandman/internal/execution"
)

// markerBranch is the branch a spout's marker files land on.
const markerBranch = "markers"

// validateSpout enforces the spout contracts: no inputs, and a marker
// name without glob metacharacters.
func validateSpout(p client.Pipeline) error {
	if p.Spout == nil {
		return nil
	}
	if p.Input != nil {
		return fmt.Errorf("a spout pipeline cannot have inputs")
	}
	if m := p.Spout.Marker; m != "" {
		for _, c := range m {
			if c == '*' || c == '?' || c == '[' || c == ']' {
				return fmt.Errorf("invalid marker name %q", m)
			}
		}
	}
	return nil
}

// spawnSpoutJob starts a spout's background job. fresh marks a restart
// after a reprocess update: the marker state is reset.
func (d *daemon) spawnSpoutJob(rec *pipelineRec, fresh bool) string {
	id := newJobID(d.name)
	if fresh {
		// A reprocess update resets the marker state. Clear the marker
		// directory's CONTENTS; never remove the directory itself. The
		// previous epoch's container can still hold this path as a
		// bind-mount root while the update is being applied, and replacing
		// the directory inode orphans that mount: the container keeps
		// writing into the deleted tree, the new epoch polls an empty
		// marker directory and commits nothing, and the spout silently
		// stops producing after a reprocess update (observed on macOS /
		// Docker Desktop, where the share outlives the inode). The remote
		// service refresh clears contents for the same reason.
		if dir := d.spoutMarkerDir(rec.Pipeline.Name); dir != "" {
			if entries, err := os.ReadDir(dir); err == nil {
				for _, e := range entries {
					os.RemoveAll(filepath.Join(dir, e.Name()))
				}
			}
		}
	}
	// mirror spawnJob: the running handle is registered before
	// the goroutine starts, so a stop/delete arriving the instant the
	// spout spawns can always find it — a not-yet-registered handle
	// would escape the cancel and keep running (container up, cycles
	// committing) against a stopped or deleted pipeline
	rj := d.registerRunning(id, rec.Pipeline.Name)
	log.Printf("spout %s: spawn job %s (fresh=%v)", rec.Pipeline.Name, id, fresh)
	go d.runSpoutJob(*rec, id, rj)
	return id
}

// runSpoutJob runs one spout: the transform container runs detached, and
// the daemon polls its output directory, committing each data-bearing
// cycle (a set of new or changed files) to the output branch, and the
// marker directory's changes to the marker branch — empty-payload cycles
// surface no commit, and the spout keeps producing after its head commit
// is deleted. The job settles when the container exits; a cancel kills
// the container and settles killed.
// rj is the pre-registered running handle (spawnSpoutJob) and is
// unregistered on every exit, including the early MkdirAll failure.
func (d *daemon) runSpoutJob(pl pipelineRec, id string, rj *runningJob) {
	defer d.unregisterRunning(id, rj)
	defer d.standbySettle(pl.Pipeline.Name)
	dir := d.jobDir(id)
	outDir := filepath.Join(dir, "out")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		// the one silent exit before the job record exists: an operator
		// otherwise sees a spawned spout that never appears as a job
		log.Printf("spout %s: job %s: cannot create %s: %v", pl.Pipeline.Name, id, outDir, err)
		return
	}

	rec, planErr := newJobRecForMode(pl, nil, id, execution.ModeSpout, jobPlanOptions{})
	if planErr == nil && rec.ExecutionPlan != nil {
		planErr = verifyPlanMatchesPipeline(rec, pl)
	}
	if planErr != nil {
		if serr := d.jobRecorder(rec).Fail("build spout execution plan: "+planErr.Error(), "execution plan failure"); serr != nil {
			log.Printf("job %s: spout execution plan failure persistence: %v", rec.ID, serr)
		}
		return
	}
	if err := d.persistJob(rec, "initial queued"); err != nil {
		return
	}
	gate := d.jobGate(pl.Pipeline.Name)
	if !gate.enter(rj) {
		if _, err := os.Stat(filepath.Join(dir, "job.json")); err == nil {
			if err := d.jobRecorder(rec).Kill("cancelled while queued"); err != nil {
				return
			}
		}
		return
	}
	defer gate.release()

	// the slot is ours: the queued record becomes running. This is the
	// real execution start — Started is queue entry — and the record
	// carries it so queue wait and execution duration are separable.
	rec.State = stateRunning
	rec.ExecutionStarted = now()
	rec.Worker = d.name
	rec.WorkerKind = "daemon"
	if err := d.persistJob(rec, "running"); err != nil {
		if serr := d.jobRecorder(rec).Fail("persist execution start: "+err.Error(), "failure after persistence error"); serr != nil {
			// persistJob already logged and recorded the pipeline failure.
			log.Printf("job %s: spout failure-state persistence: %v", rec.ID, serr)
		}
		return
	}

	cname := fmt.Sprintf("sandman-%s-spout", id)
	rj.registerContainer(cname)
	defer rj.unregisterContainer(cname)

	// the container's environment is passed as docker -e flags in argv;
	// the mount list is the only other docker argument
	mounts := []string{"-v", outDir + ":/sandman/out"}
	markerDir := d.spoutMarkerDir(pl.Pipeline.Name)
	if pl.Pipeline.Spout.Marker != "" {
		if err := os.MkdirAll(markerDir, 0o755); err != nil {
			log.Printf("spout %s: job %s: create marker directory: %v", pl.Pipeline.Name, id, err)
		}
		mounts = append(mounts, "-v", markerDir+":/sandman/marker")
	}
	// the container is labelled so a crashed daemon's orphan prune finds
	// it (pruneOrphans filters label=sandman.node=; unlabelled, a spout
	// container survives a daemon crash forever). --rm is deliberately
	// NOT used: the poll loop detects a natural exit via docker inspect
	// of the stopped container, and auto-removal would read as an
	// unexpected-exit failure.
	argv := []string{"run", "-d", "--name", cname, "--label", "sandman.node=" + d.name, "-e", "OUT=/sandman/out", "-e", "JOB_ID=" + id}
	if pl.Pipeline.Spout.Marker != "" {
		// the marker dir path is always derivable, so only the declared
		// marker decides: a spout without one must not see a MARKER that
		// points at a mount that was never attached
		argv = append(argv, "-e", "MARKER=/sandman/marker")
	}
	// the transform's static environment joins the spout container, as it
	// does for batch and service jobs — a spout is configured by its
	// spec, and its env is part of the spec. System-owned names are never
	// shadowed (reservedEnv plus the spout's MARKER).
	for k, v := range pl.Pipeline.Transform.Env {
		if !reservedEnv[k] && k != "MARKER" {
			argv = append(argv, "-e", k+"="+v)
		}
	}
	argv = append(argv, mounts...)
	argv = append(argv, pl.Pipeline.Transform.Image, "sh", "-c", joinSh(pl.Pipeline.Transform.Cmd))
	if pl.Pipeline.Transform.Image == "" {
		argv[len(argv)-4] = "alpine"
	}
	// the start is bounded too (an image pull may take a while; a
	// stalled daemon beyond that fails the job instead of wedging it
	// "running" before the poll loop ever starts)
	sctx, scancel := context.WithTimeout(context.Background(), 120*time.Second)
	err := exec.CommandContext(sctx, "docker", argv...).Run()
	scancel()
	if err != nil {
		if err := d.jobRecorder(rec).Fail("spout container failed to start", "container start failure"); err != nil {
			return
		}
		return
	}
	// The container started, so the image is local: record the immutable
	// digest the runtime resolves for it. An unresolvable digest stays
	// nil (explicit unknown) rather than a fabricated value.
	if digest, derr := (containerRunner{}).ImageDigest(jobExecutionImage(pl.Pipeline.Transform)); derr == nil {
		rec.ImageDigest = &digest
		if err := d.persistJob(rec, "image digest"); err != nil {
			// Do not leave the container running under an unrecorded job.
			kctx, kcancel := context.WithTimeout(context.Background(), 30*time.Second)
			exec.CommandContext(kctx, "docker", "kill", cname).Run()
			kcancel()
			rmCtx, rmCancel := context.WithTimeout(context.Background(), 30*time.Second)
			exec.CommandContext(rmCtx, "docker", "rm", "-f", cname).Run()
			rmCancel()
			return
		}
	}

	committedOut := map[string]string{}
	committedMarker := map[string]string{}
	settle := func(state, reason string) {
		if err := d.jobRecorder(rec).Settle(state, reason, "terminal state"); err != nil {
			// persistJob logged and recorded the pipeline failure; the
			// container is removed by the caller regardless.
			log.Printf("job %s: spout terminal persistence: %v", rec.ID, err)
		}
	}
	// commitCycle snapshots and commits any data-bearing change; final
	// runs it once more at the settle with the stability verify
	// disabled — the container is gone, so the visible files are the
	// final state, and a file deferred by an earlier mid-write check
	// must not be lost to the exit.
	commitCycle := func(final bool) {
		if dbg := os.Getenv("SANDMAN_SPOUT_DEBUG"); dbg != "" {
			snap := spoutSnapshot(outDir)
			log.Printf("spout %s: poll snapshot %d files: %v", pl.Pipeline.Name, len(snap), sortedStringKeys(snap))
		}
		changed, deferred := spoutDiffVerify(outDir, committedOut, !final)
		if len(changed) > 0 {
			log.Printf("spout %s: cycle commit (final=%v) %d files: %v", pl.Pipeline.Name, final, len(changed), sortedStringKeys(changed))
			if d.spoutCommit(outDir, changed, jobOutputBranch(rec, pl), pl.Pipeline.Name, rj, pl.SpecCommit) {
				// The committed set is the previous committed files plus
				// this cycle's changed files, refreshed to their current
				// content. It is NOT the raw post-commit snapshot: a file
				// that appeared during the commit window was never written
				// by this commit, and marking it committed would silently
				// drop its cycle (observed on CI: a rapid writer's file
				// landing mid-commit was never committed nor retried).
				snap := spoutSnapshot(outDir)
				for p, h := range snap {
					if _, was := committedOut[p]; !was {
						if _, just := changed[p]; !just {
							delete(snap, p) // appeared mid-cycle: stays uncommitted, retried next poll
						}
					} else {
						snap[p] = h // refresh a previously committed file's content hash
					}
				}
				for p := range deferred {
					delete(snap, p) // still being written: must stay uncommitted for the next poll
					log.Printf("spout %s: deferred mid-write file %s (left uncommitted)", pl.Pipeline.Name, p)
				}
				committedOut = snap
			} else {
				// the files stay out of the committed set, so the next
				// poll recomputes and retries the cycle
				log.Printf("spout %s: cycle commit failed; the cycle stays uncommitted and is retried", pl.Pipeline.Name)
			}
		}
		if markerDir != "" {
			changed, deferred := spoutDiffVerify(markerDir, committedMarker, !final)
			if len(changed) > 0 {
				log.Printf("spout %s: marker cycle commit (final=%v) %d files: %v", pl.Pipeline.Name, final, len(changed), sortedStringKeys(changed))
				if d.spoutCommit(markerDir, changed, markerBranch, pl.Pipeline.Name, rj, pl.SpecCommit) {
					snap := spoutSnapshot(markerDir)
					for p, h := range snap {
						if _, was := committedMarker[p]; !was {
							if _, just := changed[p]; !just {
								delete(snap, p)
							}
						} else {
							snap[p] = h
						}
					}
					for p := range deferred {
						delete(snap, p)
						log.Printf("spout %s: deferred marker mid-write file %s (left uncommitted)", pl.Pipeline.Name, p)
					}
					committedMarker = snap
				} else {
					log.Printf("spout %s: marker cycle commit failed; the cycle stays uncommitted and is retried", pl.Pipeline.Name)
				}
			}
		}
	}
	for {
		if rj.cancelled.Load() {
			kctx, kcancel := context.WithTimeout(context.Background(), 30*time.Second)
			exec.CommandContext(kctx, "docker", "kill", cname).Run()
			kcancel()
			settle(stateKilled, reasonJobCancelled)
			break
		}
		// the container exited? (a natural end settles the job). The
		// inspect is bounded: a stalled docker daemon must not freeze
		// the poll — a missed beat re-inspects on the next tick, while
		// an unbounded inspect was observed freezing the loop forever,
		// orphaning the exited container and leaving the job "running".
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		out, err := exec.CommandContext(ctx, "docker", "inspect", "-f", "{{.State.Running}}", cname).Output()
		cancel()
		if err != nil {
			if ctx.Err() == context.DeadlineExceeded {
				continue // docker is stalled; try again on the next tick
			}
			// a momentary daemon blip must not kill a live spout:
			// retry the inspect briefly before declaring the container
			// gone.
			live := false
			for r := 0; r < 3; r++ {
				time.Sleep(500 * time.Millisecond)
				rctx, rcancel := context.WithTimeout(context.Background(), 5*time.Second)
				rout, rerr := exec.CommandContext(rctx, "docker", "inspect", "-f", "{{.State.Running}}", cname).Output()
				rcancel()
				if rerr == nil {
					if strings.TrimSpace(string(rout)) == "true" {
						live = true // recovered: resume normal polling
					}
					break
				}
			}
			if live {
				continue
			}
			// the container is gone or docker is broken: settle, but
			// first commit the final visible cycle — the container's
			// exit is indistinguishable from a persistent inspect
			// error, and a cycle must not be lost to either. The
			// container is removed so a still-running one cannot
			// orphan.
			log.Printf("spout %s: inspect failed persistently (%v); committing final cycle", pl.Pipeline.Name, err)
			commitCycle(true)
			rmCtx, rmCancel := context.WithTimeout(context.Background(), 30*time.Second)
			exec.CommandContext(rmCtx, "docker", "rm", "-f", cname).Run()
			rmCancel()
			settle(stateFailure, "spout container exited unexpectedly")
			break
		} else if strings.TrimSpace(string(out)) != "true" {
			// the container is gone: commit any final cycle — a
			// deferred mid-write file must not be lost to the settle
			log.Printf("spout %s: container exited; committing final cycle", pl.Pipeline.Name)
			commitCycle(true)
			rmCtx, rmCancel := context.WithTimeout(context.Background(), 30*time.Second)
			exec.CommandContext(rmCtx, "docker", "rm", "-f", cname).Run()
			rmCancel()
			settle(stateSuccess, "")
			break
		}
		commitCycle(false)
		time.Sleep(250 * time.Millisecond)
	}
	rmCtx, rmCancel := context.WithTimeout(context.Background(), 30*time.Second)
	exec.CommandContext(rmCtx, "docker", "rm", "-f", cname).Run()
	rmCancel()
}

// spoutMarkerDir is the spout's per-pipeline marker directory: it lives
// across spout restarts, so a plain update preserves the marker file — a
// reprocess update clears it via spawnSpoutJob.
func (d *daemon) spoutMarkerDir(pipeline string) string {
	return filepath.Join(d.state, "spout", pipeline, "marker")
}

// spoutCommit commits a data-bearing cycle: the changed files with their
// current content, one finished commit that triggers the consumers. The
// commit records the pipeline's specification commit as its provenance —
// the epoch anchor: an update that writes a new spec commit starts a new
// provenance epoch shared by all commits after it. It reports whether the
// cycle is committed, so the caller only records the files as committed
// when it was: a commit that could not be written stays uncommitted and is
// retried on the next poll rather than silently dropped.
func (d *daemon) spoutCommit(dir string, changed map[string]string, branch, repo string, rj *runningJob, specCommit string) bool {
	if rj.cancelled.Load() {
		// the epoch is being replaced: this uncommitted cycle is
		// deliberately dropped (the job is ending, so nothing retries),
		// and the caller's bookkeeping is not asked to hold it back
		return true
	}
	var prov []string
	if specCommit != "" {
		prov = []string{specCommit}
	}
	return d.commitRevision(repo, branch, func(commitID string) bool {
		for _, p := range sortedStringKeys(changed) {
			data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(p)))
			if err != nil {
				if os.IsNotExist(err) {
					continue // file vanished between snapshot and commit
				}
				log.Printf("spout %s: read %s: %v; cycle stays uncommitted", repo, p, err)
				return false
			}
			if err := d.store.OverwriteFile(commitID, p, data); err != nil {
				log.Printf("spout %s: write %s to commit %s: %v; cycle stays uncommitted", repo, p, commitID, err)
				return false
			}
		}
		return true
	}, prov)
}

// spoutSnapshot maps a directory's files to their content hashes.
func spoutSnapshot(dir string) map[string]string {
	out := map[string]string{}
	filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return nil
		}
		if data, err := os.ReadFile(p); err == nil {
			sum := sha256.Sum256(data)
			out[filepath.ToSlash(rel)] = hex.EncodeToString(sum[:])
		}
		return nil
	})
	return out
}

// spoutDiff returns the paths whose content differs from the last cycle's
// snapshot (new or changed files — the cycle's data).
// spoutDiffVerify is the cycle diff with the mid-write stability check
// optional: verify=true defers files whose content changed across a
// short window (still being written — commit them next cycle), while
// the natural-exit settle calls with verify=false — the container is
// gone, so whatever is visible is the final state, and a file deferred
// by an earlier verify must not be lost to the settle. It returns the
// changed files and the deferred set (verify deferred them; the caller
// must not record them as committed — the post-commit snapshot would
// otherwise capture their finished content and the next poll would
// never see them as changed again, silently dropping the cycle).
func spoutDiffVerify(dir string, committed map[string]string, verify bool) (changed, deferred map[string]string) {
	files := spoutSnapshot(dir)
	changed = map[string]string{}
	deferred = map[string]string{}
	for p, h := range files {
		if committed[p] != h {
			changed[p] = h
		}
	}
	// A changed file caught mid-write (a non-atomic ">" truncates before
	// writing; the daemon polls on a directory watch with no open/close
	// signal) would commit an empty or partial snapshot — observed as a
	// zero-byte head the downstream then copied. Verify each changed
	// file is stable across a short window and defer mid-write files to
	// the next poll: the writer's final state is stable and commits.
	if verify && len(changed) > 0 {
		time.Sleep(10 * time.Millisecond)
		for p := range changed {
			if b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(p))); err == nil {
				if sum := sha256.Sum256(b); hex.EncodeToString(sum[:]) != changed[p] {
					deferred[p] = changed[p]
					delete(changed, p) // still being written: catch it next cycle
				}
			} else {
				deferred[p] = changed[p]
				delete(changed, p) // vanished mid-write
			}
		}
	}
	return changed, deferred
}

func sortedStringKeys(m map[string]string) []string {
	var ks []string
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

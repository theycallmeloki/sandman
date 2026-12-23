package main

// Retention/GC protection for lineage and manifest evidence.
//
// A job record's reproducibility manifest carries immutable per-datum blob
// references (input and output file hashes). Some of those blobs are not
// reachable from any commit op: per-datum contributions concatenated into
// one output path, and successful datum outputs from a job whose output
// commit was closed empty after a later failure. GC must therefore protect
// every blob named by a readable job record, and must refuse blob
// collection when a job record cannot be read because its evidence may
// reference blobs that cannot be enumerated. The durable evidence scanning
// lives in internal/retention; this file keeps the daemon GC guard and
// invocation.

import (
	"fmt"
	"log"
	"time"

	"sandman/internal/retention"
)

// collectGarbageSafe is the evidence-preserving blob collection path. The
// caller's gated GC handler delegates here so the same reference policy as
// retention apply and gc --dry-run protects commit, branch, tag, journal,
// delivery, and job manifest/datum evidence. Ordinary GC deletes only
// unreferenced object-store blobs and never touches job records, manifests,
// logs, or artifacts.
func (d *daemon) collectGarbageSafe() error {
	if err := d.blobGCGuard(); err != nil {
		return err
	}
	d.cleanupExpiredUploads(time.Now().UTC())
	refs, err := d.retentionReferences()
	if err != nil {
		return err
	}
	set := retention.BuildReferences(refs)
	if n := set.JobEvidenceUnavailable(); n > 0 {
		return fmt.Errorf("refusing blob GC: %d job record(s) unreadable; lineage/manifest evidence may reference additional blobs", n)
	}
	if n := set.DispositionUnavailable(); n > 0 {
		return fmt.Errorf("refusing blob GC: %d disposition record(s) unreadable; producer evidence may reference additional blobs", n)
	}
	removed, err := retention.CollectGarbage(d.state, set)
	if err != nil {
		return err
	}
	log.Printf("garbage collection removed %d unreferenced objects", removed)
	return nil
}

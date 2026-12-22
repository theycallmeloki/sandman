package cli

// `sandman replication`: inspect local replication state, enroll pinned source
// peers, create scoped source grants, manage destination pull links, trigger
// bounded pull syncs, inspect revisions/imports, reset replica refs, and
// explicitly materialize verified revisions. See docs/guides/dataset-replication.md.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"sandman/client"
)

func newReplicationCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:           "replication",
		Short:         "pull, inspect, and materialize cross-installation dataset replicas",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	cmd.AddCommand(
		newReplicationStatusCmd(),
		newReplicationPeerCmd(),
		newReplicationGrantCmd(),
		newReplicationLinkCmd(),
		newReplicationRevisionCmd(),
		newReplicationImportCmd(),
		newReplicationTombstoneCmd(),
	)
	return cmd
}

func readReplicationJSONFile(file string, max int, v any) error {
	var (
		raw []byte
		err error
	)
	if file == "-" {
		raw, err = io.ReadAll(io.LimitReader(os.Stdin, int64(max)+1))
	} else {
		raw, err = os.ReadFile(file)
	}
	if err != nil {
		return err
	}
	if len(raw) > max {
		return fmt.Errorf("input exceeds %d bytes", max)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("decode %s: %w", file, err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return fmt.Errorf("input contains trailing data")
	}
	return nil
}

func newReplicationStatusCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "status",
		Short:         "show local installation id, peers, links, grants, replica counts",
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, asJSON, func() error {
				over, err := cliClient().ReplicationStatus()
				if err != nil {
					return fmt.Errorf("replication status: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.ReplicationSchemaVersion, over)
				}
				out := cmd.OutOrStdout()
				fmt.Fprintf(out, "installation %s\n", over.Installation.InstallationID)
				for _, k := range over.Installation.Keys {
					fmt.Fprintf(out, "  key %s %s %s\n", k.KeyID, k.Status, k.Fingerprint)
				}
				fmt.Fprintf(out, "peers %d links %d grants %d revisions %d imports %d storedBytes %d\n",
					len(over.Peers), len(over.Links), len(over.Grants), over.Revisions, over.Imports, over.StoredBytes)
				for _, p := range over.Peers {
					fmt.Fprintf(out, "  peer %s installation=%s endpoint=%s\n", p.PeerID, p.InstallationID, p.Endpoint)
				}
				for _, l := range over.Links {
					fmt.Fprintf(out, "  link %s enabled=%t peer=%s repos=%d\n", l.ID, l.Enabled, l.PeerInstallationID, len(l.Repos))
				}
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON replication overview")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newReplicationPeerCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "peer", Short: "enroll, inspect, and revoke pinned source peers"}
	cmd.AddCommand(newReplicationPeerEnrollCmd(), newReplicationPeerListCmd(), newReplicationPeerInspectCmd(), newReplicationPeerRevokeCmd())
	return cmd
}

func newReplicationPeerEnrollCmd() *cobra.Command {
	var asJSON bool
	var file string
	cmd := &cobra.Command{
		Use:           "enroll",
		Short:         "enroll a source peer from a pinned peer JSON file (out of band)",
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, asJSON, func() error {
				if strings.TrimSpace(file) == "" {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("replication peer enroll: -f <file> is required"), false)
				}
				var peer client.ReplicationPeer
				if err := readReplicationJSONFile(file, 1<<20, &peer); err != nil {
					return failProduct(cmd, asJSON, ErrorCodeValidation, 1, 0, fmt.Errorf("replication peer enroll: %w", err), false)
				}
				out, err := cliClient().EnrollReplicationPeer(peer)
				if err != nil {
					return fmt.Errorf("replication peer enroll: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.ReplicationSchemaVersion, out)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "enrolled peer %s installation=%s\n", out.PeerID, out.InstallationID)
				return nil
			})
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", "", "pinned peer JSON file (or - for stdin)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON peer record")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newReplicationPeerListCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "list",
		Short:         "list enrolled source peers",
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, asJSON, func() error {
				peers, err := cliClient().ListReplicationPeers()
				if err != nil {
					return fmt.Errorf("replication peer list: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.ReplicationSchemaVersion, peers)
				}
				rows := make([][]string, 0, len(peers))
				for _, p := range peers {
					state := "pinned"
					if p.RevokedAt != "" {
						state = "revoked"
					}
					rows = append(rows, []string{p.PeerID, p.InstallationID, p.Endpoint, state})
				}
				table([]string{"PEER", "INSTALLATION", "ENDPOINT", "STATE"}, rows)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON peer list")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newReplicationPeerInspectCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "inspect <peerId>",
		Short:         "inspect one enrolled peer and its pinned keys",
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				p, err := cliClient().GetReplicationPeer(args[0])
				if err != nil {
					return fmt.Errorf("replication peer inspect: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.ReplicationSchemaVersion, p)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "peer %s installation=%s endpoint=%s\n", p.PeerID, p.InstallationID, p.Endpoint)
				for _, k := range p.PinnedKeys {
					fmt.Fprintf(cmd.OutOrStdout(), "  key %s %s revoked=%t\n", k.KeyID, k.Fingerprint, k.Revoked)
				}
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON peer record")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newReplicationPeerRevokeCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "revoke <peerId>",
		Short:         "revoke a pinned source peer and its keys",
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				p, err := cliClient().RevokeReplicationPeer(args[0])
				if err != nil {
					return fmt.Errorf("replication peer revoke: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.ReplicationSchemaVersion, p)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "revoked peer %s\n", p.PeerID)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON peer record")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newReplicationGrantCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "grant", Short: "manage source-side scoped read-only peer grants"}
	cmd.AddCommand(newReplicationGrantCreateCmd(), newReplicationGrantListCmd(), newReplicationGrantDeleteCmd())
	return cmd
}

func newReplicationGrantCreateCmd() *cobra.Command {
	var asJSON bool
	var file string
	cmd := &cobra.Command{
		Use:           "create",
		Short:         "create a scoped source grant from JSON (token resolved from a source secret)",
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, asJSON, func() error {
				if strings.TrimSpace(file) == "" {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("replication grant create: -f <file> is required"), false)
				}
				var req client.ReplicationGrantRequest
				if err := readReplicationJSONFile(file, 1<<20, &req); err != nil {
					return failProduct(cmd, asJSON, ErrorCodeValidation, 1, 0, fmt.Errorf("replication grant create: %w", err), false)
				}
				out, err := cliClient().CreateReplicationGrant(req)
				if err != nil {
					return fmt.Errorf("replication grant create: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.ReplicationSchemaVersion, out)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "grant %s repos=%s\n", out.ID, strings.Join(out.Repos, ","))
				return nil
			})
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", "", "grant request JSON file (or - for stdin)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON grant metadata")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newReplicationGrantListCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "list",
		Short:         "list source-side grants (public metadata only)",
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, asJSON, func() error {
				grants, err := cliClient().ListReplicationGrants()
				if err != nil {
					return fmt.Errorf("replication grant list: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.ReplicationSchemaVersion, grants)
				}
				rows := make([][]string, 0, len(grants))
				for _, g := range grants {
					rows = append(rows, []string{g.ID, strings.Join(g.Repos, ","), g.TokenSecretRef, g.ExpiresAt})
				}
				table([]string{"GRANT", "REPOS", "SECRET_REF", "EXPIRES"}, rows)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON grant list")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newReplicationGrantDeleteCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "delete <grantId>",
		Short:         "revoke and delete a source-side grant",
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				if err := cliClient().DeleteReplicationGrant(args[0]); err != nil {
					return fmt.Errorf("replication grant delete: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.ReplicationSchemaVersion, map[string]string{"ok": "true", "id": args[0]})
				}
				fmt.Fprintf(cmd.OutOrStdout(), "deleted grant %s\n", args[0])
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit JSON result")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newReplicationLinkCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "link", Short: "manage destination pull links, sync, refs, and materialization"}
	cmd.AddCommand(
		newReplicationLinkCreateCmd(),
		newReplicationLinkListCmd(),
		newReplicationLinkInspectCmd(),
		newReplicationLinkEnableCmd(true),
		newReplicationLinkEnableCmd(false),
		newReplicationLinkSyncCmd(),
		newReplicationLinkStatusCmd(),
		newReplicationLinkResetRefCmd(),
		newReplicationLinkMaterializeCmd(),
	)
	return cmd
}

func newReplicationLinkCreateCmd() *cobra.Command {
	var asJSON bool
	var file string
	cmd := &cobra.Command{
		Use:           "create",
		Short:         "create a destination pull link from JSON",
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, asJSON, func() error {
				if strings.TrimSpace(file) == "" {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("replication link create: -f <file> is required"), false)
				}
				var link client.ReplicationLink
				if err := readReplicationJSONFile(file, 1<<20, &link); err != nil {
					return failProduct(cmd, asJSON, ErrorCodeValidation, 1, 0, fmt.Errorf("replication link create: %w", err), false)
				}
				out, err := cliClient().CreateReplicationLink(link)
				if err != nil {
					return fmt.Errorf("replication link create: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.ReplicationSchemaVersion, out)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "link %s enabled=%t repos=%d\n", out.ID, out.Enabled, len(out.Repos))
				return nil
			})
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", "", "link config JSON file (or - for stdin)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON link record")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newReplicationLinkListCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "list",
		Short:         "list destination pull links",
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, asJSON, func() error {
				links, err := cliClient().ListReplicationLinks()
				if err != nil {
					return fmt.Errorf("replication link list: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.ReplicationSchemaVersion, links)
				}
				rows := make([][]string, 0, len(links))
				for _, l := range links {
					rows = append(rows, []string{l.ID, l.PeerInstallationID, fmt.Sprintf("%t", l.Enabled), fmt.Sprintf("%d", len(l.Repos))})
				}
				table([]string{"LINK", "PEER_INSTALLATION", "ENABLED", "REPOS"}, rows)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON link list")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newReplicationLinkInspectCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "inspect <linkId>",
		Short:         "inspect one destination pull link",
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				l, err := cliClient().GetReplicationLink(args[0])
				if err != nil {
					return fmt.Errorf("replication link inspect: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.ReplicationSchemaVersion, l)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "link %s enabled=%t direction=%s peer=%s\n", l.ID, l.Enabled, l.Direction, l.PeerInstallationID)
				for _, m := range l.Repos {
					fmt.Fprintf(cmd.OutOrStdout(), "  repo %s -> replica %s refs=%s followBranch=%t evidence=%s\n",
						m.SourceRepo, m.Replica, strings.Join(m.Refs, ","), m.FollowBranch, strings.Join(m.Evidence, ","))
				}
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON link record")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newReplicationLinkEnableCmd(enabled bool) *cobra.Command {
	var asJSON bool
	verb := "disable"
	if enabled {
		verb = "enable"
	}
	cmd := &cobra.Command{
		Use:           verb + " <linkId>",
		Short:         verb + " a destination pull link",
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				l, err := cliClient().SetReplicationLinkEnabled(args[0], enabled)
				if err != nil {
					return fmt.Errorf("replication link %s: %w", verb, err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.ReplicationSchemaVersion, l)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "link %s enabled=%t\n", l.ID, l.Enabled)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON link record")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func renderReplicationSyncResult(w io.Writer, res client.ReplicationSyncResult) {
	for _, r := range res.Repos {
		fmt.Fprintf(w, "repo %s -> replica %s status=%s sequence=%d commits=%d blobsFetched=%d reused=%d bytes=%d evidence=%d replayed=%t stale=%t\n",
			r.SourceRepo, r.Replica, r.Status, r.Sequence, r.CommitsApplied, r.BlobsFetched, r.BlobsReused, r.BytesFetched, r.EvidenceCount, r.Replayed, r.Stale)
		for _, d := range r.Divergences {
			fmt.Fprintf(w, "  divergence %s code=%s expected=%s observed=%s\n", d.Ref, d.Code, d.Expected, d.Observed)
		}
		for _, g := range r.Gaps {
			fmt.Fprintf(w, "  gap %s %s\n", g.Code, g.Subject)
		}
		for _, t := range r.Tombstones {
			fmt.Fprintf(w, "  tombstone %s\n", t)
		}
	}
}

func newReplicationLinkSyncCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "sync <linkId>",
		Short:         "trigger one bounded destination-initiated pull sync",
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				res, err := cliClient().SyncReplicationLink(args[0])
				if err != nil {
					return fmt.Errorf("replication link sync: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.ReplicationSchemaVersion, res)
				}
				renderReplicationSyncResult(cmd.OutOrStdout(), res)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON sync result")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newReplicationLinkStatusCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "status <linkId>",
		Short:         "show cursor, divergence, tombstone, and storage state for a link",
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				st, err := cliClient().ReplicationLinkStatus(args[0])
				if err != nil {
					return fmt.Errorf("replication link status: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.ReplicationSchemaVersion, st)
				}
				out := cmd.OutOrStdout()
				fmt.Fprintf(out, "link %s enabled=%t revisions=%d storedBytes=%d\n", st.Link.ID, st.Link.Enabled, st.Revisions, st.StoredBytes)
				for _, c := range st.Cursors {
					fmt.Fprintf(out, "  cursor repo=%s replica=%s sequence=%d digest=%s lastSuccess=%s error=%s\n",
						c.SourceRepo, c.Replica, c.LastSequence, c.LastManifestDigest, c.LastSuccessfulAt, c.LastErrorCode)
				}
				for _, r := range st.Refs {
					fmt.Fprintf(out, "  ref %s head=%s status=%s followBranch=%t %s\n", r.Ref, r.Head, r.Status, r.FollowBranch, r.Detail)
				}
				for _, t := range st.Tombstones {
					fmt.Fprintf(out, "  tombstone %s repo=%s target=%s/%s state=%s\n", t.TombstoneID, t.Repo, t.Target.Kind, t.Target.Name+t.Target.Commit, t.ApplyState)
				}
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON link status")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newReplicationLinkResetRefCmd() *cobra.Command {
	var asJSON bool
	var sourceRepo, ref, expected, head string
	cmd := &cobra.Command{
		Use:           "reset-ref <linkId>",
		Short:         "explicitly CAS-reset a replica ref to a verified revision",
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				if sourceRepo == "" || ref == "" {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("replication link reset-ref: --source-repo and --ref are required"), false)
				}
				st, err := cliClient().ResetReplicationRef(args[0], client.ReplicationRefResetRequest{
					SourceRepo: sourceRepo, Ref: ref, ExpectedHead: expected, Head: head,
				})
				if err != nil {
					return fmt.Errorf("replication link reset-ref: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.ReplicationSchemaVersion, st)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "ref %s head=%s status=%s\n", st.Ref, st.Head, st.Status)
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&sourceRepo, "source-repo", "", "mapped source repository name")
	cmd.Flags().StringVar(&ref, "ref", "", "ref name")
	cmd.Flags().StringVar(&expected, "expected-head", "", "expected current observed replica head (CAS)")
	cmd.Flags().StringVar(&head, "head", "", "new replica head commit id (empty clears)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON replica ref state")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newReplicationLinkMaterializeCmd() *cobra.Command {
	var asJSON bool
	var sourceRepo, commit, targetRepo, targetBranch, key, expectedHead string
	cmd := &cobra.Command{
		Use:           "materialize <linkId>",
		Short:         "explicitly materialize a verified replica revision as a new local commit",
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				if sourceRepo == "" || commit == "" || targetRepo == "" || key == "" {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("replication link materialize: --source-repo, --commit, --target-repo, and --key are required"), false)
				}
				imp, err := cliClient().MaterializeReplication(args[0], client.ReplicationMaterializeRequest{
					SourceRepo: sourceRepo, Commit: commit, TargetRepo: targetRepo, TargetBranch: targetBranch,
					IdempotencyKey: key, ExpectedTargetHead: expectedHead,
				})
				if err != nil {
					return fmt.Errorf("replication link materialize: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.ReplicationSchemaVersion, imp)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "materialized import=%s local=%s@%s commit=%s validation=%s replayed=%t\n",
					imp.ImportID, imp.LocalRepo, imp.LocalBranch, imp.LocalCommit, imp.Validation.Outcome, imp.Replayed)
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&sourceRepo, "source-repo", "", "mapped source repository name")
	cmd.Flags().StringVar(&commit, "commit", "", "origin 16-hex commit id to materialize")
	cmd.Flags().StringVar(&targetRepo, "target-repo", "", "local target repository")
	cmd.Flags().StringVar(&targetBranch, "target-branch", "master", "local target branch")
	cmd.Flags().StringVar(&key, "key", "", "idempotency key for the materialization")
	cmd.Flags().StringVar(&expectedHead, "expected-head", "", "optional expected local target branch head")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON provenance sidecar")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newReplicationRevisionCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "revision", Short: "inspect origin-qualified replica revisions"}
	cmd.AddCommand(newReplicationRevisionGetCmd(), newReplicationRevisionListCmd())
	return cmd
}

func newReplicationRevisionGetCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "get <replica:origin/repo@commit>",
		Short:         "inspect one origin-qualified replica revision",
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				origin, repo, commit, err := client.ParseReplicationRevisionArg(args[0])
				if err != nil {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("replication revision get: %w", err), false)
				}
				rev, err := cliClient().GetReplicationRevision(origin, repo, commit)
				if err != nil {
					return fmt.Errorf("replication revision get: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.ReplicationSchemaVersion, rev)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "revision %s status=%s complete=%t recordDigest=%s viewDigest=%s tombstoned=%t\n",
					client.FormatReplicationRevisionArg(rev.OriginInstallationID, rev.Repo, rev.Commit), rev.Status, rev.Complete, rev.RecordDigest, rev.ViewDigest, rev.Tombstoned)
				for _, g := range rev.Gaps {
					fmt.Fprintf(cmd.OutOrStdout(), "  gap %s %s\n", g.Code, g.Subject)
				}
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON revision record")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newReplicationRevisionListCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "list <origin> <repo>",
		Short:         "list replica revisions for an origin repository",
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(2)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				revs, err := cliClient().ListReplicationRevisions(args[0], args[1])
				if err != nil {
					return fmt.Errorf("replication revision list: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.ReplicationSchemaVersion, revs)
				}
				rows := make([][]string, 0, len(revs))
				for _, r := range revs {
					rows = append(rows, []string{r.Commit, r.Status, fmt.Sprintf("%t", r.Complete), r.RecordDigest, r.ViewDigest})
				}
				table([]string{"COMMIT", "STATUS", "COMPLETE", "RECORD_DIGEST", "VIEW_DIGEST"}, rows)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON revision list")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newReplicationImportCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "import", Short: "inspect materialization provenance sidecars"}
	cmd.AddCommand(newReplicationImportGetCmd())
	return cmd
}

func newReplicationImportGetCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "get <importId>",
		Short:         "inspect one materialization provenance sidecar",
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				imp, err := cliClient().GetReplicationImport(args[0])
				if err != nil {
					return fmt.Errorf("replication import get: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.ReplicationSchemaVersion, imp)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "import %s local=%s@%s commit=%s source=%s/%s@%s validation=%s\n",
					imp.ImportID, imp.LocalRepo, imp.LocalBranch, imp.LocalCommit,
					imp.Source.OriginInstallationID, imp.Source.Repo, imp.Source.Commit, imp.Validation.Outcome)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON import sidecar")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newReplicationTombstoneCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "tombstone", Short: "create and list signed replica retirement tombstones"}
	cmd.AddCommand(newReplicationTombstoneCreateCmd(), newReplicationTombstoneListCmd())
	return cmd
}

func newReplicationTombstoneCreateCmd() *cobra.Command {
	var asJSON bool
	var repo, targetKind, targetName, targetCommit, reason string
	cmd := &cobra.Command{
		Use:           "create",
		Short:         "create a signed source-side tombstone for a repo/ref/commit/tag",
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, asJSON, func() error {
				if repo == "" || targetKind == "" || reason == "" {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("replication tombstone create: --repo, --target-kind, and --reason are required"), false)
				}
				if targetKind == "commit" && targetCommit == "" {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("replication tombstone create: --target-commit is required for commit targets"), false)
				}
				if (targetKind == "ref" || targetKind == "tag") && targetName == "" {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("replication tombstone create: --target-name is required for ref/tag targets"), false)
				}
				out, err := cliClient().CreateReplicationTombstone(client.ReplicationTombstone{
					Repo:   repo,
					Target: client.ReplicationTombstoneTarget{Kind: targetKind, Name: targetName, Commit: targetCommit},
					Reason: reason,
				})
				if err != nil {
					return fmt.Errorf("replication tombstone create: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.ReplicationSchemaVersion, out)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "tombstone %s origin=%s repo=%s target=%s/%s sequence=%d\n",
					out.TombstoneID, out.OriginInstallationID, out.Repo, out.Target.Kind, out.Target.Name+out.Target.Commit, out.Sequence)
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&repo, "repo", "", "source repository")
	cmd.Flags().StringVar(&targetKind, "target-kind", "", "target kind: ref, commit, or tag")
	cmd.Flags().StringVar(&targetName, "target-name", "", "target ref/tag name")
	cmd.Flags().StringVar(&targetCommit, "target-commit", "", "target 16-hex commit id")
	cmd.Flags().StringVar(&reason, "reason", "", "operator reason")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON tombstone record")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newReplicationTombstoneListCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "list",
		Short:         "list local source- and destination-side tombstones",
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, asJSON, func() error {
				list, err := cliClient().ListReplicationTombstones()
				if err != nil {
					return fmt.Errorf("replication tombstone list: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.ReplicationSchemaVersion, list)
				}
				rows := make([][]string, 0, len(list))
				for _, t := range list {
					rows = append(rows, []string{t.TombstoneID, t.OriginInstallationID, t.Repo, t.Target.Kind + "/" + t.Target.Name + t.Target.Commit, t.ApplyState})
				}
				table([]string{"TOMBSTONE", "ORIGIN", "REPO", "TARGET", "STATE"}, rows)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON tombstone list")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

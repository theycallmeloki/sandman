package cli

import (
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/mattn/go-runewidth"
	"github.com/spf13/cobra"
	"sandman/client"
)

// newArtifactsCmd is `sandman artifacts <job-id>`: list a job's durable
// artifact manifest with each entry's path, size, digest, content type,
// and live availability. The manifest is the source of truth; availability
// is derived by the server from the content-addressed blob store.
func newArtifactsCmd() *cobra.Command {
	var asJSON bool
	var limit, offset, page int
	cmd := &cobra.Command{
		Use:     "artifacts <job-id>",
		Aliases: []string{"artifact"},
		Short:   "list a job's captured artifacts with sizes, digests, and availability",
		Long: `List a job's captured artifacts from its durable manifest.

The listing shows each artifact's relative path, size, SHA-256 digest,
content type, and whether its content is still stored. Unavailable or
expired artifacts stay listed and are marked unavailable, so the manifest
never silently shrinks.

Listing is bounded by default (--limit 100). Use --offset or --page to
walk later pages, or --limit 0 to list every artifact. --json emits the
manifest fields plus pagination metadata (total, offset, limit, hasMore,
nextOffset).`,
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		Run: func(c *cobra.Command, args []string) {
			if limit < 0 {
				abortProduct(c, asJSON, ErrorCodeUsage, 2, 0, "artifacts: --limit must not be negative")
				return
			}
			if offset < 0 {
				abortProduct(c, asJSON, ErrorCodeUsage, 2, 0, "artifacts: --offset must not be negative")
				return
			}
			if c.Flags().Changed("page") {
				if c.Flags().Changed("offset") {
					abortProduct(c, asJSON, ErrorCodeUsage, 2, 0, "artifacts: --page and --offset are mutually exclusive")
					return
				}
				if page < 0 {
					abortProduct(c, asJSON, ErrorCodeUsage, 2, 0, "artifacts: --page must not be negative")
					return
				}
				if page > 0 && limit == 0 {
					abortProduct(c, asJSON, ErrorCodeUsage, 2, 0, "artifacts: --page requires a positive --limit")
					return
				}
				offset = page * limit
			}
			listing, err := cliClient().ListJobArtifactsPage(args[0], limit, offset)
			if err != nil {
				abortProductErr(c, "artifacts", err, "", asJSON)
				return
			}
			out := c.OutOrStdout()
			if asJSON {
				if err := writeVersionedJSON(out, client.ArtifactSchemaVersion, listing); err != nil {
					abortProduct(c, asJSON, ErrorCodeOperation, 1, 0, "artifacts: encode JSON report: "+err.Error())
					return
				}
				return
			}
			printArtifactListing(out, listing)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit JSON instead of a table")
	cmd.Flags().IntVar(&limit, "limit", 100, "maximum artifacts to list (0 = all)")
	cmd.Flags().IntVar(&offset, "offset", 0, "number of artifacts to skip")
	cmd.Flags().IntVar(&page, "page", 0, "zero-based page index (with --limit)")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func artifactAvailabilityLabel(a client.JobArtifact) string {
	switch a.Availability {
	case client.ArtifactAvailabilityAvailable:
		return "available"
	case client.ArtifactAvailabilityUnavailable:
		if a.AvailabilityReason != "" {
			return "unavailable (" + a.AvailabilityReason + ")"
		}
		return "unavailable"
	default:
		return "unknown"
	}
}

// writeArtifactTable renders an aligned table to w without consulting the
// process terminal, so command tests capture the same rows as stdout.
func writeArtifactTable(w io.Writer, header []string, rows [][]string) {
	widths := make([]int, len(header))
	for i, h := range header {
		widths[i] = runewidth.StringWidth(h)
	}
	for _, row := range rows {
		for i := range widths {
			if i < len(row) {
				widths[i] = max(widths[i], runewidth.StringWidth(row[i]))
			}
		}
	}
	writeRow := func(row []string) {
		for i, width := range widths {
			if i > 0 {
				fmt.Fprintf(w, "%s", "  ")
			}
			value := ""
			if i < len(row) {
				value = row[i]
			}
			fmt.Fprintf(w, "%s", value)
			if i < len(widths)-1 {
				fmt.Fprintf(w, "%s", strings.Repeat(" ", max(0, width-runewidth.StringWidth(value))))
			}
		}
		fmt.Fprintf(w, "\n")
	}
	writeRow(header)
	for _, row := range rows {
		writeRow(row)
	}
}

func printArtifactListing(w io.Writer, listing client.JobArtifactsPage) {
	rows := make([][]string, 0, len(listing.Artifacts))
	for _, a := range listing.Artifacts {
		size := HumanSize(uint64(a.Size))
		if a.Size < 0 {
			size = strconv.FormatInt(a.Size, 10)
		}
		ct := a.ContentType
		if ct == "" {
			ct = "-"
		}
		rows = append(rows, []string{a.Path, size, a.Digest, ct, artifactAvailabilityLabel(a)})
	}
	if len(rows) == 0 {
		fmt.Fprintf(w, "no artifacts\n")
		return
	}
	writeArtifactTable(w, []string{"PATH", "SIZE", "DIGEST", "TYPE", "AVAILABILITY"}, rows)
	shownStart := listing.Offset + 1
	shownEnd := listing.Offset + len(listing.Artifacts)
	if shownEnd > listing.Total {
		shownEnd = listing.Total
	}
	if listing.Offset > 0 || listing.HasMore || shownEnd < listing.Total {
		fmt.Fprintf(w, "showing %d-%d of %d artifacts\n", shownStart, shownEnd, listing.Total)
		if listing.NextOffset != nil {
			fmt.Fprintf(w, "next page: --offset %d\n", *listing.NextOffset)
		}
	}
}

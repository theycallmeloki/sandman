package cli

// Transfer verbs: put / get / ls / cat — the cp/less-style face of the
// data plane. `file` keeps its explicit subcommand surface (file
// put/get/list/... ) for parity with the reference; these verbs are the
// ergonomic entry points: cp-like argument order, whole-directory
// transfers, download-to-file, progress on payloads over a megabyte.
// Progress goes to stderr and only when stderr is a terminal, so stdout
// stays clean for scripts and data piping.

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"sandman/client"
	"sandman/internal/store"
)

// progressMin is the payload size below which no transfer progress is
// shown (a megabyte finishes too fast to matter).
const progressMin = 1 << 20

// progressOn reports whether a transfer of size bytes should display
// progress: stderr must be a terminal and the payload must exceed the
// progress floor.
func progressOn(size int64, noProgress bool) (*os.File, bool) {
	if noProgress || size < progressMin || !term.IsTerminal(int(os.Stderr.Fd())) {
		return nil, false
	}
	return os.Stderr, true
}

// countingWriter wraps a download destination the same way.
type countingWriter struct {
	w     io.Writer
	n     int64
	total int64
	out   *os.File
	last  time.Time
}

func (c *countingWriter) Write(b []byte) (int, error) {
	n, err := c.w.Write(b)
	c.n += int64(n)
	if c.out != nil && c.total > 0 && time.Since(c.last) > 100*time.Millisecond {
		c.last = time.Now()
		fmt.Fprintf(c.out, "\r  down %s / %s", HumanSize(uint64(c.n)), HumanSize(uint64(c.total)))
	}
	return n, err
}

// progressDone clears a progress line; a no-op when none was shown.
func progressDone(out *os.File) {
	if out != nil {
		_, _ = fmt.Fprintln(out)
	}
}

// joinPath joins a repo-path prefix with a relative path: the destination
// for one walked/listed file. path.Join cleans "."/".." and redundant
// separators; the result is repo-relative with no leading "./".
func joinPath(prefix, rel string) string {
	return strings.TrimPrefix(path.Join(prefix, rel), "./")
}

// ---- put ----

// putOptions are the streaming upload controls exposed by `put`.
type putOptions struct {
	resumable     bool
	sha256        string
	chunkSize     int64
	maxRate       int64
	concurrency   int
	finishTimeout time.Duration
	jsonOut       bool
	out           io.Writer
	client        *client.Client
}

func putCmd() *cobra.Command {
	var append_, noProgress bool
	var opts putOptions
	cmd := &cobra.Command{
		Use:   "put [flags] <src>... <repo[@branch][:path]>",
		Short: "upload local files to a repo (cp-like; directories upload recursively)",
		Long: `Upload local files into a repository, cp-style: sources first,
destination last.

  sandman put data.csv in@master:data.csv         single file
  sandman put - data.json < data.json            stdin
  sandman put dataset/ in@master:dataset         a whole tree
  sandman put a.csv b.csv in@master:data/        files into data/
  sandman put f.csv <commit-id>:f.csv            write into an open commit

A branch destination starts one commit holding every file of the
transfer and finishes it (the branch head advances); a commit-id
destination writes into that open commit without finishing — the
explicit commit flow. A plain put replaces content at each destination
path (cp semantics); --append grows accumulated content instead.`,
		Args: cobra.MinimumNArgs(2),
		Run: func(cmd *cobra.Command, args []string) {
			c := commandClientForContext(cmd, opts.jsonOut)
			if c == nil {
				return
			}
			opts.client = c
			srcs, dst := args[:len(args)-1], args[len(args)-1]
			putRunOpts(srcs, dst, append_, noProgress, "put", opts)
		},
	}
	cmd.Flags().BoolVarP(&append_, "append", "a", false, "append to content accumulated at each destination path")
	cmd.Flags().BoolVar(&noProgress, "no-progress", false, "disable the transfer progress display")
	cmd.Flags().BoolVar(&opts.resumable, "resumable", false, "upload via a resumable chunked session (local files only)")
	cmd.Flags().StringVar(&opts.sha256, "sha256", "", "verify the uploaded content against this expected SHA-256 digest")
	cmd.Flags().Int64Var(&opts.chunkSize, "chunk-size", 0, "resumable chunk size in bytes (default 4 MiB)")
	cmd.Flags().Int64Var(&opts.maxRate, "max-rate", 0, "bandwidth limit in bytes per second (0 = unlimited)")
	cmd.Flags().IntVar(&opts.concurrency, "concurrency", 1, "maximum concurrent file uploads (1..256)")
	cmd.Flags().DurationVar(&opts.finishTimeout, "finish-timeout", client.DefaultFinishTimeout, "maximum time to wait for the commit finish request (large trees can take minutes)")
	cmd.Flags().BoolVar(&opts.jsonOut, "json", false, "emit a stable JSON upload result document")
	attachProjectContextFlags(cmd)
	opts.out = cmd.OutOrStdout()
	return cmd
}

// putRun is the shared upload: `file put <ref> <src>` (reference order)
// and `put <src>... <ref>` (cp order) both land here.
func putRun(srcs []string, dst string, append_, noProgress bool, verb string) {
	putRunOpts(srcs, dst, append_, noProgress, verb, putOptions{concurrency: 1, finishTimeout: client.DefaultFinishTimeout})
}

func putRunOpts(srcs []string, dst string, append_, noProgress bool, verb string, opts putOptions) {
	if opts.maxRate < 0 {
		die(fmt.Sprintf("%s: --max-rate must not be negative", verb), 2)
	}
	if opts.concurrency < 1 || opts.concurrency > 256 {
		die(fmt.Sprintf("%s: --concurrency must be between 1 and 256", verb), 2)
	}
	if opts.finishTimeout <= 0 {
		die(fmt.Sprintf("%s: --finish-timeout must be positive", verb), 2)
	}
	if opts.out == nil {
		opts.out = os.Stdout
	}
	if opts.jsonOut {
		noProgress = true
	}
	if opts.resumable {
		for _, src := range srcs {
			if src == "-" {
				die(fmt.Sprintf("%s: --resumable requires a local file, not stdin", verb), 2)
			}
		}
	}
	c := opts.client
	if c == nil {
		c = cliClient()
	}
	repo, branch, dstPath := "", "", ""
	// a bare commit-id destination (<commit-id>:path) writes into that
	// open commit; the repo is derived from the commit itself
	if !strings.Contains(dst, "@") {
		if cid, p, ok := strings.Cut(dst, ":"); ok && store.IsCommitID(cid) {
			cm, err := c.InspectCommit(cid)
			if err != nil {
				dieErr(verb, err, "")
			}
			repo, branch, dstPath = cm.Repo, cid, p
		}
	}
	if repo == "" {
		var err error
		repo, branch, dstPath, err = parseRef(dst)
		if err != nil {
			die(err.Error(), 2)
		}
	}
	if _, err := c.InspectRepo(repo); err != nil {
		dieErr(verb, err, fmt.Sprintf("create it with: sandman repo create %s", repo))
	}

	// enumerate the local sources before any commit exists, so a broken
	// source fails the transfer without leaving an open commit behind
	type upload struct{ local, target string }
	var ups []upload
	for _, src := range srcs {
		if src == "-" {
			if dstPath == "" {
				die(fmt.Sprintf("%s: stdin needs a destination path (repo@branch:path)", verb), 2)
			}
			ups = append(ups, upload{local: "-", target: dstPath})
			continue
		}
		fi, err := os.Stat(src)
		if err != nil {
			dieErr(verb, err, "")
		}
		if fi.IsDir() {
			err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
				if err != nil {
					return err
				}
				if d.IsDir() {
					return nil
				}
				rel, err := filepath.Rel(src, p)
				if err != nil {
					return err
				}
				ups = append(ups, upload{local: p, target: joinPath(dstPath, filepath.ToSlash(rel))})
				return nil
			})
			if err != nil {
				dieErr(verb, err, "")
			}
			continue
		}
		if dstPath == "" {
			die(fmt.Sprintf("%s: destination path required for a file (repo@branch:path)", verb), 2)
		}
		target := dstPath
		if strings.HasSuffix(dstPath, "/") {
			target = joinPath(dstPath, filepath.Base(src))
		}
		ups = append(ups, upload{local: src, target: target})
	}
	if len(ups) == 0 {
		die(fmt.Sprintf("%s: no files to upload", verb), 1)
	}

	// resolve the write target: a commit id writes into that open commit
	// (the explicit flow); a branch starts one commit for the transfer
	explicit := store.IsCommitID(branch)
	cmID := branch
	cleanup := func() {}
	if explicit {
		cm, err := c.InspectCommit(branch)
		if err != nil {
			dieErr(verb, err, "")
		}
		if cm.Repo != repo {
			die(fmt.Sprintf("%s: commit %s is in repo %s, not %s", verb, branch, cm.Repo, repo), 1)
		}
		if cm.Finished {
			die(fmt.Sprintf("%s: commit %s is finished; start a new commit to write", verb, branch), 1)
		}
	} else {
		cm, err := c.StartCommit(repo, branch, "")
		if err != nil {
			dieErr(verb, err, "")
		}
		cmID = cm.ID
		// a failed upload before finish must not leave an open commit on
		// the branch; a failed finish is different (see below) and is never
		// compensated by deleting the uploaded commit
		cleanup = func() {
			if err := c.DeleteCommit(cmID); err == nil {
				fmt.Fprintf(os.Stderr, "%s: upload failed, commit %s discarded\n", verb, cmID)
			} else {
				fmt.Fprintf(os.Stderr, "%s: upload failed, open commit %s preserved (delete failed: %v); remove it with `sandman commit delete %s`\n", verb, cmID, err, cmID)
			}
		}
	}

	fail := func(err error) {
		cleanup()
		dieErr(verb, err, "")
	}
	type uploadResult struct {
		Path     string `json:"path"`
		Size     int64  `json:"size"`
		SHA256   string `json:"sha256,omitempty"`
		UploadID string `json:"uploadId,omitempty"`
	}
	uploadOne := func(u upload, showProgress bool) (uploadResult, error) {
		var r io.Reader
		var seeker io.ReadSeeker
		var size int64
		var sizeKnown bool
		closeSrc := func() {}
		if u.local == "-" {
			r = os.Stdin
		} else {
			f, err := os.Open(u.local)
			if err != nil {
				return uploadResult{}, err
			}
			closeSrc = func() { f.Close() }
			fi, err := f.Stat()
			if err != nil {
				closeSrc()
				return uploadResult{}, err
			}
			size, sizeKnown = fi.Size(), true
			r, seeker = f, f
		}
		defer closeSrc()
		out, on := progressOn(size, noProgress)
		if !showProgress {
			out, on = nil, false
		}
		lastPrint := time.Time{}
		progress := func(sent, total int64) {
			if !on || total <= 0 {
				return
			}
			if time.Since(lastPrint) > 100*time.Millisecond {
				lastPrint = time.Now()
				fmt.Fprintf(out, "\r  up %s / %s", HumanSize(uint64(sent)), HumanSize(uint64(total)))
			}
		}
		streamOpts := &client.StreamUploadOptions{
			Append:            append_,
			SHA256:            opts.sha256,
			Progress:          progress,
			ChunkSize:         opts.chunkSize,
			MaxBytesPerSecond: opts.maxRate,
		}
		if sizeKnown {
			streamOpts.Size = &size
		}
		var res *client.UploadResult
		var err error
		if opts.resumable {
			res, err = c.PutFileResumable(cmID, u.target, seeker, streamOpts)
		} else {
			res, err = c.StreamUpload(cmID, u.target, r, streamOpts)
		}
		progressDone(out)
		if err != nil {
			return uploadResult{}, err
		}
		n := size
		if res != nil {
			n = res.Size
		}
		result := uploadResult{Path: u.target, Size: n}
		if res != nil {
			result.SHA256 = res.SHA256
			result.UploadID = res.UploadID
		}
		return result, nil
	}
	results := make([]uploadResult, len(ups))
	if opts.concurrency > 1 && len(ups) > 1 {
		jobs := make(chan int)
		var wg sync.WaitGroup
		var errMu sync.Mutex
		var firstErr error
		workers := opts.concurrency
		if workers > len(ups) {
			workers = len(ups)
		}
		for range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for idx := range jobs {
					result, err := uploadOne(ups[idx], false)
					if err != nil {
						errMu.Lock()
						if firstErr == nil {
							firstErr = err
						}
						errMu.Unlock()
						continue
					}
					results[idx] = result
				}
			}()
		}
		for i := range ups {
			jobs <- i
		}
		close(jobs)
		wg.Wait()
		if firstErr != nil {
			fail(firstErr)
		}
	} else {
		for i, u := range ups {
			result, err := uploadOne(u, true)
			if err != nil {
				fail(err)
			}
			results[i] = result
		}
	}
	if !explicit {
		if _, err := c.FinishCommitWithTimeout(cmID, "", false, opts.finishTimeout); err != nil {
			// Never delete the commit on a finish failure: a client timeout
			// can leave the daemon still finalizing it, and the uploaded
			// data is preserved and finishable through the explicit flow.
			dieFinishErr(verb, cmID, err)
		}
		// The revision is published; later output errors must not trigger
		// the upload-failure cleanup path on a finished commit.
		cleanup = func() {}
	}
	if opts.jsonOut {
		doc := struct {
			SchemaVersion int            `json:"schemaVersion"`
			Commit        string         `json:"commit"`
			Finished      bool           `json:"finished"`
			Uploads       []uploadResult `json:"uploads"`
		}{
			SchemaVersion: 1,
			Commit:        cmID,
			Finished:      !explicit,
			Uploads:       results,
		}
		if err := writeVersionedJSON(opts.out, 1, doc); err != nil {
			fail(err)
		}
		return
	}
	for i, u := range ups {
		result := results[i]
		fmt.Fprintf(opts.out, "wrote %s@%s:%s (%s, commit %s)\n", repo, branch, u.target, HumanSize(uint64(result.Size)), cmID)
	}
}

// ---- get ----

func getCmd() *cobra.Command {
	var output string
	var noProgress bool
	parent := &cobra.Command{
		Use:   "get [flags] <repo[@branch][:path]>",
		Short: "fetch files from a repo (stdout, or -o to a file or directory)",
		Long: `Fetch a file from a commit, cp/less-style. Without -o the content
goes to stdout (pipe it anywhere); with -o it lands in a file or — for
a directory or a glob — a whole tree:

  sandman get in@master:data.csv                    stdout
  sandman get in@master:data.csv -o data.csv        to a file
  sandman get in@master:dataset -o out/             a whole directory
  sandman get in@master:data/*.csv -o out/          a glob of files
  sandman get in@master -o snap/                    the whole repo

A directory destination (trailing slash) keeps the file's base name;
a tree download strips the requested prefix from each path.`,
		Args: cobra.ExactArgs(1),
		Run: func(cmd *cobra.Command, args []string) {
			c := commandClientForContext(cmd, false)
			if c == nil {
				return
			}
			getRun(c, args[0], output, noProgress, "get")
		},
	}
	parent.Flags().StringVarP(&output, "output", "o", "", "write to this file or directory (default: stdout)")
	parent.Flags().BoolVar(&noProgress, "no-progress", false, "disable the transfer progress display")
	attachProjectContextFlags(parent)
	parent.AddCommand(fileGetCmd())
	return parent
}

// fileGetCmd is the reference's `get file <ref>` / `file get <ref>`:
// identical resolution, kept as subcommands for parity.
func fileGetCmd() *cobra.Command {
	var output string
	var noProgress bool
	cmd := &cobra.Command{
		Use:   "file <repo@branch:path>",
		Short: "fetch a file from a commit (same as `get` without -o)",
		Args:  cobra.ExactArgs(1),
		Run: func(_ *cobra.Command, args []string) {
			getRun(cliClient(), args[0], output, noProgress, "get file")
		},
	}
	cmd.Flags().StringVarP(&output, "output", "o", "", "write to this file or directory (default: stdout)")
	cmd.Flags().BoolVar(&noProgress, "no-progress", false, "disable the transfer progress display")
	return cmd
}

// getRun resolves ref and downloads: stdout for a single file, or -o a
// file/dir/tree per the rules in get's help.
func getRun(c *client.Client, ref, output string, noProgress bool, verb string) {
	repo, branch, p, err := parseRef(ref)
	if err != nil {
		die(err.Error(), 2)
	}
	if repo == "" {
		die(fmt.Sprintf("%s: invalid ref %q", verb, ref), 2)
	}
	head, err := resolveCommitRef(c, repo, branch)
	if err != nil {
		dieErr(verb, err, "")
	}

	if p == "" {
		// whole-repo download: every file at the head into -o DIR
		if output == "" {
			die(fmt.Sprintf("%s: downloading a whole repo needs -o DIR", verb), 2)
		}
		files, err := c.ListFiles(head)
		if err != nil {
			dieErr(verb, err, "")
		}
		for _, f := range files {
			downloadOne(c, head, f, filepath.Join(output, f.Path), noProgress, verb)
		}
		return
	}

	// classify the target: a directory (files under p/), a glob, or a
	// single file. The directory probe is exact: p/* only matches files
	// actually under p (the listing API accepts prefix patterns only).
	// A glob argument is never a directory.
	under, err := c.ListFilesGlob(head, listingGlob(p+"/"))
	if err != nil {
		dieErr(verb, err, "")
	}
	if !strings.Contains(p, "*") && (strings.HasSuffix(p, "/") || len(under) > 0) {
		if output == "" {
			die(fmt.Sprintf("%s: downloading a directory needs -o DIR", verb), 2)
		}
		prefix := strings.TrimSuffix(p, "/")
		for _, f := range under {
			rel := strings.TrimPrefix(strings.TrimPrefix(f.Path, prefix), "/")
			downloadOne(c, head, f, filepath.Join(output, rel), noProgress, verb)
		}
		return
	}

	matches, err := c.ListFilesGlob(head, listingGlob(p))
	if err != nil {
		dieErr(verb, err, "")
	}
	switch {
	case len(matches) == 0:
		die(fmt.Sprintf("%s: %s not found", verb, ref), 1)
	case len(matches) == 1:
		dest := output
		if dest == "" {
			if _, err := c.FetchFileTo(os.Stdout, head, matches[0].Path, false, 0); err != nil {
				dieErr(verb, err, "")
			}
			return
		}
		if strings.HasSuffix(dest, "/") || dirExists(dest) {
			dest = filepath.Join(dest, filepath.Base(matches[0].Path))
		}
		downloadOne(c, head, matches[0], dest, noProgress, verb)
	default:
		if output == "" {
			die(fmt.Sprintf("%s: %s matches %d files — use -o DIR to download them", verb, ref, len(matches)), 1)
		}
		// glob: strip the literal prefix before the first "*"
		prefix := p[:strings.Index(p, "*")]
		prefix = strings.TrimSuffix(prefix, "/")
		for _, f := range matches {
			rel := strings.TrimPrefix(strings.TrimPrefix(f.Path, prefix), "/")
			downloadOne(c, head, f, filepath.Join(output, rel), noProgress, verb)
		}
	}
}

// downloadOne streams one file from a commit to dest, showing progress on
// stderr for payloads over the floor. A failed download removes the
// partial file so it never looks complete.
func downloadOne(c *client.Client, head string, f client.FileInfo, dest string, noProgress bool, verb string) {
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		dieErr(verb, err, "")
	}
	of, err := os.Create(dest)
	if err != nil {
		dieErr(verb, err, "")
	}
	out, on := progressOn(int64(f.Size), noProgress)
	var w io.Writer = of
	if on {
		w = &countingWriter{w: of, total: int64(f.Size), out: out}
	}
	_, err = c.FetchFileTo(w, head, f.Path, false, 0)
	progressDone(out)
	cerr := of.Close()
	if err != nil || cerr != nil {
		os.Remove(dest)
		if err != nil {
			dieErr(verb, err, "")
		}
		dieErr(verb, cerr, "")
	}
	fmt.Printf("wrote %s (%s)\n", dest, HumanSize(f.Size))
}

func dirExists(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}

// ---- ls / cat ----

func lsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "ls [repo[@branch][:path]]",
		Short: "list repos, or files in a repo (default: all repos)",
		Args:  cobra.MaximumNArgs(1),
		Run: func(cmd *cobra.Command, args []string) {
			c := commandClientForContext(cmd, jsonOut)
			if c == nil {
				return
			}
			if len(args) == 0 {
				repoListFor(c)
				return
			}
			listFilesRefFor(c, args[0])
		},
	}
	cmd.Flags().BoolVar(&jsonOut, "json", false, "emit JSON instead of a table")
	attachProjectContextFlags(cmd)
	return cmd
}

func catCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "cat <repo@branch:path>...",
		Short: "fetch files to stdout (get without -o)",
		Args:  cobra.MinimumNArgs(1),
		Run: func(cmd *cobra.Command, args []string) {
			c := commandClientForContext(cmd, false)
			if c == nil {
				return
			}
			for _, ref := range args {
				getRun(c, ref, "", true, "cat")
			}
		},
	}
	attachProjectContextFlags(cmd)
	return cmd
}

// repoList prints every repo, table or JSON (shared by `repo list` and
// `ls`).
func repoList() { repoListFor(cliClient()) }

func repoListFor(c *client.Client) {
	repos, err := c.ListRepos()
	if err != nil {
		dieErr("repo list", err, "")
	}
	if jsonOut {
		emitJSON(repos)
		return
	}
	rows := make([][]string, 0, len(repos))
	for _, r := range repos {
		rows = append(rows, []string{r.Name, HumanSize(r.SizeBytes), strings.Join(r.Branches, ",")})
	}
	table([]string{"NAME", "SIZE", "BRANCHES"}, rows)
	if len(rows) == 0 {
		fmt.Println("no repos")
	}
}

// listFilesRef prints files at a repo@branch[:path] ref, table or JSON
// (shared by `file list` and `ls`).
func listFilesRef(ref string) { listFilesRefFor(cliClient(), ref) }

func listFilesRefFor(c *client.Client, ref string) {
	repo, branch, p, err := parseRef(ref)
	if err != nil {
		die(err.Error(), 2)
	}
	head, err := resolveCommitRef(c, repo, branch)
	if err != nil {
		dieErr("file list", err, "")
	}
	var files []client.FileInfo
	if p != "" {
		files, err = c.ListFilesGlob(head, listingGlob(p))
	} else {
		files, err = c.ListFiles(head)
	}
	if err != nil {
		dieErr("file list", err, "")
	}
	if jsonOut {
		emitJSON(files)
		return
	}
	rows := make([][]string, 0, len(files))
	for _, f := range files {
		rows = append(rows, []string{f.Path, HumanSize(f.Size)})
	}
	table([]string{"PATH", "SIZE"}, rows)
	if len(rows) == 0 {
		fmt.Println("no files")
	}
}

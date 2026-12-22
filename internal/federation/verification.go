package federation

import (
	"path"
	"sort"
	"strings"
	"time"
)

// verifyResult checks bounded, content-addressed outputs before the origin
// accepts them. On any failure Outputs and OutputDigests are empty so partial
// or unverified bytes are never published as success.
func verifyResult(lease *OriginLease, result *ResultPayload, now time.Time) VerifiedResult {
	out := VerifiedResult{VerifiedAt: now.UTC()}
	fail := func(code, msg string) VerifiedResult {
		out.Accepted = false
		out.Code = code
		out.Message = msg
		out.Outputs = nil
		out.OutputDigests = nil
		out.TotalBytes = 0
		return out
	}
	if result == nil {
		return fail(CodeOutputUnbounded, "provider reported completion without a result payload")
	}
	out.ExitCode = result.ExitCode
	out.ImageDigest = result.ImageDigest // observation only
	out.Usage = result.Usage

	maxFiles := lease.MaxFiles
	if maxFiles <= 0 && len(result.Outputs) > 0 {
		return fail(CodeOutputUnbounded, "no bounded output file count is declared for this lease")
	}
	if maxFiles > 0 && len(result.Outputs) > maxFiles {
		return fail(CodeTransferLimitExceeded, "result file count exceeds lease bound")
	}
	maxOut := lease.MaxOutputBytes
	seenPaths := map[string]bool{}
	total := int64(0)
	verified := make([]OutputFile, 0, len(result.Outputs))
	digests := make([]string, 0, len(result.Outputs))
	for _, f := range result.Outputs {
		if err := validateOutputPath(f.Path); err != nil {
			return fail(err.Code, err.Message)
		}
		if seenPaths[f.Path] {
			return fail(CodeDuplicateOutputPath, "result contains duplicate output paths")
		}
		seenPaths[f.Path] = true
		if len(f.Content) == 0 && f.SizeBytes > 0 {
			return fail(CodeOutputSizeMismatch, "output content size does not match declared size")
		}
		gotDigest := DigestBytes(f.Content)
		if !validDigestHex(f.Digest) || gotDigest != f.Digest {
			return fail(CodeOutputDigestMismatch, "output digest does not match verified content")
		}
		if int64(len(f.Content)) != f.SizeBytes {
			return fail(CodeOutputSizeMismatch, "output size does not match verified content")
		}
		total += int64(len(f.Content))
		if maxOut <= 0 || total > maxOut {
			return fail(CodeOutputUnbounded, "result outputs exceed the lease byte bound")
		}
		verified = append(verified, OutputFile{
			Path: f.Path, Digest: f.Digest, SizeBytes: f.SizeBytes,
			Content: append([]byte(nil), f.Content...),
		})
		digests = append(digests, f.Digest)
	}
	sort.Slice(verified, func(i, j int) bool { return verified[i].Path < verified[j].Path })
	sort.Strings(digests)

	logTail := result.LogTail
	truncated := result.LogTruncated
	logCap := lease.MaxLogBytes
	if logCap <= 0 {
		logCap = MaxShippedLogBytes
	}
	if int64(len(logTail)) > logCap {
		logTail = logTail[:logCap]
		truncated = true
	}

	out.Accepted = true
	out.Outputs = verified
	out.OutputDigests = digests
	out.TotalBytes = total
	out.LogTail = logTail
	out.LogTruncated = truncated
	return out
}

func validateOutputPath(p string) *Error {
	if p == "" || strings.ContainsRune(p, '\x00') || strings.Contains(p, "\\") {
		return errCode(CodeOutputPathInvalid, "output path is empty or contains invalid characters", "outputs")
	}
	if strings.HasPrefix(p, "/") {
		return errCode(CodeOutputPathInvalid, "output path must be relative", "outputs")
	}
	clean := path.Clean(p)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return errCode(CodeOutputPathInvalid, "output path escapes the output root", "outputs")
	}
	return nil
}

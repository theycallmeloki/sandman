package connectors

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"sandman/client"
	repostore "sandman/internal/store"
)

// HTTPAdapter is the built-in source adapter for HTTP API polling connectors.
// It fetches bounded JSON pages with conditional requests and incremental
// cursor parameters, maps records into deterministic NDJSON-free JSON files,
// merges them with the committed manifest, and publishes one immutable
// revision plus manifest. A prior checkpoint is validated and advanced only
// after publication is durable.
type HTTPAdapter struct {
	Repo          *repostore.Store
	Conn          *Store
	ClientOptions HTTPClientOptions
}

// NewHTTPAdapter builds the HTTP adapter over the repository store and the
// connector control-plane store rooted under the same daemon state directory.
func NewHTTPAdapter(repo *repostore.Store, conn *Store) *HTTPAdapter {
	return &HTTPAdapter{Repo: repo, Conn: conn}
}

func (a *HTTPAdapter) Type() string { return httpProviderName }

func httpAdapterError(code, message string, retryable bool) *AdapterError {
	return &AdapterError{Code: code, Message: message, Retryable: retryable}
}

func httpContextError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if ctx != nil {
		if cerr := ctx.Err(); cerr != nil {
			if errors.Is(cerr, context.DeadlineExceeded) {
				return httpAdapterError("source_timeout", "HTTP API sync timed out", true)
			}
			return httpAdapterError("cancelled", "HTTP API sync cancelled", false)
		}
	}
	var he *HTTPError
	if errors.As(err, &he) {
		return he
	}
	var ae *AdapterError
	if errors.As(err, &ae) {
		return ae
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return httpAdapterError("source_timeout", "HTTP API sync timed out", true)
	}
	if errors.Is(err, context.Canceled) {
		return httpAdapterError("cancelled", "HTTP API sync cancelled", false)
	}
	return httpAdapterError("source_unreachable", "HTTP API sync failed", true)
}

func httpLimitBounds(l *client.ConnectorLimits) (maxPages, maxObjects int, maxBytes int64) {
	maxPages = 10000
	maxObjects = 100000
	maxBytes = int64(10 << 30)
	if l != nil {
		if l.MaxPages > 0 {
			maxPages = l.MaxPages
		}
		if l.MaxObjects > 0 {
			maxObjects = l.MaxObjects
		}
		if l.MaxBytes > 0 {
			maxBytes = l.MaxBytes
		}
	}
	return maxPages, maxObjects, maxBytes
}

var httpSafeIDRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

func httpRecordRelPath(id string) string {
	if httpSafeIDRE.MatchString(id) {
		return id + ".json"
	}
	sum := sha256.Sum256([]byte(id))
	return "_" + hex.EncodeToString(sum[:16]) + ".json"
}

func httpTargetPath(prefix, rel string) string {
	prefix = strings.TrimSuffix(prefix, "/")
	if prefix == "" {
		return rel
	}
	return prefix + "/" + rel
}

func (a *HTTPAdapter) manifestStorePath(name, digest string) string {
	return filepath.Join(a.Conn.manifestsDir(name), digest+".json")
}

func (a *HTTPAdapter) saveManifestBytes(name, digest string, b []byte) error {
	if !isSHA256Hex(digest) {
		return fmt.Errorf("invalid manifest digest %q", digest)
	}
	sum := sha256.Sum256(b)
	if hex.EncodeToString(sum[:]) != digest {
		return fmt.Errorf("manifest digest does not match its bytes")
	}
	return writeBytesAtomic(a.manifestStorePath(name, digest), b, 0o644)
}

func (a *HTTPAdapter) loadManifestBytes(name, digest string) ([]byte, error) {
	if !isSHA256Hex(digest) {
		return nil, httpAdapterError("checkpoint_incompatible", "HTTP checkpoint manifest digest is invalid", false)
	}
	b, err := os.ReadFile(a.manifestStorePath(name, digest))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, httpAdapterError("checkpoint_incompatible", fmt.Sprintf("committed manifest %s is missing", digest), false)
		}
		return nil, httpAdapterError("persistence_failed", "read committed HTTP manifest: "+err.Error(), true)
	}
	sum := sha256.Sum256(b)
	if hex.EncodeToString(sum[:]) != digest {
		return nil, httpAdapterError("checkpoint_incompatible", fmt.Sprintf("committed manifest %s is corrupt (digest mismatch)", digest), false)
	}
	return b, nil
}

func (a *HTTPAdapter) loadPriorManifest(name string, cfg HTTPConfig, cp HTTPCheckpoint) (*HTTPManifest, error) {
	b, err := a.loadManifestBytes(name, cp.CommittedManifestDigest)
	if err != nil {
		return nil, err
	}
	var m HTTPManifest
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, httpAdapterError("checkpoint_incompatible", "committed HTTP manifest is corrupt", false)
	}
	if err := m.Validate(cfg); err != nil {
		return nil, httpAdapterError("checkpoint_incompatible", "committed HTTP manifest is invalid: "+err.Error(), false)
	}
	if len(m.Items) != cp.ItemCount || m.TotalBytes != cp.TotalBytes {
		return nil, httpAdapterError("checkpoint_incompatible", "committed HTTP manifest counts do not match the checkpoint", false)
	}
	return &m, nil
}

func (a *HTTPAdapter) branchHead(repo, branch string) (string, error) {
	head, err := a.Repo.BranchHead(repo, branch)
	if err != nil {
		if errors.Is(err, repostore.ErrNotFound) {
			return "", nil
		}
		return "", err
	}
	return strings.TrimSpace(head), nil
}

func httpDecodeJSON(body []byte) (any, error) {
	if len(bytes.TrimSpace(body)) == 0 {
		return nil, fmt.Errorf("empty response body")
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	var tail any
	if err := dec.Decode(&tail); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("response contains trailing JSON content")
		}
		return nil, err
	}
	return v, nil
}

func httpExtractItems(cfg HTTPConfig, root any) ([]any, error) {
	if cfg.Mapping.ItemsPath == "" {
		arr, ok := root.([]any)
		if !ok {
			return nil, &HTTPError{Code: "source_inconsistent", Message: "HTTP response root is not a JSON array and mapping.itemsPath is not set", Retryable: true}
		}
		return arr, nil
	}
	v, ok := jsonPathLookup(root, cfg.Mapping.ItemsPath)
	if !ok {
		return nil, &HTTPError{Code: "source_inconsistent", Message: fmt.Sprintf("HTTP response is missing mapping.itemsPath %q", cfg.Mapping.ItemsPath), Retryable: true}
	}
	arr, ok := v.([]any)
	if !ok {
		return nil, &HTTPError{Code: "source_inconsistent", Message: fmt.Sprintf("HTTP response value at mapping.itemsPath %q is not an array", cfg.Mapping.ItemsPath), Retryable: true}
	}
	return arr, nil
}

func httpRecordDeleted(cfg HTTPConfig, item any) (bool, error) {
	if cfg.Mapping.DeletedPath == "" {
		return false, nil
	}
	v, ok := jsonPathLookup(item, cfg.Mapping.DeletedPath)
	if !ok || v == nil {
		return false, nil
	}
	switch t := v.(type) {
	case bool:
		return t, nil
	case string:
		switch strings.ToLower(strings.TrimSpace(t)) {
		case "true":
			return true, nil
		case "false", "":
			return false, nil
		}
	}
	return false, &HTTPError{Code: "source_inconsistent", Message: fmt.Sprintf("HTTP record mapping.deletedPath %q is not a boolean", cfg.Mapping.DeletedPath), Retryable: true}
}

func httpMapRecord(cfg HTTPConfig, item any) (HTTPRecord, error) {
	idVal, ok := jsonPathLookup(item, cfg.Mapping.IDPath)
	if !ok {
		return HTTPRecord{}, &HTTPError{Code: "source_inconsistent", Message: fmt.Sprintf("HTTP record is missing mapping.idPath %q", cfg.Mapping.IDPath), Retryable: true}
	}
	id, ok := jsonScalarString(idVal)
	if !ok || id == "" || len(id) > 1024 || strings.ContainsAny(id, "\r\n\x00") {
		return HTTPRecord{}, &HTTPError{Code: "source_inconsistent", Message: "HTTP record mapping.idPath is not a valid non-empty scalar id", Retryable: true}
	}
	rec := HTTPRecord{ID: id, Path: httpRecordRelPath(id)}
	deleted, err := httpRecordDeleted(cfg, item)
	if err != nil {
		return HTTPRecord{}, err
	}
	rec.Deleted = deleted
	if cfg.Incremental.CursorPath != "" {
		cv, ok := jsonPathLookup(item, cfg.Incremental.CursorPath)
		if !ok {
			return HTTPRecord{}, &HTTPError{Code: "source_inconsistent", Message: fmt.Sprintf("HTTP record is missing incremental.cursorPath %q", cfg.Incremental.CursorPath), Retryable: true}
		}
		cs, ok := jsonScalarString(cv)
		if !ok || cs == "" || len(cs) > maxHTTPCursorLen || strings.ContainsAny(cs, "\r\n\x00") {
			return HTTPRecord{}, &HTTPError{Code: "source_inconsistent", Message: "HTTP record incremental cursor is not a valid scalar value", Retryable: true}
		}
		rec.Cursor = cs
	}
	if deleted {
		return rec, nil
	}
	if len(cfg.Mapping.Fields) > 0 {
		mapped := make(map[string]any, len(cfg.Mapping.Fields))
		for _, field := range sortedStringKeys(cfg.Mapping.Fields) {
			path := cfg.Mapping.Fields[field]
			v, ok := jsonPathLookup(item, path)
			if !ok {
				return HTTPRecord{}, &HTTPError{Code: "source_inconsistent", Message: fmt.Sprintf("HTTP record is missing mapped field %q at %q", field, path), Retryable: true}
			}
			mapped[field] = v
		}
		data, err := json.Marshal(mapped)
		if err != nil {
			return HTTPRecord{}, &HTTPError{Code: "source_inconsistent", Message: fmt.Sprintf("cannot encode mapped HTTP record %q", boundedKey(id)), Retryable: true}
		}
		rec.Data = data
		return rec, nil
	}
	data, err := json.Marshal(item)
	if err != nil {
		return HTTPRecord{}, &HTTPError{Code: "source_inconsistent", Message: fmt.Sprintf("cannot encode HTTP record %q", boundedKey(id)), Retryable: true}
	}
	rec.Data = data
	return rec, nil
}

func httpExtractStringAt(root any, path string, what string) (string, error) {
	v, ok := jsonPathLookup(root, path)
	if !ok || v == nil {
		return "", nil
	}
	s, ok := jsonScalarString(v)
	if !ok {
		return "", &HTTPError{Code: "source_inconsistent", Message: fmt.Sprintf("HTTP response %s at %q is not a scalar", what, path), Retryable: true}
	}
	if len(s) > maxHTTPLinkLength || strings.ContainsAny(s, "\r\n\x00") {
		return "", &HTTPError{Code: "source_inconsistent", Message: fmt.Sprintf("HTTP response %s at %q is invalid", what, path), Retryable: true}
	}
	return s, nil
}

type httpScanResult struct {
	Records      []HTTPRecord
	NoChange     bool
	ETag         string
	LastModified string
	Cursor       string
}

// HTTPScanner executes a bounded, resumable HTTP API scan.
type HTTPScanner struct {
	Client             *HTTPClient
	Store              *Store
	Connector          string
	SourceIdentityHash string
	Limits             *client.ConnectorLimits
	PriorCheckpoint    *HTTPCheckpoint
	Config             HTTPConfig
}

func (s *HTTPScanner) scan(ctx context.Context) (httpScanResult, error) {
	cfg := s.Config
	maxPages, maxObjects, maxBytes := httpLimitBounds(s.Limits)
	priorDigest := ""
	if s.PriorCheckpoint != nil {
		priorDigest = s.PriorCheckpoint.CommittedManifestDigest
	}
	sendCursor := ""
	if cfg.Incremental.CursorPath != "" {
		if s.PriorCheckpoint != nil {
			sendCursor = s.PriorCheckpoint.Cursor
		}
		if sendCursor == "" {
			sendCursor = cfg.Incremental.InitialCursor
		}
	}
	var progress *HTTPScanProgress
	resumed := false
	if cfg.Pagination.Mode != "none" && s.Store != nil {
		if p := s.Store.loadHTTPScanProgress(s.Connector); p != nil {
			if p.compatible(cfg, s.Connector, s.SourceIdentityHash, priorDigest) {
				progress = p
				resumed = true
			} else {
				_ = s.Store.clearHTTPScanProgress(s.Connector)
			}
		}
	}
	var records []HTTPRecord
	seenIDs := map[string]bool{}
	var pages int
	var responseBytes int64
	observedCursor := ""
	page := cfg.Pagination.StartPage
	cursorToken := ""
	nextURL := ""
	curETag := ""
	curLastMod := ""
	condETag := ""
	condLastMod := ""
	if resumed {
		records = append(records, progress.Records...)
		for _, r := range records {
			seenIDs[r.ID] = true
		}
		pages = progress.Pages
		responseBytes = progress.ResponseBytes
		observedCursor = progress.Cursor
		page = progress.Position.Page
		cursorToken = progress.Position.Cursor
		nextURL = progress.Position.NextURL
		curETag = progress.ETag
		curLastMod = progress.LastModified
		if len(records) > maxObjects {
			_ = s.Store.clearHTTPScanProgress(s.Connector)
			return httpScanResult{}, httpAdapterError("bounds_exceeded", fmt.Sprintf("HTTP sync exceeds maxObjects (%d)", maxObjects), false)
		}
	} else {
		page = cfg.Pagination.StartPage
		if s.PriorCheckpoint != nil {
			condETag = s.PriorCheckpoint.ETag
			condLastMod = s.PriorCheckpoint.LastModified
		}
	}
	seenTokens := map[string]bool{}
	seenLinks := map[string]bool{}
	if resumed {
		if cursorToken != "" {
			seenTokens[cursorToken] = true
		}
		if nextURL != "" {
			seenLinks[nextURL] = true
		}
	}
	freshFirst := !resumed

	clearProgress := func() {
		if cfg.Pagination.Mode != "none" && s.Store != nil {
			_ = s.Store.clearHTTPScanProgress(s.Connector)
		}
	}
	clearOnError := func(err error) {
		var ae *AdapterError
		if errors.As(err, &ae) && ae.Code == "bounds_exceeded" {
			clearProgress()
		}
	}

	for {
		if err := ctx.Err(); err != nil {
			return httpScanResult{}, httpContextError(ctx, err)
		}
		if pages >= maxPages {
			clearProgress()
			return httpScanResult{}, httpAdapterError("bounds_exceeded", fmt.Sprintf("HTTP sync exceeded maxPages (%d)", maxPages), false)
		}
		pageReq := HTTPPageRequest{IncrementalCursor: sendCursor}
		switch cfg.Pagination.Mode {
		case "page":
			pageReq.Page = page
		case "cursor":
			pageReq.Cursor = cursorToken
		case "link":
			pageReq.NextURL = nextURL
		}
		isFirst := freshFirst
		freshFirst = false
		if isFirst && cfg.Method == "GET" && (condETag != "" || condLastMod != "") {
			pageReq.Conditional = true
			pageReq.PriorETag = condETag
			pageReq.PriorLastModified = condLastMod
		}
		remaining := maxBytes - responseBytes
		if remaining <= 0 {
			clearProgress()
			return httpScanResult{}, httpAdapterError("bounds_exceeded", fmt.Sprintf("HTTP sync exceeded maxBytes (%d)", maxBytes), false)
		}
		bodyLimit := cfg.MaxResponseBytes
		if remaining < bodyLimit {
			bodyLimit = remaining
		}
		resp, err := s.Client.FetchPage(ctx, pageReq, bodyLimit)
		if err != nil {
			wrapped := httpContextError(ctx, err)
			clearOnError(wrapped)
			return httpScanResult{}, wrapped
		}
		if resp.NotModified {
			clearProgress()
			return httpScanResult{
				NoChange:     true,
				ETag:         resp.ETag,
				LastModified: resp.LastModified,
				Cursor:       sendCursor,
			}, nil
		}
		responseBytes += int64(len(resp.Body))
		pages++
		if isFirst {
			curETag = resp.ETag
			curLastMod = resp.LastModified
		}
		root, err := httpDecodeJSON(resp.Body)
		if err != nil {
			he := &HTTPError{Code: "source_inconsistent", Message: "invalid JSON in HTTP source response", Retryable: true}
			return httpScanResult{}, he
		}
		items, err := httpExtractItems(cfg, root)
		if err != nil {
			return httpScanResult{}, err
		}
		pageRecords := make([]HTTPRecord, 0, len(items))
		for _, item := range items {
			rec, err := httpMapRecord(cfg, item)
			if err != nil {
				return httpScanResult{}, err
			}
			if seenIDs[rec.ID] {
				return httpScanResult{}, httpAdapterError("source_inconsistent", fmt.Sprintf("HTTP response contains duplicate record id %q", boundedKey(rec.ID)), true)
			}
			seenIDs[rec.ID] = true
			pageRecords = append(pageRecords, rec)
		}
		if len(records)+len(pageRecords) > maxObjects {
			clearProgress()
			return httpScanResult{}, httpAdapterError("bounds_exceeded", fmt.Sprintf("HTTP sync exceeded maxObjects (%d)", maxObjects), false)
		}
		for _, rec := range pageRecords {
			if rec.Cursor != "" && (observedCursor == "" || compareHTTPCursors(rec.Cursor, observedCursor) > 0) {
				observedCursor = rec.Cursor
			}
		}
		records = append(records, pageRecords...)

		more := false
		nextPos := HTTPScanPosition{}
		switch cfg.Pagination.Mode {
		case "none":
			more = false
		case "page":
			if len(items) >= cfg.Pagination.PageSize {
				more = true
				nextPos.Page = page + 1
			}
		case "cursor":
			nextToken, err := httpExtractStringAt(root, cfg.Pagination.NextPath, "pagination cursor")
			if err != nil {
				return httpScanResult{}, err
			}
			if nextToken != "" {
				if seenTokens[nextToken] || (cursorToken != "" && nextToken == cursorToken) {
					return httpScanResult{}, httpAdapterError("source_inconsistent", "HTTP pagination cursor did not advance", true)
				}
				seenTokens[nextToken] = true
				more = true
				nextPos.Cursor = nextToken
			}
		case "link":
			var rawNext string
			if cfg.Pagination.NextPath != "" {
				rawNext, err = httpExtractStringAt(root, cfg.Pagination.NextPath, "pagination link")
				if err != nil {
					return httpScanResult{}, err
				}
				if rawNext != "" {
					rawNext, err = s.Client.validateNextURL(resp.RequestURL, rawNext)
					if err != nil {
						return httpScanResult{}, err
					}
				}
			} else {
				rawNext, err = s.Client.nextFromLinkHeader(resp.LinkHeader, resp.RequestURL)
				if err != nil {
					return httpScanResult{}, err
				}
			}
			if rawNext != "" {
				if seenLinks[rawNext] {
					return httpScanResult{}, httpAdapterError("source_inconsistent", "HTTP pagination link repeated", true)
				}
				seenLinks[rawNext] = true
				more = true
				nextPos.NextURL = rawNext
			}
		}
		if more {
			if cfg.Pagination.Mode == "page" {
				page = nextPos.Page
			} else if cfg.Pagination.Mode == "cursor" {
				cursorToken = nextPos.Cursor
			} else if cfg.Pagination.Mode == "link" {
				nextURL = nextPos.NextURL
			}
			prog := &HTTPScanProgress{
				SchemaVersion:       HTTPScanProgressSchemaVersion,
				Provider:            httpProviderName,
				Connector:           s.Connector,
				SourceIdentityHash:  s.SourceIdentityHash,
				ConfigFingerprint:   cfg.SourceFingerprint,
				PriorManifestDigest: priorDigest,
				Position:            nextPos,
				Records:             append([]HTTPRecord(nil), records...),
				Pages:               pages,
				ResponseBytes:       responseBytes,
				ETag:                curETag,
				LastModified:        curLastMod,
				Cursor:              observedCursor,
			}
			if s.Store == nil {
				return httpScanResult{}, httpAdapterError("persistence_failed", "cannot persist HTTP scan progress without store", true)
			}
			if err := s.Store.saveHTTPScanProgress(s.Connector, prog); err != nil {
				return httpScanResult{}, httpAdapterError("persistence_failed", "persist HTTP scan progress: "+err.Error(), true)
			}
			continue
		}
		break
	}
	clearProgress()
	cursor := sendCursor
	if observedCursor != "" && (cursor == "" || compareHTTPCursors(observedCursor, cursor) > 0) {
		cursor = observedCursor
	}
	if cfg.Incremental.CursorPath == "" {
		cursor = ""
	}
	return httpScanResult{
		Records:      records,
		ETag:         curETag,
		LastModified: curLastMod,
		Cursor:       cursor,
	}, nil
}

func httpCheckTargetCaseCollisions(repo *repostore.Store, manifestPath string, targets map[string]string) error {
	if !repostore.CaseInsensitive(repo.Dir()) {
		return nil
	}
	seen := map[string]string{}
	check := func(p string) error {
		key := strings.ToLower(p)
		if prev, ok := seen[key]; ok && prev != p {
			return httpAdapterError(DiagInvalidConnector, fmt.Sprintf("target paths %q and %q collide on a case-insensitive target", prev, p), false)
		}
		seen[key] = p
		return nil
	}
	paths := make([]string, 0, len(targets))
	for p := range targets {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		if err := check(p); err != nil {
			return err
		}
	}
	return check(manifestPath)
}

// Sync executes one complete HTTP API sync attempt. It never mutates the
// committed checkpoint itself; the shared control plane persists the returned
// checkpoint only after the finished revision is durable.
func (a *HTTPAdapter) Sync(ctx context.Context, req SyncRequest) (SyncResult, error) {
	if a == nil || a.Repo == nil || a.Conn == nil {
		return SyncResult{}, httpAdapterError(DiagInvalidConnector, "HTTP adapter is not configured with stores", false)
	}
	decl := req.Connector
	cfg, err := HTTPConfigFromConnector(decl)
	if err != nil {
		return SyncResult{}, err
	}
	name := decl.Name
	if name == "" {
		return SyncResult{}, httpAdapterError(DiagInvalidConnector, "connector name is required", false)
	}
	manifestPath := decl.Target.ManifestPath
	if manifestPath == "" {
		manifestPath = ".sandman/connector-manifest.json"
	}
	if err := validateSafeRelativeFile(manifestPath); err != nil {
		return SyncResult{}, httpAdapterError(DiagInvalidConnector, "invalid target manifestPath: "+err.Error(), false)
	}
	if decl.Target.PathPrefix != "" {
		if err := validateRelativePrefix(decl.Target.PathPrefix, false); err != nil {
			return SyncResult{}, httpAdapterError(DiagInvalidConnector, "invalid target pathPrefix: "+err.Error(), false)
		}
		if manifestPath == decl.Target.PathPrefix || strings.HasPrefix(manifestPath, decl.Target.PathPrefix+"/") {
			return SyncResult{}, httpAdapterError(DiagInvalidConnector, "manifestPath must not collide with target.pathPrefix", false)
		}
	}
	if err := ctx.Err(); err != nil {
		return SyncResult{}, httpContextError(ctx, err)
	}
	if req.PriorCheckpoint != nil {
		if req.PriorCheckpoint.SourceIdentityHash != "" && req.PriorCheckpoint.SourceIdentityHash != req.SourceIdentityHash {
			return SyncResult{}, httpAdapterError("checkpoint_incompatible", "checkpoint source identity does not match the current connector", false)
		}
	}
	httpcp, err := HTTPCheckpointFromConnectorCheckpoint(req.PriorCheckpoint)
	if err != nil {
		return SyncResult{}, err
	}
	if httpcp != nil {
		if err := httpcp.ValidateForConfig(cfg); err != nil {
			return SyncResult{}, err
		}
	}
	var prior *HTTPManifest
	if httpcp != nil {
		prior, err = a.loadPriorManifest(name, cfg, *httpcp)
		if err != nil {
			return SyncResult{}, err
		}
	}

	repoName := decl.Target.Repository
	branch := decl.Target.Branch
	if branch == "" {
		branch = repostore.DefaultBranch
	}
	headBefore, err := a.branchHead(repoName, branch)
	if err != nil {
		return SyncResult{}, httpAdapterError("persistence_failed", "read target branch head: "+err.Error(), true)
	}
	expectedHead := headBefore
	if req.PriorCheckpoint != nil {
		expectedHead = req.PriorCheckpoint.CommittedHead
		if headBefore != expectedHead {
			return SyncResult{}, httpAdapterError("target_head_changed",
				fmt.Sprintf("target %s@%s head changed (expected %q, current %q)", repoName, branch, expectedHead, headBefore), false)
		}
	}

	httpClient, err := NewHTTPClient(cfg, req.Credentials, a.ClientOptions)
	if err != nil {
		return SyncResult{}, err
	}
	var limits *client.ConnectorLimits
	if decl.Limits != nil {
		limits = decl.Limits
	}
	scanner := &HTTPScanner{
		Client:             httpClient,
		Store:              a.Conn,
		Connector:          name,
		SourceIdentityHash: req.SourceIdentityHash,
		Limits:             limits,
		PriorCheckpoint:    httpcp,
		Config:             cfg,
	}
	scan, err := scanner.scan(ctx)
	if err != nil {
		return SyncResult{}, httpContextError(ctx, err)
	}
	_, _, maxBytes := httpLimitBounds(limits)
	_, maxObjects, _ := httpLimitBounds(limits)

	if scan.NoChange {
		counts := client.ConnectorRunCounts{}
		cp := HTTPCheckpoint{
			SchemaVersion:     HTTPCheckpointSchemaVersion,
			Provider:          httpProviderName,
			ConfigFingerprint: cfg.SourceFingerprint,
			ETag:              scan.ETag,
			LastModified:      scan.LastModified,
			Cursor:            scan.Cursor,
			ScanComplete:      true,
		}
		if httpcp != nil {
			cp.CommittedManifestDigest = httpcp.CommittedManifestDigest
			cp.ItemCount = httpcp.ItemCount
			cp.TotalBytes = httpcp.TotalBytes
			counts.Listed = httpcp.ItemCount
			counts.Unchanged = httpcp.ItemCount
			counts.Rows = httpcp.ItemCount
		}
		encoded, err := EncodeHTTPCheckpoint(cp)
		if err != nil {
			return SyncResult{}, err
		}
		return SyncResult{
			Counts:                  counts,
			BranchHeadBefore:        headBefore,
			BranchHeadAfter:         headBefore,
			SourceCheckpoint:        encoded,
			CommittedManifestDigest: cp.CommittedManifestDigest,
		}, nil
	}

	priorByID := map[string]HTTPManifestItem{}
	priorByPath := map[string]HTTPManifestItem{}
	if prior != nil {
		for _, it := range prior.Items {
			priorByID[it.ID] = it
			priorByPath[it.Path] = it
		}
	}
	current := map[string]HTTPManifestItem{}
	incremental := cfg.Incremental.CursorPath != ""
	if incremental && prior != nil {
		for _, it := range prior.Items {
			current[it.ID] = it
		}
	}
	changed := map[string][]byte{}
	removed := map[string]HTTPManifestItem{}
	var counts client.ConnectorRunCounts
	for _, rec := range scan.Records {
		counts.Listed++
		if rec.Deleted {
			var old HTTPManifestItem
			found := false
			if v, ok := current[rec.ID]; ok {
				old, found = v, true
				delete(current, rec.ID)
			} else if v, ok := priorByID[rec.ID]; ok {
				old, found = v, true
			}
			if found {
				if _, stillThere := current[old.Path]; !stillThere {
					removed[old.ID] = old
				}
				counts.Deleted++
			}
			continue
		}
		if inc, exists := current[rec.ID]; exists && inc.Path != rec.Path {
			return SyncResult{}, httpAdapterError("checkpoint_incompatible", "HTTP record path does not match the committed manifest layout", false)
		}
		if prow, exists := priorByPath[rec.Path]; exists && prow.ID != rec.ID {
			return SyncResult{}, httpAdapterError("source_inconsistent", fmt.Sprintf("HTTP record %q maps onto path %q owned by another record", boundedKey(rec.ID), boundedKey(rec.Path)), true)
		}
		sum := sha256.Sum256(rec.Data)
		item := HTTPManifestItem{
			Path:   rec.Path,
			ID:     rec.ID,
			Size:   int64(len(rec.Data)),
			SHA256: hex.EncodeToString(sum[:]),
		}
		if old, exists := priorByID[rec.ID]; exists {
			if old.Path != item.Path {
				return SyncResult{}, httpAdapterError("checkpoint_incompatible", "HTTP record path does not match the committed manifest layout", false)
			}
			if old.SHA256 == item.SHA256 && old.Size == item.Size {
				current[rec.ID] = old
				counts.Unchanged++
				continue
			}
			counts.Modified++
		} else {
			counts.Added++
		}
		changed[rec.Path] = rec.Data
		counts.Files++
		counts.Bytes += item.Size
		current[rec.ID] = item
	}
	if !incremental && prior != nil {
		for _, old := range prior.Items {
			if _, exists := current[old.ID]; exists {
				continue
			}
			if prow, exists := priorByPath[old.Path]; exists {
				_ = prow
			}
			if _, ok := removed[old.ID]; !ok {
				counts.Deleted++
			}
			removed[old.ID] = old
		}
	}
	// A delete marker followed by a fresh record in the same scan keeps the
	// current item; remove it from the delete set.
	for id := range removed {
		if _, exists := current[id]; exists {
			delete(removed, id)
		}
	}
	if len(current) > maxObjects {
		return SyncResult{}, httpAdapterError("bounds_exceeded", fmt.Sprintf("HTTP sync exceeds maxObjects (%d)", maxObjects), false)
	}
	if counts.Bytes > maxBytes {
		return SyncResult{}, httpAdapterError("bounds_exceeded", fmt.Sprintf("HTTP sync staged bytes exceed maxBytes (%d)", maxBytes), false)
	}
	items := make([]HTTPManifestItem, 0, len(current))
	var totalBytes int64
	for _, it := range current {
		items = append(items, it)
		totalBytes += it.Size
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Path < items[j].Path })
	counts.Rows = len(items)
	manifest := HTTPManifest{
		SchemaVersion:     HTTPManifestSchemaVersion,
		Provider:          httpProviderName,
		SourceFingerprint: cfg.SourceFingerprint,
		Items:             items,
		TotalBytes:        totalBytes,
	}
	digest, manifestBytes, err := manifest.Digest()
	if err != nil {
		return SyncResult{}, httpAdapterError("persistence_failed", "cannot encode HTTP source manifest", true)
	}
	cp := HTTPCheckpoint{
		SchemaVersion:           HTTPCheckpointSchemaVersion,
		Provider:                httpProviderName,
		ConfigFingerprint:       cfg.SourceFingerprint,
		ETag:                    scan.ETag,
		LastModified:            scan.LastModified,
		Cursor:                  scan.Cursor,
		ScanComplete:            true,
		CommittedManifestDigest: digest,
		ItemCount:               len(items),
		TotalBytes:              totalBytes,
	}
	encodedCP, err := EncodeHTTPCheckpoint(cp)
	if err != nil {
		return SyncResult{}, err
	}

	deletes := make([]string, 0, len(removed))
	for _, old := range removed {
		deletes = append(deletes, httpTargetPath(decl.Target.PathPrefix, old.Path))
	}
	sort.Strings(deletes)
	changedTargets := make(map[string][]byte, len(changed))
	targets := make(map[string]string, len(current))
	for _, it := range items {
		tp := httpTargetPath(decl.Target.PathPrefix, it.Path)
		if tp == manifestPath {
			return SyncResult{}, httpAdapterError(DiagInvalidConnector, fmt.Sprintf("HTTP record %q maps onto the connector manifest path", boundedKey(it.ID)), false)
		}
		if err := validateSafeRelativeFile(tp); err != nil {
			return SyncResult{}, httpAdapterError(DiagInvalidConnector, fmt.Sprintf("HTTP record %q maps to an invalid target path: %v", boundedKey(it.ID), err), false)
		}
		if _, dup := targets[tp]; dup {
			return SyncResult{}, httpAdapterError("source_inconsistent", fmt.Sprintf("HTTP records map onto duplicate target path %q", boundedKey(tp)), true)
		}
		targets[tp] = it.Path
		if data, ok := changed[it.Path]; ok {
			changedTargets[tp] = data
		}
	}
	for _, dp := range deletes {
		if dp == manifestPath {
			return SyncResult{}, httpAdapterError(DiagInvalidConnector, "HTTP deletion targets the connector manifest path", false)
		}
		if err := validateSafeRelativeFile(dp); err != nil {
			return SyncResult{}, httpAdapterError(DiagInvalidConnector, "invalid HTTP deletion path: "+err.Error(), false)
		}
	}

	// Unchanged source (same manifest digest and no file changes): publish no
	// commit at all, not even an empty one.
	if prior != nil && httpcp != nil && digest == httpcp.CommittedManifestDigest && len(deletes) == 0 && len(changedTargets) == 0 {
		return SyncResult{
			Counts:                  counts,
			BranchHeadBefore:        headBefore,
			BranchHeadAfter:         headBefore,
			SourceCheckpoint:        encodedCP,
			CommittedManifestDigest: digest,
		}, nil
	}

	if err := httpCheckTargetCaseCollisions(a.Repo, manifestPath, targets); err != nil {
		return SyncResult{}, err
	}
	if err := a.saveManifestBytes(name, digest, manifestBytes); err != nil {
		return SyncResult{}, httpAdapterError("persistence_failed", "persist HTTP manifest: "+err.Error(), true)
	}
	runID := req.RunID
	if runID == "" {
		runID = "run-adhoc"
	}
	desc := fmt.Sprintf("connector %s http sync: +%d ~%d -%d (run %s)", name, counts.Added, counts.Modified, counts.Deleted, runID)
	cm, err := a.Repo.StartCommit(repoName, branch, desc)
	if err != nil {
		return SyncResult{}, httpAdapterError("commit_failed", "start connector commit: "+err.Error(), true)
	}
	if cm.ParentID != expectedHead {
		return SyncResult{}, httpAdapterError("target_head_changed",
			fmt.Sprintf("target %s@%s head changed while opening the connector commit", repoName, branch), false)
	}
	for _, dp := range deletes {
		if err := a.Repo.DeleteFile(cm.ID, dp); err != nil {
			return SyncResult{}, httpAdapterError("commit_failed", "stage connector deletion: "+err.Error(), true)
		}
	}
	changedPaths := make([]string, 0, len(changedTargets))
	for tp := range changedTargets {
		changedPaths = append(changedPaths, tp)
	}
	sort.Strings(changedPaths)
	for _, tp := range changedPaths {
		if err := a.Repo.OverwriteFile(cm.ID, tp, changedTargets[tp]); err != nil {
			return SyncResult{}, httpAdapterError("commit_failed", "stage connector file: "+err.Error(), true)
		}
	}
	if err := a.Repo.OverwriteFile(cm.ID, manifestPath, manifestBytes); err != nil {
		return SyncResult{}, httpAdapterError("commit_failed", "stage connector manifest: "+err.Error(), true)
	}
	result := SyncResult{
		Counts:                  counts,
		TargetCommit:            cm.ID,
		BranchHeadBefore:        headBefore,
		BranchHeadAfter:         cm.ID,
		SourceCheckpoint:        encodedCP,
		CommittedManifestDigest: digest,
		Manifest:                manifestBytes,
	}
	if err := savePendingSyncResult(a.Conn, pendingSyncResult{
		SchemaVersion:           pendingSyncResultSchemaVersion,
		Connector:               name,
		RunID:                   runID,
		DefinitionVersion:       req.DefinitionVersion,
		SpecHash:                req.SpecHash,
		SourceIdentityHash:      req.SourceIdentityHash,
		TargetCommit:            result.TargetCommit,
		BranchHeadBefore:        result.BranchHeadBefore,
		BranchHeadAfter:         result.BranchHeadAfter,
		Counts:                  result.Counts,
		SourceCheckpoint:        result.SourceCheckpoint,
		CommittedManifestDigest: result.CommittedManifestDigest,
	}); err != nil {
		return SyncResult{}, httpAdapterError("persistence_failed", "persist connector sync journal: "+err.Error(), true)
	}
	fin, err := a.Repo.FinishCommitWithProvenance(cm.ID, desc, false, nil)
	if err != nil {
		_ = clearPendingSyncResult(a.Conn, name, runID)
		if errors.Is(err, repostore.ErrStaleHead) {
			return SyncResult{}, httpAdapterError("target_head_changed",
				fmt.Sprintf("target %s@%s head changed before the connector commit finished", repoName, branch), false)
		}
		return SyncResult{}, httpAdapterError("commit_failed", "finish connector commit: "+err.Error(), true)
	}
	result.TargetCommit = fin.ID
	result.TargetCommits = []string{fin.ID}
	result.BranchHeadAfter = fin.ID
	return result, nil
}

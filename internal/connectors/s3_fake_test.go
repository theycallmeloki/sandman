package connectors

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// fakeS3 is a minimal in-process S3-compatible server covering the subset the
// connector source client uses: bucket versioning detection, ListObjectsV2,
// ListObjectVersions, and object GET with VersionId. Tests can inject
// per-request failures or responses through hook.
type fakeS3Object struct {
	Key          string
	VersionID    string
	ETag         string
	Data         []byte
	IsLatest     bool
	DeleteMarker bool
	LastModified time.Time
}

type fakeS3Request struct {
	Method   string
	Path     string
	RawPath  string
	RawQuery string
	Query    url.Values
	Header   http.Header
}

type fakeS3 struct {
	mu         sync.Mutex
	bucket     string
	versioning string // "" | "Enabled" | "Suspended"
	live       []fakeS3Object
	versions   []fakeS3Object
	pageSize   int
	requests   []fakeS3Request
	calls      int
	hook       func(w http.ResponseWriter, r *http.Request, call int, req fakeS3Request) bool
}

func newFakeS3(bucket string) *fakeS3 {
	return &fakeS3{bucket: bucket, pageSize: 1000}
}

func fakeObject(key string, data []byte) fakeS3Object {
	sum := sha256.Sum256(data)
	return fakeS3Object{
		Key:          key,
		ETag:         `"` + hex.EncodeToString(sum[:16]) + `"`,
		Data:         append([]byte(nil), data...),
		IsLatest:     true,
		LastModified: time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC),
	}
}

func (f *fakeS3) setLive(objs ...fakeS3Object) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.live = append([]fakeS3Object(nil), objs...)
	sort.Slice(f.live, func(i, j int) bool { return f.live[i].Key < f.live[j].Key })
}

func (f *fakeS3) setVersions(entries ...fakeS3Object) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.versions = append([]fakeS3Object(nil), entries...)
}

func (f *fakeS3) setVersioning(status string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.versioning = status
}

func (f *fakeS3) setPageSize(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pageSize = n
}

func (f *fakeS3) setHook(h func(w http.ResponseWriter, r *http.Request, call int, req fakeS3Request) bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hook = h
}

func (f *fakeS3) requestLog() []fakeS3Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]fakeS3Request, len(f.requests))
	copy(out, f.requests)
	return out
}

func (f *fakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	req := fakeS3Request{
		Method:   r.Method,
		Path:     r.URL.Path,
		RawPath:  r.URL.EscapedPath(),
		RawQuery: r.URL.RawQuery,
		Query:    r.URL.Query(),
		Header:   r.Header.Clone(),
	}
	f.mu.Lock()
	f.calls++
	call := f.calls
	f.requests = append(f.requests, req)
	hook := f.hook
	f.mu.Unlock()
	if hook != nil && hook(w, r, call, req) {
		return
	}
	f.handleDefault(w, r)
}

func writeS3TestError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>%s</Code><Message>%s</Message></Error>`, code, message)
}

func (f *fakeS3) handleDefault(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	versioning := f.versioning
	live := append([]fakeS3Object(nil), f.live...)
	versions := append([]fakeS3Object(nil), f.versions...)
	pageSize := f.pageSize
	f.mu.Unlock()
	if pageSize <= 0 {
		pageSize = 1000
	}

	q := r.URL.Query()
	if q.Has("versioning") {
		status := ""
		if versioning != "" {
			status = "<Status>" + versioning + "</Status>"
		}
		w.Header().Set("Content-Type", "application/xml")
		fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?><VersioningConfiguration xmlns="http://s3.amazonaws.com/doc/2006-03-01/">%s</VersioningConfiguration>`, status)
		return
	}
	if q.Get("list-type") == "2" {
		f.serveListV2(w, q, live, pageSize)
		return
	}
	if q.Has("versions") {
		f.serveVersions(w, q, versions, live, pageSize)
		return
	}
	f.serveGetObject(w, r, q, live, versions)
}

func filterByPrefix(objs []fakeS3Object, prefix string) []fakeS3Object {
	if prefix == "" {
		return objs
	}
	out := make([]fakeS3Object, 0, len(objs))
	for _, o := range objs {
		if strings.HasPrefix(o.Key, prefix) {
			out = append(out, o)
		}
	}
	return out
}

type xmlListV2Response struct {
	XMLName               xml.Name          `xml:"ListBucketResult"`
	Xmlns                 string            `xml:"xmlns,attr,omitempty"`
	Name                  string            `xml:"Name"`
	Prefix                string            `xml:"Prefix"`
	KeyCount              int               `xml:"KeyCount"`
	MaxKeys               int               `xml:"MaxKeys"`
	IsTruncated           bool              `xml:"IsTruncated"`
	NextContinuationToken string            `xml:"NextContinuationToken,omitempty"`
	Contents              []xmlListV2Object `xml:"Contents,omitempty"`
}

type xmlListV2Object struct {
	Key          string `xml:"Key"`
	LastModified string `xml:"LastModified"`
	ETag         string `xml:"ETag"`
	Size         int    `xml:"Size"`
}

func (f *fakeS3) serveListV2(w http.ResponseWriter, q url.Values, live []fakeS3Object, pageSize int) {
	prefix := q.Get("prefix")
	objs := filterByPrefix(live, prefix)
	sort.Slice(objs, func(i, j int) bool { return objs[i].Key < objs[j].Key })
	start := 0
	if tok := q.Get("continuation-token"); tok != "" {
		if !strings.HasPrefix(tok, "tok-") {
			writeS3TestError(w, http.StatusBadRequest, "InvalidArgument", "The continuation token provided is incorrect")
			return
		}
		n, err := strconv.Atoi(strings.TrimPrefix(tok, "tok-"))
		if err != nil || n < 0 || n > len(objs) {
			writeS3TestError(w, http.StatusBadRequest, "InvalidArgument", "The continuation token provided is incorrect")
			return
		}
		start = n
	}
	end := start + pageSize
	if end > len(objs) {
		end = len(objs)
	}
	resp := xmlListV2Response{
		Xmlns:       "http://s3.amazonaws.com/doc/2006-03-01/",
		Name:        f.bucket,
		Prefix:      prefix,
		KeyCount:    end - start,
		MaxKeys:     pageSize,
		IsTruncated: end < len(objs),
		Contents:    make([]xmlListV2Object, 0, end-start),
	}
	if resp.IsTruncated {
		resp.NextContinuationToken = "tok-" + strconv.Itoa(end)
	}
	for _, o := range objs[start:end] {
		resp.Contents = append(resp.Contents, xmlListV2Object{
			Key:          o.Key,
			LastModified: o.LastModified.UTC().Format(time.RFC3339),
			ETag:         o.ETag,
			Size:         len(o.Data),
		})
	}
	w.Header().Set("Content-Type", "application/xml")
	_ = xml.NewEncoder(w).Encode(resp)
}

func (f *fakeS3) serveVersions(w http.ResponseWriter, q url.Values, versions, live []fakeS3Object, pageSize int) {
	entries := versions
	if entries == nil {
		for _, o := range live {
			o.IsLatest = true
			entries = append(entries, o)
		}
	}
	entries = filterByPrefix(entries, q.Get("prefix"))
	start := 0
	if keyMarker := q.Get("key-marker"); keyMarker != "" {
		versionMarker := q.Get("version-id-marker")
		found := -1
		for i, e := range entries {
			if e.Key == keyMarker && e.VersionID == versionMarker {
				found = i
				break
			}
		}
		if found < 0 {
			writeS3TestError(w, http.StatusBadRequest, "InvalidArgument", "invalid key marker")
			return
		}
		start = found + 1
	}
	end := start + pageSize
	if end > len(entries) {
		end = len(entries)
	}
	truncated := end < len(entries)
	nextKey, nextVersion := "", ""
	if truncated && end > start {
		nextKey = entries[end-1].Key
		nextVersion = entries[end-1].VersionID
	}

	w.Header().Set("Content-Type", "application/xml")
	enc := xml.NewEncoder(w)
	name := func(s string) xml.Name { return xml.Name{Local: s} }
	startElem := xml.StartElement{Name: name("ListVersionsResult")}
	_ = enc.EncodeToken(startElem)
	writeElem := func(local, value string) {
		_ = enc.EncodeElement(value, xml.StartElement{Name: name(local)})
	}
	writeBool := func(local string, v bool) {
		_ = enc.EncodeElement(v, xml.StartElement{Name: name(local)})
	}
	writeElem("Name", f.bucket)
	writeElem("Prefix", q.Get("prefix"))
	writeElem("KeyMarker", q.Get("key-marker"))
	writeElem("VersionIdMarker", q.Get("version-id-marker"))
	writeBool("IsTruncated", truncated)
	if truncated {
		writeElem("NextKeyMarker", nextKey)
		writeElem("NextVersionIdMarker", nextVersion)
	}
	for _, e := range entries[start:end] {
		etag := e.ETag
		if e.DeleteMarker {
			type deleteMarkerXML struct {
				Key          string `xml:"Key"`
				VersionID    string `xml:"VersionId"`
				IsLatest     bool   `xml:"IsLatest"`
				LastModified string `xml:"LastModified"`
			}
			_ = enc.EncodeElement(deleteMarkerXML{
				Key:          e.Key,
				VersionID:    e.VersionID,
				IsLatest:     e.IsLatest,
				LastModified: e.LastModified.UTC().Format(time.RFC3339),
			}, xml.StartElement{Name: name("DeleteMarker")})
			continue
		}
		type versionXML struct {
			Key          string `xml:"Key"`
			VersionID    string `xml:"VersionId"`
			IsLatest     bool   `xml:"IsLatest"`
			LastModified string `xml:"LastModified"`
			ETag         string `xml:"ETag"`
			Size         int    `xml:"Size"`
		}
		_ = enc.EncodeElement(versionXML{
			Key:          e.Key,
			VersionID:    e.VersionID,
			IsLatest:     e.IsLatest,
			LastModified: e.LastModified.UTC().Format(time.RFC3339),
			ETag:         etag,
			Size:         len(e.Data),
		}, xml.StartElement{Name: name("Version")})
	}
	_ = enc.EncodeToken(startElem.End())
	_ = enc.Flush()
}

func (f *fakeS3) serveGetObject(w http.ResponseWriter, r *http.Request, q url.Values, live, versions []fakeS3Object) {
	prefix := "/" + f.bucket + "/"
	if !strings.HasPrefix(r.URL.Path, prefix) {
		writeS3TestError(w, http.StatusNotFound, "NoSuchBucket", "bucket not found")
		return
	}
	key := strings.TrimPrefix(r.URL.Path, prefix)
	wantVersion := q.Get("versionId")
	var found *fakeS3Object
	if wantVersion != "" {
		for i := range versions {
			if versions[i].Key == key && versions[i].VersionID == wantVersion {
				found = &versions[i]
				break
			}
		}
	} else {
		for i := range live {
			if live[i].Key == key {
				found = &live[i]
				break
			}
		}
		if found == nil {
			for i := range versions {
				if versions[i].Key == key && versions[i].IsLatest {
					found = &versions[i]
					break
				}
			}
		}
	}
	if found == nil || found.DeleteMarker {
		code := "NoSuchKey"
		if wantVersion != "" {
			code = "NoSuchVersion"
		}
		writeS3TestError(w, http.StatusNotFound, code, "object not found")
		return
	}
	if found.VersionID != "" {
		w.Header().Set("x-amz-version-id", found.VersionID)
	}
	if found.ETag != "" {
		w.Header().Set("ETag", found.ETag)
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	_, _ = w.Write(found.Data)
}

func newFakeS3Server(f *fakeS3) *httptest.Server {
	return httptest.NewServer(f)
}

func sha256HexBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

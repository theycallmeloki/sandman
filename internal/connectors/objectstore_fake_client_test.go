package connectors

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"

	"sandman/client"
)

type memoryObject struct {
	data      []byte
	etag      string
	versionID string
	checksum  string
	blobType  string
}

type memoryObjectClient struct {
	mu           sync.Mutex
	objects      map[string]memoryObject
	pageSize     int
	openErr      error
	listErr      error
	listErrAfter int
	listCalls    int
	expiredOnce  bool
	openCount    int
	openHook     func(ref ObjectRef) error
}

func newMemoryObjectClient(objs map[string]memoryObject) *memoryObjectClient {
	return &memoryObjectClient{objects: objs, pageSize: 100}
}

func (c *memoryObjectClient) List(ctx context.Context, req ObjectListRequest) (ObjectListPage, error) {
	if err := ctx.Err(); err != nil {
		return ObjectListPage{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.listCalls++
	if c.listErr != nil && (c.listErrAfter == 0 || c.listCalls >= c.listErrAfter) {
		return ObjectListPage{}, c.listErr
	}
	if req.Cursor != "" && c.expiredOnce {
		c.expiredOnce = false
		return ObjectListPage{}, &ObjectStoreError{Code: DiagInvalidConnector, Message: "cursor expired", StatusCode: 400, ExpiredCursor: true}
	}
	keys := make([]string, 0, len(c.objects))
	for k := range c.objects {
		if strings.HasPrefix(k, req.Prefix) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	offset := 0
	if req.Cursor != "" {
		if !strings.HasPrefix(req.Cursor, "mem:") {
			return ObjectListPage{}, &ObjectStoreError{Code: "source_inconsistent", Message: "bad cursor", Retryable: true}
		}
		if _, err := fmt.Sscanf(req.Cursor, "mem:%d", &offset); err != nil || offset < 0 || offset > len(keys) {
			return ObjectListPage{}, &ObjectStoreError{Code: "source_inconsistent", Message: "bad cursor", Retryable: true}
		}
	}
	pageSize := c.pageSize
	if pageSize <= 0 {
		pageSize = 100
	}
	end := offset + pageSize
	if end > len(keys) {
		end = len(keys)
	}
	page := ObjectListPage{Items: make([]ObjectListItem, 0, end-offset)}
	for _, k := range keys[offset:end] {
		o := c.objects[k]
		page.Items = append(page.Items, ObjectListItem{
			Key:       k,
			Size:      int64(len(o.data)),
			VersionID: o.versionID,
			ETag:      o.etag,
			Checksum:  o.checksum,
			Type:      o.blobType,
		})
	}
	if end < len(keys) {
		page.NextCursor = fmt.Sprintf("mem:%d", end)
	}
	return page, nil
}

func (c *memoryObjectClient) OpenObject(ctx context.Context, ref ObjectRef) (ObjectReader, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.openCount++
	if c.openErr != nil {
		err := c.openErr
		c.mu.Unlock()
		return nil, err
	}
	if c.openHook != nil {
		if err := c.openHook(ref); err != nil {
			c.mu.Unlock()
			return nil, err
		}
	}
	obj, ok := c.objects[ref.Key]
	c.mu.Unlock()
	if !ok {
		return nil, &ObjectStoreError{Code: "source_changed", Message: "object disappeared", Retryable: true}
	}
	if ref.VersionID != "" && obj.versionID != "" && ref.VersionID != obj.versionID {
		return nil, &ObjectStoreError{Code: "source_changed", Message: "version changed", Retryable: true}
	}
	if ref.ETag != "" && obj.etag != "" && ref.ETag != obj.etag {
		return nil, &ObjectStoreError{Code: "source_changed", Message: "etag changed", Retryable: true}
	}
	return &memoryObjectReader{
		Reader: bytes.NewReader(obj.data),
		observed: ObjectObserved{
			DeclaredSize: int64(len(obj.data)),
			VersionID:    obj.versionID,
			ETag:         obj.etag,
		},
	}, nil
}

func (c *memoryObjectClient) Close() error { return nil }

type memoryObjectReader struct {
	*bytes.Reader
	observed ObjectObserved
}

func (r *memoryObjectReader) Close() error             { return nil }
func (r *memoryObjectReader) Observed() ObjectObserved { return r.observed }

type memoryObjectDriver struct {
	provider string
	client   ObjectClient
	openErr  error
	caps     ObjectCapabilities
}

func (d *memoryObjectDriver) Type() string { return d.provider }

func (d *memoryObjectDriver) Capabilities() ObjectCapabilities {
	if d.caps.MaxObjectBytes == 0 {
		return ObjectCapabilities{
			VersionIdentity:  d.provider == "gcs",
			ResumableListing: true,
			Checksums:        []string{"md5", "etag"},
			ConditionalGet:   true,
			MaxObjectBytes:   HardMaxBytes,
		}
	}
	return d.caps
}

func (d *memoryObjectDriver) ConfigFromConnector(decl client.Connector) (ObjectStoreConfig, error) {
	switch decl.Source.Type {
	case "gcs":
		return GCSConfigFromConnector(decl)
	case "azure_blob":
		return AzureBlobConfigFromConnector(decl)
	default:
		return ObjectStoreConfig{}, objectConfigError("unsupported test provider " + decl.Source.Type)
	}
}

func (d *memoryObjectDriver) Open(ctx context.Context, cfg ObjectStoreConfig, creds Credentials, opts ObjectClientOptions) (ObjectClient, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if d.openErr != nil {
		return nil, d.openErr
	}
	return d.client, nil
}

var _ io.ReadCloser = (*memoryObjectReader)(nil)

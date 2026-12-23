package client

import "net/url"

type TagInfo struct {
	Name string `json:"name"`
	Ref  string `json:"ref"` // non-empty reference to the tagged object
}

func (c *Client) PutTag(name string, data []byte) error {
	_, err := c.doRaw("PUT", "/api/v1/tags/"+url.PathEscape(name), data)
	return err
}

func (c *Client) GetTag(name string) ([]byte, error) {
	return c.doRaw("GET", "/api/v1/tags/"+url.PathEscape(name), nil)
}

func (c *Client) ListTags() ([]TagInfo, error) {
	var out []TagInfo
	return out, c.do("GET", "/api/v1/tags", nil, &out)
}

// DeleteTag removes the tag ref; the blob it pointed at becomes
// unreferenced and is reclaimed by the next GC.
func (c *Client) DeleteTag(name string) error {
	return c.do("DELETE", "/api/v1/tags/"+url.PathEscape(name), nil, nil)
}

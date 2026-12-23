package client

import "net/url"

// SecretInfo is a secret's inspectable record: name, type label, and the
// system-assigned creation timestamp (the data itself is write-only).
type SecretInfo struct {
	Name    string `json:"name"`
	Type    string `json:"type"`
	Created string `json:"created"`
}

// CreateSecret stores a named typed metadata blob. The type is
// reported as "Opaque" — sandman's only secret kind.
func (c *Client) CreateSecret(name string, data map[string]string) error {
	return c.do("POST", "/api/v1/secrets", map[string]any{"name": name, "data": data}, nil)
}

func (c *Client) InspectSecret(name string) (SecretInfo, error) {
	var out SecretInfo
	return out, c.do("GET", "/api/v1/secrets/"+url.PathEscape(name), nil, &out)
}

func (c *Client) ListSecrets() ([]SecretInfo, error) {
	var out []SecretInfo
	return out, c.do("GET", "/api/v1/secrets", nil, &out)
}

// DeleteSecret removes a secret; deleting an already-removed secret is a
// no-op (idempotent in effect).
func (c *Client) DeleteSecret(name string) error {
	return c.do("DELETE", "/api/v1/secrets/"+url.PathEscape(name), nil, nil)
}

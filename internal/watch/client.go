package watch

import (
	"errors"
	"fmt"
	"net/http"

	"sandman/client"
)

// ClientRemote adapts the typed HTTP client to the watch Remote surface.
// All writes go through the normal start/put/delete/finish commit API, so
// finished watch revisions are immutable and pass through the daemon's
// authoritative publication path.
type ClientRemote struct {
	Client *client.Client
}

// NewClientRemote wraps c for watch publication.
func NewClientRemote(c *client.Client) *ClientRemote {
	return &ClientRemote{Client: c}
}

func (r *ClientRemote) StartCommit(repo, branch, description string) (string, error) {
	cm, err := r.Client.StartCommit(repo, branch, description)
	if err != nil {
		return "", err
	}
	return cm.ID, nil
}

func (r *ClientRemote) PutFile(commitID, p string, data []byte) error {
	return r.Client.PutFile(commitID, p, data)
}

func (r *ClientRemote) DeleteFile(commitID, p string) error {
	return r.Client.DeleteFile(commitID, p)
}

func (r *ClientRemote) FinishCommit(commitID, description string) (string, error) {
	cm, err := r.Client.FinishCommit(commitID, description, false)
	if err != nil {
		var conflict *client.ConflictError
		if errors.As(err, &conflict) {
			return "", fmt.Errorf("%w: %v", ErrConflict, err)
		}
		return "", err
	}
	return cm.ID, nil
}

func (r *ClientRemote) InspectCommit(commitID string) (CommitState, bool, error) {
	cm, err := r.Client.InspectCommit(commitID)
	if err != nil {
		if isNotFound(err) {
			return CommitState{}, false, nil
		}
		return CommitState{}, false, err
	}
	return CommitState{ID: cm.ID, Finished: cm.Finished}, true, nil
}

func (r *ClientRemote) DeleteCommit(commitID string) error {
	if err := r.Client.DeleteCommit(commitID); err != nil && !isNotFound(err) {
		return err
	}
	return nil
}

func isNotFound(err error) bool {
	var apiErr *client.Error
	return errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound
}

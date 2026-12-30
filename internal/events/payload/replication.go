package payload

import (
	"cmp"
	"fmt"
	"maps"

	"sandman/internal/events"
)

func Replication(kind string, fields map[string]any) events.Emission {
	link, _ := fields["linkId"].(string)
	imp, _ := fields["importId"].(string)
	repo, _ := fields["repo"].(string)
	commit, _ := fields["commit"].(string)
	data := make(map[string]any, len(fields))
	maps.Copy(data, fields)
	return events.Emission{
		Type:           kind,
		TypeVersion:    1,
		Subject:        events.Subject{Kind: "replication", ID: cmp.Or(link, imp, "replication"), Repo: repo, Commit: commit},
		Data:           data,
		IdempotencyKey: fmt.Sprintf("%s:%s:%v:%s", kind, link, fields["sequence"], imp),
	}
}

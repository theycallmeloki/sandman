package evidence

// Contains checks whether a commit derives from a target revision.
func (d Reader) Contains(commitID, target string) bool {
	return d.contains(commitID, target, map[string]bool{})
}

// contains walks a commit's transitive provenance to report
// whether it derives from target. The visited set bounds pathological cycles
// and shared ancestry.
func (d Reader) contains(commitID, target string, visited map[string]bool) bool {
	if commitID == "" || target == "" || visited[commitID] {
		return false
	}
	if commitID == target {
		return true
	}
	visited[commitID] = true
	rec, err := d.Store.LoadCommitByID(commitID)
	if err != nil || rec == nil {
		return false
	}
	for _, p := range rec.Provenance {
		if p == target || d.contains(p, target, visited) {
			return true
		}
	}
	return false
}

package daemon

import "sync"

// admissionsUnderWay counts the admissions under way for each launch nonce and
// each authored predecessor that has not yet finished with its branch. Only
// such an admission can create the run its caller asks about, so a read that
// finds no run while none is under way is final, and one that finds no run
// while another is under way is not (#563).
type admissionsUnderWay struct {
	mu     sync.Mutex
	counts map[string]int
}

// begin counts an admission for key until the returned func is first called.
// An admission ends its count while it still holds its branch, so a read that
// waited for the branch never counts the admission it waited for.
func (a *admissionsUnderWay) begin(key string) func() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.counts == nil {
		a.counts = map[string]int{}
	}
	a.counts[key]++
	var once sync.Once
	return func() {
		once.Do(func() {
			a.mu.Lock()
			defer a.mu.Unlock()
			a.counts[key]--
			if a.counts[key] == 0 {
				delete(a.counts, key)
			}
		})
	}
}

func (a *admissionsUnderWay) count(key string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.counts[key]
}

func launchUnderWayKey(repoID, branch, launchNonce string) string {
	return "launch\x00" + repoID + "\x00" + branch + "\x00" + launchNonce
}

func authoredUnderWayKey(predecessorID string) string {
	return "authored\x00" + predecessorID
}

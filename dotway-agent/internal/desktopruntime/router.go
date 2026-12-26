package desktopruntime

// ScopeRank is an internal ordering only. A candidate is eligible as a
// fallback only when it carries the same scope token and is equivalent or
// narrower than the originally authorized scope.
type ScopeRank uint8

const (
	ScopeNone ScopeRank = iota
	ScopeRegion
	ScopeWindow
	ScopeDisplay
	ScopeAggregate
)

type Candidate struct {
	ID         string
	ScopeToken string
	Scope      ScopeRank
	Available  bool
	Denied     bool
	Protected  bool
}

func SelectCandidate(scopeToken string, authorized ScopeRank, candidates []Candidate) (Candidate, error) {
	for _, c := range candidates {
		if c.Denied {
			return Candidate{}, &Error{Category: "SCOPE_DENIED", Message: "candidate denied by scope policy"}
		}
		if c.Protected {
			return Candidate{}, &Error{Category: "PROTECTED_CONTENT", Message: "candidate is protected"}
		}
		if !c.Available {
			continue
		}
		if c.ScopeToken != scopeToken || c.Scope > authorized || c.Scope == ScopeNone {
			continue
		}
		return c, nil
	}
	return Candidate{}, backendUnavailable("no equivalent or narrower backend candidate is available")
}

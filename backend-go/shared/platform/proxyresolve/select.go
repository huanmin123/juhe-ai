package proxyresolve

import "strings"

// Candidate is an assignable pool member joined with its profile.
type Candidate struct {
	Member  Member
	Profile Profile
}

// SelectMember chooses a member by the pool strategy. It filters disabled
// members/profiles and profiles whose proxy detection status is failed.
//
// round_robin: minimum current lease count, tie by priority then profile ID.
// weighted: minimum leases/weight (integer cross multiplication), tie by
// priority then profile ID. This is allocation by account count, not a
// per-request cursor (proxy design §6.3/§6.4).
func SelectMember(
	strategy string,
	candidates []Candidate,
	leaseCounts map[string]int,
) (Candidate, bool) {
	assignable := make([]Candidate, 0, len(candidates))
	for _, candidate := range candidates {
		if !memberAssignable(candidate.Member, candidate.Profile) {
			continue
		}
		assignable = append(assignable, candidate)
	}
	if len(assignable) == 0 {
		return Candidate{}, false
	}
	if strings.EqualFold(strings.TrimSpace(strategy), "weighted") {
		return selectWeighted(assignable, leaseCounts), true
	}
	return selectRoundRobin(assignable, leaseCounts), true
}

func selectRoundRobin(candidates []Candidate, leaseCounts map[string]int) Candidate {
	best := candidates[0]
	for _, candidate := range candidates[1:] {
		if roundRobinBefore(candidate, best, leaseCounts) {
			best = candidate
		}
	}
	return best
}

func roundRobinBefore(left, right Candidate, leaseCounts map[string]int) bool {
	leftLeases := leaseCounts[left.Profile.ID]
	rightLeases := leaseCounts[right.Profile.ID]
	if leftLeases != rightLeases {
		return leftLeases < rightLeases
	}
	if left.Member.Priority != right.Member.Priority {
		return left.Member.Priority < right.Member.Priority
	}
	return left.Profile.ID < right.Profile.ID
}

func selectWeighted(candidates []Candidate, leaseCounts map[string]int) Candidate {
	best := candidates[0]
	for _, candidate := range candidates[1:] {
		if weightedBefore(candidate, best, leaseCounts) {
			best = candidate
		}
	}
	return best
}

func weightedBefore(left, right Candidate, leaseCounts map[string]int) bool {
	leftWeight := normalizedWeight(left.Member.Weight)
	rightWeight := normalizedWeight(right.Member.Weight)
	leftLeases := int64(leaseCounts[left.Profile.ID])
	rightLeases := int64(leaseCounts[right.Profile.ID])
	// leftLeases/leftWeight < rightLeases/rightWeight.
	leftProduct := leftLeases * int64(rightWeight)
	rightProduct := rightLeases * int64(leftWeight)
	if leftProduct != rightProduct {
		return leftProduct < rightProduct
	}
	if left.Member.Priority != right.Member.Priority {
		return left.Member.Priority < right.Member.Priority
	}
	return left.Profile.ID < right.Profile.ID
}

func normalizedWeight(weight int) int {
	if weight < 1 {
		return 1
	}
	return weight
}

// memberAssignable is the single shared assignability gate used by selection
// and the resolver: member and profile enabled, and proxy detection status is
// not failed (unknown/warning/passed remain assignable).
func memberAssignable(member Member, profile Profile) bool {
	return member.Enabled && profileAssignable(profile)
}

func profileAssignable(profile Profile) bool {
	if !profile.Enabled {
		return false
	}
	return strings.TrimSpace(profile.TestStatus) != "failed"
}

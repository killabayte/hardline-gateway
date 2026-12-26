package review

// Size returns how many bytes of content a review counts as holding, and
// Used how many a store counts for all of its reviews.
func Size(r *Review) int { return r.size }

func Used(s *Store) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.used
}

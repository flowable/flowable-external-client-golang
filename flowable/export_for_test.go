package flowable

// MayKeepDrainingForTest exposes the drain decision so a test can check that
// Stop and Unsubscribe racing cannot leave a budget behind.
func (s *Subscription) MayKeepDrainingForTest() bool {
	return s.mayKeepDraining()
}

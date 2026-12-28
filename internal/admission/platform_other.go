//go:build !linux

package admission

// Keep Go accounting available when Linux's procfs and memory controller
// interfaces are unavailable.
func newPlatformSampler() func(*Sample) {
	return func(*Sample) {}
}

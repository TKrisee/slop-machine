//go:build !darwin

package credential

// NewSystem is the system's credential store. Where none is available every
// call fails, so the app refuses to save secrets.
func NewSystem() Backend { return system{} }

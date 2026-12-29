package credential

// NewSystem is the Windows Credential Manager.
func NewSystem() Backend { return system{} }

//go:build !windows

package platform

import (
	"errors"
	"os"
)

func (SystemDrives) Offer(string, *int) (string, int) { return "", 0 }

func (SystemDrives) Do(string, Drive) error { return errors.ErrUnsupported }

// DriveStep is for Windows, where the app starts itself once more for it.
func DriveStep([]string) (asked bool, code int) { return false, 0 }

// ShareContent is for Windows. On the other systems a clone is made in one step.
func ShareContent(_, _ *os.File) error { return errors.ErrUnsupported }

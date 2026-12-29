package fence

import (
	"errors"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// lowToken is this process's token at the low integrity level. Windows
// refuses its writes and deletes on everything not labelled low itself.
var lowToken = sync.OnceValues(func() (windows.Token, error) {
	var own, low windows.Token
	const access = windows.TOKEN_DUPLICATE | windows.TOKEN_QUERY | windows.TOKEN_ADJUST_DEFAULT | windows.TOKEN_ASSIGN_PRIMARY
	if err := windows.OpenProcessToken(windows.CurrentProcess(), access, &own); err != nil {
		return 0, err
	}
	defer own.Close()
	if err := windows.DuplicateTokenEx(own, access, nil, windows.SecurityImpersonation, windows.TokenPrimary, &low); err != nil {
		return 0, err
	}
	sid, err := windows.CreateWellKnownSid(windows.WinLowLabelSid)
	if err != nil {
		return 0, err
	}
	label := windows.Tokenmandatorylabel{Label: windows.SIDAndAttributes{Sid: sid, Attributes: windows.SE_GROUP_INTEGRITY}}
	return low, windows.SetTokenInformation(low, windows.TokenIntegrityLevel, (*byte)(unsafe.Pointer(&label)), label.Size())
})

// The labels of a folder in which low-integrity processes may write, and of one
// in which they may not. Everything below it gets the same.
const lowLabel, mediumLabel = "(ML;OICI;NW;;;LW)", "(ML;OICI;NW;;;ME)"

func labelled(dir, as string) (bool, error) {
	have, err := windows.GetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.LABEL_SECURITY_INFORMATION)
	return err == nil && strings.Contains(have.String(), as), err // one that it got from the folder above says so
}

func closeFolder(dir string) error {
	if open, err := labelled(dir, lowLabel); err != nil || !open {
		return err
	}
	return label(dir, mediumLabel)
}

func shareFolder(root, dir string) error {
	if open, err := labelled(root, lowLabel); err != nil || !open {
		return err
	}
	return label(dir, lowLabel)
}

func label(dir, as string) error {
	if have, err := labelled(dir, as); err != nil || have {
		return err
	}
	want, err := windows.SecurityDescriptorFromString("S:" + as)
	if err != nil {
		return err
	}
	sacl, _, err := want.SACL()
	if err != nil {
		return err
	}
	set := func() error {
		return windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.LABEL_SECURITY_INFORMATION, nil, nil, nil, sacl)
	}
	if err = set(); errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		if err = mayLabel(dir); err == nil {
			err = set()
		}
	}
	return err
}

// mayLabel gives the user the right that a label takes, for dir and everything
// below it. In a folder of theirs outside their home folder, such as one
// directly in C:\, they often may only change files, but its owner may do this.
func mayLabel(dir string) error {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	have, err := windows.GetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	access, _, err := have.DACL()
	if err != nil {
		return err
	}
	access, err = windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{{
		AccessPermissions: windows.WRITE_OWNER, AccessMode: windows.GRANT_ACCESS, Inheritance: windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT,
		Trustee: windows.TRUSTEE{TrusteeForm: windows.TRUSTEE_IS_SID, TrusteeType: windows.TRUSTEE_IS_USER, TrusteeValue: windows.TrusteeValueFromSID(user.User.Sid)},
	}}, access)
	runtime.KeepAlive(user) // the entry has only its address
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, access, nil)
}

func apply(cmd *exec.Cmd, roots []string) error {
	token, err := lowToken()
	if err != nil {
		return err
	}
	for _, root := range roots {
		if err := label(root, lowLabel); err != nil {
			return err
		}
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Token = syscall.Token(token)
	// The app's own console belongs to a higher level, so the command gets one.
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_NO_WINDOW
	return nil
}

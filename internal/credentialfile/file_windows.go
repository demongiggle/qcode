package credentialfile

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
)

func currentSID() (*windows.SID, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, fmt.Errorf("get current user: %w", err)
	}
	return user.User.Sid, nil
}

// Check the handle used for I/O so a path swap cannot substitute another
// file between inspecting the security descriptor and reading the secret.
func checkHandle(h windows.Handle, user *windows.SID, creating bool) error {
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return err
	}
	if info.FileAttributes&(windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DIRECTORY) != 0 {
		return errors.New("credential must be a regular file without a reparse point")
	}
	sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("read credential permissions: %w", err)
	}
	return checkDescriptor(sd, user, creating)
}

func checkDescriptor(sd *windows.SECURITY_DESCRIPTOR, user *windows.SID, creating bool) error {
	owner, _, err := sd.Owner()
	if err != nil || owner == nil || !owner.Equals(user) {
		return errors.New("credential must be owned by the current user")
	}
	acl, _, err := sd.DACL()
	if err != nil || acl == nil || acl.AceCount == 0 {
		return errors.New("credential requires a nonempty access control list")
	}
	if creating {
		if acl.AceCount != 1 {
			return errors.New("new credential must have exactly one access entry")
		}
		control, _, err := sd.Control()
		if err != nil || control&windows.SE_DACL_PROTECTED == 0 {
			return errors.New("credential must be protected from permission inheritance")
		}
	}
	// Conservatively reject broad grants even when another entry denies
	// some of those rights. Never interpret an unfamiliar ACE as a deny.
	for i := uint32(0); i < uint32(acl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(acl, i, &ace); err != nil {
			return fmt.Errorf("read credential access entry: %w", err)
		}
		if creating && (ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE || ace.Header.AceFlags != 0) {
			return errors.New("new credential requires an explicit owner grant")
		}
		if ace.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0 || ace.Header.AceType == windows.ACCESS_DENIED_ACE_TYPE {
			continue
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			return errors.New("unsupported credential access entry")
		}
		// SidStart is the first DWORD of the variable-length SID in an allow ACE.
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		if sid.Equals(user) {
			continue
		}
		if !creating && (sid.IsWellKnown(windows.WinLocalSystemSid) || sid.IsWellKnown(windows.WinBuiltinAdministratorsSid)) {
			continue
		}
		return errors.New("credential grants access to another user or group")
	}
	return nil
}

func Open(path string) (*os.File, error) {
	return openChecked(path, windows.GENERIC_READ)
}

func CheckReplacement(path string) error {
	f, err := openChecked(path, windows.READ_CONTROL|windows.FILE_READ_ATTRIBUTES)
	if err != nil {
		return fmt.Errorf("check existing credential %q: %w", path, err)
	}
	return f.Close()
}

func openChecked(path string, access uint32) (*os.File, error) {
	user, err := currentSID()
	if err != nil {
		return nil, err
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(name, access, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	if err := checkHandle(h, user, false); err != nil {
		windows.CloseHandle(h)
		return nil, err
	}
	return os.NewFile(uintptr(h), path), nil
}

// CreateTemp sets the owner and a protected, user-only DACL at creation.
// Verify it before writing, including on volumes that ignore Windows ACLs.
func CreateTemp(dir, prefix string) (*os.File, error) {
	user, err := currentSID()
	if err != nil {
		return nil, err
	}
	sid := user.String()
	sd, err := windows.SecurityDescriptorFromString("O:" + sid + "D:P(A;;FA;;;" + sid + ")")
	if err != nil {
		return nil, err
	}
	sa := windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(sa))
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, prefix+hex.EncodeToString(nonce[:]))
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, &sa, windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, &os.PathError{Op: "create", Path: path, Err: err}
	}
	if err := checkHandle(h, user, true); err != nil {
		windows.CloseHandle(h)
		os.Remove(path)
		return nil, err
	}
	return os.NewFile(uintptr(h), path), nil
}

package credentialfile

import (
	"os"
	"testing"

	"golang.org/x/sys/windows"
)

func TestWindowsCredentialDescriptor(t *testing.T) {
	user, err := currentSID()
	if err != nil {
		t.Fatal(err)
	}
	owner := "O:" + user.String()
	allow := "(A;;FA;;;" + user.String() + ")"
	for _, tc := range []struct {
		name, sddl       string
		readOK, createOK bool
	}{
		{"private", owner + "D:P" + allow, true, true},
		{"trusted", owner + "D:P" + allow + "(A;;FA;;;SY)(A;;FA;;;BA)", true, false},
		{"wrong owner", "O:WD" + "D:P" + allow, false, false},
		{"missing DACL", owner, false, false},
		{"empty DACL", owner + "D:P", false, false},
		{"unprotected", owner + "D:" + allow, true, false},
		{"everyone read", owner + "D:P" + allow + "(A;;FR;;;WD)", false, false},
		{"users write", owner + "D:P" + allow + "(A;;FW;;;BU)", false, false},
		{"inherited access", owner + "D:P" + allow + "(A;ID;FR;;;AU)", false, false},
		{"deny only for guests", owner + "D:P(D;;FR;;;BG)" + allow, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sd, err := windows.SecurityDescriptorFromString(tc.sddl)
			if err != nil {
				t.Fatal(err)
			}
			if err := checkDescriptor(sd, user, false); (err == nil) != tc.readOK {
				t.Errorf("read validation: %v, want accepted=%v", err, tc.readOK)
			}
			if err := checkDescriptor(sd, user, true); (err == nil) != tc.createOK {
				t.Errorf("creation validation: %v, want accepted=%v", err, tc.createOK)
			}
		})
	}
}

func TestWindowsCredentialFileAccess(t *testing.T) {
	f, err := CreateTemp(t.TempDir(), "key-")
	if err != nil {
		t.Fatal(err)
	}
	path := f.Name()
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := CheckReplacement(path); err != nil {
		t.Fatal(err)
	}
	reader, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	reader.Close()

	user, err := currentSID()
	if err != nil {
		t.Fatal(err)
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;" + user.String() + ")(A;;FR;;;WD)")
	if err != nil {
		t.Fatal(err)
	}
	acl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadFile(path); err != nil {
		t.Fatalf("fixture must still be readable by the current user: %v", err)
	}
	if reader, err := Open(path); err == nil {
		reader.Close()
		t.Error("accepted a credential readable by Everyone")
	}
	if err := CheckReplacement(path); err == nil {
		t.Error("allowed replacement of a credential readable by Everyone")
	}
}

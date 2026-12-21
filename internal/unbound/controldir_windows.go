package unbound

import (
	"fmt"
	"os"

	"golang.org/x/sys/windows"
)

// controlDirSDDL: SYSTEM and the administrators, and LocalService, which Unbound runs as and which reads its server
// key there, only read. Protected: users, who may read the rest of C:\ProgramData\OffLok (the log), may not read
// these keys, which would let them command Unbound.
const controlDirSDDL = "D:PAI(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;0x1200a9;;;LS)"

// PrepareControlDir makes dir readable by SYSTEM, the administrators and LocalService only; its files inherit that.
func PrepareControlDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return err
	}
	attrs, err := windows.GetFileAttributes(p)
	if err != nil {
		return err
	}
	if attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || attrs&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return fmt.Errorf("%s is not a plain folder", dir)
	}
	sd, err := windows.SecurityDescriptorFromString(controlDirSDDL)
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	// Set again at every start: what is in the folder takes it too.
	if err := windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		return fmt.Errorf("%s: set its permissions: %w", dir, err)
	}
	return nil
}

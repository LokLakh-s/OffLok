package main

import (
	"errors"

	"golang.org/x/sys/windows"
)

// The local channel's name may be taken by any user while offlokd is not running (a restart, an update): offlokd
// then runs without it and tries again, rather than leave the machine without OffLok. Another offlokd is told
// apart by this mutex, which only a service or an administrator can create (SeCreateGlobalPrivilege).
const retryChannel = true

const instanceMutex = `Global\OffLok-offlokd`

// singleInstance makes sure no other offlokd runs, and returns what lets the next one start.
func singleInstance() (func(), error) {
	name, err := windows.UTF16PtrFromString(instanceMutex)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateMutex(nil, false, name)
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		windows.CloseHandle(h)
		return nil, errors.New("another offlokd is running")
	}
	if err != nil {
		return nil, err
	}
	return func() { windows.CloseHandle(h) }, nil
}

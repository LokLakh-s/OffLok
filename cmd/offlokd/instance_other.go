//go:build !windows

package main

// On Linux and macOS the local channel lives in a folder only root writes: nobody else can take its name, and
// systemd and launchd run one offlokd.
const retryChannel = false

func singleInstance() (func(), error) { return func() {}, nil }

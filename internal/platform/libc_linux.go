//go:build linux

package platform

import (
	"path/filepath"
	"sync"
)

var (
	hostLibcOnce sync.Once
	hostLibcVal  string
)

// detectHostLibc probes the Linux host's C library once per process.
// It inspects /bin/sh's ELF PT_INTERP first, then checks standard musl dynamic
// linker locations before defaulting to glibc.
func detectHostLibc() string {
	hostLibcOnce.Do(func() {
		hostLibcVal = probeHostLibc()
	})
	return hostLibcVal
}

func probeHostLibc() string {
	if libc, ok := DetectLibcFromELF("/bin/sh"); ok {
		return libc
	}
	for _, pattern := range []string{"/lib/ld-musl-*.so.1", "/lib64/ld-musl-*.so.1"} {
		if matches, err := filepath.Glob(pattern); err == nil && len(matches) > 0 {
			return LibcMusl
		}
	}
	return LibcGlibc
}

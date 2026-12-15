package platform

import (
	"debug/elf"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
)

const (
	// EnvLibc is the environment variable that overrides Linux libc detection.
	EnvLibc = "N1_LIBC"
	// LibcGlibc identifies GNU C Library (glibc) Linux hosts.
	LibcGlibc = "glibc"
	// LibcMusl identifies musl libc Linux hosts.
	LibcMusl = "musl"
)

// ErrInvalidLibc indicates that N1_LIBC is set to an unsupported value.
var ErrInvalidLibc = errors.New("invalid N1_LIBC value")

// Platform identifies a host environment using Node.js process.platform and
// process.arch conventions, plus the C library flavor on Linux.
type Platform struct {
	OS   string // Node.js process.platform: "linux", "darwin", "win32", ...
	CPU  string // Node.js process.arch: "x64", "arm64", "ia32", "arm", ...
	Libc string // "glibc" or "musl" on linux; "" on non-linux
}

// Detect returns the current host Platform. On Linux, it checks N1_LIBC freshly
// on each call and returns an error wrapping ErrInvalidLibc for invalid non-empty
// values; when N1_LIBC is unset or empty, it falls back to the cached host libc
// probe.
func Detect() (Platform, error) {
	p := FromGo(runtime.GOOS, runtime.GOARCH, "")
	if p.OS != "linux" {
		return p, nil
	}
	if raw := strings.TrimSpace(os.Getenv(EnvLibc)); raw != "" {
		val := strings.ToLower(raw)
		switch val {
		case LibcGlibc, LibcMusl:
			p.Libc = val
			return p, nil
		default:
			return Platform{}, fmt.Errorf("%w: %q (expected %q or %q)", ErrInvalidLibc, raw, LibcGlibc, LibcMusl)
		}
	}
	p.Libc = detectHostLibc()
	return p, nil
}

// Current returns the current host Platform, falling back to OS-detected libc
// if Detect returns an error (such as an invalid N1_LIBC value).
func Current() Platform {
	p, err := Detect()
	if err != nil {
		return FromGo(runtime.GOOS, runtime.GOARCH, detectHostLibc())
	}
	return p
}

// FromGo maps Go GOOS/GOARCH values and an optional libc name to an npm Platform.
// Libc is cleared for non-Linux targets.
func FromGo(goos, goarch, libc string) Platform {
	osName := mapGOOS(goos)
	if osName != "linux" {
		libc = ""
	}
	return Platform{
		OS:   osName,
		CPU:  mapGOARCH(goarch),
		Libc: libc,
	}
}

// DetectLibcFromELF inspects an ELF binary at path and classifies its C library
// from its PT_INTERP program header. It returns ("musl", true) when the dynamic
// linker path contains "ld-musl", ("glibc", true) for any other non-empty
// interpreter, and ("", false) when the file cannot be read, is not an ELF
// binary, or has no PT_INTERP segment.
func DetectLibcFromELF(path string) (string, bool) {
	f, err := elf.Open(path)
	if err != nil {
		return "", false
	}
	defer func() {
		_ = f.Close()
	}()

	const maxInterpBytes = 4096
	for _, prog := range f.Progs {
		if prog.Type != elf.PT_INTERP {
			continue
		}
		data, err := io.ReadAll(io.LimitReader(prog.Open(), maxInterpBytes))
		if err != nil {
			return "", false
		}
		interp := string(data)
		if idx := strings.IndexByte(interp, 0); idx >= 0 {
			interp = interp[:idx]
		}
		interp = strings.TrimSpace(interp)
		if interp == "" {
			return "", false
		}
		if strings.Contains(interp, "ld-musl") {
			return LibcMusl, true
		}
		return LibcGlibc, true
	}
	return "", false
}

// IsZero reports whether all Platform fields are empty.
func (p Platform) IsZero() bool {
	return p.OS == "" && p.CPU == "" && p.Libc == ""
}

// String formats the platform as "<os>-<cpu> (<libc>)" when Libc is set, or
// "<os>-<cpu>" otherwise.
func (p Platform) String() string {
	if p.IsZero() {
		return ""
	}
	base := p.OS
	if p.CPU != "" {
		if base != "" {
			base += "-" + p.CPU
		} else {
			base = p.CPU
		}
	}
	if p.Libc != "" {
		if base != "" {
			return base + " (" + p.Libc + ")"
		}
		return "(" + p.Libc + ")"
	}
	return base
}

// Matches reports whether p satisfies npm's os, cpu, and libc constraints using
// npm-install-checks semantics. The libc constraint is evaluated only when
// p.OS == "linux" and p.Libc != ""; on non-Linux hosts (or when p.Libc is
// empty), libcList is ignored.
func (p Platform) Matches(osList, cpuList, libcList []string) bool {
	if !matchList(p.OS, osList) {
		return false
	}
	if !matchList(p.CPU, cpuList) {
		return false
	}
	if p.OS == "linux" && p.Libc != "" {
		if !matchList(p.Libc, libcList) {
			return false
		}
	}
	return true
}

func matchList(hostValue string, list []string) bool {
	var (
		nonEmpty      int
		firstEntry    string
		hasPositive   bool
		positiveMatch bool
	)
	for _, raw := range list {
		entry := strings.TrimSpace(raw)
		if entry == "" {
			continue
		}
		nonEmpty++
		if nonEmpty == 1 {
			firstEntry = entry
		}
		if blocked, negated := strings.CutPrefix(entry, "!"); negated {
			if blocked == hostValue {
				return false
			}
			continue
		}
		hasPositive = true
		if entry == hostValue {
			positiveMatch = true
		}
	}
	if nonEmpty == 0 {
		return true
	}
	if nonEmpty == 1 && firstEntry == "any" {
		return true
	}
	if !hasPositive {
		return true
	}
	return positiveMatch
}

func mapGOOS(goos string) string {
	switch goos {
	case "windows":
		return "win32"
	case "solaris":
		return "sunos"
	default:
		return goos
	}
}

func mapGOARCH(goarch string) string {
	switch goarch {
	case "amd64":
		return "x64"
	case "386":
		return "ia32"
	case "ppc64le":
		return "ppc64"
	case "mips64le":
		return "mips64el"
	default:
		return goarch
	}
}

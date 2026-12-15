package platform_test

import (
	"bytes"
	"debug/elf"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/tako-dayo8/n1/internal/platform"
)

func TestConstants(t *testing.T) {
	if platform.EnvLibc != "N1_LIBC" {
		t.Errorf("EnvLibc = %q, want %q", platform.EnvLibc, "N1_LIBC")
	}
	if platform.LibcGlibc != "glibc" {
		t.Errorf("LibcGlibc = %q, want %q", platform.LibcGlibc, "glibc")
	}
	if platform.LibcMusl != "musl" {
		t.Errorf("LibcMusl = %q, want %q", platform.LibcMusl, "musl")
	}
}

func TestFromGo(t *testing.T) {
	tests := []struct {
		name   string
		goos   string
		goarch string
		libc   string
		want   platform.Platform
	}{
		{
			name:   "linux amd64 glibc",
			goos:   "linux",
			goarch: "amd64",
			libc:   platform.LibcGlibc,
			want:   platform.Platform{OS: "linux", CPU: "x64", Libc: "glibc"},
		},
		{
			name:   "linux amd64 musl",
			goos:   "linux",
			goarch: "amd64",
			libc:   platform.LibcMusl,
			want:   platform.Platform{OS: "linux", CPU: "x64", Libc: "musl"},
		},
		{
			name:   "linux amd64 empty libc",
			goos:   "linux",
			goarch: "amd64",
			libc:   "",
			want:   platform.Platform{OS: "linux", CPU: "x64", Libc: ""},
		},
		{
			name:   "linux arm64 glibc",
			goos:   "linux",
			goarch: "arm64",
			libc:   platform.LibcGlibc,
			want:   platform.Platform{OS: "linux", CPU: "arm64", Libc: "glibc"},
		},
		{
			name:   "darwin arm64 clears libc",
			goos:   "darwin",
			goarch: "arm64",
			libc:   platform.LibcGlibc,
			want:   platform.Platform{OS: "darwin", CPU: "arm64", Libc: ""},
		},
		{
			name:   "darwin amd64",
			goos:   "darwin",
			goarch: "amd64",
			libc:   "",
			want:   platform.Platform{OS: "darwin", CPU: "x64", Libc: ""},
		},
		{
			name:   "windows amd64 clears libc",
			goos:   "windows",
			goarch: "amd64",
			libc:   platform.LibcMusl,
			want:   platform.Platform{OS: "win32", CPU: "x64", Libc: ""},
		},
		{
			name:   "windows arm64",
			goos:   "windows",
			goarch: "arm64",
			libc:   "",
			want:   platform.Platform{OS: "win32", CPU: "arm64", Libc: ""},
		},
		{
			name:   "windows 386 maps to win32 ia32",
			goos:   "windows",
			goarch: "386",
			libc:   "",
			want:   platform.Platform{OS: "win32", CPU: "ia32", Libc: ""},
		},
		{
			name:   "linux ppc64le maps to ppc64",
			goos:   "linux",
			goarch: "ppc64le",
			libc:   platform.LibcGlibc,
			want:   platform.Platform{OS: "linux", CPU: "ppc64", Libc: "glibc"},
		},
		{
			name:   "linux mips64le maps to mips64el",
			goos:   "linux",
			goarch: "mips64le",
			libc:   platform.LibcGlibc,
			want:   platform.Platform{OS: "linux", CPU: "mips64el", Libc: "glibc"},
		},
		{
			name:   "solaris amd64 maps to sunos x64 and clears libc",
			goos:   "solaris",
			goarch: "amd64",
			libc:   platform.LibcGlibc,
			want:   platform.Platform{OS: "sunos", CPU: "x64", Libc: ""},
		},
		{
			name:   "passthrough freebsd amd64",
			goos:   "freebsd",
			goarch: "amd64",
			libc:   "",
			want:   platform.Platform{OS: "freebsd", CPU: "x64", Libc: ""},
		},
		{
			name:   "passthrough openbsd arm64",
			goos:   "openbsd",
			goarch: "arm64",
			libc:   "",
			want:   platform.Platform{OS: "openbsd", CPU: "arm64", Libc: ""},
		},
		{
			name:   "passthrough netbsd arm",
			goos:   "netbsd",
			goarch: "arm",
			libc:   "",
			want:   platform.Platform{OS: "netbsd", CPU: "arm", Libc: ""},
		},
		{
			name:   "passthrough aix ppc64",
			goos:   "aix",
			goarch: "ppc64",
			libc:   "",
			want:   platform.Platform{OS: "aix", CPU: "ppc64", Libc: ""},
		},
		{
			name:   "passthrough android arm64",
			goos:   "android",
			goarch: "arm64",
			libc:   "",
			want:   platform.Platform{OS: "android", CPU: "arm64", Libc: ""},
		},
		{
			name:   "passthrough linux s390x",
			goos:   "linux",
			goarch: "s390x",
			libc:   platform.LibcGlibc,
			want:   platform.Platform{OS: "linux", CPU: "s390x", Libc: "glibc"},
		},
		{
			name:   "passthrough linux riscv64",
			goos:   "linux",
			goarch: "riscv64",
			libc:   platform.LibcGlibc,
			want:   platform.Platform{OS: "linux", CPU: "riscv64", Libc: "glibc"},
		},
		{
			name:   "passthrough linux loong64",
			goos:   "linux",
			goarch: "loong64",
			libc:   platform.LibcGlibc,
			want:   platform.Platform{OS: "linux", CPU: "loong64", Libc: "glibc"},
		},
		{
			name:   "passthrough unknown os and arch",
			goos:   "plan9",
			goarch: "wasm",
			libc:   platform.LibcMusl,
			want:   platform.Platform{OS: "plan9", CPU: "wasm", Libc: ""},
		},
	}

	for i := range tests {
		tc := tests[i]
		t.Run(tc.name, func(t *testing.T) {
			got := platform.FromGo(tc.goos, tc.goarch, tc.libc)
			if got != tc.want {
				t.Errorf("FromGo(%q, %q, %q) = %+v, want %+v", tc.goos, tc.goarch, tc.libc, got, tc.want)
			}
		})
	}
}

func TestPlatformStringAndIsZero(t *testing.T) {
	tests := []struct {
		name     string
		p        platform.Platform
		wantStr  string
		wantZero bool
	}{
		{
			name:     "zero value",
			p:        platform.Platform{},
			wantStr:  "",
			wantZero: true,
		},
		{
			name:     "linux x64 glibc",
			p:        platform.Platform{OS: "linux", CPU: "x64", Libc: "glibc"},
			wantStr:  "linux-x64 (glibc)",
			wantZero: false,
		},
		{
			name:     "linux arm64 musl",
			p:        platform.Platform{OS: "linux", CPU: "arm64", Libc: "musl"},
			wantStr:  "linux-arm64 (musl)",
			wantZero: false,
		},
		{
			name:     "darwin arm64 without libc",
			p:        platform.Platform{OS: "darwin", CPU: "arm64"},
			wantStr:  "darwin-arm64",
			wantZero: false,
		},
		{
			name:     "win32 x64 without libc",
			p:        platform.Platform{OS: "win32", CPU: "x64"},
			wantStr:  "win32-x64",
			wantZero: false,
		},
		{
			name:     "os only",
			p:        platform.Platform{OS: "linux"},
			wantStr:  "linux",
			wantZero: false,
		},
		{
			name:     "cpu only",
			p:        platform.Platform{CPU: "x64"},
			wantStr:  "x64",
			wantZero: false,
		},
		{
			name:     "libc only",
			p:        platform.Platform{Libc: "musl"},
			wantStr:  "(musl)",
			wantZero: false,
		},
		{
			name:     "os and libc without cpu",
			p:        platform.Platform{OS: "linux", Libc: "glibc"},
			wantStr:  "linux (glibc)",
			wantZero: false,
		},
		{
			name:     "cpu and libc without os",
			p:        platform.Platform{CPU: "x64", Libc: "musl"},
			wantStr:  "x64 (musl)",
			wantZero: false,
		},
	}

	for i := range tests {
		tc := tests[i]
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.p.IsZero(); got != tc.wantZero {
				t.Errorf("%+v.IsZero() = %v, want %v", tc.p, got, tc.wantZero)
			}
			if got := tc.p.String(); got != tc.wantStr {
				t.Errorf("%+v.String() = %q, want %q", tc.p, got, tc.wantStr)
			}
		})
	}
}

func TestPlatformMatches(t *testing.T) {
	linuxGlibc := platform.Platform{OS: "linux", CPU: "x64", Libc: "glibc"}
	linuxMusl := platform.Platform{OS: "linux", CPU: "x64", Libc: "musl"}
	linuxNoLibc := platform.Platform{OS: "linux", CPU: "x64", Libc: ""}
	darwinArm64 := platform.Platform{OS: "darwin", CPU: "arm64"}
	win32X64 := platform.Platform{OS: "win32", CPU: "x64"}

	tests := []struct {
		name string
		host platform.Platform
		os   []string
		cpu  []string
		libc []string
		want bool
	}{
		// Empty lists
		{
			name: "nil lists match",
			host: linuxGlibc,
			want: true,
		},
		{
			name: "empty slices match",
			host: darwinArm64,
			os:   []string{},
			cpu:  []string{},
			libc: []string{},
			want: true,
		},
		{
			name: "whitespace-only entries treated as empty",
			host: linuxGlibc,
			os:   []string{"", "  ", "\t"},
			cpu:  []string{" "},
			libc: []string{""},
			want: true,
		},

		// Wildcard "any"
		{
			name: "single any matches all three lists",
			host: linuxGlibc,
			os:   []string{"any"},
			cpu:  []string{"any"},
			libc: []string{"any"},
			want: true,
		},
		{
			name: "single any with surrounding whitespace matches",
			host: win32X64,
			os:   []string{" any "},
			cpu:  []string{"any"},
			want: true,
		},
		{
			name: "any with empty entries only is still single any",
			host: win32X64,
			os:   []string{"", "any", "  "},
			want: true,
		},
		{
			name: "any combined with another positive entry is not wildcard",
			host: linuxGlibc,
			os:   []string{"any", "darwin"},
			want: false,
		},
		{
			name: "uppercase ANY is not wildcard",
			host: linuxGlibc,
			os:   []string{"ANY"},
			want: false,
		},

		// Positive matches and non-matches
		{
			name: "positive os and cpu match",
			host: linuxGlibc,
			os:   []string{"linux"},
			cpu:  []string{"x64"},
			want: true,
		},
		{
			name: "positive multi-entry list matches",
			host: darwinArm64,
			os:   []string{"linux", "darwin"},
			cpu:  []string{"x64", "arm64"},
			want: true,
		},
		{
			name: "positive os mismatch",
			host: linuxGlibc,
			os:   []string{"darwin", "win32"},
			cpu:  []string{"x64"},
			want: false,
		},
		{
			name: "positive cpu mismatch",
			host: linuxGlibc,
			os:   []string{"linux"},
			cpu:  []string{"arm64"},
			want: false,
		},

		// Case sensitivity
		{
			name: "os match is case-sensitive (Linux != linux)",
			host: linuxGlibc,
			os:   []string{"Linux"},
			want: false,
		},
		{
			name: "cpu match is case-sensitive (X64 != x64)",
			host: linuxGlibc,
			cpu:  []string{"X64"},
			want: false,
		},
		{
			name: "libc match is case-sensitive (GLIBC != glibc)",
			host: linuxGlibc,
			libc: []string{"GLIBC"},
			want: false,
		},
		{
			name: "negation is case-sensitive (!Linux does not block linux)",
			host: linuxGlibc,
			os:   []string{"!Linux"},
			want: true,
		},

		// Negated-only lists
		{
			name: "negated-only allows non-excluded host",
			host: linuxGlibc,
			os:   []string{"!win32"},
			want: true,
		},
		{
			name: "negated-only blocks excluded host",
			host: win32X64,
			os:   []string{"!win32"},
			want: false,
		},
		{
			name: "multiple negations allow non-matching host",
			host: linuxGlibc,
			os:   []string{"!win32", "!darwin"},
			want: true,
		},
		{
			name: "multiple negations block matching host",
			host: darwinArm64,
			os:   []string{"!win32", "!darwin"},
			want: false,
		},
		{
			name: "negated cpu blocks matching arch",
			host: darwinArm64,
			cpu:  []string{"!arm64"},
			want: false,
		},

		// Mixed positive + negated lists
		{
			name: "mixed positive and same negation rejects host",
			host: linuxGlibc,
			os:   []string{"linux", "!linux"},
			want: false,
		},
		{
			name: "mixed negation before positive still rejects host",
			host: linuxGlibc,
			os:   []string{"!linux", "linux"},
			want: false,
		},
		{
			name: "mixed positive linux and negated darwin matches linux",
			host: linuxGlibc,
			os:   []string{"linux", "!darwin"},
			want: true,
		},
		{
			name: "mixed positive linux and negated darwin rejects darwin",
			host: darwinArm64,
			os:   []string{"linux", "!darwin"},
			want: false,
		},
		{
			name: "mixed positive linux and negated darwin rejects unlisted win32",
			host: win32X64,
			os:   []string{"linux", "!darwin"},
			want: false,
		},
		{
			name: "mixed positive list with one negated allows other positive",
			host: linuxGlibc,
			os:   []string{"linux", "darwin", "!darwin"},
			want: true,
		},

		// Libc evaluation rules (only when p.OS == "linux" && p.Libc != "")
		{
			name: "linux glibc matches glibc",
			host: linuxGlibc,
			os:   []string{"linux"},
			cpu:  []string{"x64"},
			libc: []string{"glibc"},
			want: true,
		},
		{
			name: "linux glibc does not match musl",
			host: linuxGlibc,
			os:   []string{"linux"},
			cpu:  []string{"x64"},
			libc: []string{"musl"},
			want: false,
		},
		{
			name: "linux glibc matches !musl",
			host: linuxGlibc,
			libc: []string{"!musl"},
			want: true,
		},
		{
			name: "linux glibc does not match !glibc",
			host: linuxGlibc,
			libc: []string{"!glibc"},
			want: false,
		},
		{
			name: "linux musl matches musl",
			host: linuxMusl,
			os:   []string{"linux"},
			cpu:  []string{"x64"},
			libc: []string{"musl"},
			want: true,
		},
		{
			name: "linux musl does not match glibc",
			host: linuxMusl,
			os:   []string{"linux"},
			cpu:  []string{"x64"},
			libc: []string{"glibc"},
			want: false,
		},
		{
			name: "linux with empty libc ignores libc constraint",
			host: linuxNoLibc,
			os:   []string{"linux"},
			cpu:  []string{"x64"},
			libc: []string{"musl"},
			want: true,
		},
		{
			name: "linux with empty libc ignores negated libc constraint",
			host: linuxNoLibc,
			libc: []string{"!glibc"},
			want: true,
		},
		{
			name: "darwin ignores libc constraint",
			host: darwinArm64,
			os:   []string{"darwin"},
			cpu:  []string{"arm64"},
			libc: []string{"musl"},
			want: true,
		},
		{
			name: "win32 ignores libc constraint",
			host: win32X64,
			os:   []string{"win32"},
			cpu:  []string{"x64"},
			libc: []string{"glibc"},
			want: true,
		},
		{
			name: "non-linux with manually populated libc still ignores libc constraint",
			host: platform.Platform{OS: "darwin", CPU: "arm64", Libc: "glibc"},
			os:   []string{"darwin"},
			libc: []string{"musl"},
			want: true,
		},
	}

	for i := range tests {
		tc := tests[i]
		t.Run(tc.name, func(t *testing.T) {
			got := tc.host.Matches(tc.os, tc.cpu, tc.libc)
			if got != tc.want {
				t.Errorf("%+v.Matches(os=%v, cpu=%v, libc=%v) = %v, want %v",
					tc.host, tc.os, tc.cpu, tc.libc, got, tc.want)
			}
		})
	}
}

func TestDetectAndCurrent(t *testing.T) {
	expectedBase := platform.FromGo(runtime.GOOS, runtime.GOARCH, "")

	t.Run("default without N1_LIBC", func(t *testing.T) {
		t.Setenv(platform.EnvLibc, "")

		got, err := platform.Detect()
		if err != nil {
			t.Fatalf("Detect() unexpected error: %v", err)
		}
		if got.OS != expectedBase.OS || got.CPU != expectedBase.CPU {
			t.Errorf("Detect() OS/CPU = %s/%s, want %s/%s", got.OS, got.CPU, expectedBase.OS, expectedBase.CPU)
		}
		if runtime.GOOS == "linux" {
			if got.Libc != platform.LibcGlibc && got.Libc != platform.LibcMusl {
				t.Errorf("Detect().Libc = %q on Linux, want %q or %q", got.Libc, platform.LibcGlibc, platform.LibcMusl)
			}
		} else if got.Libc != "" {
			t.Errorf("Detect().Libc = %q on %s, want empty", got.Libc, runtime.GOOS)
		}

		cur := platform.Current()
		if cur != got {
			t.Errorf("Current() = %+v, want %+v", cur, got)
		}
	})

	if runtime.GOOS != "linux" {
		t.Run("non-linux ignores N1_LIBC", func(t *testing.T) {
			t.Setenv(platform.EnvLibc, "uClibc")

			got, err := platform.Detect()
			if err != nil {
				t.Fatalf("Detect() on %s should ignore N1_LIBC, got error: %v", runtime.GOOS, err)
			}
			if got.Libc != "" {
				t.Errorf("Detect().Libc = %q on %s, want empty", got.Libc, runtime.GOOS)
			}
		})
		return
	}

	// Linux-specific N1_LIBC override tests.
	t.Run("linux N1_LIBC=glibc", func(t *testing.T) {
		t.Setenv(platform.EnvLibc, "glibc")

		got, err := platform.Detect()
		if err != nil {
			t.Fatalf("Detect() unexpected error: %v", err)
		}
		if got.Libc != platform.LibcGlibc {
			t.Errorf("Detect().Libc = %q, want %q", got.Libc, platform.LibcGlibc)
		}
		if cur := platform.Current(); cur != got {
			t.Errorf("Current() = %+v, want %+v", cur, got)
		}
	})

	t.Run("linux N1_LIBC=musl", func(t *testing.T) {
		t.Setenv(platform.EnvLibc, "musl")

		got, err := platform.Detect()
		if err != nil {
			t.Fatalf("Detect() unexpected error: %v", err)
		}
		if got.Libc != platform.LibcMusl {
			t.Errorf("Detect().Libc = %q, want %q", got.Libc, platform.LibcMusl)
		}
		if cur := platform.Current(); cur != got {
			t.Errorf("Current() = %+v, want %+v", cur, got)
		}
	})

	t.Run("linux N1_LIBC trimmed and case-insensitive", func(t *testing.T) {
		t.Setenv(platform.EnvLibc, " MUSL ")

		got, err := platform.Detect()
		if err != nil {
			t.Fatalf("Detect() unexpected error: %v", err)
		}
		if got.Libc != platform.LibcMusl {
			t.Errorf("Detect().Libc = %q, want %q", got.Libc, platform.LibcMusl)
		}
		if cur := platform.Current(); cur != got {
			t.Errorf("Current() = %+v, want %+v", cur, got)
		}
	})

	t.Run("linux N1_LIBC whitespace only falls back to host probe", func(t *testing.T) {
		t.Setenv(platform.EnvLibc, "   \t  ")

		got, err := platform.Detect()
		if err != nil {
			t.Fatalf("Detect() unexpected error: %v", err)
		}
		if got.Libc != platform.LibcGlibc && got.Libc != platform.LibcMusl {
			t.Errorf("Detect().Libc = %q, want %q or %q", got.Libc, platform.LibcGlibc, platform.LibcMusl)
		}
	})

	t.Run("linux N1_LIBC invalid returns ErrInvalidLibc and Current falls back", func(t *testing.T) {
		t.Setenv(platform.EnvLibc, "")
		hostDetected, err := platform.Detect()
		if err != nil {
			t.Fatalf("baseline Detect() unexpected error: %v", err)
		}

		t.Setenv(platform.EnvLibc, "uClibc")

		got, err := platform.Detect()
		if !errors.Is(err, platform.ErrInvalidLibc) {
			t.Fatalf("Detect() error = %v, want wrapping ErrInvalidLibc", err)
		}
		if !got.IsZero() {
			t.Errorf("Detect() on error returned non-zero platform %+v", got)
		}

		cur := platform.Current()
		if cur != hostDetected {
			t.Errorf("Current() fallback = %+v, want host-detected %+v", cur, hostDetected)
		}
	})
}

// buildMinimalELF64 constructs a minimal valid 64-bit little-endian ELF binary
// containing the supplied program headers and optional raw payload appended
// immediately after the program header table.
func buildMinimalELF64(t *testing.T, progs []elf.Prog64, payload []byte) []byte {
	t.Helper()

	const (
		ehdrSize = 64
		phdrSize = 56
	)

	var phoff uint64
	if len(progs) > 0 {
		phoff = ehdrSize
	}

	hdr := elf.Header64{
		Type:      uint16(elf.ET_EXEC),
		Machine:   uint16(elf.EM_X86_64),
		Version:   uint32(elf.EV_CURRENT),
		Phoff:     phoff,
		Ehsize:    ehdrSize,
		Phentsize: phdrSize,
		Phnum:     uint16(len(progs)),
	}
	copy(hdr.Ident[:], elf.ELFMAG)
	hdr.Ident[elf.EI_CLASS] = byte(elf.ELFCLASS64)
	hdr.Ident[elf.EI_DATA] = byte(elf.ELFDATA2LSB)
	hdr.Ident[elf.EI_VERSION] = byte(elf.EV_CURRENT)
	hdr.Ident[elf.EI_OSABI] = byte(elf.ELFOSABI_NONE)

	var buf bytes.Buffer
	if err := binary.Write(&buf, binary.LittleEndian, &hdr); err != nil {
		t.Fatalf("encode ELF header: %v", err)
	}
	for i := range progs {
		if err := binary.Write(&buf, binary.LittleEndian, &progs[i]); err != nil {
			t.Fatalf("encode ELF program header %d: %v", i, err)
		}
	}
	if len(payload) > 0 {
		buf.Write(payload)
	}
	return buf.Bytes()
}

func buildELF64WithInterp(t *testing.T, interp []byte, prependLoad bool) []byte {
	t.Helper()

	const (
		ehdrSize = 64
		phdrSize = 56
	)

	var progs []elf.Prog64
	if prependLoad {
		progs = append(progs, elf.Prog64{
			Type:   uint32(elf.PT_LOAD),
			Flags:  uint32(elf.PF_R | elf.PF_X),
			Off:    0,
			Filesz: ehdrSize,
			Memsz:  ehdrSize,
			Align:  0x1000,
		})
	}

	payloadOff := uint64(ehdrSize + (len(progs)+1)*phdrSize)
	progs = append(progs, elf.Prog64{
		Type:   uint32(elf.PT_INTERP),
		Flags:  uint32(elf.PF_R),
		Off:    payloadOff,
		Filesz: uint64(len(interp)),
		Memsz:  uint64(len(interp)),
		Align:  1,
	})

	return buildMinimalELF64(t, progs, interp)
}

func TestDetectLibcFromELF(t *testing.T) {
	tmpDir := t.TempDir()

	writeFixture := func(name string, data []byte) string {
		t.Helper()
		p := filepath.Join(tmpDir, name)
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatalf("write fixture %s: %v", name, err)
		}
		return p
	}

	muslX64Path := writeFixture("musl-x64.elf", buildELF64WithInterp(t, []byte("/lib/ld-musl-x86_64.so.1\x00"), false))
	muslArm64WithLoadPath := writeFixture("musl-arm64.elf", buildELF64WithInterp(t, []byte("/lib/ld-musl-aarch64.so.1\x00"), true))
	glibcX64Path := writeFixture("glibc-x64.elf", buildELF64WithInterp(t, []byte("/lib64/ld-linux-x86-64.so.2\x00"), false))
	glibcArm64Path := writeFixture("glibc-arm64.elf", buildELF64WithInterp(t, []byte("/lib/ld-linux-aarch64.so.1\x00"), true))
	emptyInterpPath := writeFixture("empty-interp.elf", buildELF64WithInterp(t, []byte("\x00"), false))
	whitespaceInterpPath := writeFixture("ws-interp.elf", buildELF64WithInterp(t, []byte("   \x00"), false))
	staticELFPath := writeFixture("static.elf", buildMinimalELF64(t, []elf.Prog64{
		{
			Type:   uint32(elf.PT_LOAD),
			Flags:  uint32(elf.PF_R | elf.PF_X),
			Off:    0,
			Filesz: 64,
			Memsz:  64,
			Align:  0x1000,
		},
	}, nil))
	noProgsELFPath := writeFixture("noprogs.elf", buildMinimalELF64(t, nil, nil))
	nonELFPath := writeFixture("script.sh", []byte("#!/bin/sh\necho hello\n"))
	emptyFilePath := writeFixture("empty.bin", nil)
	missingPath := filepath.Join(tmpDir, "does-not-exist")

	tests := []struct {
		name     string
		path     string
		wantLibc string
		wantOK   bool
	}{
		{
			name:     "musl x86_64 PT_INTERP",
			path:     muslX64Path,
			wantLibc: platform.LibcMusl,
			wantOK:   true,
		},
		{
			name:     "musl aarch64 PT_INTERP after PT_LOAD",
			path:     muslArm64WithLoadPath,
			wantLibc: platform.LibcMusl,
			wantOK:   true,
		},
		{
			name:     "glibc x86_64 PT_INTERP",
			path:     glibcX64Path,
			wantLibc: platform.LibcGlibc,
			wantOK:   true,
		},
		{
			name:     "glibc aarch64 PT_INTERP after PT_LOAD",
			path:     glibcArm64Path,
			wantLibc: platform.LibcGlibc,
			wantOK:   true,
		},
		{
			name:     "ELF with empty NUL PT_INTERP",
			path:     emptyInterpPath,
			wantLibc: "",
			wantOK:   false,
		},
		{
			name:     "ELF with whitespace-only PT_INTERP",
			path:     whitespaceInterpPath,
			wantLibc: "",
			wantOK:   false,
		},
		{
			name:     "static ELF without PT_INTERP",
			path:     staticELFPath,
			wantLibc: "",
			wantOK:   false,
		},
		{
			name:     "ELF with zero program headers",
			path:     noProgsELFPath,
			wantLibc: "",
			wantOK:   false,
		},
		{
			name:     "non-ELF shell script",
			path:     nonELFPath,
			wantLibc: "",
			wantOK:   false,
		},
		{
			name:     "empty file",
			path:     emptyFilePath,
			wantLibc: "",
			wantOK:   false,
		},
		{
			name:     "missing file",
			path:     missingPath,
			wantLibc: "",
			wantOK:   false,
		},
		{
			name:     "directory path",
			path:     tmpDir,
			wantLibc: "",
			wantOK:   false,
		},
	}

	for i := range tests {
		tc := tests[i]
		t.Run(tc.name, func(t *testing.T) {
			gotLibc, gotOK := platform.DetectLibcFromELF(tc.path)
			if gotLibc != tc.wantLibc || gotOK != tc.wantOK {
				t.Errorf("DetectLibcFromELF(%q) = (%q, %v), want (%q, %v)",
					tc.path, gotLibc, gotOK, tc.wantLibc, tc.wantOK)
			}
		})
	}
}

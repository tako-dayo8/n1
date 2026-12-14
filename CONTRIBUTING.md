# Contributing to n1

[English](./CONTRIBUTING.md) | [日本語](./CONTRIBUTING_JA.md)

Thank you for your interest in contributing to **n1**! Whether you are reporting a bug, proposing a new feature, improving documentation, or submitting code, your help is greatly appreciated.

> **Language**: English is the primary language for documentation, code comments, and commit messages. However, Issues, Pull Requests, and discussions in **Japanese** are also warmly welcome.

---

## Code of Conduct

This project adheres to the [Contributor Covenant Code of Conduct](./CODE_OF_CONDUCT.md). By participating, you are expected to uphold this code and help keep the community welcoming and respectful.

---

## Ways to Contribute

- **Report bugs**: Open a [Bug Report](https://github.com/tako-dayo8/n1/issues/new?template=bug_report.yml) with your OS, architecture, `n1 --version`, and clear reproduction steps.
- **Suggest features or improvements**: Open a [Feature Request](https://github.com/tako-dayo8/n1/issues/new?template=feature_request.yml) explaining the use case and motivation.
- **Improve documentation**: Fix typos, clarify explanations, or update [README.md](./README.md) / [README_JA.md](./README_JA.md).
- **Submit code**: Fix bugs or implement features via Pull Requests. For large features, architecture changes, or breaking changes, please open an issue first to align on design before writing significant code.
- **Report security issues**: Please do **not** file a public issue. Follow [SECURITY.md](./SECURITY.md) to report privately.

---

## Development Setup

### Prerequisites

- **Git 2.29+**: This repository uses the SHA-256 Git object format (`--object-format=sha256`).
- **Go 1.27+**: Match the version specified in [`go.mod`](./go.mod).
- **Optional tools** (used by CI):
  - [`golangci-lint`](https://golangci-lint.run/) (`v2.15.0` in CI, configured via [`.golangci.yml`](./.golangci.yml))
  - [`shellcheck`](https://www.shellcheck.net/) (when editing `scripts/install.sh`)
  - **Docker** (optional, for testing the compiled binary in a clean sandbox via [`Dockerfile`](./Dockerfile))

### Building and Testing Locally

```bash
# Fork https://github.com/tako-dayo8/n1 on GitHub, then clone your fork
git clone https://github.com/<your-username>/n1.git
cd n1
git remote add upstream https://github.com/tako-dayo8/n1.git

# Build the binary
go build -o n1 ./cmd/n1

# Run tests with race detector
go test -race -count=1 -cover ./...
```

> **Note**: If your local environment does not have a C compiler (`CGO_ENABLED=0`), run `go test -count=1 -cover ./...` locally; CI will still run `-race` across Linux, macOS, and Windows.

To test the binary in an isolated Linux container without touching your host environment:

```bash
docker build -t n1-test .
docker run --rm -it n1-test
```

---

## Project Architecture

```text
cmd/n1/             # Entrypoint and argv[0] shim dispatch (n1, n1x, node)
internal/
├── cli/            # Cobra commands, flags, and user-facing output
├── config/         # N1_HOME layout, environment variables, shell PATH setup
├── platform/       # Host OS/CPU/libc detection (N1_LIBC override) and npm platform matching
├── project/        # package.json I/O and project root discovery
├── toolchain/      # Node.js index cache, SemVer/LTS resolution, SHA-256, extraction & uninstall
├── shim/           # Transparent node shim (syscall.Exec on Unix, child process on Windows)
├── registry/       # npm abbreviated metadata (ETag cache) and tarball download with SRI checks
├── lockfile/       # Deterministic TOML n1.lock reader/writer
├── store/          # Content-addressed global package store (~/.n1/cache/store)
├── linker/         # node_modules materialization (Linker interface; currently HoistedLinker)
├── resolver/       # Dependency graph resolution
├── pkgmgr/         # High-level add / install / remove orchestration
├── globalpkg/      # Isolated global package management (~/.n1/global/packages, packages.toml)
├── selfupdate/     # Self-upgrade via GitHub Releases with SHA-256 verification and shim sync
└── runner/         # n1 run script execution and n1x / n1 x ephemeral execution
scripts/            # One-liner installers (install.sh, install.ps1)
```

---

## Branching & Pull Request Workflow

From `v0.1.0` onward, feature development and bug fixes follow a fork-and-PR workflow:

1. **Sync with upstream `main` and create a branch** in your fork:
   ```bash
   git fetch upstream
   git checkout -b feat/short-description upstream/main   # or fix/..., docs/..., refactor/...
   ```
   *(Maintainers with write access may branch directly from `origin/main`.)*
2. **Make focused changes** with appropriate unit/integration tests.
3. **Update documentation** (`README.md` / `README_JA.md`, flags, env vars) if user-facing behavior changes.
4. **Run local checks** matching [`.github/workflows/ci.yml`](./.github/workflows/ci.yml) (see below).
5. **Push to your fork and open a Pull Request** targeting `tako-dayo8/n1` (`main`), filling out the PR template:
   ```bash
   git push -u origin feat/short-description
   ```
6. **Pass CI and review**: All CI checks in [`.github/workflows/ci.yml`](./.github/workflows/ci.yml) (Lint & Security, 3-OS `-race` Tests, 6-target Cross-Compile, and 3-OS Installer Tests) — plus the real-registry 3-OS E2E workflow ([`.github/workflows/e2e.yml`](./.github/workflows/e2e.yml)) on non-draft PRs — must pass before merging. For first-time contributors, a maintainer will approve CI execution on the PR.

> Maintainers may handle trivial documentation or maintenance updates flexibly, while feature and behavioral changes go through PRs and CI.

---

## Commit Message Convention

`n1` uses the **`<scope>: <summary>`** format, where `<scope>` is the affected component or area (rather than Conventional Commits prefixes like `feat:` or `chore:`):

```text
<scope>: <concise summary>
```

**Examples:**

- `cli: add --json output to n1 list`
- `linker: handle hardlink fallback on cross-device mounts`
- `toolchain: ignore prerelease versions by default`
- `installer: verify sha256 checksum on macos`
- `docs: document N1_REGISTRY environment variable`
- `ci: update golangci-lint to v2.15.0`
- `deps: bump cobra to v1.10.2`

**Common scopes**: `cli`, `config`, `platform`, `project`, `toolchain`, `shim`, `registry`, `lockfile`, `store`, `linker`, `resolver`, `pkgmgr`, `globalpkg`, `selfupdate`, `runner`, `installer`, `ci`, `docs`, `deps`, `git`.

---

## Verification Checklist (Matching CI)

Before opening or updating a PR, run the checks relevant to your changes:

```bash
# Static analysis and lint
go vet ./...
golangci-lint run

# Unit tests (with race detector where supported)
go test -race -count=1 -cover ./...

# Vulnerability check & tidy modules
go run golang.org/x/vuln/cmd/govulncheck@latest ./...
go mod tidy && git diff --exit-code go.mod go.sum

# If scripts/install.sh was modified
sh -n scripts/install.sh && shellcheck scripts/install.sh
```

If you touch platform-specific code (paths, symlinks, hardlinks, process execution, shell profiles), verify cross-compilation as well:

```bash
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build ./cmd/n1
CGO_ENABLED=0 GOOS=darwin  GOARCH=arm64 go build ./cmd/n1
```

---

## AI-Assisted Contributions

Contributions created with the help of AI coding tools (LLMs, coding agents, or editors) are **welcome** in `n1`, provided you follow these guidelines:

1. **Full ownership and understanding**: You are responsible for every line in your Pull Request. Review all AI-generated code carefully and be ready to explain design choices and respond to review feedback yourself.
2. **Real verification**: Run tests and linters locally and verify the actual behavior. Unreviewed or unverified "drive-by" AI PRs may be closed without review.
3. **Transparent disclosure**: Note in the Pull Request description whether AI tools were used and briefly describe how (for example, drafting tests, refactoring, or initial implementation).
4. **License compliance**: Do not submit code copied from third-party sources with licenses incompatible with [MPL-2.0](./LICENSE).

---

## License

By contributing to `n1`, you agree that your contributions will be licensed under the [Mozilla Public License 2.0](./LICENSE) (`MPL-2.0`).

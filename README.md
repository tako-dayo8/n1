# n1

[![Release](https://img.shields.io/github/v/release/tako-dayo8/n1)](https://github.com/tako-dayo8/n1/releases/latest)
[![CI](https://github.com/tako-dayo8/n1/actions/workflows/ci.yml/badge.svg)](https://github.com/tako-dayo8/n1/actions/workflows/ci.yml)
[![License](https://img.shields.io/github/license/tako-dayo8/n1)](./LICENSE)

[English](./README.md) | [日本語](./README_JA.md)

An all-in-one, `uv` / `uvx`-inspired CLI that unifies Node.js runtime management (`nvm` / `fnm`) and package management (`npm` / `pnpm`) into a single fast static binary.

---

## Features

- **Single Static Binary, Zero Node.js Prerequisite**: Written in Go and works out of the box without a pre-installed Node.js runtime (supports `amd64` / `arm64` on Linux, WSL2, macOS, and Windows).
- **Transparent `node` Shim & Auto-Switching**: Walks up from the current directory checking `.node-version`, `.nvmrc`, and `package.json` (`engines.node`) to resolve and auto-install the matching Node.js toolchain. On Unix, uses `syscall.Exec` for zero-overhead process replacement.
- **Fast Package Management**: Uses npm Abbreviated Metadata with ETag caching, concurrent tarball downloads, and hardlinking from a global content store (`~/.n1/cache/store`).
- **Platform-Aware `optionalDependencies`**: Resolves `optionalDependencies` with `os` / `cpu` / `libc` filtering so native-binary tools (`esbuild`, `tsx`, `vite`, `rollup`, `@biomejs/biome`, etc.) work out of the box across operating systems while sharing a single cross-platform `n1.lock`.
- **Deterministic TOML Lockfile (`n1.lock`)**: Stores a layout-independent logical dependency graph in human-readable, diff-friendly TOML (with `--frozen-lockfile` support).
- **Task Runner & Ephemeral Execution (`n1 run` / `n1x`)**: Run `package.json` scripts with `n1 run`, or execute package binaries on demand via the standalone `n1x` command (and `n1 x`) backed by an isolated cache.
- **Isolated Global Packages (`-g`) & Self-Upgrade (`n1 upgrade`)**: Install global CLI tools into per-package isolated environments (`~/.n1/global/packages/`) with `uv tool`-style isolation and reserved-shim protection, and update `n1` itself in place with SHA-256 verification.
- **Built-In Integrity & Safety**: Enforces SHA-256 verification for `n1` and Node.js archives, SRI (`sha512` / `sha1`) verification for npm tarballs, Zip Slip protection, and atomic same-filesystem extraction.

---

## Installation & Setup

### One-Liner Installer (Recommended — No Go or Node.js Required)

**macOS / Linux / WSL2:**

```bash
curl -LsSf https://github.com/tako-dayo8/n1/releases/latest/download/install.sh | sh
```

**Windows (PowerShell):**

```powershell
powershell -ExecutionPolicy ByPass -c "irm https://github.com/tako-dayo8/n1/releases/latest/download/install.ps1 | iex"
```

The installer verifies the archive's SHA-256 checksum against `SHA256SUMS.txt`, places the static binary in `~/.n1/bin/` (or `%USERPROFILE%\.n1\bin\` on Windows), and automatically runs `n1 setup` to create the `node` / `n1x` shims and configure your `PATH`. Reload your shell once installation finishes.

#### Installer Options

Customize the installation by setting environment variables before running the installer:

| Variable | Default | Purpose |
| :--- | :--- | :--- |
| `N1_VERSION` | `latest` | Version to install (e.g. `latest`, `v0.2.0`, or `0.2.0`) |
| `N1_HOME` | `~/.n1` (Windows: `%USERPROFILE%\.n1`) | Installation root directory (binary is placed in `<N1_HOME>/bin/`) |
| `N1_NO_MODIFY_PATH` | unset (`0`) | Set to `1` or `true` to run `n1 setup --no-modify-path` and skip automatic shell profile edits |

Example (install a specific version without modifying shell profiles):

```bash
# macOS / Linux / WSL2
curl -LsSf https://github.com/tako-dayo8/n1/releases/latest/download/install.sh | N1_VERSION=v0.2.0 N1_NO_MODIFY_PATH=1 sh
```

```powershell
# Windows (PowerShell)
$env:N1_VERSION = "v0.2.0"
$env:N1_NO_MODIFY_PATH = "1"
powershell -ExecutionPolicy ByPass -c "irm https://github.com/tako-dayo8/n1/releases/latest/download/install.ps1 | iex"
```

### Manual Download (GitHub Releases)

Prebuilt static archives for Linux, macOS, and Windows (`amd64` / `arm64`) along with `SHA256SUMS.txt` are available on the [GitHub Releases](https://github.com/tako-dayo8/n1/releases) page. Extract the `n1` (`n1.exe`) binary into `~/.n1/bin/` (or another directory on your `PATH`), then run `n1 setup`.

### Install with Go (Go 1.27+)

```bash
go install github.com/tako-dayo8/n1/cmd/n1@latest
```

### Initial Setup (Manual / `go install` Users)

If you installed `n1` manually or via `go install`, run `n1 setup` afterward (the one-liner installer runs this automatically):

```bash
n1 setup
```

`n1 setup` idempotently performs the following:

1. Creates the required directory layout under `~/.n1/`
2. Installs transparent shims (`node`, `n1x`) in `~/.n1/bin/`
3. Adds `~/.n1/bin` to your shell `PATH` (`bash` / `zsh` / `fish` / `.profile`, or the user `Path` environment variable on Windows)

To skip automatic shell profile edits and print manual instructions instead:

```bash
n1 setup --no-modify-path
```

---

## Quick Start

After installing with the one-liner installer, reload your shell (if you installed manually or via `go install`, run `n1 setup` first).

```bash
# 1. Create a new project
n1 init my-app
cd my-app

# 2. Pin a Node.js version (auto-downloads if not installed)
n1 node use 22
node -v

# 3. Add dependencies (updates package.json, n1.lock, and node_modules)
n1 add express
n1 add -D typescript

# 4. Run a script from package.json
n1 run build

# 5. Execute a package binary ephemerally (n1x or n1 x)
n1x cowsay "hello n1"
n1x typescript@5.7.2 --version
```

---

## Command Reference

### Setup, Upgrade & Project Initialization

| Command | Description |
| :--- | :--- |
| `n1 setup [--no-modify-path]` | Initialize `~/.n1`, install `node` / `n1x` shims, and configure `PATH` |
| `n1 upgrade [version] [--check]` | Self-upgrade `n1` to the latest or a specified release with SHA-256 verification and shim sync (`--check` only checks for updates) |
| `n1 init [project-name] [-y]` | Generate a minimal `package.json` (creates `project-name` directory if provided) |

### Node.js Runtime Management

| Command | Description |
| :--- | :--- |
| `n1 node use <version>` | Install (if needed) and pin the resolved Node.js version in `.node-version` |
| `n1 node use -g <version>` (`--global`) | Install (if needed) and set the global default version (`~/.n1/default-version`) |
| `n1 node install <version...>` (`n1 node i`) | Download and install one or more Node.js versions without switching (e.g. `n1 node install 22 24 lts`) |
| `n1 node uninstall <version...> [-f\|--force]` (`n1 node rm`, `n1 node remove`) | Uninstall one or more locally installed Node.js versions (protects the active and global default versions unless `-f`/`--force` is specified) |
| `n1 node list` (`n1 node ls`) `[--installed] [--lts] [--all]` | List locally `Installed:` and remote `Available:` Node.js versions |

### Package Management

| Command | Description |
| :--- | :--- |
| `n1 add <pkg...> [-D\|--save-dev] [-g\|--global]` | Resolve packages and update `package.json`, `n1.lock`, and `node_modules` (with `-g`/`--global`, installs each package into an isolated `uv tool`-style environment under `~/.n1/global/packages/` and exposes its `bin` commands in `~/.n1/bin/`; cannot be combined with `-D`) |
| `n1 install` (`n1 i`) `[--frozen-lockfile]` | Materialize `node_modules` from `n1.lock` / `package.json` (`--frozen-lockfile` fails on missing or mismatched lockfile) |
| `n1 remove <pkg...> [-g\|--global]` (`n1 rm`) | Remove packages and prune orphaned transitive dependencies from `package.json`, `n1.lock`, and `node_modules` (with `-g`/`--global`, removes globally installed packages and their exposed bin entries) |
| `n1 list [-g\|--global]` (`n1 ls`) | List project direct dependencies (`dependencies` / `devDependencies` / `optionalDependencies`) and their resolved versions from `n1.lock` (with `-g`/`--global`, lists globally installed packages and their exposed bins without requiring a project) |

> **Global package isolation**: Packages installed with `-g` are isolated per package under `~/.n1/global/packages/` so dependencies never conflict, and only the package's own `bin` commands are exposed in `~/.n1/bin/` (reserved names `n1`, `n1x`, and `node` cannot be overwritten).

### Execution & Shims

| Command | Description |
| :--- | :--- |
| `n1 run [script] [args...]` | Run a `package.json` script (lists available scripts when called with no arguments; supports forwarding args after `--`) |
| `n1x <pkg>[@<version>] [args...]` (`n1 x`) | Run a local `node_modules/.bin` executable if present (when no version is specified), otherwise run from an isolated cache |
| `node [args...]` | Transparent shim that detects the active Node.js version and forwards arguments, stdio, and exit code |

> **Note**: Only `node` is installed as a transparent shim. `npm`, `npx`, and `corepack` shims are intentionally not created.

---

## Automatic Node.js Version Detection

When running `node`, `n1 run`, `n1x`, or `n1 node list`, `n1` walks upward from the current directory and resolves the Node.js version in the following priority order:

1. **`.node-version`** (first line, optional leading `v`)
2. **`.nvmrc`** (supports aliases such as `lts/*`)
3. **`package.json` (`engines.node`)** (SemVer range; prefers the latest matching LTS release, falling back to the latest matching stable release)
4. **Global default** (`~/.n1/default-version`, set via `n1 node use -g`)
5. **Fallback**: Automatically resolves and installs the latest LTS release, saves it as the global default (`~/.n1/default-version`) on first run (changeable via `n1 node use -g <version>`), and prints a one-time notice to stderr

Within each directory, checks run in order `1 -> 2 -> 3` before moving to the parent directory.

### Supported Version Specifiers

- Exact versions: `22.11.0`, `v22.11.0` (prereleases are only installed when explicitly specified by exact version)
- Partial versions: `22`, `22.11` (resolves to the latest stable release in that line)
- Aliases: `lts`, `lts/*` (latest LTS), `latest` (latest stable release)
- SemVer ranges (primarily in `engines.node`): `>=18 <23`, `^20.10.0`, `~22.0.0`, etc.

---

## `n1.lock` (TOML Lockfile)

`n1.lock` (`lockfile_version = 2`) records a **cross-platform logical dependency graph** independent of the physical `node_modules` layout. Optional dependencies for all platforms are stored with their platform metadata (`optional`, `os`, `cpu`, `libc`, and `optional_dependencies`), and `n1` filters and downloads only the packages matching the current host at install time. Packages and map keys are always sorted deterministically for reproducible installs and minimal Git diffs.

```toml
lockfile_version = 2

[root]
name = "my-app"

[root.dependencies]
tsx = "^4.19.0"

[root.dev_dependencies]
typescript = "^5.7.0"

[root.resolved]
tsx = "4.19.2"
typescript = "5.7.2"

[[packages]]
name = "@esbuild/linux-x64"
version = "0.28.2"
resolved = "https://registry.npmjs.org/@esbuild/linux-x64/-/linux-x64-0.28.2.tgz"
integrity = "sha512-..."
optional = true
os = ["linux"]
cpu = ["x64"]

[[packages]]
name = "esbuild"
version = "0.28.2"
resolved = "https://registry.npmjs.org/esbuild/-/esbuild-0.28.2.tgz"
integrity = "sha512-..."

[packages.bin]
esbuild = "bin/esbuild"

[packages.optional_dependencies]
"@esbuild/darwin-arm64" = "0.28.2"
"@esbuild/linux-x64" = "0.28.2"
"@esbuild/win32-x64" = "0.28.2"
```

> **Migrating from `lockfile_version = 1`**: Running `n1 install` (without `--frozen-lockfile`) automatically regenerates an older v1 `n1.lock` into v2 with `optionalDependencies` metadata. Under `--frozen-lockfile`, v1 lockfiles fail with guidance to regenerate.

---

## Directory Layout & Environment Variables

### `~/.n1` Layout

```text
~/.n1/                              # Configurable via N1_HOME
├── default-version                 # Global default Node.js version
├── bin/                            # Directory added to PATH
│   ├── n1                          # Main binary
│   ├── n1x  -> n1                  # Ephemeral package runner
│   ├── node -> n1                  # Transparent Node.js shim
│   └── <cmd>                       # Exposed global package commands (Windows: <cmd>.cmd)
├── global/
│   ├── packages.toml               # Installed global packages manifest (TOML)
│   └── packages/
│       └── <encoded-pkg>/          # Per-package isolated environment (n1.lock + node_modules)
├── toolchains/                     # Extracted Node.js toolchains
├── cache/
│   ├── node-index.json             # Cached Node.js release index
│   ├── metadata/                   # npm abbreviated metadata (ETag cached)
│   ├── store/                      # Extracted package store (hardlink source)
│   └── x/                          # Isolated execution cache for n1x
└── tmp/                            # Same-filesystem staging dir for atomic extraction
```

### Environment Variables

| Variable | Default | Purpose |
| :--- | :--- | :--- |
| `N1_HOME` | `~/.n1` (Windows: `%USERPROFILE%\.n1`) | Root directory for binaries, global data, toolchains, and caches |
| `N1_NODE_MIRROR` | `https://nodejs.org/dist` | Base URL for Node.js distribution downloads |
| `N1_REGISTRY` | `https://registry.npmjs.org` | Base URL for the npm registry |
| `N1_RELEASE_BASE_URL` | `https://github.com/tako-dayo8/n1/releases` | Base URL for `n1 upgrade` release downloads (useful for mirrors or testing) |
| `N1_LIBC` | auto-detected (Linux only) | Override the detected Linux libc (`glibc` or `musl`) for `optionalDependencies` filtering; ignored on non-Linux hosts |
| `HTTP_PROXY` / `HTTPS_PROXY` / `NO_PROXY` | Go standard (`http.ProxyFromEnvironment`) | HTTP/HTTPS proxy configuration |

For installer-specific environment variables (`N1_VERSION`, `N1_NO_MODIFY_PATH`), see [Installer Options](#installer-options).

---

## Current Limitations & Roadmap

To keep `n1` focused and reliable, the following are currently out of scope (many are planned for future releases):

- **Strict (`pnpm`-style) `node_modules` layout**: Currently uses `HoistedLinker` (flat layout with nested conflict resolution). The `Linker` interface is already decoupled to support selectable layouts in future releases.
- **Monorepo / Workspaces**: `package.json` `workspaces` is not yet supported.
- **`peerDependencies`**: Automatic resolution is planned for a future release.
- **Lifecycle script auto-execution**: `preinstall` / `install` / `postinstall` / `prepare` and `pre<script>` / `post<script>` hooks in `n1 run` are not executed automatically.
- **Private registry authentication**: `.npmrc` parsing and auth tokens are not yet supported.
- **Foreign lockfile migration**: Importing/exporting `package-lock.json`, `pnpm-lock.yaml`, or `yarn.lock` is not supported.

---

## Contributing & Security

- **Contributing**: Bug reports, feature requests, documentation updates, and Pull Requests are welcome (in English or Japanese). See [CONTRIBUTING.md](./CONTRIBUTING.md) ([日本語](./CONTRIBUTING_JA.md)) for development setup, branch/PR workflow, commit conventions, and AI-assisted contribution guidelines.
- **Code of Conduct**: Participation in this project is governed by the [Code of Conduct](./CODE_OF_CONDUCT.md).
- **Security**: Please do not report security vulnerabilities in public issues. Follow [SECURITY.md](./SECURITY.md) to report privately via GitHub Security Advisories.

---

## License

This project is licensed under the [Mozilla Public License 2.0](./LICENSE) (MPL-2.0).

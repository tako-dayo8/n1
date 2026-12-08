# Security Policy

## Supported Versions

Security fixes are provided for the latest minor release line:

| Version | Supported |
| :--- | :--- |
| `0.1.x` | :white_check_mark: |
| `< 0.1.0` | :x: |

---

## Reporting a Vulnerability

**Please do not report security vulnerabilities through public GitHub issues, pull requests, or discussions.**

Instead, please report them privately using GitHub's Private Vulnerability Reporting:

- **Report privately**: [Open a GitHub Security Advisory](https://github.com/tako-dayo8/n1/security/advisories/new)

Reports in **English or Japanese** are both welcome.

### What to Include

To help us reproduce and resolve the issue quickly, please include as much of the following as possible:

- Affected `n1` version (`n1 --version`) and OS / architecture
- A clear description of the vulnerability and its potential impact
- Step-by-step reproduction instructions or a minimal proof of concept
- Any suggested fix or mitigation (optional)

### Response Expectations

`n1` is maintained on a best-effort basis, and we take security reports seriously:

- We aim to acknowledge receipt within **7 days**.
- We will investigate, confirm severity, and work on a fix in a private advisory branch when needed.
- Once a patch release is ready, we will publish a coordinated GitHub Security Advisory and credit the reporter (unless you prefer to remain anonymous).

---

## Areas of Particular Security Interest

Because `n1` downloads, verifies, and executes toolchains and packages, we especially welcome reports related to:

- **Integrity verification**: Node.js release SHA-256 checks and npm tarball SRI (`sha512` / `sha1`) verification
- **Archive extraction safety**: Zip Slip, path traversal, or symlink escape during `.tar.gz` / `.zip` extraction
- **Shim & execution safety**: Transparent `node` shim, `n1 run`, and `n1x` / `n1 x` argument, environment, or `PATH` handling
- **Installer security**: Checksum verification, download handling, and profile modification in `scripts/install.sh` and `scripts/install.ps1`
- **Supply chain & release integrity**: Release artifacts, `SHA256SUMS.txt`, and SLSA build provenance attestations

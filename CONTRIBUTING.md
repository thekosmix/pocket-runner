# Contributing to Pocket Runner

Thanks for contributing to **Pocket Runner**!

## Security & Containment Rules
- Never add file upload endpoints, local filesystem reading tools, or Android storage permissions.
- Every language runner must execute inside the isolated `libmcpd.so --exec` child process with empty `Env`, `Setpgid: true`, `RLIMIT_FSIZE = 0`, and hard wall-clock `SIGKILL`.
- Never bake local `.env` API keys into `release` or CI APK builds.

## Local Checks
```bash
# Fast offline vet + containment, SSRF, MCP, auth, and built-in runner tests
make test-short

# Full verification including WASI pack tests
make check

# Build Android debug APK using bundled Gradle wrapper
make apk
```

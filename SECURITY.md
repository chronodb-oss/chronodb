# Security Policy

## Supported versions

ChronoDB is pre-1.0. Security fixes land on `main` only. Pin a commit or tag for production and plan to upgrade deliberately—the on-disk format and gRPC API may still change.

## Reporting a vulnerability

Please **do not** open a public GitHub issue for security vulnerabilities.

Email the maintainers via the contact listed on the GitHub organization profile, or open a [private security advisory](https://docs.github.com/en/code-security/security-advisories/guidance-on-reporting-and-writing-information-about-vulnerabilities/privately-reporting-a-security-vulnerability) on this repository if enabled.

Include:

- ChronoDB commit or tag
- Deployment shape (loopback vs non-loopback, auth on/off, TLS)
- Steps to reproduce and impact

We will acknowledge the report and work on a fix before any public disclosure.

## Deployment baseline

- Set `CHRONODB_PASSWORD` for any non-loopback bind (required by default).
- Prefer TLS (`-tls-cert` / `-tls-key`) on untrusted networks.
- Do not use `CHRONODB_ALLOW_INSECURE=1` outside controlled labs.

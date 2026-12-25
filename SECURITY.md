# Security policy

This file explains how to report a vulnerability. The security design is a different document:
[docs/SECURITY.md](docs/SECURITY.md).

## Reporting a vulnerability

**Do not open a public issue, pull request or discussion for a vulnerability.**

Report it privately through GitHub:

1. Open the **Security** tab of this repository.
2. Choose **Report a vulnerability** and fill in the form.

Only the maintainers can read the report. If the button is missing, private reporting is not switched on
yet. In that case open an issue that asks for a private channel, and leave out every technical detail.

There is no security email address. No address outside GitHub speaks for this project.

> **For the repository owner:** the button appears only after *Settings → Advanced Security → Private
> vulnerability reporting* is enabled.

## What to include

- the affected file, endpoint or component, and the commit you looked at;
- the steps or a small proof of concept that shows the problem;
- what an attacker gains;
- whether the problem is already public anywhere.

Never include a real credential or anyone's personal data. If you found an exposed credential, say where it
is and do not use it.

## What happens next

A maintainer confirms the report in the private advisory, assesses it, and keeps you informed there. A fix
is developed privately and published together with an advisory. You are credited if you want to be. The
project makes no promise about response times.

## Scope

| In scope | Out of scope |
|---|---|
| The code, configuration and workflows on the default branch | Placeholder values that start with `dev-only-` |
| Dependencies and container images as this repository pins and uses them | The development environment being insecure when it is exposed to a network, which it is not built for |
| | Vulnerabilities in third-party products themselves; report those to their maintainers |

There is no release and no production deployment. Any site that claims to be a running BDRouter service is
not covered by this policy.

No bug bounty is offered.

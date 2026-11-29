# Security Policy

## Reporting a vulnerability

**Do not report security vulnerabilities in public GitHub issues, pull request comments, or discussions.**

Please use **[GitHub private vulnerability reporting](https://docs.github.com/en/code-security/security-advisories/guidance-on-reporting-and-writing-information-about-vulnerabilities/privately-reporting-a-security-vulnerability)** for this repository when that feature is available on the repository’s **Security** tab. If private reporting is not enabled, contact a repository maintainer through an existing private channel you already use for project coordination (for example, your organization’s normal support path). **This project does not publish a dedicated security email address or on-call contact.**

Include enough detail for maintainers to understand and reproduce the issue (affected component, versions or commit, impact, and steps to reproduce). You may report additional findings on the same topic in the same report when they are clearly related.

## Supported versions

This project **does not currently publish a formal supported-version matrix** (for example, maintained release branches or LTS tags). Security fixes are generally applied on the active development line leading to `main` and deployed from there. Older commits and images may not receive backports unless maintainers explicitly agree.

## Fix policy

We aim to **acknowledge** valid reports and **prioritize fixes** according to severity and exploitability. We **cannot commit** to fixed response or disclosure timelines outside what maintainers can deliver voluntarily. Fixes are delivered through reviewed pull requests and normal release/deploy processes—not automated merges.

Coordinated disclosure is appreciated: please allow reasonable time for a fix on `main` before public disclosure, unless the issue is already public or being actively exploited.

## Scope

Reports should target this application and its deployment configuration maintained in this repository. Third-party services (payment gateways, identity providers, hosting) may need to be reported to those vendors as well when the issue is on their side.

## Safe harbor

Good-faith security research on systems you are authorized to test is appreciated. Do not access, modify, or exfiltrate data belonging to others; do not degrade production availability; and do not violate applicable law.
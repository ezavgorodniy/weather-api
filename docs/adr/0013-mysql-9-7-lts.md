---
type: explanation
audience: [reviewers, developers, operators]
---

# ADR 0013: Run MySQL 9.7 LTS

Status: accepted. Supersedes the MySQL version in [ADR 0012](0012-lookup-log-in-mysql.md); the
rest of that decision stands.

## Context

MySQL ships on two tracks:

- **LTS (Long-Term Support).** One series every two years or so, with five years of premier
  and three of extended support. A series only receives fixes: no features are added and none
  are removed, so an upgrade within it does not change behaviour.
- **Innovation.** A release about every quarter, with new features and possible behaviour
  changes, supported only until the next Innovation release.

[ADR 0012](0012-lookup-log-in-mysql.md) chose 8.4. That choice came from out-of-date knowledge
and was not checked against the current releases: 8.4 is the previous LTS, from 2024. It is
still supported and patched, so it was never unsafe, but the current LTS is 9.7, released in
May 2026, with patches up to 9.7.4.

Dependabot then proposed `mysql:26.10`. It proposes the highest version number, and 26.10 is
an Innovation release.

## Decision

Pin `mysql:9.7` by digest in `compose.yaml` and the integration tests. Dependabot proposes only
new digests of the `9.7` tag, which are 9.7.x patch releases. Moving to the next LTS is a
deliberate change, made by hand.

## Why 9.7 LTS

| | 8.4 LTS | **9.7 LTS** | 26.10 Innovation |
|---|---|---|---|
| Released | 2024 | May 2026 | Late 2026 |
| Supported until | About 2032 | About 2034 | The next Innovation release, about three months |
| Behaviour within the series | Fixes only | Fixes only | Can change in each release |
| Upgrade path | To 9.7 LTS, supported | To the next LTS | Must follow every Innovation release, or stop receiving fixes |

- **Against 26.10.** A database behind a service needs a version that can stay put and still
  get security fixes. An Innovation release stops getting them within a quarter, so staying
  supported means upgrading to a release that may change behaviour, four times a year. The
  service uses nothing an Innovation release adds.
- **Against 8.4.** It would work for years yet, but it starts the project on the older series,
  with about two years less support. It also requires an upgrade to 9.7 later that is not
  needed if the project starts there. MySQL supports upgrading from 8.4 LTS to 9.7 LTS
  directly, so a production database already on 8.4 can follow.
- **For 9.7.** It is the newest series that only gets fixes, with the longest support of the
  three. The schema and every test run on it unchanged.

## Consequences

- The integration tests, the end-to-end suite, and `make run-mysql` all run 9.7, and
  `TestImageMatchesCompose` keeps the test and compose pins the same.
- Security patches arrive as Dependabot pull requests for new digests of `mysql:9.7`.
- 9.7's default SQL mode includes `STRICT_TRANS_TABLES`, as 8.4's did, so the
  [security reference](../security.md) rule on strict mode still holds without configuration.
- The next LTS needs a deliberate change: a new pin, a test run, and an ADR.

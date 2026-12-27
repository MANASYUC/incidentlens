# ADR 0008: Access control

**Status:** accepted, Phase 7

## Problem

Until now only sending telemetry and starting demo scenarios needed a token. Anyone who could
reach the API could read every trace and log. That is fine on one laptop and wrong anywhere else.

## Decision

Three separate credentials, because they live in different places and leak in different ways:

- `INGEST_TOKEN` sits in the configuration of every monitored app. It can write telemetry and read nothing.
- `DASHBOARD_TOKEN` is for people and scripts that look at data.
- `ADMIN_TOKEN` is for actions that cost money (AI investigations) or break something on purpose (demo scenarios).

**Denied by default.** One gate in front of the router requires a role for every path outside a
four-entry public list. A route added later is protected without anyone remembering to do it.

**Sessions for the browser.** The dashboard exchanges a token for a cookie: `role.expiry.HMAC`.
It is `HttpOnly` (scripts cannot read it), `Secure` behind HTTPS and `SameSite=Strict`. The HMAC also
covers the token it came from, so changing a token ends its sessions. Requests that change something
are also checked with Go's `http.CrossOriginProtection`.

**Production refuses to start unsafe.** With `PRODUCTION=true` the API exits if a secret is missing,
shorter than 24 characters (which includes every development default), or reused for two purposes.

**Sign-in attempts** are limited to 10 failures a minute per client address.

## Trade-offs

- Shared tokens are not user accounts: there is no record of *who* read something, and no single
  sign-on. For one small team this is enough; a proxy such as oauth2-proxy can go in front for more.
- Stateless sessions cannot be revoked one at a time. Signing out clears the cookie in that browser;
  to end every session, change the token or `SESSION_SECRET`.
- The attempt counter is in memory, so it is per API process. Tokens are long and random, so
  guessing is not practical anyway; the limit mostly keeps the logs quiet.

## Evidence

`TestAccessMatrix` checks 17 routes against 7 kinds of caller. Other tests cover a forged role, an
expired session, a changed token, spoofed `X-Forwarded-For` and cross-site requests.

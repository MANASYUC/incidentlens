# ADR 0009: Release packaging

**Status:** accepted, Phase 7

## Decision

One host, Docker Compose, in `deploy/`, separate from the development stack.

- **A separate file, not an override.** An override can only add to the development file. Forgetting one
  line would publish the database port or keep a default password. The release starts from nothing.
- **One way in.** Caddy serves the built dashboard and forwards `/api` and `/otlp`. Nothing else is
  published, and the database network has no route out.
- **Private by default.** It listens on 127.0.0.1 until a domain is set. With a domain Caddy gets a certificate.
- **Secrets are generated, never defaulted.** `setup.sh` writes random ones, and the API refuses to start with weak ones (ADR 0008).
- **Least privilege.** The API and worker use a database role that cannot change tables. Containers run
  read-only, without Linux capabilities. The Claude key is given to the worker only.
- **The demo shop is optional**, and without it the endpoints that break things do not exist.

## Trade-offs

- One host is one point of failure. Accepted data survives a crash because it is in PostgreSQL, but
  IncidentLens is unavailable while the host is. Kubernetes or a managed database would fix that, and
  would be far more to run than this tool needs.
- Images are built on the host from a tag. Pulling published images would be faster; that is worth adding
  once someone else installs it.
- Telemetry can be sent through the public site, because monitoring apps on other machines is the point.
  It needs its own token, and bodies are limited in size before and after decompression.
- Not hosted publicly. The owner chose to run it on their own machine (2026-12-27).

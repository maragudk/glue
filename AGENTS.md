# glue

This is maragu.dev/glue, a Go module with glue code for applications. It's an opinionated and personal framework for web applications in Go. I use it for all my web apps. It is specifically not a general-purpose framework, so there are many things that are intentionally not configurable.

This also means that breaking changes are okay, since all users of the module are well-known and controlled.

Even so, glue is a library: don't justify code decisions by assuming how consumers use it. A code path you can't see in this repo may still be exercised by a consumer, so design and review for correctness across all valid uses of the public API. (Breaking changes are fine because callers can be updated; assuming runtime usage patterns is not.)

The primary storage is either SQLite or PostgreSQL, for which there is setup code and helpers in packages `sql`, `sqlitetest`, `postgrestest`.

Background jobs use a queue in the database, and supporting code is in `jobs`.

HTTP server, handlers, and middleware are in `http`. HTTP session storage is set up in `sqlitestore` or `postgresstore`. HTML is generated with gomponents in the `html` package.

Transactional emails are sent through Postmark (`email/postmark`) or Lettermint (`email/lettermint`). Both implement `email.Sender` and share their rendering and checks in `email/internal`. Test helpers are in `email/postmarktest` and `email/letterminttest`.

Object storage code is in the `s3` and `s3test` packages.

## Memory

Agent memory for this project. Use the `memory` skill before adding, changing, or removing entries.

### Real email only to example.com or maragu.dk

Real sends through a live email provider (Lettermint, Postmark), whether from tests, probes, or manual checks, may only go to addresses at `example.com` or `maragu.dk`, never another live domain, including provider test domains like `@lettermint.dev`. On 2026-12-02 a builder sent to `ok@lettermint.dev` while testing the Lettermint sender, and Markus had it stopped immediately. Put this rule in any brief involving a live send, and check recipient domains in live-test code before running it.

### Tests fail on missing config, never skip

A test that needs a key or other config fails with a clear message when it's missing; it only skips under `-short`. On 2026-12-02 a brief asked for the live Lettermint test to skip without `LETTERMINT_KEY` (so fork PRs without secrets would pass), and Markus reversed it: "Don't skip tests!" Don't brief sub-agents otherwise.

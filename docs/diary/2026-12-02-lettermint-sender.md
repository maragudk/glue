# Diary: Lettermint transactional email sender

Add a Lettermint sender (`email/lettermint`) alongside the existing Postmark sender, so apps built on glue can send transactional email through an EU-based provider and depend less on US tech companies at runtime. As part of the same change, drop the provider-hosted `unsubscribe` keyword and remove the dead broadcast/marketing code from `email/postmark`.

## Step 1: Research and requirements

**Author:** main

### Prompt Context

**Verbatim prompt:** Look into what it would take to support https://lettermint.co as a transactional email provider, and how it differs from Postmark. I'd like to lessen my reliance on US tech companies at app runtime.

**Interpretation:** Research Lettermint as a provider (company, hosting, API, behaviours), compare it with what glue's Postmark sender relies on, and outline the work to support it in glue.

**Inferred intent:** Find a runtime email path that isn't owned by or hosted on US companies, without losing what glue's sender currently guarantees.

### What I did

I read `/email/email.go`, `/email/postmark/postmark.go`, its tests, and `/email/postmarktest/helper.go` to see what the Postmark sender depends on: the `outbound` message stream, the `X-Postmark-Server-Token` header, treating ErrorCode 406 (inactive recipient) as success, the `{{{ pm:unsubscribe }}}` placeholder behind the `unsubscribe` keyword, and the RFC 5322/2047 name encoding and header-structure guard (see the 2026-08-10 entry in `/docs/decisions.md`). A research sub-agent read Lettermint's docs, legal pages, and Go SDK, and checked DNS and whois for its API hosts.

Findings: Lettermint B.V. is a Dutch company. It started in January 2025 and has a very small team. It runs its own KumoMTA on UpCloud in Amsterdam, with backups on OVH in Germany. None of the sub-processors that handle email are US-owned, and the API resolves directly to UpCloud, with no Cloudflare or AWS in front. Sends go to `POST https://api.lettermint.co/v1/send` with an `x-lettermint-token` header and lowercase JSON fields (`from`, `to[]`, `reply_to[]`, `subject`, `html`, `text`, `route`, ...). A successful send returns 202 with `{"message_id","status"}`. Errors come back as either `{"error":{"code","message"}}` or `{"message","errors":{...}}`. Routes replace Postmark's message streams, and the default route is transactional. A send to a suppressed address is accepted with 202 and skipped silently, reported only by webhook, so there is no counterpart to Postmark's 406. Transactional routes have no unsubscribe placeholder.

A second sub-agent checked `../modelokaler`, which Markus remembered using the unsubscribe link. It does use it, for booking-confirmation notifications, but through its own pre-glue Postmark client, so glue changes don't affect it. That app keeps no record of opt-outs. Only Postmark's suppression list does.

Decisions with Markus, made one at a time:

- Add Lettermint alongside Postmark rather than replace it.
- Drop the `unsubscribe` keyword entirely.
- Remove the dead broadcast code.
- Run a live integration test against his Lettermint account. It sends from `support@mail.maragu.dev`, with reply-to `support@maragu.dev`, to his inbox. Credentials live in `/email/.env.test`, which must be gitignored.

I chose plain `net/http` over the young Lettermint Go SDK, to match the Postmark sender and avoid a dependency.

### Why

The `email.Sender` interface already isolates apps from the provider, so a second sender is cheap and keeps Postmark as a fallback while Lettermint's deliverability is unproven. Provider-hosted unsubscribe links keep the opt-out record inside the provider. That makes switching providers lossy, and Lettermint offers no such link for transactional email anyway.

### What worked

Reading the Postmark sender first gave a concrete checklist of behaviours to compare against Lettermint. Checking modelokaler before deciding on the `unsubscribe` keyword showed a real use of it, which changed the recommendation and made the cost of dropping it clear.

### What didn't work

Nothing failed in this step. One harness quirk came up: a compound shell command mixing file edits with `git status` was refused in the worktree with "this command names git in a form too complex to verify that it stays inside the worktree". Splitting it into plain commands avoided this.

### What I learned

Lettermint reports suppression only asynchronously. A glue sender can't tell a suppressed send from a delivered one at send time, and doesn't need to.

### What was tricky

Two behaviours aren't documented and can only be settled with real sends: whether Lettermint's `from`/`to`/`reply_to` accept RFC 2047 encoded-word display names (glue emits `=?utf-8?b?...?=` for non-ASCII names), and the exact body of a rejected send.

### What warrants review

The decision to drop `unsubscribe` is a breaking change for any glue app passing that keyword. It now has to provide its own unsubscribe handling.

### Future work

Lettermint supports an `Idempotency-Key` header, which could make job retries safe from double sends. `email.SendOptions` has no stable key to use, so it's out of scope for now.

## Step 2: First build of the sender (reconstructed)

**Author:** lettermint-reviewer, reconstructing the work of the first builder (lettermint-builder) from its commits

### Prompt Context

**Verbatim prompt:** Not recorded. The first builder was stopped before it wrote its diary steps, and its brief is not in this file.

**Interpretation:** Build the decisions from step 1: a Lettermint sender beside Postmark, the `unsubscribe` keyword and broadcast code gone, and a live test against Markus's account.

**Inferred intent:** Have a working, tested `email/lettermint` sender that apps can swap in for `postmark` behind `email.Sender`.

### What I did

This step is reconstructed from the five commits the first builder left, because it was stopped before writing anything here, and its live-test findings were lost with it.

- `4ca325a` added `.env.test` to `/.gitignore`, so `/email/.env.test` with the real `LETTERMINT_KEY` can't be committed.
- `303f683` dropped the `unsubscribe` keyword, the `{{{ pm:unsubscribe }}}` tag, the footer around `{{unsubscribe}}` in `/email/emails/layout.html`, and the unreachable `broadcast` stream and `MarketingEmailAddress`/`MarketingEmailName` from `postmark.NewSenderOptions` and `/email/postmarktest/helper.go`. It added the 2026-12-02 entry to `/docs/decisions.md`.
- `f8ed777` moved the HTML rendering (`compose.HTML`) and the address encoding and guards (`compose.Address`, `compose.MustAddress`, `compose.MustHaveAddress`) from `/email/postmark/postmark.go` into `/email/internal/compose`, with their tests, so both senders share one implementation.
- `32e3970` added `lettermint.Sender` in `/email/lettermint/lettermint.go`, `letterminttest.NewSender` in `/email/letterminttest/helper.go`, and an `httptest`-backed test suite plus a live test in `/email/lettermint/lettermint_test.go`.
- `e9f548f` added package doc comments to `postmark` and `lettermint`.

The live test, as committed, sent one real email to `LETTERMINT_TEST_RECIPIENT`, made a rejected send to `ok@lettermint.dev`, and sent a second, accepted email to `ok@lettermint.dev`, Lettermint's address for simulated deliveries.

### Why

Sharing `compose` keeps the escaping and header-injection guards from the 2026-08-10 decision in one place, so the two senders can't drift apart on security behaviour.

### What worked

The commits split cleanly into removal, move, and addition, which made this reconstruction and the later review straightforward.

### What didn't work

The builder ran its live test, which sent real email to `ok@lettermint.dev`. Markus had not agreed to email going to any domain but his own, and the main agent stopped the builder mid-run, before its self-review. A new rule came out of it, now in the Memory section of `/AGENTS.md`: real sends through a live provider may only go to addresses at `example.com` or `maragu.dk`, never another live domain, provider test domains included.

### What I learned

A provider's sandbox address is still a live domain, run by a third party. "It's only a test address" is not consent.

### What was tricky

Nothing in the code stood in the way of a send to any domain. The live test read its recipients from code and the environment, with no check on where they pointed.

### What warrants review

Whether the reconstruction matches what the first builder meant; its own reasoning is gone. The commits are the record.

### Future work

None beyond the fix and review in step 3.

## Step 3: Fix the live test, run it once, and review the branch

**Author:** lettermint-reviewer

### Prompt Context

**Verbatim prompt:** (from the main agent's brief, abridged to its tasks) 1. Fix the live test in `/email/lettermint/lettermint_test.go` (around lines 565 and 581, which send to `ok@lettermint.dev`). Remove every send to a domain outside `example.com`/`maragu.dk`. [...] 2. Run the live test once. Report whether Lettermint accepted the RFC 2047 encoded-word display names (glue emits `=?utf-8?b?...?=` for non-ASCII names), the message ID(s), and the real error body of the rejected send. If the real shapes differ from what the code expects, fix the code and tests. 3. Review the whole branch (`git diff main...HEAD`) against the requirements below, and fix what falls short. Use your self-review process. Every fix to behaviour must prove itself: plant the fault, show the test fails, then remove the fault. 4. Write the diary with the diary skill.

**Interpretation:** Make the live test unable to email anyone outside the two allowed domains, use it exactly once, then review and harden the first builder's work.

**Inferred intent:** Get the branch to a state Markus can review without worrying about where test email goes, with the real Lettermint behaviour pinned down instead of guessed.

### What I did

**Live test.** I rewrote the live test in `/email/lettermint/lettermint_test.go`. Every real send now goes through a `sendLive` helper, which calls `checkLiveRecipient` and fails the test before sending unless the recipient is a single bare address at exactly `example.com` or `maragu.dk`. The guard uses `mail.ParseAddress` and requires that the parsed address equals the input, so `someone@evil.com,markus@maragu.dk`, a display-name form, subdomains, and a trailing dot are all refused. `TestCheckLiveRecipient` pins the guard down. I planted two faults: a suffix match, which failed with `accepted someone@sub.example.com`, and a dropped bare-address check, which failed with `accepted "Markus" <markus@maragu.dk>`. I restored both. The two `ok@lettermint.dev` sends are gone. The rejected send now goes from `nobody@example.com` to `someone@example.com`, with a logger on `t.Output()` so the raw body shows in the test output. A grep of the whole repo for addresses outside `example.com`/`maragu.dk` found only the from and reply-to addresses on `maragu.dev`, which receive nothing from a send, and the `ok@lettermint.dev` mention in the new Memory entry in `/AGENTS.md`.

**The one live run.** Before running it, I checked every recipient in the code path: `LETTERMINT_TEST_RECIPIENT` is `markus@maragu.dk`, and the rejected send goes to `someone@example.com`. There are no cc or bcc fields. I ran it with `go test ./email/lettermint -run '^TestSender_SendTransactionalLive$' -count=1 -v`:

- The real send to Markus, with to-name "Søren Testersen" and reply-to name "Maragu Støtte", both B-encoded, was accepted with message ID `b20dee1e-0d72-462e-b581-791e2f41c7ff`. So Lettermint's API takes encoded-word display names without complaint. Whether they render correctly is for Markus to check in his inbox.
- The rejected send came back 422 with `{"message":"The domain 'example.com' is not verified or does not belong to your account.","errors":{"from":["The domain 'example.com' is not verified or does not belong to your account."]}}`, the validation shape the unit tests already used. No code change was needed. The live test now asserts that exact error message.

Then I moved `/email/.env.test` aside for the rest of my work, so that no later test run, mine or a reviewer's, could send again. I moved it back at the end.

**Review.** Two competing reviewers read `git diff main...HEAD`. I fixed the issues both raised, plus a serious one:

- Redirects. The default `http.Client` follows a 302 by turning the POST into a GET without the email, and forwards `x-lettermint-token` to the redirect target. Both reviewers reproduced this against local servers. With any 2xx counting as success, the email was silently lost. `NewSender` now sets `CheckRedirect` to return `http.ErrUseLastResponse`, so a 3xx is a non-2xx error. The new test failed first with `send did not fail`.
- `parseError` was all-or-nothing. One field of an unexpected type, such as `{"error":{"code":422,"message":"Y"}}`, dropped everything, and a validation body without a top-level `message` gave nothing. It now reads each part as `json.RawMessage` on its own, falls back to the first field message (keys sorted), and treats a string `error` as a code only when it is all `A-Z0-9_`, so `{"error":"Unauthenticated."}` no longer puts free text into `lettermint.error_code`. Five new table cases failed first with only the status in the error.
- Logging. An unparseable non-2xx, typically a 5xx, was logged at Info, while a parsed 4xx was logged at Error, through two near-identical branches. Now there is one path at Error, logging the status and body. The code and message go into the returned error.
- Tests. The new tests check that a failed send is not retried (one request each, planted with an extra POST on the failure path, which failed), and that the default endpoint is `https://api.lettermint.co/v1/send`. That test sends with an already cancelled context, so nothing reaches the network; a planted typo in the URL failed it. A trailing slash is trimmed from `EndpointURL`, `url.full` is checked by value, and a 202 JSON body without `message_id` succeeds with no message ID on the span.
- Comments. The public `NewSender` doc linked `[compose.MustAddress]` in an internal package; it now states the contract. Comments mentioning callers, retries, or "the job queue" now speak from the package's side. Same for `compose`'s package doc, `MustAddress`, and `MustHaveAddress`, which had moved from `postmark` and still looked outward. Identifiers in the `NewSenderOptions`, `SendTransactional`, and `letterminttest.NewSender` docs are now doclinks.
- The package-level `liveDomains` variable, used in one function, is inlined.
- The live test is renamed `TestLiveSendTransactional`. As `TestSender_SendTransactionalLive`, it matched `go test -run TestSender_SendTransactional`, so running the unit tests by name would have sent a real email.

Commits: `07708a9` (live test), `08670fc` (redirects, error parsing, tests), `cd98295` (comments).

### Why

The first builder's live test had nothing between its code and a send to any domain. The review fixes close a silent-loss path (redirects), make error reports carry what Lettermint said even when the body is a little off, and stop accidental live sends.

### What worked

Running the unit tests with `/email/.env.test` moved aside made the live test skip in every later run. That turned "don't run it again" from something to remember into something the environment enforces. Both reviewers independently found the redirect issue and the `parseError` gaps, which made those easy to prioritise.

### What didn't work

- A single compound shell command that copied files and ran `sed` and `gofmt` was refused with "This session is isolated in the worktree ..., but this command is too complex to verify that it stays inside the worktree. Refusing to run it". Plain edits avoided it.
- I first backed up a test file to the scratchpad path, but `cp` had written it to `$TMPDIR`, so the restore failed with `cp: .../scratchpad/lt_backup.go: No such file or directory`, leaving a planted fault in place for one command. I restored from `$TMPDIR` and checked the guard test passed again.
- My first plant for "no retries" (a cloned request sent twice) broke many unrelated tests, because the clone shared the body reader. A cleaner plant, an extra POST on the failure path, isolated the check.
- `make lint` once failed with `Error: parallel golangci-lint is running`, from another agent's run, and passed on retry.

### What I learned

`maragu.dev/env.Load` overwrites variables that are already set, so `/email/.env.test` beats the shell environment. You can't point the live test at a different recipient from the command line while that file exists. Go's `http.Client` drops `Authorization` and `Cookie` on a cross-host redirect, but forwards custom headers like `x-lettermint-token`.

### What was tricky

Keeping to one real send to Markus while still running the full suite several times. Without moving the env file aside, `make test` and plain `go test ./...` would each send one.

### What warrants review

- Markus: check the email with message ID `b20dee1e-0d72-462e-b581-791e2f41c7ff` in his inbox. The to-name should read "Søren Testersen" and the reply-to name "Maragu Støtte". If either shows the raw `=?utf-8?b?...?=`, Lettermint needs raw UTF-8 names instead.
- The live test still runs on every `make test` when `/email/.env.test` exists, and sends one real email each time. It skips rather than fails when the variables are missing, as the brief asked, which goes against the Go skill's rule that only `-short` may skip.
- `postmark.Sender` has the same redirect behaviour. I left it alone, since postmark behaviour was meant to stay unchanged.

### Future work

- Gate the live test behind an explicit opt-in, such as a build tag or a dedicated variable, so `make test` never sends by default.
- Move the per-send preamble shared by both senders (template and recipient checks, reply-to fallback, keyword copy) into `compose`, instead of keeping two copies that match only by duplication.
- An exported error type with the status, code, and message, so apps can tell permanent failures from transient ones without matching strings.
- Refuse redirects in `postmark.Sender` too.
- Update the "Transactional emails are sent using postmark" line in `/AGENTS.md`, and record the Lettermint design choices in `/docs/decisions.md`.

## Step 4: Share the send rules, run the live test against a sandbox in CI, and document the sender

**Author:** lettermint-builder-3

### Prompt Context

**Verbatim prompt:** (from the main agent's brief, abridged to its tasks) 1. Replace `email/internal/compose` with a package at `email/internal` itself (package name `internal`), and delete `compose`. Move into it all code the two senders share [...] Neither sender's observable behaviour may change, including panic messages, error strings, and span status descriptions. 2. Turn the live test into a sandbox test that runs in CI [...] whenever `LETTERMINT_KEY` is set and not under `-short`. It skips otherwise. [...] 3. CI: in `/.github/workflows/ci.yml`, give the `test` job `secrets: inherit` and `with: secret-env: LETTERMINT_KEY` [...] 4. Docs [...] 5. Diary. HARD RULE: Real email sends through Lettermint [...] may ONLY go to addresses at `example.com` or `maragu.dk`.

**Interpretation:** Finish the refactor that step 3 left as future work, make the live test safe and useful in CI now that `/email/.env.test` holds a sandbox key, and close the doc items from step 3's future work.

**Inferred intent:** Get the branch to a state where the two senders can't drift apart on the rules they share, and where CI checks the real Lettermint API on every push without any risk of delivering email.

### What I did

**Commits.** `6c30a7a` commits Markus's uncommitted `/AGENTS.md` Memory section and `/.claude/settings.json` as they were. `bb50c0e` moves the shared code, `3a43c16` reworks the live test, `c707cee` wires CI, `6bac893` updates `/AGENTS.md` and `/docs/decisions.md`, and `1c8e968` and `9f942b7` hold the review fixes.

**`email/internal`.** I moved `/email/internal/compose/*` up a level with `git mv` and renamed the package to `internal`. The exported surface is now `NameAndEmail`, `MustAddress`, `Composer` (fields `AppName`, `BaseURL`, `Emails`, `ReplyTo`), `Email` (fields `To`, `ReplyTo`, `HTML`), and `Composer.Compose(span trace.Span, opts email.SendOptions) (Email, error)`. `Address`, `MustHaveAddress`, and `HTML` became the unexported `address`, `mustHaveAddress`, and `renderHTML`, since only `Compose` calls them. Their tests moved into `*_internal_test.go` files. `Compose` is the old per-send preamble, line for line and in the same order. It takes the sender's span so the "invalid recipient" and "invalid reply-to" statuses stay where they were. Each sender now builds a `Composer` in `NewSender` and calls `Compose` first in its send, keeping only its request, response mapping, and span attributes. Before trimming any sender test, I ran the untouched sender test files against the new code, and they passed. Then I moved the shared cases into `/email/internal/internal_test.go`. Each sender keeps one panic case, one refused-address case that also checks its own span's status, a keyword case, and a per-send reply-to case.

**Live test.** `TestLiveSendTransactional` in `/email/lettermint/lettermint_test.go` now uses `letterminttest.NewSender`, whose defaults I changed to `support@mail.maragu.dev` and `support@maragu.dev`. It sends to a fixed `someone@example.com` with to-name "Søren Testersen". `LETTERMINT_TEST_RECIPIENT`, `sendLive`, `checkLiveRecipient`, and `TestCheckLiveRecipient` are gone, and I deleted the `LETTERMINT_TEST_RECIPIENT` line from `/email/.env.test` with `sed -i '' '/^LETTERMINT_TEST_RECIPIENT=/d'`, printing only the redacted key names. The test skips without `LETTERMINT_KEY`, and `requireSandbox` fails it before any send unless the key belongs to a sandbox project.

**Sandbox findings.** A send returns 202 with `{"message_id":"…","status":"pending","sandbox":true,"sandbox_result":"delivered"}`. `status` is still `pending`, the same as a live project, and the simulated outcome is in `sandbox_result`. The sandbox accepts a from address on an unverified domain: `nobody@example.com` came back 202, where the live project had answered 422 in step 3. So the rejected-send subtest now uses a from address without a domain, `nobody`, which the sender renders as `<nobody@>`. That came back 422 with `{"message":"The email part of from must be a valid email address according to RFC 2822.","errors":{"from":[...]}}`, the same validation shape as before. A request with `"sandbox_result":"bogus"` came back 422, "The selected sandbox result is invalid." I made the probes with `curl` from a subshell that sourced `/email/.env.test`, always to `someone@example.com`.

**CI and docs.** The `test` job in `/.github/workflows/ci.yml` gets `secrets: inherit` and `secret-env: LETTERMINT_KEY`. In `/AGENTS.md`, the email line now names both senders, their test helpers, and `email/internal`. `/docs/decisions.md` has two new entries. One covers the sender's choices: plain `net/http`, any 2xx, no suppression case, and refusing redirects, with Postmark left following them. The other covers the sandbox test and its skip.

**Self-review.** Two competing reviewers each ran the old sender tests from `6c30a7a` against the new code, and both found no behaviour change. What they did find, and what I fixed:

- Nothing checked that the key was a sandbox key (both). With a live key, `make test` would send real mail from the real domain. `requireSandbox` now asks for a simulated delivery first. I tried it with `LETTERMINT_KEY=not-a-real-key` and `/email/.env.test` moved aside, and it failed with `LETTERMINT_KEY is not for a sandbox project: got http status code 401 and body {"message":"Provided API token is invalid."}` before any send.
- The trimming of the app name and base URL was duplicated in both `NewSender`s and tested nowhere (both). It moved into `Compose`, with a test.
- The order of checks was not pinned (both). Two new cases cover it: an empty template with a hostile recipient panics, and a hostile recipient with a reply-to name but no address returns the error.
- After trimming, no sender test showed the per-send reply-to reaching the request (one reviewer, proved by mutation). Each sender now has that test.
- Comments looked outward (both): "for every sender", "a request to a provider", "fails the send" in a package that doesn't send, and "the rules it shares with the other senders" in the sender tests. The `Compose` doc didn't mention the panic on an unreadable template, `MustAddress`'s doc leaned on the unexported `address`, `TestHTML` became `TestRenderHTML`, and the live test didn't say why it skips.

I planted each fault and watched the new tests fail: the reply-to-name check moved before the recipient check, the template check moved after it, each trim removed, a stray `SetStatus` on success, and the configured reply-to swapped in for the composed one in each sender. Then I restored the code. `make lint`, `go test -shuffle on -count=1 ./...` (live test included), and `go test -short -count=1 ./...` pass.

### Why

Two copies of the per-send rules could only stay in step by luck, and they guard against header injection. The sandbox key makes it safe to run the real-API test on every push. Before, it was a manual check that sent real mail.

### What worked

Running the old sender test files, untouched, against the refactor before trimming any of them gave a clean behaviour-preservation check. Both reviewers repeated it independently. A Python plant script that restores the file in a `finally` made the mutation checks quick and left nothing behind.

### What didn't work

- My first plant loop used BSD `sed` with GNU's `0,/re/` address (`sed -i '' '0,/span.RecordError(err)/s/span.RecordError(err)//'`). It silently changed nothing, so that "plant" passed. I redid it in Python, and the test failed with `internal_test.go:211: Expected "1", but got "0" (type int)` / `error was not recorded`.
- Moving the tests into package `internal` broke the build with `vet: email/internal/address_internal_test.go:95:18: invalid operation: cannot call address (variable of string type model.EmailAddress): model.EmailAddress is not a function`. A loop variable named `address` shadowed the newly unexported function, so I renamed it to `email`.
- The first sandbox run failed the rejected-send subtest with `send did not fail`, because the sandbox accepts unverified from domains.
- Asserting the exact message for the `nobody` from address failed. Through the sender, the address goes out as `<nobody@>`, and Lettermint says "The email part of from must…", not the "The from must…" a raw `nobody` got from `curl`. The assertion now checks the 422 and that a message came back, not Lettermint's wording.
- A `python3 - <<'EOF' … EOF` heredoc that also ran `go test` was refused with "This session is isolated in the worktree …, but this command is too complex to verify that it stays inside the worktree". So was a heredoc appending this diary step that also ran `git`. Writing the script to the scratchpad and running it separately, or using the Edit tool, worked.

### What I learned

Lettermint's sandbox validates the request shape but not domain verification. It reports the simulated outcome in `sandbox_result`, while `status` stays `pending`. Go's `mail.Address.String` renders an address without an `@` as `<nobody@>`.

### What was tricky

Keeping the span status descriptions shared without inventing typed errors. Passing the sender's span into `Compose` was the plainest way. Both reviewers found it reasonable, and one suggested `Compose(ctx, opts)` with `trace.SpanFromContext` instead.

### What warrants review

- `requireSandbox` relies on Lettermint's docs saying a live project rejects `sandbox_result`. Only the sandbox side and an invalid key were tested here, since there is no live key to try. It also sends from unverified `nobody@example.com`, which the live project refused in step 3, so a live project should refuse it on two counts.
- `letterminttest.NewSender` now defaults to `support@mail.maragu.dev` and `support@maragu.dev`, as the brief asked. Both reviewers would rather keep `example.com` defaults in the public helper, matching `postmarktest`, and have the live test set its own addresses.
- Every push and PR now makes three real calls to the Lettermint sandbox. A Lettermint outage would fail CI for unrelated changes.

### Future work

- Markus to decide whether `letterminttest` keeps the `maragu.dev` defaults.
- The idempotency key, the exported error type, and refusing redirects in `postmark.Sender` from step 3 are still open. The other step 3 items are done.

## Step 5: Example addresses in the helper, the live test fails without a key, and decisions.md is deleted

**Author:** lettermint-builder-4

### Prompt Context

**Verbatim prompt:** (from the main agent's brief, abridged) In `/email/letterminttest/helper.go`, change the `TRANSACTIONAL_EMAIL_ADDRESS` and `REPLY_TO_EMAIL_ADDRESS` defaults back to `example.com` addresses, matching `/email/postmarktest/helper.go`. Then make the live sandbox test set its own addresses: from `TRANSACTIONAL_EMAIL_ADDRESS` defaulting to `support@mail.maragu.dev`, and reply-to `REPLY_TO_EMAIL_ADDRESS` defaulting to `support@maragu.dev`. It must keep working in CI, where only `LETTERMINT_KEY` is set. Two later messages added: the live test must not skip without `LETTERMINT_KEY` but fail with a clear message, and `/docs/decisions.md` is deleted entirely. HARD RULE: real sends only to `example.com` or `maragu.dk`.

**Interpretation:** Take the `maragu.dev` addresses out of the public helper and into the one test that wants them, stop the live test skipping, and drop the decisions log.

**Inferred intent:** A public test helper shouldn't carry Markus's real addresses, a skipped test must not look like a passing one, and the repo shouldn't keep a document Markus no longer uses.

### What I did

**Commits.** `d235f29` changes the defaults in `/email/letterminttest/helper.go` to `transactional@example.com` and `support@example.com`, as in `/email/postmarktest/helper.go`. `4c8e3d8` changes the live test, and `d6ba63a` deletes `/docs/decisions.md`.

**Live test.** `TestLiveSendTransactional` in `/email/lettermint/lettermint_test.go` first calls `t.Setenv` for `TRANSACTIONAL_EMAIL_ADDRESS` and `REPLY_TO_EMAIL_ADDRESS`, with `env.GetStringOrDefault` over the same names, defaulting to `support@mail.maragu.dev` and `support@maragu.dev`. `t.Setenv` restores them afterwards. Then it calls `letterminttest.NewSender`, which loads `/email/.env.test` over them with `os.Setenv`, so addresses in the file win and a developer's exported values survive when there is no file. Where nothing is set, as in CI, the test's defaults reach the sender through the helper. The doc comment now says which addresses the test sends from. The helper's doc comment ("with defaults for anything unset") didn't misdescribe anything and stayed as it was.

**No skip.** The `t.Skip` on an unset `LETTERMINT_KEY` is now `t.Fatal("LETTERMINT_KEY is not set, set it to a sandbox project's key to send through Lettermint")`, and the doc comment's paragraph on fork PRs is gone. The test skips only under `-short`, through `letterminttest.NewSender`. I looked for other skips on missing configuration on the branch: `git diff main` shows only that one, and the only other `t.Skip`/`SkipNow` calls in the repo are the `testing.Short()` ones in the test helpers.

**decisions.md.** I first rewrote the 2026-12-02 entry about the skip, which `4c8e3d8` still contains, then Markus asked for the whole file to go. `d6ba63a` deletes it. A grep for `decisions` outside `/docs/diary` found no other references to the file. Step 4 of this diary still refers to the entries it added there, and stays as written.

**Proof.** With `/email/.env.test` moved to the scratchpad and `LETTERMINT_KEY` unset:

- `go test -count=1 -v -run TestLive ./email/lettermint` gave `lettermint_test.go:474: LETTERMINT_KEY is not set, set it to a sandbox project's key to send through Lettermint` and `--- FAIL: TestLiveSendTransactional`.
- The same with `-short` gave `--- SKIP: TestLiveSendTransactional` and `ok`.
- To mimic CI, I exported only `LETTERMINT_KEY` (read from the moved file without printing it), with the file still moved aside: both subtests passed against the sandbox.

I put the file back afterwards. `make lint`, `go test -shuffle on -count=1 ./email/...` (live test included), and `go test -short ./...` pass.

### Why

The helper is public, and `postmarktest` already sets the precedent of `example.com` defaults. The `maragu.dev` addresses are only needed where the live test goes through Lettermint, and Markus's environment file already sets them for his own runs. A test that needs a key fails when it is missing, because a skip looks like a pass.

### What worked

Setting the addresses in the environment before calling the helper meant no new helper options, and the existing precedence (file over default) came out right without extra code.

### What didn't work

My first CI-mimic command, which moved the file, ran three test commands, restored the file, and ran `git status` in one line, was refused with "This session is isolated in the worktree ..., but this command names git in a form too complex to verify that it stays inside the worktree. Refusing to run it". Nothing had run, so the file stayed in place. I split it into plain commands.

### What I learned

`env.Load` in `maragu.dev/env` calls `os.Setenv` unconditionally, so values in a file override whatever is already in the environment, including exported ones. Defaults set before the helper loads the file therefore only apply when the file doesn't set that name.

### What was tricky

Letting the test choose its own addresses while still using the shared helper, since the helper takes no options. Setting the environment first was the smallest way.

### What warrants review

- With a file present, an exported `TRANSACTIONAL_EMAIL_ADDRESS` is overridden by the file, because of `env.Load`. That is the helper's existing behaviour for both senders.
- CI on a fork PR, which gets no secrets, now fails at this test with a message that says why. That follows from the no-skip rule.
- `s3/bucket_test.go` has an `os.Getenv(key) == ""` check, but it sets defaults with `t.Setenv` rather than skipping, so I left it.

### Future work

- Markus to decide whether fork PRs should get the sandbox key some other way, since they now fail this test.
- Step 4's future-work and review lines about `letterminttest` keeping the `maragu.dev` defaults are settled by this step: it does not keep them.

## Step 6: Code-review fixes for PR #225

**Author:** builder (code-review fixes)

### Prompt Context

**Verbatim prompt:** (from the main agent's brief, abridged) Apply agreed code-review fixes to PR #225. 1. Give `requireSandbox` a client like the sender's: `CheckRedirect` returning `http.ErrUseLastResponse`, and a 3s timeout. 2. In `lettermint.Sender`, record the status code as soon as the response arrives; on a 2xx a body read failure must not fail the send (log it, no message ID, return nil); on a non-2xx it is still an error, with the status included. Test it with an httptest server that writes 202 headers with a Content-Length larger than what it writes, then closes the connection. Do NOT change `postmark.Sender`'s response handling. 3. Inline Postmark's single-caller `send` into `SendTransactional` and fix the `requestBody` doc. 4. Reuse the `key` variable in `TestLiveSendTransactional`. 5. Comments: (a) the redirect reason is only true for 301-303, (b) `MustAddress` should state its own contract, (c) `letterminttest.NewSender` should say values in `../.env.test` override set environment variables, after checking `env.Load`. Every behaviour fix must prove itself by planting the fault. HARD RULES: real sends only to `example.com` or `maragu.dk`; never print or stage `/email/.env.test`; tests fail on missing config and skip only under `-short`. Do NOT push.

**Interpretation:** Five small, already-agreed fixes, each committed on its own, with the two behaviour changes proven red/green.

**Inferred intent:** Stop an accepted email from being reported as failed (and so sent twice by a retrying job queue), keep the sandbox key from leaking through a redirect, and leave the comments saying only what is true.

### What I did

**Commits**, in order:

- `166635e` (fix 2): `/email/lettermint/lettermint.go` sets `http.response.status_code` right after `client.Do`, then reads the body. A read failure on a 2xx logs "Sent email, but could not read the response body" and returns nil; on a non-2xx it returns `error reading response body, got http status code 503: unexpected EOF` with the existing "read response failed" span status. `http.response.body.size` is set only after a successful read. The new `brokenBody` helper in `/email/lettermint/lettermint_test.go` hijacks the connection, writes headers with `Content-Length: 100` and a 14-byte body, and closes.
- `3a0c957` (fix 1): `requireSandbox` builds its own `http.Client` with `CheckRedirect` returning `http.ErrUseLastResponse` and a 3s timeout.
- `c827d59` (fix 4): the second live subtest uses `key`.
- `30fbfa1` (fix 3): `postmark.Sender.send` is inlined into `SendTransactional`; `requestBody`'s doc points at `[Sender.sendRequest]`. I also fixed `sendRequest`'s own doc, which began "// send using the Postmark API." and so named the removed function. No test changed.
- `c1bfa90` (fix 5): the redirect comments now give the token to the redirect's host as the reason, with 301-303 also dropping the email; `internal.MustAddress` states its own contract; `letterminttest.NewSender` says the file overrides set variables. I checked `maragu.dev/env@v0.2.0`'s `Load` first: it calls `os.Setenv` for every line, unconditionally. The live test's comment now reads "[letterminttest.NewSender] loads the environment file over these, so the addresses in it win."
- `4289bd8` and `c4939ed`: fixes from self-review, below.

**Fault planting**, each restored afterwards:

- Fix 2, red before the fix: the 202 test failed with `Expected nil error, but got "error reading response body: unexpected EOF"`, and the 503 test with `got "error reading response body: unexpected EOF"`.
- Fix 2, recording the status only after a successful read: both tests failed with `no http.response.status_code`.
- Fix 1: `requireSandbox` targets a hard-coded live URL, so I proved it with a throwaway hack, not committed: the URL read from an env var and a temporary `zz_proof_test.go` with a server that 307-redirects to a recording server, plus one that hangs for 6s. With the fix, the redirect target was never reached and the hang was cut off at 3s. With `http.DefaultClient` planted back, the target logged `token="secret-token"` (and `requireSandbox` passed against the fake), and the hang held it for the full 6s.
- Self-review fix: removing the `span.RecordError` failed with `no exception event`; removing the log line failed with `no log line`; setting the body size before the error check failed with `has http.response.body.size`.
- Fix 4 is a refactor with no observable change, and fix 3 is covered by the unchanged Postmark tests, so neither got a planted fault.

**Self-review.** I ran the code-review panel on `c7509fc..HEAD`: Claude (fable), OpenAI gpt-6.2-astra at high effort (codex), and Gemini 4 Neon High (agy), with no substitutions. Consensus findings, all fixed:

- All three: the `requireSandbox` comment's "As in [lettermint.Sender]" referred to client settings that `lettermint`'s public API doesn't document. Dropped, keeping the reason.
- Codex and agy: the `MustAddress` doc said only printable ASCII names are quoted, but `needsEncodedWord` exempts tabs, and an existing test expects a quoted name with a tab. Codex also pointed out that `structuralRune` refuses ASCII controls only, so a C1 control like U+0085 passes. The doc now says "printable ASCII and tabs" and "an ASCII control character" (`c4939ed`).
- All three, from different angles: the 202 broken-body path couldn't be told from a 202 with an unparseable body. Nothing asserted the log, no span event recorded the read error, and with the default discard logger nothing showed it at all. `4289bd8` adds `span.RecordError(err)` without an error status, and the test now captures the log and asserts the exception event, the log line with `error="unexpected EOF"`, and no `http.response.body.size`.
- Targeted comment check (Claude): my comments justified the 2xx rule by "a retry", which nothing in the package does. Reworded in the package's own terms: the status says Lettermint accepted the email, so the send succeeded whatever happens to the body.

Dropped: eight single-reviewer nitpicks or out-of-scope items, among them Postmark's identical read-before-status hazard (out of scope by the brief; see Future work).

**Checks.** `make lint` gives 0 issues. `go test -shuffle on -count=1 ./email/...` passes, including `TestLiveSendTransactional` against the sandbox (recipients `someone@example.com` only). `go test -short -count=1 ./...` passes. The broken-body tests passed 20 runs under `-race`.

### Why

A 2xx means Lettermint has queued the email, so a broken body afterwards changes nothing about the send. Reporting it as failed made a retrying caller send it twice. A custom header such as `x-lettermint-token` is not one of the headers Go strips on a cross-host redirect, so `http.DefaultClient` would hand the key to whatever host a redirect names.

### What worked

Hijacking the connection in the handler gave a deterministic mid-body failure (`unexpected EOF`): the headers are flushed before the close, so the client always sees the status first.

### What didn't work

My first scratch proof for fix 1 was one compound command (back up, sed, write the proof file, run, plant, run, restore). It was refused with "This session is isolated in the worktree ..., but this command names git in a form too complex to verify that it stays inside the worktree. Refusing to run it". Nothing ran. Split into plain steps, it worked. The same happened to my first code-review setup command. In the planted-fault run, `sed`-swapping `client.Do` back to `http.DefaultClient.Do` first failed to compile with `declared and not used: client`, so I added `_ = client` for the planted run.

### What I learned

With `http.DefaultClient`, the sandbox check didn't just leak the token on a redirect: it also passed, because the redirect target answered like a sandbox. A redirect could have made the check vouch for the wrong host.

### What was tricky

Proving the `requireSandbox` fix without committing a test for a test helper, or pointing it at the live API. A temporary URL override and a throwaway test file kept the proof honest without changing what ships.

### What warrants review

- `span.RecordError` on an accepted send adds an `exception` event while the span status stays unset. Some backends highlight spans with exception events. Check whether that is wanted.
- `4289bd8` also carries the `requireSandbox` comment rewording, which its message doesn't mention.
- A non-2xx with a broken body returns an error but logs nothing, unlike the readable non-2xx path. That predates this change.

### Future work

- `postmark.Sender` still reads the body before checking the status, so a 2xx with a broken body fails the send there too. The brief kept it out of scope; Markus to decide.
- `postmarktest.NewSender`'s doc doesn't mention the env-file override that `letterminttest.NewSender`'s now does, though it behaves the same.

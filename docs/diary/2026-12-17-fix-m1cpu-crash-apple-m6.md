# Diary: Fix init crash on Apple M6 from go-m1cpu

Any binary importing `maragu.dev/glue/app` crashed during package init on an Apple M6 Mac, with `SIGSEGV: segmentation violation` inside `github.com/shoenig/go-m1cpu._Cfunc_initialize()`. The goal is that binaries importing glue no longer crash on Apple M6, and nothing else changes.

## Step 1: Reproduce, confirm the cause, and choose the fix

**Author:** main

### Prompt Context

**Verbatim prompt:** Read the brief at /private/tmp/claude-502/s/739206123575/scratchpad/glue-m1cpu/brief.md and work from it. Do not rename the Rex session.
**Interpretation:** The brief reports a second-hand crash in go-m1cpu's cgo init on Apple M6 and asks for a reproduction on this machine, which is an Apple M6, then confirmation of the cause, then a researched fix with no other behavior change.
**Inferred intent:** glue's consumers must be able to run on the newest Apple hardware, and the fix should be the smallest correct dependency change, not a guess.

### What I did
I reproduced the crash in a fresh worktree on this Mac mini (`sysctl machdep.cpu.brand_string` reports `Apple M6`, Go is go1.27.5 darwin/arm64). Running `go test -count=1 -run XXX_none ./app/` builds the test binary and runs package init. It died before any test ran:

```
SIGSEGV: segmentation violation
PC=0x1896d4e98 m=0 sigcode=2 addr=0x0
signal arrived during cgo execution
...
github.com/shoenig/go-m1cpu._Cfunc_initialize()
	_cgo_gotypes.go:138 +0x2c
github.com/shoenig/go-m1cpu.init.0()
	/Users/maragubot/Developer/go/pkg/mod/github.com/shoenig/go-m1cpu@v0.1.7/cpu.go:151 +0x1c
```

`go mod why -m github.com/shoenig/go-m1cpu` confirmed the import chain: `maragu.dev/glue/app` -> `github.com/honeycombio/otel-config-go/otelconfig` -> `.../otelconfig/pipelines` -> `go.opentelemetry.io/contrib/instrumentation/host` (v0.53.0) -> `github.com/shirou/gopsutil/v4/cpu` (v4.24.6) -> `github.com/shoenig/go-m1cpu` (v0.1.7 in our go.mod).

A research sub-agent then checked the upgrade options against release notes, go.mod files on the module proxy, and the module source.

### Why
The brief asked for a reproduction and confirmation before any fix, since the report was second-hand. Knowing which package actually imports go-m1cpu tells us which dependency to move.

### What worked
The reproduction worked on the first try with no app code at all. Init order alone is enough to trigger it, which also makes it a cheap regression check.

### What didn't work
Nothing failed in this step. The crash itself is the failure we are fixing.

### What I learned
- gopsutil v4.24.9 (2024-10-01, shirou/gopsutil#1702) replaced the cgo code on darwin with `github.com/ebitengine/purego` and dropped go-m1cpu. Its latest release, v4.26.11, has `go 1.26.0`, which matches glue's go directive.
- otel-config-go v1.17.0 (2024-07-26) is its last release. The repository was archived on 2026-12-09, and its README now says to use the OpenTelemetry Go SDK directly. No upstream bump is coming.
- go-m1cpu has a known init crash on M5 chips (shoenig/go-m1cpu#25), fixed across v0.2.0 to v0.2.4. Bumping go-m1cpu alone also stops the crash, but it keeps cgo IOKit code in every glue binary.
- otel-config-go doesn't import gopsutil itself. Its only user is `contrib/instrumentation/host` v0.53.0, which calls `process.NewProcess`, `(*Process).TimesWithContext`, `cpu.TimesWithContext`, `mem.VirtualMemoryWithContext`, and `net.IOCountersWithContext`. All of these compile unchanged against v4.26.11, and in a scratch copy they returned sensible values on the M6.

### What was tricky
The crash is not in glue's code, nor in any module glue requires directly. It sits four hops down, behind an archived module. Under MVS, raising the indirect gopsutil requirement in glue's go.mod is enough for glue and for every consumer of glue, without touching otel-config-go.

### What warrants review
Decision: bump only `github.com/shirou/gopsutil/v4` to v4.26.11. That takes go-m1cpu out of the build entirely, with no cgo at init. It also pulls in small indirect bumps: purego, tklauser/go-sysconf, tklauser/numcpus, power-devops/perfstat, and golang.org/x/sys. On Linux, where glue apps run in production, the host metrics come from the same gopsutil API, now two years newer, so a reviewer should check that the builder verified the metrics still flow.

### Future work
Since otel-config-go is archived, glue should eventually replace it with direct OpenTelemetry SDK setup. That is out of scope here.

## Step 2: Bump gopsutil, verify, and decide on the Linux memory change

**Author:** builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read your brief at /private/tmp/claude-502/s/380125653601/scratchpad/handoff-m1cpu/brief.md and work from it.

Follow-up from the lead: "Lead here. Markus chose option 1: keep gopsutil v4.26.11 and accept the Linux memory "used" change. Record it in diary Step 2 as an intended side effect, with the measured pi3 numbers and the gopsutil PR reference, so a reviewer sees it. Then commit go.mod, go.sum, and the diary together, run the code-review self-review, and rewrite the report with STATUS: done."
**Interpretation:** Apply the decided fix from Step 1 (bump only `github.com/shirou/gopsutil/v4` to v4.26.11 and tidy), show the crash goes away, show go-m1cpu is out of the build, run the builds, tests, and lint, and show host metrics still behave on darwin and Linux.
**Inferred intent:** Ship the smallest dependency change that makes glue binaries start on Apple M6, with evidence a reviewer can trust, and with any behavior change surfaced rather than buried.

### What I did
I reproduced the crash once more on the M6 with `go test -count=1 -run XXX_none ./app/` (same `SIGSEGV` in `github.com/shoenig/go-m1cpu._Cfunc_initialize()` at `go-m1cpu@v0.1.7/cpu.go:151`), then ran `go get github.com/shirou/gopsutil/v4@v4.26.11` and `go mod tidy`. The go.mod diff is exactly what Step 1 predicted: gopsutil v4.24.6 to v4.26.11, `github.com/ebitengine/purego` v0.11.3 added, `tklauser/go-sysconf` v0.3.14 to v0.4.0, `tklauser/numcpus` v0.8.0 to v0.12.0, `power-devops/perfstat` to the 2026-09-16 pseudo-version, `golang.org/x/sys` v0.48.0 to v0.50.0, and `shoenig/go-m1cpu` gone. No direct requirement or `go` directive moved, and `go mod verify` reports all modules verified.

After the bump:
- `go test -count=1 -run XXX_none ./app/` prints `ok  maragu.dev/glue/app 0.235s [no tests to run]`.
- `go list -deps ./... | grep m1cpu` prints nothing, and `go mod why -m github.com/shoenig/go-m1cpu` says `(main module does not need module github.com/shoenig/go-m1cpu)`. `go mod graph` still lists edges to `go-m1cpu@v0.1.6` from the go.mod files of `otel-config-go@v1.17.0` and `contrib/instrumentation/host@v0.53.0`, which is expected and harmless.
- `go build ./...` and `go vet ./...` pass with cgo and with `CGO_ENABLED=0`, `GOOS=linux GOARCH=amd64 go build ./...` passes, and `golangci-lint run` reports `0 issues.`
- `go test -count=1 -shuffle on ./...` passes everywhere except packages that need services or config this machine doesn't have (details below).

For host metrics I wrote a throwaway program outside the repo. It points `maragu.dev/glue` at the worktree with a `replace`, so it resolves the same versions as glue (gopsutil v4.26.11, host v0.53.0, `otel/sdk/metric` v1.47.0), blank-imports `maragu.dev/glue/app` to exercise init, starts `host.Start` with a `sdkmetric.ManualReader`, burns 300 ms of CPU, and prints every data point. On darwin, the process CPU, system CPU, memory, and network metrics all came out with sensible values (see What worked). For Linux, I cross-compiled a static linux/arm64 binary and ran it on the Raspberry Pi `pi3` over ssh, deleting it afterwards, and compared it with `/proc` and with a second build pinned to the old gopsutil v4.24.6.

### Why
The brief's goal was no crash and no other behavior change, so every metric `contrib/instrumentation/host` emits needed checking on both the machine that crashed and the platform glue apps run on in production. Comparing against the old gopsutil on Linux is what turned up the memory change below.

### What worked
On darwin (M6), process CPU reported user 0.41 s and system 0.05 s for the 300 ms busy loop. System CPU time summed to 10.16 days per core, against 10.17 days since `kern.boottime`, so the tick scaling that go-m1cpu used to provide on Apple Silicon is still right. Memory used plus available was 34,359,738,368 bytes, exactly `hw.memsize`. Network totals were plausible. With `CGO_ENABLED=0`, all four (process CPU, system CPU, memory, and network) still come out, since gopsutil now reaches the darwin system calls through purego rather than cgo.

On Linux (pi3), the values matched `/proc` (CLK_TCK 100): user 9.63 s against 964 ticks, system 9.86 s against 986, idle 35277.47 s against 3527748, and "other" 12.82 s, which is iowait 12.34 plus softirq 0.48. Network rx was 48,871,638 bytes, the same as `/proc/net/dev`. Old and new gopsutil builds, run back to back, emitted the same metric names, attributes, and units, with consistent CPU and network values.

### What didn't work
Docker isn't installed on this Mac mini (`zsh: command not found: docker`; no podman, colima, or OrbStack either), and pi3 has none either. So the Postgres (port 5433) and versitygw S3 (port 7072) test services couldn't run, and `LETTERMINT_KEY` isn't set. These tests fail with `dial tcp [::1]:5433: connect: connection refused`, `dial tcp [::1]:7072: connect: connection refused`, and `LETTERMINT_KEY is not set, set it to a sandbox project's key to send through Lettermint`, in `/postgrestest`, `/sql` (postgresql subtests), `/s3`, `/s3test`, and `/email/lettermint`. I ran the whole suite again on the pre-bump go.mod and go.sum and diffed the sorted `--- FAIL` lines: identical. The only package that differs is `/app`, which failed with the crash before and passes after. CI, which has the services and the key, is the real check for those packages.

My first search for when gopsutil changed the memory formula was wrong. I grepped each release for the old line `ret.Used = ret.Total - ret.Free - ret.Buffers - ret.Cached`, which seemed to survive until v4.26.2. It did, but only inside an opt-out branch; grepping for `ret.Used = ret.Total - ret.Available` showed the default actually flipped in v4.25.8.

Self-review with the code-review skill used a panel of Claude (fable, sub-agent), OpenAI gpt-6.3-astra at xhigh (codex), and Gemini (agy). It found no problems in the go.mod and go.sum change; the Claude reviewer confirmed `go mod tidy -diff` is empty and that the only packages with cgo files in the build are `runtime/cgo` and `github.com/mattn/go-sqlite3`. All three caught mistakes in this diary entry, which I fixed before handing back. First, the size of the memory shift was wrong: I had written "120 to 170 MiB", which the table doesn't support (all three). Second, I had said glue apps' dashboards would shift, but glue disables metrics (codex and agy; I checked it in otel-config-go and go-envconfig, see What I learned). Third, my darwin `CGO_ENABLED=0` check had filtered its own output with `grep`, so I had recorded only two of the four metric groups. Re-running it unfiltered shows all four (Claude).

### What I learned
gopsutil changed how Linux `VirtualMemoryStat.Used` is computed (shirou/gopsutil#1873). Up to v4.25.7 it was `Total - Free - Buffers - Cached`. From v4.25.8 it's `Total - Available`, with an undocumented context key `WillBeDeletedOptOutMemAvailableCalc` to opt out, and v4.26.3 removed that opt-out. `contrib/instrumentation/host` v0.53.0 reports `vmStats.Used` as `system.memory.usage{state=used}` and `Used/Total` as `system.memory.utilization{state=used}`, so those two Linux metrics change meaning with this bump. The new definition matches what `free` from procps-ng 4.x shows and makes used plus available equal total. On darwin the old version crashed, so there's no before to compare with there.

Measured on pi3 (MemTotal 8,453,816,320 bytes), in back-to-back runs:

| gopsutil | used | available | used + available |
|---|---|---|---|
| v4.24.6 (before) | 437,944,320 | 7,872,806,912 | 8,310,751,232 |
| v4.25.7 | 486,506,496 | 7,824,228,352 | 8,310,734,848 |
| v4.26.11 (after) | 655,867,904 | 7,797,948,416 | 8,453,816,320 |

The formula change itself is the gap between MemTotal and used plus available in the old rows: 143,065,088 bytes (about 136 MiB, 1.7 percentage points of utilization) on pi3. The raw before-to-after difference in "used" is larger, 217,923,584 bytes (about 208 MiB, 2.6 points), because available memory also drifted between the runs. The size of the shift depends on the host: it's roughly shmem plus cache the kernel can't reclaim, so a server with big tmpfs mounts will see more.

Pinning gopsutil v4.25.7 would also have removed go-m1cpu and kept the old formula (verified in a scratch copy: no go-m1cpu in the build, `/app` passes, host metrics fine on the M6 with purego v0.8.4, old numbers on pi3). Markus chose to keep v4.26.11 and accept the change, since the new number is the correct "used", and staying on v4.25.7 would only delay the change to the next gopsutil bump.

Self-review then showed that glue itself never emits these metrics. `/app/app.go` passes `otelconfig.WithMetricsEnabled(false)` to `otelconfig.ConfigureOpenTelemetry`, so otel-config-go never builds its metrics pipeline and never calls `host.Start`. otel-config-go applies `OTEL_METRICS_ENABLED` from the environment after the options, but through go-envconfig without overwrite, which leaves an already-set `MetricsEnabled` alone, so the environment can't turn them back on either. glue only links `contrib/instrumentation/host` and gopsutil, and go-m1cpu's `init` ran anyway, which is why the crash happened even with metrics off. The memory change therefore only reaches consumers that start host instrumentation or call `mem.VirtualMemory` themselves, since they get gopsutil v4.26.11 through glue's go.mod. When I put the choice to the lead I said glue apps' dashboards would shift, which overstated the impact; the decision only gets cheaper with this correction.

### What was tricky
The memory change isn't visible from the Go API at all: the field, type, and metric names are identical, only the arithmetic behind `Used` moved. It only showed up because the Linux check compared old and new builds rather than just checking that values looked plausible.

### What warrants review
The intended side effect: on Linux, `system.memory.usage{state=used}` and `system.memory.utilization{state=used}` now mean `Total - Available` instead of `Total - Free - Buffers - Cached` (shirou/gopsutil#1873). glue itself doesn't emit these metrics (metrics are disabled in `/app/app.go`), so only consumers that run host instrumentation or call gopsutil themselves will see used memory step up, by about the host's shmem plus unreclaimable cache. That's expected, not a regression.

To validate: on an Apple Silicon Mac, `go test -count=1 -run XXX_none ./app/` must pass (on an M6 it crashed before this change). `go list -deps ./... | grep m1cpu` must print nothing. CI covers the Postgres, S3, and Lettermint tests that couldn't run here.

### Future work
Step 1's note still stands: otel-config-go is archived, so glue should move to direct OpenTelemetry SDK setup at some point. Since glue only uses it for tracing, that would also drop `contrib/instrumentation/host`, gopsutil, and purego from glue's build entirely. Step 1 also says the go-m1cpu cgo code sat in "every glue binary"; strictly, it's every binary that imports `maragu.dev/glue/app`, the only package that imports otel-config-go.

## Step 3: Get PR #227 to green and update it from main

**Author:** main

### Prompt Context

**Verbatim prompt:** Markus says: go ahead and merge the PR once its checks pass, then clean up the worktree and branches as the git skill describes. (Followed by: "Option 1. You may merge the x/net PR too once its checks pass, then update #227 from main and merge it when green.")
**Interpretation:** Merge #227 once CI is green. When govulncheck failed for a reason the PR didn't cause, fix that in a separate PR first, merge it, bring #227 up to date with main, and merge #227 when its checks pass.
**Inferred intent:** Ship the crash fix with clean CI, and keep the unrelated security bump in its own PR.

### What I did
On #227, lint and test passed in CI, including the Postgres, S3, and live Lettermint tests that couldn't run locally. govulncheck failed:

```
Vulnerability #1: GO-2026-7051
    Excessive CPU consumption in IDNA processing in net/http
  Module: golang.org/x/net
    Found in: golang.org/x/net@v0.60.0
    Fixed in: golang.org/x/net@v0.64.0
      #1: email/lettermint/lettermint.go:171:25: lettermint.Sender.sendRequest calls http.Client.Do, which eventually calls idna.Profile.ToASCII
```

This PR didn't cause it: the scheduled Security workflow on main had failed every day since at least 2026-12-13. Markus chose a separate PR, so #228 bumped `golang.org/x/net` to v0.64.0. Tidy also moved `golang.org/x/sync`, `golang.org/x/sys`, and `golang.org/x/text`. #228 passed all three checks and was merged. I then merged `origin/main` into this branch. In `/go.mod`, the `golang.org/x/net`, `golang.org/x/sys`, and `golang.org/x/text` lines conflicted, since both sides had changed that block.

### Why
The git skill merges only when every check passes. Fixing the vulnerability on main, rather than inside the crash fix, keeps each PR to one purpose.

### What worked
I resolved the conflict by hand, keeping main's three `golang.org/x` lines. After that, `go mod tidy -diff` was empty. `git diff origin/main -- go.mod` showed exactly the gopsutil bump and its indirect companions. `go list -deps ./... | grep -c m1cpu` printed 0, and `go test -count=1 -run XXX_none ./app/` passed.

### What didn't work
My first resolution used `git checkout --theirs go.mod`. That takes main's whole file, not just the conflicting hunk, so it silently reverted the gopsutil bump. The checks that followed caught it: `go list -deps ./... | grep -c m1cpu` printed `1`, and the `app` test printed `FAIL`. My command chained `go build ./... && go test ... | tail -1 && git commit`, though, so the pipeline's exit status came from `tail` and the broken merge got committed anyway. It was never pushed. I reset to the pre-merge commit `dfbd1e7`, redid the merge, and resolved the hunk by hand.

### What I learned
`git checkout --theirs <file>` resolves the whole file in main's favor, not just the conflicting hunk. On a go.mod where both sides made changes, it throws away the branch's side without a word.

### What was tricky
Running git in the second worktree was blocked for sub-agents of this session. So the x/net PR went to a builder in its own Rex tab, started in that worktree.

### What warrants review
After the merge, compare `/go.mod` with main: only the gopsutil bump and its indirect companions should differ. The `golang.org/x` versions should match main's.

### Future work
None beyond Step 2's. govulncheck still lists three vulnerabilities in imported packages that glue's code doesn't call, so they don't fail CI.

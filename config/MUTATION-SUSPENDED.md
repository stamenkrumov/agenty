# MUTATION TESTING SUSPENDED — operator policy

**Suspended:** 2026-10-23, by the operator, until they lift it.
**Applies to:** every project on this box (vodoravno and value-screener have the gates).
**Why:** this is a GB10 DGX Spark — 121 GiB of *unified* RAM, of which vLLM pre-commits
~91 GiB (`--gpu-memory-utilization 0.745`). A mutation run wants more than what is left:
PIT spawns `cores-1` = 19 minion JVMs (~18 GiB) and Stryker 4 node workers (~16 GiB),
which filled the 16 GiB `/swap.img` and starved every other workload.

## What is gated off

| Gate | Command | How it is blocked |
|---|---|---|
| PIT backend | `./gradlew mutationCoverage`, or anything that runs `check`/`clean build` | `skipMutation=true` in `~/.gradle/gradle.properties` (task `onlyIf`) |
| Stryker frontend | `./gradlew mutationTestFrontend` | same property |
| Stryker direct | `npx stryker run`, `npm run test:mutation` | `node_modules/.bin/stryker` is a stub in both frontends (gitignored) |

Everything else still runs: compile, unit/integration tests, Checkstyle, JaCoCo,
ng build, ESLint, Jest coverage ratchet. `./gradlew clean build` is still the Done gate.

## Worker sessions
The watcher prompts (`prompt-pull.md`, `prompt-continue.md`, and the watch.sh builtin
fallbacks) carry an OPERATOR OVERRIDE block: never run mutation commands, never work
around the switches, report a skipped mutation gate as **SKIPPED — suspended by
operator**, never as "passed" and never as a failure to fix.

## To lift the suspension (do all four)
1. Delete or comment out `skipMutation=true` in `~/.gradle/gradle.properties`
   (also clear stale daemons afterwards: `./gradlew --stop`).
2. Restore the real Stryker binary in **both** frontends:
   `ln -sf ../@stryker-mutator/core/bin/stryker.js node_modules/.bin/stryker`
   (or just `npm install`, which recreates the symlink).
3. Delete this file and remove the OPERATOR OVERRIDE block from the prompts
   (backups: `~/.config/local-claude/prompt-*.{bak-nomutation-*}`).
4. Consider mitigating first, or it will swap-flood again: cap PIT `--threads`
   (`build.gradle` `threads:`), Stryker `concurrency`, lower
   `--gpu-memory-utilization`, raise `vm.min_free_kbytes`.

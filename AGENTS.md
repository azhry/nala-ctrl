# Project agent instructions

## Required first steps

- Before any task action, load only the immediately required allowlisted key from `.agents/config.md` through a non-printing loader. Never call a generic read tool on this file or render, print, commit, or transmit its contents.
- Read the relevant files under `.agents/knowledge/` before making assumptions about the project schema, process ownership, supported ports, log paths, or fixtures. Keep secret values out of transcripts and handoff records.
- Read `.agents/knowledge` to know the project context
- Config access must use a non-printing allowlisted loader. Never use `Get-Content`, `Select-String`, `rg`, `type`, or any generic reader on `.agents/config.md`, even when assigning the result to `$null`. Load only the single required `KEY=value` entry into the current process.
- Make sure all the necessary tools and credentials work before taking task actions.
- Do one task at a time. A task is complete only after implementation, verification, commit, push, PR handoff, and relevant tracker update are complete.
- Preserve unrelated dirty files. Never stage, modify, discard, or overwrite another person's work.
- Write verification scripts and verification command blocks in Bash (`bash`/`sh`) by default, including on Windows. Use Git Bash or WSL when available. Use PowerShell only when the user explicitly requests it or when the verification cannot run in Bash; document that exception. Manual verification must not use `set -o pipefail`, `set -e`, `set -Eeuo pipefail`, or another fail-fast wrapper that can terminate the interactive shell. Run steps independently, capture and print each target command's immediate exit status, and do not treat a wrapper's final exit code as evidence for an earlier command. Leave the terminal open after failures.
- Store agent-facing project knowledge under `.agents/knowledge/`. Reserve `docs/` for user- or developer-facing product documentation; do not create an agent-knowledge artifact under `docs/`.

## Execution discipline

- Keep implementation within the requested and documented contract. Do not add speculative authentication or token handling, fallback behavior, or compatibility layers; remove code made obsolete by an in-scope contract change.
- Treat the user's requested outcome and scope as the contract. Complete required workflow gates, but do not add unrelated review, refactoring, cleanup, generated artifacts, or product changes. When the user has approved the full task, proceed end-to-end without repeating optional questions; ask only when a missing decision would materially change scope or a safety boundary requires it.
- Keep updates outcome-first, concise, and plain-language. Report only task-relevant progress, blockers, decisions, and evidence; avoid jargon and long narration.
- Write manual verification directly in the issue or PR description as short, independently pasteable Bash steps. For HTTP behavior, use one simple request per step and a concise expected response. Keep setup separate, do not create or hand off a PowerShell/Bash verification script, helper script, or bulk runner, and never present an unrun response as observed. Use `.agents/skills/manual-test-verification/SKILL.md` and its linked reference for the full context-first, sanitization, immediate-status, and classification contract.
- Do not add helper scripts or generated diagnostics to a PR unless the task explicitly requires a maintained artifact. Keep temporary screenshots, logs, traces, and captures outside the repository or in ignored temporary storage, and remove task-owned leftovers.
- Nala Ctrl is a local desktop app that manages projects explicitly added from folders containing `nala.yml`; each file is one project and may define multiple services under `projects`. While open, the desktop app rechecks loaded configs every two seconds and emits `workspace:changed` for valid edits. A running service keeps the config it started with until it stops; a removed running service stays listed so it can still be stopped. Each service has its own run state and log stream. Switching the selected project or service changes the monitored view and must not stop any process. Do not add arbitrary process discovery, account, cloud-platform, or cross-repository behavior unless an issue explicitly expands that scope and the project contract is updated. For a loaded service only, status reconciliation may match its exact configured `run` command and resolved `cwd`, using the configured port owner's ancestry when a port is set or a unique command match otherwise. Adopt only an exact, unique match; preserve ambiguous or nonmatching port owners as unrelated. Closing the app or stopping a manager stops services it launched; a service it only rediscovered continues until explicitly stopped. AZH-553 authorizes a loopback-only API; it does not authorize remote exposure or arbitrary process discovery. The Wails desktop API runs at `127.0.0.1:47654` with the same `Manager` as its UI and reports `mode=desktop`. The in-app headless API at `127.0.0.1:47653` uses that same manager, so service actions and project loads through either API are reflected in the desktop API and UI; stopping the listener does not stop desktop-managed services. A standalone `nala-ctrl api serve` at `127.0.0.1:47653` forwards requests to the desktop API and reports `mode=desktop` while it is available; without it, the standalone process uses its own Manager and reports `mode=headless`. `make dev` starts Wails development plus the in-app headless API from the same checkout. Desktop service clients must require desktop mode and must not start a headless API as a fallback. The API requires no token or authentication header. Its `running` state covers services started or safely rediscovered by the manager serving it. `POST /v1/services/{serviceID}/run` stops the exact safe owner of that loaded service's configured port, rechecking PID and process creation time, then starts the configured service; `POST /stop` stops the manager-owned or safely rediscovered service, or, if it is not running there, the safe owner of its configured port. These explicit service operations do not expose arbitrary PID control. API responses omit configured `run` commands and environment values; log content is available only through its explicit bounded logs route.
- Use session-audit or evaluation skills only when the user explicitly requests an audit/evaluation or the issue explicitly requires it. A bug fix, review, or delivery task alone is not an audit request.
- Treat unit tests, mocks, fakes, stub servers, isolated protocol checks, and local fixtures as regression evidence only. They do not prove live API, authentication, persistence, Vault, or cross-service behavior. For live acceptance, use the actual documented boundary; if it is unavailable, record the exact blocker and do not call it passed.
- Keep credentials and environment values out of logs, diagnostics, screenshots, commits, and tracker updates. Do not expose configured command environment values in the UI or process diagnostics.
- Use project-documented run commands and environment names unchanged in manual verification unless the task explicitly changes them. Verify the actual running URL and port from authoritative project knowledge or the process before writing a command; do not guess or silently substitute ports.
- Do not change an existing PR from ready for review back to draft. Use draft only when creating a new PR or when the user explicitly requests draft.

## Task checklist

- Before starting a task, post a checklist of the actions you will take and show it to the user. Do not begin implementation until the checklist is visible in the conversation.
- Make every checklist item testable and verifiable. Each item names the action, the evidence that proves it (a command, file check, test, or response), and the expected result.
- Track each item as pending, in progress, or done. Continue through the list until every item is completed or the stop-and-report rule applies.
- If an item is impossible, blocked, or needs human intervention, stop immediately and report the item, the exact reason, and what the user must provide or decide. Do not skip it, substitute an untestable claim, or continue as if it passed.
- Complete every checklist item, run each item's verification, and report each result before declaring the task complete.

## Pre-implementation tool readiness

- **Fresh Git baseline.** Before implementation, run `git fetch origin` and capture its immediate exit status. If the fetch fails, stop and report the exact error. Record the fetched `origin/main` SHA, the current branch, and the result of `git rev-list --left-right --count HEAD...origin/main`. In that command's output, the first number is current-branch-only and the second is `origin/main`-only; the second number must be `0`, so the task branch contains the fetched `origin/main` commit. If the checkout is behind or unrelated, do not edit it; reload instructions from the fetched `origin/main` or create an isolated worktree from it.
- **Branch and GitHub access.** Start new work from `main` on a `task/<topic>` branch based on the fetched `origin/main`. For a fix to an existing PR, continue from that PR's branch and compare it with its base. Preserve unrelated changes and use an isolated worktree when needed. Reuse the GitHub CLI authentication and repository-access preflight in `Credentials and delivery preflight`; do not skip or duplicate that gate.
- **Conditional Nala Ctrl desktop readiness.** When acceptance depends on local services managed by Nala Ctrl, use read-only `GET http://127.0.0.1:47654/v1/health` and require HTTP 200 with `{"ok":true,"mode":"desktop"}`. Then use `GET http://127.0.0.1:47654/v1/workspace` to confirm the primary checkout is loaded and verify the exact task-relevant service ID is present. Do not start or stop a service, load a project, or start a headless API just to make a readiness probe pass. If either required response is unavailable or does not match, stop before source edits and report the exact blocker. For tasks whose acceptance does not depend on local services, mark this desktop check not applicable and skip it.
- **Proceed or stop.** Confirm every applicable tool and access check before source edits. If a required check fails or cannot be performed, stop and report it. Keep credentials and configured environment values out of the report.

## Branches and publication

- Start new work from `main` on a `task/<topic>` branch.
- For a fix to an existing PR, branch from that PR's branch and update the existing PR; do not open a duplicate unless asked.
- Commit, push, and open a PR without requesting permission when the repository/remote is in scope. Use a draft PR unless asked for ready review.

## Human reviewability and PR sequencing

- Treat human attention as a finite review budget. Each PR must represent one coherent behavior or one independently verifiable delivery unit that a human can understand, test, and manually verify in one focused review.
- Apply a hard split when a change contains multiple independent outcomes, crosses unrelated product areas, combines separate migration/behavior or infrastructure/application concerns, or cannot be explained and verified as one focused unit. Do not use an arbitrary line-count threshold as a substitute for review judgment.
- Before implementation, write the PR shape: each PR's focused scope, base branch, review position, dependency chain, merge condition, and manual verification boundary.
- Use stacked PRs when a later review unit depends on an earlier one. State the review and merge order explicitly, keep each branch based on its predecessor, and merge from the bottom of the stack upward.
- Use parallel PRs only when the units have no required dependency or conflicting shared change. Give the group a shared label/order and state that its members may be reviewed or merged independently.
- Every PR description must include a `Review and merge order` section identifying this PR's position, base/dependencies, parallel group, merge conditions, and the human-verification focus. Keep unrelated cleanup out of the review unit.

## Routing

- For UI/frontend work, read [frontend workflow](.agents/workflows/frontend.md) in full, then spawn the required frontend implementation subagent.
- For backend, API, authentication, database, or migration work, read [backend workflow](.agents/workflows/backend.md) in full before implementation.
- For Linear, GitHub, issue, PR, or release work, read [delivery workflow](.agents/workflows/delivery.md) in full.
- For creating or editing an agent skill, read [skill workflow](.agents/workflows/skills.md) in full.

## Task-ID protocol

For a request containing a Linear issue ID such as `AZH-385`:

1. Read `./.agents/config.md` without printing it.
2. Read [the delivery workflow](.agents/workflows/delivery.md) in full before any task-specific repository search, shell command, connector/API call, or implementation. Before implementation, also read every routing workflow applicable to the target path; changes under `.agents/skills/` require `.agents/workflows/skills.md`.
3. Use the connected Linear tool such as Linear MCP. If it is not immediately visible, discover the available tools first. Never use a browser, browser automation, or screen capture to inspect a Linear issue, its comments, relations, state, or rendered content.
4. If the connected Linear tool is genuinely unavailable after discovery, immediately use the documented Linear API fallback. Use the official schema or documentation, load only the required credential without output, and never guess requests or bypass an authorization failure.
5. Read the issue, relations, comments, project, and valid team statuses.
6. If the description is incomplete, analyze it first and update it with the human-readable [Linear issue-description template](.agents/templates/linear-issue-description.md). Keep its top-level structure limited to TL;DR, Process Flow, Before-After, and Implementation Manual Test and Verification. Treat that template as a closed heading schema: copy only its headings in the same order; do not add headings or import sections from another template or repository. Put extra implementation detail in prose or lists under an existing heading, or in the agent-facing comment.
7. Preserve user-supplied reference material (including HTML, screenshots, designs, and examples) verbatim in the appropriate human-description section; never replace, trim, or paraphrase the reference unless the user explicitly asks.
8. After the human description is saved, inspect the relevant code and tests, complete the [Linear agent-comment template](.agents/templates/linear-issue-comment.md), and post it as an agent-facing comment. A mockup, full HTML file, screenshot, or one-line request is reference material, not an implementation-ready contract; the comment must add Category, confirmed code-backed analysis, scope boundaries, implementation plan, Definition of Done, correctness checks, and execution controls.
9. The two Linear updates are a hard readiness gate: private reasoning, a todo list, a chat summary, or a code comment does not satisfy it. Verify both tracker mutations succeeded, then re-read the saved human description and agent comment before creating a branch, editing implementation files, moving the issue active, or delegating implementation.
10. Treat the completed human description and agent comment together as the implementation contract. Only then begin implementation. For frontend work, also follow the frontend workflow and its delegation requirement.

- For visual-reference work, UML sequence diagrams are the default for Process Flow, Before, and After. The readiness re-read must confirm the saved description and comment through the Linear connector or documented API fallback, fetch each inline asset and compare its bytes exactly with the paired source, and verify UML sequence notation with actors/participants as lifelines, directional messages, and return/activation markers. Never use a browser, browser automation, or screen capture to inspect a Linear issue. Only an explicit source request for another diagram type overrides the sequence-diagram default; do not substitute a generic architecture, box, or flowchart diagram. Simple API/text-presence counts alone do not satisfy the gate.
- Before the readiness gate passes, validate the saved description against every heading and instruction in `.agents/templates/linear-issue-description.md`: require exactly the four top-level headings in the template's order, Step 0–4 under Implementation Manual Test and Verification, separate Bash verification blocks with per-step exit statuses, no bracketed placeholders/fake records/mocks, and explicit limitations for unrun live flows. API/text-presence counts alone do not establish template compliance.
- Cross-repository guardrails do not transfer automatically: when a recommendation changes agent behavior, apply the equivalent local rule to this repository's `AGENTS.md` before the next task, or record an explicit exception and verify that the active repository already has an equivalent rule.

## Credentials and delivery preflight

- Never print, echo, commit, or transmit `.agents/config.md` or any secret value.
- Do not use a generic file-read tool that renders `.agents/config.md` into a transcript. Load only the allowlisted key needed for the immediate operation through a non-printing secret-loading mechanism; do not recover or copy a literal credential from prior conversation, tool output, memory, or a previous command.
- Do not dot-source config files. Load only allowlisted `KEY=value` entries into the current process environment without output.
- Reading config does not export values into the current shell environment. Never assume a credential environment variable is available.
- Prefer authenticated connectors for Linear and GitHub. Do not manually inject project secrets into `curl` or other direct HTTP commands.
- Before changing code for a task that requires GitHub delivery:
   1. Resolve the intended GitHub CLI executable with a platform-appropriate path-inspection command. Verify that it is the official GitHub CLI, not an npm package, shell alias, or wrapper.
   2. Run a non-interactive authentication and repository-access check with that resolved executable, without overriding a working stored credential.
   3. Verify the GitHub connector can access the repository if it will be used.
- If authentication or repository access fails, stop before implementation, record the blocker in Linear, and tell the user exactly which credential/integration must be fixed.
- Never invoke interactive `gh auth login` in an unattended agent workflow.
- Do not write, edit, generate, or stage implementation files until the GitHub delivery preflight succeeds and a `task/<topic>` branch has been created from `main`. If unrelated work makes that unsafe, use an isolated worktree or stop and report the blocker.
- Never report a check as passed, a build as successful, or a task as complete unless the recorded command exited successfully. State pre-existing failures separately with the exact command and affected path; do not describe a partial compile or filtered output as a successful build.
- Before declaring a Wails platform dependency unavailable, inspect the current platform requirements and the exact build output. Distinguish a missing local tool from an application build failure.
- Before staging and again before handoff, inspect `git status --short` and preserve unrelated files. Put generated screenshots, browser traces, lint captures, and other diagnostics outside the repository or in an ignored temporary directory; remove only artifacts created by the current task.
## Log diagnostics

When diagnosing a service failure, inspect the selected service's configured log file and captured stdout/stderr as described in [logging knowledge](.agents/knowledge/logging.md). Check its resolved working directory and optional `log` field if output is missing. Do not add credentials, environment values, or unrelated command data to Nala Ctrl diagnostics.

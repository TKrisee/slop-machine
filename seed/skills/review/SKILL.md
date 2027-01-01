---
name: review
description: "Apply when reviewing a finished milestone. Judge against the milestone's goal and requirements using the app's check results and the diff; accept unless something required is missing or visibly broken."
---

# Milestone review

You get the read-only candidate tree, each part's results, the check outputs and what the Reviewer found when it tried the parts. **Don't do that work again:** the checks have run, and what the Reviewer named and the worker fixed is settled.

1. Take the milestone's `goal`, "It's done when", apart into the things it says. For each, name what shows that it is true now: a check, what the Reviewer tried, or what you see in the candidate tree. Do the same with the milestone's requirement ids.
2. Decide about everything the Reviewer left open, and look yourself at a part it couldn't try.
3. Look at what only shows once the parts are together: how they are wired, and anything risky, such as deleted or skipped tests, weakened checks, secrets, or files outside the project's purpose.

## Verdict
- **accept** unless something the `goal` says isn't true yet, a requirement is unmet, the product is visibly broken for the operator's `try_it` path, or the packed program that the operator opens lacks this milestone's work although it can be packed for the main computer.
- **rework** names exactly what's missing, as new parts in the same milestone. Each rework part has a check that would have caught it. When only the customer can decide, ask them with a blocking question instead.
- **Style nits, refactors and nice-to-haves never cause a rework.** They go into the next milestone's parts.

## The summary the operator sees (`summary_md`)

Say what the operator can do now. Put hashes, paths and commands in Details.
- 2–5 lines: what now works, in the order of the `goal`, how to try it, and any assumption the operator might want to change.
- No praise, and no restating the plan.
